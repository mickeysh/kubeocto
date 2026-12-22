package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"sort"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
	"github.com/kubeocto/kubeocto/internal/drivers"
	"github.com/kubeocto/kubeocto/internal/telemetry"
)

//go:embed static
var staticFS embed.FS

// Server serves the embedded KubeOcto Web UI and JSON REST API.
type Server struct {
	Addr         string
	Version      string
	Client       client.Client
	KubeClient   kubernetes.Interface
	Telemetry    *telemetry.Collector
	DefaultS3    artifacts.DefaultS3Options
	AnalyticsURL string
	Auth         AuthConfig
	LDAPAuth     LDAPAuthenticator

	jwtKeyOnce sync.Once
	jwtKey     []byte
	oidcOnce   sync.Once
	oidc       *oidcClient
	muxOnce    sync.Once
	mux        *http.ServeMux
}

// NeedLeaderElection returns false so the UI stays reachable on every replica.
func (s *Server) NeedLeaderElection() bool { return false }

// Start runs the HTTP server until ctx is cancelled (implements manager.Runnable).
func (s *Server) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("ui")
	srv := &http.Server{
		Addr:              s.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting KubeOcto Web UI", "addr", s.Addr)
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

// Handler returns the HTTP handler for both the REST API and embedded static assets.
func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.internalMux())
}

// internalMux returns the underlying REST API and static asset ServeMux without external auth middleware.
func (s *Server) internalMux() *http.ServeMux {
	s.muxOnce.Do(func() {
		s.mux = s.buildMux()
	})
	return s.mux
}

func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/drivers", s.handleListDrivers)
	mux.HandleFunc("GET /api/v1/artifacts/config", s.handleArtifactsConfig)
	mux.HandleFunc("GET /api/v1/analytics/status", s.handleAnalyticsStatus)
	mux.HandleFunc("POST /api/v1/analytics/query", s.handleAnalyticsQuery)
	mux.HandleFunc("POST /api/v1/placement/recommend", s.handlePlacementRecommend)
	mux.HandleFunc("GET /api/v1/catalog/templates", s.handleCatalogTemplates)
	mux.HandleFunc("GET /api/v1/catalog/nim-search", s.handleNIMSearch)
	mux.HandleFunc("GET /api/v1/kserve/status", s.handleKServeStatus)
	mux.HandleFunc("GET /api/v1/kserve/runtimes", s.handleKServeRuntimes)
	mux.HandleFunc("GET /api/v1/kserve/unmanaged", s.handleKServeUnmanaged)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("GET /api/v1/auth/oidc/login", s.handleOIDCLogin)
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", s.handleOIDCCallback)
	mux.HandleFunc("GET /api/v1/support-bundle", s.handleSupportBundle)
	mux.HandleFunc("GET /api/v1/namespaces", s.handleNamespaces)
	mux.HandleFunc("GET /api/v1/nodes", s.handleListNodes)
	mux.HandleFunc("GET /api/v1/secrets", s.handleListSecrets)

	mux.HandleFunc("GET /api/v1/servers", s.handleListServers)
	mux.HandleFunc("POST /api/v1/servers", s.handleCreateServer)
	mux.HandleFunc("POST /api/v1/servers/test", s.handleTestServer)
	mux.HandleFunc("PATCH /api/v1/servers/{ns}/{name}", s.handlePatchServer)
	mux.HandleFunc("DELETE /api/v1/servers/{ns}/{name}", s.handleDeleteServer)

	mux.HandleFunc("GET /api/v1/models", s.handleListModels)
	mux.HandleFunc("POST /api/v1/models", s.handleCreateModel)
	mux.HandleFunc("POST /api/v1/models/preview-yaml", s.handlePreviewModelYAML)
	mux.HandleFunc("POST /api/v1/models/parse-yaml", s.handleParseModelYAML)
	mux.HandleFunc("GET /api/v1/models/export-k8s", s.handleExportModelsK8s)
	mux.HandleFunc("POST /api/v1/models/export-k8s", s.handleExportRawModelK8s)
	mux.HandleFunc("POST /api/v1/models/yaml", s.handleCreateModelYAML)
	mux.HandleFunc("POST /api/v1/models/preflight", s.handleModelPreFlight)
	mux.HandleFunc("GET /api/v1/models/{ns}/{name}/yaml", s.handleModelYAML)
	mux.HandleFunc("GET /api/v1/models/{ns}/{name}/export-k8s", s.handleExportModelK8s)
	mux.HandleFunc("PUT /api/v1/models/{ns}/{name}/yaml", s.handlePutModelYAML)
	mux.HandleFunc("PATCH /api/v1/models/{ns}/{name}", s.handlePatchModel)
	mux.HandleFunc("DELETE /api/v1/models/{ns}/{name}", s.handleDeleteModel)
	mux.HandleFunc("POST /api/v1/models/{ns}/{name}/smoke", s.handleSmokeModel)
	mux.HandleFunc("GET /api/v1/models/{ns}/{name}/revisions", s.handleListModelRevisions)
	mux.HandleFunc("POST /api/v1/models/{ns}/{name}/revisions/{rev}/revert", s.handleRevertModelRevision)
	mux.HandleFunc("POST /api/v1/models/{ns}/{name}/chat", s.handleModelChat)
	mux.HandleFunc("GET /api/v1/telemetry", s.handleTelemetry)
	mux.HandleFunc("GET /api/v1/activity", s.handleActivity)
	mux.HandleFunc("GET /api/v1/activity/logs", s.handleActivityLogs)

	mux.HandleFunc("GET /api/v1/jobs", s.handleListJobs)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}/logs", s.handleJobLogs)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/stop", s.handleStopJob)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/retry", s.handleRetryJob)
	mux.HandleFunc("DELETE /api/v1/jobs/{ns}/{name}", s.handleDeleteJob)

	mux.HandleFunc("GET /api/v1/benchmarks", s.handleListBenchmarks)
	mux.HandleFunc("POST /api/v1/benchmarks", s.handleCreateBenchmark)
	mux.HandleFunc("GET /api/v1/benchmarks/{ns}/{name}/report", s.handleBenchmarkReport)
	mux.HandleFunc("DELETE /api/v1/benchmarks/{ns}/{name}", s.handleDeleteBenchmark)

	mux.HandleFunc("GET /api/v1/optimizations", s.handleListOptimizations)
	mux.HandleFunc("POST /api/v1/optimizations", s.handleCreateOptimization)
	mux.HandleFunc("POST /api/v1/optimizations/{ns}/{name}/apply", s.handleApplyOptimization)
	mux.HandleFunc("DELETE /api/v1/optimizations/{ns}/{name}", s.handleDeleteOptimization)

	mux.HandleFunc("GET /api/v1/endpoints", s.handleListEndpoints)
	mux.HandleFunc("POST /api/v1/endpoints", s.handleCreateEndpoint)
	mux.HandleFunc("DELETE /api/v1/endpoints/{ns}/{name}", s.handleDeleteEndpoint)

	mux.HandleFunc("GET /api/v1/storageclasses", s.handleListStorageClasses)
	mux.HandleFunc("GET /api/v1/caches", s.handleListCaches)
	mux.HandleFunc("GET /api/v1/caches/model-repos", s.handleCacheModelRepos)
	mux.HandleFunc("GET /api/v1/caches/hf-search", s.handleHFSearch)
	mux.HandleFunc("POST /api/v1/caches", s.handleCreateCache)
	mux.HandleFunc("PATCH /api/v1/caches/{ns}/{name}", s.handlePatchCache)
	mux.HandleFunc("POST /api/v1/caches/{ns}/{name}/warm", s.handleWarmCache)
	mux.HandleFunc("POST /api/v1/caches/{ns}/{name}/prune", s.handlePruneCache)
	mux.HandleFunc("POST /api/v1/caches/{ns}/{name}/scan", s.handleScanCache)
	mux.HandleFunc("DELETE /api/v1/caches/{ns}/{name}", s.handleDeleteCache)

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("/", http.FileServer(http.FS(sub)))
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	v := s.Version
	if v == "" {
		v = "v0.3.4"
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": v})
}

