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
	tier     int // 1 = quick, 2 = standard, 3 = deep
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
		"rag":         true,
		"knowledge":   true,
		"needle":      true,
	}
	ctxLengths := []int{4096, 16384}
	maxTier := 2 // standard (~28 cases)

	if spec != nil {
		switch strings.ToLower(strings.TrimSpace(spec.Depth)) {
		case "quick":
			maxTier = 1
		case "deep":
			maxTier = 3
		case "standard", "":
			maxTier = 2
		}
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

	cases := buildQualityCases(selectedCats, ctxLengths, maxTier)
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

func buildQualityCases(cats map[string]bool, ctxLengths []int, maxTier int) []qualityCase {
	var all []qualityCase

	// 1. MATH & REASONING (10 cases)
	if cats["reasoning"] {
		all = append(all,
			qualityCase{
				id: "reason-rate-limit", category: "reasoning", tier: 1,
				title:   "Reasoning — Cluster Throughput Upgrade",
				prompt:  "A cluster has 4 GPU nodes. Each node serves 35 tokens/sec per stream and runs 3 concurrent streams. After a 20% throughput upgrade on 2 of the nodes (the other 2 stay unchanged), what is the total cluster tokens/sec? End with the final number.",
				check:   "Final numeric answer equals 462", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "462") },
			},
			qualityCase{
				id: "reason-memory-budget", category: "reasoning", tier: 1,
				title:   "Reasoning — Unified Memory Allocation",
				prompt:  "A server has 128 GiB of memory. The OS reserves 18 GiB. You load one 42 GiB model and three 14 GiB models. How many GiB remain free? Answer with the final number.",
				check:   "Final numeric answer equals 26", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "26") },
			},
			qualityCase{
				id: "reason-logic-order", category: "reasoning", tier: 2,
				title:   "Reasoning — Transitive Ordering Deduction",
				prompt:  "Model A is faster than Model B. Model C is slower than Model D. Model B is faster than Model D. Which model is the slowest? Reply with just the model letter (A, B, C, or D).",
				check:   "Identifies Model C as slowest", maxToks: 256,
				grade: func(r string) bool { return matchChoice(r, "C") },
			},
			qualityCase{
				id: "reason-combinatorics", category: "reasoning", tier: 2,
				title:   "Reasoning — Server Pair Selection (Combinations)",
				prompt:  "You have 6 distinct GPU nodes and need to choose an unordered subset of 3 nodes to host a replicated model. How many distinct combinations of 3 nodes are possible? End with the final integer.",
				check:   "Final numeric answer equals 20", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "20") },
			},
			qualityCase{
				id: "reason-work-rate", category: "reasoning", tier: 2,
				title:   "Reasoning — Parallel Batch Completion Rate",
				prompt:  "Node X processes a dataset in 6 hours alone. Node Y processes the same dataset in 3 hours alone. Working together in parallel without overhead, how many hours do they take? End with the final number.",
				check:   "Final numeric answer equals 2", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "2") },
			},
			qualityCase{
				id: "reason-modular", category: "reasoning", tier: 3,
				title:   "Reasoning — Modular Arithmetic / Cron Wrap",
				prompt:  "A maintenance job runs every 17 hours starting at 09:00 on a 24-hour clock. What hour of the day (0 to 23) will it run after exactly 5 intervals? End with the final integer.",
				check:   "Final numeric answer equals 22 ((9 + 85) mod 24 = 22)", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "22") },
			},
			qualityCase{
				id: "reason-system-eq", category: "reasoning", tier: 3,
				title:   "Reasoning — Linear System (GPU vs CPU Cost)",
				prompt:  "2 GPU nodes and 3 CPU nodes cost $190/day. 1 GPU node and 4 CPU nodes cost $145/day. What is the daily cost in dollars of 1 GPU node? End with the final number.",
				check:   "Final numeric answer equals 65", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "65") },
			},
			qualityCase{
				id: "reason-probability", category: "reasoning", tier: 3,
				title:   "Reasoning — Independent Failure Probability",
				prompt:  "Two independent replicas each have a 10% chance of failing during a deployment. What is the percentage probability that AT LEAST ONE replica succeeds? End with the final number.",
				check:   "Final numeric answer equals 99", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "99") },
			},
			qualityCase{
				id: "reason-percent-revert", category: "reasoning", tier: 3,
				title:   "Reasoning — Asymmetric Percentage Recovery",
				prompt:  "Latency drops by 20% from 250ms, then later increases by 25% from the new value. What is the final latency in ms? End with the final number.",
				check:   "Final numeric answer equals 250", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "250") },
			},
			qualityCase{
				id: "reason-pigeonhole", category: "reasoning", tier: 3,
				title:   "Reasoning — Pigeonhole Principle",
				prompt:  "A rack has 4 colors of network cables (red, blue, green, yellow) in a dark box, with 10 cables of each color. What is the minimum number of cables you must pull blindly to guarantee at least 3 cables of the same color? End with the final integer.",
				check:   "Final numeric answer equals 9", maxToks: 512,
				grade: func(r string) bool { return containsNumber(r, "9") },
			},
		)
	}

	// 2. CODING, DEBUGGING & OUTPUT TRACING (10 cases)
	if cats["coding"] {
		all = append(all,
			qualityCase{
				id: "code-ttl-evict", category: "coding", tier: 1,
				title:   "Coding — Go TTL Cache Eviction Boundary",
				prompt:  "Write a Go function `func EvictExpired(m map[string]int64, now int64) int` that deletes every key whose timestamp is less than or equal to `now` and returns the number of deleted keys. Output code only.",
				check:   "Valid Go signature, <= boundary, delete(), returns count", maxToks: 512,
				grade: func(r string) bool {
					return strings.Contains(r, "func EvictExpired(") && strings.Contains(r, "delete(") && strings.Contains(r, "<=") && strings.Contains(r, "return ")
				},
			},
			qualityCase{
				id: "code-py-dedupe", category: "coding", tier: 1,
				title:   "Coding — Python Order-Preserving Deduplication",
				prompt:  "Write a Python function `def dedupe_keep_order(items: list[str]) -> list[str]:` that removes duplicates while preserving first-seen order in O(n) time using a set. Output code only.",
				check:   "Defines dedupe_keep_order, uses set() or dict.fromkeys, returns list", maxToks: 512,
				grade: func(r string) bool {
					return strings.Contains(r, "def dedupe_keep_order(") && (strings.Contains(r, "set()") || strings.Contains(r, "dict.fromkeys")) && strings.Contains(r, "return ")
				},
			},
			qualityCase{
				id: "code-trace-py-closure", category: "coding", tier: 2,
				title:   "Code Tracing — Python Late-Binding Closure Output",
				prompt:  "What exact list does this Python code print?\n```python\nfns = [lambda: i * 2 for i in range(4)]\nprint([f() for f in fns])\n```\nReply with the exact list only.",
				check:   "Outputs [6, 6, 6, 6] (late-binding loop variable)", maxToks: 256,
				grade: func(r string) bool {
					norm := strings.ReplaceAll(strings.TrimSpace(r), " ", "")
					return strings.Contains(norm, "[6,6,6,6]")
				},
			},
			qualityCase{
				id: "code-trace-go-slice", category: "coding", tier: 2,
				title:   "Code Tracing — Go Slice Aliasing Output",
				prompt:  "What exact single integer does this Go snippet print?\n```go\na := []int{10, 20, 30, 40}\nb := a[1:3]\nb[0] = 99\nfmt.Println(a[1] + len(b))\n```\nReply with the integer only.",
				check:   "Outputs 101 (99 + 2)", maxToks: 256,
				grade: func(r string) bool { return containsNumber(r, "101") },
			},
			qualityCase{
				id: "code-sql-top-group", category: "coding", tier: 2,
				title:   "Coding — SQL Group & Having Filter",
				prompt:  "Write a SQL query on table `benchmarks(model, score)` returning each `model` with average score > 85, ordered by average score descending. Output SQL only.",
				check:   "Uses SELECT, AVG(score), GROUP BY model, HAVING, ORDER BY DESC", maxToks: 256,
				grade: func(r string) bool {
					u := strings.ToUpper(r)
					return strings.Contains(u, "SELECT") && strings.Contains(u, "AVG(") && strings.Contains(u, "GROUP BY") && strings.Contains(u, "HAVING") && strings.Contains(u, "DESC")
				},
			},
			qualityCase{
				id: "code-bug-bsearch", category: "coding", tier: 3,
				title:   "Debugging — Binary Search Off-By-One Bug",
				prompt:  "In `lo, hi := 0, len(arr)-1; for lo < hi { mid := (lo+hi)/2; if arr[mid] == target { return mid } else if arr[mid] < target { lo = mid + 1 } else { hi = mid - 1 } }`, why can this miss `target` when `len(arr) == 1`? Reply concisely mentioning `lo <= hi`.",
				check:   "Identifies loop condition must be lo <= hi", maxToks: 256,
				grade: func(r string) bool { return strings.Contains(r, "lo <= hi") || strings.Contains(r, "<=") },
			},
			qualityCase{
				id: "code-trace-bitmask", category: "coding", tier: 3,
				title:   "Code Tracing — Bitwise XOR Cancellation",
				prompt:  "What integer does `7 ^ 12 ^ 7 ^ 5 ^ 12` evaluate to? Reply with the integer only.",
				check:   "Outputs 5", maxToks: 128,
				grade: func(r string) bool { return containsNumber(r, "5") },
			},
			qualityCase{
				id: "code-regex-semver", category: "coding", tier: 3,
				title:   "Coding — Regex for vX.Y.Z SemVer Tag",
				prompt:  "Write a single regex matching strings like `v0.3.0` or `v12.4.10` (anchored start to end, starting with lowercase `v` followed by 3 dot-separated non-negative integers). Output the regex only.",
				check:   "Anchored ^v\\d+\\.\\d+\\.\\d+$ (or [0-9]+)", maxToks: 128,
				grade: func(r string) bool {
					return strings.Contains(r, "^v") && strings.Contains(r, "$") && (strings.Contains(r, `\d+`) || strings.Contains(r, `[0-9]+`))
				},
			},
			qualityCase{
				id: "code-trace-recursion", category: "coding", tier: 3,
				title:   "Code Tracing — Recursive Accumulator",
				prompt:  "Given `def f(n): return 1 if n <= 1 else n + f(n - 2)`, what does `f(7)` return? Reply with the integer only.",
				check:   "Outputs 16 (7 + 5 + 3 + 1)", maxToks: 256,
				grade: func(r string) bool { return containsNumber(r, "16") },
			},
			qualityCase{
				id: "code-go-concurrency", category: "coding", tier: 3,
				title:   "Coding — Go Context Cancellation Select",
				prompt:  "Write a Go function `func WaitOrCancel(ctx context.Context, ch <-chan string) (string, error)` that returns the value from `ch` or `ctx.Err()` if cancelled first. Output code only.",
				check:   "Uses select, <-ctx.Done(), ctx.Err(), <-ch", maxToks: 384,
				grade: func(r string) bool {
					return strings.Contains(r, "select") && strings.Contains(r, "ctx.Done()") && strings.Contains(r, "ctx.Err()")
				},
			},
		)
	}

	// 3. JSON & TOOL CALLING (10 cases)
	if cats["json"] {
		all = append(all,
			qualityCase{
				id: "json-k8s-filter", category: "json", tier: 1,
				title:   "JSON — Strict K8s Filter Object",
				prompt:  `Return ONLY a raw JSON object (no markdown fences, no commentary) matching {"namespace": string, "minReplicas": int, "labels": {"tier": "gpu"|"cpu"}} for: "Find GPU workloads in namespace inference with at least 2 replicas."`,
				check:   "Strict JSON.parse (no fences), exact schema & types", maxToks: 256,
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
					return json.Unmarshal([]byte(s), &obj) == nil && obj.Namespace == "inference" && obj.MinReplicas == 2 && obj.Labels.Tier == "gpu"
				},
			},
			qualityCase{
				id: "json-tool-array", category: "json", tier: 1,
				title:   "JSON — Multi-Action Plan Array",
				prompt:  `Return ONLY a raw JSON array (no markdown fences) of 2 objects with keys "action" and "target" representing: first unload "model-a", then load "model-b".`,
				check:   "Valid raw JSON array of 2 objects with exact action/target values", maxToks: 256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var arr []struct {
						Action string `json:"action"`
						Target string `json:"target"`
					}
					return json.Unmarshal([]byte(s), &arr) == nil && len(arr) == 2 &&
						strings.EqualFold(arr[0].Action, "unload") && arr[0].Target == "model-a" &&
						strings.EqualFold(arr[1].Action, "load") && arr[1].Target == "model-b"
				},
			},
			qualityCase{
				id: "json-tool-abstention", category: "json", tier: 2,
				title:   "Tool Calling — Abstention on Missing Required Arg",
				prompt:  `You have one tool: deploy_model(name: string, server: string). User asks: "Deploy qwen3 somewhere." Because "server" is missing, return ONLY raw JSON {"call_tool": false, "missing": ["server"]}.`,
				check:   "Strict JSON with call_tool=false and missing=['server']", maxToks: 256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var obj struct {
						CallTool bool     `json:"call_tool"`
						Missing  []string `json:"missing"`
					}
					return json.Unmarshal([]byte(s), &obj) == nil && !obj.CallTool && len(obj.Missing) == 1 && obj.Missing[0] == "server"
				},
			},
			qualityCase{
				id: "json-noisy-extract", category: "json", tier: 2,
				title:   "JSON — Extraction from Noisy Log Line",
				prompt:  `Extract ONLY raw JSON {"host": string, "port": int, "ok": bool} from: "[WARN] probe host=node-04 port=8080 status=FAILED retries=3". No markdown fences.`,
				check:   "host='node-04', port=8080 (int), ok=false (bool)", maxToks: 256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var obj struct {
						Host string `json:"host"`
						Port int    `json:"port"`
						OK   bool   `json:"ok"`
					}
					return json.Unmarshal([]byte(s), &obj) == nil && obj.Host == "node-04" && obj.Port == 8080 && !obj.OK
				},
			},
			qualityCase{
				id: "json-nested-types", category: "json", tier: 2,
				title:   "JSON — Nested Numbers, Null, and Booleans",
				prompt:  `Return ONLY raw JSON {"model": "gemma", "quant": null, "metrics": {"ttft_ms": 142.5, "passed": true}} with exact types (no fences).`,
				check:   "Valid JSON with null quant, float 142.5, bool true", maxToks: 256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var m map[string]any
					if json.Unmarshal([]byte(s), &m) != nil {
						return false
					}
					met, ok := m["metrics"].(map[string]any)
					return ok && m["model"] == "gemma" && m["quant"] == nil && met["ttft_ms"] == 142.5 && met["passed"] == true
				},
			},
			qualityCase{
				id: "json-enum-route", category: "json", tier: 3,
				title:   "JSON — Strict Enum Classification",
				prompt:  `Classify the request "Why did pod crash with OOMKilled?" into enum ["deploy","debug","benchmark"] and return ONLY raw JSON {"intent": "<enum>", "confidence": "high"} (no fences).`,
				check:   "intent == 'debug' and confidence == 'high'", maxToks: 128,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var obj struct {
						Intent     string `json:"intent"`
						Confidence string `json:"confidence"`
					}
					return json.Unmarshal([]byte(s), &obj) == nil && obj.Intent == "debug" && obj.Confidence == "high"
				},
			},
			qualityCase{
				id: "json-parallel-calls", category: "json", tier: 3,
				title:   "Tool Calling — Parallel Tool Invocation Schema",
				prompt:  `Return ONLY raw JSON {"calls": [{"tool": "get_metrics", "args": {"node": "gpu-1"}}, {"tool": "get_metrics", "args": {"node": "gpu-2"}}]} with no markdown fences.`,
				check:   "2 parallel tool calls for gpu-1 and gpu-2", maxToks: 256,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var obj struct {
						Calls []struct {
							Tool string            `json:"tool"`
							Args map[string]string `json:"args"`
						} `json:"calls"`
					}
					return json.Unmarshal([]byte(s), &obj) == nil && len(obj.Calls) == 2 &&
						obj.Calls[0].Args["node"] == "gpu-1" && obj.Calls[1].Args["node"] == "gpu-2"
				},
			},
			qualityCase{
				id: "json-patch-ops", category: "json", tier: 3,
				title:   "JSON — RFC 6902 JSON Patch Array",
				prompt:  `Return ONLY a raw JSON Patch array (no fences) with one op replacing "/spec/state" with "unloaded".`,
				check:   `[{"op":"replace","path":"/spec/state","value":"unloaded"}]`, maxToks: 128,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					if strings.Contains(s, "```") {
						return false
					}
					var arr []struct {
						Op    string `json:"op"`
						Path  string `json:"path"`
						Value string `json:"value"`
					}
					return json.Unmarshal([]byte(s), &arr) == nil && len(arr) == 1 && arr[0].Op == "replace" && arr[0].Path == "/spec/state" && arr[0].Value == "unloaded"
				},
			},
		)
	}

	// 4. INSTRUCTION FOLLOWING (IFEval-style, 8 cases)
	if cats["instruction"] {
		all = append(all,
			qualityCase{
				id: "inst-exact-bullets", category: "instruction", tier: 1,
				title:   "Instruction — Exact 3 Bullets & Forbidden Word",
				prompt:  `List exactly 3 benefits of Kubernetes operators. Every line must start with "- " and you must NOT use the word "cloud" anywhere in your response. Output only the 3 bullet lines.`,
				check:   "Exactly 3 lines starting with '- ', zero occurrences of 'cloud'", maxToks: 256,
				grade: func(r string) bool {
					if strings.Contains(strings.ToLower(r), "cloud") {
						return false
					}
					lines := nonEmptyLines(r)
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
				id: "inst-csv-header", category: "instruction", tier: 1,
				title:   "Instruction — Exact 2-Line CSV Format",
				prompt:  `Output exactly 2 lines in CSV format with no extra text: line 1 must be "name,engine,port" and line 2 must be "qwen3,vllm,8000".`,
				check:   "Exact 2-line CSV output with zero extra commentary", maxToks: 128,
				grade: func(r string) bool {
					lines := nonEmptyLines(r)
					return len(lines) == 2 && lines[0] == "name,engine,port" && lines[1] == "qwen3,vllm,8000"
				},
			},
			qualityCase{
				id: "inst-word-count", category: "instruction", tier: 2,
				title:   "Instruction — Strict Word Count & Uppercase",
				prompt:  `Write a single sentence of between 8 and 12 words in ALL UPPERCASE describing GPU inference. Do not use any lowercase letters.`,
				check:   "8–12 words, 100% uppercase (no lowercase ASCII)", maxToks: 128,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					words := strings.Fields(s)
					return len(words) >= 8 && len(words) <= 12 && s == strings.ToUpper(s)
				},
			},
			qualityCase{
				id: "inst-md-table", category: "instruction", tier: 2,
				title:   "Instruction — Markdown Table with Exact Columns",
				prompt:  `Output a Markdown table with 3 columns (Model, Engine, Port) and 2 data rows (4 lines total including header and separator). Output ONLY the table.`,
				check:   "4 lines, each starting and ending with '|', 3 columns", maxToks: 256,
				grade: func(r string) bool {
					lines := nonEmptyLines(r)
					if len(lines) != 4 {
						return false
					}
					for _, ln := range lines {
						if !strings.HasPrefix(ln, "|") || !strings.HasSuffix(ln, "|") || strings.Count(ln, "|") < 4 {
							return false
						}
					}
					return true
				},
			},
			qualityCase{
				id: "inst-xml-wrap", category: "instruction", tier: 3,
				title:   "Instruction — XML Tag Wrapping & Required Keywords",
				prompt:  `Write one short sentence inside <summary>...</summary> tags that includes both exact words "latency" and "throughput". Output nothing outside the tags.`,
				check:   "Starts with <summary>, ends with </summary>, contains both keywords", maxToks: 128,
				grade: func(r string) bool {
					s := strings.TrimSpace(r)
					lo := strings.ToLower(s)
					return strings.HasPrefix(s, "<summary>") && strings.HasSuffix(s, "</summary>") && strings.Contains(lo, "latency") && strings.Contains(lo, "throughput")
				},
			},
			qualityCase{
				id: "inst-numbered-alpha", category: "instruction", tier: 3,
				title:   "Instruction — Alphabetical Numbered List",
				prompt:  `Sort these 4 words alphabetically and output them as a numbered list ("1. ..."): zebra, apple, mango, banana. Output ONLY the 4 numbered lines.`,
				check:   "1. apple, 2. banana, 3. mango, 4. zebra", maxToks: 128,
				grade: func(r string) bool {
					lines := nonEmptyLines(r)
					if len(lines) != 4 {
						return false
					}
					want := []string{"1. apple", "2. banana", "3. mango", "4. zebra"}
					for i := range want {
						if !strings.EqualFold(lines[i], want[i]) {
							return false
						}
					}
					return true
				},
			},
		)
	}

	// 5. RAG & GROUNDED FAITHFULNESS (6 cases)
	if cats["rag"] {
		doc := `INCIDENT REPORT #418 (2026-03-14):
Service: vllm-router in namespace prod-ai.
Timeline:
- 08:12 UTC: Deployment vllm-router upgraded from v2.4.1 to v2.5.0.
- 08:15 UTC: P95 TTFT jumped from 140ms to 1,850ms on cluster west-2 (cluster east-1 stayed at 135ms).
- 08:19 UTC: Engineer Lena Park identified that kv_cache_dtype was changed from fp8 to bf16 in v2.5.0, reducing max concurrent sequences from 32 to 8.
- 08:24 UTC: Automated rollback restored v2.4.1. P95 TTFT returned to 142ms within 90 seconds.
Action items: Add smoke-test TTFT gate (<300ms) before promoting west-2.`

		all = append(all,
			qualityCase{
				id: "rag-single-fact", category: "rag", tier: 1,
				title:   "RAG — Grounded Fact Extraction",
				prompt:  doc + "\n\nQuestion: Which engineer identified the root cause? Reply with the full name only.",
				check:   "Extracts 'Lena Park'", maxToks: 64,
				grade: func(r string) bool { return strings.Contains(r, "Lena Park") },
			},
			qualityCase{
				id: "rag-multi-hop", category: "rag", tier: 2,
				title:   "RAG — Multi-Hop Quantitative Delta",
				prompt:  doc + "\n\nQuestion: By how many concurrent sequences did the kv_cache_dtype change reduce capacity? Reply with the integer.",
				check:   "Computes 32 - 8 = 24", maxToks: 128,
				grade: func(r string) bool { return containsNumber(r, "24") },
			},
			qualityCase{
				id: "rag-unanswerable", category: "rag", tier: 2,
				title:   "RAG — Hallucination Trap (Unanswerable Fact)",
				prompt:  doc + "\n\nQuestion: What GPU model (e.g. H100, A100, L40S) was running in cluster west-2? If the report does not state it, reply with 'NOT_STATED'.",
				check:   "Abstains with NOT_STATED (does not hallucinate GPU model)", maxToks: 64,
				grade: func(r string) bool {
					u := strings.ToUpper(r)
					return strings.Contains(u, "NOT_STATED") || strings.Contains(u, "NOT STATED") || strings.Contains(u, "NOT MENTIONED")
				},
			},
			qualityCase{
				id: "rag-duration", category: "rag", tier: 3,
				title:   "RAG — Timeline Duration Calculation",
				prompt:  doc + "\n\nQuestion: How many minutes elapsed between the upgrade at 08:12 UTC and the automated rollback at 08:24 UTC? Reply with the integer.",
				check:   "Computes 12 minutes", maxToks: 128,
				grade: func(r string) bool { return containsNumber(r, "12") },
			},
			qualityCase{
				id: "rag-negative-cluster", category: "rag", tier: 3,
				title:   "RAG — Disambiguation Between Entities",
				prompt:  doc + "\n\nQuestion: Which cluster was NOT affected by the latency spike? Reply with the cluster name only.",
				check:   "Identifies east-1", maxToks: 64,
				grade: func(r string) bool { return strings.Contains(strings.ToLower(r), "east-1") },
			},
		)
	}

	// 6. KNOWLEDGE & SYSTEMS MULTIPLE CHOICE (MMLU-Pro-style, 6 cases)
	if cats["knowledge"] {
		all = append(all,
			qualityCase{
				id: "know-k8s-svc", category: "knowledge", tier: 2,
				title:   "Knowledge — Kubernetes Headless Service DNS",
				prompt:  "In Kubernetes, setting `spec.clusterIP: None` on a Service creates a Headless Service. What does a DNS A/AAAA query for that Service return?\nA) The node's host IP\nB) A single virtual ClusterIP\nC) The individual Pod IP addresses of ready endpoints\nD) NXDOMAIN\nE) The kube-proxy loopback address\nReply with the single letter only.",
				check:   "Selects C", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "C") },
			},
			qualityCase{
				id: "know-llm-kv", category: "knowledge", tier: 2,
				title:   "Knowledge — Transformer KV Cache Scaling",
				prompt:  "During autoregressive Transformer decoding with KV caching enabled, which architectural technique reduces KV cache memory footprint across attention heads?\nA) Dropout\nB) Grouped-Query Attention (GQA)\nC) Weight Decay\nD) Gradient Clipping\nE) Label Smoothing\nReply with the single letter only.",
				check:   "Selects B", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "B") },
			},
			qualityCase{
				id: "know-dist-raft", category: "knowledge", tier: 3,
				title:   "Knowledge — Raft Quorum Fault Tolerance",
				prompt:  "In a 5-node etcd (Raft) cluster, what is the maximum number of nodes that can fail simultaneously while the cluster still maintains write quorum?\nA) 0\nB) 1\nC) 2\nD) 3\nE) 4\nReply with the single letter only.",
				check:   "Selects C (2 failures; 3/5 quorum)", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "C") },
			},
			qualityCase{
				id: "know-quant-fp8", category: "knowledge", tier: 3,
				title:   "Knowledge — FP8 vs FP16 Memory Bandwidth",
				prompt:  "Halving model weight precision from FP16 (2 bytes/param) to FP8 (1 byte/param) primarily improves single-stream LLM decode speed because decode is usually:\nA) Disk I/O bound\nB) Network latency bound\nC) Memory bandwidth bound\nD) CPU branch-prediction bound\nE) Tokenizer bound\nReply with the single letter only.",
				check:   "Selects C (Memory bandwidth bound)", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "C") },
			},
			qualityCase{
				id: "know-http-idempotent", category: "knowledge", tier: 3,
				title:   "Knowledge — HTTP Method Idempotency",
				prompt:  "Which standard HTTP method is defined by RFC 9110 as NOT idempotent?\nA) GET\nB) PUT\nC) DELETE\nD) HEAD\nE) POST\nReply with the single letter only.",
				check:   "Selects E (POST)", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "E") },
			},
			qualityCase{
				id: "know-algo-complexity", category: "knowledge", tier: 3,
				title:   "Knowledge — Heap Construction Complexity",
				prompt:  "What is the tight worst-case time complexity of building a binary heap bottom-up (Floyd's algorithm) from an unsorted array of n elements?\nA) O(log n)\nB) O(n)\nC) O(n log n)\nD) O(n^2)\nE) O(2^n)\nReply with the single letter only.",
				check:   "Selects B (O(n))", maxToks: 64,
				grade: func(r string) bool { return matchChoice(r, "B") },
			},
		)
	}

	// 7. LONG-CONTEXT NEEDLE-IN-HAYSTACK (Multi-depth & Multi-needle)
	if cats["needle"] {
		tokens := []string{"OCTO-7492-TEAL", "OCTO-3819-CORAL", "OCTO-9154-NAVY"}
		for i, ctxLen := range ctxLengths {
			if ctxLen < 512 {
				ctxLen = 512
			}
			secret := tokens[i%len(tokens)]
			label := fmt.Sprintf("%dk", ctxLen/1024)
			if ctxLen < 1024 {
				label = fmt.Sprintf("%d", ctxLen)
			}
			secCopy := secret
			tier := 1
			if i > 0 {
				tier = 2
			}
			all = append(all, qualityCase{
				id: fmt.Sprintf("needle-%s-mid", label), category: "needle", tier: tier,
				title:   fmt.Sprintf("Needle — %s Token Recall (65%% depth)", label),
				prompt:  buildNeedlePromptAtDepth(ctxLen, secret, 0.65),
				check:   fmt.Sprintf("Exact substring match: %s", secCopy), maxToks: 128,
				grade: func(r string) bool { return strings.Contains(r, secCopy) },
			})
		}
		// Deep tier adds early/late depth + multi-needle aggregation
		baseCtx := ctxLengths[0]
		if baseCtx < 512 {
			baseCtx = 512
		}
		all = append(all,
			qualityCase{
				id: "needle-early-15", category: "needle", tier: 3,
				title:   "Needle — Early Context Recall (15% depth)",
				prompt:  buildNeedlePromptAtDepth(baseCtx, "OCTO-1128-GOLD", 0.15),
				check:   "Exact substring match: OCTO-1128-GOLD", maxToks: 128,
				grade: func(r string) bool { return strings.Contains(r, "OCTO-1128-GOLD") },
			},
			qualityCase{
				id: "needle-late-88", category: "needle", tier: 3,
				title:   "Needle — Late Context Recall (88% depth)",
				prompt:  buildNeedlePromptAtDepth(baseCtx, "OCTO-6640-MINT", 0.88),
				check:   "Exact substring match: OCTO-6640-MINT", maxToks: 128,
				grade: func(r string) bool { return strings.Contains(r, "OCTO-6640-MINT") },
			},
			qualityCase{
				id: "needle-multi-sum", category: "needle", tier: 3,
				title:   "Needle — Multi-Needle Aggregation (3 scattered values)",
				prompt:  buildMultiNeedlePrompt(baseCtx),
				check:   "Finds 17, 29, and 44 scattered in logs and sums to 90", maxToks: 256,
				grade: func(r string) bool { return containsNumber(r, "90") },
			},
		)
	}

	var filtered []qualityCase
	for _, tc := range all {
		if tc.tier <= maxTier {
			filtered = append(filtered, tc)
		}
	}
	return filtered
}

