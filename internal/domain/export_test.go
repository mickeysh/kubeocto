package domain

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigyaml "sigs.k8s.io/yaml"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func sampleExportModel() (*v1alpha1.Model, map[string]*v1alpha1.ModelServer, *v1alpha1.ModelCache) {
	m := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gemma4-26b",
			Namespace: "models",
		},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "gemma-4-26b",
			ServerRefs: []string{"gpu-1", "gpu-2"},
			State:      v1alpha1.ModelStateLoaded,
			Port:       8000,
			CacheRef: &v1alpha1.CacheRefSpec{
				Name:      "shared-hf-cache",
				MountPath: "/cache",
			},
			KVOffload: &v1alpha1.KVOffloadSpec{
				Enabled:          true,
				Backend:          "lmcache",
				StorageClassName: "local-nvme",
				Size:             "100Gi",
				MountPath:        "/kv-cache",
			},
			Provenance: &v1alpha1.ModelProvenance{
				ImageDigest: "sha256:abcdef0123456789",
				HFRevision:  "main-rev-123",
			},
			Service: &v1alpha1.ModelServiceSpec{
				Enabled: true,
				Annotations: map[string]string{
					"prometheus.io/scrape": "true",
					"kubeocto.io/internal": "strip-me",
				},
			},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				DeploymentMetadata: &v1alpha1.ObjectMetaTemplate{
					Labels: map[string]string{
						"example.com/model": "gemma4-26b",
					},
					Annotations: map[string]string{
						"example.com/owner":   "ml-platform",
						"kubeocto.io/managed": "strip-me",
					},
				},
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "vllm",
							Image: "vllm/vllm-openai:v0.10.0",
							Args:  []string{"--model", "google/gemma-4-26b", "--port", "8000"},
							Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8000}},
						}},
					},
				},
			},
		},
	}

	servers := map[string]*v1alpha1.ModelServer{
		"gpu-1": {
			ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
			Spec: v1alpha1.ModelServerSpec{
				Type: v1alpha1.ServerTypeKubernetes,
				Kubernetes: &v1alpha1.KubernetesServerConfig{
					NodeName:           "node-gpu-01",
					RuntimeClassName:   "nvidia",
					DefaultHostNetwork: true,
				},
			},
		},
		"gpu-2": {
			ObjectMeta: metav1.ObjectMeta{Name: "gpu-2", Namespace: "models"},
			Spec: v1alpha1.ModelServerSpec{
				Type: v1alpha1.ServerTypeKubernetes,
				Kubernetes: &v1alpha1.KubernetesServerConfig{
					NodeName:           "node-gpu-02",
					RuntimeClassName:   "nvidia",
					DefaultHostNetwork: true,
				},
			},
		},
	}

	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-hf-cache", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			HFTokenSecretRef: &v1alpha1.SecretKeyRef{Name: "hf-token", Key: "token"},
		},
		Status: v1alpha1.ModelCacheStatus{PVCName: "shared-hf-pvc"},
	}

	return m, servers, mc
}

