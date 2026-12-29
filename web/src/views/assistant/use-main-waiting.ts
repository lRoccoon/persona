import { useEffect, useMemo, useState } from "react";
import { assistantEntries, decisionLaterKey, hasOwnWait, taskAwaitsDecision, type AssistantEntries } from "../../lib/assistant-entries";
import { isBackgroundSupervisorInteraction } from "../../lib/background-supervisor";
import { sessionKey as pairKey } from "../../lib/child-sessions";
import { isSuppressedOwnerRequest, suppressedStepRollups, treeDeliveryChecks, treeTaskAgentRequest } from "../../lib/conversation-subtask-status";
import { directUserInteraction, directUserWaiting, directWaitingCount, projectDirectWaiting, waitingAsks } from "../../lib/direct-waiting";
import { directionCounts, type LeaderCounts } from "../../lib/direction-names";
import { leaderDirections, taskAgents, type Direction, type DirectionAgent, type DirectionTask, type DirectionTree } from "../../lib/direction-tree";
import { loadFeed, retainFeedConversation, useFeed, type FeedItem } from "../../lib/feed";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import { assistantSessionRows, taskSessionLookup, useStore } from "../../lib/store";
import { useStoreRows } from "../../lib/store-rows";
import { decisionDismissed } from "../../lib/supervision";
import type { TaskCardMetadata } from "../../lib/task-cards";
import { useRestoredTodos } from "../../lib/todo-restore";
import { hubNeedsYouSection, ownerDeliveryApproval, ownerRequestElsewhere, quietOwnerRequestSupervisor, recheckDecision } from "../../lib/todo-triage";
import { activeDecisionLater, heldForBriefing, isClosedForHistory, type Todo } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";
import { useSettledTreeAgents } from "../use-conversation-subtask-status";
import { answeredLookup, answeredSessions } from "./answered-lookup";

const EMPTY_FEED: FeedItem[] = [];
const EMPTY_CARDS: TaskCardMetadata[] = [];
const EMPTY_ASKS: Interaction[] = [];
const EMPTY_ENTRIES: AssistantEntries = { needsYou: [], verify: [], running: [], runningRoots: new Map(), shelved: [], parked: [], review: [], finished: [] };

/** Collision-safe identity for a worker tuple; keeps the filter contract below unchanged. */
const agentRef = (a: { machine_id: string; session_id: string }) => pairKey(a.machine_id, a.session_id);

