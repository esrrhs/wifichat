/* Airgap Lab — WiFiChat protocol visualizer
 *
 * The algorithm kernel (lab.wasm) is compiled from wifichat's real Go packages:
 *   pkg/fec      GF(256) Cauchy MDS fountain encoder/decoder
 *   pkg/ssid     32-char fixed-width ASCII91 SSID codec
 *   pkg/protocol DataFrame / ACK framing + authenticated file envelope
 *   pkg/crypto   SIV MAC-then-mask frame sealing, Argon2id room keys, AEAD
 *
 * This file mirrors pkg/wifi/sim.go (air slots, independent per-beacon loss,
 * scan interval) and pkg/engine/transfer.go (fountain scheduling + ARQ repair
 * credits), then drives the animation. No new protocol, no fake numbers.
 */
"use strict";

const $ = (id) => document.getElementById(id);
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const hex2 = (n) => n.toString(16).padStart(2, "0");
const u8 = (v) => new Uint8Array(v);

function fmtBytes(n) {
  if (!Number.isFinite(n) || n < 0) n = 0;
  return n >= 1048576 ? (n / 1048576).toFixed(1) + " MB" :
    n >= 1024 ? Math.round(n / 1024) + " KB" : Math.round(n) + " B";
}
function fmtDuration(sec) {
  if (!Number.isFinite(sec) || sec < 0) return "—";
  return sec < 60 ? Math.ceil(sec) + " 秒" : Math.ceil(sec / 60) + " 分钟";
}
function setBootProgress(loaded, total, startedAt) {
  const pct = total > 0 ? Math.min(97, Math.round(loaded / total * 97)) : Math.min(90, Math.round(loaded / (4 * 1024 * 1024) * 90));
  $("boot-fill").style.width = pct + "%";
  $("boot-percent").textContent = pct + "%";
  $("boot-progress").setAttribute("aria-valuenow", String(pct));
  const elapsed = Math.max(0.1, (performance.now() - startedAt) / 1000);
  const speed = loaded / elapsed;
  const eta = total > loaded && speed > 0 ? "预计还需 " + fmtDuration((total - loaded) / speed) : "正在收尾…";
  $("boot-detail").textContent = fmtBytes(loaded) + (total > 0 ? " / " + fmtBytes(total) : " 已接收") +
    " · " + fmtBytes(speed) + "/s · " + eta;
}
function setBootStage(text) { $("boot-stage").textContent = text; }
function setBootDone() {
  $("boot-fill").style.width = "100%";
  $("boot-percent").textContent = "100%";
  $("boot-progress").setAttribute("aria-valuenow", "100");
}
function showBootError(msg) {
  const card = $("boot-card");
  $("boot-overlay").classList.remove("hidden");
  card.classList.add("is-error");
  $("boot-retry").classList.remove("hidden");
  setBootStage("内核加载失败");
  $("boot-detail").textContent = msg;
  setBadge("badge-kernel", "✗ 内核加载失败: " + msg, "bad");
  $("footer-status").textContent = msg;
}
function hideBoot() { $("boot-overlay").classList.add("hidden"); }
function setControlsEnabled(on) {
  document.body.classList.toggle("booting", !on);
  document.querySelectorAll(".controls button, .controls select, .controls input").forEach((el) => { el.disabled = !on; });
}

let L = null;              // WCLab WASM API
let CFG = null;            // constants derived from the real codec
let timer = null;

const AMBIENT = ["CMCC-5G-402", "Starbucks_WiFi", "TP-LINK_9F81", "iPhone"]; // sim.go default
const TEMPLATES = {
  notes: "Airgap Lab 记录：32 字节的 SSID 里藏着喷泉码分片，无需关联、无需网卡。",
  json: '{"node":"sensor-07","rssi":-45,"channel":6,"payload":"fountain-over-ssid",',
  log: "[2026-12-05 16:01:26] SCAN bssid=02:11:22:33:44:55 signal=-45dBm frame=",
  poem: "我们把一段文字拆成十六字节的小片，藏进一个看起来很普通的无线网络名字里。",
};

const P = { k: 20, redundancy: 55, loss: 15, scan: 12, slots: 1, speed: 1, template: "notes" };
let S = null;              // simulation state
let fileMode = false;
let fileData = null;
let fileName = "airgap-note.txt";

/* ------------------------------------------------------------------ *
 * WASM boot + kernel self-test (real round trip, no animation)         *
 * ------------------------------------------------------------------ */
