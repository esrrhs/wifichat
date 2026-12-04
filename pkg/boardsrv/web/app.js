
(() => {
  const $ = (id) => document.getElementById(id);
  const roomInput = $("room"), nickInput = $("nick"), keyInput = $("key");
  const statusEl = $("status"), logEl = $("log"), boardsEl = $("boards"), metaEl = $("meta");
  const pathRoom = (location.pathname.match(/^\/r\/([^/]+)/) || [])[1];
  if (pathRoom) roomInput.value = decodeURIComponent(pathRoom);
  else roomInput.value = "lobby";

  let mode = null; // "chat" | "view"
  let ws = null;
  let wasmReady = null;
  let goApi = null;
  let boards = new Map();
  let frameLen = 0, members = 0, maxMembers = 0, selfId = "";

  function setStatus(msg) { statusEl.textContent = msg || ""; }
  function showMain(tab) {
    $("join-panel").classList.add("hidden");
    $("tabs").classList.remove("hidden");
    selectTab(tab || "chat");
  }
  function selectTab(tab) {
    document.querySelectorAll(".tabs [data-tab]").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
    $("panel-chat").classList.toggle("hidden", tab !== "chat");
    $("panel-boards").classList.toggle("hidden", tab !== "boards");
    if (tab === "boards") renderBoards();
  }
  document.querySelectorAll(".tabs [data-tab]").forEach((b) => b.addEventListener("click", () => selectTab(b.dataset.tab)));

  function wsURL() {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    return proto + "//" + location.host + "/ws";
  }

  function connectViewer(room, id) {
    return new Promise((resolve, reject) => {
      const sock = new WebSocket(wsURL());
      sock.addEventListener("open", () => {
        sock.send("JOIN " + room + " " + id + " viewer\n");
      });
      sock.addEventListener("error", () => reject(new Error("websocket error")));
      const onMsg = (ev) => {
        const lines = String(ev.data).split(/\r?\n/);
        for (const line of lines) handleLine(line);
        if (selfId) {
          sock.removeEventListener("message", onMsg);
          sock.addEventListener("message", (e) => String(e.data).split(/\r?\n/).forEach(handleLine));
          resolve(sock);
        }
      };
      sock.addEventListener("message", onMsg);
    });
  }

  function handleLine(line) {
    line = line.trim();
    if (!line) return;
    const [cmd, rest] = splitCmd(line);
    if (cmd === "OK") {
      const kv = parseKV(rest);
      frameLen = +kv.frame_len || frameLen;
      maxMembers = +kv.max_members || maxMembers;
      members = +kv.members || members;
      selfId = kv.you || selfId;
      updateMeta();
    } else if (cmd === "INFO") {
      const kv = parseKV(rest);
      members = +kv.members || members;
      maxMembers = +kv.max_members || maxMembers;
      updateMeta();
    } else if (cmd === "BOARD") {
      const parts = rest.split(" ");
      const id = parts[0], rev = +parts[1], b64 = parts[2] === "-" ? "" : parts[2];
      let bytes = [];
      try { bytes = b64 ? [...atob(b64)].map((c) => c.charCodeAt(0)) : []; } catch {}
      boards.set(id, { id, rev, bytes, own: id === selfId, ts: Date.now() });
      renderBoards();
    } else if (cmd === "GONE") {
      boards.delete(rest.trim());
      renderBoards();
    } else if (cmd === "ERR") {
      setStatus("Error: " + rest);
    }
  }
  function splitCmd(line) {
    const i = line.indexOf(" ");
    return i < 0 ? [line.toUpperCase(), ""] : [line.slice(0, i).toUpperCase(), line.slice(i + 1)];
  }
  function parseKV(s) {
    const o = {};
    for (const f of s.trim().split(/\s+/)) {
      const j = f.indexOf("=");
      if (j > 0) o[f.slice(0, j)] = f.slice(j + 1);
    }
    return o;
  }
  function updateMeta() {
    metaEl.textContent = (frameLen ? ("frame " + frameLen + " B · ") : "") + "writers " + members + "/" + maxMembers;
  }
  function renderBoards() {
    const items = [...boards.values()].sort((a, b) => a.id.localeCompare(b.id));
    if (!items.length) {
      boardsEl.innerHTML = "<p class='hint'>No boards yet. They appear here as soon as a client publishes.</p>";
      return;
    }
    boardsEl.innerHTML = items.map((b) => {
      const hex = b.bytes.map((x) => x.toString(16).padStart(2, "0")).join(" ");
      const age = Math.max(0, Math.round((Date.now() - b.ts) / 1000));
      return `<article class="board" data-id="${esc(b.id)}">
        <header><span>${esc(b.id)}${b.own ? " (you)" : ""}</span><span>rev ${b.rev} · ${age}s ago</span></header>
        <div class="hex">${hex || "(empty)"}</div>
      </article>`;
    }).join("");
  }
  function esc(s) { return String(s).replace(/[&<>"']/g, (c) => ({ "&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;" }[c])); }
  function newID(prefix) {
    const a = new Uint8Array(6);
    crypto.getRandomValues(a);
    return prefix + "-" + [...a].map((x) => x.toString(16).padStart(2, "0")).join("");
  }

  setInterval(() => { if (!$("panel-boards").classList.contains("hidden")) renderBoards(); }, 1000);

  $("btn-view").addEventListener("click", async () => {
    const room = (roomInput.value || "lobby").trim();
    if (!/^[A-Za-z0-9._:-]+$/.test(room)) { setStatus("Invalid room name"); return; }
    setStatus("Connecting…");
    try {
      ws = await connectViewer(room, newID("web"));
      mode = "view";
      showMain("boards");
      setStatus("");
    } catch (e) { setStatus(String(e.message || e)); }
  });

  async function loadWasm() {
    if (goApi) return goApi;
    if (!wasmReady) {
      wasmReady = (async () => {
        if (typeof Go !== "function") throw new Error("wasm_exec.js missing — build the web WASM (make web)");
        const go = new Go();
        const res = await fetch("/wifichat.wasm");
        if (!res.ok) throw new Error("wifichat.wasm not found — run make web");
        const { instance } = await WebAssembly.instantiate(await res.arrayBuffer(), go.importObject);
        go.run(instance);
        if (!globalThis.wifichat) throw new Error("WASM loaded but wifichat API missing");
        goApi = globalThis.wifichat;
        return goApi;
      })();
    }
    return wasmReady;
  }

  $("btn-chat").addEventListener("click", async () => {
    const room = (roomInput.value || "lobby").trim();
    if (!/^[A-Za-z0-9._:-]+$/.test(room)) { setStatus("Invalid room name"); return; }
    setStatus("Loading chat engine…");
    try {
      const api = await loadWasm();
      await api.connect({
        url: wsURL(),
        room,
        nick: nickInput.value.trim(),
        key: keyInput.value,
        id: newID("web"),
      });
      mode = "chat";
      goApi = api;
      api.onChat((ev) => appendLog(ev.nick || ev.peerId, ev.text, ev.mine));
      api.onEvent((msg) => appendLog("", msg, false, true));
      api.onBoards((list) => {
        boards = new Map((list || []).map((b) => [b.id, { id: b.id, rev: b.rev || 0, bytes: hexToBytes(b.hex || ""), own: !!b.own, ts: Date.now() }]));
        frameLen = api.frameLen && api.frameLen() || frameLen;
        updateMeta();
        renderBoards();
      });
      if (api.hello) {
        const h = api.hello();
        frameLen = h.frame_len || frameLen;
        members = h.members || members;
        maxMembers = h.max_members || maxMembers;
        selfId = h.you || selfId;
        updateMeta();
      }
      showMain("chat");
      setStatus("");
    } catch (e) { setStatus(String(e.message || e)); }
  });

  function hexToBytes(hex) {
    const clean = (hex || "").replace(/\s+/g, "");
    const out = [];
    for (let i = 0; i < clean.length; i += 2) out.push(parseInt(clean.slice(i, i + 2), 16));
    return out;
  }
  function appendLog(nick, text, mine, sys) {
    const div = document.createElement("div");
    div.className = sys ? "sys" : (mine ? "me" : "peer");
    div.textContent = sys ? text : ((nick || "anon") + ": " + text);
    logEl.appendChild(div);
    logEl.scrollTop = logEl.scrollHeight;
  }

  $("composer").addEventListener("submit", (e) => {
    e.preventDefault();
    const text = $("draft").value.trim();
    if (!text || !goApi) return;
    goApi.send(text);
    $("draft").value = "";
  });

  $("btn-leave").addEventListener("click", () => {
    try { goApi && goApi.disconnect && goApi.disconnect(); } catch {}
    try { ws && ws.close(); } catch {}
    goApi = null; ws = null; mode = null; boards = new Map();
    $("tabs").classList.add("hidden");
    $("panel-chat").classList.add("hidden");
    $("panel-boards").classList.add("hidden");
    $("join-panel").classList.remove("hidden");
    logEl.innerHTML = "";
    setStatus("Left the room.");
  });
})();
