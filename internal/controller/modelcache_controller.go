package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	modelCacheFinalizer = "kubeocto.io/cache-finalizer"
	CacheSummaryStart   = "KUBEOCTO_CACHE_SUMMARY_START"
	CacheSummaryEnd     = "KUBEOCTO_CACHE_SUMMARY_END"
)

// ModelCacheReconciler manages ModelCache PVCs, pre-warm Jobs, and attached workload tracking.
type ModelCacheReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	KubeClient kubernetes.Interface
}

func (r *ModelCacheReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var mc v1alpha1.ModelCache
	if err := r.Get(ctx, req.NamespacedName, &mc); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// 1. Handle deletion & PVC reclaim policy (default: Retain)
	if !mc.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&mc, modelCacheFinalizer) {
			reclaim := mc.Spec.Storage.ReclaimPolicy
			if reclaim == "" {
				reclaim = v1alpha1.CacheReclaimRetain
			}
			adopted := mc.Status.Adopted || mc.Spec.Storage.ExistingPVC != ""
			if !adopted && reclaim == v1alpha1.CacheReclaimDelete {
				pvcName := mc.Status.PVCName
				if pvcName == "" {
					pvcName = mc.Name
				}
				var pvc corev1.PersistentVolumeClaim
				if err := r.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: pvcName}, &pvc); err == nil {
					logger.Info("deleting managed cache PVC (reclaimPolicy=Delete)", "pvc", pvcName)
					_ = r.Delete(ctx, &pvc)
				}
			}
			controllerutil.RemoveFinalizer(&mc, modelCacheFinalizer)
			if err := r.Update(ctx, &mc); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&mc, modelCacheFinalizer) {
		controllerutil.AddFinalizer(&mc, modelCacheFinalizer)
		if err := r.Update(ctx, &mc); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// 2. Reconcile PVC (adopt existing or allocate new)
	pvc, adopted, err := r.ensurePVC(ctx, &mc)
	if err != nil {
		mc.Status.Phase = "Failed"
		mc.Status.Ready = false
		mc.Status.Message = err.Error()
		_ = r.Status().Update(ctx, &mc)
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}

	mc.Status.PVCName = pvc.Name
	mc.Status.Adopted = adopted
	if pvc.Spec.StorageClassName != nil {
		mc.Status.StorageClassName = *pvc.Spec.StorageClassName
	} else {
		mc.Status.StorageClassName = mc.Spec.Storage.StorageClassName
	}
	modes := make([]string, 0, len(pvc.Spec.AccessModes))
	for _, m := range pvc.Spec.AccessModes {
		modes = append(modes, string(m))
	}
	mc.Status.AccessModes = modes
	var expandingTo string
	if capQty, ok := pvc.Status.Capacity[corev1.ResourceStorage]; ok {
		mc.Status.Capacity = capQty.String()
		if reqQty, rok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; rok && reqQty.Cmp(capQty) > 0 {
			expandingTo = reqQty.String()
		}
	} else if reqQty, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		mc.Status.Capacity = reqQty.String()
	}

	if mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
		mc.Status.HFTokenConfigured = true
		mc.Status.HFTokenSource = fmt.Sprintf("Secret/%s[%s]", mc.Spec.HFTokenSecretRef.Name, mc.Spec.HFTokenSecretRef.Key)
	} else {
		mc.Status.HFTokenConfigured = false
		mc.Status.HFTokenSource = "Anonymous"
	}

	// 3. Track attached Models and ModelBenchmarks
	mc.Status.AttachedModels, mc.Status.AttachedBenchmarks = r.findAttachedWorkloads(ctx, mc.Namespace, mc.Name, pvc.Name)

	pinnedNode, _ := ResolveCacheNodeScheduling(ctx, r.Client, &mc, pvc)
	mc.Status.NodeName = pinnedNode

	bound := pvc.Status.Phase == corev1.ClaimBound
	wfc := !bound && IsWaitForFirstConsumer(ctx, r.Client, mc.Status.StorageClassName)
	mc.Status.Ready = bound || wfc
	if !bound && !wfc {
		mc.Status.Phase = "Pending"
		mc.Status.Message = fmt.Sprintf("Waiting for PVC %s to bind (current: %s)", pvc.Name, pvc.Status.Phase)
		_ = r.Status().Update(ctx, &mc)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// 4. Manage Pre-Warm Job lifecycle
	requeueAfter := 30 * time.Second
	if mc.Status.LastWarmJobName != "" && mc.Status.LastWarmStatus == "Running" {
		var job batchv1.Job
		if err := r.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: mc.Status.LastWarmJobName}, &job); err != nil {
			if apierrors.IsNotFound(err) {
				mc.Status.LastWarmStatus = "Failed"
				mc.Status.Phase = "Bound"
				mc.Status.Message = "Pre-warm Job was deleted"
			}
		} else if job.Status.Succeeded > 0 {
			now := metav1.Now()
			mc.Status.LastWarmStatus = "Succeeded"
			mc.Status.LastWarmTime = &now
			mc.Status.Phase = "Ready"
			mc.Status.Message = fmt.Sprintf("PVC %s bound and pre-warmed", pvc.Name)
			if logs, lerr := r.readJobPodLogs(ctx, mc.Namespace, job.Name); lerr == nil {
				if used, items, perr := ParseCacheWarmOutput(logs); perr == nil {
					if used != "" {
						mc.Status.UsedHuman = used
					}
					if items != nil {
						mc.Status.CachedItems = items
					}
				}
			}
		} else if job.Status.Failed > 0 {
			mc.Status.LastWarmStatus = "Failed"
			mc.Status.Phase = "Failed"
			mc.Status.Message = fmt.Sprintf("Pre-warm Job %s failed — check Activity logs", job.Name)
		} else {
			mc.Status.Phase = "Warming"
			mc.Status.Message = fmt.Sprintf("Pre-warming cache via Job/%s", job.Name)
			requeueAfter = 10 * time.Second
		}
	} else {
		// Check if a new pre-warm Job should be triggered
		shouldWarm := false
		nonce := ""
		if mc.Spec.Prewarm != nil {
			nonce = strings.TrimSpace(mc.Spec.Prewarm.TriggerNonce)
			if nonce != "" && nonce != mc.Status.LastWarmNonce {
				shouldWarm = true
			} else if mc.Spec.Prewarm.Auto && mc.Status.LastWarmJobName == "" && hasWarmContents(mc.Spec.Contents) {
				shouldWarm = true
			}
		}
		if shouldWarm {
			jobName, jerr := r.launchPrewarmJob(ctx, &mc, pvc)
			if jerr != nil {
				mc.Status.Phase = "Failed"
				mc.Status.LastWarmStatus = "Failed"
				mc.Status.Message = fmt.Sprintf("Failed to create pre-warm Job: %v", jerr)
			} else {
				mc.Status.LastWarmJobName = jobName
				mc.Status.LastWarmNonce = nonce
				mc.Status.LastWarmStatus = "Running"
				mc.Status.Phase = "Warming"
				mc.Status.Message = fmt.Sprintf("Pre-warming cache via Job/%s", jobName)
				requeueAfter = 10 * time.Second
			}
		} else if wfc {
			mc.Status.Phase = "WaitingForConsumer"
			if pinnedNode != "" {
				mc.Status.Message = fmt.Sprintf("PVC %s ready to bind on %s upon first pod or pre-warm (%s)", pvc.Name, pinnedNode, mc.Status.Capacity)
			} else {
				mc.Status.Message = fmt.Sprintf("PVC %s waiting for first consumer (%s)", pvc.Name, mc.Status.Capacity)
			}
		} else if mc.Status.LastWarmStatus == "Succeeded" {
			mc.Status.Phase = "Ready"
			mc.Status.Message = fmt.Sprintf("PVC %s bound (%s)", pvc.Name, mc.Status.Capacity)
		} else if mc.Status.LastWarmStatus != "Failed" {
			mc.Status.Phase = "Bound"
			mc.Status.Message = fmt.Sprintf("PVC %s bound (%s)", pvc.Name, mc.Status.Capacity)
		}
	}

	if expandingTo != "" {
		if !strings.Contains(mc.Status.Message, "expanding") {
			mc.Status.Message = fmt.Sprintf("%s (expanding PVC to %s…)", mc.Status.Message, expandingTo)
		}
		requeueAfter = 5 * time.Second
	}

	if err := r.Status().Update(ctx, &mc); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *ModelCacheReconciler) ensurePVC(ctx context.Context, mc *v1alpha1.ModelCache) (*corev1.PersistentVolumeClaim, bool, error) {
	if mc.Spec.Storage.ExistingPVC != "" {
		var pvc corev1.PersistentVolumeClaim
		if err := r.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: mc.Spec.Storage.ExistingPVC}, &pvc); err != nil {
			return nil, true, fmt.Errorf("adopted PVC %q not found: %w", mc.Spec.Storage.ExistingPVC, err)
		}
		if err := r.maybeExpandPVC(ctx, mc, &pvc); err != nil {
			return nil, true, err
		}
		return &pvc, true, nil
	}

	var existing corev1.PersistentVolumeClaim
	if err := r.Get(ctx, types.NamespacedName{Namespace: mc.Namespace, Name: mc.Name}, &existing); err == nil {
		if err := r.maybeExpandPVC(ctx, mc, &existing); err != nil {
			return nil, false, err
		}
		return &existing, false, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, false, err
	}

	sizeStr := strings.TrimSpace(mc.Spec.Storage.Size)
	if sizeStr == "" {
		sizeStr = "100Gi"
	}
	qty, err := resource.ParseQuantity(sizeStr)
	if err != nil {
		return nil, false, fmt.Errorf("invalid storage size %q: %w", sizeStr, err)
	}

	var modes []corev1.PersistentVolumeAccessMode
	for _, m := range mc.Spec.Storage.AccessModes {
		switch strings.TrimSpace(m) {
		case string(corev1.ReadWriteOnce), "RWO":
			modes = append(modes, corev1.ReadWriteOnce)
		case string(corev1.ReadWriteMany), "RWX":
			modes = append(modes, corev1.ReadWriteMany)
		case string(corev1.ReadOnlyMany), "ROX":
			modes = append(modes, corev1.ReadOnlyMany)
		}
	}
	if len(modes) == 0 {
		scName := strings.TrimSpace(mc.Spec.Storage.StorageClassName)
		if strings.TrimSpace(mc.Spec.Storage.ServerRef) != "" ||
			strings.TrimSpace(mc.Spec.Storage.NodeName) != "" ||
			IsWaitForFirstConsumer(ctx, r.Client, scName) {
			modes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
		} else {
			modes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
		}
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mc.Name,
			Namespace: mc.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/cache":            mc.Name,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: modes,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: qty,
				},
			},
		},
	}
	if sc := strings.TrimSpace(mc.Spec.Storage.StorageClassName); sc != "" {
		pvc.Spec.StorageClassName = &sc
	}
	// Note: intentionally no OwnerReference on PVC so reclaimPolicy=Retain (default) survives CR deletion.
	if err := r.Create(ctx, pvc); err != nil {
		return nil, false, err
	}
	return pvc, false, nil
}

