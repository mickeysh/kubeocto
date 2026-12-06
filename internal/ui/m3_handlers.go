package ui

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func (s *Server) handleListOptimizations(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	var list v1alpha1.ModelOptimizationList
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].CreationTimestamp.After(list.Items[j].CreationTimestamp.Time)
	})
	writeJSON(w, http.StatusOK, list.Items)
}

type createOptimizationRequest struct {
	Namespace      string                           `json:"namespace"`
	Name           string                           `json:"name,omitempty"`
	ModelRef       string                           `json:"modelRef"`
	ServerRef      string                           `json:"serverRef,omitempty"`
	Objective      string                           `json:"objective,omitempty"`
	BenchmarkSuite string                           `json:"benchmarkSuite,omitempty"`
	AutoApply      bool                             `json:"autoApply,omitempty"`
	Constraints    *v1alpha1.OptimizationConstraints `json:"constraints,omitempty"`
	SearchSpace    v1alpha1.OptimizationSearchSpace `json:"searchSpace"`
}

func (s *Server) handleCreateOptimization(w http.ResponseWriter, r *http.Request) {
	var req createOptimizationRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.ModelRef == "" {
		writeErr(w, http.StatusBadRequest, "namespace and modelRef are required")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		base := strings.ToLower(strings.ReplaceAll(req.ModelRef, ".", "-"))
		if len(base) > 36 {
			base = base[:36]
		}
		name = fmt.Sprintf("opt-%s-%s", strings.TrimRight(base, "-"), time.Now().UTC().Format("0102-150405"))
	}
	obj := req.Objective
	if obj == "" {
		obj = "maximize-throughput"
	}
	suite := req.BenchmarkSuite
	if suite == "" {
		suite = "quick"
	}
	cr := &v1alpha1.ModelOptimization{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: req.Namespace},
		Spec: v1alpha1.ModelOptimizationSpec{
			ModelRef:       req.ModelRef,
			ServerRef:      req.ServerRef,
			Objective:      obj,
			BenchmarkSuite: suite,
			AutoApply:      req.AutoApply,
			Constraints:    req.Constraints,
			SearchSpace:    req.SearchSpace,
		},
	}
	if err := s.Client.Create(r.Context(), cr); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, cr)
}

func (s *Server) handleApplyOptimization(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var req struct {
		TrialIndex *int `json:"trialIndex"`
	}
	_ = decodeJSON(r.Body, &req)

	var opt v1alpha1.ModelOptimization
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &opt); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	idx := req.TrialIndex
	if idx == nil {
		idx = opt.Status.RecommendedTrial
	}
	if idx == nil {
		writeErr(w, http.StatusBadRequest, "no recommended or specified trialIndex to apply")
		return
	}
	opt.Spec.ApplyTrialIndex = idx
	if err := s.Client.Update(r.Context(), &opt); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, opt)
}

func (s *Server) handleDeleteOptimization(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var opt v1alpha1.ModelOptimization
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &opt); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &opt); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

// --- ModelEndpoint handlers ---

func (s *Server) handleListEndpoints(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	var list v1alpha1.ModelEndpointList
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].Name < list.Items[j].Name
	})
	writeJSON(w, http.StatusOK, list.Items)
}

type createEndpointRequest struct {
	Namespace   string                           `json:"namespace"`
	Name        string                           `json:"name"`
	LogicalName string                           `json:"logicalName"`
	Adapter     string                           `json:"adapter,omitempty"`
	Backends    []v1alpha1.ModelEndpointBackend  `json:"backends"`
	LiteLLM     *v1alpha1.ModelEndpointLiteLLMSpec `json:"litellm,omitempty"`
	Gateway     *v1alpha1.ModelEndpointGatewaySpec `json:"gateway,omitempty"`
}

func (s *Server) handleCreateEndpoint(w http.ResponseWriter, r *http.Request) {
	var req createEndpointRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.Name == "" || req.LogicalName == "" || len(req.Backends) == 0 {
		writeErr(w, http.StatusBadRequest, "namespace, name, logicalName, and at least one backend are required")
		return
	}
	adapter := req.Adapter
	if adapter == "" {
		adapter = "litellm"
	}
	cr := &v1alpha1.ModelEndpoint{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: req.Namespace},
		Spec: v1alpha1.ModelEndpointSpec{
			LogicalName: req.LogicalName,
			Adapter:     adapter,
			Backends:    req.Backends,
			LiteLLM:     req.LiteLLM,
			Gateway:     req.Gateway,
		},
	}
	if err := s.Client.Create(r.Context(), cr); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, cr)
}

func (s *Server) handleDeleteEndpoint(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var ep v1alpha1.ModelEndpoint
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &ep); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &ep); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}
