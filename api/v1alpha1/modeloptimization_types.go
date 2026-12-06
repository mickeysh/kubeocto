package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OptimizationConstraints defines hard pass/fail guardrails for candidate trials.
type OptimizationConstraints struct {
	MaxTTFTP95Ms         float64 `json:"maxTTFTP95Ms,omitempty"`
	MinQualityScore      float64 `json:"minQualityScore,omitempty"`
	MaxMemoryUtilization float64 `json:"maxMemoryUtilization,omitempty"`
}

// OptimizationSearchSpace defines the bounded parameter grid explored by ModelOptimization.
type OptimizationSearchSpace struct {
	// Kubernetes GPU (vLLM / SGLang) search dimensions
	GPUMemoryUtilization []string `json:"gpuMemoryUtilization,omitempty"`
	MaxNumSeqs           []int    `json:"maxNumSeqs,omitempty"`
	KVCacheDtype         []string `json:"kvCacheDtype,omitempty"`
	PrefixCaching        []bool   `json:"prefixCaching,omitempty"`
	// Apple Silicon (oMLX) search dimensions
	MaxContextWindow   []int    `json:"maxContextWindow,omitempty"`
	EnableThinking     []bool   `json:"enableThinking,omitempty"`
	Qwen4PleSSDOffload []bool   `json:"qwen4PleSSDOffload,omitempty"`
	Temperature        []string `json:"temperature,omitempty"`
	MaxTrials          int      `json:"maxTrials,omitempty"`
}

// ModelOptimizationSpec defines an automated parameter tuning run against a target Model.
type ModelOptimizationSpec struct {
	// ModelRef is the target Model CR name in the same namespace.
	ModelRef string `json:"modelRef"`
	// ServerRef optionally pins trials to a specific ModelServer.
	ServerRef string `json:"serverRef,omitempty"`
	// Objective is maximize-throughput | minimize-ttft | maximize-goodput (default: maximize-throughput).
	Objective string `json:"objective,omitempty"`
	// BenchmarkSuite is the ModelBenchmark suite run per trial (default: quick).
	BenchmarkSuite string `json:"benchmarkSuite,omitempty"`
	// Constraints defines optional guardrails candidates must satisfy.
	Constraints *OptimizationConstraints `json:"constraints,omitempty"`
	// SearchSpace defines the parameter values to sweep across isolated trial Deployments.
	SearchSpace OptimizationSearchSpace `json:"searchSpace"`
	// AutoApply automatically promotes the winning trial as a new Model revision on completion (default: false).
	AutoApply bool `json:"autoApply,omitempty"`
	// ApplyTrialIndex triggers applying a specific completed trial index to the target Model.
	ApplyTrialIndex *int `json:"applyTrialIndex,omitempty"`
}

// OptimizationTrialParams records the concrete engine flags or oMLX settings applied to a single trial.
type OptimizationTrialParams struct {
	GPUMemoryUtilization string `json:"gpuMemoryUtilization,omitempty"`
	MaxNumSeqs           int    `json:"maxNumSeqs,omitempty"`
	KVCacheDtype         string `json:"kvCacheDtype,omitempty"`
	PrefixCaching        *bool  `json:"prefixCaching,omitempty"`
	MaxContextWindow     int    `json:"maxContextWindow,omitempty"`
	EnableThinking       *bool  `json:"enableThinking,omitempty"`
	Qwen4PleSSDOffload   *bool  `json:"qwen4PleSSDOffload,omitempty"`
	Temperature          string `json:"temperature,omitempty"`
}

// OptimizationTrialResult captures measured metrics and constraint status for one trial.
type OptimizationTrialResult struct {
	Index           int                     `json:"index"`
	Params          OptimizationTrialParams `json:"params"`
	BenchmarkRef    string                  `json:"benchmarkRef,omitempty"`
	Phase           string                  `json:"phase"` // Pending | Running | Succeeded | Failed
	DecodeTokPerSec float64                 `json:"decodeTokPerSec,omitempty"`
	PeakTokPerSec   float64                 `json:"peakTokPerSec,omitempty"`
	TTFTP95Ms       float64                 `json:"ttftP95Ms,omitempty"`
	QualityScore    float64                 `json:"qualityScore,omitempty"`
	GoodputRPS      float64                 `json:"goodputRPS,omitempty"`
	Score           float64                 `json:"score,omitempty"`
	ConstraintsMet  bool                    `json:"constraintsMet"`
	ParetoOptimal   bool                    `json:"paretoOptimal"`
	Message         string                  `json:"message,omitempty"`
}

// ModelOptimizationStatus records progress, trial outcomes, and winning candidate.
type ModelOptimizationStatus struct {
	Phase            string                    `json:"phase,omitempty"` // Pending | Running | Completed | Applied | Failed
	CurrentTrial     int                       `json:"currentTrial,omitempty"`
	TotalTrials      int                       `json:"totalTrials,omitempty"`
	Trials           []OptimizationTrialResult `json:"trials,omitempty"`
	RecommendedTrial *int                      `json:"recommendedTrial,omitempty"`
	AppliedTrial     *int                      `json:"appliedTrial,omitempty"`
	AppliedRevision  string                    `json:"appliedRevision,omitempty"`
	StartedAt        *metav1.Time              `json:"startedAt,omitempty"`
	CompletedAt      *metav1.Time              `json:"completedAt,omitempty"`
	Message          string                    `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// ModelOptimization automates bounded parameter sweeps and Pareto candidate selection for a Model.
type ModelOptimization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelOptimizationSpec   `json:"spec,omitempty"`
	Status ModelOptimizationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ModelOptimizationList contains a list of ModelOptimization.
type ModelOptimizationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelOptimization `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelOptimization{}, &ModelOptimizationList{})
}

