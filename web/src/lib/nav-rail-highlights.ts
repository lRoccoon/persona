// Pure highlight tier rules, visual geometry, >120 adaptive compression, category filtering,
// and local optimistic overlays for the experimental chat timeline highlights (#18813, #18867).
import { NAV_RAIL_METRICS as M } from "../ui/nav-rail-metrics";
import { lineItemIds } from "./chat-search";
import { positionalStar } from "./starred-rows";
import type { ChatLine } from "./turns";
import type { Interaction, Item } from "./types";
import type { NavRailTick } from "./nav-rail";

export const HIGHLIGHT_MARKS = [
  "needs_you",
  "starred",
  "decision",
  "conclusion",
] as const;

export type HighlightMark = (typeof HIGHLIGHT_MARKS)[number];

export const HIGHLIGHT_ORIGINS = [
  "supervision",
  "scheduled",
  "relay",
  "extension",
  "system",
] as const;

export type HighlightOrigin = (typeof HIGHLIGHT_ORIGINS)[number];

export type HighlightFilter =
  | "all"
  | "important"
  | "needs_you"
  | "starred"
  | "decision"
  | "conclusion";

export type HighlightShape = "diamond" | "star" | "diamond-open" | "square";
export type HighlightTone = "orange" | "attention" | "accent" | "green";

export interface HighlightTierSpec {
  width: number;
  height: number;
  opacity: number;
  shape: HighlightShape;
  tone: HighlightTone;
}

/** Static visual dimensions and semantic tones for the importance-based timeline highlights (#18813). */
export const HIGHLIGHT_TIER_STYLE: Record<HighlightMark, HighlightTierSpec> = {
  needs_you: { width: 16, height: 2.5, opacity: 1, shape: "diamond", tone: "orange" },
  starred: { width: 14, height: 2, opacity: 1, shape: "star", tone: "attention" },
  decision: { width: 14, height: 2, opacity: 1, shape: "diamond-open", tone: "accent" },
  conclusion: { width: 12, height: 1.5, opacity: 1, shape: "square", tone: "green" },
};

export const NAV_RAIL_COMPRESS_THRESHOLD = 120;
export const NAV_RAIL_RECENT_KEEP = 8;

const MARK_RANK = new Map<string, number>(HIGHLIGHT_MARKS.map((m, i) => [m, i]));
const ORIGIN_SET = new Set<string>(HIGHLIGHT_ORIGINS);

/** Return known highlight marks deduplicated and sorted in canonical priority order.
 * Legacy Phase 1 marks (error, interrupted, delivered) and unknown future marks are ignored safely. */
export function normalizeHighlightMarks(marks?: readonly string[]): HighlightMark[] {
  if (!marks || marks.length === 0) return [];
  const seen = new Set<HighlightMark>();
  for (const raw of marks) {
    if (MARK_RANK.has(raw)) seen.add(raw as HighlightMark);
  }
  if (seen.size <= 1) return [...seen];
  return [...seen].sort((a, b) => (MARK_RANK.get(a) ?? 99) - (MARK_RANK.get(b) ?? 99));
}

export function primaryHighlightMark(marks?: readonly string[]): HighlightMark | null {
  let best: HighlightMark | null = null;
  let bestRank = Infinity;
  if (!marks) return null;
  for (const raw of marks) {
    const rank = MARK_RANK.get(raw);
    if (rank !== undefined && rank < bestRank) {
      bestRank = rank;
      best = raw as HighlightMark;
    }
  }
  return best;
}

/** P0 (`needs_you`) primary marks keep a 3px amber right-edge dot when the turn is also starred. */
export function hasHighlightStarOverlay(marks?: readonly string[]): boolean {
  const primary = primaryHighlightMark(marks);
  if (primary !== "needs_you") return false;
  return Boolean(marks?.includes("starred"));
}

export function isImportantTick(tick: Pick<NavRailTick, "marks">): boolean {
  return primaryHighlightMark(tick.marks) !== null;
}

