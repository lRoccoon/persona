// @vitest-environment jsdom
// A session's side panel comes back with the session (#5150), also after a reload or with the browser opened again
// (#25359): the open one is kept as it changes, coming back opens it where it was; one closed does not come back. The
// same bounded store keeps the Files tree's open folders, the preview's server and a file's view.
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setAgentOpenMode } from "./agent-open";
import { canGoBack, closePanel, getPanel, getPanelHistory, openPanel, type Panel } from "./panel";
import {
  KEPT, KEPT_DAYS, KEPT_FILES, STORE, belongsTo, bounded, chatKey, forgetPanels, keepOpen, keepPanel, keepPreview, keepSource,
  keepSpot, keptOpen, keptPanel, keptPreview, keptSource, keptSpot, notePlace, oldOpenKey, ownPanel, panelBack, sessionKey,
  useSessionPanels, type SessionPanel,
} from "./panel-memory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const A = { mid: "m1", sid: "a" };
const B = { mid: "m1", sid: "b" };
const gitA: SessionPanel = { kind: "git", mid: "m1", sid: "a", cwd: "/work/web" };
const filesA: SessionPanel = { kind: "files", mid: "m1", sid: "a", cwd: "/work/web" };
const changesA = { kind: "changes", mid: "m1", sid: "a", at: { path: "/work/web/a.ts", call: "c1" } } as SessionPanel;
const DAY = 86_400_000;

/** What an earlier page kept, written as the store holds it. */
function seed(panels: Record<string, unknown>, at = Date.now()) {
  localStorage.setItem(STORE, JSON.stringify({ s: Object.fromEntries(Object.entries(panels).map(([k, panel]) => [k, { at, panel }])), f: {} }));
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});

describe("the memory", () => {
  it("keeps the panel a session shows, and forgets it once none is", () => {
    keepPanel("m1/a", gitA);
    expect(panelBack("m1/a", null)).toEqual(gitA);
    expect(panelBack("m1/b", null)).toBeNull();
    keepPanel("m1/a", null);
    expect(panelBack("m1/a", null)).toBeNull();
    expect(localStorage.getItem(STORE)).toBeNull(); // nothing left: no key
  });

  it("keeps the Files panel where it is, marked as kept, with no mark to flash again", () => {
    expect(keptPanel({ ...filesA, highlight: "a.ts" }, { path: "/work/web/src", file: "/work/web/src/main.ts" })).toEqual({ ...filesA, path: "/work/web/src", file: "/work/web/src/main.ts", kept: true });
    // back at its root with nothing open: it comes back there, not where it was first opened
    expect(keptPanel({ ...filesA, path: "/work/web/src" }, {})).toEqual({ ...filesA, path: undefined, file: undefined, kept: true });
  });

  it("does not replace a panel that is open already (a link stays across pages), and keeps the session's for later", () => {
    keepPanel("m1/a", gitA);
    expect(panelBack("m1/a", { kind: "link", url: "https://example.com" })).toBeNull();
    expect(panelBack("m1/a", null)).toEqual(gitA);
  });

  it("keeps the Background tasks panel at its list, without a run or overview origin", () => {
    const listed: SessionPanel = { kind: "background", mid: "m1", sid: "a" };
    expect(keptPanel({ ...listed, run: "w1" })).toEqual(listed);
    expect(keptPanel({ ...listed, task: "t1", from: "overview" })).toEqual(listed);
  });

  it("keeps the Changes panel at the selected file and scope", () => {
    const whole = { ...changesA, scope: "session" } as SessionPanel;
    keepPanel("m1/a", keptPanel(whole));
    expect(panelBack("m1/a", null)).toEqual(whole);
  });

  it("keeps the last KEPT sessions, none older than KEPT_DAYS", () => {
    const now = Date.now();
    const m: Record<string, { at: number }> = {};
    for (let i = 0; i < KEPT + 5; i++) m[`m1/s${i}`] = { at: now - (KEPT + 5 - i) * 1000 };
    m["m1/old"] = { at: now - KEPT_DAYS * DAY - 1 };
    const kept = bounded(m, KEPT, now);
    expect(Object.keys(kept)).toHaveLength(KEPT);
    expect(kept["m1/s0"]).toBeUndefined();
    expect(kept["m1/old"]).toBeUndefined();
    expect(kept[`m1/s${KEPT + 4}`]).toBeDefined();
    // through the store too
    for (let i = 0; i < KEPT + 2; i++) keepPanel(`m1/t${i}`, { ...gitA, sid: `t${i}` });
    expect(Object.keys(JSON.parse(localStorage.getItem(STORE)!).s)).toHaveLength(KEPT);
  });

  it("forgets what is older than KEPT_DAYS when it is read back", () => {
    seed({ "m1/a": gitA }, Date.now() - KEPT_DAYS * DAY - 1);
    keepPanel("m1/b", { ...gitA, sid: "b" });
    expect(panelBack("m1/a", null)).toBeNull();
    expect(panelBack("m1/b", null)).not.toBeNull();
  });

  it("survives what it cannot read", () => {
    localStorage.setItem(STORE, "not json");
    expect(panelBack("m1/a", null)).toBeNull();
    localStorage.setItem(STORE, JSON.stringify({ s: { "m1/a": { at: Date.now(), panel: { kind: "plan" } }, "m1/b": null }, f: [] }));
    expect(panelBack("m1/a", null)).toBeNull();
    expect(panelBack("m1/b", null)).toBeNull();
    keepPanel("m1/c", gitA);
    expect(panelBack("m1/c", null)).toEqual(gitA);
  });

  it("knows which panels are the session's", () => {
    expect(belongsTo(gitA, A)).toBe(true);
    expect(belongsTo(gitA, B)).toBe(false);
    expect(belongsTo(changesA, A)).toBe(true);
    expect(belongsTo(changesA, B)).toBe(false);
    expect(belongsTo({ kind: "file", mid: "m1", path: "/work/web/a.ts" }, A)).toBe(true);
    expect(belongsTo({ kind: "link", url: "https://example.com" }, A)).toBe(false);
    expect(belongsTo({ kind: "background", mid: "m1", sid: "a" }, A)).toBe(true);
    expect(belongsTo({ kind: "background", mid: "m1", sid: "a" }, B)).toBe(false);
    expect(belongsTo(gitA, null)).toBe(false);
    // a Persona chat owns anything but the panels no conversation owns
    expect(ownPanel({ kind: "task", todo: "t1" }, null)).toEqual({ kind: "task", todo: "t1" });
    expect(ownPanel({ kind: "link", url: "https://example.com" }, null)).toBeNull();
    expect(ownPanel({ kind: "usage" }, null)).toBeNull();
  });

  it("forgets everything on signing out", () => {
    keepPanel("m1/a", gitA);
    keepSource("m1", "/work/web/README.md", true);
    forgetPanels();
    expect(localStorage.getItem(STORE)).toBeNull();
    expect(panelBack("m1/a", null)).toBeNull();
  });
});

