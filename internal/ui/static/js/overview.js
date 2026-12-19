// KubeOcto Fleet Overview (Home) Dashboard
(function () {
  const esc = (s) => String(s == null ? "" : s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");

  let cachedArtifactCfg = null;
  let fetchedArtifactCfg = false;

  async function ensureArtifactCfg() {
    if (fetchedArtifactCfg) return cachedArtifactCfg;
    fetchedArtifactCfg = true;
    try {
      const r = await fetch("/api/v1/artifacts/config");
      if (r.ok) cachedArtifactCfg = await r.json();
    } catch (_) {}
    return cachedArtifactCfg;
  }

  function relTime(iso) {
    if (!iso) return "";
    const diff = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
    if (diff < 60) return `${diff}s ago`;
    if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
    if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
    return `${Math.floor(diff / 86400)}d ago`;
  }

  function renderKpiStrip(st, opts) {
    const kpiHost = document.getElementById("kpiStrip");
    if (!kpiHost) return;
    const readySrvs = st.servers.filter(s => s.status?.ready || s.status?.phase === "Connected" || s.status?.phase === "Ready").length;
    const readyMdls = st.models.filter(m => m.status?.ready || m.status?.phase === "Ready" || m.status?.phase === "Loaded").length;
    const loadedMdls = st.models.filter(m => m.status?.loaded || m.status?.phase === "Loaded" || m.status?.phase === "Ready").length;
    const smokeEligible = st.models.filter(m => m.spec?.smokeTest && (m.status?.smokeStatus || (m.status?.phase !== "OnDemand" && m.status?.phase !== "Unloaded")));
    const smokePassed = smokeEligible.filter(m => m.status?.smokeStatus === "Passed").length;
    const smokeTotal = smokeEligible.length;
    const smokeIdle = st.models.filter(m => m.spec?.smokeTest && !m.status?.smokeStatus && (m.status?.phase === "OnDemand" || m.status?.phase === "Unloaded")).length;
    const runningOpts = opts.filter(o => o.status?.phase === "Running");
    const runningBenches = st.benchmarks.filter(b => b.status?.phase === "Running");
    const runningJobs = (st.jobs || []).filter(j => j.phase === "Running" || j.status === "Running");
    const activeTotal = runningOpts.length + runningBenches.length + runningJobs.length;

    let activeSub = `${st.benchmarks.length} saved benchmarks`;
    if (runningOpts.length) {
      const o0 = runningOpts[0];
      activeSub = `${o0.metadata.name} (Trial ${(o0.status?.currentTrial || 0) + 1}/${o0.status?.totalTrials || 0})`;
    } else if (runningBenches.length) {
      const b0 = runningBenches[0];
      activeSub = `${b0.spec?.modelRef || b0.metadata.name} (${b0.status?.progress || 0}%)`;
    }

    const s3BaseSub = cachedArtifactCfg?.configured
      ? `${cachedArtifactCfg.mode === "cosi" ? "COSI S3" : "S3"} auto-upload active`
      : "Auto-rollback armed";
    const s3Sub = smokeIdle ? `${s3BaseSub} · ${smokeIdle} on-demand` : s3BaseSub;
    const omlxCount = st.servers.filter(s => s.spec?.type === "omlx").length;
    const k8sCount = st.servers.filter(s => s.spec?.type === "kubernetes").length;
    const onDemandCount = st.models.filter(m => m.status?.phase === "OnDemand").length;

    const cards = [
      { l: "Servers Online", v: `${readySrvs} / ${st.servers.length}`, s: `${omlxCount} oMLX · ${k8sCount} K8s GPU`, c: "var(--teal)", tab: "servers" },
      { l: "Models Ready", v: `${readyMdls} / ${st.models.length}`, s: `${loadedMdls} Loaded · ${onDemandCount} On-Demand`, c: "var(--success)", tab: "models" },
      { l: "Active Jobs & Sweeps", v: activeTotal ? `${activeTotal} Running` : "Idle", s: activeSub, c: activeTotal ? "var(--orange)" : "var(--teal)", tab: runningOpts.length ? "optimize" : "jobs" },
      { l: "Smoke & Reports", v: smokeTotal ? `${smokePassed} / ${smokeTotal} Pass` : "Armed", s: s3Sub, c: "var(--teal)", tab: "benchmarks", subId: "ovS3Sub" },
    ];
    kpiHost.innerHTML = cards
      .map(k => `<div class="card kpi" style="cursor:pointer;" onclick="switchTab('${k.tab}')"><div class="kpi-bar" style="background:${k.c};"></div><div class="kpi-label">${esc(k.l)}</div><div class="kpi-val mono">${esc(k.v)}</div><div class="kpi-sub"${k.subId ? ` id="${k.subId}"` : ""}>${esc(k.s)}</div></div>`)
      .join("");
  }

  function optBadgeStyle(phase) {
    if (phase === "Running") return "background:var(--orange-soft);color:var(--orange);";
    if (phase === "Completed" || phase === "Applied") return "background:var(--success-soft);color:var(--success);";
    return "background:var(--surface-alt);color:var(--muted);";
  }

  function renderOptOverviewItem(o) {
    const ost = o.status || {};
    const trials = ost.trials || [];
    const done = trials.filter(t => t.phase === "Succeeded" || t.phase === "Failed").length;
    const pct = ost.totalTrials ? Math.round((done / ost.totalTrials) * 100) : 0;
    const rec = ost.recommendedTrial != null ? trials[ost.recommendedTrial] : null;
    let chips = "";
    if (rec) {
      const parts = [];
      if (rec.decodeTokPerSec) parts.push(`<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">C1</span><strong>${rec.decodeTokPerSec.toFixed(1)} t/s</strong></span>`);
      if (rec.peakTokPerSec) parts.push(`<span class="bm-chip"><span class="bm-chip-lbl">Peak</span><strong>${rec.peakTokPerSec.toFixed(0)} t/s</strong></span>`);
      if (rec.ttftP95Ms) parts.push(`<span class="bm-chip"><span class="bm-chip-lbl">TTFT p95</span><strong>${rec.ttftP95Ms.toFixed(0)}ms</strong></span>`);
      chips = `<div class="bm-chips" style="margin-top:5px;">${parts.join("")}</div>`;
    } else if (ost.phase === "Running") {
      chips = `<div class="bar-track" style="margin-top:6px;max-width:260px;"><div class="bar-fill" style="width:${Math.max(12, pct)}%;background:var(--orange);"></div></div>`;
    }
    let suffix = "";
    if (ost.phase === "Running") suffix = ` (${done}/${ost.totalTrials || trials.length})`;
    else if (ost.recommendedTrial != null) suffix = ` · Winner #${ost.recommendedTrial}`;
    const ts = ost.completedAt || ost.startedAt || o.metadata.creationTimestamp;
    return {
      sortTs: new Date(ts || 0).getTime() + (ost.phase === "Running" ? 1e15 : 0),
      html: `<div class="ov-row" onclick="M3Views.openOptDrawer('${esc(o.metadata.namespace)}','${esc(o.metadata.name)}')">
        <div style="min-width:0;flex:1;">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
            <strong>${esc(o.spec?.modelRef || o.metadata.name)}</strong>
            <span class="badge" style="${optBadgeStyle(ost.phase)}">Optimize · ${esc(ost.phase || "Pending")}${suffix}</span>
          </div>
          <div class="muted mono" style="font-size:11px;margin-top:2px;">${esc(o.metadata.name)} · ${esc(o.spec?.objective || "")}</div>
          ${chips}
        </div>
        <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(ts))}</span>
      </div>`,
    };
  }

  function benchBadgeStyle(phase) {
    if (phase === "Running") return "background:var(--teal-soft);color:var(--teal);";
    if (phase === "Succeeded") return "background:var(--success-soft);color:var(--success);";
    if (phase === "Failed") return "background:var(--err-soft);color:var(--err);";
    return "background:var(--surface-alt);color:var(--muted);";
  }

  function buildBenchOverviewChips(bst) {
    const p = bst.performance || {}, ql = bst.quality || {}, kv = bst.kvCache || {}, wl = bst.workload || {};
    const chips = [];
    if (kv.avgSpeedupFactor) {
      chips.push(`<span class="bm-chip bm-chip-ok"><span class="bm-chip-lbl">Speedup</span><strong>${kv.avgSpeedupFactor.toFixed(1)}x</strong></span>`);
      chips.push(`<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">Saved</span><strong>${(kv.avgPrefillSavedPct || 0).toFixed(1)}%</strong></span>`);
      return chips;
    }
    if (wl.totalRequests) {
      chips.push(`<span class="bm-chip bm-chip-orange"><span class="bm-chip-lbl">${esc((wl.profile || "wl").toUpperCase())}</span><strong>${(wl.goodputRPS || 0).toFixed(2)} r/s</strong></span>`);
      chips.push(`<span class="bm-chip"><span class="bm-chip-lbl">SLO</span><strong>${(wl.sloCompliancePct || 0).toFixed(0)}%</strong></span>`);
      return chips;
    }
    if (ql.totalCount) chips.push(`<span class="bm-chip bm-chip-ok"><span class="bm-chip-lbl">Qual</span><strong>${ql.overallScore.toFixed(1)}%</strong></span>`);
    if (p.singleStreamTokPerSec) chips.push(`<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">C1</span><strong>${p.singleStreamTokPerSec.toFixed(1)} t/s</strong></span>`);
    if (p.peakTokPerSec) chips.push(`<span class="bm-chip"><span class="bm-chip-lbl">Peak</span><strong>${p.peakTokPerSec.toFixed(0)} t/s</strong></span>`);
    return chips;
  }

  function renderBenchOverviewItem(b) {
    const bst = b.status || {}, hw = bst.hardware || {};
    const chips = buildBenchOverviewChips(bst);
    const ts = bst.completedAt || bst.startedAt || b.metadata.creationTimestamp;
    const phaseLabel = bst.phase === "Succeeded" ? "Ready" : (bst.phase || "Pending");
    const s3Chip = bst.artifacts?.rawResultsURI ? `<span class="bm-chip bm-chip-teal" style="font-size:10px;">S3 ✓</span>` : "";
    let bodyHtml = "";
    if (bst.phase === "Running") {
      bodyHtml = `<div class="bar-track" style="margin-top:6px;max-width:260px;"><div class="bar-fill" style="width:${bst.progress || 10}%;background:var(--teal);"></div></div>`;
    } else if (chips.length) {
      bodyHtml = `<div class="bm-chips" style="margin-top:5px;">${chips.join("")}</div>`;
    }
    return {
      sortTs: new Date(ts || 0).getTime() + (bst.phase === "Running" ? 1e15 : 0),
      html: `<div class="ov-row" onclick="openBenchDrawer('${esc(b.metadata.namespace)}','${esc(b.metadata.name)}')">
        <div style="min-width:0;flex:1;">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
            <strong>${esc(b.spec?.modelRef || b.metadata.name)}</strong>
            <span class="badge" style="${benchBadgeStyle(bst.phase)}">${esc(b.spec?.suite || "benchmark")} · ${esc(phaseLabel)}</span>
            ${s3Chip}
          </div>
          <div class="muted mono" style="font-size:11px;margin-top:2px;">${esc(hw.server || b.spec?.serverRef || "")}${bst.duration ? " · " + esc(bst.duration) : ""}</div>
          ${bodyHtml}
        </div>
        <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(ts))}</span>
      </div>`,
    };
  }

  function renderLatestJobs(st, opts) {
    const jobsHost = document.getElementById("ovLatestJobs");
    if (!jobsHost) return;
    const items = [
      ...opts.slice(0, 3).map(renderOptOverviewItem),
      ...st.benchmarks.slice(0, 6).map(renderBenchOverviewItem),
    ];
    items.sort((a, b) => b.sortTs - a.sortTs);
    jobsHost.innerHTML = items.length
      ? items.slice(0, 6).map(x => x.html).join("")
      : `<div style="padding:24px;text-align:center;" class="muted">No benchmarks or optimization runs yet. Click <strong>+ Run Benchmark</strong> or <strong>+ New Optimization</strong> to get started.</div>`;
  }

  function renderServersGrid(servers) {
    const srvHost = document.getElementById("ovServersGrid");
    if (!srvHost) return;
    if (!servers.length) {
      srvHost.innerHTML = `<div class="muted" style="font-size:12px;">No servers registered yet.</div>`;
      return;
    }
    srvHost.innerHTML = servers.map(s => {
      const sst = s.status || {};
      const isOmlx = s.spec?.type === "omlx";
      const ok = sst.ready || sst.phase === "Connected" || sst.phase === "Ready";
      return `<div class="ov-srv-tile" onclick="filterServer('${esc(s.metadata.name)}')">
        <div style="display:flex;justify-content:space-between;align-items:center;gap:6px;">
          <strong class="mono" style="font-size:12.5px;">${esc(s.metadata.name)}</strong>
          <span class="badge" style="background:${isOmlx ? "var(--teal-soft)" : "var(--orange-soft)"};color:${isOmlx ? "var(--teal)" : "var(--orange)"};font-size:10.5px;">${isOmlx ? "oMLX" : "GPU"}</span>
        </div>
        <div class="muted mono" style="font-size:11px;">${sst.loadedModels || 0} loaded · ${sst.totalModels || 0} total</div>
        <div style="display:flex;justify-content:space-between;align-items:center;font-size:11px;margin-top:2px;">
          <span class="mono muted">${esc(sst.memory || sst.serverVersion || "")}</span>
          <span style="color:${ok ? "var(--success)" : "var(--err)"};font-weight:600;">● ${esc(sst.phase || (ok ? "Ready" : "Offline"))}</span>
        </div>
      </div>`;
    }).join("");
  }

  function renderRecentActivity(activity) {
    const actHost = document.getElementById("ovRecentActivity");
    if (!actHost) return;
    const recent = (activity || []).slice(0, 5);
    if (!recent.length) {
      actHost.innerHTML = `<div style="padding:18px;text-align:center;" class="muted">No recent events.</div>`;
      return;
    }
    actHost.innerHTML = recent.map(a => {
      const isErr = a.phase === "Failed" || a.phase === "Error";
      const bg = isErr ? "var(--err-soft)" : "var(--teal-soft)";
      const fg = isErr ? "var(--err)" : "var(--teal)";
      return `<div class="ov-row" onclick="switchTab('activity')">
        <div style="min-width:0;flex:1;">
          <span class="badge" style="background:${bg};color:${fg};font-size:10.5px;">${esc(a.kind || a.phase || "Event")}</span>
          <strong class="mono" style="margin-left:6px;font-size:12px;">${esc(a.name || "")}</strong>
          <span class="muted" style="margin-left:6px;font-size:12px;">${esc(a.message || "")}</span>
        </div>
        <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(a.time || a.timestamp))}</span>
      </div>`;
    }).join("");
  }

  function renderOverview() {
    const st = window.state;
    if (!st) return;
    ensureArtifactCfg().then(cfg => {
      const subEl = document.getElementById("ovS3Sub");
      if (!cfg || !subEl) return;
      const modeLbl = cfg.mode === "cosi" ? "COSI S3" : "S3";
      subEl.textContent = cfg.configured
        ? `${modeLbl} ${cfg.autoUpload ? "auto-upload" : "ready"}${cfg.bucket ? " · " + cfg.bucket.slice(0, 18) : ""}`
        : "S3 offload optional";
    });

    const m3 = (window.M3Views && typeof window.M3Views.getState === "function") ? window.M3Views.getState() : { optimizations: [], endpoints: [] };
    const opts = m3.optimizations || [];
    renderKpiStrip(st, opts);
    renderLatestJobs(st, opts);
    renderServersGrid(st.servers);
    renderRecentActivity(st.activity);
  }

  window.renderOverview = renderOverview;
})();