export function normalizeHighlightOrigin(origin?: string): HighlightOrigin | null {
  if (!origin) return null;
  if (origin === "scheduled_task") return "scheduled";
  if (origin === "conversation") return "relay";
  return ORIGIN_SET.has(origin) ? (origin as HighlightOrigin) : null;
}

export function tickMatchesFilter(tick: Pick<NavRailTick, "marks">, filter: HighlightFilter): boolean {
  if (filter === "all") return true;
  const marks = normalizeHighlightMarks(tick.marks);
  if (filter === "important") return marks.length > 0;
  return marks.includes(filter);
}

export interface HighlightCategoryCounts {
  all: number;
  important: number;
  needs_you: number;
  starred: number;
  decision: number;
  conclusion: number;
}

/** Single-pass category counts computed directly from the active UserInputIndex ticks. */
export function countHighlightCategories(ticks: readonly Pick<NavRailTick, "marks">[]): HighlightCategoryCounts {
  const counts: HighlightCategoryCounts = {
    all: ticks.length,
    important: 0,
    needs_you: 0,
    starred: 0,
    decision: 0,
    conclusion: 0,
  };
  for (const tick of ticks) {
    const marks = normalizeHighlightMarks(tick.marks);
    if (marks.length === 0) continue;
    counts.important++;
    if (marks.includes("needs_you")) counts.needs_you++;
    if (marks.includes("starred")) counts.starred++;
    if (marks.includes("decision")) counts.decision++;
    if (marks.includes("conclusion")) counts.conclusion++;
  }
  return counts;
}

export function mergeTickMarks(base?: readonly string[], add?: readonly HighlightMark[], remove?: readonly HighlightMark[]): HighlightMark[] | undefined {
  const set = new Set<HighlightMark>(normalizeHighlightMarks(base));
  if (add) for (const m of add) set.add(m);
  if (remove) for (const m of remove) set.delete(m);
  if (set.size === 0) return undefined;
  return [...set].sort((a, b) => (MARK_RANK.get(a) ?? 99) - (MARK_RANK.get(b) ?? 99));
}

export interface HighlightTickGeometry {
  state: "idle" | "hover" | "current" | "current-hover";
  primary: HighlightMark | null;
  width: number;
  height: number;
  opacity: number;
  dashed: boolean;
  starOverlay: boolean;
  showActiveBar: boolean;
}

/** Visual bar geometry when timeline_highlights is enabled: preserves semantic color/shape on current & hover. */
export function navRailHighlightGeometry(
  index: number,
  count: number,
  current: number | null,
  preview: number | null,
  tick: Pick<NavRailTick, "marks" | "origin">,
  follows?: boolean,
): HighlightTickGeometry {
  const primary = primaryHighlightMark(tick.marks);
  const spec = primary ? HIGHLIGHT_TIER_STYLE[primary] : null;
  const dashed = Boolean(tick.origin && spec);
  const baseWidth = spec
    ? (dashed ? Math.max(6, spec.width - 3) : spec.width)
    : (follows ? 4 : M.tickWidth);
  const baseHeight = spec ? spec.height : M.tickHeight;
  const baseOpacity = spec ? spec.opacity : (follows ? 0.38 : M.tailOpacity);
  const isCurrent = index === current;
  const isPreview = index === preview;
  const starOverlay = hasHighlightStarOverlay(tick.marks);

  if (preview === null) {
    if (isCurrent) {
      return {
        state: "current",
        primary,
        width: spec ? (dashed ? 15 : 18) : (follows ? 12 : M.currentWidth),
        height: spec ? Math.max(2.5, spec.height) : M.currentHeight,
        opacity: 1,
        dashed,
        starOverlay,
        showActiveBar: true,
      };
    }
    return {
      state: "idle",
      primary,
      width: baseWidth,
      height: baseHeight,
      opacity: baseOpacity,
      dashed,
      starOverlay,
      showActiveBar: false,
    };
  }

  const sigma = Math.min(M.spread, Math.max(M.minSpread, (count - 1) / 2));
  const distance = index - preview;
  const bell = Math.exp(-(distance * distance) / (2 * sigma * sigma));
  const targetPeak = isCurrent && isPreview
    ? M.currentHoverWidth
    : Math.max(M.hoverWidth, baseWidth + 6);
  const idleOrCurrentWidth = isCurrent ? (spec ? (dashed ? 15 : 18) : M.currentWidth) : baseWidth;
  const width = idleOrCurrentWidth + (targetPeak - idleOrCurrentWidth) * bell;
  const height = isCurrent
    ? (isPreview ? M.currentHoverHeight : Math.max(2.5, baseHeight))
    : isPreview
      ? Math.max(M.hoverHeight, baseHeight)
      : baseHeight;
  const opacity = isCurrent || isPreview
    ? 1
    : Math.min(1, baseOpacity + M.shoulderOpacity * bell);

  return {
    state: isCurrent ? (isPreview ? "current-hover" : "current") : isPreview ? "hover" : "idle",
    primary,
    width,
    height,
    opacity,
    dashed,
    starOverlay,
    showActiveBar: isCurrent,
  };
}

