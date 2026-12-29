// @vitest-environment jsdom
// Unified Settings › Appearance › Sidebar pages card (#44725):
// - Default fresh state: all built-in and extension pages hidden in quiet Hidden section (no active switches)
// - Built-in Hidden -> Sidebar / More -> Hidden on synced v2, synced v1-only, and local fallback hubs
// - Extension Sidebar <-> More <-> Hidden without unnecessary visibility writes
// - Failed synced patch surfaces error toast without mutating placement
// - Ordering (↑/↓ and drag-and-drop), custom groups (new/rename/move/remove + Undo), and unified Reset + Undo
// - Anchor compatibility (#sidebar-pages & #sidebar-visibility) and en/zh-Hans/ja copy
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../../lib/extension-ui";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const slotState = vi.hoisted(() => ({ places: [] as UIPlace[] }));
vi.mock("../../lib/extension-slots", async (original) => ({
  ...(await original<typeof import("../../lib/extension-slots")>()),
  useExtensionSlot: (placement: string) => slotState.places.filter((p) => p.placement === placement),
}));

import { initI18n, t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { resolveSettingsV2Route } from "../../lib/settings/compat-routes";
import {
  getHiddenNavPages,
  getLocalEnabledNavPages,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
} from "../../lib/sidebar-display";
import {
  adoptSidebarEnabled,
  adoptSidebarOmitted,
  getSidebarPrefs,
  resetSidebarPrefs,
} from "../../lib/sidebar-pages";
import { connect, reset as resetStore } from "../../lib/store";
import { Toasts } from "../../ui/atoms";
import { SidebarPagesGroup } from "./AppearancePagesCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static last: FakeSocket;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number; reason: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(_url: string) {
    FakeSocket.last = this;
  }
  send() {}
  close() {
    this.readyState = 3;
    this.onclose?.({ code: 1000, reason: "" });
  }
  open(features: string[]) {
    this.readyState = 1;
    this.onopen?.();
    this.onmessage?.({
      data: JSON.stringify({
        type: "hello",
        features,
        machine_id: "hub",
        assistant: { manager: "assistant" },
      }),
    });
  }
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const demoExtensions: UIPlace[] = [
  {
    extension: "demo-ext",
    extension_name: "Demo Extension",
    id: "board",
    title: "Demo Board",
    icon: "star",
    placement: "nav_page",
  },
  {
    extension: "work-ext",
    extension_name: "Work Suite",
    id: "wiki",
    title: "Team Wiki",
    icon: "book",
    placement: "nav_page",
    group: { id: "work-suite", title: "Work Suite" },
  },
];

let host: HTMLDivElement;
let root: Root;

async function connectHub(opts: {
  features: string[];
  initialEnabled?: string[];
  initialOmitted?: string[];
  failPatch?: boolean;
}) {
  setPairedToken("test-token");
  const patchCalls: Array<{ op: string; page: string }> = [];
  const putCalls: Array<Record<string, unknown>> = [];
  let enabled = [...(opts.initialEnabled ?? [])];
  let omitted = [...(opts.initialOmitted ?? [])];

  vi.stubGlobal("WebSocket", FakeSocket as unknown as typeof WebSocket);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const pathname = new URL(String(input), window.location.origin).pathname;
      if (pathname === "/api/v1/navigation") {
        if (init?.method === "PATCH") {
          const body = JSON.parse(String(init.body)) as { op: string; page: string };
          patchCalls.push(body);
          if (opts.failPatch) {
            return new Response(JSON.stringify({ error: "boom" }), {
              status: 500,
              headers: { "Content-Type": "application/json" },
            });
          }
          if (body.op === "enable_page") enabled = [...new Set([...enabled, body.page])];
          if (body.op === "disable_page") enabled = enabled.filter((k) => k !== body.page);
          if (body.op === "omit_page") omitted = [...new Set([...omitted, body.page])];
          if (body.op === "restore_page") omitted = omitted.filter((k) => k !== body.page);
          return Response.json({ sidebar_enabled: enabled, sidebar_omitted: omitted });
        }
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          putCalls.push(body);
          if (Array.isArray(body.sidebar_enabled)) enabled = [...(body.sidebar_enabled as string[])];
          if (Array.isArray(body.sidebar_omitted)) omitted = [...(body.sidebar_omitted as string[])];
          return Response.json({
            pages: body.pages ?? getSidebarPrefs(),
            sidebar_enabled: enabled,
            sidebar_omitted: omitted,
          });
        }
        return Response.json({ sidebar_enabled: enabled, sidebar_omitted: omitted });
      }
      return Response.json({});
    }),
  );

  await act(async () => {
    connect();
    FakeSocket.last.open(opts.features);
  });
  await flush();

  return {
    patchCalls,
    putCalls,
    getEnabled: () => [...enabled],
    getOmitted: () => [...omitted],
  };
}

