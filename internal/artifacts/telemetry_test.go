package artifacts

import (
	"bytes"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"
)

func TestEncodeTelemetryParquetRoundTrip(t *testing.T) {
	in := []RequestSample{
		{
			Benchmark:    "bench-1",
			Namespace:    "default",
			Model:        "qwen-35b",
			Server:       "gpu-node-1",
			Engine:       "vllm",
			Suite:        "perf",
			Stage:        "perf-c4",
			Concurrency:  4,
			RequestID:    1,
			StartedAtMs:  1733500000000,
			PromptTokens: 512,
			OutputTokens: 256,
			TTFTMs:       68.4,
			TPOTMs:       9.5,
			TotalMs:      2490.9,
			TokPerS:      102.7,
			CacheHit:     false,
			SLOMet:       true,
			StatusCode:   200,
		},
		{
			Benchmark:    "bench-1",
			Namespace:    "default",
			Model:        "qwen-35b",
			Server:       "gpu-node-1",
			Engine:       "vllm",
			Suite:        "perf",
			Stage:        "perf-c4",
			Concurrency:  4,
			RequestID:    2,
			StartedAtMs:  1733500002500,
			PromptTokens: 512,
			OutputTokens: 0,
			TTFTMs:       0,
			TPOTMs:       0,
			TotalMs:      500.0,
			TokPerS:      0,
			CacheHit:     false,
			SLOMet:       false,
			StatusCode:   503,
			Error:        "service unavailable",
		},
	}

	raw, name, mime, err := EncodeTelemetry(in, "")
	if err != nil {
		t.Fatalf("EncodeTelemetry parquet failed: %v", err)
	}
	if name != "requests.parquet" || mime != "application/vnd.apache.parquet" {
		t.Fatalf("unexpected filename/mime: %s %s", name, mime)
	}
	if len(raw) < 12 || string(raw[:4]) != "PAR1" || string(raw[len(raw)-4:]) != "PAR1" {
		t.Fatalf("invalid parquet magic header/footer (len=%d)", len(raw))
	}

	pf, err := parquet.OpenFile(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open parquet buffer: %v", err)
	}
	reader := parquet.NewGenericReader[RequestSample](pf)
	defer reader.Close()

	out := make([]RequestSample, len(in))
	n, err := reader.Read(out)
	if err != nil && n != len(in) {
		t.Fatalf("read parquet rows: n=%d err=%v", n, err)
	}
	if n != 2 || out[0].Model != "qwen-35b" || out[0].TTFTMs != 68.4 || out[1].Error != "service unavailable" {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
}

func TestEncodeTelemetryJSONLAndDuckDBQuery(t *testing.T) {
	in := []RequestSample{{Benchmark: "b1", Model: "m1", TTFTMs: 42.5, SLOMet: true}}
	raw, name, mime, err := EncodeTelemetry(in, "jsonl")
	if err != nil {
		t.Fatalf("EncodeTelemetry jsonl failed: %v", err)
	}
	if name != "requests.jsonl" || mime != "application/x-ndjson" {
		t.Fatalf("unexpected jsonl filename/mime: %s %s", name, mime)
	}
	if !strings.Contains(string(raw), `"ttft_ms":42.5`) {
		t.Fatalf("unexpected jsonl content: %s", string(raw))
	}

	qParquet := BuildDuckDBQuery("s3://bucket/benchmarks/default/b1/requests.parquet")
	if !strings.Contains(qParquet, "read_parquet('s3://bucket/benchmarks/default/b1/requests.parquet')") {
		t.Fatalf("unexpected parquet duckdb query: %s", qParquet)
	}
	qJSONL := BuildDuckDBQuery("s3://bucket/benchmarks/default/b1/requests.jsonl")
	if !strings.Contains(qJSONL, "read_json_auto('s3://bucket/benchmarks/default/b1/requests.jsonl')") {
		t.Fatalf("unexpected jsonl duckdb query: %s", qJSONL)
	}
}
