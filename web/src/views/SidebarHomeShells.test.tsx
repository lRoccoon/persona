// @vitest-environment jsdom
// A computer's home space, My terminals (docs/integrations/terminal.md §19), in the Agents sidebar: the hub marks it
// (`role: "home"` in the listing, `space_role: "home"` on its sessions), so it is named My terminals, never by the node's
// label; with an Agent there it is one group holding the Agent and the shells, not two; it is never renamed from here;
// herdr's own "~" workspace stays an ordinary one; and its shell lights up as the open row on the Terminal page.
import { act } from "react";
import { writeSidebarDerivedNav } from "../lib/labs";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { seedAgentsDisplay } from "../lib/agents-display";
import { loadPages } from "../lib/lazy-page";
import { resetAgentListFilters } from "../lib/agent-list-filters";
import { setSidebarTerminals } from "../lib/sidebar-terminals";
import { setShellEntry } from "../lib/shell-entry";
import { resetHomeSpaces } from "../lib/space-name";
import { connect, reset } from "../lib/store";
import type { PanesResponse } from "../lib/terminals";
import type { Machine, Session } from "../lib/types";
import { Sidebar } from "./shell/navigation/Sidebar";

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

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static all: FakeSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  constructor() {
    FakeSocket.all.push(this);
  }
  send() {}
  close() {
    this.readyState = 3;
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  push(msg: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
}

const LABEL = "Persona ~/"; // the node's label for the home space: never drawn
const mac: Machine = { id: "mac", name: "Workstation", online: true };
const base = { machine_id: "mac", status: "idle", state: "idle", space_kind: "herdr", cwd: "/home/me" } as const;
// an Agent started in a tab of My terminals (idle: with shells listed its group still never folds into Idle spaces), and
// one working in herdr's own "~" workspace (an ordinary one)
const inHome: Session = { ...base, session_id: "home-agent", title: "Tidy the dotfiles", space_id: "w9", space_name: LABEL, space_role: "home", slot_id: "w9:t2", slot_name: "claude", pane_id: "w9:p2" };
const inTilde: Session = { ...base, status: "working", state: "working", session_id: "tilde-agent", title: "Check the backup script", space_id: "w18", space_name: "~", slot_id: "w18:t1", slot_name: "1", pane_id: "w18:p1" };
const panes: PanesResponse = {
  hosts: [
    {
      kind: "herdr",
      stream: true,
      control: true,
      new_tab: true,
      abilities: { rename: true, close_pane: true, split: true, close_tab: true, git: true, run_here: true, home_space: true },
      workspaces: [
        { id: "w18", label: "~", number: 1, cwd: "/home/me" },
        { id: "w9", label: LABEL, number: 2, cwd: "/home/me", role: "home" },
      ],
      tabs: [
        { id: "w18:t1", workspace_id: "w18", label: "1", number: 1 },
        { id: "w9:t1", workspace_id: "w9", label: "shell", number: 1 },
        { id: "w9:t2", workspace_id: "w9", label: "claude", number: 2 },
      ],
      panes: [
        { pane: "w18:p1", terminal: "pane:w18:p1", tab_id: "w18:t1", workspace_id: "w18", agent: "claude", status: "idle", session_id: "tilde-agent", cwd: "/home/me" },
        { pane: "w9:p1", terminal: "pane:w9:p1", tab_id: "w9:t1", workspace_id: "w9", title: "zsh", cwd: "/home/me" },
        { pane: "w9:p2", terminal: "pane:w9:p2", tab_id: "w9:t2", workspace_id: "w9", agent: "claude", status: "idle", session_id: "home-agent", cwd: "/home/me" },
      ],
    },
  ],
};

const json = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  writeSidebarDerivedNav(false);
  sessionStorage.clear();
  setSidebarTerminals(true);
  reset();
  resetHomeSpaces();
  seedAgentsDisplay({ show_botmux: true, configured: true, show_filter: false });
  resetAgentListFilters();
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    if (url.endsWith("/api/v1/machines/mac/panes")) return json(panes);
    if (url.endsWith("/api/v1/sessions")) return json({ sessions: [inHome, inTilde] });
    if (url.endsWith("/api/v1/machines")) return json({ machines: [mac] });
    if (url.endsWith("/api/v1/todos")) return json({ todos: [] });
    return json({});
  }));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetAgentListFilters();
  vi.unstubAllGlobals();
});