async function boot() {
  setControlsEnabled(false);
  try {
    if (typeof Go !== "function") throw new Error("wasm_exec.js 缺失或加载失败");
    const go = new Go();
    const startedAt = performance.now();
    // boardsrv/nginx gzip responses are chunked and have no Content-Length.
    // A tiny endpoint reports the decoded size; standalone static servers
    // usually provide Content-Length directly, so use that as fallback.
    const sizePromise = fetch(new URL("lab.wasm.size", location.href), { cache: "no-store" })
      .then((r) => r.ok ? r.text() : Promise.reject(new Error("size unavailable")))
      .then((v) => Number(v) || 0)
      .catch(() => 0);
    setBootStage("正在下载 WebAssembly 算法内核…");
    const resp = await fetch("lab.wasm");
    if (!resp.ok) throw new Error("lab.wasm HTTP " + resp.status);
    const total = await sizePromise || Number(resp.headers.get("Content-Length")) || 0;
    let bytes;
    if (resp.body && resp.body.getReader) {
      const reader = resp.body.getReader();
      const chunks = [];
      let loaded = 0;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        chunks.push(value);
        loaded += value.byteLength;
        setBootProgress(loaded, total, startedAt);
      }
      bytes = new Uint8Array(loaded);
      let off = 0;
      for (const chunk of chunks) { bytes.set(chunk, off); off += chunk.byteLength; }
    } else {
      bytes = new Uint8Array(await resp.arrayBuffer());
      setBootProgress(bytes.byteLength, total, startedAt);
    }
    setBootStage("正在编译 WebAssembly 内核…");
    setBootProgress(total || bytes.byteLength, total || bytes.byteLength, startedAt);
    const { instance } = await WebAssembly.instantiate(bytes, go.importObject);
    go.run(instance).catch((e) => console.error("wasm main:", e)); // main blocks on a channel
    setBootStage("正在初始化真实 Go 协议包…");
    for (let i = 0; i < 300 && !window.WCLab; i++) await new Promise((r) => setTimeout(r, 10));
    if (!window.WCLab) throw new Error("WCLab 导出未就绪");
    L = window.WCLab;
    CFG = L.init("airgap-lab-demo-key");
    if (!CFG.ok) throw new Error(CFG.error);
    setBadge("badge-kernel", `✓ WASM 内核 · ${CFG.goVersion} · 真实 Go 包`, "ok");
    setBadge("badge-params", `${CFG.chunkSize}B/片 · ${CFG.rawBytes}B raw → ${CFG.frameLen} 字符 SSID · K≤${CFG.maxK}`, "");
    selfTest();
    buildAbout();
    resetSim();
    setBootStage("内核就绪");
    setBootDone();
    setControlsEnabled(true);
    hideBoot();
  } catch (e) {
    const msg = String(e && e.message || e);
    showBootError(msg);
    console.error(e);
  }
}

function selfTest() {
  try {
    const text = "kernel self-test — real FEC / SSID / AEAD round trip";
    const data = new TextEncoder().encode(text);
    const sealed = L.sealFile("selftest.bin", data);
    const gen = sealed.env;
    const first = L.fecEncode(gen, CFG.chunkSize, 0);
    const dec = L.decoderNew(first.k, CFG.chunkSize);
    // Feed out of order, including parity chunks, like a lossy scan would.
    const seqs = [first.k, first.k + 1];
    for (let s = first.k - 1; s >= 0; s--) seqs.push(s);
    let rank = 0;
    for (const seq of seqs) {
      const c = L.fecEncode(gen, CFG.chunkSize, seq).chunk;
      const body = L.encodeData(sealed.xferId, 0, true, first.k, seq, c).body;
      const raw = L.sealFrame(body).raw;
      const ssid = L.encodeSSID(raw).ssid;
      const back = L.openFrame(L.decodeSSID(ssid).raw).body;
      const df = L.decodeData(back);
      rank = L.decoderAdd(dec.id, df.seq, df.chunk).rank;
    }
    const out = L.decoderBytes(dec.id).bytes;
    const opened = L.openFile(out, sealed.xferId);
    L.decoderDispose(dec.id);
    if (!opened.ok || opened.sha256 !== sealed.sha256 || new TextDecoder().decode(opened.data) !== text) {
      throw new Error("round trip mismatch");
    }
    setBadge("badge-selftest", `✓ 内核自检 · ${first.k} 片 / ${rank} 秩 · SHA-256 一致`, "ok");
  } catch (e) {
    setBadge("badge-selftest", "✗ 自检失败: " + e.message, "bad");
  }
}

function setBadge(id, text, cls) {
  const el = $(id);
  el.textContent = text;
  el.className = "badge" + (cls ? " " + cls : "");
}

/* ------------------------------------------------------------------ *
 * Payload construction — real SealFile decides the envelope length     *
 * ------------------------------------------------------------------ */
// Build exactly `byteLen` UTF-8 bytes. A short pseudo-random printable tag per
// line keeps deflate from collapsing repeated rows, so the sealed envelope
// length tracks K roughly linearly (byteLen is a byte count, not a char count).
function makePlain(byteLen) {
  const tpl = TEMPLATES[P.template];
  const enc = new TextEncoder();
  const parts = [];
  let total = 0, i = 0;
  while (total < byteLen) {
    let seed = (i * 2654435761 + 97) >>> 0, noise = "";
    for (let j = 0; j < 12; j++) {
      seed = (seed * 1664525 + 1013904223) >>> 0;
      noise += String.fromCharCode(33 + (seed % 90));
    }
    const b = enc.encode(String(i).padStart(4, "0") + " " + tpl + " " + noise + "\n");
    parts.push(b);
    total += b.length;
    i++;
  }
  const out = new Uint8Array(total);
  let off = 0;
  for (const p of parts) { out.set(p, off); off += p.length; }
  return out.slice(0, byteLen);
}

