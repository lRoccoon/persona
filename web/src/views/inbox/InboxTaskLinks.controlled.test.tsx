// @vitest-environment jsdom
// Controlled task links receive explicit data and route callbacks; default callers still use the store and router fallbacks.
import { act } from "react";
import type { MouseEvent as ReactMouseEvent } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import type { InboxItem } from "../../lib/inbox";
import type { Route } from "../../lib/router";
import { taskID, taskManagerID } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";
import { closeInboxTaskDialogs, InboxTaskDialogsHost } from "./InboxTaskDialogsHost";
import type { InboxTaskLinksProps } from "./InboxTaskLinks";

const mocks = vi.hoisted(() => ({
  useStore: vi.fn(),
  useKnownDefault: vi.fn(),
  href: vi.fn(),
  onLinkClick: vi.fn(),
}));

vi.mock("../../lib/store", async (original) => ({ ...await original<typeof import("../../lib/store")>(), useStore: mocks.useStore }));
vi.mock("../../lib/manager-choice", async (original) => ({ ...await original<typeof import("../../lib/manager-choice")>(), useKnownDefault: mocks.useKnownDefault }));
vi.mock("../../lib/router", async (original) => ({ ...await original<typeof import("../../lib/router")>(), href: mocks.href, onLinkClick: mocks.onLinkClick }));
vi.mock("../../ui/icons", () => ({ Icon: ({ name }: { name: string }) => <span data-icon={name} /> }));

const { InboxTaskLinks } = await import("./InboxTaskLinks");
const { t } = await import("../../i18n");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = {
  id: "event-controlled",
  source: "example",
  kind: "dm",
  account: "example-account",
  account_name: "Example",
  title: "A controlled inbox item",
  preview: "Open the linked work",
  count: 1,
  agent: { state: "drafted", todo_id: "todo-controlled", machine_id: "worker", session_id: "current" },
} as InboxItem;

const todo: Todo = {
  id: "todo-controlled",
  title: "Controlled task",
  created_at: "",
  updated_at: "",
  agents: [
    { machine_id: "worker", session_id: "previous", title: "Previous Agent", linked_at: "" },
    { machine_id: "worker", session_id: "current", title: "Current Agent", linked_at: "" },
  ],
  lineage: [{
    todo_id: "todo-controlled",
    machine: "worker",
    session_id: "current",
    agent: "Current Agent",
    current: true,
    started: "",
  }],
};

let host: HTMLDivElement;
let root: Root;
let resolveHref: Mock<(route: Route) => string>;
let onRouteClick: Mock<(event: ReactMouseEvent, route: Route) => void>;

const mount = async (props: Partial<InboxTaskLinksProps> = {}) => {
  await act(async () => root.render(<InboxTaskLinks item={item} {...props} />));
};
const links = () => [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];

beforeEach(() => {
  vi.clearAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  resolveHref = vi.fn((route) => route.name === "todos"
    ? `/panel/tasks/${route.id ?? ""}`
    : `/panel/sessions/${"mid" in route ? route.mid : ""}/${"sid" in route ? route.sid : ""}`);
  onRouteClick = vi.fn((event) => { event.preventDefault(); });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closeInboxTaskDialogs();
  vi.unstubAllGlobals();
});

