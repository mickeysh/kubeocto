package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	CacheSummaryStart = "KUBEOCTO_CACHE_SUMMARY_START"
	CacheSummaryEnd   = "KUBEOCTO_CACHE_SUMMARY_END"
)

// IsWaitForFirstConsumer returns true if the named StorageClass uses WaitForFirstConsumer volume binding.
func IsWaitForFirstConsumer(ctx context.Context, c client.Client, storageClassName string) bool {
	if c == nil || strings.TrimSpace(storageClassName) == "" {
		return false
	}
	var sc storagev1.StorageClass
	if err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(storageClassName)}, &sc); err != nil {
		return false
	}
	return sc.VolumeBindingMode != nil && *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
}

// ResolveCacheNodeScheduling resolves the pinned or bound Kubernetes node for a node-local ModelCache
// and derives matching taint tolerations from the target Node so pre-warm, scan, and prune Jobs can schedule on GPU nodes.
func ResolveCacheNodeScheduling(ctx context.Context, c client.Client, mc *v1alpha1.ModelCache, pvc *corev1.PersistentVolumeClaim) (string, []corev1.Toleration) {
	if mc == nil {
		return "", nil
	}
	nodeName := strings.TrimSpace(mc.Spec.Storage.NodeName)
	if nodeName == "" && strings.TrimSpace(mc.Spec.Storage.ServerRef) != "" && c != nil {
		var srv v1alpha1.ModelServer
		if err := c.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: strings.TrimSpace(mc.Spec.Storage.ServerRef)}, &srv); err == nil {
			if srv.Spec.Kubernetes != nil && strings.TrimSpace(srv.Spec.Kubernetes.NodeName) != "" {
				nodeName = strings.TrimSpace(srv.Spec.Kubernetes.NodeName)
			}
		}
	}
	if nodeName == "" && pvc != nil && pvc.Annotations != nil {
		if sel := strings.TrimSpace(pvc.Annotations["volume.kubernetes.io/selected-node"]); sel != "" {
			nodeName = sel
		}
	}
	if nodeName == "" || c == nil {
		return nodeName, nil
	}
	var node corev1.Node
	if err := c.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err != nil {
		return nodeName, nil
	}
	var tolerations []corev1.Toleration
	for _, t := range node.Spec.Taints {
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		tol := corev1.Toleration{
			Key:    t.Key,
			Effect: t.Effect,
		}
		if t.Value != "" {
			tol.Operator = corev1.TolerationOpEqual
			tol.Value = t.Value
		} else {
			tol.Operator = corev1.TolerationOpExists
		}
		tolerations = append(tolerations, tol)
	}
	return nodeName, tolerations
}

// BuildPruneScanScript generates a Python script that optionally deletes specific cached models,
// datasets, kernel caches, or pip wheels from /cache and then prints the refreshed JSON inventory.
func BuildPruneScanScript(models, datasets []string, clearKernels, clearWheels bool) string {
	cleanModels := []string{}
	for _, m := range models {
		if s := strings.TrimSpace(m); v1alpha1.IsValidHFRepoID(s) {
			cleanModels = append(cleanModels, s)
		}
	}
	cleanDatasets := []string{}
	for _, d := range datasets {
		if s := strings.TrimSpace(d); v1alpha1.IsValidHFRepoID(s) {
			cleanDatasets = append(cleanDatasets, s)
		}
	}
	modelsJSON, _ := json.Marshal(cleanModels)
	datasetsJSON, _ := json.Marshal(cleanDatasets)

	var sb strings.Builder
	sb.WriteString("set -euo pipefail\n")
	sb.WriteString("python3 - <<'PY'\n")
	sb.WriteString("import json, os, shutil\n")
	sb.WriteString(fmt.Sprintf("prune_models = %s\n", string(modelsJSON)))
	sb.WriteString(fmt.Sprintf("prune_datasets = %s\n", string(datasetsJSON)))
	pyBool := func(b bool) string {
		if b {
			return "True"
		}
		return "False"
	}
	sb.WriteString(fmt.Sprintf("clear_kernels = %s\n", pyBool(clearKernels)))
	sb.WriteString(fmt.Sprintf("clear_wheels = %s\n", pyBool(clearWheels)))
	sb.WriteString(`
def dir_size(p):
    total = 0
    for root, _, files in os.walk(p):
        for f in files:
            fp = os.path.join(root, f)
            if not os.path.islink(fp):
                try: total += os.path.getsize(fp)
                except OSError: pass
    return total

def fmt_bytes(b):
    for u in ["B", "KiB", "MiB", "GiB", "TiB"]:
        if b < 1024 or u == "TiB":
            return f"{b:.1f} {u}"
        b /= 1024.0

hub = "/cache/huggingface/hub"
for m in prune_models:
    target = os.path.join(hub, "models--" + m.replace("/", "--"))
    if os.path.isdir(target):
        print(f"[kubeocto] Pruning model {m} ({target})...", flush=True)
        shutil.rmtree(target, ignore_errors=True)
for ds in prune_datasets:
    target = os.path.join(hub, "datasets--" + ds.replace("/", "--"))
    if os.path.isdir(target):
        print(f"[kubeocto] Pruning dataset {ds} ({target})...", flush=True)
        shutil.rmtree(target, ignore_errors=True)
if clear_kernels and os.path.isdir("/cache/kernels"):
    print("[kubeocto] Pruning kernel caches...", flush=True)
    for e in os.listdir("/cache/kernels"):
        p = os.path.join("/cache/kernels", e)
        if os.path.isdir(p): shutil.rmtree(p, ignore_errors=True)
        else:
            try: os.remove(p)
            except OSError: pass
if clear_wheels and os.path.isdir("/cache/pip/wheels"):
    print("[kubeocto] Pruning pip wheelhouse...", flush=True)
    shutil.rmtree("/cache/pip/wheels", ignore_errors=True)
    os.makedirs("/cache/pip/wheels", exist_ok=True)

items = []
if os.path.isdir(hub):
    for entry in sorted(os.listdir(hub)):
        full = os.path.join(hub, entry)
        if not os.path.isdir(full): continue
        if entry.startswith("models--"):
            sz = dir_size(full)
            items.append({"kind": "model", "id": entry[len("models--"):].replace("--", "/"), "sizeBytes": sz, "sizeHuman": fmt_bytes(sz)})
        elif entry.startswith("datasets--"):
            sz = dir_size(full)
            items.append({"kind": "dataset", "id": entry[len("datasets--"):].replace("--", "/"), "sizeBytes": sz, "sizeHuman": fmt_bytes(sz)})
if os.path.isdir("/cache/pip/wheels") and os.listdir("/cache/pip/wheels"):
    sz = dir_size("/cache/pip/wheels")
    items.append({"kind": "wheels", "id": "lm-eval[api,ifeval,math]", "sizeBytes": sz, "sizeHuman": fmt_bytes(sz)})
if os.path.isdir("/cache/kernels"):
    sz = dir_size("/cache/kernels")
    if sz > 0:
        items.append({"kind": "kernels", "id": "triton/vllm/flashinfer", "sizeBytes": sz, "sizeHuman": fmt_bytes(sz)})
total_used = dir_size("/cache")
print("` + CacheSummaryStart + `")
print(json.dumps({"usedHuman": fmt_bytes(total_used), "items": items}))
print("` + CacheSummaryEnd + `")
PY
`)
	return sb.String()
}
