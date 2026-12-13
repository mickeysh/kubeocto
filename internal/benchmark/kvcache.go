package benchmark

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
)

// KVCacheEvictFunc evicts in-memory GPU/CPU KV caches between the cold prefill phase
// and warm replay phase (e.g., restarting the target K8s pod to force true disk-spill reads).
type KVCacheEvictFunc func(ctx context.Context) error

// RunKVCache benchmarks cold prefill vs. warm shared-prefix retrieval across context lengths.
func RunKVCache(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkKVCacheSpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkKVCacheResult, error) {
	return RunKVCacheWithEvict(ctx, target, spec, nil, onProgress)
}

type kvCacheRunConfig struct {
	ctxLens       []int
	repeats       int
	conc          int
	outToks       int
	tier          string
	evictMode     string
	coldSettleSec int
}

type kvColdEntry struct {
	ctxLen     int
	prefix     string
	coldMs     float64
	storeBytes int64
}

func resolveKVCacheConfig(spec *v1alpha1.BenchmarkKVCacheSpec) kvCacheRunConfig {
	cfg := kvCacheRunConfig{
		ctxLens: []int{8192, 16384, 32768}, repeats: 3, conc: 1, outToks: 64,
		tier: "default", evictMode: "none", coldSettleSec: 3,
	}
	if spec == nil {
		return cfg
	}
	if len(spec.ContextLengths) > 0 {
		cfg.ctxLens = spec.ContextLengths
	}
	if spec.Repeats > 0 {
		cfg.repeats = spec.Repeats
	}
	if spec.Concurrency > 0 {
		cfg.conc = spec.Concurrency
	}
	if spec.ReservedOutputToks > 0 {
		cfg.outToks = spec.ReservedOutputToks
	}
	if strings.TrimSpace(spec.TierLabel) != "" {
		cfg.tier = strings.TrimSpace(spec.TierLabel)
	}
	if m := strings.ToLower(strings.TrimSpace(spec.EvictMode)); m != "" {
		cfg.evictMode = m
	}
	if spec.ColdSettleSeconds > 0 {
		cfg.coldSettleSec = spec.ColdSettleSeconds
	}
	return cfg
}

// RunKVCacheWithEvict benchmarks cold prefill vs. warm shared-prefix retrieval across context lengths,
// optionally performing cache eviction between all cold prefills and all warm replays and scraping
// vLLM /metrics to verify whether warm hits were served from disk, host RAM, or GPU device HBM.
func RunKVCacheWithEvict(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkKVCacheSpec, evictFn KVCacheEvictFunc, onProgress ProgressFunc) (*v1alpha1.BenchmarkKVCacheResult, error) {
	cfg := resolveKVCacheConfig(spec)
	if cfg.evictMode == "pod-restart" && evictFn == nil {
		return nil, fmt.Errorf("evictMode=pod-restart requires a Kubernetes-backed ModelServer")
	}

	cli := &http.Client{Timeout: 300 * time.Second}
	res := &v1alpha1.BenchmarkKVCacheResult{
		TierLabel: cfg.tier,
		EvictMode: cfg.evictMode,
		Points:    make([]v1alpha1.BenchmarkKVCachePoint, 0, len(cfg.ctxLens)),
	}

	var err error
	if cfg.evictMode == "none" {
		err = runKVCacheSinglePass(ctx, cli, target, cfg, res, onProgress)
	} else {
		err = runKVCacheTwoPhaseEvict(ctx, cli, target, cfg, evictFn, res, onProgress)
	}
	if err != nil {
		return nil, err
	}

	summarizeKVCacheResult(res)
	return res, nil
}

func runKVCacheSinglePass(ctx context.Context, cli *http.Client, target TargetConfig, cfg kvCacheRunConfig, res *v1alpha1.BenchmarkKVCacheResult, onProgress ProgressFunc) error {
	for idx, ctxLen := range cfg.ctxLens {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ce, err := runKVCacheCold(ctx, cli, target, cfg, ctxLen, float64(idx)/float64(len(cfg.ctxLens)), onProgress)
		if err != nil {
			return err
		}
		pt, err := runKVCacheWarm(ctx, cli, target, cfg, ce, (float64(idx)+0.5)/float64(len(cfg.ctxLens)), onProgress)
		if err != nil {
			return err
		}
		res.Points = append(res.Points, pt)
	}
	return nil
}

