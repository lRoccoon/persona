// Independent cold-read Core Task detail view (#19908, P2-9 / P4-14b todos_v2 alignment).
// Fetches GET /api/v1/tasks/{id} and GET /api/v1/tasks/{id}/timeline by (manager, id),
// even when the flat list does not contain the task. Only strict `404 task_not_found`
// reports a deleted task; offline / transient / 409 errors preserve the URL and offer Retry.
// Aligned with todos_v2: sticky top bar with breadcrumb + streamlined primary CTA & overflow menu,
// deprecated "mark seen" removed, single-assistant name hidden, reading-first title/notes, and
// progressive disclosure for empty secondary sections.

import { Suspense, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { TaskDetailSlot } from "../../core/TasksSlots";
import { formatDate, t } from "../../i18n";
import { ApiError, credentialOwner, errorText, getToken, subscribeCredentialOwner } from "../../lib/api";
import { ago, safeWebURL } from "../../lib/format";
import { openFromPage } from "../../lib/handoff";
import { lazyPage } from "../../lib/lazy-page";
import { defaultManager } from "../../lib/manager-choice";
import { multiManager, useRoster } from "../../lib/managers";
import {
  deleteExternalBinding,
  listExternalBindings,
  saveExternalBinding,
  type ExternalBinding,
} from "../../features/external-sources/api";
import { itemRoute } from "../../lib/inbox";
import { href, navigate, onLinkClick } from "../../lib/router";
import { composing } from "../../lib/send-history";
import { todoStageIndex } from "../../lib/todo-stage";
import { useStore } from "../../lib/store";
import { askOptions, askTake, openAsk, type AskResponse, type Todo, type TodoAgent, type TodoImage } from "../../lib/todos";
import { HandoverDialog } from "../../features/todos/dialogs/lazy-dialogs";
import { Button, cx, Dialog, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import { AttachmentTray } from "../../ui/AttachmentTray";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon, type IconName } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import type { MenuItem } from "../../ui/menu-model";
import { RepositoryMark } from "../../ui/RepositoryMark";
import { TodoStageBar } from "../TodoStageBar";
import "./task-detail.css";
import {
  acceptTask,
  addTaskGate,
  addTaskLink,
  answerTaskAsk,
  applyTaskWrittenToCache,
  clearTaskExternalRun,
  deleteTask,
  dismissTaskDecision,
  doneCheckTask,
  editTask,
  getCachedTaskDetail,
  isTaskManagerOfflineError,
  isTaskNotFoundError,
  isTasksContractsUnavailableError,
  isTerminalTaskPhase,
  parseCoreTaskPhase,
  parseTaskExternalRunStatus,
  putTaskExternalRun,
  readTaskDetail,
  readTaskImageBlob,
  readTaskTimeline,
  recordTaskDecision,
  removeTaskFromCache,
  removeTaskGate,
  removeTaskLink,
  retryTaskStart,
  satisfyTaskGate,
  setCachedTaskDetail,
  setCachedTaskTimeline,
  setTaskQuiet,
  TASK_EXTERNAL_RUN_STATUSES,
  TASK_GATE_KINDS,
  TASK_LINK_ROLES,
  taskExternalRunID,
  taskExternalRunSource,
  taskImagePath,
  taskPhaseTone,
  taskWaitKey,
  unbindTaskAgent,
  undoDismissTaskDecision,
  unlinkInboxItemFromTask,
  type TaskDetailRow,
  type TaskDetailsResponse,
  type TaskExternalRunStatus,
  type TaskGateKind,
  type TaskLinkRole,
  type TaskTimeline,
  taskStatusLabel,
} from "../../features/tasks";
import {
  TaskDetailHeaderContext,
  type TaskDetailBoundRepository,
  type TaskDetailBreadcrumbData,
  type TaskDetailHeaderBridge,
} from "./TaskDetailHeaderContext";
import { TaskStartFailureCard } from "./TaskStartFailureCard";
import { TasksRailToggle } from "./TasksRailToggle";
import {
  DEFAULT_VISIBLE_DECISION_GROUPS,
  groupTaskDecisions,
  tokenizeDecisionText,
} from "./task-decisions";
import {
  isRedundantBriefGoal,
  parseExternalSourceUrl,
  parseQuickRepoItemUrl,
  partitionExternalSources,
  type CodeItemKind,
  type OtherSourceKind,
  type RepoSourceItem,
} from "./task-external-links";

const TaskImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));

export interface TaskDetailViewProps {
  taskId: string;
  manager?: string;
  /** Whether the owning manager supports write routes (`tasks_write_routes_v1`). */
  canWrite?: boolean;
  /** Narrow screen back button handler; omitted on wide split pane. */
  onBack?: () => void;
  /** Called after mutations so the flat list can revalidate counts/order. */
  onMutated?: () => void;
  /** Called after deletion so the parent can clear selection. */
  onDeleted?: () => void;
  /** Optional override for navigating to a related task (e.g. inside a quick-peek drawer). */
  onOpenTask?: (taskId: string, manager?: string) => void;
  /** Optional mobile sidebar trigger when opened directly on narrow screens. */
  onToggleSidebar?: () => void;
  /** Whether the desktop left task rail is collapsed (passed only by the split-pane Tasks page). */
  railCollapsed?: boolean;
  /** Desktop left task rail collapse/expand handler (omitted on narrow screens and standalone drawers). */
  onToggleRail?: () => void;
}

function taskDecisionReviewAt(task: TaskDetailRow | undefined): string {
  if (!task) return "";
  const latest = task.supervision?.reviews?.at(-1);
  if (latest?.at) return latest.at;
  return task.decision_review?.review_at || task.ask?.asked_at || "";
}

function sameInstant(a: string, b: string): boolean {
  if (a === b) return true;
  const ta = Date.parse(a);
  const tb = Date.parse(b);
  return !Number.isNaN(ta) && !Number.isNaN(tb) && ta === tb;
}

function externalRunStatusLabel(status: string): string {
  const parsed = parseTaskExternalRunStatus(status);
  if (typeof parsed === "string") return t(`tasks-core.external_run_status_${parsed}`);
  return t("tasks-core.external_run_status_unknown");
}

function externalRunTone(status: string): "green" | "orange" | "danger" | "muted" {
  const parsed = parseTaskExternalRunStatus(status);
  if (parsed === "running" || parsed === "done") return "green";
  if (parsed === "waiting") return "orange";
  if (parsed === "failed") return "danger";
  return "muted";
}

function criterionStateTone(state: string): "green" | "danger" | "muted" {
  if (state === "met") return "green";
  if (state === "not_met") return "danger";
  return "muted";
}

function criterionStateLabel(state: string): string {
  if (state === "met") return t("tasks-core.criterion_met");
  if (state === "not_met") return t("tasks-core.criterion_not_met");
  if (state === "dropped") return t("tasks-core.criterion_dropped");
  return t("tasks-core.criterion_unchecked");
}

function gateStateTone(state: string): "orange" | "green" | "muted" {
  if (state === "active") return "orange";
  if (state === "satisfied") return "green";
  return "muted";
}

function gateStateLabel(state: string): string {
  if (state === "active") return t("tasks-core.gate_state_active");
  if (state === "satisfied") return t("tasks-core.gate_state_satisfied");
  return t("tasks-core.gate_state_cancelled");
}

function gateKindLabel(kind: string): string {
  if (kind === "todo_done") return t("tasks-core.gate_kind_todo_done");
  if (kind === "pr_merged") return t("tasks-core.gate_kind_pr_merged");
  if (kind === "manual_wait") return t("tasks-core.gate_kind_manual_wait");
  return kind;
}

function linkRoleTone(role: string): "green" | "ai" | "muted" {
  if (role === "delivery") return "green";
  if (role === "context") return "ai";
  return "muted";
}

function linkRoleLabel(role: string): string {
  if (role === "delivery") return t("tasks-core.link_role_delivery");
  if (role === "context") return t("tasks-core.link_role_context");
  return t("tasks-core.link_role_reference");
}

function codeItemIcon(kind: CodeItemKind): IconName {
  if (kind === "issue") return "target";
  if (kind === "mr") return "merge";
  return "pullRequest";
}

function codeItemKindLabel(kind: CodeItemKind): string {
  if (kind === "issue") return t("tasks-core.link_kind_issue");
  if (kind === "mr") return t("tasks-core.link_kind_mr");
  return t("tasks-core.link_kind_pr");
}

function repoItemStateLabel(item: RepoSourceItem): string | undefined {
  if (item.stateKey === "open") return t("tasks-core.link_state_open");
  if (item.stateKey === "merged") return t("tasks-core.link_state_merged");
  if (item.stateKey === "closed") return t("tasks-core.link_state_closed");
  if (item.stateKey === "draft") return t("tasks-core.link_state_draft");
  return item.rawState;
}

function otherSourceIcon(sourceKind: OtherSourceKind): IconName {
  if (sourceKind === "inbox_item") return "inbox";
  if (sourceKind === "lark_chat") return "chat";
  if (sourceKind === "mail") return "mail";
  if (sourceKind === "lark_doc" || sourceKind === "doc") return "file";
  if (sourceKind === "kb_project") return "book";
  if (sourceKind === "web") return "web";
  return "link";
}

function otherSourceBadgeLabel(sourceKind: OtherSourceKind, rawKind: string, host?: string): string {
  if (sourceKind === "inbox_item") return t("tasks-core.link_kind_inbox_item");
  if (sourceKind === "lark_doc") return t("tasks-core.link_kind_lark_doc");
  if (sourceKind === "lark_chat") return t("tasks-core.link_kind_lark_chat");
  if (sourceKind === "mail") return t("tasks-core.link_kind_mail");
  if (sourceKind === "kb_project") return t("tasks-core.link_kind_kb_project");
  if (sourceKind === "doc") return t("tasks-core.link_kind_doc");
  if (sourceKind === "web") return host || t("tasks-core.link_kind_web");
  return rawKind;
}

function detectedUrlLabel(kind: string): string {
  const normalized = kind.trim().toLowerCase();
  if (normalized === "github_pr" || normalized === "pr" || normalized === "pull_request") return t("tasks-core.link_kind_pr");
  if (normalized === "gitlab_mr") return t("tasks-core.link_kind_mr");
  if (normalized === "github_issue" || normalized === "gitlab_issue" || normalized === "issue") return t("tasks-core.link_kind_issue");
  if (normalized === "lark_doc") return t("tasks-core.link_kind_lark_doc");
  if (normalized === "lark_chat") return t("tasks-core.link_kind_lark_chat");
  if (normalized === "doc" || normalized === "document") return t("tasks-core.link_kind_doc");
  if (normalized === "url" || normalized === "web") return t("tasks-core.link_kind_web");
  return kind;
}

/** Threshold (~6 lines) above which Markdown notes fold by default with a smooth bottom fade. */
const NOTES_COLLAPSE_MAX_PX = 148;
const NOTES_COLLAPSE_HYSTERESIS_PX = 24;

function isLongNotesFallback(text: string): boolean {
  const lines = text.split(/\r?\n/);
  return lines.length > 6 || text.length > 360;
}

function eventLabel(kind: string): string {
  switch (kind) {
    case "created":
      return t("tasks-core.event_created");
    case "started":
      return t("tasks-core.event_started");
    case "delivered":
      return t("tasks-core.event_delivered");
    case "reopened":
      return t("tasks-core.event_reopened");
    case "closed":
      return t("tasks-core.event_closed");
    case "cancelled":
      return t("tasks-core.event_cancelled");
    default:
      return kind;
  }
}

function causeLabel(kind: string): string {
  switch (kind) {
    case "task":
      return t("tasks-core.cause_task");
    case "decision":
      return t("tasks-core.cause_decision");
    case "gate":
      return t("tasks-core.cause_gate");
    case "external_run":
      return t("tasks-core.cause_external_run");
    default:
      return kind;
  }
}

function DecisionRichText({ text }: { text: string }) {
  const segments = useMemo(() => tokenizeDecisionText(text), [text]);
  return (
    <>
      {segments.map((seg, idx) => {
        if (seg.kind !== "link") return <span key={idx}>{seg.text}</span>;
        // Keep the trailing character paired with the external icon so the icon never orphans on its own line.
        const head = seg.label.slice(0, -1);
        const tail = seg.label.slice(-1);
        return (
          <a
            key={`${idx}-${seg.href}`}
            href={seg.href}
            target="_blank"
            rel="noopener noreferrer"
            title={seg.href}
            className="tasks-core-decision-link"
          >
            {head}
            <span className="whitespace-nowrap">
              {tail}
              <Icon name="external" size={11} stroke={2} className="tasks-core-decision-link-icon" />
            </span>
          </a>
        );
      })}
    </>
  );
}

