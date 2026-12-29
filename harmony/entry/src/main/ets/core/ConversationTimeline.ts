import {
  compareClocks, compareIDs, compareTimelineCardTimes, loadedFrom, positive, timelineAnchors, timelineMessages, visibleAnchors
} from './TimelineCoordinates.ts';
import type { AnchorPoint, TimelineCard, TimelineClock, TimelineEntry, TimelineMessage, VisibleMessage } from './TimelineCoordinates';
import type { TranscriptItem } from './Domain';
import { TimelineRewind, remoteTailRewrite } from './TimelineRewind.ts';
import type { TimelineRewrite } from './TimelineRewind';

export { compareTimelineCardTimes, timelineFeedCard, timelineMessages } from './TimelineCoordinates.ts';
export type { TimelineCard, TimelineEntry, TimelineMessage, TimelineProjection } from './TimelineCoordinates';
export type { TimelineRewrite } from './TimelineRewind';

export interface TimelineFrame {
  timeline?: ConversationCausality;
  anchors?: ReadonlyMap<string, AnchorPoint>;
  readonly anchorWindowLimit?: number;
  readonly history?: string;
  readonly ownerTarget?: string;
  readonly pendingReplacement?: string;
  ready?: boolean;
  readonly authoritative?: boolean;
  readonly error?: boolean;
  readonly hasMore?: boolean;
  /** When the oldest loaded item happened. While `hasMore`, a card from before it waits for its page. */
  earliest?: number;
  readonly beforeClear?: boolean;
  readonly causal?: boolean;
  /** Explicit receipt events when available; otherwise resolve from the visible projection. */
  readonly resolved?: ReadonlySet<string>;
  /** The contract replay names its settled cards. A live frame has none, and places cards without an anchor by time. */
  readonly settled?: ReadonlySet<string>;
  readonly rewrite?: TimelineRewrite;
  /** Minimum retained effective coordinate. Wire callers instead use observeClear(exclusive). */
  readonly clearFloor?: number;
}

interface Ordered {
  readonly clock: TimelineClock;
  readonly seq: number;
  readonly rank: number;
  readonly order: number;
  readonly entry: TimelineEntry;
}

function messageEntry(id: string): TimelineEntry { return { id: 'message:' + id, messageId: id, cardId: '' }; }
function cardEntry(id: string): TimelineEntry { return { id: 'feed:' + id, messageId: '', cardId: id }; }

function byTurn(a: Ordered, b: Ordered): number {
  return a.seq - b.seq || a.rank - b.rank || compareClocks(a.clock, b.clock) ||
    (a.rank < 2 && b.rank < 2 ? a.order - b.order : compareIDs(a.clock.id, b.clock.id));
}

function orderIfNeeded(rows: Ordered[]): void {
  for (let i = 1; i < rows.length; i++) {
    if (byTurn(rows[i - 1], rows[i]) > 0) {
      rows.sort(byTurn);
      return;
    }
  }
}

/** When each row's exchange began, for the rows that open one. */
function exchangeStarts(rows: readonly Ordered[]): (TimelineClock | undefined)[] {
  let current: string | undefined;
  return rows.map((row: Ordered): TimelineClock | undefined => {
    if (row.rank === 2) return undefined;
    const opening = row.rank === 1 ? (row.clock as TimelineMessage).opening : undefined;
    const opens = row.rank === 0 || (!!opening && opening.id !== current);
    if (row.rank === 0 || opening) current = opening?.id;
    const start = opening ?? row.clock;
    return opens && (start.at > 0 || positive(start.atNs)) ? start : undefined;
  });
}

/** No invented anchors. A card without one goes by its time, at the end of the exchange it was written in: after the
 * complete streamed answer, before whatever opened the next exchange. */
