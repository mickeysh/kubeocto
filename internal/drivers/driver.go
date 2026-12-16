package drivers

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// EngineCapabilities advertises optional runtime features supported by an inference engine.
type EngineCapabilities struct {
	SupportsMetrics     bool   `json:"supportsMetrics"`
	SupportsKVCache     bool   `json:"supportsKVCache"`
	SupportsPrefixCache bool   `json:"supportsPrefixCache"`
	SupportsSpecDecode  bool   `json:"supportsSpecDecode"`
	SupportsKVOffload   bool   `json:"supportsKVOffload"`
	SupportsScale       bool   `json:"supportsScale"`
	DefaultPort         int32  `json:"defaultPort"`
	MetricsPath         string `json:"metricsPath,omitempty"`
	HealthPath          string `json:"healthPath,omitempty"`
}

// EngineMetrics holds normalized point-in-time metrics parsed from an engine's Prometheus endpoint.
type EngineMetrics struct {
	KVPct            float64
	HasKV            bool
	Running          int
	Waiting          int
	GenerationTokens float64
	HasGenTokens     bool
	CacheHitRatePct  float64
	HasCacheHitRate  bool
}

// EngineDriver defines the capability-based contract for inference runtime drivers.
type EngineDriver interface {
	Name() string
	Capabilities() EngineCapabilities
	ParseMetrics(promText string) EngineMetrics
}

var registry = map[string]EngineDriver{
	"vllm":       vllmDriver{},
	"sglang":     sglangDriver{},
	"omlx":       omlxDriver{},
	"nim":        nimDriver{},
	"tensorfold": tensorfoldDriver{},
}

// Get returns the EngineDriver for the given engine name (or a generic fallback driver).
func Get(engine string) EngineDriver {
	if d, ok := registry[strings.ToLower(strings.TrimSpace(engine))]; ok {
		return d
	}
	return genericDriver{name: strings.TrimSpace(engine)}
}

// All returns all natively registered EngineDrivers.
func All() []EngineDriver {
	return []EngineDriver{vllmDriver{}, sglangDriver{}, tensorfoldDriver{}, omlxDriver{}, nimDriver{}}
}

