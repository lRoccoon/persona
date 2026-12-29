// Local display preferences for the Web sidebar (#27527, #44362):
// 1. Per-row metadata visibility on Persona chats & pinned direction rows (todo tag, direction badge,
//    machine badge, fork/origin icon, timestamp, and secondary status/count hints). Machine badge starts hidden.
// 2. Per-entry visibility for primary navigation and More pages (all built-in and extension sidebar pages start hidden
//    by default until explicitly enabled), chosen in Settings › Appearance
//    (views/settings-v2/AppearancePagesCard.tsx). Settings stays reachable through AssistantSwitcherMenu, ⌘,/⌘K, and the
//    mobile tab bar even when the sidebar Settings row is hidden. Hiding only removes the sidebar/More entry while
//    keeping direct routes and ⌘K quick search reachable.
//
// Stored in localStorage in this browser only, synchronized across tabs via the `storage` event, and removed when at
// default (matching lib/sidebar-icons.ts and lib/sidebar-recent.ts).
import { useSyncExternalStore } from "react";
import { useStore } from "./store";
import { usePublicUIPlacementsReadOnly } from "./ui-placements-client";

export const ROW_DISPLAY_KEY = "persona.sidebar-row-display";
export const HIDDEN_NAV_PAGES_KEY = "persona.sidebar-hidden-pages";
export const ENABLED_NAV_PAGES_KEY = "persona.sidebar-enabled-pages";

export type SidebarRowDisplayKey = keyof SidebarRowDisplayPrefs;

export type SidebarRowDisplayPrefs = {
  todoTag: boolean;
  /** Direction indicator icon (`data-direction-indicator`), hidden by default (#44011, #44826). */
  directionBadge: boolean;
  /** Execution-machine / host name capsule (`data-execution-machine`), hidden by default on Web (#40229). */
  machineBadge: boolean;
  /** Fork / branch origin icon (`OriginMark`, including spawned fork icon and origin marks). */
  originMark: boolean;
  /** Trailing relative timestamp (`<When>`). */
  timestamp: boolean;
  /** Secondary resting status / count hints (`directionHint`, resting secondary badges). */
  secondaryHints: boolean;
};

export const DEFAULT_ROW_DISPLAY: SidebarRowDisplayPrefs = Object.freeze({
  todoTag: true,
  directionBadge: false,
  machineBadge: false,
  originMark: false,
  timestamp: true,
  secondaryHints: true,
});

const ROW_KEYS = Object.keys(DEFAULT_ROW_DISPLAY) as SidebarRowDisplayKey[];

/** Nothing held back by this browser: what a surface passes when the hub alone decides. */
export const UNMASKED_ROW_DISPLAY: SidebarRowDisplayPrefs = Object.freeze({
  todoTag: true, directionBadge: true, machineBadge: true, originMark: true, timestamp: true, secondaryHints: true,
});

/** How many details that show by default this browser hides. */
export const maskedRowDetailCount = (prefs: SidebarRowDisplayPrefs): number =>
  ROW_KEYS.filter((key) => DEFAULT_ROW_DISPLAY[key] && !prefs[key]).length;

/** Navigation keys locked in the sidebar / More list. Empty since #44362: Settings stays reachable via AssistantSwitcherMenu, ⌘,/⌘K, and PhoneTabBar. */
export const PROTECTED_NAV_PAGES: ReadonlySet<string> = new Set([]);

export const isProtectedNavPage = (k: string): boolean => PROTECTED_NAV_PAGES.has(k);

export const isDefaultRowDisplay = (prefs: SidebarRowDisplayPrefs): boolean =>
  ROW_KEYS.every((key) => prefs[key] === DEFAULT_ROW_DISPLAY[key]);

export function parseRowDisplay(raw: string | null): SidebarRowDisplayPrefs {
  if (!raw) return DEFAULT_ROW_DISPLAY;
  try {
    const o = JSON.parse(raw) as Record<string, unknown> | null;
    if (!o || typeof o !== "object") return DEFAULT_ROW_DISPLAY;
    const next = { ...DEFAULT_ROW_DISPLAY };
    for (const key of ROW_KEYS) next[key] = typeof o[key] === "boolean" ? o[key] : DEFAULT_ROW_DISPLAY[key];
    return isDefaultRowDisplay(next) ? DEFAULT_ROW_DISPLAY : next;
  } catch {
    return DEFAULT_ROW_DISPLAY;
  }
}

