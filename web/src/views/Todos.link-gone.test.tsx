// @vitest-environment jsdom
// A link can outlive the list's recent closed window (web usability audit item 42).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: RequestInit): Promise<unknown> => ({}));
// the roster as the hub gives it when a test has several assistants (the page reads it again)
const roster = vi.hoisted(() => ({ list: null as unknown }));
vi.mock("../lib/api", async (orig) => ({ ...(await orig<typeof import("../lib/api")>()), api: (path: string, init?: RequestInit) => api(path, init) }));
const toast = vi.fn();
vi.mock("../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../ui/atoms")>()), toast: (...a: unknown[]) => toast(...a) }));

const { getState, reset } = await import("../lib/store");
const { TodosView } = await import("./Todos");
const { initI18n, t } = await import("../i18n");
const { navigate, useRoute } = await import("../lib/router");
const { ApiError } = await import("../lib/api");
const { HubUnreachableError } = await import("../lib/network-failure");
const { MANAGER_HEADER, resetManagerChoice, shownManager } = await import("../lib/manager-choice");
const { setRoster } = await import("../lib/managers");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();
const todo = (id: string, title: string): Todo => ({ id, title, created_at: iso(7_200_000), updated_at: iso(3_600_000) });
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };
const gone = () => toast.mock.calls.filter((c) => c[0] === t("not-found.todo_gone"));
const address = () => location.pathname + location.search;
const title = () => host.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[aria-label="${t("todos.title_label")}"]`)?.value;
const button = (label: string, scope: ParentNode = document) => [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
async function open(url: string) {
  history.replaceState(null, "", url);
  await act(async () => root.render(<Page />));
  await flush();
}

// as App draws it: the page follows the address
function Page() {
  const route = useRoute();
  return route.name === "todos" ? <TodosView selectedId={route.id} manager={route.manager} view={route.view} mode={route.mode} date={route.date} /> : null;
}

beforeEach(async () => {
  await initI18n("en");
  reset();
  api.mockReset();
  api.mockImplementation(async (path: string) => (path.endsWith("/launchers") ? { launchers: [] } : path === "/managers" && roster.list ? roster.list : {}));
  toast.mockReset();
  seed({ todos: [todo("t1", "Release checklist"), todo("t2", "deploy web")], todosLoaded: true, todosError: null, todosSupported: true, machines: [], sessions: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  roster.list = null;
  setRoster(null);
  resetManagerChoice();
  seed(before);
  history.replaceState(null, "", "/");
});

describe("to-do detail links", () => {
  it("opens the 21st closed to-do without fetching another list page", async () => {
    const recent = Array.from({ length: 20 }, (_, i) => ({
      ...todo(`closed-${i + 1}`, `Recent to-do ${i + 1}`), done_at: iso(i * 60_000),
    }));
    const older = { ...todo("closed-21", "Older completed task"), done_at: iso(20 * 60_000) };
    seed({ todos: recent });
    api.mockImplementation(async (path) => path === "/todos/closed-21" ? { todo: older } : {});

    const url = "/todos/closed-21";
    await open(url);

    expect(title()).toBe(older.title);
    expect(address()).toBe(url);
    expect(gone()).toHaveLength(0);
    expect(api.mock.calls.filter(([path]) => path === url)).toHaveLength(1);
    expect(api.mock.calls.some(([path]) => path.startsWith("/todos?") && path.includes("cursor="))).toBe(false);
    expect(getState().todos).toEqual(recent);
  });

  it("opens the linked assistant's to-do when the shown assistant has a row with the same id", async () => {
    const list = {
      default: "assistant",
      managers: [
        { id: "assistant", name: "Assistant", online: true },
        { id: "m-home", name: "Home", online: true },
      ],
    };
    roster.list = list;
    setRoster(list);
    const linked = todo("t1", "Home assistant's task");
    api.mockImplementation(async (path) => path === "/todos/t1" ? { todo: linked } : (path === "/managers" ? list : {}));

    const url = "/todos?view=board&id=t1&manager=m-home";
    await open(url);

    const request = api.mock.calls.find(([path]) => path === "/todos/t1")?.[1];
    expect(new Headers(request?.headers).get(MANAGER_HEADER)).toBe("m-home");
    expect(shownManager()).toBe("assistant");
    expect(title()).toBe(linked.title);
    expect(address()).toBe(url);
    expect(gone()).toHaveLength(0);
  });

  it("says a to-do is gone once the single read confirms it was deleted", async () => {
    let reject!: (error: unknown) => void;
    const result = new Promise((_, fail) => { reject = fail; });
    api.mockImplementation(async (path) => path === "/todos/deleted" ? result : {});

    const url = "/todos?id=deleted";
    await open(url);
    expect(address()).toBe(url);
    expect(title()).toBeUndefined();
    expect(gone()).toHaveLength(0);
    expect(host.querySelector('[data-testid="todos-detail-column"] [role="status"]')?.textContent).toContain(t("common.loading"));

    await act(async () => reject(new ApiError(404, "To-do not found", { code: "todo_not_found" })));
    await flush();
    expect(api.mock.calls.filter(([path]) => path === "/todos/deleted")).toHaveLength(1);
    expect(address()).toBe("/todos");
    expect(gone()).toHaveLength(1);
  });

  const failures = [
    ["an offline assistant", new ApiError(503, "Assistant is offline", { code: "assistant_offline" })],
    ["a failed connection", new HubUnreachableError(new TypeError("Failed to fetch"))],
    ["a server error", new ApiError(500, "Internal error", { code: "internal" })],
    ["an unknown assistant", new ApiError(404, "Manager not found", { code: "no_manager" })],
  ] as const;
  it.each(failures)("keeps the calendar link and can retry after %s", async (_description, error) => {
    const linked = todo("t9", "Recovered to-do");
    const read = vi.fn()
      .mockRejectedValueOnce(error)
      .mockResolvedValueOnce({ todo: linked });
    api.mockImplementation(async (path) => path === "/todos/t9" ? read() : {});

    const url = "/todos?view=calendar&mode=month&date=2026-12-01&id=t9&manager=m-home";
    await open(url);
    expect(address()).toBe(url);
    expect(gone()).toHaveLength(0);
    expect(title()).toBeUndefined();
    expect(host.textContent).toContain(t("todos.detail_load_failed"));
    const retry = button(t("todos.retry"), host);
    expect(retry).toBeDefined();

    await act(async () => retry?.click());
    await flush();
    expect(read).toHaveBeenCalledTimes(2);
    expect(title()).toBe(linked.title);
    expect(address()).toBe(url);
    expect(gone()).toHaveLength(0);
  });

  it("ignores a deleted response after navigating to the same id on another assistant", async () => {
    let reject!: (error: unknown) => void;
    const result = new Promise((_, fail) => { reject = fail; });
    const linked = todo("shared", "Another assistant's to-do");
    api.mockImplementation(async (path, init) => {
      if (path !== "/todos/shared") return {};
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      return manager === "m-home" ? result : { todo: linked };
    });
    await open("/todos?id=shared&manager=m-home");
    expect(api).toHaveBeenCalledWith("/todos/shared", expect.anything());
    await act(async () => navigate({ name: "todos", id: "shared", manager: "m-work" }));
    await act(async () => reject(new ApiError(404, "To-do not found", { code: "todo_not_found" })));
    await flush();

    expect(title()).toBe(linked.title);
    expect(address()).toBe("/todos?id=shared&manager=m-work");
    expect(gone()).toHaveLength(0);
  });

  it.each([false, true])("clears the id after deleting the open to-do here (cold = %s)", async (cold) => {
    if (cold) {
      seed({ todos: [todo("t2", "Deploy web")] });
      api.mockImplementation(async (path, init) =>
        path === "/todos/t1" && !init?.method ? { todo: todo("t1", "Release checklist") } : {});
    }
    const click = async (el: Element | undefined | null) => {
      await act(async () => (el as HTMLElement).click());
      await flush();
    };
    await open("/todos?id=t1");
    await click(button(t("todos.more_options")));
    await click(document.querySelector("[role=menuitem]"));
    await click(button(t("todos.delete"), document.querySelector("[role=dialog]")!));
    expect(api.mock.calls.some(([path, init]) => path === "/todos/t1" && init?.method === "DELETE")).toBe(true);
    expect(address()).toBe("/todos");
    expect(toast.mock.calls.map((c) => c[0])).toContain(t("todos.deleted"));
    expect(gone()).toHaveLength(0);
  });

  it("opens a listed to-do while its single-item read is pending", async () => {
    api.mockImplementation(async (path) => path === "/todos/t2" ? new Promise(() => {}) : {});
    const url = "/todos?id=t2";
    await open(url);

    expect(title()).toBe("deploy web");
    expect(api.mock.calls.filter(([path]) => path === "/todos/t2")).toHaveLength(1);
    expect(address()).toBe(url);
    expect(gone()).toHaveLength(0);
  });
});
