package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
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

type benchmarkSuitePlan struct {
	suite          string
	isLMEval       bool
	isField        bool
	runKVCache     bool
	runWorkload    bool
	isCustomRunner bool
	runPerf        bool
	runLongCtx     bool
	runQual        bool
}

type benchmarkResolvedTarget struct {
	mdl     v1alpha1.Model
	srv     v1alpha1.ModelServer
	srvName string
	hw      *v1alpha1.BenchmarkHardwareSnapshot
	target  benchmark.TargetConfig
}

type benchmarkResults struct {
	perf      *v1alpha1.BenchmarkPerfResult
	longCtx   *v1alpha1.BenchmarkLongContextResult
	kvCache   *v1alpha1.BenchmarkKVCacheResult
	workload  *v1alpha1.BenchmarkWorkloadResult
	qual      *v1alpha1.BenchmarkQualityResult
	artifacts *v1alpha1.BenchmarkArtifactsStatus
}

type progressUpdater func(pct int, step string, hw *v1alpha1.BenchmarkHardwareSnapshot, perf *v1alpha1.BenchmarkPerfResult, qual *v1alpha1.BenchmarkQualityResult)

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

	runCtx, cancel := context.WithTimeout(baseCtx, resolveBenchmarkTimeout(&bench))
	defer cancel()

	updateProgress := func(pct int, step string, hw *v1alpha1.BenchmarkHardwareSnapshot, perf *v1alpha1.BenchmarkPerfResult, qual *v1alpha1.BenchmarkQualityResult) {
		r.updateBenchmarkProgress(ctx, nn, baseCancel, pct, step, hw, perf, qual)
	}

	resolved, err := r.resolveBenchmarkTarget(runCtx, nn, &bench)
	if err != nil {
		r.failBenchmark(ctx, nn, err.Error())
		return
	}
	updateProgress(5, "Starting benchmark suite", resolved.hw, nil, nil)

	plan := buildBenchmarkSuitePlan(&bench)
	runCtx, sampleCollector, wantTelemetry := r.attachTelemetryCollector(runCtx, &bench, resolved.hw, plan.suite)

	var res benchmarkResults
	if err := r.runBenchmarkStages(runCtx, nn, &bench, resolved, plan, &res, updateProgress); err != nil {
		r.failBenchmark(ctx, nn, err.Error())
		return
	}

	r.maybeOffloadBenchmarkArtifacts(runCtx, &bench, resolved.hw, &res, sampleCollector, wantTelemetry)
	r.persistBenchmarkSuccess(ctx, nn, resolved.hw, &res)
}

func resolveBenchmarkTimeout(bench *v1alpha1.ModelBenchmark) time.Duration {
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
	return timeout
}

