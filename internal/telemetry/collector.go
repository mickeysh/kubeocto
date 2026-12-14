package telemetry

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/drivers"
)

// Sample is a single point-in-time telemetry observation for a Model.
type Sample struct {
	Timestamp int64   `json:"ts"`
	KVPct     float64 `json:"kvPct"`
	TokPerSec float64 `json:"tokPerSec"`
	Running   int     `json:"running"`
	Waiting   int     `json:"waiting"`
}

// ServerMemory summarizes live memory capacity and free headroom for a ModelServer.
type ServerMemory struct {
	Namespace string  `json:"namespace"`
	Name      string  `json:"name"`
	Type      string  `json:"type"`
	TotalGiB  float64 `json:"totalGiB"`
	UsedGiB   float64 `json:"usedGiB"`
	FreeGiB   float64 `json:"freeGiB"`
	Source    string  `json:"source"`
}

// ModelSeries holds the rolling telemetry ring buffer for a single Model.
type ModelSeries struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Samples   []Sample `json:"samples"`
}

// Snapshot is the JSON payload returned by GET /api/v1/telemetry.
type Snapshot struct {
	Servers map[string]ServerMemory `json:"servers"`
	Models  map[string]ModelSeries  `json:"models"`
}

// VLLMMetrics holds parsed Prometheus gauges/counters from a vLLM /metrics scrape.
type VLLMMetrics struct {
	KVPct            float64
	HasKV            bool
	Running          int
	Waiting          int
	GenerationTokens float64
	HasGenTokens     bool
}

type genCounterState struct {
	tokens float64
	at     time.Time
}

// Collector periodically polls K8s nodes, oMLX servers, and vLLM /metrics into an in-memory ring buffer.
type Collector struct {
	Client     client.Client
	Interval   time.Duration
	MaxSamples int

	mu          sync.RWMutex
	servers     map[string]ServerMemory
	models      map[string]*ModelSeries
	prevGenToks map[string]genCounterState
	httpClient  *http.Client
}

// NewCollector creates a telemetry Collector with sensible defaults (10s poll, 60 samples = 10 min).
func NewCollector(c client.Client) *Collector {
	return &Collector{
		Client:      c,
		Interval:    10 * time.Second,
		MaxSamples:  60,
		servers:     make(map[string]ServerMemory),
		models:      make(map[string]*ModelSeries),
		prevGenToks: make(map[string]genCounterState),
		httpClient:  &http.Client{Timeout: 2 * time.Second},
	}
}

// Start runs the background polling loop until ctx is cancelled (implements manager.Runnable).
func (c *Collector) Start(ctx context.Context) error {
	if c.Interval <= 0 {
		c.Interval = 10 * time.Second
	}
	if c.MaxSamples <= 0 {
		c.MaxSamples = 60
	}
	c.PollOnce(ctx)
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			c.PollOnce(ctx)
		}
	}
}

// Snapshot returns a copy of the latest telemetry filtered by namespace (or all when namespace is "" or "all").
func (c *Collector) Snapshot(namespace string) Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := Snapshot{
		Servers: make(map[string]ServerMemory),
		Models:  make(map[string]ModelSeries),
	}
	filter := namespace != "" && namespace != "all"
	for k, v := range c.servers {
		if filter && v.Namespace != namespace {
			continue
		}
		out.Servers[k] = v
	}
	for k, v := range c.models {
		if filter && v.Namespace != namespace {
			continue
		}
		cp := make([]Sample, len(v.Samples))
		copy(cp, v.Samples)
		out.Models[k] = ModelSeries{
			Namespace: v.Namespace,
			Name:      v.Name,
			Samples:   cp,
		}
	}
	return out
}

// PollOnce performs one collection cycle across ModelServers, Nodes, Pods, and ready Models.
func (c *Collector) PollOnce(ctx context.Context) {
	if c.Client == nil {
		return
	}
	var srvList v1alpha1.ModelServerList
	if err := c.Client.List(ctx, &srvList); err != nil {
		return
	}
	var mdlList v1alpha1.ModelList
	_ = c.Client.List(ctx, &mdlList)
	var cacheList v1alpha1.ModelCacheList
	_ = c.Client.List(ctx, &cacheList)
	var nodeList corev1.NodeList
	_ = c.Client.List(ctx, &nodeList)
	var podList corev1.PodList
	_ = c.Client.List(ctx, &podList)

	nextServers := collectServerMemorySnapshot(srvList.Items, mdlList.Items, nodeList.Items, podList.Items)
	activeModels := c.pollModelMetrics(ctx, mdlList.Items, time.Now())

	latestSamples := c.commitSnapshot(nextServers, activeModels, len(mdlList.Items))
	updatePrometheusMetrics(nextServers, mdlList.Items, latestSamples, cacheList.Items)
}