describe("InboxTaskLinks with controlled data and navigation", () => {
  it("renders explicit tasks without calling default store or router singletons", async () => {
    await mount({ todos: [todo], defaultManager: "assistant", resolveHref, onRouteClick });

    const rendered = links();
    expect(rendered.map((link) => link.textContent)).toEqual([
      `${t("inbox-inboxdetail.legacy_linked_task")}Controlled task`,
      `${t("inbox-inboxdetail.linked_agent")}Current Agent`,
    ]);
    expect(rendered.map((link) => link.getAttribute("href"))).toEqual([
      "/panel/tasks/todo-controlled",
      "/panel/sessions/worker/current",
    ]);
    expect(host.textContent).not.toContain("Previous Agent");
    expect(mocks.useStore).not.toHaveBeenCalled();
    expect(mocks.useKnownDefault).not.toHaveBeenCalled();
    expect(mocks.href).not.toHaveBeenCalled();
    expect(mocks.onLinkClick).not.toHaveBeenCalled();
  });

  it("sends task and Agent route activation to the controlled callback", async () => {
    await mount({ todos: [todo], defaultManager: "assistant", resolveHref, onRouteClick });

    act(() => links()[0].click());
    expect(onRouteClick).toHaveBeenCalledWith(expect.any(Object), { name: "todos", id: "todo-controlled" });
    act(() => links()[1].click());
    expect(onRouteClick).toHaveBeenCalledWith(expect.any(Object), { name: "session", mid: "worker", sid: "current" });
    expect(mocks.onLinkClick).not.toHaveBeenCalled();
  });

  it("routes Leader session deep-links through controlled resolveHref and onRouteClick without store singletons", async () => {
    await mount({
      item: {
        ...item,
        agent: undefined,
        linked_tasks: [{
          id: taskID("task-ctrl-leader"),
          title: "Controlled Stage 3 task",
          phase: "working",
          via: "link",
          link_state: "confirmed",
          progress_state: "working",
          status_line: "Running controlled checks",
          leader_name: "Core Lead",
          leader_machine_id: "mac-studio",
          leader_session_id: "leader-42",
        }],
      },
      todos: [],
      defaultManager: "assistant",
      resolveHref,
      onRouteClick,
      scope: { manager: "assistant", tasksKernel: true, tasksInbox: true, personalTodos: false },
    });

    const leaderLink = host.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-ctrl-leader"]')!;
    expect(leaderLink).not.toBeNull();
    expect(leaderLink.getAttribute("href")).toBe("/panel/sessions/mac-studio/leader-42");
    act(() => leaderLink.click());
    expect(onRouteClick).toHaveBeenCalledWith(expect.any(Object), { name: "session", mid: "mac-studio", sid: "leader-42" });
    expect(mocks.useStore).not.toHaveBeenCalled();
    expect(mocks.useKnownDefault).not.toHaveBeenCalled();
    expect(mocks.href).not.toHaveBeenCalled();
    expect(mocks.onLinkClick).not.toHaveBeenCalled();
  });

  it("supports controlled refresh and rebind callbacks for projected links without calling store singletons", async () => {
    const onRefresh = vi.fn().mockResolvedValue(undefined);
    const onRebind = vi.fn();
    const calls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const path = new URL(input, location.origin).pathname;
      calls.push(`${init?.method ?? "GET"} ${path}`);
      return Response.json({ link: { id: "lnk_1", kind: "inbox_item", external_ref: `inbox:${item.id}`, role: "context", created_at: "", updated_at: "" } });
    }));
    const suggestedTask = { id: taskID("task-suggested"), title: "Candidate controlled task", phase: "working" as const, via: "link" as const, link_state: "suggested" as const };
    await mount({
      item: { ...item, agent: undefined, linked_tasks: [suggestedTask] },
      todos: [],
      defaultManager: "assistant",
      resolveHref,
      onRouteClick,
      scope: { manager: "assistant", tasksKernel: true, tasksInbox: true, personalTodos: false },
      onRefresh,
      onRebind,
    });

    const rebindBtn = host.querySelector<HTMLButtonElement>('[data-task-action="rebind"]')!;
    act(() => rebindBtn.click());
    expect(onRebind).toHaveBeenCalledWith(suggestedTask);

    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!;
    await act(async () => confirmBtn.click());
    expect(calls).toEqual(["POST /api/v1/tasks/task-suggested/inbox-items/event-controlled/confirm"]);
    expect(onRefresh).toHaveBeenCalledTimes(1);
    expect(mocks.useStore).not.toHaveBeenCalled();
    expect(mocks.useKnownDefault).not.toHaveBeenCalled();
  });

  it("uses item.manager when controlled scope omits optional manager across confirm, unlink, rebind, and refresh", async () => {
    const calls: { method: string; path: string; manager: string | null }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const path = new URL(input, location.origin).pathname;
      const method = init?.method ?? "GET";
      calls.push({ method, path, manager: new Headers(init?.headers).get("X-Persona-Manager") });
      if (path === "/api/v1/tasks") {
        return Response.json({
          tasks: [
            { id: taskID("task-work-sugg"), manager: taskManagerID("work"), title: "Work candidate", phase: "working", updated_at: "" },
            { id: taskID("task-work-target"), manager: taskManagerID("work"), title: "Work target", phase: "idle", updated_at: "" },
          ],
          counts: { open: 2, closed: 0, needs_you: 0 },
        });
      }
      if (method === "DELETE") return new Response(null, { status: 204 });
      if (method === "POST") {
        return Response.json({ link: { id: "lnk_w", kind: "inbox_item", external_ref: `inbox:${item.id}`, role: "context", created_at: "", updated_at: "" } });
      }
      return Response.json({ ...item, manager: undefined });
    }));

    const workItem: InboxItem = {
      ...item,
      manager: "work",
      agent: undefined,
      linked_tasks: [
        { id: taskID("task-work-sugg"), title: "Work candidate", phase: "working", via: "link", link_state: "suggested" },
      ],
    };
    const controlledProps: InboxTaskLinksProps = {
      item: workItem,
      todos: [],
      defaultManager: "assistant",
      resolveHref,
      onRouteClick,
      scope: { tasksKernel: true, tasksInbox: true, personalTodos: false },
    };

    // Confirm + dismiss in controlled InboxTaskLinks work without calling store singletons and carry item.manager="work".
    await act(async () => {
      root.render(<InboxTaskLinks {...controlledProps} />);
    });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-task-action="dismiss"]')!.click());
    expect(mocks.useStore).not.toHaveBeenCalled();
    expect(mocks.useKnownDefault).not.toHaveBeenCalled();

    // Now mount InboxTaskDialogsHost (which reads useInboxWorkScope inside the lazy dialog) and verify
    // rebind forwards item.manager="work" through managerOverride to listTasks, POST /rebind, and refreshInboxItem.
    mocks.useKnownDefault.mockReturnValue("assistant");
    mocks.useStore.mockImplementation(<T,>(selector: (state: { features: string[]; assistant?: undefined }) => T) =>
      selector({ features: [] }),
    );
    await act(async () => {
      root.render(
        <>
          <InboxTaskLinks {...controlledProps} />
          <InboxTaskDialogsHost />
        </>,
      );
    });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-task-action="rebind"]')!.click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="inbox-link-task-option"][data-task-id="task-work-target"]')).not.toBeNull();
    });
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-option"][data-task-id="task-work-target"]')!.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-submit"]')!.click());
    await vi.waitFor(() => {
      expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/rebind"))).toBe(true);
    });

    expect(calls).toEqual([
      { method: "POST", path: "/api/v1/tasks/task-work-sugg/inbox-items/event-controlled/confirm", manager: "work" },
      { method: "GET", path: "/api/v1/inbox/event-controlled", manager: "work" },
      { method: "DELETE", path: "/api/v1/tasks/task-work-sugg/inbox-items/event-controlled", manager: "work" },
      { method: "GET", path: "/api/v1/inbox/event-controlled", manager: "work" },
      { method: "GET", path: "/api/v1/tasks", manager: "work" },
      { method: "POST", path: "/api/v1/tasks/task-work-sugg/inbox-items/event-controlled/rebind", manager: "work" },
      { method: "GET", path: "/api/v1/inbox/event-controlled", manager: "work" },
    ]);
  });
});

describe("InboxTaskLinks default compatibility", () => {
  it("uses the default manager, store and router helpers when controlled props are absent", async () => {
    mocks.useKnownDefault.mockReturnValue("assistant");
    mocks.useStore.mockImplementation(<T,>(selector: (state: { todos: Todo[] }) => T) => selector({ todos: [todo] }));
    mocks.href.mockImplementation((route) => `/default/${route.name}`);
    mocks.onLinkClick.mockImplementation((event) => { event.preventDefault(); });

    await mount();

    expect(mocks.useKnownDefault).toHaveBeenCalled();
    expect(mocks.useStore).toHaveBeenCalledWith(expect.any(Function));
    expect(mocks.href).toHaveBeenCalledWith({ name: "todos", id: "todo-controlled" });
    expect(mocks.href).toHaveBeenCalledWith({ name: "session", mid: "worker", sid: "current" });
    expect(links().map((link) => link.getAttribute("href"))).toEqual(["/default/todos", "/default/session"]);

    act(() => links()[0].click());
    expect(mocks.onLinkClick).toHaveBeenCalledWith(expect.any(Object), { name: "todos", id: "todo-controlled" });
    expect(onRouteClick).not.toHaveBeenCalled();
  });
});
