package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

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
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/omlx"
	"github.com/kubeocto/kubeocto/internal/tensorfold"
)

// ModelServerReconciler reconciles ModelServer resources (omlx and kubernetes hosts).
type ModelServerReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Clients *ClientCache
}

func (r *ModelServerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var srv v1alpha1.ModelServer
	if err := r.Get(ctx, req.NamespacedName, &srv); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	switch srv.Spec.Type {
	case v1alpha1.ServerTypeOmlx:
		return r.reconcileOmlx(ctx, req, &srv)
	case v1alpha1.ServerTypeKubernetes:
		return r.reconcileKubernetes(ctx, &srv)
	case v1alpha1.ServerTypeTensorFold:
		return r.reconcileTensorFold(ctx, &srv)
	default:
		return r.setError(ctx, &srv, "UnsupportedType", fmt.Sprintf("unsupported server type %q", srv.Spec.Type))
	}
}

func (r *ModelServerReconciler) reconcileOmlx(ctx context.Context, req ctrl.Request, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	origStatus := srv.Status.DeepCopy()
	requeue := parseSyncInterval(srv.Spec.SyncInterval)

	if srv.Spec.Omlx == nil || srv.Spec.Omlx.Endpoint == "" {
		return r.setError(ctx, srv, "InvalidSpec", "spec.omlx.endpoint is required")
	}

	apiKey, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.Omlx.AuthSecretRef)
	if err != nil {
		return r.setError(ctx, srv, "AuthSecretError", err.Error())
	}

	omlxCli := r.Clients.Get(req.String(), srv.Spec.Omlx.Endpoint, apiKey)
	if err := omlxCli.Health(ctx); err != nil {
		return r.setError(ctx, srv, "Unreachable", fmt.Sprintf("health check failed: %v", err))
	}

	if res, failed := r.syncOmlxGlobalSettings(ctx, srv, omlxCli); failed {
		return res, nil
	}

	models, err := omlxCli.ListModels(ctx)
	if err != nil {
		return r.setError(ctx, srv, "ListModelsFailed", err.Error())
	}

	if info, infoErr := omlxCli.GetServerInfo(ctx); infoErr == nil && info.Version != "" {
		srv.Status.ServerVersion = info.Version
	}

	loadedCount := 0
	modelIDs := make([]string, 0, len(models))
	for _, m := range models {
		modelIDs = append(modelIDs, m.ID)
		if m.Loaded {
			loadedCount++
		}
	}
	sort.Strings(modelIDs)

	var unmanaged []string
	if srv.Spec.Omlx.DiscoverModels {
		unmanaged = r.discoverUnmanagedOmlxModels(ctx, srv, modelIDs)
	}

	srv.Status.Ready = true
	srv.Status.Phase = "Connected"
	srv.Status.Address = srv.Spec.Omlx.Endpoint
	srv.Status.LoadedModels = loadedCount
	srv.Status.TotalModels = len(modelIDs)
	srv.Status.Models = modelIDs
	srv.Status.UnmanagedModels = unmanaged
	srv.Status.Message = fmt.Sprintf("%d/%d models loaded", loadedCount, len(modelIDs))
	meta.SetStatusCondition(&srv.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionTrue,
		ObservedGeneration: srv.Generation, Reason: "Connected", Message: srv.Status.Message,
	})

	if modelServerStatusChanged(origStatus, &srv.Status) {
		now := metav1.Now()
		srv.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, srv); err != nil {
			logger.Error(err, "failed to update ModelServer status")
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *ModelServerReconciler) syncOmlxGlobalSettings(ctx context.Context, srv *v1alpha1.ModelServer, omlxCli *omlx.Client) (ctrl.Result, bool) {
	if srv.Spec.Omlx.GlobalSettings == nil || len(srv.Spec.Omlx.GlobalSettings.Raw) == 0 {
		return ctrl.Result{}, false
	}
	cond := meta.FindStatusCondition(srv.Status.Conditions, "GlobalSettingsApplied")
	if cond != nil && cond.ObservedGeneration == srv.Generation {
		return ctrl.Result{}, false
	}
	var gs map[string]any
	if err := json.Unmarshal(srv.Spec.Omlx.GlobalSettings.Raw, &gs); err != nil {
		res, _ := r.setError(ctx, srv, "InvalidGlobalSettings", err.Error())
		return res, true
	}
	if err := omlxCli.UpdateGlobalSettings(ctx, gs); err != nil {
		res, _ := r.setError(ctx, srv, "GlobalSettingsError", err.Error())
		return res, true
	}
	meta.SetStatusCondition(&srv.Status.Conditions, metav1.Condition{
		Type: "GlobalSettingsApplied", Status: metav1.ConditionTrue,
		ObservedGeneration: srv.Generation, Reason: "Applied", Message: "global settings applied to oMLX server",
	})
	return ctrl.Result{}, false
}

