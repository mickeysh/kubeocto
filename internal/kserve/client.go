package kserve

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	Group = "serving.kserve.io"

	AnnotationDeploymentMode = "serving.kserve.io/deploymentMode"
	AnnotationStop           = "serving.kserve.io/stop"
	LabelInferenceService    = "serving.kserve.io/inferenceservice"
)

var (
	InferenceServiceGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1beta1",
		Kind:    "InferenceService",
	}
	InferenceServiceListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1beta1",
		Kind:    "InferenceServiceList",
	}
	LLMInferenceServiceGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "LLMInferenceService",
	}
	LLMInferenceServiceV1Alpha2GVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha2",
		Kind:    "LLMInferenceService",
	}
	LLMInferenceServiceListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "LLMInferenceServiceList",
	}
	LLMInferenceServiceV1Alpha2ListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha2",
		Kind:    "LLMInferenceServiceList",
	}
	ClusterServingRuntimeListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "ClusterServingRuntimeList",
	}
	ServingRuntimeListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "ServingRuntimeList",
	}
	LocalModelCacheGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "LocalModelCache",
	}
	LocalModelNodeListGVK = schema.GroupVersionKind{
		Group:   Group,
		Version: "v1alpha1",
		Kind:    "LocalModelNodeList",
	}
)

// Capabilities reports which KServe CRDs are installed on the cluster.
type Capabilities struct {
	Installed              bool `json:"installed"`
	HasInferenceService    bool `json:"hasInferenceService"`
	HasLLMInferenceService bool `json:"hasLLMInferenceService"`
	HasLocalModelCache     bool `json:"hasLocalModelCache"`
}

// RuntimeInfo summarizes a KServe ServingRuntime or ClusterServingRuntime.
type RuntimeInfo struct {
	Name       string   `json:"name"`
	Namespace  string   `json:"namespace,omitempty"`
	Scope      string   `json:"scope"` // "cluster" | "namespace"
	Image      string   `json:"image,omitempty"`
	Formats    []string `json:"formats,omitempty"`
	Protocols  []string `json:"protocols,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
}

// StatusSummary extracts normalized readiness and endpoint info from an unstructured KServe CR.
type StatusSummary struct {
	Ready       bool
	Phase       string
	AddressURL  string
	ExternalURL string
	Message     string
}

// DetectCapabilities probes the cluster RESTMapper for KServe CRDs without requiring KServe Go types.
func DetectCapabilities(c client.Client) Capabilities {
	if c == nil || c.RESTMapper() == nil {
		return Capabilities{}
	}
	rm := c.RESTMapper()
	hasISVC := hasGVK(rm, InferenceServiceGVK)
	hasLLM := hasGVK(rm, LLMInferenceServiceV1Alpha2GVK) || hasGVK(rm, LLMInferenceServiceGVK)
	hasLMC := hasGVK(rm, LocalModelCacheGVK)
	return Capabilities{
		Installed:              hasISVC || hasLLM,
		HasInferenceService:    hasISVC,
		HasLLMInferenceService: hasLLM,
		HasLocalModelCache:     hasLMC,
	}
}

// ResolveLLMInferenceServiceGVK prefers serving.kserve.io/v1alpha2 (KServe v0.21+) when installed,
// falling back to v1alpha1 for older KServe clusters or unit tests without a RESTMapper.
func ResolveLLMInferenceServiceGVK(c client.Client) schema.GroupVersionKind {
	if c != nil && c.RESTMapper() != nil && hasGVK(c.RESTMapper(), LLMInferenceServiceV1Alpha2GVK) {
		return LLMInferenceServiceV1Alpha2GVK
	}
	return LLMInferenceServiceGVK
}

func hasGVK(rm meta.RESTMapper, gvk schema.GroupVersionKind) bool {
	_, err := rm.RESTMapping(gvk.GroupKind(), gvk.Version)
	return err == nil
}

// ListRuntimes returns ClusterServingRuntimes and (if namespace != "") namespace ServingRuntimes.
func ListRuntimes(ctx context.Context, c client.Client, namespace string) ([]RuntimeInfo, error) {
	var out []RuntimeInfo

	csrList := &unstructured.UnstructuredList{}
	csrList.SetGroupVersionKind(ClusterServingRuntimeListGVK)
	if err := c.List(ctx, csrList); err == nil {
		for i := range csrList.Items {
			out = append(out, extractRuntimeInfo(&csrList.Items[i], "cluster"))
		}
	}

	if namespace != "" {
		srList := &unstructured.UnstructuredList{}
		srList.SetGroupVersionKind(ServingRuntimeListGVK)
		if err := c.List(ctx, srList, client.InNamespace(namespace)); err == nil {
			for i := range srList.Items {
				out = append(out, extractRuntimeInfo(&srList.Items[i], "namespace"))
			}
		}
	}
	return out, nil
}

func extractRuntimeInfo(u *unstructured.Unstructured, scope string) RuntimeInfo {
	info := RuntimeInfo{
		Name:      u.GetName(),
		Namespace: u.GetNamespace(),
		Scope:     scope,
	}
	if disabled, found, _ := unstructured.NestedBool(u.Object, "spec", "disabled"); found {
		info.Disabled = disabled
	}
	if containers, found, _ := unstructured.NestedSlice(u.Object, "spec", "containers"); found && len(containers) > 0 {
		if c0, ok := containers[0].(map[string]any); ok {
			if img, ok := c0["image"].(string); ok {
				info.Image = img
			}
		}
	}
	if formats, found, _ := unstructured.NestedSlice(u.Object, "spec", "supportedModelFormats"); found {
		for _, f := range formats {
			if fm, ok := f.(map[string]any); ok {
				if name, ok := fm["name"].(string); ok && name != "" {
					info.Formats = append(info.Formats, name)
				}
			}
		}
	}
	if protos, found, _ := unstructured.NestedStringSlice(u.Object, "spec", "protocolVersions"); found {
		info.Protocols = protos
	}
	return info
}

// ParseStatus extracts Ready condition, internal address URL, external URL, and message from a KServe CR.
func ParseStatus(u *unstructured.Unstructured) StatusSummary {
	if u == nil {
		return StatusSummary{Phase: "Starting"}
	}
	var sum StatusSummary
	if addr, found, _ := unstructured.NestedString(u.Object, "status", "address", "url"); found {
		sum.AddressURL = strings.TrimRight(strings.TrimSpace(addr), "/")
	}
	if ext, found, _ := unstructured.NestedString(u.Object, "status", "url"); found {
		sum.ExternalURL = strings.TrimRight(strings.TrimSpace(ext), "/")
	}
	if conds, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions"); found {
		for _, raw := range conds {
			cm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			ctype, _ := cm["type"].(string)
			status, _ := cm["status"].(string)
			msg, _ := cm["message"].(string)
			reason, _ := cm["reason"].(string)
			if ctype == "Ready" {
				if status == "True" {
					sum.Ready = true
					sum.Phase = "Loaded"
				} else {
					sum.Ready = false
					sum.Phase = "Starting"
					if strings.TrimSpace(msg) != "" {
						sum.Message = msg
					} else if strings.TrimSpace(reason) != "" {
						sum.Message = reason
					}
				}
				break
			}
		}
	}
	if sum.Phase == "" {
		sum.Phase = "Starting"
	}
	return sum
}
