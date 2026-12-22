package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/domain"
	"github.com/kubeocto/kubeocto/internal/smoke"
)

type k8sReconcilePlan struct {
	desiredReplicas int32
	specHash        string
	attachedCache   *v1alpha1.ModelCache
	rolloutTimeout  time.Duration
	requeue         time.Duration
	smokeAuth       string
	serverCount     int
}

type k8sServerOutcome struct {
	status      v1alpha1.ServerModelStatus
	ready       bool
	loaded      bool
	starting    bool
	rolledBack  bool
	smokeStatus string
	errMsg      string
	kvPct       float64
	hasKV       bool
}

type k8sAggregateState struct {
	statuses         []v1alpha1.ServerModelStatus
	allReady         bool
	anyLoaded        bool
	anyStarting      bool
	anyRolledBack    bool
	firstSmokeStatus string
	firstErrMsg      string
	kvSum            float64
	kvCount          int
}

func (r *ModelReconciler) reconcileKubernetesModel(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	origStatus := model.Status.DeepCopy()

	if !model.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(model, modelFinalizer) {
			controllerutil.RemoveFinalizer(model, modelFinalizer)
			_ = r.Update(ctx, model)
		}
		return ctrl.Result{}, nil
	}

	if model.Spec.Kubernetes == nil {
		return r.setError(ctx, model, "InvalidSpec", "spec.kubernetes is required when targeting kubernetes ModelServers", defaultSyncInterval)
	}

	plan, res, err := r.prepareK8sReconcilePlan(ctx, model, servers)
	if err != nil || res != nil {
		if res != nil {
			return *res, err
		}
		return ctrl.Result{}, err
	}

	recordModelRevision(model, plan.specHash)

	if model.Status.RolledBackSpecHash != "" && model.Status.RolledBackSpecHash == plan.specHash && plan.desiredReplicas > 0 {
		return ctrl.Result{RequeueAfter: plan.requeue}, nil
	}

	if res, failed := r.runK8sPreFlight(ctx, model, plan); failed {
		return res, nil
	}

	agg := k8sAggregateState{allReady: true}
	desiredDeps := make(map[string]struct{}, len(servers))

	if r.resolvePlacementMode(ctx, model, servers) == v1alpha1.PlacementModeUnified {
		depName := model.Name
		desiredDeps[depName] = struct{}{}
		outcome, errRes := r.reconcileUnifiedK8sDeployment(ctx, model, servers, depName, plan)
		if errRes != nil {
			return *errRes, nil
		}
		agg.add(outcome)
	} else {
		for i := range servers {
			srv := &servers[i]
			depName := deploymentNameFor(model, srv.Name)
			desiredDeps[depName] = struct{}{}

			outcome, errRes := r.reconcileSingleK8sServer(ctx, model, srv, depName, plan)
			if errRes != nil {
				return *errRes, nil
			}
			agg.add(outcome)
		}
	}

	activeDeps := r.syncActiveDeployments(ctx, model, desiredDeps)

	svcEndpoint, svcErr := r.reconcileKubernetesService(ctx, model, activeDeps)
	if svcErr != nil {
		logger.Error(svcErr, "failed to reconcile Service for Model", "model", model.Name)
	}
	model.Status.ServiceEndpoint = svcEndpoint

	requeue := r.applyK8sModelStatus(ctx, model, servers, activeDeps, plan, &agg)

	if modelStatusChanged(origStatus, &model.Status) {
		now := metav1.Now()
		model.Status.LastSyncTime = &now
		if err := r.Status().Update(ctx, model); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (a *k8sAggregateState) add(o k8sServerOutcome) {
	a.statuses = append(a.statuses, o.status)
	if !o.ready {
		a.allReady = false
	}
	if o.loaded {
		a.anyLoaded = true
	}
	if o.starting {
		a.anyStarting = true
	}
	if o.rolledBack {
		a.anyRolledBack = true
	}
	if o.smokeStatus != "" && (a.firstSmokeStatus == "" || o.rolledBack) {
		a.firstSmokeStatus = o.smokeStatus
	}
	if o.errMsg != "" && a.firstErrMsg == "" {
		a.firstErrMsg = o.errMsg
	}
	if o.hasKV {
		a.kvSum += o.kvPct
		a.kvCount++
	}
}

func (r *ModelReconciler) prepareK8sReconcilePlan(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer) (k8sReconcilePlan, *ctrl.Result, error) {
	desiredReplicas := resolveDesiredReplicas(model)
	specHash := computeTemplateHash(model.Spec.Kubernetes.Template)
	requeue := parseSyncInterval(servers[0].Spec.SyncInterval)

	var attachedCache *v1alpha1.ModelCache
	if model.Spec.CacheRef != nil && model.Spec.CacheRef.Name != "" {
		var mc v1alpha1.ModelCache
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: model.Spec.CacheRef.Name}, &mc); err != nil {
			res, rerr := r.setError(ctx, model, "CacheNotFound", fmt.Sprintf("ModelCache %q not found: %v", model.Spec.CacheRef.Name, err), 15*time.Second)
			return k8sReconcilePlan{}, &res, rerr
		}
		attachedCache = &mc
		if b, jerr := json.Marshal(model.Spec.CacheRef); jerr == nil {
			specHash = computeTemplateHash(model.Spec.Kubernetes.Template) + "-" + hashBytes(b)[:8]
		}
	}
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		if b, jerr := json.Marshal(model.Spec.KVOffload); jerr == nil {
			specHash = specHash + "-kv" + hashBytes(b)[:6]
		}
	}

	rolloutTimeout := defaultRolloutTimeout
	if model.Spec.Kubernetes.RolloutTimeout != "" {
		if d, err := time.ParseDuration(model.Spec.Kubernetes.RolloutTimeout); err == nil && d > 0 {
			rolloutTimeout = d
		}
	}

	var smokeAuth string
	if model.Spec.SmokeTest != nil && model.Spec.SmokeTest.AuthSecretRef != nil {
		var err error
		smokeAuth, err = readSecretKey(ctx, r.Client, model.Namespace, model.Spec.SmokeTest.AuthSecretRef)
		if err != nil {
			res, rerr := r.setError(ctx, model, "SmokeAuthError", err.Error(), requeue)
			return k8sReconcilePlan{}, &res, rerr
		}
	}

	return k8sReconcilePlan{
		desiredReplicas: desiredReplicas,
		specHash:        specHash,
		attachedCache:   attachedCache,
		rolloutTimeout:  rolloutTimeout,
		requeue:         requeue,
		smokeAuth:       smokeAuth,
		serverCount:     len(servers),
	}, nil, nil
}

func resolveDesiredReplicas(model *v1alpha1.Model) int32 {
	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateLoaded
	}
	if model.Spec.Replicas != nil {
		if *model.Spec.Replicas < 0 {
			return 0
		}
		return *model.Spec.Replicas
	}
	if desiredState == v1alpha1.ModelStateUnloaded {
		return 0
	}
	return 1
}