func TestExportStandaloneYAML_ClusterPinnedMultiServer(t *testing.T) {
	m, servers, mc := sampleExportModel()

	raw, err := ExportStandaloneYAML(m, servers, mc, DefaultExportOptions())
	if err != nil {
		t.Fatalf("ExportStandaloneYAML failed: %v", err)
	}
	text := string(raw)

	// Must not contain KubeOcto CRD or operator-only metadata.
	if strings.Contains(text, "kubeocto.io/") {
		t.Fatalf("exported YAML still contains kubeocto.io/ metadata:\n%s", text)
	}
	if strings.Contains(text, "creationTimestamp") {
		t.Fatalf("exported YAML should strip creationTimestamp:\n%s", text)
	}
	if strings.Contains(text, "ownerReferences") {
		t.Fatalf("exported YAML should not contain ownerReferences:\n%s", text)
	}

	chunks := splitYAMLDocuments(raw)
	// Expected: PVC + Deployment for gpu-1, PVC + Deployment for gpu-2, and 1 Service = 5 docs.
	var deps []appsv1.Deployment
	var svcs []corev1.Service
	var pvcs []corev1.PersistentVolumeClaim
	for _, ch := range chunks {
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := sigyaml.Unmarshal(ch, &hdr); err != nil {
			t.Fatalf("unmarshal header: %v", err)
		}
		switch hdr.Kind {
		case "Deployment":
			var d appsv1.Deployment
			if err := sigyaml.Unmarshal(ch, &d); err != nil {
				t.Fatalf("unmarshal Deployment: %v", err)
			}
			deps = append(deps, d)
		case "Service":
			var s corev1.Service
			if err := sigyaml.Unmarshal(ch, &s); err != nil {
				t.Fatalf("unmarshal Service: %v", err)
			}
			svcs = append(svcs, s)
		case "PersistentVolumeClaim":
			var p corev1.PersistentVolumeClaim
			if err := sigyaml.Unmarshal(ch, &p); err != nil {
				t.Fatalf("unmarshal PVC: %v", err)
			}
			pvcs = append(pvcs, p)
		}
	}

	if len(deps) != 2 || len(pvcs) != 2 || len(svcs) != 1 {
		t.Fatalf("got %d Deployments, %d PVCs, %d Services; want 2, 2, 1", len(deps), len(pvcs), len(svcs))
	}

	if deps[0].Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != "node-gpu-01" {
		t.Fatalf("expected node-gpu-01 nodeSelector, got %v", deps[0].Spec.Template.Spec.NodeSelector)
	}
	if deps[0].Spec.Template.Spec.RuntimeClassName == nil || *deps[0].Spec.Template.Spec.RuntimeClassName != "nvidia" {
		t.Fatalf("expected runtimeClassName nvidia, got %v", deps[0].Spec.Template.Spec.RuntimeClassName)
	}
	if !strings.Contains(deps[0].Spec.Template.Spec.Containers[0].Image, "@sha256:abcdef0123456789") {
		t.Fatalf("expected pinned image digest, got %s", deps[0].Spec.Template.Spec.Containers[0].Image)
	}
	if svcs[0].Spec.Selector["app.kubernetes.io/name"] != "gemma4-26b" {
		t.Fatalf("expected multi-server Service selector app.kubernetes.io/name=gemma4-26b, got %v", svcs[0].Spec.Selector)
	}
	if svcs[0].Annotations["prometheus.io/scrape"] != "true" {
		t.Fatalf("expected preserved Service annotation, got %v", svcs[0].Annotations)
	}
}

func TestExportStandaloneYAML_PortableAndNamespaceOverride(t *testing.T) {
	m, servers, mc := sampleExportModel()
	opts := DefaultExportOptions()
	opts.Portable = true
	opts.Namespace = "inference-prod"
	opts.IncludeKVOffloadPVC = false

	raw, err := ExportStandaloneYAML(m, servers, mc, opts)
	if err != nil {
		t.Fatalf("ExportStandaloneYAML portable failed: %v", err)
	}
	if strings.Contains(string(raw), "kubernetes.io/hostname") {
		t.Fatalf("portable export must strip kubernetes.io/hostname:\n%s", string(raw))
	}

	chunks := splitYAMLDocuments(raw)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 docs (1 Deployment + 1 Service), got %d", len(chunks))
	}
	var dep appsv1.Deployment
	if err := sigyaml.Unmarshal(chunks[0], &dep); err != nil {
		t.Fatalf("unmarshal Deployment: %v", err)
	}
	if dep.Name != "gemma4-26b" || dep.Namespace != "inference-prod" {
		t.Fatalf("unexpected Deployment metadata: %s/%s", dep.Namespace, dep.Name)
	}
	var svc corev1.Service
	if err := sigyaml.Unmarshal(chunks[1], &svc); err != nil {
		t.Fatalf("unmarshal Service: %v", err)
	}
	if svc.Namespace != "inference-prod" || svc.Spec.Selector["app"] != "gemma4-26b" {
		t.Fatalf("unexpected Service: ns=%s selector=%v", svc.Namespace, svc.Spec.Selector)
	}
}

