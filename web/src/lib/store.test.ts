import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { managerHeaderFor } from "./manager-choice";
import { loadOlderClosed } from "../features/tasks/closed-history";
import { resetRoster, setRoster } from "./managers";
import { todoID } from "./ids-wire";
import { applyMachine, dropAnswered, endInteraction, getState, hubHas, larkOn, putTodo, refresh, refreshAssistant, refreshTodos, reset, setSpacesSupported } from "./store";
import type { TodoBoardProjection } from "./todo-board-wire";
import type { Session } from "./types";

const boardTodo = { id: todoID("projected"), title: "Projected to-do", created_at: "", updated_at: "" };
const emptyBoard: TodoBoardProjection = {
  status_groups: [],
  direction_groups: [],
  sidebar_tree: [],
  counts: {
    needs_you: 0, can_wait: 0, in_progress: 0, pending_review: 0, waiting: 0,
    todo: 0, someday: 0, done: 0, cancelled: 0, open_total: 0,
  },
};
const boardWithTodo: TodoBoardProjection = {
  ...emptyBoard,
  status_groups: [{ key: "todo", total_count: 1, visible_count: 1, entries: [{ todo_id: boardTodo.id }] }],
  counts: { ...emptyBoard.counts, todo: 1, open_total: 1 },
};

