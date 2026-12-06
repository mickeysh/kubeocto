package controller

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestDetectHFRepo(t *testing.T) {
	cases := []struct {
		name string
		m    *v1alpha1.Model
		want string
	}{
		{
			name: "explicit sourceRepo wins",
			m:    &v1alpha1.Model{Spec: v1alpha1.ModelSpec{ModelID: "alias", SourceRepo: "Qwen/Qwen4-35B-A3B-FP8"}},
			want: "Qwen/Qwen4-35B-A3B-FP8",
		},
		{
			name: "vllm positional arg",
			m: &v1alpha1.Model{Spec: v1alpha1.ModelSpec{
				ModelID: "qwen4-35b-a3b",
				Kubernetes: &v1alpha1.KubernetesModelConfig{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name: "vllm",
							Args: []string{"Qwen/Qwen4-35B-A3B-FP8", "--served-model-name", "qwen4-35b-a3b"},
						}}},
					},
				},
			}},
			want: "Qwen/Qwen4-35B-A3B-FP8",
		},
		{
			name: "vllm --model flag",
			m: &v1alpha1.Model{Spec: v1alpha1.ModelSpec{
				ModelID: "embed",
				Kubernetes: &v1alpha1.KubernetesModelConfig{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name: "vllm",
							Args: []string{"--host", "0.0.0.0", "--model", "nvidia/Nemotron-3-Embed-1B-NVFP4"},
						}}},
					},
				},
			}},
			want: "nvidia/Nemotron-3-Embed-1B-NVFP4",
		},
		{
			name: "local path returns empty",
			m: &v1alpha1.Model{Spec: v1alpha1.ModelSpec{
				ModelID: "gemma-4-26b",
				Kubernetes: &v1alpha1.KubernetesModelConfig{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name: "vllm",
							Args: []string{"/models/gemma4"},
						}}},
					},
				},
			}},
			want: "",
		},
		{
			name: "vllm serve subcommand in args",
			m: &v1alpha1.Model{Spec: v1alpha1.ModelSpec{
				ModelID: "qwen4",
				Kubernetes: &v1alpha1.KubernetesModelConfig{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name: "vllm",
							Args: []string{"serve", "Qwen/Qwen4-35B-A3B-FP8", "--served-model-name", "qwen4"},
						}}},
					},
				},
			}},
			want: "Qwen/Qwen4-35B-A3B-FP8",
		},
		{
			name: "vllm repo in command",
			m: &v1alpha1.Model{Spec: v1alpha1.ModelSpec{
				ModelID: "llama3",
				Kubernetes: &v1alpha1.KubernetesModelConfig{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name:    "vllm",
							Command: []string{"vllm", "serve", "meta-llama/Llama-3.3-70B-Instruct"},
						}}},
					},
				},
			}},
			want: "meta-llama/Llama-3.3-70B-Instruct",
		},
		{
			name: "omlx hfRepo",
			m:    &v1alpha1.Model{Spec: v1alpha1.ModelSpec{ModelID: "qwen3", Omlx: &v1alpha1.OmlxModelConfig{HFRepo: "mlx-community/Qwen3-8B-4bit"}}},
			want: "mlx-community/Qwen3-8B-4bit",
		},
	}
	for _, tc := range cases {
		if got := v1alpha1.DetectHFRepo(tc.m); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestModelCachePVCReclaimRetainAndDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	mcRetain := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache-retain", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage: v1alpha1.ModelCacheStorageSpec{Size: "200Gi", AccessModes: []string{"ReadWriteMany"}},
		},
	}
	mcDelete := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache-delete", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage: v1alpha1.ModelCacheStorageSpec{Size: "100Gi", ReclaimPolicy: v1alpha1.CacheReclaimDelete},
		},
	}
	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.ModelCache{}, &corev1.PersistentVolumeClaim{}).WithObjects(mcRetain, mcDelete).Build()
	r := &ModelCacheReconciler{Client: k8sCli, Scheme: scheme}
	ctx := context.Background()

	// Reconcile twice (add finalizer, then create PVC)
	for _, name := range []string{"cache-retain", "cache-delete"} {
		nn := types.NamespacedName{Namespace: "models", Name: name}
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
			t.Fatalf("reconcile 1 %s: %v", name, err)
		}
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
			t.Fatalf("reconcile 2 %s: %v", name, err)
		}
		var pvc corev1.PersistentVolumeClaim
		if err := k8sCli.Get(ctx, nn, &pvc); err != nil {
			t.Fatalf("expected PVC %s to be created: %v", name, err)
		}
		pvc.Status.Phase = corev1.ClaimBound
		pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("200Gi")}
		_ = k8sCli.Status().Update(ctx, &pvc)
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
			t.Fatalf("reconcile 3 %s: %v", name, err)
		}
	}

	// Delete cache-retain: PVC MUST survive
	var c1 v1alpha1.ModelCache
	_ = k8sCli.Get(ctx, types.NamespacedName{Namespace: "models", Name: "cache-retain"}, &c1)
	_ = k8sCli.Delete(ctx, &c1)
	_, _ = r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "models", Name: "cache-retain"}})
	var pvc1 corev1.PersistentVolumeClaim
	if err := k8sCli.Get(ctx, types.NamespacedName{Namespace: "models", Name: "cache-retain"}, &pvc1); err != nil {
		t.Fatalf("expected Retain PVC to survive ModelCache deletion, got err: %v", err)
	}

	// Delete cache-delete: PVC MUST be deleted
	var c2 v1alpha1.ModelCache
	_ = k8sCli.Get(ctx, types.NamespacedName{Namespace: "models", Name: "cache-delete"}, &c2)
	_ = k8sCli.Delete(ctx, &c2)
	_, _ = r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "models", Name: "cache-delete"}})
	var pvc2 corev1.PersistentVolumeClaim
	if err := k8sCli.Get(ctx, types.NamespacedName{Namespace: "models", Name: "cache-delete"}, &pvc2); !apierrors.IsNotFound(err) {
		t.Fatalf("expected Delete PVC to be removed, got err: %v", err)
	}
}

