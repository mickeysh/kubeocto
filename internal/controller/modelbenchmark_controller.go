package controller

import (
	"context"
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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/benchmark"
)

// ModelBenchmarkReconciler executes and persists ModelBenchmark runs.
type ModelBenchmarkReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	activeRuns sync.Map // key: ns/name -> struct{}
}

func (r *ModelBenchmarkReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var bench v1alpha1.ModelBenchmark
	if err := r.Get(ctx, req.NamespacedName, &bench); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if bench.Status.Phase == "Succeeded" || bench.Status.Phase == "Failed" {
		return ctrl.Result{}, nil
	}

	key := req.NamespacedName.String()
	if _, already := r.activeRuns.LoadOrStore(key, struct{}{}); already {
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
		r.activeRuns.Delete(key)
		return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
	}

	logger.Info("starting ModelBenchmark", "benchmark", key, "model", bench.Spec.ModelRef, "suite", bench.Spec.Suite)
	go r.executeBenchmark(req.NamespacedName)
	return ctrl.Result{}, nil
}

func (r *ModelBenchmarkReconciler) executeBenchmark(nn types.NamespacedName) {
	key := nn.String()
	defer r.activeRuns.Delete(key)

	ctx := context.Background()
	var bench v1alpha1.ModelBenchmark
	if err := r.Get(ctx, nn, &bench); err != nil {
		return
	}

	timeout := 15 * time.Minute
	if bench.Spec.Timeout != "" {
		if d, err := time.ParseDuration(bench.Spec.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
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
	}
	updateProgress(5, "Starting benchmark suite", hw, nil, nil)

	suite := strings.ToLower(strings.TrimSpace(bench.Spec.Suite))
	if suite == "" {
		suite = "standard"
	}

	runPerf := suite == "standard" || suite == "perf" || suite == "quick"
	runQual := suite == "standard" || suite == "quality" || suite == "quick"

	target := benchmark.TargetConfig{
		BaseURL:   baseURL,
		ModelID:   mdl.Spec.ModelID,
		AuthToken: authToken,
		MemoryGiB: memGiB,
	}

	var perfRes *v1alpha1.BenchmarkPerfResult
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
		}
		maxPct := 50
		if !runQual {
			maxPct = 95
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

	// 6. Execute Quality Evaluation
	if runQual {
		qualSpec := bench.Spec.Quality
		if suite == "quick" && qualSpec == nil {
			qualSpec = &v1alpha1.BenchmarkQualitySpec{
				Categories: []string{"reasoning", "json"},
			}
		}
		basePct := 5
		if runPerf {
			basePct = 50
		}
		var err error
		qualRes, err = benchmark.RunQuality(runCtx, target, qualSpec, func(step string, frac float64) {
			pct := basePct + int(frac*float64(95-basePct))
			updateProgress(pct, step, hw, perfRes, nil)
		})
		if err != nil {
			fail(fmt.Sprintf("quality evaluation failed: %v", err))
			return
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
	latest.Status.Quality = qualRes
	latest.Status.CompletedAt = &done
	if latest.Status.StartedAt != nil {
		latest.Status.Duration = time.Since(latest.Status.StartedAt.Time).Round(time.Second).String()
	}
	latest.Status.Message = "benchmark completed successfully"
	_ = r.Status().Update(ctx, &latest)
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

func (r *ModelBenchmarkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelBenchmark{}).
		Complete(r)
}
