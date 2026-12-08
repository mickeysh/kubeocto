package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BenchmarkPerfSpec configures the streaming throughput and latency sweep.
type BenchmarkPerfSpec struct {
	// Concurrency lists the concurrency levels to sweep (default: [1, 4, 8]).
	// +optional
	Concurrency []int `json:"concurrency,omitempty"`

	// PromptTokens is the approximate synthetic prompt length in tokens (default: 512).
	// +optional
	PromptTokens int `json:"promptTokens,omitempty"`

	// OutputTokens is max_tokens per request during the perf sweep (default: 256).
	// +optional
	OutputTokens int `json:"outputTokens,omitempty"`

	// RequestsPerLevel is the number of requests executed at each concurrency level (default: 4).
	// +optional
	RequestsPerLevel int `json:"requestsPerLevel,omitempty"`

	// WarmupRequests is the number of unmeasured warmup requests before sweeping (default: 1).
	// +optional
	WarmupRequests int `json:"warmupRequests,omitempty"`

	// DomainSplitC1 runs tagged C1 probes across Code, Math, and Prose at T=0.0 (Reasoning None).
	// +optional
	DomainSplitC1 bool `json:"domainSplitC1,omitempty"`

	// IncludeReasoningC1 also runs a C1 Reasoning Low (T=1.0) pass when DomainSplitC1 is enabled.
	// +optional
	IncludeReasoningC1 bool `json:"includeReasoningC1,omitempty"`

	// ScrapeMTPMetrics delta-scrapes vLLM /metrics before and after the perf sweep to report
	// speculative decoding / MTP acceptance rate and mean accepted length (default: true).
	// +optional
	ScrapeMTPMetrics *bool `json:"scrapeMTPMetrics,omitempty"`
}

// BenchmarkLongContextSpec configures a salted cold-prefill & multi-key retrieval benchmark.
type BenchmarkLongContextSpec struct {
	// Enabled activates the long-context cold-prefill retrieval stage.
	Enabled bool `json:"enabled,omitempty"`

	// TargetTokens is the approximate input context length in tokens (e.g., 65536, 131072, 262144, 524288).
	// +optional
	TargetTokens int `json:"targetTokens,omitempty"`

	// NumKeys is the number of exact random keys embedded at evenly spaced depths (default: 3).
	// +optional
	NumKeys int `json:"numKeys,omitempty"`

	// ReservedOutputTokens sets max_tokens for the retrieval completion (default: 512).
	// +optional
	ReservedOutputTokens int `json:"reservedOutputTokens,omitempty"`
}

// BenchmarkQualitySpec configures the deterministic embedded quality evaluation suites.
type BenchmarkQualitySpec struct {
	// Depth selects the embedded suite size: "quick" (~10 cases), "standard" (~25 cases), or "deep" (~56 cases).
	// +optional
	Depth string `json:"depth,omitempty"`

	// Categories selects quality suites to run: reasoning, coding, json, instruction, rag, knowledge, needle.
	// Defaults to all 7 when empty.
	// +optional
	Categories []string `json:"categories,omitempty"`

	// ContextLengths sets the token lengths for needle-in-haystack tests (default: [4096, 16384]).
	// +optional
	ContextLengths []int `json:"contextLengths,omitempty"`
}

// BenchmarkLMEvalSpec configures an official EleutherAI lm-evaluation-harness Kubernetes Job run.
type BenchmarkLMEvalSpec struct {
	// Tasks lists official lm-eval task names (e.g. ["gsm8k", "ifeval", "mmlu_pro", "bbh"]).
	// +optional
	Tasks []string `json:"tasks,omitempty"`

	// Limit caps the number of samples evaluated per task (default: 50; set 0 for full dataset).
	// +optional
	Limit int `json:"limit,omitempty"`

	// MaxGenToks sets --gen_kwargs max_gen_toks for generative tasks (default: 4096 for reasoning models).
	// +optional
	MaxGenToks int `json:"maxGenToks,omitempty"`

	// NumFewshot sets the number of few-shot examples (optional).
	// +optional
	NumFewshot *int `json:"numFewshot,omitempty"`

	// Image is the container image used for the lm-eval Job (default: "python:3.11-slim").
	// +optional
	Image string `json:"image,omitempty"`

	// CachePVC optionally mounts an existing PersistentVolumeClaim at /cache/huggingface to cache datasets.
	// +optional
	CachePVC string `json:"cachePVC,omitempty"`

	// HFTokenSecretRef optionally provides a HuggingFace token for gated datasets (e.g. gpqa_diamond).
	// +optional
	HFTokenSecretRef *SecretKeyRef `json:"hfTokenSecretRef,omitempty"`

	// IncludePerf also runs KubeOcto's streaming performance sweep alongside lm-eval (default: true).
	// +optional
	IncludePerf *bool `json:"includePerf,omitempty"`
}

