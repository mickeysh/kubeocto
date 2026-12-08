package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPInitializeListAndCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"v0.3.6"}`))
		case "/api/v1/servers":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"gpu-1"}}]}`))
		case "/api/v1/models":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v1/artifacts/config":
			_, _ = w.Write([]byte(`{"configured":true,"mode":"cosi"}`))
		case "/api/v1/placement/recommend":
			_, _ = w.Write([]byte(`{"bestServer":"gpu-1","footprint":{"totalRequiredGiB":24.5}}`))
		case "/api/v1/models/models/qwen-test/export-k8s":
			w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
			_, _ = w.Write([]byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: qwen-test\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: qwen-test\n"))
		case "/api/v1/models/export-k8s":
			w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: shared-pvc\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: qwen-test\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: gemma-test\n"))
			} else {
				_, _ = w.Write([]byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: raw-model\n"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := newMCPClient(srv.URL, "")
	ctx := context.Background()

	// 1. initialize
	initResp := cli.handleRPC(ctx, rpcRequest{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	if initResp == nil || initResp.Error != nil {
		t.Fatalf("initialize failed: %+v", initResp)
	}

	// 2. tools/list
	listResp := cli.handleRPC(ctx, rpcRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	if listResp == nil || listResp.Error != nil {
		t.Fatalf("tools/list failed: %+v", listResp)
	}
	rawList, _ := json.Marshal(listResp.Result)
	if !strings.Contains(string(rawList), "recommend_placement") || !strings.Contains(string(rawList), "get_fleet_status") || !strings.Contains(string(rawList), "export_model_k8s") {
		t.Fatalf("missing expected tools in list: %s", string(rawList))
	}

	// 3. tools/call recommend_placement
	callResp := cli.handleRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		ID:      3,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"recommend_placement","arguments":{"source":"Qwen/Qwen3-8B"}}`),
	})
	if callResp == nil || callResp.Error != nil {
		t.Fatalf("tools/call failed: %+v", callResp)
	}
	rawCall, _ := json.Marshal(callResp.Result)
	if !strings.Contains(string(rawCall), "gpu-1") {
		t.Fatalf("expected gpu-1 in recommend_placement response: %s", string(rawCall))
	}

	// 4. tools/call export_model_k8s (cluster model)
	expResp := cli.handleRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		ID:      4,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"export_model_k8s","arguments":{"namespace":"models","name":"qwen-test","portable":true}}`),
	})
	if expResp == nil || expResp.Error != nil {
		t.Fatalf("export_model_k8s failed: %+v", expResp)
	}
	rawExp, _ := json.Marshal(expResp.Result)
	if !strings.Contains(string(rawExp), "kind: Deployment") || !strings.Contains(string(rawExp), "kind: Service") {
		t.Fatalf("expected Deployment + Service YAML in export_model_k8s response: %s", string(rawExp))
	}

	// 5. tools/call export_model_k8s (raw YAML)
	rawExpResp := cli.handleRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		ID:      5,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"export_model_k8s","arguments":{"yaml":"apiVersion: kubeocto.io/v1alpha1\nkind: Model\nmetadata:\n  name: raw-model\n"}}`),
	})
	if rawExpResp == nil || rawExpResp.Error != nil {
		t.Fatalf("export_model_k8s (raw) failed: %+v", rawExpResp)
	}
	rawExp2, _ := json.Marshal(rawExpResp.Result)
	if !strings.Contains(string(rawExp2), "name: raw-model") {
		t.Fatalf("expected raw-model in export_model_k8s raw response: %s", string(rawExp2))
	}

	// 6. tools/call export_model_k8s (multi-model)
	multiResp := cli.handleRPC(ctx, rpcRequest{
		JSONRPC: "2.0",
		ID:      6,
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"export_model_k8s","arguments":{"models":["models/qwen-test","models/gemma-test"],"portable":true,"includePVCs":true}}`),
	})
	if multiResp == nil || multiResp.Error != nil {
		t.Fatalf("export_model_k8s (multi) failed: %+v", multiResp)
	}
	rawMulti, _ := json.Marshal(multiResp.Result)
	if !strings.Contains(string(rawMulti), "shared-pvc") || !strings.Contains(string(rawMulti), "gemma-test") {
		t.Fatalf("expected shared-pvc and gemma-test in multi-model export response: %s", string(rawMulti))
	}
}
