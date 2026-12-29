// @vitest-environment jsdom
// Real-store sidebar nav_page and NavPageIcon isolation across assistant switches (#18655):
// switching to an assistant without an extension immediately hides the previous assistant's entries,
// badges, and template icons on first paint (in light and dark modes), and NavPageIcon always fetches
// nav_icon_url with the owning assistant's X-Persona-Manager header.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../lib/extension-ui";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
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

const hub = vi.hoisted(() => ({
  features: ["extensions", "extension_ui_slots"] as string[],
  listeners: new Map<string, ((msg: Record<string, unknown>) => void)[]>(),
}));

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    getState: () => ({ ...real.getState(), features: hub.features, conn: "online", version: "1" }),
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({ ...real.getState(), features: hub.features, conn: "online", version: "1" } as ReturnType<typeof real.getState>),
    onHubEvent: (type: string, l: (msg: Record<string, unknown>) => void) => {
      hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
      return () => {};
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const BRAND_ICON = "/api/v1/extensions/example-brand/-/nav-icon?v=1.0.0";
const HOME_ONLY: UIPlace = {
  extension: "example-home",
  extension_name: "Home Only",
  id: "today",
  title: "Home Today",
  placement: "nav_page",
  icon: "calendar",
  badge: { text: "9", tone: "danger" },
  nav_icon_url: "/api/v1/extensions/example-home/-/nav-icon?v=1.0.0",
};
const SHARED_BRAND = (title: string, badge: string): UIPlace => ({
  extension: "example-brand",
  extension_name: "Brand",
  id: "home",
  title,
  placement: "nav_page",
  icon: "star",
  badge: { text: badge, tone: "neutral" },
  nav_icon_url: BRAND_ICON,
});

let host: HTMLDivElement;
let root: Root;
let iconFetches: { url: string; manager: string | null }[];
let slotResponses: Record<string, UIPlace[] | (() => Promise<UIPlace[]>)>;
let revokedUrls: string[];

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const waitFor = async (check: () => void) => {
  await vi.waitFor(async () => {
    await act(async () => {
      await Promise.resolve();
    });
    check();
  });
};

// Cold-transform the i18n/manager/Sidebar graph outside the per-test 5s budget (docs/lessons/testing.md); each test still resets modules and re-imports.
beforeAll(async () => {
  await Promise.all([import("../i18n"), import("../lib/manager-choice"), import("./shell/navigation/Sidebar")]);
}, 60_000);

beforeEach(async () => {
  vi.resetModules();
  localStorage.clear();
  localStorage.setItem("fold:pages:more", "0"); // More open: a page that waits under it is drawn
  localStorage.setItem("persona.token", `synthetic-${Math.random()}`);
  history.replaceState(null, "", "/");
  document.documentElement.classList.remove("dark");
  hub.features = ["extensions", "extension_ui_slots"];
  hub.listeners.clear();
  iconFetches = [];
  revokedUrls = [];
  slotResponses = { home: [HOME_ONLY], work: [] };
  let blobSeq = 0;

  class MockImage {
    decoding = "";
    referrerPolicy = "";
    naturalWidth = 64;
    naturalHeight = 64;
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    set src(_value: string) {
      queueMicrotask(() => this.onload?.());
    }
  }
  vi.stubGlobal("Image", MockImage);
  Object.defineProperty(URL, "createObjectURL", {
    configurable: true,
    value: vi.fn(() => `blob:nav-mgr-${++blobSeq}`),
  });
  Object.defineProperty(URL, "revokeObjectURL", {
    configurable: true,
    value: vi.fn((u: string) => revokedUrls.push(u)),
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(String(input), location.href);
      const manager = new Headers(init?.headers).get("X-Persona-Manager");
      if (url.pathname === "/api/v1/managers") {
        return Response.json({
          default: "home",
          managers: [
            { id: "home", name: "Home", online: true, builtin: true },
            { id: "work", name: "Work", online: true },
          ],
        });
      }
      if (url.pathname === "/api/v1/extensions/-/ui") {
        const entry = slotResponses[manager ?? "home"] ?? [];
        const list = typeof entry === "function" ? await entry() : entry;
        return Response.json({ ui: list });
      }
      if (url.pathname.endsWith("/-/nav-icon")) {
        iconFetches.push({ url: url.pathname + url.search, manager });
        return new Response(new Uint8Array(32), { status: 200, headers: { "Content-Type": "image/png" } });
      }
      return Response.json({});
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.documentElement.classList.remove("dark");
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("Sidebar nav_page and NavPageIcon per-assistant isolation", () => {
  it.each(["light", "dark"] as const)(
    "immediately hides previous assistant nav_page entries, badges, and icons on switch without flash (%s mode)",
    async (scheme) => {
      if (scheme === "dark") document.documentElement.classList.add("dark");
      const { initI18n } = await import("../i18n");
      await initI18n("en");
      const { restoreLocalEnabledNavPages } = await import("../lib/sidebar-display");
      restoreLocalEnabledNavPages(["p:example-home/today", "p:example-brand/home"]);
      const managers = await import("../lib/manager-choice");
      managers.resetManagerChoice();
      managers.setRosterDefault("home");
      let releaseWork!: (list: UIPlace[]) => void;
      slotResponses = {
        home: [HOME_ONLY],
        work: () => new Promise((resolve) => { releaseWork = resolve; }),
      };

      const { Sidebar } = await import("./shell/navigation/Sidebar");
      await act(async () => {
        root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />);
      });
      await waitFor(() => {
        expect(host.textContent).toContain("Home Today");
        expect(host.querySelector("[data-nav-template-icon]")).not.toBeNull();
      });
      expect(host.textContent).toContain("9");
      expect(iconFetches).toEqual([{ url: HOME_ONLY.nav_icon_url, manager: "home" }]);

      // Switch to work while work's slot request is still pending: home's entry, badge, and template icon vanish immediately.
      await act(async () => {
        managers.chooseManager("work");
      });
      expect(host.textContent).not.toContain("Home Today");
      expect(host.querySelector('a[href="/extension/example-home/today"]')).toBeNull();
      expect(host.querySelector("[data-nav-template-icon]")).toBeNull();

      releaseWork([]);
      await flush();
      expect(host.textContent).not.toContain("Home Today");
      expect(host.querySelector('a[href="/extension/example-home/today"]')).toBeNull();
    },
  );

  it("fetches NavPageIcon from the owning assistant when both assistants share the same nav_icon_url", async () => {
    const { initI18n } = await import("../i18n");
    await initI18n("en");
    const { restoreLocalEnabledNavPages } = await import("../lib/sidebar-display");
    restoreLocalEnabledNavPages(["p:example-home/today", "p:example-brand/home"]);
    const managers = await import("../lib/manager-choice");
    managers.resetManagerChoice();
    managers.setRosterDefault("home");
    slotResponses = {
      home: [SHARED_BRAND("Home Brand", "2")],
      work: [SHARED_BRAND("Work Brand", "5")],
    };

    const { Sidebar, SidebarRail } = await import("./shell/navigation/Sidebar");
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
        </>,
      );
    });
    await waitFor(() => {
      expect(host.textContent).toContain("Home Brand");
      expect(host.querySelectorAll("[data-nav-template-icon]").length).toBe(2);
    });
    expect(iconFetches).toEqual([{ url: BRAND_ICON, manager: "home" }]);

    // Switch to work: old icon masks unmount and revoke, and NavPageIcon fetches with X-Persona-Manager: work.
    await act(async () => {
      managers.chooseManager("work");
    });
    await waitFor(() => {
      expect(host.textContent).toContain("Work Brand");
      expect(host.textContent).not.toContain("Home Brand");
      expect(host.querySelectorAll("[data-nav-template-icon]").length).toBe(2);
    });
    expect(iconFetches).toEqual([
      { url: BRAND_ICON, manager: "home" },
      { url: BRAND_ICON, manager: "work" },
    ]);
    expect(revokedUrls.length).toBeGreaterThanOrEqual(2);
  });
});