func (r *ModelBenchmarkReconciler) failBenchmark(ctx context.Context, nn types.NamespacedName, msg string) {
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

func (r *ModelBenchmarkReconciler) updateBenchmarkProgress(ctx context.Context, nn types.NamespacedName, baseCancel context.CancelFunc, pct int, step string, hw *v1alpha1.BenchmarkHardwareSnapshot, perf *v1alpha1.BenchmarkPerfResult, qual *v1alpha1.BenchmarkQualityResult) {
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

func (r *ModelBenchmarkReconciler) persistBenchmarkSuccess(ctx context.Context, nn types.NamespacedName, hw *v1alpha1.BenchmarkHardwareSnapshot, res *benchmarkResults) {
	var latest v1alpha1.ModelBenchmark
	if err := r.Get(ctx, nn, &latest); err != nil {
		return
	}
	done := metav1.Now()
	latest.Status.Phase = "Succeeded"
	latest.Status.Progress = 100
	latest.Status.CurrentStep = "Completed"
	latest.Status.Hardware = hw
	latest.Status.Performance = res.perf
	latest.Status.LongContext = res.longCtx
	latest.Status.KVCache = res.kvCache
	latest.Status.Workload = res.workload
	latest.Status.Artifacts = res.artifacts
	latest.Status.Quality = res.qual
	latest.Status.CompletedAt = &done
	if latest.Status.StartedAt != nil {
		latest.Status.Duration = time.Since(latest.Status.StartedAt.Time).Round(time.Second).String()
	}
	latest.Status.Message = "benchmark completed successfully"
	_ = r.Status().Update(ctx, &latest)
}

func (r *ModelBenchmarkReconciler) resolveBenchmarkTarget(ctx context.Context, nn types.NamespacedName, bench *v1alpha1.ModelBenchmark) (*benchmarkResolvedTarget, error) {
	var mdl v1alpha1.Model
	if err := r.Get(ctx, types.NamespacedName{Namespace: nn.Namespace, Name: bench.Spec.ModelRef}, &mdl); err != nil {
		return nil, fmt.Errorf("model %q not found: %w", bench.Spec.ModelRef, err)
	}

	srvName := bench.Spec.ServerRef
	if srvName == "" {
		if refs := mdl.Spec.ResolvedServerRefs(); len(refs) > 0 {
			srvName = refs[0]
		}
	}
	var srv v1alpha1.ModelServer
	if srvName != "" {
		_ = r.Get(ctx, types.NamespacedName{Namespace: nn.Namespace, Name: srvName}, &srv)
	}

	baseURL := resolveBenchmarkEndpoint(&mdl, &srv, srvName)
	if baseURL == "" {
		return nil, fmt.Errorf("unable to resolve HTTP endpoint for model (ensure model is Ready)")
	}

	authToken, authSource := r.resolveBenchmarkAuth(ctx, nn.Namespace, bench, &mdl, &srv)
	memGiB := parseMemoryGiB(mdl.Status.Size)
	hw := &v1alpha1.BenchmarkHardwareSnapshot{
		Server:        srvName,
		ServerType:    string(srv.Spec.Type),
		Engine:        mdl.Spec.Engine,
		ModelID:       mdl.Spec.ModelID,
		HardwareLabel: r.detectHardwareLabel(ctx, &srv, &mdl),
		MemoryGiB:     memGiB,
		Endpoint:      baseURL,
		AuthSource:    authSource,
		ConfigLabel:   detectModelConfigLabel(&mdl),
		ModelSpecHash: mdl.Status.ObservedSpecHash,
	}

	return &benchmarkResolvedTarget{
		mdl:     mdl,
		srv:     srv,
		srvName: srvName,
		hw:      hw,
		target: benchmark.TargetConfig{
			BaseURL:   baseURL,
			ModelID:   mdl.Spec.ModelID,
			AuthToken: authToken,
			MemoryGiB: memGiB,
		},
	}, nil
}

func resolveBenchmarkEndpoint(mdl *v1alpha1.Model, srv *v1alpha1.ModelServer, srvName string) string {
	if srv.Spec.Type == v1alpha1.ServerTypeOmlx && srv.Spec.Omlx != nil {
		return srv.Spec.Omlx.Endpoint
	}
	if srv.Spec.Type == v1alpha1.ServerTypeTensorFold && srv.Spec.TensorFold != nil {
		return srv.Spec.TensorFold.Endpoint
	}
	for _, st := range mdl.Status.Servers {
		if (srvName == "" || st.Server == srvName) && st.Address != "" {
			if strings.HasPrefix(st.Address, "http://") || strings.HasPrefix(st.Address, "https://") {
				return st.Address
			}
			if mdl.Spec.Port > 0 {
				return fmt.Sprintf("http://%s:%d", st.Address, mdl.Spec.Port)
			}
			break
		}
	}
	return mdl.Status.ServiceEndpoint
}

func (r *ModelBenchmarkReconciler) resolveBenchmarkAuth(ctx context.Context, ns string, bench *v1alpha1.ModelBenchmark, mdl *v1alpha1.Model, srv *v1alpha1.ModelServer) (string, string) {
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
	case srv.Spec.TensorFold != nil && srv.Spec.TensorFold.AuthSecretRef != nil:
		authRef = srv.Spec.TensorFold.AuthSecretRef
		authSource = fmt.Sprintf("ModelServer/%s (%s)", srv.Name, authRef.Name)
	}
	if authRef == nil {
		return "", authSource
	}
	var sec corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: authRef.Name}, &sec); err != nil {
		return "", authSource
	}
	return strings.TrimSpace(string(sec.Data[authRef.Key])), authSource
}