// maybeExpandPVC expands pvc.Spec.Resources.Requests[storage] when mc.Spec.Storage.Size
// is strictly larger than the current PVC request. Kubernetes PVCs cannot be shrunk, so
// smaller values are safely ignored.
func (r *ModelCacheReconciler) maybeExpandPVC(ctx context.Context, mc *v1alpha1.ModelCache, pvc *corev1.PersistentVolumeClaim) error {
	sizeStr := strings.TrimSpace(mc.Spec.Storage.Size)
	if sizeStr == "" {
		return nil
	}
	desiredQty, err := resource.ParseQuantity(sizeStr)
	if err != nil {
		return fmt.Errorf("invalid storage size %q: %w", sizeStr, err)
	}
	if pvc.Spec.Resources.Requests == nil {
		pvc.Spec.Resources.Requests = corev1.ResourceList{}
	}
	curQty, hasCur := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	if hasCur && desiredQty.Cmp(curQty) <= 0 {
		return nil
	}
	pvc.Spec.Resources.Requests[corev1.ResourceStorage] = desiredQty
	if err := r.Update(ctx, pvc); err != nil {
		return fmt.Errorf("failed to expand PVC %s to %s (ensure StorageClass allowVolumeExpansion is true): %w", pvc.Name, desiredQty.String(), err)
	}
	return nil
}