function buildPayload() {
  if (fileMode && fileData) return { sealed: L.sealFile(fileName, fileData), plain: fileData };
  // Binary-search the plaintext length so the real sealed envelope occupies
  // exactly K chunks (<= one generation). Newlines + counters curb deflate.
  const target = P.k * CFG.chunkSize;
  // The envelope header + AEAD tag set a floor, and deflate makes growth
  // sub-linear, so search a wide plaintext range for the requested chunk count.
  let lo = 0, hi = Math.min(32768, target * 16 + 512), best = null;
  for (let i = 0; i < 18; i++) {
    const mid = (lo + hi + 1) >> 1;
    const data = makePlain(mid);
    const r = L.sealFile(fileName, data);
    if (r.ok && r.envSize <= target) { lo = mid; best = { data, sealed: r }; } else hi = mid - 1;
  }
  if (!best) best = { data: makePlain(0), sealed: L.sealFile(fileName, makePlain(0)) };
  // Creep upward in larger steps; tolerate short deflate plateaus so we can
  // still land on the largest envelope that fits target bytes.
  let stagnant = 0;
  for (let i = 0; i < 260; i++) {
    if (best.sealed.envSize + CFG.chunkSize > target) break;
    const data = makePlain(best.data.length + 64);
    const r = L.sealFile(fileName, data);
    if (!r.ok || r.envSize > target) break;
    const grew = r.envSize > best.sealed.envSize;
    best = { data, sealed: r };
    stagnant = grew ? 0 : stagnant + 1;
    if (stagnant > 12) break;
  }
  return { sealed: best.sealed, plain: best.data };
}

/* ------------------------------------------------------------------ *
 * Simulation state                                                     *
 * ------------------------------------------------------------------ */
function resetSim() {
  if (timer) { clearInterval(timer); timer = null; }
  clearTimeout(rebuildTimer);
  const built = buildPayload();
  const sealed = built.sealed;
  const env = u8(sealed.env);
  const genCap = CFG.genCap;
  const genCount = Math.max(1, Math.ceil(env.length / genCap));
  const gens = [], rx = [];
  for (let g = 0; g < genCount; g++) {
    const bytes = env.slice(g * genCap, Math.min((g + 1) * genCap, env.length));
    const k = L.fecEncode(bytes, CFG.chunkSize, 0).k;
    const extra = Math.max(4, Math.ceil(k * P.redundancy / 100));
    const d = L.decoderNew(k, CFG.chunkSize);
    gens.push({ index: g, final: g === genCount - 1, bytes, k, nextSeq: 0, emitted: 0, targetEmit: k + extra, repairCredit: 0, done: false });
    rx.push({ id: d.id, k, rank: 0, needed: k, repairs: 0, complete: false });
  }
  S = {
    state: "idle", t: 0, dwell: 10, scanAcc: 0, ticks: 0, rr: 0,
    env, sealed, plain: built.plain, gens, rx, air: [], genCount,
    stats: { sent: 0, captured: 0, lost: 0, dup: 0, useful: 0, repairs: 0, ack: 0, scans: 0 },
    usefulAt: [], curve: [], log: [], recent: [], lastFrame: null, lastAck: "ARQ：等待扫描结果",
    phase: -1, seen: new Set(), seed: 0xC0FFEE, introDone: false,
  };
  log("系统就绪", "c", true);
  log(`信封 ${env.length} B → ${genCount} 代 / 共 ${gens.reduce((n, g) => n + g.k, 0)} 片`, "c", true);
  primeStages();
  renderAll();
  $("btn-run").textContent = "▶ 开始传输";
  $("footer-status").textContent = fileMode ? `本地文件 ${fileName} · ${sealed.size} B` : `演示载荷 ${sealed.size} B · K 目标 ${P.k}`;
}

// Deterministic-ish PRNG so a given parameter set is reproducible.
function rng() {
  let x = S.seed;
  x ^= x << 13; x ^= x >>> 17; x ^= x << 5;
  S.seed = x >>> 0;
  return S.seed / 4294967296;
}

/* ------------------------------------------------------------------ *
 * Transmit: engine/transfer.go fountain scheduling (simplified)        *
 * ------------------------------------------------------------------ */
function pickGen() {
  // 1. Receiver-requested repair credits get top priority (ARQ).
  for (const g of S.gens) if (!g.done && g.repairCredit > 0) { g.repairCredit--; return g; }
  // 2. Initial systematic + blind-redundancy pass.
  for (const g of S.gens) if (!g.done && g.emitted < g.targetEmit) return g;
  // 3. Fountain continuation: keep emitting fresh MDS parity chunks for
  //    generations that have not been ACKed complete (rateless behaviour).
  const open = S.gens.filter((g) => !g.done);
  if (!open.length) return null;
  return open[S.rr++ % open.length];
}

function emitFrame(g) {
  const seq = g.nextSeq++;
  g.emitted++;
  const chunk = L.fecEncode(g.bytes, CFG.chunkSize, seq).chunk;
  const body = L.encodeData(S.sealed.xferId, g.index, g.final, g.k, seq, chunk).body;
  const raw = L.sealFrame(body).raw;                 // 4B tag + 22B masked body
  const ssid = L.encodeSSID(raw).ssid;              // 26 raw bytes -> 32 chars
  return { gen: g.index, seq, k: g.k, systematic: seq < g.k, chunk, body, raw, ssid };
}

