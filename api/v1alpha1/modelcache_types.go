package v1alpha1

import (
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CacheReclaimPolicy controls what happens to the managed PVC when a ModelCache CR is deleted.
type CacheReclaimPolicy string

const (
	// CacheReclaimRetain keeps the underlying PVC intact when the ModelCache CR is deleted (default).
	CacheReclaimRetain CacheReclaimPolicy = "Retain"
	// CacheReclaimDelete deletes the managed PVC when the ModelCache CR is deleted (never deletes adopted PVCs).
	CacheReclaimDelete CacheReclaimPolicy = "Delete"
)

// CacheRefSpec attaches a ModelCache volume to a Model or ModelBenchmark.
type CacheRefSpec struct {
	// Name of the ModelCache CR in the same namespace.
	Name string `json:"name"`

	// MountPath inside the container (default: "/cache").
	// +optional
	MountPath string `json:"mountPath,omitempty"`

	// MountKernels exports arch-scoped TRITON_CACHE_DIR, VLLM_CACHE_ROOT, FLASHINFER_WORKSPACE_BASE,
	// TORCHINDUCTOR_CACHE_DIR, and CUDA_CACHE_PATH under <mountPath>/kernels/<arch> (default: true).
	// +optional
	MountKernels *bool `json:"mountKernels,omitempty"`

	// InjectHFToken injects HF_TOKEN from ModelCache.spec.hfTokenSecretRef via secretKeyRef
	// and sets HF_XET_HIGH_PERFORMANCE=1 (default: true).
	// +optional
	InjectHFToken *bool `json:"injectHFToken,omitempty"`
}

// ModelCacheStorageSpec defines how the underlying PVC is allocated or adopted.
type ModelCacheStorageSpec struct {
	// Size of the PVC to allocate (e.g., "200Gi", "500Gi"). Required unless ExistingPVC is set.
	// +optional
	Size string `json:"size,omitempty"`

	// StorageClassName selects the Kubernetes StorageClass (uses cluster default when omitted).
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`

	// AccessModes for the PVC (default: ["ReadWriteMany"] when omitted; "ReadWriteOnce" for single-node NVMe).
	// +optional
	AccessModes []string `json:"accessModes,omitempty"`

	// ExistingPVC adopts an already-existing PVC in the same namespace instead of creating one.
	// Adopted PVCs are never deleted when the ModelCache CR is deleted.
	// +optional
	ExistingPVC string `json:"existingPVC,omitempty"`

	// ReclaimPolicy controls whether a KubeOcto-created PVC is kept ("Retain", default) or deleted ("Delete")
	// when this ModelCache CR is removed.
	// +optional
	ReclaimPolicy CacheReclaimPolicy `json:"reclaimPolicy,omitempty"`

	// ServerRef optionally pins node-local (RWO / WaitForFirstConsumer) pre-warm, scan, and prune Jobs
	// to the Kubernetes node backing the referenced ModelServer in the same namespace.
	// +optional
	ServerRef string `json:"serverRef,omitempty"`

	// NodeName optionally pins node-local (RWO / WaitForFirstConsumer) Jobs to a specific Kubernetes node
	// (overrides ServerRef when both are set).
	// +optional
	NodeName string `json:"nodeName,omitempty"`
}

// ModelCacheContentsSpec declares what artifacts should be cached and optionally pre-warmed.
type ModelCacheContentsSpec struct {
	// Models lists HuggingFace model repo IDs to pre-warm (e.g., ["Qwen/Qwen4-35B-A3B-FP8"]).
	// +optional
	Models []string `json:"models,omitempty"`

	// Datasets lists HuggingFace / lm-eval dataset IDs to pre-warm (e.g., ["openai/gsm8k", "google/IFEval"]).
	// +optional
	Datasets []string `json:"datasets,omitempty"`

	// CacheLmEvalWheels pre-downloads lm-eval[api,ifeval,math] wheels into /cache/pip/wheels for fast offline startup.
	// +optional
	CacheLmEvalWheels bool `json:"cacheLmEvalWheels,omitempty"`

	// IncludeKernels prepares kernel cache directories under /cache/kernels (default: true).
	// +optional
	IncludeKernels *bool `json:"includeKernels,omitempty"`
}

// ModelCachePrewarmSpec configures the pre-warm Kubernetes Job.
type ModelCachePrewarmSpec struct {
	// Auto automatically runs a pre-warm Job whenever spec.contents changes (default: false).
	// +optional
	Auto bool `json:"auto,omitempty"`

	// Image overrides the container image used for pre-warm Jobs (default: "python:3.11-slim").
	// +optional
	Image string `json:"image,omitempty"`

	// TriggerNonce can be bumped (e.g. timestamp) to trigger an on-demand pre-warm Job.
	// +optional
	TriggerNonce string `json:"triggerNonce,omitempty"`
}

// ModelCacheBackend selects the storage backend for a ModelCache CR.
type ModelCacheBackend string

const (
	// ModelCacheBackendPVC provisions or adopts a Kubernetes PersistentVolumeClaim (default).
	ModelCacheBackendPVC ModelCacheBackend = "pvc"
	// ModelCacheBackendKServeLocalModel reconciles a KServe LocalModelCache CR for node-local NVMe pre-caching.
	ModelCacheBackendKServeLocalModel ModelCacheBackend = "kserve-localmodelcache"
)

// KServeLocalModelConfig configures a KServe LocalModelCache when spec.backend is "kserve-localmodelcache".
type KServeLocalModelConfig struct {
	// SourceModelURI is the model URI to pre-cache on local nodes (e.g., "hf://Qwen/Qwen3-8B", "s3://...").
	SourceModelURI string `json:"sourceModelUri"`
	// ModelSize is the estimated disk reservation on local NVMe (e.g., "40Gi").
	ModelSize string `json:"modelSize"`
	// NodeGroups lists KServe LocalModelNodeGroup names to pre-cache onto (default: ["default"]).
	// +optional
	NodeGroups []string `json:"nodeGroups,omitempty"`
}

// ModelCacheSpec defines the desired state of a managed cache volume.
type ModelCacheSpec struct {
	// Backend selects "pvc" (default) or "kserve-localmodelcache".
	// +optional
	Backend ModelCacheBackend `json:"backend,omitempty"`

	// Storage configures PVC allocation or existing PVC adoption (when Backend is "pvc").
	// +optional
	Storage ModelCacheStorageSpec `json:"storage,omitempty"`

	// KServeLocalModel configures KServe LocalModelCache when Backend is "kserve-localmodelcache".
	// +optional
	KServeLocalModel *KServeLocalModelConfig `json:"kserveLocalModel,omitempty"`

	// HFTokenSecretRef optionally references a Secret containing a HuggingFace token for gated repos and faster pulls.
	// +optional
	HFTokenSecretRef *SecretKeyRef `json:"hfTokenSecretRef,omitempty"`

	// Contents lists models, datasets, pip wheels, and kernel caches managed in this volume.
	// +optional
	Contents *ModelCacheContentsSpec `json:"contents,omitempty"`

	// Prewarm configures on-demand or automatic pre-warming Jobs.
	// +optional
	Prewarm *ModelCachePrewarmSpec `json:"prewarm,omitempty"`
}

// CachedArtifact records a cached model, dataset, or wheelhouse discovered on the PVC.
type CachedArtifact struct {
	Kind      string `json:"kind"` // "model" | "dataset" | "wheels" | "kernels"
	ID        string `json:"id"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	SizeHuman string `json:"sizeHuman,omitempty"`
}

// ModelCacheStatus reflects the live state of the PVC, pre-warm Jobs, and attached workloads.
type ModelCacheStatus struct {
	// Phase is Pending, Bound, Warming, Ready, or Failed.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Ready is true when the underlying PVC is Bound.
	Ready bool `json:"ready"`

	// PVCName is the bound or pending PersistentVolumeClaim name.
	// +optional
	PVCName string `json:"pvcName,omitempty"`

	// Adopted is true when ExistingPVC was used instead of creating a new PVC.
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// StorageClassName is the resolved StorageClass of the PVC.
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`

	// NodeName is the resolved pinned or bound Kubernetes node for node-local (WaitForFirstConsumer / RWO) caches.
	// +optional
	NodeName string `json:"nodeName,omitempty"`

	// Capacity is the bound PVC capacity (e.g., "500Gi").
	// +optional
	Capacity string `json:"capacity,omitempty"`

	// UsedHuman is the human-readable disk usage reported by the latest pre-warm Job (e.g., "58.2 GiB").
	// +optional
	UsedHuman string `json:"usedHuman,omitempty"`

	// AccessModes are the effective access modes of the PVC (e.g., ["ReadWriteMany"]).
	// +optional
	AccessModes []string `json:"accessModes,omitempty"`

	// HFTokenConfigured is true when spec.hfTokenSecretRef is set.
	// +optional
	HFTokenConfigured bool `json:"hfTokenConfigured,omitempty"`

	// HFTokenSource describes the Secret reference (never the secret value).
	// +optional
	HFTokenSource string `json:"hfTokenSource,omitempty"`

	// CachedItems lists cached models, datasets, and wheelhouses reported by pre-warm Jobs.
	// +optional
	CachedItems []CachedArtifact `json:"cachedItems,omitempty"`

	// AttachedModels lists Model CR names in this namespace referencing this ModelCache.
	// +optional
	AttachedModels []string `json:"attachedModels,omitempty"`

	// AttachedBenchmarks lists ModelBenchmark CR names in this namespace referencing this ModelCache.
	// +optional
	AttachedBenchmarks []string `json:"attachedBenchmarks,omitempty"`

	// LastWarmJobName is the name of the latest pre-warm Kubernetes Job.
	// +optional
	LastWarmJobName string `json:"lastWarmJobName,omitempty"`

	// LastWarmNonce tracks the last processed spec.prewarm.triggerNonce.
	// +optional
	LastWarmNonce string `json:"lastWarmNonce,omitempty"`

	// LastWarmStatus is Running, Succeeded, or Failed.
	// +optional
	LastWarmStatus string `json:"lastWarmStatus,omitempty"`

	// LastWarmTime is when the last pre-warm Job completed.
	// +optional
	LastWarmTime *metav1.Time `json:"lastWarmTime,omitempty"`

	// Message summarizes the current status or last error.
	// +optional
	Message string `json:"message,omitempty"`

	// Conditions records standard Kubernetes conditions.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=mcache
type ModelCache struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelCacheSpec   `json:"spec,omitempty"`
	Status ModelCacheStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ModelCacheList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelCache `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelCache{}, &ModelCacheList{})
}

var hfRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// IsValidHFRepoID returns true if s looks like a HuggingFace "org/repo" identifier (and not a filesystem path).
func IsValidHFRepoID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.Contains(s, "://") {
		return false
	}
	return hfRepoPattern.MatchString(s)
}

// DetectHFRepo inspects an existing Model CR to auto-detect its HuggingFace "org/repo" ID in priority order:
// 1) spec.sourceRepo, 2) spec.omlx.hfRepo, 3) container command/args (--model or positional after serve/run),
// 4) container env (HF_MODEL_ID, MODEL_ID, MODEL_NAME, VLLM_MODEL, HUGGING_FACE_HUB_MODEL, TGI_MODEL_ID, SGLANG_MODEL_PATH, HF_REPO),
// 5) spec.modelId.
func DetectHFRepo(m *Model) string {
	if m == nil {
		return ""
	}
	if IsValidHFRepoID(m.Spec.SourceRepo) {
		return strings.TrimSpace(m.Spec.SourceRepo)
	}
	if m.Spec.Omlx != nil && IsValidHFRepoID(m.Spec.Omlx.HFRepo) {
		return strings.TrimSpace(m.Spec.Omlx.HFRepo)
	}
	if m.Spec.Kubernetes != nil {
		for _, c := range m.Spec.Kubernetes.Template.Spec.Containers {
			for _, tokens := range [][]string{c.Args, c.Command} {
				if repo := detectHFRepoFromTokens(tokens); repo != "" {
					return repo
				}
			}
			for _, e := range c.Env {
				switch e.Name {
				case "HF_MODEL_ID", "MODEL_ID", "MODEL_NAME", "VLLM_MODEL",
					"HUGGING_FACE_HUB_MODEL", "TGI_MODEL_ID", "SGLANG_MODEL_PATH", "HF_REPO":
					if IsValidHFRepoID(e.Value) {
						return strings.TrimSpace(e.Value)
					}
				}
			}
		}
	}
	if IsValidHFRepoID(m.Spec.ModelID) {
		return strings.TrimSpace(m.Spec.ModelID)
	}
	return ""
}

func detectHFRepoFromTokens(tokens []string) string {
	// Pass 1: explicit --model <repo> or --model=<repo>
	for i, a := range tokens {
		if a == "--model" && i+1 < len(tokens) && IsValidHFRepoID(tokens[i+1]) {
			return strings.TrimSpace(tokens[i+1])
		}
		if strings.HasPrefix(a, "--model=") {
			v := strings.TrimPrefix(a, "--model=")
			if IsValidHFRepoID(v) {
				return strings.TrimSpace(v)
			}
		}
	}
	// Pass 2: first positional arg after skipping flags and common runner subcommands
	for _, a := range tokens {
		if strings.HasPrefix(a, "-") {
			continue
		}
		switch strings.ToLower(a) {
		case "vllm", "serve", "run", "python", "python3", "sglang", "tensorfold", "sh", "bash":
			continue
		}
		if IsValidHFRepoID(a) {
			return strings.TrimSpace(a)
		}
		break
	}
	return ""
}
