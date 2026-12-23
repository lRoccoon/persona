// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { AssistantInfo, Session } from "../../lib/types";
import { CONVERSATION_GROUP, resolveConversationHeaderPlacements } from "./conversation-header-placements";

const layout = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IS_REACT_ACT_ENVIRONMENT = true;
  return { visibility: "more", loaded: false };
});
vi.mock("./header-conversation-group-menu", async original => {
  layout.loaded = true;
  return original();
});
vi.mock("../../lib/ui-placements-client", async original => ({
  ...await original<typeof import("../../lib/ui-placements-client")>(),
  usePublicUIPlacements: () => {
    const baseline = [{ region_id: "core/conversation.header", scope: "global",
      entries: [{ id: CONVERSATION_GROUP, visibility: layout.visibility, binding: { hosts: ["web"] } }] }];
    return { layout: { baseline, overrides: [] }, recommendation: { baseline } };
  },
}));

const { Header } = await import("../shell/chat/ChatView");
const { initI18n, t } = await import("../../i18n");
const { setToken } = await import("../../lib/api");
const { getState, refreshAssistant, reset } = await import("../../lib/store");
const { previewGroupWrite } = await import("../../lib/conversation-groups");
const { resetManagerChoice } = await import("../../lib/manager-choice");
const chat: Session = { machine_id: "hub", manager: "assistant", session_id: "chat", title: "Planning",
  assistant: true, cwd: "", status: "idle", state: "idle", tags: ["unrelated"] };
let profile: AssistantInfo;
let host: HTMLDivElement, root: Root;
const render = (s = chat) => act(async () => {
  root.render(<Header session={s} machineName="Hub" assistant title={s.title!} siblings={[]} onInterrupt={() => {}} />);
});
const badge = () => host.querySelector<HTMLElement>("[data-chat-title] + [data-chat-title-group]");
const button = (label: string) => host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
const row = (name: string) => [...document.querySelectorAll<HTMLElement>('[role^="menuitem"]')].find(x => x.textContent === name);
const press = (el: HTMLElement | undefined | null) => act(async () => { el!.click(); });
const waitForRow = async (name: string) => {
  await vi.waitFor(async () => { await act(async () => {}); expect(row(name)?.matches(":enabled"), name).toBe(true); });
  return row(name)!;
};

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  reset();
  setToken("fixture");
  layout.visibility = "more";
  profile = { machine_id: "hub", manager: "assistant", main: "main", background_supervisor: "supervisor",
    conversation_groups_conditional: true, conversations: [{ ...chat, tags: ["Second", "First"] }],
    conversation_groups: [{ tag: "First", color: "teal" }, { tag: "Second", color: "blue" }] };
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(profile)));
  await refreshAssistant();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

it("uses profile order and preview tags, hides during rename, and never loads the picker just for the badge", async () => {
  layout.visibility = "hidden";
  await render();
  expect(badge()?.title).toBe("First");
  expect(badge()?.querySelector(".sr-only")?.textContent?.trim()).toBe(t("chat-chatview.tag_group"));
  expect(badge()?.classList.contains("@max-sm:max-w-20")).toBe(true);
  expect(badge()?.tabIndex).toBe(-1);
  let clear!: () => void;
  act(() => { clear = previewGroupWrite(getState().assistant!, [{ tag: "Next", color: "pink" }], [{ id: "chat", tags: ["Next"] }]); });
  expect(badge()?.title).toBe("Next");
  act(clear);
  expect(badge()?.title).toBe("First");
  act(() => { host.querySelector("h1")!.dispatchEvent(new MouseEvent("dblclick", { bubbles: true })); });
  expect(host.querySelector("[data-chat-title-input]")).toBeTruthy();
  expect(host.querySelector("[data-chat-title-group]")).toBeNull();
  expect(layout.loaded).toBe(false);
});

it("defaults to hidden and preserves the picker when pinned actions spill into More", () => {
  const children = [{ key: "a", label: "A", onSelect: vi.fn() }];
  const offered = [{ id: CONVERSATION_GROUP, children, onSelect: vi.fn() } as const];
  const bucket = { entries: [{ id: CONVERSATION_GROUP, visibility: "pinned" } as const], limit: 0 };
  for (const width of [390, 900]) {
    expect(resolveConversationHeaderPlacements(width, offered).hiddenIds.has(CONVERSATION_GROUP)).toBe(true);
    const out = resolveConversationHeaderPlacements(width, offered, { regular: bucket, compact: bucket });
    expect(out.overflow[0].children).toBe(children);
  }
});