func runKVCacheTwoPhaseEvict(ctx context.Context, cli *http.Client, target TargetConfig, cfg kvCacheRunConfig, evictFn KVCacheEvictFunc, res *v1alpha1.BenchmarkKVCacheResult, onProgress ProgressFunc) error {
	_ = runStreamingChat(ctx, cli, target, "hi", 8)
	colds := make([]kvColdEntry, 0, len(cfg.ctxLens))
	for idx, ctxLen := range cfg.ctxLens {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ce, err := runKVCacheCold(ctx, cli, target, cfg, ctxLen, 0.40*float64(idx)/float64(len(cfg.ctxLens)), onProgress)
		if err != nil {
			return err
		}
		colds = append(colds, ce)
	}
	if onProgress != nil {
		onProgress(fmt.Sprintf("KV-cache %s: evicting GPU/CPU cache (%s)", cfg.tier, cfg.evictMode), 0.45)
	}
	switch cfg.evictMode {
	case "pod-restart":
		if err := evictFn(ctx); err != nil {
			return fmt.Errorf("kv-cache eviction (pod-restart) failed: %w", err)
		}
	case "reset-api":
		if err := callResetPrefixCache(ctx, cli, target); err != nil {
			return fmt.Errorf("kv-cache eviction (reset-api) failed: %w", err)
		}
	default:
		return fmt.Errorf("unsupported kvCache.evictMode %q (expected none, pod-restart, or reset-api)", cfg.evictMode)
	}
	_ = runStreamingChat(ctx, cli, target, "hi", 8)
	for idx, ce := range colds {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pt, err := runKVCacheWarm(ctx, cli, target, cfg, ce, 0.55+0.45*float64(idx)/float64(len(colds)), onProgress)
		if err != nil {
			return err
		}
		res.Points = append(res.Points, pt)
	}
	return nil
}

func runKVCacheCold(ctx context.Context, cli *http.Client, target TargetConfig, cfg kvCacheRunConfig, ctxLen int, progressFrac float64, onProgress ProgressFunc) (kvColdEntry, error) {
	if onProgress != nil {
		onProgress(fmt.Sprintf("KV-cache %s: cold prefill @ %dK", cfg.tier, ctxLen/1024), progressFrac)
	}
	saltBytes := make([]byte, 8)
	_, _ = rand.Read(saltBytes)
	prefix := buildSaltedPrefix(hex.EncodeToString(saltBytes), ctxLen)

	mBefore, hasBefore := scrapeKVCacheMetrics(ctx, cli, target)
	coldPrompt := prefix + "\nQuestion 0: Summarize the document ID in one sentence."
	coldStart := artifacts.NowUnixMilli()
	cold := runStreamingChat(ctx, cli, target, coldPrompt, cfg.outToks)
	recordKVCacheSample(ctx, fmt.Sprintf("kv-cold-%dK", ctxLen/1024), 1, coldStart, ctxLen, false, cold)
	if cold.err != nil {
		return kvColdEntry{}, fmt.Errorf("kv-cache cold prefill @ %d tokens failed: %w", ctxLen, cold.err)
	}
	if cfg.evictMode != "none" && cfg.coldSettleSec > 0 {
		select {
		case <-ctx.Done():
			return kvColdEntry{}, ctx.Err()
		case <-time.After(time.Duration(cfg.coldSettleSec) * time.Second):
		}
	}
	var storeBytes int64
	if mAfter, hasAfter := scrapeKVCacheMetrics(ctx, cli, target); hasBefore && hasAfter {
		storeBytes = maxInt64(0, mAfter.storeBytes-mBefore.storeBytes)
	}
	return kvColdEntry{ctxLen: ctxLen, prefix: prefix, coldMs: cold.ttftMs, storeBytes: storeBytes}, nil
}