func (r *ModelServerReconciler) discoverUnmanagedOmlxModels(ctx context.Context, srv *v1alpha1.ModelServer, modelIDs []string) []string {
	var crList v1alpha1.ModelList
	if err := r.List(ctx, &crList, client.InNamespace(srv.Namespace)); err != nil {
		return nil
	}
	managed := make(map[string]struct{}, len(crList.Items))
	for _, item := range crList.Items {
		for _, ref := range item.Spec.ResolvedServerRefs() {
			if ref == srv.Name {
				managed[item.Spec.ModelID] = struct{}{}
			}
		}
	}
	var unmanaged []string
	for _, id := range modelIDs {
		if _, ok := managed[id]; !ok {
			unmanaged = append(unmanaged, id)
		}
	}
	return unmanaged
}

func (r *ModelServerReconciler) reconcileKubernetes(ctx context.Context, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	origStatus := srv.Status.DeepCopy()
	requeue := parseSyncInterval(srv.Spec.SyncInterval)

	if srv.Spec.Kubernetes == nil || srv.Spec.Kubernetes.NodeName == "" {
		return r.setError(ctx, srv, "InvalidSpec", "spec.kubernetes.nodeName is required")
	}

	var node corev1.Node
	if err := r.Get(ctx, types.NamespacedName{Name: srv.Spec.Kubernetes.NodeName}, &node); err != nil {
		return r.setError(ctx, srv, "NodeNotFound", fmt.Sprintf("node %q: %v", srv.Spec.Kubernetes.NodeName, err))
	}

	nodeReady := false
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			nodeReady = true
			break
		}
	}

	addr := nodeInternalIP(&node)
	memStr := ""
	if mem := node.Status.Capacity.Memory(); mem != nil && mem.Value() > 0 {
		memStr = fmt.Sprintf("%.0f GiB", float64(mem.Value())/(1024*1024*1024))
	}

	// Count Deployments scheduled onto this node in the same namespace.
	var depList appsv1.DeploymentList
	if err := r.List(ctx, &depList, client.InNamespace(srv.Namespace)); err != nil {
		return r.setError(ctx, srv, "ListDeploymentsFailed", err.Error())
	}

	var modelNames []string
	var unmanaged []string
	loadedCount := 0
	for _, d := range depList.Items {
		if d.Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != srv.Spec.Kubernetes.NodeName {
			continue
		}
		modelNames = append(modelNames, d.Name)
		if d.Status.AvailableReplicas > 0 {
			loadedCount++
		}
		if d.Annotations[annManagedBy] != "kubeocto" {
			unmanaged = append(unmanaged, d.Name)
		}
	}
	sort.Strings(modelNames)
	sort.Strings(unmanaged)

	phase := "Ready"
	if !nodeReady {
		phase = "NotReady"
	}
	srv.Status.Ready = nodeReady
	srv.Status.Phase = phase
	srv.Status.Address = addr
	srv.Status.ServerVersion = node.Status.NodeInfo.KubeletVersion
	srv.Status.LoadedModels = loadedCount
	srv.Status.TotalModels = len(modelNames)
	srv.Status.Models = modelNames
	srv.Status.UnmanagedModels = unmanaged
	srv.Status.Memory = memStr
	srv.Status.Message = fmt.Sprintf("node %s %s (%d/%d deployments available)", node.Name, phase, loadedCount, len(modelNames))

	condStatus := metav1.ConditionFalse
	if nodeReady {
		condStatus = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&srv.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		ObservedGeneration: srv.Generation,
		Reason:             phase,
		Message:            srv.Status.Message,
	})

	if modelServerStatusChanged(origStatus, &srv.Status) {
		now := metav1.Now()
		srv.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, srv); err != nil {
			logger.Error(err, "failed to update ModelServer status")
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *ModelServerReconciler) reconcileTensorFold(ctx context.Context, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	origStatus := srv.Status.DeepCopy()
	requeue := parseSyncInterval(srv.Spec.SyncInterval)

	if srv.Spec.TensorFold == nil || srv.Spec.TensorFold.Endpoint == "" {
		return r.setError(ctx, srv, "InvalidSpec", "spec.tensorfold.endpoint is required")
	}

	apiKey, err := readSecretKey(ctx, r.Client, srv.Namespace, srv.Spec.TensorFold.AuthSecretRef)
	if err != nil {
		return r.setError(ctx, srv, "AuthSecretError", err.Error())
	}

	tfCli := tensorfold.NewClient(srv.Spec.TensorFold.Endpoint, apiKey)
	healthInfo, err := tfCli.Health(ctx)
	if err != nil {
		return r.setError(ctx, srv, "Unreachable", fmt.Sprintf("health check failed: %v", err))
	}

	models, err := tfCli.ListModels(ctx)
	if err != nil {
		return r.setError(ctx, srv, "ListModelsFailed", err.Error())
	}

	modelIDs := make([]string, 0, len(models))
	for _, m := range models {
		if m.ID != "" {
			modelIDs = append(modelIDs, m.ID)
		}
	}
	sort.Strings(modelIDs)

	var unmanaged []string
	if srv.Spec.TensorFold.DiscoverModels {
		unmanaged = r.discoverUnmanagedOmlxModels(ctx, srv, modelIDs)
	}

	srv.Status.Ready = true
	srv.Status.Phase = "Connected"
	srv.Status.Address = srv.Spec.TensorFold.Endpoint
	if healthInfo.Version != "" {
		srv.Status.ServerVersion = healthInfo.Version
	}
	if mem := healthInfo.DisplayMemory(); mem != "" {
		srv.Status.Memory = mem
	}
	srv.Status.LoadedModels = len(modelIDs)
	srv.Status.TotalModels = len(modelIDs)
	srv.Status.Models = modelIDs
	srv.Status.UnmanagedModels = unmanaged
	srv.Status.Message = fmt.Sprintf("%d model(s) served via TensorFold", len(modelIDs))
	meta.SetStatusCondition(&srv.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionTrue,
		ObservedGeneration: srv.Generation, Reason: "Connected", Message: srv.Status.Message,
	})

	if modelServerStatusChanged(origStatus, &srv.Status) {
		now := metav1.Now()
		srv.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, srv); err != nil {
			logger.Error(err, "failed to update ModelServer status")
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *ModelServerReconciler) setError(ctx context.Context, srv *v1alpha1.ModelServer, reason, msg string) (ctrl.Result, error) {
	origStatus := srv.Status.DeepCopy()
	srv.Status.Ready = false
	srv.Status.Phase = "Error"
	srv.Status.Message = msg
	meta.SetStatusCondition(&srv.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		ObservedGeneration: srv.Generation,
		Reason:             reason,
		Message:            msg,
	})
	if modelServerStatusChanged(origStatus, &srv.Status) {
		now := metav1.Now()
		srv.Status.LastSyncTime = &now
		_ = r.Status().Update(ctx, srv)
	}
	return ctrl.Result{RequeueAfter: defaultSyncInterval}, nil
}

func nodeInternalIP(n *corev1.Node) string {
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

func (r *ModelServerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelServer{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
