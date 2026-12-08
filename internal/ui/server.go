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
	"strconv"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	sigyaml "sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
	"github.com/kubeocto/kubeocto/internal/drivers"
	"github.com/kubeocto/kubeocto/internal/omlx"
	"github.com/kubeocto/kubeocto/internal/smoke"
	"github.com/kubeocto/kubeocto/internal/telemetry"
)

//go:embed static
var staticFS embed.FS

// Server serves the embedded KubeOcto Web UI and JSON REST API.
type Server struct {
	Addr       string
	Version    string
	Client     client.Client
	KubeClient kubernetes.Interface
	Telemetry    *telemetry.Collector
	DefaultS3    artifacts.DefaultS3Options
	AnalyticsURL string
	Auth         AuthConfig
	LDAPAuth     LDAPAuthenticator

	jwtKeyOnce sync.Once
	jwtKey     []byte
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
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/drivers", s.handleListDrivers)
	mux.HandleFunc("GET /api/v1/artifacts/config", s.handleArtifactsConfig)
	mux.HandleFunc("GET /api/v1/analytics/status", s.handleAnalyticsStatus)
	mux.HandleFunc("POST /api/v1/analytics/query", s.handleAnalyticsQuery)
	mux.HandleFunc("POST /api/v1/placement/recommend", s.handlePlacementRecommend)
	mux.HandleFunc("GET /api/v1/catalog/templates", s.handleCatalogTemplates)
	mux.HandleFunc("GET /api/v1/catalog/nim-search", s.handleNIMSearch)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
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
	return s.authMiddleware(mux)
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

// ============================================================================
// Servers CRUD & Connection Test
// ============================================================================

func (s *Server) handleListServers(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelServerList
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		if list.Items[i].Namespace != list.Items[j].Namespace {
			return list.Items[i].Namespace < list.Items[j].Namespace
		}
		return list.Items[i].Name < list.Items[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

type createServerRequest struct {
	Namespace          string `json:"namespace"`
	Name               string `json:"name"`
	Type               string `json:"type"` // omlx | kubernetes
	SyncInterval       string `json:"syncInterval,omitempty"`
	Endpoint           string `json:"endpoint,omitempty"`
	AuthSecretName     string `json:"authSecretName,omitempty"`
	AuthSecretKey      string `json:"authSecretKey,omitempty"`
	DiscoverModels     bool   `json:"discoverModels,omitempty"`
	NodeName           string `json:"nodeName,omitempty"`
	RuntimeClassName   string `json:"runtimeClassName,omitempty"`
	DefaultHostNetwork bool   `json:"defaultHostNetwork,omitempty"`
}

func (s *Server) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var req createServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.Name == "" || req.Type == "" {
		writeErr(w, http.StatusBadRequest, "namespace, name, and type are required")
		return
	}
	syncInt := req.SyncInterval
	if syncInt == "" {
		syncInt = "30s"
	}

	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: req.Namespace},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerType(req.Type), SyncInterval: syncInt},
	}

	switch srv.Spec.Type {
	case v1alpha1.ServerTypeOmlx:
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required for omlx server")
			return
		}
		cfg := &v1alpha1.OmlxServerConfig{
			Endpoint:       req.Endpoint,
			DiscoverModels: req.DiscoverModels,
		}
		if req.AuthSecretName != "" {
			key := req.AuthSecretKey
			if key == "" {
				key = "api_key"
			}
			cfg.AuthSecretRef = &v1alpha1.SecretKeyRef{Name: req.AuthSecretName, Key: key}
		}
		srv.Spec.Omlx = cfg
	case v1alpha1.ServerTypeKubernetes:
		if req.NodeName == "" {
			writeErr(w, http.StatusBadRequest, "nodeName is required for kubernetes server")
			return
		}
		srv.Spec.Kubernetes = &v1alpha1.KubernetesServerConfig{
			NodeName:           req.NodeName,
			RuntimeClassName:   req.RuntimeClassName,
			DefaultHostNetwork: req.DefaultHostNetwork,
		}
	default:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported server type %q", req.Type))
		return
	}

	if err := s.Client.Create(r.Context(), srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, srv)
}

func (s *Server) handleTestServer(w http.ResponseWriter, r *http.Request) {
	var req createServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if req.Type == string(v1alpha1.ServerTypeOmlx) {
		if req.Endpoint == "" {
			writeErr(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		apiKey := ""
		if req.AuthSecretName != "" && req.Namespace != "" {
			var sec corev1.Secret
			if err := s.Client.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.AuthSecretName}, &sec); err == nil {
				key := req.AuthSecretKey
				if key == "" {
					key = "api_key"
				}
				apiKey = string(sec.Data[key])
			}
		}
		cli := omlx.NewClient(req.Endpoint, apiKey)
		if err := cli.Health(ctx); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": fmt.Sprintf("Health check failed: %v", err)})
			return
		}
		msg := fmt.Sprintf("Connected to %s", req.Endpoint)
		if models, err := cli.ListModels(ctx); err == nil {
			msg = fmt.Sprintf("Connected to %s (%d models found)", req.Endpoint, len(models))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}

	var node corev1.Node
	if err := s.Client.Get(ctx, types.NamespacedName{Name: req.NodeName}, &node); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": fmt.Sprintf("Node %q not found: %v", req.NodeName, err)})
		return
	}
	ready := false
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			ready = true
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ready, "message": fmt.Sprintf("Node %s ready=%v", node.Name, ready)})
}

type patchServerRequest struct {
	SyncInterval   *string        `json:"syncInterval,omitempty"`
	DiscoverModels *bool          `json:"discoverModels,omitempty"`
	GlobalSettings map[string]any `json:"globalSettings,omitempty"`
}

func (s *Server) handlePatchServer(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req patchServerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var srv v1alpha1.ModelServer
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if req.SyncInterval != nil && *req.SyncInterval != "" {
		srv.Spec.SyncInterval = *req.SyncInterval
	}
	if srv.Spec.Omlx != nil {
		if req.DiscoverModels != nil {
			srv.Spec.Omlx.DiscoverModels = *req.DiscoverModels
		}
		if len(req.GlobalSettings) > 0 {
			merged := map[string]any{}
			if srv.Spec.Omlx.GlobalSettings != nil && len(srv.Spec.Omlx.GlobalSettings.Raw) > 0 {
				_ = json.Unmarshal(srv.Spec.Omlx.GlobalSettings.Raw, &merged)
			}
			for k, v := range req.GlobalSettings {
				merged[k] = v
			}
			if raw, err := json.Marshal(merged); err == nil {
				srv.Spec.Omlx.GlobalSettings = &apiextensionsv1.JSON{Raw: raw}
			}
		}
	}
	if err := s.Client.Update(r.Context(), &srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, srv)
}

func (s *Server) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var srv v1alpha1.ModelServer
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &srv); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

