// @vitest-environment jsdom
// Collapsible pinned tag groups in the desktop left Sidebar, backed by assistant.conversation_tag_filters.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  const css = ((globalThis as { CSS?: Partial<typeof CSS> }).CSS ??= {});
  css.escape ??= (s: string) => s.replace(/[^\w-]/g, (c) => `\\${c}`);
});

import { initI18n, t } from "../i18n";
import { CODE_PROJECTS_LABS_KEY, CODE_PROJECTS_VIEW_KEY } from "../lib/code-projects-preferences";
import { tagGroupFoldKey } from "../lib/conversation-tag-groups";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree } from "../lib/direction-tree";
import { getFeedState, type TaskPlan } from "../lib/feed";
import { setRecentCount } from "../lib/sidebar-recent";
import { getState, refresh, reset, upsertSession } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { Sidebar } from "./Sidebar";
import { HOLD_MS } from "./assistant/hold-arrange";
import { preloadHoldArrange } from "./assistant/hold-arrange-trigger";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-01T10:00:00Z";
const conv = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: AT,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;
let assistantBody: AssistantInfo;
let plansBody: Record<string, TaskPlan>;
let writes: unknown[];
let failPut: boolean;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const groupEl = (tag: string) => host.querySelector<HTMLElement>(`[data-tag-group="${CSS.escape(tag)}"]`);
const groupToggle = (tag: string) => groupEl(tag)?.querySelector<HTMLButtonElement>("button[aria-expanded]") ?? null;
const groupLinks = (tag: string) => [...(groupEl(tag)?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])]
  .filter((a) => !a.closest("[inert]"))
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1]);
const allSidebarChatLinks = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]')]
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1])
  .filter((id): id is string => Boolean(id) && id !== "new");
