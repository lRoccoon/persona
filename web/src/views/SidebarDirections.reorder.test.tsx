// @vitest-environment jsdom
import { act } from "react";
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
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionSessions } from "../lib/direction-sessions";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { getState, refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { ConversationRowMenu, type ConversationRowMenuViewProps } from "./ConversationRowMenu";
import { Sidebar } from "./Sidebar";
import { SidebarDirectionsSection } from "./SidebarDirections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const conversation = (session_id: string, title: string): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: "2026-11-10T09:00:00Z",
});

const TREE: DirectionTree = {
  directions: [
    {
      id: "lead-a",
      name: "Alpha",
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      running: true,
      tasks: [{ id: "t-1", title: "Task one", state: "working", agents: [] }],
    },
    { id: "lead-b", name: "Beta", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
    { id: "lead-c", name: "Gamma", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
  ],
};

function makeDataTransfer() {
  const data = new Map<string, string>();
  return {
    effectAllowed: "all",
    dropEffect: "none",
    setData: (type: string, val: string) => { data.set(type, val); },
    getData: (type: string) => data.get(type) ?? "",
    types: [] as string[],
  };
}

function dragEvent(type: string, opts: { clientY?: number; dataTransfer?: ReturnType<typeof makeDataTransfer> } = {}) {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(ev, "clientY", { value: opts.clientY ?? 0 });
  Object.defineProperty(ev, "dataTransfer", { value: opts.dataTransfer ?? makeDataTransfer() });
  return ev;
}

function mockBox(el: HTMLElement, top: number, height: number) {
  vi.spyOn(el, "getBoundingClientRect").mockReturnValue({
    top,
    bottom: top + height,
    height,
    left: 0,
    right: 220,
    width: 220,
    x: 0,
    y: top,
    toJSON: () => ({}),
  });
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  screen.narrow = false;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  resetDirectionSessions();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("SidebarDirectionsSection direct drag-and-drop reordering", () => {
  const entries = [
    { id: "lead-a", conversation: conversation("lead-a", "Alpha") },
    { id: "lead-b", conversation: conversation("lead-b", "Beta") },
    { id: "lead-c", conversation: conversation("lead-c", "Gamma") },
  ];

  function renderControlled(opts: {
    list?: typeof entries;
    onReorder?: (order: string[]) => void;
    hover?: (k: string | null) => void;
    onClickRow?: (id: string) => void;
  } = {}) {
    const hover = opts.hover ?? vi.fn();
    const onReorder = opts.onReorder;
    const list = opts.list ?? entries;
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={list}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => (leading) => (
            <div className="flex items-center">
              {leading}
              <a
                href={`/persona/${d.id}`}
                draggable={false}
                onClick={(e) => {
                  e.preventDefault();
                  opts.onClickRow?.(d.id);
                }}
              >
                {d.conversation?.title}
              </a>
            </div>
          )}
          reg={() => () => {}}
          hover={hover}
          go={() => (e) => e.preventDefault()}
          directionTree={TREE}
          agentSessions={[]}
          onReorder={onReorder}
        />,
      );
    });
    return { hover };
  }

  it("supports dragging to top (upper half), middle, and bottom (lower half) with accent line and dimming", () => {
    const onReorder = vi.fn();
    const hover = vi.fn();
    renderControlled({ onReorder, hover });

    const itemA = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-a"]')!;
    const itemB = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-b"]')!;
    const itemC = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-c"]')!;
    const handleA = host.querySelector<HTMLElement>('[data-direction-drag-handle="lead-a"]')!;
    const handleC = host.querySelector<HTMLElement>('[data-direction-drag-handle="lead-c"]')!;
    mockBox(itemA, 0, 40);
    mockBox(itemB, 40, 40);
    mockBox(itemC, 80, 40);

    // 1. Drag lead-a to lower half of lead-c (move to bottom).
    const dt1 = makeDataTransfer();
    act(() => { handleA.dispatchEvent(dragEvent("dragstart", { dataTransfer: dt1 })); });
    expect(hover).toHaveBeenCalledWith(null);
    expect(itemA.className).toContain("opacity-50");
    expect(itemA.hasAttribute("data-direction-dragging")).toBe(true);

    act(() => { itemC.dispatchEvent(dragEvent("dragover", { clientY: 112, dataTransfer: dt1 })); });
    expect(itemC.querySelector('[data-direction-drop-line="after"]')).not.toBeNull();
    expect(itemC.querySelector('[data-direction-drop-line="before"]')).toBeNull();

    act(() => { itemC.dispatchEvent(dragEvent("drop", { clientY: 112, dataTransfer: dt1 })); });
    expect(onReorder).toHaveBeenLastCalledWith(["lead-b", "lead-c", "lead-a"]);
    expect(itemA.hasAttribute("data-direction-dragging")).toBe(false);
    expect(host.querySelector("[data-direction-drop-line]")).toBeNull();

    // 2. Drag lead-c to upper half of lead-a (move to top).
    const dt2 = makeDataTransfer();
    act(() => { handleC.dispatchEvent(dragEvent("dragstart", { dataTransfer: dt2 })); });
    act(() => { itemA.dispatchEvent(dragEvent("dragover", { clientY: 8, dataTransfer: dt2 })); });
    expect(itemA.querySelector('[data-direction-drop-line="before"]')).not.toBeNull();
    act(() => { itemA.dispatchEvent(dragEvent("drop", { clientY: 8, dataTransfer: dt2 })); });
    expect(onReorder).toHaveBeenLastCalledWith(["lead-c", "lead-a", "lead-b"]);

    // 3. Drag lead-a to lower half of lead-b (move to middle).
    const dt3 = makeDataTransfer();
    act(() => { handleA.dispatchEvent(dragEvent("dragstart", { dataTransfer: dt3 })); });
    act(() => { itemB.dispatchEvent(dragEvent("dragover", { clientY: 70, dataTransfer: dt3 })); });
    expect(itemB.querySelector('[data-direction-drop-line="after"]')).not.toBeNull();
    act(() => { itemB.dispatchEvent(dragEvent("drop", { clientY: 70, dataTransfer: dt3 })); });
    expect(onReorder).toHaveBeenLastCalledWith(["lead-b", "lead-a", "lead-c"]);
  });

  it("resets drag state cleanly on dragend cancel without calling onReorder", () => {
    const onReorder = vi.fn();
    renderControlled({ onReorder });
    const itemA = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-a"]')!;
    const itemC = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-c"]')!;
    const handleA = host.querySelector<HTMLElement>('[data-direction-drag-handle="lead-a"]')!;
    mockBox(itemC, 80, 40);

    act(() => { handleA.dispatchEvent(dragEvent("dragstart")); });
    act(() => { itemC.dispatchEvent(dragEvent("dragover", { clientY: 110 })); });
    expect(itemC.querySelector('[data-direction-drop-line="after"]')).not.toBeNull();
    act(() => { handleA.dispatchEvent(dragEvent("dragend")); });
    expect(onReorder).not.toHaveBeenCalled();
    expect(itemA.hasAttribute("data-direction-dragging")).toBe(false);
    expect(host.querySelector("[data-direction-drop-line]")).toBeNull();
  });

  it("preserves normal row click and chevron disclosure, and ignores dragging inside expanded sub-todo rows", async () => {
    const onReorder = vi.fn();
    const onClickRow = vi.fn();
    renderControlled({ onReorder, onClickRow });

    const linkA = host.querySelector<HTMLAnchorElement>('a[href="/persona/lead-a"]')!;
    act(() => { linkA.click(); });
    expect(onClickRow).toHaveBeenCalledWith("lead-a");

    const chevronA = host.querySelector<HTMLButtonElement>('[data-direction="lead-a"] button[aria-expanded]')!;
    expect(chevronA.getAttribute("aria-expanded")).toBe("false");
    act(() => { chevronA.click(); });
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(chevronA.getAttribute("aria-expanded")).toBe("true");

    // Dragging starting on a chevron button is ignored.
    const btnDrag = dragEvent("dragstart");
    act(() => { chevronA.dispatchEvent(btnDrag); });
    expect(btnDrag.defaultPrevented).toBe(true);
    expect(host.querySelector("[data-direction-dragging]")).toBeNull();

    // Dragging on an expanded sub-todo link never starts a direction drag.
    const todoLink = host.querySelector<HTMLAnchorElement>('[data-direction="lead-a"] a[href="/todos?id=t-1"]')!;
    expect(todoLink).not.toBeNull();
    const itemB = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-b"]')!;
    mockBox(itemB, 40, 40);
    act(() => { todoLink.dispatchEvent(dragEvent("dragstart")); });
    act(() => { itemB.dispatchEvent(dragEvent("dragover", { clientY: 60 })); });
    act(() => { itemB.dispatchEvent(dragEvent("drop", { clientY: 60 })); });
    expect(onReorder).not.toHaveBeenCalled();
    expect(host.querySelector("[data-direction-drop-line]")).toBeNull();
  });

  it("does not enable dragging when only one pinned direction exists", () => {
    const onReorder = vi.fn();
    renderControlled({ list: [entries[0]], onReorder });
    expect(host.querySelector("[data-direction-drag-item]")).toBeNull();
    expect(host.querySelector("[data-direction-drag-handle]")).toBeNull();
  });
});

