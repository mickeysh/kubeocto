package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/drivers"
	"github.com/kubeocto/kubeocto/internal/smoke"
	"github.com/kubeocto/kubeocto/internal/tensorfold"
)

func (r *ModelReconciler) reconcileTensorFoldModel(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	if !model.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	if rawSpec, jErr := json.Marshal(model.Spec); jErr == nil {
		tfHash := hashBytes(rawSpec)[:16]
		recordModelRevision(model, tfHash)
		updateRevisionOutcome(model, tfHash, "Ready")
	}

	if srv.Spec.TensorFold == nil || strings.TrimSpace(srv.Spec.TensorFold.Endpoint) == "" {
		return r.setError(ctx, model, "ServerInvalid", "ModelServer missing spec.tensorfold.endpoint", defaultSyncInterval)
	}
	apiKey, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.TensorFold.AuthSecretRef)
	if err != nil {
		return r.setError(ctx, model, "AuthSecretError", err.Error(), defaultSyncInterval)
	}

	requeue := parseSyncInterval(srv.Spec.SyncInterval)
	tfCli := tensorfold.NewClient(srv.Spec.TensorFold.Endpoint, apiKey)

	if _, err := tfCli.Health(ctx); err != nil {
		return r.setError(ctx, model, "ServerUnreachable", fmt.Sprintf("TensorFold health check failed: %v", err), requeue)
	}

	servedModels, err := tfCli.ListModels(ctx)
	if err != nil {
		return r.setError(ctx, model, "ListModelsFailed", err.Error(), requeue)
	}

	servedIDs := make([]string, 0, len(servedModels))
	found := false
	for _, m := range servedModels {
		servedIDs = append(servedIDs, m.ID)
		if m.ID == model.Spec.ModelID {
			found = true
		}
	}

	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateLoaded
	}

	if desiredState == v1alpha1.ModelStateUnloaded {
		if !found {
			return r.updateTensorFoldStatus(ctx, model, srv, tfStatusUpdate{
				phase:   "Unloaded",
				ready:   true,
				loaded:  false,
				reason:  "Unloaded",
				message: "model is not served on remote TensorFold server",
			}, requeue)
		}
		return r.updateTensorFoldStatus(ctx, model, srv, tfStatusUpdate{
			phase:   "Loaded",
			ready:   true,
			loaded:  true,
			reason:  "RemoteManaged",
			message: "model is still served by remote TensorFold host (agentless mode; stop on host to unload)",
		}, requeue)
	}

	if !found {
		msg := fmt.Sprintf("model %q not served by TensorFold server %s", model.Spec.ModelID, srv.Name)
		if len(servedIDs) > 0 {
			msg += fmt.Sprintf(" (currently serving: %s)", strings.Join(servedIDs, ", "))
		}
		return r.updateTensorFoldStatus(ctx, model, srv, tfStatusUpdate{
			phase:   "NotFound",
			ready:   false,
			loaded:  false,
			reason:  "ModelNotServed",
			message: msg,
		}, requeue)
	}

	kvUsage := ""
	if promText, mErr := tfCli.Metrics(ctx); mErr == nil && promText != "" {
		if parsed := drivers.Get("tensorfold").ParseMetrics(promText); parsed.HasKV {
			kvUsage = fmt.Sprintf("%.1f%%", parsed.KVPct)
		}
	}

	smokeStatus, ready, phase, reason, msg := r.evaluateTensorFoldSmoke(ctx, model, srv)
	return r.updateTensorFoldStatus(ctx, model, srv, tfStatusUpdate{
		phase:       phase,
		ready:       ready,
		loaded:      true,
		kvCache:     kvUsage,
		smokeStatus: smokeStatus,
		reason:      reason,
		message:     msg,
	}, requeue)
}

func (r *ModelReconciler) evaluateTensorFoldSmoke(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) (string, bool, string, string, string) {
	if model.Spec.SmokeTest == nil {
		return "", true, "Loaded", "Loaded", "model is served by TensorFold"
	}
	smokeCond := meta.FindStatusCondition(model.Status.Conditions, "SmokePassed")
	if smokeCond != nil && smokeCond.Status == metav1.ConditionTrue && smokeCond.ObservedGeneration == model.Generation {
		return "Passed", true, "Loaded", "Loaded", "model is served by TensorFold"
	}

	authToken := r.resolveTensorFoldSmokeAuth(ctx, model, srv)
	if sErr := smoke.Run(ctx, srv.Spec.TensorFold.Endpoint, model.Spec.ModelID, authToken, model.Spec.SmokeTest); sErr != nil {
		meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
			Type:               "SmokePassed",
			Status:             metav1.ConditionFalse,
			ObservedGeneration: model.Generation,
			Reason:             "SmokeTestFailed",
			Message:            sErr.Error(),
		})
		return "Failed", false, "Error", "SmokeTestFailed", fmt.Sprintf("smoke test failed: %v", sErr)
	}

	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "SmokePassed",
		Status:             metav1.ConditionTrue,
		ObservedGeneration: model.Generation,
		Reason:             "SmokeTestPassed",
		Message:            "smoke test passed on TensorFold",
	})
	return "Passed", true, "Loaded", "Loaded", "model is served by TensorFold"
}

func (r *ModelReconciler) resolveTensorFoldSmokeAuth(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) string {
	authRef := model.Spec.SmokeTest.AuthSecretRef
	if authRef == nil && srv.Spec.TensorFold != nil {
		authRef = srv.Spec.TensorFold.AuthSecretRef
	}
	if authRef == nil {
		return ""
	}
	var sec corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: authRef.Name}, &sec); err != nil {
		return ""
	}
	return strings.TrimSpace(string(sec.Data[authRef.Key]))
}

type tfStatusUpdate struct {
	phase       string
	ready       bool
	loaded      bool
	kvCache     string
	smokeStatus string
	reason      string
	message     string
}

func (r *ModelReconciler) updateTensorFoldStatus(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, u tfStatusUpdate, requeue time.Duration) (ctrl.Result, error) {
	origStatus := model.Status.DeepCopy()
	model.Status.Phase = u.phase
	model.Status.Ready = u.ready
	model.Status.Loaded = u.loaded
	model.Status.ServerList = srv.Name
	if u.kvCache != "" {
		model.Status.KVCacheUsage = u.kvCache
	}
	if u.smokeStatus != "" {
		model.Status.SmokeStatus = u.smokeStatus
	} else if model.Spec.SmokeTest == nil {
		model.Status.SmokeStatus = ""
	}
	model.Status.Servers = []v1alpha1.ServerModelStatus{{
		Server:      srv.Name,
		Address:     srv.Spec.TensorFold.Endpoint,
		Phase:       u.phase,
		Ready:       u.ready,
		Loaded:      u.loaded,
		SmokeStatus: model.Status.SmokeStatus,
		Message:     u.message,
	}}
	model.Status.Message = u.message

	condStatus := metav1.ConditionFalse
	if u.ready {
		condStatus = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		ObservedGeneration: model.Generation,
		Reason:             u.reason,
		Message:            u.message,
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