const setInput = (input: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  localStorage.clear();
  setRecentCount(5);
  await initI18n("zh-Hans");
  writes = [];
  failPut = false;
  plansBody = {};
  assistantBody = {
    machine_id: "hub",
    main: "main",
    leaders: ["lead-1"],
    conversation_tag_filters: null,
    conversations: [
      conv("main", "Persona", { updated_at: "2026-12-01T10:10:00Z" }),
      conv("lead-1", "Pinned direction", { tags: ["planning"], updated_at: "2026-12-01T10:09:00Z" }),
      conv("c-both", "Roadmap & travel", { tags: ["trip", "planning"], updated_at: "2026-12-01T10:08:00Z" }),
      conv("c-plan", "Quarterly plan", { tags: ["planning"], state: "unread", status: "done", updated_at: "2026-12-01T10:07:00Z" }),
      conv("c-trip", "Kyoto itinerary", { tags: ["trip"], updated_at: "2026-12-01T10:06:00Z" }),
      conv("c-plain", "General chat", { updated_at: "2026-12-01T10:05:00Z" }),
      conv("c-archived", "Old trip", { tags: ["trip"], archived: true, updated_at: "2026-12-01T10:04:00Z" }),
    ],
  };
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    const path = new URL(url, "http://hub.example.com").pathname;
    if (path === "/api/v1/assistant" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as Partial<AssistantInfo>;
      writes.push(body);
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      assistantBody = { ...assistantBody, ...body };
      return Promise.resolve(Response.json(assistantBody));
    }
    if (path === "/api/v1/assistant") return Promise.resolve(Response.json(assistantBody));
    if (path === "/api/v1/assistant/conversations/main/feed") return Promise.resolve(Response.json({ items: [], plans: plansBody, task_cards: [] }));
    if (path === "/api/v1/machines") return Promise.resolve(Response.json({ machines: [{ id: "hub", name: "Hub", online: true }] }));
    return Promise.resolve(Response.json({}));
  }));
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  await act(async () => { await vi.dynamicImportSettled(); });
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  getFeedState().plans = {};
  delete getFeedState().feeds["main"];
  delete getFeedState().taskCards["main"];
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function showSidebar(route: Parameters<typeof Sidebar>[0]["route"] = { name: "home" }) {
  act(() => root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

async function renderSidebar(route?: Parameters<typeof Sidebar>[0]["route"]) {
  await act(() => refresh());
  await showSidebar(route);
}

describe("Sidebar Recent keeps the open conversation in view", () => {
  const row = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`);
  const recentIds = () => [...(host.querySelector('a[href="/history"]')?.parentElement
    ?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])].map((a) => a.pathname.split("/").at(-1));
  const toggle = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
    .find((button) => button.textContent === label);
  const top = ["recent-a", "recent-b", "recent-c", "recent-d", "recent-e"];
  const overflow = () => {
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona"),
      conv("lead-1", "Pinned direction"),
      conv("tagged", "Tagged chat", { tags: ["trip"] }),
      ...top.map((id) => conv(id, id)),
      conv("older", "Older chat", { updated_at: "2026-11-01T10:00:00Z" }),
    ];
  };

  it("opens both folds for each selected older chat and restores the five rows on departure", async () => {
    overflow();
    assistantBody.conversations.push(conv("older-2", "Another older chat", { updated_at: "2026-10-01T10:00:00Z" }));
    plansBody = { review: { id: "review", conversation: "older", state: "open", created_at: AT, tasks: [] } };
    localStorage.setItem("fold:persona", "1");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");

    await showSidebar({ name: "persona", sid: "older" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(recentIds()).toEqual(["older", ...top]);
    expect(host.querySelector("[data-direction-counts]")?.textContent).toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect(localStorage.getItem("fold:persona")).toBe("1");
    expect(localStorage.getItem("fold:recent-chats")).toBe("1");

    act(() => toggle(t("sidebar.recent_chats"))!.click());
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle(t("sidebar.persona_chats"))!.click());
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");
    await showSidebar({ name: "persona", sid: "older-2" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older-2")?.getAttribute("aria-current")).toBe("page");
    expect(recentIds()).toEqual(["older-2", ...top]);

    await showSidebar({ name: "persona", sid: top[0] });
    expect(recentIds()).toEqual(top);
    expect(row("older")).toBeNull();
    expect(row(top[0])?.getAttribute("aria-current")).toBe("page");
    expect(host.querySelector("[data-direction-counts]")).toBeNull();
    expect(writes).toEqual([]);
  });

  it("leaves the main chat, compose, pinned directions, pinned tags, and the top five in their existing places", async () => {
    overflow();
    await renderSidebar();
    for (const sid of ["main", "lead-1", "tagged", top[4]!]) {
      await showSidebar({ name: "persona", sid });
      expect(recentIds()).toEqual(top);
      if (sid !== "main") expect(host.querySelectorAll(`a[href="/persona/${sid}"][aria-current="page"]`)).toHaveLength(1);
    }
    await showSidebar({ name: "persona-new" });
    expect(recentIds()).toEqual(top);
  });

  it.each([
    { id: "task", extra: { origin: "task" }, fromStore: false, withDirection: true },
    { id: "background", extra: { origin: "task" }, fromStore: false, withDirection: false },
    { id: "archived", extra: { archived: true }, fromStore: true, withDirection: true },
    { id: "archived", extra: { archived: true }, fromStore: false, withDirection: false },
  ])("shows the open $id chat with an empty Recent list (live only: $fromStore, grouped: $withDirection)", async ({ id, extra, fromStore, withDirection }) => {
    const selected = conv(id, "Opened from history", extra);
    if (!withDirection) assistantBody.leaders = [];
    if (id === "background") assistantBody.background_supervisor = id;
    assistantBody.conversations = [conv("main", "Persona"), ...(withDirection ? [conv("lead-1", "Pinned direction")] : [])];
    if (!fromStore) assistantBody.conversations.push(selected);
    await renderSidebar({ name: "persona", sid: id });
    if (fromStore) {
      expect(row(id)).toBeNull();
      await act(async () => { upsertSession(selected); });
    }
    expect(recentIds()).toEqual([id]);
    expect(row(id)?.getAttribute("aria-current")).toBe("page");
    expect(row(id)?.hasAttribute("data-arrange-row")).toBe(false);
    await showSidebar({ name: "persona" });
    expect(row(id)).toBeNull();
  });

  it("reveals a folded Code projects row in Other and shows a filtered task in Recent", async () => {
    overflow();
    assistantBody.conversations.push(conv("task", "Scheduled task chat", { origin: "task" }));
    localStorage.setItem(CODE_PROJECTS_LABS_KEY, "1");
    localStorage.setItem(CODE_PROJECTS_VIEW_KEY, "1");
    localStorage.setItem("fold:agents", "1");
    localStorage.setItem("fold:code-projects-other", "1");
    await renderSidebar({ name: "persona", sid: "older" });
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[data-code-project-other]")).toBeTruthy();
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(toggle(t("sidebar.recent_chats"))).toBeUndefined();
    expect(localStorage.getItem("fold:agents")).toBe("1");

    await showSidebar({ name: "persona", sid: "task" });
    expect(recentIds()).toEqual(["task"]);
    expect(row("task")?.getAttribute("aria-current")).toBe("page");
    expect(row("task")?.closest("[data-code-project-other]")).toBeNull();
  });

  it("keeps the open older chat's standard menu actions available", async () => {
    overflow();
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    act(() => { older.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    const menu = document.querySelector('[role="menu"]');
    expect(menu?.textContent).toContain(t("conversation-menu.rename"));
    expect(menu?.textContent).toContain(t("conversation-menu.archive"));
    expect(menu?.textContent).toContain(t("conversation-menu.make_leader"));
    expect(menu?.textContent).not.toContain(t("conversation-order.menu_move_up"));
  });

  it("keeps reorder gestures and order writes on the ordinary rows", async () => {
    overflow();
    assistantBody.conversation_tag_filters = null;
    assistantBody.conversation_order = [...top];
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    expect(older.hasAttribute("data-arrange-row")).toBe(false);
    expect(row("recent-a")?.dataset.arrangeRow).toBe("recent-a");
    preloadHoldArrange();
    await flush();
    const hit = vi.fn((): Element => older);
    const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
    Object.defineProperty(document, "elementFromPoint", { configurable: true, value: hit });
    const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, {
      bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1,
    }));
    vi.useFakeTimers();
    try {
      act(() => {
        pointer(older, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
      });
      expect(older.hasAttribute("data-arrange-lifted")).toBe(false);
      act(() => pointer(window, "pointerup"));
      act(() => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
      });
      expect(row("recent-a")?.hasAttribute("data-arrange-lifted")).toBe(true);
      expect(older.hasAttribute("data-arrange-over")).toBe(false);
      await act(async () => { pointer(window, "pointerup"); await vi.runOnlyPendingTimersAsync(); });
      expect(writes).toEqual([]);
      expect(getState().assistant?.conversation_order).toEqual(top);

      hit.mockReturnValue(row("recent-c")!);
      await act(async () => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
        pointer(window, "pointerup");
        await vi.runOnlyPendingTimersAsync();
      });
      expect(writes).toEqual([{ conversation_order: ["recent-b", "recent-c", "recent-a", "recent-d", "recent-e", "tagged", "older"] }]);
    } finally {
      vi.useRealTimers();
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
    }
  });
});

describe("Sidebar collapsible pinned tag groups", () => {
  it("keeps the history footer in Recent when tags group every recent chat", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversations = assistantBody.conversations.filter((c) => c.session_id !== "c-plain");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();

    const recent = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent === t("sidebar.recent_chats"))!;
    const help = () => host.querySelector(`button[aria-label="${t("ui-atoms.about", { name: t("sidebar.recent_chats") })}"]`);
    expect(recent.getAttribute("aria-expanded")).toBe("false");
    expect(help()).toBeNull();
    expect(host.querySelector('a[href="/history"]')).toBeNull();
    expect(groupLinks("trip")).toContain("c-trip");
    act(() => recent.click());
    const footer = host.querySelector<HTMLAnchorElement>('a[href="/history"]')!;
    expect(footer.textContent).toContain(t("sidebar.view_all_chats"));
    expect(footer.parentElement!.children).toHaveLength(1);
    expect(footer.closest("[data-tag-group]")).toBeNull();
    expect(recent.parentElement!.parentElement!.contains(help())).toBe(true);
  });

  it("renders no tag groups by default when conversation_tag_filters is null, empty, or unsupported", async () => {
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(allSidebarChatLinks()).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);

    assistantBody.conversation_tag_filters = [];
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);

    delete assistantBody.conversation_tag_filters;
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(host.querySelector(`button[aria-label="${t("sidebar.tag_groups_customize")}"]`)).toBeNull();
  });

  it("groups conversations by first matching pinned tag, preserves main/leaders/ungrouped, and handles empty groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip", "reading"];
    await renderSidebar();

    expect([...host.querySelectorAll<HTMLElement>("[data-tag-group]")].map((el) => el.dataset.tagGroup)).toEqual(["planning", "trip", "reading"]);
    // c-both carries ["trip", "planning"] -> appears ONLY in "planning" (first pinned match), never duplicated.
    expect(groupLinks("planning")).toEqual(["c-both", "c-plan"]);
    expect(groupLinks("trip")).toEqual(["c-trip"]);
    // Empty pinned group starts collapsed with count 0; clicking expands to show quiet empty copy.
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupEl("reading")?.textContent).toContain("0");
    act(() => groupToggle("reading")!.click());
    await flush();
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupEl("reading")?.textContent).toContain(t("conversation-tag-filters.tag_group_empty"));

    // Main chat stays pinned, leader stays in Pinned, archived stays hidden, ungrouped chat stays in Recent, and no chat id duplicates.
    expect(host.querySelector('a[aria-description="Persona 主对话"]')).not.toBeNull();
    const visibleIds = allSidebarChatLinks();
    expect(visibleIds).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);
    expect(new Set(visibleIds).size).toBe(visibleIds.length);
  });

  it("includes older tagged conversations beyond recentCount inside their pinned tag group", async () => {
    setRecentCount(5);
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      conv("u6", "Recent 6", { updated_at: "2026-12-01T10:11:00Z" }),
      conv("c-old-trip", "Archived-age trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    await renderSidebar();
    // c-old-trip is older than the 5-chat Recent window, yet stays visible under its pinned tag group.
    expect(groupLinks("trip")).toEqual(["c-old-trip"]);
    // Recent holds the 5 newest ungrouped chats (u1..u5), capping u6.
    expect(allSidebarChatLinks()).toEqual(["c-old-trip", "u1", "u2", "u3", "u4", "u5"]);
  });

  it("tallies only drawn chats in Persona chats header: excludes hidden truncated ungrouped chats while counting older pinned-group chats", async () => {
    setRecentCount(5);
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Visible Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Visible Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Visible Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Visible Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Visible Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      // Truncated beyond recentCount and not in any pinned tag group -> never drawn in sidebar.
      conv("u6", "Hidden Ungrouped", { state: "unread", status: "done", updated_at: "2026-12-01T10:11:00Z" }),
      // Older than recentCount, but rendered inside the pinned "trip" group -> must stay counted.
      conv("c-old-trip", "Older Pinned Trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    plansBody = {
      pVisibleRecent: { id: "pVisibleRecent", conversation: "u1", state: "open", created_at: AT, tasks: [] },
      pHiddenUngrouped: { id: "pHiddenUngrouped", conversation: "u6", state: "open", created_at: AT, tasks: [] },
      pOldPinnedTag: { id: "pOldPinnedTag", conversation: "c-old-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    expect(host.querySelector('a[href="/persona/u6"]')).toBeNull();
    expect(host.querySelector('a[href="/persona/u1"]')).not.toBeNull();
    expect(host.querySelector('a[href="/persona/c-old-trip"]')).not.toBeNull();

    // Header must count u1 (visible Recent) + c-old-trip (drawn in pinned group) = 2, excluding hidden u6.
    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));

    // Folding Recent hides u1 -> header drops to 1 (c-old-trip only).
    const recentToggle = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent?.includes(t("sidebar.recent_chats")))!;
    act(() => recentToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));
  });

  it("excludes folded pinned tag groups from Persona chats header tally and restores them on expand or active-chat reveal", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    plansBody = {
      pPlan: { id: "pPlan", conversation: "c-plan", state: "open", created_at: AT, tasks: [] },
      pTrip: { id: "pTrip", conversation: "c-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    const groupNeedsYouTally = (tag: string) => groupEl(tag)?.querySelector('[data-testid="state-tally"] [data-state="needs_you"]')?.textContent ?? null;

    // Both groups expanded: header counts c-plan + c-trip = 2; neither group shows a folded tally.
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
    expect(groupNeedsYouTally("planning")).toBeNull();

    // Fold "planning": its rows hide, its own heading shows needs_you=1, and Persona chats header drops to 1 (c-trip only).
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupLinks("planning")).toEqual([]);
    expect(groupNeedsYouTally("planning")).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Folding the whole Persona chats section still preserves the folded UnreadTally for hidden unread chats (c-plan).
    const personaToggle = [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")].find((b) => b.textContent?.includes(t("sidebar.persona_chats")))!;
    act(() => personaToggle.click());
    await flush();
    expect(personaToggle.getAttribute("aria-expanded")).toBe("false");
    expect(personaToggle.parentElement?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");
    act(() => personaToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Re-expanding "planning" hides its folded tally and restores Persona chats header to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupLinks("planning")).toEqual(["lead-1", "c-both", "c-plan"]);
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));

    // Fold "planning" again, then navigate to c-plan: active-chat reveal opens the group without overwriting localStorage
    // and immediately restores Persona chats header tally to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-plan" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
  });

  it("persists collapse/expand state to localStorage, shows folded unread tally, and auto-reveals active chat", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    await renderSidebar();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    act(() => groupToggle("planning")!.click());
    await flush();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    // Folded group shows its unread tally (c-plan is unread).
    expect(groupEl("planning")?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");

    // Remount keeps "planning" folded from localStorage.
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");

    // Navigating to a conversation inside the folded group opens it without overwriting localStorage.
    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-both" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
  });

  it("respects custom conversation_order within tag groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversation_order = ["c-plan", "c-both"];
    await renderSidebar();
    expect(groupLinks("planning")).toEqual(["c-plan", "c-both"]);
  });

  it("lets the user pin, reorder, add, remove, handle failed saves, and reset tag groups from the sidebar editor", async () => {
    await renderSidebar();
    const editBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.tag_groups_customize")}"]`)!;
    expect(editBtn).not.toBeNull();

    act(() => editBtn.click());
    await flush();
    const editor = () => host.querySelector<HTMLElement>("[data-sidebar-tag-groups-editor]");
    expect(editor()).not.toBeNull();

    // Quick-pin an existing in-use tag ("trip").
    const quickPinTrip = editor()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-tag-filters.pin_tag", { tag: "trip" })}"]`)!;
    act(() => quickPinTrip.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_tag_filters: ["trip"] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);

    // Add a custom exact tag ("planning") via input form.
    const input = editor()!.querySelector<HTMLInputElement>("input")!;
    act(() => setInput(input, "planning"));
    act(() => input.closest("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_tag_filters: ["trip", "planning"] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);
    expect(groupLinks("planning")).toEqual(["c-plan"]);

    // Reorder "planning" above "trip" -> c-both moves to "planning" (first matching pinned tag).
    const moveUp = editor()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-tag-filters.move_up", { tag: "planning" })}"]`)!;
    act(() => moveUp.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_tag_filters: ["planning", "trip"] });
    expect(groupLinks("planning")).toEqual(["c-both", "c-plan"]);
    expect(groupLinks("trip")).toEqual(["c-trip"]);

    // Failed save rolls back optimistic state cleanly.
    failPut = true;
    const removeTripFail = editor()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-tag-filters.remove", { tag: "trip" })}"]`)!;
    act(() => removeTripFail.click());
    await flush();
    expect(groupEl("trip")).not.toBeNull();
    failPut = false;

    // Remove "trip" -> only "planning" remains pinned.
    const removeTrip = editor()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-tag-filters.remove", { tag: "trip" })}"]`)!;
    act(() => removeTrip.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_tag_filters: ["planning"] });
    expect(groupEl("trip")).toBeNull();

    // Reset restores automatic null mode -> tag groups disappear.
    const resetBtn = [...editor()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("conversation-tag-filters.reset"))!;
    act(() => resetBtn.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_tag_filters: null });
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);

    // Close editor with Done.
    const doneBtn = [...editor()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("conversation-tag-filters.done"))!;
    act(() => doneBtn.click());
    await flush();
    expect(editor()).toBeNull();
  });

  it("localizes tag group copy in en, zh-Hans, and ja", async () => {
    assistantBody.conversation_tag_filters = ["reading"];
    await renderSidebar();
    for (const [lang, expectedEmpty] of [
      ["en", "No chats with this tag"],
      ["zh-Hans", "暂无该标签对话"],
      ["ja", "このタグのチャットはありません"],
    ] as const) {
      await initI18n(lang);
      act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
      await flush();
      if (groupToggle("reading")?.getAttribute("aria-expanded") === "false") {
        act(() => groupToggle("reading")!.click());
        await flush();
      }
      expect(groupEl("reading")?.textContent).toContain(expectedEmpty);
    }
  });
});
