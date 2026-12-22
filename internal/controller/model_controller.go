package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	modelFinalizer        = "kubeocto.io/model-cleanup"
	annManagedBy          = "kubeocto.io/managed-by"
	annModelOwner         = "kubeocto.io/model"
	annSpecHash           = "kubeocto.io/spec-hash"
	annLastGoodTemplate   = "kubeocto.io/last-good-template"
	annLastGoodSpecHash   = "kubeocto.io/last-good-spec-hash"
	annRolledBackHash     = "kubeocto.io/rolled-back-spec-hash"
	annSmokePassedHash    = "kubeocto.io/smoke-passed-hash"
	annRolloutStartedAt   = "kubeocto.io/rollout-started-at"
	defaultRolloutTimeout = 25 * time.Minute
)

// ModelReconciler reconciles Model resources across omlx and kubernetes ModelServers.
type ModelReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Clients *ClientCache
}

func (r *ModelReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var model v1alpha1.Model
	if err := r.Get(ctx, req.NamespacedName, &model); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	serverRefs := model.Spec.ResolvedServerRefs()
	if len(serverRefs) == 0 {
		return r.setError(ctx, &model, "NoServerRef", "spec.serverRef or spec.serverRefs must specify at least one ModelServer", defaultSyncInterval)
	}

	// Resolve first server to determine driver type (all serverRefs of a Model share a server type).
	var servers []v1alpha1.ModelServer
	for _, ref := range serverRefs {
		var srv v1alpha1.ModelServer
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: ref}, &srv); err != nil {
			return r.setError(ctx, &model, "ServerNotFound", fmt.Sprintf("ModelServer %q not found: %v", ref, err), defaultSyncInterval)
		}
		servers = append(servers, srv)
	}

	serverType := servers[0].Spec.Type
	for _, srv := range servers[1:] {
		if srv.Spec.Type != serverType {
			return r.setError(ctx, &model, "MixedServerTypes", "all serverRefs on a single Model must have the same ModelServer type", defaultSyncInterval)
		}
	}

	switch serverType {
	case v1alpha1.ServerTypeOmlx:
		return r.reconcileOmlxModel(ctx, &model, &servers[0])
	case v1alpha1.ServerTypeKubernetes:
		if model.Spec.Backend == v1alpha1.ModelBackendKServe {
			return r.reconcileKServeModel(ctx, &model, servers)
		}
		return r.reconcileKubernetesModel(ctx, &model, servers)
	case v1alpha1.ServerTypeTensorFold:
		return r.reconcileTensorFoldModel(ctx, &model, &servers[0])
	default:
		logger.Info("unsupported server type", "type", serverType)
		return r.setError(ctx, &model, "UnsupportedServerType", fmt.Sprintf("unsupported server type %q", serverType), defaultSyncInterval)
	}
}

func (r *ModelReconciler) setError(ctx context.Context, model *v1alpha1.Model, reason, msg string, requeue time.Duration) (ctrl.Result, error) {
	origStatus := model.Status.DeepCopy()
	model.Status.Phase = "Error"
	model.Status.Ready = false
	model.Status.Message = strings.TrimSpace(msg)
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		ObservedGeneration: model.Generation,
		Reason:             reason,
		Message:            msg,
	})
	if modelStatusChanged(origStatus, &model.Status) {
		now := metav1.Now()
		model.Status.LastSyncTime = &now
		_ = r.Status().Update(ctx, model)
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *ModelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Model{}, builder.WithPredicates(modelPredicates())).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Complete(r)
}
