package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// PreFlightCheck describes a single pre-flight validation item for a Model rollout.
type PreFlightCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // "pass" | "warn" | "fail"
	Message string `json:"message"`
}

// PreFlightResult aggregates all pre-flight checks for a Model.
type PreFlightResult struct {
	Passed  bool             `json:"passed"`
	Checks  []PreFlightCheck `json:"checks"`
	Summary string           `json:"summary"`
}

// RunPreFlight validates target nodes, taints/tolerations, PVC bound/access modes,
// CSINode driver availability, and referenced Secrets before rollout.
func RunPreFlight(ctx context.Context, c client.Client, model *v1alpha1.Model) PreFlightResult {
	res := PreFlightResult{Passed: true}
	if model == nil || c == nil {
		res.Summary = "ok"
		return res
	}
	ns := model.Namespace
	refs := model.Spec.ResolvedServerRefs()
	if len(refs) == 0 {
		res.Passed = false
		res.Checks = append(res.Checks, PreFlightCheck{
			Name:    "serverRefs",
			Status:  "fail",
			Message: "at least one serverRef or serverRefs entry is required",
		})
		res.Summary = "no target servers configured"
		return res
	}

	var k8sNodes []*corev1.Node
	var tolerations []corev1.Toleration
	if model.Spec.Kubernetes != nil {
		tolerations = model.Spec.Kubernetes.Template.Spec.Tolerations
	}

	for _, ref := range refs {
		var srv v1alpha1.ModelServer
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref}, &srv); err != nil {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "server:" + ref,
				Status:  "fail",
				Message: fmt.Sprintf("ModelServer %q not found in namespace %q", ref, ns),
			})
			continue
		}
		if srv.Spec.Type != v1alpha1.ServerTypeKubernetes {
			if !srv.Status.Ready {
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "server:" + ref,
					Status:  "warn",
					Message: fmt.Sprintf("ModelServer %q is currently %s", ref, srv.Status.Phase),
				})
			} else {
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "server:" + ref,
					Status:  "pass",
					Message: fmt.Sprintf("ModelServer %q is Ready", ref),
				})
			}
			continue
		}
		if srv.Spec.Kubernetes == nil || srv.Spec.Kubernetes.NodeName == "" {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "node:" + ref,
				Status:  "fail",
				Message: fmt.Sprintf("ModelServer %q has no kubernetes.nodeName configured", ref),
			})
			continue
		}
		nodeName := srv.Spec.Kubernetes.NodeName
		var node corev1.Node
		if err := c.Get(ctx, types.NamespacedName{Name: nodeName}, &node); err != nil {
			if apierrors.IsNotFound(err) && srv.Status.Ready {
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "node:" + nodeName,
					Status:  "warn",
					Message: fmt.Sprintf("ModelServer %q reports Ready (Node object %q not cached)", ref, nodeName),
				})
				continue
			}
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "node:" + nodeName,
				Status:  "fail",
				Message: fmt.Sprintf("Kubernetes Node %q not found: %v", nodeName, err),
			})
			continue
		}
		k8sNodes = append(k8sNodes, &node)

		if !isNodeReady(&node) {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "node-ready:" + nodeName,
				Status:  "fail",
				Message: fmt.Sprintf("Node %q is NotReady", nodeName),
			})
		} else if untolerated := findUntoleratedTaints(node.Spec.Taints, tolerations); len(untolerated) > 0 {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "node-taints:" + nodeName,
				Status:  "fail",
				Message: fmt.Sprintf("Node %q has untolerated taint(s): %s", nodeName, strings.Join(untolerated, ", ")),
			})
		} else {
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "node:" + nodeName,
				Status:  "pass",
				Message: fmt.Sprintf("Node %q is Ready and taints are tolerated", nodeName),
			})
		}
	}

	// Collect referenced PVCs and Secrets (only relevant for Kubernetes workloads).
	pvcNames := map[string]bool{}
	secretNames := map[string]bool{}

	if model.Spec.CacheRef != nil && strings.TrimSpace(model.Spec.CacheRef.Name) != "" {
		cacheName := strings.TrimSpace(model.Spec.CacheRef.Name)
		var mc v1alpha1.ModelCache
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: cacheName}, &mc); err != nil {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "cache:" + cacheName,
				Status:  "fail",
				Message: fmt.Sprintf("ModelCache %q not found in namespace %q", cacheName, ns),
			})
		} else {
			pvcName := mc.Status.PVCName
			if pvcName == "" {
				if mc.Spec.Storage.ExistingPVC != "" {
					pvcName = mc.Spec.Storage.ExistingPVC
				} else {
					pvcName = mc.Name
				}
			}
			pvcNames[pvcName] = true
			if mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
				secretNames[mc.Spec.HFTokenSecretRef.Name] = true
			}
			// Validate node locality for node-pinned RWO caches.
			pinnedNode, _ := ResolveCacheNodeScheduling(ctx, c, &mc, nil)
			if pinnedNode == "" {
				pinnedNode = strings.TrimSpace(mc.Status.NodeName)
			}
			if pinnedNode != "" {
				for _, node := range k8sNodes {
					if node.Name != pinnedNode {
						res.Passed = false
						res.Checks = append(res.Checks, PreFlightCheck{
							Name:    "cache-node:" + cacheName,
							Status:  "fail",
							Message: fmt.Sprintf("ModelCache %q is pinned to node %q, which does not match target node %q", cacheName, pinnedNode, node.Name),
						})
					}
				}
			}
		}
	}

	// Validate optional KVOffload StorageClass when enabled.
	if model.Spec.KVOffload != nil && model.Spec.KVOffload.Enabled {
		scName := strings.TrimSpace(model.Spec.KVOffload.StorageClassName)
		if scName != "" {
			var sc storagev1.StorageClass
			if err := c.Get(ctx, types.NamespacedName{Name: scName}, &sc); err != nil {
				res.Passed = false
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "kvoffload-sc:" + scName,
					Status:  "fail",
					Message: fmt.Sprintf("KVOffload StorageClass %q not found: %v", scName, err),
				})
			} else {
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "kvoffload-sc:" + scName,
					Status:  "pass",
					Message: fmt.Sprintf("KVOffload StorageClass %q ready (%s)", scName, sc.Provisioner),
				})
			}
		}
	}

	if model.Spec.Kubernetes != nil {
		ps := model.Spec.Kubernetes.Template.Spec
		for _, v := range ps.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName != "" {
				pvcNames[v.PersistentVolumeClaim.ClaimName] = true
			}
			if v.Secret != nil && v.Secret.SecretName != "" && (v.Secret.Optional == nil || !*v.Secret.Optional) {
				secretNames[v.Secret.SecretName] = true
			}
		}
		for _, ctr := range ps.Containers {
			for _, ef := range ctr.EnvFrom {
				if ef.SecretRef != nil && ef.SecretRef.Name != "" && (ef.SecretRef.Optional == nil || !*ef.SecretRef.Optional) {
					secretNames[ef.SecretRef.Name] = true
				}
			}
			for _, e := range ctr.Env {
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name != "" {
					if e.ValueFrom.SecretKeyRef.Optional == nil || !*e.ValueFrom.SecretKeyRef.Optional {
						secretNames[e.ValueFrom.SecretKeyRef.Name] = true
					}
				}
			}
		}
	}

	// Validate PVCs & CSINode drivers.
	for pvcName := range pvcNames {
		var pvc corev1.PersistentVolumeClaim
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: pvcName}, &pvc); err != nil {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "pvc:" + pvcName,
				Status:  "fail",
				Message: fmt.Sprintf("PVC %q not found in namespace %q", pvcName, ns),
			})
			continue
		}
		if pvc.Status.Phase != corev1.ClaimBound {
			scName := ""
			if pvc.Spec.StorageClassName != nil {
				scName = strings.TrimSpace(*pvc.Spec.StorageClassName)
			}
			if pvc.Status.Phase == corev1.ClaimPending && IsWaitForFirstConsumer(ctx, c, scName) {
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "pvc:" + pvcName,
					Status:  "pass",
					Message: fmt.Sprintf("PVC %q is Pending (WaitForFirstConsumer — will bind on first pod schedule)", pvcName),
				})
			} else {
				res.Passed = false
				res.Checks = append(res.Checks, PreFlightCheck{
					Name:    "pvc:" + pvcName,
					Status:  "fail",
					Message: fmt.Sprintf("PVC %q is %s (expected Bound)", pvcName, pvc.Status.Phase),
				})
				continue
			}
		} else {
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "pvc:" + pvcName,
				Status:  "pass",
				Message: fmt.Sprintf("PVC %q is Bound", pvcName),
			})
		}
		if len(k8sNodes) > 1 && !hasAccessMode(pvc.Spec.AccessModes, corev1.ReadWriteMany) && !hasAccessMode(pvc.Status.AccessModes, corev1.ReadWriteMany) {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "pvc-rwx:" + pvcName,
				Status:  "fail",
				Message: fmt.Sprintf("PVC %q does not have ReadWriteMany access mode required for %d servers", pvcName, len(k8sNodes)),
			})
			continue
		}

		// Check CSINode driver availability on every target Kubernetes node.
		if pvc.Spec.StorageClassName != nil && *pvc.Spec.StorageClassName != "" && len(k8sNodes) > 0 {
			var sc storagev1.StorageClass
			if err := c.Get(ctx, types.NamespacedName{Name: *pvc.Spec.StorageClassName}, &sc); err == nil && sc.Provisioner != "" {
				// Skip built-in / non-CSI provisioners.
				if !strings.HasPrefix(sc.Provisioner, "kubernetes.io/") && sc.Provisioner != "rancher.io/local-path" {
					for _, node := range k8sNodes {
						var csiNode storagev1.CSINode
						err := c.Get(ctx, types.NamespacedName{Name: node.Name}, &csiNode)
						if apierrors.IsNotFound(err) {
							res.Passed = false
							res.Checks = append(res.Checks, PreFlightCheck{
								Name:    "csi:" + node.Name,
								Status:  "fail",
								Message: fmt.Sprintf("CSINode %q not found; driver %q is not registered on this node", node.Name, sc.Provisioner),
							})
							continue
						}
						if err != nil {
							res.Checks = append(res.Checks, PreFlightCheck{
								Name:    "csi:" + node.Name,
								Status:  "warn",
								Message: fmt.Sprintf("unable to verify CSINode %q: %v", node.Name, err),
							})
							continue
						}
						if !csiNodeHasDriver(&csiNode, sc.Provisioner) {
							res.Passed = false
							res.Checks = append(res.Checks, PreFlightCheck{
								Name:    "csi:" + node.Name,
								Status:  "fail",
								Message: fmt.Sprintf("CSI driver %q (StorageClass %q) is not registered on node %q", sc.Provisioner, sc.Name, node.Name),
							})
						} else {
							res.Checks = append(res.Checks, PreFlightCheck{
								Name:    "csi:" + node.Name,
								Status:  "pass",
								Message: fmt.Sprintf("CSI driver %q registered on node %q", sc.Provisioner, node.Name),
							})
						}
					}
				}
			}
		}
	}

	// Validate Secrets.
	for secName := range secretNames {
		var sec corev1.Secret
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: secName}, &sec); err != nil {
			res.Passed = false
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "secret:" + secName,
				Status:  "fail",
				Message: fmt.Sprintf("Secret %q not found in namespace %q", secName, ns),
			})
		} else {
			res.Checks = append(res.Checks, PreFlightCheck{
				Name:    "secret:" + secName,
				Status:  "pass",
				Message: fmt.Sprintf("Secret %q present", secName),
			})
		}
	}

	var failedMsgs []string
	for _, ch := range res.Checks {
		if ch.Status == "fail" {
			failedMsgs = append(failedMsgs, ch.Message)
		}
	}
	if len(failedMsgs) > 0 {
		res.Summary = strings.Join(failedMsgs, "; ")
	} else {
		res.Summary = fmt.Sprintf("all %d pre-flight checks passed", len(res.Checks))
	}
	return res
}

