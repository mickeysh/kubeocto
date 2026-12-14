package tensorfold

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HealthInfo holds optional metadata parsed from a TensorFold /health response.
type HealthInfo struct {
	Status           string  `json:"status,omitempty"`
	Version          string  `json:"version,omitempty"`
	MemoryUsedBytes  float64 `json:"memory_used_bytes,omitempty"`
	MemoryTotalBytes float64 `json:"memory_total_bytes,omitempty"`
	MemoryUsedGiB    float64 `json:"memory_used_gib,omitempty"`
	MemoryTotalGiB   float64 `json:"memory_total_gib,omitempty"`
}

// DisplayMemory formats a human-readable memory summary when reported by /health.
func (h HealthInfo) DisplayMemory() string {
	usedGiB := h.MemoryUsedGiB
	if usedGiB <= 0 && h.MemoryUsedBytes > 0 {
		usedGiB = h.MemoryUsedBytes / (1024 * 1024 * 1024)
	}
	totalGiB := h.MemoryTotalGiB
	if totalGiB <= 0 && h.MemoryTotalBytes > 0 {
		totalGiB = h.MemoryTotalBytes / (1024 * 1024 * 1024)
	}
	switch {
	case usedGiB > 0 && totalGiB > 0:
		return fmt.Sprintf("%.1f / %.0f GiB", usedGiB, totalGiB)
	case totalGiB > 0:
		return fmt.Sprintf("%.0f GiB", totalGiB)
	case usedGiB > 0:
		return fmt.Sprintf("%.1f GiB", usedGiB)
	default:
		return ""
	}
}

// Model represents an active model entry returned by GET /v1/models.
type Model struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by,omitempty"`
}

// Client talks to a TensorFold HTTP server (/health, /v1/models, /metrics).
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// NewClient constructs a TensorFold HTTP client for endpoint with optional Bearer apiKey.
func NewClient(endpoint, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, path string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, 0, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

// Health verifies GET /health returns 2xx and parses optional JSON metadata.
func (c *Client) Health(ctx context.Context) (HealthInfo, error) {
	body, code, err := c.do(ctx, "/health")
	if err != nil {
		return HealthInfo{}, err
	}
	if code < 200 || code >= 300 {
		return HealthInfo{}, fmt.Errorf("HTTP %d from /health: %s", code, strings.TrimSpace(string(body)))
	}
	var info HealthInfo
	if len(body) > 0 && strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
		_ = json.Unmarshal(body, &info)
	}
	return info, nil
}

// ListModels fetches served models from GET /v1/models.
func (c *Client) ListModels(ctx context.Context) ([]Model, error) {
	body, code, err := c.do(ctx, "/v1/models")
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("HTTP %d from /v1/models: %s", code, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Data []Model `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode /v1/models: %w", err)
	}
	return payload.Data, nil
}

// Metrics fetches raw Prometheus metrics text from GET /metrics.
func (c *Client) Metrics(ctx context.Context) (string, error) {
	body, code, err := c.do(ctx, "/metrics")
	if err != nil {
		return "", err
	}
	if code < 200 || code >= 300 {
		return "", fmt.Errorf("HTTP %d from /metrics", code)
	}
	return string(body), nil
}
