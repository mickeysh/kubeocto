package v1alpha1

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ModelState controls how KubeOcto manages a model's runtime state.
type ModelState string

const (
	// ModelStateLoaded ensures the model is actively running / loaded in memory.
	ModelStateLoaded ModelState = "loaded"
	// ModelStateOnDemand keeps the model on disk and lets oMLX load/evict on demand.
	ModelStateOnDemand ModelState = "on-demand"
	// ModelStateUnloaded stops/unloads the model (oMLX unload or K8s Deployment replicas=0).
	ModelStateUnloaded ModelState = "unloaded"
)

// SmokeTestSpec defines an HTTP verification check executed after a rollout becomes ready.
type SmokeTestSpec struct {
	// Type selects a built-in inference probe: chat, embeddings, rerank, ranking, audio_speech, models, http.
	Type string `json:"type"`

	// Path overrides the default HTTP endpoint path (e.g., "/v1/chat/completions", "/healthz").
	// +optional
	Path string `json:"path,omitempty"`

	// Prompt is used for chat smoke tests.
	// +optional
	Prompt string `json:"prompt,omitempty"`

	// MaxTokens is used for chat smoke tests.
	// +optional
	MaxTokens int `json:"maxTokens,omitempty"`

	// Input is used for embeddings or audio_speech smoke tests.
	// +optional
	Input string `json:"input,omitempty"`

	// Query and Documents are used for rerank / ranking smoke tests.
	// +optional
	Query     string   `json:"query,omitempty"`
	Documents []string `json:"documents,omitempty"`

	// ExpectContains checks that the response text/content contains this substring.
	// +optional
	ExpectContains string `json:"expectContains,omitempty"`

	// ExpectEmbeddingDim checks that an embedding response has this exact vector dimension (>0).
	// +optional
	ExpectEmbeddingDim int `json:"expectEmbeddingDim,omitempty"`

	// ExpectMinBytes checks that a binary response (e.g., audio_speech) has at least this many bytes.
	// +optional
	ExpectMinBytes int `json:"expectMinBytes,omitempty"`

	// Timeout for the HTTP smoke test (default: "60s").
	// +optional
	Timeout string `json:"timeout,omitempty"`

	// AuthSecretRef references an optional Secret containing a Bearer token for the smoke test.
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`

	// RollbackOnFailure automatically rolls back a Kubernetes Deployment to its last-known-good
	// PodTemplateSpec if rollout or smoke testing fails. Defaults to true when SmokeTest is set.
	// +optional
	RollbackOnFailure *bool `json:"rollbackOnFailure,omitempty"`
}

// OmlxModelConfig holds oMLX-specific model settings.
type OmlxModelConfig struct {
	// HFRepo is the optional HuggingFace repo ID to auto-download if missing on disk.
	// +optional
	HFRepo string `json:"hfRepo,omitempty"`

	// Pinned requests that oMLX keep the model pinned in memory.
	// +optional
	Pinned *bool `json:"pinned,omitempty"`

	// Settings are arbitrary oMLX /admin/api/models/{id}/settings fields to apply.
	// +optional
	Settings *apiextensionsv1.JSON `json:"settings,omitempty"`

	// DeleteFromDiskOnDelete deletes weights from disk when this Model CR is deleted (default: false).
	// +optional
	DeleteFromDiskOnDelete bool `json:"deleteFromDiskOnDelete,omitempty"`

	// UnloadOnDelete unloads the model from memory when this Model CR is deleted (default: false).
	// +optional
	UnloadOnDelete bool `json:"unloadOnDelete,omitempty"`
}

// TensorFoldModelConfig holds optional TensorFold-specific model configuration (for remote/Apple Silicon or K8s reference).
type TensorFoldModelConfig struct {
	// Context sets the target context window size (--context).
	// +optional
	Context int32 `json:"context,omitempty"`

	// Parallel sets the multi-stream decoding concurrency (--parallel).
	// +optional
	Parallel int32 `json:"parallel,omitempty"`

	// MaxTokens sets the fallback generation ceiling (--max-tokens).
	// +optional
	MaxTokens int32 `json:"maxTokens,omitempty"`

	// Confidential enables TensorFold --confidential mode (disables prompt retention and core dumps).
	// +optional
	Confidential bool `json:"confidential,omitempty"`

	// ExtraArgs holds optional additional TensorFold CLI arguments.
	// +optional
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// ObjectMetaTemplate holds labels and annotations applied to managed Kubernetes Deployments.
type ObjectMetaTemplate struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ModelBackend selects the Kubernetes workload backend for a Model targeting kubernetes ModelServers.
type ModelBackend string

const (
	// ModelBackendKubernetes reconciles a native Kubernetes Deployment + Service (default).
	ModelBackendKubernetes ModelBackend = "kubernetes"
	// ModelBackendKServe reconciles a KServe InferenceService or LLMInferenceService.
	ModelBackendKServe ModelBackend = "kserve"
)

// PlacementMode controls how a Kubernetes Model maps multiple serverRefs to Deployments.
type PlacementMode string

const (
	// PlacementModeUnified creates one multi-replica Deployment across selected serverRefs
	// using nodeAffinity + podAntiAffinity (v0.4.0 default for new models).
	PlacementModeUnified PlacementMode = "unified"
	// PlacementModePerServer creates one Deployment per serverRef (legacy v0.3.x behavior).
	PlacementModePerServer PlacementMode = "per-server"
)

// KServeKind selects which KServe CRD KubeOcto reconciles when spec.backend is "kserve".
type KServeKind string

const (
	KServeKindInferenceService    KServeKind = "InferenceService"
	KServeKindLLMInferenceService KServeKind = "LLMInferenceService"
)

// KServeAdoptRef attaches KubeOcto in observe-only mode to an externally managed KServe CR.
type KServeAdoptRef struct {
	// Name of the existing InferenceService or LLMInferenceService in the same namespace.
	Name string `json:"name"`
	// ObserveOnly prevents KubeOcto from mutating the KServe CR spec (default: true when adoptExisting is set).
	// +optional
	ObserveOnly *bool `json:"observeOnly,omitempty"`
}

// KServeLLMConfig configures llm-d / Gateway API Inference Extension options for LLMInferenceService.
type KServeLLMConfig struct {
	// GatewayName references the Gateway API Gateway name (e.g., "selab").
	// +optional
	GatewayName string `json:"gatewayName,omitempty"`
	// GatewayNamespace references the Gateway namespace (e.g., "gateway-system").
	// +optional
	GatewayNamespace string `json:"gatewayNamespace,omitempty"`
	// InferencePoolName optionally references an existing InferencePool name.
	// +optional
	InferencePoolName string `json:"inferencePoolName,omitempty"`
	// EnableRouter enables the llm-d Endpoint Picker (EPP) prefix-cache-aware router.
	// +optional
	EnableRouter *bool `json:"enableRouter,omitempty"`
}

// KServeModelConfig configures how a Model is reconciled via KServe (InferenceService or LLMInferenceService).
type KServeModelConfig struct {
	// Kind selects "InferenceService" (default) or "LLMInferenceService".
	// +optional
	Kind KServeKind `json:"kind,omitempty"`

	// Runtime optionally names a KServe ServingRuntime or ClusterServingRuntime (e.g., "thor-vllm").
	// +optional
	Runtime string `json:"runtime,omitempty"`

	// ModelFormat optionally sets spec.predictor.model.modelFormat.name (default: "vllm" or "huggingface").
	// +optional
	ModelFormat string `json:"modelFormat,omitempty"`

	// StorageURI optionally sets spec.predictor.model.storageUri (e.g., "pvc://...", "hf://...", "s3://...").
	// +optional
	StorageURI string `json:"storageUri,omitempty"`

	// DeploymentMode sets the serving.kserve.io/deploymentMode annotation ("Standard" default | "Serverless").
	// +optional
	DeploymentMode string `json:"deploymentMode,omitempty"`

	// MinReplicas sets KServe predictor minReplicas (default: len(serverRefs) when loaded, 0 when unloaded).
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`

	// MaxReplicas sets KServe predictor maxReplicas (optional; defaults to minReplicas when omitted).
	// +optional
	MaxReplicas *int32 `json:"maxReplicas,omitempty"`

	// ScaleTarget sets KServe autoscaling target concurrency/utilization.
	// +optional
	ScaleTarget *int32 `json:"scaleTarget,omitempty"`

	// ScaleMetric sets KServe autoscaling metric (e.g., "concurrency", "rps", "cpu", "memory").
	// +optional
	ScaleMetric string `json:"scaleMetric,omitempty"`

	// LLM holds LLMInferenceService-specific Gateway API / llm-d router settings.
	// +optional
	LLM *KServeLLMConfig `json:"llm,omitempty"`

	// AdoptExisting attaches KubeOcto in observe-only mode to an externally managed KServe CR.
	// +optional
	AdoptExisting *KServeAdoptRef `json:"adoptExisting,omitempty"`

	// PredictorTemplate optionally provides a PodTemplateSpec (custom image, args, env, volumes, runtimeClassName)
	// used when deploying custom containers or overriding runtime defaults.
	// +optional
	PredictorTemplate *corev1.PodTemplateSpec `json:"predictorTemplate,omitempty"`

	// RolloutTimeout limits how long to wait for the KServe CR to become Ready before rollback (default: "25m").
	// +optional
	RolloutTimeout string `json:"rolloutTimeout,omitempty"`
}