/** The main conversation's own waiting list, shared by its sidebar row and the in-chat tray. */
export function useMainWaiting(main?: Session) {
  const conversation = main?.session_id ?? "";
  const manager = useShownManager();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => conversation ? (s.feeds[conversation] ?? EMPTY_FEED) : EMPTY_FEED);
  const metadata = useFeed((s) => conversation ? (s.taskCards[conversation] ?? EMPTY_CARDS) : EMPTY_CARDS);
  const deferred = useFeed((s) => s.later);
  const todos = useStore((s) => s.todos);
  const sessionRows = useStoreRows(assistantSessionRows);
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const agentSummaries = useStore((s) => s.agentSummaries);
  const taskRows = useStore((s) => s.taskRows);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const assistantInfo = useStore((s) => s.assistant);
  const mainId = assistantInfo?.main;
  const backgroundSupervisor = assistantInfo?.background_supervisor;
  const [restored] = useRestoredTodos();
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => setTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, []);
  useEffect(() => {
    if (!conversation) return;
    const release = retainFeedConversation(conversation);
    void loadFeed(conversation);
    return release;
  }, [conversation, manager]);
  const lookup = useMemo(() => answeredLookup(taskSessionLookup({ sessions, sessionSummaries, agentSummaries, taskRows }), interactions, answered),
    [sessions, sessionSummaries, agentSummaries, taskRows, interactions, answered]);
  const entries = useMemo(() => conversation ? assistantEntries({
    conversation, conversationMachine: main?.machine_id, main: mainId, backgroundSupervisor, manager, todos, sessions: answeredSessions(sessionRows, interactions, answered),
    interactions, plans, feed, cards: metadata, deferred, lookup, restored, now: Date.now(),
  }) : EMPTY_ENTRIES,
    // eslint-disable-next-line react-hooks/exhaustive-deps -- tick refreshes time-based buckets once a minute
    [conversation, main?.machine_id, mainId, backgroundSupervisor, manager, todos, sessionRows, interactions, answered, plans, feed, metadata, deferred, lookup, restored, tick]);
  const waiting = useMemo(() => directUserWaiting(entries.needsYou, deferred), [entries.needsYou, deferred]);
  const ownInteractions = useMemo(() => {
    if (!main) return EMPTY_ASKS;
    return interactions.filter((ix) =>
      (ix.machine_id === main.machine_id && (ix.session_id === main.session_id || ix.folded_side === main.session_id)) ||
      ((ix.folded_under_machine_id || ix.machine_id) === main.machine_id && ix.folded_under === main.session_id) ||
      isBackgroundSupervisorInteraction(assistantInfo, ix, manager));
  }, [main, interactions, assistantInfo, manager]);
  const ownAsks = useMemo(() => ownInteractions.filter(directUserInteraction), [ownInteractions]);
  const projectedCount = directWaitingCount(waiting, ownAsks);
  // Older hubs and the first snapshot may expose only a scalar. Once cards are
  // available, never let that scalar override the direct-user projection.
  const count = projectedCount === 0 && ownInteractions.length === 0 ? (main?.pending_interactions ?? 0) : projectedCount;
  const requestTodos = useMemo(() => new Map(todos
    .filter((todo) => !manager || sameManager(todo.manager, manager))
    .map((todo) => [todo.id, todo])), [todos, manager]);
  const stepRollupSuppressed = useMemo(() => suppressedStepRollups(requestTodos.values(), lookup), [requestTodos, lookup]);
  const settledTreeAgents = useSettledTreeAgents();
  return { waiting, ownAsks, count, deferred, requestTodos, stepRollupSuppressed, settledTreeAgents };
}

/** Only rows the sidebar lists can take a request out of Main. A leader without a chat or
 *  an external row may still be in the tree, and ordinary homes only exist in tree mode. */
export function sidebarHomes(tree: DirectionTree | null | undefined, conversations: readonly Direction[], visible: ReadonlySet<string>, background?: string) {
  return [...leaderDirections(tree), ...conversations].filter((home) => home.id !== background && visible.has(home.id));
}

/** The request's owner scope home (U8-SCOPE-DISJOINT): its direction or conversation attribution, else its origin,
 *  falling back to its supervisor attribution. */
function todoScopeHome(todo: Todo): string | undefined {
  return [todo.direction_id, todo.effective_direction_id, todo.conversation_id, todo.origin, todo.supervision?.supervisor]
    .map((value) => value?.trim())
    .find(Boolean);
}

function belongsToOtherScope(todo: Todo, scopeId: string | undefined, homeIds: ReadonlySet<string>): boolean {
  if (!scopeId) return false;
  const home = todoScopeHome(todo);
  return Boolean(home && home !== scopeId && homeIds.has(home));
}

function nearestTreeParent(todo: Todo, named: ReadonlyMap<string, DirectionTask>, todos: ReadonlyMap<string, Todo>): string | undefined {
  const seen = new Set<string>();
  let child = todo;
  while (child.part_of && !child.id.startsWith("todo_od_") && !seen.has(child.id)) {
    seen.add(child.id);
    const parent = todos.get(child.part_of);
    if (!parent || seen.has(parent.id) || parent.id.startsWith("todo_od_") || isClosedForHistory(parent)) return undefined;
    if (named.has(parent.id)) return parent.id;
    child = parent;
  }
}

function addRowRequests(row: Extract<AssistantEntries["needsYou"][number], { kind: "task" }>, ids: Set<string>) {
  if (row.approvalElsewhere || row.todo.id.startsWith("todo_od_")) return;
  if (!row.steps?.length || hasOwnWait(row)) ids.add(row.todo.id);
  row.steps?.forEach((step) => addRowRequests(step, ids));
}

