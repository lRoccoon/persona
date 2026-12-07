// Cold-load check for the built web shell. Run from the repository root with unused loopback ports:
//
//   PORT=8081 python3 scripts/mock/mock_hub.py
//   cd web && npm run build && PERSONA_HUB_URL=http://127.0.0.1:8081 npx vite preview --port 4173 --strictPort
//   node web/e2e/early-assistant-startup.mjs http://127.0.0.1:4173
//
// Run the commands in separate shells. The runner uses installed Chrome (or PERSONA_CHROME).
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

const origin = new URL(process.argv[2] ?? "http://127.0.0.1:4173");
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(origin.hostname) && origin.pathname === "/",
  "Pass the loopback origin of vite preview");

// Preview can proxy /api to the mock hub but cannot rewrite <base>. Model the production proxy stripping its
// prefix and passing X-Forwarded-Prefix, then apply the same HTML replacement as the hub's withBase.
async function serveUnderPrefix(context, prefix, isTearingDown) {
  await context.route((url) => url.origin === origin.origin && url.pathname.startsWith(prefix + "/"), async (route) => {
    const request = route.request();
    try {
      const url = new URL(request.url());
      url.pathname = url.pathname.slice(prefix.length);
      const response = await route.fetch({
        url: url.href,
        headers: { ...await request.allHeaders(), "x-forwarded-prefix": prefix, "accept-encoding": "identity" },
      });
      if (!request.isNavigationRequest()) {
        await route.fulfill({ response });
        return;
      }
      const html = await response.text();
      const baseTag = '<base href="/" />';
      assert.ok(html.includes(baseTag), "Preview did not serve the built web shell");
      const headers = response.headers();
      delete headers["content-length"];
      await route.fulfill({ response, headers, body: html.replace(baseTag, `<base href="${prefix}/" />`) });
    } catch (error) {
      if (isTearingDown()) {
        const teardownError = /Route is already handled|Target page, context or browser has been closed|Request context disposed|[Rr]esponse has been disposed/;
        if (error instanceof Error && teardownError.test(error.message)) return;
        // Playwright suppresses handler rejections after unrouting, so keep unexpected errors visible and fatal.
        console.error(error);
        process.exitCode = 1;
      }
      throw error;
    }
  });
}

async function check(browser, prefix) {
  const context = await browser.newContext({ serviceWorkers: "block" });
  const assistantPath = `${prefix}/api/v1/assistant`;
  let tearingDown = false;
  try {
    await context.addInitScript((expectedAssistantPath) => {
      localStorage.setItem("persona.token", "mock");
      localStorage.setItem("persona.language", "en");
      // The classic inline script runs during parsing. The entry module runs after parsing and has no currentScript.
      const originalFetch = window.fetch;
      window.fetch = function (...args) {
        const [input, init] = args;
        const request = input instanceof Request ? input : undefined;
        const method = init?.method ?? request?.method ?? "GET";
        const target = request?.url ?? input;
        if (String(method).toUpperCase() === "GET" && URL.canParse(target, document.baseURI)) {
          const url = new URL(target, document.baseURI);
          if (url.origin === location.origin && url.pathname === expectedAssistantPath && !url.search) {
            const script = document.currentScript;
            window.__startupAssistantSource = {
              readyState: document.readyState,
              inlineScript: script !== null && !script.hasAttribute("src"),
            };
          }
        }
        return Reflect.apply(originalFetch, this, args);
      };
    }, assistantPath);
    // Leave the socket open without a server hello. The store deliberately refreshes /assistant after hello.
    await context.routeWebSocket((url) => url.pathname.endsWith("/api/v1/ws"), () => {});
    const page = await context.newPage();
    if (prefix) await serveUnderPrefix(context, prefix, () => tearingDown);
    const reads = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname.endsWith("/api/v1/assistant") && !url.search) reads.push(url.pathname);
    });
    const path = prefix + "/";
    await page.goto(new URL(path, origin).href, { waitUntil: "domcontentloaded" });
    await page.locator("[data-chat-content] :is([data-user-bubble], [data-answer])[data-items]").first()
      .waitFor({ state: "visible", timeout: 30_000 });
    assert.deepEqual(reads, [assistantPath], `${path} must make one startup assistant request`);
    const source = await page.evaluate(() => window.__startupAssistantSource);
    assert.deepEqual(source, { readyState: "loading", inlineScript: true },
      `${path} assistant must start from an inline script during document parsing`);
    console.log(`PASS ${path} assistant started from an inline script during document parsing`);
  } finally {
    tearingDown = true;
    if (!context.isClosed()) {
      await context.unrouteAll({ behavior: "ignoreErrors" });
      await context.close();
    }
  }
}

const chrome = process.env.PERSONA_CHROME;
const browser = await chromium.launch(chrome ? { executablePath: chrome, headless: true } : { channel: "chrome", headless: true });
try {
  await check(browser, "");
  await check(browser, "/example/hub");
} finally {
  await browser.close();
}
