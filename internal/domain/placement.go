package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// PlacementRequest describes a candidate model deployment for capacity planning.
type PlacementRequest struct {
	Source            string  `json:"source"`
	Revision          string  `json:"revision,omitempty"`
	Quantization      string  `json:"quantization,omitempty"`      // auto | fp16 | bf16 | fp8 | int8 | int4 | q4 | q8
	Engine            string  `json:"engine,omitempty"`            // auto | vllm | sglang | tensorfold | nim | omlx | container
	MaxModelLen       int     `json:"maxModelLen,omitempty"`       // default 8192 (or model max_position_embeddings capped at 32768)
	TargetConcurrency int     `json:"targetConcurrency,omitempty"` // default 4
	KVCacheDtype      string  `json:"kvCacheDtype,omitempty"`      // auto | fp16 | bf16 | fp8
	ParamsBillions    float64 `json:"paramsBillions,omitempty"`    // optional override if HF config unavailable
}

// HFModelConfig captures architectural parameters extracted from Hugging Face config.json
// (or heuristically inferred from the repo ID when offline/gated).
type HFModelConfig struct {
	Source                string   `json:"source"`
	FetchedFromHF         bool     `json:"fetchedFromHF"`
	ModelType             string   `json:"modelType,omitempty"`
	Architectures         []string `json:"architectures,omitempty"`
	NumHiddenLayers       int      `json:"numHiddenLayers,omitempty"`
	NumAttentionHeads     int      `json:"numAttentionHeads,omitempty"`
	NumKeyValueHeads      int      `json:"numKeyValueHeads,omitempty"`
	HiddenSize            int      `json:"hiddenSize,omitempty"`
	HeadDim               int      `json:"headDim,omitempty"`
	VocabSize             int      `json:"vocabSize,omitempty"`
	MaxPositionEmbeddings int      `json:"maxPositionEmbeddings,omitempty"`
	TorchDtype            string   `json:"torchDtype,omitempty"`
	QuantMethod           string   `json:"quantMethod,omitempty"`
	QuantBits             int      `json:"quantBits,omitempty"`
	NumLocalExperts       int      `json:"numLocalExperts,omitempty"`
	NumExpertsPerTok      int      `json:"numExpertsPerTok,omitempty"`
	IsMoE                 bool     `json:"isMoE"`
	IsVision              bool     `json:"isVision"`
	EstimatedParamsB      float64  `json:"estimatedParamsB"`
}

// MemoryFootprint breaks down estimated memory requirements for a model deployment.
type MemoryFootprint struct {
	WeightsGiB        float64 `json:"weightsGiB"`
	KVCacheGiB        float64 `json:"kvCacheGiB"`
	OverheadGiB       float64 `json:"overheadGiB"`
	TotalRequiredGiB  float64 `json:"totalRequiredGiB"`
	BytesPerParam     float64 `json:"bytesPerParam"`
	KVBytesPerToken   float64 `json:"kvBytesPerToken"`
	MaxModelLen       int     `json:"maxModelLen"`
	TargetConcurrency int     `json:"targetConcurrency"`
	Quantization      string  `json:"quantization"`
	KVCacheDtype      string  `json:"kvCacheDtype"`
}

// ServerCapacity summarizes live memory & hardware posture for a ModelServer.
type ServerCapacity struct {
	Name           string              `json:"name"`
	Namespace      string              `json:"namespace"`
	Type           v1alpha1.ServerType `json:"type"`
	Ready          bool                `json:"ready"`
	TotalMemoryGiB float64             `json:"totalMemoryGiB"`
	UsedMemoryGiB  float64             `json:"usedMemoryGiB"`
	FreeMemoryGiB  float64             `json:"freeMemoryGiB"`
	UnifiedMemory  bool                `json:"unifiedMemory"`
	GPUCount       int                 `json:"gpuCount"`
	CachedOnServer bool                `json:"cachedOnServer"`
	LoadedModels   int                 `json:"loadedModels"`
}

