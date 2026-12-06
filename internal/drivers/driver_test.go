package drivers

import "testing"

func TestSGLangAndVLLMDrivers(t *testing.T) {
	sg := Get("sglang")
	if sg.Name() != "sglang" || !sg.Capabilities().SupportsMetrics || sg.Capabilities().DefaultPort != 30000 {
		t.Fatalf("unexpected sglang driver: %+v", sg.Capabilities())
	}
	sgProm := `
# HELP sglang:token_usage KV cache token usage ratio
sglang:token_usage{model="qwen4"} 0.42
sglang:num_running_reqs{model="qwen4"} 5
sglang:num_queue_reqs{model="qwen4"} 2
sglang:generation_tokens_total{model="qwen4"} 12345
sglang:cache_hit_rate{model="qwen4"} 0.78
`
	m := sg.ParseMetrics(sgProm)
	if !m.HasKV || m.KVPct < 41.9 || m.KVPct > 42.1 || m.Running != 5 || m.Waiting != 2 || !m.HasGenTokens || m.GenerationTokens != 12345 || !m.HasCacheHitRate || m.CacheHitRatePct < 77.9 {
		t.Fatalf("unexpected sglang metrics: %+v", m)
	}

	vl := Get("vllm")
	if vl.Name() != "vllm" || !vl.Capabilities().SupportsKVOffload {
		t.Fatalf("unexpected vllm driver: %+v", vl.Capabilities())
	}
	if len(All()) < 4 {
		t.Fatalf("expected at least 4 registered drivers, got %d", len(All()))
	}
}
