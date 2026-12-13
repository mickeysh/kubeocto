// KubeOcto DuckDB Analytics & Parquet Search UI (v0.3.6)
(function () {
  let _status = null;
  let _lastResult = null;
  let _view = "table"; // table | bar | scatter

  function esc(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function isNum(v) {
    return typeof v === "number" && Number.isFinite(v);
  }

  function detectColumns(cols, rows) {
    const numeric = [];
    const text = [];
    cols.forEach((c, idx) => {
      let numCnt = 0;
      let nonNull = 0;
      for (let i = 0; i < Math.min(rows.length, 40); i++) {
        const v = rows[i][idx];
        if (v !== null && v !== undefined && v !== "") {
          nonNull++;
          if (isNum(v)) numCnt++;
        }
      }
      if (nonNull > 0 && numCnt >= nonNull * 0.7) numeric.push({ name: c, idx });
      else text.push({ name: c, idx });
    });
    return { numeric, text };
  }

  function syncChartPickers() {
    const xSel = document.getElementById("anXCol");
    const ySel = document.getElementById("anYCol");
    const xLbl = document.getElementById("anXLabel");
    const yLbl = document.getElementById("anYLabel");
    if (!xSel || !ySel || !_lastResult) return;

    const cols = _lastResult.columns || [];
    const rows = _lastResult.rows || [];
    const { numeric, text } = detectColumns(cols, rows);
    const prevX = xSel.value;
    const prevY = ySel.value;

    if (_view === "scatter") {
      if (xLbl) xLbl.textContent = "X Axis";
      if (yLbl) yLbl.textContent = "Y Axis";
      const opts = numeric.map(c => `<option value="${c.idx}">${esc(c.name)}</option>`).join("");
      xSel.innerHTML = opts;
      ySel.innerHTML = opts;
      if (numeric.some(c => String(c.idx) === prevX)) xSel.value = prevX;
      else if (numeric.length > 0) xSel.value = String(numeric[0].idx);
      if (numeric.some(c => String(c.idx) === prevY)) ySel.value = prevY;
      else if (numeric.length > 1) ySel.value = String(numeric[1].idx);
      else if (numeric.length > 0) ySel.value = String(numeric[0].idx);
    } else {
      if (xLbl) xLbl.textContent = "Label";
      if (yLbl) yLbl.textContent = "Metric";
      const labelCols = text.length ? text : cols.map((name, idx) => ({ name, idx }));
      xSel.innerHTML = labelCols.map(c => `<option value="${c.idx}">${esc(c.name)}</option>`).join("");
      ySel.innerHTML = numeric.map(c => `<option value="${c.idx}">${esc(c.name)}</option>`).join("");
      if (labelCols.some(c => String(c.idx) === prevX)) xSel.value = prevX;
      else if (labelCols.length > 0) xSel.value = String(labelCols[0].idx);
      if (numeric.some(c => String(c.idx) === prevY)) ySel.value = prevY;
      else if (numeric.length > 0) ySel.value = String(numeric[numeric.length - 1].idx);
    }
  }

  function renderBarChart(host, cols, rows, xIdx, yIdx) {
    const pts = rows
      .map(r => ({ label: String(r[xIdx] ?? "—"), val: Number(r[yIdx]) }))
      .filter(p => Number.isFinite(p.val))
      .slice(0, 24);
    if (!pts.length) {
      host.innerHTML = `<div class="muted" style="text-align:center; padding:24px;">No numeric values in selected metric column.</div>`;
      return;
    }
    const maxVal = Math.max(...pts.map(p => Math.abs(p.val)), 1e-6);
    const rowH = 28, padL = 210, padR = 76, padT = 26, padB = 14, W = 760;
    const barW = W - padL - padR;
    const H = padT + pts.length * rowH + padB;
    const bars = pts.map((p, i) => {
      const y = padT + i * rowH;
      const w = Math.max(2, (Math.abs(p.val) / maxVal) * barW);
      const lbl = p.label.length > 28 ? p.label.slice(0, 27) + "…" : p.label;
      const fill = i === 0 ? "var(--orange)" : "var(--teal)";
      return `
        <text x="${padL - 10}" y="${y + 15}" text-anchor="end" fill="var(--text)" font-size="11" font-family="ui-monospace,monospace">${esc(lbl)}</text>
        <rect x="${padL}" y="${y + 3}" width="${w.toFixed(1)}" height="17" rx="4" fill="${fill}" opacity="0.88">
          <title>${esc(p.label)}: ${p.val}</title>
        </rect>
        <text x="${(padL + w + 6).toFixed(1)}" y="${y + 15}" fill="var(--muted)" font-size="11" font-family="ui-monospace,monospace">${p.val.toLocaleString(undefined, { maximumFractionDigits: 2 })}</text>`;
    }).join("");
    host.innerHTML = `
      <svg viewBox="0 0 ${W} ${H}" style="width:100%; max-width:860px; height:auto; display:block; margin:0 auto;">
        <text x="${padL}" y="15" fill="var(--teal)" font-size="11.5" font-weight="700" font-family="ui-monospace,monospace">${esc(cols[yIdx] || "value")} by ${esc(cols[xIdx] || "label")} (top ${pts.length})</text>
        <line x1="${padL}" y1="${padT - 4}" x2="${padL}" y2="${H - padB}" stroke="var(--border)" stroke-width="1"/>
        ${bars}
      </svg>`;
  }

  function renderScatterChart(host, cols, rows, xIdx, yIdx) {
    const { text } = detectColumns(cols, rows);
    const lblIdx = text.length ? text[0].idx : 0;
    const pts = rows
      .map(r => ({ label: String(r[lblIdx] ?? ""), x: Number(r[xIdx]), y: Number(r[yIdx]) }))
      .filter(p => Number.isFinite(p.x) && Number.isFinite(p.y))
      .slice(0, 200);
    if (!pts.length) {
      host.innerHTML = `<div class="muted" style="text-align:center; padding:24px;">Select two numeric columns to render a scatter plot.</div>`;
      return;
    }
    const W = 740, H = 340, padL = 68, padR = 28, padT = 28, padB = 46;
    const pw = W - padL - padR, ph = H - padT - padB;
    const minX = Math.min(...pts.map(p => p.x)), maxX = Math.max(...pts.map(p => p.x));
    const minY = Math.min(...pts.map(p => p.y)), maxY = Math.max(...pts.map(p => p.y));
    const spanX = (maxX - minX) || 1;
    const spanY = (maxY - minY) || 1;
    const sx = x => padL + ((x - minX) / spanX) * pw;
    const sy = y => padT + ph - ((y - minY) / spanY) * ph;

    const grid = [0, 0.25, 0.5, 0.75, 1].map(f => {
      const y = padT + ph * (1 - f);
      const yv = (minY + spanY * f).toFixed(1);
      const x = padL + pw * f;
      const xv = (minX + spanX * f).toFixed(1);
      return `
        <line x1="${padL}" y1="${y.toFixed(1)}" x2="${W - padR}" y2="${y.toFixed(1)}" stroke="var(--border)" stroke-dasharray="3 3" opacity="0.6"/>
        <text x="${padL - 8}" y="${(y + 4).toFixed(1)}" text-anchor="end" fill="var(--muted)" font-size="10" font-family="ui-monospace,monospace">${yv}</text>
        <text x="${x.toFixed(1)}" y="${H - padB + 16}" text-anchor="middle" fill="var(--muted)" font-size="10" font-family="ui-monospace,monospace">${xv}</text>`;
    }).join("");

    const dots = pts.map(p => {
      const cx = sx(p.x).toFixed(1), cy = sy(p.y).toFixed(1);
      const shortLbl = p.label.length > 18 ? p.label.slice(0, 17) + "…" : p.label;
      const lblEl = pts.length <= 16 && shortLbl
        ? `<text x="${(Number(cx) + 7).toFixed(1)}" y="${(Number(cy) + 3).toFixed(1)}" fill="var(--text)" font-size="10" font-family="ui-monospace,monospace">${esc(shortLbl)}</text>`
        : "";
      return `
        <circle cx="${cx}" cy="${cy}" r="5.5" fill="var(--teal)" stroke="var(--surface)" stroke-width="1.5" opacity="0.9">
          <title>${esc(p.label)} (${cols[xIdx]}=${p.x}, ${cols[yIdx]}=${p.y})</title>
        </circle>${lblEl}`;
    }).join("");

    host.innerHTML = `
      <svg viewBox="0 0 ${W} ${H}" style="width:100%; max-width:820px; height:auto; display:block; margin:0 auto;">
        ${grid}
        <line x1="${padL}" y1="${padT}" x2="${padL}" y2="${H - padB}" stroke="var(--border)" stroke-width="1.5"/>
        <line x1="${padL}" y1="${H - padB}" x2="${W - padR}" y2="${H - padB}" stroke="var(--border)" stroke-width="1.5"/>
        ${dots}
        <text x="${padL + pw / 2}" y="${H - 8}" text-anchor="middle" fill="var(--teal)" font-size="11" font-weight="700" font-family="ui-monospace,monospace">${esc(cols[xIdx] || "X")}</text>
        <text x="16" y="${padT + ph / 2}" text-anchor="middle" fill="var(--teal)" font-size="11" font-weight="700" font-family="ui-monospace,monospace" transform="rotate(-90 16 ${padT + ph / 2})">${esc(cols[yIdx] || "Y")}</text>
      </svg>`;
  }

  function renderChart() {
    const host = document.getElementById("anChartHost");
    if (!host) return;
    if (!_lastResult || !(_lastResult.rows || []).length) {
      host.innerHTML = `<div class="muted" style="text-align:center; padding:24px;">Run a query first to visualize results.</div>`;
      return;
    }
    const cols = _lastResult.columns || [];
    const rows = _lastResult.rows || [];
    const xIdx = parseInt(document.getElementById("anXCol")?.value || "0", 10);
    const yIdx = parseInt(document.getElementById("anYCol")?.value || "0", 10);
    if (_view === "bar") renderBarChart(host, cols, rows, xIdx, yIdx);
    else if (_view === "scatter") renderScatterChart(host, cols, rows, xIdx, yIdx);
  }

  function setView(v) {
    _view = v;
    ["table", "bar", "scatter"].forEach(k => {
      const btn = document.getElementById("anView" + k.charAt(0).toUpperCase() + k.slice(1));
      if (btn) btn.classList.toggle("on", k === v);
    });
    const isChart = v !== "table";
    document.getElementById("anTableWrap")?.classList.toggle("hidden", isChart);
    document.getElementById("anChartHost")?.classList.toggle("hidden", !isChart);
    document.getElementById("anChartControls")?.classList.toggle("hidden", !isChart);
    if (isChart) {
      syncChartPickers();
      renderChart();
    }
  }

  async function loadAnalyticsStatus() {
    const badge = document.getElementById("anStatusBadge");
    const banner = document.getElementById("anDisabledBanner");
    const workspace = document.getElementById("anWorkspace");
    const presetsEl = document.getElementById("anPresets");
    const globEl = document.getElementById("anGlobInfo");
    try {
      const r = await fetch("/api/v1/analytics/status");
      const data = await r.json();
      _status = data;
      if (!data.enabled || data.reachable === false) {
        if (badge) badge.innerHTML = `<span class="badge" style="color:var(--muted);">${data.enabled ? "SIDECAR STARTING" : "DISABLED"}</span>`;
        if (banner) {
          banner.classList.remove("hidden");
          banner.innerHTML = data.enabled
            ? `<strong>DuckDB Analytics sidecar is unreachable:</strong> <span class="mono">${esc(data.error || "starting...")}</span>`
            : `<strong>DuckDB Analytics Sidecar is not enabled.</strong> Enable it in Helm to run interactive SQL &amp; Parquet search across all historical S3/COSI benchmark runs:
               <pre class="mono" style="margin:8px 0 0; padding:10px; border-radius:8px; background:var(--surface-alt); font-size:11.5px;">analytics:\n  enabled: true\nartifacts:\n  cosi:\n    saveTelemetry: true\n    telemetryFormat: parquet</pre>`;
        }
        if (workspace) workspace.classList.add("hidden");
        return;
      }

      if (banner) banner.classList.add("hidden");
      if (workspace) workspace.classList.remove("hidden");
      if (badge) {
        badge.innerHTML = `<span class="badge" style="color:var(--success);">DuckDB v${esc(data.duckdbVersion || "?")}</span>` +
          (data.s3Configured ? ` <span class="badge" style="color:var(--teal);">S3: ${esc(data.bucket)}</span>` : ` <span class="badge" style="color:var(--orange);">No S3 configured</span>`);
      }
      if (globEl) {
        globEl.textContent = data.telemetryGlob ? `Parquet glob: ${data.telemetryGlob}` : "Configure artifacts.cosi or artifacts.s3 to query S3 Parquet files.";
      }

      const presets = data.presets || [];
      if (presetsEl) {
        presetsEl.innerHTML = presets.map((p, idx) =>
          `<button type="button" class="btn btn-ghost btn-sm" title="${esc(p.description || "")}" onclick="AnalyticsViews.applyPreset(${idx})">${esc(p.title)}</button>`
        ).join("");
      }
      const sqlEl = document.getElementById("anSqlInput");
      if (sqlEl && !sqlEl.value.trim() && presets.length > 0) {
        sqlEl.value = presets[0].sql;
      }
    } catch (e) {
      if (badge) badge.innerHTML = `<span class="badge" style="color:var(--err);">ERROR</span>`;
    }
  }

  function applyPreset(idx) {
    const presets = (_status && _status.presets) || [];
    const p = presets[idx];
    if (!p) return;
    const sqlEl = document.getElementById("anSqlInput");
    if (sqlEl) sqlEl.value = p.sql;
    runQuery();
  }

  function renderQueryResults(data, metaEl, headEl, bodyEl) {
    const cols = data.columns || [];
    const rows = data.rows || [];
    if (metaEl) {
      metaEl.innerHTML = `<strong>${rows.length}</strong> row${rows.length === 1 ? "" : "s"}${data.truncated ? " (truncated)" : ""} in <strong>${(data.durationMs || 0).toFixed(1)} ms</strong>`;
    }
    if (headEl) {
      headEl.innerHTML = `<tr>${cols.map(c => `<th>${esc(c)}</th>`).join("")}</tr>`;
    }
    if (bodyEl) {
      if (!rows.length) {
        bodyEl.innerHTML = `<tr><td colspan="${Math.max(1, cols.length)}" class="muted" style="text-align:center; padding:18px;">Query returned 0 rows. Run a benchmark with <code>saveTelemetry: true</code> to populate Parquet telemetry.</td></tr>`;
      } else {
        bodyEl.innerHTML = rows.map(row =>
          `<tr>${row.map(v => `<td class="mono" style="font-size:11.5px;">${v === null ? '<span class="muted">NULL</span>' : esc(v)}</td>`).join("")}</tr>`
        ).join("");
      }
    }
    if (_view !== "table") {
      syncChartPickers();
      renderChart();
    }
  }

  async function runQuery() {
    const sqlEl = document.getElementById("anSqlInput");
    const limitEl = document.getElementById("anRowLimit");
    const metaEl = document.getElementById("anResultMeta");
    const errEl = document.getElementById("anErrorBox");
    const headEl = document.getElementById("anTableHead");
    const bodyEl = document.getElementById("anTableBody");
    const btn = document.getElementById("anRunBtn");
    const sql = sqlEl ? sqlEl.value.trim() : "";
    if (!sql) return;
    const limit = parseInt(limitEl?.value || "200", 10) || 200;

    if (errEl) errEl.classList.add("hidden");
    if (metaEl) metaEl.textContent = "Running DuckDB query over S3...";
    if (btn) btn.disabled = true;

    try {
      const r = await fetch("/api/v1/analytics/query", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ sql, limit }),
      });
      const data = await r.json();
      if (!r.ok || data.error) throw new Error(data.error || `HTTP ${r.status}`);
      _lastResult = data;
      renderQueryResults(data, metaEl, headEl, bodyEl);
    } catch (e) {
      if (metaEl) metaEl.textContent = "";
      if (errEl) {
        errEl.classList.remove("hidden");
        errEl.textContent = e.message || String(e);
      }
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function exportCSV() {
    if (!_lastResult || !(_lastResult.columns || []).length) return;
    const cols = _lastResult.columns;
    const rows = _lastResult.rows || [];
    const csvCell = v => {
      const s = v == null ? "" : String(v);
      return /[",\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
    };
    const lines = [cols.map(csvCell).join(",")].concat(rows.map(r => r.map(csvCell).join(",")));
    const blob = new Blob([lines.join("\n")], { type: "text/csv;charset=utf-8" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = `kubeocto-analytics-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.csv`;
    a.click();
    URL.revokeObjectURL(a.href);
  }

  window.AnalyticsViews = {
    load: loadAnalyticsStatus,
    applyPreset,
    runQuery,
    exportCSV,
    setView,
    renderChart,
  };
})();
