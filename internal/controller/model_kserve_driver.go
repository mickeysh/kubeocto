package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/kserve"
	"github.com/kubeocto/kubeocto/internal/smoke"
)

const annLastGoodKServeSpec = "kubeocto.io/last-good-kserve-spec"

// reconcileKServeModel reconciles a Model with spec.backend == "kserve" into a KServe
// InferenceService (v1beta1) or LLMInferenceService (v1alpha1), or observes an adopted one.
func (r *ModelReconciler) reconcileKServeModel(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	origStatus := model.Status.DeepCopy()

	if !model.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(model, modelFinalizer) {
			controllerutil.RemoveFinalizer(model, modelFinalizer)
			_ = r.Update(ctx, model)
		}
		return ctrl.Result{}, nil
	}

	requeue := defaultSyncInterval
	if len(servers) > 0 {
		requeue = parseSyncInterval(servers[0].Spec.SyncInterval)
	}

	ks := model.Spec.KServe
	if ks == nil {
		ks = &v1alpha1.KServeModelConfig{}
	}
	kind := ks.Kind
	if kind == "" {
		kind = v1alpha1.KServeKindInferenceService
	}
	gvk := kserve.InferenceServiceGVK
	if kind == v1alpha1.KServeKindLLMInferenceService {
		gvk = kserve.ResolveLLMInferenceServiceGVK(r.Client)
	}

	// Resolve optional ModelCache attachment.
	var attachedCache *v1alpha1.ModelCache
	if model.Spec.CacheRef != nil && model.Spec.CacheRef.Name != "" {
		var mc v1alpha1.ModelCache
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: model.Spec.CacheRef.Name}, &mc); err != nil {
			return r.setError(ctx, model, "CacheNotFound", fmt.Sprintf("ModelCache %q not found: %v", model.Spec.CacheRef.Name, err), 15*time.Second)
		}
		attachedCache = &mc
	}

	// Observe-only adoption of an externally managed KServe CR.
	if ks.AdoptExisting != nil && strings.TrimSpace(ks.AdoptExisting.Name) != "" {
		observeOnly := ks.AdoptExisting.ObserveOnly == nil || *ks.AdoptExisting.ObserveOnly
		if observeOnly {
			return r.reconcileAdoptedKServe(ctx, model, servers, gvk, strings.TrimSpace(ks.AdoptExisting.Name), requeue, origStatus)
		}
	}

	desiredReplicas := resolveKServeReplicas(model, ks, len(servers))
	desiredSpec, specHash, err := r.buildDesiredKServeSpec(ctx, model, servers, ks, attachedCache, desiredReplicas)
	if err != nil {
		return r.setError(ctx, model, "InvalidKServeSpec", err.Error(), requeue)
	}

	recordModelRevision(model, specHash)

	if model.Status.RolledBackSpecHash != "" && model.Status.RolledBackSpecHash == specHash && desiredReplicas > 0 {
		return ctrl.Result{RequeueAfter: requeue}, nil
	}

	objName := model.Name
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(gvk)
	err = r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: objName}, existing)
	if apierrors.IsNotFound(err) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": gvk.GroupVersion().String(),
				"kind":       gvk.Kind,
				"metadata": map[string]any{
					"name":      objName,
					"namespace": model.Namespace,
					"labels": map[string]any{
						"app.kubernetes.io/managed-by": "kubeocto",
						"kubeocto.io/model":            model.Name,
					},
					"annotations": buildKServeAnnotations(ks, model.Name, desiredReplicas == 0),
				},
				"spec": desiredSpec,
			},
		}
		_ = controllerutil.SetControllerReference(model, obj, r.Scheme)
		logger.Info("creating KServe resource for Model", "model", model.Name, "kind", gvk.Kind, "name", objName, "replicas", desiredReplicas)
		if cErr := r.Create(ctx, obj); cErr != nil {
			if meta.IsNoMatchError(cErr) {
				return r.setError(ctx, model, "KServeNotInstalled", fmt.Sprintf("KServe CRD %s is not installed on this cluster", gvk.Kind), requeue)
			}
			return r.setError(ctx, model, "CreateKServeFailed", cErr.Error(), requeue)
		}
		r.setModelAnnotation(ctx, model, map[string]string{
			annSpecHash:         specHash,
			annRolloutStartedAt: time.Now().UTC().Format(time.RFC3339),
		}, []string{annSmokePassedHash, annRolledBackHash})
		return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Starting", false, false, "", "", fmt.Sprintf("%s created", gvk.Kind), desiredReplicas, specHash, requeue)
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return r.setError(ctx, model, "KServeNotInstalled", fmt.Sprintf("KServe CRD %s is not installed on this cluster", gvk.Kind), requeue)
		}
		return r.setError(ctx, model, "GetKServeFailed", err.Error(), requeue)
	}

	// Track specHash / rollback / smoke state on Model.Annotations (NOT on InferenceService.Annotations,
	// because KServe propagates InferenceService annotations to Deployment pod template annotations and
	// would trigger an unnecessary RollingUpdate after smoke tests pass).
	mAnns := model.GetAnnotations()
	if mAnns == nil {
		mAnns = map[string]string{}
	}
	if mAnns[annRolledBackHash] == specHash && desiredReplicas > 0 {
		msg := fmt.Sprintf("rolled back KServe %s/%s to last known good spec", gvk.Kind, objName)
		return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "RolledBack", false, false, "Failed", "", msg, desiredReplicas, specHash, requeue)
	}

	existingAnns := existing.GetAnnotations()
	if existingAnns == nil {
		existingAnns = map[string]string{}
	}
	desiredStop := "false"
	if desiredReplicas == 0 {
		desiredStop = "true"
	}
	if mAnns[annSpecHash] != specHash || existingAnns[kserve.AnnotationStop] != desiredStop {
		existingAnns[annManagedBy] = "kubeocto"
		existingAnns[annModelOwner] = model.Name
		existingAnns[kserve.AnnotationStop] = desiredStop
		if dm := strings.TrimSpace(ks.DeploymentMode); dm != "" {
			existingAnns[kserve.AnnotationDeploymentMode] = dm
		} else if existingAnns[kserve.AnnotationDeploymentMode] == "" {
			existingAnns[kserve.AnnotationDeploymentMode] = "Standard"
		}
		// Clean up any legacy KubeOcto tracking annotations that could cause KServe pod template churn.
		delete(existingAnns, annSpecHash)
		delete(existingAnns, annRolloutStartedAt)
		delete(existingAnns, annSmokePassedHash)
		delete(existingAnns, annLastGoodKServeSpec)
		delete(existingAnns, annLastGoodSpecHash)
		delete(existingAnns, annRolledBackHash)
		existing.SetAnnotations(existingAnns)
		existing.Object["spec"] = desiredSpec
		logger.Info("updating KServe resource for Model", "model", model.Name, "kind", gvk.Kind, "name", objName, "specHash", specHash)
		if uErr := r.Update(ctx, existing); uErr != nil {
			return r.setError(ctx, model, "UpdateKServeFailed", uErr.Error(), requeue)
		}
		r.setModelAnnotation(ctx, model, map[string]string{
			annSpecHash:         specHash,
			annRolloutStartedAt: time.Now().UTC().Format(time.RFC3339),
		}, []string{annSmokePassedHash, annRolledBackHash})
		return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Starting", false, false, "", "", fmt.Sprintf("%s updated; waiting for rollout", gvk.Kind), desiredReplicas, specHash, requeue)
	}

	if desiredReplicas == 0 {
		return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Unloaded", true, false, "", "", "Scaled to 0 (unloaded)", 0, specHash, requeue)
	}

	sum := kserve.ParseStatus(existing)
	endpoint := sum.AddressURL
	if endpoint == "" {
		endpoint = sum.ExternalURL
	}

	if !sum.Ready {
		msg := sum.Message
		if msg == "" {
			msg = fmt.Sprintf("Waiting for KServe %s %s to become Ready", gvk.Kind, objName)
		}
		return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Starting", false, false, "", endpoint, msg, desiredReplicas, specHash, 10*time.Second)
	}

	// Ready: run smoke test if configured and not yet passed for this specHash.
	smokeStatus := ""
	annUpdates := map[string]string{}
	if model.Spec.SmokeTest != nil && endpoint != "" {
		if mAnns[annSmokePassedHash] == specHash {
			smokeStatus = "Passed"
		} else {
			smokeAuth := ""
			if model.Spec.SmokeTest.AuthSecretRef != nil {
				smokeAuth, _ = readSecretKey(ctx, r.Client, model.Namespace, model.Spec.SmokeTest.AuthSecretRef)
			}
			if sErr := smoke.Run(ctx, endpoint, model.Spec.ModelID, smokeAuth, model.Spec.SmokeTest); sErr != nil {
				smokeStatus = "Failed"
				rollbackEnabled := model.Spec.SmokeTest.RollbackOnFailure == nil || *model.Spec.SmokeTest.RollbackOnFailure
				if rollbackEnabled && mAnns[annLastGoodKServeSpec] != "" {
					var prevSpec map[string]any
					if jErr := json.Unmarshal([]byte(mAnns[annLastGoodKServeSpec]), &prevSpec); jErr == nil {
						existing.Object["spec"] = prevSpec
						_ = r.Update(ctx, existing)
						rbSet := map[string]string{annRolledBackHash: specHash}
						if lastHash := mAnns[annLastGoodSpecHash]; lastHash != "" {
							rbSet[annSpecHash] = lastHash
						}
						r.setModelAnnotation(ctx, model, rbSet, nil)
						model.Status.RolledBackSpecHash = specHash
						updateRevisionOutcome(model, specHash, "RolledBack")
						return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "RolledBack", false, false, "Failed", endpoint, fmt.Sprintf("Smoke test failed (%v); rolled back", sErr), desiredReplicas, specHash, requeue)
					}
				}
				return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Degraded", false, true, "Failed", endpoint, fmt.Sprintf("Smoke test failed: %v", sErr), desiredReplicas, specHash, requeue)
			}
			smokeStatus = "Passed"
			annUpdates[annSmokePassedHash] = specHash
		}
	}

	// Record last-known-good KServe spec on Model.Annotations (never mutating InferenceService).
	if mAnns[annLastGoodSpecHash] != specHash {
		if raw, jErr := json.Marshal(existing.Object["spec"]); jErr == nil {
			annUpdates[annLastGoodKServeSpec] = string(raw)
			annUpdates[annLastGoodSpecHash] = specHash
		}
	}
	if len(annUpdates) > 0 {
		r.setModelAnnotation(ctx, model, annUpdates, nil)
	}
	model.Status.LastGoodSpecHash = specHash
	model.Status.RolledBackSpecHash = ""
	updateRevisionOutcome(model, specHash, "Active")

	return r.finishKServeStatus(ctx, model, servers, origStatus, objName, "Loaded", true, true, smokeStatus, endpoint, fmt.Sprintf("KServe %s ready", gvk.Kind), desiredReplicas, specHash, requeue)
}

