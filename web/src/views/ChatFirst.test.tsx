// @vitest-environment jsdom
// Chat-first progressive disclosure for the Web sidebar and main conversation starter:
// 1. Fresh 0-session accounts hide the empty Agents section and Terminal shortcut by default.
// 2. Real Agent activity (active/launching/pending/cached sessions), Settings › Agents opt-in,
//    or explicit Interface Layout pin reveals the Agents section automatically.
// 3. Explicit Interface Layout hide still hides the Agents section even when Agent sessions exist.
// 4. The main conversation starter header no longer promotes "+ New work session"; its primary
//    action is "New chat" navigating to `/persona/new` (and `/persona/new` does not duplicate it).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

const state = vi.hoisted(() => ({
  placements: undefined as PublicPlacements | undefined,
  narrow: false,
  features: [] as string[],
  sessions: {} as Record<string, unknown[]>,
  launches: {} as Record<string, unknown>,
  pins: { sessions: [] as string[], spaces: [] as string[], directories: [] as string[] },
  assistant: {
    machine_id: "m1",
    main: "main-chat",
    sidebar_derived_nav: false,
    conversations: [
      { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
      { machine_id: "m1", session_id: "chat-1", title: "Weekly planning", cwd: "/work", status: "idle", state: "idle", assistant: true },
    ],
  } as Record<string, unknown> | null,
  navigate: vi.fn(),
  openNewAgent: vi.fn(),
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({
    get matches() { return query === "(max-width: 1023px)" && state.narrow; },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => state.placements,
  usePublicUIPlacementsReadOnly: () => (state.placements ? undefined : "not_ready"),
}));

vi.mock("../lib/viewport", async (original) => ({
  ...(await original<typeof import("../lib/viewport")>()),
  useMedia: (query: string) => (query === "(display-mode: standalone)" ? false : state.narrow),
}));

vi.mock("../lib/router", async (original) => ({
  ...(await original<typeof import("../lib/router")>()),
  navigate: (...args: unknown[]) => state.navigate(...args),
}));

vi.mock("../lib/new-agent-open", async (original) => ({
  ...(await original<typeof import("../lib/new-agent-open")>()),
  openNewAgent: (...args: unknown[]) => state.openNewAgent(...args),
}));

const MOCK_MACHINES = [{ id: "m1", name: "Hub", online: true }] as never[];

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) =>
        sel({
          ...s,
          loaded: true,
          machines: MOCK_MACHINES,
          features: state.features,
          sessions: state.sessions as never,
          launches: state.launches as never,
          pins: state.pins as never,
          assistant: state.assistant as never,
        }),
      ),
  };
});

import { initI18n, t } from "../i18n";
import { HOME_FEATURE, getShellEntry, setShellEntry } from "../lib/shell-entry";
import { getAlwaysShowSidebarAgents, setAlwaysShowSidebarAgents } from "../lib/sidebar-agents-visibility";
import { Sidebar, SidebarRail } from "./shell/navigation/Sidebar";
import { PersonaAssistant } from "./shell/overlays/PersonaAssistant";
import {
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_SECTION,
  NAV_SIDEBAR_TERMINAL,
  SIDEBAR_AGENTS_REGION,
} from "./sidebar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

function makePlacements(overrides: UIPlacementBucket[] = []): PublicPlacements {
  const agentsBucket: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
    entries: [
      webEntry(NAV_SIDEBAR_AGENTS_SECTION, "pinned"),
      webEntry(NAV_SIDEBAR_AGENTS_ADD, "pinned"),
      webEntry(NAV_SIDEBAR_TERMINAL, "pinned"),
    ],
  };
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline: [agentsBucket],
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [agentsBucket],
    },
  };
}

let host: HTMLDivElement;
let root: Root;

async function settle() {
  await act(async () => {
    await vi.dynamicImportSettled();
    await Promise.resolve();
  });
}