it("opens one flat submenu with the current group, New and Remove, and retires it on profile replacement", async () => {
  await render();
  await press(button(t("chat-chatview.more_actions")));
  await press(await waitForRow(t("chat-chatview.tag_group")));
  expect((await waitForRow("First")).getAttribute("aria-checked")).toBe("true");
  expect(row("Second")?.getAttribute("aria-checked")).toBe("false");
  expect(row(t("conversation-groups.new_group"))).toBeTruthy();
  expect(row(t("conversation-groups.remove_from_group"))).toBeTruthy();
  expect(row(t("conversation-groups.move_to_group"))).toBeFalsy();
  profile.settings_revision = "new";
  await act(async () => { await refreshAssistant(); });
  expect(row("Second")).toBeFalsy();
});

it("opens the first group editor from the stable pinned trigger", async () => {
  layout.visibility = "pinned";
  profile.conversation_groups = [];
  await refreshAssistant();
  await render();
  const trigger = button(t("chat-chatview.tag_group"));
  expect(trigger?.getAttribute("aria-haspopup")).toBe("menu");
  await press(trigger);
  const create = await waitForRow(t("conversation-groups.new_group"));
  expect(row(t("conversation-groups.remove_from_group"))).toBeFalsy();
  await press(create);
  await vi.waitFor(async () => { await act(async () => {}); expect(document.querySelector('input[aria-label="Group name"]')).toBeTruthy(); });
  expect(trigger?.isConnected).toBe(true);
});

it("rejects mismatched or ineligible chats and leaves old hubs display-only", async () => {
  layout.visibility = "pinned";
  const changes: Partial<Session>[] = [{ archived: true }, { deleted: true }, { space: "other" }, { is_subagent: true },
    { manager: "other" }, { machine_id: "elsewhere" }, { assistant: false }, { origin: "aside" },
    { session_id: "main" }, { session_id: "supervisor" }, { listed_in_agents: true }];
  for (const change of changes) {
    await render({ ...chat, ...change });
    expect(button(t("chat-chatview.tag_group"))).toBeNull();
    expect(badge()).toBeNull();
  }
  getState().readOnlySession = true;
  await render();
  expect(button(t("chat-chatview.tag_group"))).toBeNull();
  getState().readOnlySession = false;
  profile.conversation_groups_conditional = false;
  await act(async () => { await refreshAssistant(); });
  await render();
  expect(button(t("chat-chatview.tag_group"))).toBeNull();
  expect(badge()?.title).toBe("First");
});

it("captures the profile loaded after mount and previews a move until the server confirms it", async () => {
  reset();
  await render();
  expect(badge()).toBeNull();
  await act(async () => { await refreshAssistant(); });
  expect(badge()?.title).toBe("First");
  await press(button(t("chat-chatview.more_actions")));
  await press(await waitForRow(t("chat-chatview.tag_group")));
  let finish!: (result: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const request = vi.fn(async (url: string, init?: RequestInit) =>
    String(url).endsWith("/conversations/chat/group") && init?.method === "PUT" ? pending : Response.json(profile));
  vi.stubGlobal("fetch", request);
  await press(await waitForRow("Second"));
  await vi.waitFor(() => expect(badge()?.title).toBe("Second"));
  const write = request.mock.calls.find(([, init]) => init?.method === "PUT");
  expect(JSON.parse(String(write?.[1]?.body))).toMatchObject({ group: "Second", expected_conversation_groups: profile.conversation_groups });
  expect(getState().assistant?.conversations[0].tags).toEqual(["Second", "First"]);
  profile.conversations[0].tags = ["Second"];
  await act(async () => { finish(Response.json({ ok: true, changed: true })); });
  await vi.waitFor(() => expect(getState().assistant?.conversations[0].tags).toEqual(["Second"]));
  expect(badge()?.title).toBe("Second");
});
