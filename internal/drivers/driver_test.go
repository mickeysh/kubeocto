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
	if len(All()) < 5 {
		t.Fatalf("expected at least 5 registered drivers, got %d", len(All()))
	}

	tf := Get("tensorfold")
	if tf.Name() != "tensorfold" || !tf.Capabilities().SupportsMetrics || !tf.Capabilities().SupportsSpecDecode || tf.Capabilities().DefaultPort != 8080 {
		t.Fatalf("unexpected tensorfold driver: %+v", tf.Capabilities())
	}
	tfProm := `
tensorfold:kv_cache_usage_perc{model="qwen4-35b-a3b"} 0.35
tensorfold:num_requests_running{model="qwen4-35b-a3b"} 2
tensorfold:num_requests_waiting{model="qwen4-35b-a3b"} 1
tensorfold:generation_tokens_total{model="qwen4-35b-a3b"} 4096
tensorfold:prefix_cache_hit_rate{model="qwen4-35b-a3b"} 0.84
`
	tfm := tf.ParseMetrics(tfProm)
	if !tfm.HasKV || tfm.KVPct < 34.9 || tfm.KVPct > 35.1 || tfm.Running != 2 || tfm.Waiting != 1 || !tfm.HasGenTokens || tfm.GenerationTokens != 4096 || !tfm.HasCacheHitRate || tfm.CacheHitRatePct < 83.9 {
		t.Fatalf("unexpected tensorfold metrics: %+v", tfm)
	}

	// TensorFold v1.4.4 native Prometheus format (prompt_cache_bytes / budget + requests_running/waiting)
	tfNativeProm := `
tensorfold:requests_running 3
tensorfold:requests_waiting 1
tensorfold:prompt_cache_bytes 1000
tensorfold:prompt_cache_budget_bytes 4000
tensorfold:prompt_tokens_total 200
tensorfold:prompt_tokens_cached_total 50
`
	tfnm := tf.ParseMetrics(tfNativeProm)
	if !tfnm.HasKV || tfnm.KVPct < 24.9 || tfnm.KVPct > 25.1 || tfnm.Running != 3 || tfnm.Waiting != 1 || !tfnm.HasCacheHitRate || tfnm.CacheHitRatePct < 24.9 || tfnm.CacheHitRatePct > 25.1 {
		t.Fatalf("unexpected tensorfold v1.4.4 native metrics: %+v", tfnm)
	}
}
