package benchmark

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// RunLongContext runs a salted cold-prefill and multi-key exact retrieval benchmark at the requested context length.
func RunLongContext(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkLongContextSpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkLongContextResult, error) {
	targetTokens, numKeys, reservedOut := resolveLongContextParams(spec)
	if onProgress != nil {
		onProgress(fmt.Sprintf("Long-context cold prefill (%dK tokens, %d keys)", targetTokens/1024, numKeys), 0.1)
	}

	prompt, keys, estInputTokens := BuildSaltedLongContextPrompt(targetTokens, numKeys)
	res := &v1alpha1.BenchmarkLongContextResult{
		TargetTokens: targetTokens, InputTokens: estInputTokens, ReservedOutputTokens: reservedOut,
		KeysTotal: len(keys), KeysExpected: keys,
	}

	resp, start, err := sendLongContextRequest(ctx, target, prompt, reservedOut)
	if err != nil {
		res.Error = err.Error()
		return res, err
	}
	defer resp.Body.Close()

	streamStats := consumeLongContextSSE(resp.Body)
	if streamStats.firstTokenAt.IsZero() {
		err = fmt.Errorf("empty long-context response")
		res.Error = err.Error()
		return res, err
	}
	populateLongContextMetrics(res, start, streamStats, keys)
	return res, nil
}

func resolveLongContextParams(spec *v1alpha1.BenchmarkLongContextSpec) (int, int, int) {
	targetTokens, numKeys, reservedOut := 131072, 3, 512
	if spec != nil {
		if spec.TargetTokens > 0 {
			targetTokens = spec.TargetTokens
		}
		if spec.NumKeys > 0 {
			numKeys = spec.NumKeys
		}
		if spec.ReservedOutputTokens > 0 {
			reservedOut = spec.ReservedOutputTokens
		}
	}
	if numKeys > 10 {
		numKeys = 10
	}
	return targetTokens, numKeys, reservedOut
}

func sendLongContextRequest(ctx context.Context, target TargetConfig, prompt string, reservedOut int) (*http.Response, time.Time, error) {
	cli := &http.Client{Timeout: 15 * time.Minute}
	bodyBytes, _ := json.Marshal(map[string]any{
		"model":          target.ModelID,
		"messages":       []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens":     reservedOut,
		"temperature":    0.0,
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
	})
	u := strings.TrimRight(target.BaseURL, "/") + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+target.AuthToken)
	}
	start := time.Now()
	resp, err := cli.Do(req)
	if err != nil {
		return nil, start, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, start, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp, start, nil
}

type longContextStreamStats struct {
	firstTokenAt   time.Time
	fullOut        string
	promptToks     int
	completionToks int
	chunkCount     int
}

func consumeLongContextSSE(body io.Reader) longContextStreamStats {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var stats longContextStreamStats
	var fullOut strings.Builder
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
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				stats.promptToks = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				stats.completionToks = chunk.Usage.CompletionTokens
			}
		}
		if len(chunk.Choices) > 0 {
			if txt := chunk.Choices[0].Delta.Content + chunk.Choices[0].Delta.ReasoningContent; txt != "" {
				if stats.firstTokenAt.IsZero() {
					stats.firstTokenAt = time.Now()
				}
				stats.chunkCount++
				fullOut.WriteString(txt)
			}
		}
	}
	stats.fullOut = fullOut.String()
	return stats
}

func populateLongContextMetrics(res *v1alpha1.BenchmarkLongContextResult, start time.Time, st longContextStreamStats, keys []string) {
	totalSec := time.Since(start).Seconds()
	ttftSec := math.Max(st.firstTokenAt.Sub(start).Seconds(), 0.001)
	if st.promptToks > 0 {
		res.InputTokens = st.promptToks
	}
	completionToks := st.completionToks
	if completionToks <= 0 {
		if st.chunkCount > 0 {
			completionToks = st.chunkCount
		} else {
			completionToks = maxInt(1, len(st.fullOut)/4)
		}
	}
	decodeSec := totalSec - ttftSec
	if decodeSec <= 0.01 {
		decodeSec = totalSec
	}
	res.TTFTSeconds = round2(ttftSec)
	res.ColdPrefillTokPerSec = round1(float64(res.InputTokens) / ttftSec)
	res.DecodeTokPerSec = round2(float64(completionToks) / decodeSec)
	for _, k := range keys {
		if strings.Contains(st.fullOut, k) {
			res.KeysMatched = append(res.KeysMatched, k)
		}
	}
	res.KeysFound = len(res.KeysMatched)
}

// BuildSaltedLongContextPrompt builds a cold-prefill prompt with a unique run salt and N exact random keys
// embedded at evenly spaced depths across ~targetTokens tokens.
func BuildSaltedLongContextPrompt(targetTokens, numKeys int) (string, []string, int) {
	if targetTokens < 1024 {
		targetTokens = 1024
	}
	if numKeys < 1 {
		numKeys = 3
	}
	saltBytes := make([]byte, 8)
	_, _ = rand.Read(saltBytes)
	salt := strings.ToUpper(hex.EncodeToString(saltBytes))

	labels := []string{"ALPHA", "BRAVO", "DELTA", "GAMMA", "OMEGA", "SIGMA", "THETA", "ZETA", "KAPPA", "LAMBDA"}
	keys := make([]string, numKeys)
	for i := 0; i < numKeys; i++ {
		kb := make([]byte, 3)
		_, _ = rand.Read(kb)
		keys[i] = fmt.Sprintf("KEY-%s-%s", labels[i%len(labels)], strings.ToUpper(hex.EncodeToString(kb)))
	}

	// ~24 tokens per filler line (~105 chars)
	const fillerLine = "Cluster telemetry log entry: scheduler balanced inference replicas across heterogeneous compute nodes without contention.\n"
	const tokensPerLine = 22
	totalLines := maxInt(numKeys*4, (targetTokens-160)/tokensPerLine)

	positions := make(map[int]string, numKeys)
	for i, k := range keys {
		// Evenly place keys at e.g. 15%, 50%, 85%
		frac := (float64(i) + 0.5) / float64(numKeys)
		pos := int(frac * float64(totalLines))
		if pos < 1 {
			pos = 1
		}
		if pos >= totalLines {
			pos = totalLines - 1
		}
		positions[pos] = fmt.Sprintf("[AUDIT RECORD #%d · RUN %s] The exact verification key #%d is: %s\n", i+1, salt, i+1, k)
	}

	var sb strings.Builder
	sb.Grow(totalLines*len(fillerLine) + 512)
	sb.WriteString(fmt.Sprintf("SESSION_SALT=%s\nRead the following operational log archive carefully and extract every exact verification key.\n\n", salt))
	for i := 0; i < totalLines; i++ {
		if rec, ok := positions[i]; ok {
			sb.WriteString(rec)
		}
		sb.WriteString(fillerLine)
	}
	sb.WriteString(fmt.Sprintf("\nList all %d exact verification keys (format KEY-XXXX-YYYYYY) found in the archive above, one per line, with no extra commentary.", numKeys))

	estTokens := sb.Len() / 4
	return sb.String(), keys, estTokens
}
