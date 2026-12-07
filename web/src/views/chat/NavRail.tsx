// The chat's gutter user-input navigator (right gutter by default, beside the user's messages, or mirrored to the left).
// Only this small component updates while scrolling; cached content offsets are rebuilt on transcript/layout changes,
// never once per tick on a scroll frame.
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { activeNavRailOffset, navRailMark, NAV_RAIL_MIN_HEIGHT, planNavRailTicks, withInputPreview, type NavRailTick } from "../../lib/nav-rail";
import type { NavRailSide } from "../../lib/nav-rail-side";
import {
  buildNavRailSlots,
  computeSlotOverflow,
  countHighlightCategories,
  findAdjacentImportant,
  HIGHLIGHT_TIER_STYLE,
  navRailHighlightGeometry,
  normalizeHighlightMarks,
  tickMatchesFilter,
  type HighlightFilter,
  type HighlightMark,
  type NavRailSlot,
} from "../../lib/nav-rail-highlights";
import type { UserInputPosition } from "../../lib/user-input-index";
import { useFinePointer } from "../../lib/viewport";
import { NAV_RAIL_METRICS as M } from "../../ui/nav-rail-metrics";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import type { QuestionMark, QuestionState } from "../../lib/question-states";
import { HighlightMarkPills, HighlightShapeGlyph, highlightMarkLabel, highlightOriginLabel } from "./TimelineHighlightsShape";
import type { TurnStarControl } from "./timeline-star";
import "./nav-rail.css";

interface PreviewSelection { id: string; origin: "pointer" | "keyboard" | "drag" }
interface RailDrag {
  pointer: number;
  slots: NavRailSlot[];
  pitch: number;
  top: number;
  left: number;
  right: number;
  height: number;
  y: number;
  cancelled: boolean;
}

/** A question's state as its tick draws it (#13021): read keeps the plain rail's colors. */
const STATE_TICK: Record<QuestionState, string> = {
  pending: "bg-ink-3",
  running: "bg-accent animate-pulse busy-motion", // a busy indicator: slower, not frozen, under reduced motion (lib/busy-motion.ts)
  unread: "bg-ink",
  read: "",
};

const FILTER_OPTIONS: { id: HighlightFilter; labelKey: string; mark?: HighlightMark }[] = [
  { id: "all", labelKey: "filter_all" },
  { id: "important", labelKey: "filter_important" },
  { id: "needs_you", labelKey: "filter_needs_you", mark: "needs_you" },
  { id: "starred", labelKey: "filter_starred", mark: "starred" },
  { id: "decision", labelKey: "filter_decision", mark: "decision" },
  { id: "conclusion", labelKey: "filter_conclusion", mark: "conclusion" },
];

const stateWord = (state: QuestionState) => t(`chat-navrail.state_${state}`);

/** Throttle observer-driven re-measurements so streaming DOM growth does not force full layout every frame. */
export const NAV_RAIL_OBSERVER_MS = 250;

function labelOf(tick: NavRailTick): string {
  if (tick.preview) return tick.preview;
  if (tick.comments?.length) return tick.comments.join(" · ");
  if (tick.attachmentsOnly) return t("chat-navrail.attachments", { count: tick.attachmentsOnly });
  return !tick.answerExcerpt && tick.ordinal ? t("chat-navrail.input", { index: tick.ordinal }) : "";
}

function accessibleLabelOf(tick: NavRailTick): string {
  const comments = tick.comments ?? [];
  if (tick.preview && comments.length) {
    return `${tick.preview} (${t("chat-navrail.comment_count", { count: comments.length })}: ${comments.join(" · ")})`;
  }
  if (comments.length && !tick.preview) {
    return `${t("chat-navrail.comment_count", { count: comments.length })}: ${comments.join(" · ")}`;
  }
  return labelOf(tick);
}

function highlightSummaryWords(tick: NavRailTick): string {
  const parts: string[] = [];
  const origin = highlightOriginLabel(tick.origin);
  if (origin) parts.push(origin);
  for (const mark of normalizeHighlightMarks(tick.marks)) {
    parts.push(highlightMarkLabel(mark));
  }
  return parts.join(", ");
}

function bucketRunKey(slotId: string): string {
  const parts = slotId.split(":");
  return parts.length >= 2 ? `${parts[0]}:${parts[1]}` : slotId;
}

/** Where the chat's line wrappers (ChatLineView's `[data-line]` boxes) are: the content element's own children, or the
 *  scroller's when it has no content element. A measure reads those children instead of querying the whole transcript
 *  subtree, which grows with every message's markup. */
function lineParent(scroller: HTMLElement): Element {
  for (const el of scroller.children) if (el instanceof HTMLElement && el.dataset.chatContent !== undefined) return el;
  return scroller;
}

const EMPTY_TRACKED: ReadonlySet<string> = new Set();

function isTrackedLine(node: Node, trackedIds: ReadonlySet<string>): boolean {
  return node instanceof HTMLElement && node.dataset.line !== undefined && trackedIds.has(node.dataset.line);
}

