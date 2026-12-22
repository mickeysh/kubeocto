package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	defaultMaxTTFTRegressionPct       = 15.0
	defaultMaxThroughputRegressionPct = 10.0
	defaultMaxQualityRegressionPct    = 2.0
)

// EvaluateQualification compares a completed candidate ModelBenchmark against an optional baseline
// using the configured regression thresholds.
func EvaluateQualification(candidate, baseline *v1alpha1.ModelBenchmark, thresholds *v1alpha1.QualificationThresholds) (bool, string) {
	if candidate == nil {
		return false, "qualification benchmark missing"
	}
	if !isBenchmarkComplete(candidate) {
		msg := candidate.Status.Message
		if msg == "" {
			msg = "phase=" + candidate.Status.Phase
		}
		return false, fmt.Sprintf("qualification benchmark did not complete (%s)", msg)
	}
	if !isBenchmarkComplete(baseline) {
		return true, fmt.Sprintf("qualification benchmark %q completed (no baseline comparison)", candidate.Name)
	}

	maxTTFT, maxThroughput, maxQuality := resolveQualificationThresholds(thresholds)
	var failures, notes []string
	checkPerfQualification(candidate.Status.Performance, baseline.Status.Performance, maxTTFT, maxThroughput, &notes, &failures)
	checkQualityQualification(candidate.Status.Quality, baseline.Status.Quality, maxQuality, &notes, &failures)

	if len(failures) > 0 {
		return false, "Rejected vs " + baseline.Name + ": " + strings.Join(failures, "; ")
	}
	if len(notes) > 0 {
		return true, fmt.Sprintf("Qualified vs %s (%s)", baseline.Name, strings.Join(notes, ", "))
	}
	return true, fmt.Sprintf("Qualified vs %s", baseline.Name)
}

func isBenchmarkComplete(b *v1alpha1.ModelBenchmark) bool {
	return b != nil && (b.Status.Phase == "Succeeded" || b.Status.Phase == "Completed")
}

func resolveQualificationThresholds(t *v1alpha1.QualificationThresholds) (float64, float64, float64) {
	maxTTFT := defaultMaxTTFTRegressionPct
	maxThroughput := defaultMaxThroughputRegressionPct
	maxQuality := defaultMaxQualityRegressionPct
	if t == nil {
		return maxTTFT, maxThroughput, maxQuality
	}
	if t.MaxTTFTRegressionPercent != nil {
		maxTTFT = *t.MaxTTFTRegressionPercent
	}
	if t.MaxThroughputRegressionPercent != nil {
		maxThroughput = *t.MaxThroughputRegressionPercent
	}
	if t.MaxQualityRegressionPercent != nil {
		maxQuality = *t.MaxQualityRegressionPercent
	}
	return maxTTFT, maxThroughput, maxQuality
}

func checkPerfQualification(cand, base *v1alpha1.BenchmarkPerfResult, maxTTFT, maxThroughput float64, notes, failures *[]string) {
	if cand == nil || base == nil {
		return
	}
	if base.TTFTP95Ms > 0 && cand.TTFTP95Ms > 0 {
		deltaPct := ((cand.TTFTP95Ms - base.TTFTP95Ms) / base.TTFTP95Ms) * 100.0
		*notes = append(*notes, fmt.Sprintf("TTFT %+.1f%%", deltaPct))
		if deltaPct > maxTTFT {
			*failures = append(*failures, fmt.Sprintf("TTFT p95 regressed %+.1f%% (%.0fms -> %.0fms, max +%.1f%%)", deltaPct, base.TTFTP95Ms, cand.TTFTP95Ms, maxTTFT))
		}
	}
	baseTok, candTok := base.SingleStreamTokPerSec, cand.SingleStreamTokPerSec
	if baseTok <= 0 || candTok <= 0 {
		baseTok, candTok = base.PeakTokPerSec, cand.PeakTokPerSec
	}
	if baseTok > 0 && candTok > 0 {
		dropPct := ((baseTok - candTok) / baseTok) * 100.0
		*notes = append(*notes, fmt.Sprintf("tok/s %+.1f%%", -dropPct))
		if dropPct > maxThroughput {
			*failures = append(*failures, fmt.Sprintf("throughput regressed -%.1f%% (%.1f -> %.1f tok/s, max -%.1f%%)", dropPct, baseTok, candTok, maxThroughput))
		}
	}
}

