package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestRunPreFlightCSINodeAndTaints(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = storagev1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	scName := "shared-csi"
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1"},
		Spec: corev1.NodeSpec{
			Taints: []corev1.Taint{{Key: "gpu", Value: "thor", Effect: corev1.TaintEffectNoSchedule}},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	csiNode := &storagev1.CSINode{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1"},
		Spec:       storagev1.CSINodeSpec{Drivers: []storagev1.CSINodeDriver{{Name: "other.csi.driver"}}},
	}
	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: scName},
		Provisioner: "csi.example.com",
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "hf-cache", Namespace: "models"},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &scName,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "hf-cache", Namespace: "models"},
		Spec:       v1alpha1.ModelCacheSpec{Storage: v1alpha1.ModelCacheStorageSpec{Size: "100Gi"}},
		Status:     v1alpha1.ModelCacheStatus{PVCName: "hf-cache"},
	}
	srv := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
		Spec: v1alpha1.ModelServerSpec{
			Type:       v1alpha1.ServerTypeKubernetes,
			Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "gpu-node-1"},
		},
	}
	mdl := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Engine:     "vllm",
			ModelID:    "Qwen/Qwen4",
			ServerRefs: []string{"gpu-1"},
			CacheRef:   &v1alpha1.CacheRefSpec{Name: "hf-cache"},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "vllm", Image: "vllm:latest"}}},
				},
			},
		},
	}

	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node, csiNode, sc, pvc, mc, srv, mdl).Build()
	res := RunPreFlight(context.Background(), cli, mdl)
	if res.Passed {
		t.Fatalf("expected pre-flight to fail due to untolerated taint + missing CSI driver, got passed")
	}
	if !strings.Contains(res.Summary, "untolerated taint") || !strings.Contains(res.Summary, "csi.example.com") {
		t.Fatalf("unexpected pre-flight summary: %s", res.Summary)
	}

	// Fix toleration + register CSI driver -> should pass.
	mdl.Spec.Kubernetes.Template.Spec.Tolerations = []corev1.Toleration{{
		Key: "gpu", Operator: corev1.TolerationOpEqual, Value: "thor", Effect: corev1.TaintEffectNoSchedule,
	}}
	csiNode.Spec.Drivers = append(csiNode.Spec.Drivers, storagev1.CSINodeDriver{Name: "csi.example.com"})
	_ = cli.Update(context.Background(), csiNode)

	res2 := RunPreFlight(context.Background(), cli, mdl)
	if !res2.Passed {
		t.Fatalf("expected pre-flight to pass after fixing taint and CSI driver, got: %s", res2.Summary)
	}
}

func TestInspectPodWarningsFailedMount(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen-gpu-1-abc", Namespace: "models", Labels: map[string]string{"app": "qwen-gpu-1"}},
	}
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-mount", Namespace: "models"},
		Type:           corev1.EventTypeWarning,
		Reason:         "FailedMount",
		Message:        "MountVolume.SetUp failed for volume hf-cache: timed out",
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "qwen-gpu-1-abc", Namespace: "models"},
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, ev).Build()
	reason, msg, _ := InspectPodWarnings(context.Background(), cli, "models", "qwen-gpu-1")
	if reason != "FailedMount" || !strings.Contains(msg, "timed out") {
		t.Fatalf("expected FailedMount warning, got reason=%q msg=%q", reason, msg)
	}
}

func TestModelRevisionHistoryAndTrim(t *testing.T) {
	var limit int32 = 3
	mdl := &v1alpha1.Model{
		Spec: v1alpha1.ModelSpec{
			Engine:               "vllm",
			ModelID:              "qwen",
			RevisionHistoryLimit: &limit,
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "vllm", Image: "vllm:v1"}}},
				},
			},
		},
	}
	recordModelRevision(mdl, "hash1")
	mdl.Spec.Kubernetes.Template.Spec.Containers[0].Image = "vllm:v2"
	recordModelRevision(mdl, "hash2")
	mdl.Spec.Kubernetes.Template.Spec.Containers[0].Args = []string{"--max-model-len", "32768"}
	recordModelRevision(mdl, "hash3")
	mdl.Spec.State = v1alpha1.ModelStateUnloaded
	recordModelRevision(mdl, "hash4")

	if len(mdl.Status.Revisions) != 3 {
		t.Fatalf("expected 3 trimmed revisions, got %d", len(mdl.Status.Revisions))
	}
	if mdl.Status.Revisions[0].Revision != 4 || !strings.Contains(mdl.Status.Revisions[0].Summary, "state") {
		t.Fatalf("unexpected latest revision: %+v", mdl.Status.Revisions[0])
	}
	if !strings.Contains(mdl.Status.Revisions[1].Summary, "args") {
		t.Fatalf("expected args diff in rev 3, got %q", mdl.Status.Revisions[1].Summary)
	}
	updateRevisionOutcome(mdl, "hash4", "Ready")
	if mdl.Status.Revisions[0].Outcome != "Ready" {
		t.Fatalf("expected Ready outcome, got %q", mdl.Status.Revisions[0].Outcome)
	}
}

