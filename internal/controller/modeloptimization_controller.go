package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// ModelOptimizationReconciler executes sequential isolated trial sweeps and Pareto selection for a Model.
type ModelOptimizationReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	activeOpts sync.Map // key: ns/name -> context.CancelFunc
}

// BuildTrialMatrix generates the bounded Cartesian product of candidate engine flags from a search space.
func BuildTrialMatrix(space v1alpha1.OptimizationSearchSpace) []v1alpha1.OptimizationTrialParams {
	gpus := nonEmptyStrings(space.GPUMemoryUtilization)
	seqs := nonEmptyInts(space.MaxNumSeqs)
	dtypes := nonEmptyStrings(space.KVCacheDtype)
	prefixes := boolPtrSlice(space.PrefixCaching)
	ctxs := nonEmptyInts(space.MaxContextWindow)
	thinks := boolPtrSlice(space.EnableThinking)
	pleSSDs := boolPtrSlice(space.Qwen4PleSSDOffload)
	temps := nonEmptyStrings(space.Temperature)

	maxTrials := space.MaxTrials
	if maxTrials <= 0 {
		maxTrials = 8
	}

	dims := []int{len(gpus), len(seqs), len(dtypes), len(prefixes), len(ctxs), len(thinks), len(pleSSDs), len(temps)}
	idx := make([]int, len(dims))
	out := make([]v1alpha1.OptimizationTrialParams, 0, maxTrials)
	for len(out) < maxTrials {
		out = append(out, v1alpha1.OptimizationTrialParams{
			GPUMemoryUtilization: gpus[idx[0]],
			MaxNumSeqs:           seqs[idx[1]],
			KVCacheDtype:         dtypes[idx[2]],
			PrefixCaching:        prefixes[idx[3]],
			MaxContextWindow:     ctxs[idx[4]],
			EnableThinking:       thinks[idx[5]],
			Qwen4PleSSDOffload:   pleSSDs[idx[6]],
			Temperature:          temps[idx[7]],
		})
		if !incrementRadix(idx, dims) {
			break
		}
	}
	return out
}

func nonEmptyStrings(vals []string) []string {
	if len(vals) == 0 {
		return []string{""}
	}
	return vals
}

func nonEmptyInts(vals []int) []int {
	if len(vals) == 0 {
		return []int{0}
	}
	return vals
}

func boolPtrSlice(vals []bool) []*bool {
	if len(vals) == 0 {
		return []*bool{nil}
	}
	out := make([]*bool, len(vals))
	for i, v := range vals {
		b := v
		out[i] = &b
	}
	return out
}

func incrementRadix(idx, dims []int) bool {
	for pos := len(idx) - 1; pos >= 0; pos-- {
		idx[pos]++
		if idx[pos] < dims[pos] {
			return true
		}
		idx[pos] = 0
	}
	return false
}

