package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/controller"
)

// handleModelPreFlight runs dry-run pre-flight checks for a candidate Model JSON or YAML spec.
func (s *Server) handleModelPreFlight(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var m v1alpha1.Model
	if err := yaml.Unmarshal(raw, &m); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid model manifest: "+err.Error())
		return
	}
	if m.Namespace == "" {
		m.Namespace = r.URL.Query().Get("namespace")
	}
	if m.Namespace == "" {
		m.Namespace = "default"
	}
	res := controller.RunPreFlight(r.Context(), s.Client, &m)
	writeJSON(w, http.StatusOK, res)
}

type modelRevisionView struct {
	Revision  int32  `json:"revision"`
	SpecHash  string `json:"specHash"`
	Timestamp string `json:"timestamp"`
	Summary   string `json:"summary,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	SpecYAML  string `json:"specYAML"`
}

func (s *Server) handleListModelRevisions(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	curYAMLBytes, _ := yaml.Marshal(m.Spec)
	items := make([]modelRevisionView, 0, len(m.Status.Revisions))
	for _, rev := range m.Status.Revisions {
		specYAML := ""
		if rev.SpecJSON != "" {
			if y, err := yaml.JSONToYAML([]byte(rev.SpecJSON)); err == nil {
				specYAML = string(y)
			}
		}
		items = append(items, modelRevisionView{
			Revision:  rev.Revision,
			SpecHash:  rev.SpecHash,
			Timestamp: rev.Timestamp.UTC().Format("2006-01-02T15:04:05Z"),
			Summary:   rev.Summary,
			Outcome:   rev.Outcome,
			SpecYAML:  specYAML,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"currentYAML": string(curYAMLBytes),
		"items":       items,
	})
}

func (s *Server) handleRevertModelRevision(w http.ResponseWriter, r *http.Request) {
	ns, name, revStr := r.PathValue("ns"), r.PathValue("name"), r.PathValue("rev")
	revNum, err := strconv.Atoi(revStr)
	if err != nil || revNum <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid revision number")
		return
	}
	var m v1alpha1.Model
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	var target *v1alpha1.ModelRevision
	for i := range m.Status.Revisions {
		if int(m.Status.Revisions[i].Revision) == revNum {
			target = &m.Status.Revisions[i]
			break
		}
	}
	if target == nil || target.SpecJSON == "" {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("revision %d not found", revNum))
		return
	}
	var restored v1alpha1.ModelSpec
	if err := json.Unmarshal([]byte(target.SpecJSON), &restored); err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to decode revision spec: "+err.Error())
		return
	}
	m.Spec = restored
	if err := s.Client.Update(r.Context(), &m); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Clear rolled-back annotation on any owned Deployments so the reverted spec reconciles cleanly.
	var deps appsv1.DeploymentList
	if err := s.Client.List(r.Context(), &deps, client.InNamespace(ns)); err == nil {
		for i := range deps.Items {
			d := &deps.Items[i]
			if d.Annotations["kubeocto.io/model"] == name && d.Annotations["kubeocto.io/rolled-back-spec-hash"] != "" {
				delete(d.Annotations, "kubeocto.io/rolled-back-spec-hash")
				_ = s.Client.Update(r.Context(), d)
			}
		}
	}
	writeJSON(w, http.StatusOK, m)
}