func (r *ModelReconciler) runK8sPreFlight(ctx context.Context, model *v1alpha1.Model, plan k8sReconcilePlan) (ctrl.Result, bool) {
	if plan.desiredReplicas <= 0 || model.Annotations["kubeocto.io/skip-preflight"] == "true" || model.Status.LastGoodSpecHash == plan.specHash {
		return ctrl.Result{}, false
	}
	pf := RunPreFlight(ctx, r.Client, model)
	pfStatus := metav1.ConditionTrue
	pfReason := "PreFlightPassed"
	if !pf.Passed {
		pfStatus = metav1.ConditionFalse
		pfReason = "PreFlightFailed"
	}
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "PreFlight",
		Status:             pfStatus,
		ObservedGeneration: model.Generation,
		Reason:             pfReason,
		Message:            pf.Summary,
	})
	if !pf.Passed {
		updateRevisionOutcome(model, plan.specHash, "PreFlightFailed")
		res, _ := r.setError(ctx, model, "PreFlightFailed", pf.Summary, plan.requeue)
		return res, true
	}
	return ctrl.Result{}, false
}

func (r *ModelReconciler) resolveServerNodeIP(ctx context.Context, srv *v1alpha1.ModelServer) (string, string) {
	nodeName := ""
	if srv.Spec.Kubernetes != nil {
		nodeName = srv.Spec.Kubernetes.NodeName
	}
	nodeIP := srv.Status.Address
	if nodeIP == "" && nodeName != "" {
		var node corev1.Node
		if err := r.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err == nil {
			nodeIP = nodeInternalIP(&node)
		}
	}
	return nodeName, nodeIP
}

func (r *ModelReconciler) resolvePlacementMode(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer) v1alpha1.PlacementMode {
	if model.Spec.Kubernetes != nil {
		if model.Spec.Kubernetes.PlacementMode == v1alpha1.PlacementModePerServer {
			return v1alpha1.PlacementModePerServer
		}
		if model.Spec.Kubernetes.PlacementMode == v1alpha1.PlacementModeUnified {
			return v1alpha1.PlacementModeUnified
		}
		// Backwards-compatible fallback: explicit per-server deploymentNames stay per-server.
		if len(model.Spec.Kubernetes.DeploymentNames) > 0 {
			return v1alpha1.PlacementModePerServer
		}
	}
	// Multi-server RWO KVOffload PVCs require per-server Deployments to avoid RWO multi-attach deadlocks.
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled && len(servers) > 1 {
		return v1alpha1.PlacementModePerServer
	}
	// Zero-downtime fallback for pre-existing v0.3.x per-server Deployments.
	if len(servers) > 0 {
		legacyName := deploymentNameFor(model, servers[0].Name)
		var existing appsv1.Deployment
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: legacyName}, &existing); err == nil {
			return v1alpha1.PlacementModePerServer
		}
	}
	return v1alpha1.PlacementModeUnified
}

func resolveUnifiedReplicas(model *v1alpha1.Model, serverCount int) int32 {
	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateLoaded
	}
	if desiredState == v1alpha1.ModelStateUnloaded {
		return 0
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

func unifiedServerLabel(servers []v1alpha1.ModelServer) string {
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}
	return strings.Join(names, ",")
}

func (r *ModelReconciler) reconcileUnifiedK8sDeployment(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, depName string, plan k8sReconcilePlan) (k8sServerOutcome, *ctrl.Result) {
	logger := log.FromContext(ctx)
	unifiedPlan := plan
	unifiedPlan.desiredReplicas = resolveUnifiedReplicas(model, len(servers))

	// Include target node list in specHash so serverRefs changes update nodeAffinity.
	nodeNames := make([]string, 0, len(servers))
	for i := range servers {
		if servers[i].Spec.Kubernetes != nil && servers[i].Spec.Kubernetes.NodeName != "" {
			nodeNames = append(nodeNames, servers[i].Spec.Kubernetes.NodeName)
		}
	}
	if len(nodeNames) > 0 {
		unifiedPlan.specHash = plan.specHash + "-u" + hashBytes([]byte(strings.Join(nodeNames, ",")))[:6]
	}

	primarySrv := &servers[0]
	_, primaryIP := r.resolveServerNodeIP(ctx, primarySrv)
	srvLabel := unifiedServerLabel(servers)

	kvPVCName := ""
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		var kverr error
		kvPVCName, kverr = r.ensureKVOffloadPVC(ctx, model, primarySrv.Name)
		if kverr != nil {
			res, _ := r.setError(ctx, model, "KVOffloadPVCFailed", kverr.Error(), unifiedPlan.requeue)
			return k8sServerOutcome{}, &res
		}
	}

	var dep appsv1.Deployment
	err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: depName}, &dep)
	if apierrors.IsNotFound(err) {
		dep = r.buildNewUnifiedDeployment(model, servers, depName, unifiedPlan.desiredReplicas, unifiedPlan.specHash, unifiedPlan.attachedCache, kvPVCName)
		logger.Info("creating unified Deployment for Model", "model", model.Name, "deployment", depName, "nodes", nodeNames, "replicas", unifiedPlan.desiredReplicas)
		if err := r.Create(ctx, &dep); err != nil {
			res, _ := r.setError(ctx, model, "CreateDeploymentFailed", err.Error(), unifiedPlan.requeue)
			return k8sServerOutcome{}, &res
		}
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srvLabel, DeploymentName: depName, Address: primaryIP,
				Phase: "Starting", Ready: false, Loaded: false, Message: "Unified Deployment created",
			},
			starting: true,
		}, nil
	}
	if err != nil {
		res, _ := r.setError(ctx, model, "GetDeploymentFailed", err.Error(), unifiedPlan.requeue)
		return k8sServerOutcome{}, &res
	}

	if outcome, done, errRes := r.syncExistingUnifiedDeployment(ctx, model, servers, &dep, depName, srvLabel, primaryIP, kvPVCName, unifiedPlan); done || errRes != nil {
		return outcome, errRes
	}

	if unifiedPlan.desiredReplicas == 0 {
		return reconcileUnloadedServer(srvLabel, depName, primaryIP, &dep), nil
	}

	rolloutReady := dep.Status.ObservedGeneration >= dep.Generation &&
		dep.Status.UpdatedReplicas >= unifiedPlan.desiredReplicas &&
		dep.Status.AvailableReplicas >= unifiedPlan.desiredReplicas &&
		dep.Status.ReadyReplicas >= unifiedPlan.desiredReplicas

	if !rolloutReady {
		out := r.handlePendingRollout(ctx, model, primarySrv, &dep, depName, primaryIP, unifiedPlan)
		out.status.Server = srvLabel
		return out, nil
	}

	out := r.handleReadyDeployment(ctx, model, primarySrv, &dep, depName, primaryIP, unifiedPlan)
	out.status.Server = srvLabel
	return out, nil
}