func (r *ModelCacheReconciler) findAttachedWorkloads(ctx context.Context, ns, cacheName, pvcName string) ([]string, []string) {
	var models []string
	var ml v1alpha1.ModelList
	if err := r.List(ctx, &ml, client.InNamespace(ns)); err == nil {
		for _, m := range ml.Items {
			if m.Spec.CacheRef != nil && m.Spec.CacheRef.Name == cacheName {
				models = append(models, m.Name)
			}
		}
	}
	sort.Strings(models)

	var benches []string
	var bl v1alpha1.ModelBenchmarkList
	if err := r.List(ctx, &bl, client.InNamespace(ns)); err == nil {
		for _, b := range bl.Items {
			if (b.Spec.CacheRef != nil && b.Spec.CacheRef.Name == cacheName) ||
				(b.Spec.LMEval != nil && b.Spec.LMEval.CachePVC == pvcName) {
				benches = append(benches, b.Name)
			}
		}
	}
	sort.Strings(benches)
	return models, benches
}

func hasWarmContents(c *v1alpha1.ModelCacheContentsSpec) bool {
	if c == nil {
		return false
	}
	return len(c.Models) > 0 || len(c.Datasets) > 0 || c.CacheLmEvalWheels
}

func (r *ModelCacheReconciler) launchPrewarmJob(ctx context.Context, mc *v1alpha1.ModelCache, pvc *corev1.PersistentVolumeClaim) (string, error) {
	pvcName := pvc.Name
	image := "python:3.11-slim"
	if mc.Spec.Prewarm != nil && strings.TrimSpace(mc.Spec.Prewarm.Image) != "" {
		image = strings.TrimSpace(mc.Spec.Prewarm.Image)
	}
	script := BuildPrewarmScript(mc.Spec.Contents)
	safeName := strings.Trim(strings.ReplaceAll(strings.ToLower(mc.Name), ".", "-"), "-")
	jobName := fmt.Sprintf("warm-%s-%d", safeName, time.Now().Unix()%100000)
	if len(jobName) > 63 {
		jobName = jobName[:63]
	}

	envVars := []corev1.EnvVar{
		{Name: "HF_HOME", Value: "/cache/huggingface"},
		{Name: "HF_HUB_CACHE", Value: "/cache/huggingface/hub"},
		{Name: "HF_DATASETS_CACHE", Value: "/cache/huggingface/datasets"},
		{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
		{Name: "PIP_CACHE_DIR", Value: "/cache/pip"},
	}
	if mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
		key := mc.Spec.HFTokenSecretRef.Key
		if key == "" {
			key = "token"
		}
		envVars = append(envVars, corev1.EnvVar{
			Name: "HF_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: mc.Spec.HFTokenSecretRef.Name},
					Key:                  key,
				},
			},
		})
	}

	nodeName, tolerations := ResolveCacheNodeScheduling(ctx, r.Client, mc, pvc)
	var nodeSelector map[string]string
	if nodeName != "" {
		nodeSelector = map[string]string{"kubernetes.io/hostname": nodeName}
	}

	backoff := int32(0)
	ttl := int32(3600)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: mc.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/cache":            mc.Name,
				"kubeocto.io/cache-job":        "prewarm",
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"kubeocto.io/cache":     mc.Name,
						"kubeocto.io/cache-job": "prewarm",
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					NodeSelector:  nodeSelector,
					Tolerations:   tolerations,
					Volumes: []corev1.Volume{{
						Name: "cache",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
						},
					}},
					Containers: []corev1.Container{{
						Name:         "prewarm",
						Image:        image,
						Command:      []string{"bash", "-c", script},
						Env:          envVars,
						VolumeMounts: []corev1.VolumeMount{{Name: "cache", MountPath: "/cache"}},
					}},
				},
			},
		},
	}
	_ = controllerutil.SetControllerReference(mc, job, r.Scheme)
	if err := r.Create(ctx, job); err != nil {
		return "", err
	}
	return jobName, nil
}