export type NavRailSlot =
  | { kind: "tick"; id: string; tick: NavRailTick; tickIndex: number }
  | {
    kind: "bucket";
    id: string;
    startIndex: number;
    endIndex: number;
    startOrdinal: number;
    endOrdinal: number;
    count: number;
    midIndex: number;
    midTick: NavRailTick;
  };

export interface NavRailSlotResult {
  slots: NavRailSlot[];
  compressed: boolean;
  compressible: boolean;
}

/** Two-tier LOD slot planner for >120 turns (Section 3.4): never crowds out P0–P4, active, or latest turns. */
export function buildNavRailSlots(
  ticks: readonly NavRailTick[],
  viewportHeight: number,
  activeId: string | null,
  expandedBuckets?: ReadonlySet<string>,
  forceAll = false,
): NavRailSlotResult {
  const n = ticks.length;
  const compressible = n > NAV_RAIL_COMPRESS_THRESHOLD && viewportHeight > 0 && n * M.minTickPitch > viewportHeight;
  if (!compressible || forceAll) {
    return {
      slots: ticks.map((tick, tickIndex) => ({ kind: "tick", id: tick.id, tick, tickIndex })),
      compressed: false,
      compressible,
    };
  }

  const kept = new Uint8Array(n);
  let keptCount = 0;
  const keep = (i: number) => {
    if (i >= 0 && i < n && !kept[i]) {
      kept[i] = 1;
      keptCount++;
    }
  };
  for (let i = 0; i < n; i++) {
    if (isImportantTick(ticks[i]) || Boolean(ticks[i].pin) || ticks[i].id === activeId) keep(i);
  }
  for (let i = Math.max(0, n - NAV_RAIL_RECENT_KEEP); i < n; i++) keep(i);

  // Collect contiguous runs of ordinary (unkept) ticks.
  interface Run { start: number; end: number; len: number; key: string }
  const runs: Run[] = [];
  let totalOrdinary = 0;
  let i = 0;
  while (i < n) {
    if (kept[i]) { i++; continue; }
    const start = i;
    while (i < n && !kept[i]) i++;
    const end = i - 1;
    const key = `bucket:${ticks[start].seq ?? start}-${ticks[end].seq ?? end}`;
    if (expandedBuckets?.has(key)) {
      for (let j = start; j <= end; j++) keep(j);
      continue;
    }
    const len = end - start + 1;
    runs.push({ start, end, len, key });
    totalOrdinary += len;
  }

  const S = Math.max(1, Math.floor(viewportHeight / M.minTickPitch));
  const budget = Math.max(0, S - keptCount);

  // Determine how many slots each ordinary run receives.
  const runAlloc = new Map<number, number>();
  if (runs.length > 0) {
    if (budget <= runs.length) {
      // K >= S or tight budget: collapse each non-empty ordinary stretch into a single bucket dot.
      for (const run of runs) runAlloc.set(run.start, 1);
    } else {
      let assigned = 0;
      const allocs = runs.map((run) => {
        const share = Math.min(run.len, Math.max(1, Math.floor((budget * run.len) / totalOrdinary)));
        assigned += share;
        return share;
      });
      // Distribute any leftover slots to the largest still-compressed runs.
      let spare = budget - assigned;
      if (spare > 0) {
        const order = runs.map((run, idx) => ({ idx, rem: run.len - allocs[idx] })).filter((r) => r.rem > 0);
        order.sort((a, b) => b.rem - a.rem);
        for (let k = 0; k < order.length && spare > 0; k++) {
          const take = Math.min(order[k].rem, spare);
          allocs[order[k].idx] += take;
          spare -= take;
        }
      }
      for (let idx = 0; idx < runs.length; idx++) runAlloc.set(runs[idx].start, allocs[idx]);
    }
  }

  const slots: NavRailSlot[] = [];
  let idx = 0;
  while (idx < n) {
    if (kept[idx]) {
      slots.push({ kind: "tick", id: ticks[idx].id, tick: ticks[idx], tickIndex: idx });
      idx++;
      continue;
    }
    const runStart = idx;
    while (idx < n && !kept[idx]) idx++;
    const runEnd = idx - 1;
    const runLen = runEnd - runStart + 1;
    const alloc = runAlloc.get(runStart) ?? 1;
    if (alloc >= runLen) {
      for (let j = runStart; j <= runEnd; j++) {
        slots.push({ kind: "tick", id: ticks[j].id, tick: ticks[j], tickIndex: j });
      }
      continue;
    }
    const runKey = `bucket:${ticks[runStart].seq ?? runStart}-${ticks[runEnd].seq ?? runEnd}`;
    for (let b = 0; b < alloc; b++) {
      const bStart = runStart + Math.floor((b * runLen) / alloc);
      const bEnd = runStart + Math.floor(((b + 1) * runLen) / alloc) - 1;
      const midIndex = Math.floor((bStart + bEnd) / 2);
      const startOrd = ticks[bStart].ordinal ?? bStart + 1;
      const endOrd = ticks[bEnd].ordinal ?? bEnd + 1;
      slots.push({
        kind: "bucket",
        id: alloc === 1 ? runKey : `${runKey}:${b}`,
        startIndex: bStart,
        endIndex: bEnd,
        startOrdinal: startOrd,
        endOrdinal: endOrd,
        count: bEnd - bStart + 1,
        midIndex,
        midTick: ticks[midIndex],
      });
    }
  }

  return { slots, compressed: slots.length < n, compressible };
}

