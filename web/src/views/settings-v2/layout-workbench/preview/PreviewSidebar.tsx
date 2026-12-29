// Pure Sidebar / Rail 1:1 visual preview for InterfaceLayoutPreview (#28869 Phase 10-5, 10-7 & 11-9).
// Mounts shared pure presentational atoms directly from the real sidebar components (zero network/store mutations).
import { useMemo, useState, type CSSProperties } from "react";
import { t } from "../../../../i18n";
import { ApiError } from "../../../../lib/api";
import { conversationPinsOrthogonal } from "../../../../lib/assistant-conversation-pins";
import {
  maskedRowDetailCount,
  isProtectedNavPage,
  resetSidebarRowDisplay,
  restoreSidebarRowDisplay,
  setLocalEnabledNavPage,
  setNavPageHidden,
  useHiddenNavPages,
  UNMASKED_ROW_DISPLAY,
  useLocalEnabledNavPages,
  useSidebarRowDisplay,
} from "../../../../lib/sidebar-display";
import {
  pageKey as canonicalPageKey,
  projectLegacyHealthEnabled,
  projectLegacyHealthOmitted,
  readSidebarEnabled,
  readSidebarOmitted,
  useSidebarEnabled,
  useSidebarOmitted,
  useSidebarPrefs,
} from "../../../../lib/sidebar-pages";
import { hasSidebarVisibility, hasSidebarVisibilityV2 } from "../../../../lib/start-page";
import { patchSidebarEnabled, patchSidebarVisibility } from "../../../../lib/sidebar-visibility-write";
import { useStore } from "../../../../lib/store";
import { AssistantAvatar } from "../../../../ui/AssistantAvatar";
import { IconButton, Menu, SidebarFoldChevron, cx, toast, useMenu } from "../../../../ui/atoms";
import { Icon } from "../../../../ui/icons";
import { StateTally, StatusMark } from "../../../../ui/StatusMark";
import { PersonaAvatar } from "../../../assistant/Persona";
import { DirectionCountsText, DirectionStateText } from "../../../DirectionMarks";
import { NavPageIcon } from "../../../extensions/NavPageIcon";
import {
  CONVERSATION_DIRECTION_BADGE_CLASS,
  CONVERSATION_MACHINE_BADGE_CLASS,
  CONVERSATION_TODO_TAG_CLASS,
  NAV_ROW_CLASS,
  NavRowInner,
  SIDEBAR_CONTROL,
} from "../../../SidebarAtoms";
import { USAGE_TONE_TEXT, UsageStripRingVisual } from "../../../UsageRing";
import {
  CampSegmentsVisual,
  OriginMarkVisual,
  PINNED_QUICK_CHIP_DEFAULT_CLASS,
  PageFoldHeaderFace,
  PinnedQuickChipFace,
  RAIL_ITEM,
  SectionAddFace,
  SidebarFooterRowFace,
  SidebarHeaderItemFace,
  SidebarSpacesTriggerFace,
  SidebarSubHeadingFace,
  TagGroupCapsuleVisual,
  TreeBranchIconFace,
  sectionAddClass,
  sidebarFooterRowClass,
  sidebarHeaderItemClass,
  sidebarRowDisplayClass,
  sidebarSpacesTriggerClass,
  tagGroupBarStyle,
  tagGroupRowsStyle,
  treeBranchRowClass,
} from "../../../SidebarLazyAtoms";
import { PAGE_FOLD_HEADER_CLASS, type PageArrangement } from "../../../SidebarPageList";
import { CURRENT_ROW, HISTORY_ICON, pageIconStyle, type NavPage } from "../../../SidebarParts";
import { GroupCount } from "../../../SidebarSection";
import {
  CONVERSATION_ACTION_IDS,
  CONVERSATION_SECTION_IDS,
  DEFAULT_SIDEBAR_CONVERSATION_INDENT,
  NAV_CONVERSATION_DISPLAY,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_THEME,
  normalizeSidebarHeaderVariant,
  normalizeSidebarSpacesVariant,
  normalizeSidebarUsageVariant,
} from "../../../sidebar-placements";
import type { ResolvedWorkbenchRegion } from "../../interface-layout-model";
import { useAllSidebarPages, type SidebarMaskSource } from "../useWorkbenchSidebar";
import {
  createPickItem,
  entryOf,
  isEntryShown,
  makeMenuItems,
  navPagePlacementId,
  PreviewZone,
} from "./previewShared";

export interface PreviewSidebarProps {
  assistantName: string;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  navArrangement: PageArrangement;
  activeRegionId: string;
  focusedItemId: string | null;
  showHidden: boolean;
  onSelectZone: (regionId: string, anchor: HTMLElement | null) => void;
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}

interface PreviewHiddenNavEntry {
  page: NavPage;
  source: SidebarMaskSource;
}

const SAMPLE_DIRECTION_COUNTS = {
  running: true,
  counts: { working: 1, needs_you: 2, stuck: 0, review: 0, user_check: 0 },
} as const;

const SAMPLE_AGENTS_TALLY = {
  needs_you: 2,
  working: 6,
  bg_waiting: 0,
  unread: 3,
} as const;

function sidebarHeaderActionLabel(id: string, fallbackKey: string): string {
  switch (id) {
    case NAV_SEARCH_CHATS:
      return t("sidebar.search_sessions");
    case NAV_OPEN_SPLIT:
      return t("sidebar.open_split");
    case NAV_THEME:
      return t("sidebar.appearance");
    case NAV_FULLSCREEN:
      return t("sidebar.enter_fullscreen");
    default:
      return t(fallbackKey);
  }
}

