package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ModelEndpointBackend maps a KubeOcto Model CR into a logical endpoint with weight and failover priority.
type ModelEndpointBackend struct {
	ModelRef string `json:"modelRef"`
	Weight   int32  `json:"weight,omitempty"`   // 1..100 (default: 100)
	Priority int32  `json:"priority,omitempty"` // lower = higher priority (default: 1)
	Fallback bool   `json:"fallback,omitempty"` // if true, used only when primary backends are unhealthy
}

// ModelEndpointLiteLLMSpec configures the LiteLLM ConfigMap reconciliation adapter.
type ModelEndpointLiteLLMSpec struct {
	ConfigMapName  string `json:"configMapName,omitempty"`  // default: <endpoint-name>-litellm
	ConfigMapKey   string `json:"configMapKey,omitempty"`   // default: config.yaml
	RouterStrategy string `json:"routerStrategy,omitempty"` // simple-shuffle | least-busy | latency-based-routing (default: latency-based-routing)
}

// ModelEndpointGatewaySpec configures the Gateway API HTTPRoute adapter.
type ModelEndpointGatewaySpec struct {
	ParentGatewayName      string   `json:"parentGatewayName,omitempty"`
	ParentGatewayNamespace string   `json:"parentGatewayNamespace,omitempty"`
	Hostnames              []string `json:"hostnames,omitempty"`
	PathPrefix             string   `json:"pathPrefix,omitempty"`    // default: /v1
	HTTPRouteName          string   `json:"httpRouteName,omitempty"` // default: <endpoint-name>-route
}

// ModelEndpointSpec declares a logical model routing endpoint backed by one or more KubeOcto Models.
type ModelEndpointSpec struct {
	// LogicalName is the client-facing model alias (e.g. "octo/chat-large").
	LogicalName string `json:"logicalName"`
	// Adapter selects which control-plane target to reconcile: litellm | gateway-api | both (default: litellm).
	Adapter string `json:"adapter,omitempty"`
	// Backends lists the candidate Model CRs in this namespace.
	Backends []ModelEndpointBackend `json:"backends"`
	// LiteLLM configures LiteLLM router ConfigMap generation.
	LiteLLM *ModelEndpointLiteLLMSpec `json:"litellm,omitempty"`
	// Gateway configures Gateway API HTTPRoute generation.
	Gateway *ModelEndpointGatewaySpec `json:"gateway,omitempty"`
}

// ModelEndpointBackendStatus reports the resolved endpoint and live health of a backend Model.
type ModelEndpointBackendStatus struct {
	ModelRef string `json:"modelRef"`
	ModelID  string `json:"modelId,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Engine   string `json:"engine,omitempty"`
	Healthy  bool   `json:"healthy"`
	Weight   int32  `json:"weight"`
	Priority int32  `json:"priority"`
	Fallback bool   `json:"fallback,omitempty"`
	Message  string `json:"message,omitempty"`
}

// ModelEndpointStatus reports resolved backend health and generated routing artifacts.
type ModelEndpointStatus struct {
	Phase              string                       `json:"phase,omitempty"` // Ready | Degraded | Pending
	HealthyBackends    int                          `json:"healthyBackends"`
	TotalBackends      int                          `json:"totalBackends"`
	ResolvedBackends   []ModelEndpointBackendStatus `json:"resolvedBackends,omitempty"`
	GeneratedConfigMap string                       `json:"generatedConfigMap,omitempty"`
	GeneratedHTTPRoute string                       `json:"generatedHTTPRoute,omitempty"`
	LiteLLMYAML        string                       `json:"litellmYAML,omitempty"`
	LastSyncedAt       *metav1.Time                 `json:"lastSyncedAt,omitempty"`
	Message            string                       `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// ModelEndpoint maps a logical model name to weighted Model backends and reconciles LiteLLM / Gateway API routing.
type ModelEndpoint struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelEndpointSpec   `json:"spec,omitempty"`
	Status ModelEndpointStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ModelEndpointList contains a list of ModelEndpoint.
type ModelEndpointList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelEndpoint `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelEndpoint{}, &ModelEndpointList{})
}

