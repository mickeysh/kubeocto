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

  function renderOverview() {
    const st = window.state;
    if (!st) return;
    ensureArtifactCfg().then(cfg => {
      if (cfg && document.getElementById("ovS3Sub")) {
        const modeLbl = cfg.mode === "cosi" ? "COSI S3" : "S3";
        document.getElementById("ovS3Sub").textContent = cfg.configured
          ? `${modeLbl} ${cfg.autoUpload ? "auto-upload" : "ready"}${cfg.bucket ? " · " + cfg.bucket.slice(0, 18) : ""}`
          : "S3 offload optional";
      }
    });

    const m3 = (window.M3Views && typeof window.M3Views.getState === "function") ? window.M3Views.getState() : { optimizations: [], endpoints: [] };
    const opts = m3.optimizations || [];

    // 1. KPI Strip (Overview-only)
    const readySrvs = st.servers.filter(s => s.status?.ready || s.status?.phase === "Connected" || s.status?.phase === "Ready").length;
    const readyMdls = st.models.filter(m => m.status?.ready || m.status?.phase === "Ready" || m.status?.phase === "Loaded").length;
    const loadedMdls = st.models.filter(m => m.status?.loaded || m.status?.phase === "Loaded" || m.status?.phase === "Ready").length;
    const smokePassed = st.models.filter(m => m.status?.smokeStatus === "Passed").length;
    const smokeTotal = st.models.filter(m => m.spec?.smokeTest).length;
    const runningOpts = opts.filter(o => o.status?.phase === "Running");
    const runningBenches = st.benchmarks.filter(b => b.status?.phase === "Running");
    const runningJobs = (st.jobs || []).filter(j => j.phase === "Running" || j.status === "Running");
    const activeTotal = runningOpts.length + runningBenches.length + runningJobs.length;
    const activeSub = runningOpts.length
      ? `${runningOpts[0].metadata.name} (Trial ${(runningOpts[0].status?.currentTrial || 0) + 1}/${runningOpts[0].status?.totalTrials || 0})`
      : runningBenches.length
      ? `${runningBenches[0].spec?.modelRef || runningBenches[0].metadata.name} (${runningBenches[0].status?.progress || 0}%)`
      : `${st.benchmarks.length} saved benchmarks`;

    const kpiHost = document.getElementById("kpiStrip");
    if (kpiHost) {
      kpiHost.innerHTML = [
        { l: "Servers Online", v: `${readySrvs} / ${st.servers.length}`, s: `${st.servers.filter(s => s.spec?.type === "omlx").length} oMLX · ${st.servers.filter(s => s.spec?.type === "kubernetes").length} K8s GPU`, c: "var(--teal)", tab: "servers" },
        { l: "Models Ready", v: `${readyMdls} / ${st.models.length}`, s: `${loadedMdls} Loaded · ${st.models.filter(m => m.status?.phase === "OnDemand").length} On-Demand`, c: "var(--success)", tab: "models" },
        { l: "Active Jobs & Sweeps", v: activeTotal ? `${activeTotal} Running` : "Idle", s: activeSub, c: activeTotal ? "var(--orange)" : "var(--teal)", tab: runningOpts.length ? "optimize" : "jobs" },
        { l: "Smoke & Reports", v: smokeTotal ? `${smokePassed} / ${smokeTotal} Pass` : "Armed", s: cachedArtifactCfg?.configured ? `${cachedArtifactCfg.mode === "cosi" ? "COSI S3" : "S3"} auto-upload active` : "Auto-rollback armed", c: "var(--teal)", tab: "benchmarks", subId: "ovS3Sub" },
      ].map(k => `<div class="card kpi" style="cursor:pointer;" onclick="switchTab('${k.tab}')"><div class="kpi-bar" style="background:${k.c};"></div><div class="kpi-label">${esc(k.l)}</div><div class="kpi-val mono">${esc(k.v)}</div><div class="kpi-sub"${k.subId ? ` id="${k.subId}"` : ""}>${esc(k.s)}</div></div>`).join("");
    }

    // 2. Active & Latest Jobs / Optimizations / Benchmarks
    const jobsHost = document.getElementById("ovLatestJobs");
    if (jobsHost) {
      const items = [];
      opts.slice(0, 3).forEach(o => {
        const ost = o.status || {};
        const trials = ost.trials || [];
        const done = trials.filter(t => t.phase === "Succeeded" || t.phase === "Failed").length;
        const pct = ost.totalTrials ? Math.round((done / ost.totalTrials) * 100) : 0;
        const rec = ost.recommendedTrial != null ? trials[ost.recommendedTrial] : null;
        const chips = rec
          ? `<div class="bm-chips" style="margin-top:5px;">${rec.decodeTokPerSec ? `<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">C1</span><strong>${rec.decodeTokPerSec.toFixed(1)} t/s</strong></span>` : ""}${rec.peakTokPerSec ? `<span class="bm-chip"><span class="bm-chip-lbl">Peak</span><strong>${rec.peakTokPerSec.toFixed(0)} t/s</strong></span>` : ""}${rec.ttftP95Ms ? `<span class="bm-chip"><span class="bm-chip-lbl">TTFT p95</span><strong>${rec.ttftP95Ms.toFixed(0)}ms</strong></span>` : ""}</div>`
          : (ost.phase === "Running" ? `<div class="bar-track" style="margin-top:6px;max-width:260px;"><div class="bar-fill" style="width:${Math.max(12, pct)}%;background:var(--orange);"></div></div>` : "");
        const badgeStyle = ost.phase === "Running" ? "background:var(--orange-soft);color:var(--orange);" : (ost.phase === "Completed" || ost.phase === "Applied") ? "background:var(--success-soft);color:var(--success);" : "background:var(--surface-alt);color:var(--muted);";
        items.push({
          sortTs: new Date(ost.completedAt || ost.startedAt || o.metadata.creationTimestamp || 0).getTime() + (ost.phase === "Running" ? 1e15 : 0),
          html: `<div class="ov-row" onclick="M3Views.openOptDrawer('${esc(o.metadata.namespace)}','${esc(o.metadata.name)}')">
            <div style="min-width:0;flex:1;">
              <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
                <strong>${esc(o.spec?.modelRef || o.metadata.name)}</strong>
                <span class="badge" style="${badgeStyle}">Optimize · ${esc(ost.phase || "Pending")}${ost.phase === "Running" ? ` (${done}/${ost.totalTrials || trials.length})` : ost.recommendedTrial != null ? ` · Winner #${ost.recommendedTrial}` : ""}</span>
              </div>
              <div class="muted mono" style="font-size:11px;margin-top:2px;">${esc(o.metadata.name)} · ${esc(o.spec?.objective || "")}</div>
              ${chips}
            </div>
            <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(ost.completedAt || ost.startedAt || o.metadata.creationTimestamp))}</span>
          </div>`,
        });
      });

      st.benchmarks.slice(0, 6).forEach(b => {
        const bst = b.status || {}, hw = bst.hardware || {}, p = bst.performance || {}, ql = bst.quality || {}, kv = bst.kvCache || {}, wl = bst.workload || {};
        const chips = [];
        if (kv.avgSpeedupFactor) {
          chips.push(`<span class="bm-chip bm-chip-ok"><span class="bm-chip-lbl">Speedup</span><strong>${kv.avgSpeedupFactor.toFixed(1)}x</strong></span>`);
          chips.push(`<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">Saved</span><strong>${(kv.avgPrefillSavedPct || 0).toFixed(1)}%</strong></span>`);
        } else if (wl.totalRequests) {
          chips.push(`<span class="bm-chip bm-chip-orange"><span class="bm-chip-lbl">${esc((wl.profile || "wl").toUpperCase())}</span><strong>${(wl.goodputRPS || 0).toFixed(2)} r/s</strong></span>`);
          chips.push(`<span class="bm-chip"><span class="bm-chip-lbl">SLO</span><strong>${(wl.sloCompliancePct || 0).toFixed(0)}%</strong></span>`);
        } else {
          if (ql.totalCount) chips.push(`<span class="bm-chip bm-chip-ok"><span class="bm-chip-lbl">Qual</span><strong>${ql.overallScore.toFixed(1)}%</strong></span>`);
          if (p.singleStreamTokPerSec) chips.push(`<span class="bm-chip bm-chip-teal"><span class="bm-chip-lbl">C1</span><strong>${p.singleStreamTokPerSec.toFixed(1)} t/s</strong></span>`);
          if (p.peakTokPerSec) chips.push(`<span class="bm-chip"><span class="bm-chip-lbl">Peak</span><strong>${p.peakTokPerSec.toFixed(0)} t/s</strong></span>`);
        }
        const badgeStyle = bst.phase === "Running" ? "background:var(--teal-soft);color:var(--teal);" : bst.phase === "Succeeded" ? "background:var(--success-soft);color:var(--success);" : bst.phase === "Failed" ? "background:var(--err-soft);color:var(--err);" : "background:var(--surface-alt);color:var(--muted);";
        items.push({
          sortTs: new Date(bst.completedAt || bst.startedAt || b.metadata.creationTimestamp || 0).getTime() + (bst.phase === "Running" ? 1e15 : 0),
          html: `<div class="ov-row" onclick="openBenchDrawer('${esc(b.metadata.namespace)}','${esc(b.metadata.name)}')">
            <div style="min-width:0;flex:1;">
              <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
                <strong>${esc(b.spec?.modelRef || b.metadata.name)}</strong>
                <span class="badge" style="${badgeStyle}">${esc(b.spec?.suite || "benchmark")} · ${esc(bst.phase === "Succeeded" ? "Ready" : (bst.phase || "Pending"))}</span>
                ${bst.artifacts?.rawResultsURI ? `<span class="bm-chip bm-chip-teal" style="font-size:10px;">S3 ✓</span>` : ""}
              </div>
              <div class="muted mono" style="font-size:11px;margin-top:2px;">${esc(hw.server || b.spec?.serverRef || "")}${bst.duration ? " · " + esc(bst.duration) : ""}</div>
              ${bst.phase === "Running" ? `<div class="bar-track" style="margin-top:6px;max-width:260px;"><div class="bar-fill" style="width:${bst.progress || 10}%;background:var(--teal);"></div></div>` : chips.length ? `<div class="bm-chips" style="margin-top:5px;">${chips.join("")}</div>` : ""}
            </div>
            <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(bst.completedAt || bst.startedAt || b.metadata.creationTimestamp))}</span>
          </div>`,
        });
      });

      items.sort((a, b) => b.sortTs - a.sortTs);
      jobsHost.innerHTML = items.length
        ? items.slice(0, 6).map(x => x.html).join("")
        : `<div style="padding:24px;text-align:center;" class="muted">No benchmarks or optimization runs yet. Click <strong>+ Run Benchmark</strong> or <strong>+ New Optimization</strong> to get started.</div>`;
    }

    // 3. Fleet Servers Tiles
    const srvHost = document.getElementById("ovServersGrid");
    if (srvHost) {
      srvHost.innerHTML = st.servers.length
        ? st.servers.map(s => {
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
        }).join("")
        : `<div class="muted" style="font-size:12px;">No servers registered yet.</div>`;
    }

    // 4. Recent Activity Feed
    const actHost = document.getElementById("ovRecentActivity");
    if (actHost) {
      const recent = (st.activity || []).slice(0, 5);
      actHost.innerHTML = recent.length
        ? recent.map(a => `<div class="ov-row" onclick="switchTab('activity')">
            <div style="min-width:0;flex:1;">
              <span class="badge" style="background:${a.phase === "Failed" || a.phase === "Error" ? "var(--err-soft)" : "var(--teal-soft)"};color:${a.phase === "Failed" || a.phase === "Error" ? "var(--err)" : "var(--teal)"};font-size:10.5px;">${esc(a.kind || a.phase || "Event")}</span>
              <strong class="mono" style="margin-left:6px;font-size:12px;">${esc(a.name || "")}</strong>
              <span class="muted" style="margin-left:6px;font-size:12px;">${esc(a.message || "")}</span>
            </div>
            <span class="mono muted" style="font-size:11px;white-space:nowrap;">${esc(relTime(a.time || a.timestamp))}</span>
          </div>`).join("")
        : `<div style="padding:18px;text-align:center;" class="muted">No recent events.</div>`;
    }
  }

  window.renderOverview = renderOverview;
})();