// KubernetesModelConfig configures how a Model is reconciled as a Kubernetes Deployment.
type KubernetesModelConfig struct {
	// PlacementMode controls whether multiple serverRefs share one Deployment ("unified", v0.4.0 default)
	// or create one Deployment per server ("per-server", legacy v0.3.x behavior).
	// +optional
	PlacementMode PlacementMode `json:"placementMode,omitempty"`

	// DeploymentNames optionally overrides the Deployment name for specific ModelServer names (per-server mode).
	// Default name is "<model.Name>" (unified) or "<model.Name>-<serverName>" (per-server).
	// +optional
	DeploymentNames map[string]string `json:"deploymentNames,omitempty"`

	// DeploymentMetadata holds labels and annotations stamped on the managed Deployment(s).
	// Updating metadata does not restart pods.
	// +optional
	DeploymentMetadata *ObjectMetaTemplate `json:"deploymentMetadata,omitempty"`

	// Strategy overrides the Deployment update strategy (default: Recreate).
	// +optional
	Strategy *appsv1.DeploymentStrategy `json:"strategy,omitempty"`

	// Template is the standard Kubernetes PodTemplateSpec for the model workload.
	// KubeOcto automatically injects kubernetes.io/hostname from each ModelServer and app=<deploymentName>.
	Template corev1.PodTemplateSpec `json:"template"`

	// RolloutTimeout limits how long to wait for a Deployment to become Ready before triggering rollback (default: "25m").
	// +optional
	RolloutTimeout string `json:"rolloutTimeout,omitempty"`

	// FailFastOnMountError triggers automatic rollback after a 30s grace window when FailedMount or FailedAttachVolume
	// events are observed on rollout pods (default: true).
	// +optional
	FailFastOnMountError *bool `json:"failFastOnMountError,omitempty"`
}