export function serializeRowDisplay(p: SidebarRowDisplayPrefs): string | null {
  if (isDefaultRowDisplay(p)) return null;
  const out: Partial<SidebarRowDisplayPrefs> = {};
  for (const k of ROW_KEYS) {
    if (p[k] !== DEFAULT_ROW_DISPLAY[k]) out[k] = p[k];
  }
  return JSON.stringify(out);
}

const EMPTY_HIDDEN: ReadonlySet<string> = new Set();

export function parseHiddenNavPages(raw: string | null): ReadonlySet<string> {
  if (!raw) return EMPTY_HIDDEN;
  try {
    const list = JSON.parse(raw) as unknown;
    if (!Array.isArray(list)) return EMPTY_HIDDEN;
    const cleaned = list.filter((x): x is string => typeof x === "string" && x.length > 0 && !PROTECTED_NAV_PAGES.has(x));
    return cleaned.length > 0 ? new Set(cleaned) : EMPTY_HIDDEN;
  } catch {
    return EMPTY_HIDDEN;
  }
}

export function serializeHiddenNavPages(set: ReadonlySet<string>): string | null {
  const cleaned = [...set].filter((k) => k.length > 0 && !PROTECTED_NAV_PAGES.has(k)).sort();
  return cleaned.length > 0 ? JSON.stringify(cleaned) : null;
}

// ── row display store ────────────────────────────────────

const rowListeners = new Set<() => void>();
let rowCached: { raw: string | null; prefs: SidebarRowDisplayPrefs } = { raw: null, prefs: DEFAULT_ROW_DISPLAY };
let rowVolatile: SidebarRowDisplayPrefs | null = null;

const notifyRow = () => rowListeners.forEach((l) => l());
const subscribeRow = (l: () => void) => {
  rowListeners.add(l);
  return () => void rowListeners.delete(l);
};

export function getSidebarRowDisplay(): SidebarRowDisplayPrefs {
  if (rowVolatile) return rowVolatile;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(ROW_DISPLAY_KEY);
  } catch {
    // storage blocked: defaults
  }
  if (raw !== rowCached.raw) rowCached = { raw, prefs: parseRowDisplay(raw) };
  return rowCached.prefs;
}

function saveRowDisplay(next: SidebarRowDisplayPrefs) {
  const normalized = isDefaultRowDisplay(next) ? DEFAULT_ROW_DISPLAY : { ...next };
  const raw = serializeRowDisplay(normalized);
  try {
    if (raw !== null) localStorage.setItem(ROW_DISPLAY_KEY, raw);
    else localStorage.removeItem(ROW_DISPLAY_KEY);
    rowVolatile = null;
  } catch {
    rowVolatile = normalized;
  }
  rowCached = { raw, prefs: normalized };
  notifyRow();
}

export function setSidebarRowDisplayOption(key: SidebarRowDisplayKey, visible: boolean) {
  const cur = getSidebarRowDisplay();
  const next = cur[key] === visible ? cur : { ...cur, [key]: visible };
  if (cur[key] === visible && rowCached.raw === serializeRowDisplay(next)) return;
  saveRowDisplay(next);
}

export function toggleSidebarRowDisplayOption(key: SidebarRowDisplayKey) {
  const cur = getSidebarRowDisplay();
  saveRowDisplay({ ...cur, [key]: !cur[key] });
}

export function restoreSidebarRowDisplay(prefs: SidebarRowDisplayPrefs) {
  saveRowDisplay(prefs);
}

export function resetSidebarRowDisplay(): SidebarRowDisplayPrefs {
  const before = getSidebarRowDisplay();
  saveRowDisplay(DEFAULT_ROW_DISPLAY);
  return before;
}

export function useSidebarRowDisplay(projected = DEFAULT_ROW_DISPLAY): SidebarRowDisplayPrefs {
  const local = useSyncExternalStore(subscribeRow, getSidebarRowDisplay, () => DEFAULT_ROW_DISPLAY);
  return usePublicUIPlacementsReadOnly() ? local : projected;
}