async function mountSidebar(grouping: "machine" | "space", route: Parameters<typeof Sidebar>[0]["route"] = { name: "home" }, sessions = [inHome, inTilde]) {
  localStorage.setItem("persona.agentGrouping", grouping);
  connect();
  const sock = FakeSocket.all[FakeSocket.all.length - 1]!;
  sock.open();
  sock.push({ type: "hello", server_version: "v1", features: ["terminal_panes", "pane_home_space"] });
  sock.push({ type: "machines", machines: [mac] });
  sock.push({ type: "sessions", machine_id: "mac", sessions });
  act(() => root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

/** An Agent's row, by its title. */
const agentRow = (s: Session) => [...host.querySelectorAll("span")].find((e) => e.children.length === 0 && e.textContent === s.title)!;
const shellRow = () => host.querySelector<HTMLAnchorElement>('a[data-shell-row="term:mac/pane:w9:p1"]')!;
/** The headings that read exactly `name` (a group's title, never a row's). */
const headings = (name: string) => [...host.querySelectorAll("span")].filter((s) => s.children.length === 0 && s.textContent === name);
/** The smallest block holding both. */
const together = (a: Element, b: Element) => {
  for (let p = a.parentElement; p; p = p.parentElement) if (p.contains(b)) return p;
  return null;
};

beforeAll(async () => {
  await (await import("../ui/CodingAgentAvatar")).avatarParts.load();
});

describe("My terminals in the Agents sidebar", () => {
  for (const grouping of ["machine", "space"] as const) {
    it(`by ${grouping}: one My terminals group holds its Agent and its shells; "~" stays an ordinary space`, async () => {
      await mountSidebar(grouping);
      const mine = t("lib-terminals.my_terminals");
      expect(headings(mine)).toHaveLength(1);
      expect(host.textContent).not.toContain(LABEL);
      const agent = agentRow(inHome);
      expect(agent).toBeTruthy();
      expect(shellRow()).toBeTruthy();
      expect(shellRow().getAttribute("href")).toBe("/shell/mac/pane%3Aw9%3Ap1");
      // the Agent and the shell under the one heading, the "~" workspace's Agent under a heading of its own
      const group = together(headings(mine)[0]!, shellRow())!;
      expect(group.contains(agent)).toBe(true);
      expect(headings("~")).toHaveLength(1);
      expect(group.contains(agentRow(inTilde))).toBe(false);
      expect(group.contains(headings("~")[0]!)).toBe(false);
    });
  }

  it("names the group My terminals with the shell listing off too", async () => {
    setSidebarTerminals(false);
    await mountSidebar("space", { name: "home" }, [{ ...inHome, status: "working", state: "working" }, inTilde]);
    expect(headings(t("lib-terminals.my_terminals"))).toHaveLength(1);
    expect(host.querySelector("a[data-shell-row]")).toBeNull();
    expect(host.textContent).not.toContain(LABEL);
  });

  it("lights the shell on screen on the Terminal page, with the Terminal row", async () => {
    setShellEntry(true);
    await mountSidebar("machine", { name: "shell", mid: "mac", id: "pane:w9:p1" });
    expect(shellRow().getAttribute("aria-current")).toBe("page");
    const terminal = host.querySelector<HTMLAnchorElement>('a[href="/shell"]')!;
    expect(terminal.getAttribute("aria-current")).toBe("page");
  });

  it("the Terminal row takes the shell's place on the Terminal page instead of adding an entry", async () => {
    setShellEntry(true);
    history.replaceState(null, "", "/shell/mac/pane%3Aw9%3Ap1");
    await mountSidebar("machine", { name: "shell", mid: "mac", id: "pane:w9:p1" });
    const entries = history.length;
    await act(async () => host.querySelector<HTMLAnchorElement>('a[href="/shell"]')!.click());
    expect(location.pathname).toBe("/shell");
    expect(history.length).toBe(entries);
  });

  it("offers Rename space for herdr's own \"~\" workspace and never for My terminals", async () => {
    await mountSidebar("space");
    const menuOf = async (name: string) => {
      const button = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.space_actions_named", { name })}"]`)!;
      expect(button).toBeTruthy();
      await act(async () => button.click());
      await flush();
      const items = [...document.querySelectorAll('[role="menuitem"]')].map((e) => e.textContent ?? "");
      await act(async () => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
      await flush();
      return items;
    };
    const rename = t("agentmenus.rename_space");
    const tilde = await menuOf("~");
    expect(tilde.some((x) => x.includes(rename.replace(/…$/, "")))).toBe(true);
    const mine = await menuOf(t("lib-terminals.my_terminals"));
    expect(mine.length).toBeGreaterThan(0);
    expect(mine.some((x) => x.includes(rename.replace(/…$/, "")))).toBe(false);
  });
});

// A current hub's sidebar draws the paged list (sessions_list + sessions_agents_only), whose By space is the hub's catalog:
// it names a space by its first session's space_name and carries no role, so the page names the home space's group from
// the rows it reads (`space_role: "home"`, lib/space-name.ts noteHomeRows).
describe("My terminals in the paged Agents list", () => {
  const PAGED = ["sessions_list", "sessions_lookup", "sessions_agents_only", "sessions_page_counts", "sessions_catalog", "terminal_panes", "pane_home_space"];

  async function mountPaged(grouping: "machine" | "space", rows: Session[]) {
    await loadPages(); // the list by group is a chunk of its own
    vi.stubGlobal("fetch", vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname.endsWith("/sessions")) {
        // a section's read names its space as a machine and id pair (lib/session-list.ts listPair)
        const space = url.searchParams.get("space");
        const listed = space ? rows.filter((r) => JSON.stringify([r.machine_id, r.space_id]) === space) : rows;
        if (url.searchParams.has("catalog")) {
          // as the hub names a space: its first row's space_name, the node's label for the home space
          const spaces = [...new Set(rows.map((r) => r.space_id!))].map((id) => {
            const first = rows.find((r) => r.space_id === id)!;
            return { machine_id: first.machine_id, id, name: first.space_name ?? id, path: first.cwd, total: rows.filter((r) => r.space_id === id).length };
          });
          return json({ revision: "r1", total: rows.length, projects: [], spaces });
        }
        const counts = {
          total: listed.length, revision: "r1", project: {}, machine: { mac: rows.length },
          state: { idle: rows.filter((r) => r.state === "idle").length, working: rows.filter((r) => r.state === "working").length },
          group: Object.fromEntries(rows.map((r) => [r.space_id!, rows.filter((x) => x.space_id === r.space_id).length])),
        };
        if (url.searchParams.has("counts") && !url.searchParams.has("since")) return json(counts);
        return json({ sessions: listed, remove: [], added: [], has_more: false, revision: "r1", total: listed.length, counts });
      }
      if (url.pathname.endsWith("/machines")) return json({ machines: [mac] });
      if (url.pathname.endsWith("/pins")) return json({ sessions: [], spaces: [] });
      if (url.pathname.endsWith("/todos")) return json({ todos: [] });
      return json({});
    }));
    localStorage.setItem("persona.agentGrouping", grouping);
    act(() => {
      connect();
      const sock = FakeSocket.all[FakeSocket.all.length - 1]!;
      sock.open();
      sock.push({ type: "hello", server_version: "v1", features: PAGED });
      sock.push({ type: "machines", machines: [mac] });
    });
    await flush();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
  }

  it("by space: the home space's group is My terminals, herdr's \"~\" an ordinary group, and the node's label is never drawn", async () => {
    await mountPaged("space", [inHome, inTilde]);
    const agents = host.querySelector<HTMLElement>("[data-sidebar-agents]")!;
    expect(agents.querySelector("[data-session-groups]")).not.toBeNull(); // the paged list's sections, not the complete list
    expect(headings(t("lib-terminals.my_terminals"))).toHaveLength(1);
    expect(headings("~")).toHaveLength(1);
    expect(agentRow(inHome)).toBeTruthy();
    expect(host.textContent).not.toContain(LABEL);
  });

  it("by machine: an Agent in My terminals is listed without the node's label", async () => {
    await mountPaged("machine", [inHome, inTilde]);
    expect(host.querySelector("[data-session-groups]")).not.toBeNull();
    expect(agentRow(inHome)).toBeTruthy();
    expect(host.textContent).not.toContain(LABEL);
  });
});
