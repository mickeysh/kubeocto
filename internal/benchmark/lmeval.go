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

type lmEvalReport struct {
	Results  map[string]map[string]any `json:"results"`
	Groups   map[string]map[string]any `json:"groups"`
	NSamples map[string]struct {
		Effective int `json:"effective"`
	} `json:"n-samples"`
}

// ParseLMEvalOutput parses the delimited lm-evaluation-harness JSON report from Job pod logs
// and converts each requested top-level task/group accuracy metric into a 0-100% BenchmarkQualityResult.
func ParseLMEvalOutput(logs string) (*v1alpha1.BenchmarkQualityResult, error) {
	startIdx := strings.LastIndex(logs, LMEvalJSONStart)
	endIdx := strings.LastIndex(logs, LMEvalJSONEnd)
	if startIdx < 0 || endIdx <= startIdx {
		return nil, fmt.Errorf("lm-eval JSON report markers not found in Job logs")
	}
	raw := strings.TrimSpace(logs[startIdx+len(LMEvalJSONStart) : endIdx])

	var report lmEvalReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return nil, fmt.Errorf("parse lm-eval JSON: %w", err)
	}
	if len(report.Results) == 0 && len(report.Groups) == 0 {
		return nil, fmt.Errorf("lm-eval report contained zero task results")
	}

	taskNames := collectTopLevelLMEvalTasks(&report)
	res := &v1alpha1.BenchmarkQualityResult{Categories: map[string]v1alpha1.BenchmarkCategoryScore{}}
	var scoreSum float64
	var countedTasks int

	for _, task := range taskNames {
		val, metricKey, total, ok := resolveLMEvalTaskScore(&report, task)
		if !ok {
			continue
		}
		pct := round1(val * 100.0)
		if total <= 0 {
			total = 100
		}
		passed := int(round1((pct / 100.0) * float64(total)))
		res.Categories[task] = v1alpha1.BenchmarkCategoryScore{Score: pct, Passed: passed, Total: total}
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

func collectTopLevelLMEvalTasks(report *lmEvalReport) []string {
	topGroups := map[string]bool{}
	targetTasks := map[string]bool{}
	for g := range report.Groups {
		if !strings.Contains(g, "::") {
			topGroups[g] = true
			targetTasks[g] = true
		}
	}
	for t := range report.Results {
		if strings.Contains(t, "::") || isLMEvalSubtask(t, topGroups) {
			continue
		}
		targetTasks[t] = true
	}
	taskNames := make([]string, 0, len(targetTasks))
	for k := range targetTasks {
		taskNames = append(taskNames, k)
	}
	sort.Strings(taskNames)
	return taskNames
}

func isLMEvalSubtask(task string, topGroups map[string]bool) bool {
	for g := range topGroups {
		if strings.HasPrefix(task, g+"_") {
			return true
		}
	}
	return false
}

func resolveLMEvalTaskScore(report *lmEvalReport, task string) (float64, string, int, bool) {
	src := report.Groups[task]
	if src == nil {
		src = report.Results[task]
	}
	if val, metricKey, ok := pickLMEvalMetric(src); ok {
		return val, metricKey, sampleLenOf(src, report.NSamples[task].Effective), true
	}
	var wSum float64
	var nSum int
	subMK := "avg(subtasks)"
	for tk, tm := range report.Results {
		if !strings.HasPrefix(tk, task+"_") {
			continue
		}
		if sv, smk, sok := pickLMEvalMetric(tm); sok {
			sn := sampleLenOf(tm, report.NSamples[tk].Effective)
			if sn <= 0 {
				sn = 1
			}
			wSum += sv * float64(sn)
			nSum += sn
			subMK = smk
		}
	}
	if nSum > 0 {
		return wSum / float64(nSum), subMK, nSum, true
	}
	return 0, "", 0, false
}

func sampleLenOf(metrics map[string]any, fallback int) int {
	if metrics != nil {
		if v, ok := asFloat(metrics["sample_len"]); ok && v > 0 {
			return int(v)
		}
	}
	return fallback
}

// pickLMEvalMetric picks the standard primary [0,1] accuracy metric from an lm-eval task dict.
func pickLMEvalMetric(metrics map[string]any) (float64, string, bool) {
	if metrics == nil {
		return 0, "", false
	}
	preferred := []string{
		"math_verify,none",
		"exact_match,flexible-extract",
		"exact_match,strict-match",
		"prompt_level_strict_acc,none",
		"inst_level_strict_acc,none",
		"acc_norm,none",
		"acc,none",
		"exact_match,none",
		"pass@1,none",
	}
	for _, k := range preferred {
		if v, ok := asFloat(metrics[k]); ok && v >= 0 && v <= 1.0 {
			return v, k, true
		}
	}
	keys := make([]string, 0, len(metrics))
	for k := range metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.Contains(k, "stderr") || k == "alias" || k == "name" || k == "sample_len" || k == "sample_count" {
			continue
		}
		if v, ok := asFloat(metrics[k]); ok && v >= 0 && v <= 1.0 {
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
