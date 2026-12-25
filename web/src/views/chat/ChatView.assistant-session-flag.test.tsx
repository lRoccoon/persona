// @vitest-environment jsdom
// A Persona conversation is one on either route: the Persona page's `assistant` prop, or the session's own
// `assistant` flag on the generic route (#5033, #9248). A direction leader's standing conversation — opened from the
// sidebar on /s/… with no prop — and a chat embedded in the Team or Sides panel (TeamPanel passes `assistant` only for a
// filed Assistant session, never for an Agent) reach ChatView without the prop. Its composer must still offer what a
// Persona conversation has: `AssistantModelPill` (its pick kept for the conversation), the permission picker with every
// mode, and Plan mode — not an Agent's `AgentModelPill`, which is a label when the session offers no model switch, so the
// picker looked locked or absent. The page's prop alone decides the header's own copy, unchanged.
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { openAgentMore } from "../../test/agent-menu";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

// The two model pills and the permission picker are counted through stand-ins that keep their props: what ChatView chose
// for this conversation is exactly what each got.
const picked = vi.hoisted(() => ({
  assistantPill: 0,
  agentPill: 0,
  permission: null as { assistant?: boolean } | null,
  planSession: undefined as unknown,
  planAssistant: undefined as unknown,
}));
vi.mock("./ModelPill", async (load) => {
  const real = await load<typeof import("./ModelPill")>();
  const { createElement } = await import("react");
  return {
    ...real,
    AssistantModelPill: (_p: ComponentProps<typeof real.AssistantModelPill>) => (picked.assistantPill++, createElement("div", { "data-stand-in": "assistant-model-pill" })),
    AgentModelPill: (p: ComponentProps<typeof real.AgentModelPill>) => (picked.agentPill++, createElement("div", { "data-stand-in": "agent-model-pill", "data-session": p.session.session_id })),
  };
});
vi.mock("./PermissionPicker", async (load) => {
  const real = await load<typeof import("./PermissionPicker")>();
  const { createElement } = await import("react");
  return {
    ...real,
    PermissionPicker: (p: ComponentProps<typeof real.PermissionPicker>) => {
      picked.permission = { assistant: p.assistant };
      return createElement("div", { "data-stand-in": "permission-picker" });
    },
    usePlanMode: (session: unknown, assistant?: boolean) => {
      picked.planSession = session;
      picked.planAssistant = assistant;
      return undefined;
    },
  };
});
vi.mock("../../lib/store", async (load) => ({
  ...(await load<typeof import("../../lib/store")>()),
  listenSession: () => () => {},
}));
vi.mock("../../lib/panel", async (load) => ({ ...(await load<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { clearConversationDeletions } from "../../lib/conversation-deleted";
import { applyCompleteSessions, getState, markConversationDeleted, reset } from "../../lib/store";
import { getLiveChatActions } from "./chat-actions";
import { publishReviewActions } from "../shell/chat/ReplyBar";
import { AGENT_AUTONAME_FEATURE, canAutoRename } from "../../lib/agent-naming";
import { AGENT_ARCHIVES_FEATURE, noteArchived, noteArchivedList } from "../../lib/agent-archive-state";
import { setManualReadLocal } from "../../lib/manual-read";
import { agentKey } from "../../lib/pins";
import { canPinConversation } from "../../lib/assistant-conversation-pins";
import { canStartFreshSession } from "../../lib/compaction";
import { canHandoffDirection } from "../../lib/direction-handoff-gate";
import { canFileSessionToDirection } from "../../lib/direction-sessions-gate";
import { CLEAR_MAIN_FEATURE } from "../../lib/main-clear";
import { canPickPermissions } from "../../lib/permissions-command";
import { ASSISTANT_ASIDE_FEATURE, canAskOnTheSide, SIDE_CHAT_FEATURE } from "../../lib/side-chat";
import { terminalResume } from "../../lib/agent-resume";
import { resetRoster } from "../../lib/managers";
import { resetManagerChoice } from "../../lib/manager-choice";
import { t } from "../../i18n";
import { SESSION_REVIEW_FEATURE, type AssistantInfo, type Session } from "../../lib/types";
import { ChatView } from "../shell/chat/ChatView";
import { heldSessions } from "./ForwardDialog";
import { DIRECTION_CLEAR_FEATURE } from "./useDirectionClear";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const row = (x: Partial<Session> = {}): Session =>
  ({ machine_id: "mac", session_id: "s1", title: "Direction", cwd: "/code", status: "idle", state: "idle", ...x }) as Session;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(Response.json(String(url).includes("/items") ? { items: [], to_seq: 0 } : {}))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(picked, { assistantPill: 0, agentPill: 0, permission: null, planSession: undefined, planAssistant: undefined });
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetRoster();
  resetManagerChoice();
  vi.unstubAllGlobals();
});

async function open(session: Session, props: Partial<ComponentProps<typeof ChatView>> = {}) {
  act(() => applyCompleteSessions([session]));
  await act(async () => root.render(<ChatView mid={session.machine_id} sid={session.session_id} {...props} />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });
  await vi.waitFor(() => expect(host.querySelector('[data-stand-in="permission-picker"], [data-stand-in="agent-model-pill"], [data-stand-in="assistant-model-pill"]')).not.toBeNull());
}

it("an embedded direction-leader conversation (session.assistant, no prop) gets the Persona composer: its own model pill, the permission picker and Plan mode", async () => {
  await open(row({ assistant: true, agent: "agy", launcher: "agy", model: "gemini-4-neon", permission_mode: "default" }), { embedded: true });

  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).not.toBeNull();
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  // the permission picker is a Persona conversation's, and Plan mode was asked about this session as one
  expect(host.querySelector('[data-stand-in="permission-picker"]')).not.toBeNull();
  expect(picked.permission).toEqual({ assistant: true });
  expect(picked.planAssistant).toBe(true);
  expect((picked.planSession as Session | undefined)?.session_id).toBe("s1");
});

it("a leader conversation opened on the generic route with no prop is the same Persona conversation", async () => {
  await open(row({ assistant: true, agent: "claude", launcher: "claude", model: "opus", permission_mode: "default" }), { inPage: true });

  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).not.toBeNull();
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  expect(picked.permission).toEqual({ assistant: true });
  expect(picked.planAssistant).toBe(true);
});