func (r *ModelReconciler) reconcileAdoptedKServe(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, gvk schema.GroupVersionKind, targetName string, requeue time.Duration, origStatus *v1alpha1.ModelStatus) (ctrl.Result, error) {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(gvk)
	if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: targetName}, existing); err != nil {
		return r.setError(ctx, model, "KServeTargetNotFound", fmt.Sprintf("KServe %s %q not found: %v", gvk.Kind, targetName, err), requeue)
	}
	sum := kserve.ParseStatus(existing)
	endpoint := sum.AddressURL
	if endpoint == "" {
		endpoint = sum.ExternalURL
	}
	phase := sum.Phase
	msg := sum.Message
	if sum.Ready && msg == "" {
		msg = fmt.Sprintf("Observing external KServe %s %s", gvk.Kind, targetName)
	}
	return r.finishKServeStatus(ctx, model, servers, origStatus, targetName, phase, sum.Ready, sum.Ready, "", endpoint, msg, 1, "observed", requeue)
}

func resolveKServeReplicas(model *v1alpha1.Model, ks *v1alpha1.KServeModelConfig, serverCount int) int32 {
	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateLoaded
	}
	if desiredState == v1alpha1.ModelStateUnloaded {
		return 0
	}
	if ks.MinReplicas != nil {
		if *ks.MinReplicas < 0 {
			return 0
		}
		return *ks.MinReplicas
	}
	if model.Spec.Replicas != nil {
		if *model.Spec.Replicas < 0 {
			return 0
		}
		return *model.Spec.Replicas
	}
	if serverCount < 1 {
		return 1
	}
	return int32(serverCount)
}

