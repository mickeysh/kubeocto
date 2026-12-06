package domain

import (
	"testing"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestParseHFConfigJSONAndFootprint(t *testing.T) {
	raw := map[string]any{
		"model_type":              "qwen2_moe",
		"architectures":           []any{"Qwen2MoeForCausalLM"},
		"num_hidden_layers":       float64(48),
		"num_attention_heads":     float64(32),
		"num_key_value_heads":     float64(4),
		"hidden_size":             float64(4096),
		"head_dim":                float64(128),
		"max_position_embeddings": float64(131072),
		"num_local_experts":       float64(64),
		"num_experts_per_tok":     float64(8),
		"quantization_config": map[string]any{
			"quant_method": "fp8",
			"bits":         float64(8),
		},
	}

	cfg := ParseHFConfigJSON("Qwen/Qwen4-35B-A3B-FP8", raw)
	if !cfg.IsMoE || cfg.NumLocalExperts != 64 || cfg.QuantBits != 8 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if cfg.EstimatedParamsB != 35 {
		t.Fatalf("expected 35B from repo name, got %.1f", cfg.EstimatedParamsB)
	}

	fp := EstimateFootprint(PlacementRequest{
		Source:            "Qwen/Qwen4-35B-A3B-FP8",
		MaxModelLen:       16384,
		TargetConcurrency: 4,
		KVCacheDtype:      "fp8",
	}, cfg)

	if fp.WeightsGiB < 30 || fp.WeightsGiB > 40 {
		t.Fatalf("unexpected FP8 35B weights GiB: %.2f", fp.WeightsGiB)
	}
	if fp.KVCacheGiB <= 0 || fp.TotalRequiredGiB <= fp.WeightsGiB {
		t.Fatalf("unexpected KV/total footprint: %+v", fp)
	}
}

func TestRecommendPlacementRanking(t *testing.T) {
	cfg := InferModelConfigHeuristic("meta-llama/Llama-3.1-70B-Instruct-AWQ")
	servers := []ServerCapacity{
		{
			Name:           "small-gpu",
			Namespace:      "default",
			Type:           v1alpha1.ServerTypeKubernetes,
			Ready:          true,
			TotalMemoryGiB: 24,
			FreeMemoryGiB:  24,
		},
		{
			Name:           "big-gpu",
			Namespace:      "default",
			Type:           v1alpha1.ServerTypeKubernetes,
			Ready:          true,
			TotalMemoryGiB: 128,
			FreeMemoryGiB:  120,
			CachedOnServer: true,
		},
		{
			Name:           "mac-studio",
			Namespace:      "default",
			Type:           v1alpha1.ServerTypeOmlx,
			Ready:          true,
			TotalMemoryGiB: 512,
			FreeMemoryGiB:  460,
			UnifiedMemory:  true,
		},
	}

	rec := RecommendPlacement(PlacementRequest{
		Source:            "meta-llama/Llama-3.1-70B-Instruct-AWQ",
		Engine:            "vllm",
		MaxModelLen:       8192,
		TargetConcurrency: 4,
	}, cfg, servers)

	if rec.BestServer != "big-gpu" {
		t.Fatalf("expected big-gpu as bestServer, got %q (candidates=%+v)", rec.BestServer, rec.Candidates)
	}
	// mac-studio must be marked incompatible when engine=vllm
	var macStatus, smallStatus string
	for _, c := range rec.Candidates {
		if c.ServerName == "mac-studio" {
			macStatus = c.FitStatus
		}
		if c.ServerName == "small-gpu" {
			smallStatus = c.FitStatus
		}
	}
	if macStatus != "incompatible" {
		t.Fatalf("expected mac-studio incompatible for vllm, got %q", macStatus)
	}
	if smallStatus != "insufficient" {
		t.Fatalf("expected small-gpu insufficient for 70B AWQ, got %q", smallStatus)
	}

	// Verify model-family + hardware-fit vLLM recommendations
	var bigArgs *RecommendedEngineArgs
	for _, c := range rec.Candidates {
		if c.ServerName == "big-gpu" {
			bigArgs = c.RecommendedArgs
		}
	}
	if bigArgs == nil || bigArgs.ToolCallParser != "llama3_json" || bigArgs.MaxNumSeqs < 4 || bigArgs.GPUMemoryUtilization <= 0 {
		t.Fatalf("unexpected recommended vLLM args for Llama-3.1-70B on big-gpu: %+v", bigArgs)
	}
}

func TestParseMemoryGiB(t *testing.T) {
	if g := ParseMemoryGiB("512 GiB unified"); g != 512 {
		t.Fatalf("expected 512, got %v", g)
	}
	if g := ParseMemoryGiB("1.5 TiB"); g != 1536 {
		t.Fatalf("expected 1536, got %v", g)
	}
	if g := ParseMemoryGiB("16384 MiB"); g != 16 {
		t.Fatalf("expected 16, got %v", g)
	}
}
