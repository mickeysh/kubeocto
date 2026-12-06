package benchmark

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func newMockSSEServer(coldDelay, warmDelay time.Duration) *httptest.Server {
	var calls atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 && coldDelay > 0 {
			time.Sleep(coldDelay)
		} else if warmDelay > 0 {
			time.Sleep(warmDelay)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 4; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"tok%d \"}}]}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func TestRunKVCacheTierBenchmark(t *testing.T) {
	srv := newMockSSEServer(45*time.Millisecond, 5*time.Millisecond)
	defer srv.Close()

	res, err := RunKVCache(context.Background(), TargetConfig{BaseURL: srv.URL, ModelID: "test-model"}, &v1alpha1.BenchmarkKVCacheSpec{
		Enabled:        true,
		TierLabel:      "local-nvme",
		ContextLengths: []int{2048},
		Repeats:        2,
		Concurrency:    1,
	}, nil)
	if err != nil {
		t.Fatalf("RunKVCache failed: %v", err)
	}
	if res.TierLabel != "local-nvme" || len(res.Points) != 1 {
		t.Fatalf("unexpected kv-cache result: %+v", res)
	}
	if res.AvgSpeedupFactor < 2.0 || res.AvgPrefillSavedPct < 50.0 {
		t.Fatalf("expected speedup >= 2x and saved >= 50%%, got %+v", res)
	}
}

func TestRunWorkloadAndCustomJSONL(t *testing.T) {
	srv := newMockSSEServer(5*time.Millisecond, 5*time.Millisecond)
	defer srv.Close()

	prompts := ParseCustomJSONLPrompts("{\"prompt\":\"Summarize RAG doc 1\"}\n{\"prompt\":\"Summarize RAG doc 2\"}\n")
	if len(prompts) != 2 {
		t.Fatalf("expected 2 parsed JSONL prompts, got %d", len(prompts))
	}

	res, err := RunWorkload(context.Background(), TargetConfig{BaseURL: srv.URL, ModelID: "test-model"}, &v1alpha1.BenchmarkWorkloadSpec{
		Profile:        "rag",
		ArrivalRateRPS: 50,
		TotalRequests:  4,
		TTFTBudgetMs:   1000,
		TPOTBudgetMs:   200,
		ServerWatts:    120,
		CostPerHourUSD: 2.0,
	}, prompts, nil)
	if err != nil {
		t.Fatalf("RunWorkload failed: %v", err)
	}
	if res.SuccessfulRequests != 4 || res.SLOCompliancePct < 99.0 || res.GoodputRPS <= 0 {
		t.Fatalf("unexpected workload result: %+v", res)
	}
	if res.EnergyJPerToken <= 0 || res.CostPer1MTokensUSD <= 0 {
		t.Fatalf("expected energy and cost estimates > 0, got %+v", res)
	}
}

func TestPluggableRunnerContract(t *testing.T) {
	bench := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-run", Namespace: "models"},
		Spec: v1alpha1.ModelBenchmarkSpec{
			ModelRef: "qwen4",
			Suite:    "custom-runner",
			Runner:   &v1alpha1.BenchmarkRunnerSpec{Image: "ghcr.io/example/aiperf-runner:v1"},
		},
	}
	job, err := BuildPluggableRunnerJob(bench, RunnerInputSpec{
		BenchmarkName: "custom-run",
		Namespace:     "models",
		Endpoint:      "http://qwen4:8000",
		ModelID:       "Qwen/Qwen4",
		Suite:         "custom-runner",
	}, "tok123")
	if err != nil {
		t.Fatalf("BuildPluggableRunnerJob failed: %v", err)
	}
	if job.Labels["kubeocto.io/job-kind"] != "benchmark-runner" {
		t.Fatalf("expected benchmark-runner label, got %v", job.Labels)
	}

	logs := "starting runner...\n" + RunnerResultStart + "\n{\"performance\":{\"singleStreamTokPerSec\":88.5}}\n" + RunnerResultEnd + "\ndone"
	parsed, err := ParseRunnerOutput(logs)
	if err != nil || parsed.Performance == nil || parsed.Performance.SingleStreamTokPerSec != 88.5 {
		t.Fatalf("ParseRunnerOutput failed: err=%v parsed=%+v", err, parsed)
	}
	if !strings.Contains(job.Spec.Template.Spec.Containers[0].Env[0].Value, `"modelId":"Qwen/Qwen4"`) {
		t.Fatalf("expected serialized RunnerInputSpec in env")
	}
}
