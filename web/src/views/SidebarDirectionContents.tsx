// Content below a direction/conversation disclosure, loaded only when opened.
// Renders flattened sub-Agent rows directly (no intermediate to-do hierarchy, no todo checkboxes, no inline chat icons,
// and no bottom "Direction details" footer link — Direction details now lives in the chat header overflow menu).
import { memo, useMemo } from "react";
import { archivedNow, useArchivedRev } from "../lib/agent-archive-state";
import { sessionKey, sessionRowKey } from "../lib/child-sessions";
import { t } from "../i18n";
import {
  filedSessionRoute,
  filedSessionStanding,
  filedSessionTitle,
  orderFiledSessions,
} from "../lib/direction-sessions";
import { directionAgentNodes } from "../lib/direction-agent-tree";
import type { Direction, DirectionFiledSession, DirectionTask } from "../lib/direction-tree";
import { href } from "../lib/router";
import { stateName } from "../lib/state-labels";
import { useStore } from "../lib/store";
import type { TreeAgent } from "../lib/todo-tree";
import type { Session } from "../lib/types";
import { cx } from "../ui/atoms";
import { useRpgRoleIcons } from "../ui/RpgRoleIcon";
import { StatusMark } from "../ui/StatusMark";
import { DirectionStateText } from "./DirectionMarks";
import type { GoFn, RegFn } from "./SidebarParts";
import { ConversationAgentRow } from "./SidebarTree";

const NO_CONVERSATIONS: readonly Session[] = [];

type FlatTaskRow =
  | {
    key: string;
    session: Session;
    needsYou: boolean;
  }
  | {
    key: string;
    session: null;
    task: DirectionTask;
  };

function flattenTreeAgents(nodes: readonly TreeAgent[], needsYou: boolean): { key: string; session: Session; needsYou: boolean }[] {
  const out: { key: string; session: Session; needsYou: boolean }[] = [];
  const walk = (list: readonly TreeAgent[]) => {
    for (const item of list) {
      out.push({ key: item.key, session: item.session, needsYou });
      if (item.children.length > 0) walk(item.children);
    }
  };
  walk(nodes);
  return out;
}

const QueuedTaskPlaceholderRow = memo(function QueuedTaskPlaceholderRow({
  task,
  alignDirectionEnd,
}: {
  task: DirectionTask;
  alignDirectionEnd: boolean;
}) {
  return (
    <div
      data-direction-queued-task={task.id}
      className={cx(
        "sidebar-row relative z-10 flex min-w-0 select-none items-center gap-1.5 rounded-control text-label text-ink-3 [@media(pointer:coarse)]:min-h-11",
        alignDirectionEnd ? "pl-2 sidebar-direction-end" : "px-2",
      )}
    >
      <span className="inline-flex size-4.5 shrink-0 items-center justify-center">
        <StatusMark state="idle" size="sm" label={false} />
      </span>
      <span className="min-w-0 flex-1 truncate">{task.title}</span>
      <DirectionStateText state={task.state} waitKind={task.wait_kind} />
    </div>
  );
});

const SidebarDirectionFiled = memo(function SidebarDirectionFiled({
  directionId,
  hasAbove,
  sessions,
  agentSessions,
  reg,
  hover,
  go,
}: {
  directionId: string;
  hasAbove: boolean;
  sessions: readonly DirectionFiledSession[];
  agentSessions: readonly Session[];
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
}) {
  const conversations = useStore((s) => s.assistant?.conversations ?? NO_CONVERSATIONS);
  const rpgIcons = useRpgRoleIcons();
  const liveByKey = useMemo(
    () => new Map(agentSessions.map((s) => [sessionRowKey(s.machine_id, s.session_id, ""), s])),
    [agentSessions],
  );
  const ordered = useMemo(() => orderFiledSessions(sessions), [sessions]);
  if (ordered.length === 0) return null;

  return (
    <div data-direction-filed-list={directionId} className={cx("flex flex-col gap-px", hasAbove && "mt-1 border-t border-line/70 pt-1")}>
      {ordered.map((s) => {
        const key = `${s.machine_id}/${s.session_id}`;
        const rowK = `d:${directionId}:f:${key}`;
        const live = liveByKey.get(sessionRowKey(s.machine_id, s.session_id, "")) ?? conversations.find((c) => c.session_id === s.session_id);
        const route = filedSessionRoute(s, live, conversations);
        const title = filedSessionTitle(s, live, t("direction-sessions.agent_fallback"));
        const standing = filedSessionStanding(s, live?.state);
        const word = standing.kind === "state" ? stateName(standing.state) : "";
        const tone = standing.kind === "state"
          ? standing.state === "needs_you"
            ? "text-status-needs-ink"
            : standing.state === "working"
              ? "text-orange"
              : "text-ink-3"
          : "text-ink-3";
        return (
          <a
            key={key}
            ref={reg(rowK)}
            href={href(route)}
            onClick={go(route)}
            onMouseEnter={() => hover(rowK)}
            data-direction-filed={key}
            aria-label={word ? `${title}, ${word}` : title}
            className="sidebar-row relative z-10 flex items-center gap-1.5 rounded-control pl-2 sidebar-direction-end text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-accent [@media(pointer:coarse)]:min-h-11"
          >
            <span className="relative inline-flex size-4.5 shrink-0 items-center justify-center">
              {rpgIcons ? (
                <>
                  <rpgIcons.RpgRoleIcon role={rpgIcons.sessionRpgRole(live)} size={16} />
                  {standing.dot !== "idle" && (
                    <span data-conversation-agent-status={standing.dot} className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-canvas p-px">
                      <StatusMark state={standing.dot} size="sm" label={false} />
                    </span>
                  )}
                </>
              ) : (
                <StatusMark state={standing.dot} size="sm" label={false} />
              )}
            </span>
            <span className="min-w-0 flex-1 truncate">{title}</span>
            {word && (
              <span className={cx("shrink-0 text-submeta font-medium whitespace-nowrap", tone)}>
                {word}
              </span>
            )}
          </a>
        );
      })}
    </div>
  );
});