function weaveByTime(rows: readonly Ordered[], cards: TimelineCard[]): TimelineEntry[] {
  cards.sort(compareTimelineCardTimes);
  const starts = exchangeStarts(rows);
  const next: (TimelineClock | undefined)[] = [];
  for (let i = rows.length - 1; i >= 0; i--) next[i] = starts[i] ?? next[i + 1];
  // A bubble still being sent has this device's clock. No card goes below it before its message is back.
  let sent = rows.length;
  while (sent > 0 && (rows[sent - 1].clock as TimelineMessage).echoOf) sent--;
  const entries: TimelineEntry[] = [];
  let cursor = 0;
  const place = (before: (card: TimelineCard) => boolean): void => {
    while (cursor < cards.length && before(cards[cursor])) entries.push(cardEntry(cards[cursor++].id));
  };
  rows.forEach((row: Ordered, index: number): void => {
    const start = starts[index], bound = next[index];
    if (index === sent) place((): boolean => true);
    else if (start) place((card: TimelineCard): boolean => compareClocks(card, start) < 0);
    else if (row.rank === 2) {
      place((card: TimelineCard): boolean => compareTimelineCardTimes(card, row.clock) < 0 &&
        (!bound || compareClocks(card, bound) < 0));
    }
    entries.push(row.entry);
  });
  place((): boolean => true);
  return entries;
}

function causalCard(card: TimelineCard): boolean {
  return !!(card.afterItemId || card.turnId || positive(card.causalEpoch) || positive(card.causalSeq));
}

function uniqueCards(cards: readonly TimelineCard[]): TimelineCard[] {
  const unique = new Map<string, TimelineCard>();
  for (const card of cards) if (card.id) unique.set(card.id, card);
  return Array.from(unique.values());
}

const ANCHOR_LIMIT = 512;
const ACTIVE_LIMIT = 2000;
// One viewport only, including tool-result aliases. Larger projections are rendered but never retained.
const VIEWPORT_ID_LIMIT = 16384;

/** One instance per feed owner and conversation. Only bounded IDs and coordinates survive a projection. */
export class ConversationCausality {
  private limit: number;
  private branch?: TimelineRewind;
  private history = '';
  private before: AnchorPoint[] = [];
  private liveAnchors = new Set<string>();
  private lastCount = 0;
  private lastPending = false;
  private floor = 0;
  private floorTime = 0;
  private floorIsWire = false;
  private held = new Set<string>();
  private deferred = new Map<string, TimelineCard>();
  private resolved = new Set<string>();
  private settled = new Map<string, number>();
  private cards: TimelineCard[] = [];
  private staged?: TimelineRewrite;
  private stagedPending = false;
  private revision = 0;
  private observedEpoch = 0;
  private rewrites = 0;

  private readonly onRewrite?: (priorEpoch: number) => void;

  constructor(limit: number = ANCHOR_LIMIT, onRewrite?: (priorEpoch: number) => void) {
    this.onRewrite = onRewrite;
    this.limit = Math.min(positive(limit) || ANCHOR_LIMIT, ANCHOR_LIMIT);
  }

  get heldIds(): ReadonlySet<string> { return this.held; }
  get deferredIds(): Iterable<string> { return this.deferred.keys(); }
  get anchorWindow(): ReadonlySet<string> { return this.branch?.window || new Set<string>(); }
  get version(): number { return this.revision; }
  get rewriteRevision(): number { return this.rewrites; }

  /** Snapshot the bounded pre-clear tail before advanceFloor releases it. Card sequences
   * belong to a different counter. Only known transcript identities can test this floor. */
  clearedAnchors(exclusive?: number): ReadonlySet<string> {
    const removed = new Set<string>();
    for (const point of this.before) {
      if (exclusive !== undefined && (positive(point.nodeSeq) || point.seq) > exclusive) continue;
      removed.add(point.id);
      if (point.turnId) removed.add(point.turnId);
    }
    return removed;
  }

