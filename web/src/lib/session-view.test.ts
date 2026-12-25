// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import { setAgentDefaultView } from "./agent-default-view-write";
import { navigate, type SessionView } from "./router";
import { canResumeOnSend, canShowTerminal, otherView, readView, rememberView, resolveView, resumeMessageBody, terminalTarget, useSessionView, viewOnlyRow } from "./session-view";
import type { Session } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function memory() {
  const m = new Map<string, string>();
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v) };
}

function agent(o: Partial<Session> = {}): Session {
  return { machine_id: "m1", session_id: "a1", title: "t", cwd: "/code", status: "idle", state: "idle", ...o } as Session;
}

describe("which view an agent's page draws", () => {
  it("takes the address's, then the one remembered, then the configured default (default chat)", () => {
    expect(resolveView("term", "chat", true)).toBe("term");
    expect(resolveView("chat", "term", true, "term")).toBe("chat");
    expect(resolveView(undefined, "term", true, "chat")).toBe("term");
    expect(resolveView(undefined, "chat", true, "term")).toBe("chat");
    expect(resolveView(undefined, undefined, true)).toBe("chat");
    expect(resolveView(undefined, undefined, true, "term")).toBe("term");
  });
  it("keeps an explicit terminal address while unavailable, without restoring a remembered or default terminal", () => {
    expect(resolveView("term", "term", false, "term")).toBe("term");
    expect(resolveView(undefined, "term", false, "term")).toBe("chat");
    expect(resolveView(undefined, undefined, false, "term")).toBe("chat");
  });
  it("flips", () => {
    expect(otherView("term")).toBe("chat");
    expect(otherView("chat")).toBe("term");
  });
});

describe("the view remembered per agent", () => {
  it("is kept for each agent apart", () => {
    const s = memory();
    rememberView("m1", "a1", "term", s);
    rememberView("m1", "a2", "chat", s);
    expect(readView("m1", "a1", s)).toBe("term");
    expect(readView("m1", "a2", s)).toBe("chat");
    expect(readView("m2", "a1", s)).toBeUndefined();
    rememberView("m1", "a1", "chat", s);
    expect(readView("m1", "a1", s)).toBe("chat");
  });
  it("ignores a store that holds garbage", () => {
    const s = memory();
    s.setItem("persona.sessionView", "{not json");
    expect(readView("m1", "a1", s)).toBeUndefined();
    s.setItem("persona.sessionView", JSON.stringify({ "m1/a1": "shell", "m1/a2": "term" }));
    expect(readView("m1", "a1", s)).toBeUndefined();
    expect(readView("m1", "a2", s)).toBe("term");
  });
  it("lets the oldest go past 300 agents", () => {
    const s = memory();
    for (let i = 0; i < 305; i++) rememberView("m", `a${i}`, "term", s);
    expect(readView("m", "a0", s)).toBeUndefined();
    expect(readView("m", "a304", s)).toBe("term");
  });
  it("survives a store that refuses writes", () => {
    expect(() => rememberView("m", "a", "term", { getItem: () => null, setItem: () => { throw new Error("full"); } })).not.toThrow();
  });
});

describe("useSessionView memory and default semantics (#40706)", () => {
  let host: HTMLDivElement | null = null;
  let root: Root | null = null;

  afterEach(() => {
    if (root) act(() => root!.unmount());
    host?.remove();
    host = null;
    root = null;
    localStorage.clear();
    setAgentDefaultView("chat");
    history.replaceState(null, "", "/");
  });

  function mount(mid: string, sid: string, canTerminal: boolean) {
    let current!: SessionView;
    let setCurrent!: (v: SessionView) => void;
    function Probe({ m, s, can }: { m: string; s: string; can: boolean }) {
      const [view, setView] = useSessionView(m, s, can);
      current = view;
      setCurrent = setView;
      return createElement("div", { "data-view": view });
    }
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    const render = (m = mid, s = sid, can = canTerminal) => act(() => root!.render(createElement(Probe, { m, s, can })));
    render();
    return { view: () => current, setView: (v: SessionView) => act(() => setCurrent(v)), render };
  }

  it("does not pollute per-agent memory on passive ?view=term entry, and remembers only explicit setView switches", () => {
    act(() => navigate({ name: "session", mid: "m1", sid: "a1", view: "term" }, true));
    const probe = mount("m1", "a1", true);
    expect(probe.view()).toBe("term");
    expect(readView("m1", "a1")).toBeUndefined();

    // Navigating back without ?view= returns to the default "chat" because passive ?view=term was not persisted.
    act(() => navigate({ name: "session", mid: "m1", sid: "a1" }, true));
    expect(probe.view()).toBe("chat");
    expect(readView("m1", "a1")).toBeUndefined();

    // Explicit switch persists per-agent memory and survives returning without ?view=.
    probe.setView("term");
    expect(probe.view()).toBe("term");
    expect(readView("m1", "a1")).toBe("term");
    act(() => navigate({ name: "session", mid: "m1", sid: "a1" }, true));
    expect(probe.view()).toBe("term");
  });

  it("follows the browser Default Agent view setting when no URL or explicit per-agent choice exists", () => {
    setAgentDefaultView("term");
    act(() => navigate({ name: "session", mid: "m1", sid: "a2" }, true));
    const probe = mount("m1", "a2", true);
    expect(probe.view()).toBe("term");
    expect(readView("m1", "a2")).toBeUndefined();

    // Changing the default back to chat updates an unremembered session immediately.
    act(() => setAgentDefaultView("chat"));
    expect(probe.view()).toBe("chat");
  });
});

