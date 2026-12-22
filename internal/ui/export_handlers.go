package ui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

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
	if strings.EqualFold(q.Get("pvc"), "false") || q.Get("pvc") == "0" {
		opts.IncludePVCs = false
	}
	if strings.EqualFold(q.Get("kvPvc"), "false") || q.Get("kvPvc") == "0" {
		opts.IncludeKVOffloadPVC = false
	}
	if ns := strings.TrimSpace(q.Get("targetNamespace")); ns != "" {
		opts.Namespace = ns
	} else if ns := strings.TrimSpace(q.Get("namespace")); ns != "" && r.PathValue("name") != "" {
		// On single-model endpoint or POST raw endpoint, ?namespace= acts as the target override.
		opts.Namespace = ns
	}
	if f := strings.TrimSpace(q.Get("format")); f != "" {
		opts.Format = f
	}
	return opts
}

// collectExportDependencies fetches all ModelServers, ModelCaches, and connected PersistentVolumeClaims
// referenced by the given Models so the exported standalone YAML includes full PVC + scheduling fidelity.
func (s *Server) collectExportDependencies(ctx context.Context, models []*v1alpha1.Model) (
	map[string]*v1alpha1.ModelServer,
	map[string]*v1alpha1.ModelCache,
	map[string]*corev1.PersistentVolumeClaim,
) {
	servers := map[string]*v1alpha1.ModelServer{}
	caches := map[string]*v1alpha1.ModelCache{}
	pvcs := map[string]*corev1.PersistentVolumeClaim{}

	fetchPVC := func(ns, claim string) {
		claim = strings.TrimSpace(claim)
		if claim == "" {
			return
		}
		key := ns + "/" + claim
		if _, seen := pvcs[key]; seen {
			return
		}
		var p corev1.PersistentVolumeClaim
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: claim}, &p); err == nil {
			cp := p
			pvcs[key] = &cp
		}
	}

	for _, m := range models {
		if m == nil {
			continue
		}
		ns := m.Namespace
		if ns == "" {
			ns = "default"
		}
		for _, ref := range m.Spec.ServerRefs {
			key := ns + "/" + ref
			if _, seen := servers[key]; !seen {
				var srv v1alpha1.ModelServer
				if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref}, &srv); err == nil {
					cp := srv
					servers[key] = &cp
				}
			}
			if m.Spec.KVOffload != nil && m.Spec.KVOffload.Enabled {
				fetchPVC(ns, fmt.Sprintf("%s-%s-kv", m.Name, ref))
			}
		}
		if m.Spec.KVOffload != nil && m.Spec.KVOffload.Enabled {
			fetchPVC(ns, fmt.Sprintf("%s-kv", m.Name))
		}
		if m.Spec.CacheRef != nil && strings.TrimSpace(m.Spec.CacheRef.Name) != "" {
			cname := strings.TrimSpace(m.Spec.CacheRef.Name)
			key := ns + "/" + cname
			if _, seen := caches[key]; !seen {
				var c v1alpha1.ModelCache
				if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: cname}, &c); err == nil {
					cp := c
					caches[key] = &cp
				}
			}
			if mc := caches[key]; mc != nil {
				pvcName := mc.Status.PVCName
				if pvcName == "" {
					if mc.Spec.Storage.ExistingPVC != "" {
						pvcName = mc.Spec.Storage.ExistingPVC
					} else {
						pvcName = mc.Name
					}
				}
				fetchPVC(ns, pvcName)
			} else {
				fetchPVC(ns, cname)
			}
		}
		if m.Spec.Kubernetes != nil {
			for _, vol := range m.Spec.Kubernetes.Template.Spec.Volumes {
				if vol.PersistentVolumeClaim != nil {
					fetchPVC(ns, vol.PersistentVolumeClaim.ClaimName)
				}
			}
		}
	}
	return servers, caches, pvcs
}

