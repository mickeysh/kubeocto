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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

type activityEntry struct {
	Time      string `json:"time"`
	Type      string `json:"type"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reason    string `json:"reason,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	sortTime  time.Time
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	ctx := r.Context()

	var items []activityEntry
	items = append(items, s.collectModelActivity(ctx, opts)...)
	items = append(items, s.collectServerActivity(ctx, opts)...)
	items = append(items, s.collectBenchmarkActivity(ctx, opts)...)
	items = append(items, s.collectCacheActivity(ctx, opts)...)

	sort.Slice(items, func(i, j int) bool { return items[i].sortTime.After(items[j].sortTime) })
	if len(items) > 40 {
		items = items[:40]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) collectModelActivity(ctx context.Context, opts []client.ListOption) []activityEntry {
	var mdls v1alpha1.ModelList
	if err := s.Client.List(ctx, &mdls, opts...); err != nil {
		return nil
	}
	var items []activityEntry
	for _, m := range mdls.Items {
		for _, c := range m.Status.Conditions {
			kind := "teal"
			if m.Status.Phase == "RolledBack" || m.Status.Phase == "Error" {
				kind = "orange"
			} else if c.Status == metav1.ConditionTrue {
				kind = "success"
			}
			items = append(items, activityEntry{
				Time: c.LastTransitionTime.UTC().Format(time.RFC3339), Type: kind, Kind: "Model",
				Namespace: m.Namespace, Name: m.Name, Reason: c.Reason, Phase: m.Status.Phase,
				Title: fmt.Sprintf("%s · %s (%s)", c.Reason, m.Name, m.Status.ServerList),
				Detail: c.Message, sortTime: c.LastTransitionTime.Time,
			})
		}
	}
	return items
}

func (s *Server) collectServerActivity(ctx context.Context, opts []client.ListOption) []activityEntry {
	var srvs v1alpha1.ModelServerList
	if err := s.Client.List(ctx, &srvs, opts...); err != nil {
		return nil
	}
	var items []activityEntry
	for _, srv := range srvs.Items {
		for _, c := range srv.Status.Conditions {
			kind := "teal"
			if c.Status != metav1.ConditionTrue {
				kind = "orange"
			}
			items = append(items, activityEntry{
				Time: c.LastTransitionTime.UTC().Format(time.RFC3339), Type: kind, Kind: "ModelServer",
				Namespace: srv.Namespace, Name: srv.Name, Reason: c.Reason, Phase: srv.Status.Phase,
				Title: fmt.Sprintf("Server %s · %s", c.Reason, srv.Name),
				Detail: c.Message, sortTime: c.LastTransitionTime.Time,
			})
		}
	}
	return items
}

func (s *Server) collectBenchmarkActivity(ctx context.Context, opts []client.ListOption) []activityEntry {
	var bms v1alpha1.ModelBenchmarkList
	if err := s.Client.List(ctx, &bms, opts...); err != nil {
		return nil
	}
	var items []activityEntry
	for _, b := range bms.Items {
		phase := b.Status.Phase
		if phase == "" {
			phase = "Pending"
		}
		kind := phaseBadgeType(phase, "Succeeded", "Failed")
		ts := benchmarkActivityTime(&b)
		srvLbl := benchmarkServerLabel(&b)
		items = append(items, activityEntry{
			Time: ts.UTC().Format(time.RFC3339), Type: kind, Kind: "ModelBenchmark",
			Namespace: b.Namespace, Name: b.Name, Reason: "Benchmark" + phase, Phase: phase,
			Title: fmt.Sprintf("Benchmark %s · %s (%s)", phase, b.Spec.ModelRef, srvLbl),
			Detail: benchmarkActivityDetail(&b, phase), sortTime: ts,
		})
	}
	return items
}

func benchmarkActivityTime(b *v1alpha1.ModelBenchmark) time.Time {
	if b.Status.CompletedAt != nil && !b.Status.CompletedAt.IsZero() {
		return b.Status.CompletedAt.Time
	}
	if b.Status.StartedAt != nil && !b.Status.StartedAt.IsZero() {
		return b.Status.StartedAt.Time
	}
	return b.CreationTimestamp.Time
}

func benchmarkServerLabel(b *v1alpha1.ModelBenchmark) string {
	if b.Status.Hardware != nil && b.Status.Hardware.Server != "" {
		return b.Status.Hardware.Server
	}
	if b.Spec.ServerRef != "" {
		return b.Spec.ServerRef
	}
	return b.Spec.Suite
}

func benchmarkActivityDetail(b *v1alpha1.ModelBenchmark, phase string) string {
	if phase == "Running" && b.Status.CurrentStep != "" {
		return fmt.Sprintf("%d%% — %s", b.Status.Progress, b.Status.CurrentStep)
	}
	if phase != "Succeeded" {
		return b.Status.Message
	}
	var parts []string
	if b.Status.Quality != nil && b.Status.Quality.TotalCount > 0 {
		parts = append(parts, fmt.Sprintf("Quality %.1f%%", b.Status.Quality.OverallScore))
	}
	if b.Status.Performance != nil && b.Status.Performance.SingleStreamTokPerSec > 0 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s (peak %.0f)", b.Status.Performance.SingleStreamTokPerSec, b.Status.Performance.PeakTokPerSec))
	}
	if b.Status.Duration != "" {
		parts = append(parts, b.Status.Duration)
	}
	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	return b.Status.Message
}