var promLineRe = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{[^}]*\})?\s+([+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?|NaN|[+-]Inf)`)

func parsePromSamples(raw string) map[string]float64 {
	sums := make(map[string]float64)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := promLineRe.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		v, err := strconv.ParseFloat(m[2], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		sums[m[1]] += v
	}
	return sums
}

// --- vLLM Driver ---

type vllmDriver struct{}

func (vllmDriver) Name() string { return "vllm" }
func (vllmDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		SupportsMetrics:     true,
		SupportsKVCache:     true,
		SupportsPrefixCache: true,
		SupportsSpecDecode:  true,
		SupportsKVOffload:   true,
		SupportsScale:       true,
		DefaultPort:         8000,
		MetricsPath:         "/metrics",
		HealthPath:          "/health",
	}
}
func (vllmDriver) ParseMetrics(raw string) EngineMetrics {
	s := parsePromSamples(raw)
	var out EngineMetrics
	for _, k := range []string{"vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc"} {
		if v, ok := s[k]; ok {
			if v <= 1.0 {
				v *= 100.0
			}
			out.KVPct = v
			out.HasKV = true
			break
		}
	}
	if v, ok := s["vllm:num_requests_running"]; ok {
		out.Running = int(math.Round(v))
	}
	if v, ok := s["vllm:num_requests_waiting"]; ok {
		out.Waiting = int(math.Round(v))
	}
	if v, ok := s["vllm:generation_tokens_total"]; ok {
		out.GenerationTokens = v
		out.HasGenTokens = true
	}
	return out
}

// --- Native SGLang Driver (v0.3.4) ---

type sglangDriver struct{}

func (sglangDriver) Name() string { return "sglang" }
func (sglangDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		SupportsMetrics:     true,
		SupportsKVCache:     true,
		SupportsPrefixCache: true,
		SupportsSpecDecode:  true,
		SupportsKVOffload:   true,
		SupportsScale:       true,
		DefaultPort:         30000,
		MetricsPath:         "/metrics",
		HealthPath:          "/health",
	}
}
func (sglangDriver) ParseMetrics(raw string) EngineMetrics {
	s := parsePromSamples(raw)
	var out EngineMetrics
	if v, ok := s["sglang:token_usage"]; ok {
		if v <= 1.0 {
			v *= 100.0
		}
		out.KVPct = v
		out.HasKV = true
	}
	if v, ok := s["sglang:num_running_reqs"]; ok {
		out.Running = int(math.Round(v))
	}
	if v, ok := s["sglang:num_queue_reqs"]; ok {
		out.Waiting = int(math.Round(v))
	}
	if v, ok := s["sglang:generation_tokens_total"]; ok {
		out.GenerationTokens = v
		out.HasGenTokens = true
	}
	if v, ok := s["sglang:cache_hit_rate"]; ok {
		if v <= 1.0 {
			v *= 100.0
		}
		out.CacheHitRatePct = v
		out.HasCacheHitRate = true
	}
	return out
}

// --- Apple Silicon oMLX Driver ---

type omlxDriver struct{}

func (omlxDriver) Name() string { return "omlx" }
func (omlxDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		SupportsMetrics:     true,
		SupportsKVCache:     true,
		SupportsPrefixCache: true,
		SupportsSpecDecode:  true,
		SupportsKVOffload:   false,
		SupportsScale:       false,
		DefaultPort:         8005,
		HealthPath:          "/health",
	}
}
func (omlxDriver) ParseMetrics(_ string) EngineMetrics { return EngineMetrics{} }

// --- NVIDIA NIM Driver ---

type nimDriver struct{}

func (nimDriver) Name() string { return "nim" }
func (nimDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		SupportsMetrics:     true,
		SupportsKVCache:     true,
		SupportsPrefixCache: true,
		SupportsSpecDecode:  false,
		SupportsKVOffload:   false,
		SupportsScale:       true,
		DefaultPort:         8000,
		MetricsPath:         "/metrics",
		HealthPath:          "/v1/health/ready",
	}
}
func (nimDriver) ParseMetrics(raw string) EngineMetrics {
	// NIM exposes vLLM-compatible or TensorRT-LLM Prometheus metrics.
	return vllmDriver{}.ParseMetrics(raw)
}

// --- TensorFold Driver (CUDA / Apple Silicon Metal) ---

type tensorfoldDriver struct{}

func (tensorfoldDriver) Name() string { return "tensorfold" }
func (tensorfoldDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		SupportsMetrics:     true,
		SupportsKVCache:     true,
		SupportsPrefixCache: true,
		SupportsSpecDecode:  true,
		SupportsKVOffload:   false,
		SupportsScale:       true,
		DefaultPort:         8080,
		MetricsPath:         "/metrics",
		HealthPath:          "/health",
	}
}
func (tensorfoldDriver) ParseMetrics(raw string) EngineMetrics {
	s := parsePromSamples(raw)
	var out EngineMetrics
	for _, k := range []string{
		"tensorfold:kv_cache_usage_perc",
		"tensorfold_kv_cache_usage_perc",
		"tensorfold_kv_cache_usage_ratio",
		"vllm:kv_cache_usage_perc",
		"vllm:gpu_cache_usage_perc",
	} {
		if v, ok := s[k]; ok {
			if v <= 1.0 {
				v *= 100.0
			}
			out.KVPct = v
			out.HasKV = true
			break
		}
	}
	if !out.HasKV {
		if used, okU := s["tensorfold:prompt_cache_bytes"]; okU {
			if budget, okB := s["tensorfold:prompt_cache_budget_bytes"]; okB && budget > 0 {
				out.KVPct = (used / budget) * 100.0
				out.HasKV = true
			}
		}
	}
	for _, k := range []string{"tensorfold:requests_running", "tensorfold:num_requests_running", "tensorfold_requests_running", "vllm:num_requests_running"} {
		if v, ok := s[k]; ok {
			out.Running = int(math.Round(v))
			break
		}
	}
	for _, k := range []string{"tensorfold:requests_waiting", "tensorfold:num_requests_waiting", "tensorfold_requests_waiting", "vllm:num_requests_waiting"} {
		if v, ok := s[k]; ok {
			out.Waiting = int(math.Round(v))
			break
		}
	}
	for _, k := range []string{"tensorfold:generation_tokens_total", "tensorfold_generation_tokens_total", "vllm:generation_tokens_total"} {
		if v, ok := s[k]; ok {
			out.GenerationTokens = v
			out.HasGenTokens = true
			break
		}
	}
	for _, k := range []string{"tensorfold:prefix_cache_hit_rate", "tensorfold_prefix_cache_hit_rate", "tensorfold:cache_hit_rate"} {
		if v, ok := s[k]; ok {
			if v <= 1.0 {
				v *= 100.0
			}
			out.CacheHitRatePct = v
			out.HasCacheHitRate = true
			break
		}
	}
	if !out.HasCacheHitRate {
		if cached, okC := s["tensorfold:prompt_tokens_cached_total"]; okC {
			if total, okT := s["tensorfold:prompt_tokens_total"]; okT && total > 0 {
				out.CacheHitRatePct = (cached / total) * 100.0
				out.HasCacheHitRate = true
			}
		}
	}
	return out
}

// --- Generic Container Fallback ---

type genericDriver struct{ name string }

func (g genericDriver) Name() string {
	if g.name == "" {
		return "container"
	}
	return g.name
}
func (genericDriver) Capabilities() EngineCapabilities {
	return EngineCapabilities{SupportsScale: true, DefaultPort: 8000}
}
func (genericDriver) ParseMetrics(_ string) EngineMetrics { return EngineMetrics{} }