// ── hidden navigation pages store ────────────────────────

const navListeners = new Set<() => void>();
let navCached: { raw: string | null; hidden: ReadonlySet<string> } = { raw: null, hidden: EMPTY_HIDDEN };
let navVolatile: ReadonlySet<string> | null = null;

const notifyNav = () => navListeners.forEach((l) => l());
const subscribeNav = (l: () => void) => {
  navListeners.add(l);
  return () => void navListeners.delete(l);
};

export function getHiddenNavPages(): ReadonlySet<string> {
  if (navVolatile) return navVolatile;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(HIDDEN_NAV_PAGES_KEY);
  } catch {
    // storage blocked: none hidden
  }
  if (raw !== navCached.raw) navCached = { raw, hidden: parseHiddenNavPages(raw) };
  return navCached.hidden;
}

function saveHiddenNavPages(keys: Iterable<string>) {
  const nextSet = new Set<string>();
  for (const k of keys) {
    if (k && !PROTECTED_NAV_PAGES.has(k)) nextSet.add(k);
  }
  const normalized = nextSet.size > 0 ? nextSet : EMPTY_HIDDEN;
  const raw = serializeHiddenNavPages(normalized);
  try {
    if (raw !== null) localStorage.setItem(HIDDEN_NAV_PAGES_KEY, raw);
    else localStorage.removeItem(HIDDEN_NAV_PAGES_KEY);
    navVolatile = null;
  } catch {
    navVolatile = normalized;
  }
  navCached = { raw, hidden: normalized };
  notifyNav();
}

export function isNavPageHidden(key: string): boolean {
  return !PROTECTED_NAV_PAGES.has(key) && getHiddenNavPages().has(key);
}

export function setNavPageHidden(key: string, hidden: boolean) {
  if (!key || PROTECTED_NAV_PAGES.has(key)) return;
  const cur = getHiddenNavPages();
  const clearLegacyHealth = key === "p:health/home" && cur.has("health");
  if (cur.has(key) === hidden && !clearLegacyHealth) return;
  const next = new Set(cur);
  if (hidden) next.add(key);
  else next.delete(key);
  if (clearLegacyHealth) next.delete("health");
  saveHiddenNavPages(next);
}

export function toggleNavPageHidden(key: string, currentlyHidden?: boolean) {
  if (!key || PROTECTED_NAV_PAGES.has(key)) return;
  const cur = getHiddenNavPages();
  const isHidden = currentlyHidden ?? (cur.has(key) || (key === "p:health/home" && cur.has("health")));
  setNavPageHidden(key, !isHidden);
}

export function restoreHiddenNavPages(keys: readonly string[], enabledKeys?: readonly string[]) {
  saveHiddenNavPages(keys);
  if (enabledKeys !== undefined) saveLocalEnabledNavPages(enabledKeys);
}

export function resetHiddenNavPages(): string[] {
  const before = [...getHiddenNavPages()];
  saveHiddenNavPages(EMPTY_HIDDEN);
  return before;
}

export const hasSidebarVisibility = (features: readonly string[]) => features.includes("navigation_sidebar_visibility_v1");
export const hasSidebarVisibilityV2 = (features: readonly string[]) => features.includes("navigation_sidebar_visibility_v2");
export const useSyncedSidebarVisibility = () => useStore((state) => state.conn === "online" && hasSidebarVisibility(state.features));
export const useSyncedSidebarVisibilityV2 = () => useStore((state) => state.conn === "online" && hasSidebarVisibilityV2(state.features));
/** True once the current Hub hello has negotiated v2 visibility, including while reconnecting/offline so cached shared opt-ins stay rendered. */
export const useNegotiatedSidebarVisibilityV2 = () => useStore((state) => hasSidebarVisibilityV2(state.features));

export function useHiddenNavPages(): ReadonlySet<string> {
  const local = useSyncExternalStore(subscribeNav, getHiddenNavPages, () => EMPTY_HIDDEN);
  return useSyncedSidebarVisibility() ? EMPTY_HIDDEN : local;
}

// ── local opt-in built-in navigation pages store (fallback when Hub lacks navigation_sidebar_visibility_v2) ──

