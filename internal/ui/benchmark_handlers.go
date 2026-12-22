package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/artifacts"
)

func (s *Server) handleListBenchmarks(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	var list v1alpha1.ModelBenchmarkList
	var opts []client.ListOption
	if ns != "" && ns != "all" {
		opts = append(opts, client.InNamespace(ns))
	}
	if err := s.Client.List(r.Context(), &list, opts...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].CreationTimestamp.After(list.Items[j].CreationTimestamp.Time)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": list.Items})
}

type createBenchmarkRequest struct {
	Namespace          string                             `json:"namespace"`
	Name               string                             `json:"name,omitempty"`
	ModelRef           string                             `json:"modelRef"`
	ServerRef          string                             `json:"serverRef,omitempty"`
	Suite              string                             `json:"suite,omitempty"`
	Tag                string                             `json:"tag,omitempty"`
	Concurrency        []int                              `json:"concurrency,omitempty"`
	PromptTokens       int                                `json:"promptTokens,omitempty"`
	OutputTokens       int                                `json:"outputTokens,omitempty"`
	ReqsPerLevel       int                                `json:"requestsPerLevel,omitempty"`
	WarmupRequests     int                                `json:"warmupRequests,omitempty"`
	DomainSplitC1      bool                               `json:"domainSplitC1,omitempty"`
	IncludeReasoningC1 bool                               `json:"includeReasoningC1,omitempty"`
	ScrapeMTPMetrics   *bool                              `json:"scrapeMTPMetrics,omitempty"`
	LongContext        *v1alpha1.BenchmarkLongContextSpec `json:"longContext,omitempty"`
	Depth              string                             `json:"depth,omitempty"`
	Categories         []string                           `json:"categories,omitempty"`
	ContextLengths     []int                              `json:"contextLengths,omitempty"`
	LMEvalTasks        []string                           `json:"lmEvalTasks,omitempty"`
	LMEvalLimit        int                                `json:"lmEvalLimit,omitempty"`
	LMEvalMaxGenToks   int                                `json:"lmEvalMaxGenToks,omitempty"`
	LMEvalImage        string                             `json:"lmEvalImage,omitempty"`
	LMEvalCachePVC     string                             `json:"lmEvalCachePVC,omitempty"`
	CacheRef           *v1alpha1.CacheRefSpec             `json:"cacheRef,omitempty"`
	IncludePerf        *bool                              `json:"includePerf,omitempty"`
	Schedule           string                             `json:"schedule,omitempty"`
	HistoryLimit       *int32                             `json:"historyLimit,omitempty"`
	KVCache            *v1alpha1.BenchmarkKVCacheSpec     `json:"kvCache,omitempty"`
	Workload           *v1alpha1.BenchmarkWorkloadSpec    `json:"workload,omitempty"`
	Runner             *v1alpha1.BenchmarkRunnerSpec      `json:"runner,omitempty"`
}