describe("Sidebar pinned chat drag integration and ConversationRowMenu fallback", () => {
  it("disables native link dragging on pinned SessionRow anchors and persists reordered leaders via PUT /assistant", async () => {
    const writes: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const path = new URL(url, "http://x").pathname;
      if (path === "/api/v1/assistant" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        writes.push(body);
        return Promise.resolve(new Response(JSON.stringify({
          machine_id: "hub",
          main: "main",
          leaders: body.leader_order,
          conversations: [conversation("main", "Persona"), conversation("lead-a", "Alpha"), conversation("lead-b", "Beta"), conversation("lead-c", "Gamma")],
        }), { headers: { "Content-Type": "application/json" } }));
      }
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders: ["lead-a", "lead-b", "lead-c"], conversations: [conversation("main", "Persona"), conversation("lead-a", "Alpha"), conversation("lead-b", "Beta"), conversation("lead-c", "Gamma")] }
        : path === "/api/v1/assistant/directions/tree" ? TREE
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    await act(() => refresh());
    act(() => { root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />); });
    await flush();

    // Native link drag is explicitly disabled on pinned row anchors so outer header owns drag-and-drop.
    const anchorA = host.querySelector<HTMLAnchorElement>('a[href="/persona/lead-a"]')!;
    expect(anchorA.getAttribute("draggable")).toBe("false");

    const handleA = host.querySelector<HTMLElement>('[data-direction-drag-handle="lead-a"]')!;
    const itemC = host.querySelector<HTMLElement>('[data-direction-drag-item="lead-c"]')!;
    mockBox(itemC, 80, 40);

    act(() => { handleA.dispatchEvent(dragEvent("dragstart")); });
    act(() => { itemC.dispatchEvent(dragEvent("dragover", { clientY: 112 })); });
    act(() => { itemC.dispatchEvent(dragEvent("drop", { clientY: 112 })); });
    await flush();

    expect(writes).toEqual([{ leader_order: ["lead-b", "lead-c", "lead-a"] }]);
    expect(getState().assistant?.leaders).toEqual(["lead-b", "lead-c", "lead-a"]);
  });

  it("shows Move up / Move down in pinned conversation row menu with boundary disabling and calls saveLeaderOrder", async () => {
    const saveMock = vi.fn().mockResolvedValue(undefined);
    const anchor = document.createElement("button");
    host.append(anchor);
    let captured: ConversationRowMenuViewProps | null = null;
    const renderMenu = (props: ConversationRowMenuViewProps) => {
      captured = props;
      return null;
    };

    const renderFor = (sid: string, leaderOrder?: string[]) => {
      act(() => {
        root.render(
          <ConversationRowMenu
            s={conversation(sid, sid)}
            main={false}
            leader
            anchor={anchor}
            onClose={vi.fn()}
            leaderOrder={leaderOrder}
            deps={{
              canDelete: false,
              saveLeaderOrder: saveMock,
              renderView: renderMenu,
            }}
          />,
        );
      });
    };

    // First item: Move up disabled, Move down enabled.
    renderFor("lead-a", ["lead-a", "lead-b", "lead-c"]);
    const firstUp = captured!.items.find((i) => i.key === "leader-move-up")!;
    const firstDown = captured!.items.find((i) => i.key === "leader-move-down")!;
    expect(firstUp.label).toBe(t("conversation-order.menu_move_up"));
    expect(firstUp.disabled).toBe(true);
    expect(firstDown.disabled).toBe(false);
    act(() => { void firstDown.onSelect(); });
    expect(saveMock).toHaveBeenLastCalledWith(["lead-b", "lead-a", "lead-c"]);

    // Last item: Move up enabled, Move down disabled.
    renderFor("lead-c", ["lead-a", "lead-b", "lead-c"]);
    const lastUp = captured!.items.find((i) => i.key === "leader-move-up")!;
    const lastDown = captured!.items.find((i) => i.key === "leader-move-down")!;
    expect(lastUp.disabled).toBe(false);
    expect(lastDown.disabled).toBe(true);
    act(() => { void lastUp.onSelect(); });
    expect(saveMock).toHaveBeenLastCalledWith(["lead-a", "lead-c", "lead-b"]);

    // Single pinned direction: no move items.
    renderFor("lead-a", ["lead-a"]);
    expect(captured!.items.some((i) => i.key === "leader-move-up" || i.key === "leader-move-down")).toBe(false);
  });
});
