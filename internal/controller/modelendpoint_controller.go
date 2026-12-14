package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// ModelEndpointReconciler reconciles ModelEndpoint CRs into LiteLLM ConfigMaps and/or Gateway API HTTPRoutes.
type ModelEndpointReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

func (r *ModelEndpointReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var ep v1alpha1.ModelEndpoint
	if err := r.Get(ctx, req.NamespacedName, &ep); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	origStatus := ep.DeepCopy().Status

	adapter := strings.ToLower(strings.TrimSpace(ep.Spec.Adapter))
	if adapter == "" {
		adapter = "litellm"
	}

	resolved, healthyCount := r.resolveEndpointBackends(ctx, &ep)
	litellmYAML := BuildLiteLLMYAML(&ep, resolved)
	genCM, genRoute, syncMsgs := r.syncEndpointAdapters(ctx, &ep, adapter, litellmYAML, resolved)
	applyEndpointStatus(&ep, resolved, healthyCount, genCM, genRoute, litellmYAML, syncMsgs)

	if modelEndpointStatusChanged(&origStatus, &ep.Status) {
		now := metav1.Now()
		ep.Status.LastSyncedAt = &now
		if err := r.Status().Update(ctx, &ep); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *ModelEndpointReconciler) resolveEndpointBackends(ctx context.Context, ep *v1alpha1.ModelEndpoint) ([]v1alpha1.ModelEndpointBackendStatus, int) {
	resolved := make([]v1alpha1.ModelEndpointBackendStatus, 0, len(ep.Spec.Backends))
	healthyCount := 0
	for _, b := range ep.Spec.Backends {
		weight := b.Weight
		if weight <= 0 {
			weight = 100
		}
		prio := b.Priority
		if prio <= 0 {
			prio = 1
		}
		st := v1alpha1.ModelEndpointBackendStatus{ModelRef: b.ModelRef, Weight: weight, Priority: prio, Fallback: b.Fallback}
		var mdl v1alpha1.Model
		if err := r.Get(ctx, types.NamespacedName{Namespace: ep.Namespace, Name: b.ModelRef}, &mdl); err != nil {
			st.Message = "Model not found"
			resolved = append(resolved, st)
			continue
		}
		st.ModelID = mdl.Spec.ModelID
		st.Engine = mdl.Spec.Engine
		st.Endpoint = r.resolveModelEndpoint(ctx, &mdl)
		isReady := mdl.Status.Phase == "Ready" || mdl.Status.Phase == "Loaded"
		st.Healthy = isReady && st.Endpoint != ""
		switch {
		case st.Healthy:
			healthyCount++
			st.Message = "healthy"
		case st.Endpoint == "":
			st.Message = "no active service or server endpoint"
		default:
			st.Message = "model phase: " + mdl.Status.Phase
		}
		resolved = append(resolved, st)
	}
	sort.SliceStable(resolved, func(i, j int) bool {
		if resolved[i].Fallback != resolved[j].Fallback {
			return !resolved[i].Fallback
		}
		return resolved[i].Priority < resolved[j].Priority
	})
	return resolved, healthyCount
}

func (r *ModelEndpointReconciler) syncEndpointAdapters(ctx context.Context, ep *v1alpha1.ModelEndpoint, adapter, litellmYAML string, resolved []v1alpha1.ModelEndpointBackendStatus) (string, string, []string) {
	logger := log.FromContext(ctx)
	var genCM, genRoute string
	var syncMsgs []string

	if adapter == "litellm" || adapter == "both" {
		cmName, cmKey := ep.Name+"-litellm", "config.yaml"
		if ep.Spec.LiteLLM != nil {
			if ep.Spec.LiteLLM.ConfigMapName != "" {
				cmName = ep.Spec.LiteLLM.ConfigMapName
			}
			if ep.Spec.LiteLLM.ConfigMapKey != "" {
				cmKey = ep.Spec.LiteLLM.ConfigMapKey
			}
		}
		if err := r.reconcileLiteLLMConfigMap(ctx, ep, cmName, cmKey, litellmYAML); err != nil {
			logger.Error(err, "failed to reconcile LiteLLM ConfigMap", "configMap", cmName)
			syncMsgs = append(syncMsgs, "litellm cm error: "+err.Error())
		} else {
			genCM = cmName
		}
	}

	if adapter == "gateway-api" || adapter == "both" {
		routeName := ep.Name + "-route"
		if ep.Spec.Gateway != nil && ep.Spec.Gateway.HTTPRouteName != "" {
			routeName = ep.Spec.Gateway.HTTPRouteName
		}
		if err := r.reconcileHTTPRoute(ctx, ep, routeName, resolved); err != nil {
			logger.Info("Gateway API HTTPRoute sync skipped or failed", "route", routeName, "err", err.Error())
			syncMsgs = append(syncMsgs, "gateway-api: "+err.Error())
		} else {
			genRoute = routeName
		}
	}
	return genCM, genRoute, syncMsgs
}

func applyEndpointStatus(ep *v1alpha1.ModelEndpoint, resolved []v1alpha1.ModelEndpointBackendStatus, healthyCount int, genCM, genRoute, litellmYAML string, syncMsgs []string) {
	phase := "Pending"
	if len(resolved) > 0 && healthyCount == len(resolved) {
		phase = "Ready"
	} else if healthyCount > 0 {
		phase = "Degraded"
	}
	msg := fmt.Sprintf("%d/%d backends healthy", healthyCount, len(resolved))
	if len(syncMsgs) > 0 {
		msg += " (" + strings.Join(syncMsgs, "; ") + ")"
	}
	ep.Status.Phase = phase
	ep.Status.HealthyBackends = healthyCount
	ep.Status.TotalBackends = len(resolved)
	ep.Status.ResolvedBackends = resolved
	ep.Status.GeneratedConfigMap = genCM
	ep.Status.GeneratedHTTPRoute = genRoute
	ep.Status.LiteLLMYAML = litellmYAML
	ep.Status.Message = msg
}

func (r *ModelEndpointReconciler) resolveModelEndpoint(ctx context.Context, mdl *v1alpha1.Model) string {
	if mdl.Status.ServiceEndpoint != "" {
		return strings.TrimRight(mdl.Status.ServiceEndpoint, "/")
	}
	if mdl.Spec.Engine == "omlx" {
		srvName := mdl.Spec.ServerRef
		if srvName == "" && len(mdl.Spec.ServerRefs) > 0 {
			srvName = mdl.Spec.ServerRefs[0]
		}
		if srvName != "" {
			var srv v1alpha1.ModelServer
			if err := r.Get(ctx, types.NamespacedName{Namespace: mdl.Namespace, Name: srvName}, &srv); err == nil && srv.Spec.Omlx != nil {
				return strings.TrimRight(srv.Spec.Omlx.Endpoint, "/")
			}
		}
	}
	if mdl.Spec.Service != nil && mdl.Spec.Service.Enabled {
		svcName := mdl.Spec.Service.Name
		if svcName == "" {
			svcName = strings.ReplaceAll(mdl.Name, ".", "-")
		}
		port := mdl.Spec.Service.Port
		if port == 0 {
			port = mdl.Spec.Port
		}
		if port == 0 {
			port = 8000
		}
		return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, mdl.Namespace, port)
	}
	return ""
}

