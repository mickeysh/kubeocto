package telemetry

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestUpdatePrometheusMetrics(t *testing.T) {
	servers := map[string]ServerMemory{
		"models/thor-5": {Namespace: "models", Name: "thor-5", Type: "kubernetes", TotalGiB: 128, FreeGiB: 32},
	}
	models := []v1alpha1.Model{{
		ObjectMeta: metav1.ObjectMeta{Namespace: "models", Name: "qwen4"},
		Spec:       v1alpha1.ModelSpec{Engine: "vllm", ModelID: "Qwen/Qwen4"},
		Status:     v1alpha1.ModelStatus{Ready: true},
	}}
	samples := map[string]Sample{
		"models/qwen4": {KVPct: 28.0, TokPerSec: 51.7, Running: 2, Waiting: 0},
	}
	caches := []v1alpha1.ModelCache{{
		ObjectMeta: metav1.ObjectMeta{Namespace: "models", Name: "nvme-cache"},
		Spec:       v1alpha1.ModelCacheSpec{Storage: v1alpha1.ModelCacheStorageSpec{Size: "150Gi"}},
		Status:     v1alpha1.ModelCacheStatus{UsedHuman: "100.0 GiB", Capacity: "150Gi"},
	}}

	updatePrometheusMetrics(servers, models, samples, caches)

	mfs, err := ctrlmetrics.Registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	found := map[string]bool{}
	for _, mf := range mfs {
		found[mf.GetName()] = true
	}
	for _, want := range []string{
		"kubeocto_model_ready",
		"kubeocto_model_kv_cache_usage_ratio",
		"kubeocto_model_generation_tok_per_sec",
		"kubeocto_server_memory_free_bytes",
		"kubeocto_cache_used_bytes",
	} {
		if !found[want] {
			t.Errorf("expected Prometheus metric %q to be registered and populated", want)
		}
	}
}
