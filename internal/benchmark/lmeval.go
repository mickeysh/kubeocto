package benchmark

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const (
	LMEvalJSONStart = "___KUBEOCTO_LMEVAL_JSON_START___"
	LMEvalJSONEnd   = "___KUBEOCTO_LMEVAL_JSON_END___"
)

// ParseLMEvalOutput parses the delimited lm-evaluation-harness JSON report from Job pod logs
// and converts each task's primary accuracy metric into a 0-100% BenchmarkQualityResult.
func ParseLMEvalOutput(logs string) (*v1alpha1.BenchmarkQualityResult, error) {
	startIdx := strings.LastIndex(logs, LMEvalJSONStart)
	endIdx := strings.LastIndex(logs, LMEvalJSONEnd)
	if startIdx < 0 || endIdx <= startIdx {
		return nil, fmt.Errorf("lm-eval JSON report markers not found in Job logs")
	}
	raw := strings.TrimSpace(logs[startIdx+len(LMEvalJSONStart) : endIdx])

	var report struct {
		Results  map[string]map[string]any `json:"results"`
		NSamples map[string]struct {
			Effective int `json:"effective"`
		} `json:"n-samples"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return nil, fmt.Errorf("parse lm-eval JSON: %w", err)
	}
	if len(report.Results) == 0 {
		return nil, fmt.Errorf("lm-eval report contained zero task results")
	}

	res := &v1alpha1.BenchmarkQualityResult{
		Categories: map[string]v1alpha1.BenchmarkCategoryScore{},
	}

	taskNames := make([]string, 0, len(report.Results))
	for k := range report.Results {
		taskNames = append(taskNames, k)
	}
	sort.Strings(taskNames)

	var scoreSum float64
	var countedTasks int

	for _, task := range taskNames {
		metrics := report.Results[task]
		val, metricKey, ok := pickLMEvalMetric(metrics)
		if !ok {
			continue
		}
		pct := round1(val * 100.0)
		if val > 1.0 && val <= 100.0 {
			pct = round1(val)
		}

		total := report.NSamples[task].Effective
		if total <= 0 {
			total = 100
		}
		passed := int(round1((pct / 100.0) * float64(total)))

		res.Categories[task] = v1alpha1.BenchmarkCategoryScore{
			Score:  pct,
			Passed: passed,
			Total:  total,
		}
		res.Cases = append(res.Cases, v1alpha1.BenchmarkQualityCaseResult{
			ID:       "lmeval-" + task,
			Category: task,
			Title:    fmt.Sprintf("lm-eval — %s (%s)", task, metricKey),
			Prompt:   fmt.Sprintf("Official EleutherAI lm-evaluation-harness task: %s", task),
			Check:    fmt.Sprintf("Primary metric: %s (n=%d)", metricKey, total),
			Passed:   pct >= 50.0,
			Response: fmt.Sprintf("%s = %.1f%% (%d/%d samples)", metricKey, pct, passed, total),
		})

		res.PassedCount += passed
		res.TotalCount += total
		scoreSum += pct
		countedTasks++
	}

	if countedTasks == 0 {
		return nil, fmt.Errorf("no recognized accuracy metrics in lm-eval report")
	}
	res.OverallScore = round1(scoreSum / float64(countedTasks))
	return res, nil
}

// pickLMEvalMetric picks the standard primary accuracy metric from an lm-eval task dict.
func pickLMEvalMetric(metrics map[string]any) (float64, string, bool) {
	preferred := []string{
		"exact_match,strict-match",
		"exact_match,flexible-extract",
		"prompt_level_strict_acc,none",
		"inst_level_strict_acc,none",
		"acc_norm,none",
		"acc,none",
		"exact_match,none",
		"pass@1,none",
	}
	for _, k := range preferred {
		if v, ok := asFloat(metrics[k]); ok {
			return v, k, true
		}
	}
	// Fallback: first non-stderr numeric metric
	keys := make([]string, 0, len(metrics))
	for k := range metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.Contains(k, "stderr") || k == "alias" {
			continue
		}
		if v, ok := asFloat(metrics[k]); ok {
			return v, k, true
		}
	}
	return 0, "", false
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}