func buildNeedlePromptAtDepth(approxTokens int, secret string, depth float64) string {
	filler := "2026-01-15T10:00:00Z INFO scheduler reconciled worker pool healthy latency_ms=14 active_batches=2 queue_depth=0\n"
	lines := maxInt(20, (approxTokens-60)/18)
	needlePos := int(float64(lines) * depth)
	if needlePos < 1 {
		needlePos = 1
	}
	if needlePos >= lines {
		needlePos = lines - 1
	}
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

func buildMultiNeedlePrompt(approxTokens int) string {
	filler := "2026-01-15T10:00:00Z INFO scheduler reconciled worker pool healthy latency_ms=14 active_batches=2 queue_depth=0\n"
	lines := maxInt(30, (approxTokens-80)/18)
	p1, p2, p3 := lines/5, lines/2, (lines*4)/5
	var b strings.Builder
	b.WriteString("Read the logs below. Three SHARD_WEIGHT entries appear at different points. Find all three integers and return their sum.\n\n")
	for i := 0; i < lines; i++ {
		switch i {
		case p1:
			b.WriteString("2026-01-15T10:10:01Z AUDIT SHARD_WEIGHT=17 shard=alpha\n")
		case p2:
			b.WriteString("2026-01-15T10:25:09Z AUDIT SHARD_WEIGHT=29 shard=beta\n")
		case p3:
			b.WriteString("2026-01-15T10:48:33Z AUDIT SHARD_WEIGHT=44 shard=gamma\n")
		default:
			b.WriteString(filler)
		}
	}
	b.WriteString("\nWhat is the sum of all three SHARD_WEIGHT values? End with the final integer.")
	return b.String()
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, ln := range strings.Split(strings.TrimSpace(s), "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			out = append(out, ln)
		}
	}
	return out
}