function stepTx() {
  const frames = [];
  for (let i = 0; i < P.slots; i++) {
    const g = pickGen();
    if (!g) break;
    frames.push(emitFrame(g));
  }
  S.air = frames;
  S.stats.sent += frames.length;
  if (frames.length) {
    S.lastFrame = frames[frames.length - 1];
    frames.forEach(pushRecent);
    const sys = frames.filter((f) => f.systematic).length;
    log(`TX ${frames.map((f) => `g${f.gen}/s${f.seq}`).join(" ")} · ${sys} 系统片 / ${frames.length - sys} 校验片`, "c");
  }
  return frames;
}

/* ------------------------------------------------------------------ *
 * SimMedium: pkg/wifi/sim.go Scan() — independent per-beacon loss      *
 * ------------------------------------------------------------------ */
function deliver(f) {
  // Exact receive path: base91 decode -> frame MAC verify -> DataFrame parse -> FEC.
  const back = L.decodeSSID(f.ssid);
  if (!back.ok) return { useful: false, reason: "decode" };
  const opened = L.openFrame(back.raw);
  if (!opened.ok) return { useful: false, reason: "auth" };
  const df = L.decodeData(opened.body);
  if (!df.ok) return { useful: false, reason: "frame" };
  const g = S.gens[df.gen];
  if (!g || g.done) { S.stats.dup++; return { useful: false, reason: "late" }; }
  const r = L.decoderAdd(S.rx[df.gen].id, df.seq, df.chunk);
  const rx = S.rx[df.gen];
  rx.rank = r.rank;
  rx.needed = r.needed;
  rx.repairs = r.repairs;
  if (r.complete || rx.rank >= g.k) {
    rx.complete = true;
    g.done = true;
    if (!rx.logged) { rx.logged = true; log(`代 ${df.gen} 解码完成 · rank ${rx.rank}/${g.k} · 修复片 ${rx.repairs}`, "g"); }
  }
  if (r.useful) {
    S.stats.useful++;
    S.usefulAt.push(S.t);
    if (!f.systematic) S.stats.repairs++;
  } else {
    S.stats.dup++;
  }
  return { useful: r.useful, complete: r.complete, rank: r.rank };
}

function scanOnce() {
  S.stats.scans++;
  const rows = [];
  // Ambient beacons are always present; the receiver ignores anything that
  // does not authenticate (real engine: codec.Decode fails on these).
  for (const a of AMBIENT) rows.push({ text: a, cls: "amb", tag: "AMBIENT" });
  for (const f of S.air) {
    if (rng() < P.loss / 100) {
      S.stats.lost++;
      rows.push({ text: f.ssid, cls: "drop", tag: "LOST" });
    } else {
      S.stats.captured++;
      const r = deliver(f);
      rows.push({ text: f.ssid, cls: r.useful ? "ok" : "dup", tag: r.useful ? "USEFUL" : (r.reason || "DUP") });
    }
  }
  S.scanRows = rows;
  const good = S.air.length - rows.filter((r) => r.cls === "drop").length;
  log(`SCAN @${S.t}ms · 捕获 ${good}/${S.air.length} · 丢失 ${rows.filter((r) => r.cls === "drop").length}`, good ? "g" : "r");
  buildAck();
}

function buildAck() {
  // Real selective ACK frame (EncodeAckBody) travels back over the same air.
  let base = 0;
  while (base < S.gens.length && S.rx[base].complete) base++;
  const allDone = base >= S.gens.length;
  let bitmap = 0;
  for (let b = 0; b < 32 && base + b < S.gens.length; b++) if (S.rx[base + b].complete) bitmap = (bitmap + Math.pow(2, b)) >>> 0;
  const need = allDone ? 0 : S.rx[base].needed;
  const body = L.encodeAck(S.sealed.xferId, base, bitmap, need, allDone);
  if (!body.ok) return;
  const raw = L.sealFrame(body.body).raw;
  const ackSSID = L.encodeSSID(raw).ssid;
  // ACKs are beacons too, so they suffer the same independent loss.
  if (rng() < P.loss / 100) {
    S.lastAck = allDone
      ? "Complete ACK 回传丢失 · 接收端已完整还原，不影响结果"
      : `ACK 丢失 · 请求补 ${need} 片（下一次扫描重发）`;
    log(allDone ? "Complete ACK 丢失（无需补片）" : "ACK 帧丢失", allDone ? "a" : "r");
    return;
  }
  const parsed = L.decodeAck(L.openFrame(L.decodeSSID(ackSSID).raw).body);
  if (!parsed.ok) return;
  S.stats.ack++;
  if (!allDone && base < S.gens.length) {
    const want = parsed.baseNeed + 1;
    const g = S.gens[base];
    if (!g.done && g.repairCredit < want) g.repairCredit = want;
  }
  S.lastAck = allDone
    ? `ACK ✓ Complete · 全部 ${S.genCount} 代完成，停止补片`
    : `ACK → baseGen ${parsed.baseGen} · need ${parsed.baseNeed} · 补片优先级 +${parsed.baseNeed + 1}`;
  log(S.lastAck, "a");
}

function allComplete() { return S.rx.every((r) => r.complete); }