// InspectPodWarnings scans pods for deployment `depName` and recent Warning Events to surface
// FailedMount, FailedAttachVolume, FailedScheduling, ImagePullBackOff, and CrashLoopBackOff immediately.
func InspectPodWarnings(ctx context.Context, c client.Client, ns, depName string) (reason, message string, firstSeen time.Time) {
	if c == nil || depName == "" {
		return "", "", time.Time{}
	}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"app": depName}); err != nil {
		return "", "", time.Time{}
	}
	podNames := map[string]bool{}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		podNames[p.Name] = true
		for _, cs := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
			if cs.State.Waiting != nil {
				r := cs.State.Waiting.Reason
				switch r {
				case "ImagePullBackOff", "ErrImagePull", "CrashLoopBackOff", "CreateContainerConfigError", "InvalidImageName":
					return r, fmt.Sprintf("%s (%s): %s", r, p.Name, cs.State.Waiting.Message), p.CreationTimestamp.Time
				}
			}
		}
	}
	if len(podNames) == 0 {
		return "", "", time.Time{}
	}

	var evs corev1.EventList
	if err := c.List(ctx, &evs, client.InNamespace(ns)); err != nil {
		return "", "", time.Time{}
	}
	var bestReason, bestMsg string
	var bestFirst, bestLast time.Time
	for i := range evs.Items {
		ev := &evs.Items[i]
		if ev.Type != corev1.EventTypeWarning || ev.InvolvedObject.Kind != "Pod" || !podNames[ev.InvolvedObject.Name] {
			continue
		}
		switch ev.Reason {
		case "FailedMount", "FailedAttachVolume", "FailedScheduling", "Failed":
			ts := ev.LastTimestamp.Time
			if ts.IsZero() {
				ts = ev.EventTime.Time
			}
			if ts.IsZero() {
				ts = ev.CreationTimestamp.Time
			}
			first := ev.FirstTimestamp.Time
			if first.IsZero() {
				first = ts
			}
			if bestReason == "" || ts.After(bestLast) {
				bestReason = ev.Reason
				bestMsg = fmt.Sprintf("%s (%s): %s", ev.Reason, ev.InvolvedObject.Name, ev.Message)
				bestFirst = first
				bestLast = ts
			}
		}
	}
	return bestReason, bestMsg, bestFirst
}

