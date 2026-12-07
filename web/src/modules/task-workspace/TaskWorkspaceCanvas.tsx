// Spacious right-hand Global / Direction Workspace Canvas (#19908 P4-14b).
// Shown whenever no specific task is selected (default, "All workspace", or any direction scope).
// Houses the 5 governance tabs (Overview | Decisions | Conflicts | Merge train | Organize) in a
// breathable top tab bar and automatically scopes every tab to the selected direction.
import { useCallback, useId, useMemo, useState } from "react";
import { getCachedTaskDetail, type TaskSummary } from "../../features/tasks";
import { t } from "../../i18n";
import { parseTodoBoardSectionKey, type TodoBoardProjection } from "../../lib/todo-board-wire";
import { Button, cx, IconButton, PageLoading } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { TabPanel, Tabs } from "../../ui/Tabs";
import { Segmented, Tag } from "../../views/assistant/parts";
import { When } from "../../ui/When";
import { TasksRailToggle } from "../../views/tasks/TasksRailToggle";
import type {
  WorkspaceFilterOption,
  WorkspaceWriteConflict,
} from "./api";
import { TaskStatusIndicator } from "./TaskStatusMark";
import {
  type DirectionKanbanNestingMode,
  readKanbanNestingModePref,
  TaskWorkspaceDirectionKanban,
  writeKanbanNestingModePref,
} from "./TaskWorkspaceDirectionKanban";
import {
  WorkspaceConflictsPanel,
  WorkspaceDecisionsPanel,
  WorkspaceMaintenancePanel,
  WorkspaceMergeTrainPanel,
  type WorkspaceTaskOption,
} from "./TaskWorkspaceGovernance";
import type { HydratedTaskMeta } from "./useTaskTitleHydration";
import type { WorkspaceSidebarTask } from "./workspace-tree";

export type WorkspaceCanvasTab = "overview" | "decisions" | "conflicts" | "mergetrain" | "maintenance";
export type WorkspaceOverviewMode = "summary" | "board";

const OVERVIEW_MODE_STORAGE_KEY = "persona.task-workspace.overview-mode";

function readOverviewModePref(): WorkspaceOverviewMode {
  try {
    return localStorage.getItem(OVERVIEW_MODE_STORAGE_KEY) === "board" ? "board" : "summary";
  } catch {
    return "summary";
  }
}

function writeOverviewModePref(mode: WorkspaceOverviewMode): void {
  try {
    if (mode === "summary") localStorage.removeItem(OVERVIEW_MODE_STORAGE_KEY);
    else localStorage.setItem(OVERVIEW_MODE_STORAGE_KEY, mode);
  } catch {
    // ignore storage failures in private browsing
  }
}

const CLOSED_BUCKETS: ReadonlySet<string> = new Set(["done", "cancelled"]);
const MAX_OVERVIEW_TASKS = 12;
const MAX_OVERVIEW_DECISIONS = 4;

function bucketLabel(key: string): string {
  const parsed = parseTodoBoardSectionKey(key);
  switch (parsed) {
    case "needs_you":
      return t("task-workspace.bucket_needs_you");
    case "can_wait":
      return t("task-workspace.bucket_can_wait");
    case "in_progress":
      return t("task-workspace.bucket_in_progress");
    case "pending_review":
      return t("task-workspace.bucket_pending_review");
    case "waiting":
      return t("task-workspace.bucket_waiting");
    case "todo":
      return t("task-workspace.bucket_todo");
    case "someday":
      return t("task-workspace.bucket_someday");
    case "done":
      return t("task-workspace.bucket_done");
    case "cancelled":
      return t("task-workspace.bucket_cancelled");
    default:
      return t("task-workspace.bucket_unknown");
  }
}