func (r *ModelReconciler) syncExistingUnifiedDeployment(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, dep *appsv1.Deployment, depName, srvLabel, nodeIP, kvPVCName string, plan k8sReconcilePlan) (k8sServerOutcome, bool, *ctrl.Result) {
	logger := log.FromContext(ctx)
	mutated := syncDeploymentMetadata(model, dep)

	if dep.Annotations[annSpecHash] == "" {
		if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
			dep.Annotations[annLastGoodTemplate] = string(rawTpl)
		}
		dep.Annotations[annLastGoodSpecHash] = plan.specHash
		dep.Annotations[annSpecHash] = plan.specHash
		mutated = true
	} else if dep.Annotations[annRolledBackHash] == plan.specHash {
		msg := fmt.Sprintf("rolled back %s to last known good template", depName)
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srvLabel, DeploymentName: depName, Address: nodeIP,
				Phase: "RolledBack", Ready: false, Loaded: false, SmokeStatus: "Failed", Message: msg,
			},
			rolledBack:  true,
			smokeStatus: "Failed",
			errMsg:      msg,
		}, true, nil
	} else if dep.Annotations[annSpecHash] != plan.specHash {
		logger.Info("updating unified Deployment template for Model", "model", model.Name, "deployment", depName, "newHash", plan.specHash)
		dep.Spec.Template = buildUnifiedPodTemplate(model, servers, depName, dep.Spec.Selector.MatchLabels, plan.attachedCache, kvPVCName)
		dep.Annotations[annSpecHash] = plan.specHash
		dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
		delete(dep.Annotations, annSmokePassedHash)
		delete(dep.Annotations, annRolledBackHash)
		mutated = true
	}

	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != plan.desiredReplicas {
		rCopy := plan.desiredReplicas
		dep.Spec.Replicas = &rCopy
		if plan.desiredReplicas > 0 {
			dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
			delete(dep.Annotations, annSmokePassedHash)
		}
		mutated = true
	}

	if !mutated {
		return k8sServerOutcome{}, false, nil
	}
	if err := r.Update(ctx, dep); err != nil {
		res, _ := r.setError(ctx, model, "UpdateDeploymentFailed", err.Error(), plan.requeue)
		return k8sServerOutcome{}, true, &res
	}
	return k8sServerOutcome{
		status: v1alpha1.ServerModelStatus{
			Server: srvLabel, DeploymentName: depName, Address: nodeIP,
			Phase: "Starting", Ready: false, Loaded: dep.Status.AvailableReplicas > 0,
			Message: "Unified Deployment updated; waiting for rollout",
		},
		starting: true,
	}, true, nil
}

func (r *ModelReconciler) buildNewUnifiedDeployment(model *v1alpha1.Model, servers []v1alpha1.ModelServer, depName string, replicas int32, specHash string, mc *v1alpha1.ModelCache, kvPVCName string) appsv1.Deployment {
	labels := map[string]string{"app": depName, "kubeocto.io/model": model.Name}
	annotations := map[string]string{
		annManagedBy:        "kubeocto",
		annModelOwner:       model.Name,
		annSpecHash:         specHash,
		annRolloutStartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if model.Spec.Kubernetes.DeploymentMetadata != nil {
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Labels {
			labels[k] = v
		}
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Annotations {
			annotations[k] = v
		}
	}

	strategy := appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	if model.Spec.Kubernetes.Strategy != nil {
		strategy = *model.Spec.Kubernetes.Strategy.DeepCopy()
	}

	matchLabels := map[string]string{"app": depName}
	tpl := buildUnifiedPodTemplate(model, servers, depName, matchLabels, mc, kvPVCName)

	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        depName,
			Namespace:   model.Namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: strategy,
			Selector: &metav1.LabelSelector{MatchLabels: matchLabels},
			Template: tpl,
		},
	}
	_ = controllerutil.SetControllerReference(model, &dep, r.Scheme)
	return dep
}

func buildUnifiedPodTemplate(model *v1alpha1.Model, servers []v1alpha1.ModelServer, depName string, matchLabels map[string]string, mc *v1alpha1.ModelCache, kvPVCName string) corev1.PodTemplateSpec {
	tpl := *model.Spec.Kubernetes.Template.DeepCopy()
	if mc != nil && model.Spec.CacheRef != nil {
		_ = InjectCacheIntoPodSpec(&tpl.Spec, model.Spec.CacheRef, mc, len(servers))
	}
	if kvPVCName != "" && model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		InjectKVOffloadIntoPodSpec(&tpl.Spec, model.Spec.KVOffload, kvPVCName)
	}
	if model.Spec.Provenance != nil {
		applyProvenanceToPodSpec(&tpl.Spec, model.Spec.Engine, model.Spec.Provenance)
	}
	if tpl.Labels == nil {
		tpl.Labels = map[string]string{}
	}
	for k, v := range matchLabels {
		tpl.Labels[k] = v
	}
	if _, ok := tpl.Labels["app"]; !ok {
		tpl.Labels["app"] = depName
	}
	tpl.Labels["kubeocto.io/model"] = model.Name

	applyUnifiedServerScheduling(&tpl.Spec, model.Name, servers)
	return tpl
}

// applyUnifiedServerScheduling pins a PodSpec to one server (NodeSelector) or spreads it across
// multiple servers (NodeAffinity In + PodAntiAffinity on kubernetes.io/hostname).
func applyUnifiedServerScheduling(spec *corev1.PodSpec, modelName string, servers []v1alpha1.ModelServer) {
	if len(servers) == 0 {
		return
	}
	var nodeNames []string
	for i := range servers {
		if servers[i].Spec.Kubernetes != nil && servers[i].Spec.Kubernetes.NodeName != "" {
			nodeNames = append(nodeNames, servers[i].Spec.Kubernetes.NodeName)
		}
	}
	if primary := servers[0].Spec.Kubernetes; primary != nil {
		if spec.RuntimeClassName == nil && primary.RuntimeClassName != "" {
			rc := primary.RuntimeClassName
			spec.RuntimeClassName = &rc
		}
		if !spec.HostNetwork && primary.DefaultHostNetwork {
			spec.HostNetwork = true
		}
	}
	if len(nodeNames) == 1 {
		if spec.NodeSelector == nil {
			spec.NodeSelector = map[string]string{}
		}
		spec.NodeSelector["kubernetes.io/hostname"] = nodeNames[0]
		return
	}
	if len(nodeNames) > 1 {
		if spec.Affinity == nil {
			spec.Affinity = &corev1.Affinity{}
		}
		if spec.Affinity.NodeAffinity == nil {
			spec.Affinity.NodeAffinity = &corev1.NodeAffinity{}
		}
		spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{
				{
					MatchExpressions: []corev1.NodeSelectorRequirement{
						{
							Key:      "kubernetes.io/hostname",
							Operator: corev1.NodeSelectorOpIn,
							Values:   nodeNames,
						},
					},
				},
			},
		}
		if spec.Affinity.PodAntiAffinity == nil {
			spec.Affinity.PodAntiAffinity = &corev1.PodAntiAffinity{}
		}
		spec.Affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution = append(
			spec.Affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution,
			corev1.WeightedPodAffinityTerm{
				Weight: 100,
				PodAffinityTerm: corev1.PodAffinityTerm{
					TopologyKey: "kubernetes.io/hostname",
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"kubeocto.io/model": modelName},
					},
				},
			},
		)
	}
}

