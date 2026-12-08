#!/usr/bin/env node
// Headless Chrome e2e: real web WASM chat <-> a running CLI client on boardsrv.
// Env: BASE_URL, ROOM, KEY, NICK, CLI_IN, CLI_OUT, MSG_WEB, MSG_CLI, CHROME_PATH
import { chromium } from "playwright-core";
import fs from "node:fs";
import path from "node:path";

function env(name, fallback = "") {
  return (process.env[name] ?? fallback).trim();
}

const baseURL = env("BASE_URL", "http://127.0.0.1:17480");
const room = env("ROOM", "e2e");
const key = env("KEY", "e2e-key");
const nick = env("NICK", "webuser");
const cliIn = env("CLI_IN");
const cliOut = env("CLI_OUT");
const msgWeb = env("MSG_WEB", `web-to-cli-${Date.now()}`);
const msgCli = env("MSG_CLI", `cli-to-web-${Date.now()}`);
const timeoutMs = Number(env("E2E_TIMEOUT_MS", "60000"));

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

async function waitFileContains(file, needle, ms) {
  const start = Date.now();
  while (Date.now() - start < ms) {
    if (fs.existsSync(file)) {
      const t = fs.readFileSync(file, "utf8");
      if (t.includes(needle)) return t;
    }
    await new Promise((r) => setTimeout(r, 200));
  }
  const t = fs.existsSync(file) ? fs.readFileSync(file, "utf8") : "";
  throw new Error(`timeout waiting for ${JSON.stringify(needle)} in ${file}\n--- log ---\n${t}`);
}

function writeCli(line) {
  if (!cliIn) throw new Error("CLI_IN is required");
  fs.appendFileSync(cliIn, line + "\n");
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
  console.log(`>> opening ${url} with ${chromePath || "playwright chrome"}`);
  await page.goto(url, { waitUntil: "domcontentloaded" });
  // The web UI auto-joins on load; nick comes from the query, key from the
  // fragment (never sent to the server).

  try {
    await page.waitForSelector("#panel-chat:not(.hidden)", { timeout: timeoutMs });
  } catch (e) {
    const status = await page.locator("#status").innerText().catch(() => "");
    throw new Error(`web chat failed to join: ${status || e.message}`);
  }
  console.log(">> web WASM chat joined");

  // Web -> CLI
  await page.fill("#draft", msgWeb);
  await page.click("#composer button[type=submit]");
  if (cliOut) {
    await waitFileContains(cliOut, msgWeb, timeoutMs);
    console.log(`>> CLI received web message: ${msgWeb}`);
  } else {
    // still confirm it appears in the web log (own echo)
    await page.waitForFunction((t) => (document.getElementById("log")?.innerText || "").includes(t), msgWeb);
    console.log(">> web log shows own message (no CLI_OUT to confirm peer)");
  }

  // CLI -> Web
  if (cliIn) {
    writeCli(msgCli);
    await page.waitForFunction((t) => (document.getElementById("log")?.innerText || "").includes(t), msgCli, {
      timeout: timeoutMs,
    });
    console.log(`>> web received CLI message: ${msgCli}`);
  }

  // Boards tab should list at least two writers (cli + web) once they publish frames.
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
  console.log(`>> boards visible: ${boardCount}  meta=${meta}`);

  // Web -> CLI file (small payload through the encrypted engine).
  const fileName = env("MSG_FILE", `web-file-${Date.now()}.txt`);
  const fileBody = env("MSG_FILE_BODY", `wifichat-web-file-${Date.now()}`);
  await page.evaluate(({ name, body }) => {
    const input = document.getElementById("file");
    const dt = new DataTransfer();
    dt.items.add(new File([body], name, { type: "text/plain" }));
    input.files = dt.files;
    input.dispatchEvent(new Event("change", { bubbles: true }));
  }, { name: fileName, body: fileBody });
  if (cliOut) {
    await waitFileContains(cliOut, fileName, timeoutMs);
    console.log(`>> CLI received web file: ${fileName}`);
  } else {
    await page.waitForFunction((n) => (document.getElementById("log")?.innerText || "").includes(n), fileName, {
      timeout: timeoutMs,
    });
    console.log(">> web log shows own file send (no CLI_OUT)");
  }

  console.log("PASS: CLI ↔ web WASM chat, board list, and web file send");
} finally {
  await browser.close();
}