// BenchmarkKVCacheSpec configures a KV-cache tier benchmark comparing cold prefill vs. warm prefix reuse.
type BenchmarkKVCacheSpec struct {
	Enabled            bool   `json:"enabled,omitempty"`
	TierLabel          string `json:"tierLabel,omitempty"`          // e.g. "gpu-prefix", "cpu-ram", "local-nvme", "shared-nfs"
	ContextLengths     []int  `json:"contextLengths,omitempty"`     // default: [8192, 16384, 32768]
	Repeats            int    `json:"repeats,omitempty"`            // warm replays per context length (default: 3)
	Concurrency        int    `json:"concurrency,omitempty"`        // concurrent warm replays (default: 1)
	ReservedOutputToks int    `json:"reservedOutputTokens,omitempty"` // default: 64
	// EvictMode controls cache eviction between cold prefills and warm replays:
	// "none" (default: immediate GPU prefix cache test), "pod-restart" (restart target K8s pod to wipe
	// GPU HBM, CPU RAM, and OS page cache for true disk-spill testing), or "reset-api" (POST /reset_prefix_cache).
	EvictMode         string `json:"evictMode,omitempty"`
	ColdSettleSeconds int    `json:"coldSettleSeconds,omitempty"` // settle wait after cold prefills before eviction (default: 3 when evictMode != none)
}

// BenchmarkKVCachePoint holds cold vs warm KV-cache metrics at a single context length.
type BenchmarkKVCachePoint struct {
	ContextTokens       int     `json:"contextTokens"`
	ColdTTFTMs          float64 `json:"coldTTFTMs"`
	WarmTTFTMs          float64 `json:"warmTTFTMs"`
	SpeedupFactor       float64 `json:"speedupFactor"`
	PrefillSavedPct     float64 `json:"prefillSavedPct"`
	RetrievalTokPerSec  float64 `json:"retrievalTokPerSec"`
	EstimatedHitRatePct float64 `json:"estimatedHitRatePct"`
	// VerifiedSource reports the dominant cache tier observed via vLLM /metrics ("disk", "host", "device", "mixed").
	VerifiedSource  string `json:"verifiedSource,omitempty"`
	DiskHitTokens   int64  `json:"diskHitTokens,omitempty"`
	HostHitTokens   int64  `json:"hostHitTokens,omitempty"`
	DeviceHitTokens int64  `json:"deviceHitTokens,omitempty"`
	LoadBytes       int64  `json:"loadBytes,omitempty"`
	StoreBytes      int64  `json:"storeBytes,omitempty"`
}

// BenchmarkKVCacheResult aggregates KV-cache tier benchmark results.
type BenchmarkKVCacheResult struct {
	TierLabel            string                  `json:"tierLabel,omitempty"`
	EvictMode            string                  `json:"evictMode,omitempty"`
	VerifiedSource       string                  `json:"verifiedSource,omitempty"`
	TotalLoadBytes       int64                   `json:"totalLoadBytes,omitempty"`
	TotalStoreBytes      int64                   `json:"totalStoreBytes,omitempty"`
	AvgSpeedupFactor     float64                 `json:"avgSpeedupFactor"`
	AvgPrefillSavedPct   float64                 `json:"avgPrefillSavedPct"`
	PeakRetrievalTokPerS float64                 `json:"peakRetrievalTokPerSec"`
	Points               []BenchmarkKVCachePoint `json:"points,omitempty"`
}

// BenchmarkWorkloadSpec configures realistic workload arrival-rate simulation and SLO goodput.
type BenchmarkWorkloadSpec struct {
	Profile                string  `json:"profile,omitempty"`                // rag | agent | coding | doc-processing | chat
	ArrivalRateRPS         float64 `json:"arrivalRateRPS,omitempty"`         // target requests/sec (default: 1.0)
	TotalRequests          int     `json:"totalRequests,omitempty"`          // total simulated requests (default: 12)
	SharedPrefixRatio      float64 `json:"sharedPrefixRatio,omitempty"`      // 0..1 fraction of prompt shared across requests
	TTFTBudgetMs           float64 `json:"ttftBudgetMs,omitempty"`           // SLO TTFT budget in ms (default: 2000)
	TPOTBudgetMs           float64 `json:"tpotBudgetMs,omitempty"`           // SLO TPOT budget in ms (default: 50)
	CustomDatasetConfigMap string  `json:"customDatasetConfigMap,omitempty"` // optional ConfigMap with prompts.jsonl
	ServerWatts            float64 `json:"serverWatts,omitempty"`            // optional power draw in watts for energy/token
	CostPerHourUSD         float64 `json:"costPerHourUSD,omitempty"`         // optional hourly infra cost for $/1M tokens
}

