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
	if candidate.Status.Phase != "Succeeded" && candidate.Status.Phase != "Completed" {
		msg := candidate.Status.Message
		if msg == "" {
			msg = "phase=" + candidate.Status.Phase
		}
		return false, fmt.Sprintf("qualification benchmark did not complete (%s)", msg)
	}
	if baseline == nil || (baseline.Status.Phase != "Succeeded" && baseline.Status.Phase != "Completed") {
		return true, fmt.Sprintf("qualification benchmark %q completed (no baseline comparison)", candidate.Name)
	}

	maxTTFT := defaultMaxTTFTRegressionPct
	maxThroughput := defaultMaxThroughputRegressionPct
	maxQuality := defaultMaxQualityRegressionPct
	if thresholds != nil {
		if thresholds.MaxTTFTRegressionPercent != nil {
			maxTTFT = *thresholds.MaxTTFTRegressionPercent
		}
		if thresholds.MaxThroughputRegressionPercent != nil {
			maxThroughput = *thresholds.MaxThroughputRegressionPercent
		}
		if thresholds.MaxQualityRegressionPercent != nil {
			maxQuality = *thresholds.MaxQualityRegressionPercent
		}
	}

	var failures []string
	var notes []string

	// 1. TTFT p95 regression check (higher is worse).
	if candidate.Status.Performance != nil && baseline.Status.Performance != nil {
		baseTTFT := baseline.Status.Performance.TTFTP95Ms
		candTTFT := candidate.Status.Performance.TTFTP95Ms
		if baseTTFT > 0 && candTTFT > 0 {
			deltaPct := ((candTTFT - baseTTFT) / baseTTFT) * 100.0
			notes = append(notes, fmt.Sprintf("TTFT %+.1f%%", deltaPct))
			if deltaPct > maxTTFT {
				failures = append(failures, fmt.Sprintf("TTFT p95 regressed %+.1f%% (%.0fms -> %.0fms, max +%.1f%%)", deltaPct, baseTTFT, candTTFT, maxTTFT))
			}
		}

		// 2. Throughput regression check (lower is worse).
		baseTok := baseline.Status.Performance.SingleStreamTokPerSec
		candTok := candidate.Status.Performance.SingleStreamTokPerSec
		if baseTok <= 0 || candTok <= 0 {
			baseTok = baseline.Status.Performance.PeakTokPerSec
			candTok = candidate.Status.Performance.PeakTokPerSec
		}
		if baseTok > 0 && candTok > 0 {
			dropPct := ((baseTok - candTok) / baseTok) * 100.0
			notes = append(notes, fmt.Sprintf("tok/s %+.1f%%", -dropPct))
			if dropPct > maxThroughput {
				failures = append(failures, fmt.Sprintf("throughput regressed -%.1f%% (%.1f -> %.1f tok/s, max -%.1f%%)", dropPct, baseTok, candTok, maxThroughput))
			}
		}
	}

	// 3. Quality score regression check (percentage points on 0..100 scale; lower is worse).
	if candidate.Status.Quality != nil && baseline.Status.Quality != nil &&
		candidate.Status.Quality.TotalCount > 0 && baseline.Status.Quality.TotalCount > 0 {
		dropPP := baseline.Status.Quality.OverallScore - candidate.Status.Quality.OverallScore
		notes = append(notes, fmt.Sprintf("quality %+.1fpp", -dropPP))
		if dropPP > maxQuality {
			failures = append(failures, fmt.Sprintf("quality dropped -%.1fpp (%.1f -> %.1f, max -%.1fpp)", dropPP, baseline.Status.Quality.OverallScore, candidate.Status.Quality.OverallScore, maxQuality))
		}
	}

	if len(failures) > 0 {
		return false, "Rejected vs " + baseline.Name + ": " + strings.Join(failures, "; ")
	}
	if len(notes) > 0 {
		return true, fmt.Sprintf("Qualified vs %s (%s)", baseline.Name, strings.Join(notes, ", "))
	}
	return true, fmt.Sprintf("Qualified vs %s", baseline.Name)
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
