package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

func TestRunPerfAndQuality(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""
		if len(req.Messages) > 0 {
			prompt = req.Messages[0].Content
		}

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			for i := 0; i < 8; i++ {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"tok \"}}]}\n\n")
				if fl != nil {
					fl.Flush()
				}
			}
			fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"completion_tokens\":32}}\n\n")
			fmt.Fprintf(w, "data: [DONE]\n\n")
			return
		}

		var answer string
		switch {
		case strings.Contains(prompt, "4 GPU nodes"):
			answer = "Total is 462 tokens/sec."
		case strings.Contains(prompt, "128 GiB"):
			answer = "26"
		case strings.Contains(prompt, "slowest"):
			answer = "C"
		case strings.Contains(prompt, "EvictExpired"):
			answer = "func EvictExpired(m map[string]int64, now int64) int { n := 0; for k, v := range m { if v <= now { delete(m, k); n++ } }; return n }"
		case strings.Contains(prompt, "dedupe_keep_order"):
			answer = "def dedupe_keep_order(items):\n    seen = set()\n    return [x for x in items if not (x in seen or seen.add(x))]"
		case strings.Contains(prompt, "minReplicas"):
			answer = `{"namespace":"inference","minReplicas":2,"labels":{"tier":"gpu"}}`
		case strings.Contains(prompt, "model-a"):
			answer = `[{"action":"unload","target":"model-a"},{"action":"load","target":"model-b"}]`
		case strings.Contains(prompt, "3 benefits"):
			answer = "- Automated reconciliation\n- Self-healing rollbacks\n- Unified declarative API"
		case strings.Contains(prompt, "CSV"):
			answer = "name,engine,port\nqwen3,vllm,8000"
		case strings.Contains(prompt, "OCTO-7492-TEAL"):
			answer = "OCTO-7492-TEAL"
		default:
			answer = "ok"
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": answer}}},
			"usage":   map[string]int{"completion_tokens": 16},
		})
	}))
	defer srv.Close()

	target := TargetConfig{BaseURL: srv.URL, ModelID: "test-model", AuthToken: "test-key", MemoryGiB: 16}

	perfRes, err := RunPerf(context.Background(), target, &v1alpha1.BenchmarkPerfSpec{
		Concurrency:      []int{1, 2},
		PromptTokens:     64,
		OutputTokens:     32,
		RequestsPerLevel: 2,
		WarmupRequests:   1,
	}, nil)
	if err != nil {
		t.Fatalf("RunPerf failed: %v", err)
	}
	if len(perfRes.Levels) != 2 || perfRes.SingleStreamTokPerSec <= 0 || perfRes.EfficiencyTokPerSecGiB <= 0 {
		t.Fatalf("unexpected perf result: %+v", perfRes)
	}

	qualRes, err := RunQuality(context.Background(), target, &v1alpha1.BenchmarkQualitySpec{
		Depth:          "quick",
		ContextLengths: []int{512},
	}, nil)
	if err != nil {
		t.Fatalf("RunQuality failed: %v", err)
	}
	if qualRes.TotalCount < 8 || qualRes.OverallScore < 80 {
		t.Fatalf("unexpected quick quality result: %.1f%% (%d/%d)", qualRes.OverallScore, qualRes.PassedCount, qualRes.TotalCount)
	}

	// Verify Deep suite has 40+ cases across all 7 categories
	deepCases := buildQualityCases(map[string]bool{
		"reasoning": true, "coding": true, "json": true, "instruction": true, "rag": true, "knowledge": true, "needle": true,
	}, []int{4096, 16384}, 3)
	if len(deepCases) < 45 {
		t.Fatalf("expected 45+ deep quality cases, got %d", len(deepCases))
	}

	// Verify lm-eval JSON output parser
	sampleLogs := "some startup output\n" + LMEvalJSONStart + "\n" +
		`{"results":{"gsm8k":{"exact_match,strict-match":0.84,"exact_match_stderr,strict-match":0.02},"ifeval":{"prompt_level_strict_acc,none":0.78}},"n-samples":{"gsm8k":{"effective":50},"ifeval":{"effective":50}}}` +
		"\n" + LMEvalJSONEnd + "\n"
	lmRes, err := ParseLMEvalOutput(sampleLogs)
	if err != nil {
		t.Fatalf("ParseLMEvalOutput failed: %v", err)
	}
	if lmRes.OverallScore != 81.0 || lmRes.Categories["gsm8k"].Score != 84.0 || lmRes.Categories["ifeval"].Score != 78.0 {
		t.Fatalf("unexpected lm-eval parse result: %+v", lmRes)
	}
}
