import { lazy, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties, type ReactNode } from "react";
import { TodoDirectionPicker } from "../../../components/TodoDirectionPicker";
import { TodoParentPicker } from "../../../components/TodoParentPicker";
import { t } from "../../../i18n";
import { api, credentialOwner, enc, errorText } from "../../../lib/api";
import { useFeed } from "../../../lib/feed";
import { retryKey, retryTask } from "../../../lib/feed-actions";
import { activityOf, ago, clock, shortPath, tabLabel } from "../../../lib/format";
import { openFromPage } from "../../../lib/handoff";
import { subscribeTodoDetailLayout, todoDetailLayout } from "../../../lib/labs";
import { lazyPage } from "../../../lib/lazy-page";
import { defaultManager, MANAGER_HEADER, sameManager } from "../../../lib/manager-choice";
import { plainMarkdown } from "../../../lib/plain-markdown";
import { composing } from "../../../lib/send-history";
import { useAgentSessions } from "../../../lib/sessions";
import { planTaskOf, retryLauncher, retryOnLauncher } from "../../../lib/start-retry";
import { getState, putTodo, refresh, refreshTodos, useStore } from "../../../lib/store";
import { reviewState } from "../../../lib/supervision";
import { timeMs } from "../../../lib/times";
import { classifyTodoDetailTemplate, resolveWorkGoalActions } from "../../../lib/todo-detail-template";
import { cancellationReason, formatAgentSource, supersededSummary } from "../../../lib/todo-details";
import type { EffectiveDirection } from "../../../lib/todo-effective-direction";
import { eligibleParentTargets, type ReorganizeDirectionOption, type TodoReorganizeRequest } from "../../../lib/todo-reorganize";
import { repoCountOf } from "../../../lib/todo-slim-row";
import { stepsWords } from "../../../lib/todo-steps";
import { boundThread, todoThreadsOn } from "../../../lib/todo-thread";
import { checksAsOpen, openMergePRs, triage, type SupersededTarget, type TriageSection } from "../../../lib/todo-triage";
import { todoLook, waitOf } from "../../../lib/todo-wait-reason";
import {
  isAutoDone,
  isCancelled,
  isOverdue,
  makeSessionLookup,
  responsibleOf,
  shownStatus,
  taskNow,
  todoAgentState,
  todoStatus,
  TODO_STATUS_INFO,
  todoSupervisorLabel,
  unlinkAgentFromTodo,
  unlinkSpaceFromTodo,
  unseeTodo,
  updateTodo,
  type MergeTrainTodoBadge,
  type Todo,
  type TodoAgent,
} from "../../../lib/todos";
import type { Interaction, Machine } from "../../../lib/types";
import { Button, cx, IconButton, Loading, Menu, toast, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { MenuItem } from "../../../ui/menu-model";
import { StatusMark } from "../../../ui/StatusMark";
import { TodoRepositoryBindings } from "../../../ui/TaskRepositoryBindingsEditor";
import { ReviewChecklist } from "../../../views/assistant/ReviewChecklist";
import { LatestReport } from "../../../views/assistant/Supervision";
import { TaskWaitInfo } from "../../../views/assistant/TaskWaitInfo";
import { VerificationReport } from "../../../views/assistant/VerificationReport";
import { PageBoundary } from "../../../views/PageBoundary";
import { TaskCompletionCheck } from "../../../views/TaskCompletionCheck";
import { TodoAskPanel } from "../../../views/TodoAsk";
import { prLink, TodoStageBar } from "../../../views/TodoStageBar";
import { useTodoField } from "../../../views/use-todo-field";
import { ExternalSourcesEntry } from "../../external-sources/ExternalSourcesEntry";
import { boardRowStatus } from "../board-row-status";
import { repoGatePRLook } from "../repo-gate";
import { addTodoExternalPRBlocker, cancelTodoBlocker } from "../todo-actions";
import { TodoCausalTraceSection } from "../TodoCausalTraceSection";

import { askText, ownerCard } from "../ask-text";
import { RAW_TODO_ID_RE, validateExternalPRUrl } from "./blocker-links";
import { ADD_CHIP_ORDER, DetailAddChip } from "./DetailAddChip";
import { DecisionsSection } from "./DecisionsSection";
import { HeldForBriefing } from "./HeldForBriefing";
import { TodoCategoryEditor } from "../categories/TodoCategoryEditor";
import type { TodoCategoryCatalog } from "../categories/useTodoCategorySettings";
import { TODO_DETAIL_BAR_ROW, TodoDetailActions } from "./TodoDetailActions";
import { TodoDetailAgentList } from "./TodoDetailAgentList";
import { TodoDetailNotes } from "./TodoDetailNotes";
import { DetailAuditDisclosure, ResponsibleSection, ThreadSection } from "./TodoDetailAudit";
import { TodoAddPRBlockerForm, TodoDetailFocusBanner } from "./TodoDetailFocusBanner";
import { TodoDetailHierarchy, useTodoDetailHierarchy } from "./TodoDetailHierarchy";
import { TodoImages } from "./TodoImages";
import { TodoPlanEditor } from "./TodoPlanEditor";
import { spaceLabel } from "../../../lib/space-name";

// A task's brief (#3822) comes with the first to-do that has one, not with the page.

const TaskBriefPanel = lazy(() => import("../../../views/assistant/TaskBrief").then((m) => ({ default: m.TaskBriefPanel })));
const WorkspaceNaming = lazyPage(() => import("../../../ui/WorkspaceNaming").then((m) => m.WorkspaceNaming));
const TaskBriefHistory = lazy(() => import("../../../views/assistant/TaskBrief").then((m) => ({ default: m.TaskBriefHistory })));
const TodoTimeline = lazy(() => import("../../../views/todos/TodoTimelineLazy").then((m) => ({ default: m.TodoTimeline })));
const TodoJourneyView = lazy(() => import("../journey/TodoJourneyView").then((m) => ({ default: m.TodoJourneyView })));
// the question a failed start's tab stopped on, answered on its page (#10365): only for such a failure
const ShellQuestion = lazy(() => import("../../../views/ShellQuestionCard"));
export function TodoDetail({
  todo,
  notesReady = true,
  detailLoading = false,
  detailFailed = false,
  onRetryDetail,
  categoryCatalog,
  categoryManager,
  owner,
  activeAgents,
  releasedAgents,
  lookup,
  machines,
  interactions,
  showReleased,
  onToggleReleased,
  open,
  onToggleDone,
  onToggleSubtaskDone,
  onOpenHandover,
  onOpenTodo,
  onDeleteClick,
  todosV2,
  section,
  allTodos = [],
  sectionOf,
  parentTodo,
  childTodos = [],
  effectiveDirection,
  resolveChildDirection,
  directions = [],
  onReorganizeDirection,
  onUnseen,
  mergeTrainBadge,
  supersededTarget,
}: {
  todo: Todo;
  notesReady?: boolean;
  detailLoading?: boolean;
  detailFailed?: boolean;
  onRetryDetail?: () => void;
  categoryCatalog?: TodoCategoryCatalog;
  categoryManager?: string;
  owner: string;
  activeAgents: TodoAgent[];
  releasedAgents: TodoAgent[];
  lookup: ReturnType<typeof makeSessionLookup>;
  machines: Machine[];
  interactions: Interaction[];
  showReleased: boolean;
  onToggleReleased: () => void;
  /** Whether it reads open, as its row's checkbox does (checksAsOpen): a failed start waiting on the owner is (#3713). */
  open: boolean;
  /** Closes it when `open`, reopens it otherwise: the row's checkbox. */
  onToggleDone: (open: boolean) => void;
  /** Inline completion toggle for a subtask row under todos_v2. */
  onToggleSubtaskDone?: (child: Todo, open: boolean) => void;
  onOpenHandover: () => void;
  onOpenTodo: (id: string) => void;
  onDeleteClick: () => void;
  todosV2?: boolean;
  section?: TriageSection;
  allTodos?: readonly Todo[];
  sectionOf?: ReadonlyMap<string, TriageSection>;
  parentTodo?: Todo;
  childTodos?: readonly Todo[];
  effectiveDirection?: EffectiveDirection;
  resolveChildDirection?: (todo: Todo) => EffectiveDirection | undefined;
  directions?: readonly ReorganizeDirectionOption[];
  onReorganizeDirection?: (req: TodoReorganizeRequest) => Promise<void>;
  onUnseen?: (id: string) => void;
  mergeTrainBadge?: MergeTrainTodoBadge;
  supersededTarget?: SupersededTarget;
}) {
  // the opt-in is this device's own (localStorage), so a render without one — a server render, a test's static
  // markup — sees the layout as it is for everyone who has not turned it on
  const detailLayout = useSyncExternalStore(subscribeTodoDetailLayout, todoDetailLayout, () => false);
  const fieldKey = JSON.stringify([owner, todo.manager, todo.id]);
  const saveField = async (field: "title" | "notes", value: string) => {
    const saved = await updateTodo(todo.id, { [field]: value }, todo.manager);
    const confirmed = saved[field] ?? "";
    if (field === "title" && owner === credentialOwner()) {
      const current = getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));
      if (current) putTodo({ ...current, title: confirmed, updated_at: timeMs(current.updated_at) > timeMs(saved.updated_at) ? current.updated_at : saved.updated_at });
    }
    return confirmed;
  };
  const title = useTodoField({
    key: `${fieldKey}:title`, remote: todo.title, owner, allowEmpty: false,
    write: (value) => saveField("title", value),
    onError: (error) => toast(t("todos.save_title_failed", { error: errorText(error) }), "error"),
  });
  const notes = useTodoField({
    key: `${fieldKey}:notes`, remote: todo.notes ?? "", owner, allowEmpty: true,
    write: (value) => saveField("notes", value),
    onError: (error) => toast(t("todos.save_notes_failed", { error: errorText(error) }), "error"),
  });
  const titleRef = useRef<HTMLTextAreaElement | null>(null);
  const notesRef = useRef<HTMLTextAreaElement | null>(null);
  useLayoutEffect(() => {
    const el = titleRef.current;
    if (!el || todosV2 !== true) return;
    el.style.height = "auto";
    if (el.scrollHeight > 0) el.style.height = `${el.scrollHeight}px`;
  }, [title.value, todosV2]);
  useLayoutEffect(() => {
    const el = notesRef.current;
    if (!el || todosV2 !== true || detailLayout) return;
    const minPx = 68;
    const maxPx = 268;
    el.style.height = "auto";
    const measured = el.scrollHeight;
    if (measured > 0) {
      el.style.height = `${Math.min(Math.max(measured, minPx), maxPx)}px`;
      el.style.overflowY = measured > maxPx ? "auto" : "hidden";
    }
  }, [notes.value, todosV2, detailLayout]);
  const [projectFor, setProjectFor] = useState<string>();
  const openProject = () => setProjectFor(fieldKey);
  const projectMenuItem: MenuItem = {
    key: "project", label: t("todos.project_label"), icon: "folder", onSelect: openProject,
  };
  const menu = useMenu();
  const allSessions = useAgentSessions();
  const spacesSupported = useStore((s) => s.spacesSupported);
  // Under todos_v2 (#17696), participated history starts collapsed as a secondary audit disclosure row.
  const [releasedOpenV2, setReleasedOpenV2] = useState(false);
  const releasedVisible = todosV2 === true ? releasedOpenV2 : showReleased;
  // Single-item direction and parent-goal pickers strictly gated behind todos_v2 (#15653, #16100).
  const [directionPickerOpen, setDirectionPickerOpen] = useState(false);
  const [parentPickerOpen, setParentPickerOpen] = useState(false);
  const [itemTypeBusy, setItemTypeBusy] = useState(false);
  const [unseeing, setUnseeing] = useState(false);
  const [somedayBusy, setSomedayBusy] = useState(false);
  // Manual external PR blocker add & active blocker cancel strictly gated behind todos_v2 (#16199).
  const [prBlockerOpen, setPrBlockerOpen] = useState(false);
  const [prBlockerUrl, setPrBlockerUrl] = useState("");
  const [prBlockerError, setPrBlockerError] = useState<string | null>(null);
  const [prBlockerBusy, setPrBlockerBusy] = useState(false);
  const [cancellingBlockerId, setCancellingBlockerId] = useState<string | null>(null);
  const [answeredAskKey, setAnsweredAskKey] = useState<string | null>(null);
  // The classic page's row of "+" chips (D-6): where its empty sections go, and the two it opens on a click.
  const [chipRow, setChipRow] = useState<HTMLDivElement | null>(null);
  const [topicOpen, setTopicOpen] = useState(false);
  const [namingOpen, setNamingOpen] = useState(false);
  const [agentsOpen, setAgentsOpen] = useState(false);
  const threadsOn = useStore((s) => todoThreadsOn(s.features));
  const currentAskKey = todo.ask?.asked_at ? `${todo.id}/${todo.ask.asked_at}` : null;
  const askAnswered = Boolean(currentAskKey && answeredAskKey === currentAskKey);

  useEffect(() => {
    setPrBlockerOpen(false);
    setPrBlockerUrl("");
    setPrBlockerError(null);
    setPrBlockerBusy(false);
    setCancellingBlockerId(null);
  }, [todo.id, todosV2]);

  const hierarchy = useTodoDetailHierarchy(todo, owner, todosV2);

  const hasActiveBlockers = Boolean(todo.active_blockers && todo.active_blockers.length > 0);
  const canAddPRBlocker = todosV2 === true && open;

  const toggleAddPRBlocker = () => {
    setPrBlockerOpen((prev) => !prev);
    setPrBlockerError(null);
  };

  const submitExternalPRBlocker = async () => {
    if (prBlockerBusy) return;
    const validUrl = validateExternalPRUrl(prBlockerUrl);
    if (!validUrl) {
      setPrBlockerError(t("todos.active_blocker_pr_url_invalid"));
      return;
    }
    setPrBlockerBusy(true);
    setPrBlockerError(null);
    try {
      await addTodoExternalPRBlocker(todo.id, validUrl);
      await refreshTodos();
      setPrBlockerOpen(false);
      setPrBlockerUrl("");
      toast(t("todos.active_blocker_added"), "ok");
    } catch (e) {
      setPrBlockerError(t("todos.active_blocker_add_failed", { error: errorText(e) }));
    } finally {
      setPrBlockerBusy(false);
    }
  };

  const handleCancelBlocker = async (blockerId: string) => {
    if (cancellingBlockerId) return;
    setCancellingBlockerId(blockerId);
    try {
      await cancelTodoBlocker(todo.id, blockerId);
      await refreshTodos();
      toast(t("todos.active_blocker_cancelled"), "ok");
    } catch (e) {
      toast(t("todos.active_blocker_cancel_failed", { error: errorText(e) }), "error");
    } finally {
      setCancellingBlockerId(null);
    }
  };
  const effectiveDirectionId = effectiveDirection?.id ?? (todo.direction_id?.trim() || undefined);
  const resolvedDirectionLabel = effectiveDirection?.label ?? effectiveDirectionId;
  const directionInherited = Boolean(effectiveDirection?.inherited);
  const canChangeDirection =
    todosV2 === true &&
    Boolean(onReorganizeDirection) &&
    (directions.length > 0 || Boolean(effectiveDirectionId));
  const showDirectionPicker = canChangeDirection && directionPickerOpen;
  const hasEligibleParentTarget = useMemo(
    () =>
      todosV2 === true &&
      eligibleParentTargets(allTodos, [todo.id]).some((td) => !td.done_at && !td.part_of?.trim()),
    [todosV2, allTodos, todo.id],
  );
  const canChangeParent =
    todosV2 === true &&
    Boolean(onReorganizeDirection) &&
    (hasEligibleParentTarget || Boolean(todo.part_of));
  const showParentPicker = canChangeParent && parentPickerOpen;
  const template = todosV2 === true ? classifyTodoDetailTemplate(todo) : undefined;
  const currentItemType = template === "work_goal" ? "task" : "personal";
  const canUnsee =
    todosV2 === true &&
    (Boolean(todo.seen_at) || (Boolean(todo.done_at) && (todo.audience === "autonomous" || isAutoDone(todo))));

  const switchItemType = async (nextType: "personal" | "task") => {
    if (itemTypeBusy || nextType === currentItemType) return;
    setItemTypeBusy(true);
    try {
      const updated = await updateTodo(todo.id, { item_type: nextType }, todo.manager);
      if (updated && owner === credentialOwner()) putTodo({ ...updated, manager: todo.manager });
      await refreshTodos();
      toast(
        t("todos.item_type_updated", {
          type: nextType === "task" ? t("todos.item_type_task") : t("todos.item_type_personal"),
        }),
        "ok",
      );
    } catch (e) {
      toast(t("todos.item_type_update_failed", { error: errorText(e) }), "error");
    } finally {
      setItemTypeBusy(false);
    }
  };

  const handleUnsee = async () => {
    if (unseeing) return;
    setUnseeing(true);
    try {
      const updated = await unseeTodo(todo.id, todo.manager);
      onUnseen?.(todo.id);
      const current = getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));
      if (current && owner === credentialOwner()) putTodo({ ...current, seen_at: updated?.seen_at ?? null });
      await refreshTodos();
      toast(t("todos.detail_marked_unread"), "ok");
    } catch (e) {
      toast(t("todos.action_failed", { error: errorText(e) }), "error");
    } finally {
      setUnseeing(false);
    }
  };

  const isSomeday = Boolean(todo.someday_until && Date.parse(todo.someday_until) > Date.now());
  const handleToggleSomeday = async (nextSomeday: boolean) => {
    if (somedayBusy) return;
    setSomedayBusy(true);
    try {
      const headers = todo.manager ? { [MANAGER_HEADER]: todo.manager } : undefined;
      const res = nextSomeday
        ? await api<{ todo?: Todo }>(`/todos/${enc(todo.id)}/someday`, { method: "PUT", headers, json: {} })
        : await api<{ todo?: Todo }>(`/todos/${enc(todo.id)}/someday`, { method: "DELETE", headers });
      const updated = res?.todo;
      if (updated && owner === credentialOwner()) putTodo({ ...updated, manager: todo.manager });
      await refreshTodos();
      toast(t(nextSomeday ? "todos.detail_someday_set" : "todos.detail_someday_cleared"), "ok");
    } catch (e) {
      toast(t("todos.action_failed", { error: errorText(e) }), "error");
    } finally {
      setSomedayBusy(false);
    }
  };
  const isPersonalV2 = todosV2 === true && template === "personal";
  const isWorkGoalV2 = todosV2 === true && template === "work_goal";
  const { openChildren, doneChildren } = useMemo(() => {
    const openList: Todo[] = [];
    const doneList: Todo[] = [];
    for (const child of childTodos) {
      if (checksAsOpen(child, sectionOf?.get(child.id))) openList.push(child);
      else doneList.push(child);
    }
    return { openChildren: openList, doneChildren: doneList };
  }, [childTodos, sectionOf]);
  const doneChildCount = doneChildren.length;
  const workGoalActions = useMemo(
    () => (isWorkGoalV2 ? resolveWorkGoalActions(todo, lookup, childTodos) : undefined),
    [isWorkGoalV2, todo, lookup, childTodos],
  );

  const hasLiveAgent = (mid: string, spaceName: string) => {
    return allSessions.some(
      (s) =>
        s.machine_id === mid &&
        (s.space_name || s.space_id) === spaceName &&
        activityOf(s) !== "offline" &&
        machines.some((m) => m.id === mid && m.online),
    );
  };

  const removeSpace = async (mid: string, space: string) => {
    try {
      await unlinkSpaceFromTodo(todo.id, mid, space);
      await refreshTodos();
      await refresh();
      toast(t("todos.space_removed"), "ok");
    } catch (e) {
      toast(t("todos.space_remove_failed", { error: errorText(e) }), "error");
    }
  };

  // "Remove" for an agent that did not start, "Unlink" for the others (iOS: the row's swipe; Android: its ×).
  const unlinkAgent = async (agent: TodoAgent) => {
    const failed = Boolean(agent.start_error);
    try {
      await unlinkAgentFromTodo(todo.id, agent.machine_id, agent.session_id);
      await refreshTodos();
      await refresh();
      toast(failed ? t("todos.failed_agent_removed") : t("todos.agent_unlinked"), "ok");
    } catch (e) {
      toast(failed ? t("todos.remove_failed", { error: errorText(e) }) : t("todos.unlink_failed", { error: errorText(e) }), "error");
    }
  };

  // A task whose agent never started, waiting on the owner (#3713, audit item 13): open, as its row reads, with why it
  // did not start; Retry for any a conversation handed out (POST …/retry: the hub finds the plan that binds it, one a
  // plan took over through todo_id has no plan id of its own, #8770, and says when there is none), and Hand to agent.
  // Its launcher could not start there: "Use … instead" on the computer's other launcher comes first (#10365). Its
  // tab's shell stopped on a question: the answers are offered here too, and the task then starts in that tab.
  const failedStart = open && Boolean(todo.start_error);
  const canRetry = failedStart && Boolean(todo.origin);
  const features = useStore((s) => s.features);
  const failedTask = useFeed((s) => (canRetry ? planTaskOf(todo, s.plans) : undefined));
  const instead = retryLauncher(failedTask, features);
  // the main chat's task card's Retry (lib/feed retryTask): one on its way at a time from either, and the to-do the hub
  // reopens shows at once; its agent starts in the background and the list says how the start goes
  const retrying = useFeed((s) => Boolean(s.busy[retryKey(todo.id)]));
  const retry = (launcher?: string) =>
    (launcher ? retryOnLauncher(todo, launcher) : retryTask(todo)).catch((e) => toast(t("todos.action_failed", { error: errorText(e) }), "error"));
  const allTodosById = useMemo(
    () => new Map(allTodos.map((td) => [td.id, td] as const)),
    [allTodos],
  );
  const supersededInfo = !failedStart
    ? supersededSummary(todo, {
      superseded: Boolean(supersededTarget),
      target: supersededTarget,
      todosById: allTodosById,
    })
    : null;
  const projectedStatus = supersededInfo ? "done" : boardRowStatus(todo, section);
  const status = projectedStatus ?? todoStatus(todo, lookup);
  // its state word and tone; a waiting one's say what it waits on, attention only on the owner (#11090)
  const waitRow = todosV2 && todo.primary_wait ? { ...todo, wait: todo.primary_wait } : todo;
  const look = todoLook(waitRow, status, waitOf(waitRow, status, lookup), projectedStatus, undefined, todosV2 ? repoGatePRLook : undefined);
  const statusLabel = todoSupervisorLabel(todo, status, lookup) ?? look.label;
  // its steps as the hub counts them (#11858), as its row says them
  const steps = stepsWords(todo, status);
  const responsible = responsibleOf(todo);
  // The to-do's own PR, parsed once here (the list row and the repository section's fallback share it).
  const legacyPR = prLink(todo.pr_url);
  const toneClass = {
    red: "bg-red-tint text-red",
    green: "bg-green-tint text-green",
    amber: status === "needs_you" ? "bg-field text-status-needs-ink" : "bg-orange-tint text-orange",
    idle: "bg-hover text-ink-2",
    off: "bg-hover text-ink-3",
    attention: "bg-field text-status-needs-ink",
  }[look.tone];

  const shown = projectedStatus ?? shownStatus(todo, status);
  // the classic page names its state under the title unless it is the plain "Not started", in its tone's color (D-6)
  const stateShown = !(shown === "not_started" && (steps?.label ?? statusLabel) === TODO_STATUS_INFO.not_started.label);
  const stateText = {
    red: "text-red",
    green: "text-green",
    amber: status === "needs_you" ? "text-status-needs-ink" : "text-orange",
    idle: "text-ink-2",
    off: "text-ink-3",
    attention: "text-status-needs-ink",
  }[look.tone];
  const dotState =
    shown === "needs_you" || shown === "interrupted"
      ? "needs_you"
      : shown === "usage_limit"
        ? "idle"
      : shown === "unread"
        ? "unread"
        : shown === "working" || shown === "waiting"
          ? "working"
          : shown === "follow_up"
            ? "idle"
            : "offline";

  const hasLinkedAgents = activeAgents.length > 0 || releasedAgents.length > 0;
  // Agents: on v1 a chip while none was ever linked (D-6): Hand to agent while it is open, else the section that says why not
  const agentsShown = todosV2 === true ? !isPersonalV2 || activeAgents.length > 0 : hasLinkedAgents || agentsOpen;
  const completeLabel = todo.kind === "concern" ? t("todos.report_concern_action") : t("todos.complete");
  const hasChildSummary = Boolean(todo.child_summary && todo.child_summary.total > 0);
  const hasOwnershipData =
    todosV2 === true &&
    (Boolean(effectiveDirectionId) ||
      Boolean(todo.part_of) ||
      childTodos.length > 0 ||
      hasChildSummary);
  const overviewItems: ReactNode[] = [];
  if (hasOwnershipData) {
    const dirLabel = effectiveDirectionId ? (resolvedDirectionLabel || effectiveDirectionId) : undefined;
    const parentTitle = parentTodo?.title || todo.parent_title;
    const parentNode = todo.part_of ? (
      parentTodo ? (
        <button
          key="parent"
          type="button"
          data-testid="todo-detail-parent-link"
          title={t("todos.detail_parent_label", { title: parentTodo.title })}
          onClick={() => onOpenTodo(parentTodo.id)}
          className="touch-hit inline-flex min-w-0 items-center gap-1 font-medium text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
        >
          <Icon name="layers" size={12} stroke={2} className="shrink-0" />
          <span className="truncate">
            {dirLabel ? parentTodo.title : t("todos.detail_parent_label", { title: parentTodo.title })}
          </span>
          <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0" />
        </button>
      ) : (
        <span key="parent" data-testid="todo-detail-parent-link" className="inline-flex min-w-0 items-center gap-1 truncate text-ink-3">
          <Icon name="layers" size={12} stroke={2} className="shrink-0" />
          <span className="truncate">
            {t("todos.detail_parent_label", {
              title: parentTitle || (RAW_TODO_ID_RE.test(todo.part_of) ? t("todos.active_blocker_linked_todo") : todo.part_of),
            })}
          </span>
        </span>
      )
    ) : null;
    if (dirLabel && parentNode) {
      overviewItems.push(
        <nav
          key="hierarchy-breadcrumb"
          aria-label={t("todos.detail_ownership_region")}
          className="inline-flex min-w-0 flex-wrap items-center gap-1.5"
        >
          <span
            data-testid="todo-detail-direction"
            data-direction-inherited={directionInherited ? "true" : "false"}
            title={directionInherited ? t("todos.detail_direction_inherited_hint", { name: dirLabel }) : dirLabel}
            className="inline-flex min-w-0 items-center gap-1 text-ink-2"
          >
            <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
            <span className="truncate">{dirLabel}</span>
          </span>
          <Icon name="chevronRight" size={11} stroke={2} className="shrink-0 text-ink-3" />
          {parentNode}
        </nav>,
      );
    } else if (dirLabel) {
      overviewItems.push(
        <span
          key="direction"
          data-testid="todo-detail-direction"
          data-direction-inherited={directionInherited ? "true" : "false"}
          title={directionInherited ? t("todos.detail_direction_inherited_hint", { name: dirLabel }) : dirLabel}
          className="inline-flex min-w-0 items-center gap-1 text-ink-2"
        >
          <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
          <span className="truncate">{dirLabel}</span>
        </span>,
      );
    } else if (parentNode) {
      overviewItems.push(parentNode);
    }
    if (todo.child_summary && todo.child_summary.total > 0) {
      overviewItems.push(
        <span key="child-summary" data-testid="todo-detail-child-summary" className="inline-flex shrink-0 items-center gap-1.5 tabular-nums">
          <span>{t("todos.detail_subtasks_section", { done: todo.child_summary.done, total: todo.child_summary.total })}</span>
          {todo.child_summary.working > 0 && (
            <span className="text-ink-3">{t("todos.child_summary_working", { count: todo.child_summary.working })}</span>
          )}
          {todo.child_summary.needs_you > 0 && (
            <span className="font-medium text-status-needs-ink">{t("todos.goal_blocked", { count: todo.child_summary.needs_you })}</span>
          )}
        </span>,
      );
    } else if (childTodos.length > 0) {
      overviewItems.push(
        <span key="subtasks" data-testid="todo-detail-summary-subtasks" className="shrink-0 whitespace-nowrap tabular-nums">
          {t("todos.detail_subtasks_section", { done: doneChildCount, total: childTodos.length })}
        </span>,
      );
    }
  }
  const v2MetaItems: ReactNode[] = [];
  if (todosV2 === true) {
    v2MetaItems.push(
      <span key="status" className={cx("inline-flex h-5.5 items-center gap-1.5 rounded-md px-2 text-label font-semibold", toneClass)}>
        <StatusMark state={dotState} size="sm" />
        <span data-testid="todo-detail-status">{steps?.label ?? statusLabel}</span>
      </span>,
    );
    if (!detailLayout && activeAgents.length > 0) {
      v2MetaItems.push(
        <span key="agents">{t("todos.agent_count", { count: activeAgents.length })}</span>,
      );
    }
    if (steps?.tail) {
      v2MetaItems.push(<span key="steps-tail" data-testid="todo-detail-steps-next">{steps.tail}</span>);
    }
    if (responsible) {
      v2MetaItems.push(
        <span
          key="responsible"
          data-testid="todo-detail-responsible"
          data-kind={responsible.kind}
          title={t("todos.responsible_label", { name: responsible.name })}
          className="inline-flex min-w-0 items-center gap-1 text-ink-2"
        >
          <Icon name={responsible.kind === "person" ? "person" : "terminal"} size={12} stroke={2} className="shrink-0 text-ink-3" />
          <span className="truncate">{responsible.name}</span>
        </span>,
      );
    }
    if (steps?.after) {
      v2MetaItems.push(<span key="steps-after" data-testid="todo-detail-steps">{steps.after}</span>);
    }
    if (!detailLayout) v2MetaItems.push(<span key="created">{t("todos.created_at", { time: clock(todo.created_at) })}</span>);
  }
  const hasFocusBanner =
    todosV2 === true &&
    Boolean(
      todo.repo_gate ||
        mergeTrainBadge ||
        hasActiveBlockers ||
        todo.wait != null ||
        (!todo.wait && !todo.repo_gate && triage(todo, lookup, Date.now()).section === "parked" && openMergePRs(todo, Date.now()).length > 0),
    );
  const prBlockerFormNode =
    canAddPRBlocker && prBlockerOpen ? (
      <TodoAddPRBlockerForm
        value={prBlockerUrl}
        error={prBlockerError}
        busy={prBlockerBusy}
        onChange={(next) => {
          setPrBlockerUrl(next);
          if (prBlockerError) setPrBlockerError(null);
        }}
        onSubmit={() => void submitExternalPRBlocker()}
        onCancel={() => {
          setPrBlockerOpen(false);
          setPrBlockerUrl("");
          setPrBlockerError(null);
        }}
      />
    ) : null;
  const hasPersonalRepoHistory = Boolean(
    legacyPR ||
      todo.pr_status ||
      (todo.other_prs && todo.other_prs.length > 0) ||
      repoCountOf(todo) > 0 ||
      todo.repo_gate,
  );
  const v2MenuItems: MenuItem[] = useMemo(() => {
    if (todosV2 !== true) return [];
    const items: MenuItem[] = [];
    if (isWorkGoalV2 && open && workGoalActions?.primaryAction === "open_agent") {
      items.push({
        key: "add-agent",
        label: t("todos.detail_add_agent"),
        icon: "plus",
        onSelect: onOpenHandover,
      });
    }
    if (open) {
      items.push({
        key: isSomeday ? "clear-someday" : "set-someday",
        label: t(isSomeday ? "todos.detail_remove_someday" : "todos.detail_set_someday"),
        icon: isSomeday ? "undo" : "clock",
        disabled: somedayBusy,
        onSelect: () => void handleToggleSomeday(!isSomeday),
      });
    }
    if (canUnsee) {
      items.push({
        key: "unsee",
        label: t("todos.detail_mark_unread"),
        icon: "undo",
        disabled: unseeing,
        onSelect: () => void handleUnsee(),
      });
    }
    let addedOrgGroup = false;
    if (canChangeDirection) {
      items.push({
        key: "change-direction",
        label: t("todos.detail_change_direction"),
        icon: "target",
        divider: items.length > 0,
        onSelect: () => {
          setDirectionPickerOpen((v) => !v);
          setParentPickerOpen(false);
        },
      });
      addedOrgGroup = true;
    }
    if (canChangeParent) {
      items.push({
        key: "change-parent",
        label: t("todos.detail_change_parent"),
        icon: "layers",
        divider: !addedOrgGroup && items.length > 0,
        onSelect: () => {
          setParentPickerOpen((v) => !v);
          setDirectionPickerOpen(false);
        },
      });
      addedOrgGroup = true;
    }
    if (canAddPRBlocker) {
      items.push({
        key: "wait-pr",
        label: t("todos.active_blocker_add_pr"),
        icon: "pullRequest",
        divider: !addedOrgGroup && items.length > 0,
        onSelect: () => {
          setPrBlockerOpen(true);
          setPrBlockerError(null);
        },
      });
    }
    items.push({
      key: "delete",
      label: t("todos.delete_menu"),
      icon: "trash",
      danger: true,
      divider: items.length > 0,
      onSelect: onDeleteClick,
    });
    return items;
  }, [
    todosV2,
    isWorkGoalV2,
    open,
    workGoalActions?.primaryAction,
    isSomeday,
    somedayBusy,
    canUnsee,
    unseeing,
    canChangeDirection,
    canChangeParent,
    canAddPRBlocker,
    onOpenHandover,
    onDeleteClick,
  ]);
  const notesBlock = (
    <div className={todosV2 === true ? "mt-3" : "mt-4"} data-testid={todosV2 === true ? "todo-detail-notes" : undefined}>
      <div className="relative rounded-control bg-inset p-3.5 shadow-hairline transition-shadow focus-within:ring-2 focus-within:ring-accent/40">
        <textarea
          ref={todosV2 === true ? notesRef : undefined}
          rows={3}
          value={notesReady ? notes.value : todo.notes_preview ?? ""}
          disabled={!notesReady}
          aria-label={t("todos.notes_label")}
          aria-busy={notes.saving || (!notesReady && detailLoading)}
          data-testid={todosV2 === true ? "todo-detail-notes-input" : undefined}
          onChange={(e) => notes.edit(e.target.value)}
          onBlur={notes.save}
          placeholder={t("todos.notes_placeholder")}
          className="w-full resize-none bg-transparent text-[13.5px] leading-[1.65] text-ink outline-none placeholder:text-ink-3"
        />
        {todosV2 === true && (notes.saving || notes.saved) && (
          <div
            data-testid="todo-notes-status"
            aria-live="polite"
            className="mt-1 flex justify-end text-submeta text-ink-3"
          >
            {notes.saving ? t("todos.notes_saving") : t("todos.notes_saved")}
          </div>
        )}
      </div>
      {detailFailed && <div role="alert" className="flex items-center gap-2 text-meta text-ink-2">
        {t("todos.detail_load_failed")}
        <Button size="sm" icon="retry" onClick={onRetryDetail}>{t("todos.retry")}</Button>
      </div>}
    </div>
  );
  const hasAuditGroupV2 =
    todosV2 === true &&
    (isWorkGoalV2 || releasedAgents.length > 0 || Boolean(responsible) || Boolean(boundThread(todo)));

  const detailBody = (
    <>
      {todosV2 === true && showParentPicker && onReorganizeDirection && (
        <TodoParentPicker
          key={`${todo.id}:${todo.part_of ?? ""}`}
          todoId={todo.id}
          currentParentId={todo.part_of}
          currentParentTitle={parentTodo?.title || todo.parent_title}
          todos={allTodos}
          onApply={onReorganizeDirection}
          onClose={() => setParentPickerOpen(false)}
        />
      )}
      {todosV2 === true && showDirectionPicker && onReorganizeDirection && (
        <TodoDirectionPicker
          key={`${todo.id}:${effectiveDirectionId ?? ""}:${directionInherited ? "1" : "0"}`}
          todoId={todo.id}
          currentDirectionId={effectiveDirectionId}
          currentDirectionLabel={resolvedDirectionLabel}
          currentDirectionInherited={directionInherited}
          childCount={childTodos.length}
          directions={directions}
          onApply={onReorganizeDirection}
          onClose={() => setDirectionPickerOpen(false)}
        />
      )}

      {/* Title Row: auto-grow multiline textarea under todos_v2; single-line input + ⋯ menu on v1 */}
      {todosV2 === true ? (
        <div className="flex items-start gap-2">
          <textarea
            ref={titleRef}
            rows={1}
            value={title.value}
            aria-label={t("todos.title_label")}
            aria-busy={title.saving}
            data-testid="todo-detail-title"
            onChange={(e) => title.edit(e.target.value.replace(/\r?\n/g, " "))}
            onBlur={title.save}
            onKeyDown={(e) => {
              if (composing(e.nativeEvent)) return;
              if (e.key === "Enter") {
                e.preventDefault();
                e.currentTarget.blur();
              } else if (e.key === "Escape") {
                e.preventDefault();
                title.revert();
                e.currentTarget.blur();
              }
            }}
            placeholder={t("todos.title_placeholder")}
            className="min-w-0 flex-1 resize-none overflow-hidden bg-transparent text-[22px] leading-snug font-bold text-ink outline-none transition-colors focus:border-b focus:border-accent"
          />
          {(title.saving || title.saved) && (
            <span
              data-testid="todo-title-status"
              aria-live="polite"
              className="mt-2 shrink-0 text-submeta whitespace-nowrap text-ink-3"
            >
              {title.saving ? t("todos.notes_saving") : t("todos.notes_saved")}
            </span>
          )}
        </div>
      ) : (
        // the classic page's title (D-6): its completion ring as the list row's, then the title with when it was made
        // under it, the state only when it is not the plain "Not started"
        <div className="flex items-start gap-3">
          <button
            type="button"
            data-testid="todo-detail-done"
            aria-label={open ? completeLabel : t("todos.reopen_todo")}
            title={open ? (todo.kind === "concern" ? completeLabel : t("todos.mark_done_tip")) : t("todos.reopen_todo")}
            onClick={() => onToggleDone(open)}
            className={cx(
              "touch-hit mt-1 flex size-5 shrink-0 items-center justify-center rounded-full border-2 transition-colors focus-visible:outline-2 focus-visible:outline-accent",
              !open
                ? "border-accent-ink bg-accent-ink text-surface"
                : isOverdue(todo)
                  ? "border-red text-transparent hover:text-red"
                  : "border-line-strong text-transparent hover:border-accent-ink hover:text-accent-ink",
            )}
          >
            <Icon name="check" size={12} stroke={2.6} />
          </button>
          <div className="min-w-0 flex-1">
            <input
              type="text"
              value={title.value}
              aria-label={t("todos.title_label")}
              aria-busy={title.saving}
              onChange={(e) => title.edit(e.target.value)}
              onBlur={title.save}
              onKeyDown={(e) => {
                if (composing(e.nativeEvent)) return;
                if (e.key === "Enter") {
                  e.currentTarget.blur();
                }
              }}
              placeholder={t("todos.title_placeholder")}
              className="w-full bg-transparent text-[22px] font-bold text-ink outline-none transition-colors focus:border-b focus:border-accent"
            />
            <div className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-1 text-label text-ink-3" data-testid="todo-detail-meta">
              {stateShown && (
                <>
                  <span className={cx("inline-flex items-center gap-1.5 font-medium", stateText)}>
                    <StatusMark state={dotState} size="sm" />
                    <span data-testid="todo-detail-status">{steps?.label ?? statusLabel}</span>
                  </span>
                  {steps?.tail && (
                    <>
                      <span aria-hidden>·</span>
                      <span data-testid="todo-detail-steps-next">{steps.tail}</span>
                    </>
                  )}
                  {steps?.after && (
                    <>
                      <span aria-hidden>·</span>
                      <span data-testid="todo-detail-steps">{steps.after}</span>
                    </>
                  )}
                  <span aria-hidden>·</span>
                </>
              )}
              {!detailLayout && <span>{t("todos.created_at", { time: clock(todo.created_at) })}</span>}
            </div>
          </div>
          <IconButton icon="more" label={t("todos.more_options")} onClick={menu.open} active={Boolean(menu.anchor)} />
          {menu.anchor && (
            <Menu
              anchor={menu.anchor}
              onClose={menu.close}
              align="right"
              items={[
                ...(detailLayout ? [projectMenuItem] : []),
                {
                  key: "delete",
                  label: t("todos.delete_menu"),
                  icon: "x" as const,
                  danger: true,
                  onSelect: onDeleteClick,
                },
              ]}
            />
          )}
        </div>
      )}

      {detailLayout && (
        <TodoPlanEditor
          key={`${fieldKey}:plan`}
          todo={todo}
          todosV2={todosV2}
          owner={owner}
          propertyStrip={{ projectOpen: projectFor === fieldKey, closeProject: () => setProjectFor(undefined) }}
        />
      )}

      {/* Meta Line (the classic page's is under its title) */}
      {todosV2 === true && (
        <div className="mt-2.5 flex flex-wrap items-center gap-2 text-meta text-ink-2" data-testid="todo-detail-meta">
          {v2MetaItems.flatMap((node, index) =>
            index === 0 ? [node] : [<span key={`meta-sep-${index}`} className="text-ink-3" aria-hidden>·</span>, node],
          )}
          <span className="text-ink-3" aria-hidden>·</span>
          <div
            role="radiogroup"
            aria-label={t("todos.detail_item_type_label")}
            data-testid="todo-detail-item-type"
            className="inline-flex h-6 shrink-0 items-center gap-0.5 rounded-control bg-inset p-0.5 shadow-hairline"
          >
            {(["personal", "task"] as const).map((nextType, idx, arr) => {
              const active = currentItemType === nextType;
              return (
                <button
                  key={nextType}
                  type="button"
                  role="radio"
                  tabIndex={active ? 0 : -1}
                  aria-checked={active}
                  data-item-type={nextType}
                  disabled={itemTypeBusy}
                  onClick={() => void switchItemType(nextType)}
                  onKeyDown={(e) => {
                    const key = e.key;
                    const nextIdx =
                      key === "ArrowRight" || key === "ArrowDown"
                        ? (idx + 1) % arr.length
                        : key === "ArrowLeft" || key === "ArrowUp"
                          ? (idx - 1 + arr.length) % arr.length
                          : key === "Home"
                            ? 0
                            : key === "End"
                              ? arr.length - 1
                              : -1;
                    if (nextIdx < 0) return;
                    e.preventDefault();
                    void switchItemType(arr[nextIdx]);
                    e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[nextIdx]?.focus();
                  }}
                  className={cx(
                    "touch-hit h-5 rounded-chip px-2 text-submeta whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50",
                    active ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-3 hover:text-ink-2",
                  )}
                >
                  {nextType === "task" ? t("todos.item_type_task") : t("todos.item_type_personal")}
                </button>
              );
            })}
          </div>
          {isWorkGoalV2 && canAddPRBlocker && !hasFocusBanner && (
            <Button
              tone="quiet"
              size="sm"
              icon="plus"
              expanded={prBlockerOpen}
              testId="todo-add-pr-blocker-btn"
              onClick={toggleAddPRBlocker}
              className="h-6 shrink-0 border border-line bg-surface px-2 text-label whitespace-nowrap text-ink-2 hover:bg-hover"
            >
              {t("todos.active_blocker_add_pr")}
            </Button>
          )}
        </div>
      )}
      {isCancelled(todo) && cancellationReason(todo) && (
        <p className="mt-2 text-xs leading-[1.6] text-ink-3" data-testid="todo-detail-cancelled-reason">
          {t("todos.cancelled_reason", { reason: cancellationReason(todo) })}
        </p>
      )}
      {categoryCatalog && <TodoCategoryEditor todo={todo} owner={owner} catalog={categoryCatalog} shownManager={categoryManager} />}
      {failedStart && (
        <p className="mt-2 text-meta leading-[1.6] text-red" data-testid="todo-detail-start-failed">
          {t("todos.start_failed", { error: todo.start_error ?? "" })}
        </p>
      )}
      {!failedStart && supersededInfo && (
        <p className="mt-2 flex flex-wrap items-center gap-2 text-meta leading-[1.6] text-ink-3" data-testid="todo-detail-superseded">
          <span>{supersededInfo.text}</span>
          {supersededInfo.todoId && (
            <button
              type="button"
              data-testid="todo-detail-superseded-open"
              onClick={() => onOpenTodo(supersededInfo.todoId!)}
              className="whitespace-nowrap font-medium text-ink underline underline-offset-2 hover:opacity-80"
            >
              {t("todos.open_covering_todo")}
            </button>
          )}
        </p>
      )}
      {failedTask?.error_code === "shell_waiting" && <Suspense fallback={null}><ShellQuestion todo={todo} task={failedTask} className="mt-3" /></Suspense>}
      {isAutoDone(todo) && (
        <p className="mt-2 text-[12.5px] leading-[1.6] text-ink-3">
          {todo.done_reason ? t("todos.auto_done_reason", { reason: todo.done_reason }) : t("todos.auto_done")}
        </p>
      )}

      {/* What it waits on from the user and how to answer it (#2056) */}
      {reviewState(todo) === "user_check" ? (
        todosV2 === true ? <div data-testid="todo-verification" tabIndex={-1}><VerificationReport todo={todo} lookup={lookup} /></div> : <VerificationReport todo={todo} lookup={lookup} />
      ) : (
        <TodoAskPanel
          todo={todo}
          todosV2={todosV2}
          hideBriefingMark
          onAnswered={(askedAt) => setAnsweredAskKey(`${todo.id}/${askedAt}`)}
        />
      )}
      {!askAnswered && <HeldForBriefing todo={todo} />}

      {/* Single progressive focus banner unifying wait, active blockers, repo gate, and merge train under todos_v2 (#17696, #17938, #18345) */}
      {todosV2 === true && (
        <TodoDetailFocusBanner
          todo={todo}
          lookup={lookup}
          allTodosById={allTodosById}
          onOpenTodo={onOpenTodo}
          mergeTrainBadge={mergeTrainBadge}
          canAddPR={open}
          addingPROpen={prBlockerOpen}
          onToggleAddPR={toggleAddPRBlocker}
          prBlockerForm={prBlockerFormNode}
          cancellingBlockerId={cancellingBlockerId}
          onCancelBlocker={(blockerId) => void handleCancelBlocker(blockerId)}
        />
      )}
      {!hasFocusBanner && prBlockerFormNode}

      {detailLayout && activeAgents.length > 0 && (
        <TodoDetailAgentList
          key={`${fieldKey}:agents`}
          agents={activeAgents}
          lookup={lookup}
          interactions={interactions}
          onUnlink={(agent) => void unlinkAgent(agent)}
        />
      )}

      {detailLayout && (
        <TodoDetailNotes
          key={`${fieldKey}:notes`}
          notes={notes}
          label={t(classifyTodoDetailTemplate(todo) === "work_goal" ? "todos.detail_instructions" : "todos.detail_notes")}
          preview={todo.notes_preview ?? ""}
          ready={notesReady}
          loading={detailLoading}
          failed={detailFailed}
          onRetry={onRetryDetail}
        />
      )}

      {/* The stable detail places the journey before notes; the trial gives instructions the first reading position. */}
      {(todosV2 === true || detailLayout) && (
        <Suspense fallback={null}>
          <TodoJourneyView
            key={`${fieldKey}:journey`}
            todoId={todo.id}
            manager={todo.manager}
            updatedAt={todo.updated_at}
            personal={detailLayout ? classifyTodoDetailTemplate(todo) === "personal" : isPersonalV2}
            compact={detailLayout}
            hasAgentList={detailLayout && activeAgents.length > 0}
          />
        </Suspense>
      )}

      {!detailLayout && todosV2 === true && notesBlock}
      {!detailLayout && <TodoPlanEditor todo={todo} todosV2={todosV2} owner={owner} />}
      {/* The brief its work is held to (#3822): who asked and in what words above the criteria; the scope changes
          and who worked on it under them. */}
      {todo.brief?.id && (
        <Suspense fallback={null}>
          <TaskBriefPanel todo={todo} />
        </Suspense>
      )}
      {todosV2 !== true && todo.wait != null && <div className="mt-2 select-text"><TaskWaitInfo todo={todo} expanded /></div>}
      {reviewState(todo) !== "user_check" && (
        <ReviewChecklist todo={todo} lookup={lookup} compact={todosV2 === true} hideWaitInfo={todosV2 === true} wrapHeader={detailLayout} />
      )}
      {todo.brief?.id && (
        <Suspense fallback={null}>
          <TaskBriefHistory todo={todo} onOpenTodo={onOpenTodo} />
        </Suspense>
      )}
      <LatestReport todo={todo} />
      {/* Local boundary so the timeline's on-demand chunk never suspends the route-level page fallback while the
          detail is already open. */}
      <Suspense fallback={null}>
        <TodoTimeline todoId={todo.id} manager={todo.manager} updatedAt={todo.updated_at} />
      </Suspense>

      {/* Code task stages from the hub. Its PR link is not drawn again here: the repository links below are the one
          place a task's issues and PRs are shown (legacy ones included). */}
      <TodoStageBar stage={todo.stage} stageKind={todo.stage_kind} done={todo.stage_done} className="mt-4" />

      {todo.origin && (todosV2 === true ? (hasLinkedAgents && <TaskCompletionCheck todo={todo} compact />) : <TaskCompletionCheck todo={todo} />)}

      {/* Notes / Description (legacy placement preserved when todos_v2 is off) */}
      {!detailLayout && todosV2 !== true && notesBlock}

      <TodoImages todo={todo} owner={owner} />

      {/* The classic page's empty sections: one row of "+" chips, each section drawing its own here (D-6) */}
      {todosV2 !== true && <div ref={setChipRow} data-testid="todo-detail-add-chips" className="mt-4 flex flex-wrap gap-1.5 empty:hidden" />}

      {/* External sources & Repository bindings: a "+" chip each while empty on v1, compact-when-empty on v2 work goals,
          hidden unless non-empty on v2 personal */}
      <ExternalSourcesEntry
        manager={todo.manager ?? defaultManager()}
        kind="todo"
        id={todo.id}
        title={todo.title}
        compactEmpty={isWorkGoalV2}
        hideWhenEmpty={isPersonalV2 && !hasPersonalRepoHistory}
        emptyAs={todosV2 !== true ? (add) => (
          <DetailAddChip row={chipRow} order={ADD_CHIP_ORDER.source} label={t("todos.detail_add_source")} hint={t("external-sources.add_binding")} onClick={add} testId="todo-add-chip-source" />
        ) : undefined}
      >
        <TodoRepositoryBindings
          key={`${owner}:${todo.manager ?? defaultManager()}:${todo.id}`}
          manager={todo.manager ?? defaultManager()}
          owner={owner}
          todoId={todo.id}
          prStatus={todo.pr_status}
          otherPRs={todo.other_prs}
          legacyPRs={legacyPR ? [legacyPR] : []}
          version={todo.updated_at}
          todosV2={todosV2}
          repoGate={todosV2 ? todo.repo_gate : undefined}
          hideRepoGateBanner={todosV2 === true}
          compactEmpty={isWorkGoalV2}
          hideWhenEmpty={isPersonalV2 && !hasPersonalRepoHistory}
          emptyAs={todosV2 !== true ? (add) => (
            <DetailAddChip row={chipRow} order={ADD_CHIP_ORDER.repo} label={t("todos.detail_add_repo")} hint={t("task-repositories.agent_hint")} onClick={add} testId="todo-add-chip-repo" />
          ) : undefined}
        />
      </ExternalSourcesEntry>
      <TodoDetailHierarchy
        todo={todo}
        state={hierarchy}
        lookup={lookup}
        open={open}
        todosV2={todosV2}
        isWorkGoalV2={isWorkGoalV2}
        effectiveDirectionId={effectiveDirectionId}
        allTodos={allTodos}
        allTodosById={allTodosById}
        openChildren={openChildren}
        doneChildren={doneChildren}
        childCount={childTodos.length}
        resolveChildDirection={resolveChildDirection}
        onToggleSubtaskDone={onToggleSubtaskDone}
        onOpenTodo={onOpenTodo}
      />
      {/* Workspace naming, an advanced setting: its chip loads and opens it */}
      {todosV2 !== true && (namingOpen ? (
        <PageBoundary page="workspace-naming">
          <Suspense fallback={<Loading />}>
            <WorkspaceNaming manager={todo.manager ?? defaultManager()} owner={owner} todoId={todo.id} defaultOpen />
          </Suspense>
        </PageBoundary>
      ) : (
        <DetailAddChip row={chipRow} order={ADD_CHIP_ORDER.naming} label={t("workspace-naming.title")} hint={t("workspace-naming.scope")} onClick={() => setNamingOpen(true)} testId="todo-add-chip-naming" />
      ))}

      {todosV2 !== true && (
        <>
          <ResponsibleSection todo={todo} machines={machines} />

          {/* A topic is bound from a chat (/todo), not here: unbound, its chip opens the section that says how */}
          {boundThread(todo) || topicOpen || !threadsOn ? (
            <ThreadSection todo={todo} />
          ) : (
            <DetailAddChip row={chipRow} order={ADD_CHIP_ORDER.topic} label={t("todos.thread_section")} hint={t("todos.thread_empty")} onClick={() => setTopicOpen(true)} testId="todo-add-chip-topic" />
          )}

          <DecisionsSection
            todo={todo}
            lookup={lookup}
            emptyAs={(add) => (
              <DetailAddChip row={chipRow} order={ADD_CHIP_ORDER.decision} label={t("todos.detail_add_decision")} hint={t("todos.decisions_empty")} onClick={add} testId="todo-add-chip-decision" />
            )}
          />
        </>
      )}

      {/* Spaces Section */}
      {spacesSupported !== false && todo.spaces && todo.spaces.length > 0 && (
        <div className="mt-6">
          <div className="mb-2 text-[11.5px] font-medium tracking-[0.04em] text-ink-3 uppercase">
            {t("todos.spaces_section", { count: todo.spaces.length })}
          </div>
          <div className="flex flex-col gap-2">
            {todo.spaces.map((sp) => {
              const mName = machines.find((m) => m.id === sp.machine_id)?.name || sp.machine_id;
              const live = hasLiveAgent(sp.machine_id, sp.space);
              return (
                <div
                  key={`${sp.machine_id}/${sp.space}`}
                  className="flex items-center justify-between gap-3 rounded-control border border-line bg-canvas p-3"
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="truncate text-[13px] font-semibold text-ink">
                      {sp.space} · {mName}
                    </span>
                    {!live && (
                      <span className="shrink-0 rounded bg-hover px-1.5 py-0.5 text-[10.5px] text-ink-3">
                        {t("todos.space_no_agent")}
                      </span>
                    )}
                  </div>
                  <Button
                    tone="quiet"
                    className="shrink-0 text-ink-3 hover:bg-red-tint/50 hover:text-red whitespace-nowrap px-2 py-1 text-[12px]"
                    onClick={() => void removeSpace(sp.machine_id, sp.space)}
                  >
                    {t("todos.space_remove")}
                  </Button>
                </div>
              );
            })}
          </div>
        </div>
      )}

      {!detailLayout && todosV2 !== true && !agentsShown && (
        <DetailAddChip
          row={chipRow}
          order={ADD_CHIP_ORDER.agent}
          label={t("todos.detail_chip_agent")}
          hint={open ? (responsible ? t("todos.no_agents_responsible", { name: responsible.name }) : t("todos.no_agents")) : t("todos.no_agents_done")}
          onClick={open ? onOpenHandover : () => setAgentsOpen(true)}
          testId="todo-add-chip-agent"
        />
      )}

      {/* Current Agents: omitted on v2 personal todos when 0, and on v1 while none was linked (its chip above);
          no flex-1 blank void under todos_v2 */}
      {(!detailLayout && agentsShown || (detailLayout && todosV2 !== true && releasedAgents.length > 0)) && (
        <div className={todosV2 === true ? "mt-6" : "mt-6 flex-1"} data-testid={detailLayout ? undefined : "todo-current-agents"}>
          {!detailLayout && <>
          <div className="mb-2 text-[11.5px] font-medium tracking-[0.04em] text-ink-3">
            {t("todos.agents_section", { count: activeAgents.length })}
          </div>

          {activeAgents.length === 0 ? (
            <div
              className={cx(
                "rounded-control border border-dashed border-line text-center text-[13px] text-ink-3",
                todosV2 === true ? "px-3 py-3" : "p-6",
              )}
            >
              {open ? (responsible ? t("todos.no_agents_responsible", { name: responsible.name }) : t(todosV2 === true ? "todos.no_agents_v2" : "todos.no_agents")) : t("todos.no_agents_done")}
            </div>
          ) : (
            <div className="flex flex-col gap-2">
              {activeAgents.map((agent) => {
                const session = lookup(agent.machine_id, agent.session_id);
                const st = todoAgentState(agent, session, lookup);
                const now = taskNow(session, st === "working");
                const isExpired = !session && !agent.start_error;
                const displayTitle = session?.title || agent.title || t("lib-format.untitled_session");

                // computer · space › tab (the computer's name is its display name in machines)
                const mName = machines.find((m) => m.id === agent.machine_id)?.name || agent.machine_id;
                const spaceTab = session ? [spaceLabel(session), tabLabel(session)].filter(Boolean).join(" › ") : "";
                const displaySub = spaceTab
                  ? `${mName} · ${spaceTab}`
                  : `${mName} · ${shortPath(session?.cwd || agent.cwd)}`;

                const ix = st === "needs_you" ? ownerCard(interactions, agent, lookup) : undefined;
                const kicker = ix?.kind === "plan" ? t("todos.kicker_plan") : ix?.kind === "permission" ? t("todos.kicker_permission") : ix?.kind === "screen" ? t("todos.kicker_screen") : ix?.kind === "elicitation" ? t("todos.kicker_elicitation") : t("todos.kicker_question");
                const sourceLabel = formatAgentSource(agent, todo.spaces, lookup);

                const openAgent = () => {
                  // a drill-down: Back and the sidebar stay with this to-do (#12055)
                  if (session) {
                    openFromPage({ name: "session", mid: agent.machine_id, sid: agent.session_id });
                  }
                };
                const cardBody = (
                  <>
                    <div className="mt-1">
                      <StatusMark state={agent.start_error ? "offline" : isExpired ? "offline" : st} />
                    </div>
                    <div className="min-w-0 flex-1">
                      {/* The source tag leads the title line (as on iOS, #3150) and is never squeezed; a long one
                          ("Spawned by …") stops at 45% of the line, so the title keeps the rest and truncates (#3577). */}
                      <div className="flex min-w-0 items-center gap-2">
                        {sourceLabel && (
                          <span
                            data-testid="todo-agent-source"
                            title={sourceLabel}
                            className="max-w-[45%] shrink-0 truncate rounded bg-hover px-1.5 py-0.5 text-[10.5px] text-ink-3"
                          >
                            {sourceLabel}
                          </span>
                        )}
                        <span data-testid="todo-agent-title" title={displayTitle} className="min-w-0 flex-1 truncate text-[13.5px] font-semibold text-ink">
                          {displayTitle}
                        </span>
                        {isExpired && (
                          <span className="shrink-0 whitespace-nowrap rounded bg-hover px-1.5 py-0.5 text-[10.5px] text-ink-3">{t("todos.ended")}</span>
                        )}
                      </div>
                      <div className="mt-0.5 truncate text-[12px] text-ink-3">{displaySub}</div>

                      {/* Error / Last Text */}
                      {agent.start_error ? (
                        <div className="mt-1.5 flex items-center justify-between gap-2 rounded bg-red-tint/50 px-2 py-1 text-[12px] text-red">
                          <span className="truncate">{t("todos.start_failed", { error: agent.start_error })}</span>
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              void unlinkAgent(agent);
                            }}
                            className="shrink-0 font-medium hover:underline"
                          >
                            {t("todos.remove")}
                          </button>
                        </div>
                      ) : now || (st === "needs_you" && askText(ix)) ? (
                        <div className="mt-1 line-clamp-2 text-[12.5px] text-ink-2">
                          {st === "needs_you" && (
                            <span className="font-medium text-status-needs-ink">{t("todos.kicker_line", { kicker })}</span>
                          )}
                          {(st === "needs_you" && askText(ix)) || (now && (now.kind === "words" ? plainMarkdown(now.text) : now.text))}
                        </div>
                      ) : null}
                    </div>
                  </>
                );

                return (
                  <div
                    key={`${agent.machine_id}/${agent.session_id}`}
                    data-testid="todo-agent-card"
                    className={cx(
                      "flex items-start gap-3 rounded-control border border-line bg-canvas p-3 transition-colors",
                      session ? "hover:bg-hover" : "",
                    )}
                  >
                    {session ? (
                      <button
                        type="button"
                        data-testid="todo-agent-open"
                        onClick={openAgent}
                        className="flex min-w-0 flex-1 cursor-pointer items-start gap-3 rounded-chip text-left focus-visible:outline-2 focus-visible:outline-accent"
                      >
                        {cardBody}
                      </button>
                    ) : (
                      <div className="flex min-w-0 flex-1 items-start gap-3">
                        {cardBody}
                      </div>
                    )}
                    <div className="flex shrink-0 items-center gap-1">
                      <span data-testid="todo-agent-time" className="whitespace-nowrap text-[11px] text-ink-3">
                        {ago(session?.updated_at || agent.linked_at)}
                      </span>
                      {!agent.start_error && (
                        <IconButton
                          icon="x"
                          label={t("todos.unlink_agent", { name: displayTitle })}
                          size={24}
                          iconSize={12}
                          onClick={(e) => {
                            e.stopPropagation();
                            void unlinkAgent(agent);
                          }}
                        />
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          )}

          </>}

          {/* Legacy Released Agents (Participated) when todos_v2 is off */}
          {todosV2 !== true && releasedAgents.length > 0 && (
            <div className="mt-4">
              <button
                type="button"
                aria-expanded={releasedVisible}
                onClick={onToggleReleased}
                className="flex items-center gap-1 text-[12px] whitespace-nowrap text-ink-3 hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
              >
                <Icon
                  name="chevron"
                  size={11}
                  className={cx("transition-transform duration-200", releasedVisible ? "rotate-180" : "")}
                />
                <span>{t("todos.released_section", { count: releasedAgents.length })}</span>
              </button>
              {releasedVisible && (
                <div className="mt-2 flex flex-col gap-1.5">
                  {releasedAgents.map((agent) => {
                    const mName = machines.find((m) => m.id === agent.machine_id)?.name || agent.machine_id;
                    const displaySub = `${mName} · ${shortPath(agent.cwd)}`;
                    return (
                      <div
                        key={`${agent.machine_id}/${agent.session_id}`}
                        className="flex items-center justify-between rounded-control border border-line/60 bg-hover/40 px-3 py-2 text-[12px] text-ink-3"
                      >
                        <div className="min-w-0 flex-1">
                          <span className="truncate font-medium text-ink-2">{agent.title || agent.session_id}</span>
                          <div className="text-[11px] text-ink-3">{displaySub}</div>
                        </div>
                        <span className="shrink-0 text-[11px]">{t("todos.left_at", { time: ago(agent.released_at ?? undefined) })}</span>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {/* Secondary audit & traceback sections: unified DetailAuditDisclosure group under todos_v2 (#17696, #18345) */}
      {hasAuditGroupV2 && (
        <section
          data-testid="todo-detail-audit-group"
          aria-label={t("todos.detail_audit_group")}
          className="mt-6 flex flex-col gap-2"
        >
          {releasedAgents.length > 0 && (
            <DetailAuditDisclosure
              testId="todo-released-agents"
              toggleTestId="todo-released-agents-toggle"
              title={t("todos.released_title")}
              count={releasedAgents.length}
              expanded={releasedOpenV2}
              onToggle={() => setReleasedOpenV2((v) => !v)}
            >
              <div className="flex flex-col gap-1.5">
                {releasedAgents.map((agent) => {
                  const mName = machines.find((m) => m.id === agent.machine_id)?.name || agent.machine_id;
                  const displaySub = `${mName} · ${shortPath(agent.cwd)}`;
                  const canInspect = Boolean(agent.machine_id && agent.session_id);
                  return canInspect ? (
                    <button
                      key={`${agent.machine_id}/${agent.session_id}`}
                      type="button"
                      data-testid="todo-released-agent-open"
                      onClick={() => openFromPage({ name: "session", mid: agent.machine_id, sid: agent.session_id })}
                      className="flex w-full cursor-pointer items-center justify-between gap-2 rounded-control border border-line/60 bg-hover/40 px-3 py-2 text-left text-label text-ink-3 transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
                    >
                      <div className="min-w-0 flex-1">
                        <span className="block truncate font-medium text-ink-2">{agent.title || agent.session_id}</span>
                        <div className="truncate text-submeta text-ink-3">{displaySub}</div>
                      </div>
                      <span className="shrink-0 text-submeta whitespace-nowrap">{t("todos.left_at", { time: ago(agent.released_at ?? undefined) })}</span>
                      <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
                    </button>
                  ) : (
                    <div
                      key={`${agent.machine_id}/${agent.session_id}`}
                      className="flex items-center justify-between rounded-control border border-line/60 bg-hover/40 px-3 py-2 text-label text-ink-3"
                    >
                      <div className="min-w-0 flex-1">
                        <span className="block truncate font-medium text-ink-2">{agent.title || agent.session_id}</span>
                        <div className="truncate text-submeta text-ink-3">{displaySub}</div>
                      </div>
                      <span className="shrink-0 text-submeta whitespace-nowrap">{t("todos.left_at", { time: ago(agent.released_at ?? undefined) })}</span>
                    </div>
                  );
                })}
              </div>
            </DetailAuditDisclosure>
          )}
          {isWorkGoalV2 && <DecisionsSection todo={todo} lookup={lookup} defaultCollapsed />}
          <ResponsibleSection todo={todo} machines={machines} defaultCollapsed />
          <ThreadSection todo={todo} defaultCollapsed hideWhenEmpty={isPersonalV2} />
          {isWorkGoalV2 && <TodoCausalTraceSection todoId={todo.id} enabled compact />}
          {isWorkGoalV2 && (
            <div className="rounded-control border border-line bg-canvas" data-testid="todo-workspace-naming-disclosure">
              <PageBoundary page="workspace-naming">
                <Suspense fallback={null}>
                  <WorkspaceNaming manager={todo.manager ?? defaultManager()} owner={owner} todoId={todo.id} />
                </Suspense>
              </PageBoundary>
            </div>
          )}
        </section>
      )}

      {/* v1 without an Agents section: the action bar still sits at the page's foot */}
      {todosV2 !== true && !agentsShown && <div className="flex-1" />}

      {/* Legacy Bottom Action Bar (removed under todos_v2 where actions live in the sticky top bar) */}
      {todosV2 !== true && (
        <div className="mt-8 flex flex-wrap items-center gap-2.5 border-t border-line pt-4">
          {instead && (
            <Button
              tone="accent"
              icon="retry"
              busy={retrying}
              disabled={retrying}
              onClick={() => void retry(instead)}
              testId="todo-retry-launcher"
              className="h-8.5 px-3.5 text-meta whitespace-nowrap"
            >
              {t("assistant-task-actions.use_launcher_instead", { launcher: instead })}
            </Button>
          )}
          {canRetry && (
            <Button
              tone={instead ? "secondary" : "accent"}
              icon="retry"
              busy={retrying}
              disabled={retrying}
              onClick={() => void retry()}
              className="h-8.5 px-3.5 text-meta whitespace-nowrap"
            >
              {t("todos.retry")}
            </Button>
          )}
          {open && (
            <Button tone={canRetry ? "secondary" : "accent"} icon="hand" onClick={onOpenHandover} className="h-8.5 px-3.5 text-[13px] whitespace-nowrap">
              {t("todos.hand_over")}
            </Button>
          )}
          <Button tone="secondary" icon="check" onClick={() => onToggleDone(open)} className="h-8.5 px-3 text-[13px] whitespace-nowrap">
            {open ? completeLabel : t("todos.reopen")}
          </Button>
        </div>
      )}
    </>
  );

  if (todosV2 === true) {
    return (
      <div
        className="@container mx-auto flex min-h-full w-full max-w-[880px] flex-col"
        style={{ "--sticky-top": TODO_DETAIL_BAR_ROW } as CSSProperties}
        data-testid="todo-detail"
        data-detail-template={template}
      >
        {/* Sticky Top Action Bar: breadcrumbs on left, single primary CTA + secondary actions + enriched ⋯ menu on right (#18345) */}
        <TodoDetailActions
          overviewItems={overviewItems}
          instead={instead}
          canRetry={canRetry}
          retrying={retrying}
          retry={retry}
          isWorkGoalV2={isWorkGoalV2}
          workGoalActions={workGoalActions}
          open={open}
          onOpenHandover={onOpenHandover}
          onToggleDone={onToggleDone}
          completeLabel={completeLabel}
          menu={menu}
          v2MenuItems={detailLayout ? [...v2MenuItems.slice(0, -1), projectMenuItem, ...v2MenuItems.slice(-1)] : v2MenuItems}
          agentsInDetail={detailLayout && activeAgents.length > 0}
        />
        <div className="flex flex-1 flex-col px-5 pt-4 pb-6 @min-[36rem]:px-7">
          {detailBody}
        </div>
      </div>
    );
  }

  return (
    // a page's reading width (DESIGN_SYSTEM 2.5 "Widths", as the inbox's detail): a wide window centers it (audit item 75)
    <div
      className="mx-auto flex min-h-full w-full max-w-[760px] flex-col p-6 sm:p-8"
      data-testid="todo-detail"
    >
      {detailBody}
    </div>
  );
}
