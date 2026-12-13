package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
	"github.com/kubeocto/kubeocto/internal/benchmark"
)

func (r *ModelBenchmarkReconciler) runPluggableRunnerJob(ctx context.Context, bench *v1alpha1.ModelBenchmark, target benchmark.TargetConfig, onProgress benchmark.ProgressFunc) (*benchmark.RunnerOutputResult, error) {
	input := benchmark.RunnerInputSpec{
		BenchmarkName: bench.Name,
		Namespace:     bench.Namespace,
		Endpoint:      target.BaseURL,
		ModelID:       target.ModelID,
		Suite:         bench.Spec.Suite,
		KVCache:       bench.Spec.KVCache,
		Workload:      bench.Spec.Workload,
	}
	job, err := benchmark.BuildPluggableRunnerJob(bench, input, target.AuthToken)
	if err != nil {
		return nil, err
	}
	if r.Scheme != nil {
		_ = controllerutil.SetControllerReference(bench, job, r.Scheme)
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, err
	}
	if onProgress != nil {
		onProgress("Running external benchmark runner Job "+job.Name, 0.25)
	}
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			var cur batchv1.Job
			if err := r.Get(ctx, types.NamespacedName{Namespace: job.Namespace, Name: job.Name}, &cur); err != nil {
				continue
			}
			if cur.Status.Succeeded > 0 {
				return r.parsePluggableRunnerLogs(ctx, job.Namespace, job.Name), nil
			}
			if cur.Status.Failed > 0 {
				return nil, fmt.Errorf("runner job %s failed", job.Name)
			}
		}
	}
}

func (r *ModelBenchmarkReconciler) parsePluggableRunnerLogs(ctx context.Context, ns, jobName string) *benchmark.RunnerOutputResult {
	if r.KubeClient == nil {
		return nil
	}
	logs, err := r.readJobPodLogs(ctx, ns, jobName)
	if err != nil {
		return nil
	}
	res, _ := benchmark.ParseRunnerOutput(logs)
	return res
}

func (r *ModelBenchmarkReconciler) uploadBenchmarkArtifacts(
	ctx context.Context,
	bench *v1alpha1.ModelBenchmark,
	hw *v1alpha1.BenchmarkHardwareSnapshot,
	perf *v1alpha1.BenchmarkPerfResult,
	lc *v1alpha1.BenchmarkLongContextResult,
	kv *v1alpha1.BenchmarkKVCacheResult,
	wl *v1alpha1.BenchmarkWorkloadResult,
	qual *v1alpha1.BenchmarkQualityResult,
	samples []artifacts.RequestSample,
	wantTelemetry bool,
) (string, string, string) {
	cfg, telemetryFormat := r.resolveS3UploadConfig(ctx, bench)
	if cfg.Endpoint == "" || cfg.Bucket == "" {
		return "", "", ""
	}

	var rawURI, reportURI, telemetryURI string
	wantReports := (bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil) || r.DefaultS3.AutoUpload
	if wantReports {
		rawURI, reportURI = uploadBenchmarkReportObjects(ctx, cfg, bench, hw, perf, lc, kv, wl, qual)
	}
	if wantTelemetry && len(samples) > 0 {
		telemetryURI = uploadBenchmarkTelemetryObject(ctx, cfg, bench, samples, telemetryFormat)
	}
	return rawURI, reportURI, telemetryURI
}

