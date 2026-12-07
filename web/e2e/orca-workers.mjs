// Orca's workers in their coordinator's chat (#4575, #25242, docs/integrations/orca.md "Mapping"): the
// node lists each worker as a subagent of the session that dispatched it (the one waiting for the user names it as its
// asking parent meanwhile), so the hub folds the workers into the coordinator's chat as child cards: no worker is a row
// of its own, and a finished worker whose coordinator is gone (an orphan subagent) is no row either. --before checks
// the list as a node before #25242 sent it: the workers side sessions of their coordinator, whose header has a "Side
// sessions" button listing them, and the orphan an Unread row of its own. Checked against the fake hub, with
// screenshots on a wide window and a phone, light and dark.
//
//   MOCK_ORCA_WORKERS=1 MOCK_MANAGERS=0 PORT=18796 python3 scripts/mock/mock_hub.py &      (MOCK_ORCA_WORKERS=before: --before)
//   (cd web && PERSONA_HUB_URL=http://127.0.0.1:18796 npx vite --port 5196 --strictPort &)
//   node web/e2e/orca-workers.mjs http://127.0.0.1:5196 <artifact directory> [--before] [--channel chrome | --executable <chromium>]
//
// Without --channel or --executable it drives Playwright's own Chromium. Prints one line per check and a verdict; exits 1 on a failed
// check and 2 on its three-minute timeout.
import { mkdirSync } from "node:fs";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => {
  const i = args.indexOf(name);
  return i >= 0 ? args[i + 1] : fallback;
};
const base = (args[0] ?? "").replace(/\/$/, "");
const out = args[1];
const before = args.includes("--before");
const channel = flag("--channel", undefined);
const executablePath = flag("--executable", undefined);
if (!base || !out || out.startsWith("--")) {
  console.error("usage: node web/e2e/orca-workers.mjs <web URL> <artifact directory> [--before] [--channel chrome | --executable <chromium>]");
  process.exit(2);
}
mkdirSync(out, { recursive: true });
const watchdog = setTimeout(() => { console.log("VERDICT TIMEOUT orca workers"); process.exit(2); }, 180_000);

