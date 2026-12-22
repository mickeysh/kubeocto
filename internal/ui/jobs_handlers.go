package ui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

type jobSummary struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	Source     string `json:"source"`     // "k8s-job" | "in-process"
	Kind       string `json:"kind"`       // cache-warm | cache-scan | cache-prune | lm-eval | benchmark
	OwnerKind  string `json:"ownerKind"`  // ModelCache | ModelBenchmark
	OwnerName  string `json:"ownerName"`
	NodeName   string `json:"nodeName,omitempty"`
	PodName    string `json:"podName,omitempty"`
	Status     string `json:"status"` // Running | Pending | Succeeded | Failed
	Progress   int    `json:"progress,omitempty"`
	Duration   string `json:"duration,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	Message    string `json:"message,omitempty"`
	CreatedTs  int64  `json:"createdTs"`
}

func isKubeOctoJob(j *batchv1.Job) bool {
	if j == nil {
		return false
	}
	if j.Labels["app.kubernetes.io/managed-by"] == "kubeocto" ||
		j.Labels["kubeocto.io/job-kind"] != "" ||
		j.Labels["kubeocto.io/cache"] != "" ||
		j.Labels["kubeocto.io/benchmark"] != "" {
		return true
	}
	for _, ref := range j.OwnerReferences {
		if strings.HasPrefix(ref.APIVersion, "kubeocto.io/") {
			return true
		}
	}
	return false
}

func classifyJob(j *batchv1.Job) (kind, ownerKind, ownerName string) {
	kind = j.Labels["kubeocto.io/job-kind"]
	ownerKind = j.Labels["kubeocto.io/owner-kind"]
	ownerName = j.Labels["kubeocto.io/owner-name"]

	if kind == "" {
		if act := j.Labels["kubeocto.io/cache-action"]; act != "" {
			kind = "cache-" + act
		} else if j.Labels["kubeocto.io/cache-job"] == "prewarm" || j.Labels["kubeocto.io/cache"] != "" {
			kind = "cache-warm"
		} else if j.Labels["kubeocto.io/benchmark"] != "" {
			kind = "lm-eval"
		} else {
			kind = "job"
		}
	}
	if ownerName == "" {
		if c := j.Labels["kubeocto.io/cache"]; c != "" {
			ownerKind, ownerName = "ModelCache", c
		} else if b := j.Labels["kubeocto.io/benchmark"]; b != "" {
			ownerKind, ownerName = "ModelBenchmark", b
		} else if len(j.OwnerReferences) > 0 {
			ownerKind = j.OwnerReferences[0].Kind
			ownerName = j.OwnerReferences[0].Name
		}
	}
	return kind, ownerKind, ownerName
}

func formatDurationShort(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}

	var jobs batchv1.JobList
	_ = s.Client.List(ctx, &jobs, opts...)
	var pods corev1.PodList
	_ = s.Client.List(ctx, &pods, opts...)
	podsByJob := latestPodByJob(pods.Items)

	items, k8sBenchNames := summarizeK8sJobs(jobs.Items, podsByJob)

	var benches v1alpha1.ModelBenchmarkList
	_ = s.Client.List(ctx, &benches, opts...)
	items = append(items, summarizeInProcessBenchmarks(benches.Items, k8sBenchNames)...)

	sort.Slice(items, func(i, j int) bool { return items[i].CreatedTs > items[j].CreatedTs })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func latestPodByJob(pods []corev1.Pod) map[string]*corev1.Pod {
	podsByJob := map[string]*corev1.Pod{}
	for i := range pods {
		p := &pods[i]
		jn := p.Labels["job-name"]
		if jn == "" {
			continue
		}
		key := p.Namespace + "/" + jn
		if prev, ok := podsByJob[key]; !ok || p.CreationTimestamp.After(prev.CreationTimestamp.Time) {
			podsByJob[key] = p
		}
	}
	return podsByJob
}

func summarizeK8sJobs(jobs []batchv1.Job, podsByJob map[string]*corev1.Pod) ([]jobSummary, map[string]bool) {
	items := make([]jobSummary, 0, len(jobs))
	k8sBenchNames := map[string]bool{}
	for i := range jobs {
		j := &jobs[i]
		if !isKubeOctoJob(j) {
			continue
		}
		kind, ownerKind, ownerName := classifyJob(j)
		if ownerKind == "ModelBenchmark" && ownerName != "" {
			k8sBenchNames[j.Namespace+"/"+ownerName] = true
		}
		items = append(items, buildK8sJobSummary(j, kind, ownerKind, ownerName, podsByJob[j.Namespace+"/"+j.Name]))
	}
	return items, k8sBenchNames
}

func buildK8sJobSummary(j *batchv1.Job, kind, ownerKind, ownerName string, pod *corev1.Pod) jobSummary {
	status, msg := resolveJobStatusAndMessage(j)
	nodeName, podName := "", ""
	if pod != nil {
		nodeName, podName = pod.Spec.NodeName, pod.Name
		if status == "Running" && pod.Status.Phase == corev1.PodPending {
			status = "Pending"
		}
		if msg == "" {
			msg = extractPodContainerMessage(pod)
		}
	}
	started := j.CreationTimestamp.Time
	if j.Status.StartTime != nil {
		started = j.Status.StartTime.Time
	}
	dur := ""
	if j.Status.CompletionTime != nil {
		dur = formatDurationShort(j.Status.CompletionTime.Time.Sub(started))
	} else if !started.IsZero() && (status == "Running" || status == "Pending") {
		dur = formatDurationShort(time.Since(started))
	}
	return jobSummary{
		Namespace: j.Namespace, Name: j.Name, Source: "k8s-job", Kind: kind,
		OwnerKind: ownerKind, OwnerName: ownerName, NodeName: nodeName, PodName: podName,
		Status: status, Duration: dur, StartedAt: started.UTC().Format(time.RFC3339),
		Message: msg, CreatedTs: j.CreationTimestamp.Unix(),
	}
}

func resolveJobStatusAndMessage(j *batchv1.Job) (string, string) {
	status := "Pending"
	switch {
	case j.Status.Succeeded > 0:
		status = "Succeeded"
	case j.Status.Failed > 0:
		status = "Failed"
	case j.Status.Active > 0:
		status = "Running"
	}
	msg := ""
	for _, c := range j.Status.Conditions {
		if c.Status == corev1.ConditionTrue && c.Message != "" {
			msg = c.Message
		}
	}
	return status, msg
}

func extractPodContainerMessage(p *corev1.Pod) string {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason + ": " + cs.State.Waiting.Message
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" && cs.State.Terminated.ExitCode != 0 {
			return fmt.Sprintf("%s (exit %d)", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
		}
	}
	return ""
}

func summarizeInProcessBenchmarks(benches []v1alpha1.ModelBenchmark, k8sBenchNames map[string]bool) []jobSummary {
	var items []jobSummary
	for i := range benches {
		b := &benches[i]
		if strings.TrimSpace(b.Spec.Schedule) != "" || k8sBenchNames[b.Namespace+"/"+b.Name] {
			continue
		}
		st := b.Status.Phase
		if st == "" {
			st = "Pending"
		}
		node := ""
		if b.Status.Hardware != nil {
			node = b.Status.Hardware.Server
		}
		started := b.CreationTimestamp.Time
		if b.Status.StartedAt != nil {
			started = b.Status.StartedAt.Time
		}
		dur := b.Status.Duration
		if dur == "" && (st == "Running" || st == "Pending") && !started.IsZero() {
			dur = formatDurationShort(time.Since(started))
		}
		msg := b.Status.CurrentStep
		if b.Status.Message != "" {
			msg = b.Status.Message
		}
		items = append(items, jobSummary{
			Namespace: b.Namespace, Name: b.Name, Source: "in-process", Kind: "benchmark",
			OwnerKind: "ModelBenchmark", OwnerName: b.Name, NodeName: node,
			Status: st, Progress: b.Status.Progress, Duration: dur,
			StartedAt: started.UTC().Format(time.RFC3339), Message: msg,
			CreatedTs: b.CreationTimestamp.Unix(),
		})
	}
	return items
}

type structuredJobEvent struct {
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	Count    int32  `json:"count"`
	LastSeen string `json:"lastSeen,omitempty"`
	Object   string `json:"object"`
}

func (s *Server) handleJobLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	tail := int64(300)
	if t, err := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64); err == nil && t > 0 && t <= 5000 {
		tail = t
	}
	previous := r.URL.Query().Get("previous") == "true"

	var job batchv1.Job
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &job)
	if apierrors.IsNotFound(err) {
		s.serveInProcessBenchmarkLogs(w, ctx, ns, name)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	podName, podPhase, nodeName, logSections := s.collectK8sJobPodLogs(ctx, ns, name, tail, previous)
	match := map[string]bool{"Job/" + name: true}
	if podName != "" {
		match["Pod/"+podName] = true
	}
	_, ownerKind, ownerName := classifyJob(&job)
	if ownerKind != "" && ownerName != "" {
		match[ownerKind+"/"+ownerName] = true
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"source": "k8s-job", "podName": podName, "podPhase": podPhase, "nodeName": nodeName,
		"ownerKind": ownerKind, "ownerName": ownerName,
		"logs":   strings.Join(logSections, "\n\n"),
		"events": s.collectJobEvents(ctx, ns, match),
	})
}

func (s *Server) collectJobEvents(ctx context.Context, ns string, match map[string]bool) []structuredJobEvent {
	var evList corev1.EventList
	_ = s.Client.List(ctx, &evList, client.InNamespace(ns))
	var out []structuredJobEvent
	for _, ev := range evList.Items {
		key := ev.InvolvedObject.Kind + "/" + ev.InvolvedObject.Name
		if !match[key] {
			continue
		}
		ts := resolveEventTimestamp(&ev)
		cnt := ev.Count
		if cnt == 0 {
			cnt = 1
		}
		out = append(out, structuredJobEvent{
			Type: ev.Type, Reason: ev.Reason, Message: ev.Message,
			Count: cnt, LastSeen: ts.UTC().Format(time.RFC3339), Object: key,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out
}

func (s *Server) serveInProcessBenchmarkLogs(w http.ResponseWriter, ctx context.Context, ns, name string) {
	var mb v1alpha1.ModelBenchmark
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mb); err != nil {
		writeErr(w, http.StatusNotFound, "job not found")
		return
	}
	match := map[string]bool{
		"ModelBenchmark/" + mb.Name: true,
		"Model/" + mb.Spec.ModelRef: true,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source": "in-process", "ownerKind": "ModelBenchmark", "ownerName": mb.Name,
		"logs":   formatInProcessBenchmarkTrace(&mb),
		"events": s.collectJobEvents(ctx, ns, match),
	})
}

func formatInProcessBenchmarkTrace(mb *v1alpha1.ModelBenchmark) string {
	lines := []string{
		fmt.Sprintf("=== In-Process ModelBenchmark: %s/%s ===", mb.Namespace, mb.Name),
		fmt.Sprintf("Model:    %s (serverRef: %s)", mb.Spec.ModelRef, mb.Spec.ServerRef),
		fmt.Sprintf("Suite:    %s  |  Tag: %s", mb.Spec.Suite, mb.Spec.Tag),
		fmt.Sprintf("Phase:    %s (%d%%)  |  Duration: %s", mb.Status.Phase, mb.Status.Progress, mb.Status.Duration),
	}
	if mb.Status.StartedAt != nil {
		lines = append(lines, fmt.Sprintf("Started:  %s", mb.Status.StartedAt.Time.UTC().Format(time.RFC3339)))
	}
	if mb.Status.CompletedAt != nil {
		lines = append(lines, fmt.Sprintf("Finished: %s", mb.Status.CompletedAt.Time.UTC().Format(time.RFC3339)))
	}
	if mb.Status.CurrentStep != "" {
		lines = append(lines, fmt.Sprintf("Step:     %s", mb.Status.CurrentStep))
	}
	if mb.Status.Message != "" {
		lines = append(lines, fmt.Sprintf("Message:  %s", mb.Status.Message))
	}
	lines = appendBenchmarkHardwareTrace(lines, mb.Status.Hardware)
	lines = appendBenchmarkPerfTrace(lines, mb.Status.Performance)
	lines = appendBenchmarkExtendedTrace(lines, mb)
	lines = appendBenchmarkQualityTrace(lines, mb.Status.Quality)
	return strings.Join(lines, "\n")
}

func appendBenchmarkHardwareTrace(lines []string, hw *v1alpha1.BenchmarkHardwareSnapshot) []string {
	if hw == nil {
		return lines
	}
	lines = append(lines, "", "--- Hardware & Target ---",
		fmt.Sprintf("Server:   %s (%s) · %s", hw.Server, hw.ServerType, hw.HardwareLabel),
		fmt.Sprintf("Engine:   %s · ModelID: %s · Memory: %.1f GiB", hw.Engine, hw.ModelID, hw.MemoryGiB),
		fmt.Sprintf("Endpoint: %s (auth: %s)", hw.Endpoint, hw.AuthSource),
	)
	if hw.ConfigLabel != "" || hw.ModelSpecHash != "" {
		lines = append(lines, fmt.Sprintf("Config:   %s (specHash: %s)", hw.ConfigLabel, hw.ModelSpecHash))
	}
	return lines
}

func appendBenchmarkPerfTrace(lines []string, p *v1alpha1.BenchmarkPerfResult) []string {
	if p == nil {
		return lines
	}
	lines = append(lines, "", "--- Performance Sweep ---",
		fmt.Sprintf("Decode C1: %.1f tok/s | Peak: %.1f tok/s | TTFT p50/p95: %.0f / %.0f ms | TPOT p50: %.1f ms",
			p.SingleStreamTokPerSec, p.PeakTokPerSec, p.TTFTP50Ms, p.TTFTP95Ms, p.TPOTP50Ms),
	)
	if p.EfficiencyTokPerSecGiB > 0 {
		lines = append(lines, fmt.Sprintf("Efficiency: %.2f tok/s/GiB", p.EfficiencyTokPerSecGiB))
	}
	for _, lvl := range p.Levels {
		lines = append(lines, fmt.Sprintf("  c=%-2d  agg=%.1f tok/s  per-stream=%.1f tok/s  ttft_p50=%.0fms  ttft_p95=%.0fms",
			lvl.Concurrency, lvl.TotalTokPerS, lvl.SingleTokPerS, lvl.TTFTP50Ms, lvl.TTFTP95Ms))
	}
	if p.MTP != nil && p.MTP.AcceptancePct > 0 {
		lines = append(lines, fmt.Sprintf("MTP Spec-Decode: %.1f%% acceptance · %.2fx mean accepted length", p.MTP.AcceptancePct, p.MTP.MeanAcceptedLength))
	}
	return lines
}

func appendBenchmarkExtendedTrace(lines []string, mb *v1alpha1.ModelBenchmark) []string {
	if lc := mb.Status.LongContext; lc != nil && lc.KeysTotal > 0 {
		lines = append(lines, "", "--- Long-Context Cold Prefill & Retrieval ---",
			fmt.Sprintf("Context: %d tokens | Keys: %d/%d | TTFT: %.2fs | Prefill: %.1f tok/s | Decode: %.1f tok/s",
				lc.TargetTokens, lc.KeysFound, lc.KeysTotal, lc.TTFTSeconds, lc.ColdPrefillTokPerSec, lc.DecodeTokPerSec))
	}
	if kv := mb.Status.KVCache; kv != nil && len(kv.Points) > 0 {
		lines = append(lines, "", fmt.Sprintf("--- KV-Cache Tier Benchmark (%s) ---", kv.TierLabel),
			fmt.Sprintf("Avg Speedup: %.2fx | Prefill Saved: %.1f%% | Peak Retrieval: %.1f tok/s",
				kv.AvgSpeedupFactor, kv.AvgPrefillSavedPct, kv.PeakRetrievalTokPerS))
		for _, pt := range kv.Points {
			lines = append(lines, fmt.Sprintf("  %dK  cold=%.0fms  warm=%.0fms  speedup=%.2fx  saved=%.1f%%  hit≈%.0f%%",
				pt.ContextTokens/1024, pt.ColdTTFTMs, pt.WarmTTFTMs, pt.SpeedupFactor, pt.PrefillSavedPct, pt.EstimatedHitRatePct))
		}
	}
	if wl := mb.Status.Workload; wl != nil && wl.TotalRequests > 0 {
		lines = append(lines, "", fmt.Sprintf("--- Realistic Workload (%s) ---", wl.Profile),
			fmt.Sprintf("SLO Goodput: %.2f req/s | SLO Met: %.1f%% (%d/%d) | TTFT p50/p95: %.0f/%.0fms | TPOT p50/p95: %.1f/%.1fms",
				wl.GoodputRPS, wl.SLOCompliancePct, wl.SLOMetRequests, wl.TotalRequests, wl.TTFTP50Ms, wl.TTFTP95Ms, wl.TPOTP50Ms, wl.TPOTP95Ms))
		if wl.EnergyJPerToken > 0 || wl.CostPer1MTokensUSD > 0 {
			lines = append(lines, fmt.Sprintf("Efficiency: %.3f J/tok | $%.3f / 1M output tokens", wl.EnergyJPerToken, wl.CostPer1MTokensUSD))
		}
	}
	if art := mb.Status.Artifacts; art != nil && (art.RawResultsURI != "" || art.ReportURI != "") {
		lines = append(lines, "", "--- Offloaded S3 Artifacts ---")
		if art.RawResultsURI != "" {
			lines = append(lines, "Raw Results: "+art.RawResultsURI)
		}
		if art.ReportURI != "" {
			lines = append(lines, "HTML Report: "+art.ReportURI)
		}
	}
	return lines
}

func appendBenchmarkQualityTrace(lines []string, q *v1alpha1.BenchmarkQualityResult) []string {
	if q == nil || q.TotalCount == 0 {
		return lines
	}
	lines = append(lines, "", "--- Quality Evaluation ---",
		fmt.Sprintf("Overall: %.1f%% (%d/%d passed)", q.OverallScore, q.PassedCount, q.TotalCount))
	cats := make([]string, 0, len(q.Categories))
	for k := range q.Categories {
		cats = append(cats, k)
	}
	sort.Strings(cats)
	for _, k := range cats {
		c := q.Categories[k]
		lines = append(lines, fmt.Sprintf("  %-14s %.1f%% (%d/%d)", k, c.Score, c.Passed, c.Total))
	}
	return lines
}

func (s *Server) collectK8sJobPodLogs(ctx context.Context, ns, jobName string, tail int64, previous bool) (string, string, string, []string) {
	var pods corev1.PodList
	_ = s.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"job-name": jobName})
	sort.Slice(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.After(pods.Items[j].CreationTimestamp.Time)
	})
	if len(pods.Items) == 0 {
		return "", "", "", []string{"(no pods found for this Job — pod may have been garbage-collected after TTL)"}
	}
	p := &pods.Items[0]
	if s.KubeClient == nil {
		return p.Name, string(p.Status.Phase), p.Spec.NodeName, nil
	}
	var containerNames []string
	for _, c := range p.Spec.InitContainers {
		containerNames = append(containerNames, c.Name)
	}
	for _, c := range p.Spec.Containers {
		containerNames = append(containerNames, c.Name)
	}
	prevSuffix := ""
	if previous {
		prevSuffix = ", previous"
	}
	var logSections []string
	for _, cname := range containerNames {
		stream, logErr := s.KubeClient.CoreV1().Pods(ns).GetLogs(p.Name, &corev1.PodLogOptions{
			Container: cname, TailLines: &tail, Timestamps: true, Previous: previous,
		}).Stream(ctx)
		if logErr != nil {
			logSections = append(logSections, fmt.Sprintf("=== pod/%s container/%s ===\n(logs unavailable: %v)", p.Name, cname, logErr))
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(stream, 2<<20))
		_ = stream.Close()
		bodyTxt := strings.TrimSpace(string(b))
		if bodyTxt == "" {
			bodyTxt = "(no log output yet)"
		}
		header := fmt.Sprintf("=== pod/%s container/%s (tail=%d%s) ===", p.Name, cname, tail, prevSuffix)
		logSections = append(logSections, header+"\n"+bodyTxt)
	}
	return p.Name, string(p.Status.Phase), p.Spec.NodeName, logSections
}

func (s *Server) handleStopJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.PathValue("ns")
	name := r.PathValue("name")

	var job batchv1.Job
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &job)
	if err == nil {
		prop := metav1.DeletePropagationBackground
		if delErr := s.Client.Delete(ctx, &job, &client.DeleteOptions{PropagationPolicy: &prop}); delErr != nil {
			writeErr(w, http.StatusInternalServerError, delErr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped", "name": name})
		return
	}
	if apierrors.IsNotFound(err) {
		var mb v1alpha1.ModelBenchmark
		if err2 := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mb); err2 == nil {
			if delErr := s.Client.Delete(ctx, &mb); delErr != nil {
				writeErr(w, http.StatusInternalServerError, delErr.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled", "name": name})
			return
		}
		writeErr(w, http.StatusNotFound, "job not found")
		return
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
}

func (s *Server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.PathValue("ns")
	name := r.PathValue("name")

	var job batchv1.Job
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &job)
	if err == nil {
		base := name
		if len(base) > 48 {
			base = base[:48]
		}
		base = strings.TrimRight(base, "-")
		newName := fmt.Sprintf("%s-r%s", base, time.Now().UTC().Format("150405"))
		tpl := job.Spec.Template.DeepCopy()
		if tpl.Labels != nil {
			delete(tpl.Labels, "controller-uid")
			delete(tpl.Labels, "batch.kubernetes.io/controller-uid")
			delete(tpl.Labels, "batch.kubernetes.io/job-name")
			delete(tpl.Labels, "job-name")
		}
		newJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:            newName,
				Namespace:       ns,
				Labels:          job.Labels,
				OwnerReferences: job.OwnerReferences,
			},
			Spec: batchv1.JobSpec{
				BackoffLimit:            job.Spec.BackoffLimit,
				TTLSecondsAfterFinished: job.Spec.TTLSecondsAfterFinished,
				Template:                *tpl,
			},
		}
		if createErr := s.Client.Create(ctx, newJob); createErr != nil {
			writeErr(w, http.StatusInternalServerError, createErr.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "restarted", "name": newName})
		return
	}

	if apierrors.IsNotFound(err) {
		var mb v1alpha1.ModelBenchmark
		if err2 := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mb); err2 == nil {
			base := mb.Name
			if len(base) > 48 {
				base = base[:48]
			}
			base = strings.TrimRight(base, "-")
			newName := fmt.Sprintf("%s-r%s", base, time.Now().UTC().Format("150405"))
			clone := &v1alpha1.ModelBenchmark{
				ObjectMeta: metav1.ObjectMeta{Name: newName, Namespace: ns},
				Spec:       *mb.Spec.DeepCopy(),
			}
			clone.Spec.Schedule = ""
			if createErr := s.Client.Create(ctx, clone); createErr != nil {
				writeErr(w, http.StatusInternalServerError, createErr.Error())
				return
			}
			writeJSON(w, http.StatusCreated, map[string]string{"status": "restarted", "name": newName})
			return
		}
		writeErr(w, http.StatusNotFound, "job not found")
		return
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	s.handleStopJob(w, r)
}