function finish() {
  S.state = "done";
  stopTimer();
  const parts = S.gens.map((g, i) => L.decoderBytes(S.rx[i].id).bytes);
  const total = parts.reduce((n, b) => n + b.length, 0);
  const joined = new Uint8Array(total);
  let off = 0;
  for (const b of parts) { joined.set(u8(b), off); off += b.length; }
  const opened = L.openFile(joined, S.sealed.xferId);
  const match = opened.ok && opened.sha256 === S.sealed.sha256;
  if (match) {
    const preview = new TextDecoder().decode(u8(opened.data)).slice(0, 110);
    $("result").className = "result good";
    $("result").textContent = `✓ 文件已还原 · ${opened.name}\nSHA-256 ${opened.sha256.slice(0, 24)}… 与发送端一致\n"${preview}…"`;
    log(`✓ 传输完成 · ${opened.size} B · SHA-256 校验通过 · 仿真耗时 ${S.t} ms`, "g");
    $("footer-status").textContent = `✓ ${S.t} ms 完成 · 有效吞吐 ${fmtBps(avgBps())}`;
  } else {
    $("result").className = "result bad";
    $("result").textContent = "✗ 还原失败：" + (opened.error || "SHA-256 不一致");
    log("✗ 还原失败 " + (opened.error || ""), "r");
  }
  $("btn-run").textContent = "↻ 再跑一次";
  renderAll();
}

function giveUp() {
  S.state = "failed";
  stopTimer();
  $("result").className = "result bad";
  $("result").textContent = `✗ 超时未收齐：rank ${S.rx.map((r) => r.rank + "/" + r.k).join(", ")}\n试着降低丢包率 / 缩短扫描间隔 / 提高冗余率。`;
  log("✗ 仿真超时，参数下无法完成重建", "r");
  $("btn-run").textContent = "↻ 再跑一次";
  renderAll();
}

/* ------------------------------------------------------------------ *
 * Tick + animation loop                                                *
 * ------------------------------------------------------------------ */
function tick() {
  if (!S || S.state === "done" || S.state === "failed") return;
  S.ticks++;
  S.t += S.dwell;                       // one dwell cycle (sim.go: 10ms)
  stepTx();
  S.scanAcc += S.dwell;
  if (S.scanAcc >= P.scan) { S.scanAcc -= P.scan; scanOnce(); }
  recordCurve();
  setPhase((S.ticks - 1) % 6);
  renderAll();
  if (allComplete()) { finish(); return; }
  if (S.t > 15000 || S.ticks > 700) { giveUp(); return; }
}

function recordCurve() {
  const win = S.usefulAt.filter((t) => S.t - t <= 100).length;
  const inst = win * CFG.chunkSize / 0.1;
  const avg = avgBps();
  const cap = P.slots * CFG.chunkSize / (S.dwell / 1000);
  S.curve.push({ t: S.t, inst, avg, cap });
  if (S.curve.length > 400) S.curve.shift();
}

function avgBps() { return S.t > 0 ? S.stats.useful * CFG.chunkSize / (S.t / 1000) : 0; }
function fmtBps(v) { return v >= 1024 ? (v / 1024).toFixed(2) + " KB/s" : v.toFixed(0) + " B/s"; }

function start() {
  if (!S) return;
  if (S.state === "done" || S.state === "failed") { resetSim(); }
  if (S.state === "idle" || S.state === "paused") {
    S.state = "running";
    $("btn-run").textContent = "⏸ 暂停";
    log("▶ 开始传输", "c");
    schedule();
  } else if (S.state === "running") {
    S.state = "paused";
    stopTimer();
    $("btn-run").textContent = "▶ 继续";
    log("⏸ 已暂停", "a");
  }
}

function schedule() {
  stopTimer();
  const ms = Math.max(24, 150 / P.speed);
  timer = setInterval(tick, ms);
}
function stopTimer() { if (timer) { clearInterval(timer); timer = null; } }

function setPhase(p) {
  S.phase = p;
  S.seen.add(p);
  document.querySelectorAll(".flownode").forEach((n, i) => {
    n.classList.toggle("active", i === p);
    n.classList.toggle("done", i !== p && S.seen.has(i));
  });
  document.querySelectorAll(".stage").forEach((s, i) => {
    s.classList.toggle("active", i === p);
    s.classList.toggle("done", i !== p && S.seen.has(i));
  });
}

/* ------------------------------------------------------------------ *
 * Rendering                                                            *
 * ------------------------------------------------------------------ */
function hidpi(canvas, w, h) {
  canvas.width = w * 2; canvas.height = h * 2;
  const c = canvas.getContext("2d");
  c.setTransform(2, 0, 0, 2, 0, 0);
  return c;
}

function primeStages() {
  // Prefill every stage so the whole pipeline is visible before the first tick.
  const plain = new TextDecoder().decode(u8(S.plain).slice(0, 4000));
  $("txt-preview").textContent = plain.slice(0, 150) + "…";
  $("payload").value = plain.slice(0, 4000);
  $("payload-meta").textContent = `${S.sealed.size} B 明文 → ${S.env.length} B 信封`;
  const k0 = S.gens[0].k;
  $("chunks").innerHTML = Array.from({ length: k0 }, (_, i) => `<span class="chip" title="chunk ${i} · 16 B">${i}</span>`).join("");
  $("chunk-note").textContent = `${S.genCount} 代 · 第 0 代 K=${k0} · 每片 ${CFG.chunkSize} B · 信封 ${S.env.length} B`;
  const f = emitPreview();
  S.lastFrame = f;
  renderSSID(f);
  S.scanRows = AMBIENT.map((a) => ({ text: a, cls: "amb", tag: "AMBIENT" }));
  $("rankbar").innerHTML = Array.from({ length: k0 }, () => "<i></i>").join("");
  $("result").className = "result";
  $("result").textContent = "等待喷泉分片到达…";
  $("scan-meta").textContent = `dwell ${S.dwell} ms · 扫描间隔 ${P.scan} ms · ${P.slots} 槽位`;
  $("env-struct").innerHTML = "";
  $("env-note").textContent = "点「开始传输」查看密封 → 分片 → 上空气的完整过程";
  S.recent = [{ k: k0, seq: 0, row: u8(L.cauchyRow(k0, 0).row) }];
  drawMatrix();
  drawChart();
  renderLog();
}