// RecommendedEngineArgs holds model-family and hardware-fit serving arguments for vLLM / SGLang.
type RecommendedEngineArgs struct {
	GPUMemoryUtilization float64  `json:"gpuMemoryUtilization,omitempty"`
	MaxModelLen          int      `json:"maxModelLen,omitempty"`
	MaxNumSeqs           int      `json:"maxNumSeqs,omitempty"`
	KVCacheDtype         string   `json:"kvCacheDtype,omitempty"`
	ReasoningParser      string   `json:"reasoningParser,omitempty"`
	ToolCallParser       string   `json:"toolCallParser,omitempty"`
	ExtraArgs            []string `json:"extraArgs,omitempty"`
}

// PlacementCandidate scores how well a ModelServer fits a candidate deployment.
type PlacementCandidate struct {
	ServerName             string                 `json:"serverName"`
	Namespace              string                 `json:"namespace"`
	ServerType             v1alpha1.ServerType    `json:"serverType"`
	Ready                  bool                   `json:"ready"`
	FitStatus              string                 `json:"fitStatus"` // optimal | tight | insufficient | incompatible
	Score                  int                    `json:"score"`     // 0-100
	TotalMemoryGiB         float64                `json:"totalMemoryGiB"`
	UsedMemoryGiB          float64                `json:"usedMemoryGiB"`
	FreeBeforeGiB          float64                `json:"freeBeforeGiB"`
	FreeAfterGiB           float64                `json:"freeAfterGiB"`
	ProjectedUtilPct       float64                `json:"projectedUtilPct"`
	UnifiedMemory          bool                   `json:"unifiedMemory"`
	CachedOnServer         bool                   `json:"cachedOnServer"`
	RecommendedEngine      string                 `json:"recommendedEngine"`
	RecommendedGPUMemUtil  float64                `json:"recommendedGpuMemUtil,omitempty"`
	RecommendedMaxModelLen int                    `json:"recommendedMaxModelLen,omitempty"`
	RecommendedArgs        *RecommendedEngineArgs `json:"recommendedArgs,omitempty"`
	Reasons                []string               `json:"reasons"`
}

// PlacementRecommendation is the full output of POST /api/v1/placement/recommend.
type PlacementRecommendation struct {
	Request    PlacementRequest     `json:"request"`
	Config     HFModelConfig        `json:"config"`
	Footprint  MemoryFootprint      `json:"footprint"`
	Candidates []PlacementCandidate `json:"candidates"`
	BestServer string               `json:"bestServer,omitempty"`
}

// hfConfigCache caches fetched Hugging Face config.json payloads for 15 minutes.
type hfConfigCacheEntry struct {
	cfg     HFModelConfig
	expires time.Time
}

