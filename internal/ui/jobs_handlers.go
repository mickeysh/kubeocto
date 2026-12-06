package ui

import (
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
	podsByJob := map[string]*corev1.Pod{}
	for i := range pods.Items {
		p := &pods.Items[i]
		jn := p.Labels["job-name"]
		if jn == "" {
			continue
		}
		key := p.Namespace + "/" + jn
		if prev, ok := podsByJob[key]; !ok || p.CreationTimestamp.After(prev.CreationTimestamp.Time) {
			podsByJob[key] = p
		}
	}

	items := make([]jobSummary, 0, len(jobs.Items))
	k8sBenchNames := map[string]bool{}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !isKubeOctoJob(j) {
			continue
		}
		kind, ownerKind, ownerName := classifyJob(j)
		if ownerKind == "ModelBenchmark" && ownerName != "" {
			k8sBenchNames[j.Namespace+"/"+ownerName] = true
		}

		status := "Pending"
		msg := ""
		if j.Status.Succeeded > 0 {
			status = "Succeeded"
		} else if j.Status.Failed > 0 {
			status = "Failed"
		} else if j.Status.Active > 0 {
			status = "Running"
		}
		for _, c := range j.Status.Conditions {
			if c.Status == corev1.ConditionTrue && c.Message != "" {
				msg = c.Message
			}
		}

		nodeName, podName := "", ""
		if p, ok := podsByJob[j.Namespace+"/"+j.Name]; ok {
			nodeName = p.Spec.NodeName
			podName = p.Name
			if status == "Running" && p.Status.Phase == corev1.PodPending {
				status = "Pending"
			}
			for _, cs := range p.Status.ContainerStatuses {
				if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" && msg == "" {
					msg = cs.State.Waiting.Reason + ": " + cs.State.Waiting.Message
				}
				if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" && cs.State.Terminated.ExitCode != 0 && msg == "" {
					msg = fmt.Sprintf("%s (exit %d)", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
				}
			}
		}

		started := j.CreationTimestamp.Time
		if j.Status.StartTime != nil {
			started = j.Status.StartTime.Time
		}
		var dur string
		if j.Status.CompletionTime != nil {
			dur = formatDurationShort(j.Status.CompletionTime.Time.Sub(started))
		} else if !started.IsZero() && (status == "Running" || status == "Pending") {
			dur = formatDurationShort(time.Since(started))
		}

		items = append(items, jobSummary{
			Namespace: j.Namespace,
			Name:      j.Name,
			Source:    "k8s-job",
			Kind:      kind,
			OwnerKind: ownerKind,
			OwnerName: ownerName,
			NodeName:  nodeName,
			PodName:   podName,
			Status:    status,
			Duration:  dur,
			StartedAt: started.UTC().Format(time.RFC3339),
			Message:   msg,
			CreatedTs: j.CreationTimestamp.Unix(),
		})
	}

	// Include active or recent in-process ModelBenchmark runs (non-lm-eval / non-scheduled)
	// so users have one unified Jobs console for both K8s Jobs and in-process benchmarks.
	var benches v1alpha1.ModelBenchmarkList
	_ = s.Client.List(ctx, &benches, opts...)
	for i := range benches.Items {
		b := &benches.Items[i]
		if strings.TrimSpace(b.Spec.Schedule) != "" {
			continue
		}
		if k8sBenchNames[b.Namespace+"/"+b.Name] {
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
			Namespace: b.Namespace,
			Name:      b.Name,
			Source:    "in-process",
			Kind:      "benchmark",
			OwnerKind: "ModelBenchmark",
			OwnerName: b.Name,
			NodeName:  node,
			Status:    st,
			Progress:  b.Status.Progress,
			Duration:  dur,
			StartedAt: started.UTC().Format(time.RFC3339),
			Message:   msg,
			CreatedTs: b.CreationTimestamp.Unix(),
		})
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedTs > items[j].CreatedTs
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleJobLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.PathValue("ns")
	name := r.PathValue("name")
	tail := int64(300)
	if t, err := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64); err == nil && t > 0 && t <= 5000 {
		tail = t
	}

	var job batchv1.Job
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &job)
	if apierrors.IsNotFound(err) {
		// Fall back to in-process ModelBenchmark status summary.
		var mb v1alpha1.ModelBenchmark
		if err2 := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &mb); err2 == nil {
			lines := []string{
				fmt.Sprintf("In-process ModelBenchmark: %s/%s", mb.Namespace, mb.Name),
				fmt.Sprintf("Model: %s · Suite: %s · Phase: %s (%d%%)", mb.Spec.ModelRef, mb.Spec.Suite, mb.Status.Phase, mb.Status.Progress),
				fmt.Sprintf("Step: %s", mb.Status.CurrentStep),
			}
			if mb.Status.Message != "" {
				lines = append(lines, "Message: "+mb.Status.Message)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"source": "in-process",
				"logs":   strings.Join(lines, "\n"),
				"events": []string{},
			})
			return
		}
		writeErr(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var pods corev1.PodList
	_ = s.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"job-name": name})
	sort.Slice(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.After(pods.Items[j].CreationTimestamp.Time)
	})

	var logsText string
	var podName string
	if len(pods.Items) > 0 {
		podName = pods.Items[0].Name
		if s.KubeClient != nil {
			stream, logErr := s.KubeClient.CoreV1().Pods(ns).GetLogs(podName, &corev1.PodLogOptions{TailLines: &tail}).Stream(ctx)
			if logErr == nil {
				defer stream.Close()
				b, _ := io.ReadAll(io.LimitReader(stream, 2<<20))
				logsText = string(b)
			} else {
				logsText = fmt.Sprintf("(logs unavailable yet: %v)", logErr)
			}
		}
	} else {
		logsText = "(no pods found for this Job — pod may have been garbage-collected)"
	}

	var evList corev1.EventList
	_ = s.Client.List(ctx, &evList, client.InNamespace(ns))
	var events []string
	for _, ev := range evList.Items {
		if (ev.InvolvedObject.Kind == "Job" && ev.InvolvedObject.Name == name) ||
			(podName != "" && ev.InvolvedObject.Kind == "Pod" && ev.InvolvedObject.Name == podName) {
			events = append(events, fmt.Sprintf("[%s] %s: %s", ev.Type, ev.Reason, ev.Message))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"source":  "k8s-job",
		"podName": podName,
		"logs":    logsText,
		"events":  events,
	})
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