describe("待办 store 与 404 兼容 (C2)", () => {
  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("当 GET /api/v1/todos 返回 404 时，设 todosSupported=false，不报错", async () => {
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "not found" }), { status: 404 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await expect(refresh()).resolves.not.toThrow();
    const st = getState();
    expect(st.todosSupported).toBe(false);
    expect(st.todosLoaded).toBe(true);
    expect(st.todos).toEqual([]);
  });

  it("refresh() 页面加载/重连时若旧 hub 返回无 spaces 的待办列表，spacesSupported 判为 false (#881 review)", async () => {
    const legacyTodos = [
      { id: "todo-legacy", title: "旧版待办", created_at: "", updated_at: "" },
    ];
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: legacyTodos }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refresh();
    expect(getState().todosSupported).toBe(true);
    expect(getState().todosLoaded).toBe(true);
    expect(getState().spacesSupported).toBe(false);
  });

  it("当 GET /api/v1/todos 成功返回待办列表时，todosSupported=true 且存入 todos", async () => {
    const mockTodos = [
      { id: "todo-1", title: "测试待办", created_at: "2026-11-02T10:00:00Z", updated_at: "", spaces: [] },
    ];
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: mockTodos }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refresh();
    const st = getState();
    expect(st.todosSupported).toBe(true);
    expect(st.todosLoaded).toBe(true);
    expect(st.spacesSupported).toBe(true);
    expect(st.todos).toHaveLength(1);
    expect(st.todos[0].id).toBe("todo-1");
  });

  it("loads older closed rows only through the advertised cursor and the named manager (#15683)", async () => {
    const recent = Array.from({ length: 20 }, (_, i) => ({
      id: `todo-${i}`,
      title: `待办 ${i}`,
      created_at: `2026-11-24T10:${String(59 - i).padStart(2, "0")}:00Z`,
      updated_at: "2026-11-24T10:00:00Z",
      done_at: "2026-11-24T11:00:00Z",
      spaces: [],
    }));
    const older = {
      id: "todo-older",
      title: "更早结束的待办",
      created_at: "2026-10-01T10:00:00Z",
      updated_at: "2026-10-01T11:00:00Z",
      done_at: "2026-10-01T11:00:00Z",
      spaces: [],
    };
    const cancelled = {
      id: "todo-cancelled",
      title: "更早取消的待办",
      created_at: "2026-09-30T10:00:00Z",
      updated_at: "2026-09-30T11:00:00Z",
      done_at: "2026-09-30T11:00:00Z",
      cancelled_at: "2026-09-30T11:00:00Z",
      done_by: "cancelled",
      spaces: [],
    };
    const requested: string[] = [];
    const managers: (string | null)[] = [];
    const fetch = vi.fn().mockImplementation((url: string, init?: RequestInit) => {
      const u = new URL(url, "http://hub");
      if (!u.pathname.endsWith("/todos")) return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
      requested.push(u.pathname + u.search);
      managers.push(new Headers(init?.headers).get("X-Persona-Manager"));
      if (u.searchParams.get("cursor") === "closed-1") {
        return Promise.resolve(new Response(JSON.stringify({
          todos: [older, cancelled],
          has_more: false,
        }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({
        todos: recent,
        counts: { open: 0, needs_you: 0, in_progress: 0, sections: { done: 55, cancelled: 0 } },
        shared_blockers: [],
        closed_cursors: { assistant: { next_cursor: "closed-1", has_more: true } },
      }), { status: 200, headers: { ETag: 'W/"t1-closed"' } }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(requested).toEqual(["/api/v1/todos?closed_limit=20&fields=list"]);
    expect(getState().todos).toHaveLength(20);

    await loadOlderClosed();
    expect(requested).toEqual(["/api/v1/todos?closed_limit=20&fields=list", "/api/v1/todos?limit=50&cursor=closed-1&fields=list"]);
    expect(managers).toEqual([null, "assistant"]);
    expect(getState().todos.map((t) => t.id)).toContain("todo-older");
    expect(getState().todos.map((t) => t.id)).toContain("todo-cancelled");
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "", has_more: false });
  });

  it.each([
    {
      name: "current",
      todos: [boardTodo],
      board: {
        ...boardWithTodo,
        project_groups: [{ key: "project", todo_ids: [boardTodo.id], counts: { total: 1, open: 1, needs_you: 0 } }],
        pending_decisions: [],
      } satisfies TodoBoardProjection,
    },
    { name: "older", todos: [boardTodo], board: boardWithTodo },
    { name: "empty", todos: [], board: emptyBoard },
  ])("stores the $name board together with the to-do list", async ({ todos, board }) => {
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ todos, board })));

    await refreshTodos();

    expect(getState().todoBoard).toEqual(board);
    expect(getState().todos).toEqual(todos);
    expect(getState().todosError).toBeNull();
  });

  it.each([
    { name: "null", fields: { board: null } },
    { name: "omitted", fields: {} },
  ])("clears stale boards and keeps the list when board is $name", async ({ fields }) => {
    const todos = [{ ...boardTodo, title: "Updated to-do" }];
    const fetch = vi.fn(async () => Response.json({ todos, ...fields }));
    fetch.mockResolvedValueOnce(Response.json({
      todos: [boardTodo], board: boardWithTodo, boards_by_manager: { assistant: boardWithTodo },
    }));
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().todoBoard).toEqual(boardWithTodo);
    expect(getState().boardsByManager).toEqual({ assistant: boardWithTodo });

    await refreshTodos();

    expect(getState().todoBoard).toBeNull();
    expect(getState().boardsByManager).toBeUndefined();
    expect(getState().todos).toEqual(todos);
    expect(getState().todosError).toBeNull();
  });

  it("keeps loaded older closed history and its advanced cursor across a refresh, and drops a reopened row", async () => {
    const recent = Array.from({ length: 50 }, (_, i) => ({
      id: `recent-${i}`,
      title: `recent ${i}`,
      created_at: `2026-11-24T10:${String(59 - i).padStart(2, "0")}:00Z`,
      updated_at: "2026-11-24T10:00:00Z",
      done_at: "2026-11-24T11:00:00Z",
      spaces: [],
    }));
    const older = {
      id: "older",
      title: "older",
      created_at: "2026-10-01T10:00:00Z",
      updated_at: "2026-10-01T11:00:00Z",
      done_at: "2026-10-01T11:00:00Z",
      spaces: [],
    };
    let reopened = false;
    const read = vi.fn().mockImplementation((url: string) => {
      const u = new URL(url, "http://hub");
      if (!u.pathname.endsWith("/todos")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (u.searchParams.get("cursor") === "closed-1") {
        return Promise.resolve(new Response(JSON.stringify({ todos: [older], has_more: true, next_cursor: "closed-2" }), { status: 200 }));
      }
      const rows = reopened ? [...recent, { ...older, done_at: null }] : recent;
      return Promise.resolve(new Response(JSON.stringify({
        todos: rows,
        closed_cursors: { assistant: { next_cursor: "closed-1", has_more: true } },
      }), { status: 200, headers: { ETag: 'W/"t1-history"' } }));
    });
    vi.stubGlobal("fetch", read);

    await refreshTodos();
    await loadOlderClosed();
    expect(getState().todos.some((todo) => todo.id === "older" && todo.done_at)).toBe(true);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "closed-2", has_more: true });

    await refreshTodos();
    expect(getState().todos.some((todo) => todo.id === "older" && todo.done_at)).toBe(true);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "closed-2", has_more: true });

    reopened = true;
    await refreshTodos();
    const row = getState().todos.find((todo) => todo.id === "older");
    expect(row?.done_at).toBeNull();
    expect(getState().todos.filter((todo) => todo.id === "older")).toHaveLength(1);
  });

  it("advances each manager's closed cursor independently and keeps successful pages when another fails (#15683)", async () => {
    const closed = (id: string, manager: string) => ({
      id,
      title: id,
      manager,
      created_at: "2026-10-01T10:00:00Z",
      updated_at: "2026-10-01T11:00:00Z",
      done_at: "2026-10-01T11:00:00Z",
      spaces: [],
    });
    let failB = true;
    const fetch = vi.fn().mockImplementation((url: string, init?: RequestInit) => {
      const u = new URL(url, "http://hub");
      if (!u.pathname.endsWith("/todos")) return Promise.resolve(new Response("{}", { status: 200 }));
      const manager = new Headers(init?.headers).get("X-Persona-Manager");
      const cursor = u.searchParams.get("cursor");
      if (!cursor) {
        return Promise.resolve(new Response(JSON.stringify({
          todos: [],
          closed_cursors: {
            a: { next_cursor: "a1", has_more: true },
            b: { next_cursor: "b1", has_more: true },
          },
        }), { status: 200 }));
      }
      if (manager === "b" && failB) return Promise.resolve(new Response(JSON.stringify({ error: "down" }), { status: 503 }));
      return Promise.resolve(new Response(JSON.stringify({
        todos: [closed(manager === "a" ? "older-a" : "older-b", manager ?? "")],
        has_more: false,
      }), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    await loadOlderClosed();
    expect(getState().todos.map((t) => t.id)).toEqual(["older-a"]);
    expect(getState().closedCursors.a).toEqual({ next_cursor: "", has_more: false });
    expect(getState().closedCursors.b).toEqual({ next_cursor: "b1", has_more: true });
    expect(getState().closedErrors).toEqual({ b: { cursor: "b1", message: expect.any(String) } });

    failB = false;
    await loadOlderClosed();
    expect(getState().todos.map((t) => t.id)).toEqual(["older-a", "older-b"]);
    expect(getState().closedCursors.a).toEqual({ next_cursor: "", has_more: false });
    expect(getState().closedCursors.b).toEqual({ next_cursor: "", has_more: false });
    expect(getState().closedErrors).toEqual({});
  });

  it("continues with healthy managers when an earlier manager's history read fails", async () => {
    const closed = (id: string, manager: string) => ({
      id, title: id, manager, created_at: "2026-10-01T10:00:00Z", updated_at: "2026-10-01T11:00:00Z",
      done_at: "2026-10-01T11:00:00Z", spaces: [],
    });
    let failA = true;
    const fetch = vi.fn().mockImplementation((url: string, init?: RequestInit) => {
      const u = new URL(url, "http://hub");
      if (!u.pathname.endsWith("/todos")) return Promise.resolve(new Response("{}", { status: 200 }));
      const manager = new Headers(init?.headers).get("X-Persona-Manager");
      if (!u.searchParams.get("cursor")) {
        return Promise.resolve(new Response(JSON.stringify({
          todos: [],
          closed_cursors: {
            a: { next_cursor: "a1", has_more: true },
            b: { next_cursor: "b1", has_more: true },
          },
        }), { status: 200 }));
      }
      if (manager === "a" && failA) return Promise.resolve(new Response(JSON.stringify({ error: "down" }), { status: 503 }));
      return Promise.resolve(new Response(JSON.stringify({
        todos: [closed(manager === "a" ? "older-a" : "older-b", manager ?? "")],
        has_more: false,
      }), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    await loadOlderClosed();
    expect(getState().todos.map((todo) => todo.id)).toEqual(["older-b"]);
    expect(getState().closedCursors.a).toEqual({ next_cursor: "a1", has_more: true });
    expect(getState().closedCursors.b).toEqual({ next_cursor: "", has_more: false });
    expect(getState().closedErrors).toEqual({ a: { cursor: "a1", message: expect.any(String) } });

    failA = false;
    await loadOlderClosed();
    expect(getState().todos.map((todo) => todo.id)).toEqual(["older-b", "older-a"]);
    expect(getState().closedErrors).toEqual({});
  });

  it("advances one closed history page at a time when each page contains rows", async () => {
    let cursorCalls = 0;
    const fetch = vi.fn().mockImplementation((url: string) => {
      const u = new URL(url, "http://hub");
      if (!u.pathname.endsWith("/todos")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (!u.searchParams.get("cursor")) {
        return Promise.resolve(new Response(JSON.stringify({
          todos: [],
          closed_cursors: { assistant: { next_cursor: "p1", has_more: true } },
        }), { status: 200 }));
      }
      cursorCalls++;
      return Promise.resolve(new Response(JSON.stringify({
        todos: [{ id: `older-${cursorCalls}`, title: "older", done_at: "2026-10-01T10:00:00Z", created_at: "2026-10-01T10:00:00Z", updated_at: "2026-10-01T10:00:00Z", spaces: [] }],
        has_more: cursorCalls < 2,
        ...(cursorCalls < 2 ? { next_cursor: `p${cursorCalls + 1}` } : {}),
      }), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    await loadOlderClosed();
    expect(cursorCalls).toBe(1);
    expect(getState().todos.map((todo) => todo.id)).toEqual(["older-1"]);
    await loadOlderClosed();
    expect(cursorCalls).toBe(2);
    expect(getState().todos.map((todo) => todo.id)).toEqual(["older-1", "older-2"]);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "", has_more: false });
  });

  it("refreshTodos 独立重拉待办，若 404 设 todosSupported=false 与 spacesSupported=false", async () => {
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "not found" }), { status: 404 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().todosSupported).toBe(false);
    expect(getState().spacesSupported).toBe(false);
  });

  it("支持主动标记 spacesSupported=false（例如收到 /spaces 404 时）(#874 item 1)", () => {
    expect(getState().spacesSupported).toBe(true);
    setSpacesSupported(false);
    expect(getState().spacesSupported).toBe(false);
  });

  it("spacesSupported 被置成 false 后，通过 refreshTodos 重新计算恢复为 true (#881 review)", async () => {
    setSpacesSupported(false);
    expect(getState().spacesSupported).toBe(false);

    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().spacesSupported).toBe(true);
  });

  it("当现代 hub 返回空待办列表时，spacesSupported 保持原样为 true，且 todosLoaded 为 true (#881 review)", async () => {
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().todosSupported).toBe(true);
    expect(getState().todosLoaded).toBe(true);
    expect(getState().spacesSupported).toBe(true);
  });

  it("当旧 hub 返回没有 spaces 属性的待办列表时，spacesSupported 判定为 false (#874 item 1)", async () => {
    const legacyTodos = [
      { id: "todo-legacy", title: "旧版待办", created_at: "", updated_at: "" },
    ];
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: legacyTodos }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().todosSupported).toBe(true);
    expect(getState().spacesSupported).toBe(false);
  });
});

describe("hub features", () => {
  it("answers `unknown` until the hub names any", () => {
    expect(hubHas([], "lark", true)).toBe(true);
    expect(hubHas([], "connectors")).toBe(false);
    expect(hubHas(["terminal_stream"], "lark", true)).toBe(false);
    expect(hubHas(["terminal_stream", "lark"], "lark")).toBe(true);
  });

  it("has Feishu through the Lark gateway only with lark, as before while the hub has not said", () => {
    expect(larkOn({ features: [] })).toBe(true);
    expect(larkOn({ features: ["plugins", "lark_attachments", "lark_native_encryption"] })).toBe(false);
    expect(larkOn({ features: ["plugins", "lark", "lark_moments"] })).toBe(true);
  });
});

describe("待回答的卡片：刷新不复活已结束的卡片 (#1673)", () => {
  const ix = { id: "ix_q", machine_id: "m", session_id: "s", kind: "question" as const, questions: [{ question: "发吗？", options: [{ label: "发" }] }] };

  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
    reset();
  });

  /** /interactions answers at once with `pending`; /sessions waits for release() (a busy hub takes seconds). */
  function slowSessions(pending: unknown[]) {
    let release = () => {};
    const held = new Promise<void>((r) => (release = r));
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (url.includes("/interactions")) return new Response(JSON.stringify({ interactions: pending }), { status: 200 });
      if (url.includes("/sessions")) await held;
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    return () => release();
  }

  it("刷新途中回答的卡片，刷新回来后不再出现", async () => {
    let release = slowSessions([ix]);
    await (async () => {
      const p = refresh();
      release();
      await p;
    })();
    expect(getState().interactions.map((i) => i.id)).toEqual(["ix_q"]);

    release = slowSessions([ix]); // the snapshot still has it: asked for before the answer
    const p = refresh();
    await new Promise((r) => setTimeout(r, 0));
    endInteraction("ix_q", { ix, resolution: { answers: { "发吗？": "发" } } });
    expect(getState().interactions).toEqual([]);
    release();
    await p;
    expect(getState().interactions).toEqual([]);
    expect(getState().answered.ix_q?.resolution).toEqual({ answers: { "发吗？": "发" } });

    // a snapshot asked for after the answer is taken as it is
    release = slowSessions([]);
    const q = refresh();
    release();
    await q;
    expect(getState().interactions).toEqual([]);
  });

  it("已回答的卡片过一会儿收起，也可以手动收起", () => {
    vi.useFakeTimers();
    endInteraction("ix_q", { ix, resolution: { answers: { "发吗？": "发" } } });
    expect(Object.keys(getState().answered)).toEqual(["ix_q"]);
    vi.advanceTimersByTime(25_000);
    expect(getState().answered).toEqual({});

    endInteraction("ix_q", { ix, resolution: {} });
    dropAnswered("ix_q");
    expect(getState().answered).toEqual({});
  });

  it("没有答案（交回电脑、已过期）只收起卡片", () => {
    endInteraction("ix_q");
    expect(getState().answered).toEqual({});
  });
});

describe("strict /tasks backbone owner_rows and closed cursors (#34745 review regressions)", () => {
  const ownerMarker = { "X-Persona-Tasks-Owner-Rows": "1" };
  const taskRow = (id: string, manager = "assistant", phase = "idle") => ({
    id, manager, title: id, phase, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z",
  });

  beforeEach(() => {
    reset();
    resetRoster();
    getState().features = ["tasks_contracts_v1"];
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Default", online: true, tasks_contracts_v1: true }] });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    resetRoster();
    reset();
  });

  it("sends include=owner_rows on active pages, honors the marker and keeps standalone concern/ask rows", async () => {
    const requested: string[] = [];
    const fetch = vi.fn().mockImplementation((input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://hub");
      requested.push(u.pathname + u.search);
      if (u.searchParams.get("filter") === "active") {
        return Response.json({
          tasks: [taskRow("todo_real"), taskRow("todo_concern_1"), taskRow("todo_ask_1")],
          next_cursor: undefined,
        }, { headers: ownerMarker });
      }
      if (u.searchParams.get("filter") === "closed") {
        return Response.json({ tasks: [], next_cursor: undefined }, { headers: ownerMarker });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();

    expect(requested.some((q) => q.includes("/tasks?") && q.includes("filter=active") && q.includes("include=owner_rows"))).toBe(true);
    const ids = getState().todos.map((t) => t.id);
    expect(ids).toContain("todo_concern_1");
    expect(ids).toContain("todo_ask_1");
    expect(ids).toContain("todo_real");
    // The honored strict path never replays the legacy ledger.
    expect(requested.some((q) => q.includes("/api/v1/todos"))).toBe(false);
  });

  it("repeats include=owner_rows on every active cursor page so the cursor projection stays valid", async () => {
    const queries: string[] = [];
    const fetch = vi.fn().mockImplementation((input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://hub");
      queries.push(u.search);
      if (u.searchParams.get("cursor") === "page-2") {
        return Response.json({ tasks: [taskRow("todo_p2")] }, { headers: ownerMarker });
      }
      if (u.searchParams.get("filter") === "active") {
        return Response.json({ tasks: [taskRow("todo_p1")], next_cursor: "page-2" }, { headers: ownerMarker });
      }
      return Response.json({ tasks: [] }, { headers: ownerMarker });
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();

    const activeQueries = queries.filter((q) => q.includes("filter=active"));
    expect(activeQueries).toHaveLength(2);
    expect(activeQueries.every((q) => q.includes("include=owner_rows"))).toBe(true);
    expect(getState().todos.map((t) => t.id)).toEqual(expect.arrayContaining(["todo_p1", "todo_p2"]));
  });

  it("falls back to the full /todos ledger once when the owner_rows honor marker is absent", async () => {
    // Real legacy /todos cursors are base64 JSON {created_at,id}; the dialect detector routes them to /todos even
    // though the capability gate advertises the strict domain.
    const legacyCursor = Buffer.from(JSON.stringify({ created_at: "2026-10-01T00:00:00Z", id: "todo_boundary" })).toString("base64url");
    const requested: string[] = [];
    const fetch = vi.fn().mockImplementation((input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://hub");
      requested.push(u.pathname + u.search);
      if (u.pathname === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        // An N-1 hub ignores include and answers the default pure projection without the marker.
        return Response.json({ tasks: [taskRow("todo_pure_only")] });
      }
      if (u.pathname === "/api/v1/todos") {
        if (u.searchParams.get("cursor") === legacyCursor) {
          return Response.json({ todos: [{ id: "todo_legacy_older", title: "older", created_at: "", updated_at: "", done_at: "2026-10-01T00:00:00Z" }], has_more: false });
        }
        return Response.json({ todos: [
          { id: "todo_pure_only", title: "pure", created_at: "", updated_at: "" },
          { id: "todo_concern_legacy", title: "concern", kind: "concern", created_at: "", updated_at: "" },
          { id: "todo_ask_legacy", title: "ask", created_at: "", updated_at: "" },
        ], closed_cursors: { assistant: { next_cursor: legacyCursor, has_more: true } } });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();

    const taskActive = requested.filter((q) => q.includes("filter=active"));
    expect(taskActive).toHaveLength(1);
    expect(requested.filter((q) => q.includes("/api/v1/todos?"))).toHaveLength(1);
    const ids = getState().todos.map((t) => t.id);
    expect(ids).toContain("todo_concern_legacy");
    expect(ids).toContain("todo_ask_legacy");
    expect(ids).toContain("todo_pure_only");
    // The fallback seeds legacy-dialect cursors; history must replay them on /todos, never /tasks.
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: legacyCursor, has_more: true });

    await loadOlderClosed("assistant");
    const history = requested.find((q) => q.includes(`cursor=${legacyCursor}`));
    expect(history).toBeTruthy();
    expect(history).toContain("/api/v1/todos?");
    expect(history).not.toContain("/api/v1/tasks");
    expect(getState().todos.map((t) => t.id)).toContain("todo_legacy_older");
  });

  it("seeds per-manager closed cursors from stamped closed windows and lets loadOlderClosed page them", async () => {
    const requests: { path: string; manager: string | null }[] = [];
    const fetch = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), "http://hub");
      const manager = new Headers(init?.headers).get("X-Persona-Manager");
      requests.push({ path: u.pathname + u.search, manager });
      if (u.searchParams.get("filter") === "active") {
        return Response.json({ tasks: [taskRow("todo_open")] }, { headers: ownerMarker });
      }
      if (u.searchParams.get("filter") === "closed" && !u.searchParams.get("cursor")) {
        return Response.json({
          tasks: [taskRow("todo_closed_1", "assistant", "done")],
          next_cursor: "closed-older-1",
        }, { headers: ownerMarker });
      }
      if (u.searchParams.get("cursor") === "closed-older-1") {
        return Response.json({ tasks: [taskRow("todo_closed_2", "assistant", "done")] });
      }
      return Response.json({ tasks: [] }, { headers: ownerMarker });
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "closed-older-1", has_more: true });

    await loadOlderClosed("assistant");
    const history = requests.find((r) => r.path.includes("cursor=closed-older-1"));
    expect(history).toBeTruthy();
    expect(history?.path).toContain("filter=closed");
    expect(history?.path).toContain("limit=50");
    expect(history?.manager).toBe("assistant");
    expect(getState().todos.map((t) => t.id)).toContain("todo_closed_2");
    // The strict load advances to the terminal page because the second answer carries no cursor.
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "", has_more: false });
  });

  it("seeds a closed cursor for every roster manager independently", async () => {
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Default", online: true, tasks_contracts_v1: true },
        { id: "worker-a", name: "A", online: true, tasks_contracts_v1: true },
      ],
    });
    const managers: (string | null)[] = [];
    const fetch = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), "http://hub");
      managers.push(new Headers(init?.headers).get("X-Persona-Manager"));
      if (u.searchParams.get("filter") === "active") {
        return Response.json({ tasks: [] }, { headers: ownerMarker });
      }
      if (u.searchParams.get("filter") === "closed") {
        const manager = new Headers(init?.headers).get("X-Persona-Manager");
        return Response.json({ tasks: [], next_cursor: `cursor-${manager}` }, { headers: ownerMarker });
      }
      return Response.json({ tasks: [] }, { headers: ownerMarker });
    });
    vi.stubGlobal("fetch", fetch);

    await refreshTodos();

    expect(managers.filter(Boolean).sort()).toEqual(["assistant", "worker-a"]);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "cursor-assistant", has_more: true });
    expect(getState().closedCursors["worker-a"]).toEqual({ next_cursor: "cursor-worker-a", has_more: true });
  });
});

