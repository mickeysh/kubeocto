/* KubeOcto v0.3.3 — Diagnostics, Support Bundle & Optional UI Auth */
(function () {
  const esc = (s) =>
    String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  window.kubeoctoAuth = { mode: "none", role: "admin", user: "", authenticated: true };

  window.loadAuthIdentity = async function () {
    try {
      const headers = {};
      const tok = localStorage.getItem("kubeocto-token");
      if (tok) headers["Authorization"] = "Bearer " + tok;
      const resp = await fetch("/api/v1/auth/me", { headers });
      if (!resp.ok) return;
      const id = await resp.json();
      window.kubeoctoAuth = id;
      renderDiagnosticsBar();
    } catch (_) {}
  };

  window.renderDiagnosticsBar = function () {
    const host = document.getElementById("diagnosticsCards");
    if (!host) return;
    const id = window.kubeoctoAuth || { mode: "none", role: "admin" };
    const roleColor = id.role === "admin" ? "var(--success)" : "var(--warn)";
    const tokenBtn =
      id.mode === "token"
        ? `<button class="btn btn-ghost btn-sm" onclick="promptAuthToken()">Set Bearer Token</button>`
        : "";
    host.innerHTML = `
      <div class="card" style="padding:14px; display:flex; flex-direction:column; gap:6px;">
        <div style="display:flex; justify-content:space-between; align-items:center;">
          <strong style="font-size:13px;">Prometheus Telemetry</strong>
          <span class="badge" style="background:var(--success-soft);color:var(--success);">Active</span>
        </div>
        <div class="muted" style="font-size:12px;">Exposes <span class="mono">kubeocto_model_*</span>, <span class="mono">kubeocto_server_memory_*</span>, and <span class="mono">kubeocto_cache_*</span> on <span class="mono">:8080/metrics</span>.</div>
      </div>
      <div class="card" style="padding:14px; display:flex; flex-direction:column; gap:6px;">
        <div style="display:flex; justify-content:space-between; align-items:center;">
          <strong style="font-size:13px;">UI Auth &amp; RBAC</strong>
          <span class="badge mono" style="background:var(--surface-alt);color:${roleColor};">${esc(id.mode)} · ${esc(id.role)}</span>
        </div>
        <div class="muted" style="font-size:12px; display:flex; justify-content:space-between; align-items:center; gap:8px;">
          <span>${id.user ? "Signed in as " + esc(id.user) : "Open local mode (no auth required)"}</span>
          ${tokenBtn}
        </div>
      </div>
      <div class="card" style="padding:14px; display:flex; flex-direction:column; gap:8px;">
        <div style="display:flex; justify-content:space-between; align-items:center;">
          <strong style="font-size:13px;">Sanitized Support Bundle</strong>
          <button class="btn btn-teal btn-sm" onclick="downloadSupportBundle()">Download .tar.gz</button>
        </div>
        <div class="muted" style="font-size:12px;">Exports CRDs, K8s events, and live telemetry with tokens &amp; secrets automatically redacted.</div>
      </div>
    `;
  };

  window.promptAuthToken = function () {
    const cur = localStorage.getItem("kubeocto-token") || "";
    const next = prompt("Enter KubeOcto Bearer Token (leave blank to clear):", cur);
    if (next === null) return;
    if (next.trim()) localStorage.setItem("kubeocto-token", next.trim());
    else localStorage.removeItem("kubeocto-token");
    window.loadAuthIdentity();
    if (typeof window.loadAll === "function") window.loadAll(true);
  };

  window.downloadSupportBundle = function () {
    const ns = (window.state && window.state.ns) || "all";
    const tok = localStorage.getItem("kubeocto-token");
    const q = new URLSearchParams({ namespace: ns });
    if (tok) q.set("token", tok);
    window.location.href = `/api/v1/support-bundle?${q.toString()}`;
  };
})();