func (r *ModelReconciler) reconcileSingleK8sServer(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, depName string, plan k8sReconcilePlan) (k8sServerOutcome, *ctrl.Result) {
	logger := log.FromContext(ctx)
	nodeName, nodeIP := r.resolveServerNodeIP(ctx, srv)

	kvPVCName := ""
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		var kverr error
		kvPVCName, kverr = r.ensureKVOffloadPVC(ctx, model, srv.Name)
		if kverr != nil {
			res, _ := r.setError(ctx, model, "KVOffloadPVCFailed", kverr.Error(), plan.requeue)
			return k8sServerOutcome{}, &res
		}
	}

	var dep appsv1.Deployment
	err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: depName}, &dep)
	if apierrors.IsNotFound(err) {
		dep = r.buildNewDeployment(model, srv, depName, plan.desiredReplicas, plan.specHash, plan.attachedCache, plan.serverCount, kvPVCName)
		logger.Info("creating Deployment for Model", "model", model.Name, "deployment", depName, "node", nodeName)
		if err := r.Create(ctx, &dep); err != nil {
			res, _ := r.setError(ctx, model, "CreateDeploymentFailed", err.Error(), plan.requeue)
			return k8sServerOutcome{}, &res
		}
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srv.Name, DeploymentName: depName, Address: nodeIP,
				Phase: "Starting", Ready: false, Loaded: false, Message: "Deployment created",
			},
			starting: true,
		}, nil
	}
	if err != nil {
		res, _ := r.setError(ctx, model, "GetDeploymentFailed", err.Error(), plan.requeue)
		return k8sServerOutcome{}, &res
	}

	if outcome, done, errRes := r.syncExistingDeployment(ctx, model, srv, &dep, depName, nodeIP, kvPVCName, plan); done || errRes != nil {
		return outcome, errRes
	}

	if plan.desiredReplicas == 0 {
		return reconcileUnloadedServer(srv.Name, depName, nodeIP, &dep), nil
	}

	rolloutReady := dep.Status.ObservedGeneration >= dep.Generation &&
		dep.Status.UpdatedReplicas >= plan.desiredReplicas &&
		dep.Status.AvailableReplicas >= plan.desiredReplicas &&
		dep.Status.ReadyReplicas >= plan.desiredReplicas

	if !rolloutReady {
		return r.handlePendingRollout(ctx, model, srv, &dep, depName, nodeIP, plan), nil
	}

	return r.handleReadyDeployment(ctx, model, srv, &dep, depName, nodeIP, plan), nil
}

func (r *ModelReconciler) syncExistingDeployment(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, dep *appsv1.Deployment, depName, nodeIP, kvPVCName string, plan k8sReconcilePlan) (k8sServerOutcome, bool, *ctrl.Result) {
	logger := log.FromContext(ctx)
	mutated := syncDeploymentMetadata(model, dep)

	if dep.Annotations[annSpecHash] == "" {
		if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
			dep.Annotations[annLastGoodTemplate] = string(rawTpl)
		}
		dep.Annotations[annLastGoodSpecHash] = plan.specHash
		dep.Annotations[annSpecHash] = plan.specHash
		mutated = true
	} else if dep.Annotations[annRolledBackHash] == plan.specHash {
		msg := fmt.Sprintf("rolled back %s to last known good template", depName)
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srv.Name, DeploymentName: depName, Address: nodeIP,
				Phase: "RolledBack", Ready: false, Loaded: false, SmokeStatus: "Failed", Message: msg,
			},
			rolledBack:  true,
			smokeStatus: "Failed",
			errMsg:      msg,
		}, true, nil
	} else if dep.Annotations[annSpecHash] != plan.specHash {
		logger.Info("updating Deployment template for Model", "model", model.Name, "deployment", depName, "newHash", plan.specHash)
		dep.Spec.Template = buildPodTemplate(model, srv, depName, dep.Spec.Selector.MatchLabels, plan.attachedCache, plan.serverCount, kvPVCName)
		dep.Annotations[annSpecHash] = plan.specHash
		dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
		delete(dep.Annotations, annSmokePassedHash)
		delete(dep.Annotations, annRolledBackHash)
		mutated = true
	}

	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != plan.desiredReplicas {
		rCopy := plan.desiredReplicas
		dep.Spec.Replicas = &rCopy
		if plan.desiredReplicas > 0 {
			dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
			delete(dep.Annotations, annSmokePassedHash)
		}
		mutated = true
	}

	if !mutated {
		return k8sServerOutcome{}, false, nil
	}
	if err := r.Update(ctx, dep); err != nil {
		res, _ := r.setError(ctx, model, "UpdateDeploymentFailed", err.Error(), plan.requeue)
		return k8sServerOutcome{}, true, &res
	}
	return k8sServerOutcome{
		status: v1alpha1.ServerModelStatus{
			Server: srv.Name, DeploymentName: depName, Address: nodeIP,
			Phase: "Starting", Ready: false, Loaded: dep.Status.AvailableReplicas > 0,
			Message: "Deployment updated; waiting for rollout",
		},
		starting: true,
	}, true, nil
}

func syncDeploymentMetadata(model *v1alpha1.Model, dep *appsv1.Deployment) bool {
	mutated := false
	if dep.Annotations == nil {
		dep.Annotations = map[string]string{}
	}
	if dep.Labels == nil {
		dep.Labels = map[string]string{}
	}
	if model.Spec.Kubernetes.DeploymentMetadata != nil {
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Labels {
			if dep.Labels[k] != v {
				dep.Labels[k] = v
				mutated = true
			}
		}
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Annotations {
			if dep.Annotations[k] != v {
				dep.Annotations[k] = v
				mutated = true
			}
		}
	}
	if dep.Annotations[annManagedBy] != "kubeocto" {
		dep.Annotations[annManagedBy] = "kubeocto"
		dep.Annotations[annModelOwner] = model.Name
		mutated = true
	}
	return mutated
}

func reconcileUnloadedServer(serverName, depName, nodeIP string, dep *appsv1.Deployment) k8sServerOutcome {
	unloaded := dep.Status.Replicas == 0 && dep.Status.AvailableReplicas == 0
	st := v1alpha1.ServerModelStatus{
		Server: serverName, DeploymentName: depName, Address: nodeIP,
		Phase: "Unloaded", Ready: unloaded, Loaded: dep.Status.AvailableReplicas > 0,
		Message: "scaled to 0 replicas",
	}
	if !unloaded {
		st.Phase = "Unloading"
		st.Message = "waiting for pods to terminate"
	}
	return k8sServerOutcome{status: st, ready: unloaded, starting: !unloaded}
}

