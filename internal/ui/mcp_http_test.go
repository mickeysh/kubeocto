package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPHTTPServerInitializeListAndCall(t *testing.T) {
	uiSrv := &Server{Version: "v0.3.9"}
	mcpSrv := &MCPServer{Server: uiSrv}
	h := mcpSrv.Handler()

	// 1. initialize
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200", rec.Code)
	}
	var initResp struct {
		Result struct {
			ProtocolVersion string            `json:"protocolVersion"`
			ServerInfo      map[string]string `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if initResp.Result.ProtocolVersion != "2025-03-26" || initResp.Result.ServerInfo["name"] != "kubeocto-mcp" {
		t.Fatalf("unexpected initialize result: %+v", initResp.Result)
	}

	// 2. notifications/initialized -> 202 Accepted
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized status = %d, want 202", rec2.Code)
	}

	// 3. tools/list -> 12 tools
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)))
	if rec3.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d, want 200", rec3.Code)
	}
	var listResp struct {
		Result struct {
			Tools []mcpToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 12 {
		t.Fatalf("tools count = %d, want 12", len(listResp.Result.Tools))
	}

	// 4. tools/call get_telemetry (works with nil Telemetry)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_telemetry","arguments":{}}}`)))
	if rec4.Code != http.StatusOK {
		t.Fatalf("tools/call get_telemetry status = %d, want 200", rec4.Code)
	}
	if !strings.Contains(rec4.Body.String(), `\"servers\"`) {
		t.Fatalf("unexpected get_telemetry response: %s", rec4.Body.String())
	}

	// 5. GET /mcp -> 405, DELETE /mcp -> 200
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp = %d, want 405", recGet.Code)
	}
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, httptest.NewRequest(http.MethodDelete, "/mcp", nil))
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /mcp = %d, want 200", recDel.Code)
	}
}