const enabledNavListeners = new Set<() => void>();
let enabledNavCached: { raw: string | null; enabled: ReadonlySet<string> } = { raw: null, enabled: EMPTY_HIDDEN };
let enabledNavVolatile: ReadonlySet<string> | null = null;

const notifyEnabledNav = () => enabledNavListeners.forEach((l) => l());
const subscribeEnabledNav = (l: () => void) => {
  enabledNavListeners.add(l);
  return () => void enabledNavListeners.delete(l);
};

export function parseEnabledNavPages(raw: string | null): ReadonlySet<string> {
  if (!raw) return EMPTY_HIDDEN;
  try {
    const list = JSON.parse(raw) as unknown;
    if (!Array.isArray(list)) return EMPTY_HIDDEN;
    const cleaned = list.filter((x): x is string => typeof x === "string" && x.length > 0);
    return cleaned.length > 0 ? new Set(cleaned) : EMPTY_HIDDEN;
  } catch {
    return EMPTY_HIDDEN;
  }
}

export function serializeEnabledNavPages(set: ReadonlySet<string>): string | null {
  const cleaned = [...set].filter((k) => k.length > 0).sort();
  return cleaned.length > 0 ? JSON.stringify(cleaned) : null;
}

export function getLocalEnabledNavPages(): ReadonlySet<string> {
  if (enabledNavVolatile) return enabledNavVolatile;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(ENABLED_NAV_PAGES_KEY);
  } catch {
    // storage blocked: none enabled
  }
  if (raw !== enabledNavCached.raw) enabledNavCached = { raw, enabled: parseEnabledNavPages(raw) };
  return enabledNavCached.enabled;
}

function saveLocalEnabledNavPages(keys: Iterable<string>) {
  const nextSet = new Set<string>();
  for (const k of keys) {
    if (k) nextSet.add(k);
  }
  const normalized = nextSet.size > 0 ? nextSet : EMPTY_HIDDEN;
  const raw = serializeEnabledNavPages(normalized);
  try {
    if (raw !== null) localStorage.setItem(ENABLED_NAV_PAGES_KEY, raw);
    else localStorage.removeItem(ENABLED_NAV_PAGES_KEY);
    enabledNavVolatile = null;
  } catch {
    enabledNavVolatile = normalized;
  }
  enabledNavCached = { raw, enabled: normalized };
  notifyEnabledNav();
}

export function setLocalEnabledNavPage(key: string, enabled: boolean) {
  if (!key) return;
  const cur = getLocalEnabledNavPages();
  const clearLegacyHealth = key === "p:health/home" && !enabled && cur.has("health");
  if (cur.has(key) === enabled && !clearLegacyHealth) return;
  const next = new Set(cur);
  if (enabled) next.add(key);
  else {
    next.delete(key);
    if (clearLegacyHealth) next.delete("health");
  }
  saveLocalEnabledNavPages(next);
}

export function restoreLocalEnabledNavPages(keys: readonly string[]) {
  saveLocalEnabledNavPages(keys);
}

export function resetLocalEnabledNavPages(): string[] {
  const before = [...getLocalEnabledNavPages()];
  saveLocalEnabledNavPages(EMPTY_HIDDEN);
  return before;
}

export function useLocalEnabledNavPages(): ReadonlySet<string> {
  const local = useSyncExternalStore(subscribeEnabledNav, getLocalEnabledNavPages, () => EMPTY_HIDDEN);
  return useNegotiatedSidebarVisibilityV2() ? EMPTY_HIDDEN : local;
}

// Sync across browser tabs (including storage.clear(), where e.key === null).
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === ROW_DISPLAY_KEY) {
      rowVolatile = null;
      rowCached = { raw: null, prefs: DEFAULT_ROW_DISPLAY };
      notifyRow();
    }
    if (e.key === null || e.key === HIDDEN_NAV_PAGES_KEY) {
      navVolatile = null;
      navCached = { raw: null, hidden: EMPTY_HIDDEN };
      notifyNav();
    }
    if (e.key === null || e.key === ENABLED_NAV_PAGES_KEY) {
      enabledNavVolatile = null;
      enabledNavCached = { raw: null, enabled: EMPTY_HIDDEN };
      notifyEnabledNav();
    }
  });
}