func (s *Server) handleCreateBenchmark(w http.ResponseWriter, r *http.Request) {
	var req createBenchmarkRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Namespace == "" || req.ModelRef == "" {
		writeErr(w, http.StatusBadRequest, "namespace and modelRef are required")
		return
	}
	b := buildBenchmarkFromCreateRequest(req)
	if err := s.Client.Create(r.Context(), b); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func buildBenchmarkFromCreateRequest(req createBenchmarkRequest) *v1alpha1.ModelBenchmark {
	suite := req.Suite
	if suite == "" {
		suite = "standard"
	}
	name := req.Name
	if name == "" {
		name = defaultBenchmarkName(req.ModelRef, req.ServerRef)
	}

	b := &v1alpha1.ModelBenchmark{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: req.Namespace},
		Spec: v1alpha1.ModelBenchmarkSpec{
			ModelRef:     req.ModelRef,
			ServerRef:    req.ServerRef,
			Suite:        suite,
			Tag:          req.Tag,
			Schedule:     strings.TrimSpace(req.Schedule),
			HistoryLimit: req.HistoryLimit,
			KVCache:      req.KVCache,
			Workload:     req.Workload,
			Runner:       req.Runner,
		},
	}
	if hasCustomPerfSpec(req) {
		b.Spec.Performance = &v1alpha1.BenchmarkPerfSpec{
			Concurrency: req.Concurrency, PromptTokens: req.PromptTokens, OutputTokens: req.OutputTokens,
			RequestsPerLevel: req.ReqsPerLevel, WarmupRequests: req.WarmupRequests,
			DomainSplitC1: req.DomainSplitC1, IncludeReasoningC1: req.IncludeReasoningC1, ScrapeMTPMetrics: req.ScrapeMTPMetrics,
		}
	}
	if req.LongContext != nil && req.LongContext.Enabled {
		b.Spec.LongContext = req.LongContext
	}
	if req.Depth != "" || len(req.Categories) > 0 || len(req.ContextLengths) > 0 {
		b.Spec.Quality = &v1alpha1.BenchmarkQualitySpec{
			Depth: req.Depth, Categories: req.Categories, ContextLengths: req.ContextLengths,
		}
	}
	if req.CacheRef != nil && strings.TrimSpace(req.CacheRef.Name) != "" {
		b.Spec.CacheRef = req.CacheRef
	}
	if suite == "lm-eval" {
		b.Spec.LMEval = &v1alpha1.BenchmarkLMEvalSpec{
			Tasks: req.LMEvalTasks, Limit: req.LMEvalLimit, MaxGenToks: req.LMEvalMaxGenToks,
			Image: req.LMEvalImage, CachePVC: req.LMEvalCachePVC, IncludePerf: req.IncludePerf,
		}
		if b.Spec.Timeout == "" {
			b.Spec.Timeout = "2h"
		}
	}
	return b
}

func defaultBenchmarkName(modelRef, serverRef string) string {
	base := strings.ToLower(strings.ReplaceAll(modelRef, ".", "-"))
	if serverRef != "" {
		base += "-" + strings.ToLower(strings.ReplaceAll(serverRef, ".", "-"))
	}
	if len(base) > 42 {
		base = base[:42]
	}
	base = strings.TrimRight(base, "-")
	return fmt.Sprintf("%s-%s", base, time.Now().UTC().Format("0102-150405"))
}

func hasCustomPerfSpec(req createBenchmarkRequest) bool {
	return len(req.Concurrency) > 0 || req.PromptTokens > 0 || req.OutputTokens > 0 ||
		req.ReqsPerLevel > 0 || req.DomainSplitC1 || req.IncludeReasoningC1 || req.ScrapeMTPMetrics != nil
}

func (s *Server) handleArtifactsConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.DefaultS3
	resp := map[string]any{
		"configured":      cfg.Enabled(),
		"mode":            "none",
		"secretName":      cfg.SecretName,
		"secretNamespace": cfg.SecretNamespace,
		"endpoint":        cfg.Endpoint,
		"bucket":          cfg.Bucket,
		"prefix":          cfg.Prefix,
		"region":          cfg.Region,
		"autoUpload":      cfg.AutoUpload,
		"saveTelemetry":   cfg.SaveTelemetry,
		"telemetryFormat": cfg.ResolvedTelemetryFormat(),
	}
	if cfg.Enabled() {
		mode := "s3"
		if cfg.SecretName != "" {
			ns := cfg.SecretNamespace
			if ns == "" {
				ns = "kubeocto-system"
			}
			var sec corev1.Secret
			if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: cfg.SecretName}, &sec); err == nil {
				if _, isCosi := sec.Data["BucketInfo"]; isCosi {
					mode = "cosi"
				}
				merged := artifacts.ParseSecretToS3Config(sec.Data, artifacts.S3Config{
					Endpoint: cfg.Endpoint,
					Bucket:   cfg.Bucket,
					Prefix:   cfg.Prefix,
					Region:   cfg.Region,
				})
				resp["endpoint"] = merged.Endpoint
				resp["bucket"] = merged.Bucket
				resp["region"] = merged.Region
			}
		}
		resp["mode"] = mode
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBenchmarkReport(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var b v1alpha1.ModelBenchmark
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-results.json"`, name))
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"benchmark": b.Name,
			"namespace": b.Namespace,
			"model":     b.Spec.ModelRef,
			"suite":     b.Spec.Suite,
			"status":    b.Status,
		})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(artifacts.RenderHTMLReport(&b))
}

func (s *Server) handleDeleteBenchmark(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var b v1alpha1.ModelBenchmark
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &b); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.Client.Delete(r.Context(), &b); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}
