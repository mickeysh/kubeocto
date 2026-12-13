// KubeOcto Suite-Aware Adaptive Benchmarks Table & Compare Views
(function () {
  const esc = (s) => String(s == null ? "" : s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");

  function classifyBenchFamily(b) {
    const suite = (b?.spec?.suite || "").toLowerCase();
    const st = b?.status || {};
    if (suite === "kv-cache" || (st.kvCache && (st.kvCache.points?.length || st.kvCache.avgSpeedupFactor))) {
      return "kv-cache";
    }
    if (suite === "workload" || (st.workload && st.workload.totalRequests)) {
      return "workload";
    }
    if (st.phase === "Scheduled") {
      return "scheduled";
    }
    return "perf";
  }

  function isScheduledBench(b) {
    return Boolean(b?.spec?.schedule || b?.status?.phase === "Scheduled");
  }

  function matchesBenchSuite(b, suiteFilter) {
    if (!suiteFilter || suiteFilter === "all") return true;
    if (suiteFilter === "scheduled") return isScheduledBench(b);
    return classifyBenchFamily(b) === suiteFilter;
  }

  function chip(label, value, tone) {
    const cls = tone ? `bm-chip bm-chip-${tone}` : "bm-chip";
    return `<span class="${cls}"><span class="bm-chip-lbl">${esc(label)}</span><strong>${esc(value)}</strong></span>`;
  }

  function formatMs(ms) {
    if (!ms && ms !== 0) return "—";
    if (ms >= 10000) return (ms / 1000).toFixed(1) + "s";
    return Math.round(ms).toLocaleString() + "ms";
  }

  function renderWarmSummary(kv) {
    const pts = kv?.points || [];
    if (!pts.length) return `<span class="muted">—</span>`;
    const parts = pts.map(pt => `${Math.round((pt.contextTokens || 0) / 1024)}K: ${Math.round(pt.warmTTFTMs || 0)}ms`);
    return `<span class="mono" style="font-size:11.5px;">${esc(parts.join(" · "))}</span>`;
  }

  function kvCacheChips(b, kv) {
    const chips = [];
    const tier = kv.tierLabel || b.spec?.kvCache?.tierLabel;
    if (tier) chips.push(chip("Tier", tier, "teal"));
    if (kv.avgSpeedupFactor) chips.push(chip("Speedup", kv.avgSpeedupFactor.toFixed(1) + "x", "ok"));
    if (kv.avgPrefillSavedPct) chips.push(chip("Saved", kv.avgPrefillSavedPct.toFixed(1) + "%"));
    if (kv.peakRetrievalTokPerSec) {
      const k = kv.peakRetrievalTokPerSec >= 1000
        ? (kv.peakRetrievalTokPerSec / 1000).toFixed(1) + "K t/s"
        : Math.round(kv.peakRetrievalTokPerSec) + " t/s";
      chips.push(chip("Retrieval", k));
    }
    return chips;
  }

  function workloadChips(b, wl) {
    const prof = wl.profile || b.spec?.workload?.profile || "workload";
    const chips = [chip("Profile", prof.toUpperCase(), "orange")];
    if (!wl.totalRequests) return chips;
    const slo = wl.sloCompliancePct || 0;
    chips.push(chip("Goodput", (wl.goodputRPS || 0).toFixed(2) + " r/s", slo >= 80 ? "ok" : ""));
    chips.push(chip("SLO", slo.toFixed(0) + "%", slo >= 80 ? "ok" : "orange"));
    chips.push(chip("OK", `${wl.successfulRequests || 0}/${wl.totalRequests}`));
    if (wl.ttftP50Ms) chips.push(chip("TTFT p50", formatMs(wl.ttftP50Ms)));
    return chips;
  }

  function scheduledChips(b, st) {
    const chips = [];
    if (b.spec?.schedule) chips.push(chip("Cron", b.spec.schedule, "teal"));
    if (st.scheduledRuns) chips.push(chip("Runs", String(st.scheduledRuns)));
    if (st.nextScheduledAt) chips.push(chip("Next", new Date(st.nextScheduledAt).toLocaleString()));
    return chips;
  }

  function perfQualityChips(st) {
    const p = st.performance || {}, ql = st.quality || {}, lc = st.longContext || {};
    const chips = [];
    if (ql.totalCount) chips.push(chip("Qual", ql.overallScore.toFixed(1) + "%", ql.overallScore >= 88 ? "ok" : "teal"));
    if (p.singleStreamTokPerSec) chips.push(chip("C1", p.singleStreamTokPerSec.toFixed(1) + " t/s", "teal"));
    if (p.peakTokPerSec) chips.push(chip("Peak", p.peakTokPerSec.toFixed(0) + " t/s"));
    if (p.ttftP50Ms) chips.push(chip("TTFT", formatMs(p.ttftP50Ms)));
    if (lc.keysTotal) chips.push(chip(`${Math.round((lc.targetTokens || 0) / 1024)}K`, `${lc.keysFound}/${lc.keysTotal} keys`, lc.keysFound === lc.keysTotal ? "ok" : "orange"));
    return chips;
  }

  function renderAdaptiveChips(b) {
    const st = b.status || {};
    const p = st.performance || {};
    const ql = st.quality || {};
    const fam = classifyBenchFamily(b);

    let chips;
    if (fam === "kv-cache") chips = kvCacheChips(b, st.kvCache || {});
    else if (fam === "workload") chips = workloadChips(b, st.workload || {});
    else if (fam === "scheduled" && !ql.totalCount && !p.singleStreamTokPerSec) chips = scheduledChips(b, st);
    else chips = perfQualityChips(st);

    if (!chips.length) {
      if (st.phase === "Running") return `<span class="muted" style="font-size:11.5px;">${esc(st.currentStep || "Benchmark running…")}</span>`;
      if (st.phase === "Failed") return `<span style="color:var(--err);font-size:11.5px;">${esc(st.message || "Failed")}</span>`;
      return `<span class="muted" style="font-size:11.5px;">Pending results</span>`;
    }
    return `<div class="bm-chips">${chips.join("")}</div>`;
  }

  const BENCH_VIEWS = {
    all: {
      id: "all",
      label: "All",
      hint: "Mixed suites → compact suite-adaptive Key Metrics strip (zero empty '—' columns)",
      firstCol: "Model & Suite",
      columns: ["Key Metrics (Suite-Adaptive)"],
      renderCells: (b) => `<td>${renderAdaptiveChips(b)}</td>`,
    },
    perf: {
      id: "perf",
      label: "Perf & Quality",
      hint: "Perf & Quality → classic scannable Quality, Decode (c=1), Peak, TTFT & Efficiency columns",
      firstCol: "Model & Tag",
      columns: ["Quality", "Decode (c=1)", "Peak (t/s)", "TTFT p50/p95", "Efficiency"],
      renderCells: (b, helpers) => {
        const st = b.status || {}, hw = st.hardware || {}, p = st.performance || {}, ql = st.quality || {}, lc = st.longContext || {};
        const qColor = helpers.qColor;
        const cats = ql.categories ? Object.values(ql.categories) : [];
        const qHtml = ql.totalCount
          ? `<div style="display:flex;align-items:center;gap:8px;"><span class="mono" style="font-weight:700;color:${qColor(ql.overallScore)};">${ql.overallScore.toFixed(1)}%</span><div class="cat-mini">${cats.map(c => `<div class="cat-bar" style="height:${Math.max(4, Math.round(c.score * 0.18))}px;background:${qColor(c.score)};"></div>`).join("")}</div></div>`
          : `<span class="muted">—</span>`;
        const lcBadge = lc.keysTotal ? `<div class="muted mono" style="font-size:10.5px;margin-top:2px;color:${lc.keysFound === lc.keysTotal ? "var(--success)" : "var(--orange)"};">${Math.round((lc.targetTokens || 0) / 1024)}K · ${lc.keysFound}/${lc.keysTotal} keys</div>` : "";
        const mtpBadge = p.mtp?.acceptancePct ? `<div class="muted mono" style="font-size:10.5px;margin-top:2px;color:var(--teal);">MTP ${p.mtp.acceptancePct.toFixed(1)}% · ${p.mtp.meanAcceptedLength.toFixed(2)}x</div>` : "";
        return `
          <td>${qHtml}${lcBadge}</td>
          <td class="mono" style="font-weight:600;">${p.singleStreamTokPerSec ? p.singleStreamTokPerSec.toFixed(1) + " t/s" : "—"}${p.domainC1?.meanTokPerSec ? `<div class="muted" style="font-size:10.5px;">dom ${p.domainC1.meanTokPerSec.toFixed(1)}</div>` : ""}</td>
          <td class="mono">${p.peakTokPerSec ? p.peakTokPerSec.toFixed(0) + " t/s" : "—"}${mtpBadge}</td>
          <td class="mono">${p.ttftP50Ms ? `${p.ttftP50Ms.toFixed(0)} / ${(p.ttftP95Ms || 0).toFixed(0)} ms` : "—"}</td>
          <td class="mono">${hw.memoryGiB ? hw.memoryGiB.toFixed(1) + " GiB" : "—"}${p.efficiencyTokPerSecPerGiB ? `<div class="muted" style="font-size:11px;">${p.efficiencyTokPerSecPerGiB.toFixed(2)} t/s/GiB</div>` : ""}</td>
        `;
      },
    },
    "kv-cache": {
      id: "kv-cache",
      label: "KV-Cache Tiers",
      hint: "KV-Cache Tiers → Speedup, Prefill Saved, Warm TTFT per context length & Peak Retrieval",
      firstCol: "Model & Tier",
      columns: ["Avg Speedup", "Prefill Saved", "Warm TTFT (by Context)", "Peak Retrieval"],
      renderCells: (b) => {
        const kv = b.status?.kvCache || {};
        return `
          <td class="mono" style="font-weight:700;color:var(--success);">${kv.avgSpeedupFactor ? kv.avgSpeedupFactor.toFixed(2) + "x" : "—"}</td>
          <td class="mono" style="font-weight:600;color:var(--teal);">${kv.avgPrefillSavedPct ? kv.avgPrefillSavedPct.toFixed(1) + "%" : "—"}</td>
          <td>${renderWarmSummary(kv)}</td>
          <td class="mono">${kv.peakRetrievalTokPerSec ? Math.round(kv.peakRetrievalTokPerSec).toLocaleString() + " t/s" : "—"}</td>
        `;
      },
    },
    workload: {
      id: "workload",
      label: "Workloads / SLO",
      hint: "Workloads / SLO → Goodput, SLO Met %, Succeeded, TTFT & TPOT p50/p95",
      firstCol: "Model & Profile",
      columns: ["SLO Goodput", "SLO Met %", "Succeeded", "TTFT p50/p95", "TPOT p50/p95"],
      renderCells: (b) => {
        const wl = b.status?.workload || {};
        const sloColor = (wl.sloCompliancePct || 0) >= 80 ? "var(--success)" : "var(--orange)";
        const econSub = (wl.energyJPerToken || wl.costPer1MTokensUSD)
          ? `<div class="muted mono" style="font-size:10.5px;">${wl.energyJPerToken ? wl.energyJPerToken.toFixed(2) + " J/tok" : ""}${wl.energyJPerToken && wl.costPer1MTokensUSD ? " · " : ""}${wl.costPer1MTokensUSD ? "$" + wl.costPer1MTokensUSD.toFixed(2) + "/1M" : ""}</div>`
          : "";
        return `
          <td class="mono" style="font-weight:700;">${wl.totalRequests ? (wl.goodputRPS || 0).toFixed(2) + " r/s" : "—"}${econSub}</td>
          <td class="mono" style="font-weight:600;color:${wl.totalRequests ? sloColor : "var(--muted)"};">${wl.totalRequests ? (wl.sloCompliancePct || 0).toFixed(1) + "%" : "—"}</td>
          <td class="mono">${wl.totalRequests ? `${wl.successfulRequests || 0} / ${wl.totalRequests}` : "—"}</td>
          <td class="mono">${wl.ttftP50Ms ? `${wl.ttftP50Ms.toFixed(0)} / ${(wl.ttftP95Ms || 0).toFixed(0)} ms` : "—"}</td>
          <td class="mono">${wl.tpotP50Ms ? `${wl.tpotP50Ms.toFixed(1)} / ${(wl.tpotP95Ms || 0).toFixed(1)} ms` : "—"}</td>
        `;
      },
    },
    scheduled: {
      id: "scheduled",
      label: "Scheduled",
      hint: "Scheduled → Cron cadence (UTC), completed runs & next trigger time",
      firstCol: "Model & Suite",
      columns: ["Cron (UTC)", "Completed Runs", "Next Scheduled Run"],
      renderCells: (b) => {
        const st = b.status || {};
        return `
          <td class="mono" style="font-weight:700;color:var(--teal);">${esc(b.spec?.schedule || "—")}</td>
          <td class="mono">${st.scheduledRuns || 0}</td>
          <td class="mono">${st.nextScheduledAt ? esc(new Date(st.nextScheduledAt).toLocaleString()) : "—"}</td>
        `;
      },
    },
  };

  function getSuiteView(suiteId) {
    return BENCH_VIEWS[suiteId] || BENCH_VIEWS.all;
  }

  function renderBenchSuitePills(allBenchmarks, activeSuite) {
    const pillsHost = document.getElementById("benchSuitePills");
    const hintEl = document.getElementById("benchSuiteHint");
    if (!pillsHost) return;
    const order = ["all", "perf", "kv-cache", "workload", "scheduled"];
    const counts = {};
    order.forEach(id => { counts[id] = allBenchmarks.filter(b => matchesBenchSuite(b, id)).length; });

    pillsHost.innerHTML = order.map(id => {
      const cfg = BENCH_VIEWS[id];
      const active = activeSuite === id;
      return `<button type="button" class="pill ${active ? "active" : ""}" data-suite="${id}" onclick="setBenchSuite('${id}')">${esc(cfg.label)} <span class="mono" style="opacity:0.8;margin-left:2px;">(${counts[id]})</span></button>`;
    }).join("");

    if (hintEl) {
      hintEl.textContent = getSuiteView(activeSuite).hint;
    }
  }

  function fmtBytes(n) {
    if (!n || n <= 0) return "";
    if (n >= 1073741824) return `${(n / 1073741824).toFixed(2)} GB`;
    return `${(n / 1048576).toFixed(0)} MB`;
  }

  function kvSrcBadge(src, evict) {
    const parts = [];
    if (src) {
      const col = src === "disk" ? "var(--success)" : src === "host" ? "var(--teal)" : "var(--muted)";
      parts.push(`<span class="badge" style="font-size:10px;padding:1px 6px;color:${col};border:1px solid ${col};background:transparent;">src: ${esc(src)}</span>`);
    }
    if (evict && evict !== "none") {
      parts.push(`<span class="badge" style="font-size:10px;padding:1px 6px;color:var(--orange);border:1px solid var(--orange);background:transparent;">${esc(evict)}</span>`);
    }
    return parts.join(" ");
  }

  function renderKVCacheBars(sel, maxCtx, winner) {
    if (!maxCtx) return "";
    const winKv = winner.status?.kvCache || {};
    const maxCold = Math.max(...sel.map(b => {
      const pt = (b.status?.kvCache?.points || []).find(p => p.contextTokens === maxCtx);
      return pt?.coldTTFTMs || 0;
    }), 1);
    const barRows = sel.map(b => {
      const kv = b.status?.kvCache || {};
      const pt = (kv.points || []).find(p => p.contextTokens === maxCtx);
      const warm = pt?.warmTTFTMs || 0;
      const pct = warm > 0 ? Math.max(2, Math.min(100, (warm / maxCold) * 100)) : 0;
      const isWin = b === winner;
      const lbl = `${kv.tierLabel || "tier"} (${b.status?.hardware?.server || b.spec?.modelRef || ""})`;
      const valText = warm ? `${Math.round(warm).toLocaleString()} ms (${(pt.speedupFactor || 0).toFixed(1)}x)` : "—";
      return `<div class="bm-kv-bar-row">
        <span class="bm-kv-bar-lbl" style="${isWin ? "font-weight:700;" : ""}">${esc(lbl)}</span>
        <div class="bm-kv-bar-track"><div class="bm-kv-bar-fill" style="width:${pct.toFixed(1)}%;background:${isWin ? "var(--success)" : "var(--teal)"};"></div></div>
        <span class="bm-kv-bar-val" style="${isWin ? "color:var(--success);font-weight:700;" : ""}">${valText}</span>
      </div>`;
    }).join("");
    return `
      <div class="card" style="padding:16px; display:flex; flex-direction:column; gap:12px;">
        <div style="display:flex; justify-content:space-between; align-items:center; flex-wrap:wrap; gap:8px;">
          <div>
            <strong style="font-size:14px;">KV-Cache Tier Comparison (${Math.round(maxCtx / 1024)}K Context TTFT)</strong>
            <div class="muted" style="font-size:12px;">Lower warm TTFT bar is faster. Automatically shown when comparing KV-Cache Tier runs.</div>
          </div>
          <span class="badge" style="background:var(--success-soft);color:var(--success);">Winner: ${esc(winKv.tierLabel || winner.spec?.modelRef || "")} (${(winKv.avgSpeedupFactor || 0).toFixed(1)}x avg)</span>
        </div>
        <div style="display:flex; flex-direction:column; gap:8px;" class="mono">
          <div class="bm-kv-bar-row">
            <span class="bm-kv-bar-lbl muted">Cold Prefill (max)</span>
            <div class="bm-kv-bar-track"><div class="bm-kv-bar-fill" style="width:100%;background:var(--err);"></div></div>
            <span class="bm-kv-bar-val">${Math.round(maxCold).toLocaleString()} ms</span>
          </div>
          ${barRows}
        </div>
      </div>`;
  }

  function renderKVCacheMatrixHeader(b) {
    const kv = b.status?.kvCache || {};
    const badges = kvSrcBadge(kv.verifiedSource, kv.evictMode || b.spec?.kvCache?.evictMode);
    const loaded = fmtBytes(kv.totalLoadBytes);
    const sub = `${esc(b.spec?.modelRef || "")} · ${esc(b.status?.hardware?.server || "")}${loaded ? ` · ${loaded} loaded` : ""}`;
    return `<th><div>${esc(kv.tierLabel || "kv-cache")} ${badges}</div><div class="muted" style="font-weight:400;">${sub}</div></th>`;
  }

  function renderKVCacheMatrixCell(b, ctx, bestWarm) {
    const pt = (b.status?.kvCache?.points || []).find(p => p.contextTokens === ctx);
    if (!pt) return `<td class="muted">—</td>`;
    const isBest = bestWarm > 0 && pt.warmTTFTMs === bestWarm;
    const loadSuffix = pt.loadBytes > 0 ? ` (${fmtBytes(pt.loadBytes)})` : "";
    const srcInfo = pt.verifiedSource ? ` · ${esc(pt.verifiedSource)}${loadSuffix}` : "";
    return `<td class="${isBest ? "winner-cell" : ""}">
      <div style="font-weight:${isBest ? 700 : 500};color:${isBest ? "var(--success)" : "inherit"};">${Math.round(pt.warmTTFTMs || 0).toLocaleString()} ms <span style="color:var(--teal);">(${(pt.speedupFactor || 0).toFixed(1)}x)</span></div>
      <div class="muted" style="font-size:10.5px;">cold ${Math.round(pt.coldTTFTMs || 0).toLocaleString()} ms · ${Math.round(pt.retrievalTokPerSec || 0).toLocaleString()} t/s${srcInfo}</div>
    </td>`;
  }

  function renderKVCacheMatrixRow(sel, ctx) {
    const warms = sel.map(b => ((b.status?.kvCache?.points || []).find(p => p.contextTokens === ctx)?.warmTTFTMs) || 0).filter(v => v > 0);
    const bestWarm = warms.length ? Math.min(...warms) : 0;
    return `<tr>
      <td style="font-weight:700;">${Math.round(ctx / 1024)}K</td>
      ${sel.map(b => renderKVCacheMatrixCell(b, ctx, bestWarm)).join("")}
    </tr>`;
  }

  function renderKVCacheCompare(sel) {
    const ctxSet = new Set();
    sel.forEach(b => (b.status?.kvCache?.points || []).forEach(pt => { if (pt.contextTokens) ctxSet.add(pt.contextTokens); }));
    const ctxList = [...ctxSet].sort((a, b) => a - b);
    const maxCtx = ctxList[ctxList.length - 1] || 0;
    const winner = sel.reduce((a, b) => ((b.status?.kvCache?.avgSpeedupFactor || 0) > (a.status?.kvCache?.avgSpeedupFactor || 0) ? b : a));
    const winKv = winner.status?.kvCache || {};

    const barsHtml = renderKVCacheBars(sel, maxCtx, winner);
    const matrixHtml = `
      <div class="card">
        <div style="padding:12px 16px; border-bottom:1px solid var(--border);">
          <strong style="font-size:14px;">Context-by-Context KV-Cache Breakdown</strong>
          <div class="muted" style="font-size:12px;">Green highlights the fastest warm TTFT and highest speedup per context length. Verified source badges confirm whether hits came from disk, host RAM, or GPU HBM.</div>
        </div>
        <div class="table-wrap">
          <table class="mono" style="font-size:12px;">
            <thead><tr><th>Context</th>${sel.map(renderKVCacheMatrixHeader).join("")}</tr></thead>
            <tbody>${ctxList.map(ctx => renderKVCacheMatrixRow(sel, ctx)).join("")}</tbody>
          </table>
        </div>
      </div>`;

    return {
      verdict: `<strong>KV-Cache Tier Verdict:</strong> <strong>${esc(winKv.tierLabel || winner.spec?.modelRef || "")}</strong> on <strong>${esc(winner.status?.hardware?.server || "")}</strong> leads with <strong>${(winKv.avgSpeedupFactor || 0).toFixed(2)}x</strong> average speedup (<strong>${(winKv.avgPrefillSavedPct || 0).toFixed(1)}%</strong> prefill saved, <strong>${Math.round(winKv.peakRetrievalTokPerSec || 0).toLocaleString()} tok/s</strong> peak retrieval).`,
      html: barsHtml + matrixHtml,
    };
  }

  function renderWorkloadCompare(sel) {
    const bestGoodput = sel.reduce((a, b) => ((b.status?.workload?.goodputRPS || 0) > (a.status?.workload?.goodputRPS || 0) ? b : a));
    const bestSlo = sel.reduce((a, b) => ((b.status?.workload?.sloCompliancePct || 0) > (a.status?.workload?.sloCompliancePct || 0) ? b : a));
    const rows = [
      { l: "Profile", t: "text", fn: b => (b.status?.workload?.profile || b.spec?.workload?.profile || "—").toUpperCase() },
      { l: "Hardware", t: "text", fn: b => `${b.status?.hardware?.server || "—"} · ${b.status?.hardware?.engine || ""}` },
      { l: "SLO Goodput", fn: b => b.status?.workload?.goodputRPS || 0, u: " req/s", hi: true, d: 2 },
      { l: "SLO Compliance", fn: b => b.status?.workload?.sloCompliancePct || 0, u: "%", hi: true, d: 1 },
      { l: "TTFT p50", fn: b => b.status?.workload?.ttftP50Ms || 0, u: " ms", hi: false, d: 0 },
      { l: "TTFT p95", fn: b => b.status?.workload?.ttftP95Ms || 0, u: " ms", hi: false, d: 0 },
      { l: "TPOT p50", fn: b => b.status?.workload?.tpotP50Ms || 0, u: " ms", hi: false, d: 1 },
      { l: "TPOT p95", fn: b => b.status?.workload?.tpotP95Ms || 0, u: " ms", hi: false, d: 1 },
      { l: "Energy", fn: b => b.status?.workload?.energyJPerToken || 0, u: " J/tok", hi: false, d: 3 },
      { l: "Cost / 1M Output", fn: b => b.status?.workload?.costPer1MTokensUSD || 0, u: " USD", hi: false, d: 3 },
    ];
    const html = `
      <div class="card">
        <div style="padding:12px 16px; border-bottom:1px solid var(--border);">
          <strong style="font-size:14px;">Workload &amp; SLO Goodput Comparison</strong>
          <div class="muted" style="font-size:12px;">Automatically shown when comparing Realistic Workload / SLO runs.</div>
        </div>
        <div class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Metric</th>
                ${sel.map(b => `<th><div>${esc(b.spec?.modelRef || "")}</div><div class="muted mono" style="font-weight:400;">${esc(b.status?.hardware?.server || "")} · ${esc((b.status?.workload?.profile || "").toUpperCase())}</div></th>`).join("")}
              </tr>
            </thead>
            <tbody>
              ${rows.map(r => {
                if (r.t === "text") return `<tr><td class="muted" style="font-size:12px;">${r.l}</td>${sel.map(b => `<td class="mono" style="font-size:12px;">${esc(r.fn(b))}</td>`).join("")}</tr>`;
                const vals = sel.map(r.fn);
                const nz = vals.filter(v => v > 0);
                const best = nz.length ? (r.hi ? Math.max(...nz) : Math.min(...nz)) : 0;
                return `<tr><td style="font-size:12px;font-weight:500;">${r.l}</td>${sel.map(b => {
                  const v = r.fn(b);
                  const isBest = v > 0 && v === best;
                  return `<td class="mono ${isBest ? "winner-cell" : ""}" style="font-weight:${isBest ? 700 : 500};">${v > 0 ? v.toFixed(r.d) + r.u : "—"}</td>`;
                }).join("")}</tr>`;
              }).join("")}
            </tbody>
          </table>
        </div>
      </div>`;
    return {
      verdict: `<strong>Workload / SLO Verdict:</strong> <strong>${esc(bestGoodput.spec?.modelRef || "")}</strong> (${esc(bestGoodput.status?.hardware?.server || "")}) leads SLO goodput at <strong>${(bestGoodput.status?.workload?.goodputRPS || 0).toFixed(2)} req/s</strong>. Highest SLO compliance: <strong>${esc(bestSlo.spec?.modelRef || "")}</strong> (<strong>${(bestSlo.status?.workload?.sloCompliancePct || 0).toFixed(1)}%</strong>).`,
      html,
    };
  }

  function renderSuiteAwareCompare(sel) {
    const host = document.getElementById("benchSuiteCompareHost");
    const perfWrap = document.getElementById("benchPerfCompareWrap");
    if (!host || !perfWrap) return false;
    if (!sel || sel.length < 2) {
      host.innerHTML = "";
      host.classList.add("hidden");
      perfWrap.classList.remove("hidden");
      return false;
    }
    const allKV = sel.every(b => classifyBenchFamily(b) === "kv-cache");
    const allWL = sel.every(b => classifyBenchFamily(b) === "workload");
    if (allKV) {
      const res = renderKVCacheCompare(sel);
      const verdictEl = document.getElementById("benchVerdict");
      if (verdictEl) verdictEl.innerHTML = res.verdict;
      host.innerHTML = res.html;
      host.classList.remove("hidden");
      perfWrap.classList.add("hidden");
      return true;
    }
    if (allWL) {
      const res = renderWorkloadCompare(sel);
      const verdictEl = document.getElementById("benchVerdict");
      if (verdictEl) verdictEl.innerHTML = res.verdict;
      host.innerHTML = res.html;
      host.classList.remove("hidden");
      perfWrap.classList.add("hidden");
      return true;
    }
    host.innerHTML = "";
    host.classList.add("hidden");
    perfWrap.classList.remove("hidden");
    return false;
  }

  window.BenchViews = {
    BENCH_VIEWS,
    classifyBenchFamily,
    isScheduledBench,
    matchesBenchSuite,
    getSuiteView,
    renderBenchSuitePills,
    renderSuiteAwareCompare,
  };
})();
