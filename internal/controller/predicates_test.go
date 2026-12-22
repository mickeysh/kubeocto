package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestModelPredicatesIgnoreStatusOnlyUpdates(t *testing.T) {
	pred := modelPredicates()

	oldM := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "qwen4",
			Namespace:       "default",
			Generation:      3,
			ResourceVersion: "100",
		},
	}
	newStatusOnly := oldM.DeepCopy()
	newStatusOnly.ResourceVersion = "101"
	now := metav1.Now()
	newStatusOnly.Status.LastSyncTime = &now
	newStatusOnly.Status.Phase = "Loaded"

	if pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: newStatusOnly}) {
		t.Fatal("expected status-only update on Model to be ignored by predicate")
	}

	newSpec := oldM.DeepCopy()
	newSpec.Generation = 4
	newSpec.ResourceVersion = "102"
	if !pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: newSpec}) {
		t.Fatal("expected generation change on Model to trigger reconcile")
	}

	newAnn := oldM.DeepCopy()
	newAnn.Annotations = map[string]string{"kubeocto.io/skip-preflight": "true"}
	newAnn.ResourceVersion = "103"
	if !pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: newAnn}) {
		t.Fatal("expected annotation change on Model to trigger reconcile")
	}

	if !pred.Create(event.CreateEvent{Object: oldM}) {
		t.Fatal("expected Create event on Model to trigger reconcile")
	}
	if !pred.Delete(event.DeleteEvent{Object: oldM}) {
		t.Fatal("expected Delete event on Model to trigger reconcile")
	}
}

func TestGenerationChangedPredicateIgnoresModelServerStatusUpdates(t *testing.T) {
	pred := predicate.GenerationChangedPredicate{}
	oldS := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "thor1",
			Namespace:       "default",
			Generation:      2,
			ResourceVersion: "50",
		},
	}
	newStatusOnly := oldS.DeepCopy()
	newStatusOnly.ResourceVersion = "51"
	now := metav1.Now()
	newStatusOnly.Status.LastSyncTime = &now
	if pred.Update(event.UpdateEvent{ObjectOld: oldS, ObjectNew: newStatusOnly}) {
		t.Fatal("expected status-only update on ModelServer to be ignored")
	}
	newSpec := oldS.DeepCopy()
	newSpec.Generation = 3
	if !pred.Update(event.UpdateEvent{ObjectOld: oldS, ObjectNew: newSpec}) {
		t.Fatal("expected generation change on ModelServer to trigger reconcile")
	}
}

func TestModelEndpointModelWatchPredicate(t *testing.T) {
	pred := modelEndpointModelWatchPredicate()
	oldM := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default", Generation: 1, ResourceVersion: "10"},
		Status:     v1alpha1.ModelStatus{Phase: "Loaded", Ready: true, ServiceEndpoint: "http://m1:8000"},
	}

	syncOnly := oldM.DeepCopy()
	syncOnly.ResourceVersion = "11"
	now := metav1.Now()
	syncOnly.Status.LastSyncTime = &now
	if pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: syncOnly}) {
		t.Fatal("expected LastSyncTime-only update on Model to be ignored by ModelEndpoint watch")
	}

	phaseChanged := oldM.DeepCopy()
	phaseChanged.Status.Phase = "Error"
	if !pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: phaseChanged}) {
		t.Fatal("expected Phase change on Model to trigger ModelEndpoint reconcile")
	}

	endpointChanged := oldM.DeepCopy()
	endpointChanged.Status.ServiceEndpoint = "http://m1-v2:8000"
	if !pred.Update(event.UpdateEvent{ObjectOld: oldM, ObjectNew: endpointChanged}) {
		t.Fatal("expected ServiceEndpoint change on Model to trigger ModelEndpoint reconcile")
	}
}

func TestModelOptimizationPredicates(t *testing.T) {
	pred := modelOptimizationPredicates()
	oldO := &v1alpha1.ModelOptimization{
		ObjectMeta: metav1.ObjectMeta{Name: "opt1", Namespace: "default", Generation: 1, ResourceVersion: "1"},
		Status:     v1alpha1.ModelOptimizationStatus{Phase: "Running", CurrentTrial: 1},
	}

	trialProgress := oldO.DeepCopy()
	trialProgress.ResourceVersion = "2"
	trialProgress.Status.CurrentTrial = 2
	if pred.Update(event.UpdateEvent{ObjectOld: oldO, ObjectNew: trialProgress}) {
		t.Fatal("expected intermediate trial progress update to be ignored")
	}

	completed := oldO.DeepCopy()
	completed.ResourceVersion = "3"
	completed.Status.Phase = "Completed"
	if !pred.Update(event.UpdateEvent{ObjectOld: oldO, ObjectNew: completed}) {
		t.Fatal("expected transition to Completed to trigger reconcile for autoApply")
	}

	alreadyCompleted := completed.DeepCopy()
	alreadyCompleted.ResourceVersion = "4"
	alreadyCompleted.Status.Message = "same"
	if pred.Update(event.UpdateEvent{ObjectOld: completed, ObjectNew: alreadyCompleted}) {
		t.Fatal("expected Completed -> Completed status update to be ignored")
	}
}