func collectServerMemorySnapshot(servers []v1alpha1.ModelServer, models []v1alpha1.Model, nodes []corev1.Node, pods []corev1.Pod) map[string]ServerMemory {
	nodesByName := make(map[string]*corev1.Node, len(nodes))
	for i := range nodes {
		nodesByName[nodes[i].Name] = &nodes[i]
	}
	nodeUsedBytes := sumNodePodMemoryBytes(pods)
	omlxUsedGiB := sumLoadedOmlxMemoryGiB(models)

	nextServers := make(map[string]ServerMemory, len(servers))
	for i := range servers {
		srv := &servers[i]
		key := srv.Namespace + "/" + srv.Name
		nextServers[key] = computeServerMemory(srv, key, nodesByName, nodeUsedBytes, omlxUsedGiB)
	}
	return nextServers
}

func sumNodePodMemoryBytes(pods []corev1.Pod) map[string]int64 {
	nodeUsedBytes := make(map[string]int64)
	for i := range pods {
		p := &pods[i]
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, ctr := range p.Spec.Containers {
			req := ctr.Resources.Requests.Memory().Value()
			if req == 0 {
				req = ctr.Resources.Limits.Memory().Value()
			}
			nodeUsedBytes[p.Spec.NodeName] += req
		}
	}
	return nodeUsedBytes
}

func sumLoadedOmlxMemoryGiB(models []v1alpha1.Model) map[string]float64 {
	omlxUsedGiB := make(map[string]float64)
	for i := range models {
		m := &models[i]
		if !m.Status.Loaded {
			continue
		}
		sz := parseGiB(m.Status.Size)
		if sz <= 0 {
			continue
		}
		for _, ref := range m.Spec.ResolvedServerRefs() {
			omlxUsedGiB[m.Namespace+"/"+ref] += sz
		}
	}
	return omlxUsedGiB
}

func computeServerMemory(srv *v1alpha1.ModelServer, key string, nodesByName map[string]*corev1.Node, nodeUsedBytes map[string]int64, omlxUsedGiB map[string]float64) ServerMemory {
	sm := ServerMemory{Namespace: srv.Namespace, Name: srv.Name, Type: string(srv.Spec.Type)}
	if srv.Spec.Type == v1alpha1.ServerTypeKubernetes && srv.Spec.Kubernetes != nil {
		if node, ok := nodesByName[srv.Spec.Kubernetes.NodeName]; ok {
			totalB := node.Status.Allocatable.Memory().Value()
			if totalB == 0 {
				totalB = node.Status.Capacity.Memory().Value()
			}
			usedB := nodeUsedBytes[node.Name]
			sm.TotalGiB = round1(float64(totalB) / (1024 * 1024 * 1024))
			sm.UsedGiB = round1(float64(usedB) / (1024 * 1024 * 1024))
			sm.FreeGiB = round1(math.Max(0, sm.TotalGiB-sm.UsedGiB))
			sm.Source = "node-allocatable"
		}
		return sm
	}
	total, used := parseServerMemoryString(srv.Status.Memory)
	if used == 0 {
		used = omlxUsedGiB[key]
	}
	sm.TotalGiB = round1(total)
	sm.UsedGiB = round1(used)
	if total > 0 {
		sm.FreeGiB = round1(math.Max(0, total-used))
	}
	sm.Source = "omlx-status"
	if srv.Spec.Type == v1alpha1.ServerTypeTensorFold {
		sm.Source = "tensorfold-status"
	}
	return sm
}

func (c *Collector) pollModelMetrics(ctx context.Context, models []v1alpha1.Model, now time.Time) map[string]bool {
	activeModels := make(map[string]bool)
	for i := range models {
		m := &models[i]
		if !m.Status.Ready || !m.Status.Loaded {
			continue
		}
		key := m.Namespace + "/" + m.Name
		activeModels[key] = true
		sample := c.collectSingleModelSample(ctx, m, key, now)
		c.appendModelSample(m.Namespace, m.Name, key, sample)
	}
	return activeModels
}