// ============================================================================
// Models CRUD, Placement Scaling & YAML Apply
// ============================================================================

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelList
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		if list.Items[i].Namespace != list.Items[j].Namespace {
			return list.Items[i].Namespace < list.Items[j].Namespace
		}
		return list.Items[i].Name < list.Items[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

func (s *Server) handleModelYAML(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	m.ManagedFields = nil
	m.UID = ""
	m.ResourceVersion = ""
	m.Generation = 0
	m.CreationTimestamp = metav1.Time{}
	if m.Annotations != nil {
		delete(m.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
		if len(m.Annotations) == 0 {
			m.Annotations = nil
		}
	}
	if m.APIVersion == "" {
		m.APIVersion = v1alpha1.GroupVersion.String()
	}
	if m.Kind == "" {
		m.Kind = "Model"
	}
	b, err := sigyaml.Marshal(m)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) handleCreateModelYAML(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &m); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	if m.Name == "" || m.Namespace == "" {
		writeErr(w, http.StatusBadRequest, "metadata.name and metadata.namespace are required in YAML")
		return
	}
	m.ResourceVersion = ""
	if err := s.Client.Create(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handlePutModelYAML(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var incoming v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &incoming); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	var existing v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &existing); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	existing.Spec = incoming.Spec
	if incoming.Labels != nil {
		existing.Labels = incoming.Labels
	}
	if incoming.Annotations != nil {
		existing.Annotations = incoming.Annotations
	}
	if err := s.Client.Update(r.Context(), &existing); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

type vllmParams struct {
	Image         string `json:"image,omitempty"`
	Port          int32  `json:"port,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	GpuMemUtil    string `json:"gpuMemUtil,omitempty"`
	MaxModelLen   string `json:"maxModelLen,omitempty"`
	MaxNumSeqs    string `json:"maxNumSeqs,omitempty"`
	KvCacheDtype  string `json:"kvCacheDtype,omitempty"`
	Reasoning     string `json:"reasoningParser,omitempty"`
	ToolParser    string `json:"toolCallParser,omitempty"`
	ExtraArgs     string `json:"extraArgs,omitempty"`
	MemGuardGiB   int    `json:"memGuardGiB,omitempty"`
	ModelsHostDir string `json:"modelsHostDir,omitempty"`
}

type smokeTestParams struct {
	Enabled        bool   `json:"enabled"`
	Type           string `json:"type,omitempty"`
	Path           string `json:"path,omitempty"`
	ExpectContains string `json:"expectContains,omitempty"`
}

type serviceParams struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name,omitempty"`
	Port    int32  `json:"port,omitempty"`
}

type patchModelRequest struct {
	State          *v1alpha1.ModelState    `json:"state,omitempty"`
	Replicas       *int32                  `json:"replicas,omitempty"`
	ServerRefs     []string                `json:"serverRefs,omitempty"`
	Pinned     *bool                  `json:"pinned,omitempty"`
	Settings   map[string]any         `json:"settings,omitempty"`
	VLLM       *vllmParams            `json:"vllm,omitempty"`
	SmokeTest  *smokeTestParams       `json:"smokeTest,omitempty"`
	Service    *serviceParams         `json:"service,omitempty"`
	SourceRepo *string                `json:"sourceRepo,omitempty"`
	CacheRef       *v1alpha1.CacheRefSpec  `json:"cacheRef,omitempty"`
	ClearCache     bool                    `json:"clearCache,omitempty"`
	KVOffload      *v1alpha1.KVOffloadSpec   `json:"kvOffload,omitempty"`
	ClearKVOffload bool                      `json:"clearKVOffload,omitempty"`
	Provenance     *v1alpha1.ModelProvenance `json:"provenance,omitempty"`
}

func (s *Server) handlePatchModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")

	var req patchModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}

	if req.State != nil {
		switch *req.State {
		case v1alpha1.ModelStateLoaded, v1alpha1.ModelStateOnDemand, v1alpha1.ModelStateUnloaded:
			m.Spec.State = *req.State
		default:
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid state %q", *req.State))
			return
		}
	}
	if req.Replicas != nil {
		rVal := *req.Replicas
		if rVal < 0 {
			rVal = 0
		}
		m.Spec.Replicas = &rVal
		if rVal == 0 {
			m.Spec.State = v1alpha1.ModelStateUnloaded
		} else if m.Spec.State == v1alpha1.ModelStateUnloaded || m.Spec.State == "" {
			m.Spec.State = v1alpha1.ModelStateLoaded
		}
	}

	if len(req.ServerRefs) > 0 {
		m.Spec.ServerRef = ""
		m.Spec.ServerRefs = req.ServerRefs
	}

	if req.Pinned != nil || len(req.Settings) > 0 {
		if m.Spec.Omlx == nil {
			m.Spec.Omlx = &v1alpha1.OmlxModelConfig{}
		}
		if req.Pinned != nil {
			p := *req.Pinned
			m.Spec.Omlx.Pinned = &p
		}
		if len(req.Settings) > 0 {
			merged := map[string]any{}
			if m.Spec.Omlx.Settings != nil && len(m.Spec.Omlx.Settings.Raw) > 0 {
				_ = json.Unmarshal(m.Spec.Omlx.Settings.Raw, &merged)
			}
			for k, v := range req.Settings {
				merged[k] = v
			}
			raw, err := json.Marshal(merged)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			m.Spec.Omlx.Settings = &apiextensionsv1.JSON{Raw: raw}
		}
	}

	if req.VLLM != nil && m.Spec.Kubernetes != nil && len(m.Spec.Kubernetes.Template.Spec.Containers) > 0 {
		c := &m.Spec.Kubernetes.Template.Spec.Containers[0]
		if req.VLLM.Image != "" {
			c.Image = req.VLLM.Image
		}
		if req.VLLM.MemoryRequest != "" {
			if q, err := resource.ParseQuantity(req.VLLM.MemoryRequest); err == nil {
				if c.Resources.Requests == nil {
					c.Resources.Requests = corev1.ResourceList{}
				}
				c.Resources.Requests[corev1.ResourceMemory] = q
			}
		}
		applyFlag := func(flag, val string) {
			if val == "" {
				return
			}
			for i := 0; i < len(c.Args); i++ {
				if c.Args[i] == flag && i+1 < len(c.Args) {
					c.Args[i+1] = val
					return
				}
			}
			c.Args = append(c.Args, flag, val)
		}
		applyFlag("--gpu-memory-utilization", req.VLLM.GpuMemUtil)
		applyFlag("--max-model-len", req.VLLM.MaxModelLen)
		applyFlag("--max-num-seqs", req.VLLM.MaxNumSeqs)
		applyFlag("--kv-cache-dtype", req.VLLM.KvCacheDtype)
		applyFlag("--reasoning-parser", req.VLLM.Reasoning)
		applyFlag("--tool-call-parser", req.VLLM.ToolParser)
	}

	if req.SmokeTest != nil {
		if !req.SmokeTest.Enabled {
			m.Spec.SmokeTest = nil
		} else {
			var authRef *v1alpha1.SecretKeyRef
			if m.Spec.SmokeTest != nil {
				authRef = m.Spec.SmokeTest.AuthSecretRef
			}
			m.Spec.SmokeTest = buildSmokeTestSpec(req.SmokeTest.Type, req.SmokeTest.Path, req.SmokeTest.ExpectContains)
			m.Spec.SmokeTest.AuthSecretRef = authRef
		}
	}

	if req.Service != nil {
		if !req.Service.Enabled {
			m.Spec.Service = nil
		} else {
			m.Spec.Service = &v1alpha1.ModelServiceSpec{
				Enabled: true,
				Name:    req.Service.Name,
				Type:    corev1.ServiceTypeClusterIP,
				Port:    req.Service.Port,
			}
		}
	}

	if req.SourceRepo != nil {
		m.Spec.SourceRepo = strings.TrimSpace(*req.SourceRepo)
	}
	if req.Provenance != nil {
		rev := strings.TrimSpace(req.Provenance.HFRevision)
		dig := strings.TrimSpace(req.Provenance.ImageDigest)
		if rev == "" && dig == "" {
			m.Spec.Provenance = nil
		} else {
			m.Spec.Provenance = &v1alpha1.ModelProvenance{HFRevision: rev, ImageDigest: dig}
		}
	}
	if req.ClearCache {
		m.Spec.CacheRef = nil
	} else if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		m.Spec.CacheRef = req.CacheRef
	}
	if req.ClearKVOffload {
		m.Spec.KVOffload = nil
	} else if req.KVOffload != nil && req.KVOffload.Enabled {
		m.Spec.KVOffload = req.KVOffload
	}

	if err := s.Client.Update(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type createModelRequest struct {
	Namespace              string         `json:"namespace"`
	Name                   string         `json:"name"`
	Engine                 string         `json:"engine"`
	ModelID                string         `json:"modelId"`
	ServerRefs             []string       `json:"serverRefs"`
	State                  string                  `json:"state"`
	Replicas               *int32                  `json:"replicas,omitempty"`
	HFRepo                 string         `json:"hfRepo,omitempty"`
	Pinned                 bool           `json:"pinned,omitempty"`
	DeleteFromDiskOnDelete bool           `json:"deleteFromDiskOnDelete,omitempty"`
	OmlxSettings           map[string]any `json:"omlxSettings,omitempty"`
	Image                  string         `json:"image,omitempty"`
	Port                   int32          `json:"port,omitempty"`
	MemoryRequest          string         `json:"memoryRequest,omitempty"`
	EnableSmokeTest        bool           `json:"enableSmokeTest,omitempty"`
	SmokeType              string         `json:"smokeType,omitempty"`
	SmokePath              string         `json:"smokePath,omitempty"`
	SmokeExpect            string         `json:"smokeExpect,omitempty"`
	Service                *serviceParams         `json:"service,omitempty"`
	VLLM                   *vllmParams            `json:"vllm,omitempty"`
	SourceRepo             string                  `json:"sourceRepo,omitempty"`
	CacheRef               *v1alpha1.CacheRefSpec    `json:"cacheRef,omitempty"`
	KVOffload              *v1alpha1.KVOffloadSpec   `json:"kvOffload,omitempty"`
	Provenance             *v1alpha1.ModelProvenance `json:"provenance,omitempty"`
}

func (s *Server) handleCreateModel(w http.ResponseWriter, r *http.Request) {
	var req createModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.Name == "" || req.ModelID == "" || len(req.ServerRefs) == 0 {
		writeErr(w, http.StatusBadRequest, "namespace, name, modelId, and serverRefs are required")
		return
	}

	m := buildModelFromCreateRequest(req)

	if err := s.Client.Create(r.Context(), m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handlePreviewModelYAML(w http.ResponseWriter, r *http.Request) {
	var req createModelRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	if req.Engine == "" {
		req.Engine = "omlx"
	}
	if req.Engine == "omlx" {
		if req.HFRepo == "" {
			req.HFRepo = "mlx-community/Qwen3-8B-4bit"
		}
		if req.ModelID == "" {
			parts := strings.Split(req.HFRepo, "/")
			req.ModelID = parts[len(parts)-1]
		}
		if req.Name == "" {
			req.Name = "my-omlx-model"
		}
		if len(req.ServerRefs) == 0 {
			req.ServerRefs = []string{"mac-studio"}
		}
	} else {
		if req.ModelID == "" {
			req.ModelID = "Qwen/Qwen3-8B"
		}
		if req.Name == "" {
			req.Name = "my-vllm-model"
		}
		if len(req.ServerRefs) == 0 {
			req.ServerRefs = []string{"gpu-1"}
		}
	}

	m := buildModelFromCreateRequest(req)
	m.APIVersion = v1alpha1.GroupVersion.String()
	m.Kind = "Model"
	b, err := sigyaml.Marshal(m)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) handleParseModelYAML(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m v1alpha1.Model
	if err := sigyaml.Unmarshal(raw, &m); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid YAML: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func buildModelFromCreateRequest(req createModelRequest) *v1alpha1.Model {
	state := v1alpha1.ModelState(req.State)
	if state == "" {
		state = v1alpha1.ModelStateLoaded
	}

	m := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: req.Namespace},
		Spec: v1alpha1.ModelSpec{
			Engine:     req.Engine,
			ModelID:    req.ModelID,
			SourceRepo: strings.TrimSpace(req.SourceRepo),
			ServerRefs: req.ServerRefs,
			State:      state,
			Replicas:   req.Replicas,
			Port:       req.Port,
		},
	}
	if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		m.Spec.CacheRef = req.CacheRef
	}
	if req.KVOffload != nil && req.KVOffload.Enabled {
		m.Spec.KVOffload = req.KVOffload
	}
	if req.Provenance != nil {
		rev := strings.TrimSpace(req.Provenance.HFRevision)
		dig := strings.TrimSpace(req.Provenance.ImageDigest)
		if rev != "" || dig != "" {
			m.Spec.Provenance = &v1alpha1.ModelProvenance{HFRevision: rev, ImageDigest: dig}
		}
	}

	if req.Engine == "omlx" {
		p := req.Pinned
		cfg := &v1alpha1.OmlxModelConfig{
			HFRepo:                 req.HFRepo,
			Pinned:                 &p,
			DeleteFromDiskOnDelete: req.DeleteFromDiskOnDelete,
		}
		if len(req.OmlxSettings) > 0 {
			if raw, err := json.Marshal(req.OmlxSettings); err == nil {
				cfg.Settings = &apiextensionsv1.JSON{Raw: raw}
			}
		}
		m.Spec.Omlx = cfg
		if req.EnableSmokeTest {
			m.Spec.SmokeTest = buildSmokeTestSpec(req.SmokeType, req.SmokePath, req.SmokeExpect)
		}
	} else {
		isSGLang := strings.EqualFold(req.Engine, "sglang")
		port := req.Port
		if port <= 0 {
			if isSGLang {
				port = 30000
			} else {
				port = 8000
			}
		}
		m.Spec.Port = port
		img := req.Image
		if req.VLLM != nil && req.VLLM.Image != "" {
			img = req.VLLM.Image
		}
		if img == "" {
			if isSGLang {
				img = "lmsysorg/sglang:latest"
			} else {
				img = "vllm/vllm-openai:latest"
			}
		}
		modelArg := req.ModelID
		if req.VLLM != nil && req.VLLM.ModelsHostDir != "" {
			modelArg = "/models"
		}
		var cmd []string
		var args []string
		ctrName := "vllm"
		isNIM := strings.EqualFold(req.Engine, "nim")
		isContainer := strings.EqualFold(req.Engine, "container")
		if isSGLang {
			ctrName = "sglang"
			cmd = []string{"python3", "-m", "sglang.launch_server"}
			args = []string{"--model-path", modelArg, "--served-model-name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port), "--enable-metrics"}
			if req.VLLM != nil {
				addArg := func(k, v string) {
					if v != "" {
						args = append(args, k, v)
					}
				}
				addArg("--mem-fraction-static", req.VLLM.GpuMemUtil)
				addArg("--context-length", req.VLLM.MaxModelLen)
				addArg("--max-running-requests", req.VLLM.MaxNumSeqs)
				addArg("--kv-cache-dtype", req.VLLM.KvCacheDtype)
				addArg("--reasoning-parser", req.VLLM.Reasoning)
				addArg("--tool-call-parser", req.VLLM.ToolParser)
				for _, line := range strings.Split(req.VLLM.ExtraArgs, "\n") {
					line = strings.TrimSpace(line)
					if line != "" {
						args = append(args, strings.Fields(line)...)
					}
				}
			}
		} else if isNIM || isContainer {
			if isNIM {
				ctrName = "nim"
			} else {
				ctrName = "model"
			}
			// Preserve container's native ENTRYPOINT; pass optional ExtraArgs only.
			if req.VLLM != nil {
				for _, line := range strings.Split(req.VLLM.ExtraArgs, "\n") {
					line = strings.TrimSpace(line)
					if line != "" {
						args = append(args, strings.Fields(line)...)
					}
				}
			}
		} else {
			cmd = []string{"vllm", "serve"}
			args = []string{modelArg, "--served-model-name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port)}
			if req.VLLM != nil {
				addArg := func(k, v string) {
					if v != "" {
						args = append(args, k, v)
					}
				}
				addArg("--gpu-memory-utilization", req.VLLM.GpuMemUtil)
				addArg("--max-model-len", req.VLLM.MaxModelLen)
				addArg("--max-num-seqs", req.VLLM.MaxNumSeqs)
				addArg("--kv-cache-dtype", req.VLLM.KvCacheDtype)
				addArg("--reasoning-parser", req.VLLM.Reasoning)
				if req.VLLM.ToolParser != "" {
					args = append(args, "--enable-auto-tool-choice", "--tool-call-parser", req.VLLM.ToolParser)
				}
				for _, line := range strings.Split(req.VLLM.ExtraArgs, "\n") {
					line = strings.TrimSpace(line)
					if line != "" {
						args = append(args, strings.Fields(line)...)
					}
				}
			}
		}

		var envVars []corev1.EnvVar
		if isNIM && req.VLLM != nil {
			if req.VLLM.MaxModelLen != "" {
				envVars = append(envVars, corev1.EnvVar{Name: "NIM_MAX_MODEL_LEN", Value: req.VLLM.MaxModelLen})
			}
			if req.VLLM.MaxNumSeqs != "" {
				envVars = append(envVars, corev1.EnvVar{Name: "NIM_MAX_NUM_SEQS", Value: req.VLLM.MaxNumSeqs})
			}
		}

		container := corev1.Container{
			Name:    ctrName,
			Image:   img,
			Env:     envVars,
			Command: cmd,
			Args:    args,
			Ports:   []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
			ReadinessProbe: &corev1.Probe{
				ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(port)}},
				PeriodSeconds: 10,
			},
		}
		memReq := req.MemoryRequest
		if req.VLLM != nil && req.VLLM.MemoryRequest != "" {
			memReq = req.VLLM.MemoryRequest
		}
		if memReq != "" {
			if q, err := resource.ParseQuantity(memReq); err == nil {
				container.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: q}
			}
		}

		podSpec := corev1.PodSpec{Containers: []corev1.Container{container}}
		if req.VLLM != nil && req.VLLM.ModelsHostDir != "" {
			dirType := corev1.HostPathDirectory
			podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
				Name:         "models",
				VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: req.VLLM.ModelsHostDir, Type: &dirType}},
			})
			podSpec.Containers[0].VolumeMounts = append(podSpec.Containers[0].VolumeMounts, corev1.VolumeMount{
				Name: "models", MountPath: "/models", ReadOnly: true,
			})
		}
		if req.VLLM != nil && req.VLLM.MemGuardGiB > 0 {
			priv := true
			podSpec.InitContainers = append(podSpec.InitContainers, corev1.Container{
				Name:            "mem-guard",
				Image:           img,
				ImagePullPolicy: corev1.PullIfNotPresent,
				SecurityContext: &corev1.SecurityContext{Privileged: &priv},
				Command: []string{
					"sh", "-c",
					fmt.Sprintf("sync; echo 3 > /proc/sys/vm/drop_caches; sleep 3; a=$(awk '/MemAvailable/{print int($2/1048576)}' /proc/meminfo); echo \"MemAvailable $a GiB (need %d)\"; [ $a -ge %d ] || exit 1", req.VLLM.MemGuardGiB, req.VLLM.MemGuardGiB),
				},
			})
		}

		m.Spec.Port = port
		m.Spec.Kubernetes = &v1alpha1.KubernetesModelConfig{
			Strategy: &appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{Spec: podSpec},
		}
		if req.EnableSmokeTest {
			m.Spec.SmokeTest = buildSmokeTestSpec(req.SmokeType, req.SmokePath, req.SmokeExpect)
		}
		if req.Service != nil && req.Service.Enabled {
			m.Spec.Service = &v1alpha1.ModelServiceSpec{
				Enabled: true,
				Name:    req.Service.Name,
				Type:    corev1.ServiceTypeClusterIP,
				Port:    req.Service.Port,
			}
		}
	}
	return m
}

