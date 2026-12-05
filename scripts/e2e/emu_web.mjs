#!/usr/bin/env node
// Headless Chrome: real web WASM chat <-> a running Android emulator on boardsrv.
// Prints WEB_SENT after the page posts MSG_WEB, then waits for MSG_EMU in the log.
// Env: BASE_URL, ROOM, KEY, NICK, MSG_WEB, MSG_EMU, CHROME_PATH, E2E_TIMEOUT_MS, STATUS_FILE
import { chromium } from "playwright-core";
import fs from "node:fs";

function env(name, fallback = "") {
  return (process.env[name] ?? fallback).trim();
}

const baseURL = env("BASE_URL", "http://127.0.0.1:17480");
const room = env("ROOM", "e2e");
const key = env("KEY", "e2e-boardsrv-key");
const nick = env("NICK", "webuser");
const msgWeb = env("MSG_WEB", `web-to-emu-${Date.now()}`);
const msgEmu = env("MSG_EMU", `emu-to-web-${Date.now()}`);
const timeoutMs = Number(env("E2E_TIMEOUT_MS", "180000"));
const statusFile = env("STATUS_FILE", "");

function say(line) {
  console.log(line);
  if (statusFile) fs.appendFileSync(statusFile, line + "\n");
}

const chromeCandidates = [
  env("CHROME_PATH"),
  env("CHROME_BIN"),
  "/usr/bin/google-chrome",
  "/usr/bin/google-chrome-stable",
  "/usr/bin/chromium-browser",
  "/usr/bin/chromium",
].filter(Boolean);

function findChrome() {
  for (const p of chromeCandidates) {
    if (fs.existsSync(p)) return p;
  }
  return undefined;
}

const chromePath = findChrome();
const browser = await chromium.launch({
  executablePath: chromePath,
  headless: true,
  args: ["--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu"],
});
const page = await browser.newPage();
page.setDefaultTimeout(timeoutMs);
page.on("console", (msg) => console.log("[browser]", msg.type(), msg.text()));
page.on("pageerror", (err) => console.log("[pageerror]", err.message));

try {
  const url = `${baseURL.replace(/\/$/, "")}/r/${encodeURIComponent(room)}?nick=${encodeURIComponent(nick)}#key=${encodeURIComponent(key)}`;
  say(`>> opening ${url} with ${chromePath || "playwright chrome"}`);
  await page.goto(url, { waitUntil: "domcontentloaded" });
  // The web UI auto-joins on load; nick comes from the query, key from the
  // fragment (never sent to the server).
  try {
    await page.waitForSelector("#panel-chat:not(.hidden)", { timeout: timeoutMs });
  } catch (e) {
    const status = await page.locator("#status").innerText().catch(() => "");
    throw new Error(`web chat failed to join: ${status || e.message}`);
  }
  say(">> web WASM chat joined");

  await page.fill("#draft", msgWeb);
  await page.click("#composer button[type=submit]");
  say(`WEB_SENT ${msgWeb}`);

  await page.waitForFunction((t) => (document.getElementById("log")?.innerText || "").includes(t), msgEmu, {
    timeout: timeoutMs,
  });
  say(`>> web received emulator message: ${msgEmu}`);

  // Chat and boards are visible side by side; no tab switch needed.
  await page.waitForSelector("#panel-boards:not(.hidden)");
  const start = Date.now();
  let boardCount = 0;
  let boardsHtml = "";
  while (Date.now() - start < timeoutMs) {
    boardsHtml = await page.locator("#boards").innerHTML();
    boardCount = await page.locator("#boards article.board").count();
    if (boardCount >= 2) break;
    await page.waitForTimeout(500);
  }
  if (boardCount < 2) {
    throw new Error(`expected >= 2 boards, got ${boardCount}\n${boardsHtml}`);
  }
  const meta = await page.locator("#meta").innerText();
  say(`>> boards visible: ${boardCount}  meta=${meta}`);
  say("PASS: emulator ↔ web WASM chat and board list");
} finally {
  await browser.close();
}
