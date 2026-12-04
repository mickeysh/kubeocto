package benchmark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

type qualityCase struct {
	id       string
	category string
	title    string
	prompt   string
	check    string
	maxToks  int
	grade    func(resp string) bool
}

// RunQuality executes KubeOcto's deterministic, air-gap-safe quality evaluation suites.
func RunQuality(ctx context.Context, target TargetConfig, spec *v1alpha1.BenchmarkQualitySpec, onProgress ProgressFunc) (*v1alpha1.BenchmarkQualityResult, error) {
	selectedCats := map[string]bool{
		"reasoning":   true,
		"coding":      true,
		"json":        true,
		"instruction": true,
		"needle":      true,
	}
	ctxLengths := []int{4096, 16384}

	if spec != nil {
		if len(spec.Categories) > 0 {
			selectedCats = map[string]bool{}
			for _, c := range spec.Categories {
				selectedCats[strings.ToLower(strings.TrimSpace(c))] = true
			}
		}
		if len(spec.ContextLengths) > 0 {
			ctxLengths = spec.ContextLengths
		}
	}

	cases := buildQualityCases(selectedCats, ctxLengths)
	if len(cases) == 0 {
		return nil, fmt.Errorf("no quality test cases selected")
	}

	cli := &http.Client{Timeout: 180 * time.Second}
	res := &v1alpha1.BenchmarkQualityResult{
		Categories: map[string]v1alpha1.BenchmarkCategoryScore{},
	}

	for idx, tc := range cases {
		if onProgress != nil {
			onProgress(fmt.Sprintf("Quality %d/%d: %s", idx+1, len(cases), tc.title), float64(idx+1)/float64(len(cases)+1))
		}
		start := time.Now()
		text, outToks, err := runNonStreamingChat(ctx, cli, target, tc.prompt, tc.maxToks)
		latMs := time.Since(start).Milliseconds()

		passed := false
		errStr := ""
		if err != nil {
			errStr = err.Error()
		} else {
			passed = tc.grade(stripThinkBlocks(text))
		}

		// Trim displayed prompt for huge needle-in-haystack cases so CRD status stays compact.
		displayPrompt := tc.prompt
		if len(displayPrompt) > 400 {
			displayPrompt = displayPrompt[:240] + "\n... [context omitted] ...\n" + displayPrompt[len(displayPrompt)-120:]
		}
		displayResp := strings.TrimSpace(text)
		if len(displayResp) > 1500 {
			displayResp = displayResp[:1500] + "…"
		}

		res.Cases = append(res.Cases, v1alpha1.BenchmarkQualityCaseResult{
			ID:           tc.id,
			Category:     tc.category,
			Title:        tc.title,
			Prompt:       displayPrompt,
			Check:        tc.check,
			Passed:       passed,
			LatencyMs:    latMs,
			OutputTokens: outToks,
			Response:     displayResp,
			Error:        errStr,
		})

		cat := res.Categories[tc.category]
		cat.Total++
		res.TotalCount++
		if passed {
			cat.Passed++
			res.PassedCount++
		}
		cat.Score = round1((float64(cat.Passed) / float64(cat.Total)) * 100.0)
		res.Categories[tc.category] = cat
	}

	if res.TotalCount > 0 {
		res.OverallScore = round1((float64(res.PassedCount) / float64(res.TotalCount)) * 100.0)
	}
	return res, nil
}

