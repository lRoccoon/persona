import { expect, it } from "vitest";
import { AGENT_ARCHIVE_CLOSE_FEATURE, AGENT_ARCHIVES_FEATURE } from "../lib/agent-archives";
import type { Session } from "../lib/types";
import type { MenuItem } from "../ui/menu-model";
import { archiveCloseItems, chatArchiveItems, groupAgentMenu, groupAssistantMenu, groupMainSidebarMenu, listAgentMenu } from "./agent-menu-layout";
import { CONVERSATION_TASKS } from "./chat/conversation-header-placements";

const action = (key: string): MenuItem => ({ key, label: key, onSelect: () => {} });
const keys = (items: MenuItem[]) => items.map((item) => item.key);
/** The rows a person can choose: without the sections' headings. */
const rows = (items: MenuItem[]) => keys(items.filter((item) => !item.heading));

it("keeps the iOS order for every subset of primary actions and either destructive action", () => {
  const primary = ["back-to-chat", "stop", "seen", "rename", "pin"];
  const secondary = ["files", "mute", "cwd"];
  for (let mask = 0; mask < 1 << primary.length; mask++) {
    const offered = primary.filter((_, index) => mask & (1 << index));
    for (const last of [[], ["delete"], ["close"], ["close", "delete"]]) {
      const items = groupAgentMenu([...last, ...offered, ...secondary].reverse().map(action), [action("git")]);
      expect(keys(items)).toEqual([...offered, "more", ...last.slice(0, 1)]);
      expect(items.length).toBeLessThanOrEqual(7);
      const children = items.find((it) => it.key === "more")!.children as MenuItem[];
      expect(rows(children)).toEqual(["files", "pane:git", "mute", "cwd", ...last.slice(1)]);
    }
  }
});

it("preserves an action's submenu, confirmation and callback, and omits an empty More", () => {
  const git = { ...action("node-git"), children: [{ ...action("push"), confirm: "Push?" }] };
  const items = groupAgentMenu([], [git]);
  expect((items[0].children as MenuItem[]).find((it) => !it.heading)).toMatchObject({ ...git, key: "pane:node-git" });
  expect(keys(groupAgentMenu([action("delete")]))).toEqual(["delete"]);
});

it("keeps a panel's own Delete separate from deleting the Agent chat", () => {
  const removeTask = action("delete");
  const items = groupAgentMenu([action("close"), action("delete")], [removeTask]);
  const children = items[0].children as MenuItem[];
  expect(rows(children)).toEqual(["pane:delete", "delete"]);
  expect(children.find((it) => it.key === "pane:delete")!.onSelect).toBe(removeTask.onSelect);
});

it("lays a Persona conversation's menu out with Share first and the developer items in one submenu, every item once", () => {
  // the order the chat builds them in (ChatView `own`, AssistantChat useAssistantMenu)
  const built = ["profile", "kb", "main", "archive", "new-segment", "compact", "copyinfo", "stop", "search", "export", "info", "rename", "sid", "cwd", "resume", "conversation-project", "extension-thing", "share"];
  const items = groupAssistantMenu(built.map(action));
  expect(keys(items)).toEqual(["share", "kb", "profile", "search", "conversation-project", "main", "context", "rename", "export", "stop", "developer", "archive"]);
  expect(items.filter((item) => item.divider).map((item) => item.key)).toEqual(["context", "rename", "developer", "archive"]);
  const context = items.find((item) => item.key === "context")!.children as MenuItem[];
  expect(keys(context)).toEqual(["compact", "new-segment"]);
  const developer = items.find((item) => item.key === "developer")!.children as MenuItem[];
  expect(keys(developer)).toEqual(["info", "cwd", "copyinfo", "sid", "resume"]);
  expect(developer.some((item) => item.divider)).toBe(false);
  // the main conversation: no way back, no Archive, its context section whole
  const main = groupAssistantMenu(["profile", "kb", "compact", "clear", "newmain", "copyinfo", "background-activity", "info", "sid", "cwd", "share", CONVERSATION_TASKS].map(action));
  expect(keys(main)).toEqual(["share", "kb", "profile", "background-activity", CONVERSATION_TASKS, "context", "developer"]);
  expect(keys(main.find((item) => item.key === "context")!.children as MenuItem[])).toEqual(["compact", "clear", "newmain"]);
  expect(main.filter((item) => item.divider).map((item) => item.key)).toEqual(["context", "developer"]);
  // Ask on the side… heads the context section
  const side = groupAssistantMenu(["profile", "kb", "side-chat", "compact", "copyinfo", "info"].map(action));
  expect(keys(side)).toEqual(["kb", "profile", "side-chat", "context", "developer"]);
  expect(groupAssistantMenu([])).toEqual([]);
});

it("puts Share… first in an Agent's More", () => {
  const items = groupAgentMenu(["rename", "files", "share", "mute", "close"].map(action));
  const children = items.find((it) => it.key === "more")!.children as MenuItem[];
  expect(rows(children)[0]).toBe("share");
});

// the order a working Agent's chat builds its ⋯ in (ChatView `own`), as a task panel showed it before (the user, 2026-12-11)
const TASK_AGENT = ["review-shares", "todo-detail", "unlink-todo", "relink-todo", "git", "review", "files", "share", "search",
  "side-chat", "rename", "export", "session-review", "preview", "stop", "info", "mute", "pin", "sid", "cwd", "archive", "close"];