func (r *ModelReconciler) handlePendingRollout(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, dep *appsv1.Deployment, depName, nodeIP string, plan k8sReconcilePlan) k8sServerOutcome {
	warnReason, warnMsg, warnFirstSeen := InspectPodWarnings(ctx, r.Client, model.Namespace, depName)
	shouldFailFast := isMountFailFastTriggered(model, dep, warnReason, warnFirstSeen)
	rolloutTimedOut := isRolloutTimedOut(dep, plan.rolloutTimeout)
	alreadyKnownGood := plan.specHash != "" && (dep.Annotations[annLastGoodSpecHash] == plan.specHash || model.Status.LastGoodSpecHash == plan.specHash)

	if !alreadyKnownGood && (shouldFailFast || rolloutTimedOut) && r.shouldRollback(model, dep) {
		if rbErr := r.rollbackDeployment(ctx, dep, plan.specHash); rbErr == nil {
			msg := fmt.Sprintf("rollout timed out after %s; rolled back %s", plan.rolloutTimeout, depName)
			if shouldFailFast {
				msg = fmt.Sprintf("fast rollback on %s (%s)", depName, warnMsg)
			}
			return k8sServerOutcome{
				status: v1alpha1.ServerModelStatus{
					Server: srv.Name, DeploymentName: depName, Address: nodeIP,
					Phase: "RolledBack", Ready: false, Loaded: false, SmokeStatus: "Failed", Message: msg,
				},
				rolledBack:  true,
				smokeStatus: "Failed",
				errMsg:      msg,
			}
		}
	}

	startMsg := fmt.Sprintf("waiting for rollout (%d/%d ready)", dep.Status.ReadyReplicas, plan.desiredReplicas)
	if warnMsg != "" {
		startMsg = warnMsg
		meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
			Type:               "PodWarning",
			Status:             metav1.ConditionTrue,
			ObservedGeneration: model.Generation,
			Reason:             warnReason,
			Message:            warnMsg,
		})
	}
	return k8sServerOutcome{
		status: v1alpha1.ServerModelStatus{
			Server: srv.Name, DeploymentName: depName, Address: nodeIP,
			Phase: "Starting", Ready: false, Loaded: false, Message: startMsg,
		},
		starting: true,
	}
}

func isMountFailFastTriggered(model *v1alpha1.Model, dep *appsv1.Deployment, warnReason string, warnFirstSeen time.Time) bool {
	failFastMount := true
	if model.Spec.Kubernetes.FailFastOnMountError != nil {
		failFastMount = *model.Spec.Kubernetes.FailFastOnMountError
	}
	if !failFastMount || (warnReason != "FailedMount" && warnReason != "FailedAttachVolume") {
		return false
	}
	if !warnFirstSeen.IsZero() && time.Since(warnFirstSeen) > 30*time.Second {
		return true
	}
	return isRolloutTimedOut(dep, 30*time.Second)
}

func isRolloutTimedOut(dep *appsv1.Deployment, limit time.Duration) bool {
	startedStr := dep.Annotations[annRolloutStartedAt]
	if startedStr == "" {
		return false
	}
	startedAt, err := time.Parse(time.RFC3339, startedStr)
	return err == nil && time.Since(startedAt) > limit
}

func (r *ModelReconciler) handleReadyDeployment(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer, dep *appsv1.Deployment, depName, nodeIP string, plan k8sReconcilePlan) k8sServerOutcome {
	if _, hasStarted := dep.Annotations[annRolloutStartedAt]; hasStarted {
		delete(dep.Annotations, annRolloutStartedAt)
		_ = r.Update(ctx, dep)
	}

	smokeStatus, errMsg, rolledBack := r.evaluateDeploymentSmoke(ctx, model, dep, depName, nodeIP, plan)
	if rolledBack {
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srv.Name, DeploymentName: depName, Address: nodeIP,
				Phase: "RolledBack", Ready: false, Loaded: false, SmokeStatus: "Failed", Message: errMsg,
			},
			rolledBack:  true,
			smokeStatus: "Failed",
			errMsg:      errMsg,
		}
	}
	if smokeStatus == "Failed" {
		return k8sServerOutcome{
			status: v1alpha1.ServerModelStatus{
				Server: srv.Name, DeploymentName: depName, Address: nodeIP,
				Phase: "Error", Ready: false, Loaded: true, SmokeStatus: "Failed", Message: errMsg,
			},
			smokeStatus: "Failed",
			errMsg:      errMsg,
		}
	}

	outcome := k8sServerOutcome{
		status: v1alpha1.ServerModelStatus{
			Server: srv.Name, DeploymentName: depName, Address: nodeIP,
			Phase: "Loaded", Ready: true, Loaded: true, SmokeStatus: smokeStatus, Message: "Deployment ready",
		},
		ready:       true,
		loaded:      true,
		smokeStatus: smokeStatus,
	}
	if model.Spec.Engine == "vllm" && nodeIP != "" {
		if port := resolveModelPort(model, dep); port > 0 {
			if pct, ok := scrapeVLLMKVCacheUsage(ctx, fmt.Sprintf("http://%s:%d/metrics", nodeIP, port)); ok {
				outcome.kvPct = pct
				outcome.hasKV = true
			}
		}
	}
	return outcome
}

func (r *ModelReconciler) evaluateDeploymentSmoke(ctx context.Context, model *v1alpha1.Model, dep *appsv1.Deployment, depName, nodeIP string, plan k8sReconcilePlan) (string, string, bool) {
	logger := log.FromContext(ctx)
	if model.Spec.SmokeTest == nil {
		if dep.Annotations[annLastGoodSpecHash] != plan.specHash {
			r.recordLastGoodTemplate(ctx, dep, plan.specHash, false)
		}
		return "Skipped", "", false
	}
	if dep.Annotations[annSmokePassedHash] == plan.specHash {
		return "Passed", "", false
	}
	port := resolveModelPort(model, dep)
	if nodeIP == "" || port == 0 {
		return "Failed", fmt.Sprintf("cannot run smoke test for %s: nodeIP=%q port=%d", depName, nodeIP, port), false
	}
	baseURL := fmt.Sprintf("http://%s:%d", nodeIP, port)
	logger.Info("running smoke test", "model", model.Name, "deployment", depName, "url", baseURL, "type", model.Spec.SmokeTest.Type)
	if sErr := smoke.Run(ctx, baseURL, model.Spec.ModelID, plan.smokeAuth, model.Spec.SmokeTest); sErr != nil {
		if r.shouldRollback(model, dep) {
			logger.Error(sErr, "smoke test failed; rolling back Deployment", "deployment", depName)
			if rbErr := r.rollbackDeployment(ctx, dep, plan.specHash); rbErr == nil {
				return "Failed", fmt.Sprintf("smoke test failed (%v); rolled back %s", sErr, depName), true
			}
		}
		return "Failed", fmt.Sprintf("smoke test failed on %s: %v", depName, sErr), false
	}
	r.recordLastGoodTemplate(ctx, dep, plan.specHash, true)
	return "Passed", "", false
}

