// Where a To-dos address goes once To-dos has split into Personal To-dos and Tasks (#24893): the old links (Overview,
// chats, notifications, the Inbox's events, reminders) keep working.
import { afterEach, describe, expect, it, vi } from "vitest";
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
import { api, ApiError } from "./api";
import {
  isPersonalTodosAddress,
  isPersonalTodosExplicitlyDisabled,
  resetPersonalTodosExplicitlyDisabledForTest,
  syncPersonalTodosModuleView,
  todosSplitTarget,
} from "./todos-split";
import type { Todo } from "./todos";

const answer = vi.mocked(api);
const missing = () => new ApiError(404, "not found", { code: "not_found" });

afterEach(() => {
  vi.resetAllMocks();
  resetPersonalTodosExplicitlyDisabledForTest();
});

describe("todosSplitTarget", () => {
  it("opens one of Personal To-dos' items on its page there", async () => {
    answer.mockResolvedValueOnce({ item: { id: "todo_1", title: "Pay rent" } });
    expect(await todosSplitTarget({ name: "todos", id: "todo_1" }, true)).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["items", "todo_1"] });
    expect(answer).toHaveBeenCalledWith("/modules/personal-todos/items/todo_1", expect.objectContaining({ headers: undefined }));
  });

  it("opens any other to-do on Tasks, a task with a personal schedule too", async () => {
    answer.mockRejectedValueOnce(missing());
    expect(await todosSplitTarget({ name: "todos", id: "todo_2" }, true)).toEqual({ name: "tasks", id: "todo_2" });
    answer.mockResolvedValueOnce({ item: { id: "todo_3", schedule_only: true } });
    expect(await todosSplitTarget({ name: "todos", id: "todo_3" }, true)).toEqual({ name: "tasks", id: "todo_3" });
  });

  it("keeps the assistant the address named", async () => {
    answer.mockRejectedValueOnce(missing());
    expect(await todosSplitTarget({ name: "todos", id: "todo_4", manager: "work" }, true)).toEqual({ name: "tasks", id: "todo_4", manager: "work" });
    expect(await todosSplitTarget({ name: "todos", view: "calendar", manager: "work" }, true)).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"], manager: "work" });
  });

  it("opens Tasks for the page itself and Personal To-dos' calendar for the calendar", async () => {
    expect(await todosSplitTarget({ name: "todos" }, true)).toEqual({ name: "tasks" });
    expect(await todosSplitTarget({ name: "todos", view: "board" }, true)).toEqual({ name: "tasks" });
    expect(await todosSplitTarget({ name: "todos", view: "calendar" }, false)).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"] });
    expect(answer).not.toHaveBeenCalled();
  });

  it("tells a personal to-do from a task by the to-do this app read while the module is not up", async () => {
    const at = "2026-12-07T00:00:00Z";
    const todos: Record<string, Todo> = {
      todo_6: { id: "todo_6", title: "Pay the rent", item_type: "personal", created_at: at, updated_at: at },
      todo_7: { id: "todo_7", title: "Ship the report", item_type: "task", created_at: at, updated_at: at },
    };
    const read = (id: string): Todo | undefined => todos[id];
    expect(await todosSplitTarget({ name: "todos", id: "todo_6" }, false, undefined, read)).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["items", "todo_6"] });
    expect(await todosSplitTarget({ name: "todos", id: "todo_7" }, false, undefined, read)).toEqual({ name: "tasks", id: "todo_7" });
    expect(await todosSplitTarget({ name: "todos", id: "todo_8" }, false, undefined, read)).toEqual({ name: "tasks", id: "todo_8" });
    expect(answer).not.toHaveBeenCalled();
  });

  it("knows Personal To-dos' address, the module up or not", () => {
    expect(isPersonalTodosAddress({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"] })).toBe(true);
    expect(isPersonalTodosAddress({ name: "not-found", path: "/personal-todos" })).toBe(true);
    expect(isPersonalTodosAddress({ name: "not-found", path: "/personal-todos/items/todo_1" })).toBe(true);
    expect(isPersonalTodosAddress({ name: "not-found", path: "/personal-todos-old" })).toBe(false);
    expect(isPersonalTodosAddress({ name: "module", module: "health", base: "health", path: [] })).toBe(false);
  });

  it("stops when the address is left before the answer", async () => {
    const asked = new AbortController();
    answer.mockImplementationOnce(async () => {
      asked.abort();
      throw new DOMException("aborted", "AbortError");
    });
    await expect(todosSplitTarget({ name: "todos", id: "todo_5" }, true, asked.signal)).rejects.toThrow();
  });
});

describe("personal-todos per-manager explicit disabled state", () => {
  it("defaults to false before any sync and for untouched opt_in managers", () => {
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(false);
    syncPersonalTodosModuleView("assistant", { enabled: [], disabled: [], loaded: [] });
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(false);
  });

  it("tracks explicit disabled per manager without affecting other managers and clears on enable or load", () => {
    syncPersonalTodosModuleView("assistant", { enabled: [], disabled: ["personal-todos"], loaded: [] });
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(true);
    expect(isPersonalTodosExplicitlyDisabled("work")).toBe(false);

    // Still loaded while awaiting restart after saving disabled: cleared until restart drops loaded.
    syncPersonalTodosModuleView("assistant", { enabled: [], disabled: ["personal-todos"], loaded: ["personal-todos"] });
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(false);

    // Re-marked once restart finishes and module is no longer loaded.
    syncPersonalTodosModuleView("assistant", { enabled: [], disabled: ["personal-todos"], loaded: [] });
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(true);

    // Re-enabling clears the disabled flag immediately.
    syncPersonalTodosModuleView("assistant", { enabled: ["personal-todos"], disabled: [], loaded: [] });
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(false);
  });
});
