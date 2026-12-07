// @vitest-environment jsdom
// The personal-todos module (#19908): its page, sidebar entry, and trilingual strings come from the module host.
// When the hub lacks module.personal-todos (default off) or the browser switches it off, zero module chunks and zero
// locale catalogs are ever requested (including on idle and link hover).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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

vi.mock("./PersonalTodosPage", () => ({
  PersonalTodosPage: ({ path }: { path: readonly string[] }) => (
    <div data-testid="personal-todos-mock-page">{path.join("/")}</div>
  ),
}));

import {
  connectModuleHub,
  MODULES_FEATURE,
  registerModule,
  resetModulesForTest,
  type ModuleDescriptor,
} from "../../core/module-host";
import { ModulePage } from "../../core/ModulePage";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../../core/module-switch";
import { t } from "../../i18n";
import { preloadPages } from "../../lib/lazy-page";
import { setSidebarCollapsed } from "../../lib/layout";
import { href, parse } from "../../lib/router";
import { getState, reset, subscribe } from "../../lib/store";
import { Sidebar } from "../../views/Sidebar";
import { personalTodos } from "./module";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chunk = vi.fn();
const catalog = vi.fn();

function counted(over: Partial<ModuleDescriptor> = {}): ModuleDescriptor {
  const locales = Object.fromEntries(
    Object.entries(personalTodos.locales!).map(([lang, load]) => [lang, () => (catalog(lang), load())]),
  );
  return { ...personalTodos, locales, load: () => (chunk(), personalTodos.load()), ...over };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const links = () => [...host.querySelectorAll<HTMLAnchorElement>("a")].map((a) => a.textContent?.trim() ?? "");

const renderSidebar = async () => {
  act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
};

beforeEach(() => {
  connectModuleHub(getState, subscribe);
  localStorage.clear();
  localStorage.setItem("fold:pages:more", "0");
  forgetModuleSwitches();
  resetModulesForTest();
  chunk.mockClear();
  catalog.mockClear();
  setSidebarCollapsed(false);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  localStorage.clear();
  forgetModuleSwitches();
  vi.unstubAllGlobals();
});

describe("the personal-todos module", () => {
  it("declares its id, hub feature flag module.personal-todos, route, nav item, and i18n namespace", () => {
    expect(personalTodos.id).toBe("personal-todos");
    expect(personalTodos.feature).toBe("module.personal-todos");
    expect(personalTodos.i18nNamespaces).toEqual(["personal-todos"]);
    expect(personalTodos.routes?.map((r) => r.base)).toEqual(["personal-todos"]);
    expect(personalTodos.navItems?.map((n) => ({ path: n.path, icon: n.icon, color: n.color }))).toEqual([
      { path: "/personal-todos", icon: "checklist", color: "teal" },
    ]);
    expect(personalTodos.chatSlots ?? []).toEqual([]);
    expect(personalTodos.settingsTabs ?? []).toEqual([]);
  });

  it("loads zero chunks and zero locale catalogs when the hub omits module.personal-todos", async () => {
    registerModule(counted());
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "other"] });
    await renderSidebar();
    expect(links()).not.toContain(t("sidebar.nav_personal_todos"));
    expect(parse("/personal-todos")).toEqual({ name: "not-found", path: "/personal-todos" });
    expect(parse("/personal-todos/calendar")).toEqual({ name: "not-found", path: "/personal-todos/calendar" });

    act(() => root.render(<ModulePage route={{ name: "module", module: "personal-todos", base: "personal-todos", path: [] }} />));
    await flush();
    expect(host.querySelector('[data-testid="personal-todos-mock-page"]')).toBeNull();
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it("loads zero chunks and zero locale catalogs when switched off in this browser", async () => {
    setModuleSwitchedOff("personal-todos", true);
    registerModule(counted());
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.personal-todos"] });
    await renderSidebar();
    expect(links()).not.toContain(t("sidebar.nav_personal_todos"));
    expect(parse("/personal-todos")).toEqual({ name: "not-found", path: "/personal-todos" });

    act(() => root.render(<ModulePage route={{ name: "module", module: "personal-todos", base: "personal-todos", path: [] }} />));
    await flush();
    expect(host.querySelector('[data-testid="personal-todos-mock-page"]')).toBeNull();
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it("registers its sidebar entry and routes without loading code until drawn when the hub serves module.personal-todos", async () => {
    registerModule(counted());
    Object.assign(getState(), { loaded: true, features: ["tasks_contracts_v1", MODULES_FEATURE, "module.personal-todos"] });
    await renderSidebar();
    expect(links()).toContain(t("sidebar.nav_personal_todos"));
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();

    expect(parse("/personal-todos")).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: [] });
    expect(parse("/personal-todos/calendar")).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"] });
    expect(href({ name: "module", module: "personal-todos", base: "personal-todos", path: [] })).toBe("/personal-todos");
    expect(href({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"] })).toBe("/personal-todos/calendar");

    const route = parse("/personal-todos/calendar");
    if (route.name !== "module") throw new Error("expected module route");
    act(() => root.render(<Suspense fallback={null}><ModulePage route={route} /></Suspense>));
    await vi.waitFor(async () => {
      await flush();
      expect(host.querySelector('[data-testid="personal-todos-mock-page"]')?.textContent).toBe("calendar");
    }, { timeout: 4000 });
    expect(catalog).toHaveBeenCalledTimes(1);
    expect(chunk).toHaveBeenCalledTimes(1);
  });

  describe("preloading on link intent only", () => {
    async function warm(loads: boolean) {
      let idle: (() => void) | undefined;
      const stop = preloadPages({
        document,
        requestIdleCallback: (run) => ((idle = run), 1),
        cancelIdleCallback: () => {},
      });
      idle?.();
      await flush();
      const idled = { chunk: chunk.mock.calls.length, catalog: catalog.mock.calls.length };
      const link = document.createElement("a");
      link.href = "/personal-todos";
      document.body.append(link);
      link.dispatchEvent(new Event("pointerover", { bubbles: true }));
      if (loads) await vi.waitFor(() => expect(chunk).toHaveBeenCalled(), { timeout: 5000, interval: 10 });
      else for (let i = 0; i < 40; i++) await flush();
      const hovered = { chunk: chunk.mock.calls.length, catalog: catalog.mock.calls.length };
      stop();
      link.remove();
      return { idled, hovered };
    }

    it("loads nothing at idle and warms strings and chunk once on hover when on", async () => {
      registerModule(counted());
      Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.personal-todos"] });
      expect(await warm(true)).toEqual({ idled: { chunk: 0, catalog: 0 }, hovered: { chunk: 1, catalog: 1 } });
    });

    it("loads nothing on idle or hover when off or unadvertised by the hub", async () => {
      const none = { idled: { chunk: 0, catalog: 0 }, hovered: { chunk: 0, catalog: 0 } };
      registerModule(counted());
      Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "other"] });
      expect(await warm(false)).toEqual(none);

      resetModulesForTest();
      setModuleSwitchedOff("personal-todos", true);
      registerModule(counted());
      Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.personal-todos"] });
      expect(await warm(false)).toEqual(none);
    });
  });
});
