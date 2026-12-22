package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/kserve"
)

func localModelCacheName(mc *v1alpha1.ModelCache) string {
	return mc.Name
}

func (r *ModelCacheReconciler) reconcileKServeLocalModelCache(ctx context.Context, mc *v1alpha1.ModelCache, origStatus *v1alpha1.ModelCacheStatus) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if !mc.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(mc, modelCacheFinalizer) {
			if mc.Spec.Storage.ReclaimPolicy == v1alpha1.CacheReclaimDelete {
				lmc := &unstructured.Unstructured{}
				lmc.SetGroupVersionKind(kserve.LocalModelCacheGVK)
				if err := r.Get(ctx, types.NamespacedName{Name: localModelCacheName(mc)}, lmc); err == nil {
					logger.Info("deleting managed KServe LocalModelCache", "name", lmc.GetName())
					_ = r.Delete(ctx, lmc)
				}
			}
			controllerutil.RemoveFinalizer(mc, modelCacheFinalizer)
			if err := r.Update(ctx, mc); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(mc, modelCacheFinalizer) {
		controllerutil.AddFinalizer(mc, modelCacheFinalizer)
		if err := r.Update(ctx, mc); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	cfg := mc.Spec.KServeLocalModel
	if cfg == nil || strings.TrimSpace(cfg.SourceModelURI) == "" || strings.TrimSpace(cfg.ModelSize) == "" {
		mc.Status.Phase = "Failed"
		mc.Status.Ready = false
		mc.Status.Message = "spec.kserveLocalModel.sourceModelUri and modelSize are required when backend is kserve-localmodelcache"
		if modelCacheStatusChanged(origStatus, &mc.Status) {
			_ = r.Status().Update(ctx, mc)
		}
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	nodeGroups := cfg.NodeGroups
	if len(nodeGroups) == 0 {
		nodeGroups = []string{"default"}
	}
	ngAny := make([]any, len(nodeGroups))
	for i, g := range nodeGroups {
		ngAny[i] = g
	}

	desiredSpec := map[string]any{
		"sourceModelUri": strings.TrimSpace(cfg.SourceModelURI),
		"modelSize":      strings.TrimSpace(cfg.ModelSize),
		"nodeGroups":     ngAny,
	}

	lmcName := localModelCacheName(mc)
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(kserve.LocalModelCacheGVK)
	err := r.Get(ctx, types.NamespacedName{Name: lmcName}, existing)
	if apierrors.IsNotFound(err) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": kserve.LocalModelCacheGVK.GroupVersion().String(),
				"kind":       kserve.LocalModelCacheGVK.Kind,
				"metadata": map[string]any{
					"name": lmcName,
					"labels": map[string]any{
						"app.kubernetes.io/managed-by": "kubeocto",
						"kubeocto.io/modelcache":       mc.Name,
						"kubeocto.io/namespace":        mc.Namespace,
					},
				},
				"spec": desiredSpec,
			},
		}
		logger.Info("creating KServe LocalModelCache", "name", lmcName, "uri", cfg.SourceModelURI)
		if cErr := r.Create(ctx, obj); cErr != nil {
			mc.Status.Phase = "Failed"
			mc.Status.Ready = false
			if meta.IsNoMatchError(cErr) {
				mc.Status.Message = "KServe LocalModelCache CRD is not installed on this cluster"
			} else {
				mc.Status.Message = cErr.Error()
			}
			if modelCacheStatusChanged(origStatus, &mc.Status) {
				_ = r.Status().Update(ctx, mc)
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		mc.Status.Phase = "Warming"
		mc.Status.Ready = false
		mc.Status.Capacity = cfg.ModelSize
		mc.Status.Message = fmt.Sprintf("Created KServe LocalModelCache %s (%s)", lmcName, cfg.SourceModelURI)
		if modelCacheStatusChanged(origStatus, &mc.Status) {
			_ = r.Status().Update(ctx, mc)
		}
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	if err != nil {
		mc.Status.Phase = "Failed"
		mc.Status.Ready = false
		mc.Status.Message = err.Error()
		if modelCacheStatusChanged(origStatus, &mc.Status) {
			_ = r.Status().Update(ctx, mc)
		}
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}

	// Sync spec if sourceModelUri or modelSize changed.
	curURI, _, _ := unstructured.NestedString(existing.Object, "spec", "sourceModelUri")
	curSize, _, _ := unstructured.NestedString(existing.Object, "spec", "modelSize")
	if curURI != strings.TrimSpace(cfg.SourceModelURI) || curSize != strings.TrimSpace(cfg.ModelSize) {
		existing.Object["spec"] = desiredSpec
		if uErr := r.Update(ctx, existing); uErr != nil {
			return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
		}
	}

	avail, _, _ := unstructured.NestedInt64(existing.Object, "status", "copies", "available")
	total, _, _ := unstructured.NestedInt64(existing.Object, "status", "copies", "total")

	mc.Status.Capacity = cfg.ModelSize
	mc.Status.StorageClassName = "kserve-localmodel"
	mc.Status.AttachedModels, mc.Status.AttachedBenchmarks = r.findAttachedWorkloads(ctx, mc.Namespace, mc.Name, "")
	if avail > 0 {
		mc.Status.Phase = "Ready"
		mc.Status.Ready = true
		mc.Status.Message = fmt.Sprintf("KServe LocalModelCache %s ready (%d/%d node copies available)", lmcName, avail, total)
	} else {
		mc.Status.Phase = "Warming"
		mc.Status.Ready = false
		mc.Status.Message = fmt.Sprintf("KServe LocalModelCache %s downloading (%d/%d node copies available)", lmcName, avail, total)
	}

	if modelCacheStatusChanged(origStatus, &mc.Status) {
		if err := r.Status().Update(ctx, mc); err != nil {
			return ctrl.Result{}, err
		}
	}
	requeue := 30 * time.Second
	if !mc.Status.Ready {
		requeue = 10 * time.Second
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}
