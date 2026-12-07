// @vitest-environment jsdom
// To-dos split into Personal To-dos and Tasks (#24893): with the Task Kernel on, the sidebar lists Tasks (with what needs
// the owner) and Personal To-dos in the list, its module up or not, and no To-dos; with it off, To-dos stays as it was.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
// two to-dos need the owner, as the hub's board counts them
vi.mock("../lib/todo-owner-needs", async (original) => ({
  ...(await original<typeof import("../lib/todo-owner-needs")>()),
  useTodoRead: () => ({ layout: true, board: { counts: { needs_you: 2 } }, foldChildren: true }),
}));
import { t } from "../i18n";
import { MODULES } from "../modules";
import { connectModuleHub } from "../core/module-host";
import { forgetModuleSwitches } from "../core/module-switch";
import { setModuleSwitchedOff } from "../core/module-switch-write";
import { chooseManager, resetManagerChoice } from "../lib/manager-choice";
import { resetRoster, setRoster } from "../lib/managers";
import { href } from "../lib/router";
import { connect, getState, reset, subscribe } from "../lib/store";
import { resetPersonalTodosExplicitlyDisabledForTest, syncPersonalTodosModuleView } from "../lib/todos-split";
import { type NavPage, useNavPages } from "./Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
class FakeSocket {
  static all: FakeSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  constructor() { FakeSocket.all.push(this); }
  send() {}
  close() { this.readyState = 3; }
  open() { this.readyState = 1; this.onopen?.(); }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}
const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
// the core-only lane (#13932) runs without the modules
const withPersonalTodos = MODULES.some((m) => m.id === "personal-todos");

let host: HTMLDivElement, root: Root;
let read: ReturnType<typeof useNavPages> | undefined;
function Table() {
  read = useNavPages();
  return null;
}

async function render(features: string[]) {
  vi.stubGlobal("fetch", vi.fn(() => json({})));
  // the modules the hello announces, as the shell reads them (App.tsx)
  connectModuleHub(getState, subscribe);
  act(() => {
    connect();
    const socket = FakeSocket.all.at(-1)!;
    socket.open();
    socket.push({ type: "hello", features });
  });
  await flush();
  act(() => root.render(<Table />));
  await flush();
  return read!;
}
const keys = (pages: NavPage[]) => pages.map((p) => p.k);

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  resetPersonalTodosExplicitlyDisabledForTest();
  resetRoster();
  resetManagerChoice();
  reset();
  read = undefined;
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  forgetModuleSwitches();
  resetPersonalTodosExplicitlyDisabledForTest();
  resetRoster();
  resetManagerChoice();
  reset();
  vi.unstubAllGlobals();
});

describe.runIf(withPersonalTodos)("To-dos split into Personal To-dos and Tasks", () => {
  it("lists Personal To-dos and Tasks in To-dos' place, Tasks with what needs the owner", async () => {
    const { all, pages, more } = await render(["tasks_contracts_v1", "modules", "module.personal-todos"]);
    expect(keys(all)).not.toContain("todos");
    expect(keys(pages)).toEqual(expect.arrayContaining(["tasks", "personal-todos"]));
    expect(keys(more)).not.toContain("tasks");
    expect(keys(more)).not.toContain("personal-todos");
    const tasks = all.find((p) => p.k === "tasks")!;
    expect(tasks.badge).toBe(2);
    expect(tasks.badgeTone).toBe("attention");
    expect(tasks.badgeLabel).toBe(t("sidebar.tasks_badge_title", { count: 2 }));
  });

  it("hides To-dos as soon as the Task Kernel is on, Personal To-dos there before its module is up", async () => {
    const { all, pages } = await render(["tasks_contracts_v1", "modules"]);
    expect(keys(all)).not.toContain("todos");
    expect(keys(pages)).toEqual(expect.arrayContaining(["tasks", "personal-todos"]));
    const personal = all.find((p) => p.k === "personal-todos")!;
    expect(personal.label).toBe(t("sidebar.nav_personal_todos"));
    expect(href(personal.to)).toBe("/personal-todos");
    expect(all.find((p) => p.k === "tasks")!.badge).toBe(2);
  });

  it("keeps To-dos alone with the Task Kernel off", async () => {
    const { all } = await render(["modules"]);
    expect(keys(all)).toContain("todos");
    expect(keys(all)).not.toContain("tasks");
    expect(keys(all)).not.toContain("personal-todos");
  });

  it("omits Personal To-dos completely when hidden in this browser, whether served or not, and restores when unhidden", async () => {
    setModuleSwitchedOff("personal-todos", true);
    const { all } = await render(["tasks_contracts_v1", "modules", "module.personal-todos"]);
    expect(keys(all)).toContain("tasks");
    expect(keys(all)).not.toContain("todos");
    expect(keys(all)).not.toContain("personal-todos");

    // Unhiding in this browser immediately brings Personal To-dos back into the sidebar.
    act(() => { setModuleSwitchedOff("personal-todos", false); });
    await flush();
    expect(keys(read!.all)).toContain("personal-todos");
    expect(keys(read!.pages)).toContain("personal-todos");
  });

  it("omits the Personal To-dos placeholder when explicitly disabled on the shown manager without affecting other managers, and restores when re-enabled", async () => {
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true },
        { id: "work", name: "Work", online: true, tasks_contracts_v1: true },
      ],
    });
    syncPersonalTodosModuleView("assistant", { enabled: [], disabled: ["personal-todos"], loaded: [] });

    const { all } = await render(["tasks_contracts_v1", "modules"]);
    expect(keys(all)).toContain("tasks");
    expect(keys(all)).not.toContain("todos");
    expect(keys(all)).not.toContain("personal-todos");

    // Another manager still in default opt_in keeps the onboarding placeholder.
    act(() => chooseManager("work"));
    await flush();
    expect(keys(read!.all)).toContain("personal-todos");
    expect(keys(read!.pages)).toContain("personal-todos");

    // Switching back to the disabled manager omits it again until re-enabled.
    act(() => chooseManager(null));
    await flush();
    expect(keys(read!.all)).not.toContain("personal-todos");

    act(() => syncPersonalTodosModuleView("assistant", { enabled: ["personal-todos"], disabled: [], loaded: [] }));
    await flush();
    expect(keys(read!.all)).toContain("personal-todos");
    expect(keys(read!.pages)).toContain("personal-todos");
  });
});