it("an Agent embedded in a panel keeps its Agent pill and the picker's Agent rules", async () => {
  await open(row({ agent: "claude", launcher: "claude", model: "opus", status: "working", state: "working" }), { embedded: true });

  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).not.toBeNull();
  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).toBeNull();
  expect(picked.planAssistant).toBeFalsy();
});

it("a read-only link still shows the conversation's own model pill but never an editable composer", async () => {
  const session = row({ assistant: true, agent: "claude", launcher: "claude", model: "opus" });
  // applies `also` in the same update, as the hello does for a temporary read-only credential
  act(() => applyCompleteSessions([session], [], { readOnlySession: true }));
  try {
    await act(async () => root.render(<ChatView mid={session.machine_id} sid={session.session_id} inPage />));
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    // the read-only notice is the composer's place; the pill is the conversation's, not an Agent's
    await vi.waitFor(() => expect(host.querySelector("[data-readonly-session-composer]")).not.toBeNull());
    expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  } finally {
    act(() => applyCompleteSessions([session], [], { readOnlySession: false }));
  }
});

it("an unlisted read-only assistant history detail hides permission, plan, and model controls while keeping listed assistant rows intact", async () => {
  const unlistedAssistant = row({
    assistant: true,
    unlisted: true,
    archived: false,
    status: "offline",
    state: "offline",
    agent: "claude",
    launcher: "claude",
    model: "opus",
    permission_mode: "default",
    capabilities: { read: true, send: false, terminal: false, modes: false, model: false },
  });
  act(() => applyCompleteSessions([unlistedAssistant]));
  await act(async () => root.render(<ChatView mid={unlistedAssistant.machine_id} sid={unlistedAssistant.session_id} inPage />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(host.querySelector('[data-stand-in="permission-picker"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  expect(picked.permission).toBeNull();
  expect(picked.planSession).toBeUndefined();
});

it("disables list-member and mutation action gates and Header menu entries for unlisted Codex and Assistant sessions while preserving listed ones", async () => {
  const features = [
    AGENT_AUTONAME_FEATURE,
    SIDE_CHAT_FEATURE,
    ASSISTANT_ASIDE_FEATURE,
    AGENT_ARCHIVES_FEATURE,
    SESSION_REVIEW_FEATURE,
    DIRECTION_CLEAR_FEATURE,
    CLEAR_MAIN_FEATURE,
    "assistant_new_segment",
    "direction_sessions",
  ];
  const requestedUrls: string[] = [];
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const s = String(url);
    requestedUrls.push(s);
    if (s.includes("/review")) return Promise.resolve(Response.json({ running: false, has_changes: true }));
    if (s.includes("/checkpoint")) return Promise.resolve(Response.json({ fork: { id: "fk-1", branch: "b", worktree: "/tmp/wt" } }));
    return Promise.resolve(Response.json(s.includes("/items") ? { items: [], to_seq: 0 } : {}));
  }));
  const assistantInfo = {
    machine_id: "mac",
    main: "main-1",
    leaders: ["dir-1"],
    conversation_pins_supported: true,
    conversation_pins_orthogonal: true,
    workspace_checkpoint_rewind: true,
    conversations: [],
  } as unknown as AssistantInfo;
  const tree = { version: 1, directions: [{ id: "dir-1", title: "Alpha", kind: "leader", sessions: [] }] } as unknown as NonNullable<Parameters<typeof canFileSessionToDirection>[1]>["tree"];

  // 1. Pure gate parity: listed rows allowed, unlisted rows rejected.
  const listedCodex = row({
    session_id: "codex-1",
    agent: "codex",
    launcher: "codex",
    model: "gpt-5.4",
    space_id: "space-1",
    todo: { id: "td-1", title: "Task 1" },
    capabilities: { read: true, send: true, modes: true },
  });
  const unlistedCodex = row({
    ...listedCodex,
    session_id: "codex-unlisted",
    archived: false,
    unlisted: true,
    status: "offline",
    state: "offline",
    can_fork: true,
    model_fallback: { subtype: "model_refusal_fallback", original_model: "opus", fallback_model: "sonnet", explanation: "refusal" },
    context_restart_recommended: true,
    capabilities: { read: true, send: false, terminal: false, modes: false, model: false },
  });
  const listedAssistant = row({ session_id: "dir-1", assistant: true, agent: "claude", launcher: "claude", model: "opus" });
  const unlistedAssistant = row({
    ...listedAssistant,
    archived: false,
    unlisted: true,
    status: "offline",
    state: "offline",
    can_fork: true,
    model_fallback: { subtype: "model_refusal_fallback", original_model: "opus", fallback_model: "sonnet", explanation: "refusal" },
    context_restart_recommended: true,
    capabilities: { read: true, send: false, terminal: false, modes: false, model: false },
  });

  expect(canAutoRename(listedCodex, features)).toBe(true);
  expect(canAutoRename(unlistedCodex, features)).toBe(false);
  expect(canAskOnTheSide(listedCodex, features, assistantInfo)).toBe(true);
  expect(canAskOnTheSide(unlistedCodex, features, assistantInfo)).toBe(false);
  expect(canAskOnTheSide(listedAssistant, features, assistantInfo)).toBe(true);
  expect(canAskOnTheSide(unlistedAssistant, features, assistantInfo)).toBe(false);
  expect(canPinConversation(listedAssistant, { assistant: assistantInfo, leader: true })).toBe(true);
  expect(canPinConversation(unlistedAssistant, { assistant: assistantInfo, leader: true })).toBe(false);
  expect(canFileSessionToDirection(listedCodex, { features, tree, assistant: assistantInfo, todos: [] })).toBe(true);
  expect(canFileSessionToDirection(unlistedCodex, { features, tree, assistant: assistantInfo, todos: [] })).toBe(false);
  expect(canHandoffDirection(listedAssistant, { assistant: assistantInfo, leader: true })).toBe(true);
  expect(canHandoffDirection(unlistedAssistant, { assistant: assistantInfo, leader: true })).toBe(false);
  expect(canStartFreshSession(assistantInfo, listedAssistant)).toBe(true);
  expect(canStartFreshSession(assistantInfo, unlistedAssistant)).toBe(false);
  expect(canPickPermissions(listedCodex)).toBe(true);
  expect(canPickPermissions(unlistedCodex)).toBe(false);
  expect(canPickPermissions(listedAssistant, true)).toBe(true);
  expect(canPickPermissions(unlistedAssistant, true)).toBe(false);
  expect(terminalResume({ ...listedCodex, status: "offline", state: "offline" }, { engine_hosts: [] })).toBe("no_engine");
  expect(terminalResume(unlistedCodex, { engine_hosts: [] })).toBe("hidden");

  // 2. Real ChatView + Header overflow menu render for unlisted Codex agent session.
  act(() => {
    Object.assign(getState(), { features, assistant: assistantInfo, todos: [{ id: "td-1", title: "Task 1", status: "open" }] });
    applyCompleteSessions([unlistedCodex]);
  });
  expect(heldSessions().some((s) => s.session_id === unlistedCodex.session_id)).toBe(false);
  await act(async () => root.render(<ChatView mid={unlistedCodex.machine_id} sid={unlistedCodex.session_id} />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="permission-picker"]')).toBeNull();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
  expect(host.querySelector('[data-testid="model-fallback"]')).toBeNull();
  expect(host.querySelector("[data-context-restart-notice]")).toBeNull();
  expect(requestedUrls.some((u) => u.includes("/checkpoint"))).toBe(false);

  const moreBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(moreBtn).not.toBeNull();
  await act(async () => { moreBtn!.click(); });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(requestedUrls.some((u) => u.includes("/review"))).toBe(false);
  const topMenuText = document.querySelector('[role="menu"]')?.textContent ?? "";
  const subMenu = openAgentMore();
  const fullMenuText = `${topMenuText} ${subMenu.textContent ?? ""}`;
  for (const forbidden of [
    t("chat-chatview.pin"),
    t("chat-chatview.mute"),
    t("chat-chatview.share"),
    t("chat-chatview.link_todo"),
    t("chat-chatview.unlink_todo"),
    t("chat-chatview.relink_todo"),
    t("chat-chatview.rename_space"),
    t("chat-chatview.delete_chat"),
    t("chat-chatview.locate_in_sidebar"),
    t("review-sharing.manage_action"),
  ]) {
    expect(fullMenuText).not.toContain(forbidden);
  }
  expect(fullMenuText).toContain(t("chat-chatview.session_info"));
  expect(fullMenuText).toContain(t("chat-chatview.copy_session_id"));

  // 3. Real ChatView + Header overflow menu render for unlisted Assistant session (direction leader).
  requestedUrls.length = 0;
  act(() => {
    reset();
    Object.assign(getState(), { features, assistant: assistantInfo });
    applyCompleteSessions([unlistedAssistant]);
  });
  await act(async () => root.render(<ChatView mid={unlistedAssistant.machine_id} sid={unlistedAssistant.session_id} assistant />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
  expect(host.querySelector('[data-testid="model-fallback"]')).toBeNull();
  expect(host.querySelector("[data-context-restart-notice]")).toBeNull();
  expect(host.querySelector("[data-main-chat-agent-notice]")).toBeNull();
  expect(requestedUrls.some((u) => u.includes("/checkpoint"))).toBe(false);

  const asstMoreBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(asstMoreBtn).not.toBeNull();
  await act(async () => { asstMoreBtn!.click(); });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const asstTopText = [...document.querySelectorAll('[role="menu"]')].map((el) => el.textContent ?? "").join(" ");
  const devSubmenuBtn = [...document.querySelectorAll<HTMLElement>('[role="menuitem"][aria-haspopup="menu"]')].at(-1);
  expect(devSubmenuBtn).toBeDefined();
  await act(async () => { devSubmenuBtn!.click(); });
  const asstFullText = `${asstTopText} ${[...document.querySelectorAll('[role="menu"]')].map((el) => el.textContent ?? "").join(" ")}`;
  for (const forbidden of [
    t("chat-chatview.pin"),
    t("chat-chatview.share"),
    t("chat-chatview.delete_chat"),
    t("chat-chatview.locate_in_sidebar"),
    t("assistant-assistantchat.clear_context"),
    t("review-sharing.manage_action"),
  ]) {
    expect(asstFullText).not.toContain(forbidden);
  }
  expect(asstFullText).toContain(t("chat-chatview.session_info"));
  expect(asstFullText).toContain(t("chat-chatview.copy_session_id"));

  // 4. Cold start (unloaded non-main session) fails closed on locate-in-sidebar.
  act(() => {
    reset();
    Object.assign(getState(), { features });
  });
  await act(async () => root.render(<ChatView mid="mac" sid="cold-unloaded" />));
  for (let i = 0; i < 4; i++) await settle();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
});

it("gates ChatView publishReview reactively across unloaded, unlisted, listed, and deleted states", async () => {
  act(() => {
    reset();
    clearConversationDeletions();
    Object.assign(getState(), { features: ["sessions_list", "sessions_lookup"] });
  });
  try {
    // 1. Cold start (unloaded): publishReview fails closed.
    await act(async () => root.render(<ChatView mid="mac" sid="rev-1" />));
    for (let i = 0; i < 4; i++) await settle();
    expect(getLiveChatActions("mac", "rev-1")?.actions.publishReview).toBeUndefined();
    expect(publishReviewActions("Report", getLiveChatActions("mac", "rev-1")?.actions ?? null)).toEqual([]);

    // 2. Unlisted session arrives: stays closed.
    act(() => {
      applyCompleteSessions([{
        machine_id: "mac", session_id: "rev-1", title: "Old history", cwd: "/repo", status: "offline", state: "offline",
        unlisted: true, capabilities: { read: true, send: false },
      }]);
    });
    for (let i = 0; i < 2; i++) await settle();
    expect(getLiveChatActions("mac", "rev-1")?.actions.publishReview).toBeUndefined();
    expect(publishReviewActions("Report", getLiveChatActions("mac", "rev-1")?.actions ?? null)).toEqual([]);

    // 3. Listed session arrives: reactively enables publishReview without remounting.
    act(() => {
      applyCompleteSessions([{
        machine_id: "mac", session_id: "rev-1", title: "Live session", cwd: "/repo", status: "idle", state: "idle",
        capabilities: { read: true, send: true },
      }]);
    });
    for (let i = 0; i < 2; i++) await settle();
    expect(getLiveChatActions("mac", "rev-1")?.actions.publishReview).toBeTypeOf("function");
    expect(publishReviewActions("Report", getLiveChatActions("mac", "rev-1")?.actions ?? null).map((a) => a.key)).toEqual(["publish-review"]);

    // 4. Session deleted: reactively revokes publishReview.
    act(() => { markConversationDeleted("mac", "rev-1"); });
    for (let i = 0; i < 2; i++) await settle();
    expect(getLiveChatActions("mac", "rev-1")?.actions.publishReview).toBeUndefined();
    expect(publishReviewActions("Report", getLiveChatActions("mac", "rev-1")?.actions ?? null)).toEqual([]);
  } finally {
    clearConversationDeletions();
  }
});

it("gates Header, ActiveChatView controls, and probes across Agent (inPage), Assistant, and known-to-missing detail.missing flows", async () => {
  const features = [
    "sessions_list",
    "sessions_lookup",
    AGENT_AUTONAME_FEATURE,
    SIDE_CHAT_FEATURE,
    ASSISTANT_ASIDE_FEATURE,
    AGENT_ARCHIVES_FEATURE,
    SESSION_REVIEW_FEATURE,
    DIRECTION_CLEAR_FEATURE,
    CLEAR_MAIN_FEATURE,
    "assistant_new_segment",
    "direction_sessions",
  ];
  const assistantInfo = {
    machine_id: "mac",
    main: "main-1",
    leaders: ["dir-missing-1"],
    conversation_pins_supported: true,
    conversation_pins_orthogonal: true,
    workspace_checkpoint_rewind: true,
    conversations: [],
  } as unknown as AssistantInfo;
  const requestedUrls: string[] = [];

  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const s = String(url);
    requestedUrls.push(s);
    if (s.includes("/sessions?")) {
      return Promise.resolve(Response.json({ sessions: [], remove: [], has_more: false, revision: "rev-miss", total: 0 }));
    }
    if (s.includes("/info")) {
      return Promise.resolve(new Response(JSON.stringify({ error: "session hidden", code: "session_hidden" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    }
    if (s.includes("/review")) {
      return Promise.resolve(Response.json({ running: false, has_changes: true }));
    }
    if (s.includes("/checkpoint")) {
      return Promise.resolve(Response.json({ fork: { id: "fk-1", branch: "b", worktree: "/tmp/wt" } }));
    }
    if (s.includes("/items")) {
      return Promise.resolve(Response.json({
        items: [{ id: "item-1", seq: 1, kind: "assistant", text: "Cached reply" }],
        to_seq: 1,
      }));
    }
    return Promise.resolve(Response.json({}));
  }));

  // 1. Agent (inPage) cold-open resolves detail.missing: synthetic placeholder never unlocks actions, terminal, pills, or probes.
  act(() => {
    reset();
    clearConversationDeletions();
    Object.assign(getState(), {
      conn: "online",
      features,
      assistant: assistantInfo,
      machines: [{ id: "mac", name: "Mac", online: true, session_clear: "supported" }],
    });
  });

  await act(async () => root.render(<ChatView key="missing-agent-1" mid="mac" sid="missing-agent-1" inPage />));
  await vi.waitFor(() => {
    expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
    expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
    expect(host.textContent).toContain(t("runtime-session.missing"));
  });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const agentLive = getLiveChatActions("mac", "missing-agent-1");
  expect(agentLive).not.toBeNull();
  expect(agentLive?.actions.canCompose).toBe(false);
  expect(agentLive?.actions.sideQuestion).toBeUndefined();
  expect(agentLive?.actions.fork).toBeUndefined();
  expect(agentLive?.actions.rewind).toBeUndefined();
  expect(agentLive?.actions.publishReview).toBeUndefined();
  expect(publishReviewActions("Report", agentLive?.actions ?? null)).toEqual([]);
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="permission-picker"]')).toBeNull();
  expect(picked.planSession).toBeUndefined();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
  expect(host.querySelector(`header button[aria-label="${t("lib-terminals.terminal")}"]`)).toBeNull();
  expect(requestedUrls.some((u) => u.includes("/checkpoint"))).toBe(false);

  const agentMoreBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(agentMoreBtn).not.toBeNull();
  await act(async () => { agentMoreBtn!.click(); });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(requestedUrls.some((u) => u.includes("/review"))).toBe(false);
  const agentTopMenu = document.querySelector('[role="menu"]')?.textContent ?? "";
  const agentSubMenu = openAgentMore();
  const agentFullMenu = `${agentTopMenu} ${agentSubMenu.textContent ?? ""}`;
  for (const forbidden of [
    t("chat-chatview.share"),
    t("chat-chatview.pin"),
    t("chat-chatview.mute"),
    t("chat-chatview.auto_rename"),
    t("chat-chatview.delete_chat"),
    t("chat-chatview.link_todo"),
    t("chat-chatview.copy_resume_command"),
    t("chat-chatview.locate_in_sidebar"),
    t("review-sharing.manage_action"),
  ]) {
    expect(agentFullMenu).not.toContain(forbidden);
  }
  expect(agentFullMenu).toContain(t("chat-chatview.session_info"));
  expect(agentFullMenu).toContain(t("chat-chatview.copy_session_id"));
  expect(agentFullMenu).toContain(t("chat-chatview.export"));

  // 2. Assistant (direction leader) resolves detail.missing: no pills, picker, checkpoint, or mutation menu items.
  requestedUrls.length = 0;
  Object.assign(picked, { assistantPill: 0, agentPill: 0, permission: null, planSession: undefined, planAssistant: undefined });
  act(() => {
    reset();
    Object.assign(getState(), { conn: "online", features, assistant: assistantInfo });
  });
  await act(async () => root.render(<ChatView key="dir-missing-1" mid="mac" sid="dir-missing-1" assistant />));
  await vi.waitFor(() => {
    expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
    expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
    expect(host.textContent).toContain(t("runtime-session.missing"));
  });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const asstLive = getLiveChatActions("mac", "dir-missing-1");
  expect(asstLive?.actions.canCompose).toBe(false);
  expect(asstLive?.actions.sideQuestion).toBeUndefined();
  expect(asstLive?.actions.publishReview).toBeUndefined();
  expect(host.querySelector('[data-stand-in="assistant-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="permission-picker"]')).toBeNull();
  expect(picked.planSession).toBeUndefined();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
  expect(requestedUrls.some((u) => u.includes("/checkpoint"))).toBe(false);

  const asstMoreBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(asstMoreBtn).not.toBeNull();
  await act(async () => { asstMoreBtn!.click(); });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const asstTopText = [...document.querySelectorAll('[role="menu"]')].map((el) => el.textContent ?? "").join(" ");
  const devSubmenuBtn = [...document.querySelectorAll<HTMLElement>('[role="menuitem"][aria-haspopup="menu"]')].at(-1);
  expect(devSubmenuBtn).toBeDefined();
  await act(async () => { devSubmenuBtn!.click(); });
  const asstFullText = `${asstTopText} ${[...document.querySelectorAll('[role="menu"]')].map((el) => el.textContent ?? "").join(" ")}`;
  for (const forbidden of [
    t("chat-chatview.share"),
    t("chat-chatview.pin"),
    t("chat-chatview.delete_chat"),
    t("chat-chatview.locate_in_sidebar"),
    t("assistant-assistantchat.clear_context"),
    t("review-sharing.manage_action"),
    t("chat-chatview.copy_resume_command"),
  ]) {
    expect(asstFullText).not.toContain(forbidden);
  }
  expect(asstFullText).toContain(t("chat-chatview.session_info"));
  expect(asstFullText).toContain(t("chat-chatview.copy_session_id"));
  expect(asstFullText).toContain(t("chat-chatview.export"));

  // 3. known -> detail.missing transition: previously listed row with rich capabilities & banners closes immediately.
  requestedUrls.length = 0;
  Object.assign(picked, { assistantPill: 0, agentPill: 0, permission: null, planSession: undefined, planAssistant: undefined });
  const knownAgent = row({
    session_id: "known-then-missing",
    agent: "claude",
    launcher: "claude",
    model: "opus",
    permission_mode: "default",
    space_id: "space-1",
    todo: { id: "td-1", title: "Task 1" },
    can_fork: true,
    model_fallback: { subtype: "model_refusal_fallback", original_model: "opus", fallback_model: "sonnet", explanation: "refusal" },
    context_restart_recommended: true,
    capabilities: { read: true, send: true, terminal: true, modes: true, model: true, rewind: true },
  });
  act(() => {
    reset();
    Object.assign(getState(), {
      conn: "connecting",
      features,
      assistant: assistantInfo,
      machines: [{ id: "mac", name: "Mac", online: true, session_clear: "supported" }],
    });
    applyCompleteSessions([knownAgent]);
  });

  await act(async () => root.render(<ChatView key="known-then-missing" mid="mac" sid="known-then-missing" inPage />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(getLiveChatActions("mac", "known-then-missing")?.actions.canCompose).toBe(true);
  expect(getLiveChatActions("mac", "known-then-missing")?.actions.publishReview).toBeTypeOf("function");
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).not.toBeNull();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).not.toBeNull();

  // Go online so SessionDetailLoader runs exactLookup -> 404 session_hidden -> detail.missing = true.
  requestedUrls.length = 0;
  act(() => {
    applyCompleteSessions([knownAgent], [], { conn: "online" });
  });
  await vi.waitFor(() => {
    expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
    expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
    expect(host.textContent).toContain(t("runtime-session.missing"));
  });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const afterMissing = getLiveChatActions("mac", "known-then-missing");
  expect(afterMissing?.actions.canCompose).toBe(false);
  expect(afterMissing?.actions.sideQuestion).toBeUndefined();
  expect(afterMissing?.actions.fork).toBeUndefined();
  expect(afterMissing?.actions.rewind).toBeUndefined();
  expect(afterMissing?.actions.publishReview).toBeUndefined();
  expect(host.querySelector('[data-stand-in="agent-model-pill"]')).toBeNull();
  expect(host.querySelector('[data-stand-in="permission-picker"]')).toBeNull();
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).toBeNull();
  expect(host.querySelector('[data-testid="model-fallback"]')).toBeNull();
  expect(host.querySelector("[data-context-restart-notice]")).toBeNull();
  expect(requestedUrls.some((u) => u.includes("/checkpoint"))).toBe(false);

  const afterMoreBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(afterMoreBtn).not.toBeNull();
  await act(async () => { afterMoreBtn!.click(); });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(requestedUrls.some((u) => u.includes("/review"))).toBe(false);
  const afterTop = document.querySelector('[role="menu"]')?.textContent ?? "";
  const afterSub = openAgentMore();
  const afterFull = `${afterTop} ${afterSub.textContent ?? ""}`;
  for (const forbidden of [
    t("chat-chatview.share"),
    t("chat-chatview.pin"),
    t("chat-chatview.mute"),
    t("chat-chatview.auto_rename"),
    t("chat-chatview.delete_chat"),
    t("chat-chatview.unlink_todo"),
    t("chat-chatview.relink_todo"),
    t("chat-chatview.rename_space"),
    t("chat-chatview.copy_resume_command"),
    t("chat-chatview.locate_in_sidebar"),
    t("review-sharing.manage_action"),
  ]) {
    expect(afterFull).not.toContain(forbidden);
  }
  expect(afterFull).toContain(t("chat-chatview.session_info"));
  expect(afterFull).toContain(t("chat-chatview.copy_session_id"));
  expect(afterFull).toContain(t("chat-chatview.export"));
});

it("strips stale view/background/archive/pinned/codex state and gates SessionInfoDialog across connecting-to-missing transitions", async () => {
  const features = ["sessions_list", "sessions_lookup", AGENT_ARCHIVES_FEATURE, SESSION_REVIEW_FEATURE];
  const requestedUrls: string[] = [];
  let infoMissing = false;
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const s = String(url);
    requestedUrls.push(s);
    if (s.includes("/sessions?")) {
      return Promise.resolve(Response.json({ sessions: [], remove: [], has_more: false, revision: "rev-stale", total: 0 }));
    }
    if (s.includes("/info")) {
      if (!infoMissing) {
        return Promise.resolve(Response.json({
          session_id: "stale-archived-unread",
          model: "claude-opus-5-5",
          archived: true,
          archive_source: { kind: "user", reason: "archived before deletion" },
        }));
      }
      return Promise.resolve(new Response(JSON.stringify({ error: "session hidden", code: "session_hidden" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    }
    if (s.includes("/items")) {
      return Promise.resolve(Response.json({ items: [{ id: "item-1", seq: 1, kind: "assistant", text: "Cached" }], to_seq: 1 }));
    }
    return Promise.resolve(Response.json({}));
  }));

  const forbiddenProbe = (u: string) => /\/always|\/interactions\/history|\/reanswer|\/standing-authorizations|\/unarchive/.test(u);

  try {
    setManualReadLocal(true);

    // 1. Known archived + unread + pinned + todo + external_url row: first verify visible while connecting, then gone on detail.missing.
    const rich = row({
      session_id: "stale-archived-unread",
      agent: "claude",
      cwd: "/code/app",
      status: "done",
      state: "unread",
      view: { phase: "done", reason: { kind: "unseen" }, counted: true, rank: 20 },
      unseen_result: true,
      archived: true,
      archive_source: { kind: "user", reason: "archived before deletion" },
      external_url: "https://example.com/lark/1",
      todo: { id: "td-stale", title: "Stale task" },
    });
    act(() => {
      reset();
      noteArchivedList([]);
      noteArchived(rich, true);
      Object.assign(getState(), {
        conn: "connecting",
        features,
        pins: { sessions: [agentKey(rich)], spaces: [] },
        machines: [{ id: "mac", name: "Mac", online: true }],
      });
      applyCompleteSessions([rich]);
    });

    await act(async () => root.render(<ChatView key="stale-archived-unread" mid="mac" sid="stale-archived-unread" inPage />));
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    // Non-vacuous baseline assertions while known (conn: "connecting"):
    expect(host.textContent).toContain(t("agents-archives.restore"));
    expect(host.querySelector('[data-testid="chat-mark-read"]')).not.toBeNull();
    expect(host.querySelector(`header [aria-label="${t("chat-chatview.pinned")}"]`)).not.toBeNull();

    const beforeMore = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
    expect(beforeMore).not.toBeNull();
    await act(async () => { beforeMore!.click(); });
    for (let i = 0; i < 4; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    const beforeTop = document.querySelector('[role="menu"]')?.textContent ?? "";
    const beforeSub = openAgentMore();
    const beforeMenu = `${beforeTop} ${beforeSub.textContent ?? ""}`;
    expect(beforeMenu).toContain(t("agents-archives.restore"));
    expect(beforeMenu).toContain(t("chat-chatview.open_in_lark"));
    expect(beforeMenu).toContain("Stale task");

    // Open SessionInfoDialog while listed/archived and confirm its archive section is shown.
    const beforeInfoItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) => el.textContent?.includes(t("chat-chatview.session_info")));
    expect(beforeInfoItem).toBeDefined();
    await act(async () => { beforeInfoItem!.click(); });
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    await vi.waitFor(() => expect(document.querySelector("[role=dialog]")?.textContent).toContain(t("chat-sessioninfo.group_archive")));

    // Transition to online -> exactLookup misses -> 404 session_hidden -> detail.missing = true while dialog is open.
    requestedUrls.length = 0;
    infoMissing = true;
    act(() => {
      applyCompleteSessions([rich], [], { conn: "online" });
    });
    await vi.waitFor(() => {
      expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
      expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
      expect(host.textContent).toContain(t("runtime-session.missing"));
    });
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    // Open SessionInfoDialog must drop stale archive section, hide resume command, and never fire write/scope probes.
    const openDialogAfterMissing = document.querySelector("[role=dialog]")!;
    expect(openDialogAfterMissing).not.toBeNull();
    expect(openDialogAfterMissing.textContent).toContain(t("chat-sessioninfo.copy_session_id"));
    expect(openDialogAfterMissing.textContent).not.toContain(t("chat-sessioninfo.group_archive"));
    expect(openDialogAfterMissing.textContent).not.toContain(t("chat-sessioninfo.copy_resume_command"));
    expect(openDialogAfterMissing.querySelector("[data-agent-communication-scopes]")).toBeNull();
    expect(requestedUrls.some(forbiddenProbe)).toBe(false);

    // Close dialog via Esc so Header menu can be reopened cleanly.
    await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    for (let i = 0; i < 2; i++) await settle();

    // ArchivedNotice (Restore), unread button, and pinned badge must all be gone.
    expect(host.textContent).not.toContain(t("agents-archives.restore"));
    expect(host.querySelector('[data-testid="chat-mark-read"]')).toBeNull();
    expect(host.querySelector(`header [aria-label="${t("chat-chatview.pinned")}"]`)).toBeNull();

    requestedUrls.length = 0;
    const afterMore = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
    expect(afterMore).not.toBeNull();
    await act(async () => { afterMore!.click(); });
    for (let i = 0; i < 4; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(requestedUrls.some((u) => u.includes("/review"))).toBe(false);
    const afterTop = document.querySelector('[role="menu"]')?.textContent ?? "";
    const afterSub = openAgentMore();
    const afterMenu = `${afterTop} ${afterSub.textContent ?? ""}`;
    for (const forbidden of [
      t("mark-read.action"),
      t("agentmenus.mark_seen"),
      t("agents-archives.restore"),
      t("chat-chatview.open_in_lark"),
      "Stale task",
    ]) {
      expect(afterMenu).not.toContain(forbidden);
    }

    // 2. Known working Codex with background stall + loop: verify shown while connecting, then gone with no orphan divider on detail.missing.
    requestedUrls.length = 0;
    const codexWorking = row({
      session_id: "codex-stall-loop",
      agent: "codex",
      cwd: "",
      status: "working",
      state: "working",
      background_working: true,
      background_stalled_since: "2025-01-01T00:00:00Z",
      loop: { kind: "interval", interval_seconds: 300, next_at: "2099-01-01T00:00:00Z" },
    });
    act(() => {
      reset();
      noteArchivedList([]);
      Object.assign(getState(), { conn: "connecting", features, machines: [{ id: "mac", name: "Mac", online: true }] });
      applyCompleteSessions([codexWorking]);
    });

    await act(async () => root.render(<ChatView key="codex-stall-loop" mid="mac" sid="codex-stall-loop" />));
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.querySelector("[data-bg-stalled]")).not.toBeNull();
    expect(host.querySelector("[data-loop-mark]")).not.toBeNull();
    expect(host.querySelector("[data-header-divider]")).not.toBeNull();

    requestedUrls.length = 0;
    act(() => {
      applyCompleteSessions([codexWorking], [], { conn: "online" });
    });
    await vi.waitFor(() => {
      expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
      expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
      expect(host.textContent).toContain(t("runtime-session.missing"));
    });
    for (let i = 0; i < 4; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.querySelector("[data-bg-stalled]")).toBeNull();
    expect(host.querySelector("[data-loop-mark]")).toBeNull();
    expect(host.querySelector("[data-header-divider]")).toBeNull();

    // 3. Cold-open Assistant resolving detail.missing: SessionInfoDialog must still hide resume & AlwaysPermissions.
    requestedUrls.length = 0;
    act(() => {
      reset();
      noteArchivedList([]);
      Object.assign(getState(), { conn: "online", features, machines: [{ id: "mac", name: "Mac", online: true }] });
    });
    await act(async () => root.render(<ChatView key="cold-missing-asst" mid="mac" sid="cold-missing-asst" assistant />));
    await vi.waitFor(() => {
      expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
      expect(host.textContent).toContain(t("runtime-session.missing"));
    });
    for (let i = 0; i < 4; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });

    const asstMore = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
    expect(asstMore).not.toBeNull();
    await act(async () => { asstMore!.click(); });
    for (let i = 0; i < 4; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    const devBtn = [...document.querySelectorAll<HTMLElement>('[role="menuitem"][aria-haspopup="menu"]')].at(-1);
    expect(devBtn).toBeDefined();
    await act(async () => { devBtn!.click(); });
    for (let i = 0; i < 2; i++) await settle();

    requestedUrls.length = 0;
    const asstInfoItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) => el.textContent?.includes(t("chat-chatview.session_info")));
    expect(asstInfoItem).toBeDefined();
    await act(async () => { asstInfoItem!.click(); });
    for (let i = 0; i < 6; i++) await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    await vi.waitFor(() => expect(document.querySelector("[role=dialog]")).not.toBeNull());

    const asstDialog = document.querySelector("[role=dialog]")!;
    expect(asstDialog.textContent).toContain(t("chat-sessioninfo.copy_session_id"));
    expect(asstDialog.textContent).not.toContain(t("chat-sessioninfo.copy_resume_command"));
    expect(asstDialog.querySelector("[data-agent-communication-scopes]")).toBeNull();
    expect(requestedUrls.some(forbiddenProbe)).toBe(false);
  } finally {
    setManualReadLocal(false);
    noteArchivedList([]);
  }
});

it("preserves isMain locate-in-sidebar and composer sendability across cold-open and detail.missing", async () => {
  const requestedUrls: string[] = [];
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const s = String(url);
    requestedUrls.push(s);
    if (s.includes("/sessions?")) {
      return Promise.resolve(Response.json({ sessions: [], remove: [], has_more: false, revision: "rev-main", total: 0 }));
    }
    if (s.includes("/info")) {
      return Promise.resolve(new Response(JSON.stringify({ error: "session hidden", code: "session_hidden" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    }
    if (s.includes("/items")) {
      return Promise.resolve(Response.json({ items: [], to_seq: 0 }));
    }
    return Promise.resolve(Response.json({}));
  }));

  const assistantInfo = {
    machine_id: "mac",
    main: "main-chat-1",
    conversations: [],
  } as unknown as AssistantInfo;

  // Cold open (conn: "connecting", no row in store): isMain keeps locate-in-sidebar and composer unlocked.
  act(() => {
    reset();
    Object.assign(getState(), {
      conn: "connecting",
      features: ["sessions_list", "sessions_lookup"],
      assistant: assistantInfo,
      machines: [{ id: "mac", name: "Mac", online: true }],
    });
  });

  await act(async () => root.render(<ChatView key="is-main-check" mid="mac" sid="main-chat-1" assistant />));
  for (let i = 0; i < 6; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  const buttonTexts = () => [...host.querySelectorAll<HTMLButtonElement>("button")].map((b) => b.textContent?.trim() ?? "");
  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).not.toBeNull();
  const coldTextarea = host.querySelector<HTMLTextAreaElement>("textarea");
  expect(coldTextarea).not.toBeNull();
  expect(coldTextarea?.disabled).toBe(false);
  expect(coldTextarea?.placeholder).toBe(t("chat-chatview.ask_placeholder", { name: "Persona" }));
  expect(buttonTexts()).not.toContain(t("chat-chatview.connecting"));

  // Online lookup misses -> detail.missing = true: isMain still preserves locate-in-sidebar and composer without noRowBlock.
  requestedUrls.length = 0;
  act(() => {
    applyCompleteSessions([row({ session_id: "other-session" })], [], { conn: "online" });
  });
  await vi.waitFor(() => {
    expect(requestedUrls.some((u) => u.includes("/sessions?"))).toBe(true);
    expect(requestedUrls.some((u) => u.includes("/info"))).toBe(true);
  });
  for (let i = 0; i < 4; i++) await settle();
  await act(async () => { await vi.dynamicImportSettled(); });

  expect(host.querySelector('[data-testid="chat-locate-in-sidebar"]')).not.toBeNull();
  const missingTextarea = host.querySelector<HTMLTextAreaElement>("textarea");
  expect(missingTextarea).not.toBeNull();
  expect(missingTextarea?.disabled).toBe(false);
  expect(missingTextarea?.placeholder).toBe(t("chat-chatview.ask_placeholder", { name: "Persona" }));
  expect(buttonTexts()).not.toContain(t("chat-chatview.session_gone"));
});
