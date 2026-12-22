package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/kserve"
)

func newKServeTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := appsv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func makeK8sServer(ns, name, nodeName, ip string) *v1alpha1.ModelServer {
	return &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: v1alpha1.ModelServerSpec{
			Type: v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{
				NodeName:         nodeName,
				RuntimeClassName: "nvidia",
			},
		},
		Status: v1alpha1.ModelServerStatus{
			Ready:   true,
			Phase:   "Ready",
			Address: ip,
		},
	}
}

func TestUnifiedKubernetesPlacement_CreatesSingleMultiNodeDeployment(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	srv1 := makeK8sServer("models", "thor-2", "selab-thor-2", "10.0.0.2")
	srv2 := makeK8sServer("models", "thor-3", "selab-thor-3", "10.0.0.3")
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "qwen-unified",
			Namespace:   "models",
			Annotations: map[string]string{"kubeocto.io/skip-preflight": "true"},
		},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "Qwen/Qwen3-8B",
			ServerRefs: []string{"thor-2", "thor-3"},
			State:      v1alpha1.ModelStateLoaded,
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "vllm", Image: "vllm/vllm-openai:latest"},
						},
					},
				},
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Model{}).
		WithObjects(srv1, srv2, model).Build()
	rec := &ModelReconciler{Client: cl, Scheme: scheme}

	if _, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "models", Name: "qwen-unified"}}); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}

	var deps appsv1.DeploymentList
	if err := cl.List(ctx, &deps); err != nil {
		t.Fatal(err)
	}
	if len(deps.Items) != 1 {
		t.Fatalf("expected 1 unified Deployment, got %d", len(deps.Items))
	}
	dep := deps.Items[0]
	if dep.Name != "qwen-unified" {
		t.Fatalf("expected Deployment name qwen-unified, got %s", dep.Name)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 2 {
		t.Fatalf("expected replicas=2, got %v", dep.Spec.Replicas)
	}
	aff := dep.Spec.Template.Spec.Affinity
	if aff == nil || aff.NodeAffinity == nil || aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		t.Fatal("expected NodeAffinity on unified multi-server Deployment")
	}
	vals := aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values
	if len(vals) != 2 || vals[0] != "selab-thor-2" || vals[1] != "selab-thor-3" {
		t.Fatalf("unexpected NodeAffinity values: %v", vals)
	}
	if aff.PodAntiAffinity == nil || len(aff.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution) == 0 {
		t.Fatal("expected PodAntiAffinity on unified multi-server Deployment")
	}
}

func TestLegacyPerServerFallback_PreservesExistingDeployments(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	srv1 := makeK8sServer("models", "thor-2", "selab-thor-2", "10.0.0.2")
	legacyDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "legacy-model-thor-2", Namespace: "models"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "legacy-model-thor-2"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "legacy-model-thor-2"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "vllm", Image: "vllm:old"}}},
			},
		},
	}
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "legacy-model",
			Namespace:   "models",
			Annotations: map[string]string{"kubeocto.io/skip-preflight": "true"},
		},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "legacy",
			ServerRefs: []string{"thor-2"},
			State:      v1alpha1.ModelStateLoaded,
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "vllm", Image: "vllm:old"}}},
				},
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Model{}).
		WithObjects(srv1, legacyDep, model).Build()
	rec := &ModelReconciler{Client: cl, Scheme: scheme}

	if mode := rec.resolvePlacementMode(ctx, model, []v1alpha1.ModelServer{*srv1}); mode != v1alpha1.PlacementModePerServer {
		t.Fatalf("expected legacy per-server fallback, got %s", mode)
	}
}