func TestParseAndExportYAML_MultiDocAndNonK8sError(t *testing.T) {
	multiDoc := `apiVersion: kubeocto.io/v1alpha1
kind: ModelServer
metadata:
  name: gpu-1
  namespace: models
spec:
  type: kubernetes
  kubernetes:
    nodeName: worker-a
    runtimeClassName: nvidia
---
apiVersion: kubeocto.io/v1alpha1
kind: Model
metadata:
  name: qwen3-8b
  namespace: models
spec:
  engine: vllm
  modelId: Qwen/Qwen3-8B
  serverRefs: [gpu-1]
  port: 8000
  kubernetes:
    template:
      spec:
        containers:
          - name: vllm
            image: vllm/vllm-openai:latest
            ports:
              - containerPort: 8000
`
	out, err := ParseAndExportYAML([]byte(multiDoc), DefaultExportOptions())
	if err != nil {
		t.Fatalf("ParseAndExportYAML failed: %v", err)
	}
	if !strings.Contains(string(out), "worker-a") || !strings.Contains(string(out), "kind: Service") {
		t.Fatalf("unexpected exported output:\n%s", string(out))
	}

	omlxDoc := `apiVersion: kubeocto.io/v1alpha1
kind: Model
metadata:
  name: qwen-mlx
  namespace: models
spec:
  engine: omlx
  modelId: Qwen3-8B-4bit
  serverRefs: [mac-studio]
`
	if _, err := ParseAndExportYAML([]byte(omlxDoc), DefaultExportOptions()); err == nil {
		t.Fatalf("expected error exporting non-Kubernetes oMLX Model")
	}
}

func TestExportModelsStandaloneYAML_MultiModelAndDeduplicatedPVCs(t *testing.T) {
	m1, servers, mc := sampleExportModel()
	mc.Spec.Storage = v1alpha1.ModelCacheStorageSpec{
		StorageClassName: "nfs-rwx",
		Size:             "500Gi",
		AccessModes:      []string{"ReadWriteMany"},
	}
	m1.Spec.ServerRefs = []string{"gpu-1"}
	m1.Spec.KVOffload = nil
	m1.Spec.Kubernetes.Template.Spec.Volumes = []corev1.Volume{{
		Name: "extra-vol",
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "extra-data-pvc"},
		},
	}}

	m2 := m1.DeepCopy()
	m2.Name = "qwen4-35b"
	m2.Spec.ModelID = "qwen4-35b"
	m2.Spec.Kubernetes.Template.Spec.Volumes = nil

	scName := "nfs-rwx"
	pvcs := map[string]*corev1.PersistentVolumeClaim{
		"models/shared-hf-pvc": {
			ObjectMeta: metav1.ObjectMeta{
				Name:      "shared-hf-pvc",
				Namespace: "models",
				Annotations: map[string]string{
					"pv.kubernetes.io/bind-completed": "yes",
					"kubeocto.io/cache":               "shared-hf-cache",
					"custom.io/keep":                  "true",
				},
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				StorageClassName: &scName,
				VolumeName:       "pv-12345",
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			},
		},
		"models/extra-data-pvc": {
			ObjectMeta: metav1.ObjectMeta{Name: "extra-data-pvc", Namespace: "models"},
			Spec: corev1.PersistentVolumeClaimSpec{
				StorageClassName: &scName,
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		},
	}

	caches := map[string]*v1alpha1.ModelCache{"models/shared-hf-cache": mc}
	out, err := ExportModelsStandaloneYAML([]*v1alpha1.Model{m1, m2}, servers, caches, pvcs, DefaultExportOptions())
	if err != nil {
		t.Fatalf("ExportModelsStandaloneYAML failed: %v", err)
	}
	text := string(out)

	if strings.Contains(text, "pv-12345") || strings.Contains(text, "bind-completed") || strings.Contains(text, "kubeocto.io/") {
		t.Fatalf("sanitized PVC leaked runtime/operator fields:\n%s", text)
	}
	if !strings.Contains(text, "custom.io/keep: \"true\"") {
		t.Fatalf("expected user annotation preserved on PVC:\n%s", text)
	}

	// Count documents: 2 deduplicated PVCs + 2 Deployments + 2 Services = 6 docs.
	chunks := splitYAMLDocuments(out)
	var pvcCount, depCount, svcCount int
	for _, ch := range chunks {
		var hdr struct {
			Kind string `json:"kind"`
		}
		_ = sigyaml.Unmarshal(ch, &hdr)
		switch hdr.Kind {
		case "PersistentVolumeClaim":
			pvcCount++
		case "Deployment":
			depCount++
		case "Service":
			svcCount++
		}
	}
	if pvcCount != 2 || depCount != 2 || svcCount != 2 {
		t.Fatalf("expected 2 PVCs (deduplicated), 2 Deployments, 2 Services; got %d, %d, %d", pvcCount, depCount, svcCount)
	}
}
