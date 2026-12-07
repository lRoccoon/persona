// Browser check of the split client catalog (docs/web/web.md "Internationalization"). Hold client-rest while
// allowing startup and early through. On the main conversation the first message must draw by the time rest
// starts. No cold load may show a catalog key in place of its text, including while rest is held.
//
// Needs the built page served by `vite preview` (it proxies /api like the dev server) against the fake hub, and Chrome
// (playwright-core drives the installed one, or PERSONA_CHROME). Use unused loopback ports:
//
//   PORT=<hub port> python3 scripts/mock/mock_hub.py &
//   (cd web && npm run build && PERSONA_HUB_URL=http://127.0.0.1:<hub port> npx vite preview --port <web port> --strictPort &)
//   node web/e2e/i18n-startup.mjs http://127.0.0.1:<web port> [--hold <ms>]
//   node web/e2e/i18n-startup.mjs --html-only  # check web/dist/index.html without a server or browser
//
// The runner starts and stops neither. Prints one line per language and page and a verdict; exits 1 on a failure.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { chromium } from "playwright-core";

// The startup catalogs are the ones index.html preloads. The browser check identifies early and rest by chunk name.
function startupCatalogs(html) {
  const head = /<head>([\s\S]*?)<\/head>/.exec(html)?.[1] ?? "";
  // Vite's minifier can unquote the catalog property and language keys.
  const catalogProperty = /\bcatalogs"?\s*:\s*\{([^}]*)\}/;
  const preload = [...head.matchAll(/<script>([\s\S]*?)<\/script>/g)]
    .find(([, script]) => catalogProperty.test(script));
  assert.ok(preload, "no startup preload script in index.html: serve the built page with vite preview");
  const base = /<base\s+href="[^"]+"[^>]*>/.exec(head);
  const stylesheet = head.search(/<link\b[^>]*\brel="stylesheet"/);
  const entry = head.search(/<script\b[^>]*\btype="module"/);
  assert.ok(
    base && head.slice(base.index + base[0].length).trimStart().startsWith(preload[0]) &&
    preload.index < stylesheet && preload.index < entry,
    "startup preload must immediately follow <base> and precede the stylesheet and entry module",
  );
  const catalogEntries = catalogProperty.exec(preload[1])[1];
  const catalogs = new Set(Array.from(catalogEntries.matchAll(/:\s*(["'`])([^"'`]+)\1/g), ([, , asset]) => asset));
  assert.ok(catalogs.size, "no startup catalogs in index.html");
  return catalogs;
}

const args = process.argv.slice(2);
if (args[0] === "--html-only") {
  startupCatalogs(readFileSync(new URL("../dist/index.html", import.meta.url), "utf8"));
  console.log("PASS: startup preload follows <base> and precedes the stylesheet and entry module");
  process.exit(0);
}
const base = new URL(args[0] ?? "http://invalid");
const holdAt = args.indexOf("--hold");
const HOLD_MS = holdAt >= 0 ? Number(args[holdAt + 1]) : 3000;
if (!["127.0.0.1", "localhost", "[::1]"].includes(base.hostname) || base.pathname !== "/" || !(HOLD_MS >= 0)) {
  console.error("usage: node web/e2e/i18n-startup.mjs <loopback web origin> [--hold <ms>] | --html-only");
  process.exit(2);
}
const LANGS = ["en", "zh-Hans", "ja"];
// The first screen, then lazy pages opened cold (one path segment: the build's files are relative to the page).
const PAGES = ["/", "/persona", "/agents", "/settings", "/machines", "/inbox", "/todos", "/health"];
const transcriptMessage = "[data-chat-content] :is([data-user-bubble], [data-answer])[data-items]";
const earlyAsset = /\/assets\/client-early-[^/]+\.js$/;
const restAsset = /\/assets\/client-rest-[^/]+\.js$/;

// Every client key, and each plural key's base: t() hands back the base when nothing answers it.
const locales = new URL("../src/i18n/locales/en/", import.meta.url);
const keys = new Set();
for (const file of readdirSync(locales).filter((n) => n.endsWith(".json") && !n.startsWith("_") && !n.startsWith("admin-"))) {
  for (const name of Object.keys(JSON.parse(readFileSync(new URL(file, locales), "utf8")))) {
    keys.add(`${file.slice(0, -5)}.${name}`);
    keys.add(`${file.slice(0, -5)}.${name.replace(/_(zero|one|two|few|many|other)$/, "")}`);
  }
}

startupCatalogs(await (await fetch(base)).text());

// Records every catalog key that ever shows, in text or in the attributes people read, from the first node on.
function watch({ keyList, message }) {
  const known = new Set(keyList);
  const seen = new Set();
  const attrs = ["title", "aria-label", "placeholder", "alt"];
  const scan = (text) => {
    for (const [word] of (text ?? "").matchAll(/[a-z0-9][a-z0-9-]*\.[A-Za-z0-9_]+/g)) if (known.has(word)) seen.add(word);
  };
  const walk = (node) => {
    if (node.nodeType === Node.TEXT_NODE) return scan(node.data);
    if (node.nodeType !== Node.ELEMENT_NODE) return;
    for (const a of attrs) scan(node.getAttribute(a));
    node.childNodes.forEach(walk);
  };
  new MutationObserver((records) => {
    for (const r of records) {
      if (r.type === "characterData") { scan(r.oldValue); scan(r.target.data); }
      else if (r.type === "attributes") { scan(r.oldValue); scan(r.target.getAttribute(r.attributeName)); }
      else r.addedNodes.forEach(walk);
    }
    scan(document.title);
    if (globalThis.__firstMessageAt === undefined && document.querySelector(message)?.getClientRects().length) {
      globalThis.__firstMessageAt = performance.now();
    }
  }).observe(document, { subtree: true, childList: true, characterData: true, characterDataOldValue: true, attributes: true, attributeOldValue: true, attributeFilter: attrs });
  globalThis.__bareKeys = () => {
    walk(document.documentElement);
    return [...seen];
  };
}

const chrome = process.env.PERSONA_CHROME;
const browser = await chromium.launch(chrome ? { executablePath: chrome, headless: true } : { channel: "chrome", headless: true });
let failed = 0;
try {
  for (const lang of LANGS) {
    for (const path of PAGES) {
      const context = await browser.newContext({ viewport: { width: 1280, height: 860 }, serviceWorkers: "block" });
      await context.addInitScript((lang) => {
        localStorage.setItem("persona.token", "mock");
        localStorage.setItem("persona.language", lang);
      }, lang);
      await context.addInitScript(watch, { keyList: [...keys], message: transcriptMessage });
      const page = await context.newPage();
      const main = path === "/" || path === "/persona";
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      let early = 0;
      page.on("request", (request) => {
        if (earlyAsset.test(new URL(request.url()).pathname)) early++;
      });
      if (main) {
        // Give an eager rest request a chance to race the first page of messages, even on a fast loopback run.
        await context.route(/\/api\/v1\/.*\/items\?turns=/, async (route) => {
          await new Promise((r) => setTimeout(r, 500));
          await route.continue();
        });
      }
      let held = 0;
      let drawnFirst;
      let restURL;
      await context.route(restAsset, async (route) => {
        held++;
        restURL = route.request().url();
        await new Promise((r) => setTimeout(r, HOLD_MS));
        drawnFirst = await page.locator(main ? transcriptMessage : "#root > *").first().isVisible().catch(() => false);
        await route.continue();
      });
      const started = Date.now();
      await page.goto(new URL(path, base).href, { waitUntil: "domcontentloaded" });
      await page.waitForFunction((pattern) => {
        const asset = new RegExp(pattern);
        return performance.getEntriesByType("resource").some((entry) => asset.test(new URL(entry.name).pathname));
      }, restAsset.source, { timeout: HOLD_MS + 30_000 });
      await page.waitForTimeout(1500);
      const bare = await page.evaluate(() => globalThis.__bareKeys());
      const text = await page.evaluate(() => document.getElementById("root")?.innerText.trim().length ?? 0);
      const startedAfterMessage = main && await page.evaluate((url) => {
        const restStart = performance.getEntriesByName(url, "resource")[0]?.startTime;
        return restStart >= globalThis.__firstMessageAt;
      }, restURL);
      const problems = [
        ...((await page.evaluate(() => document.documentElement.lang)) === lang ? [] : [`the page did not run in ${lang}`]),
        ...(early === 1 ? [] : [`the early catalog was fetched ${early} times`]),
        ...(held === 1 ? [] : [`the rest catalog was fetched ${held} times`]),
        ...(main && !drawnFirst ? ["the first message did not draw while rest was held"] : []),
        ...(main && !startedAfterMessage ? ["rest was requested before the first message drew"] : []),
        ...(text > 0 ? [] : ["the page drew nothing"]),
        ...bare.map((k) => `bare key ${k}`),
        ...errors.map((e) => `page error: ${e}`),
      ];
      failed += problems.length ? 1 : 0;
      console.log(`${problems.length ? "FAIL" : "ok  "} ${lang.padEnd(7)} ${path.padEnd(9)} ${Date.now() - started} ms, first screen before the rest: ${drawnFirst}${problems.length ? `\n     ${problems.join("\n     ")}` : ""}`);
      await context.close();
    }
  }
} finally {
  await browser.close();
}
console.log(failed ? `FAIL: ${failed} of ${LANGS.length * PAGES.length} loads` : `PASS: ${LANGS.length * PAGES.length} loads, rest held ${HOLD_MS} ms, no bare key`);
process.exit(failed ? 1 : 0);