func TestKServeInferenceServiceReconcile_CreateAndReady(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	srv1 := makeK8sServer("thor-models", "thor-4", "selab-thor-4", "10.0.0.4")
	srv2 := makeK8sServer("thor-models", "thor-5", "selab-thor-5", "10.0.0.5")
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "reranker-kserve", Namespace: "thor-models"},
		Spec: v1alpha1.ModelSpec{
			Backend:    v1alpha1.ModelBackendKServe,
			Engine:     "vllm",
			ModelID:    "Qwen/Qwen3-Reranker-0.6B",
			ServerRefs: []string{"thor-4", "thor-5"},
			State:      v1alpha1.ModelStateLoaded,
			KServe: &v1alpha1.KServeModelConfig{
				Kind:       v1alpha1.KServeKindInferenceService,
				Runtime:    "thor-vllm",
				StorageURI: "hf://Qwen/Qwen3-Reranker-0.6B",
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Model{}).
		WithObjects(srv1, srv2, model).Build()
	rec := &ModelReconciler{Client: cl, Scheme: scheme}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "thor-models", Name: "reranker-kserve"}}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("first Reconcile failed: %v", err)
	}

	isvc := &unstructured.Unstructured{}
	isvc.SetGroupVersionKind(kserve.InferenceServiceGVK)
	if err := cl.Get(ctx, types.NamespacedName{Namespace: "thor-models", Name: "reranker-kserve"}, isvc); err != nil {
		t.Fatalf("expected InferenceService to be created: %v", err)
	}
	if isvc.GetAnnotations()[kserve.AnnotationDeploymentMode] != "Standard" {
		t.Fatalf("expected deploymentMode=Standard, got %v", isvc.GetAnnotations())
	}
	minRep, _, _ := unstructured.NestedInt64(isvc.Object, "spec", "predictor", "minReplicas")
	if minRep != 2 {
		t.Fatalf("expected minReplicas=2, got %d", minRep)
	}
	rt, _, _ := unstructured.NestedString(isvc.Object, "spec", "predictor", "model", "runtime")
	if rt != "thor-vllm" {
		t.Fatalf("expected runtime=thor-vllm, got %q", rt)
	}

	// Simulate KServe marking InferenceService Ready with address.url.
	isvc.Object["status"] = map[string]any{
		"address": map[string]any{"url": "http://reranker-kserve-predictor.thor-models.svc.cluster.local"},
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "True"},
		},
	}
	if err := cl.Update(ctx, isvc); err != nil {
		t.Fatal(err)
	}

	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("second Reconcile failed: %v", err)
	}

	var updated v1alpha1.Model
	if err := cl.Get(ctx, req.NamespacedName, &updated); err != nil {
		t.Fatal(err)
	}
	if !updated.Status.Ready || updated.Status.Phase != "Loaded" {
		t.Fatalf("expected Ready/Loaded, got ready=%v phase=%q msg=%q", updated.Status.Ready, updated.Status.Phase, updated.Status.Message)
	}
	if updated.Status.ServiceEndpoint != "http://reranker-kserve-predictor.thor-models.svc.cluster.local" {
		t.Fatalf("unexpected serviceEndpoint: %q", updated.Status.ServiceEndpoint)
	}
}

func TestKServeLLMInferenceService_BuildsRouterAndReplicas(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	srv1 := makeK8sServer("thor-models", "thor-4", "selab-thor-4", "10.0.0.4")
	srv2 := makeK8sServer("thor-models", "thor-5", "selab-thor-5", "10.0.0.5")
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gemma4-llmisvc", Namespace: "thor-models"},
		Spec: v1alpha1.ModelSpec{
			Backend:    v1alpha1.ModelBackendKServe,
			Engine:     "vllm",
			ModelID:    "gemma-4-26b-a4b-it-nvfp4",
			SourceRepo: "google/gemma-4-26b-a4b-it-nvfp4",
			ServerRefs: []string{"thor-4", "thor-5"},
			State:      v1alpha1.ModelStateLoaded,
			KServe: &v1alpha1.KServeModelConfig{
				Kind: v1alpha1.KServeKindLLMInferenceService,
				LLM: &v1alpha1.KServeLLMConfig{
					GatewayName:      "selab",
					GatewayNamespace: "gateway-system",
				},
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Model{}).
		WithObjects(srv1, srv2, model).Build()
	rec := &ModelReconciler{Client: cl, Scheme: scheme}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "thor-models", Name: "gemma4-llmisvc"}}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("Reconcile LLMInferenceService failed: %v", err)
	}

	llmisvc := &unstructured.Unstructured{}
	llmisvc.SetGroupVersionKind(kserve.LLMInferenceServiceGVK)
	if err := cl.Get(ctx, req.NamespacedName, llmisvc); err != nil {
		t.Fatalf("expected LLMInferenceService to be created: %v", err)
	}
	reps, _, _ := unstructured.NestedInt64(llmisvc.Object, "spec", "replicas")
	if reps != 2 {
		t.Fatalf("expected replicas=2, got %d", reps)
	}
	uri, _, _ := unstructured.NestedString(llmisvc.Object, "spec", "model", "uri")
	if uri != "hf://google/gemma-4-26b-a4b-it-nvfp4" {
		t.Fatalf("unexpected model.uri: %q", uri)
	}
}

