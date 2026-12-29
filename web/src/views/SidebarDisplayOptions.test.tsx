// @vitest-environment jsdom
import { act } from "react";
import { writeSidebarDerivedNav } from "../lib/labs";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../lib/extension-ui";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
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
vi.mock("../lib/extension-slots", async (original) => ({
  ...(await original<typeof import("../lib/extension-slots")>()),
  useExtensionSlot: (placement: string) => slotState.places.filter((p) => p.placement === placement),
}));
import { t } from "../i18n";
import { startupMatcher } from "../i18n/startup-keys";
import startupNamespaces from "../i18n/startup-namespaces.json";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree } from "../lib/direction-tree";
import { setSidebarCollapsed } from "../lib/layout";
import {
  setSidebarRowDisplayOption,
  ENABLED_NAV_PAGES_KEY,
  HIDDEN_NAV_PAGES_KEY,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  setLocalEnabledNavPage,
  resetSidebarRowDisplay,
  ROW_DISPLAY_KEY,
} from "../lib/sidebar-display";
import { resetSidebarPrefs } from "../lib/sidebar-pages";
import { refresh, reset } from "../lib/store";
import { href } from "../lib/router";
import type { Machine, Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { Sidebar, SidebarRail, useNavPages } from "./shell/navigation/Sidebar";
import { SidebarPagesGroup } from "./settings-v2/AppearancePagesCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machines: Machine[] = [
  { id: "hub", name: "Home Hub", online: true },
  { id: "remote-box", name: "Studio Box", online: true },
];

const mainChat: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "main-1",
  title: "Persona",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  pending_interactions: 2,
  updated_at: "2026-12-09T10:00:00Z",
};

const pinnedDirection: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "lead-1",
  title: "Launch prep",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "spawned",
  updated_at: "2026-12-09T11:00:00Z",
};

const recentChat: Session = {
  machine_id: "hub",
  execution_machine_id: "remote-box",
  session_id: "recent-1",
  title: "Weekly notes",
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "spawned",
  updated_at: "2026-12-09T12:00:00Z",
};

const extNavPages: UIPlace[] = [
  {
    extension: "demo-ext",
    extension_name: "Demo Extension",
    id: "dashboard",
    title: "Demo Board",
    icon: "star",
    placement: "nav_page",
  },
];

const answers: Record<string, unknown> = {
  "/api/v1/assistant": {
    machine_id: "hub",
    online: true,
    main: "main-1",
    leaders: ["lead-1"],
    conversations: [mainChat, pinnedDirection, recentChat],
  },
  "/api/v1/assistant/directions/tree": {
    directions: [
      {
        id: "lead-1",
        name: "Launch prep",
        running: false,
        counts: { doing: 1, needs_you: 1, user_check: 1 },
        tasks: [],
      },
    ],
  },
  "/api/v1/machines": { machines },
  "/api/v1/sessions": { sessions: [mainChat, pinnedDirection, recentChat] },
  "/api/v1/extensions/ui": { places: extNavPages },
  "/api/v1/todos": { todos: [] },
};

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const openMenuVia = async (btn: HTMLButtonElement) => {
  act(() => btn.click());
  await act(() => vi.dynamicImportSettled());
  await flush();
};

const menuCheckbox = (text: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitemcheckbox"]')].find((el) =>
    el.textContent?.includes(text),
  );

const menuAction = (text: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')].find((el) =>
    el.textContent?.includes(text),
  );

const closeMenu = async () => {
  act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await flush();
};

beforeEach(() => {
  localStorage.clear();
  writeSidebarDerivedNav(false);
  setSidebarCollapsed(false);
  reset();
  resetSidebarPrefs();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  resetDirectionTree();
  resetDirectionNames();
  slotState.places = [...extNavPages];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      const body = answers[url.pathname] ?? {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }),
  );
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetSidebarPrefs();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  resetDirectionTree();
  resetDirectionNames();
  slotState.places = [];
  vi.unstubAllGlobals();
});

async function mountSidebar(extra?: React.ReactNode) {
  await act(() => refresh());
  act(() => {
    root.render(
      <>
        <Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
        {extra}
        <Toasts />
      </>,
    );
  });
  await flush();
}

