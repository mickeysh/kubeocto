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

// RunWorkload executes a realistic arrival-rate workload simulation and computes SLO Goodput,
// latency percentiles, and optional energy/cost per 1M output tokens.
func RunWorkload(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkWorkloadSpec, customPrompts []string, onProgress ProgressFunc) (*v1alpha1.BenchmarkWorkloadResult, error) {
	profile := "rag"
	if spec != nil && strings.TrimSpace(spec.Profile) != "" {
		profile = strings.ToLower(strings.TrimSpace(spec.Profile))
	}
	def := profileDefaults(profile)

	rps := 1.0
	totalReqs := 12
	prefixRatio := def.prefixRatio
	ttftBudget := def.ttftBudgetMs
	tpotBudget := def.tpotBudgetMs
	var serverWatts, costPerHour float64

	if spec != nil {
		if spec.ArrivalRateRPS > 0 {
			rps = spec.ArrivalRateRPS
		}
		if spec.TotalRequests > 0 {
			totalReqs = spec.TotalRequests
		}
		if spec.SharedPrefixRatio > 0 && spec.SharedPrefixRatio <= 1 {
			prefixRatio = spec.SharedPrefixRatio
		}
		if spec.TTFTBudgetMs > 0 {
			ttftBudget = spec.TTFTBudgetMs
		}
		if spec.TPOTBudgetMs > 0 {
			tpotBudget = spec.TPOTBudgetMs
		}
		serverWatts = spec.ServerWatts
		costPerHour = spec.CostPerHourUSD
	}

	sharedToks := int(float64(def.promptTokens) * prefixRatio)
	uniqueToks := def.promptTokens - sharedToks
	if uniqueToks < 32 {
		uniqueToks = 32
	}
	sharedPrefix := buildSyntheticPrompt(sharedToks)

	cli := &http.Client{Timeout: 180 * time.Second}
	interval := time.Duration(float64(time.Second) / math.Max(rps, 0.1))

	type reqOutcome struct {
		ok      bool
		sloMet  bool
		ttftMs  float64
		tpotMs  float64
		outToks int
	}

	outcomes := make([]reqOutcome, totalReqs)
	var wg sync.WaitGroup
	startAll := time.Now()

	for i := 0; i < totalReqs; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 {
			select {
			case <-ctx.Done():
				break
			case <-time.After(interval):
			}
		}
		if onProgress != nil {
			onProgress(fmt.Sprintf("Workload %s (%d/%d @ %.1f req/s)", profile, i+1, totalReqs, rps), float64(i+1)/float64(totalReqs))
		}

		var prompt string
		if len(customPrompts) > 0 {
			prompt = customPrompts[i%len(customPrompts)]
		} else {
			prompt = fmt.Sprintf("%s\n[Request #%d · profile=%s] %s", sharedPrefix, i+1, profile, buildSyntheticPrompt(uniqueToks))
		}

		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			startedMs := artifacts.NowUnixMilli()
			m := runStreamingChat(ctx, cli, target, p, def.outputTokens)
			if m.err != nil {
				RecordSample(ctx, artifacts.RequestSample{
					Stage:        "workload-" + profile,
					Concurrency:  int32(math.Max(1, math.Ceil(rps))),
					StartedAtMs:  startedMs,
					PromptTokens: int32(len(p) / 4),
					TotalMs:      round1(m.totalMs),
					SLOMet:       false,
					StatusCode:   500,
					Error:        m.err.Error(),
				})
				return
			}
			var tpot, tokPerS float64
			if m.outputTokens > 1 {
				tpot = math.Max(0, m.totalMs-m.ttftMs) / float64(m.outputTokens-1)
			}
			if m.totalMs > 0 {
				tokPerS = float64(m.outputTokens) / (m.totalMs / 1000.0)
			}
			sloMet := m.ttftMs <= ttftBudget && tpot <= tpotBudget
			outcomes[idx] = reqOutcome{
				ok:      true,
				sloMet:  sloMet,
				ttftMs:  m.ttftMs,
				tpotMs:  tpot,
				outToks: m.outputTokens,
			}
			RecordSample(ctx, artifacts.RequestSample{
				Stage:        "workload-" + profile,
				Concurrency:  int32(math.Max(1, math.Ceil(rps))),
				StartedAtMs:  startedMs,
				PromptTokens: int32(len(p) / 4),
				OutputTokens: int32(m.outputTokens),
				TTFTMs:       round1(m.ttftMs),
				TPOTMs:       round2(tpot),
				TotalMs:      round1(m.totalMs),
				TokPerS:      round1(tokPerS),
				SLOMet:       sloMet,
				StatusCode:   200,
			})
		}(i, prompt)
	}
	wg.Wait()
	elapsedSec := math.Max(time.Since(startAll).Seconds(), 0.001)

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
	pct := func(vals []float64, p float64) float64 {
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

	res := &v1alpha1.BenchmarkWorkloadResult{
		Profile:            profile,
		TotalRequests:      totalReqs,
		SuccessfulRequests: okCnt,
		SLOMetRequests:     sloCnt,
		GoodputRPS:         math.Round((float64(sloCnt)/elapsedSec)*100) / 100,
		TTFTP50Ms:          pct(ttfts, 0.50),
		TTFTP95Ms:          pct(ttfts, 0.95),
		TPOTP50Ms:          pct(tpots, 0.50),
		TPOTP95Ms:          pct(tpots, 0.95),
		OutputTokensTotal:  totalOut,
	}
	if totalReqs > 0 {
		res.SLOCompliancePct = math.Round((float64(sloCnt)/float64(totalReqs))*1000) / 10
	}
	if totalOut > 0 && serverWatts > 0 {
		joules := serverWatts * elapsedSec
		res.EnergyJPerToken = math.Round((joules/float64(totalOut))*1000) / 1000
	}
	if totalOut > 0 && costPerHour > 0 {
		costRun := costPerHour * (elapsedSec / 3600.0)
		res.CostPer1MTokensUSD = math.Round((costRun/float64(totalOut)*1_000_000.0)*1000) / 1000
	}
	return res, nil
}
