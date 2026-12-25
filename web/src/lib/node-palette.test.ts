import { describe, expect, it, vi } from "vitest";
import { itemsToCommands, nodesFor, setKnownTree, getAsk, answerAsk, subscribeAsk, nodeCommands } from "./node-palette";
import { contextCommands } from "./palette";
import { nodeActions, type MenuNode, type NodeActionDeps } from "./node-actions";
import { buildTerminalTree } from "./terminals";
import { getState } from "./store";

vi.mock("../ui/atoms", () => ({ toast: vi.fn(), copyText: vi.fn() }));

const deps = (over: Partial<NodeActionDeps> = {}): NodeActionDeps => ({
  post: vi.fn(async () => ({})),
  renameWorkspace: vi.fn(async () => {}),
  renameTab: vi.fn(async () => {}),
  launchers: vi.fn(async () => []),
  newAgent: vi.fn(),
  openSession: vi.fn(),
  copy: vi.fn(),
  notify: vi.fn(),
  changed: vi.fn(),
  ...over,
});

const tab: MenuNode = { kind: "tab", mid: "m1", host: "herdr", label: "build", workspaceId: "w1", tabId: "w1:t2", paneId: "w1:p2", agent: "", sessionId: "", cwd: "/home/me/proj", branch: "main" };

/** Answers the next question the commands ask. */
function answerWith(value: string | boolean) {
  const off = subscribeAsk(() => {
    const ask = getAsk();
    if (!ask) return;
    off();
    answerAsk();
    (ask.resolve as (v: unknown) => void)(value);
  });
}

const flush = () => new Promise((r) => setTimeout(r, 0));

describe("a node's items as palette commands", () => {
  it("lists them under the section, the submenus flattened and the danger ones marked", () => {
    const cmds = itemsToCommands("Workspace · build", tab, nodeActions(tab, deps()));
    const titles = cmds.map((c) => c.title);
    expect(titles).toContain("重命名");
    expect(titles).toContain("终端分屏 · 向右拆分");
    expect(titles).toContain("Git · 拉取");
    expect(titles).toContain("Git · 复制分支名");
    expect(titles).toContain("复制目录路径");
    expect(cmds.every((c) => c.section === "Workspace · build")).toBe(true);
    expect(new Set(cmds.map((c) => c.id)).size).toBe(cmds.length);
    expect(cmds.find((c) => c.title === "关闭标签页")?.danger).toBe(true);
    expect(cmds.find((c) => c.title === "复制目录路径")?.danger).toBeFalsy();
  });

  it("a rename asks for the name, and commits a changed one", async () => {
    const d = deps();
    const cmd = itemsToCommands("s", tab, nodeActions(tab, d)).find((c) => c.title === "重命名")!;
    answerWith("deploy");
    cmd.run();
    await flush();
    expect(d.renameTab).toHaveBeenCalledWith(expect.objectContaining({ tabId: "w1:t2" }), "deploy");

    const d2 = deps();
    const again = itemsToCommands("s", tab, nodeActions(tab, d2)).find((c) => c.title === "重命名")!;
    answerWith("build"); // the name it has: nothing to do
    again.run();
    await flush();
    expect(d2.renameTab).not.toHaveBeenCalled();
  });

  it("a close asks once more, and does nothing unless it is confirmed", async () => {
    const d = deps();
    const close = itemsToCommands("s", tab, nodeActions(tab, d)).find((c) => c.title === "关闭标签页")!;
    answerWith(false);
    close.run();
    await flush();
    expect(d.post).not.toHaveBeenCalled();
    answerWith(true);
    close.run();
    await flush();
    expect(d.post).toHaveBeenCalledWith("m1", "tabs/close", { tab_id: "w1:t2", kind: "herdr" });
  });

  it("a push asks with its own question, and pushes only when confirmed (#1883)", async () => {
    const d = deps();
    const push = itemsToCommands("s", tab, nodeActions(tab, d)).find((c) => c.title === "Git · 推送")!;
    let asked: { title?: string; body?: string; label?: string } = {};
    const off = subscribeAsk(() => {
      const a = getAsk();
      if (a?.kind === "confirm") asked = { title: a.title, body: a.body, label: a.label };
    });
    answerWith(false);
    push.run();
    await flush();
    off();
    expect(asked).toEqual({ title: "推送", body: "将把 main 推送至其上游分支，不会强制推送。如果远端已有更新的提交，推送会中止并提示原因。", label: "确认推送" });
    expect(d.post).not.toHaveBeenCalled();
    answerWith(true);
    push.run();
    await flush();
    expect(d.post).toHaveBeenCalledWith("m1", "panes/git", { op: "push", pane: "w1:p2" });
    const pull = itemsToCommands("s", tab, nodeActions(tab, d)).find((c) => c.title === "Git · 拉取")!;
    pull.run();
    await flush();
    expect(d.post).toHaveBeenCalledWith("m1", "panes/git", { op: "pull", pane: "w1:p2" });
  });

  it("a plain item just runs", async () => {
    const d = deps();
    itemsToCommands("s", tab, nodeActions(tab, d)).find((c) => c.title === "复制目录路径")!.run();
    await flush();
    expect(d.copy).toHaveBeenCalledWith("/home/me/proj");
  });
});