func TestKServeAdoptExisting_ObserveOnlyDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	srv1 := makeK8sServer("thor-models", "thor-5", "selab-thor-5", "10.0.0.5")
	ext := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "serving.kserve.io/v1beta1",
			"kind":       "InferenceService",
			"metadata": map[string]any{
				"name":      "external-isvc",
				"namespace": "thor-models",
			},
			"spec": map[string]any{"predictor": map[string]any{"minReplicas": int64(1)}},
			"status": map[string]any{
				"address":    map[string]any{"url": "http://external-isvc-predictor.thor-models.svc.cluster.local"},
				"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
			},
		},
	}
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "observed-isvc", Namespace: "thor-models"},
		Spec: v1alpha1.ModelSpec{
			Backend:    v1alpha1.ModelBackendKServe,
			ModelID:    "external-model",
			ServerRefs: []string{"thor-5"},
			KServe: &v1alpha1.KServeModelConfig{
				AdoptExisting: &v1alpha1.KServeAdoptRef{Name: "external-isvc"},
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Model{}).
		WithObjects(srv1, ext, model).Build()
	rec := &ModelReconciler{Client: cl, Scheme: scheme}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "thor-models", Name: "observed-isvc"}}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("Reconcile observe-only failed: %v", err)
	}

	var updated v1alpha1.Model
	if err := cl.Get(ctx, req.NamespacedName, &updated); err != nil {
		t.Fatal(err)
	}
	if !updated.Status.Ready || updated.Status.ServiceEndpoint != "http://external-isvc-predictor.thor-models.svc.cluster.local" {
		t.Fatalf("unexpected observed status: ready=%v endpoint=%q", updated.Status.Ready, updated.Status.ServiceEndpoint)
	}
}

func TestModelCacheKServeLocalModelReconcile(t *testing.T) {
	ctx := context.Background()
	scheme := newKServeTestScheme(t)

	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen3-local", Namespace: "thor-models"},
		Spec: v1alpha1.ModelCacheSpec{
			Backend: v1alpha1.ModelCacheBackendKServeLocalModel,
			KServeLocalModel: &v1alpha1.KServeLocalModelConfig{
				SourceModelURI: "hf://Qwen/Qwen3-8B",
				ModelSize:      "20Gi",
				NodeGroups:     []string{"thor-nvme"},
			},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.ModelCache{}).
		WithObjects(mc).Build()
	rec := &ModelCacheReconciler{Client: cl, Scheme: scheme}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "thor-models", Name: "qwen3-local"}}

	// 1st reconcile adds finalizer; 2nd creates LocalModelCache.
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("1st Reconcile failed: %v", err)
	}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("2nd Reconcile failed: %v", err)
	}

	lmc := &unstructured.Unstructured{}
	lmc.SetGroupVersionKind(kserve.LocalModelCacheGVK)
	if err := cl.Get(ctx, types.NamespacedName{Name: "qwen3-local"}, lmc); err != nil {
		t.Fatalf("expected LocalModelCache to be created: %v", err)
	}
	uri, _, _ := unstructured.NestedString(lmc.Object, "spec", "sourceModelUri")
	if uri != "hf://Qwen/Qwen3-8B" {
		t.Fatalf("unexpected sourceModelUri: %q", uri)
	}

	// Simulate 2/2 node copies available.
	lmc.Object["status"] = map[string]any{
		"copies": map[string]any{"available": int64(2), "total": int64(2)},
	}
	if err := cl.Update(ctx, lmc); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		t.Fatalf("3rd Reconcile failed: %v", err)
	}

	var updated v1alpha1.ModelCache
	if err := cl.Get(ctx, req.NamespacedName, &updated); err != nil {
		t.Fatal(err)
	}
	if !updated.Status.Ready || updated.Status.Phase != "Ready" {
		t.Fatalf("expected ModelCache Ready, got ready=%v phase=%q msg=%q", updated.Status.Ready, updated.Status.Phase, updated.Status.Message)
	}
}