export interface TaskWorkspaceCanvasProps {
  manager?: string;
  owner: string;
  canWrite: boolean;
  loading: boolean;
  board: TodoBoardProjection | null;
  activeTab: WorkspaceCanvasTab;
  onSelectTab: (tab: WorkspaceCanvasTab) => void;
  directionFilter: string;
  directionLabel?: string;
  onSelectDirection: (directionId: string) => void;
  scopedTaskIds: ReadonlySet<string> | null;
  scopedConflicts: readonly WorkspaceWriteConflict[];
  conflictsLoading: boolean;
  conflictsError: unknown;
  pendingDecisionCount: number;
  mergeTrainCount: number | null;
  refreshTick: number;
  openTaskById?: ReadonlyMap<string, WorkspaceSidebarTask>;
  taskById: ReadonlyMap<string, TaskSummary>;
  hydratedTitles: Readonly<Record<string, HydratedTaskMeta>>;
  directionByTask: ReadonlyMap<string, { id: string; label: string }>;
  directionLabelById?: ReadonlyMap<string, string>;
  directionOptions: readonly WorkspaceFilterOption[];
  workspaceTaskOptions: readonly WorkspaceTaskOption[];
  resolveTitle: (id: string) => string;
  onSelectTask: (id: string, manager?: string) => void;
  onRefresh: () => void;
  onRefreshConflicts: () => void;
  onDecisionCountChange: (count: number) => void;
  onMergeTrainCountChange: (count: number) => void;
  onBack?: () => void;
  onNewTask?: () => void;
  railCollapsed?: boolean;
  onToggleRail?: () => void;
}

