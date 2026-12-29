import type { TranscriptItem, ToolTurnProjection } from './Domain';
import { parseFeedTimeMs } from './ConversationClear.ts';
import { isModelSwitch } from './ReplyModels.ts';

/** Wire fields are copied once. The retained timeline never owns raw transcript or card bodies. */
export interface TimelineClock {
  readonly id: string;
  readonly at: number;
  readonly atNs?: number;
  readonly subMs?: number;
}

export interface TimelineCard extends TimelineClock {
  readonly causalSeq?: number;
  readonly causalEpoch?: number;
  readonly afterItemId?: string;
  readonly turnId?: string;
}

export interface TimelineMessage extends TimelineClock {
  readonly role: string;
  readonly itemId?: string;
  readonly turnId?: string;
  readonly causalSeq?: number;
  /** What opened this row's exchange when no message did. */
  readonly opening?: TimelineClock;
  readonly turn?: number;
  readonly echoOf?: string;
  readonly held?: boolean;
  readonly replacement?: boolean;
  readonly covered?: readonly string[];
}

export interface TimelineEntry {
  readonly id: string;
  readonly messageId: string;
  readonly cardId: string;
}

export function positive(value: Object | undefined | null): number {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : 0;
}

function text(value: Object | undefined | null): string {
  return typeof value === 'string' ? value : '';
}

// Splitting milliseconds and the remainder avoids converting a 19-digit ISO instant into a double.
function fractionalNs(iso: string): number {
  const dot = iso.indexOf('.');
  if (dot < 0) return 0;
  const digits = iso.slice(dot + 1).match(/^\d{4,9}/);
  return digits ? Number(digits[0].padEnd(9, '0').slice(3)) : 0;
}

export function timelineFeedCard(raw: Record<string, Object>): TimelineCard {
  const iso = text(raw['at']);
  const millis = positive(parseFeedTimeMs(iso));
  return {
    id: text(raw['id']), at: millis || positive(raw['at_ms']),
    atNs: millis ? 0 : positive(raw['at_ns']), subMs: fractionalNs(iso),
    causalSeq: positive(raw['causal_seq']), causalEpoch: positive(raw['causal_epoch']),
    afterItemId: text(raw['after_item_id']), turnId: text(raw['turn_id'])
  };
}

export function compareIDs(left: string, right: string): number {
  return left === right ? 0 : (left < right ? -1 : 1);
}

export function compareClocks(a: TimelineClock, b: TimelineClock): number {
  const na = positive(a.atNs), nb = positive(b.atNs);
  const ma = na ? Math.floor(na / 1000000) : positive(a.at);
  const mb = nb ? Math.floor(nb / 1000000) : positive(b.at);
  if ((!na && !ma) !== (!nb && !mb)) return na || ma ? -1 : 1;
  return ma - mb || (na ? na % 1000000 : a.subMs || 0) - (nb ? nb % 1000000 : b.subMs || 0);
}

export function compareTimelineCardTimes(a: TimelineCard, b: TimelineCard): number {
  return compareClocks(a, b) || compareIDs(a.id, b.id);
}

export interface AnchorPoint {
  readonly id: string;
  readonly seq: number;
  readonly nodeSeq?: number;
  readonly turnId: string;
  readonly subMs?: number;
  readonly opening?: TimelineClock;
}

export interface VisibleMessage extends TimelineClock {
  readonly role: string;
  readonly itemId?: string;
  readonly imageIds?: readonly string[];
  readonly leadIds?: readonly string[];
  readonly processIds?: readonly string[];
  readonly work?: ToolTurnProjection;
  readonly localOperation?: string;
  readonly ownerTarget?: string;
  readonly held?: Object;
  readonly failed?: boolean;
}

export interface TimelineProjection {
  readonly messages: TimelineMessage[];
  readonly anchors: Map<string, AnchorPoint>;
  readonly waitingForEcho: boolean;
}

function itemClock(item: TranscriptItem): TimelineClock {
  const iso = text(item['ts']);
  return { id: item.id, at: positive(parseFeedTimeMs(iso)), subMs: fractionalNs(iso) };
}

/** When the oldest loaded item happened. */
export function loadedFrom(raw: readonly TranscriptItem[]): number {
  for (const item of raw) {
    const at = itemClock(item).at;
    if (at) return at;
  }
  return 0;
}

/** What a notice says about a compaction. '' is any other item, 'inside' one that names no reason to end the exchange. */
function compactionNotice(item: TranscriptItem): '' | 'inside' | 'ended' {
  if (item.kind !== 'notice' || item.wake || item.task) return '';
  const words = text(item.text).trim();
  if (words === '压缩上下文' || words.startsWith('Compacted while idle')) return 'ended'; // i18n-ignore: the hub's text for /compact
  const compact = item['compact'] as Record<string, Object> | undefined;
  const trigger = text(compact?.['trigger']);
  if (trigger === 'manual' || trigger === 'idle') return 'ended';
  const known = ['上下文已压缩', '已从压缩的上下文继续']; // i18n-ignore: canonical transcript notices
  return compact || known.includes(words) || words.startsWith('Compacted') ? 'inside' : '';
}