func buildSmokeTestSpec(stType, path, expect string) *v1alpha1.SmokeTestSpec {
	rb := true
	if stType == "" {
		stType = "chat"
	}
	spec := &v1alpha1.SmokeTestSpec{
		Type:              stType,
		Path:              path,
		ExpectContains:    expect,
		Timeout:           "120s",
		RollbackOnFailure: &rb,
	}
	switch stType {
	case "chat":
		spec.Prompt = "What is 17*23? Answer with the number only."
		spec.MaxTokens = 256
		if spec.ExpectContains == "" {
			spec.ExpectContains = "391"
		}
	case "http":
		if spec.Path == "" {
			spec.Path = "/health"
		}
	}
	return spec
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

func (s *Server) handleSmokeModel(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	ctx := r.Context()

	var m v1alpha1.Model
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if m.Spec.SmokeTest == nil {
		writeErr(w, http.StatusBadRequest, "model has no spec.smokeTest configured")
		return
	}

	var authToken string
	if m.Spec.SmokeTest.AuthSecretRef != nil {
		var sec corev1.Secret
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: m.Spec.SmokeTest.AuthSecretRef.Name}, &sec); err == nil {
			authToken = string(sec.Data[m.Spec.SmokeTest.AuthSecretRef.Key])
		}
	} else if m.Spec.Engine == "omlx" {
		srvName := m.Spec.ServerRef
		if srvName == "" && len(m.Spec.ServerRefs) > 0 {
			srvName = m.Spec.ServerRefs[0]
		}
		if srvName != "" {
			var srv v1alpha1.ModelServer
			if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: srvName}, &srv); err == nil && srv.Spec.Omlx != nil && srv.Spec.Omlx.AuthSecretRef != nil {
				var sec corev1.Secret
				if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: srv.Spec.Omlx.AuthSecretRef.Name}, &sec); err == nil {
					authToken = string(sec.Data[srv.Spec.Omlx.AuthSecretRef.Key])
				}
			}
		}
	}

	type srvResult struct {
		Server string `json:"server"`
		Passed bool   `json:"passed"`
		Error  string `json:"error,omitempty"`
	}
	var results []srvResult
	allPassed := true

	for i := range m.Status.Servers {
		st := &m.Status.Servers[i]
		if st.Address == "" {
			continue
		}
		baseURL := st.Address
		if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
			if m.Spec.Port == 0 {
				continue
			}
			baseURL = fmt.Sprintf("http://%s:%d", baseURL, m.Spec.Port)
		}
		err := smoke.Run(ctx, baseURL, m.Spec.ModelID, authToken, m.Spec.SmokeTest)
		if err != nil {
			allPassed = false
			st.SmokeStatus = "Failed"
			results = append(results, srvResult{Server: st.Server, Passed: false, Error: err.Error()})
		} else {
			st.SmokeStatus = "Passed"
			results = append(results, srvResult{Server: st.Server, Passed: true})
		}
	}
	if len(results) > 0 {
		if allPassed {
			m.Status.SmokeStatus = "Passed"
		} else {
			m.Status.SmokeStatus = "Failed"
		}
		_ = s.Client.Status().Update(ctx, &m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"passed": allPassed, "results": results})
}