describe("the Files tree's open folders", () => {
  it("are kept per session and come back", () => {
    keepOpen("m1", "s1", ["/w/src", "/w/doc"]);
    expect(keptOpen("m1", "s1")).toEqual(["/w/src", "/w/doc"]);
    expect(keptOpen("m1", "s2")).toEqual([]);
    keepOpen("m1", "s1", []);
    expect(keptOpen("m1", "s1")).toEqual([]);
    expect(localStorage.getItem(STORE)).toBeNull();
  });

  it("move from the old key per session into the store, which drops that key only once it holds them", () => {
    localStorage.setItem(oldOpenKey("m1", "s1"), JSON.stringify(["/w/src", 3, "", "/w/doc"]));
    localStorage.setItem(oldOpenKey("m1", "s2"), JSON.stringify(["/w/lib"]));
    expect(keptOpen("m1", "s1")).toEqual(["/w/src", "/w/doc"]);
    expect(localStorage.getItem(oldOpenKey("m1", "s1"))).toBeNull();
    expect(JSON.parse(localStorage.getItem(STORE)!).s["m1/s1"].open).toEqual(["/w/src", "/w/doc"]);
    // a session not opened since keeps its old key untouched
    expect(localStorage.getItem(oldOpenKey("m1", "s2"))).toBe(JSON.stringify(["/w/lib"]));
    // a session whose panel is kept, its folders not yet: they still move
    keepPanel(sessionKey({ mid: "m1", sid: "s2" }), { ...gitA, sid: "s2" });
    expect(keptOpen("m1", "s2")).toEqual(["/w/lib"]);
    expect(panelBack("m1/s2", null)).toEqual({ ...gitA, sid: "s2" });
  });

  it("keep the old key when the store cannot be written", () => {
    localStorage.setItem(oldOpenKey("m1", "s1"), JSON.stringify(["/w/src"]));
    const set = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("QuotaExceededError");
    });
    try {
      expect(keptOpen("m1", "s1")).toEqual(["/w/src"]);
    } finally {
      set.mockRestore();
    }
    expect(localStorage.getItem(oldOpenKey("m1", "s1"))).toBe(JSON.stringify(["/w/src"]));
  });
});

