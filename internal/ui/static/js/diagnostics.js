/* KubeOcto — Diagnostics, Support Bundle, Sign-In UI & 3-Tier RBAC */
(function () {
  const esc = (s) =>
    String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const ROLE_RANK = { anonymous: 0, viewer: 1, operator: 2, admin: 3 };

  window.kubeoctoAuth = { mode: "none", role: "admin", user: "", groups: [], authenticated: true };

  window.hasRole = function (minRole) {
    const cur = (window.kubeoctoAuth && window.kubeoctoAuth.role) || "anonymous";
    return (ROLE_RANK[cur] || 0) >= (ROLE_RANK[minRole] || 0);
  };

  function roleBadgeStyle(role) {
    if (role === "admin") return { bg: "var(--success-soft)", fg: "var(--success)" };
    if (role === "operator") return { bg: "var(--teal-soft)", fg: "var(--teal)" };
    if (role === "viewer") return { bg: "var(--warn-soft)", fg: "var(--warn)" };
    return { bg: "var(--surface-alt)", fg: "var(--muted)" };
  }

  function applyRoleVisibility() {
    const id = window.kubeoctoAuth || { mode: "none", role: "admin", authenticated: true };
    document.body.dataset.role = id.role || "anonymous";
    const deployBtn = document.getElementById("deployBtn");
    if (deployBtn) deployBtn.style.display = window.hasRole("operator") ? "" : "none";
    const addServerBtn = document.getElementById("addServerBtn");
    if (addServerBtn) addServerBtn.style.display = window.hasRole("admin") ? "" : "none";
  }

  function ensureAuthOverlay() {
    let el = document.getElementById("kubeoctoAuthOverlay");
    if (el) return el;
    el = document.createElement("div");
    el.id = "kubeoctoAuthOverlay";
    el.style.cssText = [
      "position:fixed",
      "inset:0",
      "z-index:9999",
      "display:none",
      "align-items:center",
      "justify-content:center",
      "background:rgba(10,14,22,0.82)",
      "backdrop-filter:blur(8px)",
      "padding:20px",
    ].join(";");
    document.body.appendChild(el);
    return el;
  }

  function renderAuthOverlay() {
    const id = window.kubeoctoAuth || { mode: "none", authenticated: true };
    const overlay = ensureAuthOverlay();
    if (id.mode === "none" || id.authenticated) {
      overlay.style.display = "none";
      return;
    }

    if (id.mode === "oidc") {
      const params = new URLSearchParams(window.location.search);
      const authErr = params.get("auth_error");
      if (authErr && window.history && window.history.replaceState) {
        params.delete("auth_error");
        const clean = window.location.pathname + (params.toString() ? "?" + params.toString() : "") + window.location.hash;
        window.history.replaceState({}, "", clean);
      }
      const providerLabel = id.providerName || "SSO";
      const errBlock = authErr
        ? `<div style="color:var(--err);background:var(--err-soft);padding:8px 10px;border-radius:8px;font-size:12px;text-align:left;">${esc(authErr)}</div>`
        : "";
      overlay.innerHTML = `
        <div class="card" style="width:100%;max-width:390px;padding:28px;display:flex;flex-direction:column;gap:16px;box-shadow:0 24px 64px rgba(0,0,0,0.45);text-align:center;">
          <div style="display:flex;flex-direction:column;align-items:center;gap:8px;">
            <img src="/logo-horizontal.png" alt="KubeOcto" style="height:34px;object-fit:contain;" />
            <div class="muted" style="font-size:12.5px;">Sign in with ${esc(providerLabel)} to access KubeOcto</div>
          </div>
          ${errBlock}
          <a href="/api/v1/auth/oidc/login" class="btn btn-teal" style="width:100%;justify-content:center;padding:10px;text-decoration:none;">Sign in with ${esc(providerLabel)}</a>
        </div>
      `;
      overlay.style.display = "flex";
      return;
    }

    if (id.mode === "ldap") {
      overlay.innerHTML = `
        <div class="card" style="width:100%;max-width:390px;padding:28px;display:flex;flex-direction:column;gap:16px;box-shadow:0 24px 64px rgba(0,0,0,0.45);">
          <div style="display:flex;flex-direction:column;align-items:center;gap:8px;text-align:center;">
            <img src="/logo-horizontal.png" alt="KubeOcto" style="height:34px;object-fit:contain;" />
            <div class="muted" style="font-size:12.5px;">Sign in with your directory account</div>
          </div>
          <form id="koLdapLoginForm" style="display:flex;flex-direction:column;gap:12px;">
            <label style="display:flex;flex-direction:column;gap:4px;font-size:12px;">
              <span class="muted">Username</span>
              <input id="koLoginUser" class="input" type="text" autocomplete="username" placeholder="jdoe" required />
            </label>
            <label style="display:flex;flex-direction:column;gap:4px;font-size:12px;">
              <span class="muted">Password</span>
              <input id="koLoginPass" class="input" type="password" autocomplete="current-password" placeholder="••••••••" required />
            </label>
            <div id="koLoginErr" style="display:none;color:var(--err);background:var(--err-soft);padding:8px 10px;border-radius:8px;font-size:12px;"></div>
            <button id="koLoginSubmit" type="submit" class="btn btn-teal" style="width:100%;justify-content:center;padding:10px;">Sign In</button>
          </form>
        </div>
      `;
      overlay.style.display = "flex";
      const form = document.getElementById("koLdapLoginForm");
      const userEl = document.getElementById("koLoginUser");
      const passEl = document.getElementById("koLoginPass");
      const errEl = document.getElementById("koLoginErr");
      const btnEl = document.getElementById("koLoginSubmit");
      setTimeout(() => userEl && userEl.focus(), 20);
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        errEl.style.display = "none";
        btnEl.disabled = true;
        btnEl.textContent = "Signing in…";
        try {
          const resp = await fetch("/api/v1/auth/login", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ username: userEl.value.trim(), password: passEl.value }),
          });
          const data = await resp.json().catch(() => ({}));
          if (!resp.ok) {
            errEl.textContent = data.error || `Sign-in failed (HTTP ${resp.status})`;
            errEl.style.display = "block";
            return;
          }
          window.kubeoctoAuth = {
            mode: data.mode || "ldap",
            user: data.user || userEl.value.trim(),
            role: data.role || "viewer",
            groups: data.groups || [],
            authenticated: true,
          };
          overlay.style.display = "none";
          renderTopbarAuth();
          renderDiagnosticsBar();
          applyRoleVisibility();
          if (typeof window.loadAll === "function") window.loadAll(true);
        } catch (err) {
          errEl.textContent = err.message || "Network error during sign-in";
          errEl.style.display = "block";
        } finally {
          btnEl.disabled = false;
          btnEl.textContent = "Sign In";
        }
      });
      return;
    }

    if (id.mode === "token") {
      overlay.innerHTML = `
        <div class="card" style="width:100%;max-width:390px;padding:28px;display:flex;flex-direction:column;gap:16px;box-shadow:0 24px 64px rgba(0,0,0,0.45);">
          <div style="display:flex;flex-direction:column;align-items:center;gap:8px;text-align:center;">
            <img src="/logo-horizontal.png" alt="KubeOcto" style="height:34px;object-fit:contain;" />
            <div class="muted" style="font-size:12.5px;">Enter your KubeOcto Bearer Token</div>
          </div>
          <form id="koTokenLoginForm" style="display:flex;flex-direction:column;gap:12px;">
            <input id="koLoginToken" class="input mono" type="password" placeholder="Bearer token" required />
            <div id="koTokenErr" style="display:none;color:var(--err);background:var(--err-soft);padding:8px 10px;border-radius:8px;font-size:12px;"></div>
            <button type="submit" class="btn btn-teal" style="width:100%;justify-content:center;padding:10px;">Continue</button>
          </form>
        </div>
      `;
      overlay.style.display = "flex";
      const form = document.getElementById("koTokenLoginForm");
      const tokEl = document.getElementById("koLoginToken");
      const errEl = document.getElementById("koTokenErr");
      setTimeout(() => tokEl && tokEl.focus(), 20);
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        errEl.style.display = "none";
        localStorage.setItem("kubeocto-token", tokEl.value.trim());
        await window.loadAuthIdentity();
        if (!window.kubeoctoAuth.authenticated) {
          localStorage.removeItem("kubeocto-token");
          errEl.textContent = "Invalid Bearer token";
          errEl.style.display = "block";
          return;
        }
        if (typeof window.loadAll === "function") window.loadAll(true);
      });
      return;
    }

    // proxy mode unauthenticated
    overlay.innerHTML = `
      <div class="card" style="width:100%;max-width:400px;padding:28px;display:flex;flex-direction:column;gap:12px;text-align:center;">
        <img src="/logo-horizontal.png" alt="KubeOcto" style="height:32px;object-fit:contain;margin:0 auto;" />
        <strong>Authentication Required</strong>
        <div class="muted" style="font-size:12.5px;">KubeOcto is running in <span class="mono">proxy</span> auth mode, but no authenticated user header was received.</div>
      </div>
    `;
    overlay.style.display = "flex";
  }

  function renderTopbarAuth() {
    const slot = document.getElementById("authTopbarSlot");
    if (!slot) return;
    const id = window.kubeoctoAuth || { mode: "none", role: "admin", authenticated: true };
    if (id.mode === "none" || !id.authenticated) {
      slot.innerHTML = "";
      return;
    }
    const st = roleBadgeStyle(id.role);
    const signOutBtn =
      id.mode === "ldap" || id.mode === "oidc" || id.mode === "token"
        ? `<button class="btn btn-ghost btn-sm" onclick="kubeoctoSignOut()" title="Sign out" style="padding:4px 8px;font-size:11.5px;">Sign out</button>`
        : "";
    slot.innerHTML = `
      <div style="display:inline-flex;align-items:center;gap:6px;padding:3px 8px;border-radius:8px;background:var(--surface-alt);border:1px solid var(--border);">
        <span class="mono" style="font-size:12px;font-weight:600;">${esc(id.user || "user")}</span>
        <span class="badge mono" style="background:${st.bg};color:${st.fg};font-size:10.5px;padding:1px 6px;">${esc(id.role)}</span>
        ${signOutBtn}
      </div>
    `;
  }

  window.kubeoctoSignOut = async function () {
    localStorage.removeItem("kubeocto-token");
    try {
      const resp = await fetch("/api/v1/auth/logout", { method: "POST" });
      if (resp.ok) {
        const data = await resp.json().catch(() => ({}));
        if (data && data.endSessionURL) {
          window.location.href = data.endSessionURL;
          return;
        }
      }
    } catch (_) {}
    await window.loadAuthIdentity();
  };

  window.loadAuthIdentity = async function () {
    try {
      const headers = {};
      const tok = localStorage.getItem("kubeocto-token");
      if (tok) headers["Authorization"] = "Bearer " + tok;
      const resp = await fetch("/api/v1/auth/me", { headers });
      if (!resp.ok) return;
      const id = await resp.json();
      window.kubeoctoAuth = id;
      renderTopbarAuth();
      renderDiagnosticsBar();
      applyRoleVisibility();
      renderAuthOverlay();
    } catch (_) {}
  };

  window.renderDiagnosticsBar = function () {
    const host = document.getElementById("diagnosticsCards");
    if (!host) return;
    const id = window.kubeoctoAuth || { mode: "none", role: "admin" };
    const st = roleBadgeStyle(id.role);
    let actionBtn = "";
    if (id.mode === "token") {
      actionBtn = `<button class="btn btn-ghost btn-sm" onclick="promptAuthToken()">Set Bearer Token</button>`;
    } else if ((id.mode === "ldap" || id.mode === "oidc") && id.authenticated) {
      actionBtn = `<button class="btn btn-ghost btn-sm" onclick="kubeoctoSignOut()">Sign Out</button>`;
    }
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
          <span class="badge mono" style="background:${st.bg};color:${st.fg};">${esc(id.mode)} · ${esc(id.role)}</span>
        </div>
        <div class="muted" style="font-size:12px; display:flex; justify-content:space-between; align-items:center; gap:8px;">
          <span>${id.user ? "Signed in as " + esc(id.user) : "Open local mode (no auth required)"}</span>
          ${actionBtn}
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
