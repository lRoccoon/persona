import { useRef, useState } from "react";
import { t } from "../../../i18n";
import { archiveSession } from "../../../lib/agent-archives";
import { api, ApiError, errorText, isTransient, sessionPath } from "../../../lib/api";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { stripBase } from "../../../lib/base";
import { chosenManager, defaultManager } from "../../../lib/manager-choice";
import { NEW_MAIN_FEATURE } from "../../../lib/compaction";
import { conversationPage } from "../../../lib/conversation-page";
import { uuid } from "../../../lib/format";
import { adoptConversation } from "../../../lib/outbox";
import { apiOp } from "../../../lib/ops";
import { navigate, parse, showsSession } from "../../../lib/router";
import { hubHas, upsertSession, useStore } from "../../../lib/store";
import type { Session } from "../../../lib/types";
import { Button, IconButton, toast } from "../../../ui/atoms";
import { useAssistantMenu } from "../../assistant/AssistantChat";
import { lazyDialog } from "../../LazyOverlay";

const NewMainDialog = lazyDialog(() => import("../../assistant/NewMainDialog").then((m) => m.NewMainDialog));

/** Continue in a new chat (POST …/continue-in-new-chat, docs/protocol/protocol.md): a fresh side conversation or Agent
 *  that carries the chat's latest compact summary or its recent messages, opened when the page has not moved on, with a
 *  toast to archive the previous one. `started` runs once creation is confirmed. The context restart notice and the expired prompt
 *  cache notice (PromptCacheNotice) both offer it. */
export function useContinueInNewChat(session: Session, assistant: boolean | undefined, started: () => void) {
  const [starting, setStarting] = useState(false);
  const operation = useRef<string | undefined>(undefined);
  const start = async () => {
    if (starting) return;
    const sourceManager = session.manager ?? chosenManager() ?? defaultManager();
    setStarting(true);
    try {
      const path = `${sessionPath(session.machine_id, session.session_id)}/continue-in-new-chat`;
      const opId = operation.current ??= uuid();
      let result: { state?: string; session?: Session };
      do {
        result = await apiOp(path, { method: "POST", json: {}, opId, timeout: 150_000 });
      } while (result.state === "pending");
      const next = result.session;
      if (!next || result.state === "unknown") {
        toast(t("chat-contextrestart.unknown"), "error");
        return;
      }
      const manager = next.manager ?? session.manager;
      upsertSession({ ...next, manager });
      if (assistant) adoptConversation(manager, next.session_id, next.machine_id);
      const target = assistant ? conversationPage(next.session_id, next.machine_id, manager)
        : { name: "session" as const, mid: next.machine_id, sid: next.session_id };
      const current = parse(stripBase(location.pathname), location.search);
      const stillAtSource = assistant
        ? (current.name === "track" && current.sid === session.session_id
          && (chosenManager() ?? defaultManager()) === sourceManager)
          || (current.name === "persona" && current.sid === session.session_id
            && (!current.mid || current.mid === session.machine_id)
            && (current.manager ?? chosenManager() ?? defaultManager()) === sourceManager)
        : showsSession(current, session.machine_id, session.session_id);
      if (stillAtSource) navigate(target);
      started();
      if (!stillAtSource) {
        toast(t("chat-contextrestart.ready"), "info", {
          label: t("chat-contextrestart.open"), sticky: true, run: () => navigate(target),
        });
        return;
      }
      toast(t("chat-contextrestart.started"), "info", {
        label: t("chat-contextrestart.archive"),
        sticky: true,
        run: () => {
          const write = assistant
            ? api(`/assistant/conversations/${encodeURIComponent(session.session_id)}/archive`, { method: "POST", json: {} })
            : archiveSession(session);
          void write.then(() => toast(t("chat-contextrestart.archived"), "ok"),
            (e) => toast(errorText(e), "error"));
        },
      });
    } catch (e) {
      if (e instanceof ApiError && e.status < 500 && !isTransient(e) && e.body.delivered !== "unknown") {
        operation.current = undefined;
      }
      toast(errorText(e), "error");
    } finally {
      setStarting(false);
    }
  };
  return { start, starting };
}

export function ContextRestartNotice({ session, assistant, isMain, isDirectionLeader }: {
  session: Session;
  assistant?: boolean;
  isMain: boolean;
  isDirectionLeader?: boolean;
}) {
  // The menu owns the in-place dialog. A newer hub alone cannot supply the client action.
  const canNewSegment = useStore((s) => isDirectionLeader && hubHas(s.features, "assistant_new_segment"));
  const { newSegment, dialogs } = useAssistantMenu(canNewSegment ? session : undefined);
  const onNewSegment = canNewSegment ? newSegment?.open : undefined;
  const isSupervisor = useStore((s) => isBackgroundSupervisor(s.assistant, session.session_id));
  const supervisor = isSupervisor || Boolean(session.unlisted);
  const canNewMain = useStore((s) => hubHas(s.features, NEW_MAIN_FEATURE));
  const key = "context-restart-dismissed:" + JSON.stringify([session.manager, session.machine_id, session.session_id]);
  const [dismissed, setDismissed] = useState(() => {
    try { return localStorage.getItem(key) === "1"; } catch { return false; }
  });
  const [newMain, setNewMain] = useState(false);
  const dismiss = () => {
    setDismissed(true);
    try { localStorage.setItem(key, "1"); } catch { /* The notice stays dismissed while this chat is open. */ }
  };
  const { start: continueInNewChat, starting: continuing } = useContinueInNewChat(session, assistant, dismiss);
  if (dismissed || session.archived || session.is_subagent || session.read_only_reason ||
      session.space === "health" || supervisor ||
      session.compaction?.state === "running" || (isMain && !canNewMain)) return null;

  const start = isMain ? () => setNewMain(true) : isDirectionLeader ? onNewSegment : continueInNewChat;
  const starting = isDirectionLeader ? !onNewSegment || newSegment?.disabled : continuing;
  const action = isMain ? t("assistant-assistantchat.new_main_ellipsis")
    : isDirectionLeader ? t("chat-contextrestart.new_segment")
    : starting ? t("chat-contextrestart.starting") : t("chat-contextrestart.continue");
  const message = isMain ? t("chat-contextrestart.main")
    : !isDirectionLeader ? t("chat-contextrestart.regular")
    : onNewSegment ? t("chat-contextrestart.direction") : t("chat-contextrestart.direction_unavailable");

  return (
    <>
      <div data-context-restart-notice role="status" className="flex flex-wrap items-center gap-2 rounded-control bg-orange-tint px-3 py-1.5 text-xs text-ink">
        <span className="min-w-32 flex-1">{message}</span>
        <Button tone="quiet" className="touch-hit shrink-0 whitespace-nowrap" onClick={start} disabled={starting}>{action}</Button>
        <IconButton icon="x" label={t("chat-contextrestart.dismiss")} onClick={dismiss} disabled={continuing} />
      </div>
      {onNewSegment && dialogs}
      {newMain && isMain && <NewMainDialog open onClose={() => setNewMain(false)} session={session} />}
    </>
  );
}
