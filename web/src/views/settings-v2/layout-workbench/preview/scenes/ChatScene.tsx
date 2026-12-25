// Pure Chat 1:1 preview scene for InterfaceLayoutPreview (lazy-loaded scene module).
// Mounts real pure presentational atoms shared with production chat views (ChatHeaderActions, ReplyModelLabelView,
// TurnUsageButtonView, TurnUsageDetails, WorkGroupHeaderView, TurnSourcesPreviewView, TurnChangesCardView,
// TaskTrayCapsuleView, PermissionPickerButtonView, ModelPill, ContextMeter, GoalBarView, PinnedAnchorRowView,
// NavRailPreviewView, Button, IconButton, Menu, Pill) with zero network, storage, or timer side effects.
import type { KeyboardEvent as ReactKeyboardEvent, ReactNode } from "react";
import { t } from "../../../../../i18n";
import { relativeTime } from "../../../../../lib/relative-time";
import { formatCost, type TurnCost, type UsageSummary } from "../../../../../lib/turn-cost";
import { IconButton, Menu, Pill, cx, useMenu, type MenuItem } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import { useChatSurface } from "../../../../chat/chat-surface";
import { isMenuAction, isStatusControl, meterVariant, type ComposerEntry, type ComposerSlot } from "../../../../chat/composer-layout/resolve";
import { ContextMeter } from "../../../../chat/ContextMeter";
import {
  isHeaderPlacementID,
  normalizeConversationHeaderVariant,
  resolveConversationHeaderPlacements,
} from "../../../../chat/conversation-header-placements";
import { normalizeTurnUsageVariant } from "../../../../chat/message-footer-placements";
import { ModelPill } from "../../../../chat/ModelPill";
import { TurnUsageDetails } from "../../../../chat/TurnUsageDetails";
import {
  AGENT_STATUS_ITEM_CLASS,
  COMPOSER_ROUND_CLASS,
  COMPOSER_SAVED_PROMPT_CHIP_CLASS,
  REPLY_BAR_BUTTON,
} from "../../../../chat/ChatControlAtoms";
import {
  DOCK_CAPSULE_CLASS,
  GoalBarFace,
  NavRailVisual,
  PermissionChipFace,
  PinnedAnchorRowFace,
  ReplyModelFace,
  SESSION_RELATION_CRUMB_CLASS,
  TURN_CHANGES_CARD_CLASS,
  TURN_CHANGES_FILE_ROW_CLASS,
  TaskTrayCapsuleFace,
  TurnChangesFileFace,
  TurnChangesHeaderFace,
  TurnSourcesVisual,
  WorkGroupHeaderFace,
  approvalPillClass,
  goalBarClass,
  permissionChipClass,
  replyModelRowClass,
  taskTrayCapsuleClass,
  turnUsageTriggerClass,
  workGroupHeaderClass,
  type TaskTrayVisualKey,
} from "../../../../chat/ChatVisualAtoms";
import { useCanvasDragContext } from "../../useCanvasDrag";
import {
  createPickItem,
  entryOf,
  isEntryShown,
  makeMenuItems,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const SAMPLE_SESSION = {
  machine_id: "preview", session_id: "preview", agent: "claude", status: "idle", cwd: "", title: "",
  context_tokens: 71_800, context_window: 1_000_000,
} as const;

const SAMPLE_USAGE_SUMMARY: UsageSummary = {
  models: [
    {
      model: "claude-sonnet-4-5",
      in: 14200,
      out: 2150,
      cache_read: 48600,
      cache_write: 3200,
      cache_write_1h: 0,
    },
  ],
};

const SAMPLE_TURN_COST: TurnCost = {
  total: 0.042,
  models: [{ model: "claude-sonnet-4-5", cost: 0.042 }],
};

const SAMPLE_CHANGED_FILES = [
  { path: "web/src/views/SidebarDisplayControls.tsx", shown: "SidebarDisplayControls.tsx", add: 18, del: 7, exact: true },
  { path: "web/src/views/chat/PermissionPicker.tsx", shown: "PermissionPicker.tsx", add: 10, del: 5, exact: true },
] as const;

const SAMPLE_SOURCES = [
  { site: "persona.dev", label: "persona.dev" },
  { site: "react.dev", label: "react.dev" },
] as const;

// Footer entries that are not shown inline on a normal short assistant reply in real ReplyBar
// (edit/save-as-prompt are user-message-only, scroll-to-top is long-message-only, translate tucks into More until translated).
const NON_ASSISTANT_INLINE_FOOTER_IDS = new Set([
  "core/message.edit",
  "core/message.save-as-prompt",
  "core/message.scroll-to-top",
  "core/message.translate",
]);

const PRIMARY_TRAY_IDS = new Set([
  "core/conversation.task-tray-needs",
  "core/conversation.task-tray-running",
  "core/conversation.task-tray-verify",
  "core/conversation.task-tray-finished",
]);

function trayCapsuleMeta(id: string): { key: TaskTrayVisualKey; count: number } {
  switch (id) {
    case "core/conversation.task-tray-needs":
      return { key: "needs", count: 2 };
    case "core/conversation.task-tray-running":
      return { key: "running", count: 3 };
    case "core/conversation.task-tray-verify":
      return { key: "verify", count: 1 };
    case "core/conversation.task-tray-finished":
      return { key: "finished", count: 4 };
    case "core/conversation.task-tray-parked":
      return { key: "parked", count: 1 };
    case "core/conversation.task-tray-review":
      return { key: "review", count: 1 };
    case "core/conversation.task-tray-wrapup":
      return { key: "wrapup", count: 1 };
    case "core/conversation.task-tray-summary":
      return { key: "summary", count: 1 };
    default:
      return { key: "review", count: 1 };
  }
}

export interface ChatSceneProps extends PreviewSceneCommonProps {
  chatLogicalWidth: number;
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
}

export function ChatScene({
  formFactor,
  chatLogicalWidth,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: ChatSceneProps) {
  const { ChatHeaderActions } = useChatSurface();
  const headerMoreMenu = useMenu();
  const replyMoreMenu = useMenu();
  const composerPlusMenu = useMenu();
  const canvasDrag = useCanvasDragContext();

  const chatHeaderRegion = regionsById.get("core/conversation.header")!;
  const chatChromeRegion = regionsById.get("core/conversation.chrome")!;
  const chatTaskTrayRegion = regionsById.get("core/conversation.task-tray")!;
  const messageProcessBlocksRegion = regionsById.get("core/message.process-blocks")!;
  const messageFooterRegion = regionsById.get("core/message.footer")!;
  const messageMenu = regionsById.get("core/message.more")!;
  const selectionRegion = regionsById.get("core/message.selection-toolbar")!;
  const interactionRegion = regionsById.get("core/conversation.interactive-cards")!;
  const composerRegion = regionsById.get("core/composer.actions")!;
  const composerStatusBarRegion = regionsById.get("core/composer.status-bar")!;
  const overlayRegion = regionsById.get("core/conversation.overlay")!;

  const pickItem = createPickItem(onSelectItem);
  const shown = (entry: ReturnType<typeof entryOf>) => isEntryShown(entry, showHidden);

  const header = resolveConversationHeaderPlacements(
    chatLogicalWidth,
    chatHeaderRegion.items.flatMap(({ item }) => isHeaderPlacementID(item.id)
      ? [{ id: item.id, label: t(item.titleKey), icon: item.icon, onSelect: () => {} }]
      : []),
    chatHeaderRegion.headerPlacements,
  );
  const headerItem = (id: string) => entryOf(chatHeaderRegion, id)!;
  const headerOverflowMenuItems: MenuItem[] = makeMenuItems(
    "core/conversation.header", header.overflow.map((action) => headerItem(action.key)), onSelectItem, headerMoreMenu.anchor,
  );

  const headerCompactStyle = chatHeaderRegion.variant === "compact";
  const headerStatusStyle = chatHeaderRegion.variant === "status";

  // Align message footer preview with real assistant reply semantics:
  // context-inapplicable entries (user-only edit/save-as-prompt, long-only scroll-to-top, inactive translate)
  // tuck into the More menu unless explicitly focused or X-ray hidden, and `messageFooterRegion.limit` caps exposed icons.
  const isFooterContextHidden = (entry: (typeof messageFooterRegion.items)[number]) =>
    NON_ASSISTANT_INLINE_FOOTER_IDS.has(entry.item.id) &&
    focusedItemId !== entry.item.id &&
    !(showHidden && entry.visibility === "hidden");
  const footerContextVisible = messageFooterRegion.items.filter((entry) => !isFooterContextHidden(entry));
  const footerContextOverflow = messageFooterRegion.items.filter((entry) => isFooterContextHidden(entry) && entry.visibility !== "hidden");
  // The production projection applies its adopted-pin limit before host-context filtering.
  const replySplit = visibleForBar(messageFooterRegion.items, showHidden, messageFooterRegion.limit, undefined, true);
  const contextVisibleIds = new Set(footerContextVisible.map((entry) => entry.item.id));
  replySplit.exposed = replySplit.exposed.filter((entry) => contextVisibleIds.has(entry.item.id));
  const replyExposedButtons = replySplit.exposed.filter((e) => e.item.id !== "core/message.turn-usage");
  const replyLabeled = messageFooterRegion.variant === "labeled";
  const replyMenuEntries = messageMenu.items.filter(shown);
  const regularInlineReplies = replyMenuEntries.filter(
    ({ item, visibility }) => formFactor === "regular" && !item.menuOnly && visibility === "pinned",
  );
  const showSideChatInline =
    activeRegionId === messageMenu.region.id || replyMenuEntries.some((e) => e.item.id === focusedItemId);
  const inlineReplies = showSideChatInline ? regularInlineReplies : [];
  const replyMoreEntries = [...new Map(
    [...replySplit.overflow, ...footerContextOverflow].map((entry) => [entry.item.id, entry]),
  ).values()];
  const replyMoreItems = [
    ...makeMenuItems(
      "core/message.footer",
      replyMoreEntries,
      onSelectItem,
      replyMoreMenu.anchor,
    ),
    ...makeMenuItems(messageMenu.region.id, replyMenuEntries, onSelectItem, replyMoreMenu.anchor),
  ];
  const sampleReplyTime = relativeTime(new Date(Date.now() - 60_000).toISOString(), Date.now()) || "1m";

  const selectionCandidates = selectionRegion.items.filter((e) => e.visibility !== "hidden" || showHidden);
  const selectionSplit = visibleForBar(selectionCandidates, showHidden, selectionRegion.limit);
  const selectionVisible = selectionSplit.exposed;

  const composer = composerRegion.composerLayout!;
  const composerTrailingRegion = regionsById.get("core/composer.trailing-actions");
  const composerAttachmentsRegion = regionsById.get("core/composer.attachments-menu");
  const regionFor = (id: string) =>
    entryOf(composerRegion, id)
      ? composerRegion
      : composerTrailingRegion && entryOf(composerTrailingRegion, id)
        ? composerTrailingRegion
        : composerStatusBarRegion;
  const composerItem = (id: string) => entryOf(regionFor(id), id);
  const composerAttach = composerItem("core/composer.open-attachments");
  const hidden: readonly (Omit<ComposerEntry, "slot"> & { slot: ComposerSlot | "in-composer" })[] = showHidden ? composer.hidden : [];
  const hasCatalogEntry = ({ id }: { id: ComposerEntry["id"] }) => Boolean(composerItem(id));
  const hasExplicitLRSlots = composerRegion.items.some((e) =>
    e.entryChoices?.slots?.some((s) => s === "in-composer-left" || s === "in-composer-right"),
  );
  const composerPinned = [
    ...composer.inComposer,
    ...hidden.filter(({ slot, id }) => slot === "in-composer" && !isMenuAction(id)),
    // Older catalogs expose one drop zone, even when the resolver has split the slots.
    ...hidden.filter(({ slot, id }) => (slot === "in-composer-left" || slot === "in-composer-right") && !isMenuAction(id)),
  ].filter(hasCatalogEntry) as ComposerEntry[];
  const leftEntries = [
    ...composer.inComposerLeft,
    ...hidden.filter(({ slot, id }) => slot === "in-composer-left" && !isMenuAction(id)),
  ].filter(hasCatalogEntry) as ComposerEntry[];
  const rightEntries = [
    ...composer.inComposerRight,
    ...hidden.filter(({ slot, id }) => slot === "in-composer-right" && !isMenuAction(id)),
  ].filter(hasCatalogEntry) as ComposerEntry[];
  const bottom = [...composer.bottomBar, ...hidden.filter(({ slot }) => slot === "bottom-bar")].filter(hasCatalogEntry) as ComposerEntry[];
  const menuEntries = [...composer.overflow, ...hidden.filter(({ id }) => isMenuAction(id))].filter(hasCatalogEntry) as ComposerEntry[];
  const attachmentsMenuItems =
    composerAttachmentsRegion &&
    (composerAttachmentsRegion.items.some((e) => e.source === "live") ||
      activeRegionId === "core/composer.attachments-menu")
      ? makeMenuItems(
          "core/composer.attachments-menu",
          composerAttachmentsRegion.items.filter(shown),
          onSelectItem,
          composerPlusMenu.anchor,
        )
      : [];
  const composerPlusItems = [
    ...makeMenuItems(
      "core/composer.actions",
      menuEntries.map(({ id }) => composerItem(id)!),
      onSelectItem,
      composerPlusMenu.anchor,
    ),
    ...attachmentsMenuItems,
  ];
  const activeCanvasDrag = canvasDrag.activeDrag;
  const composerHover = canvasDrag.hoverTarget;
  const leftEligible = Boolean(
    activeCanvasDrag?.legalZones.has("in-composer-left") ||
    (!activeCanvasDrag?.legalZones.has("in-composer-right") && activeCanvasDrag?.legalZones.has("in-composer")),
  );
  const rightEligible = Boolean(
    activeCanvasDrag?.legalZones.has("in-composer-right") || activeCanvasDrag?.legalZones.has("in-composer"),
  );
  const bottomBarEligible = Boolean(activeCanvasDrag?.legalZones.has("bottom-bar"));
  const plusEligible = Boolean(activeCanvasDrag?.legalZones.has("more"));
  const hideEligible = Boolean(activeCanvasDrag?.legalZones.has("hidden"));

  const handleComposerControlKeyDown = (
    e: ReactKeyboardEvent<HTMLElement>,
    id: string,
    slot: ComposerSlot,
    regionId: string,
    legalZones: ReadonlySet<string>,
    isButton: boolean,
  ) => {
    if (e.altKey || e.shiftKey) {
      if (e.key === "ArrowLeft") {
        e.preventDefault();
        e.stopPropagation();
        canvasDrag.stepOrder(id, -1);
        return;
      }
      if (e.key === "ArrowRight") {
        e.preventDefault();
        e.stopPropagation();
        canvasDrag.stepOrder(id, 1);
        return;
      }
      if (e.key === "ArrowUp" && slot === "bottom-bar") {
        const upTarget = legalZones.has("in-composer-right")
          ? "in-composer-right"
          : legalZones.has("in-composer-left")
            ? "in-composer-left"
            : legalZones.has("in-composer")
              ? "in-composer"
              : null;
        if (upTarget) {
          e.preventDefault();
          e.stopPropagation();
          canvasDrag.switchSlot(id, upTarget);
          return;
        }
      }
      if (e.key === "ArrowDown" && slot !== "bottom-bar" && legalZones.has("bottom-bar")) {
        e.preventDefault();
        e.stopPropagation();
        canvasDrag.switchSlot(id, "bottom-bar");
        return;
      }
    }
    if (!isButton && (e.key === "Enter" || e.key === " ")) {
      e.preventDefault();
      e.stopPropagation();
      onSelectItem(regionId, id, e.currentTarget);
    }
  };

  let plusTriggerNode: ReactNode = null;
  plusTriggerNode = (composer.needsOverflowTrigger || showHidden || plusEligible) && (
    <div
      className="uil-composer-plus-drop-wrap"
      data-ui-placement={composerAttach!.item.id}
      data-ui-focused={focusedItemId === composerAttach!.item.id ? "true" : undefined}
      data-ui-ghost={!composer.needsOverflowTrigger && !plusEligible ? "true" : undefined}
      data-composer-drop-zone="more"
      data-drop-eligible={plusEligible ? "true" : undefined}
      data-drop-active={composerHover?.zone === "more" ? "true" : undefined}
    >
      <IconButton
        icon="plus"
        label={t(composerAttach!.item.titleKey)}
        active={Boolean(composerPlusMenu.anchor) || (plusEligible && canvasDrag.plusMenuExpanded)}
        onClick={(e) => {
          e.stopPropagation();
          onSelectZone("core/composer.actions", null);
          composerPlusMenu.open(e);
        }}
      />
    </div>
  );

  const previewControl = ({ id, slot, variant, visibility }: ComposerEntry) => {
    const entry = composerItem(id)!;
    const { item } = entry;
    const ownerRegion = regionFor(id);
    const draggable = canvasDrag.canDragEntry(entry, ownerRegion.region.id);
    const legalZones = canvasDrag.legalZonesForEntry(entry, ownerRegion.region.id);
    const isDraggedItem = activeCanvasDrag?.subject.entryId === id;
    const hoverMatchesSlot =
      composerHover?.zone === slot ||
      (composerHover?.zone === "in-composer" && (slot === "in-composer-left" || slot === "in-composer-right"));
    const dropInsert = composerHover?.anchorItemId === id && hoverMatchesSlot ? composerHover.position : undefined;
    const subject = {
      kind: "placement" as const,
      owner: "hub_public",
      regionId: ownerRegion.region.id,
      entryId: id,
    };
    const isNativeButton = id === "core/composer.permission-mode" || isStatusControl(id);
    const dragZone = legalZones.has(slot)
      ? slot
      : legalZones.has("in-composer") && slot !== "bottom-bar"
        ? "in-composer"
        : slot;
    const attributes = {
      "data-ui-focused": focusedItemId === id ? "true" : undefined,
      "data-ui-ghost": visibility === "hidden" ? "true" : undefined,
      "data-canvas-draggable": draggable ? "true" : undefined,
      "data-canvas-dragging": isDraggedItem ? "true" : undefined,
      "data-composer-drop-item": draggable && visibility === "pinned" ? id : undefined,
      "data-composer-drop-parent": draggable && visibility === "pinned" ? slot : undefined,
      "data-drop-insert": dropInsert,
      tabIndex: !isNativeButton && draggable ? 0 : undefined,
      title: draggable ? `${t(item.titleKey)} · ${t("settings-ui-layout.drag_canvas_hint")}` : undefined,
      onPointerDown: draggable
        ? (e: Parameters<typeof canvasDrag.startPointerDrag>[0]) =>
            canvasDrag.startPointerDrag(e, subject, {
              entry,
              label: t(item.titleKey),
              icon: item.icon,
              sourceZone: visibility === "hidden" ? "hidden" : dragZone,
            })
        : undefined,
      onKeyDown: draggable
        ? (e: ReactKeyboardEvent<HTMLElement>) =>
            handleComposerControlKeyDown(e, id, slot, ownerRegion.region.id, legalZones, isNativeButton)
        : undefined,
      onClick: (e: Parameters<ReturnType<typeof pickItem>>[0]) => {
        if (canvasDrag.wasRecentlyDragging()) {
          e.preventDefault();
          e.stopPropagation();
          return;
        }
        pickItem(ownerRegion.region.id, id)(e);
      },
    };
    if (id === "core/composer.model") return (
      <div key={id} {...attributes} className={cx("min-w-0", formFactor === "compact" && "max-w-44 overflow-hidden")}>
        <ModelPill variant={variant} current={{
          engine: "claude", provider: "claude", model: formFactor === "compact" ? "Sonnet 4.5" : "Claude Sonnet 4.5",
          effort: "high", launcherName: formFactor === "compact" ? undefined : "Claude Code",
        }} onOpen={() => {}} />
      </div>
    );
    if (id === "core/composer.context-meter") return (
      <div key={id} {...attributes}>
        <ContextMeter session={SAMPLE_SESSION} variant={meterVariant(variant)} open={false} />
      </div>
    );
    if (id === "core/composer.permission-mode") return (
      <button
        key={id}
        {...attributes}
        type="button"
        data-ui-placement={id}
        data-testid="uil-preview-permission-picker"
        aria-label={t(item.titleKey)}
        className={permissionChipClass({ quiet: variant === "compact" })}
      >
        <PermissionChipFace icon="shield" label={t("settings-ui-layout.sample_permission_default")} quiet={variant === "compact"} />
      </button>
    );
    if (isStatusControl(id)) return (
      <button
        key={id}
        {...attributes}
        type="button"
        className={cx(AGENT_STATUS_ITEM_CLASS, "rounded-control px-1 py-0.5 tabular-nums transition-colors hover:bg-hover hover:text-ink")}
        data-composer-source=""
        data-ui-placement={id}
        aria-label={t(item.titleKey)}
      >
        {id === "core/composer.status-source" && (variant === "icon" ? <Icon name="info" size={13} /> : t("settings-ui-layout.sample_status_source"))}
        {id === "core/composer.status-workspace" && (
          <>
            <Icon name="git" size={12} className="shrink-0" />
            {variant !== "compact" && <span className="truncate">{variant === "branch" ? "main" : "persona · main"}</span>}
          </>
        )}
        {id === "core/composer.status-quota" && (variant === "percent" ? "18%" : "5h 18%")}
      </button>
    );
    if (id === "core/composer.open-attachments") {
      return plusTriggerNode ? (
        <div
          key={id}
          data-canvas-draggable={draggable ? "true" : undefined}
          data-canvas-dragging={isDraggedItem ? "true" : undefined}
          data-composer-drop-item={draggable && visibility === "pinned" ? id : undefined}
          data-composer-drop-parent={draggable && visibility === "pinned" ? slot : undefined}
          data-drop-insert={dropInsert}
          onPointerDown={attributes.onPointerDown}
          onKeyDown={attributes.onKeyDown}
        >
          {plusTriggerNode}
        </div>
      ) : null;
    }
    return <div key={id} {...attributes} data-ui-placement={id}><IconButton icon={item.icon} label={t(item.titleKey)} onClick={() => {}} /></div>;
  };

  const chromeNavRail = entryOf(chatChromeRegion, "core/conversation.nav-rail");
  const chromeRelationBar = entryOf(chatChromeRegion, "core/conversation.relation-bar");
  const chromeTopicsBar = entryOf(chatChromeRegion, "core/conversation.topics-bar");
  const chromePinnedAnchor = entryOf(chatChromeRegion, "core/conversation.pinned-anchor-bar");
  const chromeGoalBar = entryOf(chatChromeRegion, "core/conversation.goal-bar");
  const chromeRunningBar = entryOf(chatChromeRegion, "core/conversation.running-status-bar");
  const chromeQueueStrip = entryOf(chatChromeRegion, "core/conversation.queue-strip");
  const topChromeShown = shown(chromeRelationBar) || shown(chromeTopicsBar) || shown(chromePinnedAnchor);
  const dockChromeShown = shown(chromeGoalBar) || shown(chromeRunningBar) || shown(chromeQueueStrip);

  const taskTrayBarEntry = entryOf(chatTaskTrayRegion, "core/conversation.task-tray-bar");
  const taskTrayExpanded = activeRegionId === "core/conversation.task-tray" || showHidden;
  const taskTrayCapsules = shown(taskTrayBarEntry)
    ? chatTaskTrayRegion.items.filter(
        (e) => e.item.id !== "core/conversation.task-tray-bar" && shown(e),
      ).slice(0, chatTaskTrayRegion.limit ?? undefined).filter(
        (e) => taskTrayExpanded || PRIMARY_TRAY_IDS.has(e.item.id) || focusedItemId === e.item.id,
      )
    : [];

  const backgroundActivityEntry = entryOf(messageProcessBlocksRegion, "core/message.background-activity");
  const visibleProcessBlocks = messageProcessBlocksRegion.items.filter(
    (e) => e.item.visibilityLocked || e.visibility !== "hidden" || showHidden,
  );
  const verticalProcessBlocks = visibleProcessBlocks.filter(
    (e) => e.item.id !== "core/message.background-activity",
  );

  return (
    <div className="uil-real-main-col">
      {/* Chat Header Preview (Real ChatHeaderActions + Logical Width) */}
      <PreviewZone
        regionId="core/conversation.header"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
      >
        <div
          className={cx(
            "@container flex shrink-0 items-center justify-between gap-2 border-b border-line bg-page px-4",
            headerCompactStyle ? "h-10" : "h-12",
          )}
          data-testid="uil-preview-chat-header"
          data-logical-width={String(chatLogicalWidth)}
          data-header-exposed-ids={header.toolbar.map((action) => action.key).join(",")}
          data-header-overflow-ids={header.overflow.map((action) => action.key).join(",")}
        >
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {formFactor === "compact" && (
              <div
                data-ui-placement="protected/header.back"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/header.back" ? "true" : undefined}
                onClick={pickItem("core/conversation.header", "protected/header.back")}
              >
                <IconButton icon="sidebar" label={t("settings-ui-layout.item_header_back")} onClick={() => {}} />
              </div>
            )}
            <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</span>
            {headerStatusStyle && (
              <Pill tone="accent">{t("settings-ui-layout.ribbon_header_status")}</Pill>
            )}
          </div>

          <div className="flex shrink-0 items-center gap-1">
            {header.toolbar.map((action) => (
              <div
                key={action.key}
                data-ui-placement={action.key}
                data-ui-variant={action.variant === "icon-label" ? "icon-label" : "icon"}
                data-ui-focused={focusedItemId === action.key ? "true" : undefined}
                onClick={pickItem("core/conversation.header", action.key)}
              >
                <ChatHeaderActions action={action} />
              </div>
            ))}
            {showHidden && Array.from(header.hiddenIds, headerItem).map((entry) => {
              const ghostVariant = isHeaderPlacementID(entry.item.id)
                ? normalizeConversationHeaderVariant(entry.item.id, entry.variant)
                : "icon";
              return (
                <div
                  key={entry.item.id}
                  data-ui-placement={entry.item.id}
                  data-ui-variant={ghostVariant}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost="true"
                  onClick={pickItem("core/conversation.header", entry.item.id)}
                >
                  {isHeaderPlacementID(entry.item.id) && ghostVariant === "icon-label" ? (
                    <ChatHeaderActions
                      action={{
                        key: entry.item.id,
                        label: t(entry.item.titleKey),
                        icon: entry.item.icon,
                        variant: "icon-label",
                        onSelect: () => {},
                      }}
                    />
                  ) : (
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
                  )}
                </div>
              );
            })}
            <div
              data-ui-placement="protected/header.more"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/header.more" ? "true" : undefined}
            >
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                active={Boolean(headerMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/conversation.header", null);
                  headerMoreMenu.open(e);
                }}
              />
            </div>
            {headerMoreMenu.anchor && headerOverflowMenuItems.length > 0 && (
              <Menu
                anchor={headerMoreMenu.anchor}
                onClose={headerMoreMenu.close}
                align="right"
                width={216}
                items={headerOverflowMenuItems}
              />
            )}
          </div>
        </div>
      </PreviewZone>

      {/* Top Chrome Bars (Real SessionRelationBar crumb, ConversationTopicsBar line, PinnedAnchorRowView) */}
      {topChromeShown && (
        <PreviewZone
          regionId="core/conversation.chrome"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="shrink-0 border-b border-line bg-inset/70 px-3 py-1"
        >
          <div className="flex flex-wrap items-center gap-1.5 text-submeta" data-testid="uil-preview-chat-chrome-top">
            {shown(chromeRelationBar) && (
              <button
                type="button"
                className={SESSION_RELATION_CRUMB_CLASS}
                data-ui-placement="core/conversation.relation-bar"
                data-ui-focused={focusedItemId === "core/conversation.relation-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeRelationBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.relation-bar")}
              >
                <Icon name="arrowLeft" size={12} className="shrink-0" />
                <span className="truncate">{t("settings-ui-layout.sample_relation_bar")}</span>
              </button>
            )}
            {shown(chromeTopicsBar) && (
              <button
                type="button"
                className="flex h-7 min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-label font-medium text-ink transition-colors hover:bg-hover"
                data-ui-placement="core/conversation.topics-bar"
                data-ui-focused={focusedItemId === "core/conversation.topics-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeTopicsBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.topics-bar")}
              >
                <Icon name="list" size={13} stroke={1.9} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_topics_bar")}</span>
                <Icon name="chevron" size={12} stroke={2} className="shrink-0 text-ink-3" />
              </button>
            )}
            {shown(chromePinnedAnchor) && (
              <button
                type="button"
                className="touch-hit flex h-7 max-w-full min-w-0 items-center gap-2 rounded-control px-1.5 py-1 text-left transition-colors hover:bg-hover"
                data-pinned-anchor-target=""
                data-ui-placement="core/conversation.pinned-anchor-bar"
                data-ui-focused={focusedItemId === "core/conversation.pinned-anchor-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromePinnedAnchor?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.pinned-anchor-bar")}
              >
                <PinnedAnchorRowFace excerpt={t("settings-ui-layout.sample_pinned_anchor")} />
              </button>
            )}
          </div>
        </PreviewZone>
      )}

      <div className="uil-real-chat-stage">
        <div className="uil-real-chat-body">
          <div className="uil-real-user-row">
            <div className="uil-real-user-bubble">{t("settings-ui-layout.sample_user_msg")}</div>
          </div>

          <div className="uil-real-assistant-block">
            {/* Message Process Blocks (WorkGroupHeaderView + TurnSourcesPreviewView + TurnChangesCardView, plus Background & Timeline redirect anchor) */}
            <PreviewZone
              regionId="core/message.process-blocks"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-col gap-2"
            >
              {shown(backgroundActivityEntry) && (
                <button
                  type="button"
                  className="uil-bg-redirect-anchor"
                  data-testid="uil-preview-background-activity"
                  data-ui-placement="core/message.background-activity"
                  data-bg-activity-redirect="true"
                  data-ui-focused={focusedItemId === "core/message.background-activity" ? "true" : undefined}
                  title={t("settings-ui-layout.timeline_redirect_anchor_hint")}
                  onClick={pickItem("core/message.process-blocks", "core/message.background-activity")}
                >
                  <span className="uil-bg-redirect-anchor-lead">
                    <Icon name="activity" size={13} stroke={1.9} className="shrink-0 text-ink-3" />
                    <span className="uil-bg-redirect-anchor-title">
                      {t("settings-ui-layout.timeline_redirect_anchor_label")}
                    </span>
                  </span>
                  <span className="uil-bg-redirect-anchor-cta">
                    <span>{t("settings-ui-layout.timeline_redirect_anchor_action")}</span>
                    <Icon name="chevronRight" size={12} stroke={2} />
                  </span>
                </button>
              )}
              <div
                className="flex flex-col gap-2"
                data-testid="uil-preview-process-blocks"
                data-process-block-order={verticalProcessBlocks.map((e) => e.item.id).join(",")}
              >
                {verticalProcessBlocks.map((entry) => {
                  const id = entry.item.id;
                  const ghost = !entry.item.visibilityLocked && showHidden && entry.visibility === "hidden";
                  const focused = focusedItemId === id;
                  if (id === "core/message.thinking-block") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className={workGroupHeaderClass(true)}
                        data-work-group="done"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <WorkGroupHeaderFace
                          heading={t("settings-ui-layout.sample_thinking_block")}
                          icon={<Icon name="light" size={14} />}
                          opens
                        />
                      </button>
                    );
                  }
                  if (id === "core/message.work-steps") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className={workGroupHeaderClass(true)}
                        data-work-group="done"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <WorkGroupHeaderFace
                          heading={t("settings-ui-layout.sample_work_steps")}
                          compactHeader
                          opens
                        />
                      </button>
                    );
                  }
                  if (id === "core/message.answer-body") {
                    return (
                      <div
                        key={id}
                        className="uil-process-answer"
                        data-ui-placement={id}
                        data-ui-protected="true"
                        data-ui-focused={focused ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <div className="flex flex-col gap-1.5 text-meta leading-relaxed text-ink">
                          <p className="m-0">{t("settings-ui-layout.sample_assistant_lead")}</p>
                          <ul className="m-0 flex flex-col gap-1 pl-4">
                            <li>{t("settings-ui-layout.sample_assistant_bullet_1")}</li>
                            <li>{t("settings-ui-layout.sample_assistant_bullet_2")}</li>
                          </ul>
                        </div>
                      </div>
                    );
                  }
                  if (id === "core/message.turn-sources") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="w-full cursor-pointer rounded-control py-0.5 text-left"
                        data-turn-sources={SAMPLE_SOURCES.length}
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <TurnSourcesVisual
                          label={t("chat-turnsources.label")}
                          sources={SAMPLE_SOURCES}
                        />
                      </button>
                    );
                  }
                  if (id === "core/message.turn-changes") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="block w-full cursor-pointer rounded-xl text-left"
                        data-turn-changes={SAMPLE_CHANGED_FILES.length}
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <div className={TURN_CHANGES_CARD_CLASS}>
                          <TurnChangesHeaderFace
                            title={t("settings-ui-layout.sample_turn_changes")}
                            add={28}
                            del={12}
                            reviewLabel={t("chat-turnchanges.review")}
                          />
                          <div className="border-t border-line px-3 py-2">
                            {SAMPLE_CHANGED_FILES.map((file) => (
                              <span key={file.path} className={TURN_CHANGES_FILE_ROW_CLASS} data-changed-file={file.shown}>
                                <TurnChangesFileFace shown={file.shown} add={file.add} del={file.del} />
                              </span>
                            ))}
                          </div>
                        </div>
                      </button>
                    );
                  }
                  return null;
                })}
              </div>
            </PreviewZone>

            {/* Approval & Action Cards (host-protected surface using real WorkGroupHeaderView + Button atoms) */}
            <PreviewZone
              regionId="core/conversation.interactive-cards"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-col gap-2"
            >
              <div
                className={workGroupHeaderClass(
                  true,
                  cx("rounded-control border border-line bg-inset px-3", interactionRegion.variant === "compact" ? "py-1.5" : "py-2"),
                )}
                data-ui-placement="protected/interaction.steps"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.steps" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.steps")}
              >
                <WorkGroupHeaderFace
                  heading={t("settings-ui-layout.sample_action_step")}
                  icon={<Icon name="tool" size={14} />}
                  opens={false}
                />
              </div>

              <div
                className={cx(
                  "flex flex-col gap-2 rounded-card border border-line bg-surface shadow-card",
                  interactionRegion.variant === "compact" ? "px-3 py-2" : "px-3.5 py-3",
                )}
                data-ui-placement="protected/interaction.approve"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.approve" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.approve")}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 text-label font-medium text-ink">
                    <Icon name="shield" size={13} className="text-accent-ink" />
                    <span>{t("settings-ui-layout.sample_approval_title")}</span>
                  </div>
                  <span className="text-submeta text-ink-3">{t("settings-ui-layout.protected_short")}</span>
                </div>
                <code className="rounded-control bg-field px-2 py-1 font-mono text-submeta text-ink-2">
                  npm run build
                </code>
                <div className="flex items-center gap-2">
                  <span className={approvalPillClass("primary")}>
                    {t("settings-ui-layout.sample_approve_btn")}
                  </span>
                  <span className={approvalPillClass("default")}>
                    {t("settings-ui-layout.sample_deny_btn")}
                  </span>
                </div>
              </div>
            </PreviewZone>

            {/* Assistant Reply Model Label + Real ReplyBar Footer */}
            <div className="flex flex-col gap-0.5">
              <div data-reply-model="" className="flex min-w-0">
                <span className={replyModelRowClass(false)}>
                  <ReplyModelFace text="Claude Sonnet 4.5" />
                </span>
              </div>
              <PreviewZone
                regionId="core/message.footer"
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className="mt-1 flex flex-wrap items-center gap-0.5 text-ink-3"
              >
                {replyExposedButtons.map((entry) => (
                  <button
                    key={entry.item.id}
                    type="button"
                    className={cx(
                      REPLY_BAR_BUTTON,
                      "hover:text-ink",
                      replyLabeled && "w-auto gap-1 px-1.5 text-submeta whitespace-nowrap",
                    )}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    aria-label={t(entry.item.titleKey)}
                    title={t(entry.item.titleKey)}
                    onClick={pickItem("core/message.footer", entry.item.id)}
                  >
                    <Icon name={entry.item.icon} size={14} />
                    {replyLabeled && <span>{t(entry.item.titleKey)}</span>}
                  </button>
                ))}
                <PreviewZone
                  regionId={messageMenu.region.id}
                  activeRegionId={activeRegionId}
                  focusedItemId={focusedItemId}
                  onSelectZone={onSelectZone}
                  className="flex flex-wrap items-center gap-0.5"
                >
                  {inlineReplies.map(({ item }) => (
                    <button
                      key={item.id}
                      type="button"
                      className={cx(REPLY_BAR_BUTTON, "hover:text-ink")}
                      data-ui-placement={item.id}
                      data-ui-focused={focusedItemId === item.id ? "true" : undefined}
                      aria-label={t(item.titleKey)}
                      title={t(item.titleKey)}
                      onClick={pickItem(messageMenu.region.id, item.id)}
                    >
                      <Icon name={item.icon} size={14} />
                    </button>
                  ))}
                  {replyMoreItems.length > 0 && (
                    <>
                      <IconButton
                        icon="more"
                        size={24}
                        iconSize={14}
                        label={t("settings-ui-layout.item_header_more")}
                        active={Boolean(replyMoreMenu.anchor)}
                        className={cx(REPLY_BAR_BUTTON, "hover:text-ink")}
                        onClick={(e) => {
                          e.stopPropagation();
                          onSelectZone(messageMenu.region.id, null);
                          replyMoreMenu.open(e);
                        }}
                      />
                      {replyMoreMenu.anchor && (
                        <Menu
                          anchor={replyMoreMenu.anchor}
                          onClose={replyMoreMenu.close}
                          width={196}
                          items={replyMoreItems}
                        />
                      )}
                    </>
                  )}
                </PreviewZone>
                <time className="flex h-6 cursor-default items-center px-1 text-xs whitespace-nowrap text-ink-3 tabular-nums">
                  {sampleReplyTime}
                </time>
                {replySplit.exposed.map((entry) => {
                  if (entry.item.id === "core/message.turn-usage") {
                    const turnUsageVariant = normalizeTurnUsageVariant(entry.variant);
                    const costText = formatCost(SAMPLE_TURN_COST.total);
                    const fullLabel = t("chat-replybar.worth", { cost: costText });
                    const compact = turnUsageVariant === "compact";
                    return (
                      <button
                        key={entry.item.id}
                        type="button"
                        className={turnUsageTriggerClass({ compact })}
                        data-turn-usage="cost"
                        data-turn-usage-variant={turnUsageVariant}
                        data-ui-placement={entry.item.id}
                        data-ui-variant={turnUsageVariant}
                        data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                        data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                        aria-label={fullLabel}
                        title={fullLabel}
                        onClick={pickItem("core/message.footer", entry.item.id)}
                      >
                        {compact ? costText : fullLabel}
                      </button>
                    );
                  }
                  return null;
                })}
              </PreviewZone>
            </div>

            {/* Usage Card Overlay (shown when Usage Card region is active) */}
            {activeRegionId === "core/conversation.overlay" && (
              <PreviewZone
                regionId="core/conversation.overlay"
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className="uil-real-usage-card"
              >
                {overlayRegion.variant !== "default" && (
                  <div className="mb-2 flex items-center gap-1.5 text-submeta text-accent-ink">
                    <Icon name="sparkles" size={12} />
                    <span>
                      {t(
                        overlayRegion.variant === "breakdown"
                          ? "settings-ui-layout.ribbon_usage_breakdown"
                          : "settings-ui-layout.ribbon_usage_compact",
                      )}
                    </span>
                  </div>
                )}
                <TurnUsageDetails
                  usage={SAMPLE_USAGE_SUMMARY}
                  cost={SAMPLE_TURN_COST}
                  ms={2400}
                  ttftMs={320}
                  estimate
                />
              </PreviewZone>
            )}

            {/* Selection Floating Bar */}
            <PreviewZone
              regionId="core/message.selection-toolbar"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className={cx(
                "inline-flex w-fit flex-wrap items-center gap-1 rounded-xl border border-line bg-surface/95 shadow-raised",
                selectionRegion.variant === "compact" ? "p-1" : "p-1.5",
              )}
            >
              {selectionVisible.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                  data-ui-placement={entry.item.id}
                  data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  aria-label={t(entry.item.titleKey)}
                  title={t(entry.item.titleKey)}
                  onClick={pickItem("core/message.selection-toolbar", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={14} />
                </button>
              ))}
            </PreviewZone>
          </div>
        </div>

        {/* Right-side vertical message navigation rail */}
        {shown(chromeNavRail) && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="flex shrink-0 items-center justify-center py-2 pr-1.5"
          >
            <button
              type="button"
              className="flex items-center justify-center rounded-control transition-colors hover:bg-hover"
              data-testid="uil-preview-nav-rail"
              data-ui-placement="core/conversation.nav-rail"
              data-ui-focused={focusedItemId === "core/conversation.nav-rail" ? "true" : undefined}
              data-ui-ghost={showHidden && chromeNavRail?.visibility === "hidden" ? "true" : undefined}
              aria-label={t("settings-ui-layout.item_chrome_nav_rail")}
              title={t("settings-ui-layout.item_chrome_nav_rail")}
              onClick={pickItem("core/conversation.chrome", "core/conversation.nav-rail")}
            >
              <NavRailVisual ticks={[{}, { mark: "starred" }, { active: true }, { mark: "needs" }, {}]} />
            </button>
          </PreviewZone>
        )}
      </div>

      {/* Pure Side-Effect-Free Composer Dock */}
      <div className="uil-real-composer-dock">
        {dockChromeShown && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div className="flex flex-col gap-1.5" data-testid="uil-preview-chat-chrome-dock">
              {shown(chromeRunningBar) && (
                <button
                  type="button"
                  className="flex w-full select-none items-center justify-between gap-3 rounded-control px-2 py-1 text-left text-label font-medium transition-colors hover:bg-hover"
                  data-running-status="on"
                  data-ui-placement="core/conversation.running-status-bar"
                  data-ui-focused={focusedItemId === "core/conversation.running-status-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeRunningBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.running-status-bar")}
                >
                  <span className="flex min-w-0 items-center gap-1.5 text-ink-2">
                    <Icon name="sparkles" size={14} className="shrink-0 -translate-y-px text-accent-ink" />
                    <span className="truncate">{t("settings-ui-layout.sample_running_status")}</span>
                  </span>
                  <span className="flex shrink-0 items-center gap-1.5 rounded-full border border-line bg-surface px-2.5 py-0.5 text-submeta whitespace-nowrap text-ink-3 tabular-nums">
                    12s
                  </span>
                </button>
              )}
              {shown(chromeGoalBar) && (
                <button
                  type="button"
                  className={goalBarClass(false)}
                  data-goal-bar="active"
                  data-ui-placement="core/conversation.goal-bar"
                  data-ui-focused={focusedItemId === "core/conversation.goal-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeGoalBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.goal-bar")}
                >
                  <GoalBarFace
                    status={t("settings-ui-layout.item_chrome_goal_bar")}
                    headline={t("settings-ui-layout.sample_goal_bar")}
                  />
                </button>
              )}
              {shown(chromeQueueStrip) && (
                <button
                  type="button"
                  className="flex w-full items-center gap-1.5 rounded-control border border-line bg-surface px-2 py-1 text-left text-label text-ink-2 transition-colors hover:bg-hover"
                  data-queue-row=""
                  data-ui-placement="core/conversation.queue-strip"
                  data-ui-focused={focusedItemId === "core/conversation.queue-strip" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeQueueStrip?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.queue-strip")}
                >
                  <Icon name="grip" size={12} className="shrink-0 text-ink-3" />
                  <Icon name="clock" size={12} className="shrink-0 text-ink-3" />
                  <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_queue_strip")}</span>
                </button>
              )}
            </div>
          </PreviewZone>
        )}

        {/* Composer-top Assistant Task Tray (Real TaskTrayCapsuleView from Tasks.tsx) */}
        {shown(taskTrayBarEntry) && taskTrayCapsules.length > 0 && (
          <PreviewZone
            regionId="core/conversation.task-tray"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div
              className="scrollbar-none -mx-1 -my-1.5 flex min-w-0 items-center gap-2 overflow-x-auto overflow-y-hidden px-1 py-1.5"
              data-testid="uil-preview-task-tray"
              data-ui-ghost={showHidden && taskTrayBarEntry?.visibility === "hidden" ? "true" : undefined}
              data-tray-capsule-order={taskTrayCapsules.map((e) => e.item.id).join(",")}
            >
              {taskTrayCapsules.map((entry) => {
                const meta = trayCapsuleMeta(entry.item.id);
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    data-tray-entry={meta.key}
                    className={taskTrayCapsuleClass({ base: DOCK_CAPSULE_CLASS, trayKey: meta.key })}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/conversation.task-tray", entry.item.id)}
                  >
                    <TaskTrayCapsuleFace trayKey={meta.key} label={t(entry.item.titleKey)} count={meta.count} />
                  </button>
                );
              })}
            </div>
          </PreviewZone>
        )}

        <PreviewZone
          regionId="core/composer.actions"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
        >
          {composerRegion.variant === "quick-bar" && (
            <div className="mb-1.5 flex items-center gap-1.5 px-1 text-submeta text-accent-ink">
              <Icon name="sparkles" size={12} />
              <span>{t("settings-ui-layout.ribbon_composer_tools")}</span>
            </div>
          )}
          <div
            className={cx(
              "@container/composer flex flex-col gap-2 border border-line bg-surface px-3 py-2.5 shadow-card",
              composerRegion.variant === "pill" ? "rounded-full px-4 py-2" : "rounded-card",
            )}
          >
            {composerRegion.variant !== "pill" && (
              <div className="text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</div>
            )}
            {pinnedSavedPrompts && pinnedSavedPrompts.length > 0 && (
              <div
                className="flex min-w-0 items-center gap-1 overflow-x-auto px-1 py-0.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
                data-testid="uil-preview-saved-prompts"
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/composer.saved-prompts", e.currentTarget);
                }}
              >
                {pinnedSavedPrompts.map((prompt) => (
                  <span
                    key={prompt.id}
                    className={COMPOSER_SAVED_PROMPT_CHIP_CLASS}
                    data-ui-placement={prompt.id}
                  >
                    <Icon name="spark" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    <span className="truncate">{prompt.name}</span>
                  </span>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between gap-2">
              <div
                className="uil-composer-drop-slot relative flex min-w-0 flex-wrap items-center gap-1"
                data-composer-slot="in-composer-left"
                data-composer-drop-zone="in-composer-left"
                data-drop-eligible={leftEligible ? "true" : undefined}
                data-drop-active={composerHover?.zone === "in-composer-left" ? "true" : undefined}
              >
                {(!hasExplicitLRSlots ||
                  (!leftEntries.some(({ id }) => id === "core/composer.open-attachments") &&
                    !rightEntries.some(({ id }) => id === "core/composer.open-attachments"))) &&
                  plusTriggerNode}
                {hasExplicitLRSlots
                  ? leftEntries.map(previewControl)
                  : composer.leadingPermission && composerPinned.filter(({ id }) => id === "core/composer.permission-mode").map(previewControl)}
                {leftEligible && (
                  <span className="uil-drop-slot-pill" aria-hidden="true">
                    {t(
                      activeCanvasDrag?.legalZones.has("in-composer-left")
                        ? "settings-ui-layout.dest_in_composer_left"
                        : "settings-ui-layout.dest_in_composer",
                    )}
                  </span>
                )}
                {plusEligible && canvasDrag.plusMenuExpanded && (
                  <div
                    className="uil-plus-drop-preview"
                    data-testid="uil-composer-plus-drop-preview"
                    data-composer-drop-zone="more"
                    data-drop-eligible="true"
                    data-drop-active={composerHover?.zone === "more" ? "true" : undefined}
                    role="region"
                    aria-label={t("settings-ui-layout.drag_drop_plus_hint")}
                  >
                    <div className="uil-plus-drop-preview-head">
                      <Icon name="plus" size={11} stroke={2.1} />
                      <span>{t("settings-ui-layout.drag_drop_plus_hint")}</span>
                    </div>
                    {menuEntries.slice(0, 4).map(({ id }) => {
                      const menuEntry = composerItem(id);
                      if (!menuEntry) return null;
                      return (
                        <div key={id} className="uil-plus-drop-preview-row">
                          <Icon name={menuEntry.item.icon} size={11} className="shrink-0 text-ink-3" />
                          <span className="truncate">{t(menuEntry.item.titleKey)}</span>
                        </div>
                      );
                    })}
                  </div>
                )}
                {composerPlusMenu.anchor && composerPlusItems.length > 0 && (
                  <Menu
                    anchor={composerPlusMenu.anchor}
                    onClose={composerPlusMenu.close}
                    width={212}
                    items={composerPlusItems}
                  />
                )}
                {composerRegion.variant === "pill" && (
                  <span className="truncate text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</span>
                )}
              </div>

              <div className="flex min-w-0 shrink items-center gap-1">
                <div
                  className="uil-composer-drop-slot flex min-w-0 shrink flex-wrap items-center gap-1"
                  data-composer-slot="in-composer-right"
                  data-composer-drop-zone="in-composer-right"
                  data-drop-eligible={rightEligible ? "true" : undefined}
                  data-drop-active={
                    composerHover?.zone === "in-composer-right" || composerHover?.zone === "in-composer"
                      ? "true"
                      : undefined
                  }
                >
                  {hasExplicitLRSlots
                    ? rightEntries.map(previewControl)
                    : composerPinned.filter(({ id }) => id !== "core/composer.open-attachments" && !(composer.leadingPermission && id === "core/composer.permission-mode")).map(previewControl)}
                  {rightEligible && (
                    <span className="uil-drop-slot-pill" aria-hidden="true">
                      {t(
                        activeCanvasDrag?.legalZones.has("in-composer-right")
                          ? "settings-ui-layout.dest_in_composer_right"
                          : "settings-ui-layout.dest_in_composer",
                      )}
                    </span>
                  )}
                </div>
                <div
                  className={COMPOSER_ROUND_CLASS}
                  data-ui-placement="protected/composer.send"
                  data-ui-protected="true"
                  data-ui-focused={focusedItemId === "protected/composer.send" ? "true" : undefined}
                  aria-label={t("chat-composer.send")}
                  onClick={pickItem("core/composer.actions", "protected/composer.send")}
                >
                  <Icon name="up" size={16} stroke={2.4} />
                </div>
              </div>
            </div>
          </div>
        </PreviewZone>

        {/* Bottom AgentStatusLine (real AGENT_STATUS_ITEM_CLASS + ContextMeter + active drag drop zone) */}
        {(bottom.length > 0 || bottomBarEligible) && (
          <PreviewZone
            regionId={composerStatusBarRegion.items.length ? "core/composer.status-bar" : "core/composer.actions"}
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1"
          >
            <div
              className="uil-composer-drop-slot flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 px-2 pt-0.5"
              data-testid="uil-preview-composer-status-bar"
              data-composer-slot="bottom-bar"
              data-composer-drop-zone="bottom-bar"
              data-drop-eligible={bottomBarEligible ? "true" : undefined}
              data-drop-active={composerHover?.zone === "bottom-bar" ? "true" : undefined}
            >
              {bottom.map(previewControl)}
              {bottomBarEligible && (
                <span className="uil-drop-slot-pill" aria-hidden="true">
                  {bottom.length === 0
                    ? t("settings-ui-layout.drag_drop_bottom_empty")
                    : t("settings-ui-layout.dest_bottom_bar")}
                </span>
              )}
            </div>
          </PreviewZone>
        )}

        {/* Explicit Hide drop target shown only during active drag (prevents accidental hide when dragging off canvas) */}
        {hideEligible && (
          <div className="uil-composer-drag-footer">
            <div
              className="uil-composer-hide-drop"
              data-testid="uil-composer-hide-drop-zone"
              data-composer-drop-zone="hidden"
              data-drop-eligible="true"
              data-drop-active={composerHover?.zone === "hidden" ? "true" : undefined}
            >
              <Icon name="eyeOff" size={12} stroke={1.9} />
              <span>{t("settings-ui-layout.drag_drop_hide_hint")}</span>
            </div>
            <span className="uil-composer-drag-esc-hint">{t("settings-ui-layout.drag_esc_cancel_hint")}</span>
          </div>
        )}
      </div>
    </div>
  );
}
