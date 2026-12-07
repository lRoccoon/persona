// @vitest-environment jsdom
// Overview and Inbox badges say what they count in their tooltip and to a screen reader in every shipped language.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import type { Route } from "../lib/router";
import type { InboxItem } from "../lib/inbox";
import type { Session } from "../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const at = "2026-01-01T00:00:00Z";
const agent: Session = { machine_id: "mac", session_id: "waiting", title: "Waiting agent", cwd: "/work", status: "idle", state: "needs_you", updated_at: at };
const inboxItem: InboxItem = { id: "unread", source: "mail", account: "example", account_name: "Example mail", kind: "mail", title: "Unread example", preview: "Synthetic", tier: "action", read: false, count: 1, updated_at: at };
let host: HTMLDivElement;
let root: Root;
let sidebar: typeof import("./Sidebar");
let gate: typeof import("../lib/first-screen-gate");
let inboxStore: typeof import("../lib/inbox");
let store: typeof import("../lib/store");
let managerChoice: typeof import("../lib/manager-choice");
let managers: typeof import("../lib/managers");
let i18n: typeof import("../i18n");
let inboxPaths: string[];
let inboxItems: InboxItem[];
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const link = (path: string) => host.querySelector<HTMLAnchorElement>(`a[href="${path}"]`)!;
const attentionRead = "/api/v1/inbox?sources=all&folded=omit&since=0";
const renderSidebar = (route: Route) => root.render(<sidebar.Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />);
async function openColdApp(path: string) {
  history.replaceState(null, "", path);
  const { setToken } = await import("../lib/api");
  setToken("jd_example_first");
  store.getState().loaded = false; // the assistant and its first messages are still on the way
  vi.spyOn(store, "connect").mockImplementation(() => {});
  const { App } = await import("../App");
  await act(async () => root.render(<App />));
}

function DrawerPages() {
  const { pages } = sidebar.useNavPages();
  return <sidebar.NavGrid pages={pages} activeKey="home" go={() => () => {}} />;
}