export function TaskWorkspaceCanvas({
  manager,
  owner,
  canWrite,
  loading,
  board,
  activeTab,
  onSelectTab,
  directionFilter,
  directionLabel,
  onSelectDirection,
  scopedTaskIds,
  scopedConflicts,
  conflictsLoading,
  conflictsError,
  pendingDecisionCount,
  mergeTrainCount,
  refreshTick,
  openTaskById,
  taskById,
  hydratedTitles,
  directionByTask,
  directionLabelById,
  directionOptions,
  workspaceTaskOptions,
  resolveTitle,
  onSelectTask,
  onRefresh,
  onRefreshConflicts,
  onDecisionCountChange,
  onMergeTrainCountChange,
  onBack,
  onNewTask,
  railCollapsed = false,
  onToggleRail,
}: TaskWorkspaceCanvasProps) {
  const isDirectionScoped = Boolean(directionFilter);
  const [overviewMode, setOverviewMode] = useState<WorkspaceOverviewMode>(readOverviewModePref);
  const [kanbanNestingMode, setKanbanNestingMode] = useState<DirectionKanbanNestingMode>(readKanbanNestingModePref);
  const [showEmptyDirections, setShowEmptyDirections] = useState(false);
  const [emptyDirectionCount, setEmptyDirectionCount] = useState(0);
  const chooseOverviewMode = useCallback((next: WorkspaceOverviewMode) => {
    setOverviewMode(next);
    writeOverviewModePref(next);
  }, []);
  const toggleKanbanNestingMode = useCallback(() => {
    setKanbanNestingMode((prev) => {
      const next: DirectionKanbanNestingMode = prev === "auto" ? "grouped" : "auto";
      writeKanbanNestingModePref(next);
      return next;
    });
  }, []);
  const showDirectionKanban = !isDirectionScoped && activeTab === "overview" && overviewMode === "board";
  // the tab bar names the panel it shows and the panel its tab (ui/Tabs.tsx)
  const tabBase = useId();
  const showRailToggle = Boolean(!onBack && onToggleRail);
  const scopeTitle = isDirectionScoped
    ? directionLabel || directionFilter
    : t("task-workspace.scope_all");

  const overviewOpenTasks = useMemo(() => {
    if (!board) return [];
    const items: { id: string; bucketKey: string; parentTitle?: string }[] = [];
    const seen = new Set<string>();
    for (const group of board.status_groups) {
      if (CLOSED_BUCKETS.has(group.key)) continue;
      for (const entry of group.entries) {
        if (seen.has(entry.todo_id)) continue;
        seen.add(entry.todo_id);
        items.push({ id: entry.todo_id, bucketKey: group.key, parentTitle: entry.parent_title });
        if (items.length >= MAX_OVERVIEW_TASKS) return items;
      }
    }
    return items;
  }, [board]);

  const overviewDecisions = useMemo(() => {
    const raw = board?.pending_decisions ?? [];
    if (!scopedTaskIds) return raw.slice(0, MAX_OVERVIEW_DECISIONS);
    return raw.filter((item) => scopedTaskIds.has(item.todo_id)).slice(0, MAX_OVERVIEW_DECISIONS);
  }, [board, scopedTaskIds]);

  const overviewRepositories = useMemo(() => {
    if (!board) return [];
    const map = new Map<string, { id: string; label: string; count: number }>();
    for (const pg of board.project_groups ?? []) {
      if (directionFilter && pg.direction_id && pg.direction_id !== directionFilter) continue;
      for (const repo of pg.repositories ?? []) {
        const id = repo.repo_id?.trim();
        if (!id) continue;
        const prev = map.get(id);
        map.set(id, {
          id,
          label: repo.label?.trim() || prev?.label || id,
          count: (prev?.count ?? 0) + pg.counts.open,
        });
      }
    }
    return [...map.values()];
  }, [board, directionFilter]);

  const directionCards = useMemo(() => {
    if (isDirectionScoped || !board) return [];
    return board.direction_groups.filter((dg) => Boolean(dg.direction_id?.trim()));
  }, [isDirectionScoped, board]);

  const counts = board?.counts ?? {
    needs_you: 0,
    can_wait: 0,
    in_progress: 0,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 0,
    cancelled: 0,
    open_total: 0,
  };
  const attentionCount = Math.max(counts.needs_you + counts.can_wait, pendingDecisionCount);

  return (
    <section
      className="tw-canvas-pane tw-pane-enter @container"
      data-testid="tw-workspace-canvas"
      data-workspace-scope={directionFilter || "all"}
      data-rail-collapsed={railCollapsed ? "true" : "false"}
      aria-label={scopeTitle}
    >
      <header className="tw-canvas-header">
        <div className="tw-canvas-title-row">
          <div className="flex min-w-0 items-center gap-2">
            {onBack && (
              <Button tone="quiet" size="sm" icon="arrowLeft" testId="tw-canvas-back" onClick={onBack}>
                {t("task-workspace.back_to_board")}
              </Button>
            )}
            {showRailToggle && onToggleRail && (
              <TasksRailToggle
                collapsed={railCollapsed}
                onToggle={onToggleRail}
                testId="tw-toggle-rail"
              />
            )}
            {isDirectionScoped && (
              <nav aria-label={t("task-workspace.scope_breadcrumb_label")} className="flex min-w-0 items-center gap-1.5 text-label text-ink-3">
                <button
                  type="button"
                  data-testid="tw-canvas-breadcrumb-all"
                  onClick={() => onSelectDirection("")}
                  className="touch-hit inline-flex shrink-0 items-center gap-1 text-ink-2 transition-colors hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <Icon name="layers" size={12} className="shrink-0" />
                  <span>{t("task-workspace.scope_all")}</span>
                </button>
                <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
              </nav>
            )}
            <div className="flex min-w-0 items-center gap-2">
              <Icon
                name={isDirectionScoped ? "target" : "layers"}
                size={16}
                className="shrink-0 text-ink-2"
              />
              <h2 className="truncate text-base font-semibold tracking-[-0.01em] text-ink" data-testid="tw-canvas-title">
                {scopeTitle}
              </h2>
            </div>
          </div>

          {onBack && (
            <div className="flex shrink-0 items-center gap-1.5" data-testid="tw-canvas-narrow-actions">
              <IconButton icon="retry" label={t("task-workspace.refresh")} onClick={onRefresh} />
              {canWrite && onNewTask && (
                <Button tone="secondary" size="sm" icon="plus" onClick={onNewTask}>
                  {t("task-workspace.new_task")}
                </Button>
              )}
            </div>
          )}
        </div>

        <div className="tw-canvas-nav-row">
          <Tabs
            idBase={tabBase}
            label={t("task-workspace.cockpit_nav_label")}
            data-testid="tw-cockpit-bar"
            value={activeTab}
            onChange={onSelectTab}
            items={[
              { id: "overview", label: t("task-workspace.tab_overview"), icon: "grid", testId: "tw-tab-overview" },
              { id: "decisions", label: t("task-workspace.tab_decisions"), icon: "checklist", count: pendingDecisionCount, countTone: "needs", testId: "tw-tab-decisions" },
              { id: "conflicts", label: t("task-workspace.tab_conflicts"), icon: "warning", count: scopedConflicts.length, testId: "tw-tab-conflicts" },
              { id: "mergetrain", label: t("task-workspace.tab_mergetrain"), icon: "merge", count: mergeTrainCount ?? 0, testId: "tw-tab-mergetrain" },
              ...(canWrite ? [{ id: "maintenance" as const, label: t("task-workspace.tab_maintenance"), icon: "sliders" as const, testId: "tw-tab-maintenance" }] : []),
            ]}
            end={
              // the Overview's view switch and the board's controls: only under the whole workspace's Overview
              !isDirectionScoped && activeTab === "overview" ? (
                <>
              {showDirectionKanban && (
                <Button
                  tone="quiet"
                  size="sm"
                  icon="layers"
                  testId="tw-kanban-nesting-toggle"
                  data-nesting-mode={kanbanNestingMode}
                  aria-pressed={kanbanNestingMode === "grouped"}
                  title={t(
                    kanbanNestingMode === "grouped"
                      ? "task-workspace.kanban_nesting_switch_to_auto"
                      : "task-workspace.kanban_nesting_switch_to_grouped",
                  )}
                  onClick={toggleKanbanNestingMode}
                  className={cx("touch-hit", kanbanNestingMode === "grouped" && "bg-hover text-ink")}
                >
                  {t("task-workspace.kanban_group_by_parent")}
                </Button>
              )}
              {showDirectionKanban && emptyDirectionCount > 0 && (
                <Button
                  tone="quiet"
                  size="sm"
                  icon={showEmptyDirections ? "eye" : "eyeOff"}
                  testId="tw-kanban-toggle-empty"
                  aria-pressed={showEmptyDirections}
                  onClick={() => setShowEmptyDirections((v) => !v)}
                  className={cx("touch-hit", showEmptyDirections && "bg-hover text-ink")}
                >
                  {showEmptyDirections
                    ? t("task-workspace.kanban_hide_empty_directions", { count: emptyDirectionCount })
                    : t("task-workspace.kanban_show_empty_directions", { count: emptyDirectionCount })}
                </Button>
              )}
              <Segmented
                compact
                testId="tw-overview-mode-switch"
                label={t("task-workspace.overview_mode_label")}
                value={overviewMode}
                onChange={chooseOverviewMode}
                options={[
                  { v: "summary", label: t("task-workspace.overview_mode_summary"), testId: "tw-overview-mode-summary" },
                  { v: "board", label: t("task-workspace.overview_mode_board"), testId: "tw-overview-mode-board" },
                ]}
              />
                </>
              ) : undefined
            }
          />
        </div>
      </header>

      <div className="tw-canvas-scroll" data-wide={showDirectionKanban ? "true" : "false"}>
        <TabPanel idBase={tabBase} id={activeTab} className={cx("tw-canvas-inner", showDirectionKanban && "tw-canvas-inner-board")}>
          {activeTab === "decisions" ? (
            <WorkspaceDecisionsPanel
              manager={manager}
              owner={owner}
              canWrite={canWrite}
              refreshTick={refreshTick}
              scopedTaskIds={scopedTaskIds}
              resolveTitle={resolveTitle}
              onSelectTask={onSelectTask}
              onMutated={onRefresh}
              onCountChange={onDecisionCountChange}
            />
          ) : activeTab === "conflicts" ? (
            <WorkspaceConflictsPanel
              manager={manager}
              owner={owner}
              conflicts={scopedConflicts}
              loading={conflictsLoading}
              error={conflictsError}
              resolveTitle={resolveTitle}
              onSelectTask={onSelectTask}
              onRefresh={onRefreshConflicts}
            />
          ) : activeTab === "mergetrain" ? (
            <WorkspaceMergeTrainPanel
              manager={manager}
              owner={owner}
              refreshTick={refreshTick}
              scopedTaskIds={scopedTaskIds}
              resolveTitle={resolveTitle}
              onSelectTask={onSelectTask}
              onCountChange={onMergeTrainCountChange}
            />
          ) : activeTab === "maintenance" ? (
            <WorkspaceMaintenancePanel
              manager={manager}
              owner={owner}
              canWrite={canWrite}
              taskOptions={workspaceTaskOptions}
              directionOptions={directionOptions}
              onSelectTask={onSelectTask}
              onMutated={onRefresh}
            />
          ) : loading && !board ? (
            <PageLoading className="h-48" />
          ) : showDirectionKanban ? (
            <TaskWorkspaceDirectionKanban
              manager={manager}
              owner={owner}
              canWrite={canWrite}
              board={board}
              openTaskById={openTaskById}
              taskById={taskById}
              hydratedTitles={hydratedTitles}
              directionByTask={directionByTask}
              directionOptions={directionOptions}
              directionLabelById={directionLabelById}
              resolveTitle={resolveTitle}
              showEmptyDirections={showEmptyDirections}
              nestingMode={kanbanNestingMode}
              onEmptyCountChange={setEmptyDirectionCount}
              onSelectDirection={onSelectDirection}
              onSelectTask={onSelectTask}
              onRefresh={onRefresh}
            />
          ) : (
            <div className="flex flex-col gap-6" data-testid="tw-overview-panel">
              {/* Calm 4-metric summary strip */}
              <div className="tw-metrics-grid" data-testid="tw-overview-metrics">
                <button
                  type="button"
                  className="tw-metric-card"
                  data-testid="tw-metric-needs-you"
                  data-tone={attentionCount > 0 ? "attention" : "muted"}
                  onClick={() => {
                    if (pendingDecisionCount > 0) onSelectTab("decisions");
                  }}
                  disabled={pendingDecisionCount === 0}
                >
                  <span className="text-submeta text-ink-3">{t("task-workspace.metric_needs_you")}</span>
                  <span
                    className={cx(
                      "text-xl font-semibold tabular-nums",
                      attentionCount > 0 ? "text-attention" : "text-ink",
                    )}
                  >
                    {attentionCount}
                  </span>
                </button>

                <div className="tw-metric-card" data-tone="green">
                  <span className="text-submeta text-ink-3">{t("task-workspace.metric_active")}</span>
                  <span className="text-xl font-semibold text-ink tabular-nums">{counts.open_total}</span>
                </div>

                <div className="tw-metric-card" data-tone="muted">
                  <span className="text-submeta text-ink-3">{t("task-workspace.metric_done")}</span>
                  <span className="text-xl font-semibold text-ink-2 tabular-nums">{counts.done}</span>
                </div>

                <button
                  type="button"
                  className="tw-metric-card"
                  data-tone={scopedConflicts.length > 0 ? "orange" : "muted"}
                  onClick={() => onSelectTab("conflicts")}
                >
                  <span className="text-submeta text-ink-3">{t("task-workspace.metric_conflicts")}</span>
                  <span
                    className={cx(
                      "text-xl font-semibold tabular-nums",
                      scopedConflicts.length > 0 ? "text-orange" : "text-ink-2",
                    )}
                  >
                    {scopedConflicts.length}
                  </span>
                </button>
              </div>

              {/* Write-scope conflicts: the shared notice card (DESIGN_SYSTEM.md 3.10), neutral, with an orange mark for
                  what wants a look (#24539); its button opens the Conflicts tab */}
              {scopedConflicts.length > 0 && (
                <ErrorNotice
                  data-testid="tw-board-conflict-banner"
                  icon={<Icon name="warning" size={16} className="text-orange" />}
                  message={t("task-workspace.conflicts_banner_text", { count: scopedConflicts.length })}
                  actions={
                    <Button tone="secondary" size="sm" className="touch-hit" testId="tw-board-conflict-open" onClick={() => onSelectTab("conflicts")}>
                      {t("task-workspace.conflicts_banner_action")}
                    </Button>
                  }
                />
              )}

              {/* Pending decisions spotlight */}
              {overviewDecisions.length > 0 && (
                <section className="flex flex-col gap-2" data-testid="tw-overview-decisions">
                  <div className="flex items-center justify-between gap-2">
                    <h3 className="tw-overview-heading">
                      {t("task-workspace.overview_decisions_heading", { count: pendingDecisionCount })}
                    </h3>
                    <Button tone="quiet" size="sm" onClick={() => onSelectTab("decisions")}>
                      {t("task-workspace.overview_open_decisions")}
                    </Button>
                  </div>
                  <div className="tw-overview-list">
                    {overviewDecisions.map((item) => {
                      const title = resolveTitle(item.todo_id);
                      const prompt = item.ask?.question?.trim() || item.ask?.verdict?.trim() || "";
                      return (
                        <button
                          key={`${item.todo_id}-${item.ask_id}`}
                          type="button"
                          className="tw-overview-row"
                          onClick={() => onSelectTask(item.todo_id, manager)}
                        >
                          <TaskStatusIndicator bucket="needs_you" />
                          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                            <span className="truncate text-meta font-medium text-ink">{title}</span>
                            {prompt && (
                              <span className="truncate text-submeta text-ink-2">{prompt}</span>
                            )}
                          </div>
                          {item.asked_at && <When at={item.asked_at} className="shrink-0 text-submeta text-ink-3" />}
                          <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                        </button>
                      );
                    })}
                  </div>
                </section>
              )}

              {/* Directions overview grid in Global Workspace Mode */}
              {!isDirectionScoped && directionCards.length > 0 && (
                <section className="flex flex-col gap-2.5" data-testid="tw-overview-directions">
                  <h3 className="tw-overview-heading">
                    {t("task-workspace.overview_directions_heading")}
                  </h3>
                  <div className="tw-directions-grid">
                    {directionCards.map((dg) => {
                      const id = dg.direction_id!.trim();
                      const label = dg.label?.trim() || id;
                      const activeCount = dg.counts.needs_you + dg.counts.in_progress + dg.counts.pending_review + dg.counts.waiting;
                      return (
                        <button
                          key={id}
                          type="button"
                          className="tw-direction-card"
                          data-testid={`tw-overview-dir-${id}`}
                          onClick={() => onSelectDirection(id)}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="flex min-w-0 items-center gap-1.5 text-meta font-semibold text-ink">
                              <Icon name="target" size={13} className="shrink-0 text-ink-3" />
                              <span className="truncate">{label}</span>
                            </span>
                            <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
                          </div>
                          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-submeta text-ink-3 tabular-nums">
                            {dg.counts.needs_you > 0 && (
                              <span className="font-medium text-attention">
                                {t("task-workspace.overview_dir_needs_you", { count: dg.counts.needs_you })}
                              </span>
                            )}
                            <span>{t("task-workspace.overview_dir_active", { count: activeCount })}</span>
                            <span>{t("task-workspace.overview_dir_done", { count: dg.counts.done })}</span>
                          </div>
                        </button>
                      );
                    })}
                  </div>
                </section>
              )}

              {/* Active tasks focus list */}
              {overviewOpenTasks.length > 0 ? (
                <section className="flex flex-col gap-2" data-testid="tw-overview-tasks">
                  <h3 className="tw-overview-heading">
                    {t("task-workspace.overview_active_tasks_heading")}
                  </h3>
                  <div className="tw-overview-list">
                    {overviewOpenTasks.map(({ id, bucketKey, parentTitle }) => {
                      const summary = taskById.get(id);
                      const cached = getCachedTaskDetail(manager, id)?.detail.task;
                      const hydrated = hydratedTitles[id];
                      const title = summary?.title || cached?.title || hydrated?.title || resolveTitle(id);
                      const taskManager = summary?.manager || cached?.manager || hydrated?.manager || manager;
                      const updatedAt = summary?.updated_at || cached?.updated_at || hydrated?.updated_at;
                      const dir = !isDirectionScoped ? directionByTask.get(id) : undefined;

                      return (
                        <button
                          key={id}
                          type="button"
                          className="tw-overview-row"
                          data-testid={`tw-overview-task-${id}`}
                          onClick={() => onSelectTask(id, taskManager)}
                        >
                          <TaskStatusIndicator bucket={bucketKey} />
                          <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink" title={title}>
                            {title}
                          </span>
                          {parentTitle && (
                            <span className="tw-overview-parent">
                              {parentTitle}
                            </span>
                          )}
                          {dir && (
                            <Tag className="tw-tag-fit gap-1">
                              <Icon name="target" size={10} className="shrink-0 text-ink-3" />
                              <span className="truncate">{dir.label}</span>
                            </Tag>
                          )}
                          <span className="shrink-0 text-submeta text-ink-3 whitespace-nowrap">
                            {bucketLabel(bucketKey)}
                          </span>
                          {updatedAt && <When at={updatedAt} className="shrink-0 text-submeta text-ink-3" />}
                          <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                        </button>
                      );
                    })}
                  </div>
                </section>
              ) : (
                <div className="tw-panel-card" data-testid="tw-overview-empty">
                  <Empty
                    icon={isDirectionScoped ? "target" : "layers"}
                    title={isDirectionScoped ? t("task-workspace.overview_direction_empty_title") : t("task-workspace.empty_title")}
                    detail={t("task-workspace.overview_empty_hint")}
                  />
                </div>
              )}

              {/* Bound repositories strip for this scope */}
              {overviewRepositories.length > 0 && (
                <section className="flex flex-col gap-2" data-testid="tw-overview-repos">
                  <h3 className="tw-overview-heading">
                    {t("task-workspace.detail_repositories")}
                  </h3>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {overviewRepositories.map((repo) => (
                      <Tag key={repo.id} className="tw-tag-fit gap-1">
                        <Icon name="git" size={11} className="shrink-0 text-ink-3" />
                        <span className="truncate">{repo.label}</span>
                        {repo.count > 0 && (
                          <span className="text-ink-3 tabular-nums">{repo.count}</span>
                        )}
                      </Tag>
                    ))}
                  </div>
                </section>
              )}
            </div>
          )}
        </TabPanel>
      </div>
    </section>
  );
}
