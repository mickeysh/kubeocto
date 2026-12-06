package controller

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestEvaluateQualificationPassAndReject(t *testing.T) {
	base := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen-baseline"},
		Status: v1alpha1.ModelBenchmarkStatus{
			Phase: "Succeeded",
			Performance: &v1alpha1.BenchmarkPerfResult{
				TTFTP95Ms:             820,
				SingleStreamTokPerSec: 180,
			},
			Quality: &v1alpha1.BenchmarkQualityResult{
				OverallScore: 94.0,
				TotalCount:   10,
			},
		},
	}

	// Pass case: faster throughput, slight TTFT increase within 15%, same quality.
	good := base.DeepCopy()
	good.Name = "qwen-cand-good"
	good.Status.Performance.TTFTP95Ms = 880
	good.Status.Performance.SingleStreamTokPerSec = 195
	ok, msg := EvaluateQualification(good, base, nil)
	if !ok {
		t.Fatalf("expected pass, got fail: %s", msg)
	}

	// Reject case: TTFT p95 worsens 820 -> 1240ms (+51.2% > 15%).
	slowTTFT := base.DeepCopy()
	slowTTFT.Name = "qwen-cand-slow"
	slowTTFT.Status.Performance.TTFTP95Ms = 1240
	slowTTFT.Status.Performance.SingleStreamTokPerSec = 195
	ok, msg = EvaluateQualification(slowTTFT, base, nil)
	if ok || !strings.Contains(msg, "TTFT p95 regressed") {
		t.Fatalf("expected TTFT regression rejection, got ok=%v msg=%q", ok, msg)
	}

	// Reject case: quality drops 94 -> 90 (-4pp > 2pp).
	lowQual := base.DeepCopy()
	lowQual.Status.Quality.OverallScore = 90.0
	ok, msg = EvaluateQualification(lowQual, base, nil)
	if ok || !strings.Contains(msg, "quality dropped") {
		t.Fatalf("expected quality rejection, got ok=%v msg=%q", ok, msg)
	}
}

func TestCronParserAndNextCronTime(t *testing.T) {
	base := time.Date(2026, 12, 6, 10, 12, 0, 0, time.UTC)

	next, err := NextCronTime("*/15 * * * *", base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := time.Date(2026, 12, 6, 10, 15, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v, want %v", next, want)
	}

	nextDaily, err := NextCronTime("@daily", base)
	if err != nil {
		t.Fatalf("unexpected error for @daily: %v", err)
	}
	wantDaily := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	if !nextDaily.Equal(wantDaily) {
		t.Fatalf("got %v, want %v", nextDaily, wantDaily)
	}

	if _, err := ParseCron("invalid cron"); err == nil {
		t.Fatalf("expected error for invalid cron")
	}
}