func TestReconcileSkipsNoOpStatusUpdates(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add v1alpha1 scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 scheme: %v", err)
	}
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add appsv1 scheme: %v", err)
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "thor-1"},
		Status: corev1.NodeStatus{
			Addresses:  []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.10"}},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Capacity:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Gi")},
			NodeInfo:   corev1.NodeSystemInfo{KubeletVersion: "v1.31.0"},
		},
	}
	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "thor-1", Namespace: "default"},
		Spec: v1alpha1.ModelServerSpec{
			Type:       v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "thor-1"},
		},
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gemma", Namespace: "default"},
		Spec: v1alpha1.ModelSpec{
			ModelID:   "google/gemma-4",
			ServerRef: "thor-1",
			Engine:    "vllm",
			State:     v1alpha1.ModelStateUnloaded,
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "vllm", Image: "vllm/vllm-openai:latest"}},
					},
				},
			},
		},
	}
	ep := &v1alpha1.ModelEndpoint{
		ObjectMeta: metav1.ObjectMeta{Name: "gemma-ep", Namespace: "default"},
		Spec: v1alpha1.ModelEndpointSpec{
			LogicalName: "gemma",
			Adapter:     "litellm",
			Backends:    []v1alpha1.ModelEndpointBackend{{ModelRef: "gemma"}},
		},
	}

	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(srv, mdl, ep).
		WithObjects(node, srv, mdl, ep).
		Build()

	// 1. ModelServer: 1st reconcile writes status; 2nd identical reconcile must NOT bump ResourceVersion.
	srvRec := &ModelServerReconciler{Client: cli, Scheme: scheme, Clients: NewClientCache()}
	srvReq := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "thor-1"}}
	if _, err := srvRec.Reconcile(ctx, srvReq); err != nil {
		t.Fatalf("ModelServer 1st reconcile: %v", err)
	}
	var srvAfter1 v1alpha1.ModelServer
	_ = cli.Get(ctx, srvReq.NamespacedName, &srvAfter1)
	if srvAfter1.Status.LastSyncTime == nil {
		t.Fatal("expected ModelServer LastSyncTime to be populated on 1st reconcile")
	}
	if _, err := srvRec.Reconcile(ctx, srvReq); err != nil {
		t.Fatalf("ModelServer 2nd reconcile: %v", err)
	}
	var srvAfter2 v1alpha1.ModelServer
	_ = cli.Get(ctx, srvReq.NamespacedName, &srvAfter2)
	if srvAfter2.ResourceVersion != srvAfter1.ResourceVersion {
		t.Fatalf("expected ModelServer 2nd identical reconcile to skip Status().Update; rv changed %s -> %s",
			srvAfter1.ResourceVersion, srvAfter2.ResourceVersion)
	}

	// 2. Model: 1st reconcile creates Deployment, 2nd settles to Unloaded, 3rd identical reconcile must NOT bump ResourceVersion.
	mdlRec := &ModelReconciler{Client: cli, Scheme: scheme, Clients: NewClientCache()}
	mdlReq := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "gemma"}}
	if _, err := mdlRec.Reconcile(ctx, mdlReq); err != nil {
		t.Fatalf("Model 1st reconcile: %v", err)
	}
	if _, err := mdlRec.Reconcile(ctx, mdlReq); err != nil {
		t.Fatalf("Model 2nd reconcile: %v", err)
	}
	var mdlAfter2 v1alpha1.Model
	_ = cli.Get(ctx, mdlReq.NamespacedName, &mdlAfter2)
	if mdlAfter2.Status.LastSyncTime == nil {
		t.Fatal("expected Model LastSyncTime to be populated")
	}
	if _, err := mdlRec.Reconcile(ctx, mdlReq); err != nil {
		t.Fatalf("Model 3rd reconcile: %v", err)
	}
	var mdlAfter3 v1alpha1.Model
	_ = cli.Get(ctx, mdlReq.NamespacedName, &mdlAfter3)
	if mdlAfter3.ResourceVersion != mdlAfter2.ResourceVersion {
		t.Fatalf("expected Model 3rd steady-state reconcile to skip Status().Update; rv changed %s -> %s",
			mdlAfter2.ResourceVersion, mdlAfter3.ResourceVersion)
	}

	// 3. ModelEndpoint: 1st reconcile writes status; 2nd identical reconcile must NOT bump ResourceVersion.
	epRec := &ModelEndpointReconciler{Client: cli, Scheme: scheme}
	epReq := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "gemma-ep"}}
	if _, err := epRec.Reconcile(ctx, epReq); err != nil {
		t.Fatalf("ModelEndpoint 1st reconcile: %v", err)
	}
	var epAfter1 v1alpha1.ModelEndpoint
	_ = cli.Get(ctx, epReq.NamespacedName, &epAfter1)
	if epAfter1.Status.LastSyncedAt == nil {
		t.Fatal("expected ModelEndpoint LastSyncedAt to be populated on 1st reconcile")
	}
	if _, err := epRec.Reconcile(ctx, epReq); err != nil {
		t.Fatalf("ModelEndpoint 2nd reconcile: %v", err)
	}
	var epAfter2 v1alpha1.ModelEndpoint
	_ = cli.Get(ctx, epReq.NamespacedName, &epAfter2)
	if epAfter2.ResourceVersion != epAfter1.ResourceVersion {
		t.Fatalf("expected ModelEndpoint 2nd identical reconcile to skip Status().Update; rv changed %s -> %s",
			epAfter1.ResourceVersion, epAfter2.ResourceVersion)
	}
}