describe("a file's view and the preview", () => {
  it("keeps Source per file, and forgets a file left at Preview and the top", () => {
    keepSource("m1", "/w/README.md", true);
    expect(keptSource("m1", "/w/README.md")).toBe(true);
    expect(keptSource("m1", "/w/OTHER.md")).toBe(false);
    expect(keptSource("m2", "/w/README.md")).toBe(false);
    keepSpot("m1", "/w/README.md", "rendered", { block: 3, offset: 40 });
    keepSource("m1", "/w/README.md", false);
    expect(keptSpot("m1", "/w/README.md", "rendered")).toEqual({ block: 3, offset: 40 });
    keepSpot("m1", "/w/README.md", "rendered", undefined);
    expect(JSON.parse(localStorage.getItem(STORE) ?? "{}").f ?? {}).toEqual({});
  });

  it("keeps where each view was scrolled apart", () => {
    keepSpot("m1", "/w/a.json", "rendered", { line: 120 });
    keepSpot("m1", "/w/a.json", "source", { line: 3 });
    expect(keptSpot("m1", "/w/a.json", "rendered")).toEqual({ line: 120 });
    expect(keptSpot("m1", "/w/a.json", "source")).toEqual({ line: 3 });
  });

  it("keeps the last KEPT_FILES files", () => {
    const t = vi.spyOn(Date, "now");
    try {
      for (let i = 0; i < KEPT_FILES + 3; i++) {
        t.mockReturnValue(1_000_000 + i);
        keepSource("m1", `/w/f${i}.md`, true);
      }
    } finally {
      t.mockRestore();
    }
    // the clock above is long ago: read it at that time
    const f = JSON.parse(localStorage.getItem(STORE)!).f;
    expect(Object.keys(f)).toHaveLength(KEPT_FILES);
    expect(f["m1\u0000/w/f0.md"]).toBeUndefined();
  });

  it("keeps the preview's server and path, and its size across servers", () => {
    keepPreview("m1", "s1", { port: 5173, path: "/" });
    keepPreview("m1", "s1", { port: 5173, path: "/docs" });
    keepPreview("m1", "s1", { port: 5173, phone: true });
    expect(keptPreview("m1", "s1")).toEqual({ port: 5173, path: "/docs", phone: true });
    keepPreview("m1", "s1", { port: 3000, path: "/" });
    expect(keptPreview("m1", "s1")).toEqual({ port: 3000, path: "/", phone: true });
    expect(keptPreview("m1", "s2")).toBeNull();
  });
});