export function PreviewSidebar({
  assistantName,
  regionsById,
  navArrangement,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSidebarProps) {
  const [moreNavOpen, setMoreNavOpen] = useState(false);
  const [hiddenNavOpen, setHiddenNavOpen] = useState(false);
  const [pendingRestoreKeys, setPendingRestoreKeys] = useState<ReadonlySet<string>>(() => new Set());

  const allSidebarPages = useAllSidebarPages();
  const sidebarPrefs = useSidebarPrefs();
  const localHiddenPages = useHiddenNavPages();
  const localEnabledPages = useLocalEnabledNavPages();
  const localRowDisplay = useSidebarRowDisplay(UNMASKED_ROW_DISPLAY);
  const sharedOmittedPages = useSidebarOmitted();
  const sharedEnabledPages = useSidebarEnabled();
  const sidebarVisibilitySupported = useStore((s) => s.conn === "online" && hasSidebarVisibility(s.features));
  const sidebarVisibilityV2Supported = useStore((s) => s.conn === "online" && hasSidebarVisibilityV2(s.features));
  const negotiatedVisibilityV2 = useStore((s) => hasSidebarVisibilityV2(s.features));
  const pageKeys = useMemo(() => allSidebarPages.map((page) => page.k), [allSidebarPages]);
  const effectiveEnabledPages = useMemo(() => {
    const raw = negotiatedVisibilityV2 ? sharedEnabledPages : readSidebarEnabled([...localEnabledPages]);
    return projectLegacyHealthEnabled(pageKeys, raw) ?? raw;
  }, [negotiatedVisibilityV2, sharedEnabledPages, localEnabledPages, pageKeys]);
  const orthogonalPins = useStore((s) => conversationPinsOrthogonal(s.assistant));

  const projectedSharedOmitted = useMemo(
    () => projectLegacyHealthOmitted(pageKeys, sidebarPrefs, sharedOmittedPages) ?? sharedOmittedPages,
    [pageKeys, sidebarPrefs, sharedOmittedPages],
  );

  const previewHiddenNavPages = useMemo<PreviewHiddenNavEntry[]>(() => {
    const rawLocal = localHiddenPages.size ? readSidebarOmitted([...localHiddenPages]) : localHiddenPages;
    const canonicalLocal = projectLegacyHealthOmitted(pageKeys, sidebarPrefs, rawLocal) ?? rawLocal;
    const projectedShared = projectedSharedOmitted;
    const byKey = new Map(allSidebarPages.map((page) => [page.k, page]));
    const orderedKeys: string[] = [];
    const seen = new Set<string>();
    for (const page of allSidebarPages) {
      if (isProtectedNavPage(page.k)) continue;
      const defaultHidden = !effectiveEnabledPages.has(page.k);
      if (defaultHidden || projectedShared.has(page.k) || canonicalLocal.has(page.k)) {
        orderedKeys.push(page.k);
        seen.add(page.k);
      }
    }
    for (const key of [...projectedShared, ...canonicalLocal]) {
      if (!seen.has(key) && !isProtectedNavPage(key)) {
        orderedKeys.push(key);
        seen.add(key);
      }
    }
    return orderedKeys.map((key) => {
      const defaultHidden = !effectiveEnabledPages.has(key);
      const inShared = projectedShared.has(key) || (defaultHidden && negotiatedVisibilityV2);
      const inLocal = canonicalLocal.has(key) || (!projectedShared.has(key) && defaultHidden && !negotiatedVisibilityV2);
      const source: SidebarMaskSource = inShared && inLocal ? "both" : inShared ? "shared" : "local";
      return {
        page: byKey.get(key) ?? { k: key, to: { name: "persona" }, icon: "layers", label: key },
        source,
      };
    });
  }, [allSidebarPages, pageKeys, sidebarPrefs, localHiddenPages, projectedSharedOmitted, effectiveEnabledPages, negotiatedVisibilityV2]);

  const setRestorePending = (key: string, pending: boolean) => {
    setPendingRestoreKeys((prev) => {
      if (prev.has(key) === pending) return prev;
      const next = new Set(prev);
      if (pending) next.add(key);
      else next.delete(key);
      return next;
    });
  };

  const clearLocalPageKey = (key: string) => {
    const canonical = canonicalPageKey(key);
    const matches = [...localHiddenPages].filter((raw) => raw === key || canonicalPageKey(raw) === canonical);
    if (canonical === "p:health/home") {
      for (const raw of localHiddenPages) {
        if (canonicalPageKey(raw) === "health" && !matches.includes(raw)) matches.push(raw);
      }
    }
    for (const raw of matches) setNavPageHidden(raw, false);
    return matches;
  };

  const handlePreviewRestoreNav = async (entry: PreviewHiddenNavEntry) => {
    const key = entry.page.k;
    const defaultHidden = !effectiveEnabledPages.has(key);
    if (entry.source === "local" || (entry.source === "both" && !sidebarVisibilitySupported)) {
      const cleared = clearLocalPageKey(key);
      if (defaultHidden) setLocalEnabledNavPage(key, true);
      toast(t("settings-ui-layout.nav_local_restore_page_done", { name: entry.page.label }), "ok", {
        label: t("settings-ui-layout.nav_local_clear_undo"),
        run: () => {
          if (defaultHidden) setLocalEnabledNavPage(key, false);
          for (const raw of cleared) setNavPageHidden(raw, true);
        },
      });
      return;
    }
    if (defaultHidden && sidebarVisibilityV2Supported) {
      setRestorePending(key, true);
      try {
        const res = await patchSidebarEnabled("enable_page", key);
        if (res === "unsupported") {
          toast(t("settings-ui-layout.nav_omit_error_unsupported"), "info");
          return;
        }
        if (projectedSharedOmitted.has(key) && sidebarVisibilitySupported) {
          const omitRes = await patchSidebarVisibility("restore_page", key);
          if (omitRes === "unsupported") {
            toast(t("settings-ui-layout.nav_omit_error_unsupported"), "info");
            return;
          }
        }
        toast(t("settings-ui-layout.nav_restored_done", { name: entry.page.label }), "ok");
      } catch (err) {
        const serverMsg = err instanceof ApiError && typeof err.body?.error === "string" ? err.body.error.trim() : "";
        toast(serverMsg || t("settings-ui-layout.nav_omit_error_generic"), "error");
      } finally {
        setRestorePending(key, false);
      }
      return;
    }
    if (!sidebarVisibilitySupported) return;
    setRestorePending(key, true);
    try {
      const res = await patchSidebarVisibility("restore_page", key);
      if (res === "unsupported") {
        toast(t("settings-ui-layout.nav_omit_error_unsupported"), "info");
        return;
      }
      if (entry.source === "both") {
        clearLocalPageKey(key);
      }
      if (defaultHidden && !sidebarVisibilityV2Supported) {
        setLocalEnabledNavPage(key, true);
      }
      toast(t("settings-ui-layout.nav_restored_done", { name: entry.page.label }), "ok");
    } catch (err) {
      const serverMsg = err instanceof ApiError && typeof err.body?.error === "string" ? err.body.error.trim() : "";
      toast(serverMsg || t("settings-ui-layout.nav_omit_error_generic"), "error");
    } finally {
      setRestorePending(key, false);
    }
  };

  const handleClearPreviewRowMasks = () => {
    const before = resetSidebarRowDisplay();
    toast(t("settings-ui-layout.nav_local_clear_done"), "ok", {
      label: t("settings-ui-layout.nav_local_clear_undo"),
      run: () => restoreSidebarRowDisplay(before),
    });
  };

  const sidebarHeaderRegion = regionsById.get("core/navigation.sidebar-header")!;
  const sidebarConvRegion = regionsById.get("core/navigation.sidebar-conversations")!;
  const sidebarAgentsRegion = regionsById.get("core/navigation.sidebar-agents")!;
  const sidebarFooterRegion = regionsById.get("core/navigation.sidebar-footer")!;
  const leftOut = (regionId: string) => Boolean(regionsById.get(regionId)?.leftOut);

  const sidebarAsRail = sidebarHeaderRegion.variant === "rail";
  const sidebarCompact = sidebarHeaderRegion.variant === "compact";
  const pickItem = createPickItem(onSelectItem);
  const shown = (entry: ReturnType<typeof entryOf>) => isEntryShown(entry, showHidden);
  const shownRowMeta = (entry: ReturnType<typeof entryOf>, localAllowed: boolean) =>
    Boolean(entry && ((entry.visibility !== "hidden" && localAllowed) || showHidden));
  const ghostRowMeta = (entry: ReturnType<typeof entryOf>, localAllowed: boolean) =>
    Boolean(showHidden && (entry?.visibility === "hidden" || !localAllowed));
  const localMaskedRowMeta = (entry: ReturnType<typeof entryOf>, localAllowed: boolean) =>
    Boolean(entry && entry.visibility !== "hidden" && !localAllowed);

  // These details are all advanced options: say nothing about them while those are left out.
  const rowDetailsShown = Boolean(entryOf(sidebarConvRegion, "core/navigation.conversation-row-timestamp"));
  const localRowMaskCount = rowDetailsShown ? maskedRowDetailCount(localRowDisplay) : 0;

  const rawHeaderBarEntries = sidebarHeaderRegion.items.filter((entry) => {
    const id = entry.item.id;
    if (id === "core/navigation.switch-assistant" || id === "protected/sidebar.collapse") return false;
    if (entry.visibility === "hidden") return showHidden;
    if (entry.visibility === "more") return false;
    if (id === NAV_THEME) {
      return normalizeSidebarHeaderVariant(entry.variant) === "icon-label";
    }
    return entry.visibility === "pinned";
  });
  const headerBarCap =
    sidebarHeaderRegion.limit !== undefined && sidebarHeaderRegion.limit >= 0
      ? sidebarHeaderRegion.limit
      : undefined;
  let headerPinnedSeen = 0;
  const sidebarHeaderButtons = rawHeaderBarEntries.filter((entry) => {
    if (entry.visibility === "hidden") return true;
    if (headerBarCap !== undefined && headerPinnedSeen >= headerBarCap) return false;
    headerPinnedSeen += 1;
    return true;
  });
  const hasLabeledHeaderBtn = sidebarHeaderButtons.some(
    (entry) => normalizeSidebarHeaderVariant(entry.variant) === "icon-label",
  );
  const sidebarCollapseEntry = sidebarHeaderRegion.items.find((entry) => entry.item.id === "protected/sidebar.collapse");

  const convActionButtons = sidebarConvRegion.items.filter(
    (entry) => CONVERSATION_ACTION_IDS.some((id) => id === entry.item.id) && shown(entry),
  );
  const convStatusCountsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-status-counts");
  const convHoverCardEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-hover-card");
  const convViewAllEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-view-all");
  const convDirectionTodosEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-direction-todos");
  const convDirectionDetailsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-direction-details");
  const convRowTodoTagEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-todo-tag");
  const convRowMachineEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-machine");
  const convRowOriginEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-origin");
  const convRowTimestampEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-timestamp");
  const convRowSecondaryHintsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-secondary-hints");
  const convRowDirectionBadgeEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-direction-badge");
  const convSectionEntries = sidebarConvRegion.items.filter(
    (entry) => CONVERSATION_SECTION_IDS.some((id) => id === entry.item.id) && shown(entry),
  );

  const agentsSectionEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-section");
  const agentsCountsEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-counts");
  const agentsPinnedChipEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-pinned-chip");
  const agentsMenu = useMenu();
  const archiveEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-archives");
  const markSeenEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-mark-all-seen");
  const agentsDisplayEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-display");
  const agentsAddEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-add");
  const sidebarHistoryEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-history");
  const sidebarTerminalEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-terminal");

  const sidebarSpacesEntry = entryOf(sidebarFooterRegion, "core/navigation.sidebar-spaces");
  const sidebarUsageEntry = entryOf(sidebarFooterRegion, "core/navigation.sidebar-usage");

  const sampleRecentChats = [
    { id: "c1", title: t("settings-ui-layout.sample_header_title"), time: "2m", active: true },
    { id: "c2", title: t("settings-ui-layout.sample_recent_chat_2"), time: "18m", active: false },
    { id: "c3", title: t("settings-ui-layout.sample_recent_chat_3"), time: "1h", active: false },
    { id: "c4", title: t("settings-ui-layout.sample_recent_chat_4"), time: "3h", active: false },
    { id: "c5", title: t("settings-ui-layout.sample_recent_chat_5"), time: "1d", active: false },
  ];
  const convLimit = sidebarConvRegion.limit ?? 5;
  const shownChats = convLimit > 0 ? sampleRecentChats.slice(0, convLimit) : sampleRecentChats;
  const convIndent = sidebarConvRegion.indent ?? DEFAULT_SIDEBAR_CONVERSATION_INDENT;
  const convIndentStyle = {
    "--conv-heading-u": convIndent.heading_units,
    "--conv-row-u": convIndent.row_units,
  } as CSSProperties;

  const statusSlot = (state: "working" | "needs_you" | "idle") => (
    <span className="flex size-3.5 shrink-0 items-center justify-center" data-preview-conv-dot="">
      <StatusMark state={state} size="sm" label={false} />
    </span>
  );

  const isThreeColumnConv = sidebarConvRegion.variant === "three-column";
  const renderConvAction = (entry: (typeof convActionButtons)[number]) => {
    const isDisplay = entry.item.id === NAV_CONVERSATION_DISPLAY;
    const isFocused = focusedItemId === entry.item.id;
    const isGhost = showHidden && entry.visibility === "hidden";
    return (
      <div
        key={entry.item.id}
        data-preview-conv-action=""
        data-sidebar-row-display-btn={isDisplay ? "" : undefined}
        data-preview-row-display-btn={isDisplay ? "" : undefined}
        data-preview-conv-create-btn={!isDisplay ? "" : undefined}
        data-ui-placement={entry.item.id}
        data-ui-focused={isFocused ? "true" : undefined}
        data-ui-ghost={isGhost ? "true" : undefined}
        onClick={pickItem("core/navigation.sidebar-conversations", entry.item.id)}
      >
        <IconButton
          icon={isDisplay ? "chevron" : entry.item.icon}
          label={t(entry.item.titleKey)}
          size={20}
          iconSize={12}
          className={isDisplay ? sidebarRowDisplayClass(false) : sectionAddClass(false)}
          onClick={() => {}}
        />
      </div>
    );
  };

  const mainChatButton = (
    <button
      type="button"
      className={cx(
        "relative z-10 flex items-center gap-2 rounded-row px-2 sidebar-row text-left transition-transform duration-150",
        CURRENT_ROW,
        isThreeColumnConv ? "w-auto min-w-0 flex-1" : "w-full",
      )}
      data-main-chat-row=""
      data-ui-placement="protected/sidebar.main-chat"
      data-ui-protected="true"
      data-ui-focused={focusedItemId === "protected/sidebar.main-chat" ? "true" : undefined}
      onClick={pickItem("core/navigation.sidebar-conversations", "protected/sidebar.main-chat")}
    >
      <span className="relative inline-flex size-5 shrink-0 items-center justify-center">
        <PersonaAvatar size={18} />
      </span>
      <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{t("settings-ui-layout.item_sidebar_main_chat")}</span>
    </button>
  );

  const renderNavPageRow = (page: NavPage) => {
    const itemId = navPagePlacementId(page.k);
    return (
      <button
        key={page.k}
        type="button"
        className={cx(NAV_ROW_CLASS, "hover:bg-hover")}
        data-ui-placement={itemId}
        data-ui-focused={focusedItemId === itemId ? "true" : undefined}
        onClick={pickItem("core/navigation.sidebar-pages", itemId)}
      >
        <NavRowInner
          icon={page.icon}
          navIconUrl={page.navIconUrl}
          manager={page.manager}
          label={page.label}
          color={page.color}
          badge={page.badge}
          badgeTone={page.badgeTone}
          badgeLabel={page.badgeLabel}
          hint={page.hint}
        />
      </button>
    );
  };

  if (sidebarAsRail) {
    return (
      <div className="uil-real-sidebar-col" data-rail="true" data-sidebar-column="" data-testid="uil-preview-rail">
        <PreviewZone
          regionId="core/navigation.sidebar-header"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="flex h-full flex-col items-center gap-1 py-2.5"
        >
          {sidebarCollapseEntry && (
            <div
              data-ui-placement="protected/sidebar.collapse"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/sidebar.collapse" ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-header", "protected/sidebar.collapse")}
            >
              <IconButton icon="sidebar" label={t("sidebar.expand")} className={cx(SIDEBAR_CONTROL, "size-8")} onClick={() => {}} />
            </div>
          )}
          <button
            type="button"
            className={cx(RAIL_ITEM, "text-ink-3 hover:bg-hover hover:text-ink")}
            data-ui-placement="core/navigation.switch-assistant"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
            aria-label={assistantName}
            title={assistantName}
            onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
          >
            <AssistantAvatar id="default" name={assistantName} isDefault size={28} status="green" />
          </button>
          {sidebarHeaderButtons.map((entry) => {
            const label = sidebarHeaderActionLabel(entry.item.id, entry.item.titleKey);
            return (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                data-ui-variant="icon"
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={label} className={cx(RAIL_ITEM, "text-ink-3 hover:bg-hover hover:text-ink")} onClick={() => {}} />
              </div>
            );
          })}
          <span className="my-1 h-px w-6 bg-line" aria-hidden="true" />
          {navArrangement.top.slice(0, 4).map((page) => {
            const itemId = navPagePlacementId(page.k);
            return (
              <div
                key={page.k}
                data-ui-placement={itemId}
                data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-pages", itemId)}
              >
                <IconButton icon={page.icon} label={page.label} className={cx(RAIL_ITEM, "text-ink-3 hover:bg-hover hover:text-ink")} onClick={() => {}} />
              </div>
            );
          })}
          {previewHiddenNavPages.length > 0 && (
            <button
              type="button"
              className="uil-preview-rail-hidden-btn"
              data-preview-rail-hidden-nav="true"
              title={t("settings-ui-layout.preview_hidden_nav_hint", { count: previewHiddenNavPages.length })}
              aria-label={t("settings-ui-layout.preview_hidden_nav_hint", { count: previewHiddenNavPages.length })}
              onClick={(e) => {
                e.stopPropagation();
                onSelectZone("core/navigation.sidebar-pages", e.currentTarget);
              }}
            >
              <Icon name="eyeOff" size={13} />
              <span className="tabular-nums">{previewHiddenNavPages.length}</span>
            </button>
          )}
          {shown(agentsAddEntry) && (
            <div
              className="mt-auto"
              data-ui-placement="core/navigation.sidebar-agents-add"
              data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-add" ? "true" : undefined}
              data-ui-ghost={showHidden && agentsAddEntry?.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-add")}
            >
              <IconButton icon="plus" label={t("sidebar.new_agent")} className={cx(RAIL_ITEM, "text-ink-3 hover:bg-hover hover:text-ink")} onClick={() => {}} />
            </div>
          )}
        </PreviewZone>
      </div>
    );
  }

  const hiddenTrayOpen = hiddenNavOpen || showHidden;

  return (
    <div className="uil-real-sidebar-col" data-sidebar-column="" data-testid="uil-preview-sidebar">
      <div className={cx("@container flex h-full min-h-0 flex-col px-2.5 pt-2.5 pb-2", sidebarCompact && "gap-0.5")}>
        {/* Sidebar Header (real AssistantAvatar + SidebarHeaderActionView + CollapseButton) */}
        <PreviewZone
          regionId="core/navigation.sidebar-header"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className={cx(
            "mb-1.5 flex shrink-0 items-center justify-between gap-0.5",
            hasLabeledHeaderBtn && "flex-wrap",
          )}
        >
          <button
            type="button"
            className="flex min-w-0 flex-1 items-center gap-2.5 rounded-control p-1.5 text-left hover:bg-hover"
            data-ui-placement="core/navigation.switch-assistant"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
          >
            <AssistantAvatar id="default" name={assistantName} isDefault size={32} status="green" />
            <span className="min-w-0 flex-1 truncate text-meta leading-tight font-medium text-ink">{assistantName}</span>
            <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
          </button>
          <div className={cx("flex items-center gap-0.5", hasLabeledHeaderBtn ? "flex-wrap" : "shrink-0")}>
            {sidebarHeaderButtons.map((entry) => {
              const headerVariant = normalizeSidebarHeaderVariant(entry.variant);
              const label = sidebarHeaderActionLabel(entry.item.id, entry.item.titleKey);
              if (headerVariant === "icon-label") {
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    className={sidebarHeaderItemClass(true)}
                    data-ui-placement={entry.item.id}
                    data-ui-variant="icon-label"
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    aria-label={label}
                    title={label}
                    onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
                  >
                    <SidebarHeaderItemFace icon={entry.item.icon} label={label} labeled />
                  </button>
                );
              }
              return (
                <div
                  key={entry.item.id}
                  data-ui-placement={entry.item.id}
                  data-ui-variant="icon"
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
                >
                  <IconButton
                    icon={entry.item.icon}
                    label={label}
                    size={28}
                    iconSize={entry.item.id === NAV_SEARCH_CHATS ? 16 : 15}
                    className={sidebarHeaderItemClass(false)}
                    onClick={() => {}}
                  />
                </div>
              );
            })}
            {sidebarCollapseEntry && (
              <div
                data-ui-placement="protected/sidebar.collapse"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/sidebar.collapse" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-header", "protected/sidebar.collapse")}
              >
                <IconButton icon="sidebar" label={t("sidebar.collapse")} size={28} iconSize={15} className={cx(SIDEBAR_CONTROL, "size-8")} onClick={() => {}} />
              </div>
            )}
          </div>
        </PreviewZone>

        <div className="uil-preview-sidebar-scroll">
          {/* Sidebar Grouped Navigation (real NavRowInner + PageFoldHeaderView) */}
          <PreviewZone
            regionId="core/navigation.sidebar-pages"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1 flex flex-col gap-px"
          >
            {navArrangement.top.map(renderNavPageRow)}
            {navArrangement.groups.map((grp) => (
              <div key={grp.id} className="flex flex-col" data-preview-nav-group={grp.id}>
                <div className={PAGE_FOLD_HEADER_CLASS}>
                  <PageFoldHeaderFace title={grp.title || grp.id} open />
                </div>
                <div className="flex flex-col gap-px pt-px pl-3">
                  {grp.pages.map(renderNavPageRow)}
                </div>
              </div>
            ))}
            {navArrangement.more.length > 0 && (
              <div className="flex flex-col">
                <button
                  type="button"
                  data-preview-more-toggle="true"
                  aria-expanded={moreNavOpen}
                  className={PAGE_FOLD_HEADER_CLASS}
                  onClick={(e) => {
                    e.stopPropagation();
                    setMoreNavOpen((v) => !v);
                  }}
                >
                  <PageFoldHeaderFace
                    title={t("settings-ui-layout.nav_group_more")}
                    open={moreNavOpen}
                    trailing={<span className="shrink-0 text-submeta text-ink-3 tabular-nums">{navArrangement.more.length}</span>}
                  />
                </button>
                {moreNavOpen && (
                  <div className="flex flex-col gap-px pt-px pl-3">
                    {navArrangement.more.map(renderNavPageRow)}
                  </div>
                )}
              </div>
            )}

            {/* Hidden & locally masked nav entries disclosure tray for instant inspection and recovery */}
            {previewHiddenNavPages.length > 0 && (
              <div className="mt-1 flex flex-col gap-px" data-testid="uil-preview-hidden-nav-tray">
                <button
                  type="button"
                  data-preview-hidden-nav-toggle="true"
                  aria-expanded={hiddenTrayOpen}
                  className="uil-preview-hidden-toggle"
                  onClick={(e) => {
                    e.stopPropagation();
                    setHiddenNavOpen((v) => !v);
                  }}
                >
                  <SidebarFoldChevron open={hiddenTrayOpen} size={10} stroke={2.2} />
                  <Icon name="eyeOff" size={11} className="shrink-0" />
                  <span className="truncate">{t("settings-ui-layout.nav_hidden_section")}</span>
                  <span className="ml-auto tabular-nums">{previewHiddenNavPages.length}</span>
                </button>
                {hiddenTrayOpen && (
                  <div className="flex flex-col gap-0.5 pl-2.5 pt-0.5">
                    {previewHiddenNavPages.map((entry) => {
                      const itemId = navPagePlacementId(entry.page.k);
                      const isPending = pendingRestoreKeys.has(entry.page.k);
                      const canRestoreDirectly = entry.source !== "shared" || sidebarVisibilitySupported;
                      const badgeLabel =
                        entry.source === "both"
                          ? t("settings-ui-layout.nav_hidden_badge_both")
                          : entry.source === "local"
                            ? t("settings-ui-layout.nav_hidden_badge_local")
                            : t("settings-ui-layout.nav_hidden_badge_shared");
                      const restoreLabel =
                        entry.source === "local" || (entry.source === "both" && !sidebarVisibilitySupported)
                          ? t("settings-ui-layout.nav_local_restore_btn")
                          : t("settings-ui-layout.nav_restore_btn");
                      return (
                        <div
                          key={entry.page.k}
                          className="uil-preview-hidden-row"
                          data-preview-hidden-nav={entry.page.k}
                          data-mask-source={entry.source}
                          data-ui-ghost="true"
                          data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                        >
                          <button
                            type="button"
                            className="uil-preview-hidden-locate"
                            title={t("settings-ui-layout.preview_hidden_nav_locate", { name: entry.page.label })}
                            onClick={(e) => {
                              e.stopPropagation();
                              onSelectItem("core/navigation.sidebar-pages", itemId, null);
                            }}
                          >
                            <span className="inline-flex shrink-0 text-ink-3" style={pageIconStyle(entry.page.color, false)}>
                              <NavPageIcon icon={entry.page.icon} navIconUrl={entry.page.navIconUrl} manager={entry.page.manager} size={13} templateSize={14} stroke={1.8} />
                            </span>
                            <span className="min-w-0 flex-1 truncate font-medium">{entry.page.label}</span>
                          </button>
                          <div className="uil-preview-hidden-row-foot">
                            <span
                              className={cx(
                                "uil-preview-mask-chip",
                                entry.source === "local" && "uil-preview-mask-chip-local",
                              )}
                            >
                              {badgeLabel}
                            </span>
                            {canRestoreDirectly && (
                              <button
                                type="button"
                                className="uil-preview-hidden-restore"
                                data-preview-restore-nav={entry.page.k}
                                disabled={isPending}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handlePreviewRestoreNav(entry);
                                }}
                              >
                                {restoreLabel}
                              </button>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </PreviewZone>

          {/* Sidebar Conversation List (real SidebarRowDisplayButtonView, SectionAddView, CampSegments, SubHeading, TreeBranch, DirectionStateText, SidebarFooterLink) */}
          <PreviewZone
            regionId="core/navigation.sidebar-conversations"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1 flex flex-col gap-1 border-t border-line pt-2"
          >
            <div data-conv-variant={sidebarConvRegion.variant} className="flex flex-col gap-1">
              {isThreeColumnConv ? (
                <>
                  <div data-preview-three-column-header="true" className="flex items-center gap-1">
                    {mainChatButton}
                    {convActionButtons.length > 0 && (
                      <div data-conv-actions="" className="sidebar-row flex shrink-0 items-center gap-1 [@media(pointer:coarse)]:h-11">
                        {convActionButtons.map(renderConvAction)}
                      </div>
                    )}
                  </div>
                  <div data-preview-three-column-tabs="true">
                    <CampSegmentsVisual
                      label={t("sidebar.camp_chats")}
                      value="chats"
                      className="mb-1 flex min-w-0 items-center gap-0.5 rounded-control p-0.5"
                      segments={[
                        { id: "chats" as const, label: t("sidebar.camp_chats"), count: 2, countClass: "text-orange", segment: "flex-[0.82] gap-1 px-1.5", attrs: { "data-primary-tab": "chats" } },
                        { id: "dispatched" as const, label: t("sidebar.camp_dispatched"), count: 1, segment: "flex-[1.09] gap-1 px-1.5", attrs: { "data-primary-tab": "dispatched" } },
                        { id: "local" as const, label: t("sidebar.camp_local"), count: 0, segment: "flex-[1.09] gap-1 px-1.5", attrs: { "data-primary-tab": "local" } },
                      ]}
                    />
                  </div>
                </>
              ) : (
                <>
                  <div className="sidebar-heading relative flex select-none items-center gap-1 px-2 pb-1">
                    <span className="min-w-0 flex-1 truncate text-base font-semibold text-ink">{t("sidebar.persona_chats")}</span>
                    <div className="flex shrink-0 items-center gap-1">
                      {shown(convStatusCountsEntry) && (
                        <button
                          type="button"
                          className="inline-flex items-center rounded-control px-1 py-0.5 hover:bg-hover"
                          data-ui-placement="core/navigation.conversation-status-counts"
                          data-ui-focused={focusedItemId === "core/navigation.conversation-status-counts" ? "true" : undefined}
                          data-ui-ghost={showHidden && convStatusCountsEntry?.visibility === "hidden" ? "true" : undefined}
                          onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-status-counts")}
                        >
                          <DirectionCountsText direction={SAMPLE_DIRECTION_COUNTS} />
                        </button>
                      )}
                      {convActionButtons.map(renderConvAction)}
                    </div>
                  </div>
                  {mainChatButton}
                </>
              )}

              {/* Ordered conversation subsections: Directions & Pinned, Tag Groups, Waiting, Recent */}
              <div
                data-conv-indent={convIndent.anchor}
                data-preview-conv-indent={`${convIndent.heading_units}:${convIndent.row_units}:${convIndent.anchor}`}
                style={convIndentStyle}
                className="flex flex-col gap-1"
              >
                {convSectionEntries.map((sectionEntry) => {
                  const isSectionGhost = showHidden && sectionEntry.visibility === "hidden";

                  if (sectionEntry.item.id === "core/navigation.conversation-pinned-section") {
                    const showDirTodos = shown(convDirectionTodosEntry);
                    return (
                      <div
                        key={sectionEntry.item.id}
                        className="flex flex-col gap-px"
                        data-ui-placement={sectionEntry.item.id}
                        data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                        data-ui-ghost={isSectionGhost ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                      >
                        <SidebarSubHeadingFace label={t(orthogonalPins ? "sidebar.pinned_section" : "sidebar.directions")} />
                        <div data-conv-rows="" className="flex flex-col gap-px">
                          <div className="sidebar-direction">
                            <div
                              data-conv-leading={showDirTodos ? "" : undefined}
                              data-preview-conv-row="pinned-direction"
                              className={cx("flex items-center rounded-row hover:bg-hover", showDirTodos ? "pl-1.5 pr-1.5" : "pl-2 pr-1.5")}
                            >
                              {showDirTodos && (
                                <button
                                  type="button"
                                  className="sidebar-conversation-disclosure flex h-5 shrink-0 items-center justify-center rounded-chip text-ink-3 hover:bg-hover-2 hover:text-ink"
                                  data-ui-placement="core/navigation.conversation-direction-todos"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-direction-todos" ? "true" : undefined}
                                  data-ui-ghost={showHidden && convDirectionTodosEntry?.visibility === "hidden" ? "true" : undefined}
                                  aria-label={t("settings-ui-layout.item_sidebar_conv_direction_todos")}
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-todos")}
                                >
                                  <SidebarFoldChevron open size={9} stroke={2.4} />
                                </button>
                              )}
                              <span className="min-w-0 flex-1">
                                <div className={cx("sidebar-row flex items-center gap-2 text-meta text-ink-2", showDirTodos ? "pl-1" : "pl-0")}>
                                  {statusSlot("working")}
                                  <span className={cx("min-w-0 truncate", !shown(convRowDirectionBadgeEntry) && "flex-1")}>{t("settings-ui-layout.sample_pinned_chat")}</span>
                                  {shown(convRowDirectionBadgeEntry) && (
                                    <button
                                      type="button"
                                      className={cx(CONVERSATION_DIRECTION_BADGE_CLASS, "mr-auto rounded-chip p-0.5 hover:bg-hover-2 hover:text-ink")}
                                      data-direction-indicator=""
                                      data-ui-placement="core/navigation.conversation-row-direction-badge"
                                      data-ui-focused={focusedItemId === "core/navigation.conversation-row-direction-badge" ? "true" : undefined}
                                      data-ui-ghost={showHidden && convRowDirectionBadgeEntry?.visibility === "hidden" ? "true" : undefined}
                                      aria-label={t("settings-ui-layout.item_sidebar_conv_row_direction_badge")}
                                      title={t("settings-ui-layout.item_sidebar_conv_row_direction_badge")}
                                      onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-direction-badge")}
                                    >
                                      <Icon name="target" size={11} stroke={1.9} />
                                    </button>
                                  )}
                                  {shownRowMeta(convRowSecondaryHintsEntry, localRowDisplay.secondaryHints) && (
                                    <button
                                      type="button"
                                      className="shrink-0 whitespace-nowrap rounded-chip px-0.5 text-submeta font-medium text-status-needs-ink tabular-nums hover:bg-hover-2"
                                      data-ui-placement="core/navigation.conversation-row-secondary-hints"
                                      data-ui-focused={focusedItemId === "core/navigation.conversation-row-secondary-hints" ? "true" : undefined}
                                      data-ui-ghost={ghostRowMeta(convRowSecondaryHintsEntry, localRowDisplay.secondaryHints) ? "true" : undefined}
                                      data-local-masked={localMaskedRowMeta(convRowSecondaryHintsEntry, localRowDisplay.secondaryHints) ? "true" : undefined}
                                      title={
                                        localMaskedRowMeta(convRowSecondaryHintsEntry, localRowDisplay.secondaryHints)
                                          ? t("settings-ui-layout.preview_local_row_masked_title")
                                          : undefined
                                      }
                                      onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-secondary-hints")}
                                    >
                                      {t("settings-ui-layout.sample_pinned_hint")}
                                    </button>
                                  )}
                                </div>
                              </span>
                            </div>
                            {showDirTodos && (
                              <div
                                className="sidebar-conversation-children flex flex-col gap-px"
                                data-ui-ghost={showHidden && convDirectionTodosEntry?.visibility === "hidden" ? "true" : undefined}
                              >
                                <button
                                  type="button"
                                  data-tree-branch-row=""
                                  className={treeBranchRowClass(true)}
                                  data-ui-placement="core/navigation.conversation-direction-todos"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-direction-todos" ? "true" : undefined}
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-todos")}
                                >
                                  <TreeBranchIconFace icon="todo" alignDirectionEnd />
                                  <span className="min-w-7 flex-1 truncate text-left font-medium text-ink">
                                    {t("settings-ui-layout.sample_direction_todo")}
                                  </span>
                                  <DirectionStateText state="planned" aligned />
                                </button>
                                {shown(convDirectionDetailsEntry) && (
                                  <button
                                    type="button"
                                    className={sidebarFooterRowClass("branch")}
                                    data-ui-placement="core/navigation.conversation-direction-details"
                                    data-ui-focused={focusedItemId === "core/navigation.conversation-direction-details" ? "true" : undefined}
                                    data-ui-ghost={showHidden && convDirectionDetailsEntry?.visibility === "hidden" ? "true" : undefined}
                                    onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-details")}
                                  >
                                    <SidebarFooterRowFace label={t("external-sources.direction_details")} />
                                  </button>
                                )}
                              </div>
                            )}
                          </div>
                        </div>
                        {!orthogonalPins && (
                          <div className="mt-1">
                            <SidebarSubHeadingFace label={t("sidebar.pinned_section")} />
                          </div>
                        )}
                        <div data-conv-rows="" className="flex flex-col gap-px">
                          <div
                            data-preview-conv-row="pinned-plain"
                            className="sidebar-row flex items-center gap-2 rounded-row px-2 text-meta text-ink-2"
                          >
                            {statusSlot("idle")}
                            <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_pinned_plain_chat")}</span>
                          </div>
                        </div>
                      </div>
                    );
                  }

                  if (sectionEntry.item.id === "core/navigation.conversation-tag-groups") {
                    return (
                      <div
                        key={sectionEntry.item.id}
                        className="flex flex-col gap-px"
                        data-ui-placement={sectionEntry.item.id}
                        data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                        data-ui-ghost={isSectionGhost ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                      >
                        <div data-conv-heading="" className="flex items-center gap-1 px-1 py-0.5">
                          <TagGroupCapsuleVisual label={t("settings-ui-layout.sample_tag_group_name")} open color="blue" />
                        </div>
                        <div data-conv-rows="" className="relative flex flex-col gap-px" style={tagGroupRowsStyle()}>
                          <span aria-hidden="true" style={tagGroupBarStyle("blue")} />
                          <div
                            data-preview-conv-row="tag-group"
                            className="sidebar-row sidebar-row-start flex items-center gap-2 rounded-row pr-2 text-meta text-ink-2"
                          >
                            {statusSlot("idle")}
                            <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_tag_group_chat")}</span>
                          </div>
                        </div>
                      </div>
                    );
                  }

                  if (sectionEntry.item.id === "core/navigation.conversation-waiting-section") {
                    return (
                      <div
                        key={sectionEntry.item.id}
                        className="flex flex-col gap-px"
                        data-ui-placement={sectionEntry.item.id}
                        data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                        data-ui-ghost={isSectionGhost ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                      >
                        <SidebarSubHeadingFace label={t("sidebar.waiting_chats")} />
                        <div data-conv-rows="" className="flex flex-col gap-px">
                          <div
                            data-preview-conv-row="waiting"
                            className="sidebar-row flex items-center gap-2 rounded-row px-2 text-meta text-ink-2"
                          >
                            {statusSlot("needs_you")}
                            <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_waiting_chat")}</span>
                          </div>
                        </div>
                      </div>
                    );
                  }

                  if (sectionEntry.item.id === "core/navigation.conversation-recent-section") {
                    return (
                      <div
                        key={sectionEntry.item.id}
                        className="flex flex-col gap-px"
                        data-ui-placement={sectionEntry.item.id}
                        data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                        data-ui-ghost={isSectionGhost ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                      >
                        <SidebarSubHeadingFace
                          label={t("sidebar.recent_chats")}
                          folded={false}
                          collapsible
                          tally={
                            <div className="flex shrink-0 items-center gap-0.5">
                              {shown(convHoverCardEntry) && (
                                <button
                                  type="button"
                                  className="uil-preview-hover-chip"
                                  data-ui-placement="core/navigation.conversation-hover-card"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-hover-card" ? "true" : undefined}
                                  data-ui-ghost={showHidden && convHoverCardEntry?.visibility === "hidden" ? "true" : undefined}
                                  title={t("settings-ui-layout.item_sidebar_conv_hover_card_desc")}
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-hover-card")}
                                >
                                  <Icon name="read" size={10} />
                                  <span>{t("settings-ui-layout.item_sidebar_conv_hover_card")}</span>
                                </button>
                              )}
                              {!leftOut("core/navigation.sidebar-hover-card") && <button
                                type="button"
                                className="uil-preview-row-more"
                                data-testid="uil-preview-hover-card-trigger"
                                data-active={activeRegionId === "core/navigation.sidebar-hover-card" ? "true" : undefined}
                                aria-label={t("settings-ui-layout.slot_sidebar_hover_card")}
                                title={t("settings-ui-layout.slot_sidebar_hover_card")}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  onSelectZone("core/navigation.sidebar-hover-card", e.currentTarget);
                                }}
                              >
                                <Icon name="sliders" size={10} />
                              </button>}
                            </div>
                          }
                        />
                        <div data-conv-rows="" className="flex flex-col gap-px">
                          {shownChats.map((chat, idx) => (
                            <div
                              key={chat.id}
                              data-preview-conv-row={`recent-${chat.id}`}
                              className={cx(
                                "sidebar-row flex items-center gap-2 rounded-row px-2 text-meta text-ink-2",
                                chat.active && cx(CURRENT_ROW, "font-medium text-ink"),
                              )}
                            >
                              {statusSlot("idle")}
                              <span className="min-w-0 flex-1 truncate">{chat.title}</span>
                              {idx === 1 && shown(convRowTodoTagEntry) && (
                                <button
                                  type="button"
                                  className={cx(CONVERSATION_TODO_TAG_CLASS, "hover:bg-hover-2 hover:text-ink")}
                                  data-ui-placement="core/navigation.conversation-row-todo-tag"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-row-todo-tag" ? "true" : undefined}
                                  data-ui-ghost={showHidden && convRowTodoTagEntry?.visibility === "hidden" ? "true" : undefined}
                                  aria-label={t("settings-ui-layout.item_sidebar_conv_row_todo_tag")}
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-todo-tag")}
                                >
                                  <Icon name="todo" size={10} stroke={2} />
                                </button>
                              )}
                              {idx === 1 && shownRowMeta(convRowMachineEntry, localRowDisplay.machineBadge) && (
                                <button
                                  type="button"
                                  className={cx(CONVERSATION_MACHINE_BADGE_CLASS, "hover:bg-hover-2 hover:text-ink")}
                                  data-ui-placement="core/navigation.conversation-row-machine"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-row-machine" ? "true" : undefined}
                                  data-ui-ghost={ghostRowMeta(convRowMachineEntry, localRowDisplay.machineBadge) ? "true" : undefined}
                                  data-local-masked={localMaskedRowMeta(convRowMachineEntry, localRowDisplay.machineBadge) ? "true" : undefined}
                                  title={
                                    localMaskedRowMeta(convRowMachineEntry, localRowDisplay.machineBadge)
                                      ? t("settings-ui-layout.preview_local_row_masked_title")
                                      : undefined
                                  }
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-machine")}
                                >
                                  {t("settings-ui-layout.sample_row_machine")}
                                </button>
                              )}
                              {idx === 2 && shownRowMeta(convRowOriginEntry, localRowDisplay.originMark) && (
                                <button
                                  type="button"
                                  className="inline-flex shrink-0 items-center justify-center rounded-chip hover:bg-hover-2"
                                  data-ui-placement="core/navigation.conversation-row-origin"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-row-origin" ? "true" : undefined}
                                  data-ui-ghost={ghostRowMeta(convRowOriginEntry, localRowDisplay.originMark) ? "true" : undefined}
                                  data-local-masked={localMaskedRowMeta(convRowOriginEntry, localRowDisplay.originMark) ? "true" : undefined}
                                  aria-label={t("settings-ui-layout.item_sidebar_conv_row_origin")}
                                  title={
                                    localMaskedRowMeta(convRowOriginEntry, localRowDisplay.originMark)
                                      ? t("settings-ui-layout.preview_local_row_masked_title")
                                      : undefined
                                  }
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-origin")}
                                >
                                  <OriginMarkVisual origin="inbox" size={14} />
                                </button>
                              )}
                              {chat.active ? (
                                !leftOut("core/navigation.sidebar-conversation-menu") && <button
                                  type="button"
                                  className="uil-preview-row-more"
                                  data-testid="uil-preview-conv-menu-trigger"
                                  data-active={activeRegionId === "core/navigation.sidebar-conversation-menu" ? "true" : undefined}
                                  aria-label={t("settings-ui-layout.slot_sidebar_conv_menu")}
                                  title={t("settings-ui-layout.slot_sidebar_conv_menu")}
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    onSelectZone("core/navigation.sidebar-conversation-menu", e.currentTarget);
                                  }}
                                >
                                  <Icon name="more" size={14} />
                                </button>
                              ) : shownRowMeta(convRowTimestampEntry, localRowDisplay.timestamp) ? (
                                <button
                                  type="button"
                                  className="shrink-0 whitespace-nowrap rounded-chip px-0.5 text-submeta text-ink-3 tabular-nums hover:bg-hover-2 hover:text-ink"
                                  data-ui-placement="core/navigation.conversation-row-timestamp"
                                  data-ui-focused={focusedItemId === "core/navigation.conversation-row-timestamp" ? "true" : undefined}
                                  data-ui-ghost={ghostRowMeta(convRowTimestampEntry, localRowDisplay.timestamp) ? "true" : undefined}
                                  data-local-masked={localMaskedRowMeta(convRowTimestampEntry, localRowDisplay.timestamp) ? "true" : undefined}
                                  title={
                                    localMaskedRowMeta(convRowTimestampEntry, localRowDisplay.timestamp)
                                      ? t("settings-ui-layout.preview_local_row_masked_title")
                                      : undefined
                                  }
                                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-timestamp")}
                                >
                                  {chat.time}
                                </button>
                              ) : null}
                            </div>
                          ))}
                        </div>
                      </div>
                    );
                  }
                  return null;
                })}

                {localRowMaskCount > 0 && (
                  <div className="uil-preview-local-row-mask" data-testid="uil-preview-local-row-mask">
                    <Icon name="monitor" size={11} className="shrink-0 text-ink-3" />
                    <span className="min-w-0 flex-1 truncate">
                      {t("settings-ui-layout.preview_local_row_mask", { count: localRowMaskCount })}
                    </span>
                    <button
                      type="button"
                      className="uil-preview-hidden-restore"
                      data-testid="uil-preview-clear-row-masks"
                      onClick={(e) => {
                        e.stopPropagation();
                        handleClearPreviewRowMasks();
                      }}
                    >
                      {t("settings-ui-layout.nav_local_clear_btn")}
                    </button>
                  </div>
                )}

                {shown(convViewAllEntry) && (
                  <div data-conv-rows="">
                    <button
                      type="button"
                      className={sidebarFooterRowClass("default", false, false, "w-full")}
                      data-ui-placement="core/navigation.conversation-view-all"
                      data-ui-focused={focusedItemId === "core/navigation.conversation-view-all" ? "true" : undefined}
                      data-ui-ghost={showHidden && convViewAllEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-view-all")}
                    >
                      <SidebarFooterRowFace label={t("sidebar.view_all_chats")}>
                        <GroupCount n={24} label={t("sidebar.unarchived_chat_count", { count: 24 })} className="ml-auto shrink-0" />
                      </SidebarFooterRowFace>
                    </button>
                  </div>
                )}
              </div>
            </div>
          </PreviewZone>

          {/* Sidebar Agents + History + Terminal (real StateTally, PinnedQuickChipView, SectionAddView, StatusMark, NavRowInner) */}
          <PreviewZone
            regionId="core/navigation.sidebar-agents"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1.5 flex flex-col gap-1 border-t border-line pt-2"
          >
            {shown(agentsSectionEntry) && (
              <div
                className="flex flex-col gap-0.5"
                data-ui-ghost={showHidden && agentsSectionEntry?.visibility === "hidden" ? "true" : undefined}
              >
                <div className="sidebar-heading flex items-center gap-1 px-2">
                  <button
                    type="button"
                    className="flex min-w-0 flex-1 items-center gap-1 rounded-row py-0.5 text-left text-base font-semibold text-ink hover:text-ink"
                    data-ui-placement="core/navigation.sidebar-agents-section"
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-section" ? "true" : undefined}
                    data-ui-ghost={showHidden && agentsSectionEntry?.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-section")}
                  >
                    <span className="truncate">Agents</span>
                    <SidebarFoldChevron open size={10} stroke={2.2} className="shrink-0 text-ink-3" />
                  </button>
                  {shown(agentsCountsEntry) && (
                    <button
                      type="button"
                      className="inline-flex items-center rounded-control px-1 py-0.5 hover:bg-hover"
                      data-ui-placement="core/navigation.sidebar-agents-counts"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-counts" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsCountsEntry?.visibility === "hidden" ? "true" : undefined}
                      title={t("settings-ui-layout.item_sidebar_agents_counts")}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-counts")}
                    >
                      <StateTally counts={SAMPLE_AGENTS_TALLY} />
                    </button>
                  )}
                  {shown(agentsPinnedChipEntry) && (
                    <button
                      type="button"
                      data-pinned-quick=""
                      className={cx(PINNED_QUICK_CHIP_DEFAULT_CLASS, "text-ink-3")}
                      data-ui-placement="core/navigation.sidebar-agents-pinned-chip"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-pinned-chip" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsPinnedChipEntry?.visibility === "hidden" ? "true" : undefined}
                      aria-label={`${t("settings-ui-layout.item_sidebar_agents_pinned_chip")} 2`}
                      title={t("settings-ui-layout.item_sidebar_agents_pinned_chip")}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-pinned-chip")}
                    >
                      <PinnedQuickChipFace count={2} needs />
                    </button>
                  )}
                  {markSeenEntry && shown(markSeenEntry) && (
                    <button
                      type="button"
                      className={sectionAddClass(false)}
                      data-ui-placement={markSeenEntry.item.id}
                      data-ui-focused={focusedItemId === markSeenEntry.item.id ? "true" : undefined}
                      data-ui-ghost={markSeenEntry.visibility === "hidden" ? "true" : undefined}
                      aria-label={t(markSeenEntry.item.titleKey)}
                      title={t(markSeenEntry.item.titleKey)}
                      onClick={pickItem(sidebarAgentsRegion.region.id, markSeenEntry.item.id)}
                    >
                      <SectionAddFace icon={markSeenEntry.item.icon} />
                    </button>
                  )}
                  {shown(agentsDisplayEntry) && (
                    <div
                      data-ui-placement="core/navigation.sidebar-agents-display"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-display" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsDisplayEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-display")}
                    >
                      <IconButton
                        icon="more"
                        label={t("settings-ui-layout.item_sidebar_agents_display")}
                        size={20}
                        iconSize={12}
                        className={sectionAddClass(Boolean(agentsMenu.anchor))}
                        onClick={(e) => {
                          if (!shown(archiveEntry)) return;
                          e.stopPropagation();
                          agentsMenu.open(e);
                        }}
                      />
                      {agentsMenu.anchor && agentsDisplayEntry && archiveEntry && shown(archiveEntry) && (
                        <Menu
                          anchor={agentsMenu.anchor}
                          onClose={agentsMenu.close}
                          items={makeMenuItems(sidebarAgentsRegion.region.id, [agentsDisplayEntry, archiveEntry], onSelectItem, agentsMenu.anchor)}
                        />
                      )}
                    </div>
                  )}
                  {shown(agentsAddEntry) && (
                    <div
                      data-ui-placement="core/navigation.sidebar-agents-add"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-add" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsAddEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-add")}
                    >
                      <IconButton
                        icon="plus"
                        label={t("settings-ui-layout.item_sidebar_agents_add")}
                        size={20}
                        iconSize={12}
                        className={sectionAddClass(false)}
                        onClick={() => {}}
                      />
                    </div>
                  )}
                </div>
                <div className="sidebar-row flex items-center gap-2 rounded-row px-2 text-meta text-ink-2">
                  {statusSlot("working")}
                  <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_sidebar_agent_row")}</span>
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums">1m</span>
                </div>
              </div>
            )}

            {shown(sidebarHistoryEntry) && (
              <button
                type="button"
                className={cx(NAV_ROW_CLASS, "hover:bg-hover")}
                data-ui-placement="core/navigation.sidebar-history"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-history" ? "true" : undefined}
                data-ui-ghost={showHidden && sidebarHistoryEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-history")}
              >
                <NavRowInner icon={HISTORY_ICON} label={t("work-entry.title")} />
              </button>
            )}

            {shown(sidebarTerminalEntry) && (
              <button
                type="button"
                className={cx(NAV_ROW_CLASS, "hover:bg-hover")}
                data-ui-placement="core/navigation.sidebar-terminal"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-terminal" ? "true" : undefined}
                data-ui-ghost={showHidden && sidebarTerminalEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-terminal")}
              >
                <NavRowInner icon="terminal" label={t("sidebar.nav_shell")} />
              </button>
            )}
          </PreviewZone>
        </div>

        {/* Sidebar Footer: Spaces + Model Usage Strip (real SidebarSpacesTriggerView + StripRing + UsageBars chrome) */}
        <PreviewZone
          regionId="core/navigation.sidebar-footer"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mt-1.5 flex shrink-0 flex-col gap-1 border-t border-line pt-1.5"
        >
          {shown(sidebarSpacesEntry) && (() => {
            const spacesVariant = normalizeSidebarSpacesVariant(sidebarSpacesEntry?.variant);
            const spacesLabel = t("sidebar.spaces");
            const isGhost = showHidden && sidebarSpacesEntry?.visibility === "hidden";
            if (spacesVariant === "icon" || spacesVariant === "icon-badge") {
              const withBadge = spacesVariant === "icon-badge";
              const ariaLabel = withBadge ? `${spacesLabel} (2)` : spacesLabel;
              return (
                <div className="flex items-center">
                  <button
                    type="button"
                    data-sidebar-spaces-trigger=""
                    data-ui-placement="core/navigation.sidebar-spaces"
                    data-ui-variant={spacesVariant}
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-spaces" ? "true" : undefined}
                    data-ui-ghost={isGhost ? "true" : undefined}
                    aria-label={ariaLabel}
                    title={ariaLabel}
                    className={sidebarSpacesTriggerClass(withBadge)}
                    onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-spaces")}
                  >
                    <SidebarSpacesTriggerFace withBadge={withBadge} count={2} />
                  </button>
                </div>
              );
            }
            return (
              <button
                type="button"
                className={cx(NAV_ROW_CLASS, "hover:bg-hover")}
                data-ui-placement="core/navigation.sidebar-spaces"
                data-ui-variant="icon-label"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-spaces" ? "true" : undefined}
                data-ui-ghost={isGhost ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-spaces")}
              >
                <NavRowInner icon="layers" label={spacesLabel} hint="2" />
              </button>
            );
          })()}
          {shown(sidebarUsageEntry) && (() => {
            const usageVariant = normalizeSidebarUsageVariant(sidebarUsageEntry?.variant);
            const isGhost = showHidden && sidebarUsageEntry?.visibility === "hidden";
            return (
              <div className="flex items-center gap-1" data-usage-bars="" data-usage-variant={usageVariant}>
                {usageVariant === "icon" ? (
                  <button
                    type="button"
                    className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control bg-surface shadow-hairline transition-colors hover:bg-hover"
                    data-ui-placement="core/navigation.sidebar-usage"
                    data-usage-variant="icon"
                    data-ui-variant="icon"
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-usage" ? "true" : undefined}
                    data-ui-ghost={isGhost ? "true" : undefined}
                    aria-label={t("settings-ui-layout.item_sidebar_usage")}
                    title={t("settings-ui-layout.item_sidebar_usage")}
                    onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-usage")}
                  >
                    <UsageStripRingVisual value={50} tone="green" agent="codex" markLabel="Codex" compact />
                  </button>
                ) : usageVariant === "compact" ? (
                  <button
                    type="button"
                    className="touch-hit flex min-w-0 flex-1 flex-nowrap items-center gap-1.5 overflow-hidden rounded-control bg-surface px-2 py-1 text-left whitespace-nowrap shadow-hairline transition-colors hover:bg-hover"
                    data-ui-placement="core/navigation.sidebar-usage"
                    data-usage-variant="compact"
                    data-ui-variant="compact"
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-usage" ? "true" : undefined}
                    data-ui-ghost={isGhost ? "true" : undefined}
                    aria-label={t("settings-ui-layout.item_sidebar_usage")}
                    onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-usage")}
                  >
                    <span data-usage-item="quota" className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
                      <UsageStripRingVisual value={50} tone="green" agent="codex" markLabel="Codex" compact />
                      <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">7d</span>
                      <span className={cx("shrink-0 whitespace-nowrap text-submeta font-medium tabular-nums", USAGE_TONE_TEXT.green)}>50%</span>
                    </span>
                    <span className="shrink-0 text-submeta text-ink-3 tabular-nums">+1</span>
                  </button>
                ) : (
                  <button
                    type="button"
                    className="touch-hit flex min-w-0 flex-1 items-center gap-1.5 rounded-control bg-surface px-2 py-1 text-left shadow-hairline transition-colors hover:bg-hover"
                    data-ui-placement="core/navigation.sidebar-usage"
                    data-usage-variant="summary"
                    data-ui-variant="summary"
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-usage" ? "true" : undefined}
                    data-ui-ghost={isGhost ? "true" : undefined}
                    aria-label={t("settings-ui-layout.item_sidebar_usage")}
                    onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-usage")}
                  >
                    <span data-usage-item="quota" className="flex min-w-0 flex-1 items-center gap-1 overflow-hidden">
                      <UsageStripRingVisual value={50} tone="green" agent="codex" markLabel="Codex" compact />
                      <span className="min-w-0 flex-1 truncate text-submeta text-ink-2">Codex</span>
                      <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">7d</span>
                      <span className={cx("shrink-0 whitespace-nowrap text-submeta font-medium tabular-nums", USAGE_TONE_TEXT.green)}>50%</span>
                    </span>
                    <span className="h-3 w-px shrink-0 bg-line" aria-hidden="true" />
                    <span data-usage-item="quota" className="flex min-w-0 flex-1 items-center gap-1 overflow-hidden">
                      <UsageStripRingVisual value={47} tone="orange" agent="gemini" markLabel="Antigravity" compact />
                      <span className="min-w-0 flex-1 truncate text-submeta text-ink-2">Antigravity</span>
                      <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">7d</span>
                      <span className={cx("shrink-0 whitespace-nowrap text-submeta font-medium tabular-nums", USAGE_TONE_TEXT.orange)}>47%</span>
                    </span>
                  </button>
                )}
                {!leftOut("core/usage.popover") && <button
                  type="button"
                  className="uil-preview-row-more shrink-0"
                  data-testid="uil-preview-usage-popover-trigger"
                  data-active={activeRegionId === "core/usage.popover" ? "true" : undefined}
                  aria-label={t("settings-ui-layout.slot_usage_popover")}
                  title={t("settings-ui-layout.slot_usage_popover")}
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectZone("core/usage.popover", e.currentTarget);
                  }}
                >
                  <Icon name="sliders" size={11} />
                </button>}
              </div>
            );
          })()}
        </PreviewZone>
      </div>
    </div>
  );
}