func (r *ModelReconciler) recordLastGoodTemplate(ctx context.Context, dep *appsv1.Deployment, specHash string, markSmokePassed bool) {
	if markSmokePassed {
		dep.Annotations[annSmokePassedHash] = specHash
	}
	if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
		dep.Annotations[annLastGoodTemplate] = string(rawTpl)
		dep.Annotations[annLastGoodSpecHash] = specHash
	}
	_ = r.Update(ctx, dep)
}

func (r *ModelReconciler) syncActiveDeployments(ctx context.Context, model *v1alpha1.Model, desiredDeps map[string]struct{}) []appsv1.Deployment {
	logger := log.FromContext(ctx)
	var depList appsv1.DeploymentList
	var activeDeps []appsv1.Deployment
	if err := r.List(ctx, &depList, client.InNamespace(model.Namespace)); err != nil {
		return activeDeps
	}
	for i := range depList.Items {
		d := &depList.Items[i]
		if _, keep := desiredDeps[d.Name]; keep {
			activeDeps = append(activeDeps, *d)
			continue
		}
		if d.Annotations[annManagedBy] == "kubeocto" && d.Annotations[annModelOwner] == model.Name {
			logger.Info("deleting orphaned Deployment after serverRef removal", "model", model.Name, "deployment", d.Name)
			_ = r.Delete(ctx, d)
		}
	}
	return activeDeps
}

func (r *ModelReconciler) applyK8sModelStatus(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer, activeDeps []appsv1.Deployment, plan k8sReconcilePlan, agg *k8sAggregateState) time.Duration {
	requeue := plan.requeue
	model.Status.Servers = agg.statuses
	serverNames := make([]string, 0, len(servers))
	for _, s := range servers {
		serverNames = append(serverNames, s.Name)
	}
	model.Status.ServerList = strings.Join(serverNames, ",")
	if mem := formatPodTemplateMemory(model.Spec.Kubernetes.Template, len(servers)); mem != "" {
		model.Status.Size = mem
	}
	if agg.kvCount > 0 {
		model.Status.KVCacheUsage = fmt.Sprintf("%.1f%%", (agg.kvSum/float64(agg.kvCount))*100)
	} else {
		model.Status.KVCacheUsage = ""
	}
	var readyReplicasTotal int32
	for i := range activeDeps {
		readyReplicasTotal += activeDeps[i].Status.ReadyReplicas
	}
	model.Status.Replicas = readyReplicasTotal
	model.Status.Selector = "kubeocto.io/model=" + model.Name
	model.Status.ObservedSpecHash = plan.specHash
	model.Status.SmokeStatus = agg.firstSmokeStatus
	model.Status.Loaded = agg.anyLoaded
	model.Status.Ready = agg.allReady

	switch {
	case agg.anyRolledBack:
		model.Status.Phase = "RolledBack"
		model.Status.RolledBackSpecHash = plan.specHash
		model.Status.Message = agg.firstErrMsg
		updateRevisionOutcome(model, plan.specHash, "RolledBack")
	case agg.firstErrMsg != "":
		model.Status.Phase = "Error"
		model.Status.Message = agg.firstErrMsg
		updateRevisionOutcome(model, plan.specHash, "Error")
	case plan.desiredReplicas == 0 && agg.allReady:
		model.Status.Phase = "Unloaded"
		model.Status.Message = "all Deployments scaled to 0"
		updateRevisionOutcome(model, plan.specHash, "Unloaded")
	case agg.anyStarting:
		model.Status.Phase = "Starting"
		model.Status.Message = startingSummaryMessage(agg.statuses)
		requeue = 10 * time.Second
	default:
		requeue = r.finalizeLoadedK8sStatus(ctx, model, activeDeps, len(servers), len(agg.statuses), plan.specHash, requeue)
	}

	condStatus := metav1.ConditionFalse
	if model.Status.Ready {
		condStatus = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		ObservedGeneration: model.Generation,
		Reason:             model.Status.Phase,
		Message:            model.Status.Message,
	})
	return requeue
}

func startingSummaryMessage(statuses []v1alpha1.ServerModelStatus) string {
	for _, st := range statuses {
		if st.Phase == "Starting" && st.Message != "" && !strings.HasPrefix(st.Message, "waiting for rollout") {
			return st.Message
		}
	}
	return "waiting for Deployment rollout"
}

func (r *ModelReconciler) finalizeLoadedK8sStatus(ctx context.Context, model *v1alpha1.Model, activeDeps []appsv1.Deployment, serverCount, statusCount int, specHash string, requeue time.Duration) time.Duration {
	model.Status.Phase = "Loaded"
	model.Status.LastGoodSpecHash = specHash
	model.Status.RolledBackSpecHash = ""
	model.Status.Message = fmt.Sprintf("ready on %d/%d server(s)", statusCount, serverCount)
	updateRevisionOutcome(model, specHash, "Ready")
	qualRequeue, qualRollback, qualMsg := r.reconcileQualification(ctx, model, specHash)
	if qualRequeue > 0 {
		return qualRequeue
	}
	if !qualRollback {
		return requeue
	}
	rolledCount := 0
	for i := range activeDeps {
		if activeDeps[i].Annotations[annLastGoodTemplate] != "" {
			if rbErr := r.rollbackDeployment(ctx, &activeDeps[i], specHash); rbErr == nil {
				rolledCount++
			}
		}
	}
	model.Status.Phase = "RolledBack"
	model.Status.Ready = false
	model.Status.RolledBackSpecHash = specHash
	model.Status.Message = fmt.Sprintf("qualification failed (%s); rolled back %d deployment(s)", qualMsg, rolledCount)
	return 10 * time.Second
}

func (r *ModelReconciler) shouldRollback(model *v1alpha1.Model, dep *appsv1.Deployment) bool {
	if dep.Annotations[annLastGoodTemplate] == "" {
		return false
	}
	if model.Spec.SmokeTest != nil && model.Spec.SmokeTest.RollbackOnFailure != nil {
		return *model.Spec.SmokeTest.RollbackOnFailure
	}
	return true
}

func (r *ModelReconciler) rollbackDeployment(ctx context.Context, dep *appsv1.Deployment, brokenSpecHash string) error {
	var prev corev1.PodTemplateSpec
	if err := json.Unmarshal([]byte(dep.Annotations[annLastGoodTemplate]), &prev); err != nil {
		return err
	}
	dep.Spec.Template = prev
	if lastHash := dep.Annotations[annLastGoodSpecHash]; lastHash != "" {
		dep.Annotations[annSpecHash] = lastHash
	}
	if brokenSpecHash != "" {
		dep.Annotations[annRolledBackHash] = brokenSpecHash
	}
	delete(dep.Annotations, annRolloutStartedAt)
	return r.Update(ctx, dep)
}

