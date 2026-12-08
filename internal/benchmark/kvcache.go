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

// RunKVCacheWithEvict benchmarks cold prefill vs. warm shared-prefix retrieval across context lengths,
// optionally performing cache eviction between all cold prefills and all warm replays and scraping
// vLLM /metrics to verify whether warm hits were served from disk, host RAM, or GPU device HBM.
func RunKVCacheWithEvict(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkKVCacheSpec, evictFn KVCacheEvictFunc, onProgress ProgressFunc) (*v1alpha1.BenchmarkKVCacheResult, error) {
	ctxLens := []int{8192, 16384, 32768}
	repeats := 3
	conc := 1
	outToks := 64
	tier := "default"
	evictMode := "none"
	coldSettleSec := 3

	if spec != nil {
		if len(spec.ContextLengths) > 0 {
			ctxLens = spec.ContextLengths
		}
		if spec.Repeats > 0 {
			repeats = spec.Repeats
		}
		if spec.Concurrency > 0 {
			conc = spec.Concurrency
		}
		if spec.ReservedOutputToks > 0 {
			outToks = spec.ReservedOutputToks
		}
		if strings.TrimSpace(spec.TierLabel) != "" {
			tier = strings.TrimSpace(spec.TierLabel)
		}
		if m := strings.ToLower(strings.TrimSpace(spec.EvictMode)); m != "" {
			evictMode = m
		}
		if spec.ColdSettleSeconds > 0 {
			coldSettleSec = spec.ColdSettleSeconds
		}
	}

	if evictMode == "pod-restart" && evictFn == nil {
		return nil, fmt.Errorf("evictMode=pod-restart requires a Kubernetes-backed ModelServer")
	}

	cli := &http.Client{Timeout: 300 * time.Second}
	res := &v1alpha1.BenchmarkKVCacheResult{
		TierLabel: tier,
		EvictMode: evictMode,
		Points:    make([]v1alpha1.BenchmarkKVCachePoint, 0, len(ctxLens)),
	}

	type coldEntry struct {
		ctxLen     int
		prefix     string
		coldMs     float64
		storeBytes int64
	}

	runWarmForPoint := func(ce coldEntry, progressFrac float64) (v1alpha1.BenchmarkKVCachePoint, error) {
		if onProgress != nil {
			onProgress(fmt.Sprintf("KV-cache %s: %d warm hits @ %dK", tier, repeats, ce.ctxLen/1024), progressFrac)
		}

		mBefore, hasMetricsBefore := scrapeKVCacheMetrics(ctx, cli, target)
		warmTTFTs := make([]float64, 0, repeats)
		var mu sync.Mutex
		sem := make(chan struct{}, conc)
		var wg sync.WaitGroup
		for r := 1; r <= repeats; r++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(rep int) {
				defer wg.Done()
				defer func() { <-sem }()
				q := fmt.Sprintf("%s\nQuestion %d: What is the session salt token? Reply concisely.", ce.prefix, rep)
				warmStart := artifacts.NowUnixMilli()
				m := runStreamingChat(ctx, cli, target, q, outToks)
				warmErr := ""
				warmCode := int32(200)
				if m.err != nil {
					warmErr = m.err.Error()
					warmCode = 500
				}
				RecordSample(ctx, artifacts.RequestSample{
					Stage:        fmt.Sprintf("kv-warm-%dK", ce.ctxLen/1024),
					Concurrency:  int32(conc),
					StartedAtMs:  warmStart,
					PromptTokens: int32(ce.ctxLen),
					OutputTokens: int32(m.outputTokens),
					TTFTMs:       round1(m.ttftMs),
					TotalMs:      round1(m.totalMs),
					CacheHit:     true,
					SLOMet:       m.err == nil,
					StatusCode:   warmCode,
					Error:        warmErr,
				})
				if m.err == nil && m.ttftMs > 0 {
					mu.Lock()
					warmTTFTs = append(warmTTFTs, m.ttftMs)
					mu.Unlock()
				}
			}(r)
		}
		wg.Wait()

		if len(warmTTFTs) == 0 {
			return v1alpha1.BenchmarkKVCachePoint{}, fmt.Errorf("kv-cache warm replays @ %d tokens all failed", ce.ctxLen)
		}
		mAfter, hasMetricsAfter := scrapeKVCacheMetrics(ctx, cli, target)

		sort.Float64s(warmTTFTs)
		warmMed := warmTTFTs[len(warmTTFTs)/2]
		coldMs := math.Max(ce.coldMs, 1.0)
		warmMs := math.Max(warmMed, 1.0)

		speedup := coldMs / warmMs
		savedPct := math.Max(0, (1.0-warmMs/coldMs)*100.0)
		retrievalTokS := float64(ce.ctxLen) / (warmMs / 1000.0)
		hitRate := math.Min(100.0, savedPct*1.05)

		pt := v1alpha1.BenchmarkKVCachePoint{
			ContextTokens:       ce.ctxLen,
			ColdTTFTMs:          math.Round(coldMs*10) / 10,
			WarmTTFTMs:          math.Round(warmMs*10) / 10,
			SpeedupFactor:       math.Round(speedup*100) / 100,
			PrefillSavedPct:     math.Round(savedPct*10) / 10,
			RetrievalTokPerSec:  math.Round(retrievalTokS*10) / 10,
			EstimatedHitRatePct: math.Round(hitRate*10) / 10,
			StoreBytes:          ce.storeBytes,
		}
		if hasMetricsBefore && hasMetricsAfter {
			dDisk := maxInt64(0, mAfter.diskHits-mBefore.diskHits)
			dHost := maxInt64(0, mAfter.hostHits-mBefore.hostHits)
			dDev := maxInt64(0, mAfter.deviceHits-mBefore.deviceHits)
			dLoad := maxInt64(0, mAfter.loadBytes-mBefore.loadBytes)
			pt.DiskHitTokens = dDisk
			pt.HostHitTokens = dHost
			pt.DeviceHitTokens = dDev
			pt.LoadBytes = dLoad
			pt.VerifiedSource = classifyCacheSource(dDisk, dHost, dDev)
		}
		return pt, nil
	}

	runColdForLen := func(ctxLen int, progressFrac float64) (coldEntry, error) {
		if onProgress != nil {
			onProgress(fmt.Sprintf("KV-cache %s: cold prefill @ %dK", tier, ctxLen/1024), progressFrac)
		}
		saltBytes := make([]byte, 8)
		_, _ = rand.Read(saltBytes)
		salt := hex.EncodeToString(saltBytes)
		prefix := buildSaltedPrefix(salt, ctxLen)

		mBefore, hasBefore := scrapeKVCacheMetrics(ctx, cli, target)
		coldPrompt := prefix + "\nQuestion 0: Summarize the document ID in one sentence."
		coldStart := artifacts.NowUnixMilli()
		cold := runStreamingChat(ctx, cli, target, coldPrompt, outToks)
		coldErr := ""
		coldCode := int32(200)
		if cold.err != nil {
			coldErr = cold.err.Error()
			coldCode = 500
		}
		RecordSample(ctx, artifacts.RequestSample{
			Stage:        fmt.Sprintf("kv-cold-%dK", ctxLen/1024),
			Concurrency:  1,
			StartedAtMs:  coldStart,
			PromptTokens: int32(ctxLen),
			OutputTokens: int32(cold.outputTokens),
			TTFTMs:       round1(cold.ttftMs),
			TotalMs:      round1(cold.totalMs),
			CacheHit:     false,
			SLOMet:       cold.err == nil,
			StatusCode:   coldCode,
			Error:        coldErr,
		})
		if cold.err != nil {
			return coldEntry{}, fmt.Errorf("kv-cache cold prefill @ %d tokens failed: %w", ctxLen, cold.err)
		}
		var storeBytes int64
		if evictMode != "none" && coldSettleSec > 0 {
			select {
			case <-ctx.Done():
				return coldEntry{}, ctx.Err()
			case <-time.After(time.Duration(coldSettleSec) * time.Second):
			}
		}
		if mAfter, hasAfter := scrapeKVCacheMetrics(ctx, cli, target); hasBefore && hasAfter {
			storeBytes = maxInt64(0, mAfter.storeBytes-mBefore.storeBytes)
		}
		return coldEntry{
			ctxLen:     ctxLen,
			prefix:     prefix,
			coldMs:     cold.ttftMs,
			storeBytes: storeBytes,
		}, nil
	}

	if evictMode == "none" {
		// Fast single-pass mode (measures GPU HBM / active prefix cache directly).
		for idx, ctxLen := range ctxLens {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			ce, err := runColdForLen(ctxLen, float64(idx)/float64(len(ctxLens)))
			if err != nil {
				return nil, err
			}
			pt, err := runWarmForPoint(ce, (float64(idx)+0.5)/float64(len(ctxLens)))
			if err != nil {
				return nil, err
			}
			res.Points = append(res.Points, pt)
		}
	} else {
		// Two-phase true disk-spill mode:
		// Phase 1: run all cold prefills so all KV blocks flush to disk.
		// Evict:   wipe GPU HBM + CPU RAM (pod-restart or /reset_prefix_cache).
		// Phase 2: replay all saved prefixes from disk and verify via /metrics.
		_ = runStreamingChat(ctx, cli, target, "hi", 8)

		colds := make([]coldEntry, 0, len(ctxLens))
		for idx, ctxLen := range ctxLens {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			ce, err := runColdForLen(ctxLen, 0.40*float64(idx)/float64(len(ctxLens)))
			if err != nil {
				return nil, err
			}
			colds = append(colds, ce)
		}

		if onProgress != nil {
			onProgress(fmt.Sprintf("KV-cache %s: evicting GPU/CPU cache (%s)", tier, evictMode), 0.45)
		}
		switch evictMode {
		case "pod-restart":
			if err := evictFn(ctx); err != nil {
				return nil, fmt.Errorf("kv-cache eviction (pod-restart) failed: %w", err)
			}
		case "reset-api":
			if err := callResetPrefixCache(ctx, cli, target); err != nil {
				return nil, fmt.Errorf("kv-cache eviction (reset-api) failed: %w", err)
			}
		default:
			return nil, fmt.Errorf("unsupported kvCache.evictMode %q (expected none, pod-restart, or reset-api)", evictMode)
		}

		// Tiny warmup ping after eviction so the first disk-spill replay doesn't include 1st-request JIT overhead.
		_ = runStreamingChat(ctx, cli, target, "hi", 8)

		for idx, ce := range colds {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			pt, err := runWarmForPoint(ce, 0.55+0.45*float64(idx)/float64(len(colds)))
			if err != nil {
				return nil, err
			}
			res.Points = append(res.Points, pt)
		}
	}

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
	return res, nil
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