function emitPreview() {
  const g = S.gens[0];
  const chunk = L.fecEncode(g.bytes, CFG.chunkSize, 0).chunk;
  const body = L.encodeData(S.sealed.xferId, 0, g.final, g.k, 0, chunk).body;
  const raw = L.sealFrame(body).raw;
  return { gen: 0, seq: 0, k: g.k, systematic: true, raw, body, ssid: L.encodeSSID(raw).ssid };
}

function renderAll() {
  renderStage1();
  renderStage2();
  renderStage3();
  renderStage4();
  renderStage5();
  renderStage6();
  renderStats();
  drawMatrix();
  drawChart();
  renderLog();
}

function renderStage1() {
  if (!S.lastFrame) return;
  const e = S.env.length, p = S.sealed.size;
  $("env-struct").innerHTML = [
    ["明文", p, "var(--pu)"], ["AEAD 信封", e, "var(--bl)"],
  ].map(([n, v, col]) => `<i style="background:${col};flex:${Math.max(1, v)}" title="${n} ${v} B">${n} ${v}B</i>`).join("");
  $("env-note").textContent = `SealFile：ChaCha20-Poly1305 + SHA-256 · xferID 0x${S.sealed.xferId.toString(16)} · 房间密钥 ${CFG.keyTag}`;
}

function renderStage2() {
  const g = S.gens.find((x) => !x.done) || S.gens[0];
  const k = g.k;
  if ($("chunks").children.length !== k) $("chunks").innerHTML = Array.from({ length: k }, (_, i) => `<span class="chip" title="chunk ${i} · ${CFG.chunkSize} B">${i}</span>`).join("");
  const sent = Math.min(k, g.nextSeq);
  [...$("chunks").children].forEach((el, i) => {
    el.classList.toggle("lit", i < sent);
    el.classList.toggle("sys", i < sent);
  });
  $("chunk-note").textContent = `${S.genCount} 代 · 当前代 K=${k} · 已发出 seq ${g.nextSeq} · 目标盲发 ${g.targetEmit} 帧`;
}

function renderStage3() {
  const g = S.gens.find((x) => !x.done) || S.gens[0];
  $("fec-note").textContent = `seq < ${g.k} 系统片（单位向量），seq ≥ ${g.k} 为 Cauchy MDS 校验片；任意 ${g.k} 个不同 seq 可逆。当前 rank ${S.rx[g.index].rank}/${g.k}`;
}

function renderSSID(f) {
  if (!f) return;
  $("ssid-text").textContent = f.ssid;
  const raw = u8(f.raw);
  $("bytestrip").innerHTML = raw.map((b, i) => `<i class="${i < CFG.frameTag ? "tag" : i < CFG.frameTag + CFG.dataHeader ? "hdr" : ""}" title="byte ${i}: 0x${hex2(b)}"></i>`).join("");
  const live = S.air.length ? S.air : [f];
  $("wifi-list").innerHTML = AMBIENT.slice(0, 2).map((a) => `<div>📶 ${esc(a)}</div>`).join("") +
    live.slice(0, 3).map((x) => `<div class="live">📶 ${esc(x.ssid)}</div>`).join("");
}

function renderStage4() { renderSSID(S.lastFrame); }

function renderStage5() {
  const rows = S.scanRows || [];
  $("scanlist").innerHTML = rows.slice(-9).reverse().map((r) => `<div class="${r.cls}"><span>${esc(r.text)}</span><span>${r.tag}</span></div>`).join("") || "<div class='amb'>等待扫描…</div>";
  const radar = $("radar");
  radar.classList.remove("ping");
  void radar.offsetWidth;
  radar.classList.add("ping");
  $("scan-meta").textContent = `dwell ${S.dwell} ms · 扫描间隔 ${P.scan} ms · 已扫描 ${S.stats.scans} 次`;
}

function renderStage6() {
  const g = S.gens.find((x) => !x.done) || S.gens[S.gens.length - 1];
  const r = S.rx[g.index];
  const bars = $("rankbar").children;
  if (bars.length !== r.k) $("rankbar").innerHTML = Array.from({ length: r.k }, () => "<i></i>").join("");
  [...$("rankbar").children].forEach((el, i) => el.classList.toggle("on", i < r.rank));
  $("rankmeta").textContent = S.genCount > 1
    ? `代 ${g.index + 1}/${S.genCount} · rank ${r.rank}/${r.k} · 修复片 ${r.repairs}`
    : `rank ${r.rank} / ${r.k} · 使用修复片 ${r.repairs} · 缺口 ${r.needed}`;
  $("ackline").textContent = S.lastAck;
  if (S.state === "running" || S.state === "idle") {
    $("result").className = "result";
    $("result").textContent = `已收集 ${S.stats.useful} 个线性无关分片 · 重复/无关 ${S.stats.dup} · ARQ ${S.stats.ack} 次`;
  }
}