func (c *Collector) collectSingleModelSample(ctx context.Context, m *v1alpha1.Model, key string, now time.Time) Sample {
	sample := Sample{Timestamp: now.Unix()}
	drv := drivers.Get(m.Spec.Engine)
	caps := drv.Capabilities()
	if !caps.SupportsMetrics || caps.MetricsPath == "" {
		if m.Status.KVCacheUsage != "" {
			sample.KVPct = round1(parsePercent(m.Status.KVCacheUsage))
		}
		return sample
	}

	var kvSum, genSum float64
	var kvN, runSum, waitSum int
	var hasGen bool
	for _, st := range m.Status.Servers {
		if !st.Ready || st.Address == "" {
			continue
		}
		var url string
		if strings.HasPrefix(st.Address, "http://") || strings.HasPrefix(st.Address, "https://") {
			url = strings.TrimRight(st.Address, "/") + caps.MetricsPath
		} else if m.Spec.Port > 0 {
			url = fmt.Sprintf("http://%s:%d%s", st.Address, m.Spec.Port, caps.MetricsPath)
		} else {
			continue
		}
		vm, ok := c.scrapeDriverMetrics(ctx, url, drv)
		if !ok {
			continue
		}
		if vm.HasKV {
			kvSum += vm.KVPct
			kvN++
		}
		runSum += vm.Running
		waitSum += vm.Waiting
		if vm.HasGenTokens {
			genSum += vm.GenerationTokens
			hasGen = true
		}
	}
	if kvN > 0 {
		sample.KVPct = round1(kvSum / float64(kvN))
	}
	sample.Running = runSum
	sample.Waiting = waitSum
	if hasGen {
		sample.TokPerSec = c.computeGenTokPerSec(key, genSum, now)
	}
	return sample
}

func (c *Collector) computeGenTokPerSec(key string, genSum float64, now time.Time) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var tokPerSec float64
	if prev, ok := c.prevGenToks[key]; ok {
		dt := now.Sub(prev.at).Seconds()
		if dt > 0.5 && genSum >= prev.tokens {
			tokPerSec = round1((genSum - prev.tokens) / dt)
		}
	}
	c.prevGenToks[key] = genCounterState{tokens: genSum, at: now}
	return tokPerSec
}

func (c *Collector) appendModelSample(ns, name, key string, sample Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	series, ok := c.models[key]
	if !ok {
		series = &ModelSeries{Namespace: ns, Name: name}
		c.models[key] = series
	}
	series.Samples = append(series.Samples, sample)
	if len(series.Samples) > c.MaxSamples {
		series.Samples = series.Samples[len(series.Samples)-c.MaxSamples:]
	}
}

func (c *Collector) commitSnapshot(nextServers map[string]ServerMemory, activeModels map[string]bool, modelHint int) map[string]Sample {
	latestSamples := make(map[string]Sample, modelHint)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.servers = nextServers
	for k := range c.models {
		if !activeModels[k] {
			delete(c.models, k)
			delete(c.prevGenToks, k)
		} else if len(c.models[k].Samples) > 0 {
			latestSamples[k] = c.models[k].Samples[len(c.models[k].Samples)-1]
		}
	}
	return latestSamples
}

func (c *Collector) scrapeDriverMetrics(ctx context.Context, metricsURL string, drv drivers.EngineDriver) (drivers.EngineMetrics, bool) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, metricsURL, nil)
	if err != nil {
		return drivers.EngineMetrics{}, false
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return drivers.EngineMetrics{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return drivers.EngineMetrics{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return drivers.EngineMetrics{}, false
	}
	return drv.ParseMetrics(string(raw)), true
}

func (c *Collector) scrapeVLLM(ctx context.Context, metricsURL string) (VLLMMetrics, bool) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, metricsURL, nil)
	if err != nil {
		return VLLMMetrics{}, false
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return VLLMMetrics{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return VLLMMetrics{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return VLLMMetrics{}, false
	}
	return ParseVLLMMetrics(string(raw)), true
}

// ParseVLLMMetrics parses Prometheus text exposition output from vLLM /metrics.
func ParseVLLMMetrics(raw string) VLLMMetrics {
	var out VLLMMetrics
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		metricName := fields[0]
		if idx := strings.IndexByte(metricName, '{'); idx >= 0 {
			metricName = metricName[:idx]
		}
		val, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		switch metricName {
		case "vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc":
			// vLLM reports 0..1 ratio; normalize to 0..100%.
			if val <= 1.0 {
				out.KVPct = val * 100.0
			} else {
				out.KVPct = val
			}
			out.HasKV = true
		case "vllm:num_requests_running":
			out.Running += int(math.Round(val))
		case "vllm:num_requests_waiting":
			out.Waiting += int(math.Round(val))
		case "vllm:generation_tokens_total":
			out.GenerationTokens += val
			out.HasGenTokens = true
		}
	}
	return out
}

var numRe = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)`)

func parseGiB(s string) float64 {
	m := numRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "mib") || strings.Contains(low, "mb"):
		return v / 1024.0
	case strings.Contains(low, "tib") || strings.Contains(low, "tb"):
		return v * 1024.0
	default:
		return v
	}
}

func parseServerMemoryString(s string) (total, used float64) {
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		return parseGiB(parts[1]), parseGiB(parts[0])
	}
	return parseGiB(s), 0
}

func parsePercent(s string) float64 {
	m := numRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}
