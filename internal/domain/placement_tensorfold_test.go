package domain

import (
	"testing"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestTensorFoldPlacementRecommendations(t *testing.T) {
	cfg := HFModelConfig{
		Source:                "Qwen/Qwen4-35B-A3B",
		NumHiddenLayers:       40,
		NumAttentionHeads:     32,
		NumKeyValueHeads:      4,
		HiddenSize:            4096,
		MaxPositionEmbeddings: 131072,
		EstimatedParamsB:      35,
	}
	req := PlacementRequest{
		Source:            "Qwen/Qwen4-35B-A3B",
		Quantization:      "int4",
		Engine:            "tensorfold",
		MaxModelLen:       32768,
		TargetConcurrency: 4,
	}
	servers := []ServerCapacity{
		{Name: "thor-5", Namespace: "models", Type: v1alpha1.ServerTypeKubernetes, Ready: true, TotalMemoryGiB: 128, FreeMemoryGiB: 110, UnifiedMemory: true, GPUCount: 1},
		{Name: "mac-tf", Namespace: "models", Type: v1alpha1.ServerTypeTensorFold, Ready: true, TotalMemoryGiB: 128, FreeMemoryGiB: 96, UnifiedMemory: true},
		{Name: "mac-omlx", Namespace: "models", Type: v1alpha1.ServerTypeOmlx, Ready: true, TotalMemoryGiB: 128, FreeMemoryGiB: 96, UnifiedMemory: true},
	}

	rec := RecommendPlacement(req, cfg, servers)
	if len(rec.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(rec.Candidates))
	}
	byName := map[string]PlacementCandidate{}
	for _, c := range rec.Candidates {
		byName[c.ServerName] = c
	}

	if byName["mac-omlx"].FitStatus != "incompatible" {
		t.Fatalf("expected mac-omlx incompatible for tensorfold, got %+v", byName["mac-omlx"])
	}
	for _, name := range []string{"thor-5", "mac-tf"} {
		c := byName[name]
		if c.FitStatus == "incompatible" || c.RecommendedEngine != "tensorfold" {
			t.Fatalf("expected %s compatible with tensorfold, got %+v", name, c)
		}
		if c.RecommendedArgs == nil || c.RecommendedArgs.MaxModelLen != 32768 || c.RecommendedArgs.MaxNumSeqs <= 0 || c.RecommendedArgs.MaxNumSeqs > 8 {
			t.Fatalf("unexpected tensorfold recommended args for %s: %+v", name, c.RecommendedArgs)
		}
		if c.RecommendedArgs.KVCacheDtype != "" {
			t.Fatalf("expected BF16 default (empty kvCacheDtype) for tensorfold on %s, got %q", name, c.RecommendedArgs.KVCacheDtype)
		}
	}
}