// ApplyTrialParamsToOmlxSettings merges oMLX trial parameters into a Model.spec.omlx.settings JSON payload.
func ApplyTrialParamsToOmlxSettings(base *apiextensionsv1.JSON, params v1alpha1.OptimizationTrialParams) *apiextensionsv1.JSON {
	m := map[string]any{}
	if base != nil && len(base.Raw) > 0 {
		_ = json.Unmarshal(base.Raw, &m)
	}
	if params.MaxContextWindow > 0 {
		m["max_context_window"] = params.MaxContextWindow
	}
	if params.EnableThinking != nil {
		m["enable_thinking"] = *params.EnableThinking
	}
	if params.Qwen4PleSSDOffload != nil {
		m["qwen4_ple_ssd_offload"] = *params.Qwen4PleSSDOffload
	}
	if params.Temperature != "" {
		if f, err := strconv.ParseFloat(params.Temperature, 64); err == nil {
			m["temperature"] = f
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return base.DeepCopy()
	}
	return &apiextensionsv1.JSON{Raw: raw}
}

// ApplyTrialParamsToArgs idempotently patches vLLM/SGLang CLI flags on a container's args slice.
func ApplyTrialParamsToArgs(args []string, params v1alpha1.OptimizationTrialParams) []string {
	out := make([]string, 0, len(args)+8)
	skipNext := false
	for i := 0; i < len(args); i++ {
		if skipNext {
			skipNext = false
			continue
		}
		a := args[i]
		if params.GPUMemoryUtilization != "" && (a == "--gpu-memory-utilization" || strings.HasPrefix(a, "--gpu-memory-utilization=")) {
			if a == "--gpu-memory-utilization" {
				skipNext = true
			}
			continue
		}
		if params.MaxNumSeqs > 0 && (a == "--max-num-seqs" || strings.HasPrefix(a, "--max-num-seqs=")) {
			if a == "--max-num-seqs" {
				skipNext = true
			}
			continue
		}
		if params.KVCacheDtype != "" && (a == "--kv-cache-dtype" || strings.HasPrefix(a, "--kv-cache-dtype=")) {
			if a == "--kv-cache-dtype" {
				skipNext = true
			}
			continue
		}
		if params.PrefixCaching != nil && (a == "--enable-prefix-caching" || a == "--no-enable-prefix-caching") {
			continue
		}
		out = append(out, a)
	}
	if params.GPUMemoryUtilization != "" {
		out = append(out, "--gpu-memory-utilization", params.GPUMemoryUtilization)
	}
	if params.MaxNumSeqs > 0 {
		out = append(out, "--max-num-seqs", strconv.Itoa(params.MaxNumSeqs))
	}
	if params.KVCacheDtype != "" {
		out = append(out, "--kv-cache-dtype", params.KVCacheDtype)
	}
	if params.PrefixCaching != nil {
		if *params.PrefixCaching {
			out = append(out, "--enable-prefix-caching")
		} else {
			out = append(out, "--no-enable-prefix-caching")
		}
	}
	return out
}

// EvaluateTrialsAndPareto scores completed trials, checks constraints, marks Pareto-optimal trials, and returns the winner index.
func EvaluateTrialsAndPareto(trials []v1alpha1.OptimizationTrialResult, objective string, constraints *v1alpha1.OptimizationConstraints) *int {
	obj := strings.ToLower(strings.TrimSpace(objective))
	if obj == "" {
		obj = "maximize-throughput"
	}

	bestIdx := -1
	bestScore := -1e18
	for i := range trials {
		t := &trials[i]
		if t.Phase != "Succeeded" {
			t.ConstraintsMet = false
			t.ParetoOptimal = false
			continue
		}
		t.ConstraintsMet = trialSatisfiesConstraints(t, constraints)
		t.Score = scoreTrial(t, obj)
		if t.ConstraintsMet && t.Score > bestScore {
			bestScore = t.Score
			bestIdx = i
		}
	}
	markParetoOptimalTrials(trials)
	if bestIdx >= 0 {
		return &bestIdx
	}
	return nil
}

func trialSatisfiesConstraints(t *v1alpha1.OptimizationTrialResult, constraints *v1alpha1.OptimizationConstraints) bool {
	if constraints == nil {
		return true
	}
	if constraints.MaxTTFTP95Ms > 0 && t.TTFTP95Ms > constraints.MaxTTFTP95Ms {
		return false
	}
	if constraints.MinQualityScore > 0 && t.QualityScore > 0 && t.QualityScore < constraints.MinQualityScore {
		return false
	}
	if constraints.MaxMemoryUtilization > 0 && t.Params.GPUMemoryUtilization != "" {
		if v, err := strconv.ParseFloat(t.Params.GPUMemoryUtilization, 64); err == nil && v > constraints.MaxMemoryUtilization {
			return false
		}
	}
	return true
}

func scoreTrial(t *v1alpha1.OptimizationTrialResult, obj string) float64 {
	switch obj {
	case "minimize-ttft":
		if t.TTFTP95Ms > 0 {
			return 100000.0 / t.TTFTP95Ms
		}
		return 0
	case "maximize-goodput":
		if t.GoodputRPS > 0 {
			return t.GoodputRPS * 100.0
		}
		return t.PeakTokPerSec
	default:
		return t.PeakTokPerSec + t.DecodeTokPerSec
	}
}

func markParetoOptimalTrials(trials []v1alpha1.OptimizationTrialResult) {
	for i := range trials {
		a := &trials[i]
		if a.Phase != "Succeeded" || !a.ConstraintsMet {
			a.ParetoOptimal = false
			continue
		}
		a.ParetoOptimal = !isTrialDominated(trials, i)
	}
}

func isTrialDominated(trials []v1alpha1.OptimizationTrialResult, idx int) bool {
	a := &trials[idx]
	for j := range trials {
		if idx == j {
			continue
		}
		b := &trials[j]
		if b.Phase != "Succeeded" || !b.ConstraintsMet {
			continue
		}
		betterOrEqTput := b.PeakTokPerSec >= a.PeakTokPerSec
		betterOrEqLat := (b.TTFTP95Ms == 0 || a.TTFTP95Ms == 0) || b.TTFTP95Ms <= a.TTFTP95Ms
		strictlyBetter := b.PeakTokPerSec > a.PeakTokPerSec || (b.TTFTP95Ms > 0 && a.TTFTP95Ms > 0 && b.TTFTP95Ms < a.TTFTP95Ms)
		if betterOrEqTput && betterOrEqLat && strictlyBetter {
			return true
		}
	}
	return false
}

func (r *ModelOptimizationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	key := req.NamespacedName.String()

	var opt v1alpha1.ModelOptimization
	if err := r.Get(ctx, req.NamespacedName, &opt); err != nil {
		if apierrors.IsNotFound(err) {
			if v, ok := r.activeOpts.LoadAndDelete(key); ok {
				if cancel, ok := v.(context.CancelFunc); ok && cancel != nil {
					cancel()
				}
			}
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Apply approved trial if requested on a Completed optimization
	if opt.Status.Phase == "Completed" && opt.Status.AppliedTrial == nil {
		targetIdx := opt.Spec.ApplyTrialIndex
		if targetIdx == nil && opt.Spec.AutoApply {
			targetIdx = opt.Status.RecommendedTrial
		}
		if targetIdx != nil && *targetIdx >= 0 && *targetIdx < len(opt.Status.Trials) {
			trial := opt.Status.Trials[*targetIdx]
			if err := r.applyTrialToModel(ctx, &opt, trial); err != nil {
				logger.Error(err, "failed to apply winning trial to target Model")
				opt.Status.Message = "apply failed: " + err.Error()
				_ = r.Status().Update(ctx, &opt)
				return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
			}
			idx := *targetIdx
			opt.Status.AppliedTrial = &idx
			opt.Status.Phase = "Applied"
			opt.Status.Message = fmt.Sprintf("applied trial #%d parameters to Model/%s", idx, opt.Spec.ModelRef)
			_ = r.Status().Update(ctx, &opt)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, nil
	}

	if opt.Status.Phase == "Applied" || opt.Status.Phase == "Failed" {
		return ctrl.Result{}, nil
	}

	if _, running := r.activeOpts.Load(key); running {
		return ctrl.Result{}, nil
	}

	// If resuming after a controller restart, preserve completed trial results instead of resetting to trial 0.
	if opt.Status.Phase != "Running" || len(opt.Status.Trials) == 0 {
		matrix := BuildTrialMatrix(opt.Spec.SearchSpace)
		if len(matrix) == 0 {
			opt.Status.Phase = "Failed"
			opt.Status.Message = "empty searchSpace"
			_ = r.Status().Update(ctx, &opt)
			return ctrl.Result{}, nil
		}

		now := metav1.Now()
		trials := make([]v1alpha1.OptimizationTrialResult, len(matrix))
		for i, p := range matrix {
			trials[i] = v1alpha1.OptimizationTrialResult{Index: i, Params: p, Phase: "Pending"}
		}
		opt.Status.Phase = "Running"
		opt.Status.CurrentTrial = 0
		opt.Status.TotalTrials = len(trials)
		opt.Status.Trials = trials
		opt.Status.StartedAt = &now
		opt.Status.Message = fmt.Sprintf("starting %d isolated trial(s) for Model/%s", len(trials), opt.Spec.ModelRef)
		if err := r.Status().Update(ctx, &opt); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		opt.Status.Message = fmt.Sprintf("resuming optimization sweep for Model/%s", opt.Spec.ModelRef)
		_ = r.Status().Update(ctx, &opt)
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	r.activeOpts.Store(key, cancel)
	go func() {
		defer cancel()
		defer r.activeOpts.Delete(key)
		r.runOptimizationSweep(runCtx, req.NamespacedName)
	}()

	return ctrl.Result{}, nil
}

func (r *ModelOptimizationReconciler) runOptimizationSweep(ctx context.Context, nn types.NamespacedName) {
	var opt v1alpha1.ModelOptimization
	if err := r.Get(ctx, nn, &opt); err != nil {
		return
	}
	var targetModel v1alpha1.Model
	if err := r.Get(ctx, types.NamespacedName{Namespace: opt.Namespace, Name: opt.Spec.ModelRef}, &targetModel); err != nil {
		r.failOpt(nn, "target Model not found: "+err.Error())
		return
	}
	suite := opt.Spec.BenchmarkSuite
	if suite == "" {
		suite = "quick"
	}
	srvRef := resolveOptimizationServerRef(&opt, &targetModel)

	if targetModel.Spec.Engine == "omlx" || targetModel.Spec.Omlx != nil {
		r.runOmlxOptimizationSweep(ctx, nn, &opt, &targetModel, srvRef, suite)
		return
	}
	if targetModel.Spec.Kubernetes == nil || len(targetModel.Spec.Kubernetes.Template.Spec.Containers) == 0 {
		r.failOpt(nn, "ModelOptimization requires a Kubernetes GPU or oMLX Model")
		return
	}

	r.cleanupOrphanTrialModels(ctx, opt.Namespace, opt.Name)
	defer r.cleanupOrphanTrialModels(context.Background(), opt.Namespace, opt.Name)

	trials := opt.Status.Trials
	for i := range trials {
		if ctx.Err() != nil {
			return
		}
		if trials[i].Phase == "Succeeded" || trials[i].Phase == "Failed" {
			continue
		}
		trials[i].Phase = "Running"
		r.saveTrials(nn, i, trials, fmt.Sprintf("running isolated trial %d/%d", i+1, len(trials)))
		r.executeSingleK8sTrial(ctx, &opt, &targetModel, srvRef, suite, i, &trials[i])
	}

	r.finalizeOptimizationSweep(ctx, nn, &opt, trials)
}

func resolveOptimizationServerRef(opt *v1alpha1.ModelOptimization, targetModel *v1alpha1.Model) string {
	if opt.Spec.ServerRef != "" {
		return opt.Spec.ServerRef
	}
	if targetModel.Spec.ServerRef != "" {
		return targetModel.Spec.ServerRef
	}
	if len(targetModel.Spec.ServerRefs) > 0 {
		return targetModel.Spec.ServerRefs[0]
	}
	return ""
}

func (r *ModelOptimizationReconciler) executeSingleK8sTrial(ctx context.Context, opt *v1alpha1.ModelOptimization, targetModel *v1alpha1.Model, srvRef, suite string, i int, trial *v1alpha1.OptimizationTrialResult) {
	trialName := fmt.Sprintf("%s-t%d", opt.Name, i)
	if len(trialName) > 52 {
		trialName = trialName[:52]
	}
	benchName := trialName + "-b"

	trialModel := r.buildIsolatedTrialModel(ctx, opt, targetModel, srvRef, trialName, i, trial.Params)
	_ = r.Delete(ctx, trialModel)
	if err := r.Create(ctx, trialModel); err != nil {
		trial.Phase = "Failed"
		trial.Message = "create trial model: " + err.Error()
		return
	}
	defer func() { _ = r.Delete(ctx, trialModel) }()

	if readyErr := r.waitModelReady(ctx, types.NamespacedName{Namespace: opt.Namespace, Name: trialName}, 12*time.Minute); readyErr != nil {
		trial.Phase = "Failed"
		trial.Message = readyErr.Error()
		return
	}

	bench := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{
			Name: benchName, Namespace: opt.Namespace,
			Labels: map[string]string{"kubeocto.io/optimization": opt.Name},
		},
		Spec: v1alpha1.ModelBenchmarkSpec{
			ModelRef: trialName, ServerRef: srvRef, Suite: suite,
			Tag: fmt.Sprintf("opt-%s-t%d", opt.Name, i),
		},
	}
	_ = controllerutil.SetControllerReference(opt, bench, r.Scheme)
	_ = r.Delete(ctx, bench)
	if err := r.Create(ctx, bench); err != nil {
		trial.Phase = "Failed"
		trial.Message = "create trial benchmark: " + err.Error()
		return
	}
	trial.BenchmarkRef = benchName

	doneBench, bErr := r.waitBenchmarkDone(ctx, types.NamespacedName{Namespace: opt.Namespace, Name: benchName}, 15*time.Minute)
	recordBenchmarkIntoTrial(trial, doneBench, bErr)
}

func (r *ModelOptimizationReconciler) buildIsolatedTrialModel(ctx context.Context, opt *v1alpha1.ModelOptimization, targetModel *v1alpha1.Model, srvRef, trialName string, i int, params v1alpha1.OptimizationTrialParams) *v1alpha1.Model {
	trialModel := &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name: trialName, Namespace: opt.Namespace,
			Labels: map[string]string{"kubeocto.io/optimization": opt.Name},
		},
		Spec: *targetModel.Spec.DeepCopy(),
	}
	trialModel.Spec.ServerRef = srvRef
	trialModel.Spec.ServerRefs = nil
	trialModel.Spec.State = "loaded"
	trialModel.Spec.Qualification = nil
	trialPort := int32(18000 + i)
	trialModel.Spec.Port = trialPort
	if trialModel.Spec.Service == nil {
		trialModel.Spec.Service = &v1alpha1.ModelServiceSpec{Enabled: true, Port: trialPort, TargetPort: trialPort}
	} else {
		trialModel.Spec.Service.Enabled = true
		trialModel.Spec.Service.Name = ""
		trialModel.Spec.Service.Port = trialPort
		trialModel.Spec.Service.TargetPort = trialPort
	}
	trialModel.Spec.Kubernetes.DeploymentNames = nil
	r.injectNodeTolerations(ctx, opt.Namespace, srvRef, &trialModel.Spec.Kubernetes.Template.Spec)
	c0 := &trialModel.Spec.Kubernetes.Template.Spec.Containers[0]
	c0.Args = ApplyTrialParamsToArgs(patchPortArg(c0.Args, trialPort), params)
	if len(c0.Ports) > 0 {
		c0.Ports[0].ContainerPort = trialPort
	}
	for _, pr := range []*corev1.Probe{c0.ReadinessProbe, c0.LivenessProbe, c0.StartupProbe} {
		if pr != nil && pr.HTTPGet != nil {
			pr.HTTPGet.Port = intstr.FromInt32(trialPort)
		}
	}
	_ = controllerutil.SetControllerReference(opt, trialModel, r.Scheme)
	return trialModel
}

func recordBenchmarkIntoTrial(trial *v1alpha1.OptimizationTrialResult, doneBench *v1alpha1.ModelBenchmark, bErr error) {
	if bErr != nil || doneBench == nil || doneBench.Status.Phase != "Succeeded" {
		trial.Phase = "Failed"
		if bErr != nil {
			trial.Message = bErr.Error()
		} else if doneBench != nil {
			trial.Message = doneBench.Status.Message
		}
		return
	}
	trial.Phase = "Succeeded"
	if p := doneBench.Status.Performance; p != nil {
		trial.DecodeTokPerSec = p.SingleStreamTokPerSec
		trial.PeakTokPerSec = p.PeakTokPerSec
		trial.TTFTP95Ms = p.TTFTP95Ms
	}
	if q := doneBench.Status.Quality; q != nil {
		trial.QualityScore = q.OverallScore
	}
	if w := doneBench.Status.Workload; w != nil {
		trial.GoodputRPS = w.GoodputRPS
		if trial.TTFTP95Ms == 0 {
			trial.TTFTP95Ms = w.TTFTP95Ms
		}
	}
	trial.Message = "completed"
}

func (r *ModelOptimizationReconciler) finalizeOptimizationSweep(ctx context.Context, nn types.NamespacedName, opt *v1alpha1.ModelOptimization, trials []v1alpha1.OptimizationTrialResult) {
	rec := EvaluateTrialsAndPareto(trials, opt.Spec.Objective, opt.Spec.Constraints)
	var latest v1alpha1.ModelOptimization
	if err := r.Get(ctx, nn, &latest); err != nil {
		return
	}
	done := metav1.Now()
	latest.Status.Trials = trials
	latest.Status.RecommendedTrial = rec
	latest.Status.CompletedAt = &done
	latest.Status.Phase = "Completed"
	if rec != nil {
		latest.Status.Message = fmt.Sprintf("completed %d trial(s); recommended trial #%d", len(trials), *rec)
	} else {
		latest.Status.Message = fmt.Sprintf("completed %d trial(s); no trial satisfied all constraints", len(trials))
	}
	_ = r.Status().Update(ctx, &latest)
}

func (r *ModelOptimizationReconciler) runOmlxOptimizationSweep(
	ctx context.Context,
	nn types.NamespacedName,
	opt *v1alpha1.ModelOptimization,
	targetModel *v1alpha1.Model,
	srvRef, suite string,
) {
	modelNN := types.NamespacedName{Namespace: targetModel.Namespace, Name: targetModel.Name}
	var origSettings *apiextensionsv1.JSON
	if targetModel.Spec.Omlx != nil && targetModel.Spec.Omlx.Settings != nil {
		origSettings = targetModel.Spec.Omlx.Settings.DeepCopy()
	}
	origState := targetModel.Spec.State

	// Always restore the original oMLX settings & state when the sweep finishes or is cancelled.
	defer func() {
		var cur v1alpha1.Model
		if err := r.Get(context.Background(), modelNN, &cur); err == nil {
			if cur.Spec.Omlx == nil {
				cur.Spec.Omlx = &v1alpha1.OmlxModelConfig{}
			}
			cur.Spec.Omlx.Settings = origSettings
			cur.Spec.State = origState
			_ = r.Update(context.Background(), &cur)
		}
	}()

	trials := opt.Status.Trials
	for i := range trials {
		if ctx.Err() != nil {
			return
		}
		if trials[i].Phase == "Succeeded" || trials[i].Phase == "Failed" {
			continue
		}
		trials[i].Phase = "Running"
		r.saveTrials(nn, i, trials, fmt.Sprintf("running oMLX trial %d/%d", i+1, len(trials)))

		var cur v1alpha1.Model
		if err := r.Get(ctx, modelNN, &cur); err != nil {
			trials[i].Phase = "Failed"
			trials[i].Message = "fetch target oMLX model: " + err.Error()
			continue
		}
		if cur.Spec.Omlx == nil {
			cur.Spec.Omlx = &v1alpha1.OmlxModelConfig{}
		}
		cur.Spec.Omlx.Settings = ApplyTrialParamsToOmlxSettings(origSettings, trials[i].Params)
		cur.Spec.State = "loaded"
		if err := r.Update(ctx, &cur); err != nil {
			trials[i].Phase = "Failed"
			trials[i].Message = "update oMLX trial settings: " + err.Error()
			continue
		}

		// Wait briefly for ModelReconciler to push settings & ensure model is loaded in oMLX
		time.Sleep(4 * time.Second)
		if err := r.waitModelReady(ctx, modelNN, 3*time.Minute); err != nil {
			trials[i].Phase = "Failed"
			trials[i].Message = err.Error()
			continue
		}

		benchName := fmt.Sprintf("%s-t%d-b", opt.Name, i)
		if len(benchName) > 58 {
			benchName = benchName[:58]
		}
		bench := &v1alpha1.ModelBenchmark{
			ObjectMeta: metav1.ObjectMeta{
				Name:      benchName,
				Namespace: opt.Namespace,
				Labels:    map[string]string{"kubeocto.io/optimization": opt.Name},
			},
			Spec: v1alpha1.ModelBenchmarkSpec{
				ModelRef:  targetModel.Name,
				ServerRef: srvRef,
				Suite:     suite,
				Tag:       fmt.Sprintf("opt-%s-t%d", opt.Name, i),
			},
		}
		_ = controllerutil.SetControllerReference(opt, bench, r.Scheme)
		_ = r.Delete(ctx, bench)
		if err := r.Create(ctx, bench); err != nil {
			trials[i].Phase = "Failed"
			trials[i].Message = "create oMLX trial benchmark: " + err.Error()
			continue
		}
		trials[i].BenchmarkRef = benchName

		doneBench, bErr := r.waitBenchmarkDone(ctx, types.NamespacedName{Namespace: opt.Namespace, Name: benchName}, 15*time.Minute)
		if bErr != nil || doneBench == nil || doneBench.Status.Phase != "Succeeded" {
			trials[i].Phase = "Failed"
			if bErr != nil {
				trials[i].Message = bErr.Error()
			} else if doneBench != nil {
				trials[i].Message = doneBench.Status.Message
			}
			continue
		}

		trials[i].Phase = "Succeeded"
		if p := doneBench.Status.Performance; p != nil {
			trials[i].DecodeTokPerSec = p.SingleStreamTokPerSec
			trials[i].PeakTokPerSec = p.PeakTokPerSec
			trials[i].TTFTP95Ms = p.TTFTP95Ms
		}
		if q := doneBench.Status.Quality; q != nil {
			trials[i].QualityScore = q.OverallScore
		}
		if w := doneBench.Status.Workload; w != nil {
			trials[i].GoodputRPS = w.GoodputRPS
			if trials[i].TTFTP95Ms == 0 {
				trials[i].TTFTP95Ms = w.TTFTP95Ms
			}
		}
		trials[i].Message = "completed"
	}

	rec := EvaluateTrialsAndPareto(trials, opt.Spec.Objective, opt.Spec.Constraints)
	var latest v1alpha1.ModelOptimization
	if err := r.Get(ctx, nn, &latest); err != nil {
		return
	}
	done := metav1.Now()
	latest.Status.Trials = trials
	latest.Status.RecommendedTrial = rec
	latest.Status.CompletedAt = &done
	latest.Status.Phase = "Completed"
	if rec != nil {
		latest.Status.Message = fmt.Sprintf("completed %d oMLX trial(s); recommended trial #%d (original settings restored)", len(trials), *rec)
	} else {
		latest.Status.Message = fmt.Sprintf("completed %d oMLX trial(s); no trial satisfied all constraints", len(trials))
	}
	_ = r.Status().Update(ctx, &latest)
}

func (r *ModelOptimizationReconciler) applyTrialToModel(ctx context.Context, opt *v1alpha1.ModelOptimization, trial v1alpha1.OptimizationTrialResult) error {
	var mdl v1alpha1.Model
	if err := r.Get(ctx, types.NamespacedName{Namespace: opt.Namespace, Name: opt.Spec.ModelRef}, &mdl); err != nil {
		return err
	}
	if mdl.Spec.Engine == "omlx" || mdl.Spec.Omlx != nil {
		if mdl.Spec.Omlx == nil {
			mdl.Spec.Omlx = &v1alpha1.OmlxModelConfig{}
		}
		mdl.Spec.Omlx.Settings = ApplyTrialParamsToOmlxSettings(mdl.Spec.Omlx.Settings, trial.Params)
		return r.Update(ctx, &mdl)
	}
	if mdl.Spec.Kubernetes == nil || len(mdl.Spec.Kubernetes.Template.Spec.Containers) == 0 {
		return fmt.Errorf("target Model has no Kubernetes container template or oMLX spec")
	}
	c0 := &mdl.Spec.Kubernetes.Template.Spec.Containers[0]
	c0.Args = ApplyTrialParamsToArgs(c0.Args, trial.Params)
	return r.Update(ctx, &mdl)
}

func (r *ModelOptimizationReconciler) waitModelReady(ctx context.Context, nn types.NamespacedName, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var m v1alpha1.Model
		if err := r.Get(ctx, nn, &m); err == nil {
			if m.Status.Phase == "Ready" || m.Status.Phase == "Loaded" {
				return nil
			}
			if m.Status.Phase == "Failed" || m.Status.Phase == "Error" || m.Status.Phase == "RolledBack" || m.Status.Phase == "PreFlightFailed" {
				return fmt.Errorf("trial model %s: %s", m.Status.Phase, m.Status.Message)
			}
			if strings.Contains(m.Status.Message, "CrashLoopBackOff") || strings.Contains(m.Status.Message, "OOMKilled") || strings.Contains(m.Status.Message, "ImagePullBackOff") {
				return fmt.Errorf("trial pod failed: %s", m.Status.Message)
			}
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("timed out waiting for trial model readiness")
}

func (r *ModelOptimizationReconciler) waitBenchmarkDone(ctx context.Context, nn types.NamespacedName, timeout time.Duration) (*v1alpha1.ModelBenchmark, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var b v1alpha1.ModelBenchmark
		if err := r.Get(ctx, nn, &b); err == nil {
			if b.Status.Phase == "Succeeded" || b.Status.Phase == "Failed" {
				return &b, nil
			}
		}
		time.Sleep(5 * time.Second)
	}
	return nil, fmt.Errorf("timed out waiting for trial benchmark")
}

func (r *ModelOptimizationReconciler) saveTrials(nn types.NamespacedName, current int, trials []v1alpha1.OptimizationTrialResult, msg string) {
	var latest v1alpha1.ModelOptimization
	if err := r.Get(context.Background(), nn, &latest); err != nil {
		return
	}
	latest.Status.CurrentTrial = current
	latest.Status.Trials = trials
	latest.Status.Message = msg
	_ = r.Status().Update(context.Background(), &latest)
}

func (r *ModelOptimizationReconciler) failOpt(nn types.NamespacedName, msg string) {
	var latest v1alpha1.ModelOptimization
	if err := r.Get(context.Background(), nn, &latest); err != nil {
		return
	}
	latest.Status.Phase = "Failed"
	latest.Status.Message = msg
	_ = r.Status().Update(context.Background(), &latest)
}

func (r *ModelOptimizationReconciler) cleanupOrphanTrialModels(ctx context.Context, ns, optName string) {
	var list v1alpha1.ModelList
	if err := r.List(ctx, &list, client.InNamespace(ns), client.MatchingLabels{"kubeocto.io/optimization": optName}); err != nil {
		return
	}
	if len(list.Items) == 0 {
		return
	}
	for i := range list.Items {
		_ = r.Delete(ctx, &list.Items[i])
	}
	// Give Kubernetes a brief window to start terminating orphaned trial pods so GPU memory frees up.
	time.Sleep(3 * time.Second)
}

func (r *ModelOptimizationReconciler) injectNodeTolerations(ctx context.Context, ns, serverRef string, podSpec *corev1.PodSpec) {
	if serverRef == "" || podSpec == nil {
		return
	}
	var srv v1alpha1.ModelServer
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: serverRef}, &srv); err != nil || srv.Spec.Kubernetes == nil || srv.Spec.Kubernetes.NodeName == "" {
		return
	}
	var node corev1.Node
	if err := r.Get(ctx, types.NamespacedName{Name: srv.Spec.Kubernetes.NodeName}, &node); err != nil {
		return
	}
	for _, t := range node.Spec.Taints {
		exists := false
		for _, tol := range podSpec.Tolerations {
			if tol.Key == t.Key && (tol.Effect == "" || tol.Effect == t.Effect) {
				exists = true
				break
			}
		}
		if !exists {
			podSpec.Tolerations = append(podSpec.Tolerations, corev1.Toleration{
				Key:      t.Key,
				Operator: corev1.TolerationOpEqual,
				Value:    t.Value,
				Effect:   t.Effect,
			})
		}
	}
}

func patchPortArg(args []string, port int32) []string {
	pStr := strconv.Itoa(int(port))
	out := make([]string, 0, len(args)+2)
	found := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--port" && i+1 < len(args) {
			out = append(out, "--port", pStr)
			i++
			found = true
			continue
		}
		if strings.HasPrefix(a, "--port=") {
			out = append(out, "--port="+pStr)
			found = true
			continue
		}
		out = append(out, a)
	}
	if !found {
		out = append(out, "--port", pStr)
	}
	return out
}

func (r *ModelOptimizationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelOptimization{}, builder.WithPredicates(modelOptimizationPredicates())).
		Complete(r)
}

