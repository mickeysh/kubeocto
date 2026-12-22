package benchmark

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
)

// TargetConfig describes the OpenAI-compatible inference endpoint under test.
type TargetConfig struct {
	BaseURL   string
	ModelID   string
	AuthToken string
	MemoryGiB float64
}

// ProgressFunc is called as benchmark stages progress.
type ProgressFunc func(step string, fraction float64)

type streamMetrics struct {
	ttftMs       float64
	totalMs      float64
	outputTokens int
	err          error
}

type perfRunConfig struct {
	concurrency  []int
	promptTokens int
	outputTokens int
	reqsPerLevel int
	warmup       int
	scrapeMTP    bool
}

func resolvePerfRunConfig(spec *v1alpha1.BenchmarkPerfSpec) perfRunConfig {
	cfg := perfRunConfig{
		concurrency:  []int{1, 4, 8},
		promptTokens: 512,
		outputTokens: 256,
		reqsPerLevel: 4,
		warmup:       1,
		scrapeMTP:    spec == nil || spec.ScrapeMTPMetrics == nil || *spec.ScrapeMTPMetrics,
	}
	if spec == nil {
		return cfg
	}
	if len(spec.Concurrency) > 0 {
		cfg.concurrency = spec.Concurrency
	}
	if spec.PromptTokens > 0 {
		cfg.promptTokens = spec.PromptTokens
	}
	if spec.OutputTokens > 0 {
		cfg.outputTokens = spec.OutputTokens
	}
	if spec.RequestsPerLevel > 0 {
		cfg.reqsPerLevel = spec.RequestsPerLevel
	}
	if spec.WarmupRequests >= 0 {
		cfg.warmup = spec.WarmupRequests
	}
	return cfg
}

// RunPerf executes a streaming throughput and latency sweep across concurrency levels.
func RunPerf(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkPerfSpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkPerfResult, error) {
	cfg := resolvePerfRunConfig(spec)
	cli := &http.Client{Timeout: 180 * time.Second}
	prompt := buildSyntheticPrompt(cfg.promptTokens)

	runPerfWarmup(ctx, cli, target, prompt, cfg.outputTokens, cfg.warmup, onProgress)

	var mtpBefore specDecodeCounters
	var hasMTPBefore bool
	if cfg.scrapeMTP {
		mtpBefore, hasMTPBefore = scrapeSpecDecodeCounters(ctx, cli, target.BaseURL)
	}

	res := &v1alpha1.BenchmarkPerfResult{}
	if spec != nil && spec.DomainSplitC1 {
		if onProgress != nil {
			onProgress("Perf C1 domain probes (Code / Math / Prose)", 0.12)
		}
		res.DomainC1 = runDomainSplitC1(ctx, cli, target, cfg.outputTokens, spec.IncludeReasoningC1)
	}

	lastErr := executePerfConcurrencySweep(ctx, cli, target, prompt, cfg, res, onProgress)
	if err := validatePerfResults(res, lastErr); err != nil {
		return res, err
	}

	if target.MemoryGiB > 0 && res.SingleStreamTokPerSec > 0 {
		res.EfficiencyTokPerSecGiB = round2(res.SingleStreamTokPerSec / target.MemoryGiB)
	}
	if cfg.scrapeMTP && hasMTPBefore {
		if mtpAfter, ok := scrapeSpecDecodeCounters(ctx, cli, target.BaseURL); ok {
			res.MTP = computeMTPDelta(mtpBefore, mtpAfter)
		}
	}
	return res, nil
}

func runPerfWarmup(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, outputTokens, warmup int, onProgress ProgressFunc) {
	if warmup <= 0 {
		return
	}
	if onProgress != nil {
		onProgress(fmt.Sprintf("Perf warmup (%d req)", warmup), 0.05)
	}
	for i := 0; i < warmup; i++ {
		_ = runStreamingChat(ctx, cli, target, prompt, minInt(outputTokens, 32))
	}
}