func runKVCacheWarm(ctx context.Context, cli *http.Client, target TargetConfig, cfg kvCacheRunConfig, ce kvColdEntry, progressFrac float64, onProgress ProgressFunc) (v1alpha1.BenchmarkKVCachePoint, error) {
	if onProgress != nil {
		onProgress(fmt.Sprintf("KV-cache %s: %d warm hits @ %dK", cfg.tier, cfg.repeats, ce.ctxLen/1024), progressFrac)
	}
	mBefore, hasMetricsBefore := scrapeKVCacheMetrics(ctx, cli, target)
	warmTTFTs := executeKVCacheWarmRepeats(ctx, cli, target, cfg, ce)
	if len(warmTTFTs) == 0 {
		return v1alpha1.BenchmarkKVCachePoint{}, fmt.Errorf("kv-cache warm replays @ %d tokens all failed", ce.ctxLen)
	}
	mAfter, hasMetricsAfter := scrapeKVCacheMetrics(ctx, cli, target)

	sort.Float64s(warmTTFTs)
	coldMs := math.Max(ce.coldMs, 1.0)
	warmMs := math.Max(warmTTFTs[len(warmTTFTs)/2], 1.0)
	speedup := coldMs / warmMs
	savedPct := math.Max(0, (1.0-warmMs/coldMs)*100.0)
	retrievalTokS := float64(ce.ctxLen) / (warmMs / 1000.0)

	pt := v1alpha1.BenchmarkKVCachePoint{
		ContextTokens:       ce.ctxLen,
		ColdTTFTMs:          math.Round(coldMs*10) / 10,
		WarmTTFTMs:          math.Round(warmMs*10) / 10,
		SpeedupFactor:       math.Round(speedup*100) / 100,
		PrefillSavedPct:     math.Round(savedPct*10) / 10,
		RetrievalTokPerSec:  math.Round(retrievalTokS*10) / 10,
		EstimatedHitRatePct: math.Round(math.Min(100.0, savedPct*1.05)*10) / 10,
		StoreBytes:          ce.storeBytes,
	}
	if hasMetricsBefore && hasMetricsAfter {
		pt.DiskHitTokens = maxInt64(0, mAfter.diskHits-mBefore.diskHits)
		pt.HostHitTokens = maxInt64(0, mAfter.hostHits-mBefore.hostHits)
		pt.DeviceHitTokens = maxInt64(0, mAfter.deviceHits-mBefore.deviceHits)
		pt.LoadBytes = maxInt64(0, mAfter.loadBytes-mBefore.loadBytes)
		pt.VerifiedSource = classifyCacheSource(pt.DiskHitTokens, pt.HostHitTokens, pt.DeviceHitTokens)
	}
	return pt, nil
}

func executeKVCacheWarmRepeats(ctx context.Context, cli *http.Client, target TargetConfig, cfg kvCacheRunConfig, ce kvColdEntry) []float64 {
	warmTTFTs := make([]float64, 0, cfg.repeats)
	var mu sync.Mutex
	sem := make(chan struct{}, cfg.conc)
	var wg sync.WaitGroup
	for r := 1; r <= cfg.repeats; r++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(rep int) {
			defer wg.Done()
			defer func() { <-sem }()
			q := fmt.Sprintf("%s\nQuestion %d: What is the session salt token? Reply concisely.", ce.prefix, rep)
			warmStart := artifacts.NowUnixMilli()
			m := runStreamingChat(ctx, cli, target, q, cfg.outToks)
			recordKVCacheSample(ctx, fmt.Sprintf("kv-warm-%dK", ce.ctxLen/1024), cfg.conc, warmStart, ce.ctxLen, true, m)
			if m.err == nil && m.ttftMs > 0 {
				mu.Lock()
				warmTTFTs = append(warmTTFTs, m.ttftMs)
				mu.Unlock()
			}
		}(r)
	}
	wg.Wait()
	return warmTTFTs
}

func recordKVCacheSample(ctx context.Context, stage string, conc int, startedMs int64, ctxLen int, cacheHit bool, m streamMetrics) {
	errStr := ""
	code := int32(200)
	if m.err != nil {
		errStr = m.err.Error()
		code = 500
	}
	RecordSample(ctx, artifacts.RequestSample{
		Stage: stage, Concurrency: int32(conc), StartedAtMs: startedMs,
		PromptTokens: int32(ctxLen), OutputTokens: int32(m.outputTokens),
		TTFTMs: round1(m.ttftMs), TotalMs: round1(m.totalMs),
		CacheHit: cacheHit, SLOMet: m.err == nil, StatusCode: code, Error: errStr,
	})
}

