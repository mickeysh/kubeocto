package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/telemetry"
)

func TestRevisionsPlaygroundTelemetryAndCachePrune(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	// Mock streaming OpenAI chat server for Playground test.
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking...\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello!\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer chatSrv.Close()

	oldSpec := v1alpha1.ModelSpec{Engine: "omlx", ModelID: "qwen-old", ServerRef: "mac-1", State: v1alpha1.ModelStateLoaded}
	oldJSON, _ := json.Marshal(oldSpec)
	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "mac-1", Namespace: "models"},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerTypeOmlx, Omlx: &v1alpha1.OmlxServerConfig{Endpoint: chatSrv.URL}},
		Status:     v1alpha1.ModelServerStatus{Ready: true, Phase: "Connected", Memory: "128 GiB"},
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "models"},
		Spec:       v1alpha1.ModelSpec{Engine: "omlx", ModelID: "qwen-new", ServerRef: "mac-1", State: v1alpha1.ModelStateLoaded},
		Status: v1alpha1.ModelStatus{
			Ready: true, Loaded: true, Phase: "Loaded",
			Revisions: []v1alpha1.ModelRevision{
				{Revision: 2, SpecHash: "h2", Summary: "modelId", Outcome: "Ready"},
				{Revision: 1, SpecHash: "h1", Summary: "initial", Outcome: "Superseded", SpecJSON: string(oldJSON)},
			},
		},
	}
	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "hf-cache", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage:  v1alpha1.ModelCacheStorageSpec{Size: "200Gi"},
			Contents: &v1alpha1.ModelCacheContentsSpec{Models: []string{"Qwen/Qwen4-35B-A3B-FP8"}},
		},
		Status: v1alpha1.ModelCacheStatus{PVCName: "hf-cache"},
	}

	k8sCli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.ModelCache{}).WithObjects(srv, mdl, mc).Build()
	col := telemetry.NewCollector(k8sCli)
	col.PollOnce(httptest.NewRequest(http.MethodGet, "/", nil).Context())

	uiSrv := &Server{Addr: ":0", Version: "v0.3.2", Client: k8sCli, Telemetry: col}
	h := uiSrv.Handler()

	// 1. Playground streaming SSE chat
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/models/qwen/chat",
		bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Hello!"`) || !strings.Contains(rec.Body.String(), "event: metrics") {
		t.Fatalf("POST /chat failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Revisions list & revert
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models/models/qwen/revisions", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "qwen-old") {
		t.Fatalf("GET /revisions failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/models/qwen/revisions/1/revert", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"qwen-old"`) {
		t.Fatalf("POST /revisions/1/revert failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Telemetry snapshot
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/telemetry?namespace=models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"models/mac-1"`) {
		t.Fatalf("GET /api/v1/telemetry failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Cache scan & prune
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/caches/models/hf-cache/scan", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"hf-cache-scan-`) {
		t.Fatalf("POST /scan failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/caches/models/hf-cache/prune",
		bytes.NewBufferString(`{"models":["Qwen/Qwen4-35B-A3B-FP8"]}`)))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"hf-cache-prune-`) {
		t.Fatalf("POST /prune failed: %d %s", rec.Code, rec.Body.String())
	}
}
