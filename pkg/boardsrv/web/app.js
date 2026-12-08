
(() => {
  const $ = (id) => document.getElementById(id);
  const roomInput = $("room"), nickInput = $("nick"), keyInput = $("key"), tokenInput = $("token");
  const statusEl = $("status"), logEl = $("log"), boardsEl = $("boards"), metaEl = $("meta"), connEl = $("conn");
  const joinPanel = $("join-panel"), barEl = $("bar"), workspaceEl = $("workspace"), composerEl = $("composer");
  const loadingPanel = $("loading-panel"), loadingStage = $("loading-stage"), loadingDetail = $("loading-detail");
  const loadingPercent = $("loading-percent"), loadingProgress = $("loading-progress"), loadingFill = $("loading-fill");
  const retryButton = $("btn-retry");
  const params = new URLSearchParams(location.search);
  const fragParams = new URLSearchParams(location.hash.replace(/^#/, ""));
  const pathRoom = (location.pathname.match(/^\/r\/([^/]+)/) || [])[1];
  const roomPattern = /^[A-Za-z0-9._:-]+$/;
  const KEY_STORE = "wifichat-room-keys-v1";

  let mode = null; // "chat" | "view"
  let ws = null;
  let wasmReady = null;
  let goApi = null;
  let boards = new Map();
  let frameLen = 0, members = 0, maxMembers = 0, selfId = "";
  let current = { room: "lobby", nick: "", key: "", id: "", token: "" };
  let connTimer = null;

  function randomID(prefix) {
    const a = new Uint8Array(6);
    crypto.getRandomValues(a);
    return prefix + "-" + [...a].map((x) => x.toString(16).padStart(2, "0")).join("");
  }
  function randomNick(id) { return "guest-" + id.slice(-6); }
  function randomKey() {
    const a = new Uint8Array(16); // 128-bit room key
    crypto.getRandomValues(a);
    return [...a].map((x) => x.toString(16).padStart(2, "0")).join("");
  }
  function keyFromURL() {
    return fragParams.get("key") || params.get("key") || "";
  }
  function tokenFromURL() {
    // Admission token may travel in the query (server-side secret), never as the room key.
    return params.get("token") || fragParams.get("token") || "";
  }
  function loadStoredKey(room) {
    try { return JSON.parse(localStorage.getItem(KEY_STORE) || "{}")[room] || ""; } catch { return ""; }
  }
  function storeKey(room, key) {
    try {
      const all = JSON.parse(localStorage.getItem(KEY_STORE) || "{}");
      all[room] = key;
      localStorage.setItem(KEY_STORE, JSON.stringify(all));
    } catch {}
  }
  function inviteURL(key) {
    const u = new URL(location.href);
    u.searchParams.delete("key");
    u.hash = "key=" + encodeURIComponent(key);
    return u.toString();
  }
  function flashConn(msg) {
    clearTimeout(connTimer);
    connEl.textContent = msg;
    connTimer = setTimeout(updateConn, 2200);
  }

  function setStatus(msg) { statusEl.textContent = msg || ""; }
  function fmtBytes(n) {
    if (!Number.isFinite(n) || n < 0) n = 0;
    return n >= 1048576 ? (n / 1048576).toFixed(1) + " MB" :
      n >= 1024 ? Math.round(n / 1024) + " KB" : Math.round(n) + " B";
  }
  function fmtDuration(sec) {
    if (!Number.isFinite(sec) || sec < 0) return "—";
    return sec < 60 ? Math.ceil(sec) + "s left" : Math.ceil(sec / 60) + " min left";
  }
  function setLoadingProgress(loaded, total, startedAt) {
    const pct = total > 0 ? Math.min(97, Math.round(loaded / total * 97)) : Math.min(90, Math.round(loaded / (8 * 1024 * 1024) * 90));
    loadingFill.style.width = pct + "%";
    loadingPercent.textContent = pct + "%";
    loadingProgress.setAttribute("aria-valuenow", String(pct));
    const elapsed = Math.max(0.1, (performance.now() - startedAt) / 1000);
    const speed = loaded / elapsed;
    const eta = total > loaded && speed > 0 ? fmtDuration((total - loaded) / speed) : "Finishing…";
    loadingDetail.textContent = fmtBytes(loaded) + (total > 0 ? " / " + fmtBytes(total) : " received") +
      " · " + fmtBytes(speed) + "/s · " + eta;
  }
  function setLoadingStage(text) { loadingStage.textContent = text; }
  function showLoading() {
    loadingPanel.classList.remove("hidden", "is-error");
    retryButton.classList.add("hidden");
    loadingFill.style.width = "0%";
    loadingPercent.textContent = "0%";
    loadingProgress.setAttribute("aria-valuenow", "0");
    setLoadingStage("Downloading the WiFiChat engine…");
    loadingDetail.textContent = "Connecting to the server…";
  }
  function hideLoading() { loadingPanel.classList.add("hidden"); }
  function showLoadingError(msg) {
    loadingPanel.classList.remove("hidden");
    loadingPanel.classList.add("is-error");
    joinPanel.classList.add("hidden");
    retryButton.classList.remove("hidden");
    setLoadingStage("Could not start WiFiChat");
    loadingDetail.textContent = msg;
  }
  function showMain(viewMode) {
    hideLoading();
    joinPanel.classList.add("hidden");
    barEl.classList.remove("hidden");
    workspaceEl.classList.remove("hidden");
    composerEl.classList.toggle("hidden", viewMode === "view");
    updateConn();
  }
  function openSettings() {
    hideLoading();
    roomInput.value = current.room;
    nickInput.value = current.nick;
    keyInput.value = current.key;
    if (tokenInput) tokenInput.value = current.token || "";
    joinPanel.classList.remove("hidden");
  }
  function updateConn() {
    if (!mode) { connEl.textContent = ""; connEl.classList.remove("warn"); return; }
    if (mode === "view") {
      connEl.classList.remove("warn");
      connEl.textContent = "Viewing boards in " + current.room + " · read-only (frames stay encrypted)";
      return;
    }
    const who = current.nick || "anon";
    const keyTag = current.key ? "encrypted · key " + current.key.slice(0, 6) : "INSECURE open room";
    connEl.classList.toggle("warn", !current.key);
    connEl.textContent = "Chatting as " + who + " in " + current.room + " · " + keyTag;
  }
  function wsURL() {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    return proto + "//" + location.host + "/ws";
  }

  function connectViewer(room, id, token) {
    return new Promise((resolve, reject) => {
      const sock = new WebSocket(wsURL());
      sock.addEventListener("open", () => {
        sock.send("JOIN " + room + " " + id + " viewer" + (token ? (" " + token) : "") + "\n");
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
      boards.set(id, { id, rev, bytes, text: bytesToText(bytes), own: id === selfId, ts: Date.now() });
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
    const items = [...boards.values()].sort((a, b) => a.own === b.own ? boardLabel(a).localeCompare(boardLabel(b)) : (a.own ? -1 : 1));
    if (!items.length) {
      boardsEl.innerHTML = "<p class='hint'>No boards yet. They appear here as soon as a client publishes.</p>";
      return;
    }
    boardsEl.innerHTML = items.map((b) => {
      const text = b.text || bytesToText(b.bytes || []);
      const age = Math.max(0, Math.round((Date.now() - b.ts) / 1000));
      return `<article class="board${b.own ? " own" : ""}" data-id="${esc(b.id)}" title="${esc(b.id)}">
        <header><span>${esc(boardLabel(b))}${b.own ? " · you" : ""}</span><span>rev ${b.rev} · ${age}s ago</span></header>
        <div class="ssid">${esc(text) || "(empty)"}</div>
      </article>`;
    }).join("");
  }
  function boardLabel(b) {
    if (b.own) return current.nick || "you";
    const suffix = String(b.id || "").replace(/^web-/, "").slice(-6);
    return suffix ? "guest-" + suffix : (b.id || "anon");
  }
  function bytesToText(bytes) {
    return (bytes || []).map((x) => String.fromCharCode(x)).join("");
  }
  function esc(s) { return String(s).replace(/[&<>"']/g, (c) => ({ "&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;" }[c])); }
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
  function appendFileLog(nick, name, dataB64, size, mine) {
    const div = document.createElement("div");
    div.className = mine ? "me" : "peer";
    const who = document.createTextNode((nick || "anon") + ": ");
    div.appendChild(who);
    if (dataB64) {
      const a = document.createElement("a");
      a.className = "file";
      a.textContent = (name || "file") + " (" + fmtBytes(size || 0) + ")";
      a.href = "data:application/octet-stream;base64," + dataB64;
      a.download = name || "file.bin";
      div.appendChild(a);
    } else {
      div.appendChild(document.createTextNode((name || "file") + " (" + fmtBytes(size || 0) + ")"));
    }
    logEl.appendChild(div);
    logEl.scrollTop = logEl.scrollHeight;
  }
  function fail(err) {
    const msg = String(err && err.message || err);
    showLoadingError(msg);
    setStatus("Error: " + msg);
  }

  setInterval(() => { if (!workspaceEl.classList.contains("hidden")) renderBoards(); }, 1000);

  async function loadWasm() {
    if (goApi) return goApi;
    if (!wasmReady) {
      wasmReady = (async () => {
        if (typeof Go !== "function") throw new Error("wasm_exec.js missing — build the web WASM (make web)");
        const go = new Go();
        const startedAt = performance.now();
        // nginx gzips the WASM with chunked encoding, so the browser cannot
        // see the compressed Content-Length. Our tiny endpoint reports the
        // decoded size; the response stream then gives exact byte progress.
        const sizePromise = fetch("/wifichat.wasm.size")
          .then((r) => r.ok ? r.text() : Promise.reject(new Error("size unavailable")))
          .then((v) => Number(v) || 0)
          .catch(() => 0);
        const res = await fetch("/wifichat.wasm");
        if (!res.ok) throw new Error("wifichat.wasm not found — run make web");
        const total = await sizePromise;
        let bytes;
        if (res.body && res.body.getReader) {
          const reader = res.body.getReader();
          const chunks = [];
          let loaded = 0;
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            chunks.push(value);
            loaded += value.byteLength;
            setLoadingProgress(loaded, total, startedAt);
          }
          bytes = new Uint8Array(loaded);
          let offset = 0;
          for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.byteLength; }
        } else {
          bytes = new Uint8Array(await res.arrayBuffer());
          setLoadingProgress(bytes.byteLength, total, startedAt);
        }
        setLoadingStage("Compiling the WebAssembly engine…");
        setLoadingProgress(total || bytes.byteLength, total || bytes.byteLength, startedAt);
        const { instance } = await WebAssembly.instantiate(bytes, go.importObject);
        go.run(instance);
        if (!globalThis.wifichat) throw new Error("WASM loaded but wifichat API missing");
        loadingFill.style.width = "100%";
        loadingPercent.textContent = "100%";
        loadingProgress.setAttribute("aria-valuenow", "100");
        goApi = globalThis.wifichat;
        return goApi;
      })();
    }
    return wasmReady;
  }

  async function connectChat(opts) {
    showLoading();
    setStatus("Connecting…");
    try {
      const api = await loadWasm();
      setLoadingStage("Joining the encrypted room…");
      loadingDetail.textContent = "Room " + opts.room + " · key " + opts.key.slice(0, 6) + "…";
      await api.connect({
        url: wsURL(),
        room: opts.room,
        nick: opts.nick,
        key: opts.key,
        id: opts.id,
        token: opts.token || "",
      });
      goApi = api;
      current = opts;
      mode = "chat";
      api.onChat((ev) => appendLog(ev.nick || ev.peerId, ev.text, ev.mine));
      api.onEvent((msg) => appendLog("", msg, false, true));
      if (api.onFile) {
        api.onFile((ev) => {
          appendFileLog(ev.nick || ev.peerId, ev.name, ev.dataB64, ev.size, false);
        });
      }
      api.onBoards((list) => {
        // boardsrv snapshot already carries our own board; skip the engine's
        // per-slot self:* mirror to avoid showing the same board twice.
        const rows = (list || []).filter((b) => !String(b.id || "").startsWith("self:"));
        boards = new Map(rows.map((b) => [b.id, { id: b.id, rev: b.rev || 0, bytes: hexToBytes(b.hex || ""), text: b.ssid || bytesToText(hexToBytes(b.hex || "")), own: !!b.own, ts: Date.now() }]));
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
      renderBoards();
    } catch (e) { fail(e); }
  }

  async function connectView(room, id) {
    setStatus("Connecting…");
    try {
      const token = (tokenInput && tokenInput.value || tokenFromURL() || "").trim();
      ws = await connectViewer(room, id, token);
      current = { room, nick: "viewer-" + id.slice(-6), key: "", id, token };
      mode = "view";
      goApi = null;
      showMain("view");
      appendLog("", "Read-only board view — chat input disabled.", false, true);
      setStatus("");
    } catch (e) { fail(e); }
  }

  $("btn-settings").addEventListener("click", () => openSettings());
  retryButton.addEventListener("click", () => location.reload());
  $("btn-invite").addEventListener("click", async () => {
    const link = inviteURL(current.key || keyInput.value || keyFromURL());
    try {
      await navigator.clipboard.writeText(link);
      flashConn("Invite link copied — share it to join this encrypted room");
    } catch {
      flashConn("Invite link: " + link);
    }
  });
  $("btn-chat").addEventListener("click", () => {
    const room = (roomInput.value || "lobby").trim();
    if (!roomPattern.test(room)) { setStatus("Invalid room name"); return; }
    const id = randomID("web");
    const nick = (nickInput.value.trim() || randomNick(id));
    let key = keyInput.value;
    if (!key) { key = randomKey(); keyInput.value = key; }
    const token = (tokenInput && tokenInput.value || "").trim();
    storeKey(room, key);
    history.replaceState(null, "", inviteURL(key));
    connectChat({ room, nick, key, id, token });
  });
  $("btn-view").addEventListener("click", () => {
    const room = (roomInput.value || "lobby").trim();
    if (!roomPattern.test(room)) { setStatus("Invalid room name"); return; }
    connectView(room, randomID("web"));
  });

  $("composer").addEventListener("submit", (e) => {
    e.preventDefault();
    const text = $("draft").value.trim();
    if (!text || !goApi) return;
    goApi.send(text);
    appendLog(current.nick || "you", text, true);
    $("draft").value = "";
  });
  const fileInput = $("file");
  $("btn-file").addEventListener("click", () => {
    if (!goApi || !goApi.sendFile) { setStatus("File send unavailable"); return; }
    fileInput.click();
  });
  fileInput.addEventListener("change", async () => {
    const f = fileInput.files && fileInput.files[0];
    fileInput.value = "";
    if (!f || !goApi || !goApi.sendFile) return;
    try {
      setStatus("Sending " + f.name + "…");
      const buf = new Uint8Array(await f.arrayBuffer());
      await goApi.sendFile(f.name, buf);
      if (buf.length <= 256 * 1024) {
        let bin = "";
        for (let i = 0; i < buf.length; i++) bin += String.fromCharCode(buf[i]);
        appendFileLog(current.nick || "you", f.name, btoa(bin), buf.length, true);
      } else {
        appendLog(current.nick || "you", "[file] " + f.name + " (" + fmtBytes(buf.length) + ")", true);
      }
      setStatus("");
    } catch (err) {
      setStatus("File send failed: " + (err && err.message || err));
    }
  });

  function disconnect() {
    try { goApi && goApi.disconnect && goApi.disconnect(); } catch {}
    try { ws && ws.close(); } catch {}
    goApi = null; ws = null; mode = null; boards = new Map();
    frameLen = 0; members = 0; maxMembers = 0; selfId = "";
    barEl.classList.add("hidden");
    workspaceEl.classList.add("hidden");
    composerEl.classList.remove("hidden");
    logEl.innerHTML = "";
    updateConn();
  }
  $("btn-leave").addEventListener("click", () => {
    disconnect();
    openSettings();
    setStatus("Disconnected. Adjust settings or just close the tab.");
  });

  // Zero-click, encrypted-by-default entry: join a room as soon as the page loads.
  (function autoJoin() {
    let room = pathRoom || params.get("room") || "lobby";
    if (!roomPattern.test(room)) room = "lobby";
    const id = randomID("web");
    const nick = (params.get("nick") || randomNick(id)).trim() || randomNick(id);
    let key = keyFromURL() || loadStoredKey(room) || randomKey();
    const token = tokenFromURL();
    storeKey(room, key);
    history.replaceState(null, "", inviteURL(key));
    roomInput.value = room;
    nickInput.value = nick;
    keyInput.value = key;
    if (tokenInput) tokenInput.value = token;
    connectChat({ room, nick, key, id, token });
  })();
})();