function TaskImagesStrip({
  taskId,
  manager,
  images,
  owner,
}: {
  taskId: string;
  manager: string;
  images: readonly TodoImage[];
  owner: string;
}) {
  const valid = useMemo(
    () => images.filter((img) => Boolean(taskImagePath(taskId, img.id, img.url))),
    [taskId, images],
  );
  const [entries, setEntries] = useState<Record<string, { state: "loading" | "ready" | "failed"; url?: string }>>({});
  const [openId, setOpenId] = useState<string>();
  const urlsRef = useRef<Map<string, string>>(new Map());
  const inFlightRef = useRef<Map<string, AbortController>>(new Map());
  const scope = `${owner}/${manager}/${taskId}`;

  const loadOne = useCallback(
    (img: TodoImage) => {
      inFlightRef.current.get(img.id)?.abort();
      const ac = new AbortController();
      inFlightRef.current.set(img.id, ac);
      setEntries((prev) => ({ ...prev, [img.id]: { state: "loading" } }));
      void readTaskImageBlob(taskId, img.id, { manager, rawUrl: img.url, signal: ac.signal, owner })
        .then((blob) => {
          if (inFlightRef.current.get(img.id) === ac) inFlightRef.current.delete(img.id);
          if (ac.signal.aborted || credentialOwner() !== owner) return;
          const prevUrl = urlsRef.current.get(img.id);
          if (prevUrl) URL.revokeObjectURL(prevUrl);
          const url = URL.createObjectURL(blob);
          urlsRef.current.set(img.id, url);
          setEntries((prev) => ({ ...prev, [img.id]: { state: "ready", url } }));
        })
        .catch(() => {
          if (inFlightRef.current.get(img.id) === ac) inFlightRef.current.delete(img.id);
          if (ac.signal.aborted || credentialOwner() !== owner) return;
          setEntries((prev) => ({ ...prev, [img.id]: { state: "failed" } }));
        });
    },
    [taskId, manager, owner],
  );

  useEffect(() => {
    const urls = urlsRef.current;
    const inFlight = inFlightRef.current;
    setEntries({});
    setOpenId(undefined);
    return () => {
      inFlight.forEach((ac) => ac.abort());
      inFlight.clear();
      urls.forEach((u) => URL.revokeObjectURL(u));
      urls.clear();
    };
  }, [scope]);

  useEffect(() => {
    const tokenSnapshot = getToken();
    void tokenSnapshot;
    const urls = urlsRef.current;
    const inFlight = inFlightRef.current;
    const validIds = new Set(valid.map((img) => img.id));
    const removed: string[] = [];

    for (const [id, ac] of inFlight) {
      if (!validIds.has(id)) {
        ac.abort();
        inFlight.delete(id);
        removed.push(id);
      }
    }
    for (const [id, url] of urls) {
      if (!validIds.has(id)) {
        URL.revokeObjectURL(url);
        urls.delete(id);
        removed.push(id);
      }
    }
    if (removed.length > 0) {
      const removedSet = new Set(removed);
      setEntries((prev) => {
        let changed = false;
        const next: typeof prev = {};
        for (const [k, v] of Object.entries(prev)) {
          if (removedSet.has(k)) {
            changed = true;
          } else {
            next[k] = v;
          }
        }
        return changed ? next : prev;
      });
      setOpenId((cur) => (cur && removedSet.has(cur) ? undefined : cur));
    }

    for (const img of valid) {
      if (!urls.has(img.id) && !inFlight.has(img.id)) {
        loadOne(img);
      }
    }
  }, [scope, valid, loadOne]);

  if (!valid.length) return null;

  const shown = valid.map((img, i) => ({
    img,
    entry: entries[img.id],
    name: img.name?.trim() || t("tasks-core.image_fallback", { n: i + 1 }),
  }));
  const ready = shown.flatMap(({ img, entry, name }) => (entry?.url ? [{ id: img.id, name, url: entry.url, mime: img.mime }] : []));
  const failed = shown.filter(({ entry }) => entry?.state === "failed");
  const openAt = ready.findIndex((item) => item.id === openId);

  return (
    <section className="tasks-core-section" aria-label={t("tasks-core.section_images", { count: valid.length })}>
      <div className="tasks-core-section-heading">
        <span>{t("tasks-core.section_images", { count: valid.length })}</span>
      </div>
      {ready.length > 0 && (
        <AttachmentTray
          attachments={ready}
          onOpen={setOpenId}
          openLabel={(name) => t("tasks-core.image_open", { name })}
        />
      )}
      {ready.length === 0 && failed.length === 0 && (
        <p className="text-tree-row text-ink-3">{t("tasks-core.images_loading")}</p>
      )}
      {failed.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-2">
          {failed.map(({ img, name }) => (
            <Button
              key={img.id}
              tone="quiet"
              icon="retry"
              onClick={() => loadOne(img)}
            >
              {t("tasks-core.image_retry", { name })}
            </Button>
          ))}
        </div>
      )}
      {openAt >= 0 && (
        <Suspense fallback={null}>
          <TaskImageViewer
            images={ready.map((item) => ({ id: item.id, src: item.url, mime: item.mime, label: item.name, name: item.name }))}
            start={openAt}
            onClose={() => setOpenId(undefined)}
          />
        </Suspense>
      )}
    </section>
  );
}

