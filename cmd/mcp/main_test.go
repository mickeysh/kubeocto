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
	if !strings.Contains(string(rawList), "recommend_placement") || !strings.Contains(string(rawList), "get_fleet_status") {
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
}
