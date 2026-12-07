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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/omlx"
	"github.com/kubeocto/kubeocto/internal/smoke"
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
		return r.reconcileKubernetesModel(ctx, &model, servers)
	default:
		logger.Info("unsupported server type", "type", serverType)
		return r.setError(ctx, &model, "UnsupportedServerType", fmt.Sprintf("unsupported server type %q", serverType), defaultSyncInterval)
	}
}

// ============================================================================
// Kubernetes (vLLM / NIM / Container) Driver
// ============================================================================

func (r *ModelReconciler) reconcileKubernetesModel(ctx context.Context, model *v1alpha1.Model, servers []v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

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

	desiredState := model.Spec.State
	if desiredState == "" {
		desiredState = v1alpha1.ModelStateLoaded
	}
	var desiredReplicas int32 = 1
	if model.Spec.Replicas != nil {
		desiredReplicas = *model.Spec.Replicas
		if desiredReplicas < 0 {
			desiredReplicas = 0
		}
	} else if desiredState == v1alpha1.ModelStateUnloaded {
		desiredReplicas = 0
	}

	specHash := computeTemplateHash(model.Spec.Kubernetes.Template)
	var attachedCache *v1alpha1.ModelCache
	if model.Spec.CacheRef != nil && model.Spec.CacheRef.Name != "" {
		var mc v1alpha1.ModelCache
		if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: model.Spec.CacheRef.Name}, &mc); err != nil {
			return r.setError(ctx, model, "CacheNotFound", fmt.Sprintf("ModelCache %q not found: %v", model.Spec.CacheRef.Name, err), 15*time.Second)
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
	requeue := parseSyncInterval(servers[0].Spec.SyncInterval)

	// Record spec revision snapshot for history & one-click manual rollback.
	recordModelRevision(model, specHash)

	// If this exact broken specHash was already rolled back, stay in RolledBack until user edits spec.
	if model.Status.RolledBackSpecHash != "" && model.Status.RolledBackSpecHash == specHash && desiredReplicas > 0 {
		return ctrl.Result{RequeueAfter: requeue}, nil
	}

	// Pre-flight validation for new or changing rollouts (opt-out via kubeocto.io/skip-preflight="true").
	if desiredReplicas > 0 && model.Annotations["kubeocto.io/skip-preflight"] != "true" && model.Status.LastGoodSpecHash != specHash {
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
			updateRevisionOutcome(model, specHash, "PreFlightFailed")
			return r.setError(ctx, model, "PreFlightFailed", pf.Summary, requeue)
		}
	}

	var smokeAuth string
	if model.Spec.SmokeTest != nil && model.Spec.SmokeTest.AuthSecretRef != nil {
		var err error
		smokeAuth, err = readSecretKey(ctx, r.Client, model.Namespace, model.Spec.SmokeTest.AuthSecretRef)
		if err != nil {
			return r.setError(ctx, model, "SmokeAuthError", err.Error(), requeue)
		}
	}

	var statuses []v1alpha1.ServerModelStatus
	allReady := true
	anyLoaded := false
	anyStarting := false
	anyRolledBack := false
	var firstSmokeStatus string
	var firstErrMsg string
	var kvSum float64
	var kvCount int
	desiredDeps := make(map[string]struct{}, len(servers))

	for i := range servers {
		srv := &servers[i]
		depName := deploymentNameFor(model, srv.Name)
		desiredDeps[depName] = struct{}{}
		nodeName := ""
		if srv.Spec.Kubernetes != nil {
			nodeName = srv.Spec.Kubernetes.NodeName
		}

		// Resolve node InternalIP for smoke tests.
		nodeIP := srv.Status.Address
		if nodeIP == "" && nodeName != "" {
			var node corev1.Node
			if err := r.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err == nil {
				nodeIP = nodeInternalIP(&node)
			}
		}

		kvPVCName := ""
		if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
			var kverr error
			kvPVCName, kverr = r.ensureKVOffloadPVC(ctx, model, srv.Name)
			if kverr != nil {
				return r.setError(ctx, model, "KVOffloadPVCFailed", kverr.Error(), requeue)
			}
		}

		var dep appsv1.Deployment
		err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: depName}, &dep)
		if apierrors.IsNotFound(err) {
			dep = r.buildNewDeployment(model, srv, depName, desiredReplicas, specHash, attachedCache, len(servers), kvPVCName)
			logger.Info("creating Deployment for Model", "model", model.Name, "deployment", depName, "node", nodeName)
			if err := r.Create(ctx, &dep); err != nil {
				return r.setError(ctx, model, "CreateDeploymentFailed", err.Error(), requeue)
			}
			statuses = append(statuses, v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "Starting",
				Ready:          false,
				Loaded:         false,
				Message:        "Deployment created",
			})
			allReady = false
			anyStarting = true
			continue
		} else if err != nil {
			return r.setError(ctx, model, "GetDeploymentFailed", err.Error(), requeue)
		}

		// Reconcile existing Deployment (zero-downtime adoption on first touch).
		mutated := false
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		if dep.Labels == nil {
			dep.Labels = map[string]string{}
		}

		// Sync deploymentMetadata labels & annotations (metadata-only, never restarts pods).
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

		// First-time adoption of a pre-existing Deployment: record current template as last-good
		// and stamp current specHash without touching Spec.Template (zero pod restart!).
		if dep.Annotations[annSpecHash] == "" {
			if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
				dep.Annotations[annLastGoodTemplate] = string(rawTpl)
			}
			dep.Annotations[annLastGoodSpecHash] = specHash
			dep.Annotations[annSpecHash] = specHash
			mutated = true
		} else if dep.Annotations[annRolledBackHash] == specHash {
			// This exact specHash was already rolled back on the Deployment; do not re-apply it
			// even if model.Status.RolledBackSpecHash hasn't propagated to the informer cache yet.
			anyRolledBack = true
			allReady = false
			firstSmokeStatus = "Failed"
			if firstErrMsg == "" {
				firstErrMsg = fmt.Sprintf("rolled back %s to last known good template", depName)
			}
			statuses = append(statuses, v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "RolledBack",
				Ready:          false,
				Loaded:         false,
				SmokeStatus:    "Failed",
				Message:        firstErrMsg,
			})
			continue
		} else if dep.Annotations[annSpecHash] != specHash {
			// User updated spec.kubernetes.template or spec.cacheRef -> roll out new template.
			logger.Info("updating Deployment template for Model", "model", model.Name, "deployment", depName, "newHash", specHash)
			dep.Spec.Template = buildPodTemplate(model, srv, depName, dep.Spec.Selector.MatchLabels, attachedCache, len(servers), kvPVCName)
			dep.Annotations[annSpecHash] = specHash
			dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
			delete(dep.Annotations, annSmokePassedHash)
			delete(dep.Annotations, annRolledBackHash)
			mutated = true
		}

		// Reconcile desired replicas (loaded=1, unloaded=0).
		if dep.Spec.Replicas == nil || *dep.Spec.Replicas != desiredReplicas {
			rCopy := desiredReplicas
			dep.Spec.Replicas = &rCopy
			if desiredReplicas > 0 {
				dep.Annotations[annRolloutStartedAt] = time.Now().UTC().Format(time.RFC3339)
				delete(dep.Annotations, annSmokePassedHash)
			}
			mutated = true
		}

		if mutated {
			if err := r.Update(ctx, &dep); err != nil {
				return r.setError(ctx, model, "UpdateDeploymentFailed", err.Error(), requeue)
			}
			statuses = append(statuses, v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "Starting",
				Ready:          false,
				Loaded:         dep.Status.AvailableReplicas > 0,
				Message:        "Deployment updated; waiting for rollout",
			})
			allReady = false
			anyStarting = true
			continue
		}

		// State = unloaded
		if desiredReplicas == 0 {
			unloaded := dep.Status.Replicas == 0 && dep.Status.AvailableReplicas == 0
			st := v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "Unloaded",
				Ready:          unloaded,
				Loaded:         dep.Status.AvailableReplicas > 0,
				Message:        "scaled to 0 replicas",
			}
			if !unloaded {
				st.Phase = "Unloading"
				st.Message = "waiting for pods to terminate"
				allReady = false
				anyStarting = true
			}
			statuses = append(statuses, st)
			continue
		}

		// State = loaded: check rollout readiness.
		rolloutReady := dep.Status.ObservedGeneration >= dep.Generation &&
			dep.Status.UpdatedReplicas >= desiredReplicas &&
			dep.Status.AvailableReplicas >= desiredReplicas &&
			dep.Status.ReadyReplicas >= desiredReplicas

		if !rolloutReady {
			// Inspect pod container waiting states & Warning Events for fast mount / scheduling / image pull detection.
			warnReason, warnMsg, warnFirstSeen := InspectPodWarnings(ctx, r.Client, model.Namespace, depName)
			failFastMount := true
			if model.Spec.Kubernetes.FailFastOnMountError != nil {
				failFastMount = *model.Spec.Kubernetes.FailFastOnMountError
			}

			// Check rollout timeout OR fail-fast on mount errors -> auto-rollback if configured and last-good exists.
			shouldFailFast := false
			if failFastMount && (warnReason == "FailedMount" || warnReason == "FailedAttachVolume") {
				if !warnFirstSeen.IsZero() && time.Since(warnFirstSeen) > 30*time.Second {
					shouldFailFast = true
				} else if startedStr := dep.Annotations[annRolloutStartedAt]; startedStr != "" {
					if startedAt, pErr := time.Parse(time.RFC3339, startedStr); pErr == nil && time.Since(startedAt) > 30*time.Second {
						shouldFailFast = true
					}
				}
			}
			rolloutTimedOut := false
			if startedStr := dep.Annotations[annRolloutStartedAt]; startedStr != "" {
				if startedAt, pErr := time.Parse(time.RFC3339, startedStr); pErr == nil && time.Since(startedAt) > rolloutTimeout {
					rolloutTimedOut = true
				}
			}

			// Never treat a transient dip (e.g. NodeNotReady) on an already-known-good specHash as a failed rollout.
			alreadyKnownGood := specHash != "" && (dep.Annotations[annLastGoodSpecHash] == specHash || model.Status.LastGoodSpecHash == specHash)
			if !alreadyKnownGood && (shouldFailFast || rolloutTimedOut) && r.shouldRollback(model, &dep) {
				if rbErr := r.rollbackDeployment(ctx, &dep, specHash); rbErr == nil {
					anyRolledBack = true
					allReady = false
					firstSmokeStatus = "Failed"
					if shouldFailFast {
						firstErrMsg = fmt.Sprintf("fast rollback on %s (%s)", depName, warnMsg)
					} else {
						firstErrMsg = fmt.Sprintf("rollout timed out after %s; rolled back %s", rolloutTimeout, depName)
					}
					statuses = append(statuses, v1alpha1.ServerModelStatus{
						Server:         srv.Name,
						DeploymentName: depName,
						Address:        nodeIP,
						Phase:          "RolledBack",
						Ready:          false,
						Loaded:         false,
						SmokeStatus:    "Failed",
						Message:        firstErrMsg,
					})
					continue
				}
			}

			allReady = false
			anyStarting = true
			startMsg := fmt.Sprintf("waiting for rollout (%d/%d ready)", dep.Status.ReadyReplicas, desiredReplicas)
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
			statuses = append(statuses, v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "Starting",
				Ready:          false,
				Loaded:         false,
				Message:        startMsg,
			})
			continue
		}

		// Rollout is Ready! Clear stale rollout-started-at timer so future transient node dips never false-timeout.
		if _, hasStarted := dep.Annotations[annRolloutStartedAt]; hasStarted {
			delete(dep.Annotations, annRolloutStartedAt)
			_ = r.Update(ctx, &dep)
		}

		// Run smoke test if configured and not yet passed for this specHash.
		smokeStatus := "Skipped"
		if model.Spec.SmokeTest != nil {
			if dep.Annotations[annSmokePassedHash] == specHash {
				smokeStatus = "Passed"
			} else {
				port := resolveModelPort(model, &dep)
				if nodeIP == "" || port == 0 {
					smokeStatus = "Failed"
					firstErrMsg = fmt.Sprintf("cannot run smoke test for %s: nodeIP=%q port=%d", depName, nodeIP, port)
					allReady = false
				} else {
					baseURL := fmt.Sprintf("http://%s:%d", nodeIP, port)
					logger.Info("running smoke test", "model", model.Name, "deployment", depName, "url", baseURL, "type", model.Spec.SmokeTest.Type)
					if sErr := smoke.Run(ctx, baseURL, model.Spec.ModelID, smokeAuth, model.Spec.SmokeTest); sErr != nil {
						smokeStatus = "Failed"
						firstErrMsg = fmt.Sprintf("smoke test failed on %s: %v", depName, sErr)
						allReady = false
						if r.shouldRollback(model, &dep) {
							logger.Error(sErr, "smoke test failed; rolling back Deployment", "deployment", depName)
							if rbErr := r.rollbackDeployment(ctx, &dep, specHash); rbErr == nil {
								anyRolledBack = true
								firstSmokeStatus = "Failed"
								firstErrMsg = fmt.Sprintf("smoke test failed (%v); rolled back %s", sErr, depName)
								statuses = append(statuses, v1alpha1.ServerModelStatus{
									Server:         srv.Name,
									DeploymentName: depName,
									Address:        nodeIP,
									Phase:          "RolledBack",
									Ready:          false,
									Loaded:         false,
									SmokeStatus:    "Failed",
									Message:        firstErrMsg,
								})
								continue
							}
						}
					} else {
						smokeStatus = "Passed"
						dep.Annotations[annSmokePassedHash] = specHash
						if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
							dep.Annotations[annLastGoodTemplate] = string(rawTpl)
							dep.Annotations[annLastGoodSpecHash] = specHash
						}
						_ = r.Update(ctx, &dep)
					}
				}
			}
		} else if dep.Annotations[annLastGoodSpecHash] != specHash {
			// No smoke test configured: record Ready template as last-good.
			if rawTpl, jErr := json.Marshal(dep.Spec.Template); jErr == nil {
				dep.Annotations[annLastGoodTemplate] = string(rawTpl)
				dep.Annotations[annLastGoodSpecHash] = specHash
				_ = r.Update(ctx, &dep)
			}
		}

		if firstSmokeStatus == "" {
			firstSmokeStatus = smokeStatus
		}
		if smokeStatus == "Failed" {
			statuses = append(statuses, v1alpha1.ServerModelStatus{
				Server:         srv.Name,
				DeploymentName: depName,
				Address:        nodeIP,
				Phase:          "Error",
				Ready:          false,
				Loaded:         true,
				SmokeStatus:    "Failed",
				Message:        firstErrMsg,
			})
			continue
		}

		anyLoaded = true
		if model.Spec.Engine == "vllm" && nodeIP != "" {
			if port := resolveModelPort(model, &dep); port > 0 {
				if pct, ok := scrapeVLLMKVCacheUsage(ctx, fmt.Sprintf("http://%s:%d/metrics", nodeIP, port)); ok {
					kvSum += pct
					kvCount++
				}
			}
		}
		statuses = append(statuses, v1alpha1.ServerModelStatus{
			Server:         srv.Name,
			DeploymentName: depName,
			Address:        nodeIP,
			Phase:          "Loaded",
			Ready:          true,
			Loaded:         true,
			SmokeStatus:    smokeStatus,
			Message:        "Deployment ready",
		})
	}

	// Clean up orphaned Deployments previously managed by this Model whose server was removed from serverRefs.
	var depList appsv1.DeploymentList
	var activeDeps []appsv1.Deployment
	if err := r.List(ctx, &depList, client.InNamespace(model.Namespace)); err == nil {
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
	}

	// Reconcile optional Kubernetes Service (ClusterIP by default).
	svcEndpoint, svcErr := r.reconcileKubernetesService(ctx, model, activeDeps)
	if svcErr != nil {
		logger.Error(svcErr, "failed to reconcile Service for Model", "model", model.Name)
	}
	model.Status.ServiceEndpoint = svcEndpoint

	// Aggregate ModelStatus.
	now := metav1.Now()
	model.Status.Servers = statuses
	serverNames := make([]string, 0, len(servers))
	for _, s := range servers {
		serverNames = append(serverNames, s.Name)
	}
	model.Status.ServerList = strings.Join(serverNames, ",")
	if mem := formatPodTemplateMemory(model.Spec.Kubernetes.Template, len(servers)); mem != "" {
		model.Status.Size = mem
	}
	if kvCount > 0 {
		model.Status.KVCacheUsage = fmt.Sprintf("%.1f%%", (kvSum/float64(kvCount))*100)
	} else {
		model.Status.KVCacheUsage = ""
	}
	var readyReplicasTotal int32
	for i := range activeDeps {
		readyReplicasTotal += activeDeps[i].Status.ReadyReplicas
	}
	model.Status.Replicas = readyReplicasTotal
	model.Status.Selector = "kubeocto.io/model=" + model.Name
	model.Status.ObservedSpecHash = specHash
	model.Status.SmokeStatus = firstSmokeStatus
	model.Status.Loaded = anyLoaded
	model.Status.Ready = allReady
	model.Status.LastSyncTime = &now

	switch {
	case anyRolledBack:
		model.Status.Phase = "RolledBack"
		model.Status.RolledBackSpecHash = specHash
		model.Status.Message = firstErrMsg
		updateRevisionOutcome(model, specHash, "RolledBack")
	case firstErrMsg != "":
		model.Status.Phase = "Error"
		model.Status.Message = firstErrMsg
		updateRevisionOutcome(model, specHash, "Error")
	case desiredReplicas == 0 && allReady:
		model.Status.Phase = "Unloaded"
		model.Status.Message = "all Deployments scaled to 0"
		updateRevisionOutcome(model, specHash, "Unloaded")
	case anyStarting:
		model.Status.Phase = "Starting"
		startSummary := "waiting for Deployment rollout"
		for _, st := range statuses {
			if st.Phase == "Starting" && st.Message != "" && !strings.HasPrefix(st.Message, "waiting for rollout") {
				startSummary = st.Message
				break
			}
		}
		model.Status.Message = startSummary
		requeue = 10 * time.Second
	default:
		model.Status.Phase = "Loaded"
		model.Status.LastGoodSpecHash = specHash
		model.Status.RolledBackSpecHash = ""
		model.Status.Message = fmt.Sprintf("ready on %d/%d server(s)", len(statuses), len(servers))
		updateRevisionOutcome(model, specHash, "Ready")
		if qualRequeue, qualRollback, qualMsg := r.reconcileQualification(ctx, model, specHash); qualRequeue > 0 {
			requeue = qualRequeue
		} else if qualRollback {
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
			requeue = 10 * time.Second
		}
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

	if err := r.Status().Update(ctx, model); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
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

// applyProvenanceToPodSpec pins container image digest and Hugging Face revision when spec.provenance is set.
func applyProvenanceToPodSpec(spec *corev1.PodSpec, engine string, prov *v1alpha1.ModelProvenance) {
	if spec == nil || prov == nil || len(spec.Containers) == 0 {
		return
	}
	c := &spec.Containers[0]
	if dig := strings.TrimSpace(prov.ImageDigest); dig != "" && c.Image != "" && !strings.Contains(c.Image, "@") {
		if !strings.HasPrefix(dig, "sha256:") {
			dig = "sha256:" + dig
		}
		// Strip tag if present (preserving registry port colons before the last '/')
		base := c.Image
		lastSlash := strings.LastIndex(base, "/")
		if colon := strings.LastIndex(base, ":"); colon > lastSlash {
			base = base[:colon]
		}
		c.Image = base + "@" + dig
	}
	if rev := strings.TrimSpace(prov.HFRevision); rev != "" {
		hasEnv := false
		for _, e := range c.Env {
			if e.Name == "HF_REVISION" {
				hasEnv = true
				break
			}
		}
		if !hasEnv {
			c.Env = append(c.Env, corev1.EnvVar{Name: "HF_REVISION", Value: rev})
		}
		eng := strings.ToLower(strings.TrimSpace(engine))
		if eng == "vllm" || eng == "sglang" {
			hasRevArg := false
			for _, a := range c.Args {
				if a == "--revision" || strings.HasPrefix(a, "--revision=") {
					hasRevArg = true
					break
				}
			}
			if !hasRevArg {
				c.Args = append(c.Args, "--revision", rev)
			}
		}
	}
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

// ============================================================================
// oMLX (Apple Silicon) Driver
// ============================================================================

func (r *ModelReconciler) reconcileOmlxModel(ctx context.Context, model *v1alpha1.Model, srv *v1alpha1.ModelServer) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	omlxCfg := model.Spec.Omlx
	if omlxCfg == nil {
		omlxCfg = &v1alpha1.OmlxModelConfig{}
	}
	needsFinalizer := omlxCfg.DeleteFromDiskOnDelete || omlxCfg.UnloadOnDelete

	if !model.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(model, modelFinalizer) {
			if err := r.handleOmlxDelete(ctx, model, srv, omlxCfg); err != nil {
				logger.Error(err, "cleanup on delete failed", "model", model.Spec.ModelID)
				return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
			}
			controllerutil.RemoveFinalizer(model, modelFinalizer)
			if err := r.Update(ctx, model); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if needsFinalizer && !controllerutil.ContainsFinalizer(model, modelFinalizer) {
		controllerutil.AddFinalizer(model, modelFinalizer)
		if err := r.Update(ctx, model); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}
	if !needsFinalizer && controllerutil.ContainsFinalizer(model, modelFinalizer) {
		controllerutil.RemoveFinalizer(model, modelFinalizer)
		if err := r.Update(ctx, model); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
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
		if found.IsLoading {
			return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
				phase:     "Loading",
				ready:     false,
				loaded:    false,
				pinned:    found.Pinned,
				modelType: found.ModelType,
				size:      found.DisplaySize(),
				reason:    "Loading",
				message:   "model is currently loading into memory",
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
		smokeStatus := ""
		ready := found.Loaded
		phase := "Loaded"
		reason := "Loaded"
		msg := "model is loaded in unified memory"
		if found.Loaded && model.Spec.SmokeTest != nil {
			smokeCond := meta.FindStatusCondition(model.Status.Conditions, "SmokePassed")
			if smokeCond != nil && smokeCond.Status == metav1.ConditionTrue && smokeCond.ObservedGeneration == model.Generation {
				smokeStatus = "Passed"
			} else {
				var authToken string
				authRef := model.Spec.SmokeTest.AuthSecretRef
				if authRef == nil && srv.Spec.Omlx != nil {
					authRef = srv.Spec.Omlx.AuthSecretRef
				}
				if authRef != nil {
					var sec corev1.Secret
					if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: authRef.Name}, &sec); err == nil {
						authToken = strings.TrimSpace(string(sec.Data[authRef.Key]))
					}
				}
				if sErr := smoke.Run(ctx, srv.Spec.Omlx.Endpoint, model.Spec.ModelID, authToken, model.Spec.SmokeTest); sErr != nil {
					smokeStatus = "Failed"
					ready = false
					phase = "Error"
					reason = "SmokeTestFailed"
					msg = fmt.Sprintf("smoke test failed: %v", sErr)
					meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
						Type:               "SmokePassed",
						Status:             metav1.ConditionFalse,
						ObservedGeneration: model.Generation,
						Reason:             "SmokeTestFailed",
						Message:            sErr.Error(),
					})
				} else {
					smokeStatus = "Passed"
					meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
						Type:               "SmokePassed",
						Status:             metav1.ConditionTrue,
						ObservedGeneration: model.Generation,
						Reason:             "SmokeTestPassed",
						Message:            "smoke test passed on oMLX",
					})
				}
			}
		}
		return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
			phase:       phase,
			ready:       ready,
			loaded:      found.Loaded,
			pinned:      found.Pinned,
			modelType:   found.ModelType,
			size:        found.DisplaySize(),
			smokeStatus: smokeStatus,
			reason:      reason,
			message:     msg,
		}, requeue)

	case v1alpha1.ModelStateUnloaded:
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
			phase:     "Unloaded",
			ready:     !found.Loaded,
			loaded:    found.Loaded,
			pinned:    found.Pinned,
			modelType: found.ModelType,
			size:      found.DisplaySize(),
			reason:    "Unloaded",
			message:   "model is unloaded from memory",
		}, requeue)

	default:
		phase := "OnDemand"
		msg := "model is ready on disk (on-demand)"
		if found.Loaded {
			phase = "Loaded"
			msg = "model is currently loaded in memory (on-demand)"
		}
		return r.updateOmlxStatus(ctx, model, srv, omlxStatusUpdate{
			phase:     phase,
			ready:     true,
			loaded:    found.Loaded,
			pinned:    found.Pinned,
			modelType: found.ModelType,
			size:      found.DisplaySize(),
			reason:    phase,
			message:   msg,
		}, requeue)
	}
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
	now := metav1.Now()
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
	model.Status.LastSyncTime = &now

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

	if err := r.Status().Update(ctx, model); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func (r *ModelReconciler) setError(ctx context.Context, model *v1alpha1.Model, reason, msg string, requeue time.Duration) (ctrl.Result, error) {
	now := metav1.Now()
	model.Status.Phase = "Error"
	model.Status.Ready = false
	model.Status.Message = strings.TrimSpace(msg)
	model.Status.LastSyncTime = &now
	meta.SetStatusCondition(&model.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		ObservedGeneration: model.Generation,
		Reason:             reason,
		Message:            msg,
	})
	_ = r.Status().Update(ctx, model)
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