// BuildLiteLLMYAML generates a LiteLLM router configuration YAML for a ModelEndpoint and its resolved backends.
func BuildLiteLLMYAML(ep *v1alpha1.ModelEndpoint, backends []v1alpha1.ModelEndpointBackendStatus) string {
	strategy := "latency-based-routing"
	if ep.Spec.LiteLLM != nil && ep.Spec.LiteLLM.RouterStrategy != "" {
		strategy = ep.Spec.LiteLLM.RouterStrategy
	}
	var sb strings.Builder
	sb.WriteString("# Generated by KubeOcto ModelEndpoint/" + ep.Name + "\n")
	sb.WriteString("model_list:\n")
	var primaries, fallbacks []string
	for _, b := range backends {
		if !b.Healthy || b.Endpoint == "" {
			continue
		}
		modelAlias := ep.Spec.LogicalName
		if b.Fallback {
			modelAlias = ep.Spec.LogicalName + "-fallback"
			fallbacks = append(fallbacks, modelAlias)
		} else {
			primaries = append(primaries, modelAlias)
		}
		apiBase := strings.TrimRight(b.Endpoint, "/")
		if !strings.HasSuffix(apiBase, "/v1") {
			apiBase += "/v1"
		}
		modelID := b.ModelID
		if modelID == "" {
			modelID = b.ModelRef
		}
		fmt.Fprintf(&sb, "  - model_name: %s\n", modelAlias)
		sb.WriteString("    litellm_params:\n")
		fmt.Fprintf(&sb, "      model: openai/%s\n", modelID)
		fmt.Fprintf(&sb, "      api_base: %s\n", apiBase)
		sb.WriteString("      api_key: os.environ/KUBEOCTO_API_KEY\n")
		sb.WriteString("    model_info:\n")
		fmt.Fprintf(&sb, "      id: %s\n", b.ModelRef)
		fmt.Fprintf(&sb, "      weight: %d\n", b.Weight)
		fmt.Fprintf(&sb, "      priority: %d\n", b.Priority)
	}
	sb.WriteString("router_settings:\n")
	fmt.Fprintf(&sb, "  routing_strategy: %s\n", strategy)
	if len(primaries) > 0 && len(fallbacks) > 0 {
		sb.WriteString("  fallbacks:\n")
		fmt.Fprintf(&sb, "    - %s: [%s]\n", ep.Spec.LogicalName, ep.Spec.LogicalName+"-fallback")
	}
	return sb.String()
}