func (r *ModelBenchmarkReconciler) resolveS3UploadConfig(ctx context.Context, bench *v1alpha1.ModelBenchmark) (artifacts.S3Config, string) {
	logger := log.FromContext(ctx).WithValues("benchmark", bench.Namespace+"/"+bench.Name)
	cfg := artifacts.S3Config{
		Endpoint:           r.DefaultS3.Endpoint,
		Bucket:             r.DefaultS3.Bucket,
		Prefix:             r.DefaultS3.Prefix,
		Region:             r.DefaultS3.Region,
		InsecureSkipVerify: r.DefaultS3.InsecureSkipVerify,
	}
	secretName := r.DefaultS3.SecretName
	secretNS := r.DefaultS3.SecretNamespace
	if secretNS == "" {
		secretNS = "kubeocto-system"
	}
	telemetryFormat := r.DefaultS3.ResolvedTelemetryFormat()

	if bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil {
		up := bench.Spec.Runner.ArtifactUpload
		if up.Endpoint != "" {
			cfg.Endpoint = up.Endpoint
		}
		if up.Bucket != "" {
			cfg.Bucket = up.Bucket
		}
		if up.Prefix != "" {
			cfg.Prefix = up.Prefix
		}
		if up.Region != "" {
			cfg.Region = up.Region
		}
		if up.TelemetryFormat != "" {
			telemetryFormat = artifacts.NormalizeTelemetryFormat(up.TelemetryFormat)
		}
		if up.CredentialsSecretRef != nil && up.CredentialsSecretRef.Name != "" {
			secretName = up.CredentialsSecretRef.Name
			secretNS = bench.Namespace
		}
	}

	if secretName != "" {
		var sec corev1.Secret
		if err := r.Get(ctx, types.NamespacedName{Namespace: secretNS, Name: secretName}, &sec); err == nil {
			cfg = artifacts.ParseSecretToS3Config(sec.Data, cfg)
		} else {
			logger.Error(err, "failed to read S3/COSI credentials secret", "secret", secretNS+"/"+secretName)
		}
	}
	return cfg, telemetryFormat
}

func uploadBenchmarkReportObjects(
	ctx context.Context,
	cfg artifacts.S3Config,
	bench *v1alpha1.ModelBenchmark,
	hw *v1alpha1.BenchmarkHardwareSnapshot,
	perf *v1alpha1.BenchmarkPerfResult,
	lc *v1alpha1.BenchmarkLongContextResult,
	kv *v1alpha1.BenchmarkKVCacheResult,
	wl *v1alpha1.BenchmarkWorkloadResult,
	qual *v1alpha1.BenchmarkQualityResult,
) (string, string) {
	logger := log.FromContext(ctx).WithValues("benchmark", bench.Namespace+"/"+bench.Name)
	var rawURI, reportURI string

	payload, err := json.MarshalIndent(map[string]any{
		"benchmark": bench.Name, "namespace": bench.Namespace, "model": bench.Spec.ModelRef, "suite": bench.Spec.Suite,
		"hardware": hw, "performance": perf, "longContext": lc, "kvCache": kv, "workload": wl, "quality": qual,
	}, "", "  ")
	if err == nil {
		rawURI, err = artifacts.PutObject(ctx, cfg, fmt.Sprintf("%s/%s/results.json", bench.Namespace, bench.Name), "application/json", payload)
		if err != nil {
			logger.Error(err, "failed to upload benchmark results.json to S3", "bucket", cfg.Bucket)
			rawURI = ""
		}
	}

	reportBench := bench.DeepCopy()
	reportBench.Status.Phase = "Succeeded"
	reportBench.Status.Hardware = hw
	reportBench.Status.Performance = perf
	reportBench.Status.LongContext = lc
	reportBench.Status.KVCache = kv
	reportBench.Status.Workload = wl
	reportBench.Status.Quality = qual
	if reportBench.Status.StartedAt != nil {
		reportBench.Status.Duration = time.Since(reportBench.Status.StartedAt.Time).Round(time.Second).String()
	}
	htmlBytes := artifacts.RenderHTMLReport(reportBench)
	reportURI, err = artifacts.PutObject(ctx, cfg, fmt.Sprintf("%s/%s/report.html", bench.Namespace, bench.Name), "text/html; charset=utf-8", htmlBytes)
	if err != nil {
		logger.Error(err, "failed to upload benchmark report.html to S3", "bucket", cfg.Bucket)
		reportURI = ""
	}
	return rawURI, reportURI
}

