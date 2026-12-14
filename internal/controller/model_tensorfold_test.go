package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestTensorFoldServerAndModelReconcile(t *testing.T) {
	tfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"1.4.2","memory_used_gib":32,"memory_total_gib":128}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen4-35b-a3b","owned_by":"tensorfold"}]}`))
		case "/metrics":
			_, _ = w.Write([]byte("tensorfold:kv_cache_usage_perc 0.18\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tfSrv.Close()

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}

	msrv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "mac-tf", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type: v1alpha1.ServerTypeTensorFold,
			TensorFold: &v1alpha1.TensorFoldServerConfig{
				Endpoint:       tfSrv.URL,
				DiscoverModels: true,
			},
		},
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen4-tf", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Engine:    "tensorfold",
			ModelID:   "qwen4-35b-a3b",
			ServerRef: "mac-tf",
			State:     v1alpha1.ModelStateLoaded,
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.ModelServer{}, &v1alpha1.Model{}).
		WithObjects(msrv, mdl).Build()

	srvRec := &ModelServerReconciler{Client: cl, Scheme: scheme, Clients: NewClientCache()}
	if _, err := srvRec.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "mac-tf", Namespace: "models"}}); err != nil {
		t.Fatalf("ModelServer reconcile: %v", err)
	}
	var gotSrv v1alpha1.ModelServer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "mac-tf", Namespace: "models"}, &gotSrv); err != nil {
		t.Fatalf("get ModelServer: %v", err)
	}
	if !gotSrv.Status.Ready || gotSrv.Status.Phase != "Connected" || gotSrv.Status.ServerVersion != "1.4.2" || gotSrv.Status.LoadedModels != 1 {
		t.Fatalf("unexpected ModelServer status: %+v", gotSrv.Status)
	}

	mdlRec := &ModelReconciler{Client: cl, Scheme: scheme, Clients: NewClientCache()}
	if _, err := mdlRec.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "qwen4-tf", Namespace: "models"}}); err != nil {
		t.Fatalf("Model reconcile: %v", err)
	}
	var gotMdl v1alpha1.Model
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "qwen4-tf", Namespace: "models"}, &gotMdl); err != nil {
		t.Fatalf("get Model: %v", err)
	}
	if !gotMdl.Status.Ready || !gotMdl.Status.Loaded || gotMdl.Status.Phase != "Loaded" || gotMdl.Status.KVCacheUsage != "18.0%" {
		t.Fatalf("unexpected Model status: %+v", gotMdl.Status)
	}
}
