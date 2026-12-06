package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func newTestUIServer(t *testing.T, auth AuthConfig, objs ...runtime.Object) *Server {
	t.Helper()
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	_ = v1alpha1.AddToScheme(sch)
	cli := fake.NewClientBuilder().WithScheme(sch).WithRuntimeObjects(objs...).Build()
	return &Server{
		Version: "v0.3.3",
		Client:  cli,
		Auth:    auth,
	}
}

func TestAuthMiddlewareTokenAndProxy(t *testing.T) {
	srv := newTestUIServer(t, AuthConfig{
		Mode:        "token",
		AdminToken:  "secret-admin",
		ViewerToken: "secret-viewer",
	})
	h := srv.Handler()

	// Unauthenticated API call -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Viewer GET -> 200
	req = httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret-viewer")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for viewer GET, got %d", rec.Code)
	}

	// Viewer DELETE -> 403
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/models/default/foo", nil)
	req.Header.Set("Authorization", "Bearer secret-viewer")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer DELETE, got %d", rec.Code)
	}

	// /api/v1/auth/me always returns 200 with identity
	req = httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer secret-admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"role":"admin"`) {
		t.Fatalf("unexpected /api/v1/auth/me response: %d %s", rec.Code, rec.Body.String())
	}

	// Proxy mode check
	proxySrv := newTestUIServer(t, AuthConfig{Mode: "proxy"})
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/models/default/foo", nil)
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Set("X-Forwarded-Role", "viewer")
	rec = httptest.NewRecorder()
	proxySrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for proxy viewer, got %d", rec.Code)
	}
}

func TestSupportBundleRedaction(t *testing.T) {
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			ModelID: "org/model",
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: "vllm",
							Env: []corev1.EnvVar{
								{Name: "HF_TOKEN", Value: "hf_supersecret123"},
								{Name: "PUBLIC_FLAG", Value: "visible"},
							},
						}},
					},
				},
			},
		},
	}
	srv := newTestUIServer(t, AuthConfig{Mode: "none"}, mdl)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/support-bundle?namespace=models", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("invalid gzip: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar read: %v", err)
		}
		b, _ := io.ReadAll(tr)
		files[hdr.Name] = string(b)
	}

	modelsJSON := files["kubeocto-support-bundle/models.json"]
	if strings.Contains(modelsJSON, "hf_supersecret123") {
		t.Fatalf("secret leaked in support bundle!")
	}
	if !strings.Contains(modelsJSON, "[REDACTED]") || !strings.Contains(modelsJSON, "visible") {
		t.Fatalf("unexpected redaction output: %s", modelsJSON)
	}
	var sum map[string]any
	if err := json.Unmarshal([]byte(files["kubeocto-support-bundle/summary.json"]), &sum); err != nil {
		t.Fatalf("invalid summary.json: %v", err)
	}
}

func TestStaticSubdirectoriesEmbedded(t *testing.T) {
	srv := newTestUIServer(t, AuthConfig{Mode: "none"})
	h := srv.Handler()
	for _, p := range []string{"/css/sidebar.css", "/js/playground.js", "/js/diagnostics.js", "/js/jobs.js"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("expected embedded static asset %s to return 200, got %d (len=%d)", p, rec.Code, rec.Body.Len())
		}
	}
}

func TestJobsListLogsRetryStop(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "hf-cache-warm-1",
			Namespace: "models",
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/job-kind":         "cache-warm",
				"kubeocto.io/owner-kind":       "ModelCache",
				"kubeocto.io/owner-name":       "hf-cache",
			},
		},
		Status: batchv1.JobStatus{Succeeded: 1},
	}
	srv := newTestUIServer(t, AuthConfig{Mode: "none"}, job)
	h := srv.Handler()

	// List jobs
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs?namespace=models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"kind":"cache-warm"`) {
		t.Fatalf("unexpected GET /api/v1/jobs response: %d %s", rec.Code, rec.Body.String())
	}

	// Retry job creates a cloned job
	req = httptest.NewRequest(http.MethodPost, "/api/v1/jobs/models/hf-cache-warm-1/retry", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"status":"restarted"`) {
		t.Fatalf("unexpected retry response: %d %s", rec.Code, rec.Body.String())
	}

	// Stop/delete original job
	req = httptest.NewRequest(http.MethodPost, "/api/v1/jobs/models/hf-cache-warm-1/stop", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on stop, got %d %s", rec.Code, rec.Body.String())
	}
}
