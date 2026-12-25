import { t } from "../i18n";
import { setConversationTopicsBarShown, useConversationTopicsBarShown } from "../lib/conversation-topics-bar";
import { DEFAULT_ROW_DISPLAY, setSidebarRowDisplayOption, type SidebarRowDisplayKey } from "../lib/sidebar-display";
import { RECENT_COUNTS, RECENT_DEFAULT, setRecentCount, useRecentCount } from "../lib/sidebar-recent";
import { sidebarUsageMode } from "../lib/sidebar-usage";
import { setSidebarUsageMode } from "../lib/sidebar-usage-settings";
import { patchPublicUIPlacements, usePublicUIPlacements, usePublicUIPlacementsReadOnly, type PublicPlacements } from "../lib/ui-placements-client";
import type { UIPlacementEdit } from "../lib/ui-placements-edits";
import { effectiveUIPlacements } from "../lib/ui-placements-effective";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import { uIPlacementID, uIPlacementRegionID } from "../lib/ui-placements-wire";
import { NARROW, PHONE, useMedia } from "../lib/viewport";
import { toast } from "../ui/atoms";
import type { IconName } from "../ui/icons";
import { CONVERSATION_CHROME_REGION, CONVERSATION_TOPICS_BAR, projectConversationChrome } from "./chat/conversation-chrome-placements";
import {
  NAV_CONVERSATION_ROW_DIRECTION_BADGE, NAV_CONVERSATION_ROW_MACHINE, NAV_CONVERSATION_ROW_ORIGIN,
  NAV_CONVERSATION_ROW_SECONDARY_HINTS, NAV_CONVERSATION_ROW_TIMESTAMP, NAV_CONVERSATION_ROW_TODO_TAG,
  NAV_SIDEBAR_USAGE, projectSidebarConversations, SIDEBAR_CONVERSATIONS_REGION,
} from "./sidebar-placements";

export const SIDEBAR_ROW_META_DESCRIPTORS: readonly {
  key: SidebarRowDisplayKey;
  placementId: string;
  labelKey: string;
  icon: IconName;
}[] = [
  { key: "todoTag", placementId: NAV_CONVERSATION_ROW_TODO_TAG, labelKey: "sidebar-display.todo_tag", icon: "checklist" },
  { key: "directionBadge", placementId: NAV_CONVERSATION_ROW_DIRECTION_BADGE, labelKey: "sidebar-display.direction_badge", icon: "target" },
  { key: "machineBadge", placementId: NAV_CONVERSATION_ROW_MACHINE, labelKey: "sidebar-display.machine_badge", icon: "machine" },
  { key: "originMark", placementId: NAV_CONVERSATION_ROW_ORIGIN, labelKey: "sidebar-display.origin_mark", icon: "fork" },
  { key: "timestamp", placementId: NAV_CONVERSATION_ROW_TIMESTAMP, labelKey: "sidebar-display.timestamp", icon: "clock" },
  { key: "secondaryHints", placementId: NAV_CONVERSATION_ROW_SECONDARY_HINTS, labelKey: "sidebar-display.secondary_hints", icon: "info" },
];

export type DisplayLayout = { base: PublicPlacements; formFactor: UIPlacementFormFactor };

// Reset and Undo are atomic. Sending even one unknown entry to an older hub rejects the whole edit.
// Use offered bindings so a first click can still adopt a newly recommended row option.
export function sidebarRowOptions(layout: DisplayLayout | undefined) {
  if (!layout) return SIDEBAR_ROW_META_DESCRIPTORS;
  const offered = scopeLayers(webUIPlacementScope(layout.formFactor)).flatMap((scope) =>
    layout.base.recommendation.baseline.find((bucket) =>
      bucket.scope === scope && bucket.region_id === SIDEBAR_CONVERSATIONS_REGION)?.entries ?? []);
  return SIDEBAR_ROW_META_DESCRIPTORS.filter(({ placementId }) =>
    offered.findLast((entry) => entry.id === placementId && entry.binding)?.binding?.hosts.includes("web"));
}

