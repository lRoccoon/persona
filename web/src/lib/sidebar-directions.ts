// Browser-local ordering and section-folding helpers for the Web sidebar's Directions / Pinned section.
import { useMemo, useRef, useSyncExternalStore } from "react";
import type { SidebarDirectionEntry } from "./direction-conversations";
import { visibleSectionCounts, type LeaderCounts } from "./direction-names";
import { taskAgents, type DirectionTree } from "./direction-tree";
import type { FoldedCounts } from "./folded-counts";
import { activityOf, backgroundWaiting } from "./format";
import {
  useDirectionsOrder,
  useSidebarTimeSort,
  useStabilizedTimeOrder,
} from "./sidebar-time-sort";
import { timeMs } from "./times";
import type { Session } from "./types";
import { sessionRowKey } from "./child-sessions";

export const DIRECTIONS_FOLD_KEY = "directions";
const PINNED_ORDER_PREFIX = "persona.sidebar-pinned-order:";

const NO_PIN_ORDER: readonly string[] = [];
const pinOrderListeners = new Set<() => void>();
let pinOrderCache: { key: string; raw: string | null; value: readonly string[] } = { key: "", raw: null, value: NO_PIN_ORDER };
const notifyPinOrder = () => {
  pinOrderCache = { key: "", raw: null, value: NO_PIN_ORDER };
  pinOrderListeners.forEach((l) => l());
};
const subscribePinOrder = (l: () => void) => (pinOrderListeners.add(l), () => void pinOrderListeners.delete(l));
export const PINNED_ORDER_EVENT = "persona:pinned-order";
export const pinnedOrderKey = (manager?: string) => `${PINNED_ORDER_PREFIX}${manager?.trim() || "default"}`;

function readPinOrder(manager?: string): readonly string[] {
  const key = pinnedOrderKey(manager);
  let raw: string | null = null;
  try { raw = localStorage.getItem(key); } catch {}
  if (pinOrderCache.key === key && pinOrderCache.raw === raw) return pinOrderCache.value;
  let value: readonly string[] = NO_PIN_ORDER;
  if (raw) {
    try {
      const parsed: unknown = JSON.parse(raw);
      if (Array.isArray(parsed)) value = [...new Set(parsed.filter((x): x is string => typeof x === "string" && Boolean(x.trim())).map((x) => x.trim()))];
    } catch {}
  }
  pinOrderCache = { key, raw, value: value.length ? value : NO_PIN_ORDER };
  return pinOrderCache.value;
}

export function usePinnedOrder(manager?: string, enabled = true): readonly string[] {
  return useSyncExternalStore(
    enabled ? subscribePinOrder : () => () => {},
    () => (enabled ? readPinOrder(manager) : NO_PIN_ORDER),
    () => NO_PIN_ORDER,
  );
}

/** Applies a browser-local manual order to pinned rows; newly pinned items from the Hub stay at the top. */
export function applyPinnedOrder<T extends { session_id: string }>(items: readonly T[], savedOrder: readonly string[]): T[] {
  if (!savedOrder.length || items.length < 2) return [...items];
  const byId = new Map(items.map((item) => [item.session_id, item]));
  const known = new Set(savedOrder);
  return [...items.filter((item) => !known.has(item.session_id)), ...savedOrder.flatMap((id) => (byId.has(id) ? [byId.get(id)!] : []))];
}

/** Row key used by the sidebar highlight/selection state for a direction entry. */
export function directionRowKey(entry: SidebarDirectionEntry): string {
  if (entry.conversation) return `j:${entry.conversation.session_id}`;
  const mid = entry.external?.machine_id;
  const sid = entry.external?.session_id;
  return mid && sid ? sessionRowKey(mid, sid) : `j:${entry.id}`;
}

/** Returns the direction ID matching the currently active/located sidebar key, if any. */
export function activeDirectionId(
  directions: readonly SidebarDirectionEntry[],
  activeKey: string | undefined,
): string | undefined {
  if (!activeKey) return undefined;
  return directions.find((entry) => directionRowKey(entry) === activeKey)?.id;
}