func TestInjectCacheIntoPodSpecAndPrewarm(t *testing.T) {
	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-cache", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage:          v1alpha1.ModelCacheStorageSpec{AccessModes: []string{"ReadWriteOnce"}},
			HFTokenSecretRef: &v1alpha1.SecretKeyRef{Name: "hf-sec", Key: "token"},
		},
		Status: v1alpha1.ModelCacheStatus{PVCName: "shared-cache", AccessModes: []string{"ReadWriteOnce"}},
	}
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "vllm", Image: "vllm/vllm-openai:latest"}},
	}
	warn := InjectCacheIntoPodSpec(podSpec, &v1alpha1.CacheRefSpec{Name: "shared-cache"}, mc, 2)
	if !strings.Contains(warn, "ReadWriteOnce") {
		t.Fatalf("expected RWO multi-node warning, got %q", warn)
	}
	if len(podSpec.Volumes) != 1 || podSpec.Volumes[0].PersistentVolumeClaim.ClaimName != "shared-cache" {
		t.Fatalf("expected PVC volume injected, got %+v", podSpec.Volumes)
	}
	foundHFHome, foundToken, foundTriton := false, false, false
	for _, e := range podSpec.Containers[0].Env {
		if e.Name == "HF_HOME" && e.Value == "/cache/huggingface" {
			foundHFHome = true
		}
		if e.Name == "HF_TOKEN" && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef.Name == "hf-sec" {
			foundToken = true
		}
		if e.Name == "TRITON_CACHE_DIR" && e.Value == "/cache/kernels/triton" {
			foundTriton = true
		}
	}
	if !foundHFHome || !foundToken || !foundTriton {
		t.Fatalf("missing injected env vars: hfHome=%v token=%v triton=%v", foundHFHome, foundToken, foundTriton)
	}

	// Verify prewarm script and summary parser (including datasets-only where models must be [] not null)
	dsOnlyScript := BuildPrewarmScript(&v1alpha1.ModelCacheContentsSpec{
		Datasets:          []string{"openai/gsm8k"},
		CacheLmEvalWheels: true,
	})
	if strings.Contains(dsOnlyScript, "models = null") || !strings.Contains(dsOnlyScript, "models = []") {
		t.Fatalf("expected models = [] (not null) in datasets-only prewarm script: %s", dsOnlyScript)
	}
	script := BuildPrewarmScript(&v1alpha1.ModelCacheContentsSpec{
		Models:            []string{"Qwen/Qwen4-35B-A3B-FP8"},
		Datasets:          []string{"openai/gsm8k"},
		CacheLmEvalWheels: true,
	})
	if !strings.Contains(script, "Qwen/Qwen4-35B-A3B-FP8") || !strings.Contains(script, "pip download") {
		t.Fatalf("unexpected prewarm script: %s", script)
	}
	logs := "done\n" + CacheSummaryStart + "\n" + `{"usedHuman":"58.2 GiB","items":[{"kind":"model","id":"Qwen/Qwen4-35B-A3B-FP8","sizeBytes":60000000000,"sizeHuman":"56.0 GiB"}]}` + "\n" + CacheSummaryEnd
	used, items, err := ParseCacheWarmOutput(logs)
	if err != nil || used != "58.2 GiB" || len(items) != 1 || items[0].ID != "Qwen/Qwen4-35B-A3B-FP8" {
		t.Fatalf("unexpected ParseCacheWarmOutput: used=%q items=%+v err=%v", used, items, err)
	}
}

func TestModelBenchmarkCancelOnDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	k8sCli := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ModelBenchmarkReconciler{Client: k8sCli, Scheme: scheme}

	nn := types.NamespacedName{Namespace: "models", Name: "bench-running"}
	runCtx, cancel := context.WithCancel(context.Background())
	r.activeRuns.Store(nn.String(), cancel)

	// Reconciling a deleted (NotFound) ModelBenchmark MUST cancel its active context immediately.
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("Reconcile returned error: %v", err)
	}
	select {
	case <-runCtx.Done():
	default:
		t.Fatalf("expected active benchmark context to be cancelled on CR deletion")
	}
}

func TestModelCachePVCExpansion(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	ctx := context.Background()

	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "expand-cache", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage: v1alpha1.ModelCacheStorageSpec{
				Size: "200Gi",
			},
		},
	}
	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(mc).WithObjects(mc).Build()
	r := &ModelCacheReconciler{Client: k8sCli, Scheme: scheme}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "models", Name: "expand-cache"}}

	// First reconcile adds finalizer; second allocates 200Gi PVC.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("finalizer reconcile: %v", err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	var pvc corev1.PersistentVolumeClaim
	if err := k8sCli.Get(ctx, req.NamespacedName, &pvc); err != nil {
		t.Fatalf("expected PVC created: %v", err)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "200Gi" {
		t.Fatalf("expected initial PVC size 200Gi, got %s", got)
	}

	// Expanding spec.storage.size to 500Gi updates PVC request to 500Gi.
	if err := k8sCli.Get(ctx, req.NamespacedName, mc); err != nil {
		t.Fatalf("get mc: %v", err)
	}
	mc.Spec.Storage.Size = "500Gi"
	if err := k8sCli.Update(ctx, mc); err != nil {
		t.Fatalf("update mc size: %v", err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("expand reconcile: %v", err)
	}
	if err := k8sCli.Get(ctx, req.NamespacedName, &pvc); err != nil {
		t.Fatalf("get expanded PVC: %v", err)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "500Gi" {
		t.Fatalf("expected expanded PVC size 500Gi, got %s", got)
	}

	// Shrinking spec.storage.size to 100Gi MUST be ignored (PVC stays 500Gi).
	if err := k8sCli.Get(ctx, req.NamespacedName, mc); err != nil {
		t.Fatalf("get mc: %v", err)
	}
	mc.Spec.Storage.Size = "100Gi"
	if err := k8sCli.Update(ctx, mc); err != nil {
		t.Fatalf("update mc smaller size: %v", err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("shrink reconcile: %v", err)
	}
	if err := k8sCli.Get(ctx, req.NamespacedName, &pvc); err != nil {
		t.Fatalf("get PVC after shrink attempt: %v", err)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "500Gi" {
		t.Fatalf("expected PVC size to remain 500Gi on shrink attempt, got %s", got)
	}
}
