package benchmark

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

// RunKVCache benchmarks cold prefill vs. warm shared-prefix retrieval across context lengths
// to quantify GPU prefix cache, CPU staging, local NVMe, or shared NFS/LMCache tiers.
func RunKVCache(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkKVCacheSpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkKVCacheResult, error) {
	ctxLens := []int{8192, 16384, 32768}
	repeats := 3
	conc := 1
	outToks := 64
	tier := "default"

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
	}

	cli := &http.Client{Timeout: 300 * time.Second}
	res := &v1alpha1.BenchmarkKVCacheResult{
		TierLabel: tier,
		Points:    make([]v1alpha1.BenchmarkKVCachePoint, 0, len(ctxLens)),
	}

	var sumSpeedup, sumSaved, peakRetrieval float64
	for idx, ctxLen := range ctxLens {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if onProgress != nil {
			onProgress(fmt.Sprintf("KV-cache %s: cold prefill @ %dK", tier, ctxLen/1024), float64(idx)/float64(len(ctxLens)))
		}

		// Unique salt guarantees a genuine cold prefill on pass 0.
		saltBytes := make([]byte, 8)
		_, _ = rand.Read(saltBytes)
		salt := hex.EncodeToString(saltBytes)
		prefix := buildSaltedPrefix(salt, ctxLen)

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
			return nil, fmt.Errorf("kv-cache cold prefill @ %d tokens failed: %w", ctxLen, cold.err)
		}

		if onProgress != nil {
			onProgress(fmt.Sprintf("KV-cache %s: %d warm hits @ %dK", tier, repeats, ctxLen/1024), (float64(idx)+0.5)/float64(len(ctxLens)))
		}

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
				q := fmt.Sprintf("%s\nQuestion %d: What is the session salt token? Reply concisely.", prefix, rep)
				warmStart := artifacts.NowUnixMilli()
				m := runStreamingChat(ctx, cli, target, q, outToks)
				warmErr := ""
				warmCode := int32(200)
				if m.err != nil {
					warmErr = m.err.Error()
					warmCode = 500
				}
				RecordSample(ctx, artifacts.RequestSample{
					Stage:        fmt.Sprintf("kv-warm-%dK", ctxLen/1024),
					Concurrency:  int32(conc),
					StartedAtMs:  warmStart,
					PromptTokens: int32(ctxLen),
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
			return nil, fmt.Errorf("kv-cache warm replays @ %d tokens all failed", ctxLen)
		}
		sort.Float64s(warmTTFTs)
		warmMed := warmTTFTs[len(warmTTFTs)/2]
		coldMs := math.Max(cold.ttftMs, 1.0)
		warmMs := math.Max(warmMed, 1.0)

		speedup := coldMs / warmMs
		savedPct := math.Max(0, (1.0-warmMs/coldMs)*100.0)
		retrievalTokS := float64(ctxLen) / (warmMs / 1000.0)
		hitRate := math.Min(100.0, savedPct*1.05)

		res.Points = append(res.Points, v1alpha1.BenchmarkKVCachePoint{
			ContextTokens:       ctxLen,
			ColdTTFTMs:          math.Round(coldMs*10) / 10,
			WarmTTFTMs:          math.Round(warmMs*10) / 10,
			SpeedupFactor:       math.Round(speedup*100) / 100,
			PrefillSavedPct:     math.Round(savedPct*10) / 10,
			RetrievalTokPerSec:  math.Round(retrievalTokS*10) / 10,
			EstimatedHitRatePct: math.Round(hitRate*10) / 10,
		})
		sumSpeedup += speedup
		sumSaved += savedPct
		if retrievalTokS > peakRetrieval {
			peakRetrieval = retrievalTokS
		}
	}

	if n := float64(len(res.Points)); n > 0 {
		res.AvgSpeedupFactor = math.Round((sumSpeedup/n)*100) / 100
		res.AvgPrefillSavedPct = math.Round((sumSaved/n)*10) / 10
		res.PeakRetrievalTokPerS = math.Round(peakRetrieval*10) / 10
	}
	return res, nil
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