export interface SlotOverflowInfo {
  aboveCount: number;
  belowCount: number;
  nearestAboveId: string | null;
  nearestBelowId: string | null;
}

/** Count off-screen important ticks above and below the mounted window for quick overflow jump pills. */
export function computeSlotOverflow(slots: readonly NavRailSlot[], visibleStart: number, visibleEnd: number): SlotOverflowInfo {
  let aboveCount = 0;
  let nearestAboveId: string | null = null;
  for (let i = 0; i < Math.min(visibleStart, slots.length); i++) {
    const slot = slots[i];
    if (slot.kind === "tick" && isImportantTick(slot.tick)) {
      aboveCount++;
      nearestAboveId = slot.tick.id; // closest to top of viewport
    }
  }
  let belowCount = 0;
  let nearestBelowId: string | null = null;
  for (let i = Math.max(0, visibleEnd); i < slots.length; i++) {
    const slot = slots[i];
    if (slot.kind === "tick" && isImportantTick(slot.tick)) {
      if (nearestBelowId === null) nearestBelowId = slot.tick.id; // closest to bottom of viewport
      belowCount++;
    }
  }
  return { aboveCount, belowCount, nearestAboveId, nearestBelowId };
}

/** Find the previous or next important tick relative to `fromIndex` (clamping cleanly without wrapping unexpectedly). */
export function findAdjacentImportant(
  ticks: readonly NavRailTick[],
  fromIndex: number,
  direction: -1 | 1,
  filter: HighlightFilter = "important",
): { tick: NavRailTick; index: number } | null {
  const effective: HighlightFilter = filter === "all" ? "important" : filter;
  if (ticks.length === 0) return null;
  const start = fromIndex < 0
    ? (direction > 0 ? 0 : ticks.length - 1)
    : fromIndex + direction;
  for (let i = start; i >= 0 && i < ticks.length; i += direction) {
    if (tickMatchesFilter(ticks[i], effective)) {
      return { tick: ticks[i], index: i };
    }
  }
  return null;
}