function isAfter(lastLine: HTMLElement, node: Node, parent: Element): boolean {
  if (node.parentNode !== parent) return false;
  const pos = lastLine.compareDocumentPosition(node);
  return (pos & Node.DOCUMENT_POSITION_DISCONNECTED) === 0 && (pos & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
}

/** True when every mutation is strictly inside the last measured tick's body or in untracked tail siblings after it
 *  (including streaming assistant `[data-line]` replies below the last user tick), so no tracked tick offset can shift. */
function isTailOnlyMutation(
  records: MutationRecord[],
  parent: Element,
  lastLine: HTMLElement | null,
  trackedIds: ReadonlySet<string>,
): boolean {
  if (!lastLine || lastLine.parentElement !== parent) return false;
  for (const record of records) {
    if (record.target === parent) {
      for (const node of record.addedNodes) if (isTrackedLine(node, trackedIds)) return false;
      for (const node of record.removedNodes) if (isTrackedLine(node, trackedIds)) return false;
      const prev = record.previousSibling;
      if (!prev) return false;
      if (prev !== lastLine && !isAfter(lastLine, prev, parent)) return false;
      continue;
    }
    let child: Node | null = record.target;
    while (child && child.parentNode !== parent) child = child.parentNode;
    if (!child) return false;
    if (child === lastLine) {
      // Replacing the line wrapper's direct child swaps the measured row element itself.
      if (record.target === lastLine) return false;
      continue;
    }
    if (isTrackedLine(child, trackedIds)) return false;
    if (!isAfter(lastLine, child, parent)) return false;
  }
  return true;
}

export function NavRail({ ticks, total, scroller, onJump, onPreview, previewAt, reset, marks, highlights = false, turnStar, side = "right" }: {
  ticks: NavRailTick[];
  total?: number;
  scroller: HTMLDivElement | null;
  onJump: (id: string) => void | Promise<void>;
  onPreview?: (index: number) => void;
  previewAt?: (index: number) => { excerpt?: UserInputPosition; loading: boolean } | undefined;
  reset: string;
  /** Each question's state by line id in Persona chats. A follow-up's tick is shorter. These marks also allow touch
   *  navigation when the gutter fits the rail. */
  marks?: ReadonlyMap<string, QuestionMark>;
  /** Experimental Labs timeline highlights (#18813, #18867). When false, renders pixel-identically to the baseline rail. */
  highlights?: boolean;
  /** Optional one-click Star / Unstar resolver for the preview card when timeline_highlights is enabled (#19893). */
  turnStar?: (tick: NavRailTick, nextTickSeq?: number) => TurnStarControl | undefined;
  /** Which gutter holds the rail (#22806). Defaults to "right", preserving PR #21154. */
  side?: NavRailSide;
}) {
  const isLeft = side === "left";
  const finePointer = useFinePointer();
  /** A touch screen's rail: with question states or when timeline highlights is enabled. */
  const touch = !finePointer && (Boolean(marks) || highlights);
  const enabled = finePointer || touch;
  const markOf = (tick: NavRailTick | undefined) => (tick ? marks?.get(tick.lineId ?? tick.retainedLineId ?? tick.id) : undefined);
  const [layout, setLayout] = useState<{ height: number; width: number; compact: boolean; scrollbar: number } | null>(null);
  const [trackTop, setTrackTop] = useState(0);
  const [active, setActive] = useState<string | null>(null);
  const [pending, setPending] = useState<string | null>(null);
  const [preview, setPreview] = useState<PreviewSelection | null>(null);
  const [filter, setFilter] = useState<HighlightFilter>("all");
  const [filterOpen, setFilterOpen] = useState(false);
  const [forceAllLod, setForceAllLod] = useState(false);
  const [expandedBuckets, setExpandedBuckets] = useState<ReadonlySet<string>>(() => new Set());
  const navRef = useRef<HTMLElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const frame = useRef(0);
  const dragFrame = useRef(0);
  const jumpRun = useRef(0);
  const hovered = useRef(false);
  const wheelUntil = useRef(0);
  const drag = useRef<RailDrag | null>(null);
  const selected = useRef<PreviewSelection | null>(null);
  const suppressClick = useRef(false);
  const keepActiveVisible = useRef<(index: number | null) => void>(() => {});
  const list = useRef(ticks);
  list.current = ticks;
  const anchorList = useRef<NavRailTick[]>([]);
  const dirty = useRef(true);
  const checkResize = useRef(false);
  const pendingObserver = useRef<"mutation" | "height" | null>(null);
  const lastContentWidth = useRef<number | null>(null);
  const lastTick = useRef<{ id: string; line: HTMLElement; row: HTMLElement; top: number } | null>(null);
  const trackedIds = useRef<ReadonlySet<string>>(EMPTY_TRACKED);
  const observerTimer = useRef(0);
  const lastObserverRun = useRef(-Infinity);
  const offsets = useRef<{ index: number; top: number }[]>([]);
  const previewId = useId();

  const resetInteraction = useCallback(() => {
    hovered.current = false;
    wheelUntil.current = 0;
    drag.current = null;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
    selected.current = null;
    suppressClick.current = false;
    setPreview(null);
    setTrackTop(0);
  }, []);

  const measure = useCallback(() => {
    frame.current = 0;
    if (!scroller || !enabled || !list.current.length) return;
    if (!dirty.current && checkResize.current) {
      checkResize.current = false;
      const tail = lastTick.current;
      const last = list.current[list.current.length - 1];
      const lastId = last?.lineId ?? last?.id;
      const content = lineParent(scroller);
      if (
        !tail || tail.id !== lastId || tail.line.parentElement !== content || tail.line.firstElementChild !== tail.row
        || Math.abs((tail.row.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop) - tail.top) >= 0.5
      ) {
        dirty.current = true;
      }
    }
    if (dirty.current) {
      dirty.current = false;
      checkResize.current = false;
      pendingObserver.current = null;
      if (observerTimer.current) {
        clearTimeout(observerTimer.current);
        observerTimer.current = 0;
      }
      const content = lineParent(scroller);
      const availableHeight = scroller.clientHeight - M.padding * 2;
      // The centered column's outer margin is the available gutter. clientWidth excludes the right scrollbar, which
      // the rail sits clear of (0 for an overlay scrollbar).
      const width = scroller.clientWidth;
      const scrollbar = Math.max(0, scroller.offsetWidth - width);
      const gutter = (width - content.clientWidth) / 2;
      const wide = gutter >= M.edgeGap + M.width + M.contentGap;
      const compact = !wide && width >= M.compactMinWidth && width <= M.compactMaxWidth && list.current.length >= M.compactMinTicks;
      if ((!wide && !compact) || availableHeight < NAV_RAIL_MIN_HEIGHT) {
        offsets.current = [];
        lastTick.current = null;
        trackedIds.current = EMPTY_TRACKED;
        setLayout(null);
        setActive(null);
        resetInteraction();
        return;
      }
      setLayout((old) => old?.height === availableHeight && old.width === width && old.compact === compact && old.scrollbar === scrollbar ? old : { height: availableHeight, width, compact, scrollbar });
      const rows = new Map<string, { line: HTMLElement; row: HTMLElement }>();
      for (const el of content.children) {
        const child = el.firstElementChild;
        if (el instanceof HTMLElement && el.dataset.line !== undefined && child instanceof HTMLElement) rows.set(el.dataset.line, { line: el, row: child });
      }
      const top = scroller.getBoundingClientRect().top;
      let nextLast: { id: string; line: HTMLElement; row: HTMLElement; top: number } | null = null;
      const tracked = new Set<string>();
      const last = list.current[list.current.length - 1];
      const lastId = last?.lineId ?? last?.id;
      offsets.current = list.current.flatMap((tick, index) => {
        const key = tick.lineId ?? tick.id;
        tracked.add(key);
        const found = rows.get(key);
        if (!found) return [];
        const offsetTop = found.row.getBoundingClientRect().top - top + scroller.scrollTop;
        if (key === lastId) nextLast = { id: key, line: found.line, row: found.row, top: offsetTop };
        return [{ index, top: offsetTop }];
      });
      trackedIds.current = tracked;
      lastTick.current = nextLast;
    }
    const index = activeNavRailOffset(offsets.current, scroller.scrollTop + M.activeOffset);
    setActive(index === null ? null : list.current[index]?.id ?? null);
    keepActiveVisible.current(index);
  }, [scroller, enabled, resetInteraction]);

  const schedule = useCallback(() => {
    if (!frame.current) frame.current = requestAnimationFrame(measure);
  }, [measure]);

  useLayoutEffect(() => {
    const previous = anchorList.current;
    anchorList.current = ticks;
    // Streaming and indexed previews can update the text without moving any anchor.
    if (previous.length === ticks.length && previous.every((tick, i) => tick.id === ticks[i].id && tick.lineId === ticks[i].lineId)) return;
    dirty.current = true;
    schedule();
  }, [ticks, schedule]);

  const hasTicks = ticks.length > 0;
  useEffect(() => {
    if (!scroller || !enabled || !hasTicks) return;
    const parent = lineParent(scroller);
    const content = parent === scroller ? scroller.firstElementChild : parent;
    const runObserver = () => {
      const pending = pendingObserver.current;
      pendingObserver.current = null;
      if (!pending) return;
      lastObserverRun.current = performance.now();
      if (pending === "mutation") dirty.current = true;
      else checkResize.current = true;
      schedule();
    };
    const armObserver = (immediate: boolean) => {
      const elapsed = performance.now() - lastObserverRun.current;
      if (immediate && elapsed >= NAV_RAIL_OBSERVER_MS) {
        if (observerTimer.current) {
          clearTimeout(observerTimer.current);
          observerTimer.current = 0;
        }
        runObserver();
        return;
      }
      if (observerTimer.current) return;
      const wait = immediate ? Math.max(0, NAV_RAIL_OBSERVER_MS - elapsed) : NAV_RAIL_OBSERVER_MS;
      observerTimer.current = window.setTimeout(() => {
        observerTimer.current = 0;
        runObserver();
      }, wait);
    };
    const onResize: ResizeObserverCallback = (entries) => {
      let structural = !entries.length;
      for (const entry of entries) {
        if (entry.target === scroller) structural = true;
        if (entry.target === content) {
          const width = entry.contentRect?.width;
          // Compare ResizeObserver content-box widths. clientWidth also includes the transcript's padding.
          if (width === undefined || lastContentWidth.current === null || Math.abs(width - lastContentWidth.current) >= 0.5) structural = true;
          lastContentWidth.current = width ?? null;
        }
      }
      if (structural) {
        dirty.current = true;
        schedule();
        return;
      }
      if (offsets.current.length) {
        if (pendingObserver.current !== "mutation") pendingObserver.current = "height";
        armObserver(false);
      }
    };
    const onMutation: MutationCallback = (records) => {
      if (!trackedIds.current.size) return;
      if (isTailOnlyMutation(records, parent, lastTick.current?.line ?? null, trackedIds.current)) return;
      pendingObserver.current = "mutation";
      armObserver(true);
    };
    const scroll = () => { if (offsets.current.length) schedule(); };
    scroller.addEventListener("scroll", scroll, { passive: true });
    const resize = new ResizeObserver(onResize);
    resize.observe(scroller);
    if (content) resize.observe(content);
    // Disclosure and equal-height replacements can change anchors without changing the outer content height.
    const mutations = new MutationObserver(onMutation);
    if (content) mutations.observe(content, { childList: true, subtree: true });
    schedule();
    return () => {
      scroller.removeEventListener("scroll", scroll);
      lastContentWidth.current = null;
      lastTick.current = null;
      trackedIds.current = EMPTY_TRACKED;
      checkResize.current = false;
      pendingObserver.current = null;
      resize.disconnect();
      mutations.disconnect();
      clearTimeout(observerTimer.current);
      observerTimer.current = 0;
      if (frame.current) cancelAnimationFrame(frame.current);
      frame.current = 0;
    };
  }, [scroller, enabled, hasTicks, schedule]);

  useLayoutEffect(() => {
    resetInteraction();
    jumpRun.current++;
    setActive(null);
    setPending(null);
    setLayout(null);
    setFilter("all");
    setFilterOpen(false);
    setForceAllLod(false);
    setExpandedBuckets(new Set());
    lastTick.current = null;
    trackedIds.current = EMPTY_TRACKED;
    checkResize.current = false;
    dirty.current = true;
    schedule();
  }, [reset, finePointer, highlights, schedule, resetInteraction]);

  useEffect(() => {
    if (!filterOpen) return;
    const onDocDown = (e: PointerEvent) => {
      if (!navRef.current?.contains(e.target as Node)) setFilterOpen(false);
    };
    document.addEventListener("pointerdown", onDocDown);
    return () => document.removeEventListener("pointerdown", onDocDown);
  }, [filterOpen]);

  useEffect(() => () => {
    clearTimeout(observerTimer.current);
    observerTimer.current = 0;
    jumpRun.current++;
    if (frame.current) cancelAnimationFrame(frame.current);
    frame.current = 0;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
  }, []);

  const positions = useMemo(() => new Map(ticks.map((tick, i) => [tick.id, i])), [ticks]);
  const counts = useMemo(() => (highlights ? countHighlightCategories(ticks) : null), [highlights, ticks]);
  const filteredTicks = useMemo(() => {
    if (!highlights || filter === "all") return ticks;
    return ticks.filter((tick) => tickMatchesFilter(tick, filter));
  }, [highlights, filter, ticks]);

  const height = layout?.height ?? 0;
  const compact = layout?.compact;
  const showControls = highlights && !compact;
  const trackBudget = showControls ? Math.max(NAV_RAIL_MIN_HEIGHT, height - 64) : height;
  const slotResult = useMemo(() => {
    if (!highlights) {
      return {
        slots: ticks.map((tick, tickIndex): NavRailSlot => ({ kind: "tick", id: tick.id, tick, tickIndex })),
        compressed: false,
        compressible: false,
      };
    }
    return buildNavRailSlots(filteredTicks, trackBudget, active, expandedBuckets, forceAllLod || filter !== "all");
  }, [highlights, ticks, filteredTicks, trackBudget, active, expandedBuckets, forceAllLod, filter]);

  const displaySlots = drag.current?.slots ?? slotResult.slots;
  const displayPositions = useMemo(() => new Map(displaySlots.map((slot, i) => [slot.id, i])), [displaySlots]);
  const indexOf = (id: string | null | undefined) => id ? displayPositions.get(id) ?? -1 : -1;
  const plan = planNavRailTicks(displaySlots.length, highlights ? trackBudget : height, trackTop);
  const overflow = plan.content > plan.viewport;
  const shownSlots = displaySlots.slice(plan.start, plan.start + plan.count);
  const railHeight = height + M.padding * 2;
  const trackY = (railHeight - plan.viewport) / 2;
  const scrollbar = layout?.scrollbar ?? 0;
  // Right edge: a compact rail hugs the right edge unless a pointer's overlay scrollbar (no layout width) shows over it;
  // a classic scrollbar's width is added on top, and a touch screen's indicator takes no input.
  // Left edge: no native scrollbar sits there, so compact rails always hug M.compactEdge.
  const edge = isLeft
    ? (compact ? M.compactEdge : M.edgeGap)
    : (compact && (touch || scrollbar > 0) ? M.compactEdge : M.edgeGap);
  const previewWidth = Math.min(M.previewWidth + M.previewGap, (layout?.width ?? 0) - edge - M.width - M.previewGap);
  const previewIndex = indexOf(preview?.id);
  const previewY = (previewIndex + 0.5) * plan.pitch - trackTop;
  const previewSlot = previewIndex >= 0 && previewY >= 0 && previewY <= plan.viewport ? displaySlots[previewIndex] : undefined;
  const previewBase = previewSlot?.kind === "tick" ? previewSlot.tick : undefined;
  const previewBucket = previewSlot?.kind === "bucket" ? previewSlot : undefined;
  const requestAt = previewBase ? positions.get(previewBase.id) ?? -1 : -1;
  const previewRead = previewAt?.(requestAt);
  const previewTick = previewBase && withInputPreview(previewBase, previewRead?.excerpt);
  const previewNextSeq = requestAt >= 0 && requestAt + 1 < ticks.length ? ticks[requestAt + 1].seq : undefined;
  const previewStar = highlights && previewTick && turnStar ? turnStar(previewTick, previewNextSeq) : undefined;
  const currentIndex = indexOf(pending ?? active);
  const focusedIndex = previewSlot ? previewIndex : indexOf(pending);
  const focusTarget = previewSlot?.id ?? (shownSlots.some((slot) => slot.id === active) ? active : shownSlots.at(-1)?.id);
  const previewMark = markOf(previewTick);
  const previewComments = previewTick?.comments ?? [];
  const hasPreviewComments = previewComments.length > 0;
  const isCommentOnly = hasPreviewComments && !previewTick?.preview;
  const previewTitle = previewTick && !isCommentOnly ? labelOf(previewTick) : "";
  const previewAccessible = previewTick ? accessibleLabelOf(previewTick) : "";
  const previewAnswer = previewTick?.answerExcerpt ?? "";
  const previewHighlightWords = highlights && previewTick ? highlightSummaryWords(previewTick) : "";
  const announcement = preview?.origin === "keyboard"
    ? previewTick
      ? t("chat-navrail.selection", {
        index: previewTick.ordinal ?? previewIndex + 1, count: total ?? ticks.length,
        preview: previewAccessible || previewAnswer, answer: previewAccessible ? previewAnswer : "",
      })
      : previewBucket
        ? t("chat-navrail.bucket_range", { start: previewBucket.startOrdinal, end: previewBucket.endOrdinal, count: previewBucket.count })
        : ""
    : "";

  const overflowInfo = useMemo(() => {
    if (!highlights || !overflow) return null;
    const visStart = Math.max(0, Math.floor(trackTop / plan.pitch));
    const visEnd = Math.min(displaySlots.length, Math.ceil((trackTop + plan.viewport) / plan.pitch));
    return computeSlotOverflow(displaySlots, visStart, visEnd);
  }, [highlights, overflow, displaySlots, trackTop, plan.pitch, plan.viewport]);

  const scrollTrack = (top: number) => {
    const el = track.current;
    if (!el) return;
    const next = Math.max(0, Math.min(plan.content - plan.viewport, top));
    if (el.scrollTop !== next) el.scrollTop = next;
    setTrackTop(el.scrollTop);
  };
  const reveal = (index: number) => {
    const el = track.current;
    if (!el || !overflow || index < 0) return;
    const top = index * plan.pitch;
    const bottom = top + plan.pitch;
    if (top < el.scrollTop) scrollTrack(top);
    else if (bottom > el.scrollTop + plan.viewport) scrollTrack(bottom - plan.viewport);
  };
  keepActiveVisible.current = (index) => {
    if (!hovered.current && !drag.current && selected.current?.origin !== "keyboard" && performance.now() >= wheelUntil.current) {
      const slotIdx = index !== null && ticks[index] ? displayPositions.get(ticks[index].id) ?? null : null;
      reveal(slotIdx ?? displaySlots.length - 1);
    }
  };
  const revealSelection = useRef(reveal);
  revealSelection.current = reveal;
  const activeTickPos = active ? positions.get(active) ?? null : null;
  useLayoutEffect(() => { keepActiveVisible.current(activeTickPos); }, [activeTickPos, plan.viewport, plan.pitch, displaySlots.length]);
  useLayoutEffect(() => {
    if (preview?.origin === "keyboard") revealSelection.current(previewIndex);
  }, [preview, previewIndex, plan.viewport, plan.pitch]);

  useLayoutEffect(() => {
    if (!compact || !scroller) return;
    scroller.setAttribute("data-nav-compact", side);
    scroller.style.setProperty("--nav-compact-inset", `${edge + M.width + M.previewGap}px`);
    return () => {
      scroller.removeAttribute("data-nav-compact");
      scroller.style.removeProperty("--nav-compact-inset");
    };
  }, [compact, scroller, edge, side]);

  const requestPreview = useRef(onPreview);
  requestPreview.current = onPreview;
  useEffect(() => {
    if (previewBase?.loadPreview && requestAt >= 0) requestPreview.current?.(requestAt);
  }, [previewBase?.id, previewBase?.loadPreview, requestAt]);

  useLayoutEffect(() => {
    if (!card.current || !previewSlot) return;
    const cardHeight = card.current.offsetHeight;
    card.current.style.top = `${Math.max(0, Math.min(trackY + previewY - cardHeight / 2, railHeight - cardHeight))}px`;
  }, [previewSlot, previewTick, previewBucket, previewRead?.loading, previewMark, railHeight, trackY, previewY]);

  const dismissPreview = () => {
    selected.current = null;
    setPreview(null);
  };
  const pick = (id: string, origin: PreviewSelection["origin"] = "pointer") => {
    if (selected.current?.id === id && selected.current.origin === origin) return;
    selected.current = { id, origin };
    setPreview(selected.current);
  };
  const jump = async (id: string) => {
    if (!positions.has(id)) return;
    const run = ++jumpRun.current;
    setPending(id);
    try {
      const result = onJump(id);
      if (result) await result;
    } finally {
      if (run === jumpRun.current) setPending(null);
    }
  };
  const jumpAdjacentImportant = (direction: -1 | 1, origin: "pointer" | "keyboard" = "pointer") => {
    const anchorId = previewBase?.id ?? pending ?? active;
    const fromIdx = anchorId ? (positions.get(anchorId) ?? -1) : -1;
    const hit = findAdjacentImportant(ticks, fromIdx, direction, filter);
    if (!hit) return;
    const slotIdx = displayPositions.get(hit.tick.id);
    if (slotIdx !== undefined) reveal(slotIdx);
    pick(hit.tick.id, origin);
    void jump(hit.tick.id);
  };
  const pickInDrag = (scrub: RailDrag, el: HTMLElement) => {
    const y = Math.max(0, Math.min(scrub.height - 1, scrub.y - scrub.top));
    const i = Math.min(scrub.slots.length - 1, Math.floor((y + el.scrollTop) / scrub.pitch));
    const slot = scrub.slots[i];
    if (slot) pick(slot.id, "drag");
  };
  const glideDrag = () => {
    dragFrame.current = 0;
    const scrub = drag.current;
    const el = track.current;
    if (!scrub || !el || scrub.cancelled) return;
    const direction = scrub.y < scrub.top ? -1 : scrub.y >= scrub.top + scrub.height ? 1 : 0;
    if (!direction) return;
    const top = el.scrollTop;
    scrollTrack(top + direction * scrub.pitch);
    pickInDrag(scrub, el);
    if (el.scrollTop !== top) dragFrame.current = requestAnimationFrame(glideDrag);
  };
  const stopDrag = () => {
    const scrub = drag.current;
    drag.current = null;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
    if (scrub && track.current?.hasPointerCapture?.(scrub.pointer)) track.current.releasePointerCapture(scrub.pointer);
  };

  const hasVisibleContent = shownSlots.length > 0 || (highlights && filter !== "all" && layout !== null);
  if (!enabled || !hasVisibleContent) return null;

  const activeFilterOption = highlights && filter !== "all" ? FILTER_OPTIONS.find((o) => o.id === filter) : undefined;
  const hasAnyImportant = Boolean(counts && (filter === "all" ? counts.important > 0 : counts[filter] > 0));

  return (
    <nav
      ref={navRef}
      aria-label={t("chat-navrail.rail")}
      aria-description={t(highlights ? "chat-navrail.keys_highlights" : "chat-navrail.keys")}
      aria-describedby={previewSlot ? previewId : undefined}
      data-nav-rail
      data-nav-side={side}
      data-nav-highlights={highlights ? "true" : undefined}
      data-nav-total={total ?? ticks.length}
      data-nav-source={total === undefined ? "loaded" : "server"}
      tabIndex={0}
      data-nav-touch={touch || undefined}
      data-nav-compact={compact || undefined}
      className="group/nav pointer-events-none absolute inset-y-0 z-10 flex flex-col justify-center focus-visible:outline-none"
      style={isLeft ? { left: edge, width: M.width } : { right: edge + scrollbar, width: M.width }}
      onMouseEnter={() => { if (!touch) hovered.current = true; }}
      onMouseLeave={() => {
        hovered.current = false;
        if (!drag.current && selected.current?.origin === "pointer") dismissPreview();
      }}
      onFocus={(e) => {
        if (selected.current || drag.current) return;
        const targetEl = e.target as HTMLElement;
        if (targetEl.closest("[data-nav-controls], [data-nav-filter-popover], [data-nav-lod-toggle], [data-nav-overflow], [data-nav-preview-star], [data-nav-bucket-expand]")) return;
        const button = targetEl.closest<HTMLElement>("[data-tick]");
        const id = (button && displaySlots[Number(button.dataset.tick)]?.id) || active || displaySlots.at(-1)?.id;
        if (id) pick(id, "keyboard");
      }}
      onBlur={(e) => {
        if (drag.current || e.currentTarget.contains(e.relatedTarget as Node | null)) return;
        if (hovered.current && selected.current) pick(selected.current.id, "pointer");
        else dismissPreview();
      }}
      onKeyDown={(e) => {
        if (e.nativeEvent.isComposing || e.altKey || e.ctrlKey || e.metaKey) return;
        if (highlights && e.shiftKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          jumpAdjacentImportant(e.key === "ArrowUp" ? -1 : 1, "keyboard");
          return;
        }
        if (filterOpen && e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          setFilterOpen(false);
          return;
        }
        if ((e.target as HTMLElement).closest("[data-nav-controls], [data-nav-filter-popover], [data-nav-lod-toggle], [data-nav-overflow], [data-nav-preview-star], [data-nav-bucket-expand]")) {
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            stopDrag();
            dismissPreview();
          }
          return;
        }
        const old = indexOf(preview?.id ?? active);
        let next: number | undefined;
        if (e.key === "ArrowDown" || e.key === "ArrowRight") next = Math.min(displaySlots.length - 1, Math.max(0, old + 1));
        if (e.key === "ArrowUp" || e.key === "ArrowLeft") next = Math.max(0, old - 1);
        if (e.key === "Home") next = 0;
        if (e.key === "End") next = displaySlots.length - 1;
        if (next !== undefined && displaySlots[next]) {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          pick(displaySlots[next].id, "keyboard");
        } else if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          e.stopPropagation();
          const targetSlot = previewSlot ?? shownSlots.find((s) => s.id === active) ?? shownSlots.at(-1);
          if (targetSlot?.kind === "tick") void jump(targetSlot.tick.id);
          else if (targetSlot?.kind === "bucket") void jump(targetSlot.midTick.id);
        } else if (e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          dismissPreview();
        }
      }}
    >
      {pending && (
        <span
          role="status"
          data-nav-loading
          className={cx("pointer-events-none absolute top-0 whitespace-nowrap rounded-nav-preview border border-line bg-surface px-2 py-1 text-sm text-ink shadow-nav-preview", isLeft ? "left-full" : "right-full")}
        >
          {t("chat-navrail.loading_target")}
        </span>
      )}
      <span className="sr-only" aria-live="polite" aria-atomic="true">
        {announcement}
        {announcement && previewTick?.pin ? ` ${t("chat-navrail.pinned_anchor")}: ${previewTick.pin.excerpt}` : ""}
        {announcement && previewMark ? ` ${stateWord(previewMark.state)}` : ""}
        {announcement && previewHighlightWords ? ` ${previewHighlightWords}` : ""}
      </span>

      {showControls && (
        <div
          data-nav-controls
          data-open={filterOpen || filter !== "all" ? "true" : undefined}
          className="nav-hl-controls pointer-events-auto relative"
        >
          <div className="nav-hl-ctl-row">
            <button
              type="button"
              data-nav-jump-prev
              className="nav-hl-ctl-btn"
              disabled={!hasAnyImportant}
              aria-label={t("chat-navrail.jump_prev_important")}
              title={t("chat-navrail.jump_prev_important")}
              onClick={() => jumpAdjacentImportant(-1, "pointer")}
            >
              <Icon name="arrowUp" size={10} />
            </button>
            <button
              type="button"
              data-nav-jump-next
              className="nav-hl-ctl-btn"
              disabled={!hasAnyImportant}
              aria-label={t("chat-navrail.jump_next_important")}
              title={t("chat-navrail.jump_next_important")}
              onClick={() => jumpAdjacentImportant(1, "pointer")}
            >
              <Icon name="arrowDown" size={10} />
            </button>
            <button
              type="button"
              data-nav-filter-btn
              data-active={filter !== "all" ? "true" : undefined}
              className="nav-hl-ctl-btn"
              aria-label={t("chat-navrail.filter_button")}
              title={t("chat-navrail.filter_button")}
              aria-haspopup="menu"
              aria-expanded={filterOpen}
              onClick={() => {
                setFilterOpen((o) => {
                  const next = !o;
                  if (next) dismissPreview();
                  return next;
                });
              }}
            >
              <Icon name="filter" size={10} />
            </button>
          </div>

          {activeFilterOption && !filterOpen && counts && (
            <button
              type="button"
              data-nav-filter-chip
              className="nav-hl-filter-chip"
              aria-label={t("chat-navrail.filter_clear")}
              onClick={() => setFilter("all")}
            >
              {activeFilterOption.mark && (
                <HighlightShapeGlyph shape={HIGHLIGHT_TIER_STYLE[activeFilterOption.mark].shape} size={8} />
              )}
              <span>
                {t("chat-navrail.filter_active_chip", {
                  label: t(`chat-navrail.${activeFilterOption.labelKey}`),
                  count: counts[activeFilterOption.id],
                })}
              </span>
              <Icon name="x" size={10} />
            </button>
          )}

          {filterOpen && counts && (
            <div role="menu" data-nav-filter-popover className="nav-hl-popover">
              {FILTER_OPTIONS.map((opt) => (
                <button
                  key={opt.id}
                  type="button"
                  role="menuitemradio"
                  aria-checked={filter === opt.id}
                  data-nav-filter-option={opt.id}
                  className="nav-hl-filter-item"
                  onClick={() => {
                    setFilter(opt.id);
                    setFilterOpen(false);
                    setTrackTop(0);
                  }}
                >
                  <span className="nav-hl-filter-item-left">
                    {opt.mark && (
                      <HighlightShapeGlyph
                        shape={HIGHLIGHT_TIER_STYLE[opt.mark].shape}
                        size={8}
                        className={opt.mark === "decision" ? "nav-hl-shape-decision" : `nav-hl-shape-${HIGHLIGHT_TIER_STYLE[opt.mark].tone}`}
                      />
                    )}
                    <span>{t(`chat-navrail.${opt.labelKey}`)}</span>
                  </span>
                  <span className="nav-hl-filter-count">{counts[opt.id]}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      {highlights && overflowInfo && overflowInfo.aboveCount > 0 && overflowInfo.nearestAboveId && (
        <button
          type="button"
          data-nav-overflow="above"
          className="nav-hl-overflow pointer-events-auto mb-1"
          aria-label={t("chat-navrail.overflow_above", { count: overflowInfo.aboveCount })}
          title={t("chat-navrail.overflow_above", { count: overflowInfo.aboveCount })}
          onClick={() => {
            const targetId = overflowInfo.nearestAboveId!;
            const idx = displayPositions.get(targetId);
            if (idx !== undefined) reveal(idx);
            pick(targetId, "pointer");
            void jump(targetId);
          }}
        >
          <span aria-hidden>▲</span>
          <span>{overflowInfo.aboveCount}</span>
        </button>
      )}

      {shownSlots.length > 0 && (
        <div ref={track} data-nav-track className="nav-rail-track pointer-events-auto"
          style={{ height: plan.viewport, touchAction: touch ? "none" : undefined }}
          onScroll={(e) => setTrackTop(e.currentTarget.scrollTop)}
          onWheel={(e) => {
            if (!e.deltaY && !e.deltaX) return;
            if (overflow) {
              wheelUntil.current = performance.now() + M.wheelHoldMs;
              e.stopPropagation(); // the track's native wheel scroll owns this gesture
            } else if (scroller) {
              const unit = e.deltaMode === 1 ? M.tickPitch : e.deltaMode === 2 ? railHeight : 1;
              scroller.scrollBy({ top: e.deltaY * unit, left: e.deltaX * unit });
            }
          }}
          onPointerDown={(e) => {
            if (e.button !== 0 || drag.current) return;
            e.preventDefault();
            const el = e.currentTarget;
            const rect = el.getBoundingClientRect();
            drag.current = {
              pointer: e.pointerId,
              slots: displaySlots,
              pitch: plan.pitch,
              top: rect.top,
              left: rect.left,
              right: rect.right,
              height: plan.viewport,
              y: e.clientY,
              cancelled: false,
            };
            suppressClick.current = true;
            el.setPointerCapture(e.pointerId);
            pickInDrag(drag.current, el);
          }}
          onPointerMove={(e) => {
            if (drag.current?.pointer !== e.pointerId) return;
            drag.current.y = e.clientY;
            const outsideTrack = isLeft
              ? e.clientX < drag.current.left - 36 || e.clientX > drag.current.right + 72
              : e.clientX < drag.current.left - 72 || e.clientX > drag.current.right + 36;
            if (highlights && touch && outsideTrack) {
              if (!drag.current.cancelled) {
                drag.current.cancelled = true;
                dismissPreview();
              }
              return;
            }
            drag.current.cancelled = false;
            pickInDrag(drag.current, e.currentTarget);
            if (!dragFrame.current && overflow) dragFrame.current = requestAnimationFrame(glideDrag);
          }}
          onPointerUp={(e) => {
            if (drag.current?.pointer !== e.pointerId) return;
            const wasCancelled = drag.current.cancelled;
            drag.current.y = e.clientY;
            if (!wasCancelled) pickInDrag(drag.current, e.currentTarget);
            const id = wasCancelled ? undefined : selected.current?.id;
            const slot = id ? drag.current.slots.find((s) => s.id === id) : undefined;
            stopDrag();
            if (slot?.kind === "tick") void jump(slot.tick.id);
            else if (slot?.kind === "bucket") void jump(slot.midTick.id);
            if (id && hovered.current) pick(id);
            else dismissPreview();
          }}
          onPointerCancel={() => { stopDrag(); suppressClick.current = false; dismissPreview(); }}
          onLostPointerCapture={() => { if (drag.current) { stopDrag(); dismissPreview(); } }}
        >
          <div style={{ height: plan.content, paddingTop: plan.start * plan.pitch }}>
            {shownSlots.map((slot, k) => {
              const i = plan.start + k;
              if (slot.kind === "bucket") {
                const isPreview = i === focusedIndex;
                return (
                  <button
                    key={slot.id}
                    type="button"
                    data-tick={i}
                    data-bucket={slot.id}
                    data-preview={isPreview ? "true" : undefined}
                    tabIndex={-1}
                    aria-label={t("chat-navrail.bucket_range", { start: slot.startOrdinal, end: slot.endOrdinal, count: slot.count })}
                    aria-describedby={slot.id === previewSlot?.id ? previewId : undefined}
                    className={cx("nav-hl-bucket-btn relative flex w-full items-center", !isLeft && "flex-row-reverse", slot.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                    style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset + 3 } : { height: plan.pitch, paddingRight: M.tickInset + 3 }}
                    onMouseEnter={() => { if (!touch && !drag.current) pick(slot.id); }}
                    onClick={(e) => {
                      if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                      void jump(slot.midTick.id);
                    }}
                  >
                    <span aria-hidden className="nav-hl-bucket-dot" />
                  </button>
                );
              }

              const base = slot.tick;
              const tick = withInputPreview(base, previewAt?.(positions.get(base.id) ?? -1)?.excerpt);
              const isCurrent = tick.id === active;
              const isPreview = i === focusedIndex;
              const emphasized = isCurrent || tick.id === pending;
              const q = markOf(tick);
              const isPinned = Boolean(tick.pin);
              const baseLabel = t("chat-navrail.jump", { index: tick.ordinal ?? i + 1, preview: accessibleLabelOf(tick) || tick.answerExcerpt || "" });
              const qLabel = q ? t(q.follows ? "chat-navrail.jump_follow_state" : "chat-navrail.jump_state", { label: baseLabel, state: stateWord(q.state) }) : baseLabel;
              const pinLabel = tick.pin ? `${qLabel}. ${t("chat-navrail.pinned_anchor")}: ${tick.pin.excerpt}` : qLabel;

              if (!highlights) {
                const mark = navRailMark(i, displaySlots.length, currentIndex < 0 ? null : currentIndex, focusedIndex < 0 ? null : focusedIndex);
                const stateTone = q && !emphasized && !isPreview ? STATE_TICK[q.state] : "";
                const tickWidth = q?.follows ? mark.width * M.followWidth : mark.width;
                return (
                  <button
                    key={tick.id}
                    type="button"
                    data-tick={i}
                    tabIndex={-1}
                    aria-label={pinLabel}
                    data-question-state={q?.state}
                    data-question-follow={q?.follows ? "" : undefined}
                    data-nav-pinned={isPinned ? "true" : undefined}
                    aria-current={isCurrent ? "true" : undefined}
                    aria-describedby={tick.id === previewTick?.id ? previewId : undefined}
                    className={cx("relative flex w-full items-center", !isLeft && "flex-row-reverse", tick.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                    style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset } : { height: plan.pitch, paddingRight: M.tickInset }}
                    onMouseEnter={() => { if (!touch && !drag.current) pick(tick.id); }}
                    onClick={(e) => {
                      if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                      void jump(tick.id);
                    }}
                  >
                    <span
                      aria-hidden
                      data-nav-mark={mark.state}
                      className={cx(
                        "shrink-0 rounded-full transition-[width,height,background-color,opacity] duration-150 motion-reduce:transition-none",
                        isPinned ? "bg-accent" : (stateTone || (emphasized ? "bg-ink" : isPreview ? "bg-ink-2" : "bg-ink-3")),
                      )}
                      style={{
                        // a follow-up's tick is shorter, under the question it follows; pinned ticks stay clearly legible
                        width: isPinned ? Math.max(tickWidth, 14) : tickWidth,
                        height: isPinned ? Math.max(mark.height, 2) : mark.height,
                        opacity: isPinned || emphasized || isPreview ? 1 : q?.state === "pending" ? mark.opacity * M.pendingOpacity : q?.state === "running" || q?.state === "unread" ? Math.max(mark.opacity, M.stateOpacity) : mark.opacity,
                      }}
                    />
                    {isPinned && (
                      <span aria-hidden data-nav-pin-mark className="nav-pin-edge-mark">
                        <Icon name="pin" size={7} stroke={2.2} className="fill-current" />
                      </span>
                    )}
                    {!isPinned && q?.state === "unread" && <span aria-hidden data-question-dot className={cx("absolute top-1/2 -translate-y-1/2 rounded-full bg-red", isLeft ? "left-0" : "right-0")} style={{ width: M.dotSize, height: M.dotSize }} />}
                  </button>
                );
              }

              const geom = navRailHighlightGeometry(i, displaySlots.length, currentIndex < 0 ? null : currentIndex, focusedIndex < 0 ? null : focusedIndex, tick, Boolean(q?.follows));
              const spec = geom.primary ? HIGHLIGHT_TIER_STYLE[geom.primary] : null;
              const hlWords = highlightSummaryWords(tick);
              const ariaLabel = hlWords ? `${pinLabel}. ${hlWords}` : pinLabel;
              const stateTone = !spec && !isPinned && q && !emphasized && !isPreview ? STATE_TICK[q.state] : "";
              const barTone = spec
                ? `nav-hl-tone-${spec.tone}`
                : isPinned
                  ? "nav-hl-tone-accent"
                  : stateTone || (emphasized ? "bg-ink" : isPreview ? "bg-ink-2" : "bg-ink-3");
              const barWidth = !spec && isPinned ? Math.max(geom.width, 14) : geom.width;
              const barHeight = !spec && isPinned ? Math.max(geom.height, 2) : geom.height;
              const barOpacity = !spec && !isPinned && !emphasized && !isPreview
                ? q?.state === "pending" ? geom.opacity * M.pendingOpacity : q?.state === "running" || q?.state === "unread" ? Math.max(geom.opacity, M.stateOpacity) : geom.opacity
                : isPinned ? 1 : geom.opacity;
              return (
                <button
                  key={tick.id}
                  type="button"
                  data-tick={i}
                  tabIndex={-1}
                  aria-label={ariaLabel}
                  data-question-state={q?.state}
                  data-question-follow={q?.follows ? "" : undefined}
                  data-nav-pinned={isPinned ? "true" : undefined}
                  data-highlight-primary={geom.primary ?? undefined}
                  data-highlight-origin={tick.origin ?? undefined}
                  aria-current={isCurrent ? "true" : undefined}
                  aria-describedby={tick.id === previewTick?.id ? previewId : undefined}
                  className={cx("relative flex w-full items-center", !isLeft && "flex-row-reverse", tick.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                  style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset + 3 } : { height: plan.pitch, paddingRight: M.tickInset + 3 }}
                  onMouseEnter={() => { if (!touch && !drag.current) pick(tick.id); }}
                  onClick={(e) => {
                    if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                    void jump(tick.id);
                  }}
                >
                  {geom.showActiveBar && <span aria-hidden data-nav-active-bar className="nav-hl-active-bar" />}
                  {spec ? (
                    <span
                      aria-hidden
                      data-nav-shape={spec.shape}
                      className={cx("nav-hl-shape", `nav-hl-shape-${spec.tone}`)}
                    >
                      <HighlightShapeGlyph shape={spec.shape} size={5} />
                    </span>
                  ) : isPinned && (
                    <span aria-hidden data-nav-pin-mark className="nav-hl-shape nav-hl-shape-accent">
                      <Icon name="pin" size={6} stroke={2.2} className="fill-current" />
                    </span>
                  )}
                  <span
                    aria-hidden
                    data-nav-mark={geom.state}
                    data-nav-dashed={geom.dashed ? "true" : undefined}
                    className={cx("nav-hl-bar", barTone, geom.dashed && "nav-hl-bar-dashed")}
                    style={{
                      width: barWidth,
                      height: barHeight,
                      opacity: barOpacity,
                    }}
                  />
                  {spec && isPinned && <span aria-hidden data-nav-pin-overlay className="nav-pin-overlay-dot" />}
                  {geom.starOverlay && <span aria-hidden data-nav-star-overlay className="nav-hl-star-dot" />}
                  {!spec && !isPinned && q?.state === "unread" && <span aria-hidden data-question-dot className={cx("absolute top-1/2 -translate-y-1/2 rounded-full bg-red", isLeft ? "left-0" : "right-0")} style={{ width: M.dotSize, height: M.dotSize }} />}
                </button>
              );
            })}
          </div>
        </div>
      )}

      {highlights && overflowInfo && overflowInfo.belowCount > 0 && overflowInfo.nearestBelowId && (
        <button
          type="button"
          data-nav-overflow="below"
          className="nav-hl-overflow pointer-events-auto mt-1"
          aria-label={t("chat-navrail.overflow_below", { count: overflowInfo.belowCount })}
          title={t("chat-navrail.overflow_below", { count: overflowInfo.belowCount })}
          onClick={() => {
            const targetId = overflowInfo.nearestBelowId!;
            const idx = displayPositions.get(targetId);
            if (idx !== undefined) reveal(idx);
            pick(targetId, "pointer");
            void jump(targetId);
          }}
        >
          <span aria-hidden>▼</span>
          <span>{overflowInfo.belowCount}</span>
        </button>
      )}

      {showControls && slotResult.compressible && filter === "all" && (
        <button
          type="button"
          data-nav-lod-toggle
          className="nav-hl-lod pointer-events-auto"
          aria-label={t(forceAllLod ? "chat-navrail.lod_switch_compressed" : "chat-navrail.lod_switch_all")}
          title={t(forceAllLod ? "chat-navrail.lod_switch_compressed" : "chat-navrail.lod_switch_all")}
          onClick={() => {
            setForceAllLod((v) => !v);
            setTrackTop(0);
          }}
        >
          {t(forceAllLod ? "chat-navrail.lod_all" : "chat-navrail.lod_compressed")}
        </button>
      )}

      {!filterOpen && previewTick && (
        <div
          ref={card}
          id={previewId}
          data-nav-preview
          data-nav-rail-preview
          className="pointer-events-auto absolute z-20"
          // The card opens toward the transcript; padding connects its hit box to the rail without a timer or an
          // unhoverable gap.
          style={isLeft ? { left: M.width, width: previewWidth, paddingLeft: M.previewGap } : { right: M.width, width: previewWidth, paddingRight: M.previewGap }}
        >
          <div data-nav-preview-surface className="overflow-hidden rounded-nav-preview border border-line bg-surface shadow-nav-preview" style={{ maxHeight: railHeight, padding: M.previewPadding }}>
            {highlights && previewTick.origin && (
              <div data-nav-preview-origin className="nav-hl-origin">
                <span>{highlightOriginLabel(previewTick.origin) ?? previewTick.origin}</span>
              </div>
            )}
            {previewTick.pin && (
              <div data-nav-preview-pin className="nav-preview-pin">
                <span data-nav-preview-pin-badge className="nav-preview-pin-badge">
                  <Icon name="pin" size={11} className="shrink-0 fill-current" />
                  <span>
                    {previewTick.pin.count > 1
                      ? t("chat-navrail.pinned_anchor_count", { count: previewTick.pin.count })
                      : t("chat-navrail.pinned_anchor")}
                  </span>
                </span>
                <p data-nav-preview-pin-excerpt className="nav-preview-pin-excerpt">
                  {previewTick.pin.excerpt}
                </p>
              </div>
            )}
            {isCommentOnly ? (
              <>
                <div className="nav-preview-comment-head">
                  <span data-nav-preview-comment-badge className="nav-preview-comment-badge">
                    <Icon name="chat" size={11} className="shrink-0" />
                    <span>{t("chat-navrail.comment_count", { count: previewComments.length })}</span>
                  </span>
                  {previewMark && <p data-nav-preview-state className="max-w-1/2 shrink-0 truncate text-xs text-ink-3">{previewMark.follows ? t("chat-navrail.follow_state", { state: stateWord(previewMark.state) }) : stateWord(previewMark.state)}</p>}
                  {previewStar && (
                    <button
                      type="button"
                      data-nav-preview-star
                      aria-pressed={previewStar.starred}
                      aria-busy={previewStar.pending || undefined}
                      aria-label={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                      title={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                      disabled={previewStar.pending || previewStar.disabled}
                      className="nav-hl-star-btn ml-auto"
                      onClick={(e) => {
                        e.stopPropagation();
                        previewStar.toggle();
                      }}
                    >
                      <Icon name="star" size={13} className={previewStar.starred ? "fill-current" : undefined} />
                    </button>
                  )}
                </div>
                {previewComments.length === 1 ? (
                  <p data-nav-preview-title className="nav-preview-comment-primary">{previewComments[0]}</p>
                ) : (
                  <div data-nav-preview-comments className="nav-preview-comments nav-preview-comments-solo">
                    <div className="nav-preview-comment-list">
                      {previewComments.slice(0, 2).map((note, idx) => (
                        <div key={idx} data-nav-preview-comment-item className="nav-preview-comment-item">
                          <span aria-hidden className="nav-preview-comment-index">{idx + 1}</span>
                          <p data-nav-preview-title={idx === 0 ? "" : undefined} className={cx("nav-preview-comment-text nav-preview-comment-clamp-1", idx === 0 && "nav-preview-comment-text-lead")}>{note}</p>
                        </div>
                      ))}
                    </div>
                    {previewComments.length > 2 && (
                      <p data-nav-preview-comment-more className="nav-preview-comment-more">{t("chat-navrail.comment_more", { count: previewComments.length - 2 })}</p>
                    )}
                  </div>
                )}
              </>
            ) : (
              <>
                {(previewTitle || previewMark || previewStar) && (
                  <div className="flex items-center gap-2">
                    {previewTitle && <p data-nav-preview-title className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">{previewTitle}</p>}
                    {previewMark && <p data-nav-preview-state className="max-w-1/2 shrink-0 truncate text-xs text-ink-3">{previewMark.follows ? t("chat-navrail.follow_state", { state: stateWord(previewMark.state) }) : stateWord(previewMark.state)}</p>}
                    {previewStar && (
                      <button
                        type="button"
                        data-nav-preview-star
                        aria-pressed={previewStar.starred}
                        aria-busy={previewStar.pending || undefined}
                        aria-label={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                        title={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                        disabled={previewStar.pending || previewStar.disabled}
                        className={cx("nav-hl-star-btn shrink-0", !previewTitle && !previewMark && "ml-auto")}
                        onClick={(e) => {
                          e.stopPropagation();
                          previewStar.toggle();
                        }}
                      >
                        <Icon name="star" size={13} className={previewStar.starred ? "fill-current" : undefined} />
                      </button>
                    )}
                  </div>
                )}
                {hasPreviewComments && (
                  <div data-nav-preview-comments className="nav-preview-comments">
                    <div className="nav-preview-comment-head">
                      <span data-nav-preview-comment-badge className="nav-preview-comment-badge">
                        <Icon name="chat" size={11} className="shrink-0" />
                        <span>{t("chat-navrail.comment_count", { count: previewComments.length })}</span>
                      </span>
                      {previewComments.length > 2 && (
                        <span data-nav-preview-comment-more className="nav-preview-comment-more">{t("chat-navrail.comment_more", { count: previewComments.length - 2 })}</span>
                      )}
                    </div>
                    {previewComments.length === 1 ? (
                      <p data-nav-preview-comment-item className="nav-preview-comment-text nav-preview-comment-clamp-2">{previewComments[0]}</p>
                    ) : (
                      <div className="nav-preview-comment-list">
                        {previewComments.slice(0, 2).map((note, idx) => (
                          <div key={idx} data-nav-preview-comment-item className="nav-preview-comment-item">
                            <span aria-hidden className="nav-preview-comment-index">{idx + 1}</span>
                            <p className="nav-preview-comment-text nav-preview-comment-clamp-1">{note}</p>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </>
            )}
            {highlights && <HighlightMarkPills marks={previewTick.marks} max={3} />}
            {previewTick.answerExcerpt && <p data-nav-preview-excerpt className={cx("line-clamp-3 break-words text-sm leading-relaxed text-ink-2", Boolean(previewTitle || hasPreviewComments || previewMark || (highlights && previewTick.marks?.length)) && "mt-2")}>{previewTick.answerExcerpt}</p>}
            {previewRead?.loading && <p data-nav-preview-loading role="status" className="mt-2 text-sm text-ink-3">{t("chat-navrail.loading_preview")}</p>}
          </div>
        </div>
      )}

      {highlights && !filterOpen && previewBucket && (
        <div
          ref={card}
          id={previewId}
          data-nav-preview
          data-nav-rail-preview
          data-nav-bucket-preview
          className="pointer-events-auto absolute z-20"
          style={isLeft ? { left: M.width, width: previewWidth, paddingLeft: M.previewGap } : { right: M.width, width: previewWidth, paddingRight: M.previewGap }}
        >
          <div data-nav-preview-surface className="overflow-hidden rounded-nav-preview border border-line bg-surface shadow-nav-preview" style={{ maxHeight: railHeight, padding: M.previewPadding }}>
            <p data-nav-preview-title className="text-sm font-semibold text-ink">
              {t("chat-navrail.bucket_range", { start: previewBucket.startOrdinal, end: previewBucket.endOrdinal, count: previewBucket.count })}
            </p>
            <p className="mt-1 text-xs text-ink-3">{t("chat-navrail.bucket_hint")}</p>
            <div className="nav-hl-bucket-actions">
              <button
                type="button"
                data-nav-bucket-expand
                className="nav-hl-bucket-expand"
                onClick={() => {
                  const key = bucketRunKey(previewBucket.id);
                  setExpandedBuckets((prev) => {
                    const next = new Set(prev);
                    next.add(key);
                    return next;
                  });
                  dismissPreview();
                }}
              >
                {t("chat-navrail.bucket_expand")}
              </button>
            </div>
          </div>
        </div>
      )}
    </nav>
  );
}
