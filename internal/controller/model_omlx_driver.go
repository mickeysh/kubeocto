package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/omlx"
	"github.com/kubeocto/kubeocto/internal/smoke"
)

func (r *ModelReconciler) reconcileOmlxModel(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	omlxCfg := model.Spec.Omlx
	if omlxCfg == nil {
		omlxCfg = &v1alpha1.OmlxModelConfig{}
	}

	if res, handled, err := r.reconcileOmlxFinalizer(ctx, model, srv, omlxCfg); handled {
		return res, err
	}

	if rawSpec, jErr := json.Marshal(model.Spec); jErr == nil {
		omlxHash := hashBytes(rawSpec)[:16]
		recordModelRevision(model, omlxHash)
		updateRevisionOutcome(model, omlxHash, "Ready")
	}

	if srv.Spec.Omlx == nil || srv.Spec.Omlx.Endpoint == "" {
		return r.setError(ctx, model, "ServerInvalid", "ModelServer missing spec.omlx.endpoint", defaultSyncInterval)
	}
	apiKey, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.Omlx.AuthSecretRef)
	if err != nil {
		return r.setError(ctx, model, "AuthSecretError", err.Error(), defaultSyncInterval)
	}
	omlxCli := r.Clients.Get(types.NamespacedName{Namespace: srv.Namespace, Name: srv.Name}.String(), srv.Spec.Omlx.Endpoint, apiKey)
	requeue := parseSyncInterval(srv.Spec.SyncInterval)

	models, err := omlxCli.ListModels(ctx)
	if err != nil {
		return r.setError(ctx, model, "ListModelsFailed", err.Error(), requeue)
	}

	found, exists := findModel(models, model.Spec.ModelID)
	if !exists {
		if omlxCfg.HFRepo == "" {
			return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
				phase:   "NotFound",
				ready:   false,
				reason:  "ModelNotFound",
				message: fmt.Sprintf("model %q not found on %s (set spec.omlx.hfRepo to auto-download)", model.Spec.ModelID, srv.Name),
			}, requeue)
		}
		return r.reconcileOmlxDownload(ctx, model, srv, omlxCfg, omlxCli)
	}

	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateOnDemand
	}

	if err := r.reconcileOmlxSettings(ctx, model, omlxCfg, found, desiredState, omlxCli); err != nil {
		return r.setError(ctx, model, "SettingsFailed", err.Error(), requeue)
	}

	switch desiredState {
	case v1alpha1.ModelStateLoaded:
		return r.reconcileOmlxLoaded(ctx, model, srv, found, omlxCli, requeue)
	case v1alpha1.ModelStateUnloaded:
		return r.reconcileOmlxUnloaded(ctx, model, srv, found, omlxCli, requeue)
	default:
		return r.reconcileOmlxOnDemand(ctx, model, srv, found, requeue)
	}
}

func (r *ModelReconciler) reconcileOmlxFinalizer(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, cfg *v1alpha1.OmlxModelConfig) (ctrl.Result, bool, error) {
	logger := log.FromContext(ctx)
	needsFinalizer := cfg.DeleteFromDiskOnDelete || cfg.UnloadOnDelete

	if !model.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(model, modelFinalizer) {
			if err := r.handleOmlxDelete(ctx, model, srv, cfg); err != nil {
				logger.Error(err, "cleanup on delete failed", "model", model.Spec.ModelID)
				return ctrl.Result{RequeueAfter: 10 * time.Second}, true, nil
			}
			controllerutil.RemoveFinalizer(model, modelFinalizer)
			if err := r.Update(ctx, model); err != nil {
				return ctrl.Result{}, true, err
			}
		}
		return ctrl.Result{}, true, nil
	}

	if needsFinalizer && !controllerutil.ContainsFinalizer(model, modelFinalizer) {
		controllerutil.AddFinalizer(model, modelFinalizer)
		if err := r.Update(ctx, model); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{Requeue: true}, true, nil
	}
	if !needsFinalizer && controllerutil.ContainsFinalizer(model, modelFinalizer) {
		controllerutil.RemoveFinalizer(model, modelFinalizer)
		if err := r.Update(ctx, model); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{Requeue: true}, true, nil
	}
	return ctrl.Result{}, false, nil
}

func (r *ModelReconciler) reconcileOmlxLoaded(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, found omlx.Model, omlxCli *omlx.Client, requeue time.Duration) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	if found.IsLoading {
		return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
			phase: "Loading", ready: false, loaded: false, pinned: found.Pinned,
			modelType: found.ModelType, size: found.DisplaySize(),
			reason: "Loading", message: "model is currently loading into memory",
		}, 5*time.Second)
	}
	if !found.Loaded {
		logger.Info("loading model into oMLX memory", "model", model.Spec.ModelID, "server", srv.Name)
		if err := omlxCli.LoadModel(ctx, model.Spec.ModelID); err != nil {
			return r.setError(ctx, model, "LoadFailed", err.Error(), requeue)
		}
		if refreshed, listErr := omlxCli.ListModels(ctx); listErr == nil {
			if m, ok := findModel(refreshed, model.Spec.ModelID); ok {
				found = m
			}
		}
	}

	smokeStatus, ready, phase, reason, msg := r.evaluateOmlxSmoke(ctx, model, srv, found.Loaded)
	return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
		phase: phase, ready: ready, loaded: found.Loaded, pinned: found.Pinned,
		modelType: found.ModelType, size: found.DisplaySize(),
		smokeStatus: smokeStatus, reason: reason, message: msg,
	}, requeue)
}