const LIVE_NEEDS_YOU_KINDS = new Set(["question", "plan", "permission", "screen", "elicitation"]);

/** Extract the underlying item ID from a `seg:<itemId>` nav-rail tick ID. */
export function tickItemId(tick: Pick<NavRailTick, "id">): string {
  return tick.id.startsWith("seg:") ? tick.id.slice(4) : tick.id;
}

function findTurnIndexBySeq(ticks: readonly NavRailTick[], seq: number): number {
  if (!Number.isSafeInteger(seq) || seq <= 0 || ticks.length === 0) return -1;
  let best = -1;
  for (let i = 0; i < ticks.length; i++) {
    const s = ticks[i].seq;
    if (s === undefined || s <= 0) continue;
    if (s <= seq) best = i;
    else break;
  }
  return best;
}

/**
 * Overlay local client starred rows (including optimistic adds/removes on loaded and unloaded turns, covering cold
 * non-persisted Agent sessions via additive star.seq) and live non-folded pending interactions onto the tick list
 * for immediate local-first feedback.
 */
export function overlayLocalHighlights(
  ticks: readonly NavRailTick[],
  lines: readonly ChatLine[],
  items: readonly Item[],
  mid: string,
  sid: string,
  starredRows: ReadonlyMap<string, { id?: string; pending?: "add" | "remove"; seq?: number }>,
  interactions: readonly Interaction[],
): NavRailTick[] {
  if (ticks.length === 0) return ticks as NavRailTick[];

  // 1. Parse session-local starred item IDs, fingerprints, and optional sequence numbers.
  interface LocalStarEntry { itemId: string; proof: string; seq?: number }
  const starredAdded = new Map<string, LocalStarEntry>(); // item_id -> entry
  const starredRemoved = new Map<string, LocalStarEntry>();
  for (const [rawKey, mark] of starredRows) {
    let parsed: unknown;
    try { parsed = JSON.parse(rawKey); } catch { continue; }
    if (!Array.isArray(parsed) || parsed.length < 5) continue;
    const [m, s, itemId, , proof] = parsed as [string, string, string, string, string];
    if (m !== mid || s !== sid || !itemId) continue;
    const entry: LocalStarEntry = {
      itemId,
      proof: typeof proof === "string" ? proof : "",
      seq: typeof mark.seq === "number" && Number.isSafeInteger(mark.seq) && mark.seq > 0 ? mark.seq : undefined,
    };
    if (mark.pending === "remove") {
      starredRemoved.set(itemId, entry);
    } else if (mark.id || mark.pending === "add") {
      starredAdded.set(itemId, entry);
    }
  }

  // 2. Active owner-facing (non-folded, non-delegating, non-mirrored) pending interactions for this exact session.
  const activeIx = interactions.filter(
    (ix) => ix.machine_id === mid && ix.session_id === sid && !ix.folded_under && !ix.folded_side && !ix.delegating && !ix.mirror_of && LIVE_NEEDS_YOU_KINDS.has(ix.kind),
  );
  const activeToolUseIds = new Set(activeIx.map((ix) => ix.tool_use_id).filter((id): id is string => Boolean(id)));

  if (starredAdded.size === 0 && starredRemoved.size === 0 && activeIx.length === 0) {
    return ticks as NavRailTick[];
  }

  // Build item metadata lookup for fingerprint verification and tool_use_id -> item_id mapping.
  const itemFingerprint = new Map<string, string>();
  const toolUseItemIds = new Set<string>();
  for (const it of items) {
    if (it.source_fingerprint) itemFingerprint.set(it.id, it.source_fingerprint);
    if (it.tool_use_id && activeToolUseIds.has(it.tool_use_id)) toolUseItemIds.add(it.id);
  }

  const fingerprintMatches = (entry: LocalStarEntry): boolean => {
    if (!positionalStar(entry.itemId)) return true;
    const fp = itemFingerprint.get(entry.itemId) ?? "";
    if (fp) return entry.proof === fp;
    // Unloaded positional item: require non-empty proof (server validates authoritative fingerprint).
    return entry.proof !== "";
  };

  // Map loaded line ID -> local star / pending overlays.
  const lineStarAdd = new Set<string>();
  const lineStarRemove = new Set<string>();
  const lineNeedsYou = new Set<string>();
  const matchedLoadedItemIds = new Set<string>();
  for (const line of lines) {
    const ids = lineItemIds(line);
    let anyStarred = false;
    let anyRemoved = false;
    for (const id of ids) {
      if (toolUseItemIds.has(id)) lineNeedsYou.add(line.id);
      const added = starredAdded.get(id);
      if (added) {
        matchedLoadedItemIds.add(id);
        if (fingerprintMatches(added)) anyStarred = true;
      } else {
        const removed = starredRemoved.get(id);
        if (removed) {
          matchedLoadedItemIds.add(id);
          if (fingerprintMatches(removed)) anyRemoved = true;
        }
      }
    }
    if (anyStarred) lineStarAdd.add(line.id);
    else if (anyRemoved) lineStarRemove.add(line.id);
  }

  // Also map unloaded indexed ticks by direct item ID or additive star.seq.
  const tickStarAdd = new Set<number>();
  const tickStarRemove = new Set<number>();
  const tickIndexByItemId = new Map<string, number>();
  for (let i = 0; i < ticks.length; i++) {
    tickIndexByItemId.set(tickItemId(ticks[i]), i);
  }
  const mapUnloaded = (entries: Map<string, LocalStarEntry>, target: Set<number>) => {
    for (const entry of entries.values()) {
      if (matchedLoadedItemIds.has(entry.itemId)) continue;
      if (!fingerprintMatches(entry)) continue;
      const direct = tickIndexByItemId.get(entry.itemId);
      if (direct !== undefined) {
        target.add(direct);
        continue;
      }
      if (entry.seq !== undefined) {
        const bySeq = findTurnIndexBySeq(ticks, entry.seq);
        if (bySeq >= 0) target.add(bySeq);
      }
    }
  };
  mapUnloaded(starredAdded, tickStarAdd);
  mapUnloaded(starredRemoved, tickStarRemove);

  const matchedToolNeedsYou = lineNeedsYou.size > 0;
  const anyServerNeedsYou = ticks.some((tk) => tk.marks?.includes("needs_you"));
  const fallbackNeedsYouIndex = activeIx.length > 0 && !matchedToolNeedsYou && !anyServerNeedsYou ? ticks.length - 1 : -1;

  let changed = false;
  const next = ticks.map((tick, idx) => {
    const localId = tick.lineId ?? tick.retainedLineId ?? tick.id;
    const add: HighlightMark[] = [];
    const remove: HighlightMark[] = [];
    if (lineStarAdd.has(localId) || tickStarAdd.has(idx)) add.push("starred");
    else if (lineStarRemove.has(localId) || tickStarRemove.has(idx)) remove.push("starred");
    if (lineNeedsYou.has(localId) || idx === fallbackNeedsYouIndex) add.push("needs_you");
    if (add.length === 0 && remove.length === 0) return tick;
    const merged = mergeTickMarks(tick.marks, add, remove);
    const prev = normalizeHighlightMarks(tick.marks);
    const same = (merged?.length ?? 0) === prev.length && prev.every((m, k) => merged?.[k] === m);
    if (same) return tick;
    changed = true;
    return { ...tick, marks: merged };
  });
  return changed ? next : (ticks as NavRailTick[]);
}