  private advanceFloor(minimum: number, time: number, wire: boolean): void {
    if (minimum <= this.floor && time <= this.floorTime) return;
    this.revision++;
    this.floor = Math.max(this.floor, minimum);
    this.floorTime = Math.max(this.floorTime, time);
    this.floorIsWire = wire;
    this.observedEpoch = 0;
    this.branch = undefined;
    this.staged = undefined;
    this.before = [];
    this.liveAnchors.clear();
    this.history = '';
    this.held.clear();
    this.deferred.clear();
    this.resolved.clear();
    this.settled.clear();
    this.cards = [];
  }

  observeClear(exclusive: number | undefined, atMs?: number, companion: boolean = false): void {
    const inclusive = exclusive !== undefined && Number.isSafeInteger(exclusive) && exclusive >= 0 ? exclusive + 1 : 0;
    if (companion) {
      this.revision++;
      this.floor = Math.max(this.floor, inclusive);
      this.floorTime = Math.max(this.floorTime, positive(atMs));
      this.floorIsWire = true;
      return;
    }
    this.advanceFloor(inclusive, positive(atMs), true);
  }

  rewind(toTurn: number, removedItemIds: readonly string[], removedTurnIds: readonly string[],
    pending: boolean, replacementCardIds: readonly string[] = [], epoch?: number): void {
    this.revision++;
    this.staged = { toTurn, removedItemIds, removedTurnIds, replacementCardIds, epoch };
    this.stagedPending = pending;
  }

  isRetired(card: TimelineCard): boolean {
    return this.branch?.classify(card, this.liveAnchors) === 'retire';
  }

  /** The feed supplies the complete merged page, including cards currently hidden by the display policy. */
  syncCards(cards: readonly TimelineCard[]): void {
    this.revision++;
    this.cards = cards.slice(-ACTIVE_LIMIT);
  }

  /** A chat with no activity still needs a small pre-rewrite tail for late catch-up. */
  observeEmpty(raw: readonly TranscriptItem[], frame: TimelineFrame): boolean {
    if (this.floor || this.branch || this.staged) return false;
    if (!frame.authoritative || !frame.history || frame.error) return true;
    this.revision++;
    const changed = !!this.history && frame.history !== this.history;
    this.updateBranch(frame, timelineAnchors(raw, changed ? 0 : Math.max(0, raw.length - this.limit)), []);
    return true;
  }

  private updateBranch(frame: TimelineFrame, snapshot: ReadonlyMap<string, AnchorPoint>, cards: TimelineCard[]): void {
    if (frame.beforeClear || (frame.authoritative ?? frame.ready) === false || frame.error) return;
    const pending = this.staged ? this.stagedPending : !!frame.hasMore;
    let edit = frame.rewrite || this.staged;
    this.staged = undefined;
    if (!edit && this.history && !frame.history) {
      if (this.branch && this.deferred.size > 0) this.branch.reconcile(snapshot, pending, this.deferred, cards);
      return;
    }
    if (!edit && frame.history && this.history && this.history !== frame.history) {
      edit = remoteTailRewrite(this.before, snapshot, pending);
      // The first page may be entirely newer than our saved window. Keep the old
      // comparison boundary until catch-up supplies an overlap or history is exhausted.
      const tail = this.before[this.before.length - 1];
      if (!edit && tail && pending && !snapshot.has(tail.id)) return;
    }
    if (frame.history) this.history = frame.history;
    const items = Array.from(snapshot.values()).slice(-this.limit);
    const changed = this.lastCount !== snapshot.size || this.lastPending !== pending ||
      items.some((item, i) => this.before[i]?.id !== item.id || this.before[i]?.seq !== item.seq ||
        this.before[i]?.turnId !== item.turnId);
    if (edit) {
      this.rewrites++;
      this.branch = new TimelineRewind(this.limit, this.branch, edit, this.before, pending, this.observedEpoch);
      this.settled.clear();
      for (const id of edit.replacementCardIds || []) {
        this.resolved.delete(id);
      }
    }
    if (this.branch && (edit || changed || this.deferred.size > 0)) {
      this.branch.reconcile(snapshot, pending, this.deferred, cards);
    }
    this.before = items;
    const nextLive = new Set<string>();
    for (const item of snapshot.values()) {
      if (nextLive.size >= VIEWPORT_ID_LIMIT) break;
      nextLive.add(item.id);
      if (item.turnId && nextLive.size < VIEWPORT_ID_LIMIT) nextLive.add(item.turnId);
    }
    this.liveAnchors = nextLive;
    this.lastCount = snapshot.size;
    this.lastPending = pending;
    if (edit && this.onRewrite) {
      // The manager may also archive unanchored rows by position. This frame
      // was built from the old feed. Revalidate from the head before painting it.
      cards.length = 0;
      this.onRewrite(this.observedEpoch);
    }
  }