export type VisibleDirectionsPlan<T extends { id: string }> = {
  visible: T[];
  hidden: T[];
  hasOverflow: boolean;
};

/** Splits directions into visible and overflow-folded subsets while keeping an active overflow direction reachable. */
export function partitionVisibleDirections<T extends { id: string }>(
  directions: readonly T[],
  maxVisible: number,
  expanded: boolean,
  activeId?: string,
): VisibleDirectionsPlan<T> {
  if (maxVisible <= 0 || directions.length <= maxVisible) {
    return { visible: [...directions], hidden: [], hasOverflow: false };
  }
  if (expanded) {
    return { visible: [...directions], hidden: [], hasOverflow: true };
  }
  const head = directions.slice(0, maxVisible);
  const tail = directions.slice(maxVisible);
  const activeOverflow = activeId ? tail.find((entry) => entry.id === activeId) : undefined;
  if (activeOverflow) {
    const hidden = tail.filter((entry) => entry.id !== activeOverflow.id);
    return { visible: [...head, activeOverflow], hidden, hasOverflow: hidden.length > 0 };
  }
  return { visible: head, hidden: tail, hasOverflow: tail.length > 0 };
}

/** The Persona chats section header's tally over only the rendered visible direction rows (U8-P2-2): overflow-hidden
 *  directions are excluded from the visible section header while keeping their canonical owner-surface count and their
 *  separate overflow tally. */
export function visibleDirectionSectionCounts(
  counts: ReadonlyMap<string, LeaderCounts>,
  directions: readonly { id: string }[],
  maxVisible: number,
  expanded: boolean,
  activeId: string | undefined,
  visibleRecentIds: readonly string[] = [],
): LeaderCounts {
  const visible = partitionVisibleDirections(directions, maxVisible, expanded, activeId).visible;
  return visibleSectionCounts(counts, visible.map((direction) => direction.id), visibleRecentIds);
}

/** Compact folded state tally across a set of directions, matching the sidebar's priority order. */
export function directionFoldedCounts(
  entries: readonly SidebarDirectionEntry[],
  counts: ReadonlyMap<string, Pick<LeaderCounts, "needs_you" | "running" | "starting">>,
  isUnread: (s: Session) => boolean,
): FoldedCounts {
  const result: FoldedCounts = { needs_you: 0, working: 0, bg_waiting: 0, unread: 0 };
  for (const entry of entries) {
    const dc = counts.get(entry.id);
    const conv = entry.conversation;
    const st = conv ? activityOf(conv) : undefined;
    if (st === "needs_you" || (dc?.needs_you ?? 0) > 0) result.needs_you++;
    else if (conv && backgroundWaiting(conv)) result.bg_waiting++;
    else if (st === "working" || dc?.running || dc?.starting) result.working++;
    else if (conv && isUnread(conv)) result.unread++;
  }
  return result;
}

const sessionRefKey = (machineId: string, sessionId: string) => `${machineId}\u0000${sessionId}`;

/** Indexes live sessions by `(machine_id, session_id)` to their latest activity timestamp in epoch ms. */
export function indexSessionActivityMs(sessions: readonly Session[]): ReadonlyMap<string, number> {
  const index = new Map<string, number>();
  for (const s of sessions) {
    const ms = timeMs(s.updated_at);
    if (ms <= 0) continue;
    const key = sessionRefKey(s.machine_id, s.session_id);
    const prev = index.get(key) ?? 0;
    if (ms > prev) index.set(key, ms);
  }
  return index;
}

/**
 * Computes a pinned/direction entry's latest activity timestamp (epoch ms) across its own session
 * (conversation or external agent) and its active subtree (filed sessions and task agents, for both
 * directions and pinned ordinary conversations).
 */