func (r *ModelReconciler) setModelAnnotation(ctx context.Context, model *v1alpha1.Model, set map[string]string, del []string) {
	if model.Annotations == nil {
		model.Annotations = map[string]string{}
	}
	changed := false
	for k, v := range set {
		if model.Annotations[k] != v {
			model.Annotations[k] = v
			changed = true
		}
	}
	for _, k := range del {
		if _, ok := model.Annotations[k]; ok {
			delete(model.Annotations, k)
			changed = true
		}
	}
	if changed {
		_ = r.Update(ctx, model)
	}
}

func buildKServeAnnotations(ks *v1alpha1.KServeModelConfig, modelName string, stopped bool) map[string]any {
	dm := strings.TrimSpace(ks.DeploymentMode)
	if dm == "" {
		dm = "Standard"
	}
	stopVal := "false"
	if stopped {
		stopVal = "true"
	}
	return map[string]any{
		annManagedBy:                    "kubeocto",
		annModelOwner:                   modelName,
		kserve.AnnotationDeploymentMode: dm,
		kserve.AnnotationStop:           stopVal,
	}
}

// ensureKServeMemoryLimits ensures every container with requests.memory also has limits.memory >= requests.memory,
// preventing KServe's defaulting webhook from injecting a 2Gi memory limit that fails Deployment validation.
func ensureKServeMemoryLimits(spec *corev1.PodSpec) {
	for i := range spec.Containers {
		reqMem, hasReq := spec.Containers[i].Resources.Requests[corev1.ResourceMemory]
		if !hasReq || reqMem.IsZero() {
			continue
		}
		if spec.Containers[i].Resources.Limits == nil {
			spec.Containers[i].Resources.Limits = corev1.ResourceList{}
		}
		limMem, hasLim := spec.Containers[i].Resources.Limits[corev1.ResourceMemory]
		if !hasLim || limMem.Cmp(reqMem) < 0 {
			spec.Containers[i].Resources.Limits[corev1.ResourceMemory] = reqMem.DeepCopy()
		}
	}
}

