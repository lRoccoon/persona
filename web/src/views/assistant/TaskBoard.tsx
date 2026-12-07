// "All" on the assistant's trays, the dock and the "Today" card: the task board, a chunk of its own loaded when it opens
// (#4656), so neither it nor lib/task-board is part of the first screen.
import { useMemo, useState } from "react";
import { boardSections, type BoardSectionKey } from "../../lib/task-board";
import { visibleWaitingParent } from "../../lib/assistant-entries";
import { startFailure, useFeed, type FeedItem } from "../../lib/feed";
import { taskCardSlots, type TaskCardMetadata } from "../../lib/task-cards";
import { plainMarkdown } from "../../lib/plain-markdown";
import { getState, useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { dockAgents, isRemovable, isSupersededFailedStart, mostUrgentAgent, openAsk, todoSupervisorLabel, type Todo, type TodoStatus } from "../../lib/todos";
import { usageLimitLabel } from "../../lib/usage-limit";
import { sessionTitle } from "../../lib/format";
import { stateName } from "../../lib/state-labels";
import { openByView, openMergePRs, supersededFailedStartTargets, triage } from "../../lib/todo-triage";
import { supersededSummary } from "../../lib/todo-details";
import { t } from "../../i18n";
import { TaskWaitInfo } from "./TaskWaitInfo";
import { cx, Dialog, Menu } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { Icon } from "../../ui/icons";
import { answeredSessions } from "./answered-lookup";
import { Empty } from "./parts";
import { openAgent, openTask } from "../../lib/handoff";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import { place, progressOf, statusOf, TaskMark, taskAsk, taskInteraction, useTaskLookup } from "./Tasks";
import { removeTaskNow, taskStateLook } from "./TaskRows";
import { ROW_END_GROUP, ROW_END_HIDDEN, RowEndRemove, TaskRowFrame, TaskRowLine } from "./TaskRowFrame";

const NO_FEED: FeedItem[] = [];
const NO_CARDS: TaskCardMetadata[] = [];

const BOARD_TITLE: Record<BoardSectionKey, string> = {
  waiting: stateName("needs_you"),
  review: t("assistant-tasks.review_pending"),
  working: stateName("working"),
  queued: stateName("queued"),
  not_started: stateName("not_started"),
  parked: t("todos.section_parked"),
  unread: stateName("unread"),
  stopped: stateName("follow_up"),
  done: stateName("done"),
  cancelled: t("lib-todos.review_cancelled"),
  failed: stateName("failed"),
};

/** What a manual agent on the board is doing: machine · project · agent · its last words (iOS agentSubtitle). */
function agentLine(s: Session): string {
  const machine = getState().machines.find((m) => m.id === s.machine_id)?.name ?? s.machine_id;
  const folder = s.cwd ? (s.cwd.split("/").filter(Boolean).at(-1) ?? s.cwd) : undefined;
  const last = s.last_text?.trim() ? plainMarkdown(s.last_text.trim()) : undefined;
  return [machine, folder, s.agent, last].filter(Boolean).join(" · ");
}

/**
 * "All" on the dock and on the "Today" card (iOS TaskBoardSheet): this conversation's tasks, and the agents its dock shows,
 * by where they are. A row opens the task (or the agent) beside the conversation; one nothing of runs can be removed.
 */
// Mounted only while open (TodayCard / TaskDock render it conditionally), so the store subscriptions and the
// session lookup below don't run for every "Today" card in the history on each session update.
export function TaskBoard({ open, conversation, onClose }: { open: boolean; conversation: string; onClose: () => void }) {
  const manager = useShownManager();
  const todos = useStore((s) => s.todos);
  const sessions = useStore((s) => s.sessions);
  const main = useStore((s) => s.assistant?.main);
  const lookup = useTaskLookup();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => s.feeds[conversation] ?? NO_FEED);
  const cards = useFeed((s) => s.taskCards[conversation] ?? NO_CARDS);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const [menuFor, setMenuFor] = useState<{ todo: Todo; el: HTMLElement } | null>(null);
  const scopedTodos = useMemo(
    () => (open ? todos.filter((td) => sameManager(td.manager, manager)) : []),
    [open, todos, manager],
  );
  const todosById = useMemo(
    () => new Map(scopedTodos.map((td) => [td.id, td] as const)),
    [scopedTodos],
  );
  const supersededTargets = useMemo(
    () => (open ? supersededFailedStartTargets(scopedTodos, Date.now()) : new Map()),
    [open, scopedTodos],
  );
  const sections = useMemo(() => {
    if (!open) return [];
    const now = Date.now();
    const scopedSessions = Object.values(sessions).flat().filter((s) => sameManager(s.manager, manager));
    const scopedInteractions = interactions.filter((ix) => sameManager(ix.manager, manager));
    const scopedPlans = Object.fromEntries(Object.entries(plans).filter(([, plan]) => sameManager(plan.manager, manager)));
    const slots = taskCardSlots(conversation, cards, feed, scopedPlans, scopedTodos, main === conversation);
    const ids = new Set(slots.map((card) => card.todo_id));
    const openOf = openByView(scopedTodos);
    const carried = scopedTodos.filter((step) => visibleWaitingParent(step, ids, todosById, openOf));
    for (const step of carried) ids.add(step.id);
    const rows = scopedTodos.filter((td) => ids.has(td.id)).map((todo) => {
      const superseded = isSupersededFailedStart(todo) || supersededTargets.has(todo.id);
      return {
        todo,
        status: superseded ? ("done" as TodoStatus) : statusOf(todo, lookup, plans),
        parked: !superseded && triage(todo, lookup, now, 0, false).section === "parked",
      };
    });
    return boardSections(rows, dockAgents(answeredSessions(scopedSessions, scopedInteractions, answered), scopedTodos, conversation, main));
  }, [open, manager, scopedTodos, todosById, sessions, conversation, main, lookup, plans, feed, cards, interactions, answered, supersededTargets]);
  const subtitle = (todo: Todo, status: TodoStatus) => {
    const lead = mostUrgentAgent(todo, lookup)?.session;
    const where = place(todo, lead);
    const sup = supersededSummary(todo, {
      superseded: supersededTargets.has(todo.id),
      target: supersededTargets.get(todo.id),
      todosById,
    });
    const failure = !sup && status === "failed" ? startFailure(todo, plans) : undefined;
    const ask = status === "needs_you" ? taskAsk(taskInteraction(todo, interactions, lead)) : undefined;
    const limit = status === "usage_limit" ? (usageLimitLabel(lead) ?? t("lib-usage-limit.short")) : undefined;
    // what its result waits on from the user (#2056), before its agent's last step
    const verdict = openAsk(todo)?.verdict;
    const now = sup?.text ?? failure ?? ask ?? limit ?? todoSupervisorLabel(todo, status, lookup) ?? verdict ?? progressOf(lead)?.text;
    return [where, now].filter(Boolean).join(" · ");
  };
  return (
    <Dialog open={open} onClose={onClose} title={t("assistant-task-actions.board_title")} width={480}>
      {sections.length === 0 ? (
        <Empty icon="todo" title={t("assistant-task-actions.board_empty_title")}>
          {t("assistant-task-actions.board_empty_body")}
        </Empty>
      ) : (
        <div className="flex flex-col gap-4" data-testid="task-board">
          {sections.map((sec) => (
            <section key={sec.key} data-board-section={sec.key} aria-label={BOARD_TITLE[sec.key]}>
              <h3 className="mb-1 px-1 text-label font-medium text-ink-3">
                {t("assistant-task-actions.board_section", { title: BOARD_TITLE[sec.key], count: sec.rows.length + sec.agents.length })}
              </h3>
              <div className="divide-y divide-line overflow-hidden rounded-card bg-field">
                {sec.rows.map(({ todo, status }) => {
                  // the section says where the task is, but several states share a section (Needs you holds an
                  // interrupted one and a usage limit, Working a waiting one), so the row still says its own.
                  // Only where it differs (#24888, the owner's option B): a state column that repeats its own
                  // section heading is left blank, so the column marks the exceptions instead of every row.
                  const look = taskStateLook(todo, status, lookup);
                  const state = look.label === BOARD_TITLE[sec.key] ? undefined : look.label;
                  const parked = sec.key === "parked";
                  const line = todo.wait == null && !parked ? subtitle(todo, status) : undefined;
                  const removable = isRemovable(status);
                  return (
                  <div key={todo.id} data-board-row={todo.id} className="min-w-0">
                    <div className={ROW_END_GROUP}>
                      <div className="min-w-0 flex-1">
                        <TaskRowFrame
                          onClick={() => {
                            onClose();
                            openTask(todo.id);
                          }}
                          onContextMenu={(e) => {
                            if (!removable) return;
                            e.preventDefault();
                            setMenuFor({ todo, el: e.currentTarget });
                          }}
                          padClass={parked ? "pt-2.5 pb-1" : undefined}
                          markAttrs={{ "data-task-mark": parked ? "waiting" : status }}
                          mark={<TaskMark status={parked ? "waiting" : status} />}
                          title={todo.title}
                          titleTooltip={todo.title}
                          line={line ? <TaskRowLine title={line}>{line}</TaskRowLine> : undefined}
                          stateAttrs={{ "data-task-status": parked ? "waiting" : status }}
                          stateClass={look.tone}
                          state={state}
                          end={removable ? <Icon name="chevronRight" className={cx("text-ink-3", ROW_END_HIDDEN)} /> : undefined}
                        />
                      </div>
                      {/* removing the task shares the row's end column with its › (#24596), so the row ends in one thing */}
                      {removable && (
                        <RowEndRemove
                          data-board-remove={todo.id}
                          icon="trash"
                          label={t("assistant-task-actions.board_remove", { title: todo.title })}
                          onClick={() => removeTaskNow(todo)}
                        />
                      )}
                    </div>
                    {(todo.wait != null || parked) &&
                      <div className="px-3 pb-2.5"><TaskWaitInfo todo={todo} merges={todo.wait == null ? openMergePRs(todo, Date.now()) : undefined} /></div>}
                  </div>
                  );
                })}
                {sec.agents.map(({ session: s, state }) => {
                  const label = stateName(state === "needs_you" ? "needs_you" : "working");
                  return (
                  <TaskRowFrame
                    key={`${s.machine_id}/${s.session_id}`}
                    data-board-agent={`${s.machine_id}/${s.session_id}`}
                    onClick={() => {
                      onClose();
                      openAgent(s.machine_id, s.session_id);
                    }}
                    mark={<StatusMark state={state} />}
                    title={sessionTitle(s)}
                    titleTooltip={sessionTitle(s)}
                    line={
                      <div className="flex min-w-0 items-center gap-1 text-xs text-ink-2" title={agentLine(s)}>
                        <Icon name="agent" size={11} className="shrink-0" />
                        <span className="truncate">{agentLine(s)}</span>
                      </div>
                    }
                    stateClass={state === "needs_you" ? "text-status-needs-ink" : "text-ink-2"}
                    state={label === BOARD_TITLE[sec.key] ? undefined : label}
                  />
                  );
                })}
              </div>
            </section>
          ))}
        </div>
      )}
      {menuFor && (
        <Menu
          anchor={menuFor.el}
          onClose={() => setMenuFor(null)}
          items={[{ key: "remove", label: t("assistant-tasks.remove_ellipsis"), icon: "trash", danger: true, onSelect: () => removeTaskNow(menuFor.todo) }]}
        />
      )}
    </Dialog>
  );
}
