package ui

import (
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/kserve"
)

func (s *Server) handleKServeStatus(w http.ResponseWriter, r *http.Request) {
	caps := kserve.DetectCapabilities(s.Client)
	writeJSON(w, http.StatusOK, caps)
}

func (s *Server) handleKServeRuntimes(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	if ns == "all" {
		ns = ""
	}
	runtimes, err := kserve.ListRuntimes(r.Context(), s.Client, ns)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if runtimes == nil {
		runtimes = []kserve.RuntimeInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runtimes})
}

type unmanagedKServeItem struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Ready     bool   `json:"ready"`
	Phase     string `json:"phase"`
	Endpoint  string `json:"endpoint,omitempty"`
}

func (s *Server) handleKServeUnmanaged(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}

	// Build set of KServe CRs already managed or adopted by a KubeOcto Model.
	managed := map[string]bool{}
	var models v1alpha1.ModelList
	if err := s.Client.List(ctx, &models, opts...); err == nil {
		for _, m := range models.Items {
			if m.Spec.Backend == v1alpha1.ModelBackendKServe {
				managed[m.Namespace+"/"+m.Name] = true
				if m.Spec.KServe != nil && m.Spec.KServe.AdoptExisting != nil && m.Spec.KServe.AdoptExisting.Name != "" {
					managed[m.Namespace+"/"+m.Spec.KServe.AdoptExisting.Name] = true
				}
			}
		}
	}

	var items []unmanagedKServeItem
	for _, listGVK := range []struct {
		kind string
		gvk  func() *unstructured.UnstructuredList
	}{
		{"InferenceService", func() *unstructured.UnstructuredList {
			l := &unstructured.UnstructuredList{}
			l.SetGroupVersionKind(kserve.InferenceServiceListGVK)
			return l
		}},
		{"LLMInferenceService", func() *unstructured.UnstructuredList {
			l := &unstructured.UnstructuredList{}
			l.SetGroupVersionKind(kserve.LLMInferenceServiceListGVK)
			return l
		}},
	} {
		list := listGVK.gvk()
		if err := s.Client.List(ctx, list, opts...); err != nil {
			continue
		}
		for i := range list.Items {
			u := &list.Items[i]
			if managed[u.GetNamespace()+"/"+u.GetName()] {
				continue
			}
			sum := kserve.ParseStatus(u)
			ep := sum.AddressURL
			if ep == "" {
				ep = sum.ExternalURL
			}
			items = append(items, unmanagedKServeItem{
				Kind:      listGVK.kind,
				Namespace: u.GetNamespace(),
				Name:      u.GetName(),
				Ready:     sum.Ready,
				Phase:     sum.Phase,
				Endpoint:  ep,
			})
		}
	}
	if items == nil {
		items = []unmanagedKServeItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
