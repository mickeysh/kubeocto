package benchmark

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
)

type workloadProfileDefaults struct {
	promptTokens int
	outputTokens int
	prefixRatio  float64
	ttftBudgetMs float64
	tpotBudgetMs float64
}

func profileDefaults(profile string) workloadProfileDefaults {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "rag":
		return workloadProfileDefaults{promptTokens: 3072, outputTokens: 128, prefixRatio: 0.75, ttftBudgetMs: 2000, tpotBudgetMs: 45}
	case "agent":
		return workloadProfileDefaults{promptTokens: 2048, outputTokens: 256, prefixRatio: 0.65, ttftBudgetMs: 1800, tpotBudgetMs: 40}
	case "coding":
		return workloadProfileDefaults{promptTokens: 4096, outputTokens: 384, prefixRatio: 0.70, ttftBudgetMs: 2500, tpotBudgetMs: 35}
	case "doc-processing":
		return workloadProfileDefaults{promptTokens: 1536, outputTokens: 96, prefixRatio: 0.40, ttftBudgetMs: 3000, tpotBudgetMs: 60}
	default: // chat
		return workloadProfileDefaults{promptTokens: 512, outputTokens: 256, prefixRatio: 0.25, ttftBudgetMs: 1200, tpotBudgetMs: 35}
	}
}

// ParseCustomJSONLPrompts extracts prompts from a JSONL string (each line {"prompt": "..."}).
func ParseCustomJSONLPrompts(raw string) []string {
	var prompts []string
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var obj struct {
			Prompt string `json:"prompt"`
		}
		if err := json.Unmarshal([]byte(line), &obj); err == nil && strings.TrimSpace(obj.Prompt) != "" {
			prompts = append(prompts, strings.TrimSpace(obj.Prompt))
		}
	}
	return prompts
}

type workloadRunConfig struct {
	profile      string
	def          workloadProfileDefaults
	rps          float64
	totalReqs    int
	prefixRatio  float64
	ttftBudget   float64
	tpotBudget   float64
	serverWatts  float64
	costPerHour  float64
}

type workloadReqOutcome struct {
	ok      bool
	sloMet  bool
	ttftMs  float64
	tpotMs  float64
	outToks int
}

func resolveWorkloadConfig(spec *v1alpha1.BenchmarkWorkloadSpec) workloadRunConfig {
	profile := "rag"
	if spec != nil && strings.TrimSpace(spec.Profile) != "" {
		profile = strings.ToLower(strings.TrimSpace(spec.Profile))
	}
	def := profileDefaults(profile)
	cfg := workloadRunConfig{
		profile: profile, def: def, rps: 1.0, totalReqs: 12,
		prefixRatio: def.prefixRatio, ttftBudget: def.ttftBudgetMs, tpotBudget: def.tpotBudgetMs,
	}
	if spec == nil {
		return cfg
	}
	if spec.ArrivalRateRPS > 0 {
		cfg.rps = spec.ArrivalRateRPS
	}
	if spec.TotalRequests > 0 {
		cfg.totalReqs = spec.TotalRequests
	}
	if spec.SharedPrefixRatio > 0 && spec.SharedPrefixRatio <= 1 {
		cfg.prefixRatio = spec.SharedPrefixRatio
	}
	if spec.TTFTBudgetMs > 0 {
		cfg.ttftBudget = spec.TTFTBudgetMs
	}
	if spec.TPOTBudgetMs > 0 {
		cfg.tpotBudget = spec.TPOTBudgetMs
	}
	cfg.serverWatts = spec.ServerWatts
	cfg.costPerHour = spec.CostPerHourUSD
	return cfg
}

// RunWorkload executes a realistic arrival-rate workload simulation and computes SLO Goodput,
// latency percentiles, and optional energy/cost per 1M output tokens.
func RunWorkload(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkWorkloadSpec, customPrompts []string, onProgress ProgressFunc) (*v1alpha1.BenchmarkWorkloadResult, error) {
	cfg := resolveWorkloadConfig(spec)
	sharedToks := int(float64(cfg.def.promptTokens) * cfg.prefixRatio)
	uniqueToks := maxInt(cfg.def.promptTokens-sharedToks, 32)
	sharedPrefix := buildSyntheticPrompt(sharedToks)

	cli := &http.Client{Timeout: 180 * time.Second}
	interval := time.Duration(float64(time.Second) / math.Max(cfg.rps, 0.1))

	outcomes := make([]workloadReqOutcome, cfg.totalReqs)
	var wg sync.WaitGroup
	startAll := time.Now()

	for i := 0; i < cfg.totalReqs; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && !sleepWithContext(ctx, interval) {
			break
		}
		if onProgress != nil {
			onProgress(fmt.Sprintf("Workload %s (%d/%d @ %.1f req/s)", cfg.profile, i+1, cfg.totalReqs, cfg.rps), float64(i+1)/float64(cfg.totalReqs))
		}
		prompt := buildWorkloadPrompt(customPrompts, sharedPrefix, cfg.profile, uniqueToks, i)
		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			outcomes[idx] = executeWorkloadRequest(ctx, cli, target, cfg, p)
		}(i, prompt)
	}
	wg.Wait()

	elapsedSec := math.Max(time.Since(startAll).Seconds(), 0.001)
	return summarizeWorkloadOutcomes(cfg, outcomes, elapsedSec), nil
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func buildWorkloadPrompt(customPrompts []string, sharedPrefix, profile string, uniqueToks, i int) string {
	if len(customPrompts) > 0 {
		return customPrompts[i%len(customPrompts)]
	}
	return fmt.Sprintf("%s\n[Request #%d · profile=%s] %s", sharedPrefix, i+1, profile, buildSyntheticPrompt(uniqueToks))
}

