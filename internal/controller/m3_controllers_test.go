package controller

import (
	"strings"
	"testing"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBuildTrialMatrixAndApplyArgs(t *testing.T) {
	matrix := BuildTrialMatrix(v1alpha1.OptimizationSearchSpace{
		GPUMemoryUtilization: []string{"0.85", "0.92"},
		MaxNumSeqs:           []int{32, 64},
		KVCacheDtype:         []string{"auto", "fp8"},
		MaxTrials:            5,
	})
	if len(matrix) != 5 {
		t.Fatalf("expected maxTrials=5, got %d", len(matrix))
	}
	tTrue := true
	args := []string{"--model", "Qwen/Qwen3-8B", "--gpu-memory-utilization", "0.80", "--max-num-seqs=16", "--no-enable-prefix-caching"}
	patched := ApplyTrialParamsToArgs(args, v1alpha1.OptimizationTrialParams{
		GPUMemoryUtilization: "0.92",
		MaxNumSeqs:           64,
		KVCacheDtype:         "fp8",
		PrefixCaching:        &tTrue,
	})
	joined := strings.Join(patched, " ")
	if strings.Contains(joined, "0.80") || strings.Contains(joined, "=16") || strings.Contains(joined, "--no-enable-prefix-caching") {
		t.Fatalf("old flags were not replaced: %s", joined)
	}
	if !strings.Contains(joined, "--gpu-memory-utilization 0.92") || !strings.Contains(joined, "--max-num-seqs 64") || !strings.Contains(joined, "--kv-cache-dtype fp8") || !strings.Contains(joined, "--enable-prefix-caching") {
		t.Fatalf("missing expected patched flags: %s", joined)
	}
}

func TestEvaluateTrialsAndPareto(t *testing.T) {
	trials := []v1alpha1.OptimizationTrialResult{
		{Index: 0, Phase: "Succeeded", DecodeTokPerSec: 40, PeakTokPerSec: 200, TTFTP95Ms: 300, QualityScore: 90},
		{Index: 1, Phase: "Succeeded", DecodeTokPerSec: 50, PeakTokPerSec: 320, TTFTP95Ms: 450, QualityScore: 92},
		{Index: 2, Phase: "Succeeded", DecodeTokPerSec: 42, PeakTokPerSec: 210, TTFTP95Ms: 500, QualityScore: 91}, // dominated by #1
		{Index: 3, Phase: "Succeeded", DecodeTokPerSec: 60, PeakTokPerSec: 400, TTFTP95Ms: 900, QualityScore: 92}, // violates MaxTTFTP95Ms
	}
	rec := EvaluateTrialsAndPareto(trials, "maximize-throughput", &v1alpha1.OptimizationConstraints{
		MaxTTFTP95Ms:    600,
		MinQualityScore: 85,
	})
	if rec == nil || *rec != 1 {
		t.Fatalf("expected recommended trial 1, got %v", rec)
	}
	if trials[3].ConstraintsMet {
		t.Fatalf("expected trial 3 to fail TTFT constraint")
	}
	if !trials[0].ParetoOptimal || !trials[1].ParetoOptimal || trials[2].ParetoOptimal {
		t.Fatalf("unexpected pareto flags: t0=%v t1=%v t2=%v", trials[0].ParetoOptimal, trials[1].ParetoOptimal, trials[2].ParetoOptimal)
	}
}

func TestBuildLiteLLMYAML(t *testing.T) {
	ep := &v1alpha1.ModelEndpoint{
		ObjectMeta: metav1.ObjectMeta{Name: "chat-large", Namespace: "models"},
		Spec: v1alpha1.ModelEndpointSpec{
			LogicalName: "octo/chat-large",
			Adapter:     "litellm",
			LiteLLM:     &v1alpha1.ModelEndpointLiteLLMSpec{RouterStrategy: "latency-based-routing"},
		},
	}
	backends := []v1alpha1.ModelEndpointBackendStatus{
		{ModelRef: "qwen-gpu-1", ModelID: "Qwen/Qwen3-32B", Endpoint: "http://qwen-gpu-1.models.svc.cluster.local:8000", Healthy: true, Weight: 80, Priority: 1},
		{ModelRef: "qwen-down", ModelID: "Qwen/Qwen3-32B", Endpoint: "http://qwen-down.models.svc.cluster.local:8000", Healthy: false, Weight: 20, Priority: 1},
		{ModelRef: "qwen-mac", ModelID: "Qwen3-32B-4bit", Endpoint: "http://omlx.models.svc.cluster.local:8005", Healthy: true, Weight: 100, Priority: 2, Fallback: true},
	}
	y := BuildLiteLLMYAML(ep, backends)
	if !strings.Contains(y, "model_name: octo/chat-large") || !strings.Contains(y, "octo/chat-large-fallback") || !strings.Contains(y, "fallbacks:") {
		t.Fatalf("unexpected LiteLLM YAML:\n%s", y)
	}
	if strings.Contains(y, "qwen-down") {
		t.Fatalf("unhealthy backend should be excluded from LiteLLM YAML:\n%s", y)
	}
}

func TestOmlxOptimizationMatrixAndSettings(t *testing.T) {
	matrix := BuildTrialMatrix(v1alpha1.OptimizationSearchSpace{
		MaxContextWindow:   []int{16384, 32768},
		EnableThinking:     []bool{true, false},
		Qwen4PleSSDOffload: []bool{false, true},
		MaxTrials:          6,
	})
	if len(matrix) != 6 {
		t.Fatalf("expected 6 oMLX trials, got %d", len(matrix))
	}
	fFalse := false
	fTrue := true
	patched := ApplyTrialParamsToOmlxSettings(nil, v1alpha1.OptimizationTrialParams{
		MaxContextWindow:   32768,
		EnableThinking:     &fFalse,
		Qwen4PleSSDOffload: &fTrue,
		Temperature:        "0.6",
	})
	s := string(patched.Raw)
	if !strings.Contains(s, `"max_context_window":32768`) || !strings.Contains(s, `"enable_thinking":false`) || !strings.Contains(s, `"qwen4_ple_ssd_offload":true`) || !strings.Contains(s, `"temperature":0.6`) {
		t.Fatalf("unexpected oMLX settings JSON: %s", s)
	}
}

