package controller

import (
	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// modelPredicates filters Model watch events so status-only updates never re-trigger Reconcile,
// while spec changes (generation), annotation changes (e.g. kubeocto.io/skip-preflight),
// creates, and deletes still reconcile immediately.
func modelPredicates() predicate.Predicate {
	return predicate.Or(
		predicate.GenerationChangedPredicate{},
		predicate.AnnotationChangedPredicate{},
	)
}

// modelEndpointModelWatchPredicate filters Model events watched by ModelEndpointReconciler
// so ModelEndpoint only reconciles when a referenced Model's routing-relevant fields change.
func modelEndpointModelWatchPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldM, ok1 := e.ObjectOld.(*v1alpha1.Model)
			newM, ok2 := e.ObjectNew.(*v1alpha1.Model)
			if !ok1 || !ok2 {
				return true
			}
			return oldM.Generation != newM.Generation ||
				oldM.Status.Phase != newM.Status.Phase ||
				oldM.Status.Ready != newM.Status.Ready ||
				oldM.Status.ServiceEndpoint != newM.Status.ServiceEndpoint
		},
	}
}

// modelOptimizationPredicates ignores intermediate trial progress status updates while still
// reconciling on spec changes and on the transition to Completed (so spec.autoApply triggers).
func modelOptimizationPredicates() predicate.Predicate {
	return predicate.Or(
		predicate.GenerationChangedPredicate{},
		predicate.Funcs{
			CreateFunc:  func(event.CreateEvent) bool { return false },
			DeleteFunc:  func(event.DeleteEvent) bool { return false },
			GenericFunc: func(event.GenericEvent) bool { return false },
			UpdateFunc: func(e event.UpdateEvent) bool {
				oldO, ok1 := e.ObjectOld.(*v1alpha1.ModelOptimization)
				newO, ok2 := e.ObjectNew.(*v1alpha1.ModelOptimization)
				if !ok1 || !ok2 {
					return false
				}
				return oldO.Status.Phase != "Completed" && newO.Status.Phase == "Completed"
			},
		},
	)
}

// modelStatusChanged reports whether any meaningful field in ModelStatus changed (ignoring LastSyncTime).
// Returns true on first sync (when before.LastSyncTime is nil) so LastSyncTime is populated initially.
func modelStatusChanged(before, after *v1alpha1.ModelStatus) bool {
	if before.LastSyncTime == nil {
		return true
	}
	b := before.DeepCopy()
	a := after.DeepCopy()
	b.LastSyncTime = nil
	a.LastSyncTime = nil
	return !equality.Semantic.DeepEqual(b, a)
}

// modelServerStatusChanged reports whether any meaningful field in ModelServerStatus changed (ignoring LastSyncTime).
func modelServerStatusChanged(before, after *v1alpha1.ModelServerStatus) bool {
	if before.LastSyncTime == nil {
		return true
	}
	b := before.DeepCopy()
	a := after.DeepCopy()
	b.LastSyncTime = nil
	a.LastSyncTime = nil
	return !equality.Semantic.DeepEqual(b, a)
}

// modelEndpointStatusChanged reports whether any meaningful field in ModelEndpointStatus changed (ignoring LastSyncedAt).
func modelEndpointStatusChanged(before, after *v1alpha1.ModelEndpointStatus) bool {
	if before.LastSyncedAt == nil {
		return true
	}
	var b, a v1alpha1.ModelEndpointStatus
	before.DeepCopyInto(&b)
	after.DeepCopyInto(&a)
	b.LastSyncedAt = nil
	a.LastSyncedAt = nil
	return !equality.Semantic.DeepEqual(&b, &a)
}

// modelCacheStatusChanged reports whether any field in ModelCacheStatus changed.
func modelCacheStatusChanged(before, after *v1alpha1.ModelCacheStatus) bool {
	return !equality.Semantic.DeepEqual(before, after)
}

// modelBenchmarkStatusChanged reports whether any field in ModelBenchmarkStatus changed.
func modelBenchmarkStatusChanged(before, after *v1alpha1.ModelBenchmarkStatus) bool {
	return !equality.Semantic.DeepEqual(before, after)
}
