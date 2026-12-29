import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs } from "../../../lib/overview-cards";
import { saveOverview } from "../../../lib/overview-card-more";
import { getSidebarEnabled, getSidebarOmitted, getSidebarPrefs, resetSidebarPrefs } from "../../../lib/sidebar-pages";
import { restoreSidebarPrefs } from "../../../lib/sidebar-page-more";
import { getLocalEnabledNavPages, hasSidebarVisibility, hasSidebarVisibilityV2, resetLocalEnabledNavPages, restoreLocalEnabledNavPages } from "../../../lib/sidebar-display";
import { putSidebarVisibility } from "../../../lib/sidebar-visibility-write";
import { getState } from "../../../lib/store";
import { fetchPublicUIPlacementPlan } from "../../../lib/ui-placements-plan";
import {
  allPlanChangeItems,
  buildAdoptTimelineBaselineEdit,
  buildApplyPlanEdit,
  buildResetTimelineScopeOps,
  buildTakeOverTimelineBatch,
  filterPlanByRegion,
  isPlanChangeDefaultSelected,
  type UIPlacementEdit,
} from "../../../lib/ui-placements-edits";
import {
  uIPlacementID,
  uIPlacementRegionID,
  uIPlacementScope,
  type UIPlacementIndent,
  type UIPlacementOwnerRef,
  type UIPlacementPlan,
  type UIPlacementScope,
  type UIPlacementTimelineClassID,
  type UIPlacementTimelineDisclosure,
  type UIPlacementTimelineGrouping,
  type UIPlacementTimelineLeaf,
  type UIPlacementTimelinePosition,
  type UIPlacementTimelineStyle,
  type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import { DEFAULT_SIDEBAR_CONVERSATION_INDENT } from "../../sidebar-placements";
import { COMPOSER_ACTIONS_REGION } from "../../chat/composer-actions-placements";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { MESSAGE_BACKGROUND_ACTIVITY, MESSAGE_PROCESS_BLOCKS_REGION } from "../../chat/message-process-blocks-placements";
import { OVERVIEW_SECTION_BY_PLACEMENT_ID, type WorkbenchRegionDef } from "../interface-layout-catalog";
import { captureTargetBeforeCopy, layoutHistoryStore } from "../interface-layout-history";
import {
  buildAdoptAndReorderOps,
  buildAdoptEntryOps,
  buildEntryDestinationOps,
  buildEntryVariantOps,
  buildLimitOps,
  buildOverviewMovePrefs,
  buildOverviewResetPrefs,
  buildOverviewStepPrefs,
  buildOverviewVisibilityPrefs,
  buildReorderOps,
  buildResetEntryOps,
  buildResetIndentOps,
  buildResetRegionOps,
  buildSetIndentOp,
  buildSetVariantOp,
  filterWorkbenchServerPlan,
  targetRegionIdForEntry,
  type ComposerDestination,
  type ResolvedSavedPromptPlacement,
  type ResolvedWorkbenchItem,
  type ResolvedWorkbenchRegion,
} from "../interface-layout-model";
import { activeDestinationOf } from "./EntryPresentationControls";
import {
  dismissRecommendationDigest,
  useDismissedRecommendationDigest,
} from "./overall-adoption-dismiss";
import { reorderableOrderOf } from "./projection";
import { planCopyScopeDiff, type CopyScopeDiffPlan } from "./scope-diff";
import {
  buildCanvasComposerDropOps,
  type CanvasComposerDropRequest,
  type ComposerDropZone,
} from "./useCanvasDrag";
import { useWorkbenchLayout, type PendingPublicPreview } from "./useWorkbenchLayout";
import { scopeLabelFor, useWorkbenchNavigation, type InterfaceLayoutPageProps } from "./useWorkbenchNavigation";
import { useWorkbenchPersistence } from "./useWorkbenchPersistence";
import { useWorkbenchRestore } from "./useWorkbenchRestore";
import { useWorkbenchSidebar } from "./useWorkbenchSidebar";
import { useWorkbenchTemplate, type TemplateChoice } from "./useWorkbenchTemplate";

export function useWorkbenchController(props: InterfaceLayoutPageProps = {}) {
  const [pendingPreviews, setPendingPreviews] = useState<readonly PendingPublicPreview[]>([]);
  const [pendingAdoptionRegionId, setPendingAdoptionRegionId] = useState<string | null>(null);
  const [regionAdoptConflictNotice, setRegionAdoptConflictNotice] = useState<string | null>(null);
  const [overallAdoptOpen, setOverallAdoptOpen] = useState(false);
  const [overallAdoptConflictNotice, setOverallAdoptConflictNotice] = useState<string | null>(null);
  const [serverRecPlan, setServerRecPlan] = useState<UIPlacementPlan | null>(null);
  const [serverRecPlanLoading, setServerRecPlanLoading] = useState(false);
  const [serverRecPlanError, setServerRecPlanError] = useState<string | null>(null);
  const [serverRecPlanRefreshSeq, setServerRecPlanRefreshSeq] = useState(0);
  const [pendingTimelineTakeover, setPendingTimelineTakeover] = useState<{
    scope: UIPlacementScope;
    followUpOps: readonly UIPlacementEdit[];
  } | null>(null);
  const [timelineTakeoverConflictNotice, setTimelineTakeoverConflictNotice] = useState<string | null>(null);
  const indentDebounceRef = useRef<{
    timer: ReturnType<typeof setTimeout>;
    regionId: string;
    scope: UIPlacementScope;
    indent: UIPlacementIndent;
    preview: PendingPublicPreview;
  } | null>(null);
  const navigation = useWorkbenchNavigation(props);
  const layout = useWorkbenchLayout(navigation, pendingPreviews);
  const persistence = useWorkbenchPersistence(layout, setPendingPreviews);
  const sidebar = useWorkbenchSidebar(layout.sidebarPrefs, persistence.applyLocalEdit);
  const restore = useWorkbenchRestore(layout, persistence, navigation.toolbar);
  const template = useWorkbenchTemplate(layout, persistence, pendingPreviews);
  const {
    snapshot, displaySnapshot, privateSnapshot, capabilities, timelineTakenOver, sidebarPrefs, overviewPrefs, shownManagerId,
    effectiveScope, resolvedRegions, regionsById, shownRegionsById, privateResolved, publicWritable, privateWritable,
  } = layout;
  const { runPlacementPatch, runPrivatePlacementPatch, applyLocalEdit, saving, privateSaving, protectedUndoing } = persistence;
  const { restoringHistoryId, retryingSource } = restore;
  const { closeMenu, setConfirmClearHistory } = navigation.toolbar;
  const { pendingCopyTarget, setPendingCopyTarget } = navigation;
  const restoring = restoringHistoryId !== null || retryingSource !== null;
  // A running save does not lock the controls: later edits queue behind it (usePlacementSaveQueue).
  const canWritePlacements = publicWritable && !restoring && !protectedUndoing;
  const canWritePrivate = privateWritable && !restoring;
  const canResetRegion = ({ region, modified }: ResolvedWorkbenchRegion) =>
    (regionsById.get(region.id)?.modified ?? modified) && (region.owner === "navigation" || canWritePlacements);
  const canResetIndent = (resolved: ResolvedWorkbenchRegion) =>
    Boolean(
      canWritePlacements &&
        resolved.indentChoices &&
        (resolved.indentOverridden ||
          (resolved.indent &&
            (resolved.indent.heading_units !== DEFAULT_SIDEBAR_CONVERSATION_INDENT.heading_units ||
              resolved.indent.row_units !== DEFAULT_SIDEBAR_CONVERSATION_INDENT.row_units ||
              resolved.indent.anchor !== resolved.indentChoices.default_anchor))),
    );
  const canResetEntry = (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem) =>
    Boolean(
      canWritePlacements &&
      displaySnapshot &&
      entry.overridden &&
      buildResetEntryOps(targetRegionIdForEntry(region.id, entry.item), uIPlacementID(entry.item.id), displaySnapshot, effectiveScope).length > 0,
    );

  const handleVisibilityChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, visibility: UIPlacementVisibility) => {
      if (entry.source === "protected" || entry.source === "bundled" || entry.item.visibilityLocked || !snapshot) return;
      const region_id = targetRegionIdForEntry(region.id, entry.item);
      const id = uIPlacementID(entry.item.id);
      const undoLabel = t("settings-ui-layout.undo_saved_item", { item: t(entry.item.titleKey) });
      // core/message.background-activity is a single global two-state toggle bridged to assistant.main_background_folded (#36137).
      const scope = entry.item.id === MESSAGE_BACKGROUND_ACTIVITY ? ("global" as const) : undefined;
      if (entry.source === "adoptable") {
        void runPlacementPatch(buildAdoptEntryOps(snapshot, region_id, id, visibility), { scope, undoLabel, singleEdit: true });
        return;
      }
      void runPlacementPatch([{ op: "set_visibility", target: { region_id, id }, visibility }], { scope, undoLabel, singleEdit: true });
    },
    [runPlacementPatch, snapshot],
  );

  const handleToggleBackgroundActivity = useCallback(
    (anchor: HTMLElement | null) => {
      const resolved = regionsById.get(MESSAGE_PROCESS_BLOCKS_REGION);
      const entry = resolved?.items.find((item) => item.item.id === MESSAGE_BACKGROUND_ACTIVITY);
      if (!resolved || !entry) return;
      if (!canWritePlacements || (entry.source !== "live" && entry.source !== "adoptable")) {
        navigation.handleSelectItem(MESSAGE_PROCESS_BLOCKS_REGION, MESSAGE_BACKGROUND_ACTIVITY, anchor);
        return;
      }
      const nextVisibility = entry.visibility === "pinned" ? "hidden" : "pinned";
      handleVisibilityChange(resolved.region, entry, nextVisibility);
    },
    [canWritePlacements, handleVisibilityChange, navigation, regionsById],
  );

  const handleEntryDestinationChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, destination: ComposerDestination) => {
      if (!snapshot) return;
      const ops = buildEntryDestinationOps(snapshot, uIPlacementRegionID(region.id), entry, destination, effectiveScope);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        undoLabel: t("settings-ui-layout.undo_saved_item", { item: t(entry.item.titleKey) }),
        singleEdit: true,
      });
    },
    [effectiveScope, runPlacementPatch, snapshot],
  );

  const handleEntryVariantChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, variantId: string) => {
      if (!snapshot) return;
      const ops = buildEntryVariantOps(snapshot, uIPlacementRegionID(region.id), entry, variantId, effectiveScope);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        undoLabel: t("settings-ui-layout.undo_saved_item", { item: t(entry.item.titleKey) }),
        singleEdit: true,
      });
    },
    [effectiveScope, runPlacementPatch, snapshot],
  );

  const handleResetEntry = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem) => {
      if (!displaySnapshot) return;
      const isGlobalBackground = entry.item.id === MESSAGE_BACKGROUND_ACTIVITY;
      const targetScope = isGlobalBackground ? uIPlacementScope("global") : effectiveScope;
      const ops = buildResetEntryOps(targetRegionIdForEntry(region.id, entry.item), uIPlacementID(entry.item.id), displaySnapshot, targetScope);
      if (!ops.length) return;
      const label = t("settings-ui-layout.reset_entry_done", { item: t(entry.item.titleKey) });
      void runPlacementPatch(ops, {
        ...(isGlobalBackground ? { scope: "global" as const } : {}),
        successToast: label,
        undoLabel: label,
      });
    },
    [effectiveScope, runPlacementPatch, displaySnapshot],
  );

  // Panels pass the region as shown. Writes are computed on the complete one, and a step passes over the controls
  // advanced options leave out, so it always moves the control on screen.
  const handleReorder = useCallback(
    (shown: ResolvedWorkbenchRegion, itemId: string, direction: -1 | 1) => {
      const resolved = regionsById.get(shown.region.id) ?? shown;
      const shownIds = new Set(shown.items.map((row) => row.item.id));
      const leftOut = new Set<string>(resolved.items.map((row) => row.item.id).filter((id) => !shownIds.has(id)));
      const stepFrom = (ids: readonly string[], index: number) => {
        let next = index + direction;
        while (next >= 0 && next < ids.length && leftOut.has(ids[next]!)) next += direction;
        return next;
      };
      const regionId = uIPlacementRegionID(resolved.region.id);
      const targetId = uIPlacementID(itemId);
      const pos = direction > 0 ? "after" : "before";
      const entry = resolved.items.find((row) => row.item.id === itemId);
      const undoLabel = entry
        ? t("settings-ui-layout.undo_reordered_item", { item: t(entry.item.titleKey) })
        : t("settings-ui-layout.undo_saved_generic");
      const liveIds = resolved.liveEntryIds;
      const liveIdx = liveIds.indexOf(targetId);
      const liveNextIdx = stepFrom(liveIds, liveIdx);
      // When moving a live entry within live entries, emit pure move_before without adopting unrelated entries.
      if (liveIdx >= 0 && liveNextIdx >= 0 && liveNextIdx < liveIds.length) {
        const ops = buildReorderOps(regionId, liveIds, liveIds[liveIdx]!, liveIds[liveNextIdx]!, pos);
        if (ops.length) void runPlacementPatch(ops, { undoLabel, singleEdit: true });
        return;
      }
      const { order, adoptable, visibilityById } = reorderableOrderOf(resolved);
      const idx = order.indexOf(targetId);
      const nextIdx = stepFrom(order, idx);
      if (idx < 0 || nextIdx < 0 || nextIdx >= order.length || !snapshot) return;
      const ops = buildAdoptAndReorderOps(
        snapshot,
        regionId,
        order,
        adoptable,
        order[idx]!,
        order[nextIdx]!,
        pos,
        effectiveScope,
        visibilityById,
      );
      if (ops.length) void runPlacementPatch(ops, { undoLabel, singleEdit: true });
    },
    [effectiveScope, regionsById, runPlacementPatch, snapshot],
  );

  const handleMoveItem = useCallback(
    (shown: ResolvedWorkbenchRegion, fromId: string, toId: string, pos: "before" | "after") => {
      const resolved = regionsById.get(shown.region.id) ?? shown;
      const regionId = uIPlacementRegionID(resolved.region.id);
      const fromPid = uIPlacementID(fromId);
      const toPid = uIPlacementID(toId);
      const entry = resolved.items.find((row) => row.item.id === fromId);
      const undoLabel = entry
        ? t("settings-ui-layout.undo_reordered_item", { item: t(entry.item.titleKey) })
        : t("settings-ui-layout.undo_saved_generic");
      if (resolved.liveEntryIds.includes(fromPid) && resolved.liveEntryIds.includes(toPid)) {
        const ops = buildReorderOps(regionId, resolved.liveEntryIds, fromPid, toPid, pos);
        if (ops.length) void runPlacementPatch(ops, { undoLabel, singleEdit: true });
        return;
      }
      const { order, adoptable, visibilityById } = reorderableOrderOf(resolved);
      if (!snapshot) return;
      const ops = buildAdoptAndReorderOps(
        snapshot,
        regionId,
        order,
        adoptable,
        fromPid,
        toPid,
        pos,
        effectiveScope,
        visibilityById,
      );
      if (ops.length) void runPlacementPatch(ops, { undoLabel, singleEdit: true });
    },
    [effectiveScope, regionsById, runPlacementPatch, snapshot],
  );

  // Canvas cross-slot drag & drop commit: one atomic PATCH for set_visibility + set_slot + move_before (#28869 Phase 12-2).
  const handleCanvasComposerDrop = useCallback(
    (request: CanvasComposerDropRequest) => {
      if (!snapshot || !canWritePlacements) return;
      const regionId = request.subject.kind === "placement" ? request.subject.regionId : COMPOSER_ACTIONS_REGION;
      const resolved = regionsById.get(regionId);
      if (!resolved) return;
      const ops = buildCanvasComposerDropOps(snapshot, resolved, effectiveScope, request);
      if (!ops.length) return;
      const entryId = request.subject.kind === "placement" ? request.subject.entryId : "";
      const entry = resolved.items.find((row) => row.item.id === entryId);
      const undoLabel = entry
        ? t("settings-ui-layout.undo_moved_item", { item: t(entry.item.titleKey) })
        : t("settings-ui-layout.undo_saved_generic");
      void runPlacementPatch(ops, { undoLabel, singleEdit: true });
    },
    [canWritePlacements, effectiveScope, regionsById, runPlacementPatch, snapshot],
  );

  // Keyboard & button non-drag alternative: reorder a Composer item within its current slot (#28869 Phase 12-2).
  const handleComposerStepOrder = useCallback(
    (entryId: string, direction: -1 | 1) => {
      if (!snapshot || !canWritePlacements) return;
      const composerResolved = regionsById.get(COMPOSER_ACTIONS_REGION);
      if (!composerResolved) return;
      const entry = composerResolved.items.find((row) => row.item.id === entryId);
      if (!entry || entry.source === "protected" || entry.source === "bundled") return;
      const entryTargetRegion = entry.item.targetRegionId ?? composerResolved.region.id;
      const activeDest = activeDestinationOf(entry);
      const legacyPeers = composerResolved.items.filter(
        (row) =>
          !row.item.hostProtected &&
          (row.source === "live" || row.source === "adoptable") &&
          row.item.id !== "core/composer.open-attachments" &&
          row.visibility === entry.visibility &&
          (row.visibility !== "pinned" || row.slot === entry.slot),
      );
      const hasLR = Boolean(entry.entryChoices?.slots?.some((s) => s === "in-composer-left" || s === "in-composer-right"));
      const slotPeers = hasLR
        ? composerResolved.items.filter(
            (row) =>
              !row.item.hostProtected &&
              (row.source === "live" || row.source === "adoptable") &&
              (row.item.targetRegionId ?? composerResolved.region.id) === entryTargetRegion &&
              (row.item.id !== "core/composer.open-attachments" || Boolean(row.entryChoices?.slots?.length)) &&
              row.visibility === entry.visibility &&
              (row.visibility !== "pinned" || activeDestinationOf(row) === activeDest),
          )
        : legacyPeers.filter((row) => (row.item.targetRegionId ?? composerResolved.region.id) === entryTargetRegion);
      const shownIds = new Set(shownRegionsById.get(COMPOSER_ACTIONS_REGION)?.items.map((row) => row.item.id));
      const shownPeers = slotPeers.filter((row) => shownIds.has(row.item.id));
      const idx = shownPeers.findIndex((row) => row.item.id === entryId);
      const neighbor = shownPeers[idx + direction];
      if (idx < 0 || !neighbor) return;
      handleMoveItem(composerResolved, entryId, neighbor.item.id, direction > 0 ? "after" : "before");
    },
    [canWritePlacements, handleMoveItem, regionsById, shownRegionsById, snapshot],
  );

  // Keyboard & button non-drag alternative: switch a Composer item between in-composer and bottom-bar (#28869 Phase 12-2).
  const handleComposerSwitchSlot = useCallback(
    (entryId: string, destination: ComposerDropZone) => {
      if (!snapshot || !canWritePlacements) return;
      const composerResolved = regionsById.get(COMPOSER_ACTIONS_REGION);
      if (!composerResolved) return;
      const entry = composerResolved.items.find((row) => row.item.id === entryId);
      if (!entry) return;
      handleEntryDestinationChange(composerResolved.region, entry, destination);
    },
    [canWritePlacements, handleEntryDestinationChange, regionsById, snapshot],
  );

  const handleLimitChange = useCallback(
    (region: WorkbenchRegionDef, limit: number | "unlimited") => {
      const resolved = regionsById.get(region.id);
      if (!snapshot || !resolved) return;
      void runPlacementPatch(buildLimitOps(resolved, limit), {
        undoLabel: t("settings-ui-layout.undo_saved_area", { area: t(region.titleKey) }),
        singleEdit: true,
      });
    },
    [regionsById, runPlacementPatch, snapshot],
  );

  const cancelIndentDebounce = useCallback(() => {
    if (indentDebounceRef.current) {
      const { timer, preview } = indentDebounceRef.current;
      clearTimeout(timer);
      indentDebounceRef.current = null;
      setPendingPreviews((list) => list.filter((item) => item !== preview));
    }
  }, []);

  useEffect(() => {
    cancelIndentDebounce();
    return cancelIndentDebounce;
  }, [cancelIndentDebounce, effectiveScope]);

  const handleVariantChange = useCallback(
    (region: WorkbenchRegionDef, variantId: string) => {
      void runPlacementPatch([buildSetVariantOp(uIPlacementRegionID(region.id), variantId)], {
        undoLabel: t("settings-ui-layout.undo_saved_area", { area: t(region.titleKey) }),
      });
    },
    [runPlacementPatch],
  );

  // The debounce outlives the render that started it: save on top of whatever was edited since.
  const runPlacementPatchRef = useRef(runPlacementPatch);
  runPlacementPatchRef.current = runPlacementPatch;
  const handleIndentChange = useCallback(
    (region: WorkbenchRegionDef, patch: UIPlacementIndent) => {
      if (!snapshot || !publicWritable || restoring) return;
      const regionId = uIPlacementRegionID(region.id);
      const pending = indentDebounceRef.current;
      const merged: UIPlacementIndent =
        pending && pending.regionId === region.id && pending.scope === effectiveScope
          ? { ...pending.indent, ...patch }
          : { ...patch };
      cancelIndentDebounce();
      const op = buildSetIndentOp(regionId, merged);
      const preview: PendingPublicPreview = { scope: effectiveScope, operations: [op], draft: true };
      setPendingPreviews((list) => [...list, preview]);
      const timer = setTimeout(() => {
        cancelIndentDebounce();
        void runPlacementPatchRef.current([op], {
          undoLabel: t("settings-ui-layout.undo_saved_area", { area: t(region.titleKey) }),
        });
      }, 180);
      indentDebounceRef.current = { timer, regionId: region.id, scope: effectiveScope, indent: merged, preview };
    },
    [cancelIndentDebounce, effectiveScope, publicWritable, restoring, snapshot],
  );

  const handleResetIndent = useCallback(
    (region: WorkbenchRegionDef) => {
      if (!displaySnapshot || !canWritePlacements) return;
      cancelIndentDebounce();
      const ops = buildResetIndentOps(uIPlacementRegionID(region.id), displaySnapshot, effectiveScope);
      if (!ops.length) return;
      const label = t("settings-ui-layout.reset_indent_done");
      void runPlacementPatch(ops, {
        successToast: label,
        undoLabel: label,
      });
    },
    [canWritePlacements, cancelIndentDebounce, effectiveScope, runPlacementPatch, displaySnapshot],
  );

  // Overview cards single-writer handlers (exclusively delegates to overview-cards.ts / `/navigation.overview`, zero ui_placements writes).
  const handleOverviewVisibilityChange = useCallback(
    (itemId: string, visibility: UIPlacementVisibility) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      const before = [...getOverviewPrefs()];
      applyLocalEdit(
        () => saveOverview(buildOverviewVisibilityPrefs(before, section, visibility === "hidden")),
        {
          label: t("settings-ui-layout.undo_saved_area", { area: t("settings-ui-layout.slot_overview_cards") }),
          undo: () => saveOverview(before),
        },
      );
    },
    [applyLocalEdit],
  );

  const handleOverviewReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      const before = [...getOverviewPrefs()];
      applyLocalEdit(
        () => saveOverview(buildOverviewStepPrefs(before, section, direction)),
        {
          label: t("settings-ui-layout.undo_saved_area", { area: t("settings-ui-layout.slot_overview_cards") }),
          undo: () => saveOverview(before),
        },
      );
    },
    [applyLocalEdit],
  );

  const handleOverviewMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const fromSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[fromId];
      const toSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[toId];
      if (!fromSection || !toSection || fromSection === toSection) return;
      const before = [...getOverviewPrefs()];
      applyLocalEdit(
        () => saveOverview(buildOverviewMovePrefs(before, fromSection, toSection, pos)),
        {
          label: t("settings-ui-layout.undo_saved_area", { area: t("settings-ui-layout.slot_overview_cards") }),
          undo: () => saveOverview(before),
        },
      );
    },
    [applyLocalEdit],
  );

  const handleResetRegion = useCallback(
    (shown: ResolvedWorkbenchRegion) => {
      const resolved = regionsById.get(shown.region.id) ?? shown;
      const { region } = resolved;
      if (region.id === "core/navigation.sidebar-pages") {
        const before = getSidebarPrefs();
        const state = getState();
        const syncedV1 = state.conn === "online" && hasSidebarVisibility(state.features);
        const syncedV2 = state.conn === "online" && hasSidebarVisibilityV2(state.features);
        const beforeEnabled = syncedV2 ? [...getSidebarEnabled()] : [...getLocalEnabledNavPages()];
        const beforeOmitted = syncedV1 ? [...getSidebarOmitted()] : [];
        const resetVisibility = () => {
          const change: { sidebar_enabled?: string[]; sidebar_omitted?: string[] } = {};
          if (syncedV2 && beforeEnabled.length > 0) change.sidebar_enabled = [];
          if (syncedV1 && beforeOmitted.length > 0) change.sidebar_omitted = [];
          if (Object.keys(change).length > 0) void putSidebarVisibility(change).catch(() => {});
          if (!syncedV2) resetLocalEnabledNavPages();
        };
        const restoreVisibility = () => {
          const restore: { sidebar_enabled?: string[]; sidebar_omitted?: string[] } = {};
          if (syncedV2 && beforeEnabled.length > 0) restore.sidebar_enabled = beforeEnabled;
          if (syncedV1 && beforeOmitted.length > 0) restore.sidebar_omitted = beforeOmitted;
          if (Object.keys(restore).length > 0) void putSidebarVisibility(restore).catch(() => {});
          if (!syncedV2) restoreLocalEnabledNavPages(beforeEnabled);
        };
        applyLocalEdit(
          () => {
            resetSidebarPrefs();
            resetVisibility();
          },
          {
            label: t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }),
            undo: () => {
              restoreSidebarPrefs(before);
              restoreVisibility();
            },
          },
        );
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (region.id === "core/overview.cards-and-sections") {
        const before = [...getOverviewPrefs()];
        applyLocalEdit(
          () => saveOverview(buildOverviewResetPrefs(before)),
          {
            label: t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }),
            undo: () => saveOverview(before),
          },
        );
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (!displaySnapshot) return;
      cancelIndentDebounce();
      const byTarget = new Map<ReturnType<typeof uIPlacementRegionID>, Set<string>>();
      byTarget.set(uIPlacementRegionID(region.id), new Set());
      for (const entry of resolved.items) {
        if (entry.item.hostProtected) continue;
        const targetRid = targetRegionIdForEntry(region.id, entry.item);
        let set = byTarget.get(targetRid);
        if (!set) {
          set = new Set<string>();
          byTarget.set(targetRid, set);
        }
        set.add(entry.item.id);
      }
      const ops = [...byTarget.entries()].flatMap(([targetRid, recognized]) =>
        buildResetRegionOps(targetRid, displaySnapshot, effectiveScope, recognized),
      );
      if (!ops.length) return;
      const label = t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) });
      void runPlacementPatch(ops, {
        successToast: label,
        undoLabel: label,
      });
    },
    [effectiveScope, applyLocalEdit, cancelIndentDebounce, regionsById, runPlacementPatch, displaySnapshot],
  );

  const copyDiffPlan = useMemo<CopyScopeDiffPlan | null>(() => {
    if (!pendingCopyTarget || !snapshot) return null;
    return planCopyScopeDiff(snapshot, resolvedRegions, effectiveScope, pendingCopyTarget);
  }, [effectiveScope, pendingCopyTarget, resolvedRegions, snapshot]);

  // Templates are how Web gets a new arrangement, and what nobody changed already follows Standard. Recommendations would
  // offer to undo that, so they stay for native layouts and for a hub without templates.
  const useServerPlan = capabilities.planV1 && !template.available;
  const serverPlanScopeSupported = useMemo(() => {
    const sep = effectiveScope.indexOf(":");
    if (sep <= 0) return false;
    const host = effectiveScope.slice(0, sep);
    const form = effectiveScope.slice(sep + 1);
    return (
      (host === "web" || host === "ios" || host === "macos" || host === "android" || host === "harmony") &&
      (form === "compact" || form === "regular")
    );
  }, [effectiveScope]);
  const planOwnerKey = snapshot
    ? `${snapshot.layout.owner.hub_scope}:${snapshot.layout.owner.manager_id}`
    : "";
  const snapshotRevision = snapshot?.layout.revision ?? "";
  const snapshotDigest = snapshot?.recommendation.digest ?? "";

  useEffect(() => {
    if (!useServerPlan || !serverPlanScopeSupported || !publicWritable || !snapshot) {
      setServerRecPlan(null);
      setServerRecPlanLoading(false);
      setServerRecPlanError(null);
      return;
    }
    const controller = new AbortController();
    setServerRecPlanLoading(true);
    setServerRecPlanError(null);
    fetchPublicUIPlacementPlan({
      scope: effectiveScope,
      signal: controller.signal,
    }).then(
      (plan) => {
        if (controller.signal.aborted) return;
        setServerRecPlan(plan);
        setServerRecPlanLoading(false);
      },
      () => {
        if (controller.signal.aborted) return;
        setServerRecPlanError(t("settings-ui-layout.plan_load_failed"));
        setServerRecPlanLoading(false);
      },
    );
    return () => controller.abort();
  }, [
    useServerPlan,
    serverPlanScopeSupported,
    publicWritable,
    planOwnerKey,
    snapshotRevision,
    snapshotDigest,
    effectiveScope,
    serverRecPlanRefreshSeq,
  ]); // eslint-disable-line react-hooks/exhaustive-deps

  const samePlacementOwner = (a: UIPlacementOwnerRef | undefined, b: UIPlacementOwnerRef | undefined): boolean =>
    Boolean(a && b && a.kind === b.kind && a.hub_scope === b.hub_scope && a.manager_id === b.manager_id);

  // Derived scope/owner-matched & workbench-filtered server plans: clears immediately when scope or owner
  // switches (so another device's plan can never display or submit, and loadError renders on failure),
  // while keeping the previous plan within the same scope/owner during revision refreshes to avoid flicker.
  const activeServerRecPlan = useMemo(() => {
    if (
      !useServerPlan ||
      !serverPlanScopeSupported ||
      !serverRecPlan ||
      !snapshot ||
      serverRecPlan.scope !== effectiveScope ||
      !samePlacementOwner(serverRecPlan.owner, snapshot.layout.owner)
    ) {
      return null;
    }
    return filterWorkbenchServerPlan(serverRecPlan, regionsById, layout.isEntryAvailable);
  }, [effectiveScope, layout.isEntryAvailable, regionsById, serverPlanScopeSupported, serverRecPlan, snapshot, useServerPlan]);

  const serverRegionSummaries = useMemo(() => {
    const map = new Map<
      string,
      { totalChanges: number; safeCount: number; overrideCount: number; dormantCount: number; plan: UIPlacementPlan }
    >();
    if (!activeServerRecPlan) return map;
    const regionIds = new Set<string>(activeServerRecPlan.changes.map((c) => c.region_id));
    for (const rawId of regionIds) {
      const regionPlan = filterPlanByRegion(activeServerRecPlan, uIPlacementRegionID(rawId));
      const safeCount = regionPlan.changes.filter(isPlanChangeDefaultSelected).length;
      const overrideCount = regionPlan.changes.filter((c) => c.state === "overrides").length;
      const dormantCount = regionPlan.changes.filter((c) => c.state === "dormant").length;
      map.set(rawId, {
        totalChanges: regionPlan.changes.length,
        safeCount,
        overrideCount,
        dormantCount,
        plan: regionPlan,
      });
    }
    return map;
  }, [activeServerRecPlan]);

  const serverOverallSummary = useMemo(() => {
    if (!activeServerRecPlan) return null;
    const allItems = allPlanChangeItems(activeServerRecPlan);
    const safeCount = allItems.filter(isPlanChangeDefaultSelected).length;
    const overrideCount = allItems.filter((c) => c.state === "overrides").length;
    const dormantCount = allItems.filter((c) => c.state === "dormant").length;
    return {
      totalChanges: allItems.length,
      safeCount,
      overrideCount,
      dormantCount,
      regionCount: serverRegionSummaries.size + ((activeServerRecPlan.timeline_changes?.length ?? 0) > 0 ? 1 : 0),
      digest: snapshot?.recommendation.digest ?? "",
      scope: activeServerRecPlan.scope,
    };
  }, [activeServerRecPlan, serverRegionSummaries.size, snapshot?.recommendation.digest]);

  const activeDismissDigest = snapshot?.recommendation.digest;
  const overallAdoptionDismissed = useDismissedRecommendationDigest(
    snapshot?.layout.owner,
    effectiveScope,
    useServerPlan ? activeDismissDigest : undefined,
  );
  const overallSafeCount = useServerPlan ? (serverOverallSummary?.safeCount ?? 0) : 0;
  const canShowOverallAdoptionBanner =
    useServerPlan && publicWritable && overallSafeCount > 0 && !overallAdoptionDismissed;

  useEffect(() => {
    if (overallAdoptOpen && (!useServerPlan || !publicWritable)) {
      setOverallAdoptOpen(false);
      setOverallAdoptConflictNotice(null);
    }
  }, [overallAdoptOpen, publicWritable, useServerPlan]);

  const activeServerRegionPlan = useServerPlan && pendingAdoptionRegionId
    ? serverRegionSummaries.get(pendingAdoptionRegionId)?.plan ?? null
    : null;
  const activeAdoptionResolved = pendingAdoptionRegionId ? regionsById.get(pendingAdoptionRegionId) ?? null : null;

  useEffect(() => {
    if (!pendingAdoptionRegionId) return;
    if (!useServerPlan || !publicWritable) {
      setPendingAdoptionRegionId(null);
      setRegionAdoptConflictNotice(null);
      return;
    }
    if (!serverRecPlanLoading && (!activeServerRegionPlan || activeServerRegionPlan.changes.length === 0)) {
      setPendingAdoptionRegionId(null);
      setRegionAdoptConflictNotice(null);
    }
  }, [
    activeServerRegionPlan,
    pendingAdoptionRegionId,
    publicWritable,
    serverRecPlanLoading,
    useServerPlan,
  ]);

  const handleOpenAdoptPreview = useCallback(
    (regionId: string) => {
      if (!useServerPlan) return;
      navigation.syncCanvasToRegion(regionId);
      setRegionAdoptConflictNotice(null);
      setPendingAdoptionRegionId(regionId);
    },
    [navigation, useServerPlan],
  );

  const handleCloseAdoptPreview = useCallback(() => {
    setPendingAdoptionRegionId(null);
    setRegionAdoptConflictNotice(null);
  }, []);

  const planFailureNoticeFor = (reason: Extract<Awaited<ReturnType<typeof runPlacementPatch>>, { status: "conflict" }>["reason"]) => {
    if (reason === "payload_too_large") return t("settings-ui-layout.plan_payload_too_large");
    if (reason === "outcome_unknown") return t("settings-ui-layout.plan_outcome_unknown");
    return t("settings-ui-layout.plan_expired_refreshed");
  };

  const handleConfirmServerRegionPlan = useCallback(
    async (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => {
      if (!snapshot) return;
      const op = buildApplyPlanEdit(plan, selectedKeys);
      if (!op) return;
      const resolved = pendingAdoptionRegionId ? regionsById.get(pendingAdoptionRegionId) : undefined;
      const areaTitle = resolved ? t(resolved.region.titleKey) : (pendingAdoptionRegionId ?? "");
      setRegionAdoptConflictNotice(null);
      const result = await runPlacementPatch([op], {
        scope: plan.scope,
        skipUndo: true,
        skipOptimistic: true,
        successToast: t("settings-ui-layout.adopt_done", { area: areaTitle }),
      });
      if (result?.status === "saved") {
        setPendingAdoptionRegionId(null);
        setRegionAdoptConflictNotice(null);
      } else if (result?.status === "conflict") {
        setRegionAdoptConflictNotice(planFailureNoticeFor(result.reason));
        if (result.reason !== "payload_too_large") {
          setServerRecPlanRefreshSeq((seq) => seq + 1);
        }
      } else if (result?.status === "read_only") {
        setPendingAdoptionRegionId(null);
        setRegionAdoptConflictNotice(null);
      }
    },
    [pendingAdoptionRegionId, regionsById, runPlacementPatch, snapshot],
  );

  const handleOpenOverallAdoptPreview = useCallback(() => {
    if (!useServerPlan || !publicWritable || overallSafeCount === 0) return;
    navigation.setFloatBar(null);
    navigation.setRegionPopover(null);
    setOverallAdoptConflictNotice(null);
    setOverallAdoptOpen(true);
  }, [navigation, overallSafeCount, publicWritable, useServerPlan]);

  const handleCloseOverallAdoptPreview = useCallback(() => {
    setOverallAdoptOpen(false);
    setOverallAdoptConflictNotice(null);
  }, []);

  const handleDismissOverallAdopt = useCallback(() => {
    if (!snapshot || !activeDismissDigest) return;
    dismissRecommendationDigest(snapshot.layout.owner, effectiveScope, activeDismissDigest);
    setOverallAdoptOpen(false);
    setOverallAdoptConflictNotice(null);
    setPendingAdoptionRegionId(null);
    setRegionAdoptConflictNotice(null);
  }, [activeDismissDigest, effectiveScope, snapshot]);

  const handleConfirmServerOverallPlan = useCallback(
    async (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => {
      if (!snapshot) return;
      const op = buildApplyPlanEdit(plan, selectedKeys);
      if (!op) return;
      setOverallAdoptConflictNotice(null);
      const result = await runPlacementPatch([op], {
        scope: plan.scope,
        skipUndo: true,
        skipOptimistic: true,
        successToast: t("settings-ui-layout.overall_adopt_done", { count: op.selected.length }),
      });
      if (result?.status === "saved") {
        setOverallAdoptOpen(false);
        setOverallAdoptConflictNotice(null);
      } else if (result?.status === "conflict") {
        setOverallAdoptConflictNotice(planFailureNoticeFor(result.reason));
        if (result.reason !== "payload_too_large") {
          setServerRecPlanRefreshSeq((seq) => seq + 1);
        }
      } else if (result?.status === "read_only") {
        setOverallAdoptOpen(false);
        setOverallAdoptConflictNotice(null);
      }
    },
    [runPlacementPatch, snapshot],
  );

  const savingSingleEdit = pendingPreviews.find((preview) => preview.singleEdit)?.singleEdit;
  const protectedUndo = snapshot?.protected_undo;
  const protectedUndoAvailable =
    protectedUndo && protectedUndo.revision === snapshot?.layout.revision
      && !persistence.singleEditRevisions.has(protectedUndo.revision)
      // The layout can be reread before the save that changed it has answered. Judge a new marker once it has.
      && (!savingSingleEdit || savingSingleEdit.undoBefore === protectedUndo.revision)
      ? protectedUndo
      : undefined;

  const handleRequestCopyToScope = useCallback(
    (targetScope: UIPlacementScope) => {
      closeMenu("copy");
      if (!snapshot || targetScope === effectiveScope) return;
      setPendingCopyTarget(targetScope);
    },
    [closeMenu, effectiveScope, setPendingCopyTarget, snapshot],
  );

  const handleCancelCopyToScope = useCallback(() => {
    setPendingCopyTarget(null);
  }, [setPendingCopyTarget]);

  const handleConfirmCopyToScope = useCallback(async () => {
    if (!copyDiffPlan || !snapshot) return;
    const { targetScope, operations } = copyDiffPlan;
    if (!operations.length) {
      setPendingCopyTarget(null);
      toast(t("settings-ui-layout.copy_scope_noop", { target: scopeLabelFor(targetScope) }), "info");
      return;
    }
    // Capture a pre-copy snapshot of the destination scope before committing (Phase 12-6 / design §6.2).
    const beforeCopy = captureTargetBeforeCopy({
      targetScope,
      publicSnapshot: snapshot,
      privateSnapshot,
      managerId: shownManagerId,
      sidebarPrefs,
      overviewPrefs,
    });
    layoutHistoryStore.captureBeforeAction(beforeCopy.scope, beforeCopy.payload, "pre_edit");

    const doneLabel = t("settings-ui-layout.copy_scope_done", { target: scopeLabelFor(targetScope) });
    const result = await runPlacementPatch(operations, {
      scope: targetScope,
      skipHistory: true,
      successToast: doneLabel,
      undoLabel: doneLabel,
    });
    if (result?.status === "saved") {
      setPendingCopyTarget(null);
    }
  }, [
    copyDiffPlan,
    overviewPrefs,
    privateSnapshot,
    runPlacementPatch,
    setPendingCopyTarget,
    shownManagerId,
    sidebarPrefs,
    snapshot,
  ]);

  // Alias kept for direct controller callers; opens confirmation diff dialog first (#28869 Phase 12-5).
  const handleCopyToScope = handleRequestCopyToScope;

  const handlePrivateVisibilityChange = useCallback(
    (entry: ResolvedSavedPromptPlacement, visibility: UIPlacementVisibility) => {
      if (!privateSnapshot) return;
      const undoLabel = entry.name
        ? t("settings-ui-layout.undo_saved_item", { item: `/${entry.name}` })
        : t("settings-ui-layout.undo_saved_generic");
      if (entry.source === "adoptable") {
        void runPrivatePlacementPatch(
          buildAdoptEntryOps(privateSnapshot, COMPOSER_SAVED_PROMPTS_REGION, entry.id, visibility),
          { undoLabel, singleEdit: true },
        );
        return;
      }
      void runPrivatePlacementPatch(
        [{ op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id }, visibility }],
        { undoLabel, singleEdit: true },
      );
    },
    [privateSnapshot, runPrivatePlacementPatch],
  );

  const handlePrivateReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const liveIds = privateResolved.liveEntryIds;
      const idx = liveIds.indexOf(uIPlacementID(itemId));
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= liveIds.length) return;
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        liveIds,
        liveIds[idx]!,
        liveIds[nextIdx]!,
        direction > 0 ? "after" : "before",
      );
      if (ops.length) {
        void runPrivatePlacementPatch(ops, {
          undoLabel: t("settings-ui-layout.undo_saved_area", { area: t("settings-ui-layout.slot_composer_saved_prompts") }),
        });
      }
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handlePrivateMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        privateResolved.liveEntryIds,
        uIPlacementID(fromId),
        uIPlacementID(toId),
        pos,
      );
      if (ops.length) {
        void runPrivatePlacementPatch(ops, {
          undoLabel: t("settings-ui-layout.undo_saved_area", { area: t("settings-ui-layout.slot_composer_saved_prompts") }),
        });
      }
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const needsTimelineTakeover =
    capabilities.timelineV2 &&
    Boolean(snapshot?.recommendation.timeline) &&
    !snapshot?.layout.timeline?.adopted;

  useEffect(() => {
    if (pendingTimelineTakeover && (!publicWritable || !needsTimelineTakeover)) {
      setPendingTimelineTakeover(null);
      setTimelineTakeoverConflictNotice(null);
    }
  }, [needsTimelineTakeover, pendingTimelineTakeover, publicWritable]);

  const handleSetTimelinePosition = useCallback(
    (classId: UIPlacementTimelineClassID, position: UIPlacementTimelinePosition) => {
      if (!snapshot || !canWritePlacements) return;
      const op: UIPlacementEdit = { op: "set_timeline_position", scope: effectiveScope, class_id: classId, position };
      if (needsTimelineTakeover) {
        setTimelineTakeoverConflictNotice(null);
        setPendingTimelineTakeover({ scope: effectiveScope, followUpOps: [op] });
        return;
      }
      void runPlacementPatch([op]);
    },
    [canWritePlacements, effectiveScope, needsTimelineTakeover, runPlacementPatch, snapshot],
  );

  const handleSetTimelineScene = useCallback(
    (patch: {
      initial_disclosure?: UIPlacementTimelineDisclosure;
      grouping?: UIPlacementTimelineGrouping;
      style?: UIPlacementTimelineStyle;
    }) => {
      if (!snapshot || !canWritePlacements) return;
      if (patch.initial_disclosure === undefined && patch.grouping === undefined && patch.style === undefined) return;
      const op: UIPlacementEdit = { op: "set_timeline_scene", scope: effectiveScope, ...patch };
      if (needsTimelineTakeover) {
        setTimelineTakeoverConflictNotice(null);
        setPendingTimelineTakeover({ scope: effectiveScope, followUpOps: [op] });
        return;
      }
      void runPlacementPatch([op]);
    },
    [canWritePlacements, effectiveScope, needsTimelineTakeover, runPlacementPatch, snapshot],
  );

  const handleClearTimelineOverride = useCallback(
    (leaf: UIPlacementTimelineLeaf, classId?: UIPlacementTimelineClassID) => {
      if (!snapshot || !canWritePlacements) return;
      void runPlacementPatch(
        [{
          op: "clear_timeline_override",
          scope: effectiveScope,
          leaf,
          ...(leaf === "position" && classId ? { class_id: classId } : {}),
        }],
      );
    },
    [canWritePlacements, effectiveScope, runPlacementPatch, snapshot],
  );

  const handleAdoptTimelineBaseline = useCallback(() => {
    if (!snapshot || !canWritePlacements) return;
    if (needsTimelineTakeover) {
      setTimelineTakeoverConflictNotice(null);
      setPendingTimelineTakeover({ scope: effectiveScope, followUpOps: [] });
      return;
    }
    if (capabilities.timelineV2 && timelineTakenOver) return;
    const op = buildAdoptTimelineBaselineEdit(snapshot);
    if (!op) return;
    void runPlacementPatch([op], {
      skipUndo: true,
      skipOptimistic: true,
      successToast: t("settings-ui-layout.tl_adopt_done"),
    });
  }, [
    canWritePlacements,
    capabilities.timelineV2,
    effectiveScope,
    needsTimelineTakeover,
    runPlacementPatch,
    snapshot,
    timelineTakenOver,
  ]);

  const handleCancelTimelineTakeover = useCallback(() => {
    setPendingTimelineTakeover(null);
    setTimelineTakeoverConflictNotice(null);
  }, []);

  const handleConfirmTimelineTakeover = useCallback(
    async (keepInactiveChoices: boolean) => {
      if (!snapshot || !pendingTimelineTakeover) return;
      const ops = buildTakeOverTimelineBatch(snapshot, {
        keepInactiveChoices,
        followUpOps: pendingTimelineTakeover.followUpOps,
      });
      if (!ops.length) return;
      setTimelineTakeoverConflictNotice(null);
      const result = await runPlacementPatch(ops, {
        scope: pendingTimelineTakeover.scope,
        skipUndo: true,
        skipOptimistic: true,
        successToast: t("settings-ui-layout.tl_takeover_done"),
      });
      if (result?.status === "saved") {
        setPendingTimelineTakeover(null);
        setTimelineTakeoverConflictNotice(null);
      } else if (result?.status === "conflict") {
        if (result.latest?.layout.timeline?.adopted) {
          setPendingTimelineTakeover(null);
          setTimelineTakeoverConflictNotice(null);
          toast(t("settings-ui-layout.tl_takeover_already_adopted"), "info");
          return;
        }
        setTimelineTakeoverConflictNotice(
          result.reason === "payload_too_large"
            ? t("settings-ui-layout.plan_payload_too_large")
            : result.reason === "outcome_unknown"
              ? t("settings-ui-layout.plan_outcome_unknown")
              : t("settings-ui-layout.tl_takeover_conflict_refreshed"),
        );
      } else if (result?.status === "read_only") {
        setPendingTimelineTakeover(null);
        setTimelineTakeoverConflictNotice(null);
      }
    },
    [pendingTimelineTakeover, runPlacementPatch, snapshot],
  );

  const handleResetTimelineScope = useCallback(() => {
    if (!displaySnapshot || !canWritePlacements) return;
    const ops = buildResetTimelineScopeOps(displaySnapshot, effectiveScope);
    if (!ops.length) return;
    void runPlacementPatch(ops, {
      successToast: t("settings-ui-layout.tl_reset_scope_done", { scope: scopeLabelFor(effectiveScope) }),
    });
  }, [canWritePlacements, effectiveScope, runPlacementPatch, displaySnapshot]);

  const handleResetPrivateSavedPrompts = useCallback(() => {
    if (!privateSnapshot) return;
    const recognized = new Set(privateResolved.items.map((item) => item.id as string));
    const ops = buildResetRegionOps(COMPOSER_SAVED_PROMPTS_REGION, privateSnapshot, effectiveScope, recognized);
    if (!ops.length) return;
    const label = t("settings-ui-layout.reset_slot_done", {
      area: t("settings-ui-layout.slot_composer_saved_prompts"),
    });
    void runPrivatePlacementPatch(ops, {
      successToast: label,
      undoLabel: label,
    });
  }, [effectiveScope, privateResolved.items, privateSnapshot, runPrivatePlacementPatch]);

  return {
    navigation, layout, sidebar, restore,
    template: {
      ...template,
      choose: (next: TemplateChoice) => {
        // An adjustment that was not sent yet belongs to the arrangement being left.
        cancelIndentDebounce();
        return template.choose(next);
      },
    },
    status: {
      canWritePlacements, canWritePrivate, canResetRegion, canResetIndent, canResetEntry,
      canResetPrivate: canWritePrivate && privateResolved.modified,
      isSaving: persistence.isSaving,
      isPrivateSaving: persistence.isPrivateSaving,
      busy: saving || privateSaving || restoring || persistence.undoing || protectedUndoing,
      conflictNotice: persistence.conflictNotice,
      dismissConflict: () => persistence.setConflictNotice(null),
      privateConflictNotice: persistence.privateConflictNotice,
      dismissPrivateConflict: () => persistence.setPrivateConflictNotice(null),
    },
    undo: {
      pending: persistence.pendingUndo,
      undoing: persistence.undoing,
      execute: persistence.executeSingleEditUndo,
      dismiss: persistence.dismissUndo,
    },
    protectedUndo: {
      available: protectedUndoAvailable,
      undoing: protectedUndoing,
      execute: persistence.executeProtectedUndo,
    },
    adoption: {
      serverRegionsById: serverRegionSummaries,
      activeServerPlan: publicWritable && activeServerRegionPlan && activeServerRegionPlan.changes.length > 0 ? activeServerRegionPlan : null,
      activeResolved: activeAdoptionResolved,
      conflictNotice: regionAdoptConflictNotice,
      expand: handleOpenAdoptPreview,
      closePreview: handleCloseAdoptPreview,
      confirmServerPlan: handleConfirmServerRegionPlan,
    },
    overallAdoption: {
      serverPlan: activeServerRecPlan,
      serverSummary: serverOverallSummary,
      loading: serverRecPlanLoading,
      loadError: serverRecPlanError,
      dismissed: overallAdoptionDismissed,
      canShowBanner: canShowOverallAdoptionBanner,
      open: overallAdoptOpen && useServerPlan && publicWritable,
      conflictNotice: overallAdoptConflictNotice,
      expand: handleOpenOverallAdoptPreview,
      closePreview: handleCloseOverallAdoptPreview,
      dismiss: handleDismissOverallAdopt,
      confirmServerPlan: handleConfirmServerOverallPlan,
      retryLoad: () => setServerRecPlanRefreshSeq((seq) => seq + 1),
    },
    timelineTakeover: {
      enabled: capabilities.timelineV2,
      takenOver: timelineTakenOver,
      needsTakeover: needsTimelineTakeover,
      pending: pendingTimelineTakeover,
      conflictNotice: timelineTakeoverConflictNotice,
      confirm: handleConfirmTimelineTakeover,
      cancel: handleCancelTimelineTakeover,
    },
    history: {
      historyEntries: persistence.historyEntries,
      currentPayloadFingerprint: persistence.currentPayloadFingerprint,
      removeHistoryEntry: persistence.removeHistoryEntry,
      clearHistory: () => {
        persistence.clearHistory();
        setConfirmClearHistory(false);
      },
    },
    copyDiff: {
      plan: copyDiffPlan,
      requestCopy: handleRequestCopyToScope,
      cancelCopy: handleCancelCopyToScope,
      confirmCopy: handleConfirmCopyToScope,
    },
    edits: {
      handleVisibilityChange, handleToggleBackgroundActivity, handleEntryDestinationChange, handleEntryVariantChange, handleResetEntry,
      handleReorder, handleMoveItem, handleCanvasComposerDrop, handleComposerStepOrder, handleComposerSwitchSlot,
      handleLimitChange, handleVariantChange, handleIndentChange, handleResetIndent,
      handleOverviewVisibilityChange, handleOverviewReorder, handleOverviewMoveItem, handleResetRegion, handleCopyToScope,
      handlePrivateVisibilityChange, handlePrivateReorder, handlePrivateMoveItem, handleResetPrivateSavedPrompts,
      handleSetTimelinePosition, handleSetTimelineScene, handleClearTimelineOverride,
      handleAdoptTimelineBaseline, handleResetTimelineScope,
    },
  };
}

export type WorkbenchController = ReturnType<typeof useWorkbenchController>;