func executePerfConcurrencySweep(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, cfg perfRunConfig, res *v1alpha1.BenchmarkPerfResult, onProgress ProgressFunc) error {
	var lastErr error
	for idx, c := range cfg.concurrency {
		if c < 1 {
			c = 1
		}
		if onProgress != nil {
			onProgress(fmt.Sprintf("Perf sweep c=%d (%d/%d)", c, idx+1, len(cfg.concurrency)), float64(idx+1)/float64(len(cfg.concurrency)+1))
		}
		totalReqs := maxInt(cfg.reqsPerLevel, c)
		lvl, lvlErr := runConcurrencyLevel(ctx, cli, target, prompt, cfg.outputTokens, c, totalReqs)
		if lvlErr != nil {
			lastErr = lvlErr
		}
		res.Levels = append(res.Levels, lvl)
		if idx == 0 || c == 1 {
			res.SingleStreamTokPerSec = lvl.SingleTokPerS
			res.TTFTP50Ms = lvl.TTFTP50Ms
			res.TTFTP95Ms = lvl.TTFTP95Ms
			res.TPOTP50Ms = lvl.TPOTP50Ms
		}
		if lvl.TotalTokPerS >= res.PeakTokPerSec {
			res.PeakTokPerSec = lvl.TotalTokPerS
			res.PeakConcurrency = c
		}
	}
	return lastErr
}

func validatePerfResults(res *v1alpha1.BenchmarkPerfResult, lastErr error) error {
	if len(res.Levels) == 0 {
		return fmt.Errorf("no concurrency levels executed")
	}
	for _, l := range res.Levels {
		if l.Completed > 0 {
			return nil
		}
	}
	if lastErr != nil {
		return fmt.Errorf("all performance benchmark requests failed (%v)", lastErr)
	}
	return fmt.Errorf("all performance benchmark requests failed")
}

func runConcurrencyLevel(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens, conc, totalReqs int) (v1alpha1.BenchmarkConcurrencyLevel, error) {
	jobs := make(chan int, totalReqs)
	for i := 0; i < totalReqs; i++ {
		jobs <- i
	}
	close(jobs)

	var mu sync.Mutex
	var results []streamMetrics
	wallStart := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				startedMs := artifacts.NowUnixMilli()
				m := runStreamingChat(ctx, cli, target, prompt, maxTokens)
				mu.Lock()
				results = append(results, m)
				mu.Unlock()
				var tpot, tokPerS float64
				if m.err == nil && m.outputTokens > 0 {
					decodeMs := m.totalMs - m.ttftMs
					if decodeMs < 1 {
						decodeMs = m.totalMs
					}
					if m.outputTokens > 1 {
						tpot = decodeMs / float64(m.outputTokens-1)
					} else {
						tpot = decodeMs
					}
					if m.totalMs > 0 {
						tokPerS = float64(m.outputTokens) / (m.totalMs / 1000.0)
					}
				}
				errMsg := ""
				statusCode := int32(200)
				if m.err != nil {
					errMsg = m.err.Error()
					statusCode = 500
				}
				RecordSample(ctx, artifacts.RequestSample{
					Stage:        fmt.Sprintf("perf-c%d", conc),
					Concurrency:  int32(conc),
					StartedAtMs:  startedMs,
					PromptTokens: int32(len(prompt) / 4),
					OutputTokens: int32(m.outputTokens),
					TTFTMs:       round1(m.ttftMs),
					TPOTMs:       round2(tpot),
					TotalMs:      round1(m.totalMs),
					TokPerS:      round1(tokPerS),
					SLOMet:       m.err == nil && m.outputTokens > 0,
					StatusCode:   statusCode,
					Error:        errMsg,
				})
			}
		}()
	}
	wg.Wait()
	wallSec := time.Since(wallStart).Seconds()
	if wallSec <= 0 {
		wallSec = 0.001
	}

	var ttfts, tpots, singleRates []float64
	var totalTokens, completed, errs int
	var lastErr error
	for _, r := range results {
		if r.err != nil || r.outputTokens == 0 {
			errs++
			if r.err != nil {
				lastErr = r.err
			} else if lastErr == nil {
				lastErr = fmt.Errorf("empty completion (0 output tokens)")
			}
			continue
		}
		completed++
		totalTokens += r.outputTokens
		ttfts = append(ttfts, r.ttftMs)
		decodeMs := r.totalMs - r.ttftMs
		if decodeMs < 1 {
			decodeMs = r.totalMs
		}
		if r.outputTokens > 1 {
			tpots = append(tpots, decodeMs/float64(r.outputTokens-1))
		} else {
			tpots = append(tpots, decodeMs)
		}
		if r.totalMs > 0 {
			singleRates = append(singleRates, float64(r.outputTokens)/(r.totalMs/1000.0))
		}
	}

	return v1alpha1.BenchmarkConcurrencyLevel{
		Concurrency:         conc,
		TotalTokPerS:        round1(float64(totalTokens) / wallSec),
		SingleTokPerS:       round1(mean(singleRates)),
		StreamMedianTokPerS: round2(percentile(singleRates, 50)),
		TTFTP50Ms:           round1(percentile(ttfts, 50)),
		TTFTP95Ms:           round1(percentile(ttfts, 95)),
		TPOTP50Ms:           round2(percentile(tpots, 50)),
		Completed:           completed,
		Errors:              errs,
	}, lastErr
}

