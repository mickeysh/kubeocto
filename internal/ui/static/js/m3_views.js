// KubeOcto Milestone 3 Views — ModelEndpoint (Routing) & ModelOptimization (Auto-Tuning)
(function () {
  const esc = (s) => String(s == null ? "" : s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");

  const ICO_INSPECT = `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M12 5C7 5 2.73 8.11 1 12.5 2.73 16.89 7 20 12 20s9.27-3.11 11-7.5C21.27 8.11 17 5 12 5zm0 12a4.5 4.5 0 1 1 0-9 4.5 4.5 0 0 1 0 9z"/></svg>`;
  const ICO_TRASH = `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M9 3a1 1 0 0 0-1 1v1H4a1 1 0 1 0 0 2h1v12a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V7h1a1 1 0 1 0 0-2h-4V4a1 1 0 0 0-1-1H9z"/></svg>`;

  const m3State = { endpoints: [], optimizations: [] };

  async function apiReq(url, opts) {
    const res = await fetch(url, Object.assign({ headers: { "Content-Type": "application/json" } }, opts || {}));
    const txt = await res.text();
    let data = null;
    try { data = txt ? JSON.parse(txt) : null; } catch (_) { data = txt; }
    if (!res.ok) throw new Error((data && data.error) || txt || `HTTP ${res.status}`);
    return data;
  }

  function showToast(msg) {
    if (typeof window.toast === "function") window.toast(msg);
  }

  function badge(phase) {
    const p = String(phase || "Pending");
    const cls = (p === "Ready" || p === "Completed" || p === "Applied" || p === "Succeeded")
      ? "background:var(--success-soft);color:var(--success);"
      : (p === "Running" || p === "Degraded")
      ? "background:var(--orange-soft);color:var(--orange);"
      : p === "Failed"
      ? "background:var(--err-soft);color:var(--err);"
      : "background:var(--teal-soft);color:var(--teal);";
    return `<span class="badge" style="${cls}">${esc(p)}</span>`;
  }

  // ==================== MODEL ENDPOINTS ====================
  async function loadEndpoints() {
    const ns = window.state?.ns || "all";
    try {
      const data = await apiReq(`/api/v1/endpoints?namespace=${encodeURIComponent(ns)}`);
      m3State.endpoints = Array.isArray(data) ? data : [];
    } catch (_) {
      m3State.endpoints = [];
    }
    const cnt = document.getElementById("cntEndpoints");
    if (cnt) cnt.textContent = m3State.endpoints.length;
    renderEndpoints();
  }

  function renderEndpoints() {
    const body = document.getElementById("endpointsBody");
    if (!body) return;
    const list = m3State.endpoints;
    if (!list.length) {
      body.innerHTML = `<tr><td colspan="6" style="text-align:center; padding:28px;" class="muted">No <span class="mono">ModelEndpoint</span> routes configured yet. Click <strong>+ Create Endpoint</strong> to map a logical model name to weighted backends for LiteLLM or Gateway API.</td></tr>`;
      return;
    }
    body.innerHTML = list.map(ep => {
      const st = ep.status || {};
      const backends = st.resolvedBackends || ep.spec?.backends || [];
      const chips = backends.map(b => {
        const ok = b.healthy;
        const tone = ok ? "bm-chip-ok" : "bm-chip-orange";
        return `<span class="bm-chip ${tone}"><strong>${esc(b.modelRef)}</strong><span class="bm-chip-lbl">w=${b.weight || 100}${b.fallback ? " · fallback" : ""}</span></span>`;
      }).join("");
      const targets = [st.generatedConfigMap ? `CM/${st.generatedConfigMap}` : "", st.generatedHTTPRoute ? `HTTPRoute/${st.generatedHTTPRoute}` : ""].filter(Boolean).join(" · ") || "—";
      return `<tr onclick="M3Views.openEndpointDrawer('${esc(ep.metadata.namespace)}','${esc(ep.metadata.name)}')">
        <td><div style="font-weight:600;" class="mono">${esc(ep.spec?.logicalName || ep.metadata.name)}</div><div class="muted mono" style="font-size:11px;">${esc(ep.metadata.namespace)}/${esc(ep.metadata.name)}</div></td>
        <td><span class="tag mono" style="background:var(--teal-soft);color:var(--teal);">${esc(ep.spec?.adapter || "litellm")}</span></td>
        <td><div class="bm-chips">${chips || `<span class="muted">—</span>`}</div></td>
        <td class="mono" style="font-size:11.5px;">${esc(targets)}</td>
        <td>${badge(st.phase)}<div class="muted mono" style="font-size:10.5px;margin-top:2px;">${st.healthyBackends || 0}/${st.totalBackends || backends.length} healthy</div></td>
        <td style="text-align:right; white-space:nowrap;" onclick="event.stopPropagation()">
          <div class="row-actions">
            <button class="icon-btn ic-teal" title="Inspect Endpoint" onclick="M3Views.openEndpointDrawer('${esc(ep.metadata.namespace)}','${esc(ep.metadata.name)}')">${ICO_INSPECT}</button>
            <button class="icon-btn ic-danger" title="Delete Endpoint" onclick="M3Views.deleteEndpoint('${esc(ep.metadata.namespace)}','${esc(ep.metadata.name)}')">${ICO_TRASH}</button>
          </div>
        </td>
      </tr>`;
    }).join("");
  }

  function openEndpointModal() {
    const ns = (window.state?.ns && window.state.ns !== "all") ? window.state.ns : (window.state?.namespaces?.[0] || "models");
    const mdls = (window.state?.models || []).filter(m => m.metadata.namespace === ns);
    const listEl = document.getElementById("epBackendList");
    if (listEl) {
      listEl.innerHTML = mdls.length
        ? mdls.map((m, idx) => `<div style="display:flex;align-items:center;gap:8px;padding:6px 8px;border-radius:8px;background:var(--surface-alt);font-size:12px;">
            <input type="checkbox" class="ep-b-chk" value="${esc(m.metadata.name)}" ${idx === 0 ? "checked" : ""} />
            <span class="mono" style="flex:1;font-weight:600;">${esc(m.metadata.name)} <span class="muted">(${esc(m.spec?.engine || "")})</span></span>
            <input type="number" class="input mono ep-b-w" data-model="${esc(m.metadata.name)}" value="100" min="1" max="100" style="width:68px;" title="Weight" />
            <label style="display:flex;align-items:center;gap:4px;font-size:11px;"><input type="checkbox" class="ep-b-fb" data-model="${esc(m.metadata.name)}" /> fallback</label>
          </div>`).join("")
        : `<div class="muted" style="font-size:12px;">No models in namespace ${esc(ns)}.</div>`;
    }
    const nsLbl = document.getElementById("epTargetNs");
    if (nsLbl) nsLbl.textContent = `namespace: ${ns}`;
    document.getElementById("epModalWrap")?.classList.add("open");
  }

  function closeEndpointModal() {
    document.getElementById("epModalWrap")?.classList.remove("open");
  }

  async function submitEndpoint() {
    const ns = (window.state?.ns && window.state.ns !== "all") ? window.state.ns : (window.state?.namespaces?.[0] || "models");
    const name = (document.getElementById("epName")?.value || "").trim();
    const logicalName = (document.getElementById("epLogicalName")?.value || "").trim();
    const adapter = document.getElementById("epAdapter")?.value || "litellm";
    const strategy = document.getElementById("epLiteLLMStrategy")?.value || "latency-based-routing";
    const gwParent = (document.getElementById("epGwParent")?.value || "").trim();
    const backends = [];
    document.querySelectorAll(".ep-b-chk:checked").forEach(chk => {
      const m = chk.value;
      const w = Number(document.querySelector(`.ep-b-w[data-model="${m}"]`)?.value) || 100;
      const fb = Boolean(document.querySelector(`.ep-b-fb[data-model="${m}"]`)?.checked);
      backends.push({ modelRef: m, weight: w, priority: fb ? 2 : 1, fallback: fb });
    });
    if (!name || !logicalName || !backends.length) {
      return showToast("Name, Logical Name, and at least one backend Model are required");
    }
    try {
      await apiReq("/api/v1/endpoints", {
        method: "POST",
        body: JSON.stringify({
          namespace: ns, name, logicalName, adapter, backends,
          litellm: { routerStrategy: strategy },
          gateway: gwParent ? { parentGatewayName: gwParent } : undefined,
        }),
      });
      closeEndpointModal();
      showToast(`Created ModelEndpoint/${name}`);
      await loadEndpoints();
    } catch (e) {
      showToast("Failed to create endpoint: " + e.message);
    }
  }

  function openEndpointDrawer(ns, name) {
    const ep = m3State.endpoints.find(x => x.metadata.namespace === ns && x.metadata.name === name);
    if (!ep) return;
    const st = ep.status || {};
    document.getElementById("drawerTitle").textContent = ep.spec?.logicalName || ep.metadata.name;
    document.getElementById("drawerSub").textContent = `ModelEndpoint/${ns}/${name} · adapter: ${ep.spec?.adapter || "litellm"}`;
    document.getElementById("drawerCloneBtn")?.classList.add("hidden");
    const epTabs = document.getElementById("drawerTabsBar");
    if (epTabs) epTabs.innerHTML = `<nav class="tabs"><button class="tab active" style="font-size:13px;">Routing &amp; Config</button></nav>`;
    if (window.state) { window.state.drawerKind = "endpoint"; window.state.selected = { ns, name }; }
    const backends = st.resolvedBackends || [];
    const yamlText = st.litellmYAML || "# Pending reconciliation...";
    document.getElementById("drawerBody").innerHTML = `
      <div class="grid-3">
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Phase</div><div style="margin-top:4px;">${badge(st.phase)}</div></div>
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Healthy Backends</div><div class="mono" style="font-size:18px;font-weight:700;color:var(--success);">${st.healthyBackends || 0} / ${st.totalBackends || 0}</div></div>
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Generated ConfigMap</div><div class="mono" style="font-size:12px;font-weight:600;margin-top:4px;">${esc(st.generatedConfigMap || "—")}</div></div>
      </div>
      <div class="card" style="padding:12px;">
        <strong style="font-size:12px;color:var(--teal);">Resolved Backends</strong>
        <div class="table-wrap" style="margin-top:8px;">
          <table style="font-size:11.5px;">
            <thead><tr><th>Model</th><th>Endpoint</th><th>Weight</th><th>Role</th><th>Health</th></tr></thead>
            <tbody class="mono">
              ${backends.map(b => `<tr>
                <td><strong>${esc(b.modelRef)}</strong></td>
                <td>${esc(b.endpoint || "—")}</td>
                <td>${b.weight}</td>
                <td>${b.fallback ? "fallback" : "primary"}</td>
                <td style="color:${b.healthy ? "var(--success)" : "var(--err)"};font-weight:700;">${b.healthy ? "Healthy" : esc(b.message || "Unhealthy")}</td>
              </tr>`).join("")}
            </tbody>
          </table>
        </div>
      </div>
      <div class="card" style="padding:12px;">
        <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:8px;">
          <strong style="font-size:12px;color:var(--orange);">Generated LiteLLM Router YAML</strong>
          <button class="btn btn-ghost btn-sm" onclick="navigator.clipboard.writeText(document.getElementById('epYamlPre').textContent); toast('Copied LiteLLM YAML')">Copy YAML</button>
        </div>
        <pre id="epYamlPre" class="log-box mono" style="max-height:280px;">${esc(yamlText)}</pre>
      </div>
      ${st.generatedHTTPRoute ? `<div class="card" style="padding:10px 12px;font-size:12px;"><strong>Gateway API HTTPRoute:</strong> <span class="mono">${esc(ns)}/${esc(st.generatedHTTPRoute)}</span></div>` : ""}
    `;
    document.getElementById("backdrop").classList.add("open");
    document.getElementById("drawer").classList.add("open");
  }

  async function deleteEndpoint(ns, name) {
    if (!confirm(`Delete ModelEndpoint ${ns}/${name}?`)) return;
    try {
      await apiReq(`/api/v1/endpoints/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`, { method: "DELETE" });
      showToast(`Deleted ModelEndpoint/${name}`);
      await loadEndpoints();
    } catch (e) {
      showToast("Delete failed: " + e.message);
    }
  }

  // ==================== MODEL OPTIMIZATIONS ====================
  async function loadOptimizations() {
    const ns = window.state?.ns || "all";
    try {
      const data = await apiReq(`/api/v1/optimizations?namespace=${encodeURIComponent(ns)}`);
      m3State.optimizations = Array.isArray(data) ? data : [];
    } catch (_) {
      m3State.optimizations = [];
    }
    const cnt = document.getElementById("cntOpt");
    if (cnt) cnt.textContent = m3State.optimizations.length;
    renderOptimizations();
    if (typeof window.renderOverview === "function") window.renderOverview();
  }

  function renderOptimizations() {
    const body = document.getElementById("optBody");
    if (!body) return;
    const list = m3State.optimizations;
    if (!list.length) {
      body.innerHTML = `<tr><td colspan="6" style="text-align:center; padding:28px;" class="muted">No <span class="mono">ModelOptimization</span> runs yet. Click <strong>+ New Optimization</strong> to sweep engine parameters on isolated trial Deployments and find the Pareto-optimal configuration.</td></tr>`;
      return;
    }
    body.innerHTML = list.map(o => {
      const st = o.status || {};
      const trials = st.trials || [];
      const doneCnt = trials.filter(t => t.phase === "Succeeded" || t.phase === "Failed").length;
      const rec = st.recommendedTrial != null ? trials[st.recommendedTrial] : null;
      const winHtml = rec
        ? `<span class="bm-chip bm-chip-ok"><strong>Trial #${rec.index}</strong><span>${rec.peakTokPerSec ? rec.peakTokPerSec.toFixed(0) + " t/s" : ""}</span></span>`
        : `<span class="muted">—</span>`;
      return `<tr onclick="M3Views.openOptDrawer('${esc(o.metadata.namespace)}','${esc(o.metadata.name)}')">
        <td><div style="font-weight:600;">${esc(o.spec?.modelRef || "")}</div><div class="muted mono" style="font-size:11px;">${esc(o.metadata.namespace)}/${esc(o.metadata.name)}</div></td>
        <td><span class="tag mono" style="background:var(--teal-soft);color:var(--teal);">${esc(o.spec?.objective || "maximize-throughput")}</span><div class="muted mono" style="font-size:10.5px;margin-top:2px;">suite: ${esc(o.spec?.benchmarkSuite || "quick")}</div></td>
        <td class="mono">${doneCnt} / ${st.totalTrials || trials.length} trials</td>
        <td>${winHtml}</td>
        <td>${badge(st.phase)}${st.appliedTrial != null ? `<div class="muted mono" style="font-size:10px;margin-top:2px;">applied #${st.appliedTrial}</div>` : ""}</td>
        <td style="text-align:right; white-space:nowrap;" onclick="event.stopPropagation()">
          <div class="row-actions">
            <button class="icon-btn ic-teal" title="Inspect Trials" onclick="M3Views.openOptDrawer('${esc(o.metadata.namespace)}','${esc(o.metadata.name)}')">${ICO_INSPECT}</button>
            <button class="icon-btn ic-danger" title="Delete Optimization" onclick="M3Views.deleteOptimization('${esc(o.metadata.namespace)}','${esc(o.metadata.name)}')">${ICO_TRASH}</button>
          </div>
        </td>
      </tr>`;
    }).join("");
  }

  function openOptModal() {
    const ns = (window.state?.ns && window.state.ns !== "all") ? window.state.ns : (window.state?.namespaces?.[0] || "models");
    const mdls = (window.state?.models || []).filter(m => m.metadata.namespace === ns);
    const sel = document.getElementById("optModel");
    if (sel) {
      sel.innerHTML = mdls.map(m => `<option value="${esc(m.metadata.namespace)}/${esc(m.metadata.name)}">${esc(m.metadata.name)} (${esc(m.spec?.engine || "k8s")})</option>`).join("") || `<option value="">No models in namespace</option>`;
    }
    const nsLbl = document.getElementById("optTargetNs");
    if (nsLbl) nsLbl.textContent = `namespace: ${ns}`;
    syncOptModelType();
    document.getElementById("optModalWrap")?.classList.add("open");
  }

  function syncOptModelType() {
    const val = document.getElementById("optModel")?.value || "";
    const [ns, name] = val.split("/");
    const m = (window.state?.models || []).find(x => x.metadata.namespace === ns && x.metadata.name === name);
    const isOmlx = m && (m.spec?.engine === "omlx" || Boolean(m.spec?.omlx));
    document.getElementById("optK8sSpace")?.classList.toggle("hidden", isOmlx);
    document.getElementById("optOmlxSpace")?.classList.toggle("hidden", !isOmlx);
    if (m && !isOmlx) {
      // Auto-prefill GPU util, max-num-seqs, and kv-cache-dtype from existing container args to avoid OOM on shared nodes
      const args = m.spec?.kubernetes?.template?.spec?.containers?.[0]?.args || [];
      let curGpu = "", curSeqs = "", curKv = "";
      for (let i = 0; i < args.length; i++) {
        if (args[i] === "--gpu-memory-utilization" && args[i + 1]) curGpu = args[i + 1];
        else if (args[i].startsWith("--gpu-memory-utilization=")) curGpu = args[i].split("=")[1];
        if (args[i] === "--max-num-seqs" && args[i + 1]) curSeqs = args[i + 1];
        else if (args[i].startsWith("--max-num-seqs=")) curSeqs = args[i].split("=")[1];
        if (args[i] === "--kv-cache-dtype" && args[i + 1]) curKv = args[i + 1];
        else if (args[i].startsWith("--kv-cache-dtype=")) curKv = args[i].split("=")[1];
      }
      const gpuEl = document.getElementById("optGpuUtil");
      if (gpuEl && curGpu) {
        const g = parseFloat(curGpu);
        const g2 = !isNaN(g) ? Math.min(0.95, g + 0.05).toFixed(2) : "";
        gpuEl.value = g2 && g2 !== curGpu ? `${curGpu},${g2}` : curGpu;
      }
      const seqEl = document.getElementById("optMaxSeqs");
      if (seqEl && curSeqs) {
        const s = parseInt(curSeqs, 10);
        seqEl.value = s > 0 ? `${s},${s * 2}` : curSeqs;
      }
      const kvEl = document.getElementById("optKvDtype");
      if (kvEl) {
        kvEl.value = curKv || "";
      }
    }
  }

  function closeOptModal() {
    document.getElementById("optModalWrap")?.classList.remove("open");
  }

  async function submitOptimization() {
    const val = document.getElementById("optModel")?.value || "";
    if (!val) return showToast("Select a Model first");
    const [ns, modelRef] = val.split("/");
    const m = (window.state?.models || []).find(x => x.metadata.namespace === ns && x.metadata.name === modelRef);
    const isOmlx = m && (m.spec?.engine === "omlx" || Boolean(m.spec?.omlx));
    const parseCSV = (id) => (document.getElementById(id)?.value || "").split(",").map(s => s.trim()).filter(Boolean);
    const parseBools = (id) => parseCSV(id).map(v => v === "true");
    const maxTTFT = Number(document.getElementById("optMaxTTFT")?.value) || 0;
    const minQual = Number(document.getElementById("optMinQual")?.value) || 0;

    let searchSpace;
    if (isOmlx) {
      const ctxs = parseCSV("optOmlxCtx").map(Number).filter(n => n > 0);
      const temps = parseCSV("optOmlxTemp");
      const thinks = parseBools("optOmlxThink");
      const ples = parseBools("optOmlxPle");
      searchSpace = {
        maxContextWindow: ctxs.length ? ctxs : undefined,
        temperature: temps.length ? temps : undefined,
        enableThinking: thinks.length ? thinks : undefined,
        qwen4PleSSDOffload: ples.length ? ples : undefined,
        maxTrials: Number(document.getElementById("optOmlxMaxTrials")?.value) || 4,
      };
    } else {
      const gpuUtil = parseCSV("optGpuUtil");
      const maxSeqs = parseCSV("optMaxSeqs").map(Number).filter(n => n > 0);
      const kvDtypes = parseCSV("optKvDtype");
      searchSpace = {
        gpuMemoryUtilization: gpuUtil.length ? gpuUtil : undefined,
        maxNumSeqs: maxSeqs.length ? maxSeqs : undefined,
        kvCacheDtype: kvDtypes.length ? kvDtypes : undefined,
        maxTrials: Number(document.getElementById("optMaxTrials")?.value) || 4,
      };
    }
    try {
      await apiReq("/api/v1/optimizations", {
        method: "POST",
        body: JSON.stringify({
          namespace: ns,
          modelRef,
          objective: document.getElementById("optObjective")?.value || "maximize-throughput",
          benchmarkSuite: document.getElementById("optSuite")?.value || "quick",
          autoApply: Boolean(document.getElementById("optAutoApply")?.checked),
          constraints: (maxTTFT > 0 || minQual > 0) ? { maxTTFTP95Ms: maxTTFT || undefined, minQualityScore: minQual || undefined } : undefined,
          searchSpace,
        }),
      });
      closeOptModal();
      showToast(`Started ModelOptimization for ${modelRef}`);
      await loadOptimizations();
    } catch (e) {
      showToast("Optimization failed: " + e.message);
    }
  }

  function openOptDrawer(ns, name) {
    const o = m3State.optimizations.find(x => x.metadata.namespace === ns && x.metadata.name === name);
    if (!o) return;
    const st = o.status || {};
    const trials = st.trials || [];
    document.getElementById("drawerTitle").textContent = `Optimize ${o.spec?.modelRef || ""}`;
    document.getElementById("drawerSub").textContent = `ModelOptimization/${ns}/${name} · objective: ${o.spec?.objective || ""}`;
    document.getElementById("drawerCloneBtn")?.classList.add("hidden");
    const optTabs = document.getElementById("drawerTabsBar");
    if (optTabs) optTabs.innerHTML = `<nav class="tabs"><button class="tab active" style="font-size:13px;">Trials &amp; Pareto Frontier</button></nav>`;
    if (window.state) { window.state.drawerKind = "optimization"; window.state.selected = { ns, name }; }
    document.getElementById("drawerBody").innerHTML = `
      <div class="grid-3">
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Phase</div><div style="margin-top:4px;">${badge(st.phase)}</div></div>
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Progress</div><div class="mono" style="font-size:18px;font-weight:700;">${trials.filter(t => t.phase === "Succeeded" || t.phase === "Failed").length} / ${st.totalTrials || trials.length}</div></div>
        <div class="card" style="padding:10px;"><div class="muted" style="font-size:11px;">Recommended</div><div class="mono" style="font-size:18px;font-weight:700;color:var(--success);">${st.recommendedTrial != null ? "Trial #" + st.recommendedTrial : "—"}</div></div>
      </div>
      <div class="card" style="padding:12px;">
        <strong style="font-size:12px;color:var(--teal);">Isolated Trial Results</strong>
        <div class="table-wrap" style="margin-top:8px;">
          <table style="font-size:11.5px;">
            <thead><tr><th>#</th><th>Parameters</th><th>Peak / C1</th><th>TTFT p95</th><th>Quality</th><th>Status</th><th></th></tr></thead>
            <tbody class="mono">
              ${trials.map(t => {
                const p = t.params || {};
                const flags = [
                  p.gpuMemoryUtilization ? `gpu=${p.gpuMemoryUtilization}` : "",
                  p.maxNumSeqs ? `seqs=${p.maxNumSeqs}` : "",
                  p.kvCacheDtype ? `kv=${p.kvCacheDtype}` : "",
                  p.maxContextWindow ? `ctx=${p.maxContextWindow}` : "",
                  p.enableThinking != null ? `think=${p.enableThinking}` : "",
                  p.qwen4PleSSDOffload != null ? `ple_ssd=${p.qwen4PleSSDOffload}` : "",
                  p.temperature ? `temp=${p.temperature}` : "",
                ].filter(Boolean).join(" · ") || "baseline";
                const isRec = st.recommendedTrial === t.index;
                const canApply = t.phase === "Succeeded" && st.phase === "Completed";
                return `<tr style="${isRec ? "background:var(--success-soft);" : ""}">
                  <td><strong>#${t.index}</strong>${t.paretoOptimal ? ` <span class="bm-chip bm-chip-teal" style="font-size:9.5px;">PARETO</span>` : ""}</td>
                  <td>${esc(flags)}</td>
                  <td>${t.peakTokPerSec ? `${t.peakTokPerSec.toFixed(0)} / ${(t.decodeTokPerSec || 0).toFixed(1)}` : "—"}</td>
                  <td>${t.ttftP95Ms ? t.ttftP95Ms.toFixed(0) + "ms" : "—"}</td>
                  <td>${t.qualityScore ? t.qualityScore.toFixed(1) + "%" : "—"}</td>
                  <td>${badge(t.phase)}${t.phase === "Succeeded" && !t.constraintsMet ? `<div style="color:var(--orange);font-size:10px;">constraint failed</div>` : ""}</td>
                  <td style="text-align:right;">${canApply ? `<button class="btn btn-teal btn-sm" onclick="M3Views.applyOptTrial('${esc(ns)}','${esc(name)}',${t.index})">Apply</button>` : (st.appliedTrial === t.index ? `<span style="color:var(--success);font-weight:700;">Applied</span>` : "")}</td>
                </tr>`;
              }).join("")}
            </tbody>
          </table>
        </div>
      </div>
      ${st.message ? `<div class="muted mono" style="font-size:11px;">${esc(st.message)}</div>` : ""}
    `;
    document.getElementById("backdrop").classList.add("open");
    document.getElementById("drawer").classList.add("open");
  }

  async function applyOptTrial(ns, name, trialIndex) {
    if (!confirm(`Apply Trial #${trialIndex} parameters to target Model as a new revision?`)) return;
    try {
      await apiReq(`/api/v1/optimizations/${encodeURIComponent(ns)}/${encodeURIComponent(name)}/apply`, {
        method: "POST",
        body: JSON.stringify({ trialIndex }),
      });
      showToast(`Applying Trial #${trialIndex} as a new Model revision…`);
      await loadOptimizations();
      openOptDrawer(ns, name);
    } catch (e) {
      showToast("Apply failed: " + e.message);
    }
  }

  async function deleteOptimization(ns, name) {
    if (!confirm(`Delete ModelOptimization ${ns}/${name}?`)) return;
    try {
      await apiReq(`/api/v1/optimizations/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`, { method: "DELETE" });
      showToast(`Deleted ModelOptimization/${name}`);
      await loadOptimizations();
    } catch (e) {
      showToast("Delete failed: " + e.message);
    }
  }

  window.M3Views = {
    getState: () => m3State,
    loadEndpoints,
    renderEndpoints,
    openEndpointModal,
    closeEndpointModal,
    submitEndpoint,
    openEndpointDrawer,
    deleteEndpoint,
    loadOptimizations,
    renderOptimizations,
    openOptModal,
    syncOptModelType,
    closeOptModal,
    submitOptimization,
    openOptDrawer,
    applyOptTrial,
    deleteOptimization,
  };
})();

