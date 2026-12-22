package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	mcpServerName    = "kubeocto-mcp"
	mcpServerVersion = "0.4.0"
)

// MCPServer serves KubeOcto's Streamable HTTP Model Context Protocol endpoint (/mcp)
// on a dedicated cluster-internal bind address (e.g. :8095) intended to sit behind
// an authenticating MCP gateway such as AgentGateway.
type MCPServer struct {
	Addr   string
	Server *Server
}

// NeedLeaderElection returns false so /mcp stays reachable on every replica.
func (m *MCPServer) NeedLeaderElection() bool { return false }

// Start runs the Streamable HTTP MCP server until ctx is cancelled.
func (m *MCPServer) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("mcp")
	srv := &http.Server{
		Addr:              m.Addr,
		Handler:           m.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting KubeOcto Streamable HTTP MCP server", "addr", m.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	}
}

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string       `json:"jsonrpc"`
	ID      any          `json:"id,omitempty"`
	Result  any          `json:"result,omitempty"`
	Error   *mcpRPCError `json:"error,omitempty"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Handler returns the HTTP handler for the Streamable HTTP MCP endpoint.
func (m *MCPServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", m.handleMCP)
	mux.HandleFunc("/mcp/", m.handleMCP)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "server": mcpServerName, "version": mcpServerVersion})
	})
	return mux
}

func (m *MCPServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// Stateless Streamable HTTP server: no server-initiated SSE stream.
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "GET SSE stream not supported; use POST /mcp", http.StatusMethodNotAllowed)
		return
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK)
		return
	case http.MethodPost:
		// Handled below.
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			Error:   &mcpRPCError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			Error:   &mcpRPCError{Code: -32700, Message: "empty request body"},
		})
		return
	}

	// Support single JSON-RPC object or batch array.
	if trimmed[0] == '[' {
		var reqs []mcpRPCRequest
		if err := json.Unmarshal(trimmed, &reqs); err != nil {
			writeJSON(w, http.StatusBadRequest, mcpRPCResponse{
				JSONRPC: "2.0",
				Error:   &mcpRPCError{Code: -32700, Message: "invalid JSON-RPC batch: " + err.Error()},
			})
			return
		}
		var resps []mcpRPCResponse
		for _, req := range reqs {
			if resp := m.dispatch(r.Context(), req); resp != nil {
				resps = append(resps, *resp)
			}
		}
		if len(resps) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, resps)
		return
	}

	var req mcpRPCRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, mcpRPCResponse{
			JSONRPC: "2.0",
			Error:   &mcpRPCError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}
	resp := m.dispatch(r.Context(), req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (m *MCPServer) dispatch(ctx context.Context, req mcpRPCRequest) *mcpRPCResponse {
	if req.Method == "notifications/initialized" || req.Method == "notifications/cancelled" || (req.ID == nil && strings.HasPrefix(req.Method, "notifications/")) {
		return nil
	}
	switch req.Method {
	case "initialize":
		proto := "2025-03-26"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			proto = strings.TrimSpace(p.ProtocolVersion)
		}
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": mcpServerName, "version": mcpServerVersion},
			},
		}
	case "ping":
		return &mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": mcpToolCatalog()},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &mcpRPCError{Code: -32602, Message: "invalid tools/call params: " + err.Error()},
			}
		}
		res, err := m.callTool(ctx, p.Name, p.Arguments)
		if err != nil {
			return &mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
					"isError": true,
				},
			}
		}
		var text string
		if s, ok := res.(string); ok {
			text = s
		} else {
			out, _ := json.MarshalIndent(res, "", "  ")
			text = string(out)
		}
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		}
	default:
		if req.ID == nil {
			return nil
		}
		return &mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcpRPCError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func mcpToolCatalog() []mcpToolDef {
	emptyObj := map[string]any{"type": "object", "properties": map[string]any{}}
	return []mcpToolDef{
		{
			Name:        "get_fleet_status",
			Description: "Get KubeOcto cluster health, registered ModelServers, deployed Models, and S3/COSI artifact configuration.",
			InputSchema: emptyObj,
		},
		{
			Name:        "list_servers",
			Description: "List all registered ModelServer hosts (Apple Silicon oMLX, TensorFold, and Kubernetes GPU nodes).",
			InputSchema: emptyObj,
		},
		{
			Name:        "list_models",
			Description: "List all deployed Model CRs across the fleet.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"namespace": map[string]any{"type": "string", "description": "Optional Kubernetes namespace filter."},
				},
			},
		},
		{
			Name:        "get_telemetry",
			Description: "Get live GPU/unified memory and model KV-cache telemetry snapshot across the fleet.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"namespace": map[string]any{"type": "string", "description": "Optional Kubernetes namespace filter."},
				},
			},
		},
		{
			Name:        "recommend_placement",
			Description: "Run KubeOcto Capacity Planner to estimate weights + KV cache GiB from Hugging Face config.json and rank best-fit ModelServers.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"source"},
				"properties": map[string]any{
					"source":            map[string]any{"type": "string", "description": "Hugging Face repo ID (e.g. Qwen/Qwen4-35B-A3B-FP8)."},
					"engine":            map[string]any{"type": "string", "description": "Target engine: auto | vllm | sglang | tensorfold | nim | omlx."},
					"quantization":      map[string]any{"type": "string", "description": "Optional quantization override: auto | bf16 | fp8 | int4."},
					"maxModelLen":       map[string]any{"type": "integer", "description": "Target context length (default 8192)."},
					"targetConcurrency": map[string]any{"type": "integer", "description": "Target concurrent sequences (default 4)."},
					"kvCacheDtype":      map[string]any{"type": "string", "description": "KV cache dtype: auto | bf16 | fp8."},
				},
			},
		},
		{
			Name:        "smoke_test_model",
			Description: "Run an on-demand live smoke test against a deployed Model CR.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"namespace", "name"},
				"properties": map[string]any{
					"namespace": map[string]any{"type": "string", "description": "Kubernetes namespace of the Model CR."},
					"name":      map[string]any{"type": "string", "description": "Model CR name."},
				},
			},
		},
		{
			Name:        "list_benchmarks",
			Description: "List ModelBenchmark runs including performance, KV-cache, workload SLO goodput, quality scores, and S3/COSI report/telemetry URIs.",
			InputSchema: emptyObj,
		},
		{
			Name:        "run_benchmark",
			Description: "Trigger a new ModelBenchmark run against a deployed Model.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"modelRef"},
				"properties": map[string]any{
					"namespace": map[string]any{"type": "string", "description": "Namespace (default: thor-models)."},
					"modelRef":  map[string]any{"type": "string", "description": "Target Model CR name."},
					"suite":     map[string]any{"type": "string", "description": "Suite preset: quick | perf | standard | deep | kv-cache | workload | field-report."},
					"serverRef": map[string]any{"type": "string", "description": "Optional ModelServer pin."},
					"tag":       map[string]any{"type": "string", "description": "Optional run tag."},
				},
			},
		},
		{
			Name:        "list_optimizations",
			Description: "List ModelOptimization parameter sweeps and their Pareto-optimal trial results.",
			InputSchema: emptyObj,
		},
		{
			Name:        "list_endpoints",
			Description: "List declarative ModelEndpoint routing configurations (LiteLLM ConfigMaps & Gateway API HTTPRoutes).",
			InputSchema: emptyObj,
		},
		{
			Name:        "get_catalog_templates",
			Description: "List curated one-click KubeOcto deployment templates (vLLM, SGLang, TensorFold, NIM, oMLX).",
			InputSchema: emptyObj,
		},
		{
			Name:        "get_kserve_status",
			Description: "Check whether KServe CRDs (InferenceService, LLMInferenceService, LocalModelCache) are installed on the cluster.",
			InputSchema: emptyObj,
		},
		{
			Name:        "list_kserve_runtimes",
			Description: "List KServe ClusterServingRuntimes and namespace ServingRuntimes available for KServe-backed Models.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"namespace": map[string]any{"type": "string", "description": "Optional namespace to also include namespace-scoped ServingRuntimes."},
				},
			},
		},
		{
			Name:        "export_model_k8s",
			Description: "Export one or more KubeOcto Models as standalone standard Kubernetes PersistentVolumeClaim + Deployment + Service YAML (or KServe InferenceService/LLMInferenceService YAML with format=kserve).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"namespace":       map[string]any{"type": "string", "description": "Model namespace when exporting a single Model or filtering bulk export."},
					"name":            map[string]any{"type": "string", "description": "Single Model CR name when exporting one cluster Model."},
					"models":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of 'namespace/name' refs for multi-model bulk export."},
					"all":             map[string]any{"type": "boolean", "description": "If true, export all Kubernetes-backed Models in the cluster."},
					"yaml":            map[string]any{"type": "string", "description": "Optional raw KubeOcto YAML to convert without fetching from the cluster."},
					"format":          map[string]any{"type": "string", "description": "Export format: 'k8s' (default) or 'kserve'."},
					"portable":        map[string]any{"type": "boolean", "description": "Strip node hostname pinning and emit a single portable Deployment per Model."},
					"includePVCs":     map[string]any{"type": "boolean", "description": "Include PersistentVolumeClaim manifests (default: true)."},
					"includeService":  map[string]any{"type": "boolean", "description": "Include v1 Service manifests (default: true)."},
					"includeKVPVC":    map[string]any{"type": "boolean", "description": "Include KV-offload PVC manifests (default: true)."},
					"targetNamespace": map[string]any{"type": "string", "description": "Optional namespace override for all exported resources."},
				},
			},
		},
	}
}

func (m *MCPServer) invokeInternal(ctx context.Context, method, path, contentType string, body []byte) (int, []byte) {
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr).WithContext(ctx)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json, text/yaml, text/plain, */*")
	rec := httptest.NewRecorder()
	m.Server.internalMux().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (m *MCPServer) doInternalJSON(ctx context.Context, method, path string, payload any) (json.RawMessage, error) {
	var body []byte
	var ct string
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = b
		ct = "application/json"
	}
	code, raw := m.invokeInternal(ctx, method, path, ct, body)
	if code >= 400 {
		return nil, fmt.Errorf("HTTP %d from %s %s: %s", code, method, path, strings.TrimSpace(string(raw)))
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(raw), nil
}

func (m *MCPServer) doInternalText(ctx context.Context, method, path, contentType string, body []byte) (string, error) {
	code, raw := m.invokeInternal(ctx, method, path, contentType, body)
	if code >= 400 {
		return "", fmt.Errorf("HTTP %d from %s %s: %s", code, method, path, strings.TrimSpace(string(raw)))
	}
	return string(raw), nil
}

func mcpStrArg(args map[string]any, k, def string) string {
	if args == nil {
		return def
	}
	if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (m *MCPServer) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	switch name {
	case "get_fleet_status":
		health, err := m.doInternalJSON(ctx, http.MethodGet, "/api/v1/health", nil)
		if err != nil {
			return nil, err
		}
		srvs, _ := m.doInternalJSON(ctx, http.MethodGet, "/api/v1/servers", nil)
		mdls, _ := m.doInternalJSON(ctx, http.MethodGet, "/api/v1/models", nil)
		arts, _ := m.doInternalJSON(ctx, http.MethodGet, "/api/v1/artifacts/config", nil)
		return map[string]any{"health": health, "servers": srvs, "models": mdls, "artifacts": arts}, nil
	case "list_servers":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/servers", nil)
	case "list_models":
		path := "/api/v1/models"
		if ns := mcpStrArg(args, "namespace", ""); ns != "" {
			path += "?namespace=" + url.QueryEscape(ns)
		}
		return m.doInternalJSON(ctx, http.MethodGet, path, nil)
	case "get_telemetry":
		path := "/api/v1/telemetry"
		if ns := mcpStrArg(args, "namespace", ""); ns != "" {
			path += "?namespace=" + url.QueryEscape(ns)
		}
		return m.doInternalJSON(ctx, http.MethodGet, path, nil)
	case "recommend_placement":
		return m.doInternalJSON(ctx, http.MethodPost, "/api/v1/placement/recommend", args)
	case "smoke_test_model":
		ns := mcpStrArg(args, "namespace", "")
		mdl := mcpStrArg(args, "name", "")
		if ns == "" || mdl == "" {
			return nil, errors.New("namespace and name are required")
		}
		return m.doInternalJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/models/%s/%s/smoke", url.PathEscape(ns), url.PathEscape(mdl)), nil)
	case "list_benchmarks":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/benchmarks", nil)
	case "run_benchmark":
		payload := map[string]any{
			"namespace": mcpStrArg(args, "namespace", "thor-models"),
			"modelRef":  mcpStrArg(args, "modelRef", ""),
			"suite":     mcpStrArg(args, "suite", "quick"),
			"serverRef": mcpStrArg(args, "serverRef", ""),
			"tag":       mcpStrArg(args, "tag", ""),
		}
		return m.doInternalJSON(ctx, http.MethodPost, "/api/v1/benchmarks", payload)
	case "list_optimizations":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/optimizations", nil)
	case "list_endpoints":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/endpoints", nil)
	case "get_catalog_templates":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/catalog/templates", nil)
	case "get_kserve_status":
		return m.doInternalJSON(ctx, http.MethodGet, "/api/v1/kserve/status", nil)
	case "list_kserve_runtimes":
		path := "/api/v1/kserve/runtimes"
		if ns := mcpStrArg(args, "namespace", ""); ns != "" {
			path += "?namespace=" + url.QueryEscape(ns)
		}
		return m.doInternalJSON(ctx, http.MethodGet, path, nil)
	case "export_model_k8s":
		return m.toolExportModelK8s(ctx, args)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (m *MCPServer) toolExportModelK8s(ctx context.Context, args map[string]any) (any, error) {
	q := url.Values{}
	for _, key := range []string{"portable", "includePVCs", "includeService", "includeKVPVC"} {
		if b, ok := args[key].(bool); ok {
			if b {
				q.Set(key, "true")
			} else {
				q.Set(key, "false")
			}
		}
	}
	if tns := mcpStrArg(args, "targetNamespace", ""); tns != "" {
		q.Set("targetNamespace", tns)
	}
	if fmtVal := mcpStrArg(args, "format", ""); fmtVal != "" {
		q.Set("format", fmtVal)
	}
	qs := ""
	if encoded := q.Encode(); encoded != "" {
		qs = "?" + encoded
	}

	if rawYAML := mcpStrArg(args, "yaml", ""); rawYAML != "" {
		return m.doInternalText(ctx, http.MethodPost, "/api/v1/models/export-k8s"+qs, "text/yaml", []byte(rawYAML))
	}

	var multiRefs []string
	if rawModels, ok := args["models"].([]any); ok {
		for _, item := range rawModels {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				multiRefs = append(multiRefs, strings.TrimSpace(s))
			}
		}
	}
	exportAll, _ := args["all"].(bool)
	if len(multiRefs) > 0 || exportAll {
		if len(multiRefs) > 0 {
			q.Set("models", strings.Join(multiRefs, ","))
		}
		if ns := mcpStrArg(args, "namespace", ""); ns != "" {
			q.Set("namespace", ns)
		}
		qs = ""
		if encoded := q.Encode(); encoded != "" {
			qs = "?" + encoded
		}
		return m.doInternalText(ctx, http.MethodGet, "/api/v1/models/export-k8s"+qs, "", nil)
	}
	modelName := mcpStrArg(args, "name", "")
	if modelName == "" {
		return nil, errors.New("provide name, models[], all=true, or yaml")
	}
	ns := mcpStrArg(args, "namespace", "thor-models")
	return m.doInternalText(ctx, http.MethodGet, fmt.Sprintf("/api/v1/models/%s/%s/export-k8s%s", url.PathEscape(ns), url.PathEscape(modelName), qs), "", nil)
}
