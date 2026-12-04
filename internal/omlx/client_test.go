package omlx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClientAuthAndModelLifecycle(t *testing.T) {
	var logins atomic.Int32
	var loaded atomic.Bool
	var lastSettings map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/login":
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "omlx_session", Value: "tok123", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/admin/api/models":
			c, err := r.Cookie("omlx_session")
			if err != nil || c.Value != "tok123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{
						"id":                       "Qwen3-8B-4bit",
						"loaded":                   loaded.Load(),
						"pinned":                   false,
						"estimated_size_formatted": "4.8 GB",
						"model_type":               "llm",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/load":
			loaded.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"loaded"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/unload":
			loaded.Store(false)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"unloaded"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/settings":
			_ = json.NewDecoder(r.Body).Decode(&lastSettings)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"updated"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/hf/download":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"task_id":"task-42"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/admin/api/hf/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{
					{"task_id": "task-42", "repo_id": "mlx-community/Qwen3-8B-4bit", "status": "downloading", "progress": 55.5},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	cli := NewClient(srv.URL, "secret-key")

	if err := cli.Health(ctx); err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	models, err := cli.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 1 || models[0].ID != "Qwen3-8B-4bit" || models[0].Loaded {
		t.Fatalf("unexpected models: %+v", models)
	}
	if logins.Load() != 1 {
		t.Fatalf("expected 1 login, got %d", logins.Load())
	}

	if err := cli.UpdateModelSettings(ctx, "Qwen3-8B-4bit", map[string]any{"pinned": true}); err != nil {
		t.Fatalf("UpdateModelSettings failed: %v", err)
	}
	if lastSettings["pinned"] != true {
		t.Fatalf("expected pinned=true, got %+v", lastSettings)
	}

	if err := cli.LoadModel(ctx, "Qwen3-8B-4bit"); err != nil {
		t.Fatalf("LoadModel failed: %v", err)
	}
	models, _ = cli.ListModels(ctx)
	if !models[0].Loaded {
		t.Fatalf("expected model loaded")
	}

	if err := cli.UnloadModel(ctx, "Qwen3-8B-4bit"); err != nil {
		t.Fatalf("UnloadModel failed: %v", err)
	}
	models, _ = cli.ListModels(ctx)
	if models[0].Loaded {
		t.Fatalf("expected model unloaded")
	}

	taskID, err := cli.StartHFDownload(ctx, "mlx-community/Qwen3-8B-4bit", "")
	if err != nil || taskID != "task-42" {
		t.Fatalf("StartHFDownload got (%q, %v)", taskID, err)
	}
	tasks, err := cli.ListHFTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Progress != 55.5 {
		t.Fatalf("ListHFTasks got (%+v, %v)", tasks, err)
	}
}