// ModelServiceSpec configures an optional Kubernetes Service exposing the Model inside the cluster.
type ModelServiceSpec struct {
	// Enabled creates and reconciles a Kubernetes Service for this Model (default: false).
	Enabled bool `json:"enabled"`

	// Name overrides the Kubernetes Service name (default: metadata.name).
	// +optional
	Name string `json:"name,omitempty"`

	// Type sets the Kubernetes Service type (default: ClusterIP).
	// +optional
	Type corev1.ServiceType `json:"type,omitempty"`

	// Port is the Service port exposed to callers (default: spec.port).
	// +optional
	Port int32 `json:"port,omitempty"`

	// TargetPort is the container port routed to on backing pods (default: spec.port).
	// +optional
	TargetPort int32 `json:"targetPort,omitempty"`

	// Annotations are optional annotations stamped onto the managed Service.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// KVOffloadSpec configures declarative node-local NVMe / disk KV-cache offloading (e.g., via LMCache).
type KVOffloadSpec struct {
	// Enabled activates per-server KV cache offloading for this Model.
	Enabled bool `json:"enabled"`

	// Backend selects the offload backend: "lmcache-mp" (LMCacheMPConnector, recommended for LMCache 0.5.9+),
	// "lmcache" (single-process LMCACHE_LOCAL_DISK env vars), or "disk" (mount volume only).
	// +optional
	Backend string `json:"backend,omitempty"`

	// MPServerURL optionally sets the LMCache MP server address (e.g., "grpc://127.0.0.1:6555")
	// when Backend is "lmcache-mp".
	// +optional
	MPServerURL string `json:"mpServerURL,omitempty"`

	// StorageClassName selects the StorageClass for the per-server RWO PVC (e.g., "local-nvme" via local-path-provisioner).
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`

	// Size of the per-server KV offload PVC (default: "100Gi").
	// +optional
	Size string `json:"size,omitempty"`

	// MountPath inside the container (default: "/kv-cache").
	// +optional
	MountPath string `json:"mountPath,omitempty"`

	// MaxDiskGB caps the local disk KV cache footprint in GiB (optional; defaults to ~80% of Size if omitted).
	// +optional
	MaxDiskGB int32 `json:"maxDiskGB,omitempty"`

	// CPUBufferGB sets the LMCache CPU staging buffer size in GiB (default: 4; keep small on unified-memory GPU nodes).
	// +optional
	CPUBufferGB *int32 `json:"cpuBufferGB,omitempty"`

	// ChunkSize sets the LMCache KV chunk size in tokens (default: 256).
	// +optional
	ChunkSize int32 `json:"chunkSize,omitempty"`
}

// QualificationThresholds defines maximum allowable regression percentages against a baseline benchmark.
type QualificationThresholds struct {
	// MaxTTFTRegressionPercent is the maximum allowable p95 TTFT increase vs baseline (default: 15).
	// +optional
	MaxTTFTRegressionPercent *float64 `json:"maxTTFTRegressionPercent,omitempty"`

	// MaxThroughputRegressionPercent is the maximum allowable throughput decrease vs baseline (default: 10).
	// +optional
	MaxThroughputRegressionPercent *float64 `json:"maxThroughputRegressionPercent,omitempty"`

	// MaxQualityRegressionPercent is the maximum allowable quality score drop in percentage points vs baseline (default: 2).
	// +optional
	MaxQualityRegressionPercent *float64 `json:"maxQualityRegressionPercent,omitempty"`
}

// QualificationSpec configures automated benchmark-gated rollouts on a Model.
type QualificationSpec struct {
	// Enabled activates benchmark qualification after rollout + smoke tests pass.
	Enabled bool `json:"enabled"`

	// Suite selects the ModelBenchmark preset to run (default: "quick").
	// +optional
	Suite string `json:"suite,omitempty"`

	// BaselineBenchmarkRef names a completed ModelBenchmark in the same namespace to compare against.
	// When omitted, the qualification benchmark still must complete without errors.
	// +optional
	BaselineBenchmarkRef string `json:"baselineBenchmarkRef,omitempty"`

	// Thresholds sets regression tolerances against BaselineBenchmarkRef.
	// +optional
	Thresholds *QualificationThresholds `json:"thresholds,omitempty"`

	// RollbackOnFailure rolls back the Kubernetes Deployment when qualification fails (default: true).
	// +optional
	RollbackOnFailure *bool `json:"rollbackOnFailure,omitempty"`
}

// QualificationStatus records the latest benchmark qualification gate verdict.
type QualificationStatus struct {
	State         string       `json:"state,omitempty"` // Pending | Running | Qualified | Failed
	SpecHash      string       `json:"specHash,omitempty"`
	BenchmarkName string       `json:"benchmarkName,omitempty"`
	BaselineName  string       `json:"baselineName,omitempty"`
	Message       string       `json:"message,omitempty"`
	EvaluatedAt   *metav1.Time `json:"evaluatedAt,omitempty"`
}

// ModelProvenance pins immutable artifact digests and Hugging Face revisions for reproducible GitOps deploys.
type ModelProvenance struct {
	// HFRevision pins the Hugging Face repo commit SHA or tag (passed as --revision / HF_REVISION).
	// +optional
	HFRevision string `json:"hfRevision,omitempty"`

	// ImageDigest pins the container image digest (e.g., "sha256:...") when deploying Kubernetes models.
	// +optional
	ImageDigest string `json:"imageDigest,omitempty"`
}

// ModelSpec defines the desired state of a model across one or more ModelServers.
type ModelSpec struct {
	// Backend selects the Kubernetes workload backend: "kubernetes" (native Deployment, default) or "kserve".
	// +optional
	Backend ModelBackend `json:"backend,omitempty"`

	// Engine is a descriptive label for the serving runtime (e.g., "omlx", "vllm", "sglang", "tensorfold", "nim", "container").
	// +optional
	Engine string `json:"engine,omitempty"`

	// ModelID is the served model identifier (e.g., "Qwen3.8-Flash-Next", "gemma-4-26b-a4b-it-nvfp4").
	ModelID string `json:"modelId"`

	// SourceRepo optionally specifies the HuggingFace "org/repo" ID for pre-warming cache volumes
	// when the container args use a local path or alias.
	// +optional
	SourceRepo string `json:"sourceRepo,omitempty"`

	// Provenance optionally pins Hugging Face commit revision and container image digest for reproducibility.
	// +optional
	Provenance *ModelProvenance `json:"provenance,omitempty"`

	// CacheRef optionally attaches a managed ModelCache PVC (HF weights, kernel caches, HF_TOKEN) to this Model.
	// +optional
	CacheRef *CacheRefSpec `json:"cacheRef,omitempty"`

	// KVOffload optionally provisions a per-server node-local NVMe/disk PVC and injects LMCache KV offload settings.
	// +optional
	KVOffload *KVOffloadSpec `json:"kvOffload,omitempty"`

	// ServerRef references a single ModelServer in the same namespace.
	// +optional
	ServerRef string `json:"serverRef,omitempty"`

	// ServerRefs references one or more ModelServers in the same namespace.
	// +optional
	ServerRefs []string `json:"serverRefs,omitempty"`

	// State controls whether the model is loaded/running ("loaded"), "on-demand" (oMLX), or stopped ("unloaded").
	// +optional
	State ModelState `json:"state,omitempty"`

	// Replicas optionally sets desired Deployment replicas for Kubernetes models (enables HPA/KEDA via /scale subresource).
	// When nil, defaults to 1 for state=loaded and 0 for state=unloaded.
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// Port is the HTTP port the model serves on (used for smoke tests on Kubernetes workloads).
	// +optional
	Port int32 `json:"port,omitempty"`

	// SmokeTest optionally verifies the model after rollout and can trigger automatic rollback on failure.
	// +optional
	SmokeTest *SmokeTestSpec `json:"smokeTest,omitempty"`

	// Qualification optionally gates rollout promotion on a ModelBenchmark compared against a pinned baseline.
	// +optional
	Qualification *QualificationSpec `json:"qualification,omitempty"`

	// Service optionally creates a managed Kubernetes Service (ClusterIP by default) for this Model.
	// +optional
	Service *ModelServiceSpec `json:"service,omitempty"`

	// Omlx holds oMLX-specific configuration.
	// +optional
	Omlx *OmlxModelConfig `json:"omlx,omitempty"`

	// TensorFold holds TensorFold-specific configuration.
	// +optional
	TensorFold *TensorFoldModelConfig `json:"tensorfold,omitempty"`

	// RevisionHistoryLimit controls how many Model spec revisions are kept in status.revisions (default: 10, max: 20).
	// +optional
	RevisionHistoryLimit *int32 `json:"revisionHistoryLimit,omitempty"`

	// Kubernetes holds Kubernetes Deployment configuration for vLLM / NIM / containerized models.
	// +optional
	Kubernetes *KubernetesModelConfig `json:"kubernetes,omitempty"`

	// KServe holds KServe InferenceService / LLMInferenceService configuration when spec.backend is "kserve".
	// +optional
	KServe *KServeModelConfig `json:"kserve,omitempty"`
}

// ResolvedServerRefs returns the deduplicated list of target ModelServer names.
func (s ModelSpec) ResolvedServerRefs() []string {
	seen := make(map[string]struct{})
	var out []string
	if s.ServerRef != "" {
		seen[s.ServerRef] = struct{}{}
		out = append(out, s.ServerRef)
	}
	for _, ref := range s.ServerRefs {
		if ref == "" {
			continue
		}
		if _, ok := seen[ref]; !ok {
			seen[ref] = struct{}{}
			out = append(out, ref)
		}
	}
	return out
}

// ServerModelStatus reports per-server status for a Model.
type ServerModelStatus struct {
	Server         string `json:"server"`
	DeploymentName string `json:"deploymentName,omitempty"`
	Address        string `json:"address,omitempty"`
	Phase          string `json:"phase"`
	Ready          bool   `json:"ready"`
	Loaded         bool   `json:"loaded"`
	SmokeStatus    string `json:"smokeStatus,omitempty"`
	Message        string `json:"message,omitempty"`
}

// ModelRevision records a historical ModelSpec snapshot for diffing and one-click manual rollback.
type ModelRevision struct {
	Revision  int32       `json:"revision"`
	SpecHash  string      `json:"specHash"`
	Timestamp metav1.Time `json:"timestamp"`
	Summary   string      `json:"summary,omitempty"`
	Outcome   string      `json:"outcome,omitempty"`
	SpecJSON  string      `json:"specJSON,omitempty"`
}

// ModelStatus reports the observed state of a Model across its target servers.
type ModelStatus struct {
	Phase              string               `json:"phase,omitempty"`
	Ready              bool                 `json:"ready"`
	Loaded             bool                 `json:"loaded"`
	Replicas           int32                `json:"replicas,omitempty"`
	Selector           string               `json:"selector,omitempty"`
	Pinned             bool                `json:"pinned,omitempty"`
	ModelType          string              `json:"modelType,omitempty"`
	Size               string              `json:"size,omitempty"`
	KVCacheUsage       string              `json:"kvCacheUsage,omitempty"`
	SmokeStatus        string              `json:"smokeStatus,omitempty"`
	ServiceEndpoint    string              `json:"serviceEndpoint,omitempty"`
	DownloadTaskID     string              `json:"downloadTaskId,omitempty"`
	DownloadProgress   int                 `json:"downloadProgress,omitempty"`
	ObservedSpecHash   string              `json:"observedSpecHash,omitempty"`
	LastGoodSpecHash   string              `json:"lastGoodSpecHash,omitempty"`
	RolledBackSpecHash string              `json:"rolledBackSpecHash,omitempty"`
	ServerList         string              `json:"serverList,omitempty"`
	Servers            []ServerModelStatus `json:"servers,omitempty"`
	Message            string              `json:"message,omitempty"`
	LastSyncTime       *metav1.Time        `json:"lastSyncTime,omitempty"`
	Conditions         []metav1.Condition   `json:"conditions,omitempty"`
	Revisions          []ModelRevision      `json:"revisions,omitempty"`
	Qualification      *QualificationStatus `json:"qualification,omitempty"`
}

// Model declares a model managed by KubeOcto on one or more ModelServers.
type Model struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelSpec   `json:"spec,omitempty"`
	Status ModelStatus `json:"status,omitempty"`
}

// ModelList contains a list of Model.
type ModelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Model `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Model{}, &ModelList{})
}