  project(messages: readonly TimelineMessage[], activities: readonly TimelineCard[], frame: TimelineFrame): TimelineEntry[] {
    this.revision++;
    if (frame.clearFloor) this.advanceFloor(frame.clearFloor, 0, false);
    const cards = uniqueCards(activities);
    const causal = frame.causal ?? (cards.some(causalCard) || !!this.branch);
    const rows: Ordered[] = [];
    const visible = new Map<string, number>();
    const clipped = new Map<string, number>();
    let maximum = 0;
    const distinct = frame.anchors ? undefined : new Map<string, TimelineMessage>();
    if (distinct) for (const item of messages) if (item.id) distinct.set(item.id, item);
    for (const message of distinct ? distinct.values() : messages) {
      const seq = positive(message.causalSeq) || positive(message.turn);
      // A held row has its own server time; it cannot borrow a later
      // user's turn. The editor separately verifies the replacement history.
      if (message.held && this.floorIsWire && this.floorTime && message.at <= this.floorTime) continue;
      const transient = this.floorIsWire && message.echoOf && (message.replacement || message.at >= this.floorTime);
      if (seq < this.floor && !transient) {
        if (!message.echoOf) clipped.set(message.itemId || message.id, seq);
        continue;
      }
      const rank = message.role === 'user' ? 0 : 1;
      if (!rank && !message.echoOf) maximum = Math.max(maximum, seq);
      if (!message.echoOf) {
        visible.set(message.itemId || message.id, seq);
        if (message.covered) for (const id of message.covered) visible.set(id, frame.anchors?.get(id)?.seq || seq);
      }
      rows.push({ clock: message, seq, rank, order: rows.length, entry: messageEntry(message.id) });
    }
    if (causal && !frame.anchors) orderIfNeeded(rows);
    const snapshot = new Map<string, AnchorPoint>();
    if (!frame.anchors) {
      for (const row of rows) {
        const message = row.clock as TimelineMessage;
        if (message.echoOf) continue;
        const id = message.itemId || message.id;
        snapshot.set(id, { id, seq: row.seq, turnId: message.turnId || '' });
      }
    } else if (this.floor) {
      for (const item of frame.anchors.values()) if (item.seq >= this.floor) snapshot.set(item.id, item);
    }
    this.updateBranch(frame, this.floor ? snapshot : frame.anchors ?? snapshot, cards);
    const timed: TimelineCard[] = [];
    let anchored = false;
    // Its page can still load, with the anchor if it has one.
    const waits = (card: TimelineCard): boolean => !!frame.hasMore && card.at > 0 && card.at < positive(frame.earliest);
    const held = new Set<string>(), resolved = new Set<string>(), settled = new Map<string, number>();
    const deferred = new Map<string, TimelineCard>();
    const retired: string[] = [];
    const liveVisible: ReadonlySet<string> | undefined =
      !frame.beforeClear && (frame.authoritative ?? frame.ready) !== false && !frame.error ? this.liveAnchors : undefined;
    for (const card of this.cards) {
      this.observedEpoch = Math.max(this.observedEpoch, positive(card.causalEpoch));
      if (this.branch?.classify(card, liveVisible) === 'retire') retired.push(card.id);
    }
    for (const card of cards) {
      this.observedEpoch = Math.max(this.observedEpoch, positive(card.causalEpoch));
      const id = card.id;
      if (!(frame.causal ?? causalCard(card))) {
        if (!waits(card)) timed.push(card);
        continue;
      }
      const verdict = this.branch?.classify(card, liveVisible);
      if (verdict === 'retire') { retired.push(id); continue; }
      if (verdict === 'defer') {
        if (deferred.size < ACTIVE_LIMIT) deferred.set(id, card);
        if (held.size < ACTIVE_LIMIT) held.add(id);
        continue;
      }
      const anchor = card.afterItemId || '';
      if (!anchor && !frame.settled) {
        if (!this.floorIsWire && this.floor > positive(card.causalSeq)) continue;
        if (!(frame.ready || frame.authoritative || frame.error)) {
          if (held.size < ACTIVE_LIMIT) held.add(id);
        } else if (!waits(card)) timed.push(card);
        continue;
      }
      anchored = true;
      const target = visible.get(anchor);
      const prior = this.branch?.replacement(id) || this.deferred.has(id) || this.resolved.has(id);
      // Never jump back across a user after a terminal fallback. A confirmed
      // rewrite starts a fresh placement epoch and may legitimately move it.
      const watermark = this.settled.get(id) || 0;
      const isResolved = target !== undefined && target >= watermark && (prior || !frame.resolved || frame.resolved.has(id));
      if (!isResolved && waits(card)) {
        // A failed turn at the end is no reason to draw it there.
        if (this.settled.has(id)) settled.set(id, watermark);
        if (held.size < ACTIVE_LIMIT) held.add(id);
        continue;
      }
      const canSettle = frame.error || (frame.ready && (!anchor || !frame.hasMore));
      const isSettled = !isResolved && (this.settled.has(id) || (frame.settled ? frame.settled.has(id) : canSettle));
      // An on-wire feed counter and a node clear floor are unrelated. Only a known node
      // anchor may clip a wire card here. Feed clear epochs are handled by the feed owner.
      const known = anchor ? frame.anchors?.get(anchor)?.seq ?? clipped.get(anchor) ?? target : undefined;
      const effective = isSettled ? maximum : known ?? positive(card.causalSeq);
      if (this.floor > 0 && ((known !== undefined && known < this.floor) || (!this.floorIsWire && effective < this.floor))) continue;
      if (isResolved) {
        if (resolved.size < ACTIVE_LIMIT) resolved.add(id);
      } else if (isSettled) {
        if (settled.size < ACTIVE_LIMIT) settled.set(id, Math.max(watermark, maximum));
      } else {
        if (held.size < ACTIVE_LIMIT) held.add(id);
        continue;
      }
      rows.push({ clock: card, seq: isResolved ? target : maximum, rank: 2, order: rows.length, entry: cardEntry(id) });
    }
    this.branch?.finish(retired);
    this.held = held;
    this.deferred = deferred;
    this.resolved = resolved;
    this.settled = settled;
    if (causal && anchored) orderIfNeeded(rows);
    return weaveByTime(rows, timed);
  }
}

