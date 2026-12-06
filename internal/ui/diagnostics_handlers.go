package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// handleSupportBundle builds and streams a sanitized .tar.gz diagnostics archive
// containing CRD statuses, recent K8s events, and live telemetry with secrets redacted.
func (s *Server) handleSupportBundle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}

	var servers v1alpha1.ModelServerList
	_ = s.Client.List(ctx, &servers, opts...)

	var models v1alpha1.ModelList
	_ = s.Client.List(ctx, &models, opts...)
	sanitizedModels := make([]v1alpha1.Model, 0, len(models.Items))
	for i := range models.Items {
		sanitizedModels = append(sanitizedModels, *sanitizeModelForBundle(&models.Items[i]))
	}

	var caches v1alpha1.ModelCacheList
	_ = s.Client.List(ctx, &caches, opts...)

	var benchmarks v1alpha1.ModelBenchmarkList
	_ = s.Client.List(ctx, &benchmarks, opts...)

	var events corev1.EventList
	_ = s.Client.List(ctx, &events, opts...)

	version := s.Version
	if version == "" {
		version = "v0.3.3"
	}
	now := time.Now().UTC()
	summary := map[string]any{
		"version":     version,
		"generatedAt": now.Format(time.RFC3339),
		"namespace":   ns,
		"authMode":    s.normalizedAuthMode(),
		"counts": map[string]int{
			"servers":    len(servers.Items),
			"models":     len(sanitizedModels),
			"caches":     len(caches.Items),
			"benchmarks": len(benchmarks.Items),
			"events":     len(events.Items),
		},
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	addJSON := func(name string, v any) {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return
		}
		_ = tw.WriteHeader(&tar.Header{
			Name:    "kubeocto-support-bundle/" + name,
			Mode:    0o644,
			Size:    int64(len(b)),
			ModTime: now,
		})
		_, _ = tw.Write(b)
	}

	addJSON("summary.json", summary)
	addJSON("modelservers.json", servers.Items)
	addJSON("models.json", sanitizedModels)
	addJSON("modelcaches.json", caches.Items)
	addJSON("modelbenchmarks.json", benchmarks.Items)
	addJSON("events.json", events.Items)
	if s.Telemetry != nil {
		addJSON("telemetry.json", s.Telemetry.Snapshot(ns))
	}

	_ = tw.Close()
	_ = gz.Close()

	filename := fmt.Sprintf("kubeocto-support-bundle-%s.tar.gz", now.Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func sanitizeModelForBundle(in *v1alpha1.Model) *v1alpha1.Model {
	cp := in.DeepCopy()
	if cp.Spec.Kubernetes != nil {
		for ci := range cp.Spec.Kubernetes.Template.Spec.Containers {
			c := &cp.Spec.Kubernetes.Template.Spec.Containers[ci]
			for ei := range c.Env {
				if isSensitiveEnvName(c.Env[ei].Name) && c.Env[ei].Value != "" {
					c.Env[ei].Value = "[REDACTED]"
				}
			}
		}
	}
	return cp
}

func isSensitiveEnvName(name string) bool {
	u := strings.ToUpper(name)
	for _, kw := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "AUTH", "PRIVATE_KEY"} {
		if strings.Contains(u, kw) {
			return true
		}
	}
	return false
}