func buildBenchmarkSuitePlan(bench *v1alpha1.ModelBenchmark) benchmarkSuitePlan {
	suite := strings.ToLower(strings.TrimSpace(bench.Spec.Suite))
	if suite == "" {
		suite = "standard"
	}
	isLMEval := suite == "lm-eval"
	isField := suite == "field-report" || suite == "full-qualification"
	runPerf := suite == "standard" || suite == "deep" || suite == "perf" || suite == "quick" || isField
	if isLMEval && (bench.Spec.LMEval == nil || bench.Spec.LMEval.IncludePerf == nil || *bench.Spec.LMEval.IncludePerf) {
		runPerf = true
	}
	return benchmarkSuitePlan{
		suite:          suite,
		isLMEval:       isLMEval,
		isField:        isField,
		runKVCache:     suite == "kv-cache" || (bench.Spec.KVCache != nil && bench.Spec.KVCache.Enabled),
		runWorkload:    suite == "workload" || (bench.Spec.Workload != nil && strings.TrimSpace(bench.Spec.Workload.Profile) != ""),
		isCustomRunner: suite == "custom-runner" || (bench.Spec.Runner != nil && strings.TrimSpace(bench.Spec.Runner.Image) != ""),
		runPerf:        runPerf,
		runLongCtx:     (bench.Spec.LongContext != nil && bench.Spec.LongContext.Enabled) || (isField && bench.Spec.LongContext == nil),
		runQual:        suite == "standard" || suite == "deep" || suite == "quality" || suite == "quick" || suite == "full-qualification",
	}
}

func (r *ModelBenchmarkReconciler) attachTelemetryCollector(ctx context.Context, bench *v1alpha1.ModelBenchmark, hw *v1alpha1.BenchmarkHardwareSnapshot, suite string) (context.Context, *benchmark.SampleCollector, bool) {
	wantTelemetry := r.DefaultS3.Enabled() && r.DefaultS3.SaveTelemetry
	if bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil && bench.Spec.Runner.ArtifactUpload.SaveTelemetry != nil {
		wantTelemetry = *bench.Spec.Runner.ArtifactUpload.SaveTelemetry
	}
	if !wantTelemetry {
		return ctx, nil, false
	}
	serverName, engineName := "", ""
	if hw != nil {
		serverName = hw.Server
		engineName = hw.Engine
	}
	collector := benchmark.NewSampleCollector(artifacts.RequestSample{
		Benchmark: bench.Name,
		Namespace: bench.Namespace,
		Model:     bench.Spec.ModelRef,
		Server:    serverName,
		Engine:    engineName,
		Suite:     suite,
	})
	return benchmark.WithSampleCollector(ctx, collector), collector, true
}

func (r *ModelBenchmarkReconciler) runBenchmarkStages(
	ctx context.Context,
	nn types.NamespacedName,
	bench *v1alpha1.ModelBenchmark,
	resolved *benchmarkResolvedTarget,
	plan benchmarkSuitePlan,
	res *benchmarkResults,
	updateProgress progressUpdater,
) error {
	if plan.runPerf {
		if err := r.runPerfStage(ctx, bench, resolved, plan, res, updateProgress); err != nil {
			return err
		}
	}
	if plan.runLongCtx {
		r.runLongContextStage(ctx, nn, bench, resolved, plan, res, updateProgress)
	}
	if plan.runQual {
		if err := r.runQualityStage(ctx, bench, resolved, plan, res, updateProgress); err != nil {
			return err
		}
	}
	if plan.isLMEval {
		if err := r.runLMEvalStage(ctx, bench, resolved, plan, res, updateProgress); err != nil {
			return err
		}
	}
	if plan.runKVCache && !plan.isCustomRunner {
		if err := r.runKVCacheStage(ctx, nn, bench, resolved, res, updateProgress); err != nil {
			return err
		}
	}
	if plan.runWorkload && !plan.isCustomRunner {
		if err := r.runWorkloadStage(ctx, nn, bench, resolved, res, updateProgress); err != nil {
			return err
		}
	}
	if plan.isCustomRunner {
		if err := r.runCustomRunnerStage(ctx, bench, resolved, res, updateProgress); err != nil {
			return err
		}
	}
	return nil
}