type activityEntry struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reason    string `json:"reason,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	sortTime  time.Time
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}

	var items []activityEntry
	var mdls v1alpha1.ModelList
	if err := s.Client.List(r.Context(), &mdls, opts...); err == nil {
		for _, m := range mdls.Items {
			for _, c := range m.Status.Conditions {
				kind := "teal"
				if m.Status.Phase == "RolledBack" || m.Status.Phase == "Error" {
					kind = "orange"
				} else if c.Status == metav1.ConditionTrue {
					kind = "success"
				}
				items = append(items, activityEntry{
					Time:      c.LastTransitionTime.UTC().Format(time.RFC3339),
					Type:      kind,
					Kind:      "Model",
					Namespace: m.Namespace,
					Name:      m.Name,
					Reason:    c.Reason,
					Phase:     m.Status.Phase,
					Title:     fmt.Sprintf("%s · %s (%s)", c.Reason, m.Name, m.Status.ServerList),
					Detail:    c.Message,
					sortTime:  c.LastTransitionTime.Time,
				})
			}
		}
	}

	var srvs v1alpha1.ModelServerList
	if err := s.Client.List(r.Context(), &srvs, opts...); err == nil {
		for _, srv := range srvs.Items {
			for _, c := range srv.Status.Conditions {
				kind := "teal"
				if c.Status != metav1.ConditionTrue {
					kind = "orange"
				}
				items = append(items, activityEntry{
					Time:      c.LastTransitionTime.UTC().Format(time.RFC3339),
					Type:      kind,
					Kind:      "ModelServer",
					Namespace: srv.Namespace,
					Name:      srv.Name,
					Reason:    c.Reason,
					Phase:     srv.Status.Phase,
					Title:     fmt.Sprintf("Server %s · %s", c.Reason, srv.Name),
					Detail:    c.Message,
					sortTime:  c.LastTransitionTime.Time,
				})
			}
		}
	}

	var bms v1alpha1.ModelBenchmarkList
	if err := s.Client.List(r.Context(), &bms, opts...); err == nil {
		for _, b := range bms.Items {
			phase := b.Status.Phase
			if phase == "" {
				phase = "Pending"
			}
			kind := "teal"
			if phase == "Succeeded" {
				kind = "success"
			} else if phase == "Failed" {
				kind = "orange"
			}
			ts := b.CreationTimestamp.Time
			if b.Status.CompletedAt != nil && !b.Status.CompletedAt.IsZero() {
				ts = b.Status.CompletedAt.Time
			} else if b.Status.StartedAt != nil && !b.Status.StartedAt.IsZero() {
				ts = b.Status.StartedAt.Time
			}
			srvLbl := b.Spec.ServerRef
			if b.Status.Hardware != nil && b.Status.Hardware.Server != "" {
				srvLbl = b.Status.Hardware.Server
			}
			if srvLbl == "" {
				srvLbl = b.Spec.Suite
			}
			detail := b.Status.Message
			if phase == "Running" && b.Status.CurrentStep != "" {
				detail = fmt.Sprintf("%d%% — %s", b.Status.Progress, b.Status.CurrentStep)
			} else if phase == "Succeeded" {
				var parts []string
				if b.Status.Quality != nil && b.Status.Quality.TotalCount > 0 {
					parts = append(parts, fmt.Sprintf("Quality %.1f%%", b.Status.Quality.OverallScore))
				}
				if b.Status.Performance != nil && b.Status.Performance.SingleStreamTokPerSec > 0 {
					parts = append(parts, fmt.Sprintf("%.1f tok/s (peak %.0f)", b.Status.Performance.SingleStreamTokPerSec, b.Status.Performance.PeakTokPerSec))
				}
				if b.Status.Duration != "" {
					parts = append(parts, b.Status.Duration)
				}
				if len(parts) > 0 {
					detail = strings.Join(parts, " · ")
				}
			}
			items = append(items, activityEntry{
				Time:      ts.UTC().Format(time.RFC3339),
				Type:      kind,
				Kind:      "ModelBenchmark",
				Namespace: b.Namespace,
				Name:      b.Name,
				Reason:    "Benchmark" + phase,
				Phase:     phase,
				Title:     fmt.Sprintf("Benchmark %s · %s (%s)", phase, b.Spec.ModelRef, srvLbl),
				Detail:    detail,
				sortTime:  ts,
			})
		}
	}

	var mcs v1alpha1.ModelCacheList
	if err := s.Client.List(r.Context(), &mcs, opts...); err == nil {
		for _, mc := range mcs.Items {
			phase := mc.Status.Phase
			if phase == "" {
				phase = "Pending"
			}
			kind := "teal"
			if phase == "Ready" || phase == "Bound" {
				kind = "success"
			} else if phase == "Failed" {
				kind = "orange"
			}
			ts := mc.CreationTimestamp.Time
			if mc.Status.LastWarmTime != nil && !mc.Status.LastWarmTime.IsZero() {
				ts = mc.Status.LastWarmTime.Time
			}
			detail := mc.Status.Message
			if detail == "" {
				detail = fmt.Sprintf("pvc/%s (%s)", mc.Status.PVCName, mc.Status.Capacity)
			}
			if mc.Status.LastWarmJobName != "" {
				detail = fmt.Sprintf("Job/%s (%s) · %s", mc.Status.LastWarmJobName, mc.Status.LastWarmStatus, detail)
			}
			items = append(items, activityEntry{
				Time:      ts.UTC().Format(time.RFC3339),
				Type:      kind,
				Kind:      "ModelCache",
				Namespace: mc.Namespace,
				Name:      mc.Name,
				Reason:    "Cache" + phase,
				Phase:     phase,
				Title:     fmt.Sprintf("Cache %s · %s", phase, mc.Name),
				Detail:    detail,
				sortTime:  ts,
			})
		}
	}

	sort.Slice(items, func(i, j int) bool { return items[i].sortTime.After(items[j].sortTime) })
	if len(items) > 40 {
		items = items[:40]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type activityEventItem struct {
	Time     string `json:"time"`
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Object   string `json:"object"`
	Message  string `json:"message"`
	Count    int32  `json:"count"`
	sortTime time.Time
}

type activityPodLog struct {
	Pod        string `json:"pod"`
	Deployment string `json:"deployment,omitempty"`
	Node       string `json:"node,omitempty"`
	Phase      string `json:"phase"`
	Restarts   int32  `json:"restarts"`
	Previous   bool   `json:"previous"`
	Logs       string `json:"logs"`
	Error      string `json:"error,omitempty"`
}

func (s *Server) handleActivityLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kind := r.URL.Query().Get("kind")
	ns := r.URL.Query().Get("namespace")
	name := r.URL.Query().Get("name")
	if kind == "" || ns == "" || name == "" {
		writeErr(w, http.StatusBadRequest, "kind, namespace, and name are required")
		return
	}

	tailLines := int64(150)
	if raw := r.URL.Query().Get("tail"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 1000 {
			tailLines = n
		}
	}
	previous := r.URL.Query().Get("previous") == "true"

	resp := map[string]any{
		"kind":       kind,
		"namespace":  ns,
		"name":       name,
		"phase":      "",
		"engine":     "",
		"conditions": []metav1.Condition{},
		"events":     []activityEventItem{},
		"pods":       []activityPodLog{},
	}

	involvedNames := map[string]bool{name: true}
	var deployNames []string

	switch kind {
	case "Model":
		var m v1alpha1.Model
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		resp["phase"] = m.Status.Phase
		resp["engine"] = string(m.Spec.Engine)
		resp["conditions"] = m.Status.Conditions
		resp["servers"] = m.Status.Servers

		seenDep := map[string]bool{}
		for _, st := range m.Status.Servers {
			if st.DeploymentName != "" && !seenDep[st.DeploymentName] {
				seenDep[st.DeploymentName] = true
				deployNames = append(deployNames, st.DeploymentName)
				involvedNames[st.DeploymentName] = true
			}
		}
	case "ModelServer":
		var srv v1alpha1.ModelServer
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		resp["phase"] = srv.Status.Phase
		resp["engine"] = string(srv.Spec.Type)
		resp["conditions"] = srv.Status.Conditions
		resp["address"] = srv.Status.Address
	case "ModelBenchmark":
		var b v1alpha1.ModelBenchmark
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		resp["phase"] = b.Status.Phase
		resp["engine"] = b.Spec.Suite
		jobName := "lmeval-" + strings.ReplaceAll(b.Name, ".", "-")
		if len(jobName) > 63 {
			jobName = strings.TrimRight(jobName[:63], "-")
		}
		involvedNames[jobName] = true
		deployNames = append(deployNames, jobName)

		// Fetch any pods belonging to this benchmark Job (e.g. lm-eval Job pod).
		var bPods corev1.PodList
		var bPodLogs []activityPodLog
		if err := s.Client.List(ctx, &bPods, client.InNamespace(ns), client.MatchingLabels{"kubeocto.io/benchmark": b.Name}); err == nil {
			sort.Slice(bPods.Items, func(i, j int) bool {
				return bPods.Items[i].CreationTimestamp.Time.After(bPods.Items[j].CreationTimestamp.Time)
			})
			for _, p := range bPods.Items {
				involvedNames[p.Name] = true
				var restarts int32
				for _, cs := range p.Status.ContainerStatuses {
					restarts += cs.RestartCount
				}
				pl := activityPodLog{
					Pod:        p.Name,
					Deployment: jobName,
					Node:       p.Spec.NodeName,
					Phase:      string(p.Status.Phase),
					Restarts:   restarts,
					Previous:   previous && restarts > 0,
				}
				if s.KubeClient != nil {
					opts := &corev1.PodLogOptions{TailLines: &tailLines, Previous: pl.Previous}
					if len(p.Spec.Containers) > 0 {
						opts.Container = p.Spec.Containers[0].Name
					}
					stream, err := s.KubeClient.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
					if err != nil {
						pl.Error = err.Error()
					} else {
						raw, _ := io.ReadAll(io.LimitReader(stream, 128*1024))
						_ = stream.Close()
						pl.Logs = string(raw)
					}
				}
				bPodLogs = append(bPodLogs, pl)
			}
		}
		// For built-in Go benchmarks without a K8s Job pod, synthesize a clear execution log.
		if len(bPodLogs) == 0 {
			var sb strings.Builder
			fmt.Fprintf(&sb, "ModelBenchmark: %s/%s (suite=%s, phase=%s, progress=%d%%)\n", b.Namespace, b.Name, b.Spec.Suite, b.Status.Phase, b.Status.Progress)
			if b.Status.Hardware != nil {
				fmt.Fprintf(&sb, "Target: %s on %s (%s)\nEndpoint: %s | Auth: %s\n", b.Status.Hardware.ModelID, b.Status.Hardware.Server, b.Status.Hardware.HardwareLabel, b.Status.Hardware.Endpoint, b.Status.Hardware.AuthSource)
			}
			if b.Status.CurrentStep != "" {
				fmt.Fprintf(&sb, "Current step: %s\n", b.Status.CurrentStep)
			}
			if b.Status.Message != "" {
				fmt.Fprintf(&sb, "Message: %s\n", b.Status.Message)
			}
			if b.Status.Performance != nil {
				sb.WriteString("\n--- Performance Sweep ---\n")
				for _, l := range b.Status.Performance.Levels {
					fmt.Fprintf(&sb, "c=%d: total=%.1f tok/s | single=%.1f tok/s | TTFT p50=%.0fms p95=%.0fms | ok=%d err=%d\n",
						l.Concurrency, l.TotalTokPerS, l.SingleTokPerS, l.TTFTP50Ms, l.TTFTP95Ms, l.Completed, l.Errors)
				}
			}
			if b.Status.Quality != nil && len(b.Status.Quality.Cases) > 0 {
				fmt.Fprintf(&sb, "\n--- Quality Cases (%.1f%%: %d/%d) ---\n", b.Status.Quality.OverallScore, b.Status.Quality.PassedCount, b.Status.Quality.TotalCount)
				for _, c := range b.Status.Quality.Cases {
					mark := "PASS"
					if !c.Passed {
						mark = "FAIL"
					}
					fmt.Fprintf(&sb, "[%s] (%s) %s (%dms)\n", mark, c.Category, c.Title, c.LatencyMs)
					if c.Error != "" {
						fmt.Fprintf(&sb, "       error: %s\n", c.Error)
					}
				}
			}
			bPodLogs = append(bPodLogs, activityPodLog{
				Pod:   "in-controller-runner",
				Phase: b.Status.Phase,
				Logs:  sb.String(),
			})
		}
		resp["pods"] = bPodLogs
	case "ModelCache":
		var mc v1alpha1.ModelCache
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		resp["phase"] = mc.Status.Phase
		resp["engine"] = "pvc"
		if mc.Status.PVCName != "" {
			involvedNames[mc.Status.PVCName] = true
		}
		if mc.Status.LastWarmJobName != "" {
			involvedNames[mc.Status.LastWarmJobName] = true
			deployNames = append(deployNames, mc.Status.LastWarmJobName)
		}
		var cPods corev1.PodList
		var cPodLogs []activityPodLog
		if err := s.Client.List(ctx, &cPods, client.InNamespace(ns), client.MatchingLabels{"kubeocto.io/cache": mc.Name}); err == nil {
			sort.Slice(cPods.Items, func(i, j int) bool {
				return cPods.Items[i].CreationTimestamp.Time.After(cPods.Items[j].CreationTimestamp.Time)
			})
			for _, p := range cPods.Items {
				involvedNames[p.Name] = true
				var restarts int32
				for _, cs := range p.Status.ContainerStatuses {
					restarts += cs.RestartCount
				}
				pl := activityPodLog{
					Pod:        p.Name,
					Deployment: mc.Status.LastWarmJobName,
					Node:       p.Spec.NodeName,
					Phase:      string(p.Status.Phase),
					Restarts:   restarts,
					Previous:   previous && restarts > 0,
				}
				if s.KubeClient != nil {
					opts := &corev1.PodLogOptions{TailLines: &tailLines, Previous: pl.Previous}
					if len(p.Spec.Containers) > 0 {
						opts.Container = p.Spec.Containers[0].Name
					}
					stream, err := s.KubeClient.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
					if err != nil {
						pl.Error = err.Error()
					} else {
						raw, _ := io.ReadAll(io.LimitReader(stream, 128*1024))
						_ = stream.Close()
						pl.Logs = string(raw)
					}
				}
				cPodLogs = append(cPodLogs, pl)
			}
		}
		resp["pods"] = cPodLogs
	default:
		writeErr(w, http.StatusBadRequest, "unsupported kind")
		return
	}

	// Collect backing pods for Kubernetes deployments (skip if already populated by ModelBenchmark)
	if existingPods, ok := resp["pods"].([]activityPodLog); !ok || len(existingPods) == 0 {
	var podLogs []activityPodLog
	seenPod := map[string]bool{}
	for _, depName := range deployNames {
		var dep appsv1.Deployment
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: depName}, &dep); err != nil {
			continue
		}
		if dep.Spec.Selector == nil {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
		if err != nil {
			continue
		}
		var pods corev1.PodList
		if err := s.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabelsSelector{Selector: sel}); err != nil {
			continue
		}
		for _, p := range pods.Items {
			if seenPod[p.Name] {
				continue
			}
			seenPod[p.Name] = true
			involvedNames[p.Name] = true

			var restarts int32
			for _, cs := range p.Status.ContainerStatuses {
				restarts += cs.RestartCount
			}
			pl := activityPodLog{
				Pod:        p.Name,
				Deployment: depName,
				Node:       p.Spec.NodeName,
				Phase:      string(p.Status.Phase),
				Restarts:   restarts,
				Previous:   previous && restarts > 0,
			}
			if s.KubeClient != nil {
				opts := &corev1.PodLogOptions{
					TailLines: &tailLines,
					Previous:  pl.Previous,
				}
				if len(p.Spec.Containers) > 0 {
					opts.Container = p.Spec.Containers[0].Name
				}
				stream, err := s.KubeClient.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
				if err != nil {
					pl.Error = err.Error()
				} else {
					b, _ := io.ReadAll(io.LimitReader(stream, 128*1024))
					_ = stream.Close()
					pl.Logs = string(b)
				}
			} else {
				pl.Error = "pod log streaming unavailable"
			}
			podLogs = append(podLogs, pl)
		}
	}
	sort.Slice(podLogs, func(i, j int) bool { return podLogs[i].Pod < podLogs[j].Pod })
	resp["pods"] = podLogs
	}

	// Collect Kubernetes Events for the resource, its deployments, ReplicaSets, and pods
	var evList corev1.EventList
	if err := s.Client.List(ctx, &evList, client.InNamespace(ns)); err == nil {
		var events []activityEventItem
		for _, ev := range evList.Items {
			objName := ev.InvolvedObject.Name
			matched := involvedNames[objName]
			if !matched {
				for _, dn := range deployNames {
					if strings.HasPrefix(objName, dn+"-") {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
			ts := ev.LastTimestamp.Time
			if ts.IsZero() && !ev.EventTime.IsZero() {
				ts = ev.EventTime.Time
			}
			if ts.IsZero() {
				ts = ev.CreationTimestamp.Time
			}
			events = append(events, activityEventItem{
				Time:     ts.UTC().Format(time.RFC3339),
				Type:     ev.Type,
				Reason:   ev.Reason,
				Object:   fmt.Sprintf("%s/%s", ev.InvolvedObject.Kind, ev.InvolvedObject.Name),
				Message:  ev.Message,
				Count:    ev.Count,
				sortTime: ts,
			})
		}
		sort.Slice(events, func(i, j int) bool { return events[i].sortTime.After(events[j].sortTime) })
		if len(events) > 50 {
			events = events[:50]
		}
		resp["events"] = events
	}

	writeJSON(w, http.StatusOK, resp)
}

// ============================================================================
// Model Benchmarks CRUD
// ============================================================================

func (s *Server) handleListBenchmarks(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelBenchmarkList
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].CreationTimestamp.After(list.Items[j].CreationTimestamp.Time)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

type createBenchmarkRequest struct {
	Namespace      string   `json:"namespace"`
	Name           string   `json:"name,omitempty"`
	ModelRef       string   `json:"modelRef"`
	ServerRef      string   `json:"serverRef,omitempty"`
	Suite          string   `json:"suite,omitempty"`
	Tag            string   `json:"tag,omitempty"`
	Concurrency    []int    `json:"concurrency,omitempty"`
	PromptTokens   int      `json:"promptTokens,omitempty"`
	OutputTokens   int      `json:"outputTokens,omitempty"`
	ReqsPerLevel       int                                `json:"requestsPerLevel,omitempty"`
	WarmupRequests     int                                `json:"warmupRequests,omitempty"`
	DomainSplitC1      bool                               `json:"domainSplitC1,omitempty"`
	IncludeReasoningC1 bool                               `json:"includeReasoningC1,omitempty"`
	ScrapeMTPMetrics   *bool                              `json:"scrapeMTPMetrics,omitempty"`
	LongContext        *v1alpha1.BenchmarkLongContextSpec `json:"longContext,omitempty"`
	Depth              string                             `json:"depth,omitempty"`
	Categories     []string `json:"categories,omitempty"`
	ContextLengths []int    `json:"contextLengths,omitempty"`
	LMEvalTasks      []string               `json:"lmEvalTasks,omitempty"`
	LMEvalLimit      int                    `json:"lmEvalLimit,omitempty"`
	LMEvalMaxGenToks int                    `json:"lmEvalMaxGenToks,omitempty"`
	LMEvalImage      string                 `json:"lmEvalImage,omitempty"`
	LMEvalCachePVC string                 `json:"lmEvalCachePVC,omitempty"`
	CacheRef       *v1alpha1.CacheRefSpec `json:"cacheRef,omitempty"`
	IncludePerf    *bool                  `json:"includePerf,omitempty"`
	Schedule       string                          `json:"schedule,omitempty"`
	HistoryLimit   *int32                          `json:"historyLimit,omitempty"`
	KVCache        *v1alpha1.BenchmarkKVCacheSpec  `json:"kvCache,omitempty"`
	Workload       *v1alpha1.BenchmarkWorkloadSpec `json:"workload,omitempty"`
	Runner         *v1alpha1.BenchmarkRunnerSpec   `json:"runner,omitempty"`
}

func (s *Server) handleCreateBenchmark(w http.ResponseWriter, r *http.Request) {
	var req createBenchmarkRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.ModelRef == "" {
		writeErr(w, http.StatusBadRequest, "namespace and modelRef are required")
		return
	}
	suite := req.Suite
	if suite == "" {
		suite = "standard"
	}
	name := req.Name
	if name == "" {
		base := strings.ToLower(strings.ReplaceAll(req.ModelRef, ".", "-"))
		if req.ServerRef != "" {
			base += "-" + strings.ToLower(strings.ReplaceAll(req.ServerRef, ".", "-"))
		}
		if len(base) > 42 {
			base = base[:42]
		}
		base = strings.TrimRight(base, "-")
		name = fmt.Sprintf("%s-%s", base, time.Now().UTC().Format("0102-150405"))
	}

	b := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: req.Namespace,
		},
		Spec: v1alpha1.ModelBenchmarkSpec{
			ModelRef:     req.ModelRef,
			ServerRef:    req.ServerRef,
			Suite:        suite,
			Tag:          req.Tag,
			Schedule:     strings.TrimSpace(req.Schedule),
			HistoryLimit: req.HistoryLimit,
			KVCache:      req.KVCache,
			Workload:     req.Workload,
			Runner:       req.Runner,
		},
	}
	if len(req.Concurrency) > 0 || req.PromptTokens > 0 || req.OutputTokens > 0 || req.ReqsPerLevel > 0 || req.DomainSplitC1 || req.IncludeReasoningC1 || req.ScrapeMTPMetrics != nil {
		b.Spec.Performance = &v1alpha1.BenchmarkPerfSpec{
			Concurrency:        req.Concurrency,
			PromptTokens:       req.PromptTokens,
			OutputTokens:       req.OutputTokens,
			RequestsPerLevel:   req.ReqsPerLevel,
			WarmupRequests:     req.WarmupRequests,
			DomainSplitC1:      req.DomainSplitC1,
			IncludeReasoningC1: req.IncludeReasoningC1,
			ScrapeMTPMetrics:   req.ScrapeMTPMetrics,
		}
	}
	if req.LongContext != nil && req.LongContext.Enabled {
		b.Spec.LongContext = req.LongContext
	}
	if req.Depth != "" || len(req.Categories) > 0 || len(req.ContextLengths) > 0 {
		b.Spec.Quality = &v1alpha1.BenchmarkQualitySpec{
			Depth:          req.Depth,
			Categories:     req.Categories,
			ContextLengths: req.ContextLengths,
		}
	}
	if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		b.Spec.CacheRef = req.CacheRef
	}
	if suite == "lm-eval" {
		b.Spec.LMEval = &v1alpha1.BenchmarkLMEvalSpec{
			Tasks:       req.LMEvalTasks,
			Limit:       req.LMEvalLimit,
			MaxGenToks:  req.LMEvalMaxGenToks,
			Image:       req.LMEvalImage,
			CachePVC:    req.LMEvalCachePVC,
			IncludePerf: req.IncludePerf,
		}
		if b.Spec.Timeout == "" {
			b.Spec.Timeout = "2h"
		}
	}

	if err := s.Client.Create(r.Context(), b); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) handleArtifactsConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.DefaultS3
	resp := map[string]any{
		"configured":      cfg.Enabled(),
		"mode":            "none",
		"secretName":      cfg.SecretName,
		"secretNamespace": cfg.SecretNamespace,
		"endpoint":        cfg.Endpoint,
		"bucket":          cfg.Bucket,
		"prefix":          cfg.Prefix,
		"region":          cfg.Region,
		"autoUpload":      cfg.AutoUpload,
		"saveTelemetry":   cfg.SaveTelemetry,
		"telemetryFormat": cfg.ResolvedTelemetryFormat(),
	}
	if cfg.Enabled() {
		mode := "s3"
		if cfg.SecretName != "" {
			ns := cfg.SecretNamespace
			if ns == "" {
				ns = "kubeocto-system"
			}
			var sec corev1.Secret
			if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: cfg.SecretName}, &sec); err == nil {
				if _, isCosi := sec.Data["BucketInfo"]; isCosi {
					mode = "cosi"
				}
				merged := artifacts.ParseSecretToS3Config(sec.Data, artifacts.S3Config{
					Endpoint: cfg.Endpoint,
					Bucket:   cfg.Bucket,
					Prefix:   cfg.Prefix,
					Region:   cfg.Region,
				})
				resp["endpoint"] = merged.Endpoint
				resp["bucket"] = merged.Bucket
				resp["region"] = merged.Region
			}
		}
		resp["mode"] = mode
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBenchmarkReport(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var b v1alpha1.ModelBenchmark
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-results.json"`, name))
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"benchmark": b.Name,
			"namespace": b.Namespace,
			"model":     b.Spec.ModelRef,
			"suite":     b.Spec.Suite,
			"status":    b.Status,
		})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(artifacts.RenderHTMLReport(&b))
}

func (s *Server) handleDeleteBenchmark(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var b v1alpha1.ModelBenchmark
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &b); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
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
