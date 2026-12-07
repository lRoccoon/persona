// @vitest-environment jsdom
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { setToken } from "../lib/api";
import { readAssistantSnapshot } from "../lib/assistant-snapshot";
import { LABS_CATALOG } from "../lib/labs-catalog";
import { loadPages } from "../lib/lazy-page";
import { MANAGER_HEADER, setRosterDefault } from "../lib/manager-choice";
import { connect, getState, refreshAssistant, reset } from "../lib/store";
import type { AssistantInfo } from "../lib/types";
import { Settings } from "./Settings";
import { Sidebar } from "./Sidebar";
import { TAB_INFO } from "./settings/nav";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((media: string) => ({ media, matches: false, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

class Socket {
  static OPEN = 1;
  static client: Socket;
  readyState = 1;
  onmessage?: (ev: { data: string }) => void;
  constructor() { Socket.client = this; }
  send() {}
  close() { this.readyState = 3; }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

const manager = "assistant";
const happyView: AssistantInfo = {
  manager, machine_id: "example", conversations: [],
  todos_v2: false, tasks_kernel: false, integrations_v2: true, timeline_highlights: false, agents_highlights: false, settings_v2: false, labs_seen: [],
};
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const noop = () => {};
let view: AssistantInfo;
let fetchMock: ReturnType<typeof vi.fn<typeof fetch>>;
let put: (init: RequestInit) => Promise<Response>;
let root: Root;
let host: HTMLDivElement;

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
});

beforeEach(() => {
  localStorage.clear();
  setToken("example-browser");
  setRosterDefault(manager);
  history.replaceState(null, "", "/settings");
  view = { ...happyView };
  put = async () => json({ ...view, labs_seen: LABS_CATALOG });
  fetchMock = vi.fn<typeof fetch>(async (input, init = {}) => {
    const url = new URL(input instanceof Request ? input.url : input.toString(), location.origin);
    if (url.pathname === "/api/v1/assistant") return init.method === "PUT" ? put(init) : json(view);
    if (url.pathname === "/api/v1/model-config/purposes/translate") return json({ purpose: {}, providers: [] });
    return json({});
  });
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("WebSocket", Socket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
});

const render = () => act(async () => {
  await refreshAssistant();
  root.render(<><Sidebar route={{ name: "home" }} onSearch={noop} onNewAgent={noop} /><Suspense fallback={null}><Settings onToggleSidebar={noop} /></Suspense></>);
});
const head = () => host.querySelector<HTMLElement>("[data-sidebar-root] [data-assistant-switcher]")!;
/** Settings is a row of the sidebar head's assistant menu (with Scheduled tasks, Knowledge and Machines): neither the
 *  head nor that row carries a Labs dot, badge or spoken count. The menu's chunk loads on the first open. */
const expectNoSettingsIndicator = async () => {
  expect(host.querySelector('[data-sidebar-root] a[href="/settings"]')).toBeNull();
  expect(head().querySelector(".rounded-full.bg-accent")).toBeNull();
  await act(async () => head().click());
  await act(() => vi.dynamicImportSettled());
  const row = [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].find((r) => r.textContent?.startsWith(t("sidebar.nav_settings")));
  expect(row).toBeDefined();
  expect(row!.querySelector("[data-menu-badge]")).toBeNull();
  expect(row!.querySelector(".sr-only")).toBeNull();
  expect(row!.querySelector(".rounded-full.bg-accent")).toBeNull();
  await act(async () => head().click());
  expect(document.body.querySelector('[role="menu"]')).toBeNull();
};
const labs = () => host.querySelector<HTMLButtonElement>('[data-settings-nav-group="labs"] button')!;
const general = () => [...host.querySelectorAll<HTMLButtonElement>('nav button')].find((b) => b.textContent === TAB_INFO.general.label)!;
const newCards = () => [...host.querySelectorAll("[data-configuration]")]
  .filter((e) => [...e.querySelectorAll("[data-configuration-field] span")].some((label) => label.textContent === t("settings-labs.new_badge")))
  .map((e) => e.getAttribute("data-configuration"));
const writes = () => fetchMock.mock.calls.filter(([, init]) => init?.method === "PUT");
const previewSwitch = () => host.querySelector<HTMLButtonElement>('[data-configuration-field="settings_v2"] [role="switch"]');

describe("the Labs read receipt", () => {
  it("keeps the primary sidebar free of Labs dots, clears the Settings indicator before the hub replies, and preserves the new card badges until leaving", async () => {
    let commit!: (result: Response) => void;
    put = () => new Promise((resolve) => { commit = resolve; });
    await render();
    await expectNoSettingsIndicator();
    expect(labs().getAttribute("aria-label")).toBe(`${TAB_INFO.labs.label}, New Labs experiments`);

    await act(async () => labs().click());
    await vi.waitFor(() => expect(newCards()).toEqual(["assistant-todos-v2", "assistant-tasks-kernel", "assistant-timeline-highlights", "assistant-agents-highlights", "assistant-settings-v2", "terminal"]));
    await expectNoSettingsIndicator();
    expect(labs().getAttribute("aria-label")).toBeNull();
    expect(writes()).toHaveLength(1);
    const init = writes()[0][1]!;
    expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe(manager);
    expect(JSON.parse(String(init.body))).toEqual({ labs_seen: LABS_CATALOG });

    const assistant = getState().assistant;
    await act(async () => {
      view = { ...view, labs_seen: [...LABS_CATALOG] };
      commit(json(view));
    });
    expect(getState().assistant).toBe(assistant);
    expect(readAssistantSnapshot("")?.assistant.labs_seen).toEqual(LABS_CATALOG);
    expect(newCards()).toEqual(["assistant-todos-v2", "assistant-tasks-kernel", "assistant-timeline-highlights", "assistant-agents-highlights", "assistant-settings-v2", "terminal"]);
    await act(async () => general().click());
    await act(async () => labs().click());
    await vi.waitFor(() => expect(host.querySelector('[data-configuration="terminal"]')).not.toBeNull());
    expect(newCards()).toEqual([]);
    expect(writes()).toHaveLength(1);
  });

  it("merges WebSocket receipts by manager and keeps a stale GET or replay from bringing back the dot", async () => {
    await render();
    await expectNoSettingsIndicator();
    await act(async () => { connect(); });
    const assistant = getState().assistant;
    await act(async () => {
      Socket.client.push({ type: "assistant_labs_seen", manager: "other", labs_seen: LABS_CATALOG });
      Socket.client.push({ type: "assistant_labs_seen", labs_seen: ["terminal"] });
    });
    expect(getState().assistant).toBe(assistant);
    await expectNoSettingsIndicator();
    await act(async () => {
      Socket.client.push({ type: "assistant_labs_seen", labs_seen: LABS_CATALOG });
      Socket.client.push({ type: "assistant_labs_seen", labs_seen: ["terminal"] });
      await refreshAssistant();
    });
    await expectNoSettingsIndicator();
    expect(labs().getAttribute("aria-label")).toBeNull();
    expect(writes()).toHaveLength(0);
  });

  it("keeps older-hub receipts in browser storage across reload without making a server write", async () => {
    view = { manager, machine_id: "example", conversations: [] };
    await render();
    await expectNoSettingsIndicator();
    await act(async () => labs().click());
    await vi.waitFor(() => expect(newCards()).toEqual(["terminal"]));
    expect(previewSwitch()).toBeNull();
    await expectNoSettingsIndicator();
    expect(writes()).toHaveLength(0);
    await act(async () => root.unmount());
    reset();
    root = createRoot(host);
    history.replaceState(null, "", "/settings");
    await render();
    expect(labs().getAttribute("aria-label")).toBeNull();
    await act(async () => labs().click());
    await vi.waitFor(() => expect(host.querySelector('[data-configuration="terminal"]')).not.toBeNull());
    expect(newCards()).toEqual([]);
    expect(writes()).toHaveLength(0);
  });

  it("can retry a failed receipt by revisiting Labs", async () => {
    put = async () => json({ error: "Unavailable" }, 503);
    await render();
    await expectNoSettingsIndicator();
    await act(async () => labs().click());
    await vi.waitFor(() => expect(newCards()).toContain("terminal"));
    await expectNoSettingsIndicator();
    expect(writes()).toHaveLength(1);
    put = async () => json({ ...view, labs_seen: LABS_CATALOG });
    await act(async () => general().click());
    await act(async () => labs().click());
    await vi.waitFor(() => expect(writes()).toHaveLength(2));
    await expectNoSettingsIndicator();
  });
});

it("opts out of default-on Settings v2 and restores it with Reset from the Labs deep link", async () => {
  history.replaceState(null, "", "/settings?tab=labs");
  view = { ...view, settings_v2: true, labs_seen: [...LABS_CATALOG] };
  put = async (init) => {
    expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe(manager);
    const { settings_v2 } = JSON.parse(String(init.body));
    view = { ...view, settings_v2 };
    return json(view);
  };
  await render();
  await vi.waitFor(() => expect(previewSwitch()?.getAttribute("aria-checked")).toBe("true"));
  const v2Labs = () => host.querySelector('[data-settings-v2-page="labs"]');
  const resetPreview = () => [...host.querySelectorAll<HTMLButtonElement>('[data-configuration-field="settings_v2"] button')]
    .find((button) => button.textContent === t("settings-configuration.reset"));
  expect(v2Labs()).not.toBeNull();
  expect(resetPreview()).toBeUndefined();

  await act(async () => previewSwitch()!.click());
  await vi.waitFor(() => expect(previewSwitch()?.getAttribute("aria-checked")).toBe("false"));
  expect(getState().assistant?.settings_v2).toBe(false);
  expect(v2Labs()).toBeNull();
  expect(location.search).toBe("?tab=labs");

  await act(async () => resetPreview()!.click());
  await vi.waitFor(() => expect(previewSwitch()?.getAttribute("aria-checked")).toBe("true"));
  expect(getState().assistant?.settings_v2).toBe(true);
  expect(v2Labs()).not.toBeNull();
  expect(location.search).toBe("?tab=labs");
  expect(writes().map(([, init]) => JSON.parse(String(init?.body)))).toEqual([{ settings_v2: false }, { settings_v2: true }]);
});
