package tensorfold

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientHealthModelsMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"1.4.2","memory_used_gib":24.5,"memory_total_gib":128}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen4-35b-a3b","owned_by":"tensorfold"}]}`))
		case "/metrics":
			_, _ = w.Write([]byte("tensorfold:kv_cache_usage_perc 0.25\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "secret-key")
	ctx := context.Background()

	info, err := cli.Health(ctx)
	if err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	if info.Version != "1.4.2" || info.DisplayMemory() != "24.5 / 128 GiB" {
		t.Fatalf("unexpected health info: %+v (%q)", info, info.DisplayMemory())
	}

	models, err := cli.ListModels(ctx)
	if err != nil || len(models) != 1 || models[0].ID != "qwen4-35b-a3b" {
		t.Fatalf("unexpected models: %+v err=%v", models, err)
	}

	prom, err := cli.Metrics(ctx)
	if err != nil || prom == "" {
		t.Fatalf("Metrics failed: err=%v body=%q", err, prom)
	}
}
