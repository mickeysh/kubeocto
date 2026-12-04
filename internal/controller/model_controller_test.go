package controller

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestModelReconcilerOmlxLoadAndUnload(t *testing.T) {
	var loaded atomic.Bool
	var pinned atomic.Bool

	omlxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/login":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/admin/api/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{
						"id":                       "Qwen3-8B-4bit",
						"loaded":                   loaded.Load(),
						"pinned":                   pinned.Load(),
						"estimated_size_formatted": "4.8 GB",
						"model_type":               "llm",
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/settings":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if p, ok := body["pinned"].(bool); ok {
				pinned.Store(p)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/load":
			loaded.Store(true)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/admin/api/models/Qwen3-8B-4bit/unload":
			loaded.Store(false)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer omlxSrv.Close()

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	pinTrue := true
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "omlx-auth", Namespace: "models"},
		Data:       map[string][]byte{"api_key": []byte("test-key")},
	}
	serverCR := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "mac-1", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type: v1alpha1.ServerTypeOmlx,
			Omlx: &v1alpha1.OmlxServerConfig{
				Endpoint:      omlxSrv.URL,
				AuthSecretRef: &v1alpha1.SecretKeyRef{Name: "omlx-auth", Key: "api_key"},
			},
		},
	}
	modelCR := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen3-8b", Namespace: "models", Generation: 1},
		Spec: v1alpha1.ModelSpec{
			Engine:    "omlx",
			ServerRef: "mac-1",
			ModelID:   "Qwen3-8B-4bit",
			State:     v1alpha1.ModelStateLoaded,
			Omlx:      &v1alpha1.OmlxModelConfig{Pinned: &pinTrue},
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.ModelServer{}, &v1alpha1.Model{}).
		WithObjects(secret, serverCR, modelCR).
		Build()

	reconciler := &ModelReconciler{Client: k8sClient, Scheme: scheme, Clients: NewClientCache()}
	ctx := context.Background()
	nn := types.NamespacedName{Name: "qwen3-8b", Namespace: "models"}

	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("reconcile load failed: %v", err)
	}
	var updated v1alpha1.Model
	_ = k8sClient.Get(ctx, nn, &updated)
	if !updated.Status.Ready || !updated.Status.Loaded || !updated.Status.Pinned || updated.Status.Phase != "Loaded" {
		t.Fatalf("expected Ready+Loaded+Pinned, got %+v", updated.Status)
	}

	updated.Spec.State = v1alpha1.ModelStateUnloaded
	updated.Generation = 2
	_ = k8sClient.Update(ctx, &updated)
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("reconcile unload failed: %v", err)
	}
	_ = k8sClient.Get(ctx, nn, &updated)
	if !updated.Status.Ready || updated.Status.Loaded || updated.Status.Pinned || updated.Status.Phase != "Unloaded" {
		t.Fatalf("expected Ready+Unloaded+Unpinned, got %+v", updated.Status)
	}
}

func TestModelReconcilerKubernetesAdoptSmokeAndRollback(t *testing.T) {
	var failSmoke atomic.Bool

	smokeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failSmoke.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"broken model"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "391"}},
			},
		})
	}))
	defer smokeSrv.Close()

	host, portStr, _ := net.SplitHostPort(smokeSrv.Listener.Addr().String())
	portNum, _ := strconv.Atoi(portStr)

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	var one int32 = 1
	existingDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-gpu-1", Namespace: "models", Generation: 1},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "demo-gpu-1"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo-gpu-1"}},
				Spec: corev1.PodSpec{
					NodeSelector: map[string]string{"kubernetes.io/hostname": "gpu-node-1"},
					Containers:   []corev1.Container{{Name: "vllm", Image: "vllm:good"}},
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Replicas:           1,
			UpdatedReplicas:    1,
			AvailableReplicas:  1,
			ReadyReplicas:      1,
		},
	}

	serverCR := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type:       v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "gpu-node-1"},
		},
		Status: v1alpha1.ModelServerStatus{Address: host, Ready: true, Phase: "Ready"},
	}

	modelCR := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "models", Generation: 1},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "demo-model",
			ServerRefs: []string{"gpu-1"},
			State:      v1alpha1.ModelStateLoaded,
			Port:       int32(portNum),
			SmokeTest: &v1alpha1.SmokeTestSpec{
				Type:           "chat",
				ExpectContains: "391",
			},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "vllm", Image: "vllm:good"}},
					},
				},
			},
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.ModelServer{}, &v1alpha1.Model{}, &appsv1.Deployment{}).
		WithObjects(existingDep, serverCR, modelCR).
		Build()

	reconciler := &ModelReconciler{Client: k8sClient, Scheme: scheme, Clients: NewClientCache()}
	ctx := context.Background()
	nn := types.NamespacedName{Name: "demo", Namespace: "models"}

	// 1. First reconcile adopts existing Deployment without touching its PodTemplateSpec.
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("adopt reconcile failed: %v", err)
	}
	// 2. Second reconcile runs smoke test and marks Loaded + Passed.
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("smoke reconcile failed: %v", err)
	}
	var updated v1alpha1.Model
	_ = k8sClient.Get(ctx, nn, &updated)
	if !updated.Status.Ready || updated.Status.Phase != "Loaded" || updated.Status.SmokeStatus != "Passed" {
		t.Fatalf("expected Ready+Loaded+Passed, got %+v", updated.Status)
	}

	// 3. Push a broken image + fail smoke test -> should auto-rollback to vllm:good.
	updated.Spec.Kubernetes.Template.Spec.Containers[0].Image = "vllm:broken"
	updated.Generation = 2
	_ = k8sClient.Update(ctx, &updated)

	// Reconcile applies broken template.
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("update reconcile failed: %v", err)
	}
	var dep appsv1.Deployment
	_ = k8sClient.Get(ctx, types.NamespacedName{Name: "demo-gpu-1", Namespace: "models"}, &dep)
	if dep.Spec.Template.Spec.Containers[0].Image != "vllm:broken" {
		t.Fatalf("expected Deployment to update to vllm:broken, got %s", dep.Spec.Template.Spec.Containers[0].Image)
	}

	// Simulate rollout finished, but smoke test fails -> triggers automatic rollback!
	failSmoke.Store(true)
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
		t.Fatalf("rollback reconcile failed: %v", err)
	}
	_ = k8sClient.Get(ctx, types.NamespacedName{Name: "demo-gpu-1", Namespace: "models"}, &dep)
	if dep.Spec.Template.Spec.Containers[0].Image != "vllm:good" {
		t.Fatalf("expected rollback to vllm:good, got %s", dep.Spec.Template.Spec.Containers[0].Image)
	}
	_ = k8sClient.Get(ctx, nn, &updated)
	if updated.Status.Phase != "RolledBack" || updated.Status.SmokeStatus != "Failed" {
		t.Fatalf("expected RolledBack+Failed, got %+v", updated.Status)
	}
}