func uploadBenchmarkTelemetryObject(ctx context.Context, cfg artifacts.S3Config, bench *v1alpha1.ModelBenchmark, samples []artifacts.RequestSample, telemetryFormat string) string {
	logger := log.FromContext(ctx).WithValues("benchmark", bench.Namespace+"/"+bench.Name)
	data, filename, mime, err := artifacts.EncodeTelemetry(samples, telemetryFormat)
	if err != nil {
		logger.Error(err, "failed to encode per-request telemetry", "format", telemetryFormat)
		return ""
	}
	uri, err := artifacts.PutObject(ctx, cfg, fmt.Sprintf("%s/%s/%s", bench.Namespace, bench.Name, filename), mime, data)
	if err != nil {
		logger.Error(err, "failed to upload per-request telemetry to S3", "bucket", cfg.Bucket, "file", filename)
		return ""
	}
	return uri
}

func (r *ModelBenchmarkReconciler) runLMEvalJob(ctx context.Context, bench *v1alpha1.ModelBenchmark, target benchmark.TargetConfig, onProgress benchmark.ProgressFunc) (*v1alpha1.BenchmarkQualityResult, error) {
	if r.KubeClient == nil {
		return nil, fmt.Errorf("kubernetes clientset unavailable for reading lm-eval Job logs")
	}

	cfg := v1alpha1.BenchmarkLMEvalSpec{}
	if bench.Spec.LMEval != nil {
		cfg = *bench.Spec.LMEval
	}
	tasks := normalizeLMEvalTasks(cfg.Tasks)
	limit := cfg.Limit
	if limit == 0 && bench.Spec.LMEval == nil {
		limit = 50
	}
	jobName := lmEvalJobName(bench.Name)
	script := buildLMEvalScript(tasks, target, cfg, limit)
	cachePVC, cacheMountPath, hfTokenRef := r.resolveLMEvalCacheAndAuth(ctx, bench, cfg)
	job := r.buildLMEvalJob(bench, jobName, cfg.Image, script, target.AuthToken, cachePVC, cacheMountPath, hfTokenRef)

	if onProgress != nil {
		onProgress(fmt.Sprintf("Creating lm-eval Job (%s)", strings.Join(tasks, ", ")), 0.1)
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create lm-eval Job: %w", err)
	}
	return r.waitForLMEvalJob(ctx, bench.Namespace, jobName, tasks, onProgress)
}

func normalizeLMEvalTasks(tasks []string) []string {
	if len(tasks) == 0 {
		tasks = []string{"gsm8k", "ifeval"}
	}
	aliasMap := map[string]string{
		"gpqa_diamond": "gpqa_diamond_cot_zeroshot",
		"bbh":          "bbh_cot_zeroshot",
		"mmlu_pro":     "mmlu_flan_cot_zeroshot",
	}
	normalized := make([]string, 0, len(tasks))
	for _, t := range tasks {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if mapped, ok := aliasMap[t]; ok {
			t = mapped
		}
		normalized = append(normalized, t)
	}
	return normalized
}

func lmEvalJobName(benchName string) string {
	jobName := "lmeval-" + strings.ReplaceAll(benchName, ".", "-")
	if len(jobName) > 63 {
		return strings.TrimRight(jobName[:63], "-")
	}
	return jobName
}

