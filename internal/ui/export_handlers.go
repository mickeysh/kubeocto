package ui

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/domain"
)

func parseExportOptionsFromQuery(r *http.Request) domain.ExportOptions {
	opts := domain.DefaultExportOptions()
	q := r.URL.Query()
	if strings.EqualFold(q.Get("portable"), "true") || q.Get("portable") == "1" {
		opts.Portable = true
	}
	if strings.EqualFold(q.Get("service"), "false") || q.Get("service") == "0" {
		opts.IncludeService = false
	}
	if strings.EqualFold(q.Get("kvPvc"), "false") || q.Get("kvPvc") == "0" {
		opts.IncludeKVOffloadPVC = false
	}
	if ns := strings.TrimSpace(q.Get("namespace")); ns != "" {
		opts.Namespace = ns
	}
	return opts
}

// handleExportModelK8s exports an existing Model CR from the cluster as standalone
// Kubernetes manifests (apps/v1 Deployment + v1 Service + optional KV-offload PVC)
// that can be applied on any cluster without KubeOcto installed.
func (s *Server) handleExportModelK8s(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}

	servers := map[string]*v1alpha1.ModelServer{}
	for _, ref := range m.Spec.ServerRefs {
		var srv v1alpha1.ModelServer
		if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: ref}, &srv); err == nil {
			cp := srv
			servers[ref] = &cp
		}
	}

	var mc *v1alpha1.ModelCache
	if m.Spec.CacheRef != nil && strings.TrimSpace(m.Spec.CacheRef.Name) != "" {
		var c v1alpha1.ModelCache
		if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: strings.TrimSpace(m.Spec.CacheRef.Name)}, &c); err == nil {
			mc = &c
		}
	}

	opts := parseExportOptionsFromQuery(r)
	out, err := domain.ExportStandaloneYAML(&m, servers, mc, opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	if strings.EqualFold(r.URL.Query().Get("download"), "true") || r.URL.Query().Get("download") == "1" {
		safeName := strings.ReplaceAll(name, "\"", "")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName+"-k8s.yaml"))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// handleExportRawModelK8s accepts a KubeOcto Model YAML (or multi-doc YAML containing
// Model + optional ModelServer/ModelCache documents) and returns standalone Kubernetes
// Deployment + Service YAML.
func (s *Server) handleExportRawModelK8s(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	opts := parseExportOptionsFromQuery(r)
	out, err := domain.ParseAndExportYAML(raw, opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