func (r *ModelBenchmarkReconciler) runPerfStage(ctx context.Context, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, plan benchmarkSuitePlan, res *benchmarkResults, updateProgress progressUpdater) error {
	perfSpec := effectivePerfSpec(bench.Spec.Performance, plan.suite, plan.isField)
	maxPct := 45
	if !plan.runQual && !plan.isLMEval && !plan.runLongCtx {
		maxPct = 95
	} else if plan.runLongCtx && !plan.runQual && !plan.isLMEval {
		maxPct = 60
	}
	perfRes, err := benchmark.RunPerf(ctx, resolved.target, perfSpec, func(step string, frac float64) {
		updateProgress(5+int(frac*float64(maxPct-5)), step, resolved.hw, nil, nil)
	})
	if err != nil {
		return fmt.Errorf("performance benchmark failed: %w", err)
	}
	res.perf = perfRes
	updateProgress(maxPct, "Performance sweep complete", resolved.hw, perfRes, nil)
	return nil
}

func effectivePerfSpec(spec *v1alpha1.BenchmarkPerfSpec, suite string, isField bool) *v1alpha1.BenchmarkPerfSpec {
	if suite == "quick" && spec == nil {
		return &v1alpha1.BenchmarkPerfSpec{
			Concurrency: []int{1, 4}, PromptTokens: 256, OutputTokens: 128, RequestsPerLevel: 2, WarmupRequests: 1,
		}
	}
	if !isField {
		return spec
	}
	if spec == nil {
		return &v1alpha1.BenchmarkPerfSpec{
			Concurrency: []int{1, 4, 8}, PromptTokens: 512, OutputTokens: 256,
			RequestsPerLevel: 8, WarmupRequests: 1, DomainSplitC1: true, IncludeReasoningC1: true,
		}
	}
	if !spec.DomainSplitC1 {
		cp := *spec.DeepCopy()
		cp.DomainSplitC1 = true
		return &cp
	}
	return spec
}

func (r *ModelBenchmarkReconciler) runLongContextStage(ctx context.Context, nn types.NamespacedName, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, plan benchmarkSuitePlan, res *benchmarkResults, updateProgress progressUpdater) {
	lcSpec, clamped := resolveLongContextSpec(bench.Spec.LongContext, &resolved.mdl)
	if clamped {
		log.FromContext(ctx).Info("clamped longContext.targetTokens to model --max-model-len",
			"benchmark", nn.String(), "model", resolved.mdl.Name,
			"requestedTokens", bench.Spec.LongContext.TargetTokens,
			"clampedTokens", lcSpec.TargetTokens,
			"maxModelLen", detectModelMaxModelLen(&resolved.mdl),
		)
	}
	basePct, endPct := 5, 95
	if plan.runPerf {
		basePct = 45
	}
	if plan.runQual || plan.isLMEval {
		endPct = 65
	}
	lcRes, err := benchmark.RunLongContext(ctx, resolved.target, lcSpec, func(step string, frac float64) {
		updateProgress(basePct+int(frac*float64(endPct-basePct)), step, resolved.hw, res.perf, nil)
	})
	if err != nil && lcRes == nil {
		lcRes = &v1alpha1.BenchmarkLongContextResult{Error: err.Error()}
	}
	res.longCtx = lcRes
}

func (r *ModelBenchmarkReconciler) runQualityStage(ctx context.Context, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, plan benchmarkSuitePlan, res *benchmarkResults, updateProgress progressUpdater) error {
	var qualSpec v1alpha1.BenchmarkQualitySpec
	if bench.Spec.Quality != nil {
		qualSpec = *bench.Spec.Quality.DeepCopy()
	}
	if qualSpec.Depth == "" {
		switch plan.suite {
		case "quick":
			qualSpec.Depth = "quick"
		case "deep", "full-qualification":
			qualSpec.Depth = "deep"
		default:
			qualSpec.Depth = "standard"
		}
	}
	basePct := 5
	if plan.runPerf {
		basePct = 45
	}
	qualRes, err := benchmark.RunQuality(ctx, resolved.target, &qualSpec, func(step string, frac float64) {
		updateProgress(basePct+int(frac*float64(95-basePct)), step, resolved.hw, res.perf, nil)
	})
	if err != nil {
		return fmt.Errorf("quality evaluation failed: %w", err)
	}
	res.qual = qualRes
	return nil
}