func TestRunPreFlightWaitForFirstConsumerAndNodePinning(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = storagev1.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	wfc := storagev1.VolumeBindingWaitForFirstConsumer
	scName := "local-nvme"
	sc := &storagev1.StorageClass{
		ObjectMeta:        metav1.ObjectMeta{Name: scName},
		Provisioner:       "rancher.io/local-path",
		VolumeBindingMode: &wfc,
	}
	node1 := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1"},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "gpu", Value: "nvidia", Effect: corev1.TaintEffectNoSchedule}}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	node2 := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-2"},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	srv1 := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Namespace: "models"},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerTypeKubernetes, Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "gpu-node-1"}},
	}
	srv2 := &v1alpha1.ModelServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-2", Namespace: "models"},
		Spec:       v1alpha1.ModelServerSpec{Type: v1alpha1.ServerTypeKubernetes, Kubernetes: &v1alpha1.KubernetesServerConfig{NodeName: "gpu-node-2"}},
	}
	mc := &v1alpha1.ModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "nvme-gpu-1", Namespace: "models"},
		Spec: v1alpha1.ModelCacheSpec{
			Storage: v1alpha1.ModelCacheStorageSpec{
				StorageClassName: scName,
				AccessModes:      []string{"ReadWriteOnce"},
				ServerRef:        "gpu-1",
			},
		},
		Status: v1alpha1.ModelCacheStatus{PVCName: "nvme-gpu-1"},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "nvme-gpu-1", Namespace: "models"},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &scName,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
	}

	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sc, node1, node2, srv1, srv2, mc, pvc).Build()

	// Matching serverRef + WaitForFirstConsumer Pending PVC should PASS.
	mdlOK := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			ServerRef: "gpu-1",
			CacheRef:  &v1alpha1.CacheRefSpec{Name: "nvme-gpu-1"},
			KVOffload: &v1alpha1.KVOffloadSpec{Enabled: true, StorageClassName: scName},
			Kubernetes: &v1alpha1.KubernetesModelConfig{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Tolerations: []corev1.Toleration{{Key: "gpu", Value: "nvidia", Effect: corev1.TaintEffectNoSchedule}},
					},
				},
			},
		},
	}
	res := RunPreFlight(context.Background(), cli, mdlOK)
	if !res.Passed {
		t.Fatalf("expected WaitForFirstConsumer + matching serverRef pre-flight to pass, got: %s", res.Summary)
	}

	// Mismatched serverRef (gpu-2 trying to mount cache pinned to gpu-1) should FAIL.
	mdlBad := mdlOK.DeepCopy()
	mdlBad.Spec.ServerRef = "gpu-2"
	resBad := RunPreFlight(context.Background(), cli, mdlBad)
	if resBad.Passed || !strings.Contains(resBad.Summary, "pinned to node") {
		t.Fatalf("expected pinned node mismatch failure, got passed=%v summary=%q", resBad.Passed, resBad.Summary)
	}

	// Verify ResolveCacheNodeScheduling derives GPU taint tolerations.
	rn, tols := ResolveCacheNodeScheduling(context.Background(), cli, mc, pvc)
	if rn != "gpu-node-1" || len(tols) != 1 || tols[0].Key != "gpu" || tols[0].Value != "nvidia" {
		t.Fatalf("unexpected resolved scheduling: node=%q tols=%+v", rn, tols)
	}
}

func TestInjectKVOffloadIntoPodSpec(t *testing.T) {
	var cpu int32 = 4
	ps := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "vllm", Image: "vllm:latest"}},
	}
	InjectKVOffloadIntoPodSpec(ps, &v1alpha1.KVOffloadSpec{
		Enabled:     true,
		Size:        "100Gi",
		CPUBufferGB: &cpu,
	}, "qwen-kv-gpu-1")

	if len(ps.Volumes) != 1 || ps.Volumes[0].PersistentVolumeClaim.ClaimName != "qwen-kv-gpu-1" {
		t.Fatalf("expected kv offload PVC volume, got %+v", ps.Volumes)
	}
	if len(ps.Containers[0].VolumeMounts) != 1 || ps.Containers[0].VolumeMounts[0].MountPath != "/kv-cache" {
		t.Fatalf("expected /kv-cache mount, got %+v", ps.Containers[0].VolumeMounts)
	}
	envMap := map[string]string{}
	for _, e := range ps.Containers[0].Env {
		envMap[e.Name] = e.Value
	}
	if envMap["LMCACHE_LOCAL_DISK"] != "file:///kv-cache/" || envMap["LMCACHE_MAX_LOCAL_DISK_SIZE"] != "80" || envMap["LMCACHE_MAX_LOCAL_CPU_SIZE"] != "4" {
		t.Fatalf("unexpected LMCache env vars: %+v", envMap)
	}

	// Verify LMCacheMPConnector (lmcache-mp) injects --kv-transfer-config with LMCacheMPConnector
	// and does NOT inject legacy single-process LMCACHE_LOCAL_DISK env vars.
	psMP := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "vllm", Image: "vllm:latest", Args: []string{"serve", "org/model"}}},
	}
	InjectKVOffloadIntoPodSpec(psMP, &v1alpha1.KVOffloadSpec{
		Enabled:     true,
		Backend:     "lmcache-mp",
		MPServerURL: "grpc://127.0.0.1:6555",
		Size:        "100Gi",
	}, "qwen-kv-gpu-1")
	if len(psMP.Containers[0].Env) != 0 {
		t.Fatalf("expected no legacy LMCACHE_* env vars for lmcache-mp, got %+v", psMP.Containers[0].Env)
	}
	joined := strings.Join(psMP.Containers[0].Args, " ")
	if !strings.Contains(joined, `"kv_connector":"LMCacheMPConnector"`) ||
		!strings.Contains(joined, `"kv_connector_module_path":"lmcache.integration.vllm.lmcache_mp_connector"`) ||
		!strings.Contains(joined, `"lmcache.mp.server":"grpc://127.0.0.1:6555"`) {
		t.Fatalf("unexpected lmcache-mp args: %s", joined)
	}
}