func summarizeKVCacheResult(res *v1alpha1.BenchmarkKVCacheResult) {
	var sumSpeedup, sumSaved, peakRetrieval float64
	var totalDisk, totalHost, totalDev, totalLoad, totalStore int64
	for _, pt := range res.Points {
		sumSpeedup += pt.SpeedupFactor
		sumSaved += pt.PrefillSavedPct
		if pt.RetrievalTokPerSec > peakRetrieval {
			peakRetrieval = pt.RetrievalTokPerSec
		}
		totalDisk += pt.DiskHitTokens
		totalHost += pt.HostHitTokens
		totalDev += pt.DeviceHitTokens
		totalLoad += pt.LoadBytes
		totalStore += pt.StoreBytes
	}
	if n := float64(len(res.Points)); n > 0 {
		res.AvgSpeedupFactor = math.Round((sumSpeedup/n)*100) / 100
		res.AvgPrefillSavedPct = math.Round((sumSaved/n)*10) / 10
		res.PeakRetrievalTokPerS = math.Round(peakRetrieval*10) / 10
	}
	res.VerifiedSource = classifyCacheSource(totalDisk, totalHost, totalDev)
	res.TotalLoadBytes = totalLoad
	res.TotalStoreBytes = totalStore
}

type kvCacheMetricsSnapshot struct {
	diskHits   int64
	hostHits   int64
	deviceHits int64
	loadBytes  int64
	storeBytes int64
}

var (
	reMetricLine   = regexp.MustCompile(`^([a-zA-Z0-9_:]+)(?:\{([^}]*)\})?\s+([0-9.eE+-]+)`)
	reSourceLabel  = regexp.MustCompile(`source="([^"]+)"`)
)

func scrapeKVCacheMetrics(ctx context.Context, cli *http.Client, target TargetConfig) (kvCacheMetricsSnapshot, bool) {
	url := strings.TrimRight(target.BaseURL, "/") + "/metrics"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return kvCacheMetricsSnapshot{}, false
	}
	if target.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+target.AuthToken)
	}
	resp, err := cli.Do(req)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return kvCacheMetricsSnapshot{}, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return kvCacheMetricsSnapshot{}, false
	}
	var snap kvCacheMetricsSnapshot
	foundAny := false
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := reMetricLine.FindStringSubmatch(line)
		if len(m) < 4 {
			continue
		}
		name, labels, rawVal := m[1], m[2], m[3]
		val, err := strconv.ParseFloat(rawVal, 64)
		if err != nil {
			continue
		}
		iv := int64(math.Round(val))
		switch name {
		case "vllm:prompt_tokens_cached_by_source_total":
			foundAny = true
			if sm := reSourceLabel.FindStringSubmatch(labels); len(sm) == 2 {
				switch sm[1] {
				case "disk":
					snap.diskHits += iv
				case "host":
					snap.hostHits += iv
				case "device":
					snap.deviceHits += iv
				}
			}
		case "vllm:kv_offload_load_bytes_total":
			foundAny = true
			snap.loadBytes += iv
		case "vllm:kv_offload_store_bytes_total":
			foundAny = true
			snap.storeBytes += iv
		}
	}
	return snap, foundAny
}

func classifyCacheSource(diskHits, hostHits, devHits int64) string {
	total := diskHits + hostHits + devHits
	if total <= 0 {
		return ""
	}
	if diskHits > 0 && hostHits == 0 && devHits == 0 {
		return "disk"
	}
	if hostHits > 0 && diskHits == 0 && devHits == 0 {
		return "host"
	}
	if devHits > 0 && diskHits == 0 && hostHits == 0 {
		return "device"
	}
	// If >=80% came from one tier, report that tier; otherwise "mixed".
	if float64(diskHits)/float64(total) >= 0.8 {
		return "disk"
	}
	if float64(hostHits)/float64(total) >= 0.8 {
		return "host"
	}
	if float64(devHits)/float64(total) >= 0.8 {
		return "device"
	}
	return "mixed"
}

func callResetPrefixCache(ctx context.Context, cli *http.Client, target TargetConfig) error {
	url := strings.TrimRight(target.BaseURL, "/") + "/reset_prefix_cache"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	if target.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+target.AuthToken)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("POST /reset_prefix_cache returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func buildSaltedPrefix(salt string, approxTokens int) string {
	if approxTokens < 128 {
		approxTokens = 128
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Document Session Salt: %s\n", salt))
	chunk := "Telemetry record: distributed inference cluster metrics, KV cache block alignment, NVMe page throughput, and prefix reuse verification. "
	// ~20 tokens per chunk
	repeats := approxTokens / 20
	if repeats < 4 {
		repeats = 4
	}
	for i := 0; i < repeats; i++ {
		sb.WriteString(fmt.Sprintf("[%05d] %s", i, chunk))
	}
	return sb.String()
}