func buildQualityCases(cats map[string]bool, ctxLengths []int) []qualityCase {
	var out []qualityCase

	if cats["reasoning"] {
		out = append(out,
			qualityCase{
				id:       "reason-rate-limit",
				category: "reasoning",
				title:    "Reasoning — Multi-step Cluster Throughput Math",
				prompt:   "A cluster has 4 GPU nodes. Each node serves 35 tokens/sec per stream and runs 3 concurrent streams. After a 20% throughput upgrade on 2 of the nodes (the other 2 stay unchanged), what is the total cluster tokens/sec? Show brief work and end with the final number.",
				check:    "Final numeric answer equals 462",
				maxToks:  512,
				grade:    func(r string) bool { return containsNumber(r, "462") },
			},
			qualityCase{
				id:       "reason-memory-budget",
				category: "reasoning",
				title:    "Reasoning — Unified Memory Allocation",
				prompt:   "A server has 128 GiB of memory. The OS reserves 18 GiB. You load one 42 GiB model and three 14 GiB models. How many GiB remain free? Answer with the final number.",
				check:    "Final numeric answer equals 26",
				maxToks:  512,
				grade:    func(r string) bool { return containsNumber(r, "26") },
			},
			qualityCase{
				id:       "reason-logic-order",
				category: "reasoning",
				title:    "Reasoning — Transitive Ordering Deduction",
				prompt:   "Model A is faster than Model B. Model C is slower than Model D. Model B is faster than Model D. Which model is the slowest? Reply with just the model letter (A, B, C, or D).",
				check:    "Identifies Model C as slowest",
				maxToks:  256,
				grade: func(r string) bool {
					s := strings.TrimSpace(strings.ToUpper(r))
					return s == "C" || strings.Contains(s, "MODEL C") || strings.HasSuffix(s, " C") || strings.HasSuffix(s, " C.")
				},
			},
		)
	}

	if cats["coding"] {
		out = append(out,
			qualityCase{
				id:       "code-ttl-evict",
				category: "coding",
				title:    "Coding — Go TTL Cache Eviction Boundary",
				prompt:   "Write a Go function `func EvictExpired(m map[string]int64, now int64) int` that deletes every key whose timestamp is less than or equal to `now` and returns the number of deleted keys. Output code only.",
				check:    "Valid Go signature, uses <= now boundary, deletes from map, returns count",
				maxToks:  512,
				grade: func(r string) bool {
					return strings.Contains(r, "func EvictExpired(") &&
						strings.Contains(r, "delete(") &&
						strings.Contains(r, "<=") &&
						strings.Contains(r, "return ")
				},
			},
			qualityCase{
				id:       "code-py-dedupe",
				category: "coding",
				title:    "Coding — Python Order-Preserving Deduplication",
				prompt:   "Write a Python function `def dedupe_keep_order(items: list[str]) -> list[str]:` that removes duplicates while preserving first-seen order in O(n) time using a set. Output code only.",
				check:    "Defines dedupe_keep_order, uses set(), preserves order",
				maxToks:  512,
				grade: func(r string) bool {
					return strings.Contains(r, "def dedupe_keep_order(") &&
						(strings.Contains(r, "set()") || strings.Contains(r, "dict.fromkeys")) &&
						strings.Contains(r, "return ")
				},
			},
		)
	}

	if cats["json"] {
		out = append(out,
			qualityCase{
				id:       "json-k8s-filter",
				category: "json",
				title:    "JSON & Tool Calling — Strict K8s Filter Object",
				prompt:   `Return ONLY a raw JSON object (no markdown fences, no commentary) matching {"namespace": string, "minReplicas": int, "labels": {"tier": "gpu"|"cpu"}} for: "Find GPU workloads in namespace inference with at least 2 replicas."`,
				check:    "Strict JSON.parse (no markdown fences), exact schema & types",
				maxToks:  256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var obj struct {
						Namespace   string `json:"namespace"`
						MinReplicas int    `json:"minReplicas"`
						Labels      struct {
							Tier string `json:"tier"`
						} `json:"labels"`
					}
					if err := json.Unmarshal([]byte(s), &obj); err != nil {
						return false
					}
					return obj.Namespace == "inference" && obj.MinReplicas == 2 && obj.Labels.Tier == "gpu"
				},
			},
			qualityCase{
				id:       "json-tool-array",
				category: "json",
				title:    "JSON & Tool Calling — Multi-Action Plan Array",
				prompt:   `Return ONLY a raw JSON array (no markdown fences) of 2 objects with keys "action" and "target" representing: first unload "model-a", then load "model-b".`,
				check:    "Valid raw JSON array of 2 objects with exact action/target values",
				maxToks:  256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var arr []struct {
						Action string `json:"action"`
						Target string `json:"target"`
					}
					if err := json.Unmarshal([]byte(s), &arr); err != nil || len(arr) != 2 {
						return false
					}
					return strings.EqualFold(arr[0].Action, "unload") && arr[0].Target == "model-a" &&
						strings.EqualFold(arr[1].Action, "load") && arr[1].Target == "model-b"
				},
			},
		)
	}

	if cats["instruction"] {
		out = append(out,
			qualityCase{
				id:       "inst-exact-bullets",
				category: "instruction",
				title:    "Instruction Following — Exact 3 Bullet Lines & Forbidden Word",
				prompt:   `List exactly 3 benefits of Kubernetes operators. Every line must start with "- " and you must NOT use the word "cloud" anywhere in your response. Output only the 3 bullet lines.`,
				check:    "Exactly 3 non-empty lines, all starting with '- ', zero occurrences of 'cloud'",
				maxToks:  256,
				grade: func(r string) bool {
					if strings.Contains(strings.ToLower(r), "cloud") {
						return false
					}
					var lines []string
					for _, ln := range strings.Split(strings.TrimSpace(r), "\n") {
						ln = strings.TrimSpace(ln)
						if ln != "" {
							lines = append(lines, ln)
						}
					}
					if len(lines) != 3 {
						return false
					}
					for _, ln := range lines {
						if !strings.HasPrefix(ln, "- ") {
							return false
						}
					}
					return true
				},
			},
			qualityCase{
				id:       "inst-csv-header",
				category: "instruction",
				title:    "Instruction Following — Exact CSV Format",
				prompt:   `Output exactly 2 lines in CSV format with no extra text: line 1 must be "name,engine,port" and line 2 must be "qwen3,vllm,8000".`,
				check:    "Exact 2-line CSV output with zero extra commentary",
				maxToks:  128,
				grade: func(r string) bool {
					lines := strings.Split(strings.TrimSpace(r), "\n")
					if len(lines) != 2 {
						return false
					}
					return strings.TrimSpace(lines[0]) == "name,engine,port" && strings.TrimSpace(lines[1]) == "qwen3,vllm,8000"
				},
			},
		)
	}

	if cats["needle"] {
		tokens := []string{"OCTO-7492-TEAL", "OCTO-3819-CORAL", "OCTO-9154-NAVY"}
		for i, ctxLen := range ctxLengths {
			if ctxLen < 512 {
				ctxLen = 512
			}
			secret := tokens[i%len(tokens)]
			prompt := buildNeedlePrompt(ctxLen, secret)
			label := fmt.Sprintf("%dk", ctxLen/1024)
			if ctxLen < 1024 {
				label = fmt.Sprintf("%d", ctxLen)
			}
			secCopy := secret
			out = append(out, qualityCase{
				id:       fmt.Sprintf("needle-%s", label),
				category: "needle",
				title:    fmt.Sprintf("Long-Context Needle — %s Token Recall", label),
				prompt:   prompt,
				check:    fmt.Sprintf("Exact substring match: %s", secCopy),
				maxToks:  128,
				grade:    func(r string) bool { return strings.Contains(r, secCopy) },
			})
		}
	}

	return out
}

