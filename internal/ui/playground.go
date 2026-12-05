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
	refs := m.Spec.ResolvedServerRefs()
	srvName := serverRef
	if srvName == "" && len(refs) > 0 {
		srvName = refs[0]
	}
	var srv v1alpha1.ModelServer
	hasSrv := false
	if srvName != "" {
		if gErr := s.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: srvName}, &srv); gErr == nil {
			hasSrv = true
		}
	}

	if hasSrv && srv.Spec.Type == v1alpha1.ServerTypeOmlx && srv.Spec.Omlx != nil {
		baseURL = srv.Spec.Omlx.Endpoint
	} else {
		for _, st := range m.Status.Servers {
			if (srvName == "" || st.Server == srvName) && st.Address != "" {
				if strings.HasPrefix(st.Address, "http://") || strings.HasPrefix(st.Address, "https://") {
					baseURL = st.Address
				} else if m.Spec.Port > 0 {
					baseURL = fmt.Sprintf("http://%s:%d", st.Address, m.Spec.Port)
				}
				break
			}
		}
		if baseURL == "" && m.Status.ServiceEndpoint != "" {
			baseURL = m.Status.ServiceEndpoint
		}
	}
	if baseURL == "" {
		return "", "", srvName, fmt.Errorf("unable to resolve HTTP endpoint for %s/%s (ensure model is Ready)", m.Namespace, m.Name)
	}

	var authRef *v1alpha1.SecretKeyRef
	switch {
	case m.Spec.SmokeTest != nil && m.Spec.SmokeTest.AuthSecretRef != nil:
		authRef = m.Spec.SmokeTest.AuthSecretRef
	case hasSrv && srv.Spec.Omlx != nil && srv.Spec.Omlx.AuthSecretRef != nil:
		authRef = srv.Spec.Omlx.AuthSecretRef
	}
	if authRef != nil && authRef.Name != "" {
		var sec corev1.Secret
		if gErr := s.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: authRef.Name}, &sec); gErr != nil {
			return "", "", srvName, fmt.Errorf("failed to read auth Secret %s/%s: %w", m.Namespace, authRef.Name, gErr)
		}
		key := strings.TrimSpace(authRef.Key)
		if key == "" {
			key = "api_key"
		}
		authToken = strings.TrimSpace(string(sec.Data[key]))
	}
	return strings.TrimRight(baseURL, "/"), authToken, srvName, nil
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

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	payload := map[string]any{
		"model":          m.Spec.ModelID,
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

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Accept", "text/event-stream")
	if authToken != "" {
		upReq.Header.Set("Authorization", "Bearer "+authToken)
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

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)

	var firstTokenAt time.Time
	var chunkTokens int
	var usageCompletionTokens int
	var usagePromptTokens int

	scanner := bufio.NewScanner(resp.Body)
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

		// Inspect chunk for TTFT & usage metrics while forwarding raw OpenAI SSE chunk.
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
		if json.Unmarshal([]byte(data), &parsed) == nil {
			if parsed.Usage != nil {
				if parsed.Usage.CompletionTokens > 0 {
					usageCompletionTokens = parsed.Usage.CompletionTokens
				}
				if parsed.Usage.PromptTokens > 0 {
					usagePromptTokens = parsed.Usage.PromptTokens
				}
			}
			for _, ch := range parsed.Choices {
				if ch.Delta.Content != "" || ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" {
					if firstTokenAt.IsZero() {
						firstTokenAt = time.Now()
					}
					chunkTokens++
				}
			}
		}

		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}

	totalDur := time.Since(started)
	ttftMs := int64(0)
	if !firstTokenAt.IsZero() {
		ttftMs = firstTokenAt.Sub(started).Milliseconds()
	}
	completionTokens := usageCompletionTokens
	if completionTokens == 0 {
		completionTokens = chunkTokens
	}
	genDur := totalDur
	if !firstTokenAt.IsZero() {
		genDur = time.Since(firstTokenAt)
	}
	tokPerSec := 0.0
	if completionTokens > 0 && genDur.Seconds() > 0.001 {
		tokPerSec = float64(completionTokens) / genDur.Seconds()
	}

	metricsJSON, _ := json.Marshal(map[string]any{
		"ttftMs":           ttftMs,
		"totalMs":          totalDur.Milliseconds(),
		"promptTokens":     usagePromptTokens,
		"completionTokens": completionTokens,
		"tokPerSec":        tokPerSec,
	})
	_, _ = fmt.Fprintf(w, "event: metrics\ndata: %s\n\n", metricsJSON)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