func (r *ModelBenchmarkReconciler) runLMEvalStage(ctx context.Context, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, plan benchmarkSuitePlan, res *benchmarkResults, updateProgress progressUpdater) error {
	basePct := 5
	if plan.runPerf {
		basePct = 45
	}
	qualRes, err := r.runLMEvalJob(ctx, bench, resolved.target, func(step string, frac float64) {
		updateProgress(basePct+int(frac*float64(95-basePct)), step, resolved.hw, res.perf, nil)
	})
	if err != nil {
		return fmt.Errorf("lm-eval job failed: %w", err)
	}
	res.qual = qualRes
	return nil
}

func (r *ModelBenchmarkReconciler) runKVCacheStage(ctx context.Context, nn types.NamespacedName, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, res *benchmarkResults, updateProgress progressUpdater) error {
	var evictFn benchmark.KVCacheEvictFunc
	if resolved.srv.Spec.Type == v1alpha1.ServerTypeKubernetes {
		if depName := resolveBenchmarkDeploymentName(&resolved.mdl, resolved.srvName); depName != "" {
			evictFn = func(evCtx context.Context) error {
				return r.restartModelPodAndWaitReady(evCtx, nn.Namespace, depName, resolved.target.BaseURL, resolved.target.AuthToken)
			}
		}
	}
	kvRes, err := benchmark.RunKVCacheWithEvict(ctx, resolved.target, bench.Spec.KVCache, evictFn, func(step string, frac float64) {
		updateProgress(10+int(frac*80), step, resolved.hw, res.perf, nil)
	})
	if err != nil {
		return fmt.Errorf("kv-cache benchmark failed: %w", err)
	}
	res.kvCache = kvRes
	return nil
}

func resolveBenchmarkDeploymentName(mdl *v1alpha1.Model, srvName string) string {
	for _, st := range mdl.Status.Servers {
		if (srvName == "" || st.Server == srvName || len(mdl.Status.Servers) == 1) && st.DeploymentName != "" {
			if mdl.Spec.Backend == v1alpha1.ModelBackendKServe && (mdl.Spec.KServe == nil || mdl.Spec.KServe.Kind == "" || mdl.Spec.KServe.Kind == v1alpha1.KServeKindInferenceService) {
				return st.DeploymentName + "-predictor"
			}
			return st.DeploymentName
		}
	}
	if srvName != "" {
		return deploymentNameFor(mdl, srvName)
	}
	return ""
}

func (r *ModelBenchmarkReconciler) runWorkloadStage(ctx context.Context, nn types.NamespacedName, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, res *benchmarkResults, updateProgress progressUpdater) error {
	var customPrompts []string
	if bench.Spec.Workload != nil && strings.TrimSpace(bench.Spec.Workload.CustomDatasetConfigMap) != "" {
		var cm corev1.ConfigMap
		if err := r.Get(ctx, types.NamespacedName{Namespace: nn.Namespace, Name: strings.TrimSpace(bench.Spec.Workload.CustomDatasetConfigMap)}, &cm); err == nil {
			if raw := cm.Data["prompts.jsonl"]; raw != "" {
				customPrompts = benchmark.ParseCustomJSONLPrompts(raw)
			}
		}
	}
	wlRes, err := benchmark.RunWorkload(ctx, resolved.target, bench.Spec.Workload, customPrompts, func(step string, frac float64) {
		updateProgress(10+int(frac*80), step, resolved.hw, res.perf, nil)
	})
	if err != nil {
		return fmt.Errorf("workload benchmark failed: %w", err)
	}
	res.workload = wlRes
	return nil
}

func (r *ModelBenchmarkReconciler) runCustomRunnerStage(ctx context.Context, bench *v1alpha1.ModelBenchmark, resolved *benchmarkResolvedTarget, res *benchmarkResults, updateProgress progressUpdater) error {
	runnerRes, err := r.runPluggableRunnerJob(ctx, bench, resolved.target, func(step string, frac float64) {
		updateProgress(10+int(frac*85), step, resolved.hw, res.perf, nil)
	})
	if err != nil {
		return fmt.Errorf("pluggable runner job failed: %w", err)
	}
	if runnerRes == nil {
		return nil
	}
	if runnerRes.Performance != nil {
		res.perf = runnerRes.Performance
	}
	if runnerRes.KVCache != nil {
		res.kvCache = runnerRes.KVCache
	}
	if runnerRes.Workload != nil {
		res.workload = runnerRes.Workload
	}
	if runnerRes.Quality != nil {
		res.qual = runnerRes.Quality
	}
	if runnerRes.Artifacts != nil {
		res.artifacts = runnerRes.Artifacts
	}
	return nil
}