function renderStats() {
  const st = S.stats;
  const items = [
    ["仿真时间", S.t + " ms", "cy"],
    ["已发 SSID", st.sent, ""],
    ["扫描捕获", st.captured, "gr"],
    ["独立丢包", st.lost, "rd"],
    ["有效分片", st.useful, "gr"],
    ["重复/无关", st.dup, ""],
    ["修复片", st.repairs, "am"],
    ["ARQ 次数", st.ack, "am"],
    ["累计平均", fmtBps(avgBps()), "cy"],
    ["状态", stateLabel(), S.state === "done" ? "gr" : S.state === "failed" ? "rd" : "am"],
  ];
  $("statgrid").innerHTML = items.map(([k, v, c]) => `<div class="stat"><div class="k">${k}</div><div class="v ${c}">${v}</div></div>`).join("");
}

function stateLabel() {
  return ({ idle: "就绪", running: "传输中", paused: "已暂停", done: "✓ 完成", failed: "✗ 超时" })[S.state] || S.state;
}

function drawMatrix() {
  const c = hidpi($("matrix"), 480, 150);
  c.clearRect(0, 0, 480, 150);
  const rows = S.recent.slice(-11);
  if (!rows.length) return;
  const k = rows[rows.length - 1].k;
  const cw = 480 / Math.max(1, k), rh = 150 / 11;
  rows.forEach((r, ri) => {
    for (let j = 0; j < k; j++) {
      const v = r.row[j] || 0;
      if (v === 0) c.fillStyle = "rgba(20,34,49,.85)";
      else if (r.seq < k) c.fillStyle = "rgba(90,169,255,.92)";
      else {
        const hue = 165 + (v % 90);
        c.fillStyle = `hsla(${hue},70%,${38 + (v % 24)}%,.92)`;
      }
      c.fillRect(j * cw + .6, ri * rh + .6, Math.max(1, cw - 1.2), Math.max(1, rh - 1.2));
    }
    if (ri === rows.length - 1) {
      c.strokeStyle = "rgba(255,196,107,.9)"; c.lineWidth = 1;
      c.strokeRect(.5, ri * rh + .5, 479, rh - 1);
    }
  });
  c.fillStyle = "rgba(120,150,175,.9)"; c.font = "9px ui-monospace,monospace";
  c.fillText(`GF(256) 系数 · ${rows.length} 行 / ${k} 列 · 亮=非零 · 最新行 seq ${rows[rows.length - 1].seq}`, 5, 147);
}

function pushRecent(f) {
  if (!f) return;
  if (f.k !== (S.recent.length && S.recent[S.recent.length - 1].k)) S.recent = [];
  S.recent.push({ k: f.k, seq: f.seq, row: u8(L.cauchyRow(f.k, f.seq).row) });
  if (S.recent.length > 40) S.recent.shift();
}

function drawChart() {
  const c = hidpi($("chart"), 360, 190);
  c.clearRect(0, 0, 360, 190);
  const W = 360, H = 190, pad = { l: 38, r: 8, t: 8, b: 20 };
  const maxT = Math.max(60, S.t * 1.08);
  const cap = P.slots * CFG.chunkSize / (S.dwell / 1000);
  const maxY = Math.max(cap * 1.15, 100);
  const x = (t) => pad.l + (t / maxT) * (W - pad.l - pad.r);
  const y = (v) => H - pad.b - (Math.min(v, maxY) / maxY) * (H - pad.t - pad.b);
  c.strokeStyle = "rgba(28,44,58,.9)"; c.lineWidth = 1;
  c.fillStyle = "rgba(119,144,165,.75)"; c.font = "8px ui-monospace,monospace";
  for (let i = 0; i <= 4; i++) {
    const v = maxY * i / 4;
    c.beginPath(); c.moveTo(pad.l, y(v)); c.lineTo(W - pad.r, y(v)); c.stroke();
    c.fillText(v >= 1024 ? (v / 1024).toFixed(1) + "K" : v.toFixed(0), 4, y(v) + 3);
  }
  c.fillText("0", 4, H - pad.b + 3);
  c.fillText(maxT + "ms", W - 46, H - 5);
  // theoretical ceiling
  c.setLineDash([4, 4]); c.strokeStyle = "rgba(255,196,107,.7)";
  c.beginPath(); c.moveTo(pad.l, y(cap)); c.lineTo(W - pad.r, y(cap)); c.stroke(); c.setLineDash([]);
  const line = (key, color, width) => {
    c.strokeStyle = color; c.lineWidth = width; c.beginPath();
    S.curve.forEach((p, i) => i ? c.lineTo(x(p.t), y(p[key])) : c.moveTo(x(p.t), y(p[key])));
    c.stroke();
  };
  line("avg", "rgba(53,220,196,.95)", 1.6);
  line("inst", "rgba(140,229,99,.9)", 1.2);
  if (!S.curve.length) { c.fillStyle = "rgba(119,144,165,.6)"; c.fillText("等待数据…", 150, 95); }
}

