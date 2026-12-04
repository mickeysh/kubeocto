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
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	sigyaml "sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/smoke"
)

//go:embed static/*
var staticFS embed.FS

// Server serves the embedded KubeOcto Web UI and JSON REST API.
type Server struct {
	Addr    string
	Version string
	Client  client.Client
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
	mux.HandleFunc("GET /api/v1/namespaces", s.handleNamespaces)
	mux.HandleFunc("GET /api/v1/servers", s.handleListServers)
	mux.HandleFunc("GET /api/v1/models", s.handleListModels)
	mux.HandleFunc("POST /api/v1/models", s.handleCreateModel)
	mux.HandleFunc("GET /api/v1/models/{ns}/{name}/yaml", s.handleModelYAML)
	mux.HandleFunc("PATCH /api/v1/models/{ns}/{name}", s.handlePatchModel)
	mux.HandleFunc("DELETE /api/v1/models/{ns}/{name}", s.handleDeleteModel)
	mux.HandleFunc("POST /api/v1/models/{ns}/{name}/smoke", s.handleSmokeModel)
	mux.HandleFunc("GET /api/v1/activity", s.handleActivity)

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	mux.Handle("/", fileServer)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	v := s.Version
	if v == "" {
		v = "v0.2.3"
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": v})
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
	ns := r.PathValue("ns")
	name := r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	m.ManagedFields = nil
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

type patchModelRequest struct {
	State    *v1alpha1.ModelState `json:"state,omitempty"`
	Pinned   *bool                `json:"pinned,omitempty"`
	Settings map[string]any       `json:"settings,omitempty"`
}

func (s *Server) handlePatchModel(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("ns")
	name := r.PathValue("name")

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

	if err := s.Client.Update(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type createModelRequest struct {
	Namespace              string   `json:"namespace"`
	Name                   string   `json:"name"`
	Engine                 string   `json:"engine"`
	ModelID                string   `json:"modelId"`
	ServerRefs             []string `json:"serverRefs"`
	State                  string   `json:"state"`
	HFRepo                 string   `json:"hfRepo,omitempty"`
	Pinned                 bool     `json:"pinned,omitempty"`
	DeleteFromDiskOnDelete bool     `json:"deleteFromDiskOnDelete,omitempty"`
	Image                  string   `json:"image,omitempty"`
	Port                   int32    `json:"port,omitempty"`
	MemoryRequest          string   `json:"memoryRequest,omitempty"`
	EnableSmokeTest        bool     `json:"enableSmokeTest,omitempty"`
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

	state := v1alpha1.ModelState(req.State)
	if state == "" {
		state = v1alpha1.ModelStateLoaded
	}

	m := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Name,
			Namespace: req.Namespace,
		},
		Spec: v1alpha1.ModelSpec{
			Engine:     req.Engine,
			ModelID:    req.ModelID,
			ServerRefs: req.ServerRefs,
			State:      state,
			Port:       req.Port,
		},
	}

	if req.Engine == "omlx" {
		p := req.Pinned
		m.Spec.Omlx = &v1alpha1.OmlxModelConfig{
			HFRepo:                 req.HFRepo,
			Pinned:                 &p,
			DeleteFromDiskOnDelete: req.DeleteFromDiskOnDelete,
		}
	} else {
		port := req.Port
		if port <= 0 {
			port = 8000
		}
		img := req.Image
		if img == "" {
			img = "vllm/vllm-openai:latest"
		}
		container := corev1.Container{
			Name:  "vllm",
			Image: img,
			Args:  []string{"--model", req.ModelID, "--served-model-name", req.ModelID, "--host", "0.0.0.0", "--port", fmt.Sprintf("%d", port)},
			Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
			ReadinessProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(port)},
				},
				PeriodSeconds: 10,
			},
		}
		if req.MemoryRequest != "" {
			if q, err := resource.ParseQuantity(req.MemoryRequest); err == nil {
				container.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: q}
			}
		}
		m.Spec.Port = port
		m.Spec.Kubernetes = &v1alpha1.KubernetesModelConfig{
			Strategy: &appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container}},
			},
		}
		if req.EnableSmokeTest {
			rb := true
			m.Spec.SmokeTest = &v1alpha1.SmokeTestSpec{
				Type:              "chat",
				Prompt:            "What is 17*23? Answer with the number only.",
				MaxTokens:         256,
				ExpectContains:    "391",
				Timeout:           "120s",
				RollbackOnFailure: &rb,
			}
		}
	}

	if err := s.Client.Create(r.Context(), m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("ns")
	name := r.PathValue("name")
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
	ns := r.PathValue("ns")
	name := r.PathValue("name")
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
	}

	type srvResult struct {
		Server string `json:"server"`
		Passed bool   `json:"passed"`
		Error  string `json:"error,omitempty"`
	}
	var results []srvResult
	allPassed := true

	for _, st := range m.Status.Servers {
		if st.Address == "" || m.Spec.Port == 0 {
			continue
		}
		baseURL := st.Address
		if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
			baseURL = fmt.Sprintf("http://%s:%d", baseURL, m.Spec.Port)
		}
		err := smoke.Run(ctx, baseURL, m.Spec.ModelID, authToken, m.Spec.SmokeTest)
		if err != nil {
			allPassed = false
			results = append(results, srvResult{Server: st.Server, Passed: false, Error: err.Error()})
		} else {
			results = append(results, srvResult{Server: st.Server, Passed: true})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passed": allPassed, "results": results})
}

type activityEntry struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Namespace string `json:"namespace"`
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
					Namespace: m.Namespace,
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
					Namespace: srv.Namespace,
					Title:     fmt.Sprintf("Server %s · %s", c.Reason, srv.Name),
					Detail:    c.Message,
					sortTime:  c.LastTransitionTime.Time,
				})
			}
		}
	}

	sort.Slice(items, func(i, j int) bool { return items[i].sortTime.After(items[j].sortTime) })
	if len(items) > 40 {
		items = items[:40]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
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
