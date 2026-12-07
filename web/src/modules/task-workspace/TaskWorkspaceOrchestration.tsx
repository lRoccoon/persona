// Task-level orchestration & causal trace panels rendered inside TaskWorkspaceDetailContext's
// `data-workspace-detail-anchor="p4-7"` seam (#19908 P4-7):
// - Hierarchy tree & parent set/detach (GET/PUT/DELETE /hierarchy/{task_id})
// - Split & Merge forms with validation, confirmation, and receipts (POST /tasks/{id}/split, /merge)
// - On-demand causal trace view with cycle/branch/truncation safety (GET /tasks/{id}/trace)
import { useCallback, useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { type TaskDetailsResponse } from "../../features/tasks";
import { formatDate, t } from "../../i18n";
import { credentialOwner, errorText } from "../../lib/api";
import { Button, PageLoading, toast } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { CheckMark } from "../../ui/CheckMark";
import { Icon } from "../../ui/icons";
import { TabPanel, Tabs } from "../../ui/Tabs";
import { Tag } from "../../views/assistant/parts";
import { settingsFieldClass, settingsInputClass } from "../../views/settings/SettingsParts";
import {
  buildCausalTraceView,
  detachWorkspaceTaskParent,
  fetchWorkspaceTaskTrace,
  mergeWorkspaceTasks,
  setWorkspaceTaskParent,
  splitWorkspaceTask,
  type WorkspaceHierarchy,
  type WorkspaceMergeResult,
  type WorkspaceSplitPriority,
  type WorkspaceSplitResult,
  type WorkspaceTaskTrace,
  type WorkspaceTraceEdgeSummary,
} from "./api";
import { useTaskTitleHydration } from "./useTaskTitleHydration";

export type OrchestrationTool = "hierarchy" | "split" | "merge" | "trace";

export interface CandidateTaskOption {
  id: string;
  title: string;
}

interface SplitChildDraft {
  key: number;
  title: string;
  notes: string;
  priority: WorkspaceSplitPriority;
  copyRepoLinks: boolean;
  afterIndices: number[];
  moveBlockerIds: string[];
}

function makeChildDraft(key: number): SplitChildDraft {
  return {
    key,
    title: "",
    notes: "",
    priority: "normal",
    copyRepoLinks: false,
    afterIndices: [],
    moveBlockerIds: [],
  };
}

function traceCauseKindLabel(kind: string): string {
  switch (kind) {
    case "task":
      return t("task-workspace.trace_kind_task");
    case "decision":
      return t("task-workspace.trace_kind_decision");
    case "gate":
      return t("task-workspace.trace_kind_gate");
    case "external_run":
      return t("task-workspace.trace_kind_external_run");
    default:
      return kind;
  }
}

function traceEventLabel(kind: string): string {
  switch (kind) {
    case "created":
      return t("task-workspace.trace_event_created");
    case "started":
      return t("task-workspace.trace_event_started");
    case "delivered":
      return t("task-workspace.trace_event_delivered");
    case "reopened":
      return t("task-workspace.trace_event_reopened");
    case "closed":
      return t("task-workspace.trace_event_closed");
    case "cancelled":
      return t("task-workspace.trace_event_cancelled");
    default:
      return kind;
  }
}

export interface OrchestrationDirectionInfo {
  id: string;
  label: string;
  onOpen?: () => void;
}

export function TaskWorkspaceOrchestration({
  taskId,
  manager,
  owner,
  detail,
  canWrite,
  hierarchy,
  candidateTasks,
  direction,
  explicitProjectLabel,
  parentFallbackTitle,
  subtaskSummary,
  subtasksBranch,
  resolveTitle,
  onOpenTask,
  onHierarchyChanged,
  onMutated,
}: {
  taskId: string;
  manager: string;
  owner: string;
  detail: TaskDetailsResponse;
  canWrite: boolean;
  hierarchy: WorkspaceHierarchy | null;
  candidateTasks: readonly CandidateTaskOption[];
  direction?: OrchestrationDirectionInfo;
  explicitProjectLabel?: string;
  parentFallbackTitle?: string;
  subtaskSummary?: { done: number; total: number };
  subtasksBranch?: ReactNode;
  resolveTitle: (id: string) => string;
  onOpenTask: (id: string, manager?: string) => void;
  onHierarchyChanged: (next: WorkspaceHierarchy) => void;
  onMutated: () => void;
}) {
  const [activeTool, setActiveTool] = useState<OrchestrationTool>("hierarchy");

  // Hierarchy editor state
  const [parentEditorOpen, setParentEditorOpen] = useState(false);
  const [parentPick, setParentPick] = useState("");
  const [parentCustom, setParentCustom] = useState("");
  const [hierarchyBusy, setHierarchyBusy] = useState(false);
  const [hierarchyError, setHierarchyError] = useState<string | null>(null);

  // Split form state
  const [splitChildren, setSplitChildren] = useState<SplitChildDraft[]>(() => [
    makeChildDraft(1),
    makeChildDraft(2),
  ]);
  const [nextChildKey, setNextChildKey] = useState(3);
  const [splitBusy, setSplitBusy] = useState(false);
  const [splitError, setSplitError] = useState<string | null>(null);
  const [splitReceipt, setSplitReceipt] = useState<WorkspaceSplitResult | null>(null);

  // Merge form state
  const [mergeSourcePick, setMergeSourcePick] = useState("");
  const [mergeSourceCustom, setMergeSourceCustom] = useState("");
  const [forceActiveAgent, setForceActiveAgent] = useState(false);
  const [mergeConfirming, setMergeConfirming] = useState(false);
  const [mergeBusy, setMergeBusy] = useState(false);
  const [mergeError, setMergeError] = useState<string | null>(null);
  const [mergeReceipt, setMergeReceipt] = useState<WorkspaceMergeResult | null>(null);

  // Causal trace state (on-demand)
  const [trace, setTrace] = useState<WorkspaceTaskTrace | null>(null);
  const [traceLoading, setTraceLoading] = useState(false);
  const [traceError, setTraceError] = useState<unknown>(null);
  const [traceReload, setTraceReload] = useState(0);

  // Reset transient panel state when switching tasks or scopes (Hierarchy tab stays default active).
  useEffect(() => {
    setActiveTool("hierarchy");
    setParentEditorOpen(false);
    setParentPick("");
    setParentCustom("");
    setHierarchyError(null);
    setSplitChildren([makeChildDraft(1), makeChildDraft(2)]);
    setNextChildKey(3);
    setSplitError(null);
    setSplitReceipt(null);
    setMergeSourcePick("");
    setMergeSourceCustom("");
    setForceActiveAgent(false);
    setMergeConfirming(false);
    setMergeError(null);
    setMergeReceipt(null);
    setTrace(null);
    setTraceError(null);
  }, [taskId, manager, owner]);

  // Sync parent selector default when hierarchy loads.
  useEffect(() => {
    const currentParent = hierarchy?.part_of?.trim() || "";
    setParentPick(currentParent);
  }, [hierarchy?.part_of]);

  // Load causal trace only when the user opens the Trace panel.
  useEffect(() => {
    if (activeTool !== "trace") return;
    const ac = new AbortController();
    setTraceLoading(true);
    setTraceError(null);
    fetchWorkspaceTaskTrace(taskId, { manager, signal: ac.signal, owner })
      .then((res) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setTrace(res);
        setTraceLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setTraceError(err);
        setTraceLoading(false);
      });
    return () => ac.abort();
  }, [activeTool, taskId, manager, owner, traceReload]);

  const traceTaskIds = useMemo(() => {
    if (!trace) return [];
    const ids: string[] = [];
    for (const n of trace.nodes) {
      if (n.kind === "task" && n.id !== taskId) ids.push(n.id);
    }
    return ids;
  }, [trace, taskId]);

  const { resolveTaskTitle: hydrateTraceTitle } = useTaskTitleHydration({
    taskIds: traceTaskIds,
    manager: trace?.manager || manager,
    owner,
  });

  const displayTaskTitle = useCallback(
    (id: string): string => {
      if (id === taskId) return detail.task.title || id;
      const fromParent = resolveTitle(id);
      if (fromParent && fromParent !== id) return fromParent;
      return hydrateTraceTitle(id, id);
    },
    [taskId, detail.task.title, resolveTitle, hydrateTraceTitle],
  );

  const otherTasks = useMemo(
    () => candidateTasks.filter((opt) => opt.id !== taskId),
    [candidateTasks, taskId],
  );

  const activeGates = useMemo(
    () => (detail.gates ?? []).filter((g) => g.state === "active"),
    [detail.gates],
  );

  // the tools' tab bar names the panel it shows and the panel its tab (ui/Tabs.tsx)
  const toolBase = useId();
  const selectTool = (tool: OrchestrationTool) => {
    setActiveTool(tool);
    setHierarchyError(null);
    setSplitError(null);
    setMergeError(null);
    setMergeConfirming(false);
  };

  // ── Hierarchy actions ──────────────────────────────────────
  const currentParentId = hierarchy?.part_of?.trim() || "";
  const effectiveParentInput = (parentCustom.trim() || parentPick.trim()).trim();
  const parentEditorShown = parentEditorOpen || Boolean(hierarchyError);

  const handleSaveParent = async () => {
    if (!canWrite || hierarchyBusy) return;
    if (!effectiveParentInput) {
      setHierarchyError(t("task-workspace.hierarchy_parent_required"));
      return;
    }
    if (effectiveParentInput === taskId) {
      setHierarchyError(t("task-workspace.hierarchy_self_loop_error"));
      return;
    }
    setHierarchyBusy(true);
    setHierarchyError(null);
    try {
      const link = await setWorkspaceTaskParent(taskId, effectiveParentInput, { manager, owner });
      if (credentialOwner() !== owner) return;
      onHierarchyChanged({
        task_id: link.task_id,
        part_of: link.part_of,
        children: hierarchy?.children ?? [],
        ...(hierarchy?.child_items ? { child_items: hierarchy.child_items } : {}),
      });
      setParentCustom("");
      setParentEditorOpen(false);
      toast(t("task-workspace.hierarchy_parent_saved"), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setHierarchyError(errorText(err));
      setParentEditorOpen(true);
    } finally {
      setHierarchyBusy(false);
    }
  };

  const handleDetachParent = async () => {
    if (!canWrite || hierarchyBusy || !currentParentId) return;
    setHierarchyBusy(true);
    setHierarchyError(null);
    try {
      const link = await detachWorkspaceTaskParent(taskId, { manager, owner });
      if (credentialOwner() !== owner) return;
      onHierarchyChanged({
        task_id: link.task_id,
        part_of: "",
        children: hierarchy?.children ?? [],
        ...(hierarchy?.child_items ? { child_items: hierarchy.child_items } : {}),
      });
      setParentPick("");
      setParentCustom("");
      setParentEditorOpen(false);
      toast(t("task-workspace.hierarchy_parent_detached"), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setHierarchyError(errorText(err));
      setParentEditorOpen(true);
    } finally {
      setHierarchyBusy(false);
    }
  };

  // ── Split actions ──────────────────────────────────────────
  const updateChild = (idx: number, patch: Partial<SplitChildDraft>) => {
    setSplitChildren((prev) => prev.map((c, i) => (i === idx ? { ...c, ...patch } : c)));
    setSplitError(null);
  };

  const toggleAfterIndex = (childIdx: number, depIdx: number) => {
    setSplitChildren((prev) =>
      prev.map((c, i) => {
        if (i !== childIdx) return c;
        const has = c.afterIndices.includes(depIdx);
        return {
          ...c,
          afterIndices: has
            ? c.afterIndices.filter((x) => x !== depIdx)
            : [...c.afterIndices, depIdx].sort((a, b) => a - b),
        };
      }),
    );
  };

  const toggleMoveBlocker = (childIdx: number, blockerId: string) => {
    setSplitChildren((prev) =>
      prev.map((c, i) => {
        if (i !== childIdx) return c;
        const has = c.moveBlockerIds.includes(blockerId);
        return {
          ...c,
          moveBlockerIds: has
            ? c.moveBlockerIds.filter((x) => x !== blockerId)
            : [...c.moveBlockerIds, blockerId],
        };
      }),
    );
  };

  const addSplitChild = () => {
    setSplitChildren((prev) => [...prev, makeChildDraft(nextChildKey)]);
    setNextChildKey((k) => k + 1);
  };

  const removeSplitChild = (idx: number) => {
    if (splitChildren.length <= 1) return;
    setSplitChildren((prev) =>
      prev
        .filter((_, i) => i !== idx)
        .map((c) => ({
          ...c,
          afterIndices: c.afterIndices
            .filter((dep) => dep !== idx)
            .map((dep) => (dep > idx ? dep - 1 : dep)),
        })),
    );
  };

  const handleSubmitSplit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!canWrite || splitBusy) return;
    const trimmed = splitChildren.map((c) => ({ ...c, title: c.title.trim() }));
    if (trimmed.length === 0 || trimmed.some((c) => !c.title)) {
      setSplitError(t("task-workspace.split_titles_required"));
      return;
    }
    setSplitBusy(true);
    setSplitError(null);
    try {
      const res = await splitWorkspaceTask(
        taskId,
        {
          children: trimmed.map((c) => ({
            title: c.title,
            ...(c.notes.trim() ? { notes: c.notes.trim() } : {}),
            priority: c.priority,
            ...(c.afterIndices.length > 0 ? { after_indices: c.afterIndices } : {}),
            ...(c.moveBlockerIds.length > 0 ? { move_blocker_ids: c.moveBlockerIds } : {}),
            ...(c.copyRepoLinks ? { copy_repo_links: true } : {}),
          })),
        },
        { manager, owner },
      );
      if (credentialOwner() !== owner) return;
      setSplitReceipt(res);
      const nextChildIds = [...(hierarchy?.children ?? [])];
      for (const ch of res.children) {
        if (!nextChildIds.includes(ch.id)) nextChildIds.push(ch.id);
      }
      onHierarchyChanged({
        task_id: taskId,
        part_of: hierarchy?.part_of ?? "",
        children: nextChildIds,
        ...(hierarchy?.parent ? { parent: hierarchy.parent } : {}),
        ...(hierarchy?.child_items
          ? {
              child_items: [
                ...hierarchy.child_items,
                ...res.children
                  .filter((ch) => !hierarchy.child_items?.some((existing) => existing.id === ch.id))
                  .map((ch) => ({
                    id: ch.id as never,
                    manager: manager as never,
                    title: ch.title as never,
                    phase: "idle" as const,
                    updated_at: new Date().toISOString(),
                  })),
              ],
            }
          : {}),
      });
      setSplitChildren([makeChildDraft(nextChildKey), makeChildDraft(nextChildKey + 1)]);
      setNextChildKey((k) => k + 2);
      toast(t("task-workspace.split_succeeded", { count: res.children.length }), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setSplitError(errorText(err));
    } finally {
      setSplitBusy(false);
    }
  };

  // ── Merge actions ──────────────────────────────────────────
  const effectiveMergeSource = (mergeSourceCustom.trim() || mergeSourcePick.trim()).trim();

  const handleRequestMergeConfirm = () => {
    if (!effectiveMergeSource) {
      setMergeError(t("task-workspace.merge_source_required"));
      return;
    }
    if (effectiveMergeSource === taskId) {
      setMergeError(t("task-workspace.merge_self_error"));
      return;
    }
    setMergeError(null);
    setMergeConfirming(true);
  };

  const handleConfirmMerge = async () => {
    if (!canWrite || mergeBusy || !effectiveMergeSource || effectiveMergeSource === taskId) return;
    setMergeBusy(true);
    setMergeError(null);
    try {
      const res = await mergeWorkspaceTasks(
        taskId,
        {
          source_id: effectiveMergeSource,
          ...(forceActiveAgent ? { force_with_active_agent: true } : {}),
        },
        { manager, owner },
      );
      if (credentialOwner() !== owner) return;
      setMergeReceipt(res);
      setMergeConfirming(false);
      setMergeSourcePick("");
      setMergeSourceCustom("");
      setForceActiveAgent(false);
      if (res.reparented_children.length > 0) {
        const mergedChildren = [...(hierarchy?.children ?? [])];
        for (const cid of res.reparented_children) {
          if (!mergedChildren.includes(cid)) mergedChildren.push(cid);
        }
        onHierarchyChanged({
          task_id: taskId,
          part_of: hierarchy?.part_of ?? "",
          children: mergedChildren,
        });
      }
      toast(t("task-workspace.merge_succeeded"), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setMergeConfirming(false);
      setMergeError(errorText(err));
    } finally {
      setMergeBusy(false);
    }
  };

  // ── Trace view projection ──────────────────────────────────
  const traceView = useMemo(() => (trace ? buildCausalTraceView(trace) : null), [trace]);

  const renderCauseLink = (edge: WorkspaceTraceEdgeSummary) => {
    const isTaskCause = edge.cause.kind === "task";
    const label = isTaskCause ? displayTaskTitle(edge.cause.id) : edge.cause.id;
    return (
      <span
        key={edge.key}
        className="inline-flex flex-wrap items-center gap-1"
        data-testid="tw-trace-edge"
        data-cycle={edge.isCycle ? "true" : "false"}
      >
        <span className="text-submeta text-ink-3">←</span>
        {isTaskCause && edge.cause.id !== taskId ? (
          <button
            type="button"
            className="tw-context-link tw-max-link-md"
            onClick={() => onOpenTask(edge.cause.id, trace?.manager || manager)}
          >
            <span className="text-ink-3">{traceCauseKindLabel(edge.cause.kind)}:</span>
            <span className="truncate">{label}</span>
          </button>
        ) : (
          <Tag className="tw-max-link-md gap-1 overflow-hidden">
            <span className="text-ink-3">{traceCauseKindLabel(edge.cause.kind)}:</span>
            <span className="truncate">{label}</span>
          </Tag>
        )}
        {edge.isCycle && (
          <span className="tw-chip" data-tone="attention" data-testid="tw-trace-cycle-badge">
            {t("task-workspace.trace_cycle_badge")}
          </span>
        )}
        {edge.isShared && !edge.isCycle && (
          <span className="tw-chip" data-tone="ai">
            {t("task-workspace.trace_branch_badge")}
          </span>
        )}
      </span>
    );
  };

  const availableTabs: { id: OrchestrationTool; label: string; testId: string }[] = [
    { id: "hierarchy", label: t("task-workspace.orch_hierarchy"), testId: "tw-orch-btn-hierarchy" },
    ...(canWrite
      ? [
          { id: "split" as const, label: t("task-workspace.orch_split"), testId: "tw-orch-btn-split" },
          { id: "merge" as const, label: t("task-workspace.orch_merge"), testId: "tw-orch-btn-merge" },
        ]
      : []),
    { id: "trace", label: t("task-workspace.orch_trace"), testId: "tw-orch-btn-trace" },
  ];
  const effectiveTool: OrchestrationTool = availableTabs.some((tab) => tab.id === activeTool)
    ? activeTool
    : "hierarchy";

  return (
    <div className="tw-orch-root" data-testid="tw-detail-orchestration">
      <div className="tw-relations-header">
        <span className="inline-flex items-center gap-2 text-submeta font-semibold tracking-wide text-ink-3">
          <span>{t("task-workspace.detail_relations_heading")}</span>
          {subtaskSummary && subtaskSummary.total > 0 && (
            <span className="font-normal tabular-nums text-ink-3">
              {t("task-workspace.detail_subtasks_heading", {
                done: subtaskSummary.done,
                total: subtaskSummary.total,
              })}
            </span>
          )}
        </span>
      </div>
      <Tabs
        idBase={toolBase}
        label={t("task-workspace.orch_toolbar_label")}
        value={effectiveTool}
        onChange={selectTool}
        items={availableTabs.map((tab) => ({ id: tab.id, label: tab.label, testId: tab.testId }))}
      />

      {/* 1. Unified Hierarchy Tree (Default active: Direction -> Parent -> Current -> Subtasks + quick-add) */}
      {effectiveTool === "hierarchy" && (
        <TabPanel idBase={toolBase} id="hierarchy" className="tw-orch-panel" data-testid="tw-hierarchy-panel">
          {explicitProjectLabel && (
            <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-3" data-testid="tw-detail-project">
              <span>{t("task-workspace.detail_kb_project")}</span>
              <Tag className="max-w-full gap-1 overflow-hidden">
                <Icon name="folder" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{explicitProjectLabel}</span>
              </Tag>
            </div>
          )}

          <div className="tw-hierarchy-tree" aria-label={t("task-workspace.hierarchy_tree_label")}>
            {/* Level 0: Direction (clickable to open direction workspace when in workspace scope) */}
            {direction && (
              <div className="tw-hierarchy-row" data-depth="0" data-testid="tw-detail-direction">
                {direction.onOpen ? (
                  <button
                    type="button"
                    data-testid="tw-detail-direction-btn"
                    title={t("task-workspace.open_direction_workspace", { direction: direction.label })}
                    onClick={direction.onOpen}
                    className="tw-context-link max-w-full"
                  >
                    <Icon name="target" size={12} className="shrink-0 text-accent-ink" />
                    <span className="truncate">{direction.label}</span>
                    <Icon name="chevronRight" size={10} className="shrink-0 text-ink-3" />
                  </button>
                ) : (
                  <Tag className="max-w-full gap-1 overflow-hidden">
                    <Icon name="target" size={12} className="shrink-0 text-ink-3" />
                    <span className="truncate">{direction.label}</span>
                  </Tag>
                )}
              </div>
            )}

            {/* Level 1: Parent task (with lightweight collapsible parent editor when canWrite) */}
            <div
              className="tw-hierarchy-parent-wrap"
              data-depth={direction ? "1" : "0"}
            >
              <div className="tw-hierarchy-row">
                {direction && <Icon name="cornerDownRight" size={11} className="shrink-0 text-ink-3" />}
                {currentParentId ? (
                  <span className="inline-flex min-w-0 flex-1 items-center gap-1.5" data-testid="tw-detail-parent">
                    <span className="shrink-0 text-submeta text-ink-3">{t("task-workspace.detail_parent")}</span>
                    <button
                      type="button"
                      className="tw-inline-link font-medium"
                      onClick={() => onOpenTask(currentParentId, hierarchy?.parent?.manager || manager)}
                    >
                      <Icon name="layers" size={12} className="shrink-0" />
                      <span className="truncate">{displayTaskTitle(currentParentId)}</span>
                    </button>
                  </span>
                ) : parentFallbackTitle ? (
                  <span className="inline-flex min-w-0 flex-1 items-center gap-1.5 text-ink-2" data-testid="tw-detail-parent">
                    <span className="shrink-0 text-submeta text-ink-3">{t("task-workspace.detail_parent")}</span>
                    <Icon name="layers" size={12} className="shrink-0 text-ink-3" />
                    <span className="truncate">{parentFallbackTitle}</span>
                  </span>
                ) : (
                  <span className="min-w-0 flex-1 text-submeta text-ink-3">
                    {t("task-workspace.hierarchy_no_parent")}
                  </span>
                )}
              </div>

              {canWrite && (
                <div className="tw-hierarchy-parent-details">
                  <DisclosureHeader
                    className="tw-hierarchy-parent-trigger"
                    testId="tw-hierarchy-edit-parent-trigger"
                    open={parentEditorShown}
                    onToggle={() => {
                      // closing it puts away what went wrong with it too; the error would otherwise hold it open
                      if (parentEditorShown) setHierarchyError(null);
                      setParentEditorOpen(!parentEditorShown);
                    }}
                  >
                    {currentParentId
                      ? t("task-workspace.hierarchy_edit_parent")
                      : t("task-workspace.hierarchy_set_parent")}
                  </DisclosureHeader>
                  <DisclosureBody open={parentEditorShown} className="mt-2 flex flex-col gap-2 rounded-control border border-line bg-inset p-2.5">
                    <label className="text-submeta font-medium text-ink-2">
                      {t("task-workspace.hierarchy_change_parent")}
                    </label>
                    <div className="flex flex-wrap items-center gap-2">
                      <select
                        aria-label={t("task-workspace.hierarchy_pick_parent")}
                        data-testid="tw-hierarchy-parent-select"
                        value={parentPick}
                        onChange={(e) => {
                          setParentPick(e.target.value);
                          setParentCustom("");
                          setHierarchyError(null);
                        }}
                        className={`${settingsFieldClass} flex-1`}
                      >
                        <option value="">{t("task-workspace.choose_parent_placeholder")}</option>
                        {otherTasks.map((opt) => (
                          <option key={opt.id} value={opt.id}>
                            {opt.title}
                          </option>
                        ))}
                      </select>
                      <input
                        type="text"
                        value={parentCustom}
                        onChange={(e) => {
                          setParentCustom(e.target.value);
                          setHierarchyError(null);
                        }}
                        placeholder={t("task-workspace.task_id_placeholder")}
                        aria-label={t("task-workspace.task_id_placeholder")}
                        data-testid="tw-hierarchy-parent-input"
                        className={`${settingsFieldClass} w-36`}
                      />
                    </div>

                    {hierarchyError && (
                      <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-hierarchy-error">
                        {hierarchyError}
                      </p>
                    )}

                    <div className="flex flex-wrap items-center justify-between gap-2">
                      {currentParentId ? (
                        <Button
                          tone="quiet"
                          size="sm"
                          busy={hierarchyBusy}
                          testId="tw-hierarchy-detach"
                          onClick={handleDetachParent}
                        >
                          {t("task-workspace.hierarchy_detach_parent")}
                        </Button>
                      ) : (
                        <span />
                      )}
                      <Button
                        tone="primary"
                        size="sm"
                        busy={hierarchyBusy}
                        testId="tw-hierarchy-save"
                        onClick={handleSaveParent}
                      >
                        {t("task-workspace.hierarchy_save_parent")}
                      </Button>
                    </div>
                  </DisclosureBody>
                </div>
              )}
            </div>

            {/* Level 2: Current Task (highlighted) */}
            <div
              className="tw-hierarchy-row tw-hierarchy-current"
              data-depth={direction ? "2" : "1"}
              data-current="true"
            >
              <Icon name="cornerDownRight" size={12} className="shrink-0 text-accent-ink" />
              <span className="min-w-0 truncate font-medium text-ink">{detail.task.title}</span>
              <span className="tw-chip" data-tone="ai">
                {t("task-workspace.trace_current_badge")}
              </span>
            </div>

            {/* Level 3: Subtasks branch (active rows + folded completed + inline quick-add) */}
            {subtasksBranch && (
              <div className="tw-hierarchy-children-indent" data-depth={direction ? "3" : "2"}>
                {subtasksBranch}
              </div>
            )}
          </div>
        </TabPanel>
      )}

      {/* 2. Split Task Form */}
      {effectiveTool === "split" && canWrite && (
        <TabPanel idBase={toolBase} id="split" className="tw-orch-panel" data-testid="tw-split-panel">
          <p className="text-submeta text-ink-2">{t("task-workspace.split_description")}</p>

          {splitReceipt && (
            <div className="tw-receipt" data-tone="green" data-testid="tw-split-receipt">
              <div className="flex items-center justify-between gap-2">
                <span className="text-meta font-semibold text-ink">
                  {t("task-workspace.split_receipt_summary", {
                    count: splitReceipt.children.length,
                    blockers: splitReceipt.moved_blockers,
                  })}
                </span>
                <Button tone="quiet" size="sm" onClick={() => setSplitReceipt(null)}>
                  {t("task-workspace.dismiss")}
                </Button>
              </div>
              <div className="mt-2 flex flex-wrap gap-1.5">
                {splitReceipt.children.map((child) => (
                  <button
                    key={child.id}
                    type="button"
                    className="tw-context-link"
                    data-testid={`tw-split-created-${child.id}`}
                    onClick={() => onOpenTask(child.id, manager)}
                  >
                    <span className="truncate tw-max-link-md">{child.title}</span>
                  </button>
                ))}
              </div>
            </div>
          )}

          <form onSubmit={handleSubmitSplit} className="flex flex-col gap-2.5">
            {splitChildren.map((child, idx) => (
              <div
                key={child.key}
                className="tw-subcard flex flex-col gap-2"
                data-testid={`tw-split-child-${idx}`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-submeta font-medium text-ink-2">
                    {t("task-workspace.split_child_heading", { index: idx + 1 })}
                  </span>
                  {splitChildren.length > 1 && (
                    <Button tone="quiet" size="sm" onClick={() => removeSplitChild(idx)}>
                      {t("task-workspace.remove")}
                    </Button>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="text"
                    value={child.title}
                    onChange={(e) => updateChild(idx, { title: e.target.value })}
                    placeholder={t("task-workspace.split_child_title_placeholder")}
                    aria-label={t("task-workspace.split_child_title_placeholder")}
                    data-testid={`tw-split-title-${idx}`}
                    className={`${settingsFieldClass} flex-1`}
                  />
                  <select
                    aria-label={t("task-workspace.split_priority_label")}
                    value={child.priority}
                    onChange={(e) => updateChild(idx, { priority: e.target.value as WorkspaceSplitPriority })}
                    className={`${settingsFieldClass} w-28`}
                  >
                    <option value="high">{t("task-workspace.priority_high")}</option>
                    <option value="normal">{t("task-workspace.priority_normal")}</option>
                    <option value="low">{t("task-workspace.priority_low")}</option>
                  </select>
                </div>

                <input
                  type="text"
                  value={child.notes}
                  onChange={(e) => updateChild(idx, { notes: e.target.value })}
                  placeholder={t("task-workspace.split_child_notes_placeholder")}
                  aria-label={t("task-workspace.split_child_notes_placeholder")}
                  className={settingsInputClass}
                />

                <div className="flex flex-wrap items-center gap-3 text-submeta text-ink-2">
                  <label className="flex cursor-pointer items-center gap-1.5">
                    <input
                      type="checkbox"
                      checked={child.copyRepoLinks}
                      onChange={(e) => updateChild(idx, { copyRepoLinks: e.target.checked })}
                      data-testid={`tw-split-copy-links-${idx}`}
                      className="tw-check-input sr-only"
                    />
                    <CheckMark on={child.copyRepoLinks} className="tw-check-mark" />
                    <span>{t("task-workspace.split_copy_repo_links")}</span>
                  </label>

                  {idx > 0 && (
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-ink-3">{t("task-workspace.split_after_label")}</span>
                      {splitChildren.slice(0, idx).map((prevChild, depIdx) => (
                        <label key={prevChild.key} className="flex cursor-pointer items-center gap-1">
                          <input
                            type="checkbox"
                            checked={child.afterIndices.includes(depIdx)}
                            onChange={() => toggleAfterIndex(idx, depIdx)}
                            data-testid={`tw-split-after-${idx}-${depIdx}`}
                            className="tw-check-input sr-only"
                          />
                          <CheckMark on={child.afterIndices.includes(depIdx)} className="tw-check-mark" />
                          <span>#{depIdx + 1}</span>
                        </label>
                      ))}
                    </div>
                  )}
                </div>

                {activeGates.length > 0 && (
                  <div className="flex flex-wrap items-center gap-2 text-submeta text-ink-2">
                    <span className="text-ink-3">{t("task-workspace.split_move_blockers")}</span>
                    {activeGates.map((gate) => (
                      <label key={gate.id} className="flex cursor-pointer items-center gap-1">
                        <input
                          type="checkbox"
                          checked={child.moveBlockerIds.includes(gate.id)}
                          onChange={() => toggleMoveBlocker(idx, gate.id)}
                          className="tw-check-input sr-only"
                        />
                        <CheckMark on={child.moveBlockerIds.includes(gate.id)} className="tw-check-mark" />
                        <span className="truncate tw-max-link-xs">{gate.target || gate.id}</span>
                      </label>
                    ))}
                  </div>
                )}
              </div>
            ))}

            {splitError && (
              <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-split-error">
                {splitError}
              </p>
            )}

            <div className="flex flex-wrap items-center justify-between gap-2">
              <Button tone="quiet" size="sm" icon="plus" testId="tw-split-add-child" onClick={addSplitChild}>
                {t("task-workspace.split_add_child")}
              </Button>
              <Button tone="primary" size="sm" type="submit" busy={splitBusy} testId="tw-split-submit">
                {t("task-workspace.split_submit", { count: splitChildren.length })}
              </Button>
            </div>
          </form>
        </TabPanel>
      )}

      {/* 3. Merge Task Form */}
      {effectiveTool === "merge" && canWrite && (
        <TabPanel idBase={toolBase} id="merge" className="tw-orch-panel" data-testid="tw-merge-panel">
          <p className="text-submeta text-ink-2">{t("task-workspace.merge_description")}</p>

          {mergeReceipt && (
            <div className="tw-receipt" data-tone="green" data-testid="tw-merge-receipt">
              <div className="flex items-center justify-between gap-2">
                <span className="text-meta font-semibold text-ink">
                  {t("task-workspace.merge_receipt_summary", {
                    children: mergeReceipt.reparented_children.length,
                    blockers: mergeReceipt.transferred_blockers,
                    links: mergeReceipt.transferred_links,
                  })}
                </span>
                <Button tone="quiet" size="sm" onClick={() => setMergeReceipt(null)}>
                  {t("task-workspace.dismiss")}
                </Button>
              </div>
              {mergeReceipt.reparented_children.length > 0 && (
                <div className="mt-2 flex flex-wrap gap-1.5">
                  {mergeReceipt.reparented_children.map((cid) => (
                    <button
                      key={cid}
                      type="button"
                      className="tw-context-link"
                      onClick={() => onOpenTask(cid, manager)}
                    >
                      <span className="truncate tw-max-link-sm">{displayTaskTitle(cid)}</span>
                    </button>
                  ))}
                </div>
              )}
            </div>
          )}

          <div className="flex flex-col gap-2">
            <label className="text-submeta font-medium text-ink-2">
              {t("task-workspace.merge_source_label")}
            </label>
            <div className="flex flex-wrap items-center gap-2">
              <select
                aria-label={t("task-workspace.merge_source_label")}
                data-testid="tw-merge-source-select"
                value={mergeSourcePick}
                onChange={(e) => {
                  setMergeSourcePick(e.target.value);
                  setMergeSourceCustom("");
                  setMergeConfirming(false);
                  setMergeError(null);
                }}
                className={`${settingsFieldClass} flex-1`}
              >
                <option value="">{t("task-workspace.merge_source_placeholder")}</option>
                {otherTasks.map((opt) => (
                  <option key={opt.id} value={opt.id}>
                    {opt.title}
                  </option>
                ))}
              </select>
              <input
                type="text"
                value={mergeSourceCustom}
                onChange={(e) => {
                  setMergeSourceCustom(e.target.value);
                  setMergeConfirming(false);
                  setMergeError(null);
                }}
                placeholder={t("task-workspace.task_id_placeholder")}
                aria-label={t("task-workspace.task_id_placeholder")}
                data-testid="tw-merge-source-input"
                className={`${settingsFieldClass} w-36`}
              />
            </div>

            <label className="flex cursor-pointer items-center gap-1.5 text-submeta text-ink-2">
              <input
                type="checkbox"
                checked={forceActiveAgent}
                onChange={(e) => setForceActiveAgent(e.target.checked)}
                data-testid="tw-merge-force"
                className="tw-check-input sr-only"
              />
              <CheckMark on={forceActiveAgent} className="tw-check-mark" />
              <span>{t("task-workspace.merge_force_active_agent")}</span>
            </label>

            {mergeError && (
              <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-merge-error">
                {mergeError}
              </p>
            )}

            {mergeConfirming ? (
              <div className="tw-alert-banner flex flex-col gap-2" data-tone="attention" data-testid="tw-merge-confirm-box">
                <p className="text-submeta text-ink">
                  {t("task-workspace.merge_confirm_body", {
                    source: displayTaskTitle(effectiveMergeSource),
                    target: detail.task.title,
                  })}
                </p>
                <div className="flex flex-wrap justify-end gap-2">
                  <Button tone="quiet" size="sm" onClick={() => setMergeConfirming(false)}>
                    {t("task-workspace.cancel")}
                  </Button>
                  <Button
                    tone="danger"
                    size="sm"
                    busy={mergeBusy}
                    testId="tw-merge-confirm-btn"
                    onClick={handleConfirmMerge}
                  >
                    {t("task-workspace.merge_confirm_action")}
                  </Button>
                </div>
              </div>
            ) : (
              <div className="flex justify-end">
                <Button
                  tone="secondary"
                  size="sm"
                  testId="tw-merge-request-btn"
                  onClick={handleRequestMergeConfirm}
                >
                  {t("task-workspace.merge_review_action")}
                </Button>
              </div>
            )}
          </div>
        </TabPanel>
      )}

      {/* 4. Causal Trace View */}
      {effectiveTool === "trace" && (
        <TabPanel idBase={toolBase} id="trace" className="tw-orch-panel" data-testid="tw-trace-panel">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-meta font-semibold text-ink">{t("task-workspace.trace_title")}</span>
              {traceView && (
                <span className="text-submeta text-ink-3 tabular-nums">
                  {t("task-workspace.trace_stats", {
                    nodes: traceView.nodeCount,
                    edges: traceView.edgeCount,
                  })}
                </span>
              )}
              {traceView && traceView.cycleEdges.length > 0 && (
                <span className="tw-chip" data-tone="attention" data-testid="tw-trace-has-cycles">
                  {t("task-workspace.trace_cycles_detected", { count: traceView.cycleEdges.length })}
                </span>
              )}
            </div>
            <Button
              tone="quiet"
              size="sm"
              icon="retry"
              testId="tw-trace-refresh"
              onClick={() => setTraceReload((n) => n + 1)}
            >
              {t("task-workspace.refresh")}
            </Button>
          </div>

          {traceLoading && !trace ? (
            <PageLoading className="h-24" />
          ) : traceError ? (
            <div className="flex flex-col items-center gap-2 py-4 text-center" role="alert">
              <p className="text-submeta text-ink-2">{errorText(traceError)}</p>
              <Button tone="secondary" size="sm" icon="retry" onClick={() => setTraceReload((n) => n + 1)}>
                {t("task-workspace.retry")}
              </Button>
            </div>
          ) : !traceView ? null : (
            <div className="flex flex-col gap-2.5">
              {traceView.truncated && (
                <p
                  role="status"
                  className="tw-alert-banner"
                  data-tone="attention"
                  data-testid="tw-trace-truncated"
                >
                  {t("task-workspace.trace_truncated_notice")}
                </p>
              )}

              {traceView.edgeCount === 0 && (
                <p className="text-submeta text-ink-3" data-testid="tw-trace-empty-causes">
                  {t("task-workspace.trace_no_upstream")}
                </p>
              )}

              <ol className="flex flex-col gap-2">
                {traceView.layers.map((layer) => (
                  <li key={layer.depth} className="tw-trace-layer" data-depth={layer.depth}>
                    <div className="text-submeta font-medium text-ink-3">
                      {layer.depth === 0
                        ? t("task-workspace.trace_depth_root")
                        : t("task-workspace.trace_depth_upstream", { depth: layer.depth })}
                    </div>
                    <div className="mt-1.5 flex flex-col gap-2">
                      {layer.nodes.map((item) => {
                        const isTask = item.node.kind === "task";
                        const label = isTask ? displayTaskTitle(item.node.id) : item.node.id;
                        const events = item.node.events ?? [];
                        const edgesByEvent = new Map<number, WorkspaceTraceEdgeSummary[]>();
                        for (const edge of item.outgoingCauses) {
                          const list = edgesByEvent.get(edge.event_index);
                          if (list) list.push(edge);
                          else edgesByEvent.set(edge.event_index, [edge]);
                        }
                        return (
                          <div
                            key={item.key}
                            className="tw-trace-node"
                            data-testid="tw-trace-node"
                            data-node-kind={item.node.kind}
                            data-node-id={item.node.id}
                            data-root={item.isRoot ? "true" : "false"}
                          >
                            <div className="flex flex-wrap items-center justify-between gap-1.5">
                              <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
                                <span className="tw-chip" data-tone={isTask ? "ai" : "muted"}>
                                  {traceCauseKindLabel(item.node.kind)}
                                </span>
                                {isTask && !item.isRoot ? (
                                  <button
                                    type="button"
                                    className="tw-inline-link truncate text-left text-meta font-medium"
                                    data-testid={`tw-trace-jump-${item.node.id}`}
                                    onClick={() => onOpenTask(item.node.id, trace?.manager || manager)}
                                  >
                                    {label}
                                  </button>
                                ) : (
                                  <span className="truncate text-meta font-medium text-ink">{label}</span>
                                )}
                                {item.isRoot && (
                                  <span className="tw-chip" data-tone="green">
                                    {t("task-workspace.trace_current_badge")}
                                  </span>
                                )}
                                {item.downstreamCount > 1 && (
                                  <span className="tw-chip" data-tone="ai">
                                    {t("task-workspace.trace_shared_count", { count: item.downstreamCount })}
                                  </span>
                                )}
                              </div>
                            </div>

                            {events.length > 0 ? (
                              <ul className="mt-1.5 flex flex-col gap-1 border-l border-line pl-2.5">
                                {events.map((ev, evIdx) => {
                                  const evEdges = edgesByEvent.get(evIdx) ?? [];
                                  return (
                                    <li key={`${ev.kind}-${ev.at}-${evIdx}`} className="flex flex-col gap-1">
                                      <div className="flex flex-wrap items-baseline justify-between gap-2 text-submeta">
                                        <span className="font-medium text-ink-2">{traceEventLabel(ev.kind)}</span>
                                        <span className="text-ink-3 tabular-nums">
                                          {formatDate(ev.at, { dateStyle: "medium", timeStyle: "short" })}
                                        </span>
                                      </div>
                                      {evEdges.length > 0 && (
                                        <div className="flex flex-wrap items-center gap-1">
                                          {evEdges.map((edge) => renderCauseLink(edge))}
                                        </div>
                                      )}
                                    </li>
                                  );
                                })}
                              </ul>
                            ) : item.outgoingCauses.length > 0 ? (
                              <div className="mt-1.5 flex flex-wrap items-center gap-1">
                                {item.outgoingCauses.map((edge) => renderCauseLink(edge))}
                              </div>
                            ) : isTask && !item.isRoot ? (
                              <p className="mt-1 text-submeta text-ink-3">
                                {traceView.truncated
                                  ? t("task-workspace.trace_node_truncated")
                                  : t("task-workspace.trace_node_no_timeline")}
                              </p>
                            ) : null}
                          </div>
                        );
                      })}
                    </div>
                  </li>
                ))}
              </ol>
            </div>
          )}
        </TabPanel>
      )}
    </div>
  );
}