func (r *ModelEndpointReconciler) reconcileLiteLLMConfigMap(ctx context.Context, ep *v1alpha1.ModelEndpoint, cmName, cmKey, content string) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: ep.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		if cm.Labels == nil {
			cm.Labels = map[string]string{}
		}
		cm.Labels["app.kubernetes.io/managed-by"] = "kubeocto"
		cm.Labels["kubeocto.io/endpoint"] = ep.Name
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[cmKey] = content
		return controllerutil.SetControllerReference(ep, cm, r.Scheme)
	})
	return err
}

func (r *ModelEndpointReconciler) reconcileHTTPRoute(ctx context.Context, ep *v1alpha1.ModelEndpoint, routeName string, backends []v1alpha1.ModelEndpointBackendStatus) error {
	parentName := "kubeocto-gateway"
	parentNS := ep.Namespace
	pathPrefix := "/v1"
	var hostnames []any
	if ep.Spec.Gateway != nil {
		if ep.Spec.Gateway.ParentGatewayName != "" {
			parentName = ep.Spec.Gateway.ParentGatewayName
		}
		if ep.Spec.Gateway.ParentGatewayNamespace != "" {
			parentNS = ep.Spec.Gateway.ParentGatewayNamespace
		}
		if ep.Spec.Gateway.PathPrefix != "" {
			pathPrefix = ep.Spec.Gateway.PathPrefix
		}
		for _, h := range ep.Spec.Gateway.Hostnames {
			hostnames = append(hostnames, h)
		}
	}

	var backendRefs []any
	for _, b := range backends {
		if !b.Healthy || b.Fallback {
			continue
		}
		svcName := strings.ReplaceAll(b.ModelRef, ".", "-")
		port := int64(8000)
		switch b.Engine {
		case "sglang":
			port = 30000
		case "tensorfold":
			port = 8080
		}
		backendRefs = append(backendRefs, map[string]any{
			"name":   svcName,
			"port":   port,
			"weight": int64(b.Weight),
		})
	}
	if len(backendRefs) == 0 {
		return fmt.Errorf("no healthy primary backends for HTTPRoute")
	}

	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "gateway.networking.k8s.io",
		Version: "v1",
		Kind:    "HTTPRoute",
	})
	u.SetName(routeName)
	u.SetNamespace(ep.Namespace)

	existing := u.DeepCopy()
	err := r.Get(ctx, types.NamespacedName{Namespace: ep.Namespace, Name: routeName}, existing)
	spec := map[string]any{
		"parentRefs": []any{
			map[string]any{
				"name":      parentName,
				"namespace": parentNS,
			},
		},
		"rules": []any{
			map[string]any{
				"matches": []any{
					map[string]any{
						"path": map[string]any{
							"type":  "PathPrefix",
							"value": pathPrefix,
						},
					},
				},
				"backendRefs": backendRefs,
			},
		},
	}
	if len(hostnames) > 0 {
		spec["hostnames"] = hostnames
	}

	if apierrors.IsNotFound(err) {
		u.Object["spec"] = spec
		_ = controllerutil.SetControllerReference(ep, u, r.Scheme)
		return r.Create(ctx, u)
	}
	if err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(existing.Object["spec"], spec) {
		return nil
	}
	existing.Object["spec"] = spec
	return r.Update(ctx, existing)
}

func (r *ModelEndpointReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelEndpoint{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.ConfigMap{}).
		Watches(&v1alpha1.Model{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
			var list v1alpha1.ModelEndpointList
			if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
				return nil
			}
			var reqs []reconcile.Request
			for _, ep := range list.Items {
				for _, b := range ep.Spec.Backends {
					if b.ModelRef == obj.GetName() {
						reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: ep.Namespace, Name: ep.Name}})
						break
					}
				}
			}
			return reqs
		}), builder.WithPredicates(modelEndpointModelWatchPredicate())).
		Complete(r)
}