describe("where a terminal from a list of panes opens", () => {
  it("an agent's pane: its own page, in the terminal view", () => {
    expect(terminalTarget("m1", "a1", [agent()])).toEqual({ name: "session", mid: "m1", sid: "a1", view: "term" });
    expect(terminalTarget("m1", "a1", [agent({ space_id: "w1", slot_id: "w1:t1" })])).toEqual({ name: "tab", mid: "m1", space: "w1", slot: "w1:t1", sid: "a1", view: "term" });
  });
  it("a plain shell, or an agent it does not know: the 终端 page", () => {
    expect(terminalTarget("m1", "pane:w1:p2", [agent()])).toEqual({ name: "terminal", mid: "m1", id: "pane:w1:p2" });
    expect(terminalTarget("m1", "zzz", [agent()])).toEqual({ name: "terminal", mid: "m1", id: "zzz" });
  });
  it("an agent with no terminal to open stays on the 终端 page", () => {
    expect(terminalTarget("m1", "a1", [agent({ state: "offline" })])).toEqual({ name: "terminal", mid: "m1", id: "a1" });
  });
});

describe("whether a terminal can be shown", () => {
  it("needs a live pane its source lets a terminal open for", () => {
    expect(canShowTerminal(agent())).toBe(true);
    expect(canShowTerminal(agent({ state: "offline" }))).toBe(false);
    expect(canShowTerminal(agent({ source_kind: "codex_history", capabilities: {} as never }))).toBe(false);
    expect(canShowTerminal(undefined)).toBe(false);
  });
});

describe("a stopped Agent's transparent resume-on-send (#40706)", () => {
  const stopped = agent({ status: "offline", state: "offline", capabilities: { read: true, terminal: true } });
  const stoppedCodex = agent({
    agent: "codex",
    source_kind: "codex_history",
    status: "offline",
    state: "offline",
    capabilities: { read: true, terminal: true, takeover: { running: false, can_resume: true } },
  });
  const onlineMachine = { online: true, engine_hosts: ["herdr"] };

  it("shows its terminal: the shell it left, or Resume", () => {
    expect(canShowTerminal(stopped)).toBe(true);
    expect(canShowTerminal({ ...stopped, status: "interrupted" })).toBe(true);
    // an older node's offline row stays as it was: no terminal to switch to
    expect(canShowTerminal(agent({ status: "offline", state: "offline" }))).toBe(false);
  });

  it("allows transparent resume-on-send for stopped Claude and Codex sessions on online trusted computers", () => {
    expect(canResumeOnSend(stopped, { machine: onlineMachine })).toBe(true);
    expect(canResumeOnSend(stoppedCodex, { machine: onlineMachine })).toBe(true);
    expect(canResumeOnSend(agent(), { machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(agent({ status: "offline", state: "offline" }), { machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(undefined, { machine: onlineMachine })).toBe(false);
  });

  it("refuses resume-on-send when offline, untrusted, lacking engines, read-only, assistant, archived, guest, or subagent", () => {
    expect(canResumeOnSend(stopped, { machine: { online: false, engine_hosts: ["herdr"] } })).toBe(false);
    expect(canResumeOnSend(stopped, { machine: { online: true, trust: "pending", engine_hosts: ["herdr"] } })).toBe(false);
    expect(canResumeOnSend(stopped, { machine: { online: true, engine_hosts: [] } })).toBe(false);
    expect(canResumeOnSend(stopped, { assistant: true, machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(stopped, { offline: true, machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(stopped, { readOnlySession: true, machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(stopped, { archived: true, machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend(stopped, { subagent: true, machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend({ ...stopped, is_subagent: true }, { machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend({ ...stopped, guest: true }, { machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend({ ...stopped, unlisted: true }, { machine: onlineMachine })).toBe(false);
    expect(canResumeOnSend({ ...stoppedCodex, unlisted: true }, { machine: onlineMachine })).toBe(false);
  });

  it("builds the POST /api/v1/sessions resume payload with prompt, images, client_msg_id, and pending modes", () => {
    const body = resumeMessageBody(
      "m1",
      "a1",
      { pending_permission_mode: "auto", pending_model: { model: "claude-opus-4-6", effort: "high" } },
      { text: "continue", images: [{ mime: "image/png", data: "abc" }], id: "msg-1" },
    );
    expect(body).toEqual({
      machine_id: "m1",
      resume_session_id: "a1",
      prompt: "continue",
      client_msg_id: "msg-1",
      images: [{ mime: "image/png", data: "abc" }],
      permission_mode: "auto",
      model: "claude-opus-4-6",
      effort: "high",
    });
    expect(resumeMessageBody("m1", "a1", { bypass_pending: true }, { text: "go", images: [], id: "msg-2" })).toEqual({
      machine_id: "m1",
      resume_session_id: "a1",
      prompt: "go",
      client_msg_id: "msg-2",
      images: undefined,
      permission_mode: "bypassPermissions",
      model: undefined,
      effort: undefined,
    });
  });

  it("calls a row view-only when its capabilities refuse sending, a native one included, never an older node's", () => {
    expect(viewOnlyRow(agent({ capabilities: { read: true, terminal: true } }))).toBe(true); // a tab on Claude's agents list
    expect(viewOnlyRow(agent({ source_kind: "codex_history", capabilities: { read: true } }))).toBe(true);
    expect(viewOnlyRow(agent({ status: "offline", state: "offline" }))).toBe(false);
    expect(viewOnlyRow(agent({ capabilities: { read: true, send: true } }))).toBe(false);
    expect(viewOnlyRow(undefined)).toBe(false);
  });
});