// The page as App drives it: the session it shows changes, the hook closes and brings back.
describe("moving between sessions", () => {
  let host: HTMLDivElement;
  let root: Root;
  const Page = ({ pane }: { pane: { mid: string; sid: string } | null }) => {
    useSessionPanels(pane ? `${pane.mid}/${pane.sid}` : "home", pane);
    return null;
  };
  const show = (pane: { mid: string; sid: string } | null) => act(() => root.render(createElement(Page, { pane })));

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });
  afterEach(() => {
    act(() => closePanel());
    act(() => root.unmount());
    host.remove();
  });

  it("brings Git back on coming back to A, after B closed it", () => {
    show(A);
    act(() => openPanel(gitA));
    show(B);
    expect(getPanel()).toBeNull();
    show(A); // the sidebar, or the browser's Back
    expect(getPanel()).toEqual(gitA);
  });

  it("brings Changes back at the same file", () => {
    show(A);
    act(() => openPanel(changesA));
    show(B);
    expect(getPanel()).toBeNull();
    show(A);
    expect(getPanel()).toEqual(changesA);
  });

  it("brings the Files panel back in its folder, with its file", () => {
    show(A);
    act(() => openPanel(filesA));
    notePlace(filesA, { path: "/work/web/src", file: "/work/web/src/main.ts" }); // what FilesPanel reports as it goes
    show({ mid: "m1", sid: "b" });
    show(A);
    expect(getPanel()).toEqual({ ...filesA, path: "/work/web/src", file: "/work/web/src/main.ts", kept: true });
  });

  it("brings the panel back after a reload, or with the browser opened again (#25359)", () => {
    show(A);
    act(() => openPanel(filesA));
    notePlace(filesA, { path: "/work/web/src", file: "/work/web/src/main.ts" });
    // the page goes; a new one starts with no panel open
    act(() => root.unmount());
    act(() => closePanel());
    root = createRoot(host);
    show(A);
    expect(getPanel()).toEqual({ ...filesA, path: "/work/web/src", file: "/work/web/src/main.ts", kept: true });
  });

  it("does not bring back after a reload a panel closed before it", () => {
    show(A);
    act(() => openPanel(gitA));
    act(() => closePanel());
    act(() => root.unmount());
    root = createRoot(host);
    show(A);
    expect(getPanel()).toBeNull();
  });

  it("forgets the session's panel once another panel replaces it (a link), as on leaving", () => {
    show(A);
    act(() => openPanel(gitA));
    act(() => openPanel({ kind: "link", url: "https://example.com" }));
    act(() => closePanel());
    show(B);
    show(A);
    expect(getPanel()).toBeNull();
  });

  it("moves what #5150 kept in this tab into the store once, without replacing what is there", () => {
    seed({ "m1/b": { ...gitA, sid: "b" } });
    sessionStorage.setItem("persona.panel.back", JSON.stringify({ "m1/a": changesA, "m1/b": { kind: "background", mid: "m1", sid: "b" } }));
    show(A);
    expect(getPanel()).toEqual(changesA);
    expect(sessionStorage.getItem("persona.panel.back")).toBeNull();
    show(B);
    expect(getPanel()).toEqual({ ...gitA, sid: "b" });
  });

  it("does not bring back a panel closed before leaving", () => {
    show(A);
    act(() => openPanel(gitA));
    act(() => closePanel()); // ×, Esc, ⌘B
    show(B);
    show(A);
    expect(getPanel()).toBeNull();
  });

  it("keeps a session's own panel open while it stays, and leaves a link alone", () => {
    show(A);
    act(() => openPanel(gitA));
    show(A);
    expect(getPanel()).toEqual(gitA);
    const link: Panel = { kind: "link", url: "https://example.com" };
    act(() => openPanel(link));
    show(B);
    expect(getPanel()).toEqual(link);
  });

  it("closes A's Background tasks panel on going to B and brings it back at its list on A", () => {
    show(A);
    act(() => openPanel({ kind: "background", mid: "m1", sid: "a", run: "w1" }));
    show(B);
    expect(getPanel()).toBeNull();
    show(A);
    expect(getPanel()).toEqual({ kind: "background", mid: "m1", sid: "a" });
  });

  it("brings it back through a page that is not a session", () => {
    show(A);
    act(() => openPanel(gitA));
    show(null); // the inbox, settings…
    expect(getPanel()).toBeNull();
    show(A);
    expect(getPanel()).toEqual(gitA);
  });

  it("clears session A's back stack when leaving for session B, even if a persistent link stays open", () => {
    const link: Panel = { kind: "link", url: "https://example.com" };
    show(A);
    act(() => openPanel(filesA));
    act(() => openPanel(link, { push: true }));
    expect(getPanelHistory()).toEqual([filesA]);

    show(B);
    expect(getPanel()).toEqual(link);
    expect(canGoBack()).toBe(false);
    expect(getPanelHistory()).toEqual([]);
  });

  it("clears back history on arrival when restoring session B's remembered panel with focus inside the side panel", () => {
    const gitB: SessionPanel = { kind: "git", mid: "m1", sid: "b", cwd: "/work/b" };
    const aside = document.createElement("aside");
    aside.dataset.sidePanel = "";
    const btn = document.createElement("button");
    aside.append(btn);
    document.body.append(aside);
    try {
      show(B);
      act(() => openPanel(gitB));
      show(A);
      act(() => openPanel(filesA));
      act(() => openPanel({ kind: "file", mid: "m1", path: "/work/web/a.ts", sid: "a" }, { push: true }));
      expect(canGoBack()).toBe(true);

      btn.focus();
      show(B);
      expect(getPanel()).toEqual(gitB);
      expect(canGoBack()).toBe(false);
      expect(getPanelHistory()).toEqual([]);
    } finally {
      aside.remove();
    }
  });
});

