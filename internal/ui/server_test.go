package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestUIServerEndpoints(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	srvObj := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "mac-1", Namespace: "models"},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerTypeOmlx, Omlx: &v1alpha1.OmlxServerConfig{Endpoint: "http://omlx:8005"}},
		Status:     v1alpha1.ModelServerStatus{Ready: true, Phase: "Connected", TotalModels: 1, LoadedModels: 1},
	}
	mdlObj := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen3-8b", Namespace: "models"},
		Spec:       v1alpha1.ModelSpec{Engine: "omlx", ServerRef: "mac-1", ModelID: "Qwen3-8B-4bit", State: v1alpha1.ModelStateLoaded},
		Status:     v1alpha1.ModelStatus{Ready: true, Phase: "Loaded", ServerList: "mac-1", Size: "4.8 GB"},
	}

	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(srvObj, mdlObj).Build()
	uiSrv := &Server{Addr: ":0", Version: "v0.2.3", Client: k8sCli}
	h := uiSrv.Handler()

	// 1. Static index.html
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "KubeOcto") {
		t.Fatalf("GET / failed: code=%d", rec.Code)
	}

	// 2. List servers
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/servers?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mac-1"`) {
		t.Fatalf("GET /api/v1/servers failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Patch model state -> unloaded
	rec = httptest.NewRecorder()
	patchBody := bytes.NewBufferString(`{"state":"unloaded","pinned":false}`)
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/models/models/qwen3-8b", patchBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH model failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var patched v1alpha1.Model
	_ = json.Unmarshal(rec.Body.Bytes(), &patched)
	if patched.Spec.State != v1alpha1.ModelStateUnloaded {
		t.Fatalf("expected state=unloaded, got %q", patched.Spec.State)
	}

	// 4. Create model
	rec = httptest.NewRecorder()
	createBody := bytes.NewBufferString(`{"namespace":"models","name":"smol-test","engine":"omlx","modelId":"SmolLM2","serverRefs":["mac-1"],"state":"on-demand","hfRepo":"mlx-community/SmolLM2"}`)
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models", createBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST model failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. YAML endpoint
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models/models/smol-test/yaml", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kind: Model") {
		t.Fatalf("GET yaml failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Delete model
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/models/models/smol-test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE model failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}