/** A call's result or picture, or the record of a turn's end: it belongs to earlier work, wherever it lands. */
function lateRecord(item: TranscriptItem): boolean {
  if (item.wake === true) return false;
  return item.kind === 'tool_result' || item.kind === 'turn_duration' ||
    (item.kind === 'image' && !!(item.tool_use_id || item.toolUseId));
}

/** Use node coordinates, never the feed counter. An answer and its folded work inherit the input turn, or that of
 * whatever opened their exchange when no message did (docs/protocol/protocol.md, "Exchanges"). The first row of a
 * `complete` transcript opens one whatever it is. */
export function timelineAnchors(raw: readonly TranscriptItem[], start: number = 0,
  complete: boolean = false): Map<string, AnchorPoint> {
  const anchors = new Map<string, AnchorPoint>();
  const from = Number.isFinite(start) ? Math.max(0, Math.trunc(start)) : 0;
  let turn = 0;
  let opening: TimelineClock | undefined;
  let ended = false, working = false, started = !complete;
  for (let i = from; i < raw.length; i++) {
    const item = raw[i];
    if (!item.id) continue;
    const explicit = positive(item['causal_seq']);
    const seq = positive(item.seq);
    const fold = item.kind === 'fold' && item.fold?.scope === 'background';
    const closes = item.kind === 'recap' || isModelSwitch(item) || fold;
    const input = item.role === 'user' && item.kind !== 'tool_result' && !item.tool_use_id && !item.toolUseId;
    const compaction = compactionNotice(item);
    const late = lateRecord(item);
    const work = !closes && !compaction && !late;
    if (input || item.wake === true || fold || (ended && work)) {
      turn = explicit || seq || turn + 1;
      opening = input ? undefined : itemClock(item);
      ended = false;
      working = true;
    }
    if (!started && !late) {
      started = true;
      if (!input) opening = itemClock(item);
    }
    if (work) working = true;
    // An automatic compaction ends nothing in the middle of work. With no work above it, it stands alone.
    if (closes || compaction === 'ended' || (compaction && !working)) {
      ended = true;
      working = false;
    }
    anchors.set(item.id, { id: item.id, seq: explicit || turn || seq, nodeSeq: seq,
      turnId: text(item['turn_id']), subMs: fractionalNs(text(item['ts'])), opening });
  }
  return anchors;
}

export function visibleAnchors(message: VisibleMessage): string[] | undefined {
  if (!message.work && !message.processIds?.length && !message.leadIds?.length && !message.imageIds?.length) return undefined;
  const covered: string[] = [];
  if (message.work) {
    for (const item of message.work.userMessages) covered.push(item.id);
    for (const item of message.work.userImages) covered.push(item.id);
    for (const item of message.work.events) covered.push(item.id);
    for (const step of message.work.inspectionSteps) {
      if (step.kind === 'tool') {
        covered.push(step.use.id);
        for (const item of step.results) covered.push(item.id);
        for (const item of step.images) covered.push(item.id);
        for (const item of step.reports) covered.push(item.id);
      } else covered.push(step.item.id);
    }
  }
  if (message.processIds) for (const id of message.processIds) covered.push(id);
  if (message.leadIds) for (const id of message.leadIds) covered.push(id);
  if (message.imageIds) for (const id of message.imageIds) covered.push(id);
  return covered.length ? covered : undefined;
}

/** The first item of a row's work. A report that woke the agent later is drawn under its call and may be listed first. */
function earliest(covered: readonly string[], anchors: ReadonlyMap<string, AnchorPoint>): AnchorPoint | undefined {
  let found: AnchorPoint | undefined;
  for (const id of covered) {
    const point = anchors.get(id);
    if (point && (!found || point.nodeSeq < found.nodeSeq)) found = point;
  }
  return found;
}

export function timelineMessages(display: readonly VisibleMessage[], raw: readonly TranscriptItem[],
  ownerTarget: string = '', pendingReplacement: string = '', complete: boolean = false): TimelineProjection {
  const anchors = timelineAnchors(raw, 0, complete);
  const messages: TimelineMessage[] = [];
  let last = 0, waitingForEcho = false;
  for (const message of display) {
    if (message.localOperation && !message.failed) waitingForEcho = true;
    const covered = visibleAnchors(message);
    const key = message.itemId || message.id;
    const item = anchors.get(key) || (covered ? earliest(covered, anchors) : undefined);
    const held = !!message.held && !!ownerTarget;
    if (held && message.ownerTarget !== ownerTarget) continue;
    const replacement = !!pendingReplacement && !!ownerTarget && message.id === pendingReplacement &&
      message.ownerTarget === ownerTarget && !item;
    const inferred = message.role === 'user' ? last + 1 : last;
    last = item?.seq || inferred;
    messages.push({
      id: message.id, role: message.role, itemId: key, at: message.at, subMs: item?.subMs, causalSeq: last,
      turnId: item?.turnId, opening: item?.opening, covered,
      echoOf: message.localOperation || (replacement || held ? message.id : undefined),
      replacement: replacement, held: held
    });
  }
  return { messages, anchors, waitingForEcho };
}