func (r *ModelReconciler) reconcileKubernetesService(ctx context.Context, model *v1alpha1.Model, activeDeps []appsv1.Deployment) (string, error) {
	logger := log.FromContext(ctx)

	cleanupManaged := func(keepName string) {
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

	if model.Spec.Service == nil || !model.Spec.Service.Enabled {
		cleanupManaged("")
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

	// Choose pod selector without forcing restarts on pre-existing adopted single-server Deployments.
	selector := map[string]string{"kubeocto.io/model": model.Name}
	if len(activeDeps) > 0 {
		allHaveModelLabel := true
		for _, d := range activeDeps {
			if d.Spec.Template.Labels["kubeocto.io/model"] != model.Name {
				allHaveModelLabel = false
				break
			}
		}
		if !allHaveModelLabel {
			if len(activeDeps) == 1 && activeDeps[0].Spec.Selector != nil && len(activeDeps[0].Spec.Selector.MatchLabels) > 0 {
				selector = map[string]string{}
				for k, v := range activeDeps[0].Spec.Selector.MatchLabels {
					selector[k] = v
				}
			} else {
				// For multi-server adopted Deployments, check if they share a common pod label (e.g. llm-d.ai/pool).
				common := map[string]string{}
				for k, v := range activeDeps[0].Spec.Template.Labels {
					if k == "app" || k == "pod-template-hash" {
						continue
					}
					common[k] = v
				}
				for _, d := range activeDeps[1:] {
					for k, v := range common {
						if d.Spec.Template.Labels[k] != v {
							delete(common, k)
						}
					}
				}
				if len(common) > 0 {
					selector = common
				}
			}
		}
	}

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
			Spec: corev1.ServiceSpec{
				Type:     svcType,
				Selector: selector,
				Ports:    desiredPorts,
			},
		}
		_ = controllerutil.SetControllerReference(model, &svc, r.Scheme)
		if err := r.Create(ctx, &svc); err != nil {
			return "", err
		}
		cleanupManaged(svcName)
		return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, model.Namespace, port), nil
	} else if err != nil {
		return "", err
	}

	// Only update Services managed by KubeOcto; never overwrite user-managed Services.
	if existing.Annotations[annManagedBy] == "kubeocto" && existing.Annotations[annModelOwner] == model.Name {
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
		if mutated {
			if err := r.Update(ctx, &existing); err != nil {
				return "", err
			}
		}
	}

	cleanupManaged(svcName)

	// If selecting by kubeocto.io/model, ensure live pods of adopted Deployments carry the label (zero restart).
	if selector["kubeocto.io/model"] == model.Name {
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

	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, model.Namespace, port), nil
}

func (r *ModelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Model{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Complete(r)
}