func (r *ModelReconciler) evaluateOmlxSmoke(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, loaded bool) (string, bool, string, string, string) {
	if !loaded || model.Spec.SmokeTest == nil {
		return "", loaded, "Loaded", "Loaded", "model is loaded in unified memory"
	}
	smokeCond := meta.FindStatusCondition(model.Status.Conditions, "SmokePassed")
	if smokeCond != nil && smokeCond.Status == metav1.ConditionTrue && smokeCond.ObservedGeneration == model.Generation {
		return "Passed", true, "Loaded", "Loaded", "model is loaded in unified memory"
	}

	authToken := r.resolveOmlxSmokeAuth(ctx, model, srv)
	if sErr := smoke.Run(ctx, srv.Spec.Omlx.Endpoint, model.Spec.ModelID, authToken, model.Spec.SmokeTest); sErr != nil {
		meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
			Type: "SmokePassed", Status: metav1.ConditionFalse,
			ObservedGeneration: model.Generation, Reason: "SmokeTestFailed", Message: sErr.Error(),
		})
		return "Failed", false, "Error", "SmokeTestFailed", fmt.Sprintf("smoke test failed: %v", sErr)
	}

	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type: "SmokePassed", Status: metav1.ConditionTrue,
		ObservedGeneration: model.Generation, Reason: "SmokeTestPassed", Message: "smoke test passed on oMLX",
	})
	return "Passed", true, "Loaded", "Loaded", "model is loaded in unified memory"
}

func (r *ModelReconciler) resolveOmlxSmokeAuth(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) string {
	authRef := model.Spec.SmokeTest.AuthSecretRef
	if authRef == nil && srv.Spec.Omlx != nil {
		authRef = srv.Spec.Omlx.AuthSecretRef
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

func (r *ModelReconciler) reconcileOmlxUnloaded(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, found omlx.Model, omlxCli *omlx.Client, requeue time.Duration) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	if found.Pinned {
		if err := omlxCli.UpdateModelSettings(ctx, model.Spec.ModelID, map[string]any{"pinned": false}); err != nil {
			return r.setError(ctx, model, "UnpinFailed", err.Error(), requeue)
		}
		found.Pinned = false
	}
	if found.Loaded {
		logger.Info("unloading model from oMLX memory", "model", model.Spec.ModelID, "server", srv.Name)
		if err := omlxCli.UnloadModel(ctx, model.Spec.ModelID); err != nil {
			return r.setError(ctx, model, "UnloadFailed", err.Error(), requeue)
		}
		if refreshed, listErr := omlxCli.ListModels(ctx); listErr == nil {
			if m, ok := findModel(refreshed, model.Spec.ModelID); ok {
				found = m
			}
		}
	}
	return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
		phase: "Unloaded", ready: !found.Loaded, loaded: found.Loaded, pinned: found.Pinned,
		modelType: found.ModelType, size: found.DisplaySize(),
		reason: "Unloaded", message: "model is unloaded from memory",
	}, requeue)
}

func (r *ModelReconciler) reconcileOmlxOnDemand(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, found omlx.Model, requeue time.Duration) (ctrl.Result, error) {
	phase := "OnDemand"
	msg := "model is ready on disk (on-demand)"
	if found.Loaded {
		phase = "Loaded"
		msg = "model is currently loaded in memory (on-demand)"
	}
	return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
		phase: phase, ready: true, loaded: found.Loaded, pinned: found.Pinned,
		modelType: found.ModelType, size: found.DisplaySize(),
		reason: phase, message: msg,
	}, requeue)
}

func (r *ModelReconciler) reconcileOmlxSettings(ctx context.Context, model *v1alpha1.Model, cfg *v1alpha1.OmlxModelConfig, live omlx.Model, desiredState v1alpha1.ModelState, omlxCli *omlx.Client) error {
	payload := make(map[string]any)
	applyCustom := false

	if cfg.Settings != nil && len(cfg.Settings.Raw) > 0 {
		cond := meta.FindStatusCondition(model.Status.Conditions, "SettingsApplied")
		if cond == nil || cond.ObservedGeneration != model.Generation {
			if err := json.Unmarshal(cfg.Settings.Raw, &payload); err != nil {
				return fmt.Errorf("parse spec.omlx.settings: %w", err)
			}
			applyCustom = true
		}
	}

	if desiredState == v1alpha1.ModelStateUnloaded {
		if live.Pinned {
			payload["pinned"] = false
		}
	} else if cfg.Pinned != nil && live.Pinned != *cfg.Pinned {
		payload["pinned"] = *cfg.Pinned
	}

	if len(payload) == 0 {
		return nil
	}
	if err := omlxCli.UpdateModelSettings(ctx, model.Spec.ModelID, payload); err != nil {
		return err
	}
	if applyCustom {
		meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
			Type:               "SettingsApplied",
			Status:             metav1.ConditionTrue,
			ObservedGeneration: model.Generation,
			Reason:             "Applied",
			Message:            "model settings applied to oMLX",
		})
	}
	return nil
}

