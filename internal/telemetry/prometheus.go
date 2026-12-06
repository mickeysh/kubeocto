package telemetry

import (
	"strconv"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/resource"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

var (
	promRegisterOnce sync.Once

	metricModelReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_model_ready",
		Help: "1 when the Model CR is Ready, 0 otherwise.",
	}, []string{"namespace", "model", "engine"})

	metricModelKVRatio = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_model_kv_cache_usage_ratio",
		Help: "Current KV cache utilization ratio (0.0 to 1.0) for the Model.",
	}, []string{"namespace", "model", "engine"})

	metricModelTokPerSec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_model_generation_tok_per_sec",
		Help: "Estimated generation throughput in tokens/sec for the Model.",
	}, []string{"namespace", "model", "engine"})

	metricModelRequestsRunning = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_model_requests_running",
		Help: "Active running inference requests on the Model.",
	}, []string{"namespace", "model", "engine"})

	metricModelRequestsWaiting = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_model_requests_waiting",
		Help: "Queued waiting inference requests on the Model.",
	}, []string{"namespace", "model", "engine"})

	metricServerMemTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_server_memory_total_bytes",
		Help: "Total memory capacity in bytes reported for a ModelServer.",
	}, []string{"namespace", "server", "type"})

	metricServerMemFree = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_server_memory_free_bytes",
		Help: "Estimated free memory headroom in bytes for a ModelServer.",
	}, []string{"namespace", "server", "type"})

	metricCacheUsed = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_cache_used_bytes",
		Help: "Reported used bytes on a ModelCache PVC.",
	}, []string{"namespace", "cache"})

	metricCacheCapacity = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kubeocto_cache_capacity_bytes",
		Help: "Provisioned capacity bytes on a ModelCache PVC.",
	}, []string{"namespace", "cache"})
)

// RegisterPrometheusMetrics registers all KubeOcto gauges with controller-runtime's Prometheus registry.
func RegisterPrometheusMetrics() {
	promRegisterOnce.Do(func() {
		ctrlmetrics.Registry.MustRegister(
			metricModelReady,
			metricModelKVRatio,
			metricModelTokPerSec,
			metricModelRequestsRunning,
			metricModelRequestsWaiting,
			metricServerMemTotal,
			metricServerMemFree,
			metricCacheUsed,
			metricCacheCapacity,
		)
	})
}

func updatePrometheusMetrics(servers map[string]ServerMemory, models []v1alpha1.Model, latest map[string]Sample, caches []v1alpha1.ModelCache) {
	RegisterPrometheusMetrics()

	metricServerMemTotal.Reset()
	metricServerMemFree.Reset()
	const gib = 1024 * 1024 * 1024
	for _, s := range servers {
		metricServerMemTotal.WithLabelValues(s.Namespace, s.Name, s.Type).Set(s.TotalGiB * gib)
		metricServerMemFree.WithLabelValues(s.Namespace, s.Name, s.Type).Set(s.FreeGiB * gib)
	}

	metricModelReady.Reset()
	metricModelKVRatio.Reset()
	metricModelTokPerSec.Reset()
	metricModelRequestsRunning.Reset()
	metricModelRequestsWaiting.Reset()
	for i := range models {
		m := &models[i]
		engine := string(m.Spec.Engine)
		if engine == "" {
			engine = "custom"
		}
		readyVal := 0.0
		if m.Status.Ready {
			readyVal = 1.0
		}
		metricModelReady.WithLabelValues(m.Namespace, m.Name, engine).Set(readyVal)
		key := m.Namespace + "/" + m.Name
		if s, ok := latest[key]; ok {
			metricModelKVRatio.WithLabelValues(m.Namespace, m.Name, engine).Set(s.KVPct / 100.0)
			metricModelTokPerSec.WithLabelValues(m.Namespace, m.Name, engine).Set(s.TokPerSec)
			metricModelRequestsRunning.WithLabelValues(m.Namespace, m.Name, engine).Set(float64(s.Running))
			metricModelRequestsWaiting.WithLabelValues(m.Namespace, m.Name, engine).Set(float64(s.Waiting))
		}
	}

	metricCacheUsed.Reset()
	metricCacheCapacity.Reset()
	for i := range caches {
		mc := &caches[i]
		var usedBytes float64
		for _, item := range mc.Status.CachedItems {
			usedBytes += float64(item.SizeBytes)
		}
		if usedBytes == 0 && mc.Status.UsedHuman != "" {
			usedBytes = parseHumanBytes(mc.Status.UsedHuman)
		}
		metricCacheUsed.WithLabelValues(mc.Namespace, mc.Name).Set(usedBytes)
		capStr := mc.Status.Capacity
		if capStr == "" {
			capStr = mc.Spec.Storage.Size
		}
		if q, err := resource.ParseQuantity(capStr); err == nil {
			metricCacheCapacity.WithLabelValues(mc.Namespace, mc.Name).Set(float64(q.Value()))
		}
	}
}

func parseHumanBytes(s string) float64 {
	parts := strings.Fields(strings.TrimSpace(s))
	if len(parts) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(parts[0], 64)
	if err != nil {
		return 0
	}
	if len(parts) < 2 {
		return v
	}
	switch strings.ToUpper(parts[1]) {
	case "KIB", "KB", "K":
		return v * 1024
	case "MIB", "MB", "M":
		return v * 1024 * 1024
	case "GIB", "GB", "G":
		return v * 1024 * 1024 * 1024
	case "TIB", "TB", "T":
		return v * 1024 * 1024 * 1024 * 1024
	default:
		return v
	}
}
