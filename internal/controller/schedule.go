package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

const scheduleParentLabel = "kubeocto.io/schedule-parent"

type cronField struct {
	values map[int]bool
}

func (f cronField) match(v int) bool { return f.values[v] }

type cronSpec struct {
	minute cronField
	hour   cronField
	dom    cronField
	month  cronField
	dow    cronField
}

// ParseCron parses a standard 5-field UTC cron expression ("min hour dom month dow")
// or @hourly / @daily / @weekly macros.
func ParseCron(expr string) (*cronSpec, error) {
	s := strings.TrimSpace(expr)
	switch strings.ToLower(s) {
	case "@hourly":
		s = "0 * * * *"
	case "@daily", "@midnight":
		s = "0 0 * * *"
	case "@weekly":
		s = "0 0 * * 0"
	}
	parts := strings.Fields(s)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron expression must have 5 fields (got %d): %q", len(parts), expr)
	}
	min, err := parseCronField(parts[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("minute field: %w", err)
	}
	hr, err := parseCronField(parts[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("hour field: %w", err)
	}
	dom, err := parseCronField(parts[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("day-of-month field: %w", err)
	}
	mon, err := parseCronField(parts[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("month field: %w", err)
	}
	dow, err := parseCronField(parts[4], 0, 6)
	if err != nil {
		return nil, fmt.Errorf("day-of-week field: %w", err)
	}
	return &cronSpec{minute: min, hour: hr, dom: dom, month: mon, dow: dow}, nil
}

func parseCronField(field string, minVal, maxVal int) (cronField, error) {
	vals := make(map[int]bool)
	for _, seg := range strings.Split(field, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return cronField{}, fmt.Errorf("empty segment")
		}
		step := 1
		rangePart := seg
		if idx := strings.Index(seg, "/"); idx >= 0 {
			rangePart = seg[:idx]
			st, err := strconv.Atoi(seg[idx+1:])
			if err != nil || st <= 0 {
				return cronField{}, fmt.Errorf("invalid step %q", seg)
			}
			step = st
		}
		lo, hi := minVal, maxVal
		if rangePart != "*" {
			if idx := strings.Index(rangePart, "-"); idx >= 0 {
				a, err1 := strconv.Atoi(rangePart[:idx])
				b, err2 := strconv.Atoi(rangePart[idx+1:])
				if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
					return cronField{}, fmt.Errorf("invalid range %q", seg)
				}
				lo, hi = a, b
			} else {
				v, err := strconv.Atoi(rangePart)
				if err != nil || v < minVal || v > maxVal {
					return cronField{}, fmt.Errorf("invalid value %q", seg)
				}
				if strings.Contains(seg, "/") {
					lo, hi = v, maxVal
				} else {
					lo, hi = v, v
				}
			}
		}
		for v := lo; v <= hi; v += step {
			vals[v] = true
		}
	}
	if len(vals) == 0 {
		return cronField{}, fmt.Errorf("no values matched %q", field)
	}
	return cronField{values: vals}, nil
}

// NextCronTime returns the next UTC time strictly after `after` matching `expr`.
func NextCronTime(expr string, after time.Time) (time.Time, error) {
	spec, err := ParseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	t := after.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(366 * 24 * time.Hour)
	for !t.After(limit) {
		if !spec.month.match(int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !spec.dom.match(t.Day()) || !spec.dow.match(int(t.Weekday())) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !spec.hour.match(t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, time.UTC)
			continue
		}
		if !spec.minute.match(t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("no matching schedule within 1 year for %q", expr)
}

// reconcileScheduledBenchmark manages a cron-template ModelBenchmark by spawning timestamped child runs
// and pruning completed children beyond spec.historyLimit (default: 5).
func (r *ModelBenchmarkReconciler) reconcileScheduledBenchmark(ctx context.Context, mb *v1alpha1.ModelBenchmark) (ctrl.Result, error) {
	origStatus := mb.Status.DeepCopy()
	now := time.Now().UTC()
	base := mb.CreationTimestamp.Time.UTC()
	if mb.Status.LastScheduledAt != nil && !mb.Status.LastScheduledAt.IsZero() {
		base = mb.Status.LastScheduledAt.Time.UTC()
	}

	nextRun, err := NextCronTime(mb.Spec.Schedule, base)
	if err != nil {
		mb.Status.Phase = "Failed"
		mb.Status.Message = fmt.Sprintf("invalid schedule %q: %v", mb.Spec.Schedule, err)
		if modelBenchmarkStatusChanged(origStatus, &mb.Status) {
			_ = r.Status().Update(ctx, mb)
		}
		return ctrl.Result{}, nil
	}

	if !now.Before(nextRun) {
		childSpec := mb.Spec.DeepCopy()
		childSpec.Schedule = ""
		childSpec.HistoryLimit = nil
		childName := fmt.Sprintf("%s-%s", mb.Name, now.Format("20060102-1504"))
		if len(childName) > 63 {
			childName = childName[:63]
		}
		child := &v1alpha1.ModelBenchmark{
			ObjectMeta: metav1.ObjectMeta{
				Name:      childName,
				Namespace: mb.Namespace,
				Labels: map[string]string{
					scheduleParentLabel: mb.Name,
				},
			},
			Spec: *childSpec,
		}
		if r.Scheme != nil {
			_ = controllerutil.SetControllerReference(mb, child, r.Scheme)
		}
		if err := r.Create(ctx, child); err == nil {
			mb.Status.ScheduledRuns++
		}
		last := metav1.NewTime(now)
		mb.Status.LastScheduledAt = &last
		nextRun, _ = NextCronTime(mb.Spec.Schedule, now)
		r.pruneScheduledChildren(ctx, mb)
	}

	nextMeta := metav1.NewTime(nextRun)
	mb.Status.Phase = "Scheduled"
	mb.Status.NextScheduledAt = &nextMeta
	mb.Status.Message = fmt.Sprintf("Cron %q active · next run %s", mb.Spec.Schedule, nextRun.Format(time.RFC3339))
	if modelBenchmarkStatusChanged(origStatus, &mb.Status) {
		if err := r.Status().Update(ctx, mb); err != nil {
			return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
		}
	}

	wait := time.Until(nextRun)
	if wait < 15*time.Second {
		wait = 15 * time.Second
	}
	if wait > 5*time.Minute {
		wait = 5 * time.Minute
	}
	return ctrl.Result{RequeueAfter: wait}, nil
}

func (r *ModelBenchmarkReconciler) pruneScheduledChildren(ctx context.Context, parent *v1alpha1.ModelBenchmark) {
	limit := 5
	if parent.Spec.HistoryLimit != nil && *parent.Spec.HistoryLimit > 0 {
		limit = int(*parent.Spec.HistoryLimit)
	}
	var list v1alpha1.ModelBenchmarkList
	if err := r.List(ctx, &list, client.InNamespace(parent.Namespace), client.MatchingLabels{scheduleParentLabel: parent.Name}); err != nil {
		return
	}
	var completed []v1alpha1.ModelBenchmark
	for _, item := range list.Items {
		if item.Status.Phase == "Succeeded" || item.Status.Phase == "Completed" || item.Status.Phase == "Failed" {
			completed = append(completed, item)
		}
	}
	if len(completed) <= limit {
		return
	}
	sort.Slice(completed, func(i, j int) bool {
		return completed[i].CreationTimestamp.Time.Before(completed[j].CreationTimestamp.Time)
	})
	for i := 0; i < len(completed)-limit; i++ {
		_ = r.Delete(ctx, &completed[i])
	}
}