// Persona chats (#6199): a task's / agent's chat opened next to one goes and comes back with that chat.
describe("moving between Persona chats", () => {
  let host: HTMLDivElement;
  let root: Root;
  const Page = ({ chat }: { chat?: string }) => {
    useSessionPanels(chat !== undefined ? `persona/${chat}` : "home", null, chat);
    return null;
  };
  const show = (chat?: string) => act(() => root.render(createElement(Page, { chat })));
  const agent: Panel = { kind: "agent", mid: "m1", sid: "s1" };
  const task: Panel = { kind: "task", todo: "t1" };

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });
  afterEach(() => {
    act(() => closePanel());
    act(() => root.unmount());
    host.remove();
    setAgentOpenMode("panel");
  });

  it("closes chat A's agent on switching to B, and brings it back on A", () => {
    show("A");
    act(() => openPanel(agent));
    show("B");
    expect(getPanel()).toBeNull();
    show("A");
    expect(getPanel()).toEqual(agent);
  });

  it("shows each chat its own panel", () => {
    show("A");
    act(() => openPanel(agent));
    show("B");
    act(() => openPanel(task));
    show("A");
    expect(getPanel()).toEqual(agent);
    show("B");
    expect(getPanel()).toEqual(task);
  });

  it("keeps the panel while the chat stays, and leaves a link alone", () => {
    show("A");
    act(() => openPanel(task));
    show("A");
    expect(getPanel()).toEqual(task);
    const link: Panel = { kind: "link", url: "https://example.com" };
    act(() => openPanel(link));
    show("B");
    expect(getPanel()).toEqual(link);
  });

  it("brings back no panel of a kind the page no longer has (the plan's, #5156)", () => {
    const file: Panel = { kind: "file", mid: "m1", path: "/notes/today.md" };
    seed({ [chatKey("B")]: file, [chatKey("C")]: { kind: "plan", mid: "m1", sid: "s1" } });
    show("B");
    expect(getPanel()).toEqual(file);
    show("C");
    expect(getPanel()).toBeNull();
  });

  it("brings back a task's or an Agent's panel only while Agents open in the side panel (#5424)", () => {
    const kept = { [chatKey("A")]: task, [chatKey("B")]: agent };
    seed(kept);
    show("A");
    expect(getPanel()).toEqual(task);
    act(() => closePanel());
    show("B");
    expect(getPanel()).toEqual(agent);
    act(() => closePanel());
    // set to "Full page": what the chat kept in the panel is not reopened beside it
    setAgentOpenMode("page");
    seed(kept);
    show("A");
    expect(getPanel()).toBeNull();
    show("B");
    expect(getPanel()).toBeNull();
  });

  it("brings it back through a page that is not a chat", () => {
    show("A");
    act(() => openPanel(task));
    show(); // settings, the inbox…
    expect(getPanel()).toBeNull();
    show("A");
    expect(getPanel()).toEqual(task);
  });

  it("clears chat A's back stack when switching to chat B even when a link stays open", () => {
    const link: Panel = { kind: "link", url: "https://example.com" };
    show("A");
    act(() => openPanel(task));
    act(() => openPanel(link, { push: true }));
    expect(getPanelHistory()).toEqual([task]);

    show("B");
    expect(getPanel()).toEqual(link);
    expect(canGoBack()).toBe(false);
    expect(getPanelHistory()).toEqual([]);
  });

  it("clears the back stack on same-key route changes and between non-session routes", () => {
    const link: Panel = { kind: "link", url: "https://example.com" };
    const RoutePage = ({ at, pane }: { at: string; pane: { mid: string; sid: string } | null }) => {
      useSessionPanels(at, pane);
      return null;
    };
    const renderRoute = (at: string, pane: { mid: string; sid: string } | null) =>
      act(() => root.render(createElement(RoutePage, { at, pane })));

    // Same session key (`m1/a`), different route (`at`: chat -> terminal): keep A's panel but clear stale back stack.
    renderRoute("m1/a:chat", A);
    act(() => openPanel(filesA));
    act(() => openPanel(gitA, { push: true }));
    expect(getPanelHistory()).toEqual([filesA]);

    renderRoute("m1/a:terminal", A);
    expect(getPanel()).toEqual(gitA);
    expect(canGoBack()).toBe(false);
    expect(getPanelHistory()).toEqual([]);

    // Non-session route to another non-session route (both key === null): drop previous route's back stack.
    renderRoute("inbox", null);
    act(() => openPanel(task));
    act(() => openPanel(link, { push: true }));
    expect(getPanelHistory()).toEqual([task]);

    renderRoute("todos", null);
    expect(getPanel()).toEqual(link);
    expect(canGoBack()).toBe(false);
    expect(getPanelHistory()).toEqual([]);
  });

  it("keeps the global usage panel open across conversation and route switches (#19348)", () => {
    const usage: Panel = { kind: "usage" };
    show("A");
    act(() => openPanel(usage));
    show("B");
    expect(getPanel()).toEqual(usage);
    show();
    expect(getPanel()).toEqual(usage);
  });

  it("keeps a computer's live screen open across conversation and route switches, as a link (#22670)", () => {
    const screen: Panel = { kind: "screen", mid: "m1" };
    show("A");
    act(() => openPanel(screen));
    show("B");
    expect(getPanel()).toEqual(screen);
    show();
    expect(getPanel()).toEqual(screen);
    show("A");
    expect(getPanel()).toEqual(screen);
  });
});
