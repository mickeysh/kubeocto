package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
)

// RequestSample represents one individual inference request recorded during a benchmark run.
// Flat schema designed for direct DuckDB / Spark / Polars SQL analytics over S3 Parquet or JSONL.
type RequestSample struct {
	Benchmark    string  `json:"benchmark" parquet:"benchmark"`
	Namespace    string  `json:"namespace" parquet:"namespace"`
	Model        string  `json:"model" parquet:"model"`
	Server       string  `json:"server" parquet:"server"`
	Engine       string  `json:"engine" parquet:"engine"`
	Suite        string  `json:"suite" parquet:"suite"`
	Stage        string  `json:"stage" parquet:"stage"`
	Concurrency  int32   `json:"concurrency" parquet:"concurrency"`
	RequestID    int32   `json:"request_id" parquet:"request_id"`
	StartedAtMs  int64   `json:"started_at_ms" parquet:"started_at_ms"`
	PromptTokens int32   `json:"prompt_tokens" parquet:"prompt_tokens"`
	OutputTokens int32   `json:"output_tokens" parquet:"output_tokens"`
	TTFTMs       float64 `json:"ttft_ms" parquet:"ttft_ms"`
	TPOTMs       float64 `json:"tpot_ms" parquet:"tpot_ms"`
	TotalMs      float64 `json:"total_ms" parquet:"total_ms"`
	TokPerS      float64 `json:"tok_per_s" parquet:"tok_per_s"`
	CacheHit     bool    `json:"cache_hit" parquet:"cache_hit"`
	SLOMet       bool    `json:"slo_met" parquet:"slo_met"`
	StatusCode   int32   `json:"status_code" parquet:"status_code"`
	Error        string  `json:"error,omitempty" parquet:"error"`
}

// NormalizeTelemetryFormat returns "parquet" (default) or "jsonl".
func NormalizeTelemetryFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jsonl", "ndjson", "json":
		return "jsonl"
	default:
		return "parquet"
	}
}

// EncodeTelemetryParquet encodes per-request samples into an Apache Parquet buffer using snappy compression.
func EncodeTelemetryParquet(samples []RequestSample) ([]byte, error) {
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[RequestSample](&buf, parquet.Compression(&parquet.Snappy))
	if len(samples) > 0 {
		if _, err := w.Write(samples); err != nil {
			_ = w.Close()
			return nil, fmt.Errorf("write parquet samples: %w", err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("close parquet writer: %w", err)
	}
	return buf.Bytes(), nil
}

// EncodeTelemetryJSONL encodes per-request samples as newline-delimited JSON (NDJSON).
func EncodeTelemetryJSONL(samples []RequestSample) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, s := range samples {
		if err := enc.Encode(s); err != nil {
			return nil, fmt.Errorf("encode jsonl sample: %w", err)
		}
	}
	return buf.Bytes(), nil
}

// EncodeTelemetry serializes samples in the requested format ("parquet" default, or "jsonl").
// Returns payload bytes, filename ("requests.parquet" or "requests.jsonl"), MIME type, and error.
func EncodeTelemetry(samples []RequestSample, format string) ([]byte, string, string, error) {
	switch NormalizeTelemetryFormat(format) {
	case "jsonl":
		b, err := EncodeTelemetryJSONL(samples)
		return b, "requests.jsonl", "application/x-ndjson", err
	default:
		b, err := EncodeTelemetryParquet(samples)
		return b, "requests.parquet", "application/vnd.apache.parquet", err
	}
}

// BuildDuckDBQuery returns a ready-to-run DuckDB SQL snippet for querying a telemetry artifact URI.
func BuildDuckDBQuery(telemetryURI string) string {
	uri := strings.TrimSpace(telemetryURI)
	if uri == "" {
		return ""
	}
	fn := "read_parquet"
	if strings.HasSuffix(strings.ToLower(uri), ".jsonl") || strings.HasSuffix(strings.ToLower(uri), ".json") {
		fn = "read_json_auto"
	}
	return fmt.Sprintf(
		"SELECT model, server, stage, concurrency,\n"+
			"       count(*) AS reqs,\n"+
			"       round(quantile_cont(ttft_ms, 0.50), 1) AS ttft_p50_ms,\n"+
			"       round(quantile_cont(ttft_ms, 0.99), 1) AS ttft_p99_ms,\n"+
			"       round(avg(tok_per_s), 1) AS avg_tok_s,\n"+
			"       round(100.0 * avg(CASE WHEN slo_met THEN 1 ELSE 0 END), 1) AS slo_pct\n"+
			"FROM %s('%s')\n"+
			"GROUP BY ALL ORDER BY concurrency;",
		fn, uri,
	)
}

// NowUnixMilli returns current UTC Unix milliseconds (helper for RequestSample.StartedAtMs).
func NowUnixMilli() int64 {
	return time.Now().UTC().UnixMilli()
}