it("lays an Agent's sections out the same in More and in a task panel's full list", () => {
  const sections = ["share", "search", "side-chat", "export", "session-review", "review-shares", "files", "git", "review", "preview",
    "todo-detail", "relink-todo", "unlink-todo", "mute", "info", "sid", "cwd"];
  const grouped = groupAgentMenu(TASK_AGENT.map(action));
  expect(keys(grouped)).toEqual(["stop", "rename", "pin", "more", "close"]);
  const more = grouped.find((it) => it.key === "more")!.children as MenuItem[];
  expect(rows(more)).toEqual([...sections, "archive"]);

  const archive = { ...action("archive"), disabled: true, detail: "busy", divider: true };
  const stop = { ...action("stop"), hint: "Esc" };
  const built = TASK_AGENT.map((key) => (key === "archive" ? archive : key === "stop" ? stop : action(key)));
  const panel = [action("open-window"), { ...action("remove"), danger: true }];
  const listed = listAgentMenu(built, panel);
  expect(rows(listed)).toEqual(["panel:open-window", "stop", "rename", "pin", ...sections, "archive", "panel:remove", "close"]);
  // every item once, each section under its heading, a hairline above each group but the first
  expect(new Set(keys(listed)).size).toBe(listed.length);
  expect(listed.filter((it) => it.heading).map((it) => it.label)).toEqual(["对话", "查看", "整理", "开发者"]); // i18n-ignore
  expect(listed.filter((it) => it.divider).map((it) => it.key)).toEqual([
    "stop", "section:agentmenus.section_conversation", "section:agentmenus.section_view", "section:agentmenus.section_organize",
    "section:agentmenus.developer", "archive"]);
  // the shortcut and a disabled item's reason stay
  expect(listed.find((it) => it.key === "stop")).toMatchObject({ hint: "Esc" });
  expect(listed.find((it) => it.key === "archive")).toMatchObject({ disabled: true, detail: "busy" });
  expect(listAgentMenu([])).toEqual([]);
});

it("groups only offered context controls and keeps copy actions separate during the main chat trial", () => {
  const items = groupAssistantMenu(["compact", "newmain", "sid", "copyinfo", "cwd"].map(action), {
    priorMains: [action("prior-1"), action("prior-2")],
  });
  expect(keys(items)).toEqual(["context", "developer"]);
  expect(rows(items[0].children as MenuItem[])).toEqual(["compact", "newmain", "prior-1", "prior-2"]);
  expect(rows(items[1].children as MenuItem[])).toEqual(["cwd", "copyinfo", "sid"]);
});

it("keeps pinned sidebar controls outside the trial submenus and preserves the final action", () => {
  const items = groupMainSidebarMenu(
    ["clear", "compact", "copy", "end"].map(action), new Set(["clear"]), [action("prior")],
  );
  expect(keys(items)).toEqual(["clear", "context", "developer", "end"]);
  expect(rows(items[1].children as MenuItem[])).toEqual(["compact", "prior"]);
  expect(rows(items[2].children as MenuItem[])).toEqual(["copy"]);
});

it("rejects unregistered fixed actions in each menu while keeping data-driven children", () => {
  const unknown = [action("new-tool"), action("node-copy-new"), action("core/conversation.future")];
  expect(groupAgentMenu(unknown, unknown)).toEqual([]);
  expect(listAgentMenu(unknown, unknown)).toEqual([]);
  expect(groupAssistantMenu(unknown)).toEqual([]);
  const picker = { ...action("session-review-with"), children: [action("runtime-reviewer")] };
  const menu = listAgentMenu([picker, ...unknown]);
  expect(rows(menu)).toEqual([picker.key]);
  expect(menu.find((item) => item.key === picker.key)?.children).toEqual(picker.children);
});

it("keeps Auto Rename beside Rename… while the top level has room, else first under More's organize section (#32843)", () => {
  const roomy = groupAgentMenu(["seen", "rename", "auto-rename", "pin", "files", "mute", "close"].map(action));
  expect(keys(roomy)).toEqual(["seen", "rename", "auto-rename", "pin", "more", "close"]);

  // a browser's Open in new tab, Back to chat and Interrupt fill the top level: it steps under More, as on the iPhone
  const full = groupAgentMenu(["open-tab", "back-to-chat", "stop", "seen", "rename", "auto-rename", "pin", "files", "mute", "close"].map(action));
  expect(keys(full)).toEqual(["open-tab", "back-to-chat", "stop", "seen", "rename", "pin", "more", "close"]);
  const more = full.find((it) => it.key === "more")!.children as MenuItem[];
  const organize = more.findIndex((it) => it.heading && it.key === "section:agentmenus.section_organize");
  expect(more[organize + 1]?.key).toBe("auto-rename");
});

it("keeps Select at the top level of an Agent row menu when enabled", () => {
  const items = groupAgentMenu(["open-tab", "stop", "rename", "pin", "select", "mute", "archive", "close"].map(action));
  expect(keys(items)).toEqual(["open-tab", "stop", "rename", "pin", "select", "more", "close"]);
});

it("omits Archive, Close, and Delete chat from menus for unlisted read-only history while keeping them for listed rows", () => {
  const listedOffline: Session = {
    machine_id: "box-1", session_id: "s-1", title: "Earlier chat", cwd: "/work",
    status: "offline", state: "offline", capabilities: { read: true, send: false },
  };
  const unlistedOffline: Session = { ...listedOffline, unlisted: true };
  const both = [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE];

  expect(keys(archiveCloseItems(listedOffline, both))).toEqual(["archive"]);
  expect(keys(chatArchiveItems(listedOffline, both, undefined, () => {}))).toEqual(["archive"]);
  expect(keys(chatArchiveItems(listedOffline, [], undefined, () => {}))).toEqual(["delete"]);

  expect(archiveCloseItems(unlistedOffline, both)).toEqual([]);
  expect(chatArchiveItems(unlistedOffline, both, undefined, () => {})).toEqual([]);
  expect(chatArchiveItems(unlistedOffline, [], undefined, () => {})).toEqual([]);
});
