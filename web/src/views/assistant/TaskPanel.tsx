// A task's detail beside the assistant's conversation (docs/assistant/unified-entry.md "Task details"; iOS TaskDetailSheet): its
// agent's own chat — everything the Agents page does works here — and, with several agents, a switch between them. Opened
// while Agents open in the side panel (lib/agent-open.ts, #5424); loaded with the first one (SidePanel).

import { lazy, Suspense, useId, useState, useSyncExternalStore } from "react";
import { isRemovable, isSupersededFailedStart, mostUrgentAgent, openAsk, todoStatusLabel } from "../../lib/todos";
import { openTask, taskChatAgents } from "../../lib/handoff";
import { supersededSummary } from "../../lib/todo-details";
import { supersededFailedStartTargets } from "../../lib/todo-triage";
import { reviewReportLab, subscribeReviewReportLab } from "../../lib/labs";
import { decisionLaterKey } from "../../lib/assistant-entries";
import { statusWord } from "../../lib/todo-wait-reason";
import { TodoAskLine } from "../TodoAsk";
import { decisionDismissed, reportText, reviewState } from "../../lib/supervision";
import { VerificationReport } from "./VerificationReport";
import { openPanel, type TaskPanelAgent } from "../../lib/panel";
import { TaskWaitInfo } from "./TaskWaitInfo";
import { LatestReport } from "./Supervision";
import { taskSessionLookup, useStore } from "../../lib/store";
import { Button, IconButton, Loading, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { ChatView } from "../chat/ChatView";
import { PanelHeader } from "../../ui/PanelHeader";
import { place, useTodo } from "./Tasks";
import { NeedsYouBody, removeTaskNow, retryTaskNow, useRetrying, useTaskState } from "./TaskRows";
import { retryOnLauncherNow, useFailedStart } from "./FailedTaskRow";
import { stateOf } from "../../lib/format";
import { usageLimitLabel } from "../../lib/usage-limit";
import { href, navigate, type Route } from "../../lib/router";
import { t } from "../../i18n";
import { startInFlight, useFeed } from "../../lib/feed";
import { TaskWorkspaceLine } from "./TaskWorkspace";
import { todoWithDetail, useTodoDetail } from "../../features/todos/todo-reads";

// the question a failed start's tab stopped on, answered here (#10365): only for such a failure. After the imports: in
// development Vite turns `import { lazy }` into a const at its place, which a call above it would read too early.
const ShellQuestion = lazy(() => import("../ShellQuestionCard"));
const TaskPanelDetails = lazy(() => import("./TaskPanelDetails"));

/** ⋯'s "Open in new window": the page the panel shows, as its own tab (⌘-click on the link does the same). */
function openInWindow(to: Route): MenuItem {
  return { key: "open-window", label: t("assistant-taskpanel.open_in_new_window"), icon: "external", onSelect: () => void window.open(href(to), "_blank", "noopener") };
}

export function TaskPanel({ todoId, manager, agent, onClose }: { todoId: string; manager?: string; agent?: TaskPanelAgent; onClose: () => void }) {
  const listed = useTodo(todoId, manager);
  const detail = useTodoDetail(todoId, manager ?? listed?.manager);
  const todo = todoWithDetail(listed, detail);
  const st = useTaskState(todo);
  const sessions = useStore((s) => s.sessions);
  const todos = useStore((s) => s.todos);
  const retrying = useRetrying(todoId);
  const { task: failedTask, instead } = useFailedStart(todo);
  const [showDetails, setShowDetails] = useState(false);
  const [lastAgent, setLastAgent] = useState<TaskPanelAgent>();
  const compactReport = useSyncExternalStore(subscribeReviewReportLab, reviewReportLab, () => false);
  const detailsId = useId();
  const agents = todo ? taskChatAgents(todo) : [];
  const defaultAgent = useStore((s) => todo ? mostUrgentAgent({ ...todo, agents }, taskSessionLookup(s))?.agent : undefined);
  const plans = useFeed((s) => s.plans);
  const deferred = useFeed((s) => todo?.part_of ? s.later[decisionLaterKey(todo)] : undefined);
  const planned = Object.values(plans).flatMap((p) => p.tasks).find((t) => t.todo_id === todoId);
  const detailFeedback = listed?.notes === undefined && (detail.error != null || (listed && detail.data === null))
    ? <div role="alert" className="flex items-center gap-2 px-4 py-2 text-meta text-ink-2">
        {t("todos.detail_load_failed")}
        <Button size="sm" icon="retry" onClick={detail.retry}>{t("todos.retry")}</Button>
      </div>
    : null;
  if (!todo || !st) {
    return (
      <>
        <PanelHeader icon="todo" title={t("assistant-taskpanel.title")} onClose={onClose} />
        {detail.loading ? <div className="p-6"><Loading /></div> : detailFeedback ??
          <div className="p-6 text-[13px] text-ink-2">{t("assistant-taskpanel.gone")}</div>}
      </>
    );
  }
  if (reviewState(todo) === "user_check") {
    return <>
      <PanelHeader icon="todo" title={todo.title} subtitle={t("assistant-taskpanel.report")} actions={<PanelMore items={[
        { key: "todo-detail", label: t("chat-chatview.todo_label", { title: todo.title }), icon: "todo", onSelect: () => navigate({ name: "todos", id: todo.id, manager: todo.manager }) },
      ]} />} onClose={onClose} />
      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {detailFeedback}
        <VerificationReport allowDirectCompletion todo={todo} onOpenWorker={(mid, sid) => openPanel({ kind: "agent", mid, sid }, { push: true })} />
        <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} verification /></Suspense>
      </div>
    </>;
  }
  const lead = st.lead;
  const owner = todo.manager ?? manager;
  const linked = agent && todo.agents?.find((a) => a.machine_id === agent.mid && a.session_id === agent.sid);
  const awaitingLink = agent?.awaitingLink && !linked;
  // Rank workers when opening the task or replacing a departed worker. Live status updates can reorder them
  // while the reader is typing in the current conversation.
  const previous = lastAgent && agents.find((a) => a.machine_id === lastAgent.mid && a.session_id === lastAgent.sid);
  const chosen = awaitingLink ? undefined : (linked && agents.includes(linked) ? linked : previous ?? defaultAgent);
  if (chosen && (chosen.machine_id !== lastAgent?.mid || chosen.session_id !== lastAgent.sid)) {
    setLastAgent({ mid: chosen.machine_id, sid: chosen.session_id });
  }
  const target = awaitingLink ? agent : chosen && { mid: chosen.machine_id, sid: chosen.session_id };
  const starting = st.status === "not_started" && (todo.view?.reason === "starting" || !todo.view && startInFlight(todo, plans));
  // the header also stands for the agent shown: after ⌄ picks another, its machine and project, not the lead's
  const shown = target && (sessions[target.mid] ?? []).find((x) => x.session_id === target.sid);
  // The chat header prepends the usage-limit line of the agent it shows, so the status word is not said twice.
  const ask = openAsk(todo);
  const hasStepAction = todo.part_of && todo.view?.section === "needs_you" && ask && !deferred && !decisionDismissed(todo);
  const supersededTarget = todo.start_error ? supersededFailedStartTargets(todos, Date.now()).get(todo.id) : undefined;
  const supersededInfo = supersededSummary(todo, {
    superseded: Boolean(supersededTarget) || isSupersededFailedStart(todo),
    target: supersededTarget,
    todosById: new Map(todos.map((td) => [td.id, td])),
  });
  const effectiveStatus = supersededInfo ? "done" : st.status;
  const head = hasStepAction ? todoStatusLabel(todo, "needs_you") :
    effectiveStatus === "usage_limit" && usageLimitLabel(shown ?? lead) ? "" : starting ? t("assistant-tasks.status_starting") :
      st.supervisorLabel ?? (st.wait ? statusWord(effectiveStatus, st.wait) : todoStatusLabel(todo, effectiveStatus));
  const subtitle = [head, chosen ? place({ ...todo, agents: [chosen] }, shown ?? lead) : place(todo, shown ?? lead)].filter(Boolean).join(" · ");
  const page: Route | undefined = target && { name: "session", mid: target.mid, sid: target.sid };
  const taskItems: MenuItem[] = [
    openInWindow(page ?? { name: "todos", id: todo.id, manager: todo.manager }),
    ...(isRemovable(st.status) ? [{ key: "remove", label: t("assistant-taskpanel.remove_ellipsis"), icon: "trash" as const, danger: true, onSelect: () => removeTaskNow(todo) }] : []),
  ];
  // several agents: the ⌄ beside the title switches between them (iOS #3255)
  const switcher: MenuItem[] = agents.map((a) => {
    const s = (sessions[a.machine_id] ?? []).find((x) => x.session_id === a.session_id);
    const key = `${a.machine_id}/${a.session_id}`;
    return { key, label: s?.title || a.title || a.agent || a.session_id.slice(0, 8), state: s ? stateOf(s) : undefined, checked: chosen === a,
      onSelect: () => openPanel({ kind: "task", todo: todoId, ...(owner ? { manager: owner } : {}), agent: { mid: a.machine_id, sid: a.session_id } }, { replace: true }) };
  });
  // Steps opened from Needs you use the same complete, round-bound action as the tray.
  const stepAction = hasStepAction ? (
    <div className="border-b border-line bg-inset p-2.5">
      <NeedsYouBody item={{ kind: "task", key: todo.id, todo, status: st.status, asks: [], countsOpen: true }} nested />
    </div>
  ) : null;
  const waitInfo = todo.wait != null && <div className="border-b border-line px-4 py-2"><TaskWaitInfo todo={todo} /></div>;
  if (target) {
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <ChatView
          key={`${target.mid}/${target.sid}`}
          mid={target.mid}
          sid={target.sid}
          // the bubble before × opens the Agent shown (the one ⌄ picked) as its own page
          panel={{ kind: "task", onClose, page, title: todo.title, sub: subtitle, items: taskItems, beside: <>
            {switcher.length > 1 && <AgentSwitch agents={switcher} />}
            {head && <span data-task-panel-status className="ml-1.5 max-w-28 shrink-0 truncate text-label text-ink-3">{head}</span>}
            <Button size="sm" tone="quiet" className="touch-hit" expanded={showDetails} aria-controls={detailsId}
              onClick={() => setShowDetails((open) => !open)}>
              {t("assistant-taskpanel.details")}
            </Button>
          </> }}
          // what the task's result waits on from the user (#2056), and what its agent last reported, as it wrote it (#3181),
          // over its agent's chat
          banner={showDetails ? (
            <section id={detailsId} aria-label={t("assistant-taskpanel.details")} className="max-h-[50vh] shrink-0 overflow-y-auto overscroll-contain border-b border-line">
              {detailFeedback}
              {stepAction}
              <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} /></Suspense>
            </section>
          ) : detailFeedback || waitInfo || ask || reportText(todo.supervision) || planned?.workspace ? (
            <>
              {detailFeedback}
              {waitInfo}
              {planned?.workspace && <div className={compactReport ? "border-b border-line px-4 py-1.5" : "border-b border-line px-4 py-2"}><TaskWorkspaceLine task={planned} compact={compactReport} /></div>}
              {stepAction ?? (ask && <TodoAskLine todo={todo} className="border-b border-line bg-inset px-4 py-2.5" />)}
              <LatestReport todo={todo} banner />
            </>
          ) : undefined}
        />
      </div>
    );
  }
  const failure = supersededInfo ? undefined : (st.failure ?? todo.agents?.find((a) => a.start_error)?.start_error);
  return (
    <>
      <PanelHeader icon="todo" title={todo.title} subtitle={subtitle} actions={<PanelMore items={taskItems} />} onClose={onClose} />
      <div className="min-h-0 flex-1 overflow-y-auto">
        {detailFeedback}
        {planned?.workspace && <div className="border-b border-line px-4 py-2"><TaskWorkspaceLine task={planned} /></div>}
        {stepAction ?? (ask && <TodoAskLine todo={todo} className="border-b border-line bg-inset px-4 py-2.5" />)}
        {supersededInfo && (
          <div data-testid="task-panel-superseded" className="flex flex-col items-start gap-2 p-6 text-meta text-ink-2">
            <div>{supersededInfo.text}</div>
            {supersededInfo.todoId && (
              <Button size="sm" tone="secondary" testId="task-panel-superseded-open" onClick={() => openTask(supersededInfo.todoId!)}>
                {t("todos.open_covering_todo")}
              </Button>
            )}
          </div>
        )}
        {failure && (
          <div role="alert" className="flex flex-col items-start gap-3 p-6 text-[13px]">
            <div className="font-semibold text-red">{t("assistant-taskpanel.start_failed")}</div>
            <div className="text-ink-2 [overflow-wrap:anywhere]">{failure}</div>
            {st.status === "failed" && failedTask?.error_code === "shell_waiting" && <Suspense fallback={null}><ShellQuestion todo={todo} task={failedTask} className="w-full" /></Suspense>}
            <div className="flex flex-wrap gap-2">
              {/* its launcher can't start there: on the computer's other launcher first (#10365) */}
              {st.status === "failed" && instead && (
                <Button icon="retry" tone="accent" busy={retrying} disabled={retrying} onClick={() => retryOnLauncherNow(todo, instead)} testId="task-retry-launcher">
                  {t("assistant-task-actions.use_launcher_instead", { launcher: instead })}
                </Button>
              )}
              {st.status === "failed" && (
                <Button icon="retry" busy={retrying} disabled={retrying} onClick={() => retryTaskNow(todo)}>
                  {t("assistant-taskpanel.retry")}
                </Button>
              )}
              <Button icon="trash" onClick={() => removeTaskNow(todo)}>
                {t("assistant-taskpanel.remove")}
              </Button>
            </div>
          </div>
        )}
        <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} /></Suspense>
      </div>
    </>
  );
}