func (r *ModelReconciler) ensureKVOffloadPVC(ctx context.Context, model *v1alpha1.Model, serverName string) (string, error) {
	kv := model.Spec.KVOffload
	if kv == nil || !kv.Enabled {
		return "", nil
	}
	pvcName := fmt.Sprintf("%s-kv-%s", model.Name, serverName)
	if len(pvcName) > 63 {
		pvcName = strings.TrimRight(pvcName[:63], "-")
	}
	var existing corev1.PersistentVolumeClaim
	if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: pvcName}, &existing); err == nil {
		return existing.Name, nil
	} else if !apierrors.IsNotFound(err) {
		return "", err
	}
	sizeStr := strings.TrimSpace(kv.Size)
	if sizeStr == "" {
		sizeStr = "100Gi"
	}
	qty, err := resource.ParseQuantity(sizeStr)
	if err != nil {
		return "", fmt.Errorf("invalid kvOffload.size %q: %w", sizeStr, err)
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: model.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/model":            model.Name,
				"kubeocto.io/kv-offload":       "true",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: qty,
				},
			},
		},
	}
	if sc := strings.TrimSpace(kv.StorageClassName); sc != "" {
		pvc.Spec.StorageClassName = &sc
	}
	_ = controllerutil.SetControllerReference(model, pvc, r.Scheme)
	if err := r.Create(ctx, pvc); err != nil {
		return "", err
	}
	return pvc.Name, nil
}

func (r *ModelReconciler) buildNewDeployment(model *v1alpha1.Model, srv *v1alpha1.ModelServer, depName string, replicas int32, specHash string, mc *v1alpha1.ModelCache, serverCount int, kvPVCName string) appsv1.Deployment {
	labels := map[string]string{"app": depName}
	annotations := map[string]string{
		annManagedBy:        "kubeocto",
		annModelOwner:       model.Name,
		annSpecHash:         specHash,
		annRolloutStartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if model.Spec.Kubernetes.DeploymentMetadata != nil {
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Labels {
			labels[k] = v
		}
		for k, v := range model.Spec.Kubernetes.DeploymentMetadata.Annotations {
			annotations[k] = v
		}
	}

	strategy := appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	if model.Spec.Kubernetes.Strategy != nil {
		strategy = *model.Spec.Kubernetes.Strategy.DeepCopy()
	}

	matchLabels := map[string]string{"app": depName}
	tpl := buildPodTemplate(model, srv, depName, matchLabels, mc, serverCount, kvPVCName)

	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        depName,
			Namespace:   model.Namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: strategy,
			Selector: &metav1.LabelSelector{MatchLabels: matchLabels},
			Template: tpl,
		},
	}
	_ = controllerutil.SetControllerReference(model, &dep, r.Scheme)
	return dep
}

func buildPodTemplate(model *v1alpha1.Model, srv *v1alpha1.ModelServer, depName string, matchLabels map[string]string, mc *v1alpha1.ModelCache, serverCount int, kvPVCName string) corev1.PodTemplateSpec {
	tpl := *model.Spec.Kubernetes.Template.DeepCopy()
	if mc != nil && model.Spec.CacheRef != nil {
		_ = InjectCacheIntoPodSpec(&tpl.Spec, model.Spec.CacheRef, mc, serverCount)
	}
	if kvPVCName != "" && model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		InjectKVOffloadIntoPodSpec(&tpl.Spec, model.Spec.KVOffload, kvPVCName)
	}
	if model.Spec.Provenance != nil {
		applyProvenanceToPodSpec(&tpl.Spec, model.Spec.Engine, model.Spec.Provenance)
	}
	if tpl.Labels == nil {
		tpl.Labels = map[string]string{}
	}
	for k, v := range matchLabels {
		tpl.Labels[k] = v
	}
	if _, ok := tpl.Labels["app"]; !ok {
		tpl.Labels["app"] = depName
	}
	tpl.Labels["kubeocto.io/model"] = model.Name
	if srv.Spec.Kubernetes != nil {
		if tpl.Spec.NodeSelector == nil {
			tpl.Spec.NodeSelector = map[string]string{}
		}
		tpl.Spec.NodeSelector["kubernetes.io/hostname"] = srv.Spec.Kubernetes.NodeName
		if tpl.Spec.RuntimeClassName == nil && srv.Spec.Kubernetes.RuntimeClassName != "" {
			rc := srv.Spec.Kubernetes.RuntimeClassName
			tpl.Spec.RuntimeClassName = &rc
		}
		if !tpl.Spec.HostNetwork && srv.Spec.Kubernetes.DefaultHostNetwork {
			tpl.Spec.HostNetwork = true
		}
	}
	return tpl
}

// applyProvenanceToPodSpec delegates to domain.ApplyProvenanceToPodSpec.
func applyProvenanceToPodSpec(spec *corev1.PodSpec, engine string, prov *v1alpha1.ModelProvenance) {
	domain.ApplyProvenanceToPodSpec(spec, engine, prov)
}

func deploymentNameFor(model *v1alpha1.Model, serverName string) string {
	if model.Spec.Kubernetes != nil && model.Spec.Kubernetes.DeploymentNames != nil {
		if override, ok := model.Spec.Kubernetes.DeploymentNames[serverName]; ok && override != "" {
			return override
		}
	}
	return fmt.Sprintf("%s-%s", model.Name, serverName)
}

func resolveModelPort(model *v1alpha1.Model, dep *appsv1.Deployment) int32 {
	if model.Spec.Port > 0 {
		return model.Spec.Port
	}
	for _, c := range dep.Spec.Template.Spec.Containers {
		for _, p := range c.Ports {
			if p.ContainerPort > 0 {
				return p.ContainerPort
			}
		}
	}
	return 0
}

func computeTemplateHash(tpl corev1.PodTemplateSpec) string {
	b, _ := json.Marshal(tpl)
	return hashBytes(b)[:12]
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// scrapeVLLMKVCacheUsage performs a best-effort scrape of vllm:kv_cache_usage_perc from /metrics.
func scrapeVLLMKVCacheUsage(ctx context.Context, metricsURL string) (float64, bool) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, metricsURL, nil)
	if err != nil {
		return 0, false
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "vllm:kv_cache_usage_perc") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, pErr := strconv.ParseFloat(fields[len(fields)-1], 64); pErr == nil {
					return v, true
				}
			}
		}
	}
	return 0, false
}

func formatPodTemplateMemory(tpl corev1.PodTemplateSpec, serverCount int) string {
	var totalBytes int64
	for _, c := range tpl.Spec.Containers {
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok && q.Value() > 0 {
			totalBytes += q.Value()
		} else if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok && q.Value() > 0 {
			totalBytes += q.Value()
		}
	}
	if totalBytes == 0 {
		return ""
	}
	var base string
	if totalBytes >= 1024*1024*1024 {
		gb := float64(totalBytes) / (1024 * 1024 * 1024)
		if gb == math.Trunc(gb) {
			base = fmt.Sprintf("%.0f GiB", gb)
		} else {
			base = fmt.Sprintf("%.1f GiB", gb)
		}
	} else {
		base = fmt.Sprintf("%.0f MiB", float64(totalBytes)/(1024*1024))
	}
	if serverCount > 1 {
		return fmt.Sprintf("%s x%d", base, serverCount)
	}
	return base
}