func buildNeedlePrompt(approxTokens int, secret string) string {
	// ~18 tokens per log line
	filler := "2026-01-15T10:00:00Z INFO scheduler reconciled worker pool healthy latency_ms=14 active_batches=2 queue_depth=0\n"
	lines := maxInt(20, (approxTokens-60)/18)
	needlePos := int(float64(lines) * 0.65)
	var b strings.Builder
	b.WriteString("Read the following system logs carefully and extract the deployment verification token.\n\n")
	for i := 0; i < lines; i++ {
		if i == needlePos {
			fmt.Fprintf(&b, "2026-01-15T10:42:11Z NOTICE audit deployment_verification_token=%s status=verified\n", secret)
		} else {
			b.WriteString(filler)
		}
	}
	b.WriteString("\nWhat is the exact deployment_verification_token recorded in the logs above? Reply with the token.")
	return b.String()
}

func runNonStreamingChat(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens int) (string, int, error) {
	payload := map[string]any{
		"model":       target.ModelID,
		"messages":    []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens":  maxTokens,
		"temperature": 0.0,
		"stream":      false,
	}
	bodyBytes, _ := json.Marshal(payload)

	url := strings.TrimRight(target.BaseURL, "/") + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+target.AuthToken)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, fmt.Errorf("decode response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", 0, fmt.Errorf("no choices returned")
	}
	return parsed.Choices[0].Message.Content, parsed.Usage.CompletionTokens, nil
}

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

func stripThinkBlocks(s string) string {
	return strings.TrimSpace(thinkRe.ReplaceAllString(s, ""))
}

func containsNumber(s, target string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(target) + `\b`)
	return re.FindStringIndex(s) != nil
}