beforeEach(async () => {
  await initI18n("zh-Hans");
  localStorage.clear();
  sessionStorage.clear();
  state.placements = undefined;
  state.narrow = false;
  state.features = [HOME_FEATURE];
  state.sessions = {};
  state.launches = {};
  state.pins = { sessions: [], spaces: [], directories: [] };
  state.assistant = {
    machine_id: "m1",
    main: "main-chat",
    sidebar_derived_nav: false,
    conversations: [
      { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
      { machine_id: "m1", session_id: "chat-1", title: "Weekly planning", cwd: "/work", status: "idle", state: "idle", assistant: true },
    ],
  };
  state.navigate.mockReset();
  state.openNewAgent.mockReset();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  sessionStorage.clear();
  vi.unstubAllGlobals();
});

describe("Web chat-first sidebar progressive disclosure", () => {
  it("hides the empty Agents section and Terminal shortcut on a fresh 0-session account", async () => {
    expect(getShellEntry()).toBe(false);
    expect(getAlwaysShowSidebarAgents()).toBe(false);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).toBeNull();
    // Main chat and Persona chats remain primary and visible.
    expect(host.querySelector("[data-main-chat-row]")).not.toBeNull();

    // Collapsed SidebarRail also hides the New Agent foot button while Agents are auto-hidden.
    await act(async () => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).toBeNull();
    expect(host.querySelector(`a[aria-label="${t("sidebar.new_chat")}"]`)).not.toBeNull();
  });

  it("automatically reveals Agents once a real Agent session or launch exists", async () => {
    state.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-1", title: "Refactor auth", cwd: "/work", status: "working", state: "working" }],
    };

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    // Terminal remains opt-in even after Agents appears.
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).toBeNull();

    // SidebarRail also restores the New Agent button when Agents are shown.
    await act(async () => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).not.toBeNull();
  });

  it("reveals Agents and Terminal when explicitly enabled via Settings › Agents preferences", async () => {
    setAlwaysShowSidebarAgents(true);
    setShellEntry(true);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).not.toBeNull();
  });

  it("honors explicit Interface Layout pinned/hidden overrides for sidebar-agents-section", async () => {
    // Explicit pinned override shows Agents even at 0 sessions.
    state.placements = makePlacements([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
        entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "pinned" }],
      },
    ]);
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();

    // Explicit hidden override hides Agents even when sessions exist and Settings opt-in is on.
    setAlwaysShowSidebarAgents(true);
    state.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-1", title: "Worker", cwd: "/work", status: "working", state: "working" }],
    };
    state.placements = makePlacements([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
        entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" }],
      },
    ]);
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).toBeNull();
  });

  it("reveals Agents while an Agent launch is starting and in SidebarDerived when sessions appear", async () => {
    state.launches = {
      "launch-1": { id: "launch-1", machineId: "m1", cwd: "/work", launcher: "claude", text: "Fix build", phase: "starting" },
    };
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();

    // Derived sidebar hides work tabs on 0 sessions, then reveals them when a session arrives.
    state.launches = {};
    state.sessions = {};
    state.assistant = { ...state.assistant!, sidebar_derived_nav: true };
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);

    state.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-2", title: "Dispatched task", cwd: "/work", status: "working", state: "working" }],
    };
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    expect([...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) => el.getAttribute("data-primary-tab"))).toEqual([
      "chats", "dispatched", "local",
    ]);
  });
});

describe("Web chat-first main conversation header and starter copy", () => {
  it("replaces '+ New work session' in the main starter header with 'New chat' and chat-first copy", async () => {
    state.assistant = {
      machine_id: "m1",
      main: "",
      conversations: [],
    };

    await act(async () => {
      root.render(<PersonaAssistant onToggleSidebar={() => {}} />);
    });
    await settle();

    const header = host.querySelector("[data-chat-header]")!;
    expect(header).not.toBeNull();
    expect(header.textContent).not.toContain(t("personaassistant.start_work_session"));
    expect(header.querySelector(`button[aria-label="${t("personaassistant.start_work_session")}"]`)).toBeNull();

    const newChatButtons = [...header.querySelectorAll("button")].filter(
      (b) => b.textContent?.includes(t("sidebar.new_chat")) || b.getAttribute("aria-label") === t("sidebar.new_chat"),
    );
    expect(newChatButtons.length).toBeGreaterThan(0);

    act(() => newChatButtons[0]!.click());
    expect(state.navigate).toHaveBeenCalledWith({ name: "persona-new" });
    expect(state.openNewAgent).not.toHaveBeenCalled();

    // Starter body explains chat-first delegation (direct answers + background Agent dispatch).
    expect(host.textContent).toContain(t("personaassistant.empty_body"));
    expect(host.textContent).toContain("派 Agent");
    expect(host.textContent).not.toContain("查看各电脑上 Agent 的进展");
  });

  it("does not render a redundant New chat button on /persona/new", async () => {
    await act(async () => {
      root.render(<PersonaAssistant fresh onToggleSidebar={() => {}} />);
    });
    await settle();

    const header = host.querySelector("[data-chat-header]")!;
    expect(header).not.toBeNull();
    expect(header.textContent).not.toContain(t("personaassistant.start_work_session"));
    expect(header.textContent).not.toContain(t("sidebar.new_chat"));
  });
});
