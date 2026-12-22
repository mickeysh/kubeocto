package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	mcpProtocolVersion = "2024-11-05"
	mcpServerName      = "kubeocto-mcp"
	mcpServerVersion   = "0.4.0"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type mcpClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newMCPClient(baseURL, token string) *mcpClient {
	return &mcpClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *mcpClient) doJSON(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d from %s %s: %s", resp.StatusCode, method, path, strings.TrimSpace(string(raw)))
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(raw), nil
}

func (c *mcpClient) doText(ctx context.Context, method, path, contentType string, body []byte) (string, error) {
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/yaml, text/plain, */*")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP %d from %s %s: %s", resp.StatusCode, method, path, strings.TrimSpace(string(raw)))
	}
	return string(raw), nil
}

func toolCatalog() []mcpTool {
	emptyObj := map[string]any{"type": "object", "properties": map[string]any{}}
	return []mcpTool{
		{
			Name:        "get_fleet_status",
			Description: "Get KubeOcto cluster health, registered ModelServers, deployed Models, and S3/COSI artifact configuration.",
			InputSchema: emptyObj,
		},
		{
			Name:        "list_servers",
			Description: "List all registered ModelServer hosts (Apple Silicon oMLX and Kubernetes GPU nodes).",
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
					"namespace": map[string]any{"type": "string", "description": "Namespace (default: default)."},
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
			Description: "List curated one-click KubeOcto deployment templates (vLLM, SGLang, NIM, oMLX).",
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
			Description: "Export one or more KubeOcto Models (from the cluster by namespace+name, models[], all=true, or from raw multi-doc KubeOcto YAML) as standalone standard Kubernetes PersistentVolumeClaim + Deployment + Service YAML (or KServe InferenceService/LLMInferenceService YAML with format=kserve).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"namespace":       map[string]any{"type": "string", "description": "Model namespace when exporting a single Model or filtering bulk export (default: default for single model)."},
					"name":            map[string]any{"type": "string", "description": "Single Model CR name when exporting one cluster Model."},
					"models":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of 'namespace/name' (or 'name') refs for multi-model bulk export with deduplicated PVCs."},
					"all":             map[string]any{"type": "boolean", "description": "If true, export all Kubernetes-backed Models in the cluster (optionally filtered by namespace)."},
					"yaml":            map[string]any{"type": "string", "description": "Optional raw KubeOcto YAML (single- or multi-doc with one or more Models) to convert without fetching from the cluster."},
					"format":          map[string]any{"type": "string", "description": "Export format: 'k8s' (default) or 'kserve'."},
					"portable":        map[string]any{"type": "boolean", "description": "If true, strip node hostname pinning (kubernetes.io/hostname) and emit a single portable Deployment per Model."},
					"includePVCs":     map[string]any{"type": "boolean", "description": "Include connected PersistentVolumeClaim manifests (cache, volume, and KV-offload PVCs; default: true)."},
					"includeService":  map[string]any{"type": "boolean", "description": "Include standard v1 Service manifests (default: true)."},
					"includeKVPVC":    map[string]any{"type": "boolean", "description": "Include KV-offload PersistentVolumeClaim manifest(s) when kvOffload.enabled is true (default: true)."},
					"targetNamespace": map[string]any{"type": "string", "description": "Optional namespace override for all exported Kubernetes resources."},
				},
			},
		},
	}
}

func strArg(args map[string]any, k, def string) string {
	if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (c *mcpClient) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	switch name {
	case "get_fleet_status":
		return c.toolFleetStatus(ctx)
	case "list_servers":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/servers", nil)
	case "list_models":
		path := "/api/v1/models"
		if ns := strArg(args, "namespace", ""); ns != "" {
			path += "?namespace=" + ns
		}
		return c.doJSON(ctx, http.MethodGet, path, nil)
	case "recommend_placement":
		return c.doJSON(ctx, http.MethodPost, "/api/v1/placement/recommend", args)
	case "list_benchmarks":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/benchmarks", nil)
	case "run_benchmark":
		payload := map[string]any{
			"namespace": strArg(args, "namespace", "default"),
			"modelRef":  strArg(args, "modelRef", ""),
			"suite":     strArg(args, "suite", "quick"),
			"serverRef": strArg(args, "serverRef", ""),
			"tag":       strArg(args, "tag", ""),
		}
		return c.doJSON(ctx, http.MethodPost, "/api/v1/benchmarks", payload)
	case "list_optimizations":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/optimizations", nil)
	case "list_endpoints":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/endpoints", nil)
	case "get_catalog_templates":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/catalog/templates", nil)
	case "get_kserve_status":
		return c.doJSON(ctx, http.MethodGet, "/api/v1/kserve/status", nil)
	case "list_kserve_runtimes":
		path := "/api/v1/kserve/runtimes"
		if ns := strArg(args, "namespace", ""); ns != "" {
			path += "?namespace=" + url.QueryEscape(ns)
		}
		return c.doJSON(ctx, http.MethodGet, path, nil)
	case "export_model_k8s":
		return c.toolExportModelK8s(ctx, args)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (c *mcpClient) toolFleetStatus(ctx context.Context) (any, error) {
	health, err := c.doJSON(ctx, http.MethodGet, "/api/v1/health", nil)
	if err != nil {
		return nil, err
	}
	srvs, _ := c.doJSON(ctx, http.MethodGet, "/api/v1/servers", nil)
	mdls, _ := c.doJSON(ctx, http.MethodGet, "/api/v1/models", nil)
	arts, _ := c.doJSON(ctx, http.MethodGet, "/api/v1/artifacts/config", nil)
	return map[string]any{"health": health, "servers": srvs, "models": mdls, "artifacts": arts}, nil
}

func (c *mcpClient) toolExportModelK8s(ctx context.Context, args map[string]any) (any, error) {
	q := buildExportQueryParams(args)
	if rawYAML := strArg(args, "yaml", ""); rawYAML != "" {
		return c.doText(ctx, http.MethodPost, "/api/v1/models/export-k8s"+encodeQuery(q), "text/yaml", []byte(rawYAML))
	}
	multiRefs := extractStringSliceArg(args, "models")
	exportAll, _ := args["all"].(bool)
	if len(multiRefs) > 0 || exportAll {
		if len(multiRefs) > 0 {
			q.Set("models", strings.Join(multiRefs, ","))
		}
		if ns := strArg(args, "namespace", ""); ns != "" {
			q.Set("namespace", ns)
		}
		return c.doText(ctx, http.MethodGet, "/api/v1/models/export-k8s"+encodeQuery(q), "", nil)
	}
	modelName := strArg(args, "name", "")
	if modelName == "" {
		return nil, fmt.Errorf("specify 'name' (single model), 'models' / 'all: true' (multi-model), or 'yaml' (raw KubeOcto YAML)")
	}
	ns := strArg(args, "namespace", "default")
	path := fmt.Sprintf("/api/v1/models/%s/%s/export-k8s%s", url.PathEscape(ns), url.PathEscape(modelName), encodeQuery(q))
	return c.doText(ctx, http.MethodGet, path, "", nil)
}

func buildExportQueryParams(args map[string]any) url.Values {
	q := url.Values{}
	if f := strArg(args, "format", ""); f != "" {
		q.Set("format", f)
	}
	if v, ok := args["portable"].(bool); ok && v {
		q.Set("portable", "true")
	}
	if v, ok := args["includeService"].(bool); ok && !v {
		q.Set("service", "false")
	}
	if v, ok := args["includePVCs"].(bool); ok && !v {
		q.Set("pvc", "false")
	}
	if v, ok := args["includeKVPVC"].(bool); ok && !v {
		q.Set("kvPvc", "false")
	}
	if tns := strArg(args, "targetNamespace", ""); tns != "" {
		q.Set("targetNamespace", tns)
	}
	return q
}

func extractStringSliceArg(args map[string]any, key string) []string {
	rawList, ok := args[key].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range rawList {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func encodeQuery(q url.Values) string {
	if enc := q.Encode(); enc != "" {
		return "?" + enc
	}
	return ""
}

func (c *mcpClient) handleRPC(ctx context.Context, req rpcRequest) *rpcResponse {
	// Notifications have no ID and expect no response.
	if req.Method == "notifications/initialized" || (req.ID == nil && strings.HasPrefix(req.Method, "notifications/")) {
		return nil
	}

	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": mcpServerName, "version": mcpServerVersion},
			},
		}
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolCatalog()},
		}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		res, err := c.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		var text string
		if s, ok := res.(string); ok {
			text = s
		} else {
			pretty, _ := json.MarshalIndent(res, "", "  ")
			text = string(pretty)
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		}
	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func main() {
	var baseURL string
	var token string
	var httpAddr string

	defaultURL := os.Getenv("KUBEOCTO_URL")
	if defaultURL == "" {
		defaultURL = "http://127.0.0.1:8090"
	}
	flag.StringVar(&baseURL, "kubeocto-url", defaultURL, "KubeOcto REST API base URL (env: KUBEOCTO_URL).")
	flag.StringVar(&token, "token", os.Getenv("KUBEOCTO_TOKEN"), "Optional Bearer token for KubeOcto API (env: KUBEOCTO_TOKEN).")
	flag.StringVar(&httpAddr, "http", "", "Optional HTTP bind address (e.g. :8095) instead of stdio transport.")
	flag.Parse()

	cli := newMCPClient(baseURL, token)

	if strings.TrimSpace(httpAddr) != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid JSON-RPC", http.StatusBadRequest)
				return
			}
			resp := cli.handleRPC(r.Context(), req)
			if resp == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		})
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
		})
		fmt.Fprintf(os.Stderr, "kubeocto-mcp listening on %s (backend=%s)\n", httpAddr, cli.baseURL)
		srv := &http.Server{Addr: httpAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		if err := srv.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "mcp http error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Default stdio JSON-RPC loop
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(&rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if resp := cli.handleRPC(context.Background(), req); resp != nil {
			_ = enc.Encode(resp)
		}
	}
}