func runStreamingChat(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens int) streamMetrics {
	return runStreamingChatOpts(ctx, cli, target, prompt, maxTokens, 0.0, nil)
}

func runStreamingChatOpts(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens int, temperature float64, enableThinking *bool) streamMetrics {
	payload := map[string]any{
		"model":          target.ModelID,
		"messages":       []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens":     maxTokens,
		"temperature":    temperature,
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if enableThinking != nil {
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": *enableThinking}
	}
	bodyBytes, _ := json.Marshal(payload)

	url := strings.TrimRight(target.BaseURL, "/") + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return streamMetrics{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if target.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+target.AuthToken)
	}

	start := time.Now()
	resp, err := cli.Do(req)
	if err != nil {
		return streamMetrics{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return streamMetrics{err: fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var firstTokenAt time.Time
	var chunkCount int
	var usageCompletion int
	var contentChars int

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil && chunk.Usage.CompletionTokens > 0 {
			usageCompletion = chunk.Usage.CompletionTokens
		}
		if len(chunk.Choices) > 0 {
			txt := chunk.Choices[0].Delta.Content + chunk.Choices[0].Delta.ReasoningContent + chunk.Choices[0].Delta.Reasoning
			if txt != "" {
				if firstTokenAt.IsZero() {
					firstTokenAt = time.Now()
				}
				chunkCount++
				contentChars += len(txt)
			}
		}
	}
	totalMs := float64(time.Since(start).Microseconds()) / 1000.0
	if firstTokenAt.IsZero() {
		return streamMetrics{err: fmt.Errorf("empty streaming response"), totalMs: totalMs}
	}
	ttftMs := float64(firstTokenAt.Sub(start).Microseconds()) / 1000.0

	tokens := usageCompletion
	if tokens <= 0 {
		if chunkCount > 0 {
			tokens = chunkCount
		} else {
			tokens = maxInt(1, contentChars/4)
		}
	}
	return streamMetrics{
		ttftMs:       ttftMs,
		totalMs:      totalMs,
		outputTokens: tokens,
	}
}

func buildSyntheticPrompt(approxTokens int) string {
	if approxTokens < 32 {
		approxTokens = 32
	}
	// ~16 tokens per sentence
	unit := "Kubernetes schedules containerized inference workloads across heterogeneous GPU and Apple Silicon nodes with declarative health checks. "
	repeats := maxInt(1, (approxTokens-24)/16)
	var b strings.Builder
	b.WriteString("Summarize the key architectural themes in the following technical passage in a detailed paragraph:\n\n")
	for i := 0; i < repeats; i++ {
		b.WriteString(unit)
	}
	return b.String()
}

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	idx := int(math.Ceil((p/100.0)*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func runDomainSplitC1(ctx context.Context, cli *http.Client, target TargetConfig, maxTokens int, includeReasoningLow bool) *v1alpha1.BenchmarkDomainC1Result {
	if maxTokens < 128 {
		maxTokens = 256
	}
	thinkOff := false
	thinkOn := true
	measure := func(prompt string, temp float64, think *bool) float64 {
		m := runStreamingChatOpts(ctx, cli, target, prompt, maxTokens, temp, think)
		if m.err != nil || m.outputTokens == 0 || m.totalMs <= 0 {
			return 0
		}
		decodeMs := m.totalMs - m.ttftMs
		if decodeMs < 10 {
			decodeMs = m.totalMs
		}
		return round2(float64(m.outputTokens) / (decodeMs / 1000.0))
	}

	codePrompt := "Write a clean, idiomatic Go implementation of a thread-safe generic LRU cache with Get, Put, Evict, and unit test examples."
	mathPrompt := "Derive the closed-form solution for the sum of squares 1^2 + 2^2 + ... + n^2 using mathematical induction, showing every algebraic step clearly."
	prosePrompt := "Write a detailed technical essay explaining how KV-cache prefix sharing and continuous batching improve throughput in modern LLM serving engines."

	res := &v1alpha1.BenchmarkDomainC1Result{
		CodeTokPerS:  measure(codePrompt, 0.0, &thinkOff),
		MathTokPerS:  measure(mathPrompt, 0.0, &thinkOff),
		ProseTokPerS: measure(prosePrompt, 0.0, &thinkOff),
	}
	var vals []float64
	for _, v := range []float64{res.CodeTokPerS, res.MathTokPerS, res.ProseTokPerS} {
		if v > 0 {
			vals = append(vals, v)
		}
	}
	if len(vals) > 0 {
		res.MeanTokPerS = round2(mean(vals))
	}
	if includeReasoningLow {
		var rVals []float64
		for _, p := range []string{codePrompt, mathPrompt} {
			if v := measure(p, 1.0, &thinkOn); v > 0 {
				rVals = append(rVals, v)
			}
		}
		if len(rVals) > 0 {
			res.ReasoningLowTokPerS = round2(mean(rVals))
		}
	}
	if res.MeanTokPerS == 0 && res.ReasoningLowTokPerS == 0 {
		return nil
	}
	return res
}

type specDecodeCounters struct {
	accepted float64
	draft    float64
	drafts   float64
}

func scrapeSpecDecodeCounters(ctx context.Context, cli *http.Client, baseURL string) (specDecodeCounters, bool) {
	u := strings.TrimRight(baseURL, "/") + "/metrics"
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return specDecodeCounters{}, false
	}
	resp, err := cli.Do(req)
	if err != nil {
		return specDecodeCounters{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return specDecodeCounters{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return specDecodeCounters{}, false
	}
	var out specDecodeCounters
	var found bool
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		metricName := fields[0]
		if idx := strings.IndexByte(metricName, '{'); idx >= 0 {
			metricName = metricName[:idx]
		}
		val, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil {
			continue
		}
		switch metricName {
		case "vllm:spec_decode_num_accepted_tokens_total":
			out.accepted += val
			found = true
		case "vllm:spec_decode_num_draft_tokens_total":
			out.draft += val
			found = true
		case "vllm:spec_decode_num_drafts_total":
			out.drafts += val
			found = true
		}
	}
	return out, found
}

func computeMTPDelta(before, after specDecodeCounters) *v1alpha1.BenchmarkMTPMetrics {
	dDraft := after.draft - before.draft
	dAcc := after.accepted - before.accepted
	dDrafts := after.drafts - before.drafts
	if dDraft <= 0 {
		return nil
	}
	accPct := round1((dAcc / dDraft) * 100.0)
	if accPct < 0 {
		accPct = 0
	}
	if accPct > 100 {
		accPct = 100
	}
	meanLen := 1.0
	if dDrafts > 0 && dAcc >= 0 {
		meanLen = math.Round((1.0+(dAcc/dDrafts))*1000) / 1000
	}
	return &v1alpha1.BenchmarkMTPMetrics{
		AcceptancePct:      accPct,
		MeanAcceptedLength: meanLen,
		DraftTokens:        int64(dDraft),
		AcceptedTokens:     int64(dAcc),
	}
}