// handleExportModelK8s exports a single Model CR from the cluster as standalone
// Kubernetes manifests (v1 PVC + apps/v1 Deployment + v1 Service) that can be
// applied on any cluster without KubeOcto installed.
func (s *Server) handleExportModelK8s(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}

	models := []*v1alpha1.Model{&m}
	servers, caches, pvcs := s.collectExportDependencies(r.Context(), models)
	opts := parseExportOptionsFromQuery(r)
	out, err := domain.ExportModelsStandaloneYAML(models, servers, caches, pvcs, opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	if strings.EqualFold(r.URL.Query().Get("download"), "true") || r.URL.Query().Get("download") == "1" {
		safeName := strings.ReplaceAll(name, "\"", "")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName+".yaml"))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// handleExportModelsK8s exports multiple Kubernetes-backed Model CRs from the cluster
// into a single combined multi-document Kubernetes YAML (with shared PVCs deduplicated).
//
// Query parameters:
//   - models: optional comma-separated list of "namespace/name" (or "name" using ?namespace=).
//     If omitted, exports all Kubernetes-backed Models (filtered by ?namespace= if provided).
//   - namespace: optional namespace filter when listing models (or default ns for unqualified names).
//   - targetNamespace: optional namespace override written into all exported manifests.
//   - portable: true|false
//   - pvc: true|false (default true)
//   - service: true|false (default true)
//   - download: true|false
func (s *Server) handleExportModelsK8s(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filterNS := strings.TrimSpace(q.Get("namespace"))
	modelsParam := strings.TrimSpace(q.Get("models"))

	var models []*v1alpha1.Model
	if modelsParam != "" {
		for _, rawRef := range strings.Split(modelsParam, ",") {
			ref := strings.TrimSpace(rawRef)
			if ref == "" {
				continue
			}
			ns, name := filterNS, ref
			if parts := strings.SplitN(ref, "/", 2); len(parts) == 2 {
				ns, name = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			}
			if ns == "" {
				ns = "default"
			}
			var m v1alpha1.Model
			if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
				writeErr(w, http.StatusNotFound, fmt.Sprintf("model %s/%s: %v", ns, name, err))
				return
			}
			cp := m
			models = append(models, &cp)
		}
	} else {
		var list v1alpha1.ModelList
		var listOpts []client.ListOption
		if filterNS != "" {
			listOpts = append(listOpts, client.InNamespace(filterNS))
		}
		if err := s.Client.List(r.Context(), &list, listOpts...); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		sort.Slice(list.Items, func(i, j int) bool {
			if list.Items[i].Namespace != list.Items[j].Namespace {
				return list.Items[i].Namespace < list.Items[j].Namespace
			}
			return list.Items[i].Name < list.Items[j].Name
		})
		for i := range list.Items {
			m := list.Items[i]
			if m.Spec.Kubernetes != nil && len(m.Spec.Kubernetes.Template.Spec.Containers) > 0 {
				models = append(models, &m)
			}
		}
	}

	if len(models) == 0 {
		writeErr(w, http.StatusBadRequest, "no Kubernetes-backed models matched for export")
		return
	}

	servers, caches, pvcs := s.collectExportDependencies(r.Context(), models)
	opts := parseExportOptionsFromQuery(r)
	out, err := domain.ExportModelsStandaloneYAML(models, servers, caches, pvcs, opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	if strings.EqualFold(q.Get("download"), "true") || q.Get("download") == "1" {
		fname := "kubeocto-models.yaml"
		if len(models) == 1 {
			fname = strings.ReplaceAll(models[0].Name, "\"", "") + ".yaml"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fname))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// handleExportRawModelK8s accepts a KubeOcto Model YAML (or multi-doc YAML containing
// multiple Models + optional ModelServer/ModelCache/PersistentVolumeClaim documents)
// and returns standalone Kubernetes PVC + Deployment + Service YAML.
func (s *Server) handleExportRawModelK8s(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	opts := parseExportOptionsFromQuery(r)
	if ns := strings.TrimSpace(r.URL.Query().Get("namespace")); ns != "" && opts.Namespace == "" {
		opts.Namespace = ns
	}
	out, err := domain.ParseAndExportYAML(raw, opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
