// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const screen = vi.hoisted(() => ({ narrow: false }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    get matches() { return query === "(max-width: 1023px)" && screen.narrow; },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { t } from "../i18n";
import { useStabilizedActivityOrder } from "../lib/agent-sort";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { writeSidebarDerivedNav } from "../lib/labs";
import { savePinnedOrder } from "../lib/leader-order-save";
import { shownManager } from "../lib/manager-choice";
import { pinnedOrderKey } from "../lib/sidebar-directions";
import { resetSidebarRowDisplay } from "../lib/sidebar-display";
import {
  DIRECTIONS_ORDER_KEY,
  getDirectionsOrder,
  getSidebarTimeSort,
  resetDirectionsOrder,
  resetSidebarTimeSort,
  setDirectionsOrder,
  setSidebarTimeSort,
  TIME_SORT_KEY,
} from "../lib/sidebar-time-sort";
import { getState, patchAssistant, refresh, reset } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { ConversationRowMenu, type ConversationRowMenuViewProps } from "./ConversationRowMenu";
import { Sidebar } from "./shell/navigation/Sidebar";
import { SidebarRowDisplayMenu } from "./SidebarDisplayMenus";
import { DirectionsOrderRow, SidebarTimeSortRow } from "./settings/LookSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const conversation = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: "2026-12-10T09:00:00Z",
  ...extra,
});

const agentSession = (session_id: string, updated_at: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "mac",
  session_id,
  title: session_id,
  cwd: "/work/repo",
  status: "idle",
  state: "idle",
  updated_at,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  screen.narrow = false;
  resetDirectionsOrder();
  resetSidebarTimeSort();
  resetSidebarRowDisplay();
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  writeSidebarDerivedNav(false);
  resetDirectionNames();
  resetDirectionTree();
  resetDirectionsOrder();
  resetSidebarTimeSort();
  resetSidebarRowDisplay();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("Settings › Appearance controls for Directions order and Steady time sorting", () => {
  it("renders manual default and single-tier 4-option Steady time sorting without extra sub-rows", () => {
    act(() => {
      root.render(
        <>
          <DirectionsOrderRow />
          <SidebarTimeSortRow />
        </>,
      );
    });

    const manualRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="directions-order"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.directions_order_manual"))!;
    const recentRadio = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="directions-order"] [role="radio"]')]
      .find((b) => b.textContent === t("ui-look.directions_order_recent"))!;
    expect(manualRadio.getAttribute("aria-checked")).toBe("true");
    expect(recentRadio.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    // Switch Directions order to Recent activity and back to Manual.
    act(() => { recentRadio.click(); });
    expect(getDirectionsOrder()).toBe("recent");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBe("recent");
    act(() => { manualRadio.click(); });
    expect(getDirectionsOrder()).toBe("manual");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();

    // Steady time sorting is a single 4-way segmented control defaulting to Off.
    const timeSortRadios = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="sidebar-time-sort"] [role="radio"]')];
    expect(timeSortRadios.map((b) => b.textContent)).toEqual([
      t("ui-look.sidebar_time_sort_off"),
      t("ui-look.sidebar_time_sort_minute"),
      t("ui-look.sidebar_time_sort_hour"),
      t("ui-look.sidebar_time_sort_day"),
    ]);
    expect(timeSortRadios[0]!.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-bucket"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="sidebar-time-sort-refresh"]')).toBeNull();

    // Selecting Hour / Day / Off persists cleanly and removes storage when back at Off.
    act(() => { timeSortRadios[2]!.click(); });
    expect(getSidebarTimeSort()).toBe("hour");
    expect(localStorage.getItem(TIME_SORT_KEY)).toBe("hour");

    act(() => { timeSortRadios[3]!.click(); });
    expect(getSidebarTimeSort()).toBe("day");
    expect(localStorage.getItem(TIME_SORT_KEY)).toBe("day");

    act(() => { timeSortRadios[0]!.click(); });
    expect(getSidebarTimeSort()).toBe("off");
    expect(localStorage.getItem(TIME_SORT_KEY)).toBeNull();
  });

  it("integrates single-tier Steady time sorting and Reset+Undo into SidebarRowDisplayMenu without manual refresh", async () => {
    const anchor = document.createElement("button");
    document.body.append(anchor);
    const renderMenu = () => act(() => {
      root.render(
        <>
          <SidebarRowDisplayMenu anchor={anchor} onClose={() => {}} />
          <Toasts />
        </>,
      );
    });
    renderMenu();

    const findItem = (text: string) =>
      [...document.body.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]')].find((b) => b.textContent?.includes(text));
    const timeSortItem = findItem(t("sidebar-display.time_sort"))!;
    expect(timeSortItem.textContent).toContain(t("ui-look.sidebar_time_sort_off"));
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(true);

    // Enable steady time sorting & recent directions order, then reopen menu.
    act(() => {
      setDirectionsOrder("recent");
      setSidebarTimeSort("minute");
    });
    renderMenu();

    expect(findItem(t("sidebar-display.time_sort"))?.textContent).toContain(t("ui-look.sidebar_time_sort_minute"));
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(false);

    // Reset restores defaults and offers Undo.
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    expect(getDirectionsOrder()).toBe("manual");
    expect(getSidebarTimeSort()).toBe("off");
    expect(localStorage.getItem(DIRECTIONS_ORDER_KEY)).toBeNull();
    expect(localStorage.getItem(TIME_SORT_KEY)).toBeNull();

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("sidebar-display.undo"))!;
    expect(undoBtn).toBeDefined();
    act(() => { undoBtn.click(); });
    expect(getDirectionsOrder()).toBe("recent");
    expect(getSidebarTimeSort()).toBe("minute");

    anchor.remove();
  });
});