func (r *ModelReconciler) reconcileKubernetesService(ctx context.Context, model *v1alpha1.Model, activeDeps []appsv1.Deployment) (string, error) {
	if model.Spec.Service == nil || !model.Spec.Service.Enabled {
		r.cleanupManagedServices(ctx, model, "")
		return "", nil
	}

	svcName := model.Spec.Service.Name
	if svcName == "" {
		svcName = strings.ReplaceAll(model.Name, ".", "-")
	}
	svcType := model.Spec.Service.Type
	if svcType == "" {
		svcType = corev1.ServiceTypeClusterIP
	}
	port, targetPort := resolveServicePorts(model, activeDeps)
	selector := selectServicePodSelector(model, activeDeps)

	desiredAnns := map[string]string{
		annManagedBy:  "kubeocto",
		annModelOwner: model.Name,
	}
	for k, v := range model.Spec.Service.Annotations {
		desiredAnns[k] = v
	}
	desiredPorts := []corev1.ServicePort{{
		Name:       "http",
		Protocol:   corev1.ProtocolTCP,
		Port:       port,
		TargetPort: intstr.FromInt32(targetPort),
	}}

	var existing corev1.Service
	err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: svcName}, &existing)
	if apierrors.IsNotFound(err) {
		svc := corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:        svcName,
				Namespace:   model.Namespace,
				Labels:      map[string]string{"kubeocto.io/model": model.Name},
				Annotations: desiredAnns,
			},
			Spec: corev1.ServiceSpec{Type: svcType, Selector: selector, Ports: desiredPorts},
		}
		_ = controllerutil.SetControllerReference(model, &svc, r.Scheme)
		if err := r.Create(ctx, &svc); err != nil {
			return "", err
		}
		r.cleanupManagedServices(ctx, model, svcName)
		return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, model.Namespace, port), nil
	}
	if err != nil {
		return "", err
	}

	if err := r.updateManagedService(ctx, model, &existing, svcType, selector, desiredPorts, desiredAnns, port, targetPort); err != nil {
		return "", err
	}
	r.cleanupManagedServices(ctx, model, svcName)
	if selector["kubeocto.io/model"] == model.Name {
		r.ensureAdoptedPodLabels(ctx, model, activeDeps)
	}
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, model.Namespace, port), nil
}

func (r *ModelReconciler) cleanupManagedServices(ctx context.Context, model *v1alpha1.Model, keepName string) {
	logger := log.FromContext(ctx)
	var svcList corev1.ServiceList
	if err := r.List(ctx, &svcList, client.InNamespace(model.Namespace)); err != nil {
		return
	}
	for i := range svcList.Items {
		s := &svcList.Items[i]
		if s.Annotations[annManagedBy] == "kubeocto" && s.Annotations[annModelOwner] == model.Name && s.Name != keepName {
			logger.Info("deleting managed Service for Model", "model", model.Name, "service", s.Name)
			_ = r.Delete(ctx, s)
		}
	}
}

func resolveServicePorts(model *v1alpha1.Model, activeDeps []appsv1.Deployment) (int32, int32) {
	port := model.Spec.Service.Port
	if port <= 0 {
		port = model.Spec.Port
	}
	if port <= 0 && len(activeDeps) > 0 {
		port = resolveModelPort(model, &activeDeps[0])
	}
	if port <= 0 {
		port = 8000
	}
	targetPort := model.Spec.Service.TargetPort
	if targetPort <= 0 {
		if model.Spec.Port > 0 {
			targetPort = model.Spec.Port
		} else {
			targetPort = port
		}
	}
	return port, targetPort
}

func selectServicePodSelector(model *v1alpha1.Model, activeDeps []appsv1.Deployment) map[string]string {
	selector := map[string]string{"kubeocto.io/model": model.Name}
	if len(activeDeps) == 0 || allDeploymentsHaveModelLabel(activeDeps, model.Name) {
		return selector
	}
	if len(activeDeps) == 1 && activeDeps[0].Spec.Selector != nil && len(activeDeps[0].Spec.Selector.MatchLabels) > 0 {
		adopted := make(map[string]string, len(activeDeps[0].Spec.Selector.MatchLabels))
		for k, v := range activeDeps[0].Spec.Selector.MatchLabels {
			adopted[k] = v
		}
		return adopted
	}
	if common := commonAdoptedPodLabels(activeDeps); len(common) > 0 {
		return common
	}
	return selector
}

func allDeploymentsHaveModelLabel(deps []appsv1.Deployment, modelName string) bool {
	for _, d := range deps {
		if d.Spec.Template.Labels["kubeocto.io/model"] != modelName {
			return false
		}
	}
	return true
}

func commonAdoptedPodLabels(deps []appsv1.Deployment) map[string]string {
	common := map[string]string{}
	for k, v := range deps[0].Spec.Template.Labels {
		if k == "app" || k == "pod-template-hash" {
			continue
		}
		common[k] = v
	}
	for _, d := range deps[1:] {
		for k, v := range common {
			if d.Spec.Template.Labels[k] != v {
				delete(common, k)
			}
		}
	}
	return common
}

func (r *ModelReconciler) updateManagedService(ctx context.Context, model *v1alpha1.Model, existing *corev1.Service, svcType corev1.ServiceType, selector map[string]string, desiredPorts []corev1.ServicePort, desiredAnns map[string]string, port, targetPort int32) error {
	if existing.Annotations[annManagedBy] != "kubeocto" || existing.Annotations[annModelOwner] != model.Name {
		return nil
	}
	mutated := false
	if existing.Spec.Type != svcType {
		existing.Spec.Type = svcType
		mutated = true
	}
	if !reflect.DeepEqual(existing.Spec.Selector, selector) {
		existing.Spec.Selector = selector
		mutated = true
	}
	if len(existing.Spec.Ports) != 1 || existing.Spec.Ports[0].Port != port || existing.Spec.Ports[0].TargetPort != intstr.FromInt32(targetPort) {
		existing.Spec.Ports = desiredPorts
		mutated = true
	}
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	for k, v := range desiredAnns {
		if existing.Annotations[k] != v {
			existing.Annotations[k] = v
			mutated = true
		}
	}
	if !mutated {
		return nil
	}
	return r.Update(ctx, existing)
}

func (r *ModelReconciler) ensureAdoptedPodLabels(ctx context.Context, model *v1alpha1.Model, activeDeps []appsv1.Deployment) {
	for _, d := range activeDeps {
		if d.Spec.Selector == nil {
			continue
		}
		sel, sErr := metav1.LabelSelectorAsSelector(d.Spec.Selector)
		if sErr != nil {
			continue
		}
		var pods corev1.PodList
		if err := r.List(ctx, &pods, client.InNamespace(model.Namespace), client.MatchingLabelsSelector{Selector: sel}); err != nil {
			continue
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Labels["kubeocto.io/model"] == model.Name {
				continue
			}
			patch := client.MergeFrom(p.DeepCopy())
			if p.Labels == nil {
				p.Labels = map[string]string{}
			}
			p.Labels["kubeocto.io/model"] = model.Name
			_ = r.Patch(ctx, p, patch)
		}
	}
}