func (s *Server) collectCacheActivity(ctx context.Context, opts []client.ListOption) []activityEntry {
	var mcs v1alpha1.ModelCacheList
	if err := s.Client.List(ctx, &mcs, opts...); err != nil {
		return nil
	}
	var items []activityEntry
	for _, mc := range mcs.Items {
		phase := mc.Status.Phase
		if phase == "" {
			phase = "Pending"
		}
		kind := "teal"
		if phase == "Ready" || phase == "Bound" {
			kind = "success"
		} else if phase == "Failed" {
			kind = "orange"
		}
		ts := mc.CreationTimestamp.Time
		if mc.Status.LastWarmTime != nil && !mc.Status.LastWarmTime.IsZero() {
			ts = mc.Status.LastWarmTime.Time
		}
		detail := mc.Status.Message
		if detail == "" {
			detail = fmt.Sprintf("pvc/%s (%s)", mc.Status.PVCName, mc.Status.Capacity)
		}
		if mc.Status.LastWarmJobName != "" {
			detail = fmt.Sprintf("Job/%s (%s) · %s", mc.Status.LastWarmJobName, mc.Status.LastWarmStatus, detail)
		}
		items = append(items, activityEntry{
			Time: ts.UTC().Format(time.RFC3339), Type: kind, Kind: "ModelCache",
			Namespace: mc.Namespace, Name: mc.Name, Reason: "Cache" + phase, Phase: phase,
			Title: fmt.Sprintf("Cache %s · %s", phase, mc.Name), Detail: detail, sortTime: ts,
		})
	}
	return items
}

func phaseBadgeType(phase, okPhase, failPhase string) string {
	switch phase {
	case okPhase:
		return "success"
	case failPhase:
		return "orange"
	default:
		return "teal"
	}
}

type activityEventItem struct {
	Time     string `json:"time"`
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Object   string `json:"object"`
	Message  string `json:"message"`
	Count    int32  `json:"count"`
	sortTime time.Time
}

type activityPodLog struct {
	Pod        string `json:"pod"`
	Deployment string `json:"deployment,omitempty"`
	Node       string `json:"node,omitempty"`
	Phase      string `json:"phase"`
	Restarts   int32  `json:"restarts"`
	Previous   bool   `json:"previous"`
	Logs       string `json:"logs"`
	Error      string `json:"error,omitempty"`
}