/** The main scope's partitioned counts (U8-EXCLUSIVITY): `tray` is the in-chat Needs-you tray count of requests the
 *  main sidebar tree does not own, `badge` is the main sidebar row's own count (the kept named tree requests plus
 *  any anonymous remainder the tray does not explain), `total` is their disjoint sum, and `counts` carries the
 *  partitioned LeaderCounts with `needs_you` equal to `total`. A decided request the stale tree still counts in its
 *  anonymous remainder is suppressed from both surfaces. */
export interface MainScopeCounts {
  counts: LeaderCounts;
  tray: number;
  badge: number;
  total: number;
}

/** The sidebar shows the union of the chat's direct requests and the tasks behind its disclosure. */
export function mainScopeCounts(node: Direction | undefined, { waiting, ownAsks, count, deferred, requestTodos, stepRollupSuppressed, settledTreeAgents }: {
  waiting: ReturnType<typeof useMainWaiting>["waiting"];
  ownAsks: readonly Interaction[];
  count: number;
  deferred?: Record<string, unknown>;
  requestTodos?: ReadonlyMap<string, Todo>;
  stepRollupSuppressed?: ReturnType<typeof suppressedStepRollups>;
  settledTreeAgents?: ReadonlySet<DirectionAgent>;
}, conversations: readonly Direction[] = []): MainScopeCounts {
  const counts = directionCounts(node);
  const homeIds = new Set(conversations.map((home) => home.id));
  const directAsks = projectDirectWaiting(waiting, ownAsks).ownAsks;
  const directAgents = new Set(directAsks.map((ask) => pairKey(ask.machine_id, ask.session_id)));
  const ownAgentTasks = new Set<string>();
  const waitingTaskIds = new Set<string>();
  const liveWaitingTaskIds = new Set<string>();
  for (const row of waiting) {
    if (row.kind === "task") {
      waitingTaskIds.add(row.todo.id);
      if (!isClosedForHistory(row.todo) && waitingAsks(row).length > 0) liveWaitingTaskIds.add(row.todo.id);
    }
    if (row.kind !== "task" && row.kind !== "agent") continue;
    const asks = row.asks.filter(directUserInteraction);
    for (const ask of asks) directAgents.add(pairKey(ask.machine_id, ask.session_id));
    const taskId = row.kind === "task" ? row.todo.id : row.session.todo?.id;
    if (asks.length && taskId) ownAgentTasks.add(taskId);
  }
  const agentRequestFor = (task: DirectionTask) => ownAgentTasks.has(task.id) ? "live" : treeTaskAgentRequest(task, directAgents, settledTreeAgents);
  const locallyDeferred = (todo: Todo) => Boolean(deferred?.[decisionLaterKey(todo)]);
  const hasLiveDirectRequest = (todo: Todo) =>
    ownAgentTasks.has(todo.id) || liveWaitingTaskIds.has(todo.id) ||
    Boolean(todo.agents?.some((a) => !a.released_at && directAgents.has(pairKey(a.machine_id, a.session_id))));
  const hasActiveCarriedStep = (item: Extract<AssistantEntries["needsYou"][number], { kind: "task" }>): boolean =>
    Boolean(item.steps?.some((step) => !isClosedForHistory(step.todo) &&
      (waitingAsks(step).length > 0 || ownerDeliveryApproval(step.todo) ||
        (!isSuppressedOwnerRequest(step.todo) && !locallyDeferred(step.todo)) ||
        hasActiveCarriedStep(step))));
  const requestHidden = (todo: Todo) => {
    const supervisor = quietOwnerRequestSupervisor(todo);
    return ((heldForBriefing(todo) || recheckDecision(todo) ||
      (!hasLiveDirectRequest(todo) && (decisionDismissed(todo) || activeDecisionLater(todo) || locallyDeferred(todo)))) &&
      !ownerDeliveryApproval(todo)) ||
      !!(node && ownerRequestElsewhere(todo, node.id, true)) ||
      !!(supervisor && supervisor !== node?.id && homeIds.has(supervisor));
  };
  const namedTasks = node?.tasks?.filter((task) => task.state === "needs_you") ?? [];
  // Filtering named rows cannot consume the unlisted portion of the tree count.
  const anonymous = Math.max(0, counts.needs_you - namedTasks.length);
  const unscopedTasks = namedTasks.filter((task) => {
    const todo = requestTodos?.get(task.id);
    const agentRequest = agentRequestFor(task);
    const ownTaskRequest = waitingTaskIds.has(task.id) ||
      (todo && (hubNeedsYouSection(todo) === true || todo.needs || todo.ask_pending ||
        taskAwaitsDecision(todo) || ownerDeliveryApproval(todo)));
    const onlySettledAgent = agentRequest === "superseded" && !ownTaskRequest;
    return !onlySettledAgent && !(todo && ((agentRequest !== "live" && requestHidden(todo)) ||
      (!agentRequest && stepRollupSuppressed?.(todo, requestHidden, task))));
  });
  const tasks = unscopedTasks.filter((task) => {
    const todo = requestTodos?.get(task.id);
    if (!todo) return true;
    if (belongsToOtherScope(todo, node?.id, homeIds)) return false;
    return !(agentRequestFor(task) !== "live" && isSuppressedOwnerRequest(todo));
  });
  const named = Math.max(0, counts.needs_you - anonymous - (namedTasks.length - tasks.length));
  // A decided request (closed, superseded, dismissed, deferred, briefing-held, Can wait, parked, quiet or a
  // supervised closed failed start) the stale tree still counts in its anonymous remainder is suppressed too.
  // Every listed tree row (not only needs-you rows) is outside that anonymous remainder.
  const namedAll = new Set((node?.tasks ?? []).map((task) => task.id));
  const activeSubtreeAncestors = new Set<string>();
  const markAncestors = (todo: Todo | undefined) => {
    const seen = new Set<string>();
    for (let cur = todo; cur?.part_of && !cur.id.startsWith("todo_od_") && !seen.has(cur.id); ) {
      seen.add(cur.id);
      const parentId = cur.part_of.trim();
      if (!parentId || activeSubtreeAncestors.has(parentId)) break;
      activeSubtreeAncestors.add(parentId);
      cur = requestTodos?.get(parentId);
    }
  };
  if (requestTodos) {
    for (const row of waiting) {
      if (row.kind === "task" && !isClosedForHistory(row.todo)) {
        const activeSteps = hasActiveCarriedStep(row);
        if (activeSteps) activeSubtreeAncestors.add(row.todo.id);
        if (activeSteps || waitingAsks(row).length > 0 || ownerDeliveryApproval(row.todo) ||
          (!isSuppressedOwnerRequest(row.todo) && !locallyDeferred(row.todo))) {
          markAncestors(row.todo);
        }
      } else if (row.kind === "agent" && row.session.todo) {
        markAncestors(requestTodos.get(row.session.todo.id));
      }
    }
    for (const todo of requestTodos.values()) {
      if (hasLiveDirectRequest(todo)) markAncestors(todo);
    }
  }
  const anonymousRollupSuppressed = stepRollupSuppressed ?? (requestTodos ? suppressedStepRollups(requestTodos.values()) : undefined);
  const hiddenAnonymousStep = (step: Todo) =>
    !hasLiveDirectRequest(step) &&
    !belongsToOtherScope(step, node?.id, homeIds) &&
    !(node && ownerRequestElsewhere(step, node.id, true)) &&
    !ownerDeliveryApproval(step) &&
    (isSuppressedOwnerRequest(step) || locallyDeferred(step));
  const suppressedAnonymous = requestTodos
    ? Math.min(anonymous, [...requestTodos.values()].reduce((n, todo) =>
        n + (!todo.part_of && !namedAll.has(todo.id) && !belongsToOtherScope(todo, node?.id, homeIds) &&
          !hasLiveDirectRequest(todo) && !activeSubtreeAncestors.has(todo.id) && !ownerDeliveryApproval(todo) &&
          (isSuppressedOwnerRequest(todo) || locallyDeferred(todo) ||
            Boolean(anonymousRollupSuppressed?.(todo, hiddenAnonymousStep))) ? 1 : 0), 0))
    : 0;
  const anonymousEff = Math.max(0, anonymous - suppressedAnonymous);
  const treeCount = anonymousEff + named;
  if (counts.user_check && requestTodos) {
    const checks = counts.user_check - treeDeliveryChecks(node?.tasks ?? [], requestTodos);
    if (checks > 0) counts.user_check = checks;
    else delete counts.user_check;
  }
  const mainTasks = new Map(tasks.map((task) => [task.id, task]));
  const todoIds = new Set(mainTasks.keys());
  const agentIds = new Set(tasks.flatMap(taskAgents).map((agent) => pairKey(agent.machine_id, agent.session_id)));
  // An older snapshot may have only a scalar; without per-request rows partition the scalar tray from the tree badge.
  if (!(waiting.length || directAsks.length)) {
    const scalar = Math.max(0, count);
    if (!requestTodos) {
      const badge = treeCount;
      const tray = Math.max(0, scalar - badge);
      const total = tray + badge;
      return { counts: { ...counts, needs_you: total }, tray, badge, total };
    }
    if (namedTasks.length) {
      const badge = anonymousEff + named;
      const tray = Math.max(0, scalar - badge);
      const total = tray + badge;
      return { counts: { ...counts, needs_you: total }, tray, badge, total };
    }
    const tray = scalar;
    const badge = Math.max(0, anonymousEff - tray);
    const total = tray + badge;
    return { counts: { ...counts, needs_you: total }, tray, badge, total };
  }

  // The main tray gathers requests from across Assistant. Sidebar requests with their own conversation home appear there.
  const conversationTasks = conversations.flatMap((home) => home.tasks ?? []);
  conversationTasks.forEach((task) => todoIds.add(task.id));
  conversationTasks.flatMap(taskAgents).forEach((agent) => agentIds.add(pairKey(agent.machine_id, agent.session_id)));
  conversations.flatMap((home) => home.sessions ?? []).forEach((session) => agentIds.add(pairKey(session.machine_id, session.session_id)));
  const unscopedOutsideTree = waiting.filter((item) => {
    if (item.kind === "task") {
      const asks = waitingAsks(item);
      if (!asks.length && stepRollupSuppressed?.(item.todo, requestHidden)) return false;
      const supervisor = !item.approvalElsewhere && (!heldForBriefing(item.todo) || ownerDeliveryApproval(item.todo)) &&
        quietOwnerRequestSupervisor(item.todo);
      if (supervisor) return !mainTasks.has(item.todo.id) && !homeIds.has(supervisor);
      return !todoIds.has(item.todo.id) && !(asks.length && asks.every((ask) => agentIds.has(agentRef(ask))));
    }
    if (item.kind === "agent") return !agentIds.has(agentRef(item.session)) && !todoIds.has(item.session.todo?.id ?? "");
    if (item.kind === "plan") return !conversations.some((home) => home.id === item.plan.conversation);
    return true;
  });
  // A decided or suppressed request counts nowhere, including a stale tree's tray row; a request owned by
  // another scope never counts on Main (U8-SCOPE-DISJOINT).
  const outsideTree = unscopedOutsideTree.filter((item) => {
    if (item.kind === "task") {
      if (requestTodos && (isClosedForHistory(item.todo) || (!waitingAsks(item).length && !hasActiveCarriedStep(item) &&
        !ownerDeliveryApproval(item.todo) && (isSuppressedOwnerRequest(item.todo) || locallyDeferred(item.todo))))) return false;
      if (belongsToOtherScope(item.todo, node?.id, homeIds)) return false;
    } else if (item.kind === "agent") {
      const agentTodo = item.session.todo ? requestTodos?.get(item.session.todo.id) : undefined;
      if (agentTodo && belongsToOtherScope(agentTodo, node?.id, homeIds)) return false;
    }
    return true;
  });
  const requestsByParent = new Map<string, Set<string>>();
  if (requestTodos && named >= tasks.length) {
    for (const item of outsideTree) {
      if (item.kind !== "task" || item.approvalElsewhere) continue;
      const parentId = nearestTreeParent(item.todo, mainTasks, requestTodos);
      if (!parentId) continue;
      const steps = requestsByParent.get(parentId) ?? new Set<string>();
      addRowRequests(item, steps);
      requestsByParent.set(parentId, steps);
    }
  }
  let sharedRollups = 0;
  for (const [parentId, steps] of requestsByParent) {
    const parentRow = mainTasks.get(parentId);
    const parent = requestTodos?.get(parentId);
    if (!steps.size || !parentRow || !parent || waitingTaskIds.has(parentId) || agentRequestFor(parentRow)) continue;
    // One tree rollup can overlap several visible steps, but contributes just one to the count.
    if (stepRollupSuppressed?.(parent, (step) => steps.has(step.id) || requestHidden(step), parentRow)) sharedRollups++;
  }
  const unmatchedDirectAsks = directAsks.filter((ask) => !agentIds.has(pairKey(ask.machine_id, ask.session_id))).length;
  const remaining = outsideTree.length + unmatchedDirectAsks;
  // A top-level unlisted task or Agent request the tray already explains may also sit in the tree's anonymous
  // remainder; subtract it there so the same request is not counted on both surfaces. Carried child steps stay with
  // their parent, and chat plans never enter the direction tree's anonymous task slot.
  const trayAnonymous = outsideTree.reduce((n, item) => {
    if (item.kind === "task") return n + (!item.todo.part_of && !namedAll.has(item.todo.id) ? 1 : 0);
    if (item.kind === "agent") {
      const agentTodo = item.session.todo ? requestTodos?.get(item.session.todo.id) : undefined;
      if (agentTodo?.part_of || (item.session.todo && namedAll.has(item.session.todo.id))) return n;
      return n + 1;
    }
    return n;
  }, 0);
  // Only unlisted tree-eligible tray requests (tasks and agents, plus unmatched direct asks) can share an anonymous
  // tree slot; listed tree rows, chat plans and message drafts never do.
  const treeTray = outsideTree.reduce((n, item) => {
    if (item.kind === "task") return n + (namedAll.has(item.todo.id) ? 0 : 1);
    if (item.kind === "agent") return n + (item.session.todo && namedAll.has(item.session.todo.id) ? 0 : 1);
    return n;
  }, 0) + unmatchedDirectAsks;
  // Partition (U8-EXCLUSIVITY): the tray owns the counted requests outside the sidebar tree; the badge owns the kept
  // named tree requests and any anonymous remainder the tray does not explain.
  const tray = remaining;
  const badge = namedTasks.length
    ? Math.max(0, anonymousEff - trayAnonymous) + (named - sharedRollups)
    : Math.max(0, anonymousEff - treeTray);
  const total = tray + badge;
  return { counts: { ...counts, needs_you: total }, tray, badge, total };
}

/** The sidebar main row's total count (U8-EXCLUSIVITY): the disjoint sum of the tray and badge counts. */
export function mainDirectionCounts(node: Direction | undefined, input: {
  waiting: ReturnType<typeof useMainWaiting>["waiting"];
  ownAsks: readonly Interaction[];
  count: number;
  deferred?: Record<string, unknown>;
  requestTodos?: ReadonlyMap<string, Todo>;
  stepRollupSuppressed?: ReturnType<typeof suppressedStepRollups>;
  settledTreeAgents?: ReadonlySet<DirectionAgent>;
}, conversations: readonly Direction[] = []) {
  return mainScopeCounts(node, input, conversations).counts;
}
