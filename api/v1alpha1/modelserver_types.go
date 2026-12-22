package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ServerType identifies the backend host type managed by a ModelServer.
type ServerType string

const (
	ServerTypeOmlx       ServerType = "omlx"
	ServerTypeKubernetes ServerType = "kubernetes"
	ServerTypeTensorFold ServerType = "tensorfold"
)

// SecretKeyRef selects a key from a Secret in the same namespace.
type SecretKeyRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// OmlxServerConfig holds connection and management settings for an oMLX host.
type OmlxServerConfig struct {
	// Endpoint is the base URL of the oMLX server (e.g., "http://omlx.models.svc.cluster.local:8005").
	Endpoint string `json:"endpoint"`

	// AuthSecretRef references a Secret containing the oMLX API/admin key.
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`

	// HFTokenSecretRef references an optional Secret containing a HuggingFace token for gated repos.
	// +optional
	HFTokenSecretRef *SecretKeyRef `json:"hfTokenSecretRef,omitempty"`

	// DiscoverModels reports models present on the server without a matching Model CR.
	// +optional
	DiscoverModels bool `json:"discoverModels,omitempty"`

	// GlobalSettings are optional oMLX /admin/api/global-settings fields to reconcile.
	// +optional
	GlobalSettings *apiextensionsv1.JSON `json:"globalSettings,omitempty"`
}

// KubernetesServerConfig identifies a Kubernetes worker node running GPU/containerized models.
type KubernetesServerConfig struct {
	// NodeName is the Kubernetes Node name (kubernetes.io/hostname).
	NodeName string `json:"nodeName"`

	// RuntimeClassName is an optional default runtimeClassName (e.g., "nvidia") if not set on the Model template.
	// +optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`

	// DefaultHostNetwork sets hostNetwork on generated pods when not explicitly set on the Model template.
	// +optional
	DefaultHostNetwork bool `json:"defaultHostNetwork,omitempty"`
}

// TensorFoldServerConfig holds connection and discovery settings for a remote/Apple Silicon TensorFold server.
type TensorFoldServerConfig struct {
	// Endpoint is the base URL of the TensorFold server (e.g., "http://mac-studio.local:8080").
	Endpoint string `json:"endpoint"`

	// AuthSecretRef references an optional Secret containing the TensorFold Bearer API key.
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`

	// DiscoverModels reports models served by the server without a matching Model CR.
	// +optional
	DiscoverModels bool `json:"discoverModels,omitempty"`
}

// ModelServerSpec defines an inference host in the KubeOcto fleet.
type ModelServerSpec struct {
	// Type selects the server driver: "omlx", "kubernetes", or "tensorfold".
	Type ServerType `json:"type"`

	// Omlx configuration when Type is "omlx".
	// +optional
	Omlx *OmlxServerConfig `json:"omlx,omitempty"`

	// Kubernetes node configuration when Type is "kubernetes".
	// +optional
	Kubernetes *KubernetesServerConfig `json:"kubernetes,omitempty"`

	// TensorFold configuration when Type is "tensorfold" (remote/Apple Silicon TensorFold server).
	// +optional
	TensorFold *TensorFoldServerConfig `json:"tensorfold,omitempty"`

	// SyncInterval controls how frequently the controller polls this server (default: "30s").
	// +optional
	SyncInterval string `json:"syncInterval,omitempty"`
}

// ModelServerStatus reports observed state of a ModelServer.
type ModelServerStatus struct {
	Ready           bool               `json:"ready"`
	Phase           string             `json:"phase,omitempty"`
	Address         string             `json:"address,omitempty"`
	ServerVersion   string             `json:"serverVersion,omitempty"`
	LoadedModels    int                `json:"loadedModels"`
	TotalModels     int                `json:"totalModels"`
	Models          []string           `json:"models,omitempty"`
	UnmanagedModels []string           `json:"unmanagedModels,omitempty"`
	Memory          string             `json:"memory,omitempty"`
	Message         string             `json:"message,omitempty"`
	LastSyncTime    *metav1.Time       `json:"lastSyncTime,omitempty"`
	Conditions      []metav1.Condition `json:"conditions,omitempty"`
}

// ModelServer represents any inference host (Apple Silicon oMLX, NVIDIA/Jetson K8s node, etc.).
type ModelServer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelServerSpec   `json:"spec,omitempty"`
	Status ModelServerStatus `json:"status,omitempty"`
}

// ModelServerList contains a list of ModelServer.
type ModelServerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelServer `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelServer{}, &ModelServerList{})
}