describe("sidebar display options (#27527): the rows' button in the sidebar, the pages' checklist in Settings", () => {
  it("keeps sidebar-display menu copy out of startup catalogs", () => {
    const inStartup = startupMatcher(startupNamespaces);
    expect(inStartup("sidebar-display.row_header")).toBe(false);
    expect(inStartup("sidebar-display.nav_header")).toBe(false);
  });

  it("toggles row metadata independently, preserves row menus and critical waiting badges, persists across reloads, and resets with Undo", async () => {
    await mountSidebar();

    const mainRow = () => host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;
    const leadRow = () => host.querySelector<HTMLAnchorElement>('a[href="/persona/lead-1"]')!;
    const recentRow = () => host.querySelector<HTMLAnchorElement>('a[href="/persona/recent-1"]')!;
    const trigger = () => host.querySelector<HTMLButtonElement>("[data-sidebar-row-display-btn]")!;

    // Untouched, the fork/origin icons start hidden (#44011). This person has them on.
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    act(() => setSidebarRowDisplayOption("originMark", true));
    await flush();
    // Machine capsules start hidden (#40229), while timestamps and direction hints are visible
    expect(mainRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(leadRow().textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(recentRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(recentRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // Accessible outer trigger button
    expect(trigger().getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    expect(trigger().getAttribute("aria-label")).toBe(t("sidebar.conversation_menu"));
    const restingStyle = trigger().className;

    await openMenuVia(trigger());
    expect(trigger().getAttribute("aria-expanded")).toBe("true");
    act(() => menuCheckbox(t("sidebar-display.todo_tag"))!.click());
    await flush();
    expect(menuCheckbox(t("sidebar-display.todo_tag"))!.getAttribute("aria-checked")).toBe("false");
    expect(JSON.parse(localStorage.getItem(ROW_DISPLAY_KEY)!)).toEqual({ todoTag: false, originMark: true });

    // 1. Toggle Machine badge on independently
    const machineItem = menuCheckbox(t("sidebar-display.machine_badge"))!;
    expect(machineItem.getAttribute("aria-checked")).toBe("false");
    act(() => machineItem.click());
    await flush();
    expect(menuCheckbox(t("sidebar-display.machine_badge"))!.getAttribute("aria-checked")).toBe("true");
    expect(mainRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).not.toBeNull();
    expect(recentRow().querySelector("[data-execution-machine]")).not.toBeNull();
    // Other metadata stays visible
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).not.toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // 2. Toggle Fork / branch origin icon off independently
    act(() => menuCheckbox(t("sidebar-display.origin_mark"))!.click());
    await flush();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(recentRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    // 3. Toggle Timestamp off independently
    act(() => menuCheckbox(t("sidebar-display.timestamp"))!.click());
    await flush();
    expect(recentRow().querySelector("time")).toBeNull();
    expect(leadRow().textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));

    // 4. Toggle Secondary status & counts off independently while keeping critical main waiting badge & row action menus
    act(() => menuCheckbox(t("sidebar-display.secondary_hints"))!.click());
    await flush();
    expect(leadRow().textContent).not.toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(mainRow().getAttribute("data-main-waiting")).toBe("2");
    expect(leadRow().closest(".group\\/row")?.querySelector('button[aria-haspopup="menu"]')).not.toBeNull();

    await closeMenu();
    expect(trigger().className).toBe(restingStyle);
    expect(trigger().querySelector(".bg-accent")).toBeNull();

    // Persists across reload (unmount + fresh render with same localStorage)
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeTruthy();
    act(() => root.unmount());
    root = createRoot(host);
    await mountSidebar();
    expect(host.querySelector("[data-execution-machine]")).not.toBeNull();
    expect(host.querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(host.querySelector<HTMLAnchorElement>('a[href="/persona/recent-1"]')?.querySelector("time")).toBeNull();

    // One-click Reset to defaults + Undo restores customized state
    await openMenuVia(trigger());
    const resetBtn = menuAction(t("sidebar-display.reset"))!;
    expect(resetBtn.disabled).toBe(false);
    act(() => resetBtn.click());
    await flush();
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();
    expect(leadRow().querySelector("[data-execution-machine]")).toBeNull();
    expect(leadRow().querySelector('[data-origin-mark="spawned"]')).toBeNull();
    expect(recentRow().querySelector("time")).not.toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("sidebar-display.undo"),
    )!;
    expect(undoBtn).toBeDefined();
    act(() => undoBtn.click());
    await flush();
    expect(host.querySelector("[data-execution-machine]")).not.toBeNull();
    expect(host.querySelector('[data-origin-mark="spawned"]')).toBeNull();
  });

  it("draws the Persona chats menu button as a ⌄ and shows the heading's fold chevron only on hover or when folded (#32810)", async () => {
    await mountSidebar();
    const trigger = () => host.querySelector<HTMLButtonElement>("[data-sidebar-row-display-btn]")!;
    // a ⌄ on a filled square, so the heading's fold chevron stays hidden until the row is hovered
    expect(trigger().className).toContain("bg-field");
    expect(trigger().className).toContain("bg-hover");
    expect(trigger().className).toContain("border-line-strong");
    expect(trigger().className).toContain("size-5");
    expect(trigger().className).toContain("pointer-coarse:size-7");
    expect(trigger().className).toContain("rounded-chip");
    expect(trigger().className).toContain("touch-hit");

    // chevron glyph matches sibling SectionAdd's 12px icon scale for crisp centering
    const refBox = document.createElement("div");
    const refRoot = createRoot(refBox);
    act(() => refRoot.render(<Icon name="chevron" size={12} stroke={2} />));
    const expectedSvg = refBox.querySelector("svg")!;
    const actualSvg = trigger().querySelector("svg")!;
    expect(actualSvg.innerHTML).toBe(expectedSvg.innerHTML);
    expect(actualSvg.getAttribute("width")).toBe("12");
    expect(actualSvg.getAttribute("height")).toBe("12");
    expect(actualSvg.getAttribute("stroke-width")).toBe("2");
    act(() => refRoot.unmount());

    const heading = trigger().closest(".group\\/sec")!.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(heading.querySelector("svg")!.getAttribute("class")).toContain("opacity-0");
    // folded, the chevron is the only way to see the section opens again: always drawn
    act(() => heading.click());
    expect(heading.getAttribute("aria-expanded")).toBe("false");
    expect(heading.querySelector("svg")!.getAttribute("class")).not.toContain("opacity-0");
    act(() => heading.click());
    expect(heading.getAttribute("aria-expanded")).toBe("true");
    // the menu itself is unchanged: the row options under their header
    await openMenuVia(trigger());
    expect(document.body.querySelector('[role="menu"]')!.textContent).toContain(t("sidebar-display.row_header"));
    expect(menuCheckbox(t("sidebar-display.todo_tag"))).toBeDefined();
  });

  it("keeps the navigation display button out of the sidebar and the folded rail", async () => {
    setLocalEnabledNavPage("p:demo-ext/dashboard", true);
    await mountSidebar();
    // the page list and More still render once a page is opted in; only the sliders button under them is gone
    expect(host.querySelector('[data-page-list] [data-page-group="more"]')).not.toBeNull();
    expect(host.querySelector("[data-sidebar-nav-display-btn]")).toBeNull();
    expect(host.querySelector("[data-sidebar-nav-display-bar]")).toBeNull();
    // the conversation rows' own display button beside Persona chats stays
    expect(host.querySelector("[data-sidebar-row-display-btn]")).not.toBeNull();

    act(() => root.unmount());
    root = createRoot(host);
    act(() => {
      root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();
    expect(host.querySelector("[data-sidebar-nav-display-btn]")).toBeNull();
  });

  it("Settings › Appearance › Sidebar pages hides all built-in pages (including Settings) by default, lets users flip between Sidebar, More, and Hidden while keeping ⌘K intact, and resets with Undo", async () => {
    let latestNav: ReturnType<typeof useNavPages> | null = null;
    function NavProbe() {
      latestNav = useNavPages();
      return null;
    }

    await mountSidebar(
      <>
        <NavProbe />
        <SidebarPagesGroup />
      </>,
    );
    const group = () => host.querySelector<HTMLElement>('[data-settings-group="sidebar-pages"]')!;
    const option = (k: string, state: "sidebar" | "more" | "hidden") =>
      group().querySelector<HTMLButtonElement>(`[data-placement-control="${k}"] [data-placement-option="${state}"]`)!;
    const rowOf = (k: string) => group().querySelector<HTMLElement>(`[data-page="${k}"]`)!;
    const resetButton = () =>
      [...group().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("settings.sidebar_pages_reset"));
    const moreFold = () => host.querySelector<HTMLElement>('[data-page-list] [data-page-group="more"]');
    const topLinks = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-page-list] a')]
        .filter((a) => !a.closest('[data-page-group]'))
        .map((a) => a.getAttribute("href"));
    const moreLinks = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-page-list] [data-page-group="more"] a')].map((a) =>
        a.getAttribute("href"),
      );
    const extKey = "p:demo-ext/dashboard";
    const extHref = href({ name: "extension", extension: "demo-ext", ui: "dashboard" });

    expect(group().id).toBe("sidebar-visibility");
    expect(group().querySelector("[data-group-title]")?.textContent).toBe(t("settings.sidebar_pages"));
    // No duplicate active switches on hidden rows
    expect(group().querySelector('[role="switch"]')).toBeNull();
    // All built-in and extension pages (including Settings) start hidden in the Hidden section; nothing to reset yet
    expect(rowOf("home").dataset.pageState).toBe("hidden");
    expect(option("home", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("routines", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("settings", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("settings", "hidden").disabled).toBe(false);
    expect(rowOf("settings").textContent).not.toContain(t("sidebar-display.required"));
    expect(rowOf(extKey).dataset.pageState).toBe("hidden");
    expect(option(extKey, "hidden").getAttribute("aria-checked")).toBe("true");
    expect(rowOf(extKey).textContent).toContain("Demo Board");
    expect(resetButton()).toBeUndefined();

    // Hidden pages (both built-in and extension) sit in the quiet Hidden section below visible pages
    const hiddenSection = group().querySelector<HTMLElement>('[data-page-section="hidden"]')!;
    expect(hiddenSection).not.toBeNull();
    expect(hiddenSection.contains(rowOf("routines"))).toBe(true);
    expect(hiddenSection.contains(rowOf(extKey))).toBe(true);

    // Neither main links nor More are rendered by default when no pages are opted in
    expect(topLinks()).toEqual([]);
    expect(moreFold()).toBeNull();
    // ⌘K Quick Search and direct routes still have every built-in and extension page including Settings
    expect(latestNav!.all.some((p) => p.k === "routines")).toBe(true);
    expect(latestNav!.all.some((p) => p.k === "settings")).toBe(true);
    expect(latestNav!.all.some((p) => p.k === extKey)).toBe(true);

    // Switching built-in and extension pages to Sidebar / More opts them in immediately
    act(() => option("routines", "sidebar").click());
    act(() => option("settings", "sidebar").click());
    act(() => option(extKey, "more").click());
    await flush();
    expect(option("routines", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(option("settings", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(option(extKey, "more").getAttribute("aria-checked")).toBe("true");
    expect(topLinks()).toContain("/routines");
    expect(topLinks()).toContain("/settings");
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toContain("routines");
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toContain("settings");
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toContain(extKey);
    expect(resetButton()).toBeDefined();
    act(() => moreFold()!.querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!.click());
    await flush();
    expect(moreLinks()).toEqual([extHref]);

    // Switching the extension page back to Hidden removes More when nothing else sits under More
    act(() => option(extKey, "hidden").click());
    await flush();
    expect(option(extKey, "hidden").getAttribute("aria-checked")).toBe("true");
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).not.toContain(extKey);
    expect(moreFold()).toBeNull();

    // Re-opt-in extension page to More so Reset + Undo covers both built-ins and extension pages
    act(() => option(extKey, "more").click());
    await flush();
    expect(moreLinks()).toEqual([extHref]);

    // Unified Reset returns all built-in and extension pages to hidden; Undo restores the prior state
    act(() => resetButton()!.click());
    await flush();
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBeNull();
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();
    expect(option("routines", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("settings", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option(extKey, "hidden").getAttribute("aria-checked")).toBe("true");
    expect(resetButton()).toBeUndefined();
    expect(moreFold()).toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings.sidebar_groups_undo"),
    )!;
    expect(undoBtn).toBeDefined();
    act(() => undoBtn.click());
    await flush();
    expect(option(extKey, "more").getAttribute("aria-checked")).toBe("true");
    expect(option("routines", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(option("settings", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(moreLinks()).toEqual([extHref]);
  });
});