func buildLMEvalScript(tasks []string, target benchmark.TargetConfig, cfg v1alpha1.BenchmarkLMEvalSpec, limit int) string {
	chatURL := strings.TrimRight(target.BaseURL, "/") + "/v1/chat/completions"
	modelArgs := fmt.Sprintf("model=%s,base_url=%s,num_concurrent=8,max_retries=3,tokenized_requests=False", target.ModelID, chatURL)
	limitFlag := ""
	if limit > 0 {
		limitFlag = fmt.Sprintf("--limit %d", limit)
	}
	fewshotFlag := ""
	if cfg.NumFewshot != nil {
		fewshotFlag = fmt.Sprintf("--num_fewshot %d", *cfg.NumFewshot)
	}
	maxGenToks := cfg.MaxGenToks
	if maxGenToks <= 0 {
		maxGenToks = 4096
	}
	return fmt.Sprintf(`set -euo pipefail
if ! command -v lm_eval >/dev/null 2>&1; then
  if [ -d /cache/pip/wheels ] && ls /cache/pip/wheels/*.whl >/dev/null 2>&1; then
    pip install --no-cache-dir --no-index --find-links /cache/pip/wheels -q "lm-eval[api,ifeval,math]" || pip install --no-cache-dir -q "lm-eval[api,ifeval,math]"
  else
    pip install --no-cache-dir -q "lm-eval[api,ifeval,math]"
  fi
fi
mkdir -p /tmp/out
lm_eval --model local-chat-completions \
  --tasks "%s" \
  --model_args "%s" \
  --gen_kwargs "max_gen_toks=%d,until=<|endoftext|>" \
  --apply_chat_template %s %s \
  --output_path /tmp/out
RES_FILE=$(find /tmp/out -name "results_*.json" | head -n 1)
if [ -z "$RES_FILE" ]; then
  echo "No lm-eval results json produced" >&2
  exit 1
fi
echo "%s"
cat "$RES_FILE"
echo ""
echo "%s"
`, strings.Join(tasks, ","), modelArgs, maxGenToks, limitFlag, fewshotFlag, benchmark.LMEvalJSONStart, benchmark.LMEvalJSONEnd)
}

func (r *ModelBenchmarkReconciler) resolveLMEvalCacheAndAuth(ctx context.Context, bench *v1alpha1.ModelBenchmark, cfg v1alpha1.BenchmarkLMEvalSpec) (string, string, *v1alpha1.SecretKeyRef) {
	cachePVC := cfg.CachePVC
	cacheMountPath := "/cache/huggingface"
	hfTokenRef := cfg.HFTokenSecretRef
	if bench.Spec.CacheRef == nil || bench.Spec.CacheRef.Name == "" {
		return cachePVC, cacheMountPath, hfTokenRef
	}
	var mc v1alpha1.ModelCache
	if err := r.Get(ctx, types.NamespacedName{Namespace: bench.Namespace, Name: bench.Spec.CacheRef.Name}, &mc); err != nil {
		return cachePVC, cacheMountPath, hfTokenRef
	}
	switch {
	case mc.Status.PVCName != "":
		cachePVC = mc.Status.PVCName
	case mc.Spec.Storage.ExistingPVC != "":
		cachePVC = mc.Spec.Storage.ExistingPVC
	default:
		cachePVC = mc.Name
	}
	cacheMountPath = "/cache"
	injectTok := bench.Spec.CacheRef.InjectHFToken == nil || *bench.Spec.CacheRef.InjectHFToken
	if hfTokenRef == nil && injectTok && mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
		hfTokenRef = mc.Spec.HFTokenSecretRef
	}
	return cachePVC, cacheMountPath, hfTokenRef
}

func (r *ModelBenchmarkReconciler) buildLMEvalJob(bench *v1alpha1.ModelBenchmark, jobName, img, script, authToken, cachePVC, cacheMountPath string, hfTokenRef *v1alpha1.SecretKeyRef) *batchv1.Job {
	if img == "" {
		img = "python:3.11-slim"
	}
	apiKey := authToken
	if apiKey == "" {
		apiKey = "EMPTY"
	}
	envVars := []corev1.EnvVar{
		{Name: "OPENAI_API_KEY", Value: apiKey},
		{Name: "HF_HOME", Value: "/cache/huggingface"},
		{Name: "HF_DATASETS_CACHE", Value: "/cache/huggingface/datasets"},
		{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
		{Name: "PIP_CACHE_DIR", Value: "/cache/pip"},
	}
	if hfTokenRef != nil && hfTokenRef.Name != "" {
		key := hfTokenRef.Key
		if key == "" {
			key = "token"
		}
		envVars = append(envVars, corev1.EnvVar{
			Name: "HF_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: hfTokenRef.Name},
					Key:                  key,
				},
			},
		})
	}
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	if cachePVC != "" {
		volumes = append(volumes, corev1.Volume{
			Name:         "hf-cache",
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: cachePVC}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: "hf-cache", MountPath: cacheMountPath})
	}
	backoff := int32(0)
	ttl := int32(3600)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: bench.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeocto",
				"kubeocto.io/benchmark":        bench.Name,
				"kubeocto.io/job-kind":         "lm-eval",
				"kubeocto.io/owner-kind":       "ModelBenchmark",
				"kubeocto.io/owner-name":       bench.Name,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"kubeocto.io/benchmark": bench.Name, "job-name": jobName},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Volumes:       volumes,
					Containers: []corev1.Container{{
						Name: "lm-eval", Image: img, Command: []string{"bash", "-c", script},
						Env: envVars, VolumeMounts: mounts,
					}},
				},
			},
		},
	}
	_ = controllerutil.SetControllerReference(bench, job, r.Scheme)
	return job
}