// BenchmarkWorkloadResult reports realistic workload throughput, SLO goodput, energy, and cost.
type BenchmarkWorkloadResult struct {
	Profile            string  `json:"profile,omitempty"`
	TotalRequests      int     `json:"totalRequests"`
	SuccessfulRequests int     `json:"successfulRequests"`
	SLOMetRequests     int     `json:"sloMetRequests"`
	SLOCompliancePct   float64 `json:"sloCompliancePct"`
	GoodputRPS         float64 `json:"goodputRPS"`
	TTFTP50Ms          float64 `json:"ttftP50Ms"`
	TTFTP95Ms          float64 `json:"ttftP95Ms"`
	TPOTP50Ms          float64 `json:"tpotP50Ms"`
	TPOTP95Ms          float64 `json:"tpotP95Ms"`
	OutputTokensTotal  int64   `json:"outputTokensTotal"`
	EnergyJPerToken    float64 `json:"energyJPerToken,omitempty"`
	CostPer1MTokensUSD float64 `json:"costPer1MTokensUSD,omitempty"`
}

// S3ArtifactConfig configures optional S3-compatible or Kubernetes COSI artifact upload.
type S3ArtifactConfig struct {
	Endpoint             string        `json:"endpoint,omitempty"`
	Bucket               string        `json:"bucket,omitempty"`
	Prefix               string        `json:"prefix,omitempty"`
	Region               string        `json:"region,omitempty"`
	CredentialsSecretRef *SecretKeyRef `json:"credentialsSecretRef,omitempty"` // Secret with access_key / secret_key
	// SaveTelemetry enables per-request telemetry offload (requests.parquet or requests.jsonl) alongside reports.
	// +optional
	SaveTelemetry *bool `json:"saveTelemetry,omitempty"`
	// TelemetryFormat selects "parquet" (default) or "jsonl" for per-request telemetry offload.
	// +optional
	TelemetryFormat string `json:"telemetryFormat,omitempty"`
}

// BenchmarkRunnerSpec configures an external pluggable benchmark runner Kubernetes Job.
type BenchmarkRunnerSpec struct {
	Image          string            `json:"image"`
	Command        []string          `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	ArtifactUpload *S3ArtifactConfig `json:"artifactUpload,omitempty"`
}

// BenchmarkArtifactsStatus stores S3 URIs of offloaded raw benchmark results and reports.
type BenchmarkArtifactsStatus struct {
	RawResultsURI string `json:"rawResultsURI,omitempty"`
	ReportURI     string `json:"reportURI,omitempty"`
	TelemetryURI  string `json:"telemetryURI,omitempty"`
}

// ModelBenchmarkSpec defines a benchmark run against a Model managed by KubeOcto.
type ModelBenchmarkSpec struct {
	// ModelRef is the name of the Model CR in the same namespace to benchmark.
	ModelRef string `json:"modelRef"`

	// ServerRef optionally pins the benchmark to a specific ModelServer when Model spans multiple servers.
	// +optional
	ServerRef string `json:"serverRef,omitempty"`

	// CacheRef optionally mounts a managed ModelCache PVC (HF datasets, lm-eval pip wheels, HF_TOKEN) into lm-eval Jobs.
	// +optional
	CacheRef *CacheRefSpec `json:"cacheRef,omitempty"`

	// Suite selects a preset: "standard", "deep", "field-report", "full-qualification", "perf", "quality", "quick", or "lm-eval".
	// +optional
	Suite string `json:"suite,omitempty"`

	// Tag is an optional label/note (e.g. "MTP-2 · NVFP4 draft", "vllm-fp8") for comparing configurations.
	// +optional
	Tag string `json:"tag,omitempty"`

	// Performance configures the throughput & latency sweep.
	// +optional
	Performance *BenchmarkPerfSpec `json:"performance,omitempty"`

	// LongContext configures the salted cold-prefill & exact-key retrieval stage.
	// +optional
	LongContext *BenchmarkLongContextSpec `json:"longContext,omitempty"`

	// Quality configures the deterministic quality evaluation suites.
	// +optional
	Quality *BenchmarkQualitySpec `json:"quality,omitempty"`

	// LMEval configures an official EleutherAI lm-evaluation-harness Job when suite is "lm-eval".
	// +optional
	LMEval *BenchmarkLMEvalSpec `json:"lmEval,omitempty"`

	// KVCache configures the KV-cache tier benchmark comparing cold prefill vs warm prefix hits.
	// +optional
	KVCache *BenchmarkKVCacheSpec `json:"kvCache,omitempty"`

	// Workload configures realistic workload simulation (RAG/Agent/Coding/Doc/Chat) and SLO goodput.
	// +optional
	Workload *BenchmarkWorkloadSpec `json:"workload,omitempty"`

	// Runner configures an external pluggable Job runner and optional S3 artifact offload.
	// +optional
	Runner *BenchmarkRunnerSpec `json:"runner,omitempty"`

	// AuthSecretRef optionally overrides the Bearer token Secret. When omitted, KubeOcto
	// automatically reuses Model.spec.smokeTest.authSecretRef or ModelServer.spec.omlx.authSecretRef.
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`

	// Timeout limits the total duration of the benchmark run (default: "15m").
	// +optional
	Timeout string `json:"timeout,omitempty"`

	// Schedule optionally turns this ModelBenchmark into a recurring cron template (5-field UTC cron, e.g. "0 3 * * *").
	// When set, KubeOcto spawns timestamped child ModelBenchmark runs on schedule and prunes runs beyond HistoryLimit.
	// +optional
	Schedule string `json:"schedule,omitempty"`

	// HistoryLimit caps how many completed scheduled child runs are retained when Schedule is set (default: 5).
	// +optional
	HistoryLimit *int32 `json:"historyLimit,omitempty"`
}