describe("the node the user is on", () => {
  const res = {
    hosts: [{
      kind: "herdr", stream: true, control: true, new_tab: true,
      workspaces: [{ id: "w1", label: "proj", cwd: "/home/me/proj", branch: "main" }],
      tabs: [{ id: "w1:t2", workspace_id: "w1", label: "shell" }],
      panes: [{ pane: "w1:p2", terminal: "pane:w1:p2", tab_id: "w1:t2", workspace_id: "w1", title: "zsh", cwd: "/home/me/proj" }],
    }],
  };

  it("a terminal page's pane is its tab and its workspace", () => {
    setKnownTree("m1", buildTerminalTree(res, []));
    const where = nodesFor({ route: { name: "terminal", mid: "m1", id: "pane:w1:p2" } });
    // in the menus' words, translated (Moshi's "Workspace · …" was English in every language)
    expect(where.map((w) => [w.section, w.node.kind])).toEqual([["标签页 · zsh", "tab"], ["空间 · proj", "workspace"]]);
    expect(where[0].node).toMatchObject({ tabId: "w1:t2", paneId: "w1:p2", agent: "" });
  });

  it("is registered with the palette, and offers nothing where there is no node", () => {
    setKnownTree("m1", buildTerminalTree(res, []));
    const cmds = contextCommands({ route: { name: "terminal", mid: "m1", id: "pane:w1:p2" } });
    expect(cmds.some((c) => c.title === "关闭标签页" && c.section === "标签页 · zsh")).toBe(true);
    // the heading holds a name: drawn as written, not in capitals
    expect(cmds.every((c) => c.sectionAsWritten)).toBe(true);
    expect(nodeCommands({ route: { name: "home" } })).toEqual([]);
    expect(nodeCommands({ route: { name: "terminal", mid: "m1", id: "pane:w9:p9" } })).toEqual([]);
  });

  it("offers 新建 worktree… for the workspace when its host can make worktrees (#2431)", () => {
    const withWt = { hosts: [{ ...res.hosts[0], worktree: true }] };
    setKnownTree("m1", buildTerminalTree(withWt, []));
    const cmds = contextCommands({ route: { name: "terminal", mid: "m1", id: "pane:w1:p2" } });
    expect(cmds.filter((c) => c.title === "新建 worktree").map((c) => c.section)).toEqual(["空间 · proj"]);
    // an older node does not say, so the command is not there
    setKnownTree("m1", buildTerminalTree(res, []));
    expect(contextCommands({ route: { name: "terminal", mid: "m1", id: "pane:w1:p2" } }).some((c) => c.title === "新建 worktree")).toBe(false);
  });

  it("finds the workspace of an agent's session in the page's list too", () => {
    setKnownTree("m1", buildTerminalTree({ hosts: [{ ...res.hosts[0], worktree: true }] }, []));
    const session = { machine_id: "m1", session_id: "s1", cwd: "/home/me/proj", title: "t", status: "idle", space_kind: "herdr", space_id: "w1", space_name: "proj", pane_id: "w1:p1" };
    const state = getState();
    state.sessions = { m1: [session as never] };
    const ctx = { route: { name: "session" as const, mid: "m1", sid: "s1" }, pane: { mid: "m1", sid: "s1" } };
    const where = nodesFor(ctx);
    expect(where.find((w) => w.node.kind === "workspace")?.node.canWorktree).toBe(true);
    // the agent's pane under its title, its space under its name
    expect(where.map((w) => w.section)).toEqual(["终端 · t", "空间 · proj"]);
    const ids = nodeCommands(ctx).filter((c) => c.section === "终端 · t").map((c) => c.id);
    expect(ids).toEqual(expect.arrayContaining([
      "node:pane:w1:p1:node-split:node-split-right",
      "node:pane:w1:p1:node-close-pane",
      "node:pane:w1:p1:node-copy-id",
    ]));
  });

  it("names an Agent's space My terminals in the computer's home space, and offers no rename of it there", () => {
    const state = getState();
    const base = { machine_id: "m1", cwd: "/home/me", title: "t", status: "idle", space_kind: "herdr", pane_id: "w9:p2" };
    // the hub marks the home space's sessions; herdr's own "~" workspace (no role) is an ordinary one
    state.sessions = { m1: [
      { ...base, session_id: "home", space_id: "w9", space_name: "Persona ~/", space_role: "home" } as never,
      { ...base, session_id: "tilde", space_id: "w18", space_name: "~", pane_id: "w18:p1" } as never,
    ] };
    const at = (sid: string) => {
      const ctx = { route: { name: "session" as const, mid: "m1", sid }, pane: { mid: "m1", sid } };
      return { where: nodesFor(ctx), titles: nodeCommands(ctx).map((c) => c.title) };
    };
    const home = at("home");
    expect(home.where.map((w) => w.section)).toEqual(["终端 · t", "空间 · 我的终端"]);
    expect(home.where[1]!.node.label).toBe("我的终端");
    expect(home.where[1]!.node.abilities?.rename).toBe(false);
    expect(nodeActions(home.where[1]!.node, deps()).some((i) => i.key === "node-rename")).toBe(false);
    const tilde = at("tilde");
    expect(tilde.where.map((w) => w.section)).toEqual(["终端 · t", "空间 · ~"]);
    expect(nodeActions(tilde.where[1]!.node, deps()).some((i) => i.key === "node-rename")).toBe(true);
  });

  it("offers no terminal or workspace mutation commands for unlisted Agent sessions", () => {
    setKnownTree("m1", buildTerminalTree({ hosts: [{ ...res.hosts[0], worktree: true }] }, []));
    const state = getState();
    state.machines = [{ id: "m1", name: "Mac", online: true } as never];
    state.sessions = {
      m1: [{
        machine_id: "m1",
        session_id: "unlisted-1",
        cwd: "/home/me/proj",
        title: "Old history",
        status: "offline",
        space_kind: "herdr",
        space_id: "w1",
        space_name: "proj",
        pane_id: "w1:p1",
        unlisted: true,
        capabilities: { read: true, send: false },
      } as never],
    };
    const ctx = { route: { name: "session" as const, mid: "m1", sid: "unlisted-1" }, pane: { mid: "m1", sid: "unlisted-1" } };
    expect(nodesFor(ctx)).toEqual([]);
    expect(nodeCommands(ctx)).toEqual([]);
  });
});
