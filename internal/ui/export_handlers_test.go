package ui

import (
	"bytes"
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

func TestExportK8sHandlers(t *testing.T) {
	sch := runtime.NewScheme()
	_ = corev1.AddToScheme(sch)
	_ = v1alpha1.AddToScheme(sch)

	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type: v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{
				NodeName:         "gpu-node-01",
				RuntimeClassName: "nvidia",
			},
		},
	}
	model := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen-test", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "Qwen/Qwen3-8B",
			ServerRefs: []string{"gpu-1"},
			Port:       8000,
			Service:    &v1alpha1.ModelServiceSpec{Enabled: true},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "vllm",
							Image: "vllm/vllm-openai:latest",
							Ports: []corev1.ContainerPort{{ContainerPort: 8000}},
						}},
					},
				},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(srv, model).Build()
	s := &Server{Client: c}
	h := s.Handler()

	// 1. GET /api/v1/models/{ns}/{name}/export-k8s (cluster-pinned)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models/models/qwen-test/export-k8s", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET export-k8s failed: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "kind: Deployment") || !strings.Contains(body, "kind: Service") || !strings.Contains(body, "gpu-node-01") {
		t.Fatalf("unexpected export-k8s output:\n%s", body)
	}

	// 2. GET /api/v1/models/{ns}/{name}/export-k8s?portable=true&download=true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models/models/qwen-test/export-k8s?portable=true&download=true", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET portable export-k8s failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "gpu-node-01") {
		t.Fatalf("portable export should not include node hostname:\n%s", rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "qwen-test-k8s.yaml") {
		t.Fatalf("expected download Content-Disposition, got %q", cd)
	}

	// 3. POST /api/v1/models/export-k8s (raw YAML)
	rawModel := `apiVersion: kubeocto.io/v1alpha1
kind: Model
metadata:
  name: raw-vllm
  namespace: default
spec:
  engine: vllm
  modelId: Qwen/Qwen3-8B
  port: 8000
  kubernetes:
    template:
      spec:
        containers:
          - name: vllm
            image: vllm/vllm-openai:latest
`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/export-k8s?portable=true", bytes.NewBufferString(rawModel)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST export-k8s failed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "name: raw-vllm") || !strings.Contains(rec.Body.String(), "kind: Service") {
		t.Fatalf("unexpected POST export-k8s output:\n%s", rec.Body.String())
	}

	// 4. RBAC check: viewer can call POST /api/v1/models/export-k8s
	req := httptest.NewRequest(http.MethodPost, "/api/v1/models/export-k8s", nil)
	if role := requiredRoleForRequest(req); role != "viewer" {
		t.Fatalf("expected viewer role for POST /api/v1/models/export-k8s, got %q", role)
	}
}