// BuildPrewarmScript generates the shell/python script executed by a ModelCache pre-warm Job.
func BuildPrewarmScript(contents *v1alpha1.ModelCacheContentsSpec) string {
	models := []string{}
	datasets := []string{}
	cacheWheels := false
	includeKernels := true
	if contents != nil {
		for _, m := range contents.Models {
			if s := strings.TrimSpace(m); s != "" {
				models = append(models, s)
			}
		}
		for _, d := range contents.Datasets {
			if s := strings.TrimSpace(d); s != "" {
				datasets = append(datasets, s)
			}
		}
		cacheWheels = contents.CacheLmEvalWheels
		if contents.IncludeKernels != nil {
			includeKernels = *contents.IncludeKernels
		}
	}
	modelsJSON, _ := json.Marshal(models)
	datasetsJSON, _ := json.Marshal(datasets)

	var sb strings.Builder
	sb.WriteString("set -euo pipefail\n")
	sb.WriteString("mkdir -p /cache/huggingface/hub /cache/huggingface/datasets /cache/pip/wheels\n")
	if includeKernels {
		sb.WriteString("mkdir -p /cache/kernels/triton /cache/kernels/vllm /cache/kernels/flashinfer /cache/kernels/torchinductor /cache/kernels/cuda\n")
	}
	if len(models) > 0 || len(datasets) > 0 {
		sb.WriteString("pip install --no-cache-dir --disable-pip-version-check -q huggingface_hub\n")
	}
	if cacheWheels {
		sb.WriteString("echo '[kubeocto] Downloading lm-eval[api,ifeval,math] pip wheels into /cache/pip/wheels...'\n")
		sb.WriteString("pip download --disable-pip-version-check -q -d /cache/pip/wheels \"lm-eval[api,ifeval,math]\"\n")
	}
	sb.WriteString("python3 - <<'PY'\n")
	sb.WriteString("import json, os\n")
	sb.WriteString(fmt.Sprintf("models = %s\n", string(modelsJSON)))
	sb.WriteString(fmt.Sprintf("datasets = %s\n", string(datasetsJSON)))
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

if models or datasets:
    from huggingface_hub import snapshot_download
    for m in models:
        print(f"[kubeocto] Pre-warming model {m}...", flush=True)
        snapshot_download(repo_id=m)
    for ds in datasets:
        print(f"[kubeocto] Pre-warming dataset {ds}...", flush=True)
        snapshot_download(repo_id=ds, repo_type="dataset")

items = []
hub = "/cache/huggingface/hub"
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

// ParseCacheWarmOutput extracts the JSON inventory block printed by a pre-warm Job.
func ParseCacheWarmOutput(logs string) (string, []v1alpha1.CachedArtifact, error) {
	sIdx := strings.LastIndex(logs, CacheSummaryStart)
	eIdx := strings.LastIndex(logs, CacheSummaryEnd)
	if sIdx < 0 || eIdx <= sIdx {
		return "", nil, fmt.Errorf("cache summary markers not found")
	}
	raw := strings.TrimSpace(logs[sIdx+len(CacheSummaryStart) : eIdx])
	var parsed struct {
		UsedHuman string                    `json:"usedHuman"`
		Items     []v1alpha1.CachedArtifact `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return "", nil, err
	}
	return parsed.UsedHuman, parsed.Items, nil
}

func (r *ModelCacheReconciler) readJobPodLogs(ctx context.Context, ns, jobName string) (string, error) {
	if r.KubeClient == nil {
		return "", fmt.Errorf("kubeClient unavailable")
	}
	pods, err := r.KubeClient.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil || len(pods.Items) == 0 {
		return "", fmt.Errorf("no pod found for job %s", jobName)
	}
	stream, err := r.KubeClient.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	b, err := io.ReadAll(io.LimitReader(stream, 4<<20))
	return string(b), err
}

// InjectCacheIntoPodSpec mounts a ModelCache PVC and injects HF/kernel env vars + optional HF_TOKEN secretKeyRef
// onto the primary container of a Model PodSpec. Returns a warning message if an RWO cache is used across >1 servers.
func InjectCacheIntoPodSpec(podSpec *corev1.PodSpec, ref *v1alpha1.CacheRefSpec, mc *v1alpha1.ModelCache, serverCount int) string {
	if podSpec == nil || ref == nil || mc == nil || len(podSpec.Containers) == 0 {
		return ""
	}
	pvcName := mc.Status.PVCName
	if pvcName == "" {
		if mc.Spec.Storage.ExistingPVC != "" {
			pvcName = mc.Spec.Storage.ExistingPVC
		} else {
			pvcName = mc.Name
		}
	}
	mountPath := strings.TrimSpace(ref.MountPath)
	if mountPath == "" {
		mountPath = "/cache"
	}

	const volName = "kubeocto-cache"
	hasVol := false
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Name == volName {
			podSpec.Volumes[i].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}
			hasVol = true
			break
		}
	}
	if !hasVol {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: volName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
			},
		})
	}

	c := &podSpec.Containers[0]
	hasMount := false
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == volName {
			c.VolumeMounts[i].MountPath = mountPath
			hasMount = true
			break
		}
	}
	if !hasMount {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      volName,
			MountPath: mountPath,
		})
	}

	setEnv := func(ev corev1.EnvVar) {
		for i := range c.Env {
			if c.Env[i].Name == ev.Name {
				c.Env[i] = ev
				return
			}
		}
		c.Env = append(c.Env, ev)
	}

	hfHome := path.Join(mountPath, "huggingface")
	setEnv(corev1.EnvVar{Name: "HF_HOME", Value: hfHome})
	setEnv(corev1.EnvVar{Name: "HF_HUB_CACHE", Value: path.Join(hfHome, "hub")})
	setEnv(corev1.EnvVar{Name: "HUGGINGFACE_HUB_CACHE", Value: path.Join(hfHome, "hub")})
	setEnv(corev1.EnvVar{Name: "HF_DATASETS_CACHE", Value: path.Join(hfHome, "datasets")})
	setEnv(corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"})

	mountKernels := ref.MountKernels == nil || *ref.MountKernels
	if mountKernels {
		kRoot := path.Join(mountPath, "kernels")
		setEnv(corev1.EnvVar{Name: "TRITON_CACHE_DIR", Value: path.Join(kRoot, "triton")})
		setEnv(corev1.EnvVar{Name: "VLLM_CACHE_ROOT", Value: path.Join(kRoot, "vllm")})
		setEnv(corev1.EnvVar{Name: "FLASHINFER_WORKSPACE_BASE", Value: path.Join(kRoot, "flashinfer")})
		setEnv(corev1.EnvVar{Name: "TORCHINDUCTOR_CACHE_DIR", Value: path.Join(kRoot, "torchinductor")})
		setEnv(corev1.EnvVar{Name: "CUDA_CACHE_PATH", Value: path.Join(kRoot, "cuda")})
	}

	injectToken := ref.InjectHFToken == nil || *ref.InjectHFToken
	if injectToken && mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
		key := mc.Spec.HFTokenSecretRef.Key
		if key == "" {
			key = "token"
		}
		setEnv(corev1.EnvVar{
			Name: "HF_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: mc.Spec.HFTokenSecretRef.Name},
					Key:                  key,
				},
			},
		})
	}

	// Check RWO multi-node warning
	if serverCount > 1 {
		hasRWX := false
		modes := mc.Status.AccessModes
		if len(modes) == 0 {
			modes = mc.Spec.Storage.AccessModes
		}
		for _, m := range modes {
			if m == string(corev1.ReadWriteMany) || m == "RWX" {
				hasRWX = true
				break
			}
		}
		if len(modes) > 0 && !hasRWX {
			return fmt.Sprintf("ModelCache %q uses ReadWriteOnce (RWO) but Model spans %d servers; use ReadWriteMany (RWX) to avoid multi-node scheduling deadlocks", mc.Name, serverCount)
		}
	}
	return ""
}

// IsWaitForFirstConsumer returns true when scName names a StorageClass with WaitForFirstConsumer volume binding.
func IsWaitForFirstConsumer(ctx context.Context, c client.Client, scName string) bool {
	scName = strings.TrimSpace(scName)
	if c == nil || scName == "" {
		return false
	}
	var sc storagev1.StorageClass
	if err := c.Get(ctx, types.NamespacedName{Name: scName}, &sc); err != nil {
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

// InjectKVOffloadIntoPodSpec mounts a per-server node-local NVMe/disk PVC and injects LMCache env vars
// onto the primary container of a Model PodSpec.
func InjectKVOffloadIntoPodSpec(podSpec *corev1.PodSpec, kv *v1alpha1.KVOffloadSpec, pvcName string) {
	if podSpec == nil || kv == nil || !kv.Enabled || pvcName == "" || len(podSpec.Containers) == 0 {
		return
	}
	mountPath := strings.TrimSpace(kv.MountPath)
	if mountPath == "" {
		mountPath = "/kv-cache"
	}
	const volName = "kubeocto-kv-offload"
	hasVol := false
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Name == volName {
			podSpec.Volumes[i].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}
			hasVol = true
			break
		}
	}
	if !hasVol {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: volName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
			},
		})
	}

	c := &podSpec.Containers[0]
	hasMount := false
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == volName {
			c.VolumeMounts[i].MountPath = mountPath
			hasMount = true
			break
		}
	}
	if !hasMount {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      volName,
			MountPath: mountPath,
		})
	}

	backend := strings.ToLower(strings.TrimSpace(kv.Backend))
	if backend == "" {
		if strings.TrimSpace(kv.MPServerURL) != "" {
			backend = "lmcache-mp"
		} else {
			backend = "lmcache"
		}
	}
	if backend == "lmcache-mp" {
		hasKVT := false
		for _, a := range c.Args {
			if a == "--kv-transfer-config" || strings.HasPrefix(a, "--kv-transfer-config=") {
				hasKVT = true
				break
			}
		}
		if !hasKVT {
			cfg := map[string]any{
				"kv_connector":             "LMCacheMPConnector",
				"kv_connector_module_path": "lmcache.integration.vllm.lmcache_mp_connector",
				"kv_role":                  "kv_both",
			}
			if mpURL := strings.TrimSpace(kv.MPServerURL); mpURL != "" {
				cfg["kv_connector_extra_config"] = map[string]string{
					"lmcache.mp.server": mpURL,
				}
			}
			if raw, err := json.Marshal(cfg); err == nil {
				c.Args = append(c.Args, "--kv-transfer-config", string(raw))
			}
		}
		return
	}
	if backend != "lmcache" {
		return
	}

	setEnv := func(ev corev1.EnvVar) {
		for i := range c.Env {
			if c.Env[i].Name == ev.Name {
				c.Env[i] = ev
				return
			}
		}
		c.Env = append(c.Env, ev)
	}

	cpuGB := int32(4)
	if kv.CPUBufferGB != nil && *kv.CPUBufferGB >= 0 {
		cpuGB = *kv.CPUBufferGB
	}
	chunkSize := kv.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 256
	}
	maxDiskGB := kv.MaxDiskGB
	if maxDiskGB <= 0 {
		sizeStr := strings.TrimSpace(kv.Size)
		if sizeStr == "" {
			sizeStr = "100Gi"
		}
		if qty, err := resource.ParseQuantity(sizeStr); err == nil {
			gib := qty.Value() / (1024 * 1024 * 1024)
			if gib > 0 {
				maxDiskGB = int32(gib * 80 / 100)
			}
		}
		if maxDiskGB <= 0 {
			maxDiskGB = 80
		}
	}

	diskURI := "file://" + strings.TrimRight(mountPath, "/") + "/"
	setEnv(corev1.EnvVar{Name: "LMCACHE_USE_EXPERIMENTAL", Value: "True"})
	setEnv(corev1.EnvVar{Name: "LMCACHE_LOCAL_DISK", Value: diskURI})
	setEnv(corev1.EnvVar{Name: "LMCACHE_MAX_LOCAL_DISK_SIZE", Value: fmt.Sprintf("%d", maxDiskGB)})
	localCPU := "False"
	if cpuGB > 0 {
		localCPU = "True"
	}
	setEnv(corev1.EnvVar{Name: "LMCACHE_LOCAL_CPU", Value: localCPU})
	if cpuGB > 0 {
		setEnv(corev1.EnvVar{Name: "LMCACHE_MAX_LOCAL_CPU_SIZE", Value: fmt.Sprintf("%d", cpuGB)})
	}
	setEnv(corev1.EnvVar{Name: "LMCACHE_CHUNK_SIZE", Value: fmt.Sprintf("%d", chunkSize)})
}

func (r *ModelCacheReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelCache{}).
		Owns(&batchv1.Job{}).
		Complete(r)
}
