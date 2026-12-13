package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
	"github.com/kubeocto/kubeocto/internal/benchmark"
)

// ModelBenchmarkReconciler executes and persists ModelBenchmark runs.
type ModelBenchmarkReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	KubeClient kubernetes.Interface
	DefaultS3  artifacts.DefaultS3Options

	activeRuns sync.Map // key: ns/name -> context.CancelFunc
}

func (r *ModelBenchmarkReconciler) cancelActiveRun(key string) {
	if v, ok := r.activeRuns.LoadAndDelete(key); ok {
		if cancel, ok := v.(context.CancelFunc); ok && cancel != nil {
			cancel()
		}
	}
}

func (r *ModelBenchmarkReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	key := req.NamespacedName.String()

	var bench v1alpha1.ModelBenchmark
	if err := r.Get(ctx, req.NamespacedName, &bench); err != nil {
		if apierrors.IsNotFound(err) {
			r.cancelActiveRun(key)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !bench.DeletionTimestamp.IsZero() {
		r.cancelActiveRun(key)
		return ctrl.Result{}, nil
	}

	if strings.TrimSpace(bench.Spec.Schedule) != "" {
		return r.reconcileScheduledBenchmark(ctx, &bench)
	}

	if bench.Status.Phase == "Succeeded" || bench.Status.Phase == "Failed" {
		return ctrl.Result{}, nil
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	if _, already := r.activeRuns.LoadOrStore(key, baseCancel); already {
		baseCancel()
		return ctrl.Result{}, nil
	}

	// Mark Running synchronously before launching the background goroutine.
	now := metav1.Now()
	bench.Status.Phase = "Running"
	bench.Status.Progress = 2
	bench.Status.CurrentStep = "Resolving target model and hardware"
	bench.Status.StartedAt = &now
	bench.Status.Message = ""
	if err := r.Status().Update(ctx, &bench); err != nil {
		r.cancelActiveRun(key)
		return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
	}

	logger.Info("starting ModelBenchmark", "benchmark", key, "model", bench.Spec.ModelRef, "suite", bench.Spec.Suite)
	go r.executeBenchmark(req.NamespacedName, baseCtx, baseCancel)
	return ctrl.Result{}, nil
}

func (r *ModelBenchmarkReconciler) executeBenchmark(nn types.NamespacedName, baseCtx context.Context, baseCancel context.CancelFunc) {
	key := nn.String()
	defer func() {
		baseCancel()
		r.activeRuns.Delete(key)
	}()

	ctx := context.Background()
	var bench v1alpha1.ModelBenchmark
	if err := r.Get(baseCtx, nn, &bench); err != nil {
		return
	}

	timeout := 15 * time.Minute
	suiteLower := strings.ToLower(strings.TrimSpace(bench.Spec.Suite))
	if suiteLower == "lm-eval" {
		timeout = 2 * time.Hour
	} else if suiteLower == "field-report" || suiteLower == "full-qualification" || (bench.Spec.LongContext != nil && bench.Spec.LongContext.Enabled) {
		timeout = 45 * time.Minute
	}
	if bench.Spec.Timeout != "" {
		if d, err := time.ParseDuration(bench.Spec.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	runCtx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()

	fail := func(msg string) {
		var latest v1alpha1.ModelBenchmark
		if err := r.Get(ctx, nn, &latest); err != nil {
			return
		}
		done := metav1.Now()
		latest.Status.Phase = "Failed"
		latest.Status.CompletedAt = &done
		latest.Status.Message = msg
		if latest.Status.StartedAt != nil {
			latest.Status.Duration = time.Since(latest.Status.StartedAt.Time).Round(time.Second).String()
		}
		_ = r.Status().Update(ctx, &latest)
	}

	updateProgress := func(pct int, step string, hw *v1alpha1.BenchmarkHardwareSnapshot, perf *v1alpha1.BenchmarkPerfResult, qual *v1alpha1.BenchmarkQualityResult) {
		var latest v1alpha1.ModelBenchmark
		if err := r.Get(ctx, nn, &latest); err != nil {
			if apierrors.IsNotFound(err) {
				baseCancel()
			}
			return
		}
		latest.Status.Phase = "Running"
		latest.Status.Progress = pct
		latest.Status.CurrentStep = step
		if hw != nil {
			latest.Status.Hardware = hw
		}
		if perf != nil {
			latest.Status.Performance = perf
		}
		if qual != nil {
			latest.Status.Quality = qual
		}
		_ = r.Status().Update(ctx, &latest)
	}

	// 1. Resolve Model & ModelServer
	var mdl v1alpha1.Model
	if err := r.Get(runCtx, types.NamespacedName{Namespace: nn.Namespace, Name: bench.Spec.ModelRef}, &mdl); err != nil {
		fail(fmt.Sprintf("model %q not found: %v", bench.Spec.ModelRef, err))
		return
	}

	srvName := bench.Spec.ServerRef
	if srvName == "" {
		refs := mdl.Spec.ResolvedServerRefs()
		if len(refs) > 0 {
			srvName = refs[0]
		}
	}
	var srv v1alpha1.ModelServer
	if srvName != "" {
		_ = r.Get(runCtx, types.NamespacedName{Namespace: nn.Namespace, Name: srvName}, &srv)
	}

	// 2. Resolve endpoint URL
	baseURL := ""
	if srv.Spec.Type == v1alpha1.ServerTypeOmlx && srv.Spec.Omlx != nil {
		baseURL = srv.Spec.Omlx.Endpoint
	} else {
		for _, st := range mdl.Status.Servers {
			if (srvName == "" || st.Server == srvName) && st.Address != "" {
				if strings.HasPrefix(st.Address, "http://") || strings.HasPrefix(st.Address, "https://") {
					baseURL = st.Address
				} else if mdl.Spec.Port > 0 {
					baseURL = fmt.Sprintf("http://%s:%d", st.Address, mdl.Spec.Port)
				}
				break
			}
		}
		if baseURL == "" && mdl.Status.ServiceEndpoint != "" {
			baseURL = mdl.Status.ServiceEndpoint
		}
	}
	if baseURL == "" {
		fail("unable to resolve HTTP endpoint for model (ensure model is Ready)")
		return
	}

	// 3. Auto-reuse auth token (spec.authSecretRef -> Model.smokeTest -> ModelServer.omlx)
	var authToken string
	authSource := "None (open endpoint)"
	var authRef *v1alpha1.SecretKeyRef
	switch {
	case bench.Spec.AuthSecretRef != nil:
		authRef = bench.Spec.AuthSecretRef
		authSource = fmt.Sprintf("ModelBenchmark (%s)", authRef.Name)
	case mdl.Spec.SmokeTest != nil && mdl.Spec.SmokeTest.AuthSecretRef != nil:
		authRef = mdl.Spec.SmokeTest.AuthSecretRef
		authSource = fmt.Sprintf("Model/smokeTest (%s)", authRef.Name)
	case srv.Spec.Omlx != nil && srv.Spec.Omlx.AuthSecretRef != nil:
		authRef = srv.Spec.Omlx.AuthSecretRef
		authSource = fmt.Sprintf("ModelServer/%s (%s)", srv.Name, authRef.Name)
	}
	if authRef != nil {
		var sec corev1.Secret
		if err := r.Get(runCtx, types.NamespacedName{Namespace: nn.Namespace, Name: authRef.Name}, &sec); err == nil {
			authToken = strings.TrimSpace(string(sec.Data[authRef.Key]))
		}
	}

	// 4. Hardware snapshot
	memGiB := parseMemoryGiB(mdl.Status.Size)
	hwLabel := r.detectHardwareLabel(runCtx, &srv, &mdl)
	hw := &v1alpha1.BenchmarkHardwareSnapshot{
		Server:        srvName,
		ServerType:    string(srv.Spec.Type),
		Engine:        mdl.Spec.Engine,
		ModelID:       mdl.Spec.ModelID,
		HardwareLabel: hwLabel,
		MemoryGiB:     memGiB,
		Endpoint:      baseURL,
		AuthSource:    authSource,
		ConfigLabel:   detectModelConfigLabel(&mdl),
		ModelSpecHash: mdl.Status.ObservedSpecHash,
	}
	updateProgress(5, "Starting benchmark suite", hw, nil, nil)

	suite := strings.ToLower(strings.TrimSpace(bench.Spec.Suite))
	if suite == "" {
		suite = "standard"
	}

	isLMEval := suite == "lm-eval"
	isField := suite == "field-report" || suite == "full-qualification"
	runKVCache := suite == "kv-cache" || (bench.Spec.KVCache != nil && bench.Spec.KVCache.Enabled)
	runWorkload := suite == "workload" || (bench.Spec.Workload != nil && strings.TrimSpace(bench.Spec.Workload.Profile) != "")
	isCustomRunner := suite == "custom-runner" || (bench.Spec.Runner != nil && strings.TrimSpace(bench.Spec.Runner.Image) != "")
	runPerf := suite == "standard" || suite == "deep" || suite == "perf" || suite == "quick" || isField
	if isLMEval && (bench.Spec.LMEval == nil || bench.Spec.LMEval.IncludePerf == nil || *bench.Spec.LMEval.IncludePerf) {
		runPerf = true
	}
	runLongCtx := (bench.Spec.LongContext != nil && bench.Spec.LongContext.Enabled) || (isField && bench.Spec.LongContext == nil)
	runQual := suite == "standard" || suite == "deep" || suite == "quality" || suite == "quick" || suite == "full-qualification"

	target := benchmark.TargetConfig{
		BaseURL:   baseURL,
		ModelID:   mdl.Spec.ModelID,
		AuthToken: authToken,
		MemoryGiB: memGiB,
	}

	// Attach per-request telemetry collector when S3/COSI telemetry offload is enabled (default or per-benchmark).
	wantTelemetry := r.DefaultS3.Enabled() && r.DefaultS3.SaveTelemetry
	if bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil && bench.Spec.Runner.ArtifactUpload.SaveTelemetry != nil {
		wantTelemetry = *bench.Spec.Runner.ArtifactUpload.SaveTelemetry
	}
	var sampleCollector *benchmark.SampleCollector
	if wantTelemetry {
		serverName, engineName := "", ""
		if hw != nil {
			serverName = hw.Server
			engineName = hw.Engine
		}
		sampleCollector = benchmark.NewSampleCollector(artifacts.RequestSample{
			Benchmark: bench.Name,
			Namespace: bench.Namespace,
			Model:     bench.Spec.ModelRef,
			Server:    serverName,
			Engine:    engineName,
			Suite:     suite,
		})
		runCtx = benchmark.WithSampleCollector(runCtx, sampleCollector)
	}

	var perfRes *v1alpha1.BenchmarkPerfResult
	var longCtxRes *v1alpha1.BenchmarkLongContextResult
	var qualRes *v1alpha1.BenchmarkQualityResult

	// 5. Execute Performance Sweep
	if runPerf {
		perfSpec := bench.Spec.Performance
		if suite == "quick" && perfSpec == nil {
			perfSpec = &v1alpha1.BenchmarkPerfSpec{
				Concurrency:      []int{1, 4},
				PromptTokens:     256,
				OutputTokens:     128,
				RequestsPerLevel: 2,
				WarmupRequests:   1,
			}
		} else if isField {
			if perfSpec == nil {
				perfSpec = &v1alpha1.BenchmarkPerfSpec{
					Concurrency:        []int{1, 4, 8},
					PromptTokens:       512,
					OutputTokens:       256,
					RequestsPerLevel:   8,
					WarmupRequests:     1,
					DomainSplitC1:      true,
					IncludeReasoningC1: true,
				}
			} else if !perfSpec.DomainSplitC1 {
				cp := *perfSpec.DeepCopy()
				cp.DomainSplitC1 = true
				perfSpec = &cp
			}
		}
		maxPct := 45
		if !runQual && !isLMEval && !runLongCtx {
			maxPct = 95
		} else if runLongCtx && !runQual && !isLMEval {
			maxPct = 60
		}
		var err error
		perfRes, err = benchmark.RunPerf(runCtx, target, perfSpec, func(step string, frac float64) {
			pct := 5 + int(frac*float64(maxPct-5))
			updateProgress(pct, step, hw, nil, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("performance benchmark failed: %v", err))
			return
		}
		updateProgress(maxPct, "Performance sweep complete", hw, perfRes, nil)
	}

	// 5b. Execute Long-Context Cold-Prefill & Multi-Key Retrieval
	if runLongCtx {
		lcSpec, clamped := resolveLongContextSpec(bench.Spec.LongContext, &mdl)
		if clamped {
			log.FromContext(runCtx).Info("clamped longContext.targetTokens to model --max-model-len",
				"benchmark", nn.String(),
				"model", mdl.Name,
				"requestedTokens", bench.Spec.LongContext.TargetTokens,
				"clampedTokens", lcSpec.TargetTokens,
				"maxModelLen", detectModelMaxModelLen(&mdl),
			)
		}
		basePct := 5
		if runPerf {
			basePct = 45
		}
		endPct := 95
		if runQual || isLMEval {
			endPct = 65
		}
		var err error
		longCtxRes, err = benchmark.RunLongContext(runCtx, target, lcSpec, func(step string, frac float64) {
			pct := basePct + int(frac*float64(endPct-basePct))
			updateProgress(pct, step, hw, perfRes, nil)
		})
		if err != nil {
			// Record error inside LongContext result without discarding completed Perf results.
			if longCtxRes == nil {
				longCtxRes = &v1alpha1.BenchmarkLongContextResult{Error: err.Error()}
			}
		}
	}

	// 6a. Execute Built-in Deterministic Quality Evaluation
	if runQual {
		var qualSpec v1alpha1.BenchmarkQualitySpec
		if bench.Spec.Quality != nil {
			qualSpec = *bench.Spec.Quality.DeepCopy()
		}
		if qualSpec.Depth == "" {
			switch suite {
			case "quick":
				qualSpec.Depth = "quick"
			case "deep", "full-qualification":
				qualSpec.Depth = "deep"
			default:
				qualSpec.Depth = "standard"
			}
		}
		basePct := 5
		if runPerf {
			basePct = 45
		}
		var err error
		qualRes, err = benchmark.RunQuality(runCtx, target, &qualSpec, func(step string, frac float64) {
			pct := basePct + int(frac*float64(95-basePct))
			updateProgress(pct, step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("quality evaluation failed: %v", err))
			return
		}
	}

	// 6b. Execute Official EleutherAI lm-evaluation-harness Kubernetes Job
	if isLMEval {
		basePct := 5
		if runPerf {
			basePct = 45
		}
		var err error
		qualRes, err = r.runLMEvalJob(runCtx, &bench, target, func(step string, frac float64) {
			pct := basePct + int(frac*float64(95-basePct))
			updateProgress(pct, step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("lm-eval job failed: %v", err))
			return
		}
	}

	// 6c. KV-Cache Tier Benchmark (v0.3.4+, with optional pod-restart eviction & /metrics source verification)
	var kvCacheRes *v1alpha1.BenchmarkKVCacheResult
	if runKVCache && !isCustomRunner {
		var evictFn benchmark.KVCacheEvictFunc
		if srv.Spec.Type == v1alpha1.ServerTypeKubernetes {
			depName := ""
			for _, st := range mdl.Status.Servers {
				if (srvName == "" || st.Server == srvName) && st.DeploymentName != "" {
					depName = st.DeploymentName
					break
				}
			}
			if depName == "" && srvName != "" {
				depName = deploymentNameFor(&mdl, srvName)
			}
			if depName != "" {
				evictFn = func(evCtx context.Context) error {
					return r.restartModelPodAndWaitReady(evCtx, nn.Namespace, depName, target.BaseURL, target.AuthToken)
				}
			}
		}
		var err error
		kvCacheRes, err = benchmark.RunKVCacheWithEvict(runCtx, target, bench.Spec.KVCache, evictFn, func(step string, frac float64) {
			updateProgress(10+int(frac*80), step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("kv-cache benchmark failed: %v", err))
			return
		}
	}

	// 6d. Realistic Workload Simulation & SLO Goodput (v0.3.4)
	var workloadRes *v1alpha1.BenchmarkWorkloadResult
	if runWorkload && !isCustomRunner {
		var customPrompts []string
		if bench.Spec.Workload != nil && strings.TrimSpace(bench.Spec.Workload.CustomDatasetConfigMap) != "" {
			var cm corev1.ConfigMap
			if err := r.Get(runCtx, types.NamespacedName{Namespace: nn.Namespace, Name: strings.TrimSpace(bench.Spec.Workload.CustomDatasetConfigMap)}, &cm); err == nil {
				if raw := cm.Data["prompts.jsonl"]; raw != "" {
					customPrompts = benchmark.ParseCustomJSONLPrompts(raw)
				}
			}
		}
		var err error
		workloadRes, err = benchmark.RunWorkload(runCtx, target, bench.Spec.Workload, customPrompts, func(step string, frac float64) {
			updateProgress(10+int(frac*80), step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("workload benchmark failed: %v", err))
			return
		}
	}

	// 6e. Pluggable External Benchmark Runner Job (v0.3.4)
	var artifactsStatus *v1alpha1.BenchmarkArtifactsStatus
	if isCustomRunner {
		runnerRes, err := r.runPluggableRunnerJob(runCtx, &bench, target, func(step string, frac float64) {
			updateProgress(10+int(frac*85), step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("pluggable runner job failed: %v", err))
			return
		}
		if runnerRes != nil {
			if runnerRes.Performance != nil {
				perfRes = runnerRes.Performance
			}
			if runnerRes.KVCache != nil {
				kvCacheRes = runnerRes.KVCache
			}
			if runnerRes.Workload != nil {
				workloadRes = runnerRes.Workload
			}
			if runnerRes.Quality != nil {
				qualRes = runnerRes.Quality
			}
			if runnerRes.Artifacts != nil {
				artifactsStatus = runnerRes.Artifacts
			}
		}
	}

	// 6f. Optional S3 / COSI Artifact Offload (v0.3.4 / v0.3.5 / v0.3.6 per-request telemetry)
	wantUpload := (bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil) || (r.DefaultS3.Enabled() && (r.DefaultS3.AutoUpload || r.DefaultS3.SaveTelemetry))
	if wantUpload {
		var samples []artifacts.RequestSample
		if sampleCollector != nil {
			samples = sampleCollector.Samples()
		}
		rawURI, reportURI, telemetryURI := r.uploadBenchmarkArtifacts(runCtx, &bench, hw, perfRes, longCtxRes, kvCacheRes, workloadRes, qualRes, samples, wantTelemetry)
		if rawURI != "" || reportURI != "" || telemetryURI != "" {
			if artifactsStatus == nil {
				artifactsStatus = &v1alpha1.BenchmarkArtifactsStatus{}
			}
			if rawURI != "" {
				artifactsStatus.RawResultsURI = rawURI
			}
			if reportURI != "" {
				artifactsStatus.ReportURI = reportURI
			}
			if telemetryURI != "" {
				artifactsStatus.TelemetryURI = telemetryURI
			}
		}
	}

	// 7. Persist Succeeded status
	var latest v1alpha1.ModelBenchmark
	if err := r.Get(ctx, nn, &latest); err != nil {
		return
	}
	done := metav1.Now()
	latest.Status.Phase = "Succeeded"
	latest.Status.Progress = 100
	latest.Status.CurrentStep = "Completed"
	latest.Status.Hardware = hw
	latest.Status.Performance = perfRes
	latest.Status.LongContext = longCtxRes
	latest.Status.KVCache = kvCacheRes
	latest.Status.Workload = workloadRes
	latest.Status.Artifacts = artifactsStatus
	latest.Status.Quality = qualRes
	latest.Status.CompletedAt = &done
	if latest.Status.StartedAt != nil {
		latest.Status.Duration = time.Since(latest.Status.StartedAt.Time).Round(time.Second).String()
	}
	latest.Status.Message = "benchmark completed successfully"
	_ = r.Status().Update(ctx, &latest)
}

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
				if r.KubeClient == nil {
					return nil, nil
				}
				var pods corev1.PodList
				_ = r.List(ctx, &pods, client.InNamespace(job.Namespace), client.MatchingLabels{"job-name": job.Name})
				if len(pods.Items) == 0 {
					return nil, nil
				}
				stream, err := r.KubeClient.CoreV1().Pods(job.Namespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{}).Stream(ctx)
				if err != nil {
					return nil, nil
				}
				defer stream.Close()
				raw, _ := io.ReadAll(io.LimitReader(stream, 4<<20))
				res, _ := benchmark.ParseRunnerOutput(string(raw))
				return res, nil
			}
			if cur.Status.Failed > 0 {
				return nil, fmt.Errorf("runner job %s failed", job.Name)
			}
		}
	}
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

	if cfg.Endpoint == "" || cfg.Bucket == "" {
		return "", "", ""
	}

	var rawURI, reportURI, telemetryURI string
	wantReports := (bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil) || r.DefaultS3.AutoUpload
	if wantReports {
		payload, err := json.MarshalIndent(map[string]any{
			"benchmark":   bench.Name,
			"namespace":   bench.Namespace,
			"model":       bench.Spec.ModelRef,
			"suite":       bench.Spec.Suite,
			"hardware":    hw,
			"performance": perf,
			"longContext": lc,
			"kvCache":     kv,
			"workload":    wl,
			"quality":     qual,
		}, "", "  ")
		if err == nil {
			rawURI, err = artifacts.PutObject(ctx, cfg, fmt.Sprintf("%s/%s/results.json", bench.Namespace, bench.Name), "application/json", payload)
			if err != nil {
				logger.Error(err, "failed to upload benchmark results.json to S3", "bucket", cfg.Bucket)
				rawURI = ""
			}
		}

		// Render and upload self-contained HTML report alongside results.json.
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
	}

	// Upload per-request telemetry (Parquet by default, or JSONL) when enabled and samples were captured.
	if wantTelemetry && len(samples) > 0 {
		data, filename, mime, err := artifacts.EncodeTelemetry(samples, telemetryFormat)
		if err != nil {
			logger.Error(err, "failed to encode per-request telemetry", "format", telemetryFormat)
		} else {
			telemetryURI, err = artifacts.PutObject(ctx, cfg, fmt.Sprintf("%s/%s/%s", bench.Namespace, bench.Name, filename), mime, data)
			if err != nil {
				logger.Error(err, "failed to upload per-request telemetry to S3", "bucket", cfg.Bucket, "file", filename)
				telemetryURI = ""
			}
		}
	}
	return rawURI, reportURI, telemetryURI
}

func detectModelConfigLabel(mdl *v1alpha1.Model) string {
	if mdl == nil {
		return ""
	}
	var parts []string
	if mdl.Spec.Kubernetes != nil && len(mdl.Spec.Kubernetes.Template.Spec.Containers) > 0 {
		args := mdl.Spec.Kubernetes.Template.Spec.Containers[0].Args
		for i, a := range args {
			if a == "--speculative-config" && i+1 < len(args) {
				var sc map[string]any
				if json.Unmarshal([]byte(args[i+1]), &sc) == nil {
					method := strings.ToUpper(fmt.Sprint(sc["method"]))
					if n, ok := sc["num_speculative_tokens"].(float64); ok && n > 0 {
						parts = append(parts, fmt.Sprintf("%s-%d", method, int(n)))
					} else if method != "" && method != "<NIL>" {
						parts = append(parts, method)
					}
				}
			}
		}
	}
	if maxLen := detectModelMaxModelLen(mdl); maxLen >= 1024 {
		parts = append(parts, fmt.Sprintf("%dK", maxLen/1024))
	}
	repo := strings.ToUpper(v1alpha1.DetectHFRepo(mdl) + " " + mdl.Spec.ModelID)
	switch {
	case strings.Contains(repo, "NVFP4"):
		parts = append(parts, "NVFP4")
	case strings.Contains(repo, "FP8"):
		parts = append(parts, "FP8")
	case strings.Contains(repo, "4BIT") || strings.Contains(repo, "W4A16"):
		parts = append(parts, "4-bit")
	}
	return strings.Join(parts, " · ")
}

// detectModelMaxModelLen parses --max-model-len from the model's container Command/Args.
// Returns 0 if not explicitly configured.
func detectModelMaxModelLen(mdl *v1alpha1.Model) int {
	if mdl == nil || mdl.Spec.Kubernetes == nil || len(mdl.Spec.Kubernetes.Template.Spec.Containers) == 0 {
		return 0
	}
	c := mdl.Spec.Kubernetes.Template.Spec.Containers[0]
	for _, list := range [][]string{c.Command, c.Args} {
		for i, a := range list {
			if a == "--max-model-len" && i+1 < len(list) {
				if n, err := strconv.Atoi(strings.TrimSpace(list[i+1])); err == nil && n > 0 {
					return n
				}
			} else if strings.HasPrefix(a, "--max-model-len=") {
				val := strings.TrimSpace(strings.TrimPrefix(a, "--max-model-len="))
				if n, err := strconv.Atoi(val); err == nil && n > 0 {
					return n
				}
			}
		}
	}
	return 0
}

// safeLongContextLimit computes the maximum safe input prompt length given a model's
// --max-model-len and reserved output tokens, leaving headroom for output & tokenizer variance.
func safeLongContextLimit(maxModelLen, reservedOutputTokens int) int {
	if maxModelLen <= 0 {
		return 0
	}
	reserved := reservedOutputTokens
	if reserved <= 0 {
		reserved = 512
	}
	headroom := 4096
	if reserved+2048 > headroom {
		headroom = reserved + 2048
	}
	if maxModelLen > headroom*2 {
		return maxModelLen - headroom
	}
	if maxModelLen > reserved+1024 {
		return maxModelLen - reserved - 1024
	}
	if maxModelLen > 1024 {
		return maxModelLen / 2
	}
	return maxModelLen
}

func detectModelMaxContext(mdl *v1alpha1.Model) int {
	if maxLen := detectModelMaxModelLen(mdl); maxLen >= 4096 {
		return safeLongContextLimit(maxLen, 0)
	}
	return 65536
}

// resolveLongContextSpec returns a copy of the BenchmarkLongContextSpec with TargetTokens
// defaulted from or clamped to the target Model's --max-model-len (minus output/tokenizer headroom).
// The boolean return is true if an explicitly requested TargetTokens was clamped down.
func resolveLongContextSpec(spec *v1alpha1.BenchmarkLongContextSpec, mdl *v1alpha1.Model) (*v1alpha1.BenchmarkLongContextSpec, bool) {
	if spec == nil {
		return &v1alpha1.BenchmarkLongContextSpec{
			Enabled:      true,
			TargetTokens: detectModelMaxContext(mdl),
			NumKeys:      3,
		}, false
	}
	cp := *spec
	maxLen := detectModelMaxModelLen(mdl)
	limit := safeLongContextLimit(maxLen, cp.ReservedOutputTokens)
	if cp.TargetTokens <= 0 {
		if limit > 0 {
			cp.TargetTokens = limit
		} else {
			cp.TargetTokens = 65536
		}
		return &cp, false
	}
	if limit > 0 && cp.TargetTokens > limit {
		cp.TargetTokens = limit
		return &cp, true
	}
	return &cp, false
}

func (r *ModelBenchmarkReconciler) detectHardwareLabel(ctx context.Context, srv *v1alpha1.ModelServer, mdl *v1alpha1.Model) string {
	if srv.Spec.Type == v1alpha1.ServerTypeOmlx {
		if srv.Status.Memory != "" {
			return fmt.Sprintf("Apple Silicon · %s", srv.Status.Memory)
		}
		return "Apple Silicon (oMLX)"
	}
	if srv.Spec.Kubernetes != nil && srv.Spec.Kubernetes.NodeName != "" {
		var node corev1.Node
		if err := r.Get(ctx, types.NamespacedName{Name: srv.Spec.Kubernetes.NodeName}, &node); err == nil {
			arch := node.Status.NodeInfo.Architecture
			memGiB := 0.0
			if q, ok := node.Status.Capacity[corev1.ResourceMemory]; ok {
				memGiB = math.Round(float64(q.Value()) / (1024 * 1024 * 1024))
			}
			if memGiB > 0 {
				return fmt.Sprintf("Kubernetes GPU (%s · %.0f GiB)", arch, memGiB)
			}
			return fmt.Sprintf("Kubernetes GPU (%s)", arch)
		}
	}
	if mdl.Spec.Engine != "" {
		return fmt.Sprintf("Kubernetes (%s)", mdl.Spec.Engine)
	}
	return "Kubernetes GPU"
}

var memNumRe = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*(GiB|GB|MiB|MB)`)

func parseMemoryGiB(sizeStr string) float64 {
	m := memNumRe.FindStringSubmatch(sizeStr)
	if len(m) < 3 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	if strings.HasPrefix(m[2], "M") {
		return math.Round((v/1024.0)*100) / 100
	}
	return math.Round(v*10) / 10
}

func (r *ModelBenchmarkReconciler) runLMEvalJob(ctx context.Context, bench *v1alpha1.ModelBenchmark, target benchmark.TargetConfig, onProgress benchmark.ProgressFunc) (*v1alpha1.BenchmarkQualityResult, error) {
	if r.KubeClient == nil {
		return nil, fmt.Errorf("kubernetes clientset unavailable for reading lm-eval Job logs")
	}

	cfg := v1alpha1.BenchmarkLMEvalSpec{}
	if bench.Spec.LMEval != nil {
		cfg = *bench.Spec.LMEval
	}
	tasks := cfg.Tasks
	if len(tasks) == 0 {
		tasks = []string{"gsm8k", "ifeval"}
	}
	// Map common short names to lm-eval's exact generative task IDs for local-chat-completions.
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
	tasks = normalized
	limit := cfg.Limit
	if limit == 0 && bench.Spec.LMEval == nil {
		limit = 50
	}
	img := cfg.Image
	if img == "" {
		img = "python:3.11-slim"
	}

	jobName := "lmeval-" + strings.ReplaceAll(bench.Name, ".", "-")
	if len(jobName) > 63 {
		jobName = strings.TrimRight(jobName[:63], "-")
	}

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

	script := fmt.Sprintf(`set -euo pipefail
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

	apiKey := target.AuthToken
	if apiKey == "" {
		apiKey = "EMPTY"
	}
	cachePVC := cfg.CachePVC
	cacheMountPath := "/cache/huggingface"
	hfTokenRef := cfg.HFTokenSecretRef
	if bench.Spec.CacheRef != nil && bench.Spec.CacheRef.Name != "" {
		var mc v1alpha1.ModelCache
		if err := r.Get(ctx, types.NamespacedName{Namespace: bench.Namespace, Name: bench.Spec.CacheRef.Name}, &mc); err == nil {
			if mc.Status.PVCName != "" {
				cachePVC = mc.Status.PVCName
			} else if mc.Spec.Storage.ExistingPVC != "" {
				cachePVC = mc.Spec.Storage.ExistingPVC
			} else {
				cachePVC = mc.Name
			}
			cacheMountPath = "/cache"
			injectTok := bench.Spec.CacheRef.InjectHFToken == nil || *bench.Spec.CacheRef.InjectHFToken
			if hfTokenRef == nil && injectTok && mc.Spec.HFTokenSecretRef != nil && mc.Spec.HFTokenSecretRef.Name != "" {
				hfTokenRef = mc.Spec.HFTokenSecretRef
			}
		}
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
						Name:         "lm-eval",
						Image:        img,
						Command:      []string{"bash", "-c", script},
						Env:          envVars,
						VolumeMounts: mounts,
					}},
				},
			},
		},
	}
	_ = controllerutil.SetControllerReference(bench, job, r.Scheme)

	if onProgress != nil {
		onProgress(fmt.Sprintf("Creating lm-eval Job (%s)", strings.Join(tasks, ", ")), 0.1)
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create lm-eval Job: %w", err)
	}

	// Poll Job until Succeeded or Failed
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
			if err := r.Get(ctx, types.NamespacedName{Namespace: bench.Namespace, Name: jobName}, &cur); err != nil {
				continue
			}
			if cur.Status.Succeeded > 0 {
				if onProgress != nil {
					onProgress("Parsing official lm-eval results", 0.95)
				}
				logs, err := r.readJobPodLogs(ctx, bench.Namespace, jobName)
				if err != nil {
					return nil, err
				}
				return benchmark.ParseLMEvalOutput(logs)
			}
			if cur.Status.Failed > 0 {
				logs, _ := r.readJobPodLogs(ctx, bench.Namespace, jobName)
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
			newReady := false
			for i := range cur.Items {
				p := &cur.Items[i]
				if _, isOld := oldUIDs[p.UID]; isOld {
					continue
				}
				if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
					continue
				}
				for _, c := range p.Status.Conditions {
					if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
						newReady = true
						break
					}
				}
				if newReady {
					break
				}
			}
			if !newReady {
				continue
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
			if err != nil {
				continue
			}
			if authToken != "" {
				req.Header.Set("Authorization", "Bearer "+authToken)
			}
			resp, err := httpCli.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
			}
		}
	}
}

func (r *ModelBenchmarkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelBenchmark{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
