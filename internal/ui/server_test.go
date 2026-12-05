package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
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

func TestCacheAndBenchmarkEndpoints(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = storagev1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "shared-rwx", Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}},
		Provisioner: "csi.example.io/fs",
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen4-35b", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Engine: "vllm", ModelID: "qwen4-35b", ServerRefs: []string{"gpu-1"},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "vllm", Args: []string{"Qwen/Qwen4-35B-A3B-FP8", "--served-model-name", "qwen4-35b"},
					}}},
				},
			},
		},
	}

	nimMdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "nim-rerank", Namespace: "models"},
		Spec:       v1alpha1.ModelSpec{Engine: "nim", ModelID: "nvidia/llama-nemotron-rerank-1b-v2", ServerRefs: []string{"gpu-1"}},
	}
	otherCache := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-cache", Namespace: "other-ns"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage:  v1alpha1.ModelCacheStorageSpec{Size: "100Gi"},
			Contents: &v1alpha1.ModelCacheContentsSpec{Models: []string{"RedHatAI/gemma-4-26B-A4B-it-NVFP4"}},
		},
	}

	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sc, mdl, nimMdl, otherCache).Build()
	uiSrv := &Server{Addr: ":0", Version: "v0.3.1", Client: k8sCli}
	h := uiSrv.Handler()

	// 1. StorageClasses
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/storageclasses", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shared-rwx"`) {
		t.Fatalf("GET /api/v1/storageclasses failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Auto-detected model HF repos (vLLM allowlist + existing ModelCache merge, excludes nim)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/caches/model-repos?namespace=models", nil))
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"Qwen/Qwen4-35B-A3B-FP8"`) ||
		!strings.Contains(rec.Body.String(), `"RedHatAI/gemma-4-26B-A4B-it-NVFP4"`) ||
		strings.Contains(rec.Body.String(), `"nvidia/llama-nemotron-rerank-1b-v2"`) {
		t.Fatalf("GET /api/v1/caches/model-repos unexpected response: %d %s", rec.Code, rec.Body.String())
	}

	// 2b. HuggingFace Hub typeahead proxy
	var gotAuth string
	hfMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"Qwen/Qwen4-35B-A3B-FP8","downloads":12345,"likes":99,"gated":"auto"}]`))
	}))
	defer hfMock.Close()
	origHF := hfAPIBaseURL
	hfAPIBaseURL = hfMock.URL
	defer func() { hfAPIBaseURL = origHF }()

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/caches/hf-search?q=qwen4", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Qwen/Qwen4-35B-A3B-FP8"`) || !strings.Contains(rec.Body.String(), `"gated":true`) {
		t.Fatalf("GET /api/v1/caches/hf-search failed: %d %s", rec.Code, rec.Body.String())
	}
	if gotAuth != "" {
		t.Fatalf("expected no auth header without secret, got %q", gotAuth)
	}

	// 3. Create ModelCache with pasted HF token (verifies Secret created, token never echoed, Retain default)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/caches", bytes.NewBufferString(`{
		"namespace":"models","name":"hf-cache","size":"200Gi","storageClassName":"shared-rwx",
		"accessModes":["ReadWriteMany"],"hfTokenRaw":"hf_secret_12345","models":["Qwen/Qwen4-35B-A3B-FP8"],
		"cacheLmEvalWheels":true,"prewarmNow":true
	}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/caches failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "hf_secret_12345") {
		t.Fatalf("HF token raw value leaked in POST /api/v1/caches response!")
	}
	var sec corev1.Secret
	if err := k8sCli.Get(httptest.NewRequest(http.MethodGet, "/", nil).Context(), types.NamespacedName{Namespace: "models", Name: "hf-cache-hf-token"}, &sec); err != nil {
		t.Fatalf("expected HF token Secret to be created: %v", err)
	}

	// 4. List & Warm cache
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/caches?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hf-cache"`) {
		t.Fatalf("GET /api/v1/caches failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/caches/models/hf-cache/warm", bytes.NewBufferString(`{"addDatasets":["openai/gsm8k"]}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"openai/gsm8k"`) {
		t.Fatalf("POST /api/v1/caches/.../warm failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/caches/models/hf-cache", bytes.NewBufferString(`{"reclaimPolicy":"Delete","setDatasets":true,"datasets":["openai/gsm8k","lukaemon/bbh"],"cacheLmEvalWheels":false}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Delete"`) || !strings.Contains(rec.Body.String(), `"lukaemon/bbh"`) {
		t.Fatalf("PATCH /api/v1/caches failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Benchmark CRUD with cacheRef
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks", bytes.NewBufferString(`{
		"namespace":"models","name":"bm-1","modelRef":"qwen4-35b","suite":"lm-eval",
		"lmEvalTasks":["gsm8k"],"cacheRef":{"name":"hf-cache"}
	}`)))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"hf-cache"`) {
		t.Fatalf("POST /api/v1/benchmarks failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/benchmarks?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bm-1"`) {
		t.Fatalf("GET /api/v1/benchmarks failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/benchmarks/models/bm-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/benchmarks failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Delete cache (default retain)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/caches/models/hf-cache", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/caches failed: %d %s", rec.Code, rec.Body.String())
	}
}