const MID = "macbook";
const COORDINATOR = "c4575000-0000-4000-8000-000000000001";
const WORKERS = ["c4575000-0000-4000-8000-000000000002", "c4575000-0000-4000-8000-000000000003", "c4575000-0000-4000-8000-000000000004"];
const ORPHAN = "c4575000-0000-4000-8000-000000000005";
const failures = [];
const check = (ok, what, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${what}${detail ? `: ${detail}` : ""}`);
  if (!ok) failures.push(what);
};
const hubGet = async (path) => (await fetch(`${base}/api/v1${path}`, { headers: { Authorization: "Bearer mock" }, signal: AbortSignal.timeout(10_000) })).json();

// What the hub lists: the coordinator's rollup counts its three workers as children (before: as sides), and the orphan
// is a subagent with no parent (before: a plain row).
const rows = (await hubGet("/sessions")).sessions ?? [];
const coordinator = rows.find((s) => s.session_id === COORDINATOR);
const workers = rows.filter((s) => WORKERS.includes(s.session_id));
const orphan = rows.find((s) => s.session_id === ORPHAN);
check(Boolean(coordinator) && workers.length === 3 && Boolean(orphan), "the fake hub lists the coordinator, its three workers and the orphan (MOCK_ORCA_WORKERS)");
const c = coordinator?.children ?? {};
if (before) {
  check(workers.every((s) => s.folded_as === "side" && s.folded_under === COORDINATOR), "every worker folds into the coordinator as a side",
    workers.map((s) => `${s.folded_as}/${s.folded_under === COORDINATOR}`).join(" "));
  check(c.sides === 3 && c.sides_needs_you === 1 && c.sides_working === 1, "the coordinator's rollup counts them as sides", JSON.stringify(c));
  check(!orphan?.is_subagent && orphan?.state === "unread", "the orphan is an Unread row of its own");
} else {
  check(workers.every((s) => !s.folded_as && !s.parent_agent_id && s.folded_under === COORDINATOR), "every worker folds into the coordinator as a child",
    workers.map((s) => `${s.folded_as ?? "-"}/${s.folded_under === COORDINATOR}`).join(" "));
  check(c.total === 3 && c.needs_you === 1 && c.working === 1 && !c.sides, "the coordinator's rollup counts them as children", JSON.stringify(c));
  check(orphan?.is_subagent === true && !orphan?.parent_session_id && !orphan?.folded_under, "the orphan is a subagent with no parent");
}

const browser = await chromium.launch({ headless: true, ...(channel ? { channel } : {}), ...(executablePath ? { executablePath } : {}) });
try {
  for (const { name, theme, viewport, touch } of [
    { name: "wide-light", theme: "light", viewport: { width: 1280, height: 860 } },
    { name: "wide-dark", theme: "dark", viewport: { width: 1280, height: 860 } },
    { name: "phone-light", theme: "light", viewport: { width: 390, height: 844 }, touch: true },
    { name: "phone-dark", theme: "dark", viewport: { width: 390, height: 844 }, touch: true },
  ]) {
    const ctx = await browser.newContext({ viewport, deviceScaleFactor: 2, locale: "en-US", colorScheme: theme, hasTouch: Boolean(touch), isMobile: Boolean(touch) });
    const page = await ctx.newPage();
    const errors = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    await page.goto(`${base}/?token=mock`);
    await page.waitForFunction(() => localStorage.getItem("persona.token"), null, { timeout: 15_000 });
    await page.evaluate((theme) => {
      localStorage.setItem("persona.theme", theme);
      localStorage.setItem("persona.language", "en");
    }, theme);
    // the list: on the phone the Agents page, on a computer the sidebar beside the coordinator's page
    await page.goto(touch ? `${base}/agents` : `${base}/s/${MID}/${COORDINATOR}`);
    const row = (sid) => page.locator(`a[href$="/${sid}"]`);
    await row(COORDINATOR).first().waitFor({ timeout: 20_000 });
    await page.waitForTimeout(1500);
    const shown = [];
    for (const sid of WORKERS) if (await row(sid).count()) shown.push(sid);
    check(shown.length === 0, `${name}: no worker is a row of its own`, shown.join(" "));
    const orphanRow = (await row(ORPHAN).count()) > 0;
    if (before) check(orphanRow, `${name}: the orphan is a row of its own`);
    else check(!orphanRow, `${name}: the orphan is no row`);
    await row(COORDINATOR).first().scrollIntoViewIfNeeded();
    await page.screenshot({ path: `${out}/${before ? "before" : "after"}-${name}-list.png` });

    if (touch) {
      await row(COORDINATOR).first().click();
      await page.waitForURL(`**/${COORDINATOR}`);
      await page.waitForTimeout(1500);
    }
    const button = page.locator("main header [data-side-sessions]");
    if (!before) {
      check((await button.count()) === 0, `${name}: the coordinator has no Side sessions button`);
      // the cards are in the turn that dispatched them ("N jobs the agent started"), folded into its work summary
      const cards = page.locator("main [data-child-card]");
      if (!(await cards.count())) await page.locator("main").getByText(/^Worked for/).first().click().catch(() => {});
      await cards.nth(2).waitFor({ timeout: 10_000 }).catch(() => {});
      const titles = await cards.allTextContents();
      check(titles.length === 3 && ["Checkout form validation", "Payment retries", "Document the retry rules"].every((t) => titles.some((x) => x.includes(t))),
        `${name}: the coordinator's chat has a card for each worker`, titles.map((x) => x.slice(0, 40)).join(" | "));
      await cards.first().scrollIntoViewIfNeeded().catch(() => {});
      await page.waitForTimeout(500);
      await page.screenshot({ path: `${out}/after-${name}-chat.png` });
    } else {
      check((await button.getAttribute("data-side-sessions")) === "3", `${name}: the coordinator's header has Side sessions (3)`);
      await button.click();
      const panel = page.locator('aside[aria-label="Side sessions"]');
      await panel.waitFor({ timeout: 10_000 });
      const pills = panel.getByRole("tab");
      await pills.nth(2).waitFor({ timeout: 10_000 }).catch(() => {});
      const titles = await pills.allTextContents();
      check(titles.length === 3 && ["Checkout form validation", "Payment retries", "Document the retry rules"].every((t) => titles.some((x) => x.includes(t))),
        `${name}: the panel lists the three workers`, titles.join(" | "));
      check(((await pills.nth(0).getAttribute("aria-label")) ?? "").includes("Needs you"), `${name}: the waiting worker comes first`);
      await page.waitForTimeout(500);
      await page.screenshot({ path: `${out}/before-${name}-panel.png` });
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    check(overflow <= 1, `${name}: no sideways scroll`, `${overflow}px`);
    check(errors.length === 0, `${name}: no page errors`, errors.join("; "));
    await ctx.close();
  }
} finally {
  await browser.close();
  clearTimeout(watchdog);
}
console.log(failures.length ? `VERDICT FAIL orca workers (${failures.length})` : "VERDICT PASS orca workers");
process.exit(failures.length ? 1 : 0);