func (s *Server) handleActivityLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kind := r.URL.Query().Get("kind")
	ns := r.URL.Query().Get("namespace")
	name := r.URL.Query().Get("name")
	if kind == "" || ns == "" || name == "" {
		writeErr(w, http.StatusBadRequest, "kind, namespace, and name are required")
		return
	}

	tailLines := parseTailLines(r.URL.Query().Get("tail"))
	previous := r.URL.Query().Get("previous") == "true"

	resp := map[string]any{
		"kind": kind, "namespace": ns, "name": name,
		"phase": "", "engine": "",
		"conditions": []metav1.Condition{},
		"events":     []activityEventItem{},
		"pods":       []activityPodLog{},
	}
	involvedNames := map[string]bool{name: true}

	deployNames, statusCode, err := s.populateActivityTarget(ctx, kind, ns, name, tailLines, previous, resp, involvedNames)
	if err != nil {
		writeErr(w, statusCode, err.Error())
		return
	}

	if existingPods, ok := resp["pods"].([]activityPodLog); !ok || len(existingPods) == 0 {
		resp["pods"] = s.collectDeploymentPodLogs(ctx, ns, deployNames, tailLines, previous, involvedNames)
	}
	if events := s.collectActivityEvents(ctx, ns, involvedNames, deployNames); events != nil {
		resp["events"] = events
	}
	writeJSON(w, http.StatusOK, resp)
}

func parseTailLines(raw string) int64 {
	if raw == "" {
		return 150
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 1000 {
		return n
	}
	return 150
}

func (s *Server) populateActivityTarget(ctx context.Context, kind, ns, name string, tailLines int64, previous bool, resp map[string]any, involvedNames map[string]bool) ([]string, int, error) {
	switch kind {
	case "Model":
		return s.populateModelActivityTarget(ctx, ns, name, resp, involvedNames)
	case "ModelServer":
		var srv v1alpha1.ModelServer
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &srv); err != nil {
			return nil, http.StatusNotFound, err
		}
		resp["phase"] = srv.Status.Phase
		resp["engine"] = string(srv.Spec.Type)
		resp["conditions"] = srv.Status.Conditions
		resp["address"] = srv.Status.Address
		return nil, http.StatusOK, nil
	case "ModelBenchmark":
		return s.populateBenchmarkActivityTarget(ctx, ns, name, tailLines, previous, resp, involvedNames)
	case "ModelCache":
		return s.populateCacheActivityTarget(ctx, ns, name, tailLines, previous, resp, involvedNames)
	default:
		return nil, http.StatusBadRequest, fmt.Errorf("unsupported kind")
	}
}

func (s *Server) populateModelActivityTarget(ctx context.Context, ns, name string, resp map[string]any, involvedNames map[string]bool) ([]string, int, error) {
	var m v1alpha1.Model
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		return nil, http.StatusNotFound, err
	}
	resp["phase"] = m.Status.Phase
	resp["engine"] = string(m.Spec.Engine)
	resp["conditions"] = m.Status.Conditions
	resp["servers"] = m.Status.Servers

	var deployNames []string
	seenDep := map[string]bool{}
	for _, st := range m.Status.Servers {
		if st.DeploymentName != "" && !seenDep[st.DeploymentName] {
			seenDep[st.DeploymentName] = true
			involvedNames[st.DeploymentName] = true
			if m.Spec.Backend == v1alpha1.ModelBackendKServe {
				predDep := st.DeploymentName + "-predictor"
				deployNames = append(deployNames, predDep)
				involvedNames[predDep] = true
			} else {
				deployNames = append(deployNames, st.DeploymentName)
			}
		}
	}
	return deployNames, http.StatusOK, nil
}

func (s *Server) populateBenchmarkActivityTarget(ctx context.Context, ns, name string, tailLines int64, previous bool, resp map[string]any, involvedNames map[string]bool) ([]string, int, error) {
	var b v1alpha1.ModelBenchmark
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
		return nil, http.StatusNotFound, err
	}
	resp["phase"] = b.Status.Phase
	resp["engine"] = b.Spec.Suite
	jobName := "lmeval-" + strings.ReplaceAll(b.Name, ".", "-")
	if len(jobName) > 63 {
		jobName = strings.TrimRight(jobName[:63], "-")
	}
	involvedNames[jobName] = true

	podLogs := s.collectLabeledPodLogs(ctx, ns, client.MatchingLabels{"kubeocto.io/benchmark": b.Name}, jobName, tailLines, previous, involvedNames)
	if len(podLogs) == 0 {
		podLogs = append(podLogs, activityPodLog{
			Pod: "in-controller-runner", Phase: b.Status.Phase, Logs: synthesizeBenchmarkRunnerLog(&b),
		})
	}
	resp["pods"] = podLogs
	return []string{jobName}, http.StatusOK, nil
}