export function mergeConversationTimeline(messages: readonly TimelineMessage[], cards: readonly TimelineCard[],
  frame: TimelineFrame = {}): TimelineEntry[] {
  if (!frame.timeline) frame.timeline = new ConversationCausality(frame.anchorWindowLimit);
  return frame.timeline.project(messages, cards, frame);
}

/** One active view only. A live preview replaces the last ChatMessage on every token.
 * Cache the order, never the message bodies. Raw revision, card clocks, read status,
 * owner, and the displayed shape (including pending bubbles) independently invalidate it. */
export class TimelineViewport {
  private source?: ConversationCausality;
  private generation = -1;
  private revision = -1;
  private flags = '';
  private cards: readonly TimelineCard[] = [];
  private lines: readonly TimelineMessage[] = [];
  private order: TimelineEntry[] = [];

  private sameRows(display: readonly VisibleMessage[]): boolean {
    if (this.lines.length !== display.length) return false;
    for (let i = 0; i < display.length; i++) {
      const previous = this.lines[i], current = display[i];
      if (previous.id !== current.id || previous.role !== current.role || previous.at !== current.at ||
        previous.itemId !== (current.itemId || current.id) || previous.echoOf || current.localOperation || current.held) return false;
      const anchors = visibleAnchors(current);
      if (previous.covered?.length !== anchors?.length) return false;
      if (anchors && previous.covered) {
        for (let j = 0; j < anchors.length; j++) if (previous.covered[j] !== anchors[j]) return false;
      }
    }
    return true;
  }

