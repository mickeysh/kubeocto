package telemetry

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestParseVLLMMetrics(t *testing.T) {
	sample := `
# HELP vllm:kv_cache_usage_perc KV-cache usage.
vllm:kv_cache_usage_perc{model_name="qwen4"} 0.425
vllm:num_requests_running{model_name="qwen4"} 3
vllm:num_requests_waiting{model_name="qwen4"} 1
vllm:generation_tokens_total{model_name="qwen4"} 12450
`
	m := ParseVLLMMetrics(sample)
	if !m.HasKV || m.KVPct < 42.4 || m.KVPct > 42.6 {
		t.Fatalf("unexpected KVPct: %+v", m)
	}
	if m.Running != 3 || m.Waiting != 1 {
		t.Fatalf("unexpected queue counts: %+v", m)
	}
	if !m.HasGenTokens || m.GenerationTokens != 12450 {
		t.Fatalf("unexpected gen tokens: %+v", m)
	}
}

func TestCollectorNodeMemoryAndRingBuffer(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse("128Gi"),
			},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm-pod", Namespace: "models"},
		Spec: corev1.PodSpec{
			NodeName: "gpu-node-1",
			Containers: []corev1.Container{{
				Name: "vllm",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("48Gi")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type:       v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "gpu-node-1"},
		},
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "models"},
		Spec:       v1alpha1.ModelSpec{Engine: "omlx", ModelID: "qwen", ServerRef: "gpu-1"},
		Status:     v1alpha1.ModelStatus{Ready: true, Loaded: true, KVCacheUsage: "15.5%"},
	}

	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node, pod, srv, mdl).Build()
	col := NewCollector(cli)
	col.MaxSamples = 2
	col.PollOnce(context.Background())
	col.PollOnce(context.Background())
	col.PollOnce(context.Background())

	snap := col.Snapshot("models")
	sm, ok := snap.Servers["models/gpu-1"]
	if !ok {
		t.Fatalf("expected server memory snapshot for models/gpu-1")
	}
	if sm.TotalGiB != 128 || sm.UsedGiB != 48 || sm.FreeGiB != 80 {
		t.Fatalf("unexpected server memory: %+v", sm)
	}
	ms, ok := snap.Models["models/qwen"]
	if !ok || len(ms.Samples) != 2 {
		t.Fatalf("expected 2 ring-buffered samples, got %+v", ms)
	}
	if ms.Samples[1].KVPct != 15.5 {
		t.Fatalf("expected KVPct 15.5, got %v", ms.Samples[1].KVPct)
	}
}