func checkQualityQualification(cand, base *v1alpha1.BenchmarkQualityResult, maxQuality float64, notes, failures *[]string) {
	if cand == nil || base == nil || cand.TotalCount <= 0 || base.TotalCount <= 0 {
		return
	}
	dropPP := base.OverallScore - cand.OverallScore
	*notes = append(*notes, fmt.Sprintf("quality %+.1fpp", -dropPP))
	if dropPP > maxQuality {
		*failures = append(*failures, fmt.Sprintf("quality dropped -%.1fpp (%.1f -> %.1f, max -%.1fpp)", dropPP, base.OverallScore, cand.OverallScore, maxQuality))
	}
}

// reconcileQualification ensures a qualification ModelBenchmark runs for the current specHash
// once the Model is Ready, and returns (requeueAfter, shouldRollback, message).
func (r *ModelReconciler) reconcileQualification(ctx context.Context, model *v1alpha1.Model, specHash string) (time.Duration, bool, string) {
	q := model.Spec.Qualification
	if q == nil || !q.Enabled || !model.Status.Ready || model.Spec.State == v1alpha1.ModelStateUnloaded {
		return 0, false, ""
	}
	if model.Status.Qualification != nil && model.Status.Qualification.SpecHash == specHash {
		if model.Status.Qualification.State == "Qualified" || model.Status.Qualification.State == "Failed" {
			return 0, false, ""
		}
	}

	shortHash := specHash
	if len(shortHash) > 8 {
		shortHash = shortHash[:8]
	}
	benchName := fmt.Sprintf("%s-qual-%s", model.Name, shortHash)
	if len(benchName) > 63 {
		benchName = benchName[:63]
	}
	suite := strings.TrimSpace(q.Suite)
	if suite == "" {
		suite = "quick"
	}

	var cand v1alpha1.ModelBenchmark
	err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: benchName}, &cand)
	if apierrors.IsNotFound(err) {
		cand = v1alpha1.ModelBenchmark{
			ObjectMeta: metav1.ObjectMeta{
				Name:      benchName,
				Namespace: model.Namespace,
				Labels: map[string]string{
					"kubeocto.io/qualification": "true",
					"kubeocto.io/model":         model.Name,
				},
			},
			Spec: v1alpha1.ModelBenchmarkSpec{
				ModelRef: model.Name,
				Suite:    suite,
				Tag:      "qualification:" + shortHash,
			},
		}
		if r.Scheme != nil {
			_ = controllerutil.SetControllerReference(model, &cand, r.Scheme)
		}
		if err := r.Create(ctx, &cand); err != nil {
			return 15 * time.Second, false, fmt.Sprintf("failed to create qualification benchmark: %v", err)
		}
		model.Status.Qualification = &v1alpha1.QualificationStatus{
			State:         "Running",
			SpecHash:      specHash,
			BenchmarkName: benchName,
			BaselineName:  q.BaselineBenchmarkRef,
			Message:       fmt.Sprintf("Running qualification suite %q (%s)", suite, benchName),
		}
		return 10 * time.Second, false, ""
	}
	if err != nil {
		return 10 * time.Second, false, ""
	}

	if cand.Status.Phase != "Succeeded" && cand.Status.Phase != "Completed" && cand.Status.Phase != "Failed" {
		model.Status.Qualification = &v1alpha1.QualificationStatus{
			State:         "Running",
			SpecHash:      specHash,
			BenchmarkName: benchName,
			BaselineName:  q.BaselineBenchmarkRef,
			Message:       fmt.Sprintf("Qualification %q in progress (%d%%)", benchName, cand.Status.Progress),
		}
		return 10 * time.Second, false, ""
	}

	var baseline *v1alpha1.ModelBenchmark
	if ref := strings.TrimSpace(q.BaselineBenchmarkRef); ref != "" {
		var b v1alpha1.ModelBenchmark
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: ref}, &b); err == nil {
			baseline = &b
		}
	}

	passed, verdict := EvaluateQualification(&cand, baseline, q.Thresholds)
	now := metav1.Now()
	state := "Qualified"
	outcome := "Qualified"
	shouldRollback := false
	if !passed {
		state = "Failed"
		outcome = "QualificationFailed"
		if q.RollbackOnFailure == nil || *q.RollbackOnFailure {
			shouldRollback = true
		}
	}
	model.Status.Qualification = &v1alpha1.QualificationStatus{
		State:         state,
		SpecHash:      specHash,
		BenchmarkName: benchName,
		BaselineName:  q.BaselineBenchmarkRef,
		Message:       verdict,
		EvaluatedAt:   &now,
	}
	updateRevisionOutcome(model, specHash, outcome)
	return 0, shouldRollback, verdict
}
