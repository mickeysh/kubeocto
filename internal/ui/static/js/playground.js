/* KubeOcto v0.3.3 — Dedicated Full-Width Playground (Single & Side-by-Side A/B) */
(function () {
  const esc = (s) =>
    String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const pg = {
    mode: "single", // "single" | "compare"
    modelA: "",
    modelB: "",
    chats: { A: [], B: [] },
    aborts: { A: null, B: null },
  };

  function modelKey(m) {
    return `${m.metadata.namespace}/${m.metadata.name}`;
  }

  function readyModels() {
    const list = (window.state && window.state.models) || [];
    return list.slice().sort((a, b) => {
      const ar = a.status?.ready ? 0 : 1;
      const br = b.status?.ready ? 0 : 1;
      if (ar !== br) return ar - br;
      return (a.metadata?.name || "").localeCompare(b.metadata?.name || "");
    });
  }

  function renderSelectOptions(selEl, selectedKey) {
    if (!selEl) return "";
    const models = readyModels();
    if (!models.length) {
      selEl.innerHTML = `<option value="">No models available</option>`;
      return "";
    }
    const keys = models.map(modelKey);
    const chosen = keys.includes(selectedKey) ? selectedKey : keys[0];
    selEl.innerHTML = models
      .map((m) => {
        const k = modelKey(m);
        const srv = m.status?.serverList || m.spec?.serverRef || "";
        const statusDot = m.status?.ready ? "●" : "○";
        const label = `${statusDot} ${m.metadata.name} (${m.spec?.engine || "model"}${srv ? " · " + srv : ""})`;
        return `<option value="${esc(k)}" ${k === chosen ? "selected" : ""}>${esc(label)}</option>`;
      })
      .join("");
    return chosen;
  }

  function formatAssistantHTML(msg) {
    let raw = msg.content || "";
    let thinkHTML = "";
    const m = raw.match(/<think>([\s\S]*?)(<\/think>|$)/i);
    if (m) {
      const thought = m[1].trim();
      raw = raw.replace(m[0], "").trim();
      if (thought) {
        thinkHTML = `<details style="margin-bottom:8px;padding:8px 10px;border-radius:8px;background:var(--surface);border:1px solid var(--border);font-size:12px;"><summary style="cursor:pointer;color:var(--muted);font-weight:600;">Reasoning / &lt;think&gt;</summary><div class="muted" style="margin-top:6px;white-space:pre-wrap;">${esc(thought)}</div></details>`;
      }
    }
    const metrics = msg.metrics
      ? `<div class="mono muted" style="font-size:11px;margin-top:8px;display:flex;gap:10px;flex-wrap:wrap;">
          <span>TTFT: <strong>${msg.metrics.ttftMs ?? "—"}ms</strong></span>
          <span>Speed: <strong>${msg.metrics.tokPerSec ? msg.metrics.tokPerSec.toFixed(1) : "—"} tok/s</strong></span>
          <span>Tokens: <strong>${msg.metrics.outputTokens ?? "—"}</strong></span>
        </div>`
      : msg.streaming
      ? `<div class="mono muted" style="font-size:11px;margin-top:6px;">Streaming…</div>`
      : "";
    return thinkHTML + `<div>${esc(raw || (msg.streaming ? "" : "(empty response)"))}</div>` + metrics;
  }

  function renderPane(paneId) {
    const box = document.getElementById("pgMsgs" + paneId);
    if (!box) return;
    const msgs = pg.chats[paneId] || [];
    if (!msgs.length) {
      box.innerHTML = `<div class="muted" style="margin:auto;text-align:center;font-size:12px;padding:30px 12px;">Send a prompt below to stream live tokens with measured TTFT &amp; tok/s.</div>`;
      return;
    }
    box.innerHTML = msgs
      .map((msg) =>
        msg.role === "user"
          ? `<div class="pg-msg user">${esc(msg.content)}</div>`
          : `<div class="pg-msg assistant">${formatAssistantHTML(msg)}</div>`
      )
      .join("");
    box.scrollTop = box.scrollHeight;
  }

  function buildChatPayloadMsgs(paneId, assistantMsg, systemPrompt) {
    const payloadMsgs = [];
    if (systemPrompt) payloadMsgs.push({ role: "system", content: systemPrompt });
    pg.chats[paneId].forEach((m) => {
      if (m !== assistantMsg && (m.role === "user" || m.role === "assistant")) {
        payloadMsgs.push({ role: m.role, content: m.content });
      }
    });
    return payloadMsgs;
  }

  function applyChatDelta(assistantMsg, d) {
    if (d.reasoning_content) {
      if (!assistantMsg.content.startsWith("<think>")) assistantMsg.content = "<think>";
      assistantMsg.content += d.reasoning_content;
    }
    if (d.content) {
      if (assistantMsg.content.startsWith("<think>") && !assistantMsg.content.includes("</think>")) {
        assistantMsg.content += "</think>\n";
      }
      assistantMsg.content += d.content;
    }
  }

  function applySSEEvent(paneId, assistantMsg, curEvent, ev) {
    if (curEvent === "metrics" || ev.ttftMs !== undefined) {
      assistantMsg.metrics = ev;
      const pill = document.getElementById("pgMetrics" + paneId);
      if (pill) {
        pill.textContent = `TTFT ${ev.ttftMs ?? "—"}ms · ${ev.tokPerSec ? ev.tokPerSec.toFixed(1) : "—"} tok/s`;
      }
      return;
    }
    if (ev.choices && ev.choices[0]?.delta) {
      applyChatDelta(assistantMsg, ev.choices[0].delta);
    } else if (ev.error) {
      assistantMsg.content += `\n[Error: ${ev.error}]`;
    }
  }

  function processSSELine(paneId, assistantMsg, state, rawLine) {
    const line = rawLine.trim();
    if (!line) {
      state.curEvent = "";
      return;
    }
    if (line.startsWith("event:")) {
      state.curEvent = line.slice(6).trim();
      return;
    }
    if (!line.startsWith("data:")) return;
    const dataStr = line.slice(5).trim();
    if (dataStr === "[DONE]") return;
    try {
      applySSEEvent(paneId, assistantMsg, state.curEvent, JSON.parse(dataStr));
    } catch (_) {}
    renderPane(paneId);
  }

  async function readSSEStream(resp, paneId, assistantMsg) {
    const reader = resp.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    const state = { curEvent: "" };
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      const lines = buf.split("\n");
      buf = lines.pop() || "";
      for (const rawLine of lines) {
        processSSELine(paneId, assistantMsg, state, rawLine);
      }
    }
  }

  async function streamToPane(paneId, key, prompt) {
    if (!key) return;
    const [ns, name] = key.split("/");
    const temp = parseFloat(document.getElementById("pgTemp")?.value || "0.2");
    const maxTokens = parseInt(document.getElementById("pgMaxTok")?.value || "1024", 10);
    const systemPrompt = (document.getElementById("pgSysPrompt")?.value || "").trim();

    pg.chats[paneId].push({ role: "user", content: prompt });
    const assistantMsg = { role: "assistant", content: "", streaming: true, metrics: null };
    pg.chats[paneId].push(assistantMsg);
    renderPane(paneId);

    const payloadMsgs = buildChatPayloadMsgs(paneId, assistantMsg, systemPrompt);
    if (pg.aborts[paneId]) pg.aborts[paneId].abort();
    const ctrl = new AbortController();
    pg.aborts[paneId] = ctrl;

    const headers = { "Content-Type": "application/json" };
    const tok = localStorage.getItem("kubeocto-token");
    if (tok) headers["Authorization"] = "Bearer " + tok;

    try {
      const resp = await fetch(`/api/v1/models/${encodeURIComponent(ns)}/${encodeURIComponent(name)}/chat`, {
        method: "POST",
        headers,
        signal: ctrl.signal,
        body: JSON.stringify({ messages: payloadMsgs, temperature: temp, maxTokens }),
      });
      if (!resp.ok) {
        assistantMsg.content = `[HTTP ${resp.status}] ${await resp.text()}`;
        return;
      }
      await readSSEStream(resp, paneId, assistantMsg);
    } catch (err) {
      if (err.name !== "AbortError") {
        assistantMsg.content += `\n[Error: ${err.message}]`;
      }
    } finally {
      assistantMsg.streaming = false;
      pg.aborts[paneId] = null;
      renderPane(paneId);
    }
  }

  window.renderPlaygroundWorkspace = function () {
    const selA = document.getElementById("pgModelA");
    const selB = document.getElementById("pgModelB");
    pg.modelA = renderSelectOptions(selA, pg.modelA);
    const models = readyModels();
    const fallbackB = models.length > 1 ? modelKey(models[1]) : pg.modelA;
    pg.modelB = renderSelectOptions(selB, pg.modelB || fallbackB);

    const grid = document.getElementById("pgGrid");
    const paneB = document.getElementById("pgPaneB");
    if (grid) grid.classList.toggle("compare", pg.mode === "compare");
    if (paneB) paneB.classList.toggle("hidden", pg.mode !== "compare");

    document.getElementById("pgModeSingle")?.classList.toggle("on", pg.mode === "single");
    document.getElementById("pgModeCompare")?.classList.toggle("on", pg.mode === "compare");
    renderPane("A");
    if (pg.mode === "compare") renderPane("B");
  };

  window.setPlaygroundMode = function (mode) {
    pg.mode = mode === "compare" ? "compare" : "single";
    window.renderPlaygroundWorkspace();
  };

  window.onPlaygroundModelChange = function (paneId, val) {
    if (paneId === "A") pg.modelA = val;
    else pg.modelB = val;
  };

  window.sendPlaygroundWorkspace = function () {
    const input = document.getElementById("pgPromptInput");
    const prompt = (input?.value || "").trim();
    if (!prompt) return;
    input.value = "";
    const tasks = [streamToPane("A", pg.modelA, prompt)];
    if (pg.mode === "compare" && pg.modelB) {
      tasks.push(streamToPane("B", pg.modelB, prompt));
    }
    Promise.allSettled(tasks);
  };

  window.clearPlaygroundWorkspace = function () {
    ["A", "B"].forEach((id) => {
      if (pg.aborts[id]) {
        pg.aborts[id].abort();
        pg.aborts[id] = null;
      }
      pg.chats[id] = [];
      const pill = document.getElementById("pgMetrics" + id);
      if (pill) pill.textContent = "Ready";
      renderPane(id);
    });
  };

  window.openInPlayground = function (ns, name) {
    pg.modelA = `${ns}/${name}`;
    if (typeof window.closeDrawer === "function") window.closeDrawer();
    if (typeof window.switchTab === "function") window.switchTab("playground");
    window.renderPlaygroundWorkspace();
  };

  window.copyActivePlaygroundSnippet = function (kind) {
    const key = pg.modelA;
    const models = readyModels();
    const m = models.find((x) => modelKey(x) === key);
    if (!m) return;
    const ep = m.status?.serviceEndpoint || (m.status?.servers?.[0]?.address ? `http://${m.status.servers[0].address}:${m.spec?.port || 8000}` : "http://MODEL_ENDPOINT");
    if (typeof window.copyPlaygroundSnippet === "function") {
      window.copyPlaygroundSnippet(kind, ep, m.spec?.modelId || m.metadata.name);
    }
  };
})();