describe("applyMachine (PUT …/engine answers the machine)", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("takes the hub's answer over the listed machine and keeps what it does not say", async () => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
    const machines = [
      { id: "a", name: "A", online: true, engine: "herdr", hub_name: "家里" },
      { id: "b", name: "B", online: false },
    ];
    vi.stubGlobal("fetch", vi.fn().mockImplementation((url: string) => Promise.resolve(new Response(JSON.stringify(url.includes("/machines") ? { machines } : {}), { status: 200 }))));
    await refresh();
    const b = getState().machines[1];
    applyMachine({ id: "a", name: "A", online: true, engine: "herdr-core" });
    expect(getState().machines[0]).toMatchObject({ engine: "herdr-core", hub_name: "家里" });
    expect(getState().machines[1]).toBe(b);
    applyMachine({ id: "gone", name: "?", online: false });
    expect(getState().machines.map((m) => m.id)).toEqual(["a", "b"]);
  });
});

describe("待办列表：先发的 /todos 晚回来不盖掉新的 (#3540)", () => {
  const todo = (id: string, title: string) => ({ id, title, created_at: "", updated_at: "", spaces: [] });
  /** Each /todos request waits until its turn is resolved; other paths answer at once. */
  function heldTodos() {
    const turns: ((list: unknown[]) => void)[] = [];
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (!url.includes("/todos")) return new Response(JSON.stringify({}), { status: 200 });
      const list = await new Promise<unknown[]>((r) => turns.push(r));
      return new Response(JSON.stringify({ todos: list }), { status: 200 });
    }));
    return turns;
  }
  const settle = () => new Promise((r) => setTimeout(r, 0));

  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("refreshTodos: the later request's answer stays when the earlier one lands after it", async () => {
    const turns = heldTodos();
    const a = refreshTodos();
    const b = refreshTodos();
    await settle();
    expect(turns).toHaveLength(2);
    turns[1]([todo("t1", "done already")]);
    await b;
    turns[0]([todo("t1", "old title")]);
    await a;
    expect(getState().todos.map((t) => t.title)).toEqual(["done already"]);
  });

  it("a slow refresh() does not put back the list a later refreshTodos() already applied", async () => {
    const turns = heldTodos();
    const slow = refresh();
    const later = refreshTodos();
    await settle();
    turns[1]([todo("t1", "new"), todo("t2", "added")]);
    await later;
    turns[0]([todo("t1", "old")]);
    await slow;
    const st = getState();
    expect(st.loaded).toBe(true);
    expect(st.todos.map((t) => t.title)).toEqual(["new", "added"]);
  });

  it("drops a previous wait when the replacement returned by the hub omits it", () => {
    const current = todo("t1", "Review the schedule");
    getState().todos = [{ ...current, wait: { kind: "date", reason: "Waiting for Monday" } }];
    putTodo({ ...current, done_at: "2026-11-10T09:00:00Z" });
    expect(getState().todos[0].wait).toBeUndefined();
  });

  it("confirmed completion fences older reads even when the follow-up read fails, but allows a later reopen", async () => {
    const reads: { resolve: (r: Response) => void; reject: (e: Error) => void }[] = [];
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve, reject) => reads.push({ resolve, reject }))));
    const asked = { ...todo("t1", "Synthetic task"), ask: { outcome: "decide" as const, verdict: "Choose an option", asked_at: "2026-11-10T08:00:00Z" } };
    getState().todos = [asked];
    const old = refreshTodos();
    await settle();
    const done = { ...asked, done_at: "2026-11-10T09:00:00Z", ask: undefined };
    putTodo(done);
    const followup = refreshTodos();
    await settle();
    reads[0].resolve(new Response(JSON.stringify({ todos: [asked] }), { status: 200 }));
    await old;
    expect(getState().todos).toEqual([done]);
    reads[1].reject(new Error("Synthetic refresh failure"));
    await followup;
    expect(getState().todos).toEqual([done]);
    const reopened = { ...asked, ask: { ...asked.ask, asked_at: "2026-11-10T10:00:00Z" } };
    const later = refreshTodos();
    await settle();
    reads[2].resolve(new Response(JSON.stringify({ todos: [reopened] }), { status: 200 }));
    await later;
    expect(getState().todos).toEqual([reopened]);
  });

  it("an answer still on its way when the store is reset is dropped", async () => {
    const turns = heldTodos();
    const old = refreshTodos();
    await settle();
    reset();
    turns[0]([todo("t1", "the old login's")]);
    await old;
    expect(getState().todos).toEqual([]);
    expect(getState().todosLoaded).toBe(false);
  });

  it("answers that come back in order are all taken", async () => {
    const turns = heldTodos();
    const a = refreshTodos();
    await settle();
    turns[0]([todo("t1", "first")]);
    await a;
    expect(getState().todos.map((t) => t.title)).toEqual(["first"]);
    const b = refreshTodos();
    await settle();
    turns[1]([todo("t1", "second")]);
    await b;
    expect(getState().todos.map((t) => t.title)).toEqual(["second"]);
  });

  it("GET /api/v1/todos 返回携带 manager 的待办时，自动记录其 manager 归属", async () => {
    const managerTodos = [
      { id: "t-default", title: "默认待办", created_at: "", updated_at: "" },
      { id: "t-other", title: "其他管理者的待办", manager: "m-other", created_at: "", updated_at: "" },
    ];
    const fetch = vi.fn().mockImplementation((url: string) => {
      if (url.includes("/todos")) {
        return Promise.resolve(new Response(JSON.stringify({ todos: managerTodos }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetch);

    await refresh();
    expect(getState().todos).toHaveLength(2);
    expect(managerHeaderFor("/todos/t-other")).toBe("m-other");
    expect(managerHeaderFor("/todos/t-other/retry")).toBe("m-other");
    expect(managerHeaderFor("/todos/t-default")).toBeUndefined();
  });
});

describe("助手会话列表：先发的 /assistant 晚回来不盖掉新的 (#4136)", () => {
  const info = (main: string, ...ids: string[]) => ({ machine_id: "hub", main, conversations: ids.map((id) => ({ machine_id: "hub", session_id: id, title: id, status: "idle" })) });
  /** Each /assistant request waits until its turn is resolved; other paths answer at once. */
  function heldAssistant() {
    const turns: ((a: unknown) => void)[] = [];
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (!url.endsWith("/assistant")) return new Response(JSON.stringify({}), { status: 200 });
      const a = await new Promise<unknown>((r) => turns.push(r));
      return new Response(JSON.stringify(a), { status: 200 });
    }));
    return turns;
  }
  const settle = () => new Promise((r) => setTimeout(r, 0));
  const shown = () => ({ main: getState().assistant?.main, ids: getState().assistant?.conversations.map((c) => c.session_id) });

  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("a slow refresh() does not put back the list a later refreshAssistant() already applied", async () => {
    const turns = heldAssistant();
    const slow = refresh();
    const later = refreshAssistant(); // a conversation was just started
    await settle();
    expect(turns).toHaveLength(2);
    turns[1](info("new-main", "new-main", "old-main"));
    await later;
    turns[0](info("old-main", "old-main"));
    await slow;
    expect(getState().loaded).toBe(true);
    expect(shown()).toEqual({ main: "new-main", ids: ["new-main", "old-main"] });
  });

  it("refreshAssistant: the later request's answer stays when the earlier one lands after it", async () => {
    const turns = heldAssistant();
    const a = refreshAssistant();
    const b = refreshAssistant();
    await settle();
    turns[1](info("m", "m", "archived-now"));
    await b;
    turns[0](info("m", "m"));
    await a;
    expect(shown()).toEqual({ main: "m", ids: ["m", "archived-now"] });
  });

  it("an answer still on its way when the store is reset is dropped", async () => {
    const turns = heldAssistant();
    const old = refreshAssistant();
    await settle();
    reset();
    turns[0](info("the old login's", "the old login's"));
    await old;
    expect(getState().assistant).toBeNull();
  });

  it("answers that come back in order are all taken", async () => {
    const turns = heldAssistant();
    const a = refreshAssistant();
    await settle();
    turns[0](info("first", "first"));
    await a;
    expect(shown()).toEqual({ main: "first", ids: ["first"] });
    const b = refresh();
    await settle();
    turns[1](info("second", "second", "first"));
    await b;
    expect(shown()).toEqual({ main: "second", ids: ["second", "first"] });
  });

  it("records assistantError on failure and clears it on success", async () => {
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (url.endsWith("/assistant")) return new Response(JSON.stringify({ error: "Service Unavailable" }), { status: 503 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    await expect(refreshAssistant()).rejects.toThrow();
    expect(getState().assistantError).toContain("Service Unavailable");
    expect(getState().assistant).toBeNull();

    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (url.endsWith("/assistant")) return new Response(JSON.stringify(info("m1", "m1")), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    await refreshAssistant();
    expect(getState().assistantError).toBeNull();
    expect(getState().assistant?.main).toBe("m1");
  });

  it("refresh() records assistantError when /assistant fails with 503", async () => {
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string) => {
      if (url.endsWith("/assistant")) return new Response(JSON.stringify({ error: "hub 503" }), { status: 503 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    await refresh();
    expect(getState().loaded).toBe(true);
    expect(getState().assistantError).toContain("hub 503");
    expect(getState().assistant).toBeNull();
  });
});

describe("the hub withdrawing an answered card (#4877)", () => {
  afterEach(() => {
    vi.useRealTimers();
    reset();
  });

  it("marks it withdrawn and keeps it for its time", async () => {
    const { cardWithdrawn } = await import("./store");
    vi.useFakeTimers();
    const ix = { id: "ix_w", machine_id: "m", session_id: "s", kind: "permission" } as const;
    endInteraction("ix_w", { ix, resolution: { allow: true } });
    expect(getState().answered.ix_w?.withdrawn).toBeFalsy();
    cardWithdrawn("ix_w");
    expect(getState().answered.ix_w?.withdrawn).toBe(true);
    vi.advanceTimersByTime(25_000);
    expect(getState().answered).toEqual({});
  });

  it("knows a card the hub withdrew before the answer's reply came", async () => {
    const { cardWithdrawn } = await import("./store");
    const ix = { id: "ix_e", machine_id: "m", session_id: "s", kind: "permission" } as const;
    cardWithdrawn("ix_e");
    endInteraction("ix_e", { ix, resolution: { allow: true } });
    expect(getState().answered.ix_e?.withdrawn).toBe(true);
  });

  it("does not carry an earlier withdrawal into a replacement answer", async () => {
    const { cardWithdrawn, mergeInteractions } = await import("./store");
    const first = { id: "ix_r", machine_id: "m", session_id: "s", kind: "permission", created_at: "2026-01-02T03:04:05.000000001Z" } as const;
    const replacement = { ...first, created_at: "2026-01-02T03:04:05.000000002Z" };
    cardWithdrawn(first.id, first.created_at);
    expect(mergeInteractions([replacement], Number.MAX_SAFE_INTEGER)).toEqual([replacement]);
    endInteraction(first.id, { ix: replacement, resolution: { allow: true } });
    expect(getState().answered.ix_r?.withdrawn).toBeFalsy();
  });

  it("knows an already-answered card is withdrawn", () => {
    const ix = { id: "ix_a", machine_id: "m", session_id: "s", kind: "permission" } as const;
    endInteraction("ix_a", { ix, resolution: { allow: true }, already: true });
    expect(getState().answered.ix_a?.withdrawn).toBe(true);
  });
});

describe("lookUpTaskAgents bounded concurrency", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("looks up missing task agents concurrently with cap 4 rather than strictly sequentially", async () => {
    reset();
    let inFlight = 0;
    let maxInFlight = 0;
    const resolvers: Array<() => void> = [];
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      if (path === "/api/v1/todos") {
        const agents = Array.from({ length: 6 }, (_, i) => ({ machine_id: "m1", session_id: `ag-${i}`, title: `Agent ${i}`, linked_at: "2026-12-06T00:00:00Z" }));
        return Promise.resolve(new Response(JSON.stringify({ todos: [{ id: "td-1", title: "Parent", created_at: "2026-12-06T00:00:00Z", updated_at: "2026-12-06T00:00:00Z", agents }] }), { headers: { "Content-Type": "application/json" } }));
      }
      if (path === "/api/v1/sessions") {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        const sid = new URL(url, "http://x").searchParams.get("session_id")!;
        return new Promise<Response>((resolve) => {
          resolvers.push(() => {
            inFlight -= 1;
            resolve(new Response(JSON.stringify({ sessions: [{ machine_id: "m1", session_id: sid, title: sid, status: "idle", state: "idle", cwd: "" }] }), { headers: { "Content-Type": "application/json" } }));
          });
        });
      }
      return Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    }));
    getState().features = ["sessions_list", "sessions_lookup"];
    await refreshTodos();
    expect(maxInFlight).toBeGreaterThan(1);
    expect(maxInFlight).toBeLessThanOrEqual(4);
    while (resolvers.length) resolvers.shift()!();
    await new Promise((r) => setTimeout(r, 10));
    while (resolvers.length) resolvers.shift()!();
    await new Promise((r) => setTimeout(r, 10));
    expect(Object.keys(getState().taskRows).length).toBe(6);
  });
});

describe("unlisted read-only fallback isolation, summary eviction, and listedOver cleanup", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    reset();
  });

  it("excludes unlisted rows from sidebarConversations", async () => {
    const { sidebarConversations } = await import("./direction-conversations");
    const listed = [
      { machine_id: "hub", session_id: "c-live", title: "Live", cwd: "/a", status: "idle", state: "idle", assistant: true },
      { machine_id: "hub", session_id: "c-unlisted-in-listed", title: "Bad", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true },
    ] as Session[];
    const live = [
      { machine_id: "hub", session_id: "c-unlisted-only", title: "Old history", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true },
      { machine_id: "hub", session_id: "c-live", title: "Stale unlisted", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true, archived: true },
    ] as Session[];
    expect(sidebarConversations(listed, live).map((c) => c.session_id)).toEqual(["c-live"]);
  });

  it("blocks late unlisted applyCompleteSessions from shadowing listed summary rows", async () => {
    const { applyCompleteSessions, getSession } = await import("./store");
    const summary: Session = {
      machine_id: "hub",
      session_id: "s-live",
      title: "Live summary",
      cwd: "/code",
      status: "working",
      state: "working",
      waiting: false,
    };
    const staleUnlisted: Session = {
      machine_id: "hub",
      session_id: "s-live",
      title: "Stale unlisted",
      cwd: "/code",
      status: "offline",
      state: "offline",
      archived: false,
      unlisted: true,
      can_fork: false,
      capabilities: { read: true, send: false },
    };
    getState().sessionSummaries = [summary];
    applyCompleteSessions([staleUnlisted]);
    expect((getState().sessions.hub ?? []).find((s) => s.session_id === "s-live")).toBeUndefined();
    expect(getSession("hub", "s-live")).toEqual(summary);
  });

  it("clears sticky unlisted/read-only fields in listedOver when a non-unlisted summary arrives", async () => {
    const { listedOver } = await import("./store");
    const unlistedRow: Session = {
      machine_id: "hub",
      session_id: "asst-1",
      title: "Old history",
      cwd: "/a",
      status: "offline",
      state: "offline",
      assistant: true,
      archived: false,
      unlisted: true,
      can_fork: false,
      read_only_reason: "History only",
      capabilities: { read: true, send: false, terminal: false, modes: false, model: false },
    };
    const revivedSummary: Session = {
      machine_id: "hub",
      session_id: "asst-1",
      title: "Revived assistant",
      cwd: "/a",
      status: "idle",
      state: "idle",
      assistant: true,
      waiting: false,
    };
    const merged = listedOver(unlistedRow, revivedSummary);
    expect(merged.unlisted).toBeUndefined();
    expect(merged.capabilities).toBeUndefined();
    expect(merged.can_fork).toBeUndefined();
    expect(merged.read_only_reason).toBeUndefined();
    expect(merged.status).toBe("idle");
    expect(merged.title).toBe("Revived assistant");
  });

  it("evicts stale unlisted placeholders on summary delta and rebaseline without dropping rowHints or assistant conversations", async () => {
    const { applyCompleteSessions, connect, getSession, rememberSessionRow } = await import("./store");
    class MockSocket {
      static OPEN = 1;
      static last: MockSocket;
      readyState = 1;
      onopen?: () => void;
      onmessage?: (event: { data: string }) => void;
      constructor(public url: string) { MockSocket.last = this; }
      send() {}
      close() { this.readyState = 3; }
      push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
    }
    vi.useFakeTimers();
    let baselineRows: Session[] = [];
    let deltaRows: Session[] = [];
    let expireNext = false;
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("location", { protocol: "http:", host: "demo" });
    vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("window", { setTimeout, clearTimeout });
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      const url = new URL(path, "http://demo");
      if (url.pathname === "/api/v1/sessions") {
        if (url.searchParams.has("counts")) return Response.json({ total: 2, machine: { hub: 2 }, project: {}, group: {}, state: {}, revision: "r1" });
        if (url.searchParams.has("since")) {
          if (expireNext) {
            expireNext = false;
            return new Response(JSON.stringify({ code: "revision_expired", error: "expired" }), { status: 409 });
          }
          return Response.json({ sessions: deltaRows, remove: [], total: 2, has_more: false, revision: "r2" });
        }
        return Response.json({ sessions: baselineRows, remove: [], total: baselineRows.length, has_more: false, revision: "r1" });
      }
      if (url.pathname === "/api/v1/assistant") {
        return Response.json({
          machine_id: "hub",
          main: "main-1",
          conversations: [{ machine_id: "hub", session_id: "main-1", title: "Main", cwd: "/a", status: "idle", state: "idle", assistant: true }],
        });
      }
      return Response.json({});
    }));

    connect();
    MockSocket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(0);

    // 1. Delta path: unlisted placeholder sits in state.sessions + rowHints; revived summary arrives on delta.
    const unlistedA: Session = {
      machine_id: "hub", session_id: "revive-delta", title: "Stale delta", cwd: "/code",
      status: "offline", state: "offline", archived: false, unlisted: true, capabilities: { read: true, send: false },
    };
    const hintRow: Session = { machine_id: "hub", session_id: "hint-keep", title: "Hint kept", cwd: "/code", status: "idle", state: "idle", waiting: false };
    applyCompleteSessions([unlistedA]);
    rememberSessionRow(hintRow);
    expect(getSession("hub", "revive-delta")?.unlisted).toBe(true);

    deltaRows = [{ machine_id: "hub", session_id: "revive-delta", title: "Revived on delta", cwd: "/code", status: "working", state: "working", waiting: false }];
    MockSocket.last.push({ type: "sessions_list", revision: "r2" });
    await vi.advanceTimersByTimeAsync(2_100);
    await vi.advanceTimersByTimeAsync(0);

    expect((getState().sessions.hub ?? []).find((s) => s.session_id === "revive-delta")).toBeUndefined();
    expect(getSession("hub", "revive-delta")).toMatchObject({ title: "Revived on delta", status: "working" });
    expect(getSession("hub", "revive-delta")?.unlisted).toBeUndefined();
    expect(getSession("hub", "hint-keep")?.title).toBe("Hint kept");
    expect(getState().assistant?.conversations.some((c) => c.session_id === "main-1")).toBe(true);

    // 2. Rebaseline path: another unlisted placeholder is evicted when a fresh baseline brings it back.
    const unlistedB: Session = {
      machine_id: "hub", session_id: "revive-base", title: "Stale baseline", cwd: "/code",
      status: "offline", state: "offline", archived: false, unlisted: true, capabilities: { read: true, send: false },
    };
    applyCompleteSessions([unlistedB]);
    expect(getSession("hub", "revive-base")?.unlisted).toBe(true);

    expireNext = true;
    baselineRows = [{ machine_id: "hub", session_id: "revive-base", title: "Revived on baseline", cwd: "/code", status: "idle", state: "idle", waiting: false }];
    MockSocket.last.push({ type: "sessions_list", revision: "r3" });
    await vi.advanceTimersByTimeAsync(2_100);
    await vi.advanceTimersByTimeAsync(0);

    expect((getState().sessions.hub ?? []).find((s) => s.session_id === "revive-base")).toBeUndefined();
    expect(getSession("hub", "revive-base")).toMatchObject({ title: "Revived on baseline", status: "idle" });
    expect(getSession("hub", "revive-base")?.unlisted).toBeUndefined();
    expect(getSession("hub", "hint-keep")?.title).toBe("Hint kept");
  });

  it("evicts stale unlisted placeholders when summary pagination loads a later page via readMore", async () => {
    const { applyCompleteSessions, connect, getSession } = await import("./store");
    const { runtimeSessions } = await import("./runtime-list");
    class MockSocket {
      static OPEN = 1;
      static last: MockSocket;
      readyState = 1;
      onopen?: () => void;
      onmessage?: (event: { data: string }) => void;
      constructor(public url: string) { MockSocket.last = this; }
      send() {}
      close() { this.readyState = 3; }
      push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
    }
    vi.useFakeTimers();
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("location", { protocol: "http:", host: "demo" });
    vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("window", { setTimeout, clearTimeout });
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      const url = new URL(path, "http://demo");
      if (url.pathname === "/api/v1/sessions") {
        if (url.searchParams.has("counts")) return Response.json({ total: 2, machine: { hub: 2 }, project: {}, group: {}, state: {}, revision: "r1" });
        if (url.searchParams.get("cursor") === "c2") {
          return Response.json({
            sessions: [{ machine_id: "hub", session_id: "revive-page2", title: "Listed on page 2", cwd: "/code", status: "idle", state: "idle", waiting: false }],
            remove: [],
            total: 2,
            has_more: false,
            revision: "r1",
          });
        }
        return Response.json({
          sessions: [{ machine_id: "hub", session_id: "page1-row", title: "Page 1", cwd: "/code", status: "idle", state: "idle", waiting: false }],
          remove: [],
          total: 2,
          has_more: true,
          next_cursor: "c2",
          revision: "r1",
        });
      }
      if (url.pathname === "/api/v1/assistant") {
        return Response.json({ machine_id: "hub", main: "main-1", conversations: [] });
      }
      return Response.json({});
    }));

    connect();
    MockSocket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(0);

    applyCompleteSessions([{
      machine_id: "hub",
      session_id: "revive-page2",
      title: "Stale unlisted page 2",
      cwd: "/code",
      status: "offline",
      state: "offline",
      archived: false,
      unlisted: true,
      capabilities: { read: true, send: false },
    }]);
    expect(getSession("hub", "revive-page2")?.unlisted).toBe(true);

    await runtimeSessions.more();
    expect((getState().sessions.hub ?? []).find((s) => s.session_id === "revive-page2")).toBeUndefined();
    expect(getSession("hub", "revive-page2")).toMatchObject({ title: "Listed on page 2", status: "idle" });
    expect(getSession("hub", "revive-page2")?.unlisted).toBeUndefined();
  });

  it("does not let an unlisted placeholder in state.sessions suppress refreshAssistant in followDirections", async () => {
    const { applyCompleteSessions, connect } = await import("./store");
    const { resetDirectionTree } = await import("./direction-tree");
    class MockSocket {
      static OPEN = 1;
      static last: MockSocket;
      readyState = 1;
      onopen?: () => void;
      onmessage?: (event: { data: string }) => void;
      constructor(public url: string) { MockSocket.last = this; }
      send() {}
      close() { this.readyState = 3; }
      push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
    }
    vi.useFakeTimers();
    let assistantReads = 0;
    let directions: Array<{ id: string; title: string; kind: string }> = [];
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("location", { protocol: "http:", host: "demo" });
    vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("window", { setTimeout, clearTimeout });
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      const url = new URL(path, "http://demo");
      if (url.pathname === "/api/v1/assistant/directions/tree") {
        return Response.json({ version: 1, directions });
      }
      if (url.pathname === "/api/v1/assistant") {
        assistantReads++;
        return Response.json({
          machine_id: "hub",
          main: "main-1",
          conversations: [{ machine_id: "hub", session_id: "main-1", title: "Main", cwd: "/a", status: "idle", state: "idle", assistant: true }],
        });
      }
      if (url.pathname === "/api/v1/sessions") {
        return Response.json({ sessions: [], remove: [], total: 0, has_more: false, revision: "r1" });
      }
      return Response.json({});
    }));
    resetDirectionTree();
    connect();
    MockSocket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(0);
    assistantReads = 0;

    // Seed an unlisted assistant placeholder for "dir-new" in state.sessions["hub"].
    applyCompleteSessions([{
      machine_id: "hub",
      session_id: "dir-new",
      title: "Unlisted leader",
      cwd: "/a",
      status: "offline",
      state: "offline",
      assistant: true,
      archived: false,
      unlisted: true,
      capabilities: { read: true, send: false },
    }]);
    directions = [{ id: "dir-new", title: "New Direction", kind: "leader" }];
    MockSocket.last.push({ type: "directions" });
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(0);
    expect(assistantReads).toBeGreaterThanOrEqual(1);
    resetDirectionTree();
  });

  it("resolves routeSessionStatus across secondary managers, cross-machine persona chats, main_machine_id, and cold start", async () => {
    const { applyCompleteSessions, routeSessionStatus } = await import("./store");
    getState().machines = [
      { id: "hub-m1", name: "Hub 1", online: true, manager: "m1" } as never,
      { id: "hub-m2", name: "Hub 2", online: true, manager: "m2" } as never,
      { id: "worker-x", name: "Worker X", online: true, manager: "m1" } as never,
    ];
    getState().assistant = {
      machine_id: "hub-m1",
      main_machine_id: "worker-x",
      main: "main-1",
      conversations: [
        { machine_id: "worker-x", session_id: "main-1", title: "Main", cwd: "/a", status: "idle", state: "idle", assistant: true },
        { machine_id: "worker-x", session_id: "cross-listed", title: "Cross", cwd: "/a", status: "idle", state: "idle", assistant: true },
      ],
    } as never;
    applyCompleteSessions([
      { machine_id: "hub-m2", session_id: "m2-listed", title: "M2 Listed", cwd: "/a", status: "idle", state: "idle", assistant: true, manager: "m2" },
      { machine_id: "hub-m2", session_id: "m2-unlisted", title: "M2 Unlisted", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true, capabilities: { read: true, send: false } },
      { machine_id: "worker-x", session_id: "cross-unlisted", title: "Cross Unlisted", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true, capabilities: { read: true, send: false } },
    ]);

    // Bare /persona with main_machine_id !== machine_id resolves listed (1).
    expect(routeSessionStatus(getState(), { persona: true })).toBe(1);
    // Secondary manager ?manager=m2 resolves both listed (1) and unlisted (-1, via machine manager).
    expect(routeSessionStatus(getState(), { persona: true, sid: "m2-listed", manager: "m2" })).toBe(1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "m2-unlisted", manager: "m2" })).toBe(-1);
    // Cross-machine persona conversations without route.mid resolve listed (1) and unlisted (-1).
    expect(routeSessionStatus(getState(), { persona: true, sid: "cross-listed" })).toBe(1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "cross-unlisted" })).toBe(-1);
    // Cold start / unloaded specific session fails closed with 0.
    expect(routeSessionStatus(getState(), { mid: "hub-m1", sid: "not-loaded-yet" })).toBe(0);
    expect(routeSessionStatus(getState(), { persona: true, sid: "not-loaded-yet" })).toBe(0);
  });

  it("handles deleted tombstones, manager isolation, and listed precedence in routeSessionStatus", async () => {
    const { applyCompleteSessions, markConversationDeleted, routeSessionStatus } = await import("./store");
    getState().machines = [
      { id: "hub-m1", name: "Hub 1", online: true, manager: "m1" } as never,
      { id: "hub-m2", name: "Hub 2", online: true, manager: "m2" } as never,
      { id: "worker-x", name: "Worker X", online: true, manager: "m1" } as never,
    ];
    getState().assistant = {
      machine_id: "hub-m1",
      manager: "m1",
      main: "main-1",
      conversations: [
        { machine_id: "worker-x", session_id: "cross-listed", title: "Cross", cwd: "/a", status: "idle", state: "idle", assistant: true },
        { machine_id: "hub-m1", session_id: "m1-only", title: "M1 Only", cwd: "/a", status: "idle", state: "idle", assistant: true },
      ],
    } as never;
    applyCompleteSessions([
      { machine_id: "hub-m1", session_id: "del-1", title: "Deleted", cwd: "/a", status: "idle", state: "idle", assistant: true, manager: "m1" },
      { machine_id: "hub-m1", session_id: "m1-only", title: "M1 Row", cwd: "/a", status: "idle", state: "idle", assistant: true, manager: "m1" },
      // Stale unlisted placeholder on preferMid ("hub-m1") with the same sid as cross-machine listed conversation on "worker-x".
      { machine_id: "hub-m1", session_id: "cross-listed", title: "Stale Unlisted", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true, capabilities: { read: true, send: false } },
    ]);

    // 1. markConversationDeleted returns -1 for both explicit mid and persona routes, without leaking across managers.
    markConversationDeleted("hub-m1", "del-1");
    expect(routeSessionStatus(getState(), { mid: "hub-m1", sid: "del-1" })).toBe(-1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "del-1" })).toBe(-1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "del-1", manager: "m1" })).toBe(-1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "del-1", manager: "m2" })).toBe(0);

    // 2. ?manager=m2 cold start skips explicit m1 matches instead of falling back across managers.
    expect(routeSessionStatus(getState(), { persona: true, sid: "m1-only", manager: "m2" })).toBe(0);
    expect(routeSessionStatus(getState(), { persona: true, sid: "m1-only", manager: "m1" })).toBe(1);

    // 3. Cross-machine listed assistant conversation wins over stale unlisted row on preferMid.
    expect(routeSessionStatus(getState(), { persona: true, sid: "cross-listed" })).toBe(1);
  });

  it("isolates omitted default-manager rows and tombstones in routeSessionStatus", async () => {
    const { applyCompleteSessions, markConversationDeleted, routeSessionStatus } = await import("./store");
    getState().machines = [
      { id: "hub-default", name: "Default Hub", online: true } as never,
      { id: "hub-m2", name: "Hub 2", online: true, manager: "m2" } as never,
    ];
    getState().assistant = {
      machine_id: "hub-default",
      main: "main-default",
      conversations: [
        { machine_id: "hub-default", session_id: "def-listed", title: "Default Listed", cwd: "/a", status: "idle", state: "idle", assistant: true },
      ],
    } as never;
    applyCompleteSessions([
      { machine_id: "hub-default", session_id: "def-listed", title: "Default Listed", cwd: "/a", status: "idle", state: "idle", assistant: true },
      { machine_id: "hub-default", session_id: "def-unlisted", title: "Default Unlisted", cwd: "/a", status: "offline", state: "offline", assistant: true, unlisted: true, capabilities: { read: true, send: false } },
      { machine_id: "hub-default", session_id: "def-deleted", title: "Default Deleted", cwd: "/a", status: "idle", state: "idle", assistant: true },
    ]);
    markConversationDeleted("hub-default", "def-deleted");

    expect(routeSessionStatus(getState(), { persona: true, sid: "def-listed", manager: "m2" })).toBe(0);
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-unlisted", manager: "m2" })).toBe(0);
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-deleted", manager: "m2" })).toBe(0);

    expect(routeSessionStatus(getState(), { persona: true, sid: "def-listed", manager: "assistant" })).toBe(1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-unlisted", manager: "assistant" })).toBe(-1);
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-deleted", manager: "assistant" })).toBe(-1);

    getState().machines = [];
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-listed", manager: "m2" })).toBe(0);
    expect(routeSessionStatus(getState(), { persona: true, sid: "def-listed", manager: "assistant" })).toBe(1);
  });

  it("does not send seen WebSocket frames for unlisted or deleted sessions in markSeenLocally", async () => {
    const { applyCompleteSessions, connect, markConversationDeleted, markRead, markSeenLocally } = await import("./store");
    const sent: string[] = [];
    class MockSocket {
      static OPEN = 1;
      static last: MockSocket;
      readyState = 1;
      onopen?: () => void;
      onmessage?: (event: { data: string }) => void;
      constructor(public url: string) { MockSocket.last = this; }
      send(data: string) { sent.push(data); }
      close() { this.readyState = 3; }
      push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
    }
    vi.useFakeTimers();
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("location", { protocol: "http:", host: "demo" });
    vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("window", { setTimeout, clearTimeout });
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));

    connect();
    MockSocket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    applyCompleteSessions([{
      machine_id: "hub",
      session_id: "unlisted-seen",
      title: "Old history",
      cwd: "/a",
      status: "offline",
      state: "offline",
      archived: false,
      unlisted: true,
      capabilities: { read: true, send: false },
    }]);
    markConversationDeleted("hub", "deleted-seen");
    sent.length = 0;
    markSeenLocally("hub", "unlisted-seen");
    markRead("hub", "unlisted-seen");
    markSeenLocally("hub", "deleted-seen");
    markRead("hub", "deleted-seen");
    expect(sent.filter((raw) => raw.includes('"type":"seen"'))).toEqual([]);
  });
});