func (r *ModelReconciler) reconcileOmlxDownload(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, cfg *v1alpha1.OmlxModelConfig, omlxCli *omlx.Client) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	tasks, err := omlxCli.ListHFTasks(ctx)
	if err != nil {
		return r.setError(ctx, model, "ListTasksFailed", err.Error(), 15*time.Second)
	}

	var matched *omlx.HFTask
	for i := range tasks {
		if tasks[i].RepoID == cfg.HFRepo {
			t := tasks[i]
			matched = &t
		}
	}

	if matched != nil {
		switch matched.Status {
		case "pending", "downloading":
			pct := int(math.Round(matched.Progress))
			return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
				phase:            "Downloading",
				ready:            false,
				downloadTaskID:   matched.TaskID,
				downloadProgress: pct,
				reason:           "Downloading",
				message:          fmt.Sprintf("downloading %s (%d%%)", cfg.HFRepo, pct),
			}, 10*time.Second)
		case "completed":
			_ = omlxCli.Reload(ctx)
			return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
				phase:            "Pending",
				ready:            false,
				downloadTaskID:   matched.TaskID,
				downloadProgress: 100,
				reason:           "ReloadingPool",
				message:          "download completed; refreshing oMLX model list",
			}, 5*time.Second)
		case "failed":
			if model.Status.DownloadTaskID == matched.TaskID {
				return r.setError(ctx, model, "DownloadFailed", fmt.Sprintf("HF download failed: %s", matched.Error), 30*time.Second)
			}
		}
	}

	hfToken, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.Omlx.HFTokenSecretRef)
	if err != nil {
		return r.setError(ctx, model, "HFTokenSecretError", err.Error(), 30*time.Second)
	}

	logger.Info("starting HuggingFace download on oMLX", "repo", cfg.HFRepo, "server", srv.Name)
	taskID, err := omlxCli.StartHFDownload(ctx, cfg.HFRepo, hfToken)
	if err != nil {
		return r.setError(ctx, model, "StartDownloadFailed", err.Error(), 30*time.Second)
	}

	return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
		phase:            "Downloading",
		ready:            false,
		downloadTaskID:   taskID,
		downloadProgress: 0,
		reason:           "DownloadStarted",
		message:          fmt.Sprintf("started download of %s (task %s)", cfg.HFRepo, taskID),
	}, 10*time.Second)
}

func (r *ModelReconciler) handleOmlxDelete(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, cfg *v1alpha1.OmlxModelConfig) error {
	if srv.Spec.Omlx == nil {
		return nil
	}
	apiKey, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.Omlx.AuthSecretRef)
	if err != nil {
		return err
	}
	omlxCli := r.Clients.Get(types.NamespacedName{Namespace: srv.Namespace, Name: srv.Name}.String(), srv.Spec.Omlx.Endpoint, apiKey)
	if cfg.UnloadOnDelete || cfg.DeleteFromDiskOnDelete {
		_ = omlxCli.UpdateModelSettings(ctx, model.Spec.ModelID, map[string]any{"pinned": false})
		_ = omlxCli.UnloadModel(ctx, model.Spec.ModelID)
	}
	if cfg.DeleteFromDiskOnDelete {
		if err := omlxCli.DeleteHFModel(ctx, model.Spec.ModelID); err != nil {
			if apiErr, ok := err.(*omlx.APIError); ok && apiErr.StatusCode == 404 {
				return nil
			}
			return err
		}
	}
	return nil
}

type omlxStatusUpdate struct {
	phase            string
	ready            bool
	loaded           bool
	pinned           bool
	modelType        string
	size             string
	smokeStatus      string
	downloadTaskID   string
	downloadProgress int
	reason           string
	message          string
}

func (r *ModelReconciler) updateOmlxStatus(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, u omlxStatusUpdate, requeue time.Duration) (ctrl.Result, error) {
	origStatus := model.Status.DeepCopy()
	model.Status.Phase = u.phase
	model.Status.Ready = u.ready
	model.Status.Loaded = u.loaded
	model.Status.Pinned = u.pinned
	if u.modelType != "" {
		model.Status.ModelType = u.modelType
	}
	if u.size != "" {
		model.Status.Size = u.size
	}
	if u.downloadTaskID != "" {
		model.Status.DownloadTaskID = u.downloadTaskID
		model.Status.DownloadProgress = u.downloadProgress
	}
	model.Status.ServerList = srv.Name
	if u.smokeStatus != "" {
		model.Status.SmokeStatus = u.smokeStatus
	} else if model.Spec.SmokeTest == nil {
		model.Status.SmokeStatus = ""
	}
	model.Status.Servers = []v1alpha1.ServerModelStatus{{
		Server:      srv.Name,
		Address:     srv.Spec.Omlx.Endpoint,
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

func findModel(models []omlx.Model, id string) (omlx.Model, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return omlx.Model{}, false
}
