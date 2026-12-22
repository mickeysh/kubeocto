/* KubeOcto v0.3.3 — Unified Jobs Console (K8s Jobs + In-Process Benchmarks) */
(function () {
  const esc = (s) =>
    String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const SICO = {
    logs: `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M4 4a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2H4zm2.3 5.3a1 1 0 0 1 1.4 0l2.5 2.5a1 1 0 0 1 0 1.4l-2.5 2.5a1 1 0 1 1-1.4-1.4L8.08 12.5 6.3 10.7a1 1 0 0 1 0-1.4zM12 15a1 1 0 0 1 1-1h4a1 1 0 1 1 0 2h-4a1 1 0 0 1-1-1z"/></svg>`,
    stop: `<svg viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="6" width="12" height="12" rx="2"/></svg>`,
    retry: `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M12 4a8 8 0 1 0 7.75 10h-2.1A6 6 0 1 1 12 6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35A7.96 7.96 0 0 0 12 4z"/></svg>`,
    trash: `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M9 3a1 1 0 0 0-1 1v1H4a1 1 0 1 0 0 2h1v12a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V7h1a1 1 0 1 0 0-2h-4V4a1 1 0 0 0-1-1H9zm1 5a1 1 0 0 1 1 1v8a1 1 0 1 1-2 0V9a1 1 0 0 1 1-1zm4 0a1 1 0 0 1 1 1v8a1 1 0 1 1-2 0V9a1 1 0 0 1 1-1z"/></svg>`,
  };

  const jState = { kind: "all", status: "all", search: "", logTimer: null };

  function kindBadge(kind) {
    const map = {
      "cache-warm": ["var(--teal-soft)", "var(--teal)", "Cache Warm"],
      "cache-scan": ["var(--teal-soft)", "var(--teal)", "Cache Scan"],
      "cache-prune": ["var(--orange-soft)", "var(--orange)", "Cache Prune"],
      "lm-eval": ["var(--orange-soft)", "var(--orange)", "lm-eval Job"],
      "benchmark": ["var(--surface-alt)", "var(--text)", "Benchmark"],
    };
    const [bg, fg, label] = map[kind] || ["var(--surface-alt)", "var(--muted)", kind || "Job"];
    return `<span class="tag mono" style="background:${bg};color:${fg};">${esc(label)}</span>`;
  }

  function statusBadge(st, progress) {
    const map = {
      Running: ["var(--teal-soft)", "var(--teal)", true],
      Pending: ["var(--warn-soft)", "var(--warn)", true],
      Succeeded: ["var(--success-soft)", "var(--success)", false],
      Failed: ["var(--err-soft)", "var(--err)", false],
    };
    const [bg, fg, pulse] = map[st] || ["var(--surface-alt)", "var(--muted)", false];
    const pct = st === "Running" && progress ? ` ${progress}%` : "";
    return `<span class="badge" style="background:${bg};color:${fg};"><span class="dot ${pulse ? "pulse" : ""}" style="background:${fg};"></span>${esc(st || "Pending")}${pct}</span>`;
  }

  window.setJobsFilter = function (type, val) {
    jState[type] = val;
    if (type === "kind") {
      document.querySelectorAll("#jobsKindPills .pill").forEach((b) => b.classList.toggle("active", b.dataset.kind === val));
    } else if (type === "status") {
      document.querySelectorAll("#jobsStatusPills .pill").forEach((b) => b.classList.toggle("active", b.dataset.status === val));
    }
    window.renderJobs();
  };

  function updateJobsPill(list) {
    const activeCount = list.filter((j) => j.status === "Running" || j.status === "Pending").length;
    const pill = document.getElementById("cntJobs");
    if (!pill) return;
    pill.textContent = activeCount > 0 ? `${activeCount} active` : String(list.length);
    pill.style.background = activeCount > 0 ? "var(--teal-soft)" : "";
    pill.style.color = activeCount > 0 ? "var(--teal)" : "";
  }

  function matchesJobFilter(j, q) {
    if (jState.kind !== "all" && j.kind !== jState.kind) return false;
    if (jState.status === "active" && j.status !== "Running" && j.status !== "Pending") return false;
    if (jState.status !== "all" && jState.status !== "active" && j.status !== jState.status) return false;
    if (q && !`${j.name} ${j.ownerName} ${j.kind} ${j.nodeName} ${j.message}`.toLowerCase().includes(q)) return false;
    return true;
  }

  function renderJobRow(j) {
    const isActive = j.status === "Running" || j.status === "Pending";
    const started = j.startedAt ? new Date(j.startedAt).toLocaleString() : "—";
    const ns = esc(j.namespace), name = esc(j.name);
    const ownerInfo = `${esc(j.ownerKind || "")}${j.ownerName ? ": " + esc(j.ownerName) : ""}`;
    const msgHtml = j.message ? `<div class="muted truncate" style="font-size:11px;max-width:220px;margin-top:2px;">${esc(j.message)}</div>` : "";
    const actionBtn = isActive
      ? `<button class="icon-btn ic-danger" title="Stop Job" aria-label="Stop" onclick="stopJob('${ns}','${name}')">${SICO.stop}</button>`
      : `<button class="icon-btn ic-orange" title="Restart / Retry Job" aria-label="Retry" onclick="retryJob('${ns}','${name}')">${SICO.retry}</button>`;
    return `<tr onclick="openJobDrawer('${ns}','${name}')">
      <td>
        <div style="font-weight:600;" class="mono">${name}</div>
        <div class="muted" style="font-size:11px;">${ownerInfo} · <span class="mono">${esc(j.source)}</span></div>
      </td>
      <td>${kindBadge(j.kind)}</td>
      <td class="mono" style="font-size:12px;">${esc(j.nodeName || "—")}</td>
      <td>${statusBadge(j.status, j.progress)}${msgHtml}</td>
      <td class="mono" style="font-size:12px;">${esc(j.duration || "—")}</td>
      <td class="mono muted" style="font-size:11px;">${esc(started)}</td>
      <td style="text-align:right;" onclick="event.stopPropagation()">
        <div class="row-actions">
          <button class="icon-btn ic-teal" title="View Logs & Events" aria-label="Logs" onclick="openJobDrawer('${ns}','${name}')">${SICO.logs}</button>
          ${actionBtn}
          <button class="icon-btn ic-danger" title="Delete Job" aria-label="Delete" onclick="deleteJob('${ns}','${name}')">${SICO.trash}</button>
        </div>
      </td>
    </tr>`;
  }

  window.renderJobs = function () {
    const body = document.getElementById("jobsBody");
    const list = (window.state && window.state.jobs) || [];
    updateJobsPill(list);
    if (!body) return;

    const q = (document.getElementById("jobsSearch")?.value || "").trim().toLowerCase();
    const filtered = list.filter((j) => matchesJobFilter(j, q));
    if (!filtered.length) {
      body.innerHTML = `<tr><td colspan="7" class="muted" style="text-align:center;padding:28px;">No matching KubeOcto jobs found.</td></tr>`;
      return;
    }
    body.innerHTML = filtered.map(renderJobRow).join("");
  };

  window.openJobDrawer = async function (ns, name) {
    const job = ((window.state && window.state.jobs) || []).find((j) => j.namespace === ns && j.name === name);
    if (!job) return;
    if (jState.logTimer) { clearInterval(jState.logTimer); jState.logTimer = null; }
    window.state.drawerKind = "job";
    window.state.selected = job;
    window.state.dtab = "logs";
    document.getElementById("drawerCloneBtn")?.classList.add("hidden");
    document.getElementById("backdrop")?.classList.add("open");
    document.getElementById("drawer")?.classList.add("open");
    await renderJobDrawer(job);
  };

  async function renderJobDrawer(job) {
    const title = document.getElementById("drawerTitle");
    const sub = document.getElementById("drawerSub");
    const tabsBar = document.getElementById("drawerTabsBar");
    const body = document.getElementById("drawerBody");
    if (!body) return;

    title.textContent = job.name;
    sub.textContent = `${job.namespace} · ${job.kind} · ${job.source}`;
    const isActive = job.status === "Running" || job.status === "Pending";
    tabsBar.innerHTML = `<div style="display:flex;align-items:center;justify-content:space-between;width:100%;padding:8px 0;gap:8px;flex-wrap:wrap;">
      <div>${statusBadge(job.status, job.progress)} <span class="mono muted" style="font-size:11px;margin-left:6px;">${esc(job.duration || "")}</span></div>
      <div style="display:flex;gap:6px;">
        <button class="btn btn-ghost btn-sm" onclick="refreshJobDrawerLogs()">Refresh Logs</button>
        ${isActive ? `<button class="btn btn-danger btn-sm" onclick="stopJob('${esc(job.namespace)}','${esc(job.name)}')">Stop</button>` : `<button class="btn btn-teal btn-sm" onclick="retryJob('${esc(job.namespace)}','${esc(job.name)}')">Retry</button>`}
      </div>
    </div>`;

    body.innerHTML = `<div class="muted" style="font-size:12px;">Loading job logs and pod events…</div>`;
    await window.refreshJobDrawerLogs();
  }

  window.refreshJobDrawerLogs = async function () {
    const job = window.state && window.state.selected;
    if (!job || window.state.drawerKind !== "job") return;
    const body = document.getElementById("drawerBody");
    const tail = document.getElementById("jobTailSel")?.value || "400";
    const prev = document.getElementById("jobPrevChk")?.checked ? "true" : "false";
    try {
      const data = await window.api(`/api/v1/jobs/${encodeURIComponent(job.namespace)}/${encodeURIComponent(job.name)}/logs?tail=${tail}&previous=${prev}`);
      const evs = data.events || [];
      const evHtml = evs.length
        ? `<div class="card" style="padding:12px;">
            <strong style="font-size:12px;">Kubernetes Events (${evs.length})</strong>
            <div style="margin-top:8px;display:flex;flex-direction:column;gap:6px;">
              ${evs.map((e) => {
                const isWarn = e.type === "Warning";
                const col = isWarn ? "var(--warn)" : "var(--teal)";
                return `<div style="font-size:11.5px;padding:6px 8px;border-radius:6px;background:var(--surface-alt);border-left:3px solid ${col};">
                  <div style="display:flex;justify-content:space-between;gap:8px;">
                    <strong>${esc(e.reason)}</strong>
                    <span class="mono muted" style="font-size:10.5px;">${e.count > 1 ? `×${e.count} · ` : ""}${esc(e.lastSeen ? new Date(e.lastSeen).toLocaleTimeString() : "")}</span>
                  </div>
                  <div class="muted" style="margin-top:2px;">${esc(e.message)}</div>
                </div>`;
              }).join("")}
            </div>
          </div>`
        : "";
      const isK8s = (data.source || job.source) === "k8s-job";
      const ownerBtn = data.ownerKind === "ModelBenchmark" && data.ownerName
        ? `<button class="btn btn-ghost btn-sm" onclick="openBenchDrawer('${esc(job.namespace)}','${esc(data.ownerName)}')">Open Benchmark Report</button>`
        : "";
      body.innerHTML = `
        <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
          <span class="mono muted" style="font-size:11px;">
            ${data.podName ? `Pod: ${esc(data.podName)} (${esc(data.podPhase || "")}${data.nodeName ? " · " + esc(data.nodeName) : ""})` : "In-Process Execution Trace"}
          </span>
          <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;">
            ${isK8s ? `<select id="jobTailSel" class="input mono" style="height:28px;padding:2px 6px;" onchange="refreshJobDrawerLogs()">
              <option value="200" ${tail === "200" ? "selected" : ""}>tail 200</option>
              <option value="400" ${tail === "400" ? "selected" : ""}>tail 400</option>
              <option value="1000" ${tail === "1000" ? "selected" : ""}>tail 1000</option>
            </select>
            <label class="muted" style="font-size:11px;display:inline-flex;align-items:center;gap:4px;"><input id="jobPrevChk" type="checkbox" ${prev === "true" ? "checked" : ""} onchange="refreshJobDrawerLogs()" /> prev</label>` : ""}
            ${ownerBtn}
            <button class="btn btn-ghost btn-sm" onclick="navigator.clipboard?.writeText(document.getElementById('jobLogPre')?.textContent||'');toast('Copied logs')">Copy</button>
          </div>
        </div>
        <pre id="jobLogPre" class="log-box mono" style="max-height:520px;">${esc(data.logs || "(no output)")}</pre>
        ${evHtml}
      `;
    } catch (e) {
      body.innerHTML = `<div class="muted" style="color:var(--err);font-size:12px;">Failed to load logs: ${esc(e.message)}</div>`;
    }
  };

  window.stopJob = async function (ns, name) {
    if (!confirm(`Stop running job ${ns}/${name}?`)) return;
    try {
      await window.api(`/api/v1/jobs/${encodeURIComponent(ns)}/${encodeURIComponent(name)}/stop`, { method: "POST" });
      window.toast(`Stopped job ${name}`);
      if (window.state.drawerKind === "job" && window.state.selected?.name === name) window.closeDrawer();
      await window.loadAll();
    } catch (e) {
      window.toast("Stop failed: " + e.message);
    }
  };

  window.retryJob = async function (ns, name) {
    try {
      const res = await window.api(`/api/v1/jobs/${encodeURIComponent(ns)}/${encodeURIComponent(name)}/retry`, { method: "POST" });
      window.toast(`Restarted job → ${res.name || name}`);
      await window.loadAll();
    } catch (e) {
      window.toast("Retry failed: " + e.message);
    }
  };

  window.deleteJob = async function (ns, name) {
    if (!confirm(`Delete job ${ns}/${name}?`)) return;
    try {
      await window.api(`/api/v1/jobs/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`, { method: "DELETE" });
      window.toast(`Deleted job ${name}`);
      if (window.state.drawerKind === "job" && window.state.selected?.name === name) window.closeDrawer();
      await window.loadAll();
    } catch (e) {
      window.toast("Delete failed: " + e.message);
    }
  };
})();
