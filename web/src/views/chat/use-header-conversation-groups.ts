import { useLayoutEffect, useRef, useState } from "react";
import { isConversationPinned } from "../../lib/assistant-conversation-pins";
import { isBackgroundSupervisor } from "../../lib/background-supervisor";
import { availableConversation } from "../../lib/conversation-deleted";
import { conversationGroups, useGroupPreview } from "../../lib/conversation-groups";
import { captureGroupWrite, groupProfileCurrent, groupWriteCurrent } from "../../lib/conversation-groups-scope";
import { autoOrigin, isAside, rowBelongsToAssistant } from "../../lib/conversation-origin-reads";
import { onDemand } from "../../lib/on-demand";
import type { AssistantInfo, Session } from "../../lib/types";
import type { GroupEditorSource } from "../use-sidebar-groups";

const picker = onDemand(() => import("./header-conversation-group-menu"));

function groupable(profile: AssistantInfo, s: Session) {
  return s.assistant !== false && !s.archived && availableConversation(s) && !s.space && !s.is_subagent && !s.agent_introduced
    && !s.listed_in_agents && !isAside(s) && s.origin !== "subagent" && s.session_id !== profile.main
    && !isBackgroundSupervisor(profile, s.session_id) && (!s.manager || s.manager === profile.manager)
    && rowBelongsToAssistant(profile, s)
    && (profile.conversation_pins_orthogonal || !profile.leaders?.includes(s.session_id))
    && (profile.recent_task_chats || autoOrigin(s) !== "task" || isConversationPinned(profile, s.session_id));
}

export function useHeaderConversationGroups(profile: AssistantInfo | null, session: Session | undefined, anchor: HTMLElement | null, close: () => void) {
  const preview = useGroupPreview(profile);
  const chat = profile && session && groupable(profile, session)
    ? profile.conversations.find(c => c.session_id === session.session_id && c.machine_id === session.machine_id && groupable(profile, c))
    : undefined;
  const tags = chat && (preview.tags.get(chat.session_id) ?? chat.tags);
  const group = tags && (preview.groups ?? conversationGroups(profile)).find(g => tags.includes(g.tag));
  const available = !!chat && groupProfileCurrent(profile) && !preview.profile;
  const buttonRef = useRef<HTMLButtonElement>(null);
  const pinned = !!anchor && anchor === buttonRef.current;
  const [editor, setEditor] = useState<GroupEditorSource>();
  const [source, setSource] = useState<GroupEditorSource & { chat: Session }>();
  const lastAnchor = useRef<HTMLElement | null>(null);

  // Bind once per opening, before loading the picker. A profile refresh must never rebind a visible menu.
  useLayoutEffect(() => {
    if (anchor === lastAnchor.current) return;
    lastAnchor.current = anchor;
    const action = anchor && available && captureGroupWrite(profile, conversationGroups(profile));
    setSource(action ? { action, anchor, chat } : undefined);
  });
  const current = (s?: GroupEditorSource) => available && s?.chat?.session_id === chat.session_id
    && s.chat.machine_id === chat.machine_id && groupWriteCurrent(s.action);
  const bound = source && source.anchor === anchor && current(source) ? source : undefined;
  const menu = picker.useModule(!!bound);
  const children = bound && menu?.headerGroupItems({ action: bound.action, chat: bound.chat, edit: setEditor }, bound.anchor);
  useLayoutEffect(() => {
    if (pinned && (!available || !anchor.isConnected || (source?.anchor === anchor && !bound))) close();
    if (editor && !current(editor)) setEditor(undefined);
  });
  return {
    group, available, buttonRef, children, pinned,
    editor, closeEditor: () => setEditor(undefined),
    conversations: editor && profile ? profile.conversations.filter(c => groupable(profile, c)) : [],
  };
}