var (
	hfCacheMu sync.RWMutex
	hfCache   = map[string]hfConfigCacheEntry{}
	reParams  = regexp.MustCompile(`(?i)(?:^|[-_/])(\d+(?:\.\d+)?)\s*b(?:$|[-_/a-z])`)
	reMoE     = regexp.MustCompile(`(?i)(\d+)x(\d+(?:\.\d+)?)b`)
	reMemGiB  = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(tib|tb|gib|gb|mib|mb)`)
)

// FetchHFModelConfig fetches Hugging Face config.json for `repo` (falling back to heuristics if unreachable).
func FetchHFModelConfig(ctx context.Context, repo, rev, hfToken string) HFModelConfig {
	repo = strings.TrimSpace(repo)
	rev = strings.TrimSpace(rev)
	if rev == "" {
		rev = "main"
	}
	cacheKey := repo + "@" + rev

	hfCacheMu.RLock()
	if ent, ok := hfCache[cacheKey]; ok && time.Now().Before(ent.expires) {
		hfCacheMu.RUnlock()
		return ent.cfg
	}
	hfCacheMu.RUnlock()

	cfg := InferModelConfigHeuristic(repo)
	if repo == "" || strings.HasPrefix(repo, "/") || !strings.Contains(repo, "/") {
		return cfg
	}

	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	url := fmt.Sprintf("https://huggingface.co/%s/resolve/%s/config.json", repo, rev)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return cfg
	}
	req.Header.Set("User-Agent", "KubeOcto-CapacityPlanner/0.3.6")
	if strings.TrimSpace(hfToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(hfToken))
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return cfg
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cfg
	}

	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return cfg
	}
	parsed := ParseHFConfigJSON(repo, raw)
	parsed.FetchedFromHF = true

	hfCacheMu.Lock()
	hfCache[cacheKey] = hfConfigCacheEntry{cfg: parsed, expires: time.Now().Add(15 * time.Minute)}
	hfCacheMu.Unlock()
	return parsed
}

func mapInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			}
		}
	}
	return 0
}

func mapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ParseHFConfigJSON extracts architectural fields from a raw Hugging Face config.json map.
func ParseHFConfigJSON(repo string, raw map[string]any) HFModelConfig {
	cfg := InferModelConfigHeuristic(repo)
	textCfg := raw
	if tc, ok := raw["text_config"].(map[string]any); ok && len(tc) > 0 {
		textCfg = tc
		cfg.IsVision = true
	}
	if _, ok := raw["vision_config"]; ok {
		cfg.IsVision = true
	}
	if mt := mapStr(raw, "model_type"); mt != "" {
		cfg.ModelType = mt
	}
	parseHFArchitectures(&cfg, raw)
	parseHFTransformerDims(&cfg, textCfg, raw)
	parseHFQuantization(&cfg, raw)
	estimateParamsFromDims(&cfg)
	return cfg
}

func parseHFArchitectures(cfg *HFModelConfig, raw map[string]any) {
	archs, ok := raw["architectures"].([]any)
	if !ok {
		return
	}
	cfg.Architectures = nil
	for _, a := range archs {
		s, ok := a.(string)
		if !ok {
			continue
		}
		cfg.Architectures = append(cfg.Architectures, s)
		low := strings.ToLower(s)
		if strings.Contains(low, "vl") || strings.Contains(low, "vision") || strings.Contains(low, "multimodal") {
			cfg.IsVision = true
		}
		if strings.Contains(low, "moe") {
			cfg.IsMoE = true
		}
	}
}

func parseHFTransformerDims(cfg *HFModelConfig, textCfg, raw map[string]any) {
	if v := mapInt(textCfg, "num_hidden_layers", "n_layer", "num_layers"); v > 0 {
		cfg.NumHiddenLayers = v
	}
	if v := mapInt(textCfg, "num_attention_heads", "n_head", "num_heads"); v > 0 {
		cfg.NumAttentionHeads = v
	}
	if v := mapInt(textCfg, "num_key_value_heads", "num_kv_heads"); v > 0 {
		cfg.NumKeyValueHeads = v
	} else if cfg.NumAttentionHeads > 0 {
		cfg.NumKeyValueHeads = cfg.NumAttentionHeads
	}
	if v := mapInt(textCfg, "hidden_size", "d_model", "n_embd"); v > 0 {
		cfg.HiddenSize = v
	}
	if v := mapInt(textCfg, "head_dim"); v > 0 {
		cfg.HeadDim = v
	} else if cfg.HiddenSize > 0 && cfg.NumAttentionHeads > 0 {
		cfg.HeadDim = cfg.HiddenSize / cfg.NumAttentionHeads
	}
	if v := mapInt(textCfg, "vocab_size"); v > 0 {
		cfg.VocabSize = v
	}
	if v := mapInt(textCfg, "max_position_embeddings", "max_seq_len", "n_positions"); v > 0 {
		cfg.MaxPositionEmbeddings = v
	}
	if dt := mapStr(textCfg, "torch_dtype", "dtype"); dt != "" {
		cfg.TorchDtype = dt
	} else if dt := mapStr(raw, "torch_dtype", "dtype"); dt != "" {
		cfg.TorchDtype = dt
	}
	if v := mapInt(textCfg, "num_local_experts", "num_experts", "n_routed_experts"); v > 1 {
		cfg.NumLocalExperts = v
		cfg.IsMoE = true
	}
	if v := mapInt(textCfg, "num_experts_per_tok", "num_experts_per_token"); v > 0 {
		cfg.NumExpertsPerTok = v
	}
}

func parseHFQuantization(cfg *HFModelConfig, raw map[string]any) {
	if qc, ok := raw["quantization_config"].(map[string]any); ok {
		if m := mapStr(qc, "quant_method", "quantization_method"); m != "" {
			cfg.QuantMethod = strings.ToLower(m)
		}
		if b := mapInt(qc, "bits", "group_size_bits"); b > 0 {
			cfg.QuantBits = b
		}
		if cfg.QuantBits == 0 && (strings.Contains(cfg.QuantMethod, "fp8") || strings.Contains(cfg.QuantMethod, "fbgemm")) {
			cfg.QuantBits = 8
		}
	}
	if mq, ok := raw["quantization"].(map[string]any); ok {
		if b := mapInt(mq, "bits"); b > 0 {
			cfg.QuantBits = b
			if cfg.QuantMethod == "" {
				cfg.QuantMethod = "mlx"
			}
		}
	}
}

func estimateParamsFromDims(cfg *HFModelConfig) {
	if cfg.EstimatedParamsB > 0 || cfg.NumHiddenLayers <= 0 || cfg.HiddenSize <= 0 {
		return
	}
	h := float64(cfg.HiddenSize)
	l := float64(cfg.NumHiddenLayers)
	v := float64(cfg.VocabSize)
	if v == 0 {
		v = 128000
	}
	experts := 1.0
	if cfg.NumLocalExperts > 1 {
		experts = float64(cfg.NumLocalExperts) * 0.55
	}
	est := (v*h + l*(4*h*h+8*h*h*experts)) / 1e9
	cfg.EstimatedParamsB = math.Round(est*10) / 10
}

// InferModelConfigHeuristic infers approximate model dimensions & quantization from a repo/model name.
func InferModelConfigHeuristic(repo string) HFModelConfig {
	low := strings.ToLower(repo)
	cfg := HFModelConfig{
		Source: repo, NumHiddenLayers: 32, NumAttentionHeads: 32, NumKeyValueHeads: 8,
		HiddenSize: 4096, HeadDim: 128, MaxPositionEmbeddings: 32768, TorchDtype: "bfloat16",
	}
	inferParamsFromName(&cfg, low)
	if containsAny(low, "moe", "-a3b", "-a22b", "mixtral") {
		cfg.IsMoE = true
	}
	if containsAny(low, "-vl", "vision", "pixtral") {
		cfg.IsVision = true
	}
	cfg.QuantBits = inferQuantBitsFromName(low)
	applyHeuristicGeometry(&cfg)
	return cfg
}

func inferParamsFromName(cfg *HFModelConfig, low string) {
	if m := reMoE.FindStringSubmatch(low); len(m) == 3 {
		exp, _ := strconv.Atoi(m[1])
		per, _ := strconv.ParseFloat(m[2], 64)
		if exp > 1 && per > 0 {
			cfg.IsMoE = true
			cfg.NumLocalExperts = exp
			cfg.EstimatedParamsB = math.Round(float64(exp)*per*0.78*10) / 10
			return
		}
	}
	if m := reParams.FindStringSubmatch(low); len(m) == 2 {
		if p, err := strconv.ParseFloat(m[1], 64); err == nil && p > 0 {
			cfg.EstimatedParamsB = p
		}
	}
}

func inferQuantBitsFromName(low string) int {
	switch {
	case containsAny(low, "4bit", "q4", "int4", "awq", "gptq", "nvfp4"):
		return 4
	case containsAny(low, "6bit", "q6"):
		return 6
	case containsAny(low, "8bit", "q8", "fp8", "int8"):
		return 8
	default:
		return 0
	}
}

func applyHeuristicGeometry(cfg *HFModelConfig) {
	switch {
	case cfg.EstimatedParamsB >= 65:
		cfg.NumHiddenLayers, cfg.NumKeyValueHeads, cfg.HeadDim = 80, 8, 128
	case cfg.EstimatedParamsB >= 25:
		cfg.NumHiddenLayers, cfg.NumKeyValueHeads, cfg.HeadDim = 48, 8, 128
	case cfg.EstimatedParamsB >= 12:
		cfg.NumHiddenLayers, cfg.NumKeyValueHeads, cfg.HeadDim = 40, 8, 128
	case cfg.EstimatedParamsB > 0 && cfg.EstimatedParamsB <= 4:
		cfg.NumHiddenLayers, cfg.NumKeyValueHeads, cfg.HeadDim = 24, 4, 128
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// EstimateFootprint calculates weights + KV cache + runtime overhead in GiB.
func EstimateFootprint(req PlacementRequest, cfg HFModelConfig) MemoryFootprint {
	paramsB := req.ParamsBillions
	if paramsB <= 0 {
		paramsB = cfg.EstimatedParamsB
	}
	if paramsB <= 0 {
		paramsB = 8.0 // sensible fallback for unknown small-medium models
	}

	quant := strings.ToLower(strings.TrimSpace(req.Quantization))
	bytesPerParam := 2.0 // bf16/fp16 default
	switch quant {
	case "fp32":
		bytesPerParam = 4.0
	case "fp16", "bf16":
		bytesPerParam = 2.0
	case "fp8", "int8", "q8", "8bit":
		bytesPerParam = 1.05
	case "q6", "6bit":
		bytesPerParam = 0.80
	case "int4", "q4", "4bit", "awq", "gptq", "nvfp4":
		bytesPerParam = 0.56 // 4-bit weights + scale/zero-point overhead
	default:
		// Auto-detect from HF config quantization bits or torch_dtype
		if cfg.QuantBits > 0 {
			switch {
			case cfg.QuantBits <= 4:
				bytesPerParam = 0.56
				quant = "int4"
			case cfg.QuantBits <= 6:
				bytesPerParam = 0.80
				quant = "q6"
			case cfg.QuantBits <= 8:
				bytesPerParam = 1.05
				quant = "fp8"
			default:
				bytesPerParam = 2.0
				quant = "bf16"
			}
		} else if strings.Contains(strings.ToLower(cfg.TorchDtype), "float32") {
			bytesPerParam = 4.0
			quant = "fp32"
		} else {
			quant = "bf16"
		}
	}

	maxLen := req.MaxModelLen
	if maxLen <= 0 {
		if cfg.MaxPositionEmbeddings > 0 && cfg.MaxPositionEmbeddings < 16384 {
			maxLen = cfg.MaxPositionEmbeddings
		} else {
			maxLen = 8192
		}
	}
	conc := req.TargetConcurrency
	if conc <= 0 {
		conc = 4
	}

	kvDtype := strings.ToLower(strings.TrimSpace(req.KVCacheDtype))
	kvBytes := 2.0
	switch kvDtype {
	case "fp8", "fp8_e4m3", "fp8_e5m2":
		kvBytes = 1.0
		kvDtype = "fp8"
	case "int4", "q4":
		kvBytes = 0.5
		kvDtype = "int4"
	default:
		kvDtype = "bf16"
		kvBytes = 2.0
	}

	layers := cfg.NumHiddenLayers
	if layers <= 0 {
		layers = 32
	}
	kvHeads := cfg.NumKeyValueHeads
	if kvHeads <= 0 {
		kvHeads = 8
	}
	headDim := cfg.HeadDim
	if headDim <= 0 {
		headDim = 128
	}

	// Weights in GiB: paramsB * 1e9 * bytesPerParam / 1024^3
	weightsGiB := (paramsB * 1e9 * bytesPerParam) / (1024.0 * 1024.0 * 1024.0)
	// KV Cache bytes per token across all layers: 2 (K+V) * layers * kvHeads * headDim * kvBytes
	kvBytesPerToken := 2.0 * float64(layers) * float64(kvHeads) * float64(headDim) * kvBytes
	kvCacheGiB := (kvBytesPerToken * float64(maxLen) * float64(conc)) / (1024.0 * 1024.0 * 1024.0)
	// Runtime overhead (CUDA graphs / MLX workspace / activations): 10% of weights + 1.0 GiB base
	overheadGiB := math.Max(1.0, weightsGiB*0.10+0.8)
	totalGiB := weightsGiB + kvCacheGiB + overheadGiB

	return MemoryFootprint{
		WeightsGiB:        round2f(weightsGiB),
		KVCacheGiB:        round2f(kvCacheGiB),
		OverheadGiB:       round2f(overheadGiB),
		TotalRequiredGiB:  round2f(totalGiB),
		BytesPerParam:     bytesPerParam,
		KVBytesPerToken:   kvBytesPerToken,
		MaxModelLen:       maxLen,
		TargetConcurrency: conc,
		Quantization:      quant,
		KVCacheDtype:      kvDtype,
	}
}

// RecommendPlacement ranks ModelServers against the estimated memory footprint and engine compatibility.
func RecommendPlacement(req PlacementRequest, cfg HFModelConfig, servers []ServerCapacity) PlacementRecommendation {
	fp := EstimateFootprint(req, cfg)
	reqEngine := strings.ToLower(strings.TrimSpace(req.Engine))
	if reqEngine == "" {
		reqEngine = "auto"
	}

	candidates := make([]PlacementCandidate, 0, len(servers))
	for _, s := range servers {
		candidates = append(candidates, evaluatePlacementCandidate(reqEngine, cfg, fp, s))
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].FreeAfterGiB > candidates[j].FreeAfterGiB
	})

	best := ""
	if len(candidates) > 0 && (candidates[0].FitStatus == "optimal" || candidates[0].FitStatus == "tight") {
		best = candidates[0].ServerName
	}

	return PlacementRecommendation{
		Request:    req,
		Config:     cfg,
		Footprint:  fp,
		Candidates: candidates,
		BestServer: best,
	}
}

func evaluatePlacementCandidate(reqEngine string, cfg HFModelConfig, fp MemoryFootprint, s ServerCapacity) PlacementCandidate {
	cand := PlacementCandidate{
		ServerName:     s.Name,
		Namespace:      s.Namespace,
		ServerType:     s.Type,
		Ready:          s.Ready,
		TotalMemoryGiB: round2f(s.TotalMemoryGiB),
		UsedMemoryGiB:  round2f(s.UsedMemoryGiB),
		FreeBeforeGiB:  round2f(s.FreeMemoryGiB),
		UnifiedMemory:  s.UnifiedMemory,
		CachedOnServer: s.CachedOnServer,
	}
	if !resolveServerEngineCompat(reqEngine, s.Type, &cand) {
		cand.FitStatus = "incompatible"
		return cand
	}

	freeAfter := s.FreeMemoryGiB - fp.TotalRequiredGiB
	cand.FreeAfterGiB = round2f(freeAfter)
	if s.TotalMemoryGiB > 0 {
		cand.ProjectedUtilPct = round1f(((s.UsedMemoryGiB + fp.TotalRequiredGiB) / s.TotalMemoryGiB) * 100.0)
	}

	score := scoreMemoryFit(s, fp, freeAfter, &cand)
	if s.Ready {
		score += 10
	} else {
		score -= 20
		cand.Reasons = append(cand.Reasons, "server is not currently Ready")
	}
	if s.CachedOnServer {
		score += 10
		cand.Reasons = append(cand.Reasons, "weights already cached on server (fast cold-start)")
	}
	if s.UnifiedMemory && cand.FitStatus != "insufficient" {
		cand.Reasons = append(cand.Reasons, "unified memory architecture (shared CPU/GPU pool)")
	}

	applyCandidateEngineRecommendations(cfg, fp, s, &cand)
	cand.Score = clampScore(score)
	return cand
}

func resolveServerEngineCompat(reqEngine string, srvType v1alpha1.ServerType, cand *PlacementCandidate) bool {
	if srvType == v1alpha1.ServerTypeOmlx {
		cand.RecommendedEngine = "omlx"
		if reqEngine != "auto" && reqEngine != "omlx" {
			cand.Reasons = append(cand.Reasons, fmt.Sprintf("engine %q requires Kubernetes GPU server (this server is Apple Silicon oMLX)", reqEngine))
			return false
		}
		return true
	}
	if srvType == v1alpha1.ServerTypeTensorFold {
		cand.RecommendedEngine = "tensorfold"
		if reqEngine != "auto" && reqEngine != "tensorfold" {
			cand.Reasons = append(cand.Reasons, fmt.Sprintf("engine %q is not supported on a remote TensorFold ModelServer", reqEngine))
			return false
		}
		return true
	}
	cand.RecommendedEngine = "vllm"
	if reqEngine == "sglang" || reqEngine == "tensorfold" || reqEngine == "nim" || reqEngine == "vllm" || reqEngine == "container" {
		cand.RecommendedEngine = reqEngine
	} else if reqEngine == "omlx" {
		cand.Reasons = append(cand.Reasons, "engine \"omlx\" requires an Apple Silicon oMLX ModelServer")
		return false
	}
	return true
}

func scoreMemoryFit(s ServerCapacity, fp MemoryFootprint, freeAfter float64, cand *PlacementCandidate) int {
	switch {
	case s.TotalMemoryGiB <= 0:
		cand.FitStatus = "tight"
		cand.Reasons = append(cand.Reasons, "server total memory unknown — verify capacity manually")
		return 45
	case freeAfter >= math.Max(4.0, s.TotalMemoryGiB*0.15):
		cand.FitStatus = "optimal"
		cand.Reasons = append(cand.Reasons, fmt.Sprintf("%.1f GiB headroom remaining after %.1f GiB footprint", freeAfter, fp.TotalRequiredGiB))
		return 80
	case freeAfter >= 0:
		cand.FitStatus = "tight"
		cand.Reasons = append(cand.Reasons, fmt.Sprintf("fits tightly (%.1f GiB free after deploy); consider FP8 KV cache or smaller maxModelLen", freeAfter))
		return 55
	default:
		cand.FitStatus = "insufficient"
		cand.Reasons = append(cand.Reasons, fmt.Sprintf("short by %.1f GiB (needs %.1f GiB, %.1f GiB free)", -freeAfter, fp.TotalRequiredGiB, s.FreeMemoryGiB))
		return 15
	}
}

func applyCandidateEngineRecommendations(cfg HFModelConfig, fp MemoryFootprint, s ServerCapacity, cand *PlacementCandidate) {
	if s.Type == v1alpha1.ServerTypeKubernetes || s.Type == v1alpha1.ServerTypeTensorFold {
		if recArgs := buildRecommendedEngineArgs(cfg, fp, s, cand.FitStatus, cand.RecommendedEngine); recArgs != nil {
			cand.RecommendedArgs = recArgs
			cand.RecommendedGPUMemUtil = recArgs.GPUMemoryUtilization
			cand.RecommendedMaxModelLen = recArgs.MaxModelLen
		}
		return
	}
	cand.RecommendedMaxModelLen = fp.MaxModelLen
	if cand.FitStatus == "insufficient" && fp.MaxModelLen > 4096 {
		cand.RecommendedMaxModelLen = 4096
	}
}

func clampScore(score int) int {
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func buildRecommendedEngineArgs(cfg HFModelConfig, fp MemoryFootprint, s ServerCapacity, fitStatus, engine string) *RecommendedEngineArgs {
	eng := strings.ToLower(strings.TrimSpace(engine))
	if eng == "tensorfold" {
		maxLen := recommendMaxModelLen(cfg, fp, fitStatus)
		// TensorFold uses BF16 KV cache by default (and refuses --kv-cache fp8 on sm_110 Thor).
		parallel := recommendMaxNumSeqs(fp, s, fitStatus, maxLen, 1.0)
		if parallel > 8 {
			parallel = 8
		}
		return &RecommendedEngineArgs{
			MaxModelLen: maxLen,
			MaxNumSeqs:  parallel,
		}
	}
	if eng != "vllm" && eng != "sglang" {
		return nil
	}
	maxLen := recommendMaxModelLen(cfg, fp, fitStatus)
	kvDtype, kvScale := recommendKVCacheDtype(fp, fitStatus, maxLen)
	reasoning, tool := detectModelParsers(cfg)

	out := &RecommendedEngineArgs{
		GPUMemoryUtilization: recommendGPUMemUtil(fp, s),
		MaxModelLen:          maxLen,
		MaxNumSeqs:           recommendMaxNumSeqs(fp, s, fitStatus, maxLen, kvScale),
		KVCacheDtype:         kvDtype,
		ReasoningParser:      reasoning,
		ToolCallParser:       tool,
	}
	if eng == "vllm" {
		out.ExtraArgs = append(out.ExtraArgs, "--enable-prefix-caching")
		if out.ToolCallParser != "" {
			out.ExtraArgs = append(out.ExtraArgs, "--enable-auto-tool-choice")
		}
	}
	return out
}

func recommendGPUMemUtil(fp MemoryFootprint, s ServerCapacity) float64 {
	if s.TotalMemoryGiB <= 0 {
		return 0.85
	}
	util := (fp.TotalRequiredGiB / s.TotalMemoryGiB) + 0.08
	if s.UnifiedMemory {
		if util < 0.55 {
			util = 0.65
		}
		if util > 0.85 {
			util = 0.85
		}
		return round2f(util)
	}
	if util < 0.75 {
		util = 0.85
	}
	if util > 0.92 {
		util = 0.90
	}
	return round2f(util)
}

func recommendMaxModelLen(cfg HFModelConfig, fp MemoryFootprint, fitStatus string) int {
	maxLen := fp.MaxModelLen
	if maxLen <= 0 {
		maxLen = 8192
	}
	if cfg.MaxPositionEmbeddings > 0 && maxLen > cfg.MaxPositionEmbeddings {
		maxLen = cfg.MaxPositionEmbeddings
	}
	if fitStatus == "insufficient" && maxLen > 4096 {
		return 4096
	}
	if fitStatus == "tight" && maxLen > 16384 {
		return 16384
	}
	return maxLen
}

func recommendKVCacheDtype(fp MemoryFootprint, fitStatus string, maxLen int) (string, float64) {
	if fp.KVCacheDtype == "fp8" || fitStatus == "tight" || maxLen >= 32768 {
		if fp.KVCacheDtype != "fp8" {
			return "fp8", 0.5
		}
		return "fp8", 1.0
	}
	return "", 1.0
}

func recommendMaxNumSeqs(fp MemoryFootprint, s ServerCapacity, fitStatus string, maxLen int, kvScale float64) int {
	kvHeadroomGiB := s.FreeMemoryGiB - fp.WeightsGiB - fp.OverheadGiB
	seqKVGiB := (fp.KVBytesPerToken * kvScale * float64(maxLen)) / (1024.0 * 1024.0 * 1024.0)
	if kvHeadroomGiB <= 0 || seqKVGiB <= 0 {
		if fitStatus == "insufficient" {
			return 4
		}
		return 8
	}
	fitSeqs := int(math.Floor((kvHeadroomGiB * 0.75) / seqKVGiB))
	for _, bucket := range []int{32, 16, 8, 4} {
		if fitSeqs >= bucket {
			return bucket
		}
	}
	return 2
}

func detectModelParsers(cfg HFModelConfig) (string, string) {
	sig := strings.ToLower(cfg.ModelType + " " + strings.Join(cfg.Architectures, " ") + " " + cfg.Source)
	switch {
	case containsAny(sig, "qwen4", "qwen3"):
		return "qwen3", "qwen3_xml"
	case strings.Contains(sig, "qwen2"):
		return "", "hermes"
	case strings.Contains(sig, "deepseek") && strings.Contains(sig, "r1"):
		return "deepseek_r1", "deepseek_v3"
	case strings.Contains(sig, "deepseek"):
		return "", "deepseek_v3"
	case containsAny(sig, "gemma4", "gemma-4"):
		return "gemma4", "gemma4"
	case containsAny(sig, "llama-3", "llama3", "llama-4", "llama4"):
		return "", "llama3_json"
	case containsAny(sig, "mistral", "mixtral", "devstral", "pixtral"):
		return "", "mistral"
	case strings.Contains(sig, "hermes"):
		return "", "hermes"
	default:
		return "", ""
	}
}

// ParseMemoryGiB parses human-readable memory strings (e.g. "128 GiB", "512GB", "65536 MiB") into GiB.
func ParseMemoryGiB(s string) float64 {
	m := reMemGiB.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) != 3 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || v <= 0 {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "tib", "tb":
		return v * 1024.0
	case "mib", "mb":
		return v / 1024.0
	default:
		return v
	}
}

func round1f(v float64) float64 { return math.Round(v*10) / 10 }
func round2f(v float64) float64 { return math.Round(v*100) / 100 }