beforeEach(async () => {
  vi.resetModules();
  await import("../i18n/test-setup");
  i18n = await import("../i18n");
  gate = await import("../lib/first-screen-gate");
  store = await import("../lib/store");
  inboxStore = await import("../lib/inbox");
  managers = await import("../lib/managers");
  managerChoice = await import("../lib/manager-choice");
  sidebar = await import("./Sidebar");
  localStorage.clear();
  inboxPaths = [];
  inboxItems = [inboxItem];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    const inbox = url.pathname.endsWith("/inbox");
    if (inbox) inboxPaths.push(url.pathname + url.search);
    const body = inbox ? { items: inboxItems, cursor: "first" } : {};
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  Object.assign(store.getState(), { sessions: { mac: [agent] }, sessionSummaries: [], interactions: [], features: [], loaded: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  inboxStore.resetInboxForTests();
  store.reset();
  managers.resetRoster();
  managerChoice.resetManagerChoice();
  gate.openFirstScreenGate();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  localStorage.clear();
  history.replaceState(null, "", "/");
});

describe("sidebar count explanations", () => {
  it.each([
    { lang: "en", page: "Overview", said: "1 agent needs you" },
    { lang: "zh-Hans", page: "总览", said: "有 1 个 Agent 需要你处理" },
    { lang: "ja", page: "概要", said: "あなたの対応が必要なエージェント 1件" },
  ] as const)("explains Overview and Inbox in $lang", async ({ lang, page, said }) => {
    const { initI18n, t } = i18n;
    await initI18n(lang);
    expect(t("sidebar.home_badge_title", { count: 1 })).toBe(said);
    act(() => renderSidebar({ name: "home" }));
    await flush();

    // the page list's row: the count at its end in the attention tone (the digit hidden from a screen reader), its words
    // in the tooltip and, unseen, after the page's name, so the row is spoken as the name and what the count means
    const badge = (a: HTMLAnchorElement) => [...a.querySelectorAll("span[aria-hidden]")].find((el) => el.textContent === "1" && el.childElementCount === 0)?.parentElement;
    const home = link("/overview");
    expect(home.title).toBe(said);
    expect(home.querySelector(".sr-only")?.textContent).toBe(said);
    expect(home.textContent).toBe(`${page}1${said}`);
    expect(badge(home)?.className).toContain("text-status-needs-ink");

    const inboxSaid = t("sidebar.inbox_badge_title", { count: 1 });
    const verificationEntry = { en: "task acceptance is in the main conversation’s Pending acceptance (To verify) filter", "zh-Hans": "任务验收请到主对话的「待验收」中查看", ja: "タスクの確認はメイン会話の「確認待ち」へ" };
    expect(inboxSaid).toContain(verificationEntry[lang]);
    expect(inboxSaid).not.toContain(page);
    const inbox = link("/inbox");
    expect(inbox.title).toBe(inboxSaid);
    expect(inbox.querySelector(".sr-only")?.textContent).toBe(inboxSaid);
    expect(inbox.textContent).toBe(`${t("sidebar.nav_inbox")}1${inboxSaid}`);
    expect(badge(inbox)?.className).toContain("text-status-needs-ink");

    act(() => root.render(<sidebar.SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(link("/overview").getAttribute("aria-label")).toBe(`${page} ${said}`);
    expect(link("/inbox").getAttribute("aria-label")).toBe(`${t("sidebar.nav_inbox")} ${inboxSaid}`);

    act(() => root.render(<DrawerPages />));
    await flush();
    expect(link("/overview").getAttribute("aria-label")).toBe(`${page} ${said}`);
  });
});

describe("the Inbox baseline and badge on first paint", () => {
  it.each(["/", "/persona"])("waits on %s and reads once after the first messages", async (path) => {
    await openColdApp(path);
    expect(inboxPaths).toEqual([]);
    expect(link("/inbox").textContent).toBe(i18n.t("sidebar.nav_inbox"));

    await act(async () => gate.openFirstScreenGate());
    expect(inboxPaths).toEqual([attentionRead]);
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 1 }));
  });

  it("requests the full list when navigating to the lazy Inbox page before the gate opens", async () => {
    await openColdApp("/");
    expect(inboxPaths).toEqual([]);
    act(() => link("/inbox").click());
    expect(location.pathname).toBe("/inbox");
    const fullRead = "/api/v1/inbox?sources=all&since=0";
    expect(inboxPaths).toEqual([fullRead]);
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(inboxPaths).toEqual([fullRead]);
  });

  it("folds pushes, refresh hints, and a non-resumed hello into the baseline", async () => {
    const subscribed = vi.spyOn(store, "onHubEvent");
    const route = { name: "persona" } as const;
    gate.openFirstScreenGateForRoute(route);
    await act(async () => renderSidebar(route));
    const emit = (type: string) => {
      const listeners = subscribed.mock.calls.filter(([event]) => event === type);
      expect(listeners.length).toBeGreaterThan(0);
      listeners.forEach(([, listen]) => listen({}));
    };
    await act(async () => { emit("inbox"); emit("hello"); void inboxStore.reloadInbox(); });
    expect(inboxPaths).toEqual([]);
    await act(async () => gate.openFirstScreenGate());
    expect(inboxPaths).toEqual([attentionRead]);
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 1 }));
    await act(async () => emit("inbox"));
    await act(async () => emit("hello"));
    expect(inboxPaths.slice(1)).toEqual(Array(2).fill("/api/v1/inbox?sources=all&folded=omit&since=first"));
  });

  it("reads at mount on another route", async () => {
    const route = { name: "home" } as const;
    gate.openFirstScreenGateForRoute(route);
    act(() => renderSidebar(route));
    expect(inboxPaths).toEqual([attentionRead]);
    await flush();
  });

  it("scopes the badge from an already loaded list while the first read waits", async () => {
    const home = { id: "home", name: "Home", online: true };
    const work = { id: "work", name: "Work", online: true };
    managers.setRoster({ default: home.id, managers: [home] });
    inboxItems.push({ ...inboxItem, id: "legacy", manager: "legacy-home" }, { ...inboxItem, id: "work", manager: work.id });
    await inboxStore.reloadInbox();
    inboxPaths = [];
    const route = { name: "persona" } as const;
    gate.openFirstScreenGateForRoute(route);
    await act(async () => renderSidebar(route));
    const badgeTitle = (count: number) => i18n.t("sidebar.inbox_badge_title", { count });
    expect(link("/inbox").title).toBe(badgeTitle(3));

    act(() => managers.setRoster({ default: home.id, managers: [home, work] }));
    expect(link("/inbox").title).toBe(badgeTitle(2));
    act(() => managerChoice.chooseManager(work.id));
    expect(link("/inbox").title).toBe(badgeTitle(1));
    expect(inboxPaths).toEqual([]);
  });
});