// BenchmarkHardwareSnapshot records the hardware and runtime details captured during the run.
type BenchmarkHardwareSnapshot struct {
	Server        string  `json:"server,omitempty"`
	ServerType    string  `json:"serverType,omitempty"`
	Engine        string  `json:"engine,omitempty"`
	ModelID       string  `json:"modelId,omitempty"`
	HardwareLabel string  `json:"hardwareLabel,omitempty"`
	MemoryGiB     float64 `json:"memoryGiB,omitempty"`
	Endpoint      string  `json:"endpoint,omitempty"`
	AuthSource    string  `json:"authSource,omitempty"`
	ConfigLabel   string  `json:"configLabel,omitempty"`
	ModelSpecHash string  `json:"modelSpecHash,omitempty"`
}

// BenchmarkConcurrencyLevel holds throughput and latency metrics for one concurrency level.
type BenchmarkConcurrencyLevel struct {
	Concurrency         int     `json:"concurrency"`
	TotalTokPerS        float64 `json:"totalTokPerSec"`
	SingleTokPerS       float64 `json:"singleTokPerSec"`
	StreamMedianTokPerS float64 `json:"streamMedianTokPerSec,omitempty"`
	TTFTP50Ms           float64 `json:"ttftP50Ms"`
	TTFTP95Ms           float64 `json:"ttftP95Ms"`
	TPOTP50Ms           float64 `json:"tpotP50Ms"`
	Completed           int     `json:"completed"`
	Errors              int     `json:"errors"`
}

// BenchmarkDomainC1Result records per-domain C1 throughput (Code / Math / Prose / Mean) and Reasoning Low (T=1.0).
type BenchmarkDomainC1Result struct {
	CodeTokPerS         float64 `json:"codeTokPerSec"`
	MathTokPerS         float64 `json:"mathTokPerSec"`
	ProseTokPerS        float64 `json:"proseTokPerSec"`
	MeanTokPerS         float64 `json:"meanTokPerSec"`
	ReasoningLowTokPerS float64 `json:"reasoningLowTokPerSec,omitempty"`
}

// BenchmarkMTPMetrics records speculative decoding / MTP acceptance deltas scraped from vLLM /metrics.
type BenchmarkMTPMetrics struct {
	AcceptancePct      float64 `json:"acceptancePct"`
	MeanAcceptedLength float64 `json:"meanAcceptedLength"`
	DraftTokens        int64   `json:"draftTokens,omitempty"`
	AcceptedTokens     int64   `json:"acceptedTokens,omitempty"`
}