func isNodeReady(n *corev1.Node) bool {
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

func findUntoleratedTaints(taints []corev1.Taint, tolerations []corev1.Toleration) []string {
	var out []string
	for _, t := range taints {
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		if !taintTolerated(t, tolerations) {
			if t.Value != "" {
				out = append(out, fmt.Sprintf("%s=%s:%s", t.Key, t.Value, t.Effect))
			} else {
				out = append(out, fmt.Sprintf("%s:%s", t.Key, t.Effect))
			}
		}
	}
	return out
}

func taintTolerated(t corev1.Taint, tolerations []corev1.Toleration) bool {
	for _, tol := range tolerations {
		if tol.Effect != "" && tol.Effect != t.Effect {
			continue
		}
		if tol.Key == "" && tol.Operator == corev1.TolerationOpExists {
			return true
		}
		if tol.Key != t.Key {
			continue
		}
		if tol.Operator == corev1.TolerationOpExists {
			return true
		}
		if tol.Value == t.Value {
			return true
		}
	}
	return false
}

func hasAccessMode(modes []corev1.PersistentVolumeAccessMode, want corev1.PersistentVolumeAccessMode) bool {
	for _, m := range modes {
		if m == want {
			return true
		}
	}
	return false
}

func csiNodeHasDriver(cn *storagev1.CSINode, driver string) bool {
	for _, d := range cn.Spec.Drivers {
		if d.Name == driver {
			return true
		}
	}
	return false
}