func (s *Server) handleListDrivers(w http.ResponseWriter, r *http.Request) {
	type driverInfo struct {
		Name         string                     `json:"name"`
		Capabilities drivers.EngineCapabilities `json:"capabilities"`
	}
	all := drivers.All()
	items := make([]driverInfo, 0, len(all))
	for _, d := range all {
		items = append(items, driverInfo{Name: d.Name(), Capabilities: d.Capabilities()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	if s.Telemetry == nil {
		writeJSON(w, http.StatusOK, telemetry.Snapshot{
			Servers: map[string]telemetry.ServerMemory{},
			Models:  map[string]telemetry.ModelSeries{},
		})
		return
	}
	ns := r.URL.Query().Get("namespace")
	writeJSON(w, http.StatusOK, s.Telemetry.Snapshot(ns))
}

func (s *Server) handleNamespaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	nsSet := map[string]struct{}{}

	var srvs v1alpha1.ModelServerList
	if err := s.Client.List(ctx, &srvs); err == nil {
		for _, item := range srvs.Items {
			nsSet[item.Namespace] = struct{}{}
		}
	}
	var mdls v1alpha1.ModelList
	if err := s.Client.List(ctx, &mdls); err == nil {
		for _, item := range mdls.Items {
			nsSet[item.Namespace] = struct{}{}
		}
	}

	out := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		out = append(out, ns)
	}
	sort.Strings(out)
	writeJSON(w, http.StatusOK, map[string]any{"namespaces": out})
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	var list corev1.NodeList
	if err := s.Client.List(r.Context(), &list); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type nodeSummary struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Ready   bool   `json:"ready"`
		Memory  string `json:"memory"`
		Arch    string `json:"arch"`
	}
	out := make([]nodeSummary, 0, len(list.Items))
	for _, n := range list.Items {
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				ready = true
				break
			}
		}
		addr := ""
		for _, a := range n.Status.Addresses {
			if a.Type == corev1.NodeInternalIP {
				addr = a.Address
				break
			}
		}
		mem := ""
		if q := n.Status.Capacity.Memory(); q != nil && q.Value() > 0 {
			mem = fmt.Sprintf("%.0f GiB", float64(q.Value())/(1024*1024*1024))
		}
		out = append(out, nodeSummary{
			Name:    n.Name,
			Address: addr,
			Ready:   ready,
			Memory:  mem,
			Arch:    n.Status.NodeInfo.Architecture,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	var list corev1.SecretList
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Return secret names and key names ONLY — never secret values.
	type secSummary struct {
		Namespace string   `json:"namespace"`
		Name      string   `json:"name"`
		Keys      []string `json:"keys"`
	}
	out := make([]secSummary, 0, len(list.Items))
	for _, sec := range list.Items {
		if sec.Type == corev1.SecretTypeServiceAccountToken {
			continue
		}
		keys := make([]string, 0, len(sec.Data))
		for k := range sec.Data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out = append(out, secSummary{Namespace: sec.Namespace, Name: sec.Name, Keys: keys})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func decodeJSON(r io.Reader, out any) error {
	return json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(out)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
