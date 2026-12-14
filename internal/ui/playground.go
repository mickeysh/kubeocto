package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

type playgroundChatRequest struct {
	ServerRef      string           `json:"serverRef,omitempty"`
	Messages       []map[string]any `json:"messages"`
	Temperature    *float64         `json:"temperature,omitempty"`
	MaxTokens      int              `json:"maxTokens,omitempty"`
	EnableThinking *bool            `json:"enableThinking,omitempty"`
}

func (s *Server) resolveModelEndpointAndAuth(ctx context.Context, m *v1alpha1.Model, serverRef string) (baseURL, authToken, resolvedServer string, err error) {
	srvName := serverRef
	if srvName == "" {
		if refs := m.Spec.ResolvedServerRefs(); len(refs) > 0 {
			srvName = refs[0]
		}
	}
	var srv v1alpha1.ModelServer
	hasSrv := srvName != "" && s.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: srvName}, &srv) == nil

	baseURL = resolveModelBaseURL(m, &srv, hasSrv, srvName)
	if baseURL == "" {
		return "", "", srvName, fmt.Errorf("unable to resolve HTTP endpoint for %s/%s (ensure model is Ready)", m.Namespace, m.Name)
	}
	authToken, err = s.resolveModelAuthToken(ctx, m, &srv, hasSrv)
	if err != nil {
		return "", "", srvName, err
	}
	return strings.TrimRight(baseURL, "/"), authToken, srvName, nil
}

func resolveModelBaseURL(m *v1alpha1.Model, srv *v1alpha1.ModelServer, hasSrv bool, srvName string) string {
	if hasSrv && srv.Spec.Type == v1alpha1.ServerTypeOmlx && srv.Spec.Omlx != nil {
		return srv.Spec.Omlx.Endpoint
	}
	if hasSrv && srv.Spec.Type == v1alpha1.ServerTypeTensorFold && srv.Spec.TensorFold != nil {
		return srv.Spec.TensorFold.Endpoint
	}
	for _, st := range m.Status.Servers {
		if (srvName == "" || st.Server == srvName) && st.Address != "" {
			if strings.HasPrefix(st.Address, "http://") || strings.HasPrefix(st.Address, "https://") {
				return st.Address
			}
			if m.Spec.Port > 0 {
				return fmt.Sprintf("http://%s:%d", st.Address, m.Spec.Port)
			}
			break
		}
	}
	return m.Status.ServiceEndpoint
}

func (s *Server) resolveModelAuthToken(ctx context.Context, m *v1alpha1.Model, srv *v1alpha1.ModelServer, hasSrv bool) (string, error) {
	var authRef *v1alpha1.SecretKeyRef
	switch {
	case m.Spec.SmokeTest != nil && m.Spec.SmokeTest.AuthSecretRef != nil:
		authRef = m.Spec.SmokeTest.AuthSecretRef
	case hasSrv && srv.Spec.Omlx != nil && srv.Spec.Omlx.AuthSecretRef != nil:
		authRef = srv.Spec.Omlx.AuthSecretRef
	case hasSrv && srv.Spec.TensorFold != nil && srv.Spec.TensorFold.AuthSecretRef != nil:
		authRef = srv.Spec.TensorFold.AuthSecretRef
	}
	if authRef == nil || authRef.Name == "" {
		return "", nil
	}
	var sec corev1.Secret
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: authRef.Name}, &sec); err != nil {
		return "", fmt.Errorf("failed to read auth Secret %s/%s: %w", m.Namespace, authRef.Name, err)
	}
	key := strings.TrimSpace(authRef.Key)
	if key == "" {
		key = "api_key"
	}
	return strings.TrimSpace(string(sec.Data[key])), nil
}

// handleModelChat proxies streaming OpenAI /v1/chat/completions over SSE with server-measured TTFT & tok/s.
func (s *Server) handleModelChat(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	var req playgroundChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid chat payload: "+err.Error())
		return
	}
	if len(req.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, "messages must not be empty")
		return
	}
	baseURL, authToken, _, err := s.resolveModelEndpointAndAuth(r.Context(), &m, req.ServerRef)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	upReq, err := buildUpstreamChatRequest(ctx, baseURL, authToken, m.Spec.ModelID, req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	started := time.Now()
	resp, err := (&http.Client{}).Do(upReq)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream chat request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		writeErr(w, resp.StatusCode, fmt.Sprintf("upstream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody))))
		return
	}

	proxyChatSSEStream(w, resp.Body, started)
}

func buildUpstreamChatRequest(ctx context.Context, baseURL, authToken, modelID string, req playgroundChatRequest) (*http.Request, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	payload := map[string]any{
		"model":          modelID,
		"messages":       req.Messages,
		"max_tokens":     maxTokens,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.EnableThinking != nil {
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": *req.EnableThinking}
	}
	rawBody, _ := json.Marshal(payload)
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Accept", "text/event-stream")
	if authToken != "" {
		upReq.Header.Set("Authorization", "Bearer "+authToken)
	}
	return upReq, nil
}

type sseStreamMetrics struct {
	firstTokenAt          time.Time
	chunkTokens           int
	usageCompletionTokens int
	usagePromptTokens     int
}

func (m *sseStreamMetrics) observeChunk(data string) {
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"delta"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal([]byte(data), &parsed) != nil {
		return
	}
	if parsed.Usage != nil {
		if parsed.Usage.CompletionTokens > 0 {
			m.usageCompletionTokens = parsed.Usage.CompletionTokens
		}
		if parsed.Usage.PromptTokens > 0 {
			m.usagePromptTokens = parsed.Usage.PromptTokens
		}
	}
	for _, ch := range parsed.Choices {
		if ch.Delta.Content != "" || ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" {
			if m.firstTokenAt.IsZero() {
				m.firstTokenAt = time.Now()
			}
			m.chunkTokens++
		}
	}
}

func proxyChatSSEStream(w http.ResponseWriter, body io.Reader, started time.Time) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)

	var stats sseStreamMetrics
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		stats.observeChunk(data)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}

	writeSSEMetricsEvent(w, flusher, started, stats)
}

func writeSSEMetricsEvent(w http.ResponseWriter, flusher http.Flusher, started time.Time, stats sseStreamMetrics) {
	totalDur := time.Since(started)
	ttftMs := int64(0)
	genDur := totalDur
	if !stats.firstTokenAt.IsZero() {
		ttftMs = stats.firstTokenAt.Sub(started).Milliseconds()
		genDur = time.Since(stats.firstTokenAt)
	}
	completionTokens := stats.usageCompletionTokens
	if completionTokens == 0 {
		completionTokens = stats.chunkTokens
	}
	tokPerSec := 0.0
	if completionTokens > 0 && genDur.Seconds() > 0.001 {
		tokPerSec = float64(completionTokens) / genDur.Seconds()
	}
	metricsJSON, _ := json.Marshal(map[string]any{
		"ttftMs":           ttftMs,
		"totalMs":          totalDur.Milliseconds(),
		"promptTokens":     stats.usagePromptTokens,
		"completionTokens": completionTokens,
		"tokPerSec":        tokPerSec,
	})
	_, _ = fmt.Fprintf(w, "event: metrics\ndata: %s\n\n", metricsJSON)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
