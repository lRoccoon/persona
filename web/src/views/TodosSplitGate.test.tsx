// @vitest-environment jsdom
// A To-dos address once To-dos has split (#24893): the matching page opens in its place, the address replaced; with
// the split off, To-dos.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const split = vi.hoisted(() => ({ on: false, ready: true }));
vi.mock("../lib/todos-split", async (original) => ({
  ...(await original<typeof import("../lib/todos-split")>()),
  useTodosSplit: () => split.on,
  usePersonalTodosReady: () => split.ready,
  todosSplitTarget: vi.fn(async (route: { id?: string }) => (route.id ? { name: "tasks", id: route.id } : { name: "tasks" })),
}));
vi.mock("./PersonalTodosStarting", () => ({ PersonalTodosStarting: () => <p>Starting</p> }));
vi.mock("../lib/router", async (original) => ({ ...(await original<typeof import("../lib/router")>()), navigate: vi.fn() }));
import { navigate } from "../lib/router";
import { PersonalTodosGate, TodosSplitGate } from "./TodosSplitGate";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
const flush = async () => { for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); }); };

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.mocked(navigate).mockReset();
});

describe("TodosSplitGate", () => {
  it("shows To-dos while it has not split", async () => {
    split.on = false;
    act(() => root.render(<TodosSplitGate route={{ name: "todos", id: "todo_1" }}><p>To-dos</p></TodosSplitGate>));
    await flush();
    expect(host.textContent).toBe("To-dos");
    expect(navigate).not.toHaveBeenCalled();
  });

  it("opens the matching page in To-dos' place, replacing the address", async () => {
    split.on = true;
    act(() => root.render(<TodosSplitGate route={{ name: "todos", id: "todo_1" }}><p>To-dos</p></TodosSplitGate>));
    await flush();
    expect(host.textContent).toBe("");
    expect(navigate).toHaveBeenCalledWith({ name: "tasks", id: "todo_1" }, true);
  });
});

describe("PersonalTodosGate", () => {
  const address = { name: "not-found", path: "/personal-todos" } as const;
  it("shows how far Personal To-dos is while its module is not up, never the page under it", async () => {
    split.on = true;
    split.ready = false;
    act(() => root.render(<PersonalTodosGate route={address}><p>Not found</p></PersonalTodosGate>));
    await act(() => vi.dynamicImportSettled());
    await flush();
    expect(host.textContent).toBe("Starting");
  });

  it("leaves the page alone once the module is up, with the split off, and for any other address", async () => {
    for (const [on, ready, route] of [[true, true, address], [false, false, address], [true, false, { name: "not-found", path: "/elsewhere" }]] as const) {
      split.on = on;
      split.ready = ready;
      act(() => root.render(<PersonalTodosGate route={route}><p>Page</p></PersonalTodosGate>));
      await flush();
      expect(host.textContent).toBe("Page");
    }
  });

  it("swaps smoothly from PersonalTodosStarting into the real page as soon as Personal To-dos becomes ready", async () => {
    split.on = true;
    split.ready = false;
    act(() => root.render(<PersonalTodosGate route={address}><p>Personal To-dos Page</p></PersonalTodosGate>));
    await act(() => vi.dynamicImportSettled());
    await flush();
    expect(host.textContent).toBe("Starting");

    split.ready = true;
    act(() => root.render(<PersonalTodosGate route={{ name: "module", module: "personal-todos", base: "personal-todos", path: [] }}><p>Personal To-dos Page</p></PersonalTodosGate>));
    await flush();
    expect(host.textContent).toBe("Personal To-dos Page");
  });
});