func synthesizeBenchmarkRunnerLog(b *v1alpha1.ModelBenchmark) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "ModelBenchmark: %s/%s (suite=%s, phase=%s, progress=%d%%)\n", b.Namespace, b.Name, b.Spec.Suite, b.Status.Phase, b.Status.Progress)
	if b.Status.Hardware != nil {
		fmt.Fprintf(&sb, "Target: %s on %s (%s)\nEndpoint: %s | Auth: %s\n", b.Status.Hardware.ModelID, b.Status.Hardware.Server, b.Status.Hardware.HardwareLabel, b.Status.Hardware.Endpoint, b.Status.Hardware.AuthSource)
	}
	if b.Status.CurrentStep != "" {
		fmt.Fprintf(&sb, "Current step: %s\n", b.Status.CurrentStep)
	}
	if b.Status.Message != "" {
		fmt.Fprintf(&sb, "Message: %s\n", b.Status.Message)
	}
	if b.Status.Performance != nil {
		sb.WriteString("\n--- Performance Sweep ---\n")
		for _, l := range b.Status.Performance.Levels {
			fmt.Fprintf(&sb, "c=%d: total=%.1f tok/s | single=%.1f tok/s | TTFT p50=%.0fms p95=%.0fms | ok=%d err=%d\n",
				l.Concurrency, l.TotalTokPerS, l.SingleTokPerS, l.TTFTP50Ms, l.TTFTP95Ms, l.Completed, l.Errors)
		}
	}
	if b.Status.Quality != nil && len(b.Status.Quality.Cases) > 0 {
		fmt.Fprintf(&sb, "\n--- Quality Cases (%.1f%%: %d/%d) ---\n", b.Status.Quality.OverallScore, b.Status.Quality.PassedCount, b.Status.Quality.TotalCount)
		for _, c := range b.Status.Quality.Cases {
			mark := "PASS"
			if !c.Passed {
				mark = "FAIL"
			}
			fmt.Fprintf(&sb, "[%s] (%s) %s (%dms)\n", mark, c.Category, c.Title, c.LatencyMs)
			if c.Error != "" {
				fmt.Fprintf(&sb, "       error: %s\n", c.Error)
			}
		}
	}
	return sb.String()
}

func (s *Server) populateCacheActivityTarget(ctx context.Context, ns, name string, tailLines int64, previous bool, resp map[string]any, involvedNames map[string]bool) ([]string, int, error) {
	var mc v1alpha1.ModelCache
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mc); err != nil {
		return nil, http.StatusNotFound, err
	}
	resp["phase"] = mc.Status.Phase
	resp["engine"] = "pvc"
	if mc.Status.PVCName != "" {
		involvedNames[mc.Status.PVCName] = true
	}
	var deployNames []string
	if mc.Status.LastWarmJobName != "" {
		involvedNames[mc.Status.LastWarmJobName] = true
		deployNames = append(deployNames, mc.Status.LastWarmJobName)
	}
	resp["pods"] = s.collectLabeledPodLogs(ctx, ns, client.MatchingLabels{"kubeocto.io/cache": mc.Name}, mc.Status.LastWarmJobName, tailLines, previous, involvedNames)
	return deployNames, http.StatusOK, nil
}

func (s *Server) collectLabeledPodLogs(ctx context.Context, ns string, labels client.MatchingLabels, depLabel string, tailLines int64, previous bool, involvedNames map[string]bool) []activityPodLog {
	var pods corev1.PodList
	if err := s.Client.List(ctx, &pods, client.InNamespace(ns), labels); err != nil {
		return nil
	}
	sort.Slice(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.Time.After(pods.Items[j].CreationTimestamp.Time)
	})
	out := make([]activityPodLog, 0, len(pods.Items))
	for _, p := range pods.Items {
		involvedNames[p.Name] = true
		out = append(out, s.readActivityPodLog(ctx, ns, &p, depLabel, tailLines, previous, false))
	}
	return out
}