  private sameCards(cards: readonly TimelineCard[]): boolean {
    if (this.cards.length !== cards.length) return false;
    for (let i = 0; i < cards.length; i++) {
      const a = this.cards[i], b = cards[i];
      if (a.id !== b.id || a.afterItemId !== b.afterItemId || a.turnId !== b.turnId ||
        a.causalSeq !== b.causalSeq || a.causalEpoch !== b.causalEpoch || compareClocks(a, b) !== 0) return false;
    }
    return true;
  }

  render(display: readonly VisibleMessage[], raw: readonly TranscriptItem[], cards: readonly TimelineCard[],
    frame: TimelineFrame, revision: number): TimelineEntry[] {
    const source = frame.timeline;
    if (!cards.length && (!source || source.observeEmpty(raw, frame))) {
      this.clear();
      return display.map(message => messageEntry(message.id));
    }
    const dynamic = !!(frame.rewrite || frame.resolved || frame.settled);
    const flags = JSON.stringify([frame.history, frame.ready, frame.authoritative, frame.error, frame.hasMore,
      frame.pendingReplacement, frame.ownerTarget, frame.clearFloor, frame.beforeClear, frame.causal]);
    if (!dynamic && source && this.source === source && this.generation === source.version && revision === this.revision &&
      flags === this.flags && this.sameCards(cards) && this.sameRows(display)) return this.order;
    const projection = timelineMessages(display, raw, frame.ownerTarget, frame.pendingReplacement, !frame.hasMore);
    frame.anchors = projection.anchors;
    if (frame.hasMore) frame.earliest = loadedFrom(raw);
    if (projection.waitingForEcho) frame.ready = false;
    const order = mergeConversationTimeline(projection.messages, cards, frame);
    let identities = display.length;
    for (const row of projection.messages) identities += row.covered?.length || 0;
    if (!dynamic && source && revision >= 0 && identities <= VIEWPORT_ID_LIMIT && cards.length <= ACTIVE_LIMIT) {
      this.source = source;
      this.generation = source.version;
      this.revision = revision;
      this.flags = flags;
      this.cards = cards;
      this.lines = projection.messages;
      this.order = order;
    } else this.clear();
    return order;
  }

  private clear(): void {
    if (!this.source) return;
    this.source = undefined;
    this.cards = [];
    this.lines = [];
    this.order = [];
  }
}

export interface TimelineRowIdentity { readonly id: string; }

interface MessageIdentity { readonly id: string; readonly itemId?: string; }

interface IndexedTimelineRow extends TimelineRowIdentity {
  readonly readingId: string;
  readonly message?: MessageIdentity;
}

type PositionKind = 'line' | 'reading' | 'message';

/** First visible row for each form of a navigation target in the reconciled list. */
export class TimelinePositionIndex {
  private rows?: readonly IndexedTimelineRow[];
  private revision: number = -1;
  private count: number = -1;
  private positions: Map<string, number> = new Map<string, number>();