export function TaskDetailView({
  taskId,
  manager: requestedManager,
  canWrite = true,
  onBack,
  onMutated,
  onDeleted,
  onOpenTask,
  onToggleSidebar,
  railCollapsed = false,
  onToggleRail,
}: TaskDetailViewProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const roster = useRoster();
  const effectiveManager = requestedManager?.trim() || defaultManager();
  const cached = getCachedTaskDetail(effectiveManager, taskId);
  const menu = useMenu();

  const [detail, setDetail] = useState<TaskDetailsResponse | null>(() => cached?.detail ?? null);
  const [timeline, setTimeline] = useState<TaskTimeline | null>(() => cached?.timeline ?? null);
  const [loading, setLoading] = useState(!cached);
  const [error, setError] = useState<unknown>(null);
  const [reloadTick, setReloadTick] = useState(0);
  const [breadcrumb, setBreadcrumb] = useState<TaskDetailBreadcrumbData | null>(null);
  const [boundRepositories, setBoundRepositories] = useState<readonly TaskDetailBoundRepository[]>([]);
  const [externalBindings, setExternalBindings] = useState<ExternalBinding[]>([]);

  // Reading-first click-to-edit / blur-to-save state (Loop 1)
  const [titleDraft, setTitleDraft] = useState(cached?.detail.task.title ?? "");
  const [notesDraft, setNotesDraft] = useState(cached?.detail.task.notes ?? "");
  const [editingTitle, setEditingTitle] = useState(false);
  const [editingNotes, setEditingNotes] = useState(false);
  const [savingTitle, setSavingTitle] = useState(false);
  const [savingNotes, setSavingNotes] = useState(false);
  const [titleSaved, setTitleSaved] = useState(false);
  const [notesSaved, setNotesSaved] = useState(false);
  const [titleError, setTitleError] = useState<string | null>(null);
  const [notesError, setNotesError] = useState<string | null>(null);
  const [notesExpanded, setNotesExpanded] = useState(false);
  const [notesOverflow, setNotesOverflow] = useState(false);
  const titleInputRef = useRef<HTMLTextAreaElement>(null);
  const notesInputRef = useRef<HTMLTextAreaElement>(null);
  const notesContentRef = useRef<HTMLDivElement>(null);
  const notesContentId = useId();
  const editingTitleRef = useRef(false);
  const editingNotesRef = useRef(false);
  const titleSkipBlurRef = useRef(false);
  const notesSkipBlurRef = useRef(false);
  const titleSavedTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const notesSavedTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false);

  editingTitleRef.current = editingTitle;
  editingNotesRef.current = editingNotes;

  // Loop 3: Ask reply & manual decision recording
  const [askReplyText, setAskReplyText] = useState("");
  const [dismissReceipt, setDismissReceipt] = useState<{ dismissalId: string; reviewAt: string } | null>(null);
  const [decisionFormOpen, setDecisionFormOpen] = useState(false);
  const [decisionQuestion, setDecisionQuestion] = useState("");
  const [decisionChoice, setDecisionChoice] = useState("");
  const [decisionReason, setDecisionReason] = useState("");
  const [decisionsExpanded, setDecisionsExpanded] = useState(false);
  const decisionsListId = useId();

  // Loop 4: Gates & Links add forms
  const [gateFormOpen, setGateFormOpen] = useState(false);
  const [gateKind, setGateKind] = useState<TaskGateKind>("todo_done");
  const [gateTarget, setGateTarget] = useState("");

  const [linkFormOpen, setLinkFormOpen] = useState(false);
  const [linkRole, setLinkRole] = useState<TaskLinkRole>("reference");
  const [linkRoleTouched, setLinkRoleTouched] = useState(false);
  const [linkKind, setLinkKind] = useState("");
  const [linkRef, setLinkRef] = useState("");
  const [linkLabel, setLinkLabel] = useState("");
  const [linkUrl, setLinkUrl] = useState("");
  const [quickPasteUrl, setQuickPasteUrl] = useState("");
  const [quickPasteError, setQuickPasteError] = useState("");
  const [historyAgentsExpanded, setHistoryAgentsExpanded] = useState(false);

  // Loop 5: External run editor
  const [extRunFormOpen, setExtRunFormOpen] = useState(false);
  const [extSource, setExtSource] = useState("");
  const [extRunId, setExtRunId] = useState("");
  const [extStatus, setExtStatus] = useState<TaskExternalRunStatus>("running");
  const [extSummary, setExtSummary] = useState("");
  const [extUrl, setExtUrl] = useState("");

  const headerBridge = useMemo<TaskDetailHeaderBridge>(
    () => ({
      setBreadcrumb: (next) => {
        setBreadcrumb((prev) => {
          if (prev === next) return prev;
          if (
            prev &&
            next &&
            prev.direction?.id === next.direction?.id &&
            prev.direction?.label === next.direction?.label &&
            Boolean(prev.direction?.onOpen) === Boolean(next.direction?.onOpen) &&
            prev.parent?.id === next.parent?.id &&
            prev.parent?.title === next.parent?.title &&
            prev.childProgress?.done === next.childProgress?.done &&
            prev.childProgress?.total === next.childProgress?.total &&
            prev.childProgress?.needsYou === next.childProgress?.needsYou
          ) {
            return prev;
          }
          return next;
        });
      },
      setRepositories: (next) => {
        setBoundRepositories((prev) => {
          if (
            prev.length === next.length &&
            prev.every(
              (item, idx) =>
                item.id === next[idx]?.id &&
                item.label === next[idx]?.label &&
                item.providerName === next[idx]?.providerName &&
                item.url === next[idx]?.url,
            )
          ) {
            return prev;
          }
          return [...next];
        });
      },
    }),
    [],
  );

  // Reset per-task transient state when switching to a different (owner, manager, taskId).
  useEffect(() => {
    setDismissReceipt(null);
    setAskReplyText("");
    setBreadcrumb(null);
    setBoundRepositories([]);
    setExternalBindings([]);
    setEditingTitle(false);
    setEditingNotes(false);
    setNotesExpanded(false);
    setNotesOverflow(false);
    setTitleError(null);
    setNotesError(null);
    setTitleSaved(false);
    setNotesSaved(false);
    clearTimeout(titleSavedTimerRef.current);
    clearTimeout(notesSavedTimerRef.current);
    setDecisionFormOpen(false);
    setDecisionsExpanded(false);
    setGateFormOpen(false);
    setLinkFormOpen(false);
    setLinkRole("reference");
    setLinkRoleTouched(false);
    setLinkKind("");
    setLinkRef("");
    setLinkLabel("");
    setLinkUrl("");
    setQuickPasteUrl("");
    setQuickPasteError("");
    setHistoryAgentsExpanded(false);
    setExtRunFormOpen(false);
  }, [taskId, effectiveManager, owner]);

  useEffect(() => () => {
    clearTimeout(titleSavedTimerRef.current);
    clearTimeout(notesSavedTimerRef.current);
  }, []);

  // Reset drafts & load fresh cold-read detail + timeline whenever (owner, effectiveManager, taskId, reloadTick) changes.
  useEffect(() => {
    const ac = new AbortController();
    const existing = getCachedTaskDetail(effectiveManager, taskId);
    setDetail(existing?.detail ?? null);
    setTimeline(existing?.timeline ?? null);
    if (!editingTitleRef.current) setTitleDraft(existing?.detail.task.title ?? "");
    if (!editingNotesRef.current) setNotesDraft(existing?.detail.task.notes ?? "");
    setError(null);
    setLoading(!existing);

    const load = async () => {
      try {
        const fetched = await readTaskDetail(taskId, {
          manager: requestedManager || undefined,
          signal: ac.signal,
          owner,
          dedupe: false,
        });
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setDetail(fetched);
        if (!editingTitleRef.current) setTitleDraft(fetched.task.title);
        if (!editingNotesRef.current) setNotesDraft(fetched.task.notes ?? "");
        const fetchedReviewAt = taskDecisionReviewAt(fetched.task);
        setDismissReceipt((prev) => {
          if (!prev) return null;
          if (isTerminalTaskPhase(fetched.task.phase)) return null;
          if (fetchedReviewAt && !sameInstant(fetchedReviewAt, prev.reviewAt)) return null;
          if (fetched.task.decision_review && !fetched.task.decision_review.dismissal_id) return null;
          return prev;
        });
        setCachedTaskDetail(fetched.task.manager || effectiveManager, taskId, fetched);
        setLoading(false);
        readTaskTimeline(taskId, {
          manager: fetched.task.manager || requestedManager || undefined,
          signal: ac.signal,
          owner,
          dedupe: false,
        })
          .then((tl) => {
            if (ac.signal.aborted || credentialOwner() !== owner) return;
            setTimeline(tl);
            setCachedTaskTimeline(fetched.task.manager || effectiveManager, taskId, tl);
          })
          .catch(() => {
            // Keep detail visible even if timeline fails transiently.
          });
        const bindingManager = fetched.task.manager || requestedManager || effectiveManager;
        if (bindingManager) {
          listExternalBindings(bindingManager, { target_kind: "todo", target_id: taskId }, ac.signal)
            .then((res) => {
              if (ac.signal.aborted || credentialOwner() !== owner) return;
              setExternalBindings(Array.isArray(res?.bindings) ? res.bindings : []);
            })
            .catch(() => {
              // Older hubs or managers without external-source-bindings degrade silently.
              if (!ac.signal.aborted && credentialOwner() === owner) setExternalBindings([]);
            });
        }
      } catch (err) {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setError(err);
        setLoading(false);
      }
    };
    void load();
    return () => ac.abort();
  }, [taskId, requestedManager, effectiveManager, owner, reloadTick]);

  const reload = useCallback(() => {
    setReloadTick((n) => n + 1);
  }, []);

  const task = detail?.task;
  const targetManager = task?.manager || requestedManager || undefined;
  // Hand to an Agent (D4, #24893): the To-dos page's own dialog, on the to-do with the task's id (one ledger, one id)
  const [handingOver, setHandingOver] = useState(false);
  // its chunk once there is a button to press, off the first screen
  const offersHandOver = Boolean(canWrite && detail?.task && !isTerminalTaskPhase(detail.task.phase) && !detail.task.agents.some((a) => !a.released_at && !a.dismissed_at));
  useEffect(() => {
    if (offersHandOver) void HandoverDialog.preload();
  }, [offersHandOver]);
  const machines = useStore((s) => s.machines);
  const handoverTodo = useMemo<Todo | undefined>(
    () =>
      task && {
        id: task.id,
        title: task.title,
        notes: task.notes,
        created_at: task.created_at,
        updated_at: task.updated_at,
        done_at: task.done_at,
        start_error: task.start_error,
        agents: task.agents,
        item_type: "task",
        ...(task.manager ? { manager: task.manager } : {}),
      },
    [task],
  );
  const notesBody = task?.notes?.trim() ?? "";

  useLayoutEffect(() => {
    const el = notesContentRef.current;
    if (!el || !notesBody || editingNotes) {
      setNotesOverflow(false);
      return;
    }
    const measure = () => {
      const sh = el.scrollHeight;
      if (sh > 0) {
        setNotesOverflow(sh > NOTES_COLLAPSE_MAX_PX + NOTES_COLLAPSE_HYSTERESIS_PX);
      } else {
        setNotesOverflow(isLongNotesFallback(notesBody));
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const obs = new ResizeObserver(measure);
    obs.observe(el);
    return () => obs.disconnect();
  }, [notesBody, editingNotes, notesExpanded, taskId]);
  const isMultiAssistant = multiManager(roster);
  const managerDisplayName = useMemo(() => {
    if (!isMultiAssistant) return undefined;
    const id = task?.manager || requestedManager;
    if (!id) return undefined;
    return roster?.managers.find((m) => m.id === id)?.name ?? id;
  }, [isMultiAssistant, roster, task?.manager, requestedManager]);

  const startEditTitle = () => {
    if (!task || !canWrite) return;
    titleSkipBlurRef.current = false;
    setTitleDraft(titleError ? titleDraft : task.title);
    setTitleError(null);
    setEditingTitle(true);
    requestAnimationFrame(() => {
      const el = titleInputRef.current;
      if (!el) return;
      el.focus();
      const len = el.value.length;
      el.setSelectionRange(len, len);
    });
  };

  const cancelEditTitle = () => {
    if (!task) return;
    titleSkipBlurRef.current = true;
    setTitleDraft(task.title);
    setTitleError(null);
    setEditingTitle(false);
  };

  const commitTitleEdit = async () => {
    if (!task || !canWrite || savingTitle) return;
    const trimmed = titleDraft.trim();
    if (!trimmed) {
      setTitleDraft(task.title);
      setTitleError(null);
      setEditingTitle(false);
      return;
    }
    if (trimmed === task.title) {
      setTitleDraft(task.title);
      setTitleError(null);
      setEditingTitle(false);
      return;
    }
    setSavingTitle(true);
    setTitleError(null);
    try {
      const reply = await editTask(task.id, { title: trimmed }, targetManager);
      applyTaskWrittenToCache(reply.task);
      setDetail((cur) => (cur && cur.task.id === task.id ? { ...cur, task: { ...cur.task, title: reply.task.title, updated_at: reply.task.updated_at } } : cur));
      setTitleDraft(reply.task.title);
      setEditingTitle(false);
      setTitleSaved(true);
      clearTimeout(titleSavedTimerRef.current);
      titleSavedTimerRef.current = setTimeout(() => setTitleSaved(false), 2000);
      onMutated?.();
      reload();
    } catch (err) {
      const msg = t("tasks-core.save_failed", { error: errorText(err) });
      setTitleError(msg);
      toast(msg, "error");
    } finally {
      setSavingTitle(false);
    }
  };

  const startEditNotes = () => {
    if (!task || !canWrite) return;
    notesSkipBlurRef.current = false;
    setNotesDraft(notesError ? notesDraft : (task.notes ?? ""));
    setNotesError(null);
    setEditingNotes(true);
    requestAnimationFrame(() => {
      const el = notesInputRef.current;
      if (!el) return;
      el.focus();
      const len = el.value.length;
      el.setSelectionRange(len, len);
    });
  };

  const cancelEditNotes = () => {
    if (!task) return;
    notesSkipBlurRef.current = true;
    setNotesDraft(task.notes ?? "");
    setNotesError(null);
    setEditingNotes(false);
  };

  const commitNotesEdit = async () => {
    if (!task || !canWrite || savingNotes) return;
    const serverNotes = task.notes ?? "";
    if (notesDraft === serverNotes) {
      setNotesError(null);
      setEditingNotes(false);
      return;
    }
    setSavingNotes(true);
    setNotesError(null);
    try {
      const reply = await editTask(task.id, { notes: notesDraft }, targetManager);
      applyTaskWrittenToCache(reply.task);
      setDetail((cur) => (cur && cur.task.id === task.id ? { ...cur, task: { ...cur.task, notes: reply.task.notes, updated_at: reply.task.updated_at } } : cur));
      setNotesDraft(reply.task.notes ?? "");
      setEditingNotes(false);
      setNotesSaved(true);
      clearTimeout(notesSavedTimerRef.current);
      notesSavedTimerRef.current = setTimeout(() => setNotesSaved(false), 2000);
      onMutated?.();
      reload();
    } catch (err) {
      const msg = t("tasks-core.save_failed", { error: errorText(err) });
      setNotesError(msg);
      toast(msg, "error");
    } finally {
      setSavingNotes(false);
    }
  };

  const runAction = useCallback(
    async (key: string, fn: () => Promise<void>) => {
      if (busyAction) return;
      setBusyAction(key);
      try {
        await fn();
      } catch (err) {
        if (err instanceof ApiError && err.status === 409 && err.code === "ask_stale") {
          toast(t("tasks-core.ask_stale"), "ok");
          reload();
          onMutated?.();
        } else {
          toast(t("tasks-core.action_failed", { error: errorText(err) }), "error");
        }
      } finally {
        setBusyAction(null);
      }
    },
    [busyAction, onMutated, reload],
  );

  const toggleDone = useCallback(() => {
    if (!task || !canWrite) return;
    const nextDone = !isTerminalTaskPhase(task.phase);
    void runAction("done", async () => {
      const reply = await editTask(task.id, { done: nextDone }, targetManager);
      applyTaskWrittenToCache(reply.task);
      toast(t(nextDone ? "tasks-core.marked_done" : "tasks-core.reopened"), "ok");
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const toggleQuiet = useCallback(() => {
    if (!task || !canWrite) return;
    const nextQuiet = !task.quiet;
    void runAction("quiet", async () => {
      const reply = await setTaskQuiet(task.id, nextQuiet, targetManager);
      applyTaskWrittenToCache(reply.task);
      toast(t(nextQuiet ? "tasks-core.quiet_enabled" : "tasks-core.quiet_disabled"), "ok");
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const runDoneCheck = useCallback(() => {
    if (!task || !canWrite) return;
    void runAction("done-check", async () => {
      const res = await doneCheckTask(task.id, true, targetManager);
      const verdict = res.verdict || "ok";
      toast(
        res.applied
          ? t("tasks-core.done_check_applied", { verdict })
          : t("tasks-core.done_check_result", { verdict }),
        "ok",
      );
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const confirmDelete = () => {
    if (!task || !canWrite) return;
    void runAction("delete", async () => {
      await deleteTask(task.id, targetManager);
      removeTaskFromCache(targetManager, task.id);
      setDeleteDialogOpen(false);
      toast(t("tasks-core.deleted"), "ok");
      onDeleted?.();
      onMutated?.();
    });
  };

  // Loop 3: Ask & Decision interactions
  const ask = task ? openAsk({ ask: task.ask ?? undefined }) : undefined;
  const currentReviewAt = taskDecisionReviewAt(task);
  const serverDismissal =
    task?.decision_review?.dismissal_id &&
    (!currentReviewAt || sameInstant(task.decision_review.review_at, currentReviewAt))
      ? { dismissalId: task.decision_review.dismissal_id, reviewAt: task.decision_review.review_at }
      : null;
  const localDismissal =
    dismissReceipt && (!currentReviewAt || sameInstant(dismissReceipt.reviewAt, currentReviewAt))
      ? dismissReceipt
      : null;
  const activeDismissal = serverDismissal ?? localDismissal;
  const decisionIsDismissed = Boolean(activeDismissal && ask?.outcome === "decide");
  const visibleAsk = decisionIsDismissed ? undefined : ask;
  const options = visibleAsk ? askOptions(visibleAsk) : [];
  const takeKind = visibleAsk ? askTake(visibleAsk) : undefined;
  const decisionAskId = visibleAsk?.asked_at ? `todo:decision@${visibleAsk.asked_at}` : undefined;

  const answerAskOption = (option: string) => {
    if (!task || !ask || !canWrite) return;
    void runAction(`opt:${option}`, async () => {
      if (decisionAskId && ask.outcome === "decide") {
        await answerTaskAsk(task.id, decisionAskId, { option }, targetManager);
      } else {
        await acceptTask(task.id, { asked_at: ask.asked_at, option }, targetManager);
      }
      toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  const answerAskResponse = (response: AskResponse) => {
    if (!task || !ask || !canWrite) return;
    void runAction(`resp:${response}`, async () => {
      if (decisionAskId && ask.outcome === "decide") {
        await answerTaskAsk(task.id, decisionAskId, { response }, targetManager);
      } else {
        await acceptTask(task.id, { asked_at: ask.asked_at, response }, targetManager);
      }
      toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  const answerAskText = () => {
    if (!task || !decisionAskId || !canWrite) return;
    const text = askReplyText.trim();
    if (!text) return;
    void runAction("ask-text", async () => {
      await answerTaskAsk(task.id, decisionAskId, { text }, targetManager);
      setAskReplyText("");
      toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  const acceptCurrentAsk = () => {
    if (!task || !ask || !canWrite) return;
    void runAction("accept", async () => {
      await acceptTask(task.id, { asked_at: ask.asked_at }, targetManager);
      toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  const handleDismissAsk = () => {
    if (!task || !ask || !canWrite) return;
    const reviewAt = taskDecisionReviewAt(task) || ask.asked_at;
    if (!reviewAt) return;
    const dismissedTaskId = task.id;
    const dismissedManager = targetManager;
    const dismissedOwner = owner;
    void runAction("dismiss", async () => {
      const res = await dismissTaskDecision(dismissedTaskId, reviewAt, dismissedManager);
      const receipt = res.dismissal_id
        ? { dismissalId: res.dismissal_id, reviewAt: res.review_at || reviewAt }
        : null;
      if (receipt) {
        setDismissReceipt(receipt);
        setDetail((cur) =>
          cur && cur.task.id === dismissedTaskId
            ? {
                ...cur,
                task: {
                  ...cur.task,
                  decision_review: { review_at: receipt.reviewAt, dismissal_id: receipt.dismissalId },
                },
              }
            : cur,
        );
      }
      toast(
        t("tasks-core.ask_answered"),
        "ok",
        receipt
          ? {
              label: t("tasks-core.ask_undo_dismiss"),
              run: async () => {
                if (credentialOwner() !== dismissedOwner) return;
                try {
                  const restored = await undoDismissTaskDecision(
                    dismissedTaskId,
                    receipt.reviewAt,
                    receipt.dismissalId,
                    dismissedManager,
                  );
                  setDismissReceipt((cur) => (cur?.dismissalId === receipt.dismissalId ? null : cur));
                  setDetail((cur) =>
                    cur && cur.task.id === dismissedTaskId
                      ? {
                          ...cur,
                          task: {
                            ...cur.task,
                            decision_review: { review_at: restored.review_at || receipt.reviewAt },
                          },
                        }
                      : cur,
                  );
                  onMutated?.();
                  reload();
                } catch (err) {
                  if (credentialOwner() === dismissedOwner) {
                    toast(t("tasks-core.action_failed", { error: errorText(err) }), "error");
                  }
                }
              },
            }
          : undefined,
      );
      onMutated?.();
      reload();
    });
  };

  const handleUndoDismiss = () => {
    if (!task || !activeDismissal || !canWrite) return;
    const receipt = activeDismissal;
    const undoneTaskId = task.id;
    void runAction("undo-dismiss", async () => {
      const restored = await undoDismissTaskDecision(undoneTaskId, receipt.reviewAt, receipt.dismissalId, targetManager);
      setDismissReceipt((cur) => (cur?.dismissalId === receipt.dismissalId ? null : cur));
      setDetail((cur) =>
        cur && cur.task.id === undoneTaskId
          ? {
              ...cur,
              task: {
                ...cur.task,
                decision_review: { review_at: restored.review_at || receipt.reviewAt },
              },
            }
          : cur,
      );
      onMutated?.();
      reload();
    });
  };

  const handleAskLater = () => {
    if (!task || !decisionAskId || !canWrite) return;
    void runAction("ask-later", async () => {
      await answerTaskAsk(task.id, decisionAskId, { outcome: "later" }, targetManager);
      toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  // Retry, or "Use … instead" on another launcher of its computer when `launcher` is given (#10365, #24265)
  const handleRetryStart = (launcher?: string) => {
    if (!task || !canWrite) return;
    void runAction(launcher ? "retry-launcher" : "retry", async () => {
      await retryTaskStart(task.id, launcher ? { launcher } : undefined, targetManager);
      toast(t("tasks-core.retried"), "ok");
      onMutated?.();
      reload();
    });
  };

  const submitDecision = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const question = decisionQuestion.trim();
    const choice = decisionChoice.trim();
    if (!question || !choice) return;
    void runAction("record-decision", async () => {
      await recordTaskDecision(
        task.id,
        { question, choice, ...(decisionReason.trim() ? { reason: decisionReason.trim() } : {}) },
        targetManager,
      );
      setDecisionQuestion("");
      setDecisionChoice("");
      setDecisionReason("");
      setDecisionFormOpen(false);
      setDecisionsExpanded(true);
      toast(t("tasks-core.decision_saved"), "ok");
      reload();
    });
  };

  // Loop 4: Gates & Links
  const submitGate = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const target = gateTarget.trim();
    if (!target) return;
    void runAction("add-gate", async () => {
      await addTaskGate(task.id, { kind: gateKind, target }, targetManager);
      setGateTarget("");
      setGateFormOpen(false);
      toast(t("tasks-core.gate_added"), "ok");
      onMutated?.();
      reload();
    });
  };

  const detectedLinkUrl = useMemo(() => parseExternalSourceUrl(linkUrl), [linkUrl]);

  const submitLink = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const parsed = parseExternalSourceUrl(linkUrl);
    const kind = linkKind.trim() || parsed?.kind || "";
    const external_ref = linkRef.trim() || parsed?.external_ref || "";
    const resolvedUrl = parsed?.url || linkUrl.trim();
    if (!kind || !external_ref) return;
    void runAction("add-link", async () => {
      await addTaskLink(
        task.id,
        {
          kind,
          external_ref,
          role: linkRole,
          ...(linkLabel.trim() ? { label: linkLabel.trim() } : {}),
          ...(resolvedUrl ? { url: resolvedUrl } : {}),
        },
        targetManager,
      );
      setLinkKind("");
      setLinkRef("");
      setLinkLabel("");
      setLinkUrl("");
      setLinkRole("reference");
      setLinkRoleTouched(false);
      setLinkFormOpen(false);
      toast(t("tasks-core.link_added"), "ok");
      onMutated?.();
      reload();
    });
  };

  const submitQuickRepoLink = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const raw = quickPasteUrl.trim();
    if (!raw) return;
    const parsed = parseQuickRepoItemUrl(raw);
    if (!parsed) {
      setQuickPasteError(t("tasks-core.link_quick_paste_invalid"));
      return;
    }
    setQuickPasteError("");
    void runAction("quick-link", async () => {
      await addTaskLink(
        task.id,
        {
          kind: parsed.kind,
          external_ref: parsed.external_ref,
          role: parsed.role,
          url: parsed.url,
        },
        targetManager,
      );
      setQuickPasteUrl("");
      toast(t("tasks-core.link_added"), "ok");
      onMutated?.();
      reload();
    });
  };

  // Loop 5: External run & agent open/unbind
  const openExternalRunEditor = () => {
    const current = task?.external_run;
    setExtSource(current?.source ?? "");
    setExtRunId(current?.run_id ?? "");
    const parsedStatus = current ? parseTaskExternalRunStatus(current.status) : "running";
    setExtStatus(typeof parsedStatus === "string" ? parsedStatus : "running");
    setExtSummary(current?.summary ?? "");
    setExtUrl(current?.url ?? "");
    setExtRunFormOpen(true);
  };

  const submitExternalRun = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const source = extSource.trim();
    const runId = extRunId.trim();
    if (!source || !runId) return;
    void runAction("put-external-run", async () => {
      const reply = await putTaskExternalRun(
        task.id,
        {
          source: taskExternalRunSource(source),
          run_id: taskExternalRunID(runId),
          status: extStatus,
          updated_at: new Date().toISOString(),
          ...(extSummary.trim() ? { summary: extSummary.trim() } : {}),
          ...(extUrl.trim() ? { url: extUrl.trim() } : {}),
        },
        targetManager,
      );
      applyTaskWrittenToCache(reply.task);
      setExtRunFormOpen(false);
      toast(t("tasks-core.external_run_saved"), "ok");
      onMutated?.();
      reload();
    });
  };

  const handleSlotOpenTask = useCallback(
    (nextId: string, nextManager?: string) => {
      const resolvedManager = nextManager || targetManager;
      if (onOpenTask) {
        onOpenTask(nextId, resolvedManager);
        return;
      }
      navigate({
        name: "tasks",
        id: nextId,
        ...(resolvedManager ? { manager: resolvedManager } : {}),
      });
    },
    [onOpenTask, targetManager],
  );

  const handleSlotMutated = useCallback(() => {
    onMutated?.();
    reload();
  }, [onMutated, reload]);

  const openAgentSession = (agent: TodoAgent) => {
    openFromPage({ name: "session", mid: agent.machine_id, sid: agent.session_id });
  };

  // Overflow menu items (low-frequency lifecycle actions stowed into ⋯ matching todos_v2; "mark seen" removed)
  const moreMenuItems = useMemo<MenuItem[]>(() => {
    const items: MenuItem[] = [];
    if (canWrite && task) {
      items.push({
        key: "done-check",
        label: t("tasks-core.action_done_check"),
        icon: "check",
        disabled: busyAction === "done-check",
        onSelect: runDoneCheck,
      });
      items.push({
        key: "quiet",
        label: task.quiet ? t("tasks-core.action_quiet_off") : t("tasks-core.action_quiet_on"),
        icon: task.quiet ? "bell" : "bellOff",
        disabled: busyAction === "quiet",
        onSelect: toggleQuiet,
      });
    }
    items.push({
      key: "refresh",
      label: t("tasks-core.refresh"),
      icon: "retry",
      divider: items.length > 0,
      onSelect: reload,
    });
    if (canWrite && task) {
      items.push({
        key: "delete",
        label: t("tasks-core.action_delete"),
        icon: "trash",
        danger: true,
        divider: true,
        disabled: busyAction === "delete",
        onSelect: () => setDeleteDialogOpen(true),
      });
    }
    return items;
  }, [canWrite, task, busyAction, runDoneCheck, toggleQuiet, reload]);

  const activeAgents = useMemo(
    () => (task?.agents ?? []).filter((ag) => !ag.released_at && !ag.dismissed_at),
    [task?.agents],
  );
  const historyAgents = useMemo(
    () => (task?.agents ?? []).filter((ag) => Boolean(ag.released_at || ag.dismissed_at)),
    [task?.agents],
  );
  const primaryActiveAgent = activeAgents[0];

  const externalSources = useMemo(
    () => partitionExternalSources(detail?.links ?? [], boundRepositories, externalBindings),
    [detail?.links, boundRepositories, externalBindings],
  );
  const totalExternalSourceCount = useMemo(
    () => externalSources.repoGroups.reduce((sum, g) => sum + g.items.length, 0) + externalSources.otherItems.length,
    [externalSources],
  );

  const decisionGroups = useMemo(
    () => groupTaskDecisions(detail?.decisions ?? []),
    [detail?.decisions],
  );
  const hasMoreDecisions = decisionGroups.length > DEFAULT_VISIBLE_DECISION_GROUPS;
  const visibleDecisionGroups =
    hasMoreDecisions && !decisionsExpanded
      ? decisionGroups.slice(0, DEFAULT_VISIBLE_DECISION_GROUPS)
      : decisionGroups;
  const hiddenDecisionCount = useMemo(
    () =>
      hasMoreDecisions
        ? decisionGroups
            .slice(DEFAULT_VISIBLE_DECISION_GROUPS)
            .reduce((sum, group) => sum + group.entries.length, 0)
        : 0,
    [decisionGroups, hasMoreDecisions],
  );

  // ── Error & Loading states (strict 404 vs preserved URL + Retry) ──────────

  const showRailToggle = Boolean(!onBack && onToggleRail);
  const showMobileSidebarToggle = Boolean(onToggleSidebar && !onBack && !showRailToggle);

  const fallbackHeaderBar = (onBack || showRailToggle || showMobileSidebarToggle) && (
    <header
      className={cx("tasks-core-detail-bar", !onBack && !showRailToggle && "lg:hidden")}
      data-testid="task-detail-fallback-bar"
    >
      <div className="flex min-w-0 items-center gap-2">
        {showRailToggle && onToggleRail && (
          <TasksRailToggle
            collapsed={railCollapsed}
            onToggle={onToggleRail}
            testId="tasks-toggle-rail"
          />
        )}
        {showMobileSidebarToggle && onToggleSidebar && (
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        )}
        {onBack && (
          <Button tone="quiet" size="sm" icon="arrowLeft" onClick={onBack} className="whitespace-nowrap">
            {t("tasks-core.back_to_list")}
          </Button>
        )}
      </div>
      <IconButton icon="retry" label={t("tasks-core.refresh")} onClick={reload} />
    </header>
  );

  if (loading && !task) {
    return (
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-loading"
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {fallbackHeaderBar}
        <div className="flex flex-1 items-center justify-center p-6">
          <Loading />
        </div>
      </div>
    );
  }

  if (error && !task) {
    if (isTaskNotFoundError(error)) {
      return (
        <div
          className="tasks-core-detail-pane @container"
          data-testid="task-detail-deleted"
          data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
        >
          {fallbackHeaderBar}
          <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
            <Icon name="info" size={24} className="text-ink-3" />
            <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.detail_deleted_title")}</h2>
            <p className="max-w-sm text-meta text-ink-2">{t("tasks-core.detail_deleted_body")}</p>
            <Button tone="secondary" onClick={() => navigate({ name: "tasks" })}>
              {t("tasks-core.return_to_tasks")}
            </Button>
          </div>
        </div>
      );
    }

    if (isTasksContractsUnavailableError(error)) {
      return (
        <div
          className="tasks-core-detail-pane @container"
          data-testid="task-detail-unavailable"
          data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
        >
          {fallbackHeaderBar}
          <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
            <Icon name="target" size={24} className="text-ink-3" />
            <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.kernel_off_title")}</h2>
            <p className="max-w-sm text-meta text-ink-2">{t("tasks-core.kernel_off_body")}</p>
            <div className="flex flex-wrap items-center justify-center gap-2">
              <Button tone="primary" onClick={() => navigate("/settings?tab=labs")}>
                {t("tasks-core.open_labs")}
              </Button>
              <Button tone="secondary" icon="retry" onClick={reload}>
                {t("tasks-core.retry")}
              </Button>
            </div>
          </div>
        </div>
      );
    }

    const offline = isTaskManagerOfflineError(error);
    return (
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-error"
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {fallbackHeaderBar}
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center" role="alert">
          <Icon name="alertCircle" size={24} className="text-orange" />
          <h2 className="text-card-title font-semibold text-ink">
            {offline ? t("tasks-core.offline_title") : t("tasks-core.detail_error_title")}
          </h2>
          <p className="max-w-sm text-meta text-ink-2">
            {offline ? t("tasks-core.offline_body") : errorText(error)}
          </p>
          <Button tone="secondary" icon="retry" onClick={reload}>
            {t("tasks-core.retry")}
          </Button>
        </div>
      </div>
    );
  }

  if (!task || !detail) return null;

  const terminal = isTerminalTaskPhase(task.phase);
  const parsedPhase = parseCoreTaskPhase(task.phase);
  const tone = taskPhaseTone(task.phase);
  const waitKey = taskWaitKey(task.wait);
  const waitReasonText = task.wait?.reason?.trim() || (waitKey ? t(`tasks-core.wait_${waitKey}`) : "");
  const showStageBar = task.stage_kind !== "general" && todoStageIndex(task.stage) >= 0;
  const gates = detail.gates ?? [];
  const activeGates = gates.filter((g) => g.state === "active");
  const historicalGates = gates.filter((g) => g.state !== "active");
  const links = detail.links ?? [];
  const hasExternalSources =
    externalSources.repoGroups.length > 0 || externalSources.otherItems.length > 0 || linkFormOpen;
  const decisions = detail.decisions ?? [];
  const criteria = detail.criteria ?? [];
  const rounds = detail.rounds ?? [];
  const events = timeline?.events ?? [];
  const showBriefGoal = Boolean(task.brief?.goal && !isRedundantBriefGoal(task.brief.goal, task.title));
  const outOfBounds = task.brief?.out_of_bounds ?? [];
  const hasBriefSection = Boolean(
    showBriefGoal ||
      outOfBounds.length > 0 ||
      criteria.length > 0 ||
      rounds.length > 0 ||
      task.brief?.expect_minutes,
  );
  const criteriaMetCount = criteria.filter((c) => c.state === "met").length;
  const criteriaActiveTotal = criteria.filter((c) => c.state !== "dropped").length || criteria.length;

  const hasQuickAddRow =
    canWrite &&
    ((decisions.length === 0 && !decisionFormOpen) ||
      (activeGates.length === 0 && !gateFormOpen && !terminal) ||
      (totalExternalSourceCount === 0 && boundRepositories.length === 0 && !linkFormOpen) ||
      (!task.external_run && !extRunFormOpen));

  return (
    <TaskDetailHeaderContext.Provider value={headerBridge}>
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-view"
        data-task-id={task.id}
        data-task-manager={task.manager}
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {/* Sticky v2-aligned top action bar: rail toggle + clean breadcrumb on left, primary CTA + ⋯ menu on right */}
        <header className="tasks-core-detail-bar" data-testid="task-detail-sticky-bar">
          <div className="flex min-w-0 flex-1 items-center gap-x-2 overflow-hidden text-label text-ink-2">
            {showRailToggle && onToggleRail && (
              <TasksRailToggle
                collapsed={railCollapsed}
                onToggle={onToggleRail}
                testId="tasks-toggle-rail"
              />
            )}
            {showMobileSidebarToggle && onToggleSidebar && (
              <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
            )}
            {onBack && (
              <Button tone="quiet" size="sm" icon="arrowLeft" onClick={onBack} className="whitespace-nowrap">
                {t("tasks-core.back_to_list")}
              </Button>
            )}

            {breadcrumb && (breadcrumb.direction || breadcrumb.parent || breadcrumb.childProgress) && (
              <nav
                aria-label={t("tasks-core.detail_breadcrumb_label")}
                data-testid="task-detail-breadcrumb"
                className="tasks-core-breadcrumb"
              >
                {breadcrumb.direction && (
                  breadcrumb.direction.onOpen ? (
                    <button
                      type="button"
                      data-testid="task-detail-direction"
                      title={breadcrumb.direction.label}
                      onClick={breadcrumb.direction.onOpen}
                      className="touch-hit tasks-core-breadcrumb-item text-ink-2 transition-colors hover:text-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
                    >
                      <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
                      <span className="truncate">{breadcrumb.direction.label}</span>
                    </button>
                  ) : (
                    <span
                      data-testid="task-detail-direction"
                      title={breadcrumb.direction.label}
                      className="tasks-core-breadcrumb-item text-ink-2"
                    >
                      <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
                      <span className="truncate">{breadcrumb.direction.label}</span>
                    </span>
                  )
                )}
                {breadcrumb.direction && breadcrumb.parent && (
                  <Icon name="chevronRight" size={11} stroke={2} className="shrink-0 text-ink-3" />
                )}
                {breadcrumb.parent && (
                  <button
                    type="button"
                    data-testid="task-detail-parent"
                    title={breadcrumb.parent.title}
                    onClick={breadcrumb.parent.onOpen}
                    className="touch-hit tasks-core-breadcrumb-item font-medium text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <Icon name="layers" size={12} stroke={2} className="shrink-0" />
                    <span className="truncate">{breadcrumb.parent.title}</span>
                  </button>
                )}
                {breadcrumb.childProgress && breadcrumb.childProgress.total > 0 && (
                  <>
                    {(breadcrumb.direction || breadcrumb.parent) && (
                      <span className="text-ink-3" aria-hidden="true">·</span>
                    )}
                    <span data-testid="task-detail-child-progress" className="inline-flex shrink-0 items-center gap-1.5 tabular-nums text-ink-3">
                      <span>
                        {t("tasks-core.detail_subtasks_count", {
                          done: breadcrumb.childProgress.done,
                          total: breadcrumb.childProgress.total,
                        })}
                      </span>
                      {(breadcrumb.childProgress.needsYou ?? 0) > 0 && (
                        <span className="font-medium text-attention">
                          {t("tasks-core.detail_subtasks_needs_you", { count: breadcrumb.childProgress.needsYou! })}
                        </span>
                      )}
                    </span>
                  </>
                )}
              </nav>
            )}
          </div>

          <div data-testid="task-detail-sticky-actions" className="ml-auto flex shrink-0 items-center gap-1.5">
            {!terminal && primaryActiveAgent ? (
              <>
                <Button
                  tone="primary"
                  size="sm"
                  icon="terminal"
                  testId="task-open-active-agent"
                  onClick={() => openAgentSession(primaryActiveAgent)}
                  className="whitespace-nowrap"
                >
                  {t("tasks-core.agent_open")}
                </Button>
                {canWrite && (
                  <Button
                    tone="secondary"
                    size="sm"
                    icon="check"
                    busy={busyAction === "done"}
                    testId="task-toggle-done"
                    onClick={toggleDone}
                    className="whitespace-nowrap"
                  >
                    {t("tasks-core.action_complete")}
                  </Button>
                )}
              </>
            ) : canWrite && !terminal ? (
              <>
                {/* nobody works on it: hand it to an Agent first, as the To-dos page does; Complete steps back */}
                <Button
                  tone="primary"
                  size="sm"
                  icon="hand"
                  testId="task-hand-over"
                  onClick={() => setHandingOver(true)}
                  className="whitespace-nowrap"
                >
                  {t("tasks-core.action_hand_over")}
                </Button>
                <Button
                  tone="secondary"
                  size="sm"
                  icon="check"
                  busy={busyAction === "done"}
                  testId="task-toggle-done"
                  onClick={toggleDone}
                  className="whitespace-nowrap"
                >
                  {t("tasks-core.action_complete")}
                </Button>
              </>
            ) : canWrite ? (
              <Button
                tone="primary"
                size="sm"
                icon="undo"
                busy={busyAction === "done"}
                testId="task-toggle-done"
                onClick={toggleDone}
                className="whitespace-nowrap"
              >
                {t("tasks-core.action_reopen")}
              </Button>
            ) : null}
            {handoverTodo && handingOver && (
              <HandoverDialog
                key={handoverTodo.id}
                open={handingOver}
                todo={handoverTodo}
                machines={machines}
                onClose={() => {
                  setHandingOver(false);
                  reload();
                }}
              />
            )}

            <span data-testid="task-detail-more-menu" className="inline-flex">
              <IconButton
                icon="more"
                label={t("tasks-core.more_options")}
                onClick={menu.open}
                active={Boolean(menu.anchor)}
              />
            </span>
            {menu.anchor && (
              <Menu
                anchor={menu.anchor}
                onClose={menu.close}
                align="right"
                items={moreMenuItems}
              />
            )}
          </div>
        </header>

        <div className="tasks-core-scroll">
          <div className="tasks-core-detail-body">
            {/* Transient refresh error notice when cached detail is still on screen */}
            {Boolean(error) && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2 text-tree-row text-ink-2" role="status">
                <span className="min-w-0 flex-1">{errorText(error)}</span>
                <Button tone="quiet" size="sm" icon="retry" onClick={reload}>
                  {t("tasks-core.retry")}
                </Button>
              </div>
            )}

            {!canWrite && (
              <div className="rounded-control border border-line bg-inset px-3 py-2 text-tree-row text-ink-2">
                {t("tasks-core.readonly_notice")}
              </div>
            )}

            {/* Structured Hero: Title, concise single-line meta & prominent wait banner */}
            <section className="task-detail-hero">
              <div className="flex flex-col gap-1">
                <div className="flex items-start gap-2">
                  {editingTitle && canWrite ? (
                    <textarea
                      ref={titleInputRef}
                      aria-label={t("tasks-core.title_label")}
                      aria-busy={savingTitle || undefined}
                      data-testid="task-title-input"
                      value={titleDraft}
                      disabled={savingTitle}
                      rows={1}
                      onChange={(e) => setTitleDraft(e.target.value.replace(/\r?\n/g, " "))}
                      onBlur={() => {
                        if (titleSkipBlurRef.current) {
                          titleSkipBlurRef.current = false;
                          return;
                        }
                        void commitTitleEdit();
                      }}
                      onKeyDown={(e) => {
                        if (composing(e.nativeEvent)) return;
                        if (e.key === "Enter" && !e.shiftKey) {
                          e.preventDefault();
                          titleSkipBlurRef.current = true;
                          void commitTitleEdit();
                        } else if (e.key === "Escape") {
                          e.preventDefault();
                          e.stopPropagation();
                          cancelEditTitle();
                        }
                      }}
                      className="tasks-core-title-input min-w-0 flex-1"
                    />
                  ) : canWrite ? (
                    <button
                      type="button"
                      data-testid="task-title-display"
                      aria-label={`${t("tasks-core.title_label")}: ${task.title}`}
                      title={t("tasks-core.click_to_edit_title")}
                      onClick={startEditTitle}
                      className="tasks-core-title-display min-w-0 flex-1"
                    >
                      <h1 className="m-0 text-inherit font-inherit leading-inherit [overflow-wrap:anywhere]">
                        {task.title}
                      </h1>
                    </button>
                  ) : (
                    <h1
                      data-testid="task-title-display"
                      className="tasks-core-title-readonly m-0 min-w-0 flex-1 [overflow-wrap:anywhere]"
                    >
                      {task.title}
                    </h1>
                  )}
                  {(savingTitle || titleSaved) && (
                    <span
                      data-testid="task-title-status"
                      aria-live="polite"
                      className="mt-2 shrink-0 text-submeta whitespace-nowrap text-ink-3"
                    >
                      {savingTitle ? t("tasks-core.saving") : t("tasks-core.saved")}
                    </span>
                  )}
                </div>

                {titleError && (
                  <div className="tasks-core-inline-error" role="alert" data-testid="task-title-error">
                    <span className="min-w-0 flex-1">{titleError}</span>
                    <span onMouseDown={(e) => e.preventDefault()}>
                      <Button
                        tone="quiet"
                        size="sm"
                        busy={savingTitle}
                        onClick={() => void commitTitleEdit()}
                      >
                        {t("tasks-core.retry_save")}
                      </Button>
                    </span>
                  </div>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 text-label text-ink-3" data-testid="task-detail-meta">
                <span
                  className="tasks-core-pill"
                  data-tone={tone}
                  data-testid="task-detail-status"
                >
                  <span
                    className="tasks-core-status-dot"
                    data-tone={tone}
                    data-phase={typeof parsedPhase === "string" ? parsedPhase : "unknown"}
                    aria-hidden="true"
                  />
                  <span>{taskStatusLabel(task)}</span>
                </span>

                {task.quiet && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span className="tasks-core-pill" data-tone="muted">
                      {t("tasks-core.action_quiet_on")}
                    </span>
                  </>
                )}

                {activeAgents.length > 0 && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span className="tabular-nums text-ink-2">
                      {t("tasks-core.agent_count", { count: activeAgents.length })}
                    </span>
                  </>
                )}

                {/* Single-assistant view omits redundant assistant name; shown only in multi-assistant hubs */}
                {managerDisplayName && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span data-testid="task-detail-manager" className="text-ink-2">
                      {t("tasks-core.meta_manager", { name: managerDisplayName })}
                    </span>
                  </>
                )}

                <span aria-hidden="true">·</span>
                <span className="tabular-nums">
                  {t("tasks-core.meta_updated", { time: ago(task.updated_at) || formatDate(task.updated_at) })}
                </span>
                <span aria-hidden="true">·</span>
                <span className="tabular-nums">
                  {t("tasks-core.meta_created", { time: formatDate(task.created_at) })}
                </span>
              </div>

              {/* Tier 1: 6-step lifecycle stage bar (reuses site-wide TodoStageBar without duplicate single PR link) */}
              {showStageBar && (
                <div className="task-detail-stage-wrap" data-testid="task-detail-stage-bar">
                  <TodoStageBar stage={task.stage} stageKind={task.stage_kind} done={terminal} />
                </div>
              )}
            </section>

            {/* Tier 1 signals: Start error -> Needs-you Ask -> Wait banner -> Active blocking gates */}
            {task.start_error && (
              <TaskStartFailureCard
                startError={task.start_error}
                failure={task.start_failure}
                retryWith={task.retry_with}
                canWrite={canWrite}
                busy={busyAction}
                onRetry={handleRetryStart}
              />
            )}

            {(visibleAsk || activeDismissal) && (
              <section
                className="tasks-core-card flex flex-col gap-3"
                data-emphasis={visibleAsk ? "attention" : undefined}
                data-testid="task-ask-card"
              >
                <div className="tasks-core-section-title mb-0">
                  <span className={cx("flex items-center gap-1.5", visibleAsk ? "text-attention" : "text-ink-2")}>
                    <Icon name="hand" size={14} />
                    {visibleAsk ? t("tasks-core.section_ask") : t("tasks-core.ask_dismissed_label")}
                  </span>
                  {activeDismissal && canWrite && (
                    <Button tone="quiet" size="sm" busy={busyAction === "undo-dismiss"} onClick={handleUndoDismiss}>
                      {t("tasks-core.ask_undo_dismiss")}
                    </Button>
                  )}
                </div>

                {visibleAsk && (
                  <>
                    <p className="text-sm font-medium text-ink [overflow-wrap:anywhere]">{visibleAsk.verdict}</p>

                    {options.length > 0 ? (
                      <div className="flex flex-wrap gap-2">
                        {options.map((opt) => {
                          const isRec = Boolean(visibleAsk.recommend && opt.label === visibleAsk.recommend);
                          return (
                            <Button
                              key={opt.label}
                              tone={isRec ? "primary" : "secondary"}
                              size="sm"
                              disabled={!canWrite}
                              busy={busyAction === `opt:${opt.label}`}
                              onClick={() => answerAskOption(opt.label)}
                            >
                              {opt.label}
                              {isRec ? ` · ${t("tasks-core.ask_recommended")}` : ""}
                            </Button>
                          );
                        })}
                      </div>
                    ) : takeKind ? (
                      <div className="flex flex-wrap gap-2">
                        <Button
                          tone="primary"
                          size="sm"
                          disabled={!canWrite}
                          busy={busyAction === "accept"}
                          onClick={acceptCurrentAsk}
                        >
                          {takeKind === "ack" ? t("tasks-core.ask_ack") : t("tasks-core.ask_accept")}
                        </Button>
                      </div>
                    ) : null}

                    {visibleAsk.outcome === "decide" && canWrite && (
                      <>
                        <div className="flex flex-wrap gap-1.5">
                          <Button tone="quiet" size="sm" busy={busyAction === "resp:decide_yourself"} onClick={() => answerAskResponse("decide_yourself")}>
                            {t("tasks-core.ask_decide_yourself")}
                          </Button>
                          <Button tone="quiet" size="sm" busy={busyAction === "resp:explain_first"} onClick={() => answerAskResponse("explain_first")}>
                            {t("tasks-core.ask_explain_first")}
                          </Button>
                          <Button tone="quiet" size="sm" busy={busyAction === "resp:not_what_i_asked"} onClick={() => answerAskResponse("not_what_i_asked")}>
                            {t("tasks-core.ask_not_what_i_asked")}
                          </Button>
                          <Button tone="quiet" size="sm" busy={busyAction === "ask-later"} onClick={handleAskLater}>
                            {t("tasks-core.ask_later")}
                          </Button>
                          <Button tone="quiet" size="sm" busy={busyAction === "dismiss"} onClick={handleDismissAsk}>
                            {t("tasks-core.ask_dismiss")}
                          </Button>
                        </div>

                        <div className="flex items-center gap-2">
                          <input
                            type="text"
                            value={askReplyText}
                            placeholder={t("tasks-core.ask_reply_placeholder")}
                            onChange={(e) => setAskReplyText(e.target.value)}
                            onKeyDown={(e) => {
                              if (e.key === "Enter" && askReplyText.trim()) {
                                e.preventDefault();
                                answerAskText();
                              }
                            }}
                            className="tasks-core-input flex-1"
                          />
                          <Button
                            tone="secondary"
                            size="sm"
                            disabled={!askReplyText.trim()}
                            busy={busyAction === "ask-text"}
                            onClick={answerAskText}
                          >
                            {t("tasks-core.ask_send")}
                          </Button>
                        </div>
                      </>
                    )}
                  </>
                )}
              </section>
            )}

            {waitReasonText && (
              <div
                className="task-detail-wait-banner"
                data-tone={tone}
                data-testid="task-detail-wait-banner"
              >
                <Icon
                  name={parsedPhase === "needs_you" ? "hand" : "clock"}
                  size={14}
                  stroke={2}
                  className="task-detail-wait-icon"
                />
                <span className="min-w-0 flex-1 font-medium text-ink [overflow-wrap:anywhere]">
                  {waitReasonText}
                </span>
                {task.wait?.until && (
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums whitespace-nowrap">
                    {t("tasks-core.wait_until", { time: formatDate(task.wait.until) })}
                  </span>
                )}
              </div>
            )}

            {(activeGates.length > 0 || gateFormOpen) && (
              <section className="task-detail-active-gates" data-testid="task-gates-section">
                <div className="task-detail-active-gates-head">
                  <span className="inline-flex items-center gap-1.5">
                    <Icon name="shieldAlert" size={14} className="shrink-0" />
                    <span>{t("tasks-core.section_active_gates")}</span>
                    {activeGates.length > 0 && (
                      <span className="tabular-nums opacity-80">{activeGates.length}</span>
                    )}
                  </span>
                  {canWrite && !terminal && (
                    <Button tone="quiet" size="sm" icon="plus" onClick={() => setGateFormOpen((v) => !v)}>
                      {t("tasks-core.gate_add")}
                    </Button>
                  )}
                </div>

                {gateFormOpen && canWrite && (
                  <form onSubmit={submitGate} className="flex flex-col gap-2 rounded-control border border-line bg-surface p-3">
                    <div className="flex flex-wrap gap-2">
                      {TASK_GATE_KINDS.map((kind) => (
                        <Button
                          key={kind}
                          tone={gateKind === kind ? "primary" : "secondary"}
                          size="sm"
                          onClick={() => setGateKind(kind)}
                        >
                          {gateKindLabel(kind)}
                        </Button>
                      ))}
                    </div>
                    <input
                      type="text"
                      value={gateTarget}
                      placeholder={t("tasks-core.gate_target_placeholder")}
                      onChange={(e) => setGateTarget(e.target.value)}
                      className="tasks-core-input"
                      required
                    />
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setGateFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button tone="primary" size="sm" type="submit" busy={busyAction === "add-gate"}>
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}

                {activeGates.length > 0 && (
                  <ul className="task-detail-active-gate-list">
                    {activeGates.map((g) => (
                      <li key={g.id} className="task-detail-active-gate-row" data-testid="task-active-gate-row">
                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
                          <span className="tasks-core-pill" data-tone={gateStateTone(g.state)}>
                            {gateStateLabel(g.state)}
                          </span>
                          <span className="text-tree-row font-medium text-ink">{gateKindLabel(g.kind)}</span>
                          <span className="min-w-0 truncate text-tree-row text-ink-2" title={g.target}>
                            {g.target}
                          </span>
                        </div>
                        {canWrite && (
                          <div className="flex shrink-0 items-center gap-1">
                            <Button
                              tone="secondary"
                              size="sm"
                              busy={busyAction === `sat:${g.id}`}
                              onClick={() =>
                                void runAction(`sat:${g.id}`, async () => {
                                  await satisfyTaskGate(task.id, g.id, targetManager);
                                  toast(t("tasks-core.gate_satisfied"), "ok");
                                  onMutated?.();
                                  reload();
                                })
                              }
                            >
                              {t("tasks-core.gate_satisfy")}
                            </Button>
                            <Button
                              tone="quiet"
                              size="sm"
                              busy={busyAction === `rmg:${g.id}`}
                              onClick={() =>
                                void runAction(`rmg:${g.id}`, async () => {
                                  await removeTaskGate(task.id, g.id, targetManager);
                                  toast(t("tasks-core.gate_removed"), "ok");
                                  onMutated?.();
                                  reload();
                                })
                              }
                            >
                              {t("tasks-core.gate_remove")}
                            </Button>
                          </div>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
              </section>
            )}

            {/* Tier 2: External Sources & Deliverables (typed by GitHub/GitLab repo cards vs Feishu/Docs/Web) */}
            {hasExternalSources && (
              <section className="tasks-core-section flex flex-col gap-2.5" data-testid="task-links-section">
                <div className="tasks-core-section-heading">
                  <span className="inline-flex items-center gap-1.5">
                    <span>{t("tasks-core.section_sources")}</span>
                    {totalExternalSourceCount > 0 && (
                      <span className="font-normal text-ink-3 tabular-nums">{totalExternalSourceCount}</span>
                    )}
                  </span>
                  {canWrite && (
                    <Button
                      tone="quiet"
                      size="sm"
                      icon="plus"
                      testId="task-links-add-trigger"
                      onClick={() => setLinkFormOpen((v) => !v)}
                    >
                      {t("tasks-core.link_add_source")}
                    </Button>
                  )}
                </div>

                {/* A. Code Repositories & PR / MR / Issue grouped card */}
                {externalSources.repoGroups.length > 0 && (
                  <div className="task-detail-repo-card" data-testid="task-links-repo-card">
                    {externalSources.repoGroups.map((group) => (
                      <div
                        key={group.key}
                        className="task-detail-repo-group"
                        data-testid="task-links-repo-group"
                        data-repo-provider={group.provider}
                      >
                        <div className="task-detail-repo-head">
                          {group.provider === "github" || group.provider === "gitlab" || group.provider.startsWith("ext:") || group.provider.startsWith("node:") ? (
                            <RepositoryMark provider={group.provider} size={14} />
                          ) : (
                            <Icon name="git" size={14} className="shrink-0 text-ink-3" />
                          )}
                          {group.repoUrl ? (
                            <a
                              href={group.repoUrl}
                              target="_blank"
                              rel="noopener noreferrer"
                              data-repo-header-link
                              aria-label={t("tasks-core.link_repo_open_aria", { repo: group.address })}
                              title={group.repoUrl}
                              className="task-detail-repo-address-link"
                            >
                              <span className="truncate">{group.address}</span>
                              <Icon name="external" size={11} className="shrink-0 text-ink-3" />
                            </a>
                          ) : (
                            <span className="task-detail-repo-address-static">
                              <span className="truncate">{group.address}</span>
                            </span>
                          )}
                          <div className="flex shrink-0 items-center gap-1.5">
                            {group.hasDelivery && (
                              <span className="tasks-core-pill" data-tone="green">
                                {t("tasks-core.link_role_delivery")}
                              </span>
                            )}
                            {!group.hasDelivery && group.hasReference && (
                              <span className="tasks-core-pill" data-tone="muted">
                                {t("tasks-core.link_role_reference")}
                              </span>
                            )}
                            {group.items.length > 0 && (
                              <span
                                className="tasks-core-pill tabular-nums"
                                data-tone="muted"
                                data-testid="task-links-repo-count"
                              >
                                {group.items.length}
                              </span>
                            )}
                          </div>
                        </div>

                        {group.items.length > 0 && (
                          <ul className="task-detail-repo-items">
                            {group.items.map((item) => {
                              const stateLabel = repoItemStateLabel(item);
                              const itemLabel = item.title || codeItemKindLabel(item.itemKind);
                              return (
                                <li
                                  key={item.link.id}
                                  className="task-detail-repo-item"
                                  data-testid="task-links-repo-item"
                                  data-item-kind={item.itemKind}
                                  data-link-role={item.link.role}
                                >
                                  <Icon
                                    name={codeItemIcon(item.itemKind)}
                                    size={14}
                                    className="shrink-0 text-ink-3"
                                  />
                                  {item.safeUrl ? (
                                    <a
                                      href={item.safeUrl}
                                      target="_blank"
                                      rel="noopener noreferrer"
                                      data-task-link-anchor
                                      aria-label={t("tasks-core.link_open_aria", {
                                        label: item.numberTag ? `${itemLabel} ${item.numberTag}` : itemLabel,
                                      })}
                                      title={item.safeUrl}
                                      className="task-detail-repo-item-anchor"
                                    >
                                      <span className="task-detail-repo-item-title">{itemLabel}</span>
                                      {item.numberTag && (
                                        <span className="task-detail-repo-item-num">{item.numberTag}</span>
                                      )}
                                      <Icon name="external" size={11} className="ml-auto shrink-0 self-center text-ink-3" />
                                    </a>
                                  ) : (
                                    <span className="task-detail-repo-item-static">
                                      <span className="task-detail-repo-item-title">{itemLabel}</span>
                                      {item.numberTag && (
                                        <span className="task-detail-repo-item-num">{item.numberTag}</span>
                                      )}
                                    </span>
                                  )}
                                  <div className="flex shrink-0 items-center gap-1.5">
                                    {stateLabel && (
                                      <span className="tasks-core-pill" data-tone={item.stateTone}>
                                        {stateLabel}
                                      </span>
                                    )}
                                    {item.binding && (() => {
                                      const binding = item.binding;
                                      const paused = binding.policy?.mode === "off";
                                      const bindingManager = targetManager ?? effectiveManager;
                                      return (
                                        <>
                                          <span
                                            className="tasks-core-pill"
                                            data-tone={paused ? "muted" : "ai"}
                                            data-testid="task-binding-status"
                                            data-binding-state={paused ? "paused" : "following"}
                                          >
                                            <Icon name={paused ? "pause" : "loop"} size={11} />
                                            <span>{paused ? t("tasks-core.binding_paused") : t("tasks-core.binding_following")}</span>
                                          </span>
                                          {canWrite && bindingManager && (
                                            <>
                                              <Button
                                                tone="quiet"
                                                size="sm"
                                                testId="task-binding-toggle"
                                                busy={busyAction === `btog:${binding.id}`}
                                                onClick={() =>
                                                  void runAction(`btog:${binding.id}`, async () => {
                                                    const nextMode = paused ? "realtime" : "off";
                                                    const updated = await saveExternalBinding(
                                                      bindingManager,
                                                      {
                                                        target_kind: binding.target_kind,
                                                        target_id: binding.target_id,
                                                        external_ref: binding.external_ref,
                                                        policy: { ...binding.policy, mode: nextMode },
                                                      },
                                                      binding.id,
                                                    );
                                                    setExternalBindings((prev) =>
                                                      prev.map((b) => (b.id === binding.id ? updated : b)),
                                                    );
                                                    toast(t(paused ? "tasks-core.binding_resumed_toast" : "tasks-core.binding_paused_toast"), "ok");
                                                    onMutated?.();
                                                  })
                                                }
                                              >
                                                {paused ? t("tasks-core.binding_resume") : t("tasks-core.binding_pause")}
                                              </Button>
                                              <Button
                                                tone="quiet"
                                                size="sm"
                                                testId="task-binding-unbind"
                                                busy={busyAction === `bdel:${binding.id}`}
                                                onClick={() =>
                                                  void runAction(`bdel:${binding.id}`, async () => {
                                                    await deleteExternalBinding(bindingManager, binding.id);
                                                    setExternalBindings((prev) => prev.filter((b) => b.id !== binding.id));
                                                    toast(t("tasks-core.binding_unbound_toast"), "ok");
                                                    onMutated?.();
                                                    reload();
                                                  })
                                                }
                                              >
                                                {t("tasks-core.binding_unbind")}
                                              </Button>
                                            </>
                                          )}
                                        </>
                                      );
                                    })()}
                                    {canWrite && !item.bindingOnly && (
                                      <IconButton
                                        icon="x"
                                        size={24}
                                        iconSize={12}
                                        label={item.inboxItemId ? t("tasks-core.link_inbox_unlink") : t("tasks-core.link_remove")}
                                        disabled={busyAction === `rml:${item.link.id}`}
                                        onClick={() =>
                                          void runAction(`rml:${item.link.id}`, async () => {
                                            if (item.inboxItemId) {
                                              await unlinkInboxItemFromTask(task.id, item.inboxItemId, targetManager);
                                              toast(t("tasks-core.link_inbox_unlinked"), "ok");
                                            } else {
                                              await removeTaskLink(task.id, item.link.id, targetManager);
                                              toast(t("tasks-core.link_removed"), "ok");
                                            }
                                            onMutated?.();
                                            reload();
                                          })
                                        }
                                      />
                                    )}
                                  </div>
                                </li>
                              );
                            })}
                          </ul>
                        )}
                      </div>
                    ))}

                    {canWrite && (
                      <form
                        noValidate
                        onSubmit={submitQuickRepoLink}
                        className="task-detail-repo-paste-form"
                        data-testid="task-links-quick-paste-form"
                      >
                        <div className="task-detail-repo-paste-row">
                          <input
                            type="url"
                            inputMode="url"
                            autoComplete="off"
                            spellCheck={false}
                            value={quickPasteUrl}
                            disabled={busyAction === "quick-link"}
                            data-testid="task-links-quick-paste-input"
                            aria-label={t("tasks-core.link_quick_paste_aria")}
                            placeholder={t("tasks-core.link_quick_paste_placeholder")}
                            onChange={(e) => {
                              setQuickPasteUrl(e.target.value);
                              if (quickPasteError) setQuickPasteError("");
                            }}
                            className="task-detail-repo-paste-input"
                          />
                          <Button
                            type="submit"
                            tone="secondary"
                            size="sm"
                            icon="link"
                            busy={busyAction === "quick-link"}
                            disabled={!quickPasteUrl.trim() || busyAction === "quick-link"}
                            testId="task-links-quick-paste-submit"
                            className="whitespace-nowrap"
                          >
                            {t("tasks-core.link_quick_paste_submit")}
                          </Button>
                        </div>
                        {quickPasteError && (
                          <p
                            role="alert"
                            data-testid="task-links-quick-paste-error"
                            className="m-0 text-submeta text-red"
                          >
                            {quickPasteError}
                          </p>
                        )}
                      </form>
                    )}
                  </div>
                )}

                {/* B. Feishu / Docs / Web / Other External Sources */}
                {externalSources.otherItems.length > 0 && (
                  <div className="task-detail-other-card" data-testid="task-links-other-group">
                    <ul className="task-detail-other-list">
                      {externalSources.otherItems.map((item) => {
                        const badgeText = otherSourceBadgeLabel(item.sourceKind, item.link.kind, item.host);
                        const inboxNavRoute =
                          !item.safeUrl && item.inboxItemId
                            ? itemRoute({ id: item.inboxItemId, manager: targetManager })
                            : undefined;
                        const binding = item.binding;
                        const bindingPaused = binding?.policy?.mode === "off";
                        const bindingManager = targetManager ?? effectiveManager;
                        const rowInner = (
                          <>
                            <span
                              className="task-detail-source-icon"
                              data-source={item.sourceKind}
                              data-source-icon={otherSourceIcon(item.sourceKind)}
                              aria-hidden="true"
                            >
                              <Icon name={otherSourceIcon(item.sourceKind)} size={13} />
                            </span>
                            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="task-detail-other-title" title={item.title}>{item.title}</span>
                                <span className="task-detail-link-kind">{badgeText}</span>
                                {!binding && (
                                  <span className="tasks-core-pill" data-tone={linkRoleTone(item.link.role)}>
                                    {linkRoleLabel(item.link.role)}
                                  </span>
                                )}
                                {binding && (
                                  <span
                                    className="tasks-core-pill"
                                    data-tone={bindingPaused ? "muted" : "ai"}
                                    data-testid="task-binding-status"
                                    data-binding-state={bindingPaused ? "paused" : "following"}
                                  >
                                    <Icon name={bindingPaused ? "pause" : "loop"} size={11} />
                                    <span>{bindingPaused ? t("tasks-core.binding_paused") : t("tasks-core.binding_following")}</span>
                                  </span>
                                )}
                              </div>
                              {item.secondaryRef && (
                                <span
                                  className="truncate text-submeta text-ink-3"
                                  title={item.secondaryRef}
                                  data-testid="task-links-other-detail"
                                >
                                  {item.secondaryRef}
                                </span>
                              )}
                            </div>
                            {item.safeUrl && (
                              <Icon name="external" size={12} stroke={2} className="shrink-0 text-ink-3" />
                            )}
                          </>
                        );
                        return (
                          <li
                            key={item.link.id}
                            className="task-detail-other-item"
                            data-testid="task-links-other-item"
                            data-source-type={item.sourceKind}
                            data-link-role={item.link.role}
                          >
                            {item.safeUrl ? (
                              <a
                                href={item.safeUrl}
                                target="_blank"
                                rel="noopener noreferrer"
                                data-task-link-anchor
                                aria-label={t("tasks-core.link_open_aria", { label: item.title })}
                                title={item.safeUrl}
                                className="task-detail-other-anchor"
                              >
                                {rowInner}
                              </a>
                            ) : inboxNavRoute ? (
                              <a
                                href={href(inboxNavRoute)}
                                onClick={(e) => onLinkClick(e, inboxNavRoute)}
                                data-task-inbox-anchor
                                className="task-detail-other-anchor"
                              >
                                {rowInner}
                              </a>
                            ) : (
                              <div className="task-detail-other-static">{rowInner}</div>
                            )}
                            <div className="flex shrink-0 items-center gap-1">
                              {binding && canWrite && bindingManager && (
                                <>
                                  <Button
                                    tone="quiet"
                                    size="sm"
                                    testId="task-binding-toggle"
                                    busy={busyAction === `btog:${binding.id}`}
                                    onClick={() =>
                                      void runAction(`btog:${binding.id}`, async () => {
                                        const nextMode = bindingPaused ? "realtime" : "off";
                                        const updated = await saveExternalBinding(
                                          bindingManager,
                                          {
                                            target_kind: binding.target_kind,
                                            target_id: binding.target_id,
                                            external_ref: binding.external_ref,
                                            policy: { ...binding.policy, mode: nextMode },
                                          },
                                          binding.id,
                                        );
                                        setExternalBindings((prev) =>
                                          prev.map((b) => (b.id === binding.id ? updated : b)),
                                        );
                                        toast(t(bindingPaused ? "tasks-core.binding_resumed_toast" : "tasks-core.binding_paused_toast"), "ok");
                                        onMutated?.();
                                      })
                                    }
                                  >
                                    {bindingPaused ? t("tasks-core.binding_resume") : t("tasks-core.binding_pause")}
                                  </Button>
                                  <Button
                                    tone="quiet"
                                    size="sm"
                                    testId="task-binding-unbind"
                                    busy={busyAction === `bdel:${binding.id}`}
                                    onClick={() =>
                                      void runAction(`bdel:${binding.id}`, async () => {
                                        await deleteExternalBinding(bindingManager, binding.id);
                                        setExternalBindings((prev) => prev.filter((b) => b.id !== binding.id));
                                        toast(t("tasks-core.binding_unbound_toast"), "ok");
                                        onMutated?.();
                                        reload();
                                      })
                                    }
                                  >
                                    {t("tasks-core.binding_unbind")}
                                  </Button>
                                </>
                              )}
                              {canWrite && !item.bindingOnly && (
                                <IconButton
                                  icon="x"
                                  size={24}
                                  iconSize={12}
                                  label={item.inboxItemId ? t("tasks-core.link_inbox_unlink") : t("tasks-core.link_remove")}
                                  disabled={busyAction === `rml:${item.link.id}`}
                                  onClick={() =>
                                    void runAction(`rml:${item.link.id}`, async () => {
                                      if (item.inboxItemId) {
                                        await unlinkInboxItemFromTask(task.id, item.inboxItemId, targetManager);
                                        toast(t("tasks-core.link_inbox_unlinked"), "ok");
                                      } else {
                                        await removeTaskLink(task.id, item.link.id, targetManager);
                                        toast(t("tasks-core.link_removed"), "ok");
                                      }
                                      onMutated?.();
                                      reload();
                                    })
                                  }
                                />
                              )}
                            </div>
                          </li>
                        );
                      })}
                    </ul>
                  </div>
                )}

                {/* C. Add other external source (URL-first auto-detection + collapsible manual kind/ref) */}
                {linkFormOpen && canWrite && (
                  <form
                    onSubmit={submitLink}
                    data-testid="task-links-add-form"
                    className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3"
                  >
                    <input
                      type="url"
                      inputMode="url"
                      value={linkUrl}
                      placeholder={t("tasks-core.link_url_primary_placeholder")}
                      onChange={(e) => {
                        const nextUrl = e.target.value;
                        setLinkUrl(nextUrl);
                        const parsed = parseExternalSourceUrl(nextUrl);
                        if (parsed && !linkRoleTouched) {
                          setLinkRole(parsed.role);
                        }
                      }}
                      className="tasks-core-input"
                    />
                    {detectedLinkUrl && (
                      <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-2" data-testid="task-links-detected">
                        <span className="tasks-core-pill" data-tone="ai">
                          {t("tasks-core.link_detected_prefix", { kind: detectedUrlLabel(detectedLinkUrl.kind) })}
                        </span>
                        <span className="truncate text-ink-3">{detectedLinkUrl.external_ref}</span>
                      </div>
                    )}
                    <div className="flex flex-wrap items-center gap-2">
                      <input
                        type="text"
                        value={linkLabel}
                        placeholder={t("tasks-core.link_label_placeholder")}
                        onChange={(e) => setLinkLabel(e.target.value)}
                        className="tasks-core-input min-w-0 flex-1"
                      />
                      <div className="flex flex-wrap gap-1.5">
                        {TASK_LINK_ROLES.map((role) => (
                          <Button
                            key={role}
                            tone={linkRole === role ? "primary" : "secondary"}
                            size="sm"
                            onClick={() => {
                              setLinkRole(role);
                              setLinkRoleTouched(true);
                            }}
                          >
                            {linkRoleLabel(role)}
                          </Button>
                        ))}
                      </div>
                    </div>
                    <DisclosureSection className="text-submeta text-ink-3" bodyClassName="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2"
                      headerClassName="flex w-full min-w-0 select-none items-center gap-1.5 py-0.5 font-medium text-ink-2" header={t("tasks-core.link_advanced_fields")}>
                        <input
                          type="text"
                          value={linkKind}
                          placeholder={t("tasks-core.link_kind_placeholder")}
                          onChange={(e) => setLinkKind(e.target.value)}
                          className="tasks-core-input"
                        />
                        <input
                          type="text"
                          value={linkRef}
                          placeholder={t("tasks-core.link_ref_placeholder")}
                          onChange={(e) => setLinkRef(e.target.value)}
                          className="tasks-core-input"
                        />
                    </DisclosureSection>
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setLinkFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button
                        tone="primary"
                        size="sm"
                        type="submit"
                        disabled={!(detectedLinkUrl || (linkKind.trim() && linkRef.trim()))}
                        busy={busyAction === "add-link"}
                      >
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}
              </section>
            )}

            {/* Tier 3: Execution & Acceptance (shown only when populated) */}
            {hasBriefSection && (
              <section className="tasks-core-section flex flex-col gap-3" data-testid="task-brief-section">
                <div className="tasks-core-section-heading">
                  <span className="inline-flex items-center gap-2">
                    <span>{t("tasks-core.section_brief")}</span>
                    {criteria.length > 0 && (
                      <span
                        className="tasks-core-pill tabular-nums"
                        data-tone={criteriaMetCount === criteriaActiveTotal ? "green" : "muted"}
                        data-testid="task-criteria-progress"
                      >
                        {t("tasks-core.criteria_progress", { met: criteriaMetCount, total: criteriaActiveTotal })}
                      </span>
                    )}
                  </span>
                  {task.brief?.expect_minutes ? (
                    <span className="font-normal text-ink-3">
                      {t("tasks-core.brief_expect")}: {t("tasks-core.brief_expect_minutes", { minutes: task.brief.expect_minutes })}
                    </span>
                  ) : null}
                </div>

                {showBriefGoal && task.brief?.goal && (
                  <div className="flex flex-col gap-0.5" data-testid="task-brief-goal">
                    <span className="text-submeta font-medium text-ink-3">{t("tasks-core.brief_goal")}</span>
                    <p className="text-meta text-ink whitespace-pre-wrap [overflow-wrap:anywhere]">{task.brief.goal}</p>
                  </div>
                )}

                {outOfBounds.length > 0 && (
                  <div className="flex flex-col gap-0.5">
                    <span className="text-submeta font-medium text-ink-3">{t("tasks-core.brief_out_of_bounds")}</span>
                    <ul className="list-disc pl-4 text-tree-row text-ink-2">
                      {outOfBounds.map((item, idx) => (
                        <li key={idx} className="[overflow-wrap:anywhere]">{item}</li>
                      ))}
                    </ul>
                  </div>
                )}

                {criteria.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    <span className="text-submeta font-medium text-ink-3">{t("tasks-core.brief_criteria")}</span>
                    <ul className="tasks-core-criteria-list" data-testid="task-criteria-list">
                      {criteria.map((c, idx) => (
                        <li key={idx} className="tasks-core-criteria-item">
                          <div className="tasks-core-criteria-head">
                            <span className="min-w-0 flex-1 text-meta text-ink [overflow-wrap:anywhere]">{c.criterion}</span>
                            <span className="tasks-core-pill" data-tone={criterionStateTone(c.state)}>
                              {criterionStateLabel(c.state)}
                            </span>
                          </div>
                          {c.evidence && (
                            <p className="tasks-core-criteria-evidence">{c.evidence}</p>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}

                {rounds.length > 0 && (
                  <DisclosureSection className="rounded-control border border-line bg-inset/70 px-3 py-2"
                    headerClassName="flex w-full min-w-0 items-center gap-1.5 text-tree-row font-medium text-ink-2" header={t("tasks-core.brief_rounds", { count: rounds.length })}>
                    <ul className="mt-2 flex flex-col gap-1.5">
                      {rounds.map((r, idx) => (
                        <li key={idx} className="flex flex-wrap items-baseline justify-between gap-2 border-t border-line pt-1.5 text-label text-ink-2">
                          <span className="font-medium text-ink">
                            {t("tasks-core.round_label", { round: r.round ?? idx + 1 })}
                            {r.verdict ? ` · ${r.verdict}` : r.status ? ` · ${r.status}` : ""}
                          </span>
                          <span className="text-ink-3 tabular-nums">
                            {r.estimate_minutes ? t("tasks-core.brief_expect_minutes", { minutes: r.estimate_minutes }) : ""}
                            {r.at ? ` · ${formatDate(r.at)}` : ""}
                          </span>
                          {(r.summary || r.note) && (
                            <p className="w-full text-ink-2 [overflow-wrap:anywhere]">{r.summary || r.note}</p>
                          )}
                        </li>
                      ))}
                    </ul>
                  </DisclosureSection>
                )}
              </section>
            )}

            {/* Tier 3: Linked Agents (active rows compact inline; released/past sessions folded by default) */}
            {task.agents.length > 0 && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-agents-section">
                <div className="tasks-core-section-heading">
                  <span>{t("tasks-core.section_agents")}</span>
                  <span className="font-normal text-ink-3 tabular-nums">
                    {t("tasks-core.agent_count", { count: task.agents.length })}
                  </span>
                </div>

                {activeAgents.length > 0 && (
                  <ul className="flex flex-col gap-1.5" data-testid="task-agents-active-list">
                    {activeAgents.map((ag) => (
                      <li
                        key={`${ag.machine_id}/${ag.session_id}`}
                        className="task-detail-agent-row"
                        data-testid="task-agent-row"
                        data-agent-active="true"
                      >
                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
                          <Icon name="agent" size={14} className="shrink-0 text-ink-2" />
                          <span className="truncate text-meta font-medium text-ink">
                            {ag.title?.trim() || ag.session_id}
                          </span>
                          <span className="tasks-core-pill" data-tone="green">
                            {t("tasks-core.agent_active")}
                          </span>
                          <span className="truncate text-submeta text-ink-3">
                            {[ag.machine_id, ag.agent, ago(ag.linked_at)].filter(Boolean).join(" · ")}
                          </span>
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5">
                          <Button
                            tone="secondary"
                            size="sm"
                            icon="arrowUpRight"
                            onClick={() => openAgentSession(ag)}
                          >
                            {t("tasks-core.agent_open")}
                          </Button>
                          {canWrite && (
                            <Button
                              tone="quiet"
                              size="sm"
                              busy={busyAction === `ub:${ag.machine_id}/${ag.session_id}`}
                              onClick={() =>
                                void runAction(`ub:${ag.machine_id}/${ag.session_id}`, async () => {
                                  await unbindTaskAgent(task.id, ag.machine_id, ag.session_id, targetManager);
                                  toast(t("tasks-core.agent_unlinked"), "ok");
                                  onMutated?.();
                                  reload();
                                })
                              }
                            >
                              {t("tasks-core.agent_unbind")}
                            </Button>
                          )}
                        </div>
                      </li>
                    ))}
                  </ul>
                )}

                {historyAgents.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    <button
                      type="button"
                      data-testid="task-agents-history-toggle"
                      aria-expanded={historyAgentsExpanded}
                      onClick={() => setHistoryAgentsExpanded((v) => !v)}
                      className="task-detail-history-toggle"
                    >
                      <Icon
                        name="chevron"
                        size={11}
                        stroke={2.2}
                        className={cx("task-detail-notes-chevron", historyAgentsExpanded && "rotate-180")}
                      />
                      <span>
                        {historyAgentsExpanded
                          ? t("tasks-core.agents_history_collapse")
                          : t("tasks-core.agents_history_expand", { count: historyAgents.length })}
                      </span>
                    </button>
                    {historyAgentsExpanded && (
                      <ul className="flex flex-col gap-1.5" data-testid="task-agents-history-list">
                        {historyAgents.map((ag) => (
                          <li
                            key={`${ag.machine_id}/${ag.session_id}`}
                            className="task-detail-agent-row"
                            data-testid="task-agent-row"
                            data-agent-active="false"
                          >
                            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
                              <Icon name="agent" size={14} className="shrink-0 text-ink-3" />
                              <span className="truncate text-meta font-medium text-ink-2">
                                {ag.title?.trim() || ag.session_id}
                              </span>
                              <span className="tasks-core-pill" data-tone="muted">
                                {t("tasks-core.agent_released")}
                              </span>
                              <span className="truncate text-submeta text-ink-3">
                                {[ag.machine_id, ag.agent, ago(ag.linked_at)].filter(Boolean).join(" · ")}
                              </span>
                            </div>
                            <div className="flex shrink-0 items-center gap-1.5">
                              <Button
                                tone="quiet"
                                size="sm"
                                icon="arrowUpRight"
                                onClick={() => openAgentSession(ag)}
                              >
                                {t("tasks-core.agent_open")}
                              </Button>
                              {canWrite && (
                                <Button
                                  tone="quiet"
                                  size="sm"
                                  busy={busyAction === `ub:${ag.machine_id}/${ag.session_id}`}
                                  onClick={() =>
                                    void runAction(`ub:${ag.machine_id}/${ag.session_id}`, async () => {
                                      await unbindTaskAgent(task.id, ag.machine_id, ag.session_id, targetManager);
                                      toast(t("tasks-core.agent_unlinked"), "ok");
                                      onMutated?.();
                                      reload();
                                    })
                                  }
                                >
                                  {t("tasks-core.agent_unbind")}
                                </Button>
                              )}
                            </div>
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
              </section>
            )}

            {/* Tier 3: External Run state (shown only when populated or editing) */}
            {(Boolean(task.external_run) || extRunFormOpen) && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-external-run-section">
                <div className="tasks-core-section-heading">
                  <span>{t("tasks-core.section_external_run")}</span>
                  {canWrite && (
                    <div className="flex items-center gap-1.5">
                      <Button tone="quiet" size="sm" icon="pencil" onClick={openExternalRunEditor}>
                        {t("tasks-core.external_run_edit")}
                      </Button>
                      {task.external_run && (
                        <Button
                          tone="quiet"
                          size="sm"
                          busy={busyAction === "clear-ext"}
                          onClick={() =>
                            void runAction("clear-ext", async () => {
                              const reply = await clearTaskExternalRun(task.id, targetManager);
                              applyTaskWrittenToCache(reply.task);
                              toast(t("tasks-core.external_run_cleared"), "ok");
                              onMutated?.();
                              reload();
                            })
                          }
                        >
                          {t("tasks-core.external_run_clear")}
                        </Button>
                      )}
                    </div>
                  )}
                </div>

                {extRunFormOpen && canWrite && (
                  <form onSubmit={submitExternalRun} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3">
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <input
                        type="text"
                        value={extSource}
                        placeholder={t("tasks-core.external_run_source_placeholder")}
                        onChange={(e) => setExtSource(e.target.value)}
                        className="tasks-core-input"
                        required
                      />
                      <input
                        type="text"
                        value={extRunId}
                        placeholder={t("tasks-core.external_run_id_placeholder")}
                        onChange={(e) => setExtRunId(e.target.value)}
                        className="tasks-core-input"
                        required
                      />
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {TASK_EXTERNAL_RUN_STATUSES.map((st) => (
                        <Button
                          key={st}
                          tone={extStatus === st ? "primary" : "secondary"}
                          size="sm"
                          onClick={() => setExtStatus(st)}
                        >
                          {externalRunStatusLabel(st)}
                        </Button>
                      ))}
                    </div>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <input
                        type="text"
                        value={extSummary}
                        placeholder={t("tasks-core.external_run_summary_placeholder")}
                        onChange={(e) => setExtSummary(e.target.value)}
                        className="tasks-core-input"
                      />
                      <input
                        type="url"
                        value={extUrl}
                        placeholder={t("tasks-core.external_run_url_placeholder")}
                        onChange={(e) => setExtUrl(e.target.value)}
                        className="tasks-core-input"
                      />
                    </div>
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setExtRunFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button tone="primary" size="sm" type="submit" busy={busyAction === "put-external-run"}>
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}

                {task.external_run && (
                  <div className="tasks-core-item-row">
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="tasks-core-pill" data-tone={externalRunTone(task.external_run.status)}>
                          {externalRunStatusLabel(task.external_run.status)}
                        </span>
                        <span className="truncate text-meta font-medium text-ink">
                          {task.external_run.source} / {task.external_run.run_id}
                        </span>
                      </div>
                      {task.external_run.summary && (
                        <p className="text-tree-row text-ink-2 [overflow-wrap:anywhere]">{task.external_run.summary}</p>
                      )}
                      <span className="text-submeta text-ink-3 tabular-nums">
                        {t("tasks-core.meta_updated", { time: ago(task.external_run.updated_at) || formatDate(task.external_run.updated_at) })}
                      </span>
                    </div>
                    {(() => {
                      const safeRunUrl = safeWebURL(task.external_run.url);
                      return safeRunUrl ? (
                        <Button tone="quiet" size="sm" icon="external" href={safeRunUrl}>
                          {t("tasks-core.link_open")}
                        </Button>
                      ) : null;
                    })()}
                  </div>
                )}
              </section>
            )}

            {/* Tier 4: Conclusions & Description (Recorded Decisions P4-18c + Markdown Notes P4-18b + Images) */}
            {(decisions.length > 0 || decisionFormOpen) && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-decisions-section">
                <div className="tasks-core-section-heading">
                  <span className="inline-flex items-center gap-1.5">
                    <span>{t("tasks-core.section_decisions")}</span>
                    {decisions.length > 0 && (
                      <span className="font-normal text-ink-3 tabular-nums" data-testid="task-decisions-count">
                        {decisions.length}
                      </span>
                    )}
                  </span>
                  {canWrite && (
                    <Button tone="quiet" size="sm" icon="plus" onClick={() => setDecisionFormOpen((v) => !v)}>
                      {t("tasks-core.decision_add")}
                    </Button>
                  )}
                </div>

                {decisionFormOpen && canWrite && (
                  <form onSubmit={submitDecision} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3">
                    <input
                      type="text"
                      value={decisionQuestion}
                      placeholder={t("tasks-core.decision_question_placeholder")}
                      onChange={(e) => setDecisionQuestion(e.target.value)}
                      className="tasks-core-input"
                      required
                    />
                    <input
                      type="text"
                      value={decisionChoice}
                      placeholder={t("tasks-core.decision_choice_placeholder")}
                      onChange={(e) => setDecisionChoice(e.target.value)}
                      className="tasks-core-input"
                      required
                    />
                    <input
                      type="text"
                      value={decisionReason}
                      placeholder={t("tasks-core.decision_reason_placeholder")}
                      onChange={(e) => setDecisionReason(e.target.value)}
                      className="tasks-core-input"
                    />
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setDecisionFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button tone="primary" size="sm" type="submit" busy={busyAction === "record-decision"}>
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}

                {decisionGroups.length > 0 && (
                  <div className="tasks-core-decision-card">
                    <ul id={decisionsListId} className="tasks-core-decision-list" data-testid="task-decisions-list">
                      {visibleDecisionGroups.map((group) => {
                        const timeLabel = ago(group.latestCreatedAt) || formatDate(group.latestCreatedAt);
                        const fullTime = formatDate(group.latestCreatedAt, { dateStyle: "medium", timeStyle: "short" });
                        const isGrouped = group.entries.length >= 2;
                        return (
                          <li
                            key={group.key}
                            className="tasks-core-decision-item"
                            data-outcome={group.isOutcome ? "true" : undefined}
                            data-grouped={isGrouped ? "true" : undefined}
                          >
                            <div className="tasks-core-decision-head">
                              <span className="tasks-core-decision-title-wrap">
                                {group.isOutcome && <span className="tasks-core-decision-dot" aria-hidden="true" />}
                                <span className="tasks-core-decision-question">{group.question}</span>
                                {isGrouped && (
                                  <>
                                    <span className="text-ink-3" aria-hidden="true">·</span>
                                    <span
                                      className="tasks-core-decision-count"
                                      data-testid="task-decision-group-count"
                                      aria-label={t("tasks-core.decision_group_count", { count: group.entries.length })}
                                    >
                                      {group.entries.length}
                                    </span>
                                  </>
                                )}
                              </span>
                              {timeLabel && (
                                <span className="tasks-core-decision-time" title={fullTime}>
                                  {timeLabel}
                                </span>
                              )}
                            </div>
                            {isGrouped ? (
                              <ul className="tasks-core-decision-points">
                                {group.entries.map((entry) => (
                                  <li key={entry.id} className="tasks-core-decision-point">
                                    <span className="tasks-core-decision-bullet" aria-hidden="true" />
                                    <div className="tasks-core-decision-point-body">
                                      <p className="tasks-core-decision-choice">
                                        <DecisionRichText text={entry.choice} />
                                      </p>
                                      {entry.reason && (
                                        <p className="tasks-core-decision-reason">
                                          <DecisionRichText text={entry.reason} />
                                        </p>
                                      )}
                                    </div>
                                  </li>
                                ))}
                              </ul>
                            ) : (
                              <>
                                <p className="tasks-core-decision-choice">
                                  <DecisionRichText text={group.entries[0].choice} />
                                </p>
                                {group.entries[0].reason && (
                                  <p className="tasks-core-decision-reason">
                                    <DecisionRichText text={group.entries[0].reason} />
                                  </p>
                                )}
                              </>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                    {hasMoreDecisions && (
                      <button
                        type="button"
                        data-testid="task-decisions-toggle"
                        aria-expanded={decisionsExpanded}
                        aria-controls={decisionsListId}
                        onClick={() => setDecisionsExpanded((v) => !v)}
                        className="tasks-core-decision-toggle"
                      >
                        <Icon
                          name="chevron"
                          size={12}
                          stroke={2.2}
                          className={cx("task-detail-notes-chevron", decisionsExpanded && "rotate-180")}
                        />
                        <span>
                          {decisionsExpanded
                            ? t("tasks-core.decisions_collapse")
                            : t("tasks-core.decisions_expand", { count: hiddenDecisionCount })}
                        </span>
                      </button>
                    )}
                  </div>
                )}
              </section>
            )}

            {/* Structured Task Description / Notes: Markdown reading view with default fold & dedicated Edit trigger */}
            {(editingNotes || Boolean(notesBody) || canWrite) && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-notes-section">
                <div className="tasks-core-section-heading">
                  <span className="inline-flex items-center gap-2">
                    <span>{t("tasks-core.section_notes")}</span>
                    {(savingNotes || notesSaved) && (
                      <span
                        data-testid="task-notes-status"
                        aria-live="polite"
                        className="font-normal text-submeta text-ink-3"
                      >
                        {savingNotes ? t("tasks-core.saving") : t("tasks-core.saved")}
                      </span>
                    )}
                  </span>
                  {canWrite && !editingNotes && Boolean(notesBody) && (
                    <Button
                      tone="quiet"
                      size="sm"
                      icon="pencil"
                      testId="task-notes-edit-btn"
                      onClick={startEditNotes}
                    >
                      {t("tasks-core.notes_edit")}
                    </Button>
                  )}
                </div>

                {editingNotes && canWrite ? (
                  <div className="tasks-core-notes-box" data-editing="true">
                    <textarea
                      ref={notesInputRef}
                      aria-label={t("tasks-core.notes_label")}
                      aria-busy={savingNotes || undefined}
                      data-testid="task-notes-input"
                      value={notesDraft}
                      disabled={savingNotes}
                      rows={6}
                      placeholder={t("tasks-core.notes_placeholder")}
                      onChange={(e) => setNotesDraft(e.target.value)}
                      onBlur={() => {
                        if (notesSkipBlurRef.current) {
                          notesSkipBlurRef.current = false;
                          return;
                        }
                        void commitNotesEdit();
                      }}
                      onKeyDown={(e) => {
                        if (composing(e.nativeEvent)) return;
                        if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                          e.preventDefault();
                          notesSkipBlurRef.current = true;
                          void commitNotesEdit();
                        } else if (e.key === "Escape") {
                          e.preventDefault();
                          e.stopPropagation();
                          cancelEditNotes();
                        }
                      }}
                      className="tasks-core-notes-input"
                    />
                    <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-submeta text-ink-3">
                      <span>{t("tasks-core.notes_edit_hint")}</span>
                      <div className="flex shrink-0 items-center gap-1.5" onMouseDown={(e) => e.preventDefault()}>
                        <Button
                          tone="quiet"
                          size="sm"
                          disabled={savingNotes}
                          onClick={cancelEditNotes}
                        >
                          {t("tasks-core.cancel")}
                        </Button>
                        <Button
                          tone="primary"
                          size="sm"
                          busy={savingNotes}
                          onClick={() => {
                            notesSkipBlurRef.current = true;
                            void commitNotesEdit();
                          }}
                        >
                          {t("tasks-core.save")}
                        </Button>
                      </div>
                    </div>
                  </div>
                ) : notesBody ? (
                  <div className="task-detail-notes-reading" data-testid="task-notes-display">
                    <div
                      id={notesContentId}
                      ref={notesContentRef}
                      className="task-detail-notes-content"
                      data-collapsible={notesOverflow ? "true" : "false"}
                      data-collapsed={notesOverflow && !notesExpanded ? "true" : "false"}
                    >
                      <Markdown text={task.notes ?? ""} small lineBreaks />
                      {notesOverflow && !notesExpanded && (
                        <div className="task-detail-notes-fade" aria-hidden="true" />
                      )}
                    </div>
                    {notesOverflow && (
                      <button
                        type="button"
                        data-testid="task-notes-toggle"
                        aria-expanded={notesExpanded}
                        aria-controls={notesContentId}
                        onClick={() => setNotesExpanded((v) => !v)}
                        className="task-detail-notes-toggle"
                      >
                        <Icon
                          name="chevron"
                          size={12}
                          stroke={2.2}
                          className={cx("task-detail-notes-chevron", notesExpanded && "rotate-180")}
                        />
                        <span>
                          {notesExpanded ? t("tasks-core.notes_collapse") : t("tasks-core.notes_expand")}
                        </span>
                      </button>
                    )}
                  </div>
                ) : canWrite ? (
                  <button
                    type="button"
                    data-testid="task-notes-empty-trigger"
                    onClick={startEditNotes}
                    className="task-detail-notes-empty"
                  >
                    <Icon name="pencil" size={13} className="shrink-0" />
                    <span>{t("tasks-core.notes_placeholder")}</span>
                  </button>
                ) : null}

                {notesError && (
                  <div className="tasks-core-inline-error" role="alert" data-testid="task-notes-error">
                    <span className="min-w-0 flex-1">{notesError}</span>
                    <span onMouseDown={(e) => e.preventDefault()}>
                      <Button
                        tone="quiet"
                        size="sm"
                        busy={savingNotes}
                        onClick={() => void commitNotesEdit()}
                      >
                        {t("tasks-core.retry_save")}
                      </Button>
                    </span>
                  </div>
                )}
              </section>
            )}

            {/* Private Image Attachments */}
            {task.images && task.images.length > 0 && (
              <TaskImagesStrip
                taskId={task.id}
                manager={task.manager || effectiveManager}
                images={task.images}
                owner={owner}
              />
            )}

            {/* Progressive-disclosure quick-add row for empty optional sections (zero empty card boxes) */}
            {hasQuickAddRow && (
              <div className="flex flex-wrap items-center gap-1.5 pt-1" data-testid="task-detail-quick-add">
                {links.length === 0 && boundRepositories.length === 0 && !linkFormOpen && (
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setLinkFormOpen(true)}>
                    {t("tasks-core.link_add_source")}
                  </Button>
                )}
                {decisions.length === 0 && !decisionFormOpen && (
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setDecisionFormOpen(true)}>
                    {t("tasks-core.decision_add")}
                  </Button>
                )}
                {activeGates.length === 0 && !gateFormOpen && !terminal && (
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setGateFormOpen(true)}>
                    {t("tasks-core.gate_add")}
                  </Button>
                )}
                {!task.external_run && !extRunFormOpen && (
                  <Button tone="quiet" size="sm" icon="plus" onClick={openExternalRunEditor}>
                    {t("tasks-core.external_run_edit")}
                  </Button>
                )}
              </div>
            )}

            {/* Tier 5: Bottom Unified Relations & Orchestration module (mounted before audit/timeline) */}
            <TaskDetailSlot
              taskId={task.id}
              manager={task.manager || effectiveManager}
              detail={detail}
              canWrite={canWrite}
              onOpenTask={handleSlotOpenTask}
              onMutated={handleSlotMutated}
            />

            {/* Tier 5 audit: Resolved/cancelled historical gates (collapsed by default near timeline) */}
            {historicalGates.length > 0 && (
              <DisclosureSection className="task-detail-gates-history" testId="task-gates-history"
                headerClassName="task-detail-gates-history-summary flex w-full min-w-0 items-center gap-1.5" header={t("tasks-core.section_gates_history", { count: historicalGates.length })}>
                <ul className="mt-2 flex flex-col gap-1.5">
                  {historicalGates.map((g) => (
                    <li key={g.id} className="tasks-core-item-row">
                      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
                        <span className="tasks-core-pill" data-tone={gateStateTone(g.state)}>
                          {gateStateLabel(g.state)}
                        </span>
                        <span className="text-tree-row font-medium text-ink-2">{gateKindLabel(g.kind)}</span>
                        <span className="min-w-0 truncate text-tree-row text-ink-3" title={g.target}>
                          {g.target}
                        </span>
                      </div>
                      <span className="text-submeta text-ink-3">{t("tasks-core.gate_epoch", { epoch: g.edge_epoch })}</span>
                    </li>
                  ))}
                </ul>
              </DisclosureSection>
            )}

            {/* Tier 5 audit: Lifecycle Timeline with cause_ref at very bottom */}
            {events.length > 0 && (
              <section className="tasks-core-section flex flex-col gap-1.5" data-testid="task-timeline-section">
                <div className="tasks-core-section-heading">
                  <span>{t("tasks-core.section_timeline")}</span>
                </div>
                <ol className="flex flex-col">
                  {events.map((ev, idx) => (
                    <li key={`${ev.kind}-${ev.at}-${idx}`} className="tasks-core-timeline-item">
                      <span className="tasks-core-timeline-dot" data-kind={ev.kind} aria-hidden="true" />
                      <div className="flex min-w-0 flex-1 flex-wrap items-baseline justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-meta font-medium text-ink">{eventLabel(ev.kind)}</span>
                          {ev.cause_ref && (
                            <span className="tasks-core-pill" data-tone="muted" data-cause-kind={ev.cause_ref.kind}>
                              {causeLabel(ev.cause_ref.kind)}: {ev.cause_ref.id}
                            </span>
                          )}
                        </div>
                        <span className="text-submeta text-ink-3 tabular-nums">
                          {formatDate(ev.at, { dateStyle: "medium", timeStyle: "short" })}
                        </span>
                      </div>
                    </li>
                  ))}
                </ol>
              </section>
            )}
          </div>
        </div>

        {/* Confirmation Dialog for permanent deletion (never window.confirm) */}
        <Dialog
          open={deleteDialogOpen}
          onClose={() => setDeleteDialogOpen(false)}
          title={t("tasks-core.delete_confirm_title")}
          footer={
            <div className="flex justify-end gap-2">
              <Button tone="secondary" onClick={() => setDeleteDialogOpen(false)}>
                {t("tasks-core.cancel")}
              </Button>
              <Button tone="danger" busy={busyAction === "delete"} onClick={confirmDelete}>
                {t("tasks-core.action_delete")}
              </Button>
            </div>
          }
        >
          <p className={cx("text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]")}>
            {t("tasks-core.delete_confirm_body", { title: task.title })}
          </p>
        </Dialog>
      </div>
    </TaskDetailHeaderContext.Provider>
  );
}