func (s *Server) collectDeploymentPodLogs(ctx context.Context, ns string, deployNames []string, tailLines int64, previous bool, involvedNames map[string]bool) []activityPodLog {
	var podLogs []activityPodLog
	seenPod := map[string]bool{}
	for _, depName := range deployNames {
		var dep appsv1.Deployment
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: depName}, &dep); err != nil || dep.Spec.Selector == nil {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
		if err != nil {
			continue
		}
		var pods corev1.PodList
		if err := s.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabelsSelector{Selector: sel}); err != nil {
			continue
		}
		for _, p := range pods.Items {
			if seenPod[p.Name] {
				continue
			}
			seenPod[p.Name] = true
			involvedNames[p.Name] = true
			podLogs = append(podLogs, s.readActivityPodLog(ctx, ns, &p, depName, tailLines, previous, true))
		}
	}
	sort.Slice(podLogs, func(i, j int) bool { return podLogs[i].Pod < podLogs[j].Pod })
	return podLogs
}

func (s *Server) readActivityPodLog(ctx context.Context, ns string, p *corev1.Pod, depLabel string, tailLines int64, previous, reportMissingClient bool) activityPodLog {
	var restarts int32
	for _, cs := range p.Status.ContainerStatuses {
		restarts += cs.RestartCount
	}
	pl := activityPodLog{
		Pod: p.Name, Deployment: depLabel, Node: p.Spec.NodeName,
		Phase: string(p.Status.Phase), Restarts: restarts, Previous: previous && restarts > 0,
	}
	if s.KubeClient == nil {
		if reportMissingClient {
			pl.Error = "pod log streaming unavailable"
		}
		return pl
	}
	opts := &corev1.PodLogOptions{TailLines: &tailLines, Previous: pl.Previous}
	if len(p.Spec.Containers) > 0 {
		opts.Container = p.Spec.Containers[0].Name
	}
	stream, err := s.KubeClient.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
	if err != nil {
		pl.Error = err.Error()
		return pl
	}
	raw, _ := io.ReadAll(io.LimitReader(stream, 128*1024))
	_ = stream.Close()
	pl.Logs = string(raw)
	return pl
}

func (s *Server) collectActivityEvents(ctx context.Context, ns string, involvedNames map[string]bool, deployNames []string) []activityEventItem {
	var evList corev1.EventList
	if err := s.Client.List(ctx, &evList, client.InNamespace(ns)); err != nil {
		return nil
	}
	var events []activityEventItem
	for _, ev := range evList.Items {
		if !eventMatchesActivity(ev.InvolvedObject.Name, involvedNames, deployNames) {
			continue
		}
		ts := resolveEventTimestamp(&ev)
		events = append(events, activityEventItem{
			Time: ts.UTC().Format(time.RFC3339), Type: ev.Type, Reason: ev.Reason,
			Object: fmt.Sprintf("%s/%s", ev.InvolvedObject.Kind, ev.InvolvedObject.Name),
			Message: ev.Message, Count: ev.Count, sortTime: ts,
		})
	}
	sort.Slice(events, func(i, j int) bool { return events[i].sortTime.After(events[j].sortTime) })
	if len(events) > 50 {
		events = events[:50]
	}
	return events
}

func eventMatchesActivity(objName string, involvedNames map[string]bool, deployNames []string) bool {
	if involvedNames[objName] {
		return true
	}
	for _, dn := range deployNames {
		if strings.HasPrefix(objName, dn+"-") {
			return true
		}
	}
	return false
}

func resolveEventTimestamp(ev *corev1.Event) time.Time {
	if !ev.LastTimestamp.Time.IsZero() {
		return ev.LastTimestamp.Time
	}
	if !ev.EventTime.IsZero() {
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}
