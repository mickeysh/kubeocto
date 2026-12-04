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
	"strings"
	"sync"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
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

// RunPerf executes a streaming throughput and latency sweep across concurrency levels.
func RunPerf(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkPerfSpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkPerfResult, error) {
	concurrency := []int{1, 4, 8}
	promptTokens := 512
	outputTokens := 256
	reqsPerLevel := 4
	warmup := 1

	if spec != nil {
		if len(spec.Concurrency) > 0 {
			concurrency = spec.Concurrency
		}
		if spec.PromptTokens > 0 {
			promptTokens = spec.PromptTokens
		}
		if spec.OutputTokens > 0 {
			outputTokens = spec.OutputTokens
		}
		if spec.RequestsPerLevel > 0 {
			reqsPerLevel = spec.RequestsPerLevel
		}
		if spec.WarmupRequests >= 0 {
			warmup = spec.WarmupRequests
		}
	}

	cli := &http.Client{Timeout: 180 * time.Second}
	prompt := buildSyntheticPrompt(promptTokens)

	// Warmup
	if warmup > 0 {
		if onProgress != nil {
			onProgress(fmt.Sprintf("Perf warmup (%d req)", warmup), 0.05)
		}
		for i := 0; i < warmup; i++ {
			_ = runStreamingChat(ctx, cli, target, prompt, minInt(outputTokens, 32))
		}
	}

	res := &v1alpha1.BenchmarkPerfResult{}
	for idx, c := range concurrency {
		if c < 1 {
			c = 1
		}
		if onProgress != nil {
			onProgress(fmt.Sprintf("Perf sweep c=%d (%d/%d)", c, idx+1, len(concurrency)), float64(idx+1)/float64(len(concurrency)+1))
		}

		totalReqs := reqsPerLevel
		if totalReqs < c {
			totalReqs = c
		}

		lvl := runConcurrencyLevel(ctx, cli, target, prompt, outputTokens, c, totalReqs)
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

	if len(res.Levels) == 0 {
		return nil, fmt.Errorf("no concurrency levels executed")
	}
	allFailed := true
	for _, l := range res.Levels {
		if l.Completed > 0 {
			allFailed = false
			break
		}
	}
	if allFailed {
		return res, fmt.Errorf("all performance benchmark requests failed")
	}

	if target.MemoryGiB > 0 && res.SingleStreamTokPerSec > 0 {
		res.EfficiencyTokPerSecGiB = round2(res.SingleStreamTokPerSec / target.MemoryGiB)
	}
	return res, nil
}

func runConcurrencyLevel(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens, conc, totalReqs int) v1alpha1.BenchmarkConcurrencyLevel {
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
				m := runStreamingChat(ctx, cli, target, prompt, maxTokens)
				mu.Lock()
				results = append(results, m)
				mu.Unlock()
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
	for _, r := range results {
		if r.err != nil || r.outputTokens == 0 {
			errs++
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
		Concurrency:   conc,
		TotalTokPerS:  round1(float64(totalTokens) / wallSec),
		SingleTokPerS: round1(mean(singleRates)),
		TTFTP50Ms:     round1(percentile(ttfts, 50)),
		TTFTP95Ms:     round1(percentile(ttfts, 95)),
		TPOTP50Ms:     round2(percentile(tpots, 50)),
		Completed:     completed,
		Errors:        errs,
	}
}

func runStreamingChat(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens int) streamMetrics {
	payload := map[string]any{
		"model":          target.ModelID,
		"messages":       []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens":     maxTokens,
		"temperature":    0.0,
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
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
			txt := chunk.Choices[0].Delta.Content + chunk.Choices[0].Delta.ReasoningContent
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
