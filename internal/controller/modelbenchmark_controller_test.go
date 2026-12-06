package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func makeModelWithArgs(cmd, args []string) *v1alpha1.Model {
	return &v1alpha1.Model{
		Spec: v1alpha1.ModelSpec{
			ModelID: "test-model",
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:    "vllm",
								Command: cmd,
								Args:    args,
							},
						},
					},
				},
			},
		},
	}
}

func TestDetectModelMaxModelLen(t *testing.T) {
	tests := []struct {
		name string
		mdl  *v1alpha1.Model
		want int
	}{
		{"nil model", nil, 0},
		{"non-k8s model", &v1alpha1.Model{Spec: v1alpha1.ModelSpec{ModelID: "omlx-model"}}, 0},
		{"missing flag", makeModelWithArgs(nil, []string{"--port", "8000"}), 0},
		{"separate args", makeModelWithArgs(nil, []string{"--port", "8000", "--max-model-len", "65536"}), 65536},
		{"equals syntax", makeModelWithArgs(nil, []string{"--max-model-len=131072"}), 131072},
		{"in command", makeModelWithArgs([]string{"vllm", "serve", "--max-model-len=524288"}, nil), 524288},
		{"invalid value", makeModelWithArgs(nil, []string{"--max-model-len", "auto"}), 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectModelMaxModelLen(tc.mdl); got != tc.want {
				t.Errorf("detectModelMaxModelLen() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestResolveLongContextSpec(t *testing.T) {
	mdl64K := makeModelWithArgs(nil, []string{"--max-model-len", "65536"})
	mdl512K := makeModelWithArgs(nil, []string{"--max-model-len=524288"})
	mdl32K := makeModelWithArgs(nil, []string{"--max-model-len", "32768"})
	mdlOmlx := &v1alpha1.Model{Spec: v1alpha1.ModelSpec{ModelID: "omlx-model"}}

	t.Run("nil spec uses model max context", func(t *testing.T) {
		got, clamped := resolveLongContextSpec(nil, mdl512K)
		if clamped {
			t.Fatalf("expected clamped=false")
		}
		if !got.Enabled || got.NumKeys != 3 || got.TargetTokens != 524288-4096 {
			t.Fatalf("unexpected spec: %+v", got)
		}
	})

	t.Run("nil spec without max-model-len falls back to 65536", func(t *testing.T) {
		got, clamped := resolveLongContextSpec(nil, mdlOmlx)
		if clamped {
			t.Fatalf("expected clamped=false")
		}
		if got.TargetTokens != 65536 {
			t.Fatalf("TargetTokens = %d, want 65536", got.TargetTokens)
		}
	})

	t.Run("explicit target exceeding max-model-len is clamped without mutating input", func(t *testing.T) {
		in := &v1alpha1.BenchmarkLongContextSpec{
			Enabled:      true,
			TargetTokens: 131072,
			NumKeys:      5,
		}
		got, clamped := resolveLongContextSpec(in, mdl64K)
		if !clamped {
			t.Fatalf("expected clamped=true")
		}
		if got.TargetTokens != 65536-4096 {
			t.Fatalf("TargetTokens = %d, want %d", got.TargetTokens, 65536-4096)
		}
		if got.NumKeys != 5 {
			t.Fatalf("NumKeys = %d, want 5", got.NumKeys)
		}
		if in.TargetTokens != 131072 {
			t.Fatalf("input spec was mutated: %d", in.TargetTokens)
		}
	})

	t.Run("explicit target within max-model-len is preserved", func(t *testing.T) {
		in := &v1alpha1.BenchmarkLongContextSpec{
			Enabled:      true,
			TargetTokens: 32768,
			NumKeys:      3,
		}
		got, clamped := resolveLongContextSpec(in, mdl64K)
		if clamped {
			t.Fatalf("expected clamped=false")
		}
		if got.TargetTokens != 32768 {
			t.Fatalf("TargetTokens = %d, want 32768", got.TargetTokens)
		}
	})

	t.Run("zero target defaults from model max-model-len", func(t *testing.T) {
		in := &v1alpha1.BenchmarkLongContextSpec{
			Enabled:      true,
			TargetTokens: 0,
		}
		got, clamped := resolveLongContextSpec(in, mdl32K)
		if clamped {
			t.Fatalf("expected clamped=false")
		}
		if got.TargetTokens != 32768-4096 {
			t.Fatalf("TargetTokens = %d, want %d", got.TargetTokens, 32768-4096)
		}
	})

	t.Run("large reservedOutputTokens increases headroom", func(t *testing.T) {
		in := &v1alpha1.BenchmarkLongContextSpec{
			Enabled:              true,
			TargetTokens:         30000,
			ReservedOutputTokens: 4096,
		}
		got, clamped := resolveLongContextSpec(in, mdl32K)
		if !clamped {
			t.Fatalf("expected clamped=true")
		}
		// headroom = max(4096, 4096+2048) = 6144 -> 32768 - 6144 = 26624
		if got.TargetTokens != 32768-6144 {
			t.Fatalf("TargetTokens = %d, want %d", got.TargetTokens, 32768-6144)
		}
	})

	t.Run("omlx model without max-model-len preserves requested target", func(t *testing.T) {
		in := &v1alpha1.BenchmarkLongContextSpec{
			Enabled:      true,
			TargetTokens: 131072,
		}
		got, clamped := resolveLongContextSpec(in, mdlOmlx)
		if clamped {
			t.Fatalf("expected clamped=false")
		}
		if got.TargetTokens != 131072 {
			t.Fatalf("TargetTokens = %d, want 131072", got.TargetTokens)
		}
	})
}
