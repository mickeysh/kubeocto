package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// Run executes a declarative HTTP smoke test against baseURL (e.g., "http://10.0.0.10:8000").
func Run(ctx context.Context, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	if spec == nil {
		return nil
	}
	timeout := 60 * time.Second
	if spec.Timeout != "" {
		if d, err := time.ParseDuration(spec.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	baseURL = strings.TrimRight(baseURL, "/")
	cli := &http.Client{Timeout: timeout}

	switch spec.Type {
	case "http":
		return runHTTPSmoke(ctx, cli, baseURL, authToken, spec)
	case "models":
		return runModelsSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	case "chat":
		return runChatSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	case "embeddings":
		return runEmbeddingsSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	case "rerank":
		return runRerankSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	case "ranking":
		return runRankingSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	case "audio_speech":
		return runAudioSpeechSmoke(ctx, cli, baseURL, modelID, authToken, spec)
	default:
		return fmt.Errorf("unsupported smokeTest type %q", spec.Type)
	}
}

func defaultStr(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func runHTTPSmoke(ctx context.Context, cli *http.Client, baseURL, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/health")
	raw, err := doHTTP(ctx, cli, http.MethodGet, baseURL+path, authToken, nil)
	if err != nil {
		return err
	}
	if spec.ExpectContains != "" && !strings.Contains(string(raw), spec.ExpectContains) {
		return fmt.Errorf("GET %s response missing %q", path, spec.ExpectContains)
	}
	return nil
}

func runModelsSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/models")
	raw, err := doHTTP(ctx, cli, http.MethodGet, baseURL+path, authToken, nil)
	if err != nil {
		return err
	}
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if len(resp.Data) == 0 {
		return fmt.Errorf("%s returned 0 models", path)
	}
	if modelID == "" {
		return nil
	}
	for _, m := range resp.Data {
		if m.ID == modelID {
			return nil
		}
	}
	return fmt.Errorf("model %q not listed in %s", modelID, path)
}

func runChatSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/chat/completions")
	prompt := defaultStr(spec.Prompt, "What is 17*23? Answer with the number only.")
	maxTokens := spec.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 256
	}
	body := map[string]any{
		"model":      modelID,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens": maxTokens,
	}
	raw, err := doHTTP(ctx, cli, http.MethodPost, baseURL+path, authToken, body)
	if err != nil {
		return err
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if len(resp.Choices) == 0 {
		return fmt.Errorf("%s returned 0 choices", path)
	}
	combined := resp.Choices[0].Message.Content + resp.Choices[0].Message.ReasoningContent + resp.Choices[0].Message.Reasoning
	if strings.TrimSpace(combined) == "" {
		return fmt.Errorf("%s returned empty content", path)
	}
	if spec.ExpectContains != "" && !strings.Contains(combined, spec.ExpectContains) {
		return fmt.Errorf("%s response did not contain %q", path, spec.ExpectContains)
	}
	return nil
}

func runEmbeddingsSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/embeddings")
	body := map[string]any{"model": modelID, "input": defaultStr(spec.Input, "hello world")}
	raw, err := doHTTP(ctx, cli, http.MethodPost, baseURL+path, authToken, body)
	if err != nil {
		return err
	}
	var resp struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if len(resp.Data) == 0 || len(resp.Data[0].Embedding) == 0 {
		return fmt.Errorf("%s returned empty embedding", path)
	}
	if spec.ExpectEmbeddingDim > 0 && len(resp.Data[0].Embedding) != spec.ExpectEmbeddingDim {
		return fmt.Errorf("%s embedding dim=%d, expected %d", path, len(resp.Data[0].Embedding), spec.ExpectEmbeddingDim)
	}
	return nil
}

func runRerankSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/rerank")
	docs := spec.Documents
	if len(docs) == 0 {
		docs = []string{"Berlin is in Germany.", "Paris is the capital of France."}
	}
	body := map[string]any{
		"model":     modelID,
		"query":     defaultStr(spec.Query, "What is the capital of France?"),
		"documents": docs,
	}
	raw, err := doHTTP(ctx, cli, http.MethodPost, baseURL+path, authToken, body)
	if err != nil {
		return err
	}
	var resp struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if len(resp.Results) == 0 {
		return fmt.Errorf("%s returned 0 results", path)
	}
	return nil
}

func runRankingSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/ranking")
	docs := spec.Documents
	if len(docs) == 0 {
		docs = []string{"Berlin is in Germany.", "Paris is the capital of France."}
	}
	passages := make([]map[string]string, 0, len(docs))
	for _, d := range docs {
		passages = append(passages, map[string]string{"text": d})
	}
	body := map[string]any{
		"model":    modelID,
		"query":    map[string]string{"text": defaultStr(spec.Query, "What is the capital of France?")},
		"passages": passages,
	}
	raw, err := doHTTP(ctx, cli, http.MethodPost, baseURL+path, authToken, body)
	if err != nil {
		return err
	}
	var resp struct {
		Rankings []struct {
			Index int `json:"index"`
		} `json:"rankings"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if len(resp.Rankings) == 0 {
		return fmt.Errorf("%s returned 0 rankings", path)
	}
	return nil
}

func runAudioSpeechSmoke(ctx context.Context, cli *http.Client, baseURL, modelID, authToken string, spec *v1alpha1.SmokeTestSpec) error {
	path := defaultStr(spec.Path, "/v1/audio/speech")
	body := map[string]any{
		"model":           modelID,
		"input":           defaultStr(spec.Input, "Hello from KubeOcto."),
		"voice":           "af_heart",
		"response_format": "mp3",
	}
	raw, err := doHTTP(ctx, cli, http.MethodPost, baseURL+path, authToken, body)
	if err != nil {
		return err
	}
	minBytes := spec.ExpectMinBytes
	if minBytes <= 0 {
		minBytes = 1024
	}
	if len(raw) < minBytes {
		return fmt.Errorf("%s returned %d bytes, expected >= %d", path, len(raw), minBytes)
	}
	return nil
}

func doHTTP(ctx context.Context, cli *http.Client, method, url, authToken string, body any) ([]byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 256 {
			msg = msg[:256]
		}
		return nil, fmt.Errorf("%s %s returned HTTP %d: %s", method, url, resp.StatusCode, msg)
	}
	return raw, nil
}