/** Beside the title of a task with several agents: ⌄ switches between them (iOS #3255). */
function AgentSwitch({ agents }: { agents: MenuItem[] }) {
  const pick = useMenu();
  return (
    <>
      <IconButton icon="chevron" label={t("assistant-taskpanel.switch_agent")} onClick={pick.open} active={Boolean(pick.anchor)} className="-ml-1.5 shrink-0" />
      {pick.anchor && <Menu anchor={pick.anchor} onClose={pick.close} items={agents} width={320} />}
    </>
  );
}

/** The panel header's ⋯ while no agent's chat (and so no chat header) is there yet. */
function PanelMore({ items }: { items: MenuItem[] }) {
  const more = useMenu();
  return (
    <>
      <IconButton icon="more" label={t("assistant-taskpanel.more")} onClick={more.open} active={Boolean(more.anchor)} />
      {more.anchor && <Menu anchor={more.anchor} onClose={more.close} align="right" items={items} />}
    </>
  );
}

/** An agent the main conversation's dock shows that no task stands for (#1113; iOS opens it in the task's sheet): its
 * own chat, whose header is the panel's (its state, title and machine; ⋯ opens it in a new window). */
export function AgentPanel({ mid, sid, onClose }: { mid: string; sid: string; onClose: () => void }) {
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <ChatView key={`${mid}/${sid}`} mid={mid} sid={sid} panel={{ kind: "agent", onClose, page: { name: "session", mid, sid }, items: [openInWindow({ name: "session", mid, sid })] }} />
    </div>
  );
}
