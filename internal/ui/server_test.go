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

	nodeObj := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Addresses:  []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.11"}},
		},
	}
	secObj := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "omlx-auth", Namespace: "models"},
		Data:       map[string][]byte{"api_key": []byte("super-secret-value")},
	}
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

	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nodeObj, secObj, srvObj, mdlObj).Build()
	uiSrv := &Server{Addr: ":0", Version: "v0.2.4", Client: k8sCli}
	h := uiSrv.Handler()

	// 1. Static index.html
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "KubeOcto") {
		t.Fatalf("GET / failed: code=%d", rec.Code)
	}

	// 2. Nodes & Secrets (verify secret VALUE is never leaked)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"gpu-node-1"`) {
		t.Fatalf("GET /api/v1/nodes failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/secrets?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"omlx-auth"`) || strings.Contains(rec.Body.String(), "super-secret-value") {
		t.Fatalf("GET /api/v1/secrets failed or leaked value: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Create, Patch, Test, Delete Server
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/servers", bytes.NewBufferString(`{"namespace":"models","name":"gpu-1","type":"kubernetes","nodeName":"gpu-node-1","runtimeClassName":"nvidia"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/servers failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/servers/test", bytes.NewBufferString(`{"type":"kubernetes","nodeName":"gpu-node-1"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/v1/servers/test failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/servers/models/gpu-1", bytes.NewBufferString(`{"syncInterval":"15s"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/servers failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Patch model state + serverRefs
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/models/models/qwen3-8b", bytes.NewBufferString(`{"state":"unloaded","pinned":false,"serverRefs":["mac-1"]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH model failed: %d %s", rec.Code, rec.Body.String())
	}
	var patched v1alpha1.Model
	_ = json.Unmarshal(rec.Body.Bytes(), &patched)
	if patched.Spec.State != v1alpha1.ModelStateUnloaded {
		t.Fatalf("expected unloaded, got %q", patched.Spec.State)
	}

	// 5. Create model via YAML & update via PUT YAML
	rec = httptest.NewRecorder()
	yamlDoc := "apiVersion: kubeocto.io/v1alpha1\nkind: Model\nmetadata:\n  name: yaml-test\n  namespace: models\nspec:\n  engine: omlx\n  serverRef: mac-1\n  modelId: SmolLM2\n  state: on-demand\n"
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/yaml", bytes.NewBufferString(yamlDoc)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/models/yaml failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/models/models/yaml-test/yaml", bytes.NewBufferString(strings.Replace(yamlDoc, "on-demand", "loaded", 1))))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"loaded"`) {
		t.Fatalf("PUT yaml failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Preview & Parse YAML round-trip (vLLM)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/preview-yaml", bytes.NewBufferString(`{"namespace":"models","name":"qwen-vllm","engine":"vllm","modelId":"Qwen/Qwen3-8B","serverRefs":["gpu-1"],"port":8000,"vllm":{"gpuMemUtil":"0.85","maxModelLen":"32768"}}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "--gpu-memory-utilization") {
		t.Fatalf("POST /api/v1/models/preview-yaml failed: %d %s", rec.Code, rec.Body.String())
	}
	previewYAML := rec.Body.String()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/parse-yaml", bytes.NewBufferString(previewYAML)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"engine":"vllm"`) {
		t.Fatalf("POST /api/v1/models/parse-yaml failed: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Activity & Activity logs
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/activity/logs?kind=Model&namespace=models&name=qwen3-8b", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"qwen3-8b"`) {
		t.Fatalf("GET /api/v1/activity/logs failed: %d %s", rec.Code, rec.Body.String())
	}

	// 8. Benchmarks CRUD
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks", bytes.NewBufferString(`{"namespace":"models","name":"bench-qwen","modelRef":"qwen3-8b","serverRef":"mac-1","suite":"quick","tag":"mlx-4bit"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/benchmarks failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/benchmarks?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bench-qwen"`) {
		t.Fatalf("GET /api/v1/benchmarks failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/benchmarks/models/bench-qwen", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/benchmarks failed: %d", rec.Code)
	}

	// 7. Delete model & server
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/models/models/yaml-test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE model failed: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/servers/models/gpu-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE server failed: %d", rec.Code)
	}
}
