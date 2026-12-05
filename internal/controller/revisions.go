package controller

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	defaultRevisionHistoryLimit = 10
	maxRevisionHistoryLimit     = 20
)

// recordModelRevision snapshots model.Spec into model.Status.Revisions whenever specHash changes.
func recordModelRevision(model *v1alpha1.Model, specHash string) {
	if model == nil || specHash == "" {
		return
	}
	if len(model.Status.Revisions) > 0 && model.Status.Revisions[0].SpecHash == specHash {
		return
	}

	raw, err := json.Marshal(model.Spec)
	if err != nil {
		return
	}

	var nextRev int32 = 1
	summary := "initial revision"
	if len(model.Status.Revisions) > 0 {
		nextRev = model.Status.Revisions[0].Revision + 1
		if model.Status.Revisions[0].Outcome == "" || model.Status.Revisions[0].Outcome == "Pending" {
			model.Status.Revisions[0].Outcome = "Superseded"
		}
		summary = summarizeSpecDiff(model.Status.Revisions[0].SpecJSON, string(raw))
	}

	rev := v1alpha1.ModelRevision{
		Revision:  nextRev,
		SpecHash:  specHash,
		Timestamp: metav1.Now(),
		Summary:   summary,
		Outcome:   "Pending",
		SpecJSON:  string(raw),
	}

	limit := defaultRevisionHistoryLimit
	if model.Spec.RevisionHistoryLimit != nil && *model.Spec.RevisionHistoryLimit > 0 {
		limit = int(*model.Spec.RevisionHistoryLimit)
		if limit > maxRevisionHistoryLimit {
			limit = maxRevisionHistoryLimit
		}
	}

	revs := make([]v1alpha1.ModelRevision, 0, len(model.Status.Revisions)+1)
	revs = append(revs, rev)
	revs = append(revs, model.Status.Revisions...)
	if len(revs) > limit {
		revs = revs[:limit]
	}
	model.Status.Revisions = revs
}

// updateRevisionOutcome updates the outcome of the revision matching specHash.
func updateRevisionOutcome(model *v1alpha1.Model, specHash, outcome string) {
	if model == nil || specHash == "" || outcome == "" {
		return
	}
	for i := range model.Status.Revisions {
		if model.Status.Revisions[i].SpecHash == specHash {
			model.Status.Revisions[i].Outcome = outcome
			return
		}
	}
}

func summarizeSpecDiff(prevJSON, curJSON string) string {
	var prev, cur map[string]any
	if err := json.Unmarshal([]byte(prevJSON), &prev); err != nil {
		return "spec updated"
	}
	if err := json.Unmarshal([]byte(curJSON), &cur); err != nil {
		return "spec updated"
	}
	var changed []string
	seen := map[string]bool{}
	for k := range prev {
		seen[k] = true
	}
	for k := range cur {
		seen[k] = true
	}
	for k := range seen {
		if !reflect.DeepEqual(prev[k], cur[k]) {
			if k == "kubernetes" {
				changed = append(changed, diffKubernetesFields(prev[k], cur[k])...)
			} else {
				changed = append(changed, k)
			}
		}
	}
	if len(changed) == 0 {
		return "spec updated"
	}
	sort.Strings(changed)
	if len(changed) > 5 {
		return strings.Join(changed[:5], ", ") + "…"
	}
	return strings.Join(changed, ", ")
}

func diffKubernetesFields(prevAny, curAny any) []string {
	pm, ok1 := prevAny.(map[string]any)
	cm, ok2 := curAny.(map[string]any)
	if !ok1 || !ok2 {
		return []string{"kubernetes"}
	}
	pt := extractFirstContainer(pm)
	ct := extractFirstContainer(cm)
	if pt == nil || ct == nil {
		return []string{"kubernetes"}
	}
	var out []string
	for _, field := range []string{"image", "args", "command", "env", "resources", "volumeMounts"} {
		if !reflect.DeepEqual(pt[field], ct[field]) {
			out = append(out, field)
		}
	}
	if len(out) == 0 {
		return []string{"template"}
	}
	return out
}

func extractFirstContainer(k8sMap map[string]any) map[string]any {
	tpl, _ := k8sMap["template"].(map[string]any)
	spec, _ := tpl["spec"].(map[string]any)
	ctrs, _ := spec["containers"].([]any)
	if len(ctrs) == 0 {
		return nil
	}
	first, _ := ctrs[0].(map[string]any)
	return first
}
