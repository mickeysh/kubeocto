package omlx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client communicates with an oMLX server's public and /admin/api endpoints.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client

	mu       sync.Mutex
	loggedIn bool
}

// Model represents an entry returned by GET /admin/api/models.
type Model struct {
	ID                     string `json:"id"`
	DisplayName            string `json:"display_name"`
	ModelPath              string `json:"model_path"`
	Loaded                 bool   `json:"loaded"`
	IsLoading              bool   `json:"is_loading"`
	Pinned                 bool   `json:"pinned"`
	EstimatedSize          int64  `json:"estimated_size"`
	EstimatedSizeFormatted string `json:"estimated_size_formatted"`
	ActualSize             int64  `json:"actual_size"`
	ActualSizeFormatted    string `json:"actual_size_formatted"`
	ModelType              string `json:"model_type"`
	EngineType             string `json:"engine_type"`
	SourceRepoID           string `json:"source_repo_id"`
}

// DisplaySize returns the best human-readable size string for the model.
func (m Model) DisplaySize() string {
	if m.ActualSizeFormatted != "" {
		return m.ActualSizeFormatted
	}
	return m.EstimatedSizeFormatted
}

// HFTask represents an entry returned by GET /admin/api/hf/tasks.
type HFTask struct {
	TaskID         string  `json:"task_id"`
	RepoID         string  `json:"repo_id"`
	Status         string  `json:"status"`
	Progress       float64 `json:"progress"`
	TotalSize      int64   `json:"total_size"`
	DownloadedSize int64   `json:"downloaded_size"`
	Error          string  `json:"error"`
}

// ServerInfo represents GET /admin/api/server-info.
type ServerInfo struct {
	Version string `json:"version"`
}

// APIError is returned when oMLX responds with a non-2xx HTTP status.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("omlx %s %s: HTTP %d: %s", e.Method, e.Path, e.StatusCode, e.Body)
}

// NewClient creates a new oMLX HTTP client with a cookie jar for admin session auth.
func NewClient(baseURL, apiKey string) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		httpClient: &http.Client{
			Jar:     jar,
			Timeout: 60 * time.Second,
		},
	}
}

// Login authenticates against POST /admin/api/login and stores the session cookie.
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	if c.apiKey == "" {
		c.loggedIn = true
		return nil
	}
	payload := map[string]any{"api_key": c.apiKey, "remember": true}
	if err := c.doRaw(ctx, http.MethodPost, "/admin/api/login", payload, nil, 15*time.Second); err != nil {
		return fmt.Errorf("admin login: %w", err)
	}
	c.loggedIn = true
	return nil
}

func (c *Client) ensureLoggedIn(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return nil
	}
	return c.loginLocked(ctx)
}

func (c *Client) doAdmin(ctx context.Context, method, path string, body any, out any, timeout time.Duration) error {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return err
	}
	err := c.doRaw(ctx, method, path, body, out, timeout)
	if err != nil {
		if apiErr, ok := err.(*APIError); ok && apiErr.StatusCode == http.StatusUnauthorized && c.apiKey != "" {
			c.mu.Lock()
			c.loggedIn = false
			loginErr := c.loginLocked(ctx)
			c.mu.Unlock()
			if loginErr != nil {
				return loginErr
			}
			return c.doRaw(ctx, method, path, body, out, timeout)
		}
		return err
	}
	return nil
}

func (c *Client) doRaw(ctx context.Context, method, path string, body any, out any, timeout time.Duration) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return &APIError{
			Method:     method,
			Path:       path,
			StatusCode: resp.StatusCode,
			Body:       msg,
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

// Health checks GET /health.
func (c *Client) Health(ctx context.Context) error {
	return c.doRaw(ctx, http.MethodGet, "/health", nil, nil, 10*time.Second)
}

// GetServerInfo fetches GET /admin/api/server-info.
func (c *Client) GetServerInfo(ctx context.Context) (ServerInfo, error) {
	var info ServerInfo
	err := c.doAdmin(ctx, http.MethodGet, "/admin/api/server-info", nil, &info, 15*time.Second)
	return info, err
}

// ListModels fetches GET /admin/api/models.
func (c *Client) ListModels(ctx context.Context) ([]Model, error) {
	var resp struct {
		Models []Model `json:"models"`
	}
	if err := c.doAdmin(ctx, http.MethodGet, "/admin/api/models", nil, &resp, 20*time.Second); err != nil {
		return nil, err
	}
	return resp.Models, nil
}

// LoadModel calls POST /admin/api/models/{model_id}/load.
func (c *Client) LoadModel(ctx context.Context, modelID string) error {
	path := fmt.Sprintf("/admin/api/models/%s/load", url.PathEscape(modelID))
	return c.doAdmin(ctx, http.MethodPost, path, map[string]any{}, nil, 10*time.Minute)
}

// UnloadModel calls POST /admin/api/models/{model_id}/unload.
func (c *Client) UnloadModel(ctx context.Context, modelID string) error {
	path := fmt.Sprintf("/admin/api/models/%s/unload", url.PathEscape(modelID))
	return c.doAdmin(ctx, http.MethodPost, path, map[string]any{}, nil, 2*time.Minute)
}

// UpdateModelSettings calls PUT /admin/api/models/{model_id}/settings.
func (c *Client) UpdateModelSettings(ctx context.Context, modelID string, settings map[string]any) error {
	if len(settings) == 0 {
		return nil
	}
	path := fmt.Sprintf("/admin/api/models/%s/settings", url.PathEscape(modelID))
	return c.doAdmin(ctx, http.MethodPut, path, settings, nil, 30*time.Second)
}

// StartHFDownload calls POST /admin/api/hf/download.
func (c *Client) StartHFDownload(ctx context.Context, repoID, hfToken string) (string, error) {
	payload := map[string]any{
		"repo_id":  repoID,
		"hf_token": hfToken,
	}
	var resp struct {
		TaskID string `json:"task_id"`
	}
	if err := c.doAdmin(ctx, http.MethodPost, "/admin/api/hf/download", payload, &resp, 30*time.Second); err != nil {
		return "", err
	}
	return resp.TaskID, nil
}

// ListHFTasks calls GET /admin/api/hf/tasks.
func (c *Client) ListHFTasks(ctx context.Context) ([]HFTask, error) {
	var resp struct {
		Tasks []HFTask `json:"tasks"`
	}
	if err := c.doAdmin(ctx, http.MethodGet, "/admin/api/hf/tasks", nil, &resp, 20*time.Second); err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

// DeleteHFModel calls DELETE /admin/api/hf/models/{model_name}.
func (c *Client) DeleteHFModel(ctx context.Context, modelName string) error {
	path := fmt.Sprintf("/admin/api/hf/models/%s", url.PathEscape(modelName))
	return c.doAdmin(ctx, http.MethodDelete, path, nil, nil, 60*time.Second)
}

// Reload calls POST /admin/api/reload.
func (c *Client) Reload(ctx context.Context) error {
	return c.doAdmin(ctx, http.MethodPost, "/admin/api/reload", map[string]any{}, nil, 30*time.Second)
}

// UpdateGlobalSettings calls POST /admin/api/global-settings.
func (c *Client) UpdateGlobalSettings(ctx context.Context, settings map[string]any) error {
	if len(settings) == 0 {
		return nil
	}
	return c.doAdmin(ctx, http.MethodPost, "/admin/api/global-settings", settings, nil, 30*time.Second)
}
