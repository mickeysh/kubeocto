package artifacts

import (
	"bytes"
	"fmt"
	"html"
	"sort"
	"time"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
)

// RenderHTMLReport renders a self-contained, zero-CDN HTML report for a completed ModelBenchmark.
func RenderHTMLReport(bench *v1alpha1.ModelBenchmark) []byte {
	if bench == nil {
		return nil
	}
	var buf bytes.Buffer
	st := bench.Status
	hw := st.Hardware
	if hw == nil {
		hw = &v1alpha1.BenchmarkHardwareSnapshot{}
	}
	e := html.EscapeString
	title := fmt.Sprintf("KubeOcto Benchmark Report — %s (%s)", bench.Spec.ModelRef, bench.Name)
	genAt := time.Now().UTC().Format(time.RFC3339)

	fmt.Fprintf(&buf, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>%s</title>
<style>
  :root { --navy:#181F36; --teal:#2A929D; --orange:#DF6220; --ok:#10B981; --err:#EF4444; --bg:#0F172A; --card:#1E293B; --border:#334155; --text:#F8FAFC; --muted:#94A3B8; }
  * { box-sizing:border-box; }
  body { margin:0; padding:28px; background:var(--bg); color:var(--text); font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif; font-size:14px; line-height:1.5; }
  .wrap { max-width:980px; margin:0 auto; display:flex; flex-direction:column; gap:18px; }
  .head { display:flex; justify-content:space-between; align-items:flex-start; flex-wrap:wrap; gap:12px; padding-bottom:14px; border-bottom:1px solid var(--border); }
  h1 { margin:0; font-size:20px; }
  .sub { color:var(--muted); font-size:12px; font-family:ui-monospace,SFMono-Regular,Menlo,monospace; margin-top:4px; }
  .pill { display:inline-block; padding:3px 10px; border-radius:999px; font-size:12px; font-weight:600; background:rgba(42,146,157,.18); color:var(--teal); }
  .grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(180px,1fr)); gap:12px; }
  .card { background:var(--card); border:1px solid var(--border); border-radius:10px; padding:14px 16px; }
  .kpi-lbl { color:var(--muted); font-size:11px; text-transform:uppercase; letter-spacing:.04em; }
  .kpi-val { font-size:22px; font-weight:700; font-family:ui-monospace,SFMono-Regular,Menlo,monospace; margin-top:4px; }
  h2 { margin:0 0 10px; font-size:14px; color:var(--teal); text-transform:uppercase; letter-spacing:.04em; }
  table { width:100%%; border-collapse:collapse; font-size:12.5px; font-family:ui-monospace,SFMono-Regular,Menlo,monospace; }
  th, td { text-align:left; padding:8px 10px; border-bottom:1px solid var(--border); }
  th { color:var(--muted); font-family:inherit; font-size:11px; text-transform:uppercase; }
  .ok { color:var(--ok); font-weight:700; }
  .err { color:var(--err); }
  .teal { color:var(--teal); font-weight:700; }
  .orange { color:var(--orange); font-weight:700; }
  .foot { color:var(--muted); font-size:11px; text-align:center; padding-top:8px; }
</style>
</head>
<body>
<div class="wrap">
  <div class="head">
    <div>
      <h1>%s</h1>
      <div class="sub">ModelBenchmark/%s/%s · Suite: %s · Server: %s (%s) · Duration: %s</div>
    </div>
    <span class="pill">%s</span>
  </div>
`, e(title), e(bench.Spec.ModelRef), e(bench.Namespace), e(bench.Name), e(bench.Spec.Suite), e(hw.Server), e(hw.Engine), e(st.Duration), e(st.Phase))

	// Top KPIs (adaptive to suite)
	buf.WriteString(`<div class="grid">`)
	if kv := st.KVCache; kv != nil && len(kv.Points) > 0 {
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Tier</div><div class="kpi-val teal">%s</div></div>`, e(kv.TierLabel))
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Avg Speedup</div><div class="kpi-val ok">%.2fx</div></div>`, kv.AvgSpeedupFactor)
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Prefill Saved</div><div class="kpi-val teal">%.1f%%</div></div>`, kv.AvgPrefillSavedPct)
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Peak Retrieval</div><div class="kpi-val">%.0f t/s</div></div>`, kv.PeakRetrievalTokPerS)
	} else if wl := st.Workload; wl != nil && wl.TotalRequests > 0 {
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Profile</div><div class="kpi-val orange">%s</div></div>`, e(wl.Profile))
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">SLO Goodput</div><div class="kpi-val teal">%.2f r/s</div></div>`, wl.GoodputRPS)
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">SLO Compliance</div><div class="kpi-val">%.1f%%</div></div>`, wl.SLOCompliancePct)
		fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Succeeded</div><div class="kpi-val">%d / %d</div></div>`, wl.SuccessfulRequests, wl.TotalRequests)
	} else {
		if ql := st.Quality; ql != nil && ql.TotalCount > 0 {
			fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Quality</div><div class="kpi-val ok">%.1f%%</div></div>`, ql.OverallScore)
		}
		if p := st.Performance; p != nil {
			fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Decode (c=1)</div><div class="kpi-val teal">%.1f t/s</div></div>`, p.SingleStreamTokPerSec)
			fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">Peak Throughput</div><div class="kpi-val">%.0f t/s</div></div>`, p.PeakTokPerSec)
			fmt.Fprintf(&buf, `<div class="card"><div class="kpi-lbl">TTFT p50 / p95</div><div class="kpi-val">%.0f / %.0f ms</div></div>`, p.TTFTP50Ms, p.TTFTP95Ms)
		}
	}
	buf.WriteString(`</div>`)

	// KV-Cache Table
	if kv := st.KVCache; kv != nil && len(kv.Points) > 0 {
		buf.WriteString(`<div class="card"><h2>KV-Cache Tier Breakdown</h2><table><thead><tr><th>Context</th><th>Cold TTFT</th><th>Warm TTFT</th><th>Speedup</th><th>Prefill Saved</th><th>Retrieval</th></tr></thead><tbody>`)
		for _, pt := range kv.Points {
			fmt.Fprintf(&buf, `<tr><td>%dK</td><td class="err">%.0f ms</td><td class="ok">%.0f ms</td><td class="teal">%.1fx</td><td>%.1f%%</td><td>%.0f t/s</td></tr>`,
				pt.ContextTokens/1024, pt.ColdTTFTMs, pt.WarmTTFTMs, pt.SpeedupFactor, pt.PrefillSavedPct, pt.RetrievalTokPerSec)
		}
		buf.WriteString(`</tbody></table></div>`)
	}

	// Workload Table
	if wl := st.Workload; wl != nil && wl.TotalRequests > 0 {
		buf.WriteString(`<div class="card"><h2>Realistic Workload &amp; SLO Breakdown</h2><table><thead><tr><th>Metric</th><th>Value</th></tr></thead><tbody>`)
		fmt.Fprintf(&buf, `<tr><td>TTFT p50 / p95</td><td>%.0f ms / %.0f ms</td></tr>`, wl.TTFTP50Ms, wl.TTFTP95Ms)
		fmt.Fprintf(&buf, `<tr><td>TPOT p50 / p95</td><td>%.1f ms / %.1f ms</td></tr>`, wl.TPOTP50Ms, wl.TPOTP95Ms)
		fmt.Fprintf(&buf, `<tr><td>SLO Met / Succeeded / Total</td><td>%d / %d / %d</td></tr>`, wl.SLOMetRequests, wl.SuccessfulRequests, wl.TotalRequests)
		fmt.Fprintf(&buf, `<tr><td>Output Tokens Total</td><td>%d</td></tr>`, wl.OutputTokensTotal)
		if wl.EnergyJPerToken > 0 || wl.CostPer1MTokensUSD > 0 {
			fmt.Fprintf(&buf, `<tr><td>Energy / Cost</td><td>%.3f J/tok · $%.3f / 1M output tokens</td></tr>`, wl.EnergyJPerToken, wl.CostPer1MTokensUSD)
		}
		buf.WriteString(`</tbody></table></div>`)
	}

	// Performance Concurrency Scaling
	if p := st.Performance; p != nil && len(p.Levels) > 0 {
		buf.WriteString(`<div class="card"><h2>Concurrency Scaling</h2><table><thead><tr><th>Concurrency</th><th>Aggregate (t/s)</th><th>Single (t/s)</th><th>TTFT p50</th><th>Completed / Errors</th></tr></thead><tbody>`)
		for _, lv := range p.Levels {
			fmt.Fprintf(&buf, `<tr><td>c=%d</td><td class="teal">%.1f</td><td>%.1f</td><td>%.0f ms</td><td>%d / %d</td></tr>`,
				lv.Concurrency, lv.TotalTokPerS, lv.SingleTokPerS, lv.TTFTP50Ms, lv.Completed, lv.Errors)
		}
		buf.WriteString(`</tbody></table></div>`)
	}

	// Quality Categories
	if ql := st.Quality; ql != nil && len(ql.Categories) > 0 {
		buf.WriteString(`<div class="card"><h2>Quality Categories</h2><table><thead><tr><th>Category</th><th>Passed / Total</th><th>Score</th></tr></thead><tbody>`)
		keys := make([]string, 0, len(ql.Categories))
		for k := range ql.Categories {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := ql.Categories[k]
			fmt.Fprintf(&buf, `<tr><td>%s</td><td>%d / %d</td><td class="ok">%.1f%%</td></tr>`, e(k), c.Passed, c.Total, c.Score)
		}
		buf.WriteString(`</tbody></table></div>`)
	}

	// Hardware / Endpoint metadata
	fmt.Fprintf(&buf, `<div class="card"><h2>Hardware &amp; Provenance</h2><div class="sub">Hardware: %s · Memory: %.1f GiB · Endpoint: %s · Auth: %s</div></div>`,
		e(hw.HardwareLabel), hw.MemoryGiB, e(hw.Endpoint), e(hw.AuthSource))
	fmt.Fprintf(&buf, `<div class="foot">Generated by KubeOcto at %s</div></div></body></html>`, e(genAt))
	return buf.Bytes()
}