func (r *ModelReconciler) buildDesiredKServeSpec(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, ks *v1alpha1.KServeModelConfig, mc *v1alpha1.ModelCache, desiredReplicas int32) (map[string]any, string, error) {
	if ks.Kind == v1alpha1.KServeKindLLMInferenceService {
		return r.buildLLMInferenceServiceSpec(ctx, model, servers, ks, mc, desiredReplicas)
	}
	return r.buildInferenceServiceSpec(ctx, model, servers, ks, mc, desiredReplicas)
}

func (r *ModelReconciler) buildInferenceServiceSpec(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, ks *v1alpha1.KServeModelConfig, mc *v1alpha1.ModelCache, desiredReplicas int32) (map[string]any, string, error) {
	predictor := map[string]any{
		"minReplicas": int64(desiredReplicas),
	}
	if ks.MaxReplicas != nil && *ks.MaxReplicas >= desiredReplicas {
		predictor["maxReplicas"] = int64(*ks.MaxReplicas)
	}
	if ks.ScaleTarget != nil && *ks.ScaleTarget > 0 {
		predictor["scaleTarget"] = int64(*ks.ScaleTarget)
	}
	if strings.TrimSpace(ks.ScaleMetric) != "" {
		predictor["scaleMetric"] = strings.TrimSpace(ks.ScaleMetric)
	}

	// Build a PodSpec for scheduling (Option-A unified nodeAffinity + podAntiAffinity),
	// optional ModelCache PVC mount, optional KVOffload (LMCache), and custom predictorTemplate.
	var podSpec corev1.PodSpec
	if ks.PredictorTemplate != nil {
		podSpec = *ks.PredictorTemplate.Spec.DeepCopy()
	} else if model.Spec.Kubernetes != nil {
		podSpec = *model.Spec.Kubernetes.Template.Spec.DeepCopy()
	}

	storageURI := strings.TrimSpace(ks.StorageURI)
	if mc != nil && model.Spec.CacheRef != nil {
		if mc.Spec.Backend == v1alpha1.ModelCacheBackendKServeLocalModel && mc.Spec.KServeLocalModel != nil {
			if storageURI == "" {
				storageURI = mc.Spec.KServeLocalModel.SourceModelURI
			}
		} else if len(podSpec.Containers) > 0 {
			_ = InjectCacheIntoPodSpec(&podSpec, model.Spec.CacheRef, mc, len(servers))
		} else if storageURI == "" && mc.Status.PVCName != "" {
			storageURI = fmt.Sprintf("pvc://%s/huggingface/hub", mc.Status.PVCName)
		}
	}

	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled && len(podSpec.Containers) > 0 && len(servers) > 0 {
		if kvPVC, kErr := r.ensureKVOffloadPVC(ctx, model, servers[0].Name); kErr == nil && kvPVC != "" {
			InjectKVOffloadIntoPodSpec(&podSpec, model.Spec.KVOffload, kvPVC)
		}
	}
	if model.Spec.Provenance != nil && len(podSpec.Containers) > 0 {
		applyProvenanceToPodSpec(&podSpec, model.Spec.Engine, model.Spec.Provenance)
	}

	applyUnifiedServerScheduling(&podSpec, model.Name, servers)
	// LLMInferenceService uses ClusterIP pod networking + InferencePool/EPP by design;
	// do not auto-inherit ModelServer.defaultHostNetwork unless explicitly set on PredictorTemplate.
	if ks.PredictorTemplate == nil || !ks.PredictorTemplate.Spec.HostNetwork {
		podSpec.HostNetwork = false
		if podSpec.DNSPolicy == corev1.DNSClusterFirstWithHostNet {
			podSpec.DNSPolicy = corev1.DNSClusterFirst
		}
	}
	ensureKServeMemoryLimits(&podSpec)

	// Merge typed PodSpec fields into unstructured predictor map.
	if len(podSpec.Containers) > 0 && strings.TrimSpace(ks.Runtime) == "" {
		// Custom container predictor (ideal for Thor ARM64 / custom vLLM / NIM / TensorFold images).
		if rawSpec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&podSpec); err == nil {
			for k, v := range rawSpec {
				if v != nil {
					predictor[k] = v
				}
			}
		}
	} else {
		// ServingRuntime-based predictor (e.g. ClusterServingRuntime/thor-vllm).
		modelFormat := strings.TrimSpace(ks.ModelFormat)
		if modelFormat == "" {
			modelFormat = "vllm"
		}
		modelObj := map[string]any{
			"modelFormat": map[string]any{"name": modelFormat},
		}
		if rt := strings.TrimSpace(ks.Runtime); rt != "" {
			modelObj["runtime"] = rt
		}
		if storageURI != "" {
			modelObj["storageUri"] = storageURI
		}
		if len(podSpec.Containers) > 0 {
			c0 := podSpec.Containers[0]
			if len(c0.Args) > 0 {
				args := make([]any, len(c0.Args))
				for i, a := range c0.Args {
					args[i] = a
				}
				modelObj["args"] = args
			}
			if len(c0.Env) > 0 {
				if rawC, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&c0); err == nil {
					if envVal, ok := rawC["env"]; ok {
						modelObj["env"] = envVal
					}
					if resVal, ok := rawC["resources"]; ok {
						modelObj["resources"] = resVal
					}
				}
			}
		}
		predictor["model"] = modelObj

		// Attach pod-level scheduling fields (nodeSelector, affinity, runtimeClassName, hostNetwork, volumes).
		if rawSpec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&podSpec); err == nil {
			for _, field := range []string{"nodeSelector", "affinity", "tolerations", "runtimeClassName", "hostNetwork", "volumes", "imagePullSecrets", "serviceAccountName"} {
				if v, ok := rawSpec[field]; ok && v != nil {
					predictor[field] = v
				}
			}
		}
	}

	spec := map[string]any{
		"predictor": predictor,
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, "", err
	}
	return spec, hashBytes(b)[:12], nil
}