export function useDisplayLayout(query = NARROW): DisplayLayout | undefined {
  const base = usePublicUIPlacements();
  const readOnly = usePublicUIPlacementsReadOnly();
  const formFactor = useMedia(query) ? "compact" : "regular";
  return base && !readOnly ? { base, formFactor } : undefined;
}

export function visibilityEdit(region: string, entry: string, shown: boolean): UIPlacementEdit {
  return {
    op: "set_visibility", target: { region_id: uIPlacementRegionID(region), id: uIPlacementID(entry) },
    visibility: shown ? "pinned" : "hidden",
  };
}

export function clearLegacyDisplayPrefs(operations: readonly UIPlacementEdit[]) {
  for (const edit of operations) {
    if (edit.op === "set_limit" || (edit.op === "clear_override" && edit.leaf === "limit")) {
      if (edit.target.region_id === SIDEBAR_CONVERSATIONS_REGION) setRecentCount(RECENT_DEFAULT);
    } else if (edit.op === "set_visibility" || (edit.op === "clear_override" && edit.leaf === "visibility")) {
      const id = edit.target.id;
      const row = SIDEBAR_ROW_META_DESCRIPTORS.find((row) => row.placementId === id);
      if (row) setSidebarRowDisplayOption(row.key, DEFAULT_ROW_DISPLAY[row.key]);
      if (id === CONVERSATION_TOPICS_BAR) setConversationTopicsBarShown(false);
      if (id === NAV_SIDEBAR_USAGE && sidebarUsageMode() === "off") setSidebarUsageMode("attention");
    }
  }
}

export async function saveDisplayEdits(layout: DisplayLayout, edits: readonly UIPlacementEdit[]) {
  const { base, formFactor } = layout;
  const confirmed = edits.flatMap((edit) => {
    if (edit.op !== "set_visibility") return [];
    const { region_id, id } = edit.target;
    const buckets = effectiveUIPlacements(base, edit.target.scope ?? webUIPlacementScope(formFactor));
    const live = buckets.find((bucket) => bucket.region_id === region_id)?.entries?.some((entry) => entry.id === id);
    return live ? [] : [{ target: edit.target, leaf: "binding" as const }];
  });
  const operations: readonly UIPlacementEdit[] = confirmed.length ? [{
    op: "adopt_recommendation", revision: base.layout.revision, recommendation_digest: base.recommendation.digest, confirmed,
  }, ...edits] : edits;
  const result = await patchPublicUIPlacements({ base, formFactor, operations }).catch(() => null);
  if (result?.status !== "saved") {
    toast(t("sidebar-display.save_failed"), "error");
    return;
  }
  clearLegacyDisplayPrefs(operations);
  return result;
}

export function useRecentChatsSetting() {
  const layout = useDisplayLayout();
  const local = useRecentCount();
  const count = layout ? projectSidebarConversations(layout.base, layout.formFactor).limit ?? RECENT_DEFAULT : local;
  const options: readonly number[] = RECENT_COUNTS;
  const label = (value: number) => value === 0 ? t("sidebar-display.unlimited") : String(value);
  const save = (limit: number) => {
    if (!layout) return setRecentCount(limit);
    void saveDisplayEdits(layout, [{ op: "set_limit", target: { region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION) }, limit }]);
  };
  return { count, options: options.includes(count) ? options : [...options, count].sort((left, right) => left - right), label, save };
}

export function saveTopicsBar(layout: DisplayLayout, shown: boolean) {
  return saveDisplayEdits(layout, [visibilityEdit(CONVERSATION_CHROME_REGION, CONVERSATION_TOPICS_BAR, shown)]);
}

export function useTopicsBarSetting() {
  const layout = useDisplayLayout(PHONE);
  const local = useConversationTopicsBarShown();
  const shown = layout ? projectConversationChrome(layout.base, layout.formFactor).showTopicsBar : local;
  const save = (visible: boolean) => {
    if (!layout) return setConversationTopicsBarShown(visible);
    void saveTopicsBar(layout, visible);
  };
  return { shown, save };
}