export function directionActivityTimeMs(
  entry: SidebarDirectionEntry,
  directionTree: DirectionTree | null | undefined,
  sessionActivityMs: ReadonlyMap<string, number>,
): number {
  let latest = entry.conversation ? timeMs(entry.conversation.updated_at) : 0;
  const consider = (ms: number) => {
    if (ms > latest) latest = ms;
  };
  if (entry.external?.machine_id && entry.external?.session_id) {
    consider(sessionActivityMs.get(sessionRefKey(entry.external.machine_id, entry.external.session_id)) ?? 0);
  }
  const node =
    directionTree?.directions.find((d) => d.id === entry.id && !d.secretary) ??
    directionTree?.conversations?.find((d) => d.id === entry.id && !d.secretary);
  if (node) {
    for (const filed of node.sessions ?? []) {
      if (filed.at) consider(timeMs(filed.at));
      consider(sessionActivityMs.get(sessionRefKey(filed.machine_id, filed.session_id)) ?? 0);
    }
    for (const task of node.tasks ?? []) {
      for (const agent of taskAgents(task)) {
        consider(sessionActivityMs.get(sessionRefKey(agent.machine_id, agent.session_id)) ?? 0);
      }
    }
  }
  return latest;
}

/**
 * Orders sidebar Directions according to the user's local preference:
 * - `"manual"` (default): preserves `assistant.leaders` manual order untouched.
 * - `"recent"`: sorts by latest activity across the Direction session and its active subtree,
 *   using the shared stabilized time-bucket / refresh-cadence primitive when enabled, or exact-timestamp
 *   sorting layered with hover/focus hold when stabilization is off.
 */
export function useOrderedSidebarDirections(
  directions: readonly SidebarDirectionEntry[],
  directionTree: DirectionTree | null | undefined,
  agentSessions: readonly Session[],
  frozen: boolean,
): readonly SidebarDirectionEntry[] {
  const orderMode = useDirectionsOrder();
  const timeSort = useSidebarTimeSort();
  const recentMode = orderMode === "recent";
  const timeSortActive = timeSort !== "off";

  const liveActivity = useMemo(() => {
    if (!recentMode) return new Map<string, number>();
    const sessionIndex = indexSessionActivityMs(agentSessions);
    const map = new Map<string, number>();
    for (const entry of directions) {
      map.set(entry.id, directionActivityTimeMs(entry, directionTree, sessionIndex));
    }
    return map;
  }, [recentMode, directions, directionTree, agentSessions]);

  const stabilized = useStabilizedTimeOrder(
    directions,
    (entry) => entry.id,
    (entry) => liveActivity.get(entry.id) ?? 0,
    {
      mode: recentMode ? timeSort : "off",
      frozen,
    },
  );

  // When Directions are sorted by recent activity with stabilized bucketing OFF, still honor hover/focus hold.
  const heldExactRef = useRef<Map<string, number>>(new Map());
  if (!recentMode || timeSortActive) {
    if (heldExactRef.current.size > 0) heldExactRef.current = new Map();
  } else if (!frozen || heldExactRef.current.size === 0) {
    heldExactRef.current = liveActivity;
  }
  const exactActivity = heldExactRef.current;

  return useMemo(() => {
    if (!recentMode) return directions;
    if (timeSortActive) return stabilized;
    return directions
      .map((entry, idx) => ({ entry, ms: exactActivity.get(entry.id) ?? liveActivity.get(entry.id) ?? 0, idx }))
      .sort((a, b) => (b.ms - a.ms) || (a.idx - b.idx))
      .map(({ entry }) => entry);
  }, [recentMode, timeSortActive, directions, stabilized, exactActivity, liveActivity]);
}

// Sync across browser tabs (including storage.clear(), where e.key === null) and lazy local saves.
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key.startsWith(PINNED_ORDER_PREFIX)) notifyPinOrder();
  });
  window.addEventListener(PINNED_ORDER_EVENT, notifyPinOrder);
}