export default function SidebarDirectionContents({
  node,
  mode,
  agentSessions,
  showDetailLink,
  isHiddenFiledSession,
  reg,
  hover,
  go,
}: {
  node: Direction;
  mode: "pinned" | "main" | "conversation";
  agentSessions: readonly Session[];
  showDetailLink: boolean;
  showDirectionDetails?: boolean;
  isHiddenFiledSession?: (filed: Pick<DirectionFiledSession, "machine_id" | "session_id" | "assistant">) => boolean;
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
  onNavigate?: () => void;
}) {
  const archivedRev = useArchivedRev();
  const visibleSessions = useMemo(() => {
    void archivedRev;
    const list = (node.sessions ?? []).filter((s) => !archivedNow(s.machine_id, s.session_id));
    return isHiddenFiledSession ? list.filter((s) => !isHiddenFiledSession(s)) : list;
  }, [archivedRev, node.sessions, isHiddenFiledSession]);

  const { todos, direct, unplacedFiled } = useMemo(() => {
    void archivedRev;
    const sessions = new Map(agentSessions.map((s) => [sessionRowKey(s.machine_id, s.session_id, ""), s]));
    const placed = new Set<string>();
    const rows: FlatTaskRow[] = [];
    for (const td of node.tasks ?? []) {
      const agents = flattenTreeAgents(directionAgentNodes(td.agents, sessions, placed, true), td.state === "needs_you");
      if (agents.length > 0) {
        rows.push(...agents);
      } else {
        // Tasks that have not created a sub-Agent yet (e.g. queued/planned/starting) remain visible as quiet non-todo
        // placeholder rows without a checkbox icon so the disclosure arrow never expands to an empty container.
        rows.push({ key: `pending:${td.id}`, session: null, task: td });
      }
    }
    const orderedFiled = orderFiledSessions(visibleSessions);
    const directNodes = mode === "pinned" ? [] : flattenTreeAgents(directionAgentNodes(orderedFiled, sessions, placed, true), false);
    const filedRemaining = mode === "pinned" && showDetailLink
      ? orderedFiled.filter((s) => !placed.has(sessionKey(s.machine_id, s.session_id)))
      : [];
    return { todos: rows, direct: directNodes, unplacedFiled: filedRemaining };
  }, [agentSessions, archivedRev, mode, node.tasks, showDetailLink, visibleSessions]);

  const alignDirectionEnd = mode === "pinned";
  const row = { keyPrefix: `d:${node.id}:`, reg, hover, go };
  const agentRows = useMemo(
    () => [
      ...todos.filter((td): td is Extract<FlatTaskRow, { session: Session }> => td.session !== null),
      ...direct,
    ],
    [direct, todos],
  );
  const queuedTasks = useMemo(
    () => todos.filter((td): td is Extract<FlatTaskRow, { session: null }> => td.session === null),
    [todos],
  );

  return (
    <>
      {agentRows.map(({ key, session, needsYou }) => (
        <ConversationAgentRow key={key} session={session} needsYou={needsYou} {...row} />
      ))}
      {queuedTasks.map(({ key, task }) => (
        <QueuedTaskPlaceholderRow key={key} task={task} alignDirectionEnd={alignDirectionEnd} />
      ))}
      {showDetailLink && (
        <SidebarDirectionFiled
          directionId={node.id}
          hasAbove={todos.length > 0}
          sessions={unplacedFiled}
          agentSessions={agentSessions}
          reg={reg}
          hover={hover}
          go={go}
        />
      )}
    </>
  );
}