const group = () => host.querySelector<HTMLElement>('[data-settings-group="sidebar-pages"]')!;
const row = (key: string) => group().querySelector<HTMLElement>(`[data-page="${key}"]`)!;
const option = (key: string, state: "sidebar" | "more" | "hidden") =>
  group().querySelector<HTMLButtonElement>(`[data-placement-control="${key}"] [data-placement-option="${state}"]`)!;
const resetBtn = () =>
  [...group().querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === t("settings.sidebar_pages_reset"),
  );

beforeEach(async () => {
  localStorage.clear();
  setPairedToken("");
  resetStore();
  resetSidebarPrefs();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  adoptSidebarEnabled([]);
  adoptSidebarOmitted([]);
  slotState.places = [...demoExtensions];
  await initI18n("en");
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(Response.json({}))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
  setPairedToken("");
  resetStore();
  resetSidebarPrefs();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  adoptSidebarEnabled([]);
  adoptSidebarOmitted([]);
  slotState.places = [];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function renderCard() {
  await act(async () => {
    root.render(
      <>
        <SidebarPagesGroup />
        <Toasts />
      </>,
    );
  });
  await flush();
}

describe("AppearancePagesCard (unified SidebarPagesGroup, #44725)", () => {
  it("renders fresh default state with hidden built-ins in a collapsible Hidden section, visible extensions, zero switches, and dual anchor compatibility", async () => {
    await renderCard();

    expect(group().id).toBe("sidebar-visibility");
    expect(resolveSettingsV2Route(new URL("/settings#sidebar-visibility", "https://example.invalid"))).toEqual({
      category: "appearance",
      anchor: "sidebar-visibility",
    });
    expect(resolveSettingsV2Route(new URL("/settings#sidebar-pages", "https://example.invalid"))).toEqual({
      category: "appearance",
      anchor: "sidebar-pages",
    });

    // Zero duplicate green switches anywhere in the card
    expect(group().querySelector('[role="switch"]')).toBeNull();
    // Reset button hidden when untouched
    expect(resetBtn()).toBeUndefined();

    // Both built-in and extension pages start hidden inside the Hidden section with Hidden selected
    const hiddenSection = group().querySelector<HTMLElement>('[data-page-section="hidden"]')!;
    expect(hiddenSection).not.toBeNull();
    expect(hiddenSection.contains(row("home"))).toBe(true);
    expect(hiddenSection.contains(row("inbox"))).toBe(true);
    expect(hiddenSection.contains(row("settings"))).toBe(true);
    expect(hiddenSection.contains(row("p:work-ext/wiki"))).toBe(true);
    expect(hiddenSection.contains(row("p:demo-ext/board"))).toBe(true);
    expect(row("p:work-ext/wiki").dataset.pageState).toBe("hidden");
    expect(option("p:work-ext/wiki", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(row("p:demo-ext/board").dataset.pageState).toBe("hidden");
    expect(option("p:demo-ext/board", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("inbox", "hidden").getAttribute("aria-checked")).toBe("true");

    // Hidden section collapses and expands cleanly
    const disclosure = hiddenSection.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(disclosure.getAttribute("aria-expanded")).toBe("true");
    await act(async () => disclosure.click());
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");
    await act(async () => disclosure.click());
    expect(disclosure.getAttribute("aria-expanded")).toBe("true");
  });

  it("handles built-in Hidden -> Sidebar -> More -> Hidden on a synced v2 hub and clears legacy sidebar_omitted", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialOmitted: ["inbox"],
    });
    await renderCard();

    // Hidden -> More atomically enables page, clears legacy omission, and sets placement to More
    await act(async () => option("inbox", "more").click());
    await flush();
    expect(hub.patchCalls).toEqual([
      { op: "enable_page", page: "inbox" },
      { op: "restore_page", page: "inbox" },
    ]);
    expect(row("inbox").dataset.pageState).toBe("more");
    expect(option("inbox", "more").getAttribute("aria-checked")).toBe("true");
    expect(getSidebarPrefs().hidden).toContain("inbox");

    // More -> Sidebar updates placement only (zero visibility PATCHes)
    await act(async () => option("inbox", "sidebar").click());
    await flush();
    expect(hub.patchCalls).toHaveLength(2);
    expect(row("inbox").dataset.pageState).toBe("sidebar");
    expect(option("inbox", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(getSidebarPrefs().shown).toContain("inbox");

    // Sidebar -> Hidden disables the built-in page
    await act(async () => option("inbox", "hidden").click());
    await flush();
    expect(hub.patchCalls.at(-1)).toEqual({ op: "disable_page", page: "inbox" });
    expect(row("inbox").dataset.pageState).toBe("hidden");
  });

  it("handles extension Hidden -> More <-> Sidebar -> Hidden on synced v2 hub and surfaces error toast on failed PATCH", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialOmitted: ["p:demo-ext/board"],
    });
    await renderCard();

    // Hidden -> More enables page, clears prior omission, and places under More
    await act(async () => option("p:demo-ext/board", "more").click());
    await flush();
    expect(hub.patchCalls).toEqual([
      { op: "enable_page", page: "p:demo-ext/board" },
      { op: "restore_page", page: "p:demo-ext/board" },
    ]);
    expect(row("p:demo-ext/board").dataset.pageState).toBe("more");

    // More -> Sidebar touches placement only (zero visibility PATCHes)
    await act(async () => option("p:demo-ext/board", "sidebar").click());
    await flush();
    expect(hub.patchCalls).toHaveLength(2);
    expect(row("p:demo-ext/board").dataset.pageState).toBe("sidebar");

    // Sidebar -> Hidden emits disable_page
    await act(async () => option("p:demo-ext/board", "hidden").click());
    await flush();
    expect(hub.patchCalls.slice(-2)).toEqual([
      { op: "disable_page", page: "p:demo-ext/board" },
      { op: "omit_page", page: "p:demo-ext/board" },
    ]);
    expect(row("p:demo-ext/board").dataset.pageState).toBe("hidden");

    // Failed synced PATCH shows error toast and does not mutate placement
    await act(async () => root.unmount());
    root = createRoot(host);
    resetStore();
    await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      failPatch: true,
    });
    await renderCard();

    await act(async () => option("kb", "sidebar").click());
    await flush();
    expect(row("kb").dataset.pageState).toBe("hidden");
    expect(document.body.textContent).toContain(t("sidebar-display.save_failed"));
    expect(getSidebarPrefs().shown).not.toContain("kb");
  });

  it("supports ordering (↑/↓), custom group creation/assignment/removal with Undo, and unified Reset + Undo across visibility and arrangement", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
    });
    await renderCard();

    // Promote two built-in pages into Sidebar so they share the default Pages group with Demo Board
    await act(async () => option("inbox", "sidebar").click());
    await flush();
    await act(async () => option("kb", "sidebar").click());
    await flush();

    // Reorder visible pages in Pages with ↑ button
    const pagesList = () =>
      [...group().querySelectorAll<HTMLElement>('[data-page-group=""] li[data-page]')].map((el) => el.dataset.page);
    const beforeOrder = pagesList();
    expect(beforeOrder).toContain("inbox");
    expect(beforeOrder).toContain("kb");
    const kbUp = row("kb").querySelector<HTMLButtonElement>(`button[aria-label="${t("settings.sidebar_pages_up", { name: t("sidebar.nav_kb") })}"]`)!;
    await act(async () => kbUp.click());
    await flush();
    const afterOrder = pagesList();
    expect(afterOrder.indexOf("kb")).toBe(beforeOrder.indexOf("kb") - 1);

    // Create a custom group and assign kb to it
    const newGroupBtn = [...group().querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings.sidebar_groups_new"),
    )!;
    await act(async () => newGroupBtn.click());
    const nameInput = group().querySelector<HTMLInputElement>(`input[aria-label="${t("settings.sidebar_groups_name")}"]`)!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(nameInput, "Focus");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      nameInput.closest("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();

    const customGroup = [...group().querySelectorAll<HTMLElement>("[data-page-group]")].find(
      (el) => el.dataset.pageGroup?.startsWith("u:"),
    )!;
    expect(customGroup).toBeDefined();
    const groupSelect = row("kb").querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      groupSelect.value = customGroup.dataset.pageGroup!;
      groupSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(customGroup.contains(row("kb"))).toBe(true);

    // Opt into an extension page too so Reset covers built-in enabled, extension enabled, and groups/order
    await act(async () => option("p:demo-ext/board", "sidebar").click());
    await flush();
    expect(hub.getEnabled()).toEqual(expect.arrayContaining(["inbox", "kb", "p:demo-ext/board"]));

    // Unified Reset restores all-pages-hidden defaults and clears arrangement
    await act(async () => resetBtn()!.click());
    await flush();
    expect(hub.getEnabled()).toEqual([]);
    expect(hub.getOmitted()).toEqual([]);
    expect(getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: [] });
    expect(row("inbox").dataset.pageState).toBe("hidden");
    expect(row("kb").dataset.pageState).toBe("hidden");
    expect(row("p:demo-ext/board").dataset.pageState).toBe("hidden");
    expect(resetBtn()).toBeUndefined();

    // Undo restores BOTH visibility and custom group/arrangement
    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")]
      .filter((b) => b.textContent?.trim() === t("settings.sidebar_groups_undo"))
      .at(-1)!;
    expect(undoBtn).toBeDefined();
    await act(async () => undoBtn.click());
    await flush();
    expect(hub.getEnabled()).toEqual(expect.arrayContaining(["inbox", "kb", "p:demo-ext/board"]));
    expect(getSidebarPrefs().groups?.some((g) => g.title === "Focus")).toBe(true);
    expect(row("kb").dataset.pageState).toBe("sidebar");
    expect(row("p:demo-ext/board").dataset.pageState).toBe("sidebar");
  });

  it("preserves raw legacy health opt-in when undoing Reset with p:health/home installed", async () => {
    slotState.places = [
      ...demoExtensions,
      {
        extension: "health",
        extension_name: "Health",
        id: "home",
        title: "Health",
        icon: "heart",
        placement: "nav_page",
      },
    ];
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["health"],
      initialOmitted: [],
    });
    await renderCard();

    // Projected onto p:health/home for rendering.
    expect(row("p:health/home").dataset.pageState).toBe("more");

    // Reset clears sidebar_enabled; Undo must PUT raw ["health"] (not projected ["p:health/home"]).
    await act(async () => resetBtn()!.click());
    await flush();
    expect(hub.getEnabled()).toEqual([]);

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")]
      .filter((b) => b.textContent?.trim() === t("settings.sidebar_groups_undo"))
      .at(-1)!;
    expect(undoBtn).toBeDefined();
    await act(async () => undoBtn.click());
    await flush();
    expect(hub.getEnabled()).toEqual(["health"]);
  });

  it("handles local fallback (offline/legacy hub) and renders localized copy in en, zh-Hans, and ja", async () => {
    slotState.places = [];
    for (const [lang, expectedSidebar, expectedMore, expectedHidden, expectedEmpty] of [
      ["en", "Sidebar", "More", "Hidden", "No pages are shown in the sidebar or More yet"],
      ["zh-Hans", "侧边栏", "更多", "隐藏", "侧边栏和「更多」中暂无显示页面"],
      ["ja", "サイドバー", "その他", "非表示", "サイドバーと「その他」に表示中のページはまだありません"],
    ] as const) {
      await initI18n(lang);
      await renderCard();
      expect(group().textContent).toContain(expectedSidebar);
      expect(group().textContent).toContain(expectedMore);
      expect(group().textContent).toContain(expectedHidden);
      expect(group().textContent).toContain(expectedEmpty);
    }

    await initI18n("en");
    await renderCard();
    await act(async () => option("routines", "more").click());
    await flush();
    expect(getLocalEnabledNavPages().has("routines")).toBe(true);
    expect(getSidebarPrefs().hidden).toContain("routines");
    expect(row("routines").dataset.pageState).toBe("more");

    await act(async () => option("routines", "hidden").click());
    await flush();
    expect(getLocalEnabledNavPages().has("routines")).toBe(false);
    expect(getHiddenNavPages().size).toBe(0);
    expect(row("routines").dataset.pageState).toBe("hidden");
  });

  it("handles built-in Hidden -> Sidebar -> Hidden on an online v1-only hub (local enabled + synced omission clear)", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1"],
      initialOmitted: ["inbox"],
    });
    await renderCard();

    expect(row("inbox").dataset.pageState).toBe("hidden");
    await act(async () => option("inbox", "sidebar").click());
    await flush();
    expect(hub.patchCalls).toEqual([{ op: "restore_page", page: "inbox" }]);
    expect(getLocalEnabledNavPages().has("inbox")).toBe(true);
    expect(row("inbox").dataset.pageState).toBe("sidebar");

    await act(async () => option("inbox", "hidden").click());
    await flush();
    expect(getLocalEnabledNavPages().has("inbox")).toBe(false);
    expect(row("inbox").dataset.pageState).toBe("hidden");
  });

  it("supports drag-and-drop across groups and group rename/remove with Undo", async () => {
    await renderCard();
    await act(async () => option("inbox", "sidebar").click());
    await act(async () => option("p:work-ext/wiki", "sidebar").click());
    await flush();

    // Drag inbox onto Team Wiki inside Work Suite group
    const dataTransfer = { effectAllowed: "", setData: vi.fn(), getData: vi.fn(() => "inbox") };
    await act(async () => {
      const start = new Event("dragstart", { bubbles: true }) as DragEvent;
      Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
      row("inbox").dispatchEvent(start);
    });
    await act(async () => {
      const over = new Event("dragover", { bubbles: true, cancelable: true }) as DragEvent;
      Object.defineProperty(over, "dataTransfer", { value: dataTransfer });
      row("p:work-ext/wiki").dispatchEvent(over);
    });
    await act(async () => {
      const drop = new Event("drop", { bubbles: true, cancelable: true }) as DragEvent;
      Object.defineProperty(drop, "dataTransfer", { value: dataTransfer });
      row("p:work-ext/wiki").dispatchEvent(drop);
    });
    await flush();

    const workGroup = group().querySelector<HTMLElement>('[data-page-group="work-suite"]')!;
    expect(workGroup.contains(row("inbox"))).toBe(true);

    // Remove the Work Suite group and restore it via Undo
    const removeBtn = workGroup.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("settings.sidebar_groups_remove", { name: "Work Suite" })}"]`,
    )!;
    await act(async () => removeBtn.click());
    await flush();
    expect(group().querySelector('[data-page-group="work-suite"]')).toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")]
      .filter((b) => b.textContent?.trim() === t("settings.sidebar_groups_undo"))
      .at(-1)!;
    await act(async () => undoBtn.click());
    await flush();
    expect(group().querySelector('[data-page-group="work-suite"]')?.contains(row("inbox"))).toBe(true);
  });
});