// BenchmarkLongContextResult records cold-prefill throughput, decode speed at context, and exact-key retrieval accuracy.
type BenchmarkLongContextResult struct {
	TargetTokens         int      `json:"targetTokens"`
	InputTokens          int      `json:"inputTokens"`
	ReservedOutputTokens int      `json:"reservedOutputTokens,omitempty"`
	KeysFound            int      `json:"keysFound"`
	KeysTotal            int      `json:"keysTotal"`
	ColdPrefillTokPerSec float64  `json:"coldPrefillTokPerSec"`
	DecodeTokPerSec      float64  `json:"decodeTokPerSec"`
	TTFTSeconds          float64  `json:"ttftSeconds"`
	KeysExpected         []string `json:"keysExpected,omitempty"`
	KeysMatched          []string `json:"keysMatched,omitempty"`
	Error                string   `json:"error,omitempty"`
}

// BenchmarkPerfResult aggregates performance metrics across all swept concurrency levels.
type BenchmarkPerfResult struct {
	SingleStreamTokPerSec  float64                     `json:"singleStreamTokPerSec"`
	PeakTokPerSec          float64                     `json:"peakTokPerSec"`
	PeakConcurrency        int                         `json:"peakConcurrency"`
	TTFTP50Ms              float64                     `json:"ttftP50Ms"`
	TTFTP95Ms              float64                     `json:"ttftP95Ms"`
	TPOTP50Ms              float64                     `json:"tpotP50Ms"`
	EfficiencyTokPerSecGiB float64                     `json:"efficiencyTokPerSecPerGiB,omitempty"`
	Levels                 []BenchmarkConcurrencyLevel `json:"levels,omitempty"`
	DomainC1               *BenchmarkDomainC1Result    `json:"domainC1,omitempty"`
	MTP                    *BenchmarkMTPMetrics        `json:"mtp,omitempty"`
}

// BenchmarkCategoryScore summarizes pass rate for a single quality category.
type BenchmarkCategoryScore struct {
	Score  float64 `json:"score"`
	Passed int     `json:"passed"`
	Total  int     `json:"total"`
}

// BenchmarkQualityCaseResult captures a single deterministic quality test case outcome.
type BenchmarkQualityCaseResult struct {
	ID           string `json:"id"`
	Category     string `json:"category"`
	Title        string `json:"title"`
	Prompt       string `json:"prompt"`
	Check        string `json:"check"`
	Passed       bool   `json:"passed"`
	LatencyMs    int64  `json:"latencyMs"`
	OutputTokens int    `json:"outputTokens"`
	Response     string `json:"response,omitempty"`
	Error        string `json:"error,omitempty"`
}

// BenchmarkQualityResult aggregates deterministic quality scores and per-prompt outputs.
type BenchmarkQualityResult struct {
	OverallScore float64                           `json:"overallScore"`
	PassedCount  int                               `json:"passedCount"`
	TotalCount   int                               `json:"totalCount"`
	Categories   map[string]BenchmarkCategoryScore `json:"categories,omitempty"`
	Cases        []BenchmarkQualityCaseResult      `json:"cases,omitempty"`
}

// ModelBenchmarkStatus stores the live progress and persisted results of a ModelBenchmark.
type ModelBenchmarkStatus struct {
	Phase       string                     `json:"phase,omitempty"`
	Progress    int                        `json:"progress,omitempty"`
	CurrentStep string                     `json:"currentStep,omitempty"`
	Hardware    *BenchmarkHardwareSnapshot  `json:"hardware,omitempty"`
	Performance *BenchmarkPerfResult        `json:"performance,omitempty"`
	LongContext     *BenchmarkLongContextResult `json:"longContext,omitempty"`
	KVCache         *BenchmarkKVCacheResult     `json:"kvCache,omitempty"`
	Workload        *BenchmarkWorkloadResult    `json:"workload,omitempty"`
	Artifacts       *BenchmarkArtifactsStatus   `json:"artifacts,omitempty"`
	Quality         *BenchmarkQualityResult     `json:"quality,omitempty"`
	StartedAt   *metav1.Time               `json:"startedAt,omitempty"`
	CompletedAt     *metav1.Time               `json:"completedAt,omitempty"`
	Duration        string                     `json:"duration,omitempty"`
	Message         string                     `json:"message,omitempty"`
	LastScheduledAt *metav1.Time               `json:"lastScheduledAt,omitempty"`
	NextScheduledAt *metav1.Time               `json:"nextScheduledAt,omitempty"`
	ScheduledRuns   int32                      `json:"scheduledRuns,omitempty"`
}

// ModelBenchmark runs and persists performance and quality benchmarks for a Model.
type ModelBenchmark struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelBenchmarkSpec   `json:"spec,omitempty"`
	Status ModelBenchmarkStatus `json:"status,omitempty"`
}

// ModelBenchmarkList contains a list of ModelBenchmark.
type ModelBenchmarkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelBenchmark `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelBenchmark{}, &ModelBenchmarkList{})
}