func (r *ModelReconciler) buildLLMInferenceServiceSpec(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, ks *v1alpha1.KServeModelConfig, mc *v1alpha1.ModelCache, desiredReplicas int32) (map[string]any, string, error) {
	storageURI := strings.TrimSpace(ks.StorageURI)
	if storageURI == "" {
		if model.Spec.SourceRepo != "" {
			storageURI = "hf://" + model.Spec.SourceRepo
		} else {
			storageURI = "hf://" + model.Spec.ModelID
		}
	}
	if mc != nil && mc.Spec.Backend == v1alpha1.ModelCacheBackendKServeLocalModel && mc.Spec.KServeLocalModel != nil {
		storageURI = mc.Spec.KServeLocalModel.SourceModelURI
	}

	var podSpec corev1.PodSpec
	if ks.PredictorTemplate != nil {
		podSpec = *ks.PredictorTemplate.Spec.DeepCopy()
	} else if model.Spec.Kubernetes != nil {
		podSpec = *model.Spec.Kubernetes.Template.Spec.DeepCopy()
	}
	if mc != nil && model.Spec.CacheRef != nil && mc.Spec.Backend != v1alpha1.ModelCacheBackendKServeLocalModel && len(podSpec.Containers) > 0 {
		_ = InjectCacheIntoPodSpec(&podSpec, model.Spec.CacheRef, mc, len(servers))
	}
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled && len(podSpec.Containers) > 0 && len(servers) > 0 {
		if kvPVC, kErr := r.ensureKVOffloadPVC(ctx, model, servers[0].Name); kErr == nil && kvPVC != "" {
			InjectKVOffloadIntoPodSpec(&podSpec, model.Spec.KVOffload, kvPVC)
		}
	}
	applyUnifiedServerScheduling(&podSpec, model.Name, servers)
	// LLMInferenceService uses ClusterIP pod networking + InferencePool/EPP by design;
	// do not auto-inherit ModelServer.defaultHostNetwork unless explicitly set on PredictorTemplate.
	if ks.PredictorTemplate == nil || !ks.PredictorTemplate.Spec.HostNetwork {
		podSpec.HostNetwork = false
		if podSpec.DNSPolicy == corev1.DNSClusterFirstWithHostNet {
			podSpec.DNSPolicy = corev1.DNSClusterFirst
		}
	}
	ensureKServeMemoryLimits(&podSpec)

	spec := map[string]any{
		"replicas": int64(desiredReplicas),
		"model": map[string]any{
			"uri":  storageURI,
			"name": model.Spec.ModelID,
		},
	}
	if rawSpec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&podSpec); err == nil && len(rawSpec) > 0 {
		spec["template"] = rawSpec
	}
	if ks.LLM != nil {
		router := map[string]any{}
		if ks.LLM.GatewayName != "" {
			gw := map[string]any{"name": ks.LLM.GatewayName}
			if ks.LLM.GatewayNamespace != "" {
				gw["namespace"] = ks.LLM.GatewayNamespace
			}
			router["gateway"] = map[string]any{"refs": []any{gw}}
			router["route"] = map[string]any{"http": map[string]any{}}
		}
		if ks.LLM.EnableRouter == nil || *ks.LLM.EnableRouter {
			router["scheduler"] = map[string]any{}
		}
		if len(router) > 0 {
			spec["router"] = router
		}
	}

	b, err := json.Marshal(spec)
	if err != nil {
		return nil, "", err
	}
	return spec, hashBytes(b)[:12], nil
}