func executeWorkloadRequest(ctx context.Context, cli *http.Client, target TargetConfig, cfg workloadRunConfig, prompt string) workloadReqOutcome {
	startedMs := artifacts.NowUnixMilli()
	conc := int32(math.Max(1, math.Ceil(cfg.rps)))
	m := runStreamingChat(ctx, cli, target, prompt, cfg.def.outputTokens)
	if m.err != nil {
		RecordSample(ctx, artifacts.RequestSample{
			Stage: "workload-" + cfg.profile, Concurrency: conc, StartedAtMs: startedMs,
			PromptTokens: int32(len(prompt) / 4), TotalMs: round1(m.totalMs),
			SLOMet: false, StatusCode: 500, Error: m.err.Error(),
		})
		return workloadReqOutcome{}
	}
	var tpot, tokPerS float64
	if m.outputTokens > 1 {
		tpot = math.Max(0, m.totalMs-m.ttftMs) / float64(m.outputTokens-1)
	}
	if m.totalMs > 0 {
		tokPerS = float64(m.outputTokens) / (m.totalMs / 1000.0)
	}
	sloMet := m.ttftMs <= cfg.ttftBudget && tpot <= cfg.tpotBudget
	RecordSample(ctx, artifacts.RequestSample{
		Stage: "workload-" + cfg.profile, Concurrency: conc, StartedAtMs: startedMs,
		PromptTokens: int32(len(prompt) / 4), OutputTokens: int32(m.outputTokens),
		TTFTMs: round1(m.ttftMs), TPOTMs: round2(tpot), TotalMs: round1(m.totalMs),
		TokPerS: round1(tokPerS), SLOMet: sloMet, StatusCode: 200,
	})
	return workloadReqOutcome{ok: true, sloMet: sloMet, ttftMs: m.ttftMs, tpotMs: tpot, outToks: m.outputTokens}
}

func summarizeWorkloadOutcomes(cfg workloadRunConfig, outcomes []workloadReqOutcome, elapsedSec float64) *v1alpha1.BenchmarkWorkloadResult {
	var ttfts, tpots []float64
	var okCnt, sloCnt int
	var totalOut int64
	for _, o := range outcomes {
		if !o.ok {
			continue
		}
		okCnt++
		if o.sloMet {
			sloCnt++
		}
		totalOut += int64(o.outToks)
		ttfts = append(ttfts, o.ttftMs)
		tpots = append(tpots, o.tpotMs)
	}
	sort.Float64s(ttfts)
	sort.Float64s(tpots)

	res := &v1alpha1.BenchmarkWorkloadResult{
		Profile:            cfg.profile,
		TotalRequests:      cfg.totalReqs,
		SuccessfulRequests: okCnt,
		SLOMetRequests:     sloCnt,
		GoodputRPS:         math.Round((float64(sloCnt)/elapsedSec)*100) / 100,
		TTFTP50Ms:          workloadPercentile(ttfts, 0.50),
		TTFTP95Ms:          workloadPercentile(ttfts, 0.95),
		TPOTP50Ms:          workloadPercentile(tpots, 0.50),
		TPOTP95Ms:          workloadPercentile(tpots, 0.95),
		OutputTokensTotal:  totalOut,
	}
	if cfg.totalReqs > 0 {
		res.SLOCompliancePct = math.Round((float64(sloCnt)/float64(cfg.totalReqs))*1000) / 10
	}
	if totalOut > 0 && cfg.serverWatts > 0 {
		res.EnergyJPerToken = math.Round(((cfg.serverWatts*elapsedSec)/float64(totalOut))*1000) / 1000
	}
	if totalOut > 0 && cfg.costPerHour > 0 {
		res.CostPer1MTokensUSD = math.Round(((cfg.costPerHour*(elapsedSec/3600.0))/float64(totalOut)*1_000_000.0)*1000) / 1000
	}
	return res
}

func workloadPercentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(vals)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(vals) {
		idx = len(vals) - 1
	}
	return math.Round(vals[idx]*10) / 10
}