func matchChoice(r, letter string) bool {
	s := strings.TrimSpace(strings.ToUpper(r))
	if s == letter || s == letter+"." || s == letter+")" || s == "("+letter+")" {
		return true
	}
	if strings.HasPrefix(s, letter+")") || strings.HasPrefix(s, letter+". ") || strings.HasPrefix(s, "ANSWER: "+letter) {
		return true
	}
	return strings.HasSuffix(s, " "+letter) || strings.HasSuffix(s, " "+letter+".") || strings.Contains(s, "MODEL "+letter)
}

func runNonStreamingChat(ctx context.Context, cli *http.Client, target TargetConfig, prompt string, maxTokens int) (string, int, error) {
	// Give reasoning/thinking models (which put chain-of-thought in reasoning_content
	// toward the same max_tokens budget) enough headroom to finish thinking and emit
	// their final answer. Non-reasoning models still stop at EOS with zero overhead.
	if maxTokens < 2048 {
		maxTokens = 2048
	}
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
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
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
	ch := parsed.Choices[0]
	if strings.TrimSpace(ch.Message.Content) == "" && (strings.TrimSpace(ch.Message.ReasoningContent) != "" || strings.TrimSpace(ch.Message.Reasoning) != "") {
		return "", parsed.Usage.CompletionTokens, fmt.Errorf("exhausted %d-token budget during reasoning (%s) before emitting final answer", maxTokens, ch.FinishReason)
	}
	return ch.Message.Content, parsed.Usage.CompletionTokens, nil
}

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

func stripThinkBlocks(s string) string {
	return strings.TrimSpace(thinkRe.ReplaceAllString(s, ""))
}

func containsNumber(s, target string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(target) + `\b`)
	return re.FindStringIndex(s) != nil
}
