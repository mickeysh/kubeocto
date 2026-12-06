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

func TestReasoningBudgetFloorAndExhaustion(t *testing.T) {
	var seenMaxToks int
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenMaxToks = req.MaxTokens
		w.Header().Set("Content-Type", "application/json")
		if mode == "exhausted" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "length",
					"message": map[string]string{
						"content":           "",
						"reasoning_content": "still thinking about the answer...",
					},
				}},
				"usage": map[string]int{"completion_tokens": req.MaxTokens},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]string{"content": "42", "reasoning_content": "short thought"},
			}},
			"usage": map[string]int{"completion_tokens": 12},
		})
	}))
	defer srv.Close()

	cli := srv.Client()
	target := TargetConfig{BaseURL: srv.URL, ModelID: "reasoner"}

	ans, _, err := runNonStreamingChat(context.Background(), cli, target, "21*2?", 64)
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if ans != "42" {
		t.Fatalf("expected 42, got %q", ans)
	}
	if seenMaxToks < 2048 {
		t.Fatalf("expected reasoning budget floor >= 2048, got max_tokens=%d", seenMaxToks)
	}

	mode = "exhausted"
	_, _, err = runNonStreamingChat(context.Background(), cli, target, "hard prompt", 128)
	if err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("expected reasoning exhaustion error, got %v", err)
	}
}

func TestParseLMEvalOutputGroupAndSubtasks(t *testing.T) {
	// Reproduces real lm-eval output where groups contain integer sample_len keys
	// and mmlu_flan_cot_zeroshot requires weighted averaging across subtasks.
	sample := LMEvalJSONStart + "\n" + `{
		"groups": {
			"mmlu_flan_cot_zeroshot": {"sample_len": 1296},
			"bbh_cot_zeroshot": {"exact_match,get-answer": 0.60, "sample_len": 270}
		},
		"results": {
			"gsm8k": {"exact_match,strict-match": 0.80, "exact_match_stderr,strict-match": 0.03},
			"mmlu_flan_cot_zeroshot_astronomy": {"exact_match,strict-match": 0.50},
			"mmlu_flan_cot_zeroshot_physics": {"exact_match,strict-match": 0.90}
		},
		"n-samples": {
			"gsm8k": {"effective": 50},
			"mmlu_flan_cot_zeroshot_astronomy": {"effective": 10},
			"mmlu_flan_cot_zeroshot_physics": {"effective": 30},
			"bbh_cot_zeroshot": {"effective": 270}
		}
	}` + "\n" + LMEvalJSONEnd

	res, err := ParseLMEvalOutput(sample)
	if err != nil {
		t.Fatalf("ParseLMEvalOutput failed: %v", err)
	}
	// Weighted avg of mmlu: (0.5*10 + 0.9*30) / 40 = 32/40 = 0.80 -> 80.0%
	if res.Categories["mmlu_flan_cot_zeroshot"].Score != 80.0 {
		t.Fatalf("expected weighted mmlu 80.0%%, got %+v", res.Categories["mmlu_flan_cot_zeroshot"])
	}
	if res.Categories["bbh_cot_zeroshot"].Score != 60.0 {
		t.Fatalf("expected bbh 60.0%%, got %+v", res.Categories["bbh_cot_zeroshot"])
	}
	if res.Categories["gsm8k"].Score != 80.0 {
		t.Fatalf("expected gsm8k 80.0%%, got %+v", res.Categories["gsm8k"])
	}
	if res.OverallScore > 100.0 || res.OverallScore < 70.0 {
		t.Fatalf("unexpected overall score (sample_len leaked?): %.1f", res.OverallScore)
	}
}

func TestFieldReportMTPDeltaAndLongContext(t *testing.T) {
	m := computeMTPDelta(
		specDecodeCounters{accepted: 100, draft: 200, drafts: 100},
		specDecodeCounters{accepted: 879, draft: 1200, drafts: 600},
	)
	if m == nil || m.AcceptancePct != 77.9 || m.MeanAcceptedLength != 2.558 {
		t.Fatalf("unexpected MTP delta: %+v", m)
	}

	prompt, keys, est := BuildSaltedLongContextPrompt(4096, 3)
	if len(keys) != 3 || est < 1000 {
		t.Fatalf("unexpected prompt keys=%v est=%d", keys, est)
	}
	for _, k := range keys {
		if !strings.Contains(prompt, k) {
			t.Fatalf("expected key %q in salted prompt", k)
		}
	}

	// Mock SSE server that extracts KEY-... from the incoming prompt and streams them back.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var found []string
		for _, word := range strings.Fields(body.Messages[0].Content) {
			word = strings.TrimRight(word, ".,:")
			if strings.HasPrefix(word, "KEY-") {
				found = append(found, word)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]string{"content": strings.Join(found, "\n")}}},
			"usage":   map[string]int{"prompt_tokens": 4096, "completion_tokens": 32},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	defer srv.Close()

	res, err := RunLongContext(context.Background(), TargetConfig{BaseURL: srv.URL, ModelID: "test-model"}, &v1alpha1.BenchmarkLongContextSpec{
		Enabled:      true,
		TargetTokens: 4096,
		NumKeys:      3,
	}, nil)
	if err != nil {
		t.Fatalf("RunLongContext failed: %v", err)
	}
	if res.KeysFound != 3 || res.KeysTotal != 3 || res.InputTokens != 4096 || res.ColdPrefillTokPerSec <= 0 {
		t.Fatalf("unexpected long-context result: %+v", res)
	}
}