function log(msg, cls = "", force = false) {
  if (!S) return;
  S.log.push({ t: S.t, msg, cls });
  if (S.log.length > 300) S.log.shift();
  if (force) renderLog();
}
function renderLog() {
  if (!S) return;
  const el = $("log");
  el.innerHTML = S.log.slice(-40).reverse().map((e) => `<div><span class="t">${String(e.t).padStart(5, " ")}ms</span><span class="${e.cls}">${esc(e.msg)}</span></div>`).join("");
}

function buildAbout() {
  $("about-body").innerHTML = `
    <p><b>这不是新协议。</b>页面里的每一个字节都由 <code>lab.wasm</code> 处理，它直接从这些包编译而来：<code>pkg/fec</code>（GF(256) Cauchy MDS 喷泉码 + Gauss-Jordan 消元）、<code>pkg/ssid</code>（32 字符定宽 ASCII91）、<code>pkg/protocol</code>（DataFrame / ACK / <code>SealFile</code> 认证信封）、<code>pkg/crypto</code>（Argon2id 房间密钥、BLAKE2s MAC-then-mask 帧密封、ChaCha20-Poly1305）。</p>
    <p><b>帧结构（真实常量）：</b>32 字符 SSID ← ASCII91 ← 26 原始字节 = 4B 帧 MAC tag + 22B 密封帧体 = 6B DataFrame 头 + <b>16B 喷泉分片</b>。K ≤ 64，一代最多 1024 字节。<code>SealFile</code> 先用房间密钥把文件封成带 SHA-256 的密文信封，接收端拼回后由 <code>OpenEnvelope</code> 解密并校验摘要。滑块是<b>目标片数</b>：真实 K 由 <code>SealFile</code> 输出的信封长度决定（含信封头与 deflate 压缩），分片卡片里显示的就是实际 K。</p>
    <p><b>介质仿真：</b>JS 侧逐行对应 <code>pkg/wifi/sim.go</code>：发送端每个 dwell（10ms）把最多 <code>slots</code> 个 SSID 放到空中，接收端每 <code>scan interval</code> 扫描一次，<b>每个 beacon 独立</b>按丢包率丢弃；间隔大于 dwell 时会整批错过。调度对应 <code>pkg/engine/transfer.go</code>：先发 K 个系统片 + 冗余率决定的盲发校验片，之后喷泉续发新 seq；扫描端用真实 <code>EncodeAckBody</code> 回传 rank 缺口，发送端提升该代补片优先级（ARQ）。ACK 同样会丢。</p>
    <p><b>关于时间：</b>曲线横轴是<b>仿真时间</b>（按真实 10ms dwell 计算），所以 B/s 是协议在 32 字节 SSID 上的真实量级 —— 这就是它慢的原因。动画按约 15× 慢放，仅影响观看速度。内核自检会用同一套代码跑一次完整的加密往返，确认 SHA-256 一致。</p>`;
}

/* ------------------------------------------------------------------ *
 * UI wiring                                                            *
 * ------------------------------------------------------------------ */
let rebuildTimer = null;
function scheduleRebuild() {
  clearTimeout(rebuildTimer);
  rebuildTimer = setTimeout(() => { if (L) resetSim(); }, 140);
}

function bindRange(id, out, key, fmt) {
  const el = $(id);
  el.addEventListener("input", () => {
    P[key] = Number(el.value);
    $(out).textContent = fmt(P[key]);
    if (L) scheduleRebuild();
  });
}

function wire() {
  bindRange("p-k", "out-k", "k", (v) => v);
  bindRange("p-red", "out-red", "redundancy", (v) => v + "%");
  bindRange("p-loss", "out-loss", "loss", (v) => v + "%");
  bindRange("p-scan", "out-scan", "scan", (v) => v + " ms");
  bindRange("p-slots", "out-slots", "slots", (v) => v);
  $("template").addEventListener("change", (e) => { P.template = e.target.value; fileMode = false; fileData = null; $("p-k").disabled = false; if (L) resetSim(); });
  $("speed").addEventListener("change", (e) => { P.speed = Number(e.target.value); if (S && S.state === "running") schedule(); });
  $("btn-run").addEventListener("click", start);
  $("btn-step").addEventListener("click", () => {
    if (!S) return;
    if (S.state === "running") { S.state = "paused"; stopTimer(); $("btn-run").textContent = "▶ 继续"; }
    if (S.state === "done" || S.state === "failed") resetSim();
    tick();
  });
  $("btn-reset").addEventListener("click", () => { if (L) resetSim(); });
  $("file-input").addEventListener("change", (e) => {
    const f = e.target.files && e.target.files[0];
    if (!f) return;
    if (f.size > 8192) { $("file-meta").textContent = "文件过大（≤8 KB）"; return; }
    const r = new FileReader();
    r.onload = () => {
      fileData = u8(r.result); fileName = f.name; fileMode = true;
      $("p-k").disabled = true;
      $("file-meta").textContent = `${f.name} · ${f.size} B`;
      if (L) resetSim();
    };
    r.readAsArrayBuffer(f);
  });
  $("boot-retry").addEventListener("click", () => location.reload());
}

// Small read/write handle for the browser console and automated checks.
window.AirgapLab = {
  get state() { return S; },
  get params() { return P; },
  get cfg() { return CFG; },
  step: tick, start, reset: () => resetSim(),
};

wire();
boot();