describe("Sidebar integration: Directions recent order + stabilized Recent chats + Agents", () => {
  it("keeps Directions manual with drag handles by default, sorts by subtree activity in recent mode, and disables drag", async () => {
    const tree: DirectionTree = {
      directions: [
        { id: "dir-1", name: "Alpha", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
        { id: "dir-2", name: "Beta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
        {
          id: "dir-3",
          name: "Gamma",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: true,
          tasks: [{ id: "t-3", title: "Work", state: "working", agents: [{ machine_id: "mac", session_id: "ag-gamma", title: "Worker", state: "working" }] }],
        },
        { id: "dir-4", name: "Delta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      ],
    };

    const convs = [
      conversation("main", "Persona"),
      conversation("dir-1", "Alpha", { updated_at: "2026-12-10T08:00:00Z" }),
      conversation("dir-2", "Beta", { updated_at: "2026-12-10T10:00:00Z" }),
      conversation("dir-3", "Gamma", { updated_at: "2026-12-10T07:00:00Z" }),
      conversation("dir-4", "Delta", { updated_at: "2026-12-10T11:00:00Z" }),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:10:00Z" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z" }),
    ];
    // Gamma's active task agent is the most recently active (12:00Z) even though dir-3's own conversation is 07:00Z.
    const sessions = [
      ...convs,
      agentSession("ag-gamma", "2026-12-10T12:00:00Z", { state: "working", status: "working" }),
    ];

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: ["dir-1", "dir-2", "dir-3", "dir-4"], conversations: convs }
        : path === "/api/v1/assistant/directions/tree" ? tree
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }, { id: "mac", name: "Mac", online: true }] }
        : path === "/api/v1/sessions" ? { sessions }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    await act(async () => { await refresh(); });
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const dirIds = () => [...host.querySelectorAll<HTMLElement>("[data-directions-section] [data-direction]")].map((el) => el.dataset.direction);
    // Default (manual): exact assistant.leaders order + drag handles active.
    expect(dirIds()).toEqual(["dir-1", "dir-2", "dir-3", "dir-4"]);
    expect(host.querySelectorAll("[data-direction-drag-handle]").length).toBe(4);

    // Switch to recent order:
    // Order becomes Gamma (12:00 subtree), Delta (11:00), Beta (10:00), Alpha (08:00), and drag-to-reorder is disabled.
    act(() => {
      setDirectionsOrder("recent");
    });
    await flush();
    expect(dirIds()).toEqual(["dir-3", "dir-4", "dir-2", "dir-1"]);
    expect(host.querySelectorAll("[data-direction-drag-handle]").length).toBe(0);
    expect(host.querySelector("[data-directions-overflow-toggle]")).toBeNull();
  });

  it.each([{ derived: false }, { derived: true }])(
    "sorts merged orthogonal pinned chats and directions by manual savedPinOrder vs recent activity (derived=$derived)",
    async ({ derived }) => {
      writeSidebarDerivedNav(derived);
      const tree: DirectionTree = {
        directions: [
          { id: "dir-1", name: "Alpha", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
          {
            id: "dir-2",
            name: "Beta",
            counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
            running: true,
            tasks: [{ id: "t-2", title: "Dir Work", state: "working", agents: [{ machine_id: "mac", session_id: "ag-beta", title: "Worker", state: "working" }] }],
          },
        ],
        conversations: [
          {
            id: "chat-1",
            name: "Chat 1",
            counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
            running: true,
            tasks: [{ id: "t-c1", title: "Chat Work", state: "working", agents: [{ machine_id: "mac", session_id: "ag-chat1", title: "Worker", state: "working" }] }],
          },
        ],
      };

      const convs = [
        conversation("main", "Persona"),
        conversation("dir-1", "Alpha", { updated_at: "2026-12-10T10:00:00Z" }),
        conversation("dir-2", "Beta", { updated_at: "2026-12-10T07:00:00Z" }),
        conversation("chat-1", "Chat 1", { updated_at: "2026-12-10T06:00:00Z" }),
        conversation("chat-2", "Chat 2", { updated_at: "2026-12-10T11:00:00Z" }),
      ];
      // Active agents push chat-1 (13:00Z) and dir-2 (12:00Z) above chat-2 (11:00Z) and dir-1 (10:00Z).
      const sessions = [
        ...convs,
        agentSession("ag-beta", "2026-12-10T12:00:00Z", { state: "working", status: "working" }),
        agentSession("ag-chat1", "2026-12-10T13:00:00Z", { state: "working", status: "working" }),
      ];

      // Seed a custom manual pinned order before mounting.
      const savedOrder = ["dir-1", "chat-1", "dir-2", "chat-2"];
      const pinKey = pinnedOrderKey(shownManager());
      savePinnedOrder(shownManager(), savedOrder);

      vi.stubGlobal("fetch", vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? {
            machine_id: "hub",
            main: "main",
            conversation_pins_supported: true,
            conversation_pins_orthogonal: true,
            leaders: ["dir-1", "dir-2"],
            pinned_conversations: [
              { machine_id: "hub", conversation_id: "chat-2" },
              { machine_id: "hub", conversation_id: "dir-2" },
              { machine_id: "hub", conversation_id: "chat-1" },
              { machine_id: "hub", conversation_id: "dir-1" },
            ],
            conversations: convs,
          }
          : path === "/api/v1/assistant/directions/tree" ? tree
          : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }, { id: "mac", name: "Mac", online: true }] }
          : path === "/api/v1/sessions" ? { sessions }
          : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }));

      await act(async () => { await refresh(); });
      act(() => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      });
      await flush();

      const pinnedIds = () =>
        [...host.querySelectorAll<HTMLAnchorElement>('[data-pinned-conversations] a[href^="/persona/"]')]
          .map((a) => a.getAttribute("href")?.replace("/persona/", ""));

      // Manual mode follows savedPinOrder and keeps drag handles active.
      expect(pinnedIds()).toEqual(savedOrder);
      expect(host.querySelectorAll("[data-pinned-conversations] [data-direction-drag-handle]").length).toBe(4);

      // Recent mode sorts all pinned entries (chats + directions) by recent activity and disables drag handles without touching savedPinOrder.
      act(() => { setDirectionsOrder("recent"); });
      await flush();
      expect(pinnedIds()).toEqual(["chat-1", "dir-2", "chat-2", "dir-1"]);
      expect(host.querySelectorAll("[data-pinned-conversations] [data-direction-drag-handle]").length).toBe(0);
      expect(JSON.parse(localStorage.getItem(pinKey)!)).toEqual(savedOrder);

      // Switching back to manual restores the exact savedPinOrder and drag handles.
      act(() => { setDirectionsOrder("manual"); });
      await flush();
      expect(pinnedIds()).toEqual(savedOrder);
      expect(host.querySelectorAll("[data-pinned-conversations] [data-direction-drag-handle]").length).toBe(4);
    },
  );

  it("stabilizes Recent chats intra-bucket order and settles cross-hour updates after 15s while updating live row status", async () => {
    vi.useFakeTimers();
    let convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:10:00Z", state: "idle", status: "idle" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: [], conversations: convs }
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] }
        : path === "/api/v1/sessions" ? { sessions: convs }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    act(() => {
      setSidebarTimeSort("hour");
    });
    await act(async () => { await refresh(); });
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const recentIds = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-ui-placement="core/navigation.conversation-recent-section"] a[href^="/persona/"]')]
        .map((a) => a.getAttribute("href")?.replace("/persona/", ""));

    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    // Update chat-a within the SAME hour (10:45) and mark it working:
    // Status updates LIVE; intra-bucket stability keeps [chat-b, chat-a] even after 30s.
    convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T10:45:00Z", state: "working", status: "working" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];
    await act(async () => { await refresh(); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);
    const chatARow = host.querySelector<HTMLElement>('a[href="/persona/chat-a"]')!;
    expect(chatARow.querySelector('[data-state="working"]')).not.toBeNull();

    act(() => { vi.advanceTimersByTime(30_000); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    // Now chat-a crosses into a newer hour (11:05Z): settles automatically after the 15s debounce window.
    convs = [
      conversation("main", "Persona"),
      conversation("chat-a", "Chat A", { updated_at: "2026-12-10T11:05:00Z", state: "working", status: "working" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-10T10:20:00Z", state: "idle", status: "idle" }),
    ];
    await act(async () => { await refresh(); });
    await flush();
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    act(() => { vi.advanceTimersByTime(14_000); });
    expect(recentIds()).toEqual(["chat-b", "chat-a"]);

    act(() => { vi.advanceTimersByTime(1_000); });
    await flush();
    expect(recentIds()).toEqual(["chat-a", "chat-b"]);
  });

  it("stabilizes Agents recent-activity sorting with automatic debounce and hover-hold release", () => {
    vi.useFakeTimers();
    const out: { current: string[] } = { current: [] };
    function AgentOrderProbe({ sessions, frozen, active }: { sessions: Session[]; frozen: boolean; active: boolean }) {
      const order = useStabilizedActivityOrder(sessions, frozen, active);
      out.current = [...sessions].sort(order.byUpdated).map((s) => s.session_id);
      return null;
    }

    const s1 = [
      agentSession("ag-a", "2026-12-10T10:05:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    // Off by default: exact timestamp order.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s1, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    const s2 = [
      agentSession("ag-a", "2026-12-10T10:45:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    // With stabilized sorting OFF, ag-a immediately swaps above ag-b within the same hour.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s2, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-a", "ag-b"]);

    // Turn ON stabilized hour mode starting from s1 (ag-a: 10:05, ag-b: 10:20).
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s1, frozen: false, active: true })); });
    act(() => { setSidebarTimeSort("hour"); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    // Concurrent same-hour update: ag-a updates to 10:45 -> stays [ag-b, ag-a] indefinitely.
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s2, frozen: false, active: true })); });
    act(() => { vi.advanceTimersByTime(60_000); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);

    // Newer-hour update while hovered (frozen = true): stays frozen past 15s and flushes on unhover.
    const s3 = [
      agentSession("ag-a", "2026-12-10T11:05:00Z"),
      agentSession("ag-b", "2026-12-10T10:20:00Z"),
    ];
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s3, frozen: true, active: true })); });
    act(() => { vi.advanceTimersByTime(20_000); });
    expect(out.current).toEqual(["ag-b", "ag-a"]);
    act(() => { root.render(createElement(AgentOrderProbe, { sessions: s3, frozen: false, active: true })); });
    expect(out.current).toEqual(["ag-a", "ag-b"]);
  });

  it.each([
    { derived: false, mode: "hour" as const },
    { derived: false, mode: "day" as const },
    { derived: true, mode: "hour" as const },
    { derived: true, mode: "day" as const },
  ])("orders Recent strictly by stabilized $mode buckets despite stale conversation_order and disables manual reorder (derived=$derived, #35503)", async ({ derived, mode }) => {
    writeSidebarDerivedNav(derived);
    const convs = [
      conversation("main", "Persona", { updated_at: "2026-12-18T18:00:00Z" }),
      conversation("old-dec15", "Old Dec 15", { updated_at: "2026-12-15T10:00:00Z" }),
      conversation("mid-dec18", "Mid Dec 18", { updated_at: "2026-12-18T15:08:00Z" }),
      conversation("unread-dec18", "Unread Dec 18", { updated_at: "2026-12-18T17:28:00Z", state: "unread", status: "done" }),
    ];
    const assistant: AssistantInfo = {
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversation_order: ["old-dec15", "mid-dec18"],
      conversations: convs,
    };

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? assistant
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] }
        : path === "/api/v1/sessions" ? { sessions: convs }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    act(() => { setSidebarTimeSort(mode); });
    await act(async () => { await refresh(); });
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const recentLinks = () =>
      [...host.querySelectorAll<HTMLAnchorElement>('[data-ui-placement="core/navigation.conversation-recent-section"] a[href^="/persona/"]')];
    const recentIds = () => recentLinks().map((a) => a.getAttribute("href")?.replace("/persona/", ""));

    // Stabilized time sorting puts newer unread/active chats strictly ahead of stale conversation_order items.
    expect(recentIds()).toEqual(["unread-dec18", "mid-dec18", "old-dec15"]);
    // Manual drag-arrange is cleanly disabled while stabilized time sorting is active.
    expect(host.querySelectorAll("[data-arrange-row]").length).toBe(0);

    // Row menu also hides Move up / Move down / Use activity time while stabilized time sorting is active.
    const midRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/mid-dec18"]')!;
    act(() => { midRow.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    const menuText = () => document.querySelector('[role="menu"]')?.textContent ?? "";
    expect(menuText()).toContain(t("conversation-menu.rename"));
    expect(menuText()).not.toContain(t("conversation-order.menu_move_up"));
    expect(menuText()).not.toContain(t("conversation-order.menu_move_down"));
    expect(menuText()).not.toContain(t("conversation-order.order_reset"));

    // Close menu and turn stabilized time sorting off: manual order, drag handles, and row menu step items return.
    act(() => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    act(() => { setSidebarTimeSort("off"); });
    await flush();
    expect(recentIds()).toEqual(["old-dec15", "mid-dec18", "unread-dec18"]);
    expect(host.querySelectorAll("[data-arrange-row]").length).toBe(3);

    const midRowOff = host.querySelector<HTMLAnchorElement>('a[href="/persona/mid-dec18"]')!;
    act(() => { midRowOff.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    expect(menuText()).toContain(t("conversation-order.menu_move_up"));
    expect(menuText()).toContain(t("conversation-order.menu_move_down"));
    expect(menuText()).toContain(t("conversation-order.order_reset"));
  });

  it("includes non-empty conversation_order in SidebarRowDisplayMenu Reset to defaults with Undo, failure rollback, and stale-undo guard (#35503)", async () => {
    const writes: unknown[] = [];
    let failPut = false;
    let assistantBody: AssistantInfo = {
      manager: "assistant",
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversation_order: ["old-dec15", "mid-dec18"],
      conversations: [
        conversation("main", "Persona"),
        conversation("old-dec15", "Old Dec 15", { updated_at: "2026-12-15T10:00:00Z" }),
        conversation("mid-dec18", "Mid Dec 18", { updated_at: "2026-12-18T15:08:00Z" }),
      ],
    };

    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const path = new URL(url, "http://x").pathname;
      if (path === "/api/v1/assistant" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Partial<AssistantInfo>;
        writes.push(body);
        if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
        assistantBody = { ...assistantBody, ...body };
        return Promise.resolve(new Response(JSON.stringify(assistantBody), { headers: { "Content-Type": "application/json" } }));
      }
      const body = path === "/api/v1/assistant"
        ? assistantBody
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] }
        : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    await act(async () => { await refresh(); });
    const anchor = document.createElement("button");
    document.body.append(anchor);
    const renderMenu = () => act(() => {
      root.render(
        <>
          <SidebarRowDisplayMenu anchor={anchor} onClose={() => {}} />
          <Toasts />
        </>,
      );
    });
    const findItem = (text: string) =>
      [...document.body.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]')].find((b) => b.textContent?.includes(text));
    const findToastBtn = (label: string) =>
      [...document.body.querySelectorAll<HTMLButtonElement>('[aria-live="polite"] button')].find((b) => b.textContent?.trim() === label);

    // 1. Even in off mode with all display prefs at default, non-empty conversation_order enables Reset to defaults.
    renderMenu();
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(false);

    // Clicking Reset to defaults clears conversation_order and disables Reset; Undo restores it.
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    await flush();
    expect(writes).toEqual([{ conversation_order: [] }]);
    expect(getState().assistant?.conversation_order).toEqual([]);
    renderMenu();
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(true);

    const firstUndo = findToastBtn(t("sidebar-display.undo"));
    expect(firstUndo).toBeDefined();
    await act(async () => { firstUndo!.click(); });
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_order: ["old-dec15", "mid-dec18"] });
    expect(getState().assistant?.conversation_order).toEqual(["old-dec15", "mid-dec18"]);

    // 2. With stabilized time sorting enabled, failed conversation_order write leaves local settings untouched.
    act(() => { setSidebarTimeSort("hour"); });
    renderMenu();
    expect(findItem(t("sidebar-display.reset"))?.disabled).toBe(false);

    failPut = true;
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    await flush();
    expect(getSidebarTimeSort()).toBe("hour");
    expect(getState().assistant?.conversation_order).toEqual(["old-dec15", "mid-dec18"]);

    // When it succeeds, Reset to defaults clears both timeSort and conversation_order, and Undo restores both.
    failPut = false;
    renderMenu();
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    await flush();
    expect(getSidebarTimeSort()).toBe("off");
    expect(getState().assistant?.conversation_order).toEqual([]);

    const displayUndo = findToastBtn(t("sidebar-display.undo"));
    expect(displayUndo).toBeDefined();
    await act(async () => { displayUndo!.click(); });
    await flush();
    expect(getSidebarTimeSort()).toBe("hour");
    expect(getState().assistant?.conversation_order).toEqual(["old-dec15", "mid-dec18"]);

    // 3. Stale Undo guard: if a newer conversation_order is saved after Reset to defaults, Undo must not overwrite it.
    renderMenu();
    await act(async () => { findItem(t("sidebar-display.reset"))!.click(); });
    await flush();
    expect(getState().assistant?.conversation_order).toEqual([]);
    const writeCountBeforeStaleUndo = writes.length;
    act(() => { patchAssistant({ conversation_order: ["mid-dec18", "old-dec15"] }); });
    const staleUndo = findToastBtn(t("sidebar-display.undo"));
    expect(staleUndo).toBeDefined();
    await act(async () => { staleUndo!.click(); });
    await flush();
    expect(writes.length).toBe(writeCountBeforeStaleUndo);
    expect(getState().assistant?.conversation_order).toEqual(["mid-dec18", "old-dec15"]);
    expect(document.body.textContent).toContain(t("conversation-order.order_undo_stale"));

    anchor.remove();
  });

  it("gates Recent order items inside ConversationRowMenu itself whenever Steady time sorting is active (#35503)", () => {
    const anchor = document.createElement("button");
    document.body.append(anchor);
    const chats = [
      conversation("chat-a", "Chat A", { updated_at: "2026-12-18T15:00:00Z" }),
      conversation("chat-b", "Chat B", { updated_at: "2026-12-18T17:00:00Z" }),
    ];
    let captured: ConversationRowMenuViewProps | null = null;
    const renderRowMenu = () => act(() => {
      root.render(
        <ConversationRowMenu
          s={chats[0]!}
          main={false}
          anchor={anchor}
          onClose={() => {}}
          order={chats}
          deps={{ canDelete: false, renderView: (props) => { captured = props; return null; } }}
        />,
      );
    });

    setSidebarTimeSort("day");
    renderRowMenu();
    expect(captured!.items.map((item) => item.key)).not.toContain("move-up");
    expect(captured!.items.map((item) => item.key)).not.toContain("move-down");

    setSidebarTimeSort("off");
    renderRowMenu();
    expect(captured!.items.map((item) => item.key)).toContain("move-up");
    expect(captured!.items.map((item) => item.key)).toContain("move-down");

    anchor.remove();
  });
});