func (r *ModelBenchmarkReconciler) waitForLMEvalJob(ctx context.Context, ns, jobName string, tasks []string, onProgress benchmark.ProgressFunc) (*v1alpha1.BenchmarkQualityResult, error) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	stepCount := 0
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			stepCount++
			var cur batchv1.Job
			if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: jobName}, &cur); err != nil {
				continue
			}
			if cur.Status.Succeeded > 0 {
				if onProgress != nil {
					onProgress("Parsing official lm-eval results", 0.95)
				}
				logs, err := r.readJobPodLogs(ctx, ns, jobName)
				if err != nil {
					return nil, err
				}
				return benchmark.ParseLMEvalOutput(logs)
			}
			if cur.Status.Failed > 0 {
				logs, _ := r.readJobPodLogs(ctx, ns, jobName)
				if len(logs) > 600 {
					logs = logs[len(logs)-600:]
				}
				return nil, fmt.Errorf("lm-eval Job failed: %s", strings.TrimSpace(logs))
			}
			if onProgress != nil {
				frac := math.Min(0.85, 0.15+float64(stepCount)*0.03)
				onProgress(fmt.Sprintf("Running lm-eval Job (%s)…", strings.Join(tasks, ", ")), frac)
			}
		}
	}
}

func (r *ModelBenchmarkReconciler) readJobPodLogs(ctx context.Context, ns, jobName string) (string, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"job-name": jobName}); err != nil {
		return "", err
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pods found for lm-eval Job %s", jobName)
	}
	stream, err := r.KubeClient.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	b, err := io.ReadAll(io.LimitReader(stream, 4<<20))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// restartModelPodAndWaitReady deletes the active pod(s) of a managed model Deployment
// to guarantee a full wipe of GPU HBM, CPU RAM, and Linux OS page cache (when mem-guard is used),
// then waits for the replacement pod to become Ready and pass /health.
func (r *ModelBenchmarkReconciler) restartModelPodAndWaitReady(ctx context.Context, ns, depName, baseURL, authToken string) error {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"app": depName}); err != nil {
		return fmt.Errorf("list pods for deployment %s: %w", depName, err)
	}
	oldUIDs := make(map[types.UID]struct{}, len(pods.Items))
	for i := range pods.Items {
		p := &pods.Items[i]
		oldUIDs[p.UID] = struct{}{}
		if err := r.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete pod %s: %w", p.Name, err)
		}
	}

	httpCli := &http.Client{Timeout: 5 * time.Second}
	healthURL := strings.TrimRight(baseURL, "/") + "/health"
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for restarted pod of %s: %w", depName, ctx.Err())
		case <-ticker.C:
			var cur corev1.PodList
			if err := r.List(ctx, &cur, client.InNamespace(ns), client.MatchingLabels{"app": depName}); err != nil {
				continue
			}
			if !hasReadyReplacementPod(cur.Items, oldUIDs) {
				continue
			}
			if probeHealthEndpoint(ctx, httpCli, healthURL, authToken) {
				return nil
			}
		}
	}
}

func hasReadyReplacementPod(pods []corev1.Pod, oldUIDs map[types.UID]struct{}) bool {
	for i := range pods {
		p := &pods[i]
		if _, isOld := oldUIDs[p.UID]; isOld || p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

func probeHealthEndpoint(ctx context.Context, cli *http.Client, healthURL, authToken string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return false
	}
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