func (r *ModelBenchmarkReconciler) maybeOffloadBenchmarkArtifacts(
	ctx context.Context,
	bench *v1alpha1.ModelBenchmark,
	hw *v1alpha1.BenchmarkHardwareSnapshot,
	res *benchmarkResults,
	sampleCollector *benchmark.SampleCollector,
	wantTelemetry bool,
) {
	wantUpload := (bench.Spec.Runner != nil && bench.Spec.Runner.ArtifactUpload != nil) || (r.DefaultS3.Enabled() && (r.DefaultS3.AutoUpload || r.DefaultS3.SaveTelemetry))
	if !wantUpload {
		return
	}
	var samples []artifacts.RequestSample
	if sampleCollector != nil {
		samples = sampleCollector.Samples()
	}
	rawURI, reportURI, telemetryURI := r.uploadBenchmarkArtifacts(ctx, bench, hw, res.perf, res.longCtx, res.kvCache, res.workload, res.qual, samples, wantTelemetry)
	if rawURI == "" && reportURI == "" && telemetryURI == "" {
		return
	}
	if res.artifacts == nil {
		res.artifacts = &v1alpha1.BenchmarkArtifactsStatus{}
	}
	if rawURI != "" {
		res.artifacts.RawResultsURI = rawURI
	}
	if reportURI != "" {
		res.artifacts.ReportURI = reportURI
	}
	if telemetryURI != "" {
		res.artifacts.TelemetryURI = telemetryURI
	}
}

func detectModelConfigLabel(mdl *v1alpha1.Model) string {
	if mdl == nil {
		return ""
	}
	var parts []string
	if specLabel := detectSpeculativeLabel(mdl); specLabel != "" {
		parts = append(parts, specLabel)
	}
	if maxLen := detectModelMaxModelLen(mdl); maxLen >= 1024 {
		parts = append(parts, fmt.Sprintf("%dK", maxLen/1024))
	}
	if quant := detectQuantLabel(mdl); quant != "" {
		parts = append(parts, quant)
	}
	return strings.Join(parts, " · ")
}

func detectSpeculativeLabel(mdl *v1alpha1.Model) string {
	if mdl.Spec.Kubernetes == nil || len(mdl.Spec.Kubernetes.Template.Spec.Containers) == 0 {
		return ""
	}
	args := mdl.Spec.Kubernetes.Template.Spec.Containers[0].Args
	var labels []string
	for i, a := range args {
		if a != "--speculative-config" || i+1 >= len(args) {
			continue
		}
		var sc map[string]any
		if json.Unmarshal([]byte(args[i+1]), &sc) != nil {
			continue
		}
		method := strings.ToUpper(fmt.Sprint(sc["method"]))
		if n, ok := sc["num_speculative_tokens"].(float64); ok && n > 0 {
			labels = append(labels, fmt.Sprintf("%s-%d", method, int(n)))
		} else if method != "" && method != "<NIL>" {
			labels = append(labels, method)
		}
	}
	return strings.Join(labels, " · ")
}

func detectQuantLabel(mdl *v1alpha1.Model) string {
	repo := strings.ToUpper(v1alpha1.DetectHFRepo(mdl) + " " + mdl.Spec.ModelID)
	switch {
	case strings.Contains(repo, "NVFP4"):
		return "NVFP4"
	case strings.Contains(repo, "FP8"):
		return "FP8"
	case strings.Contains(repo, "4BIT") || strings.Contains(repo, "W4A16"):
		return "4-bit"
	default:
		return ""
	}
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
	if srv.Spec.Type == v1alpha1.ServerTypeTensorFold {
		if srv.Status.Memory != "" {
			return fmt.Sprintf("TensorFold · %s", srv.Status.Memory)
		}
		return "TensorFold (remote)"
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

func (r *ModelBenchmarkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelBenchmark{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
