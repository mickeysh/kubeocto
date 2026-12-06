package benchmark

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/kubeocto/kubeocto/internal/artifacts"
)

type sampleCollectorKey struct{}

// SampleCollector records per-request telemetry samples safely across concurrent benchmark workers.
type SampleCollector struct {
	mu      sync.Mutex
	base    artifacts.RequestSample
	seq     atomic.Int32
	samples []artifacts.RequestSample
}

// NewSampleCollector creates a collector pre-populated with benchmark/model/server metadata.
func NewSampleCollector(base artifacts.RequestSample) *SampleCollector {
	return &SampleCollector{base: base}
}

// Record appends one per-request telemetry sample, inheriting default benchmark metadata when empty.
func (c *SampleCollector) Record(s artifacts.RequestSample) {
	if c == nil {
		return
	}
	if s.Benchmark == "" {
		s.Benchmark = c.base.Benchmark
	}
	if s.Namespace == "" {
		s.Namespace = c.base.Namespace
	}
	if s.Model == "" {
		s.Model = c.base.Model
	}
	if s.Server == "" {
		s.Server = c.base.Server
	}
	if s.Engine == "" {
		s.Engine = c.base.Engine
	}
	if s.Suite == "" {
		s.Suite = c.base.Suite
	}
	if s.RequestID == 0 {
		s.RequestID = c.seq.Add(1)
	}
	if s.StartedAtMs == 0 {
		s.StartedAtMs = artifacts.NowUnixMilli()
	}
	c.mu.Lock()
	c.samples = append(c.samples, s)
	c.mu.Unlock()
}

// Samples returns a snapshot slice of all collected per-request samples.
func (c *SampleCollector) Samples() []artifacts.RequestSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]artifacts.RequestSample, len(c.samples))
	copy(out, c.samples)
	return out
}

// WithSampleCollector attaches a SampleCollector to ctx for downstream benchmark runners.
func WithSampleCollector(ctx context.Context, c *SampleCollector) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, sampleCollectorKey{}, c)
}

// RecordSample records a per-request telemetry sample if a SampleCollector is attached to ctx.
func RecordSample(ctx context.Context, s artifacts.RequestSample) {
	if ctx == nil {
		return
	}
	if c, ok := ctx.Value(sampleCollectorKey{}).(*SampleCollector); ok && c != nil {
		c.Record(s)
	}
}