func (r *ModelReconciler) finishKServeStatus(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, origStatus *v1alpha1.ModelStatus, objName, phase string, ready, loaded bool, smokeStatus, endpoint, msg string, replicas int32, specHash string, requeue time.Duration) (ctrl.Result, error) {
	srvLabel := unifiedServerLabel(servers)
	primaryIP := ""
	if len(servers) > 0 {
		_, primaryIP = r.resolveServerNodeIP(ctx, &servers[0])
	}
	model.Status.Phase = phase
	model.Status.Ready = ready
	model.Status.Loaded = loaded
	model.Status.Replicas = replicas
	model.Status.Selector = fmt.Sprintf("%s=%s", kserve.LabelInferenceService, objName)
	model.Status.ServiceEndpoint = endpoint
	model.Status.SmokeStatus = smokeStatus
	model.Status.ObservedSpecHash = specHash
	model.Status.ServerList = srvLabel
	model.Status.Message = msg
	model.Status.Servers = []v1alpha1.ServerModelStatus{
		{
			Server:         srvLabel,
			DeploymentName: objName,
			Address:        primaryIP,
			Phase:          phase,
			Ready:          ready,
			Loaded:         loaded,
			SmokeStatus:    smokeStatus,
			Message:        msg,
		},
	}

	condStatus := metav1.ConditionFalse
	if ready {
		condStatus = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		ObservedGeneration: model.Generation,
		Reason:             phase,
		Message:            msg,
	})

	if modelStatusChanged(origStatus, &model.Status) {
		now := metav1.Now()
		model.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, model); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}