  private remember(kind: PositionKind, id: string | undefined, index: number): void {
    if (!id) return;
    const key = kind + ':' + id;
    if (!this.positions.has(key)) this.positions.set(key, index);
  }

  get(rows: readonly IndexedTimelineRow[], revision: number, kind: PositionKind, id: string): number {
    if (!id) return -1;
    if (rows !== this.rows || revision !== this.revision || rows.length !== this.count) {
      this.positions.clear();
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        this.remember('line', row.id, i);
        this.remember('reading', row.readingId, i);
        this.remember('message', row.message?.itemId, i);
        this.remember('message', row.message?.id, i);
      }
      this.rows = rows;
      this.revision = revision;
      this.count = rows.length;
    }
    return this.positions.get(kind + ':' + id) ?? -1;
  }
}

// Limit positional arguments when a long cached history is opened in one pass.
function insertTimelineRange<T>(current: T[], at: number, next: readonly T[], start: number, end: number): void {
  const chunk = 2048;
  for (let i = start; i < end; i += chunk) {
    current.splice(at + i - start, 0, ...next.slice(i, Math.min(i + chunk, end)));
  }
}

// Reuse overlapping slots, then resize once at the edge of the range. In a
// bulk reorder that edge is the array tail, so no retained suffix moves twice.
function replaceTimelineRange<T>(current: T[], at: number, remove: number, rows: readonly T[], start: number, end: number): void {
  const count = end - start;
  const overlap = Math.min(remove, count);
  for (let i = 0; i < overlap; i++) {
    if (current[at + i] !== rows[start + i]) current[at + i] = rows[start + i];
  }
  if (remove > count) current.splice(at + count, remove - count);
  else if (count > remove) insertTimelineRange(current, at + remove, rows, start + remove, end);
}

/** Update native Repeat/List in place; return whether its rows changed. */
export function reconcileTimelineRows<T extends TimelineRowIdentity>(current: T[], next: readonly T[], same: (a: T, b: T) => boolean = (a, b) => a === b): boolean {
  let changed = false;
  let start = 0;
  while (start < current.length && start < next.length && current[start].id === next[start].id) {
    if (!same(current[start], next[start])) { current[start] = next[start]; changed = true; }
    start++;
  }
  if (start === current.length || start === next.length) {
    if (current.length === next.length) return changed;
    replaceTimelineRange(current, start, current.length - start, next, start, next.length);
    return true;
  }

  // Index from the tail so pop() consumes duplicate IDs in original display order.
  const byId = new Map<string, number[]>();
  for (let i = current.length - 1; i >= start; i--) {
    const id = current[i].id;
    const positions = byId.get(id);
    if (positions) positions.push(i);
    else byId.set(id, [i]);
  }

  const ordered: T[] = [];
  let firstOld = -1, firstNew = -1, retained = 0;
  let contiguous = true;
  for (let i = start; i < next.length; i++) {
    const row = next[i];
    const old = byId.get(row.id)?.pop();
    if (old === undefined) {
      ordered.push(row);
      continue;
    }
    if (retained === 0) { firstOld = old; firstNew = i; }
    else if (old !== firstOld + retained || i !== firstNew + retained) contiguous = false;
    retained++;
    ordered.push(same(current[old], row) ? current[old] : row);
  }

  const oldLength = current.length;
  if (contiguous && retained > 0) {
    // Keep the native anchor for a history prepend, live append or pruning at
    // either end of a retained run. Its rows only rebind for content changes.
    const before = firstNew - start;
    replaceTimelineRange(current, start, firstOld - start, ordered, 0, before);
    for (let i = 0; i < retained; i++) {
      if (current[firstNew + i] !== ordered[before + i]) current[firstNew + i] = ordered[before + i];
    }
    replaceTimelineRange(current, firstNew + retained, oldLength - firstOld - retained,
      ordered, before + retained, ordered.length);
  } else {
    replaceTimelineRange(current, start, oldLength - start, ordered, 0, ordered.length);
  }
  return true;
}
