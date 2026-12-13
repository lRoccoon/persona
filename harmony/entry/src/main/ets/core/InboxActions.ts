/**
 * Pure domain logic for Inbox Wave 27D parity:
 * - Triage banner & unread sources notice (`InboxTriageStatus` from `GET /api/v1/inbox`)
 * - Multi-select Bulk Done/Dismiss/Reopen (`POST /api/v1/inbox/bulk` & `/done`), in batches of `INBOX_BULK_BATCH`
 * - Merge (`POST /api/v1/inbox/merge` + `/merge/undo`)
 * - Add to To-Dos (`POST /api/v1/inbox/todo` singular + `/todo/undo` with `InboxDue`)
 * - Thread tree & Same-Matter parent/child linking (`PUT /api/v1/inbox/{id}/parent`, `GET /api/v1/inbox/tree/{kind}/{id}`)
 * - Twin Policies (`GET/POST/PATCH/DELETE /api/v1/inbox/policies`) & Mutes (`GET/POST/DELETE /api/v1/inbox/mutes`)
 * - AI Draft Reply & agent DocChange toggles (`POST /api/v1/inbox/{id}/draft`)
 *
 * Aligns with `server/internal/assistant/{inbox_merge,inbox_todo,inbox_bulk,inbox_parent,inbox_policies,inbox_mutes,inbox_api}.go`
 * and `apple/Persona/Views/Inbox/*` + `apple/Shared/InboxMergeTodo.swift`.
 * Zero ArkUI or platform dependencies so host `node --test` suites can import directly.
 */

export const INBOX_TRIAGE_PURPOSE = 'inbox.triage';
export const INBOX_MERGE_MIN = 2;
export const INBOX_MERGE_MAX = 20;
export const INBOX_MAX_PARENT_DEPTH = 8;
export const VALID_INBOX_BULK_TIERS: readonly string[] = ['', 'action', 'fyi', 'noise', 'untriaged'];

export function normalizeInboxBulkTier(raw: string): string | null {
  const clean = (raw || '').trim();
  return VALID_INBOX_BULK_TIERS.includes(clean) ? clean : null;
}

export interface InboxTriageSourceStatus {
  readonly source: string;
  readonly name: string;
  readonly state: string;
  readonly reason: string;
  readonly waiting: number;
  readonly read_error: string;
  readonly read_reason: string;
}

export interface InboxTriageStatus {
  readonly state: string; // 'ok' | 'unconfigured' | 'paused' | 'error' | 'timeout' | 'behind'
  readonly reason: string;
  readonly waiting: number;
  readonly sources: InboxTriageSourceStatus[];
}

export interface InboxItemTarget {
  readonly id: string;
  readonly version?: string;
  readonly title?: string;
}

export type InboxDueKind = 'hour' | 'today' | 'at' | 'none';

export interface InboxDueFields {
  readonly due_at?: string;
  readonly due_date?: string;
}

export interface InboxSkipEntry {
  readonly id: string;
  readonly reason: string;
}

export interface InboxMergeReply {
  readonly item: Record<string, Object>;
  readonly members: string[];
  readonly skipped: InboxSkipEntry[];
  readonly undoId: string;
}

export interface InboxTodoMadeRef {
  readonly id: string;
  readonly todo_id: string;
}

export interface InboxTodoReply {
  readonly changed: Record<string, Object>[];
  readonly unchanged: string[];
  readonly skipped: InboxSkipEntry[];
  readonly failed: string[];
  readonly todos: InboxTodoMadeRef[];
  readonly undoItems: InboxTodoMadeRef[];
}

export type InboxBulkActionKind = 'done' | 'dismiss' | 'reopen';

export interface InboxBulkFilter {
  readonly sources?: string;
  readonly source?: string;
  readonly source_label?: string;
  readonly account?: string;
  readonly tier?: string;
  readonly kinds?: readonly string[];
}

export interface InboxBulkReply {
  readonly action: string;
  readonly changed: Record<string, Object>[];
  readonly unchanged: string[];
  readonly skipped: InboxSkipEntry[];
  readonly failed: string[];
  readonly ids: string[];
  readonly undoAction: string;
  readonly undoIds: string[];
}

export interface InboxParentRef {
  readonly kind: string; // 'inbox' | 'todo' | 'session' | 'agent'
  readonly id: string;
}

export interface InboxTreeAncestor {
  readonly kind: string;
  readonly id: string;
  readonly by: string;
  readonly item: Record<string, Object> | null;
}

export interface InboxTreeData {
  readonly node: InboxParentRef;
  readonly item: Record<string, Object> | null;
  readonly ancestors: InboxTreeAncestor[];
  readonly children: Record<string, Object>[];
}

export interface InboxLineRow {
  readonly id: string;
  readonly kind: string;
  readonly labelKey: string;
  readonly title: string;
  readonly itemData: Record<string, Object> | null;
  readonly todoId: string;
  readonly sessionMachine: string;
  readonly sessionId: string;
  readonly detachItemId: string;
  readonly up: boolean;
}

export type InboxPolicyTier = '' | 'action' | 'fyi' | 'noise';
export type InboxPolicyTwin = '' | 'first' | 'never';
export type InboxMuteTag = 'repo' | 'chat' | 'sender';

export interface InboxMuteOption {
  readonly tag: string;
  readonly value: string;
  readonly name: string;
}

export interface InboxPolicy {
  readonly id: string;
  readonly source: string;
  readonly source_name: string;
  readonly tag: string;
  readonly value: string;
  readonly name: string;
  readonly tier: InboxPolicyTier;
  readonly twin: InboxPolicyTwin;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface InboxMute {
  readonly id: string;
  readonly source: string;
  readonly source_name: string;
  readonly tag: string;
  readonly value: string;
  readonly name: string;
  readonly created_at: string;
}

export interface InboxParentUpdateResult {
  readonly ok: boolean;
  readonly conflict: boolean;
  readonly error: string;
}

export interface InboxDraftResult {
  readonly draft: string;
  readonly rawAgent: Record<string, Object>;
  readonly changes: InboxDocChange[];
  readonly sessionKey: string;
}

export interface InboxDocChange {
  readonly ref: string;
  readonly field: string;
  readonly value: string;
  readonly kind: string;
  readonly target: string;
  readonly label: string;
  readonly key: string;
  readonly raw: Record<string, Object>;
}

function asObj(raw: Object | undefined | null): Record<string, Object> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object>, key: string, fallback: string = ''): string {
  const value = obj[key];
  return typeof value === 'string' ? value : fallback;
}

function asInt(obj: Record<string, Object>, key: string, fallback: number = 0): number {
  const value = obj[key];
  return typeof value === 'number' && Number.isFinite(value) ? Math.trunc(value) : fallback;
}

function asBool(obj: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const value = obj[key];
  return typeof value === 'boolean' ? value : fallback;
}

function asRows(obj: Record<string, Object>, key: string): Record<string, Object>[] {
  const value = obj[key];
  if (!Array.isArray(value)) return [];
  const out: Record<string, Object>[] = [];
  for (const item of value as Object[]) {
    if (item && typeof item === 'object' && !Array.isArray(item)) out.push(item as Record<string, Object>);
  }
  return out;
}

function asStrList(obj: Record<string, Object>, key: string): string[] {
  const value = obj[key];
  if (!Array.isArray(value)) return [];
  const out: string[] = [];
  for (const item of value as Object[]) {
    if (typeof item === 'string') out.push(item);
  }
  return out;
}

function segment(value: string): string {
  return encodeURIComponent(value);
}

export function managerSuffix(managerId: string = '', params: Record<string, string> = {}): string {
  const parts: string[] = [];
  if (managerId.trim()) parts.push('manager=' + segment(managerId.trim()));
  Object.keys(params).forEach((key: string) => {
    const value = params[key];
    if (value !== undefined && value !== '') parts.push(segment(key) + '=' + segment(value));
  });
  return parts.length ? '?' + parts.join('&') : '';
}

// ---------------------------------------------------------------------------
// 1. Triage Banner & Unread Sources Notice
// ---------------------------------------------------------------------------

export function parseInboxTriageStatus(raw: Record<string, Object> | undefined | null): InboxTriageStatus | null {
  const root = asObj(raw);
  const tRaw = root['triage'];
  if (!tRaw || typeof tRaw !== 'object' || Array.isArray(tRaw)) return null;
  const obj = asObj(tRaw);
  const state = asStr(obj, 'state');
  if (!state) return null;
  const sources: InboxTriageSourceStatus[] = [];
  for (const s of asRows(obj, 'sources')) {
    const srcName = asStr(s, 'source');
    if (!srcName && !asStr(s, 'name')) continue;
    sources.push({
      source: srcName,
      name: asStr(s, 'name'),
      state: asStr(s, 'state'),
      reason: asStr(s, 'reason'),
      waiting: Math.max(0, asInt(s, 'waiting', 0)),
      read_error: asStr(s, 'read_error'),
      read_reason: asStr(s, 'read_reason')
    });
  }
  return {
    state,
    reason: asStr(obj, 'reason'),
    waiting: Math.max(0, asInt(obj, 'waiting', 0)),
    sources
  };
}

export function triageDefaultReasonKey(state: string): string {
  switch (state) {
    case 'unconfigured': return 'inbox_triage_reason_unconfigured';
    case 'paused': return 'inbox_triage_reason_paused';
    case 'error': return 'inbox_triage_reason_error';
    case 'timeout': return 'inbox_triage_reason_timeout';
    case 'behind': return 'inbox_triage_reason_behind';
    default: return '';
  }
}

export interface InboxTriageBannerInfo {
  readonly visible: boolean;
  readonly count: number;
  readonly sourceName: string;
  readonly reasonText: string;
  readonly reasonKey: string;
  readonly configurable: boolean;
}

export function computeInboxTriageBanner(
  triage: InboxTriageStatus | null | undefined,
  canChangeSettings: boolean
): InboxTriageBannerInfo | null {
  if (!triage || triage.state === 'ok' || triage.waiting <= 0) return null;
  const waitingSources = triage.sources.filter((s: InboxTriageSourceStatus): boolean => s.waiting > 0);
  const singleSourceName = waitingSources.length === 1 ? waitingSources[0].name.trim() : '';
  return {
    visible: true,
    count: triage.waiting,
    sourceName: singleSourceName,
    reasonText: triage.reason.trim(),
    reasonKey: triage.reason.trim() ? '' : triageDefaultReasonKey(triage.state),
    configurable: canChangeSettings && triage.state === 'unconfigured'
  };
}

export interface InboxUnreadSourceLine {
  readonly source: string;
  readonly name: string;
  readonly reason: string;
}

export function listInboxUnreadSources(triage: InboxTriageStatus | null | undefined): InboxUnreadSourceLine[] {
  if (!triage) return [];
  const out: InboxUnreadSourceLine[] = [];
  for (const source of triage.sources) {
    if (!source.read_error.trim()) continue;
    out.push({
      source: source.source,
      name: source.name.trim() || source.source,
      reason: source.read_reason.trim()
    });
  }
  return out;
}

// ---------------------------------------------------------------------------
// 2. Due Helpers, Merge, To-Do, Bulk & Done
// ---------------------------------------------------------------------------

export function formatDueDay(date: Date): string {
  const y = date.getFullYear();
  const m = String(date.getMonth() + 1).padStart(2, '0');
  const d = String(date.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

export function computeInboxDueFields(
  kind: InboxDueKind,
  pickedAt?: Date,
  now: Date = new Date()
): InboxDueFields {
  if (kind === 'hour') {
    return { due_at: new Date(now.getTime() + 3600 * 1000).toISOString() };
  }
  if (kind === 'today') {
    return { due_date: formatDueDay(now) };
  }
  if (kind === 'at' && pickedAt && Number.isFinite(pickedAt.getTime())) {
    return { due_at: pickedAt.toISOString() };
  }
  return {};
}

export function inboxMergePath(managerId: string = ''): string {
  return '/api/v1/inbox/merge' + managerSuffix(managerId);
}

export function inboxMergeUndoPath(managerId: string = ''): string {
  return '/api/v1/inbox/merge/undo' + managerSuffix(managerId);
}

export function inboxTodoPath(managerId: string = ''): string {
  return '/api/v1/inbox/todo' + managerSuffix(managerId);
}

export function inboxTodoUndoPath(managerId: string = ''): string {
  return '/api/v1/inbox/todo/undo' + managerSuffix(managerId);
}

export function inboxBulkPath(managerId: string = ''): string {
  return '/api/v1/inbox/bulk' + managerSuffix(managerId);
}

export function inboxDoneBatchPath(managerId: string = ''): string {
  return '/api/v1/inbox/done' + managerSuffix(managerId);
}

export function buildInboxTargets(items: readonly InboxItemTarget[], includeTitle: boolean = false): Record<string, Object>[] {
  return items.map((item: InboxItemTarget): Record<string, Object> => {
    const out: Record<string, Object> = { id: item.id };
    if (item.version) out['version'] = item.version;
    if (includeTitle && item.title) out['title'] = item.title;
    return out;
  });
}

export function buildInboxMergeBody(items: readonly InboxItemTarget[]): Record<string, Object> {
  return { items: buildInboxTargets(items) as Object };
}

export function buildInboxMergeUndoBody(undoId: string): Record<string, Object> {
  return { id: undoId };
}

export function buildInboxTodoBody(
  items: readonly InboxItemTarget[],
  dueKind: InboxDueKind,
  pickedAt?: Date,
  now: Date = new Date()
): Record<string, Object> {
  const due = computeInboxDueFields(dueKind, pickedAt, now);
  const body: Record<string, Object> = { items: buildInboxTargets(items, true) as Object };
  if (due.due_at) body['due_at'] = due.due_at;
  if (due.due_date) body['due_date'] = due.due_date;
  return body;
}

export function buildInboxTodoUndoBody(made: readonly InboxTodoMadeRef[]): Record<string, Object> {
  return {
    items: made.map((m: InboxTodoMadeRef): Record<string, Object> => ({ id: m.id, todo_id: m.todo_id })) as Object
  };
}

export function buildInboxBulkBody(
  action: InboxBulkActionKind,
  items?: readonly InboxItemTarget[],
  ids?: readonly string[],
  filter?: InboxBulkFilter,
  asOf?: string
): Record<string, Object> {
  const body: Record<string, Object> = { action };
  if (items && items.length) body['items'] = buildInboxTargets(items) as Object;
  if (ids && ids.length) body['ids'] = ids.slice() as Object;
  if (filter) {
    const fObj: Record<string, Object> = {};
    if (filter.sources) fObj['sources'] = filter.sources;
    if (filter.source) fObj['source'] = filter.source;
    if (filter.source_label) fObj['source_label'] = filter.source_label;
    if (filter.account) fObj['account'] = filter.account;
    if (filter.tier) fObj['tier'] = filter.tier;
    if (filter.kinds && filter.kinds.length) fObj['kinds'] = filter.kinds.slice() as Object;
    body['filter'] = fObj;
  }
  if (asOf) body['as_of'] = asOf;
  return body;
}

/** The most named items one bulk request carries: a hub from before #31188 refuses more ("too many items in one request",
 * 413), so a selection, a tier's items or an Undo's ids go in requests of at most this many (as the web, iOS and Android do). */
export const INBOX_BULK_BATCH = 1000;

export interface InboxBulkBatch {
  readonly targets?: InboxItemTarget[];
  readonly ids?: string[];
}

/** A bulk action's requests, sent one after another: a filter's is one (the hub picks its items, any number of them);
 * named items (targets, then ids) are cut into batches of at most `size`. */
export function inboxBulkBatches(targets?: readonly InboxItemTarget[], ids?: readonly string[], filtered: boolean = false,
  size: number = INBOX_BULK_BATCH): InboxBulkBatch[] {
  const named: InboxItemTarget[] = targets ? targets.slice() : [];
  const bare: string[] = ids ? ids.slice() : [];
  if (filtered) return [{ targets: named, ids: bare }];
  const out: InboxBulkBatch[] = [];
  for (let i = 0; i < named.length; i += size) out.push({ targets: named.slice(i, i + size) });
  for (let i = 0; i < bare.length; i += size) out.push({ ids: bare.slice(i, i + size) });
  if (!out.length) out.push({ targets: named, ids: bare }); // nothing named: the hub answers (400), as before
  return out;
}

/** The ids a batch names, for the items a failed batch keeps. */
export function inboxBulkBatchIds(batch: InboxBulkBatch): string[] {
  return (batch.targets || []).map((t: InboxItemTarget): string => t.id).concat(batch.ids || []);
}

/** One bulk action's replies put together; `lost` are the ids of its batches that failed, kept as they were (`failed`). */
export function mergeInboxBulkReplies(replies: readonly InboxBulkReply[], lost: readonly string[] = []): InboxBulkReply {
  let changed: Record<string, Object>[] = [];
  let unchanged: string[] = [];
  let skipped: InboxSkipEntry[] = [];
  let failed: string[] = [];
  let ids: string[] = [];
  let undoIds: string[] = [];
  let action = '';
  let undoAction = '';
  for (const r of replies) {
    changed = changed.concat(r.changed);
    unchanged = unchanged.concat(r.unchanged);
    skipped = skipped.concat(r.skipped);
    failed = failed.concat(r.failed);
    ids = ids.concat(r.ids);
    undoIds = undoIds.concat(r.undoIds);
    action = action || r.action;
    undoAction = undoAction || r.undoAction;
  }
  return { action, changed, unchanged, skipped, failed: failed.concat(lost), ids, undoAction, undoIds };
}

export function buildInboxDoneBatchBody(done: boolean, items: readonly InboxItemTarget[]): Record<string, Object> {
  return {
    done,
    items: buildInboxTargets(items) as Object
  };
}

function parseSkips(raw: Object | undefined): InboxSkipEntry[] {
  if (!Array.isArray(raw)) return [];
  const out: InboxSkipEntry[] = [];
  for (const item of raw as Object[]) {
    const obj = asObj(item);
    const id = asStr(obj, 'id');
    if (id) out.push({ id, reason: asStr(obj, 'reason') });
  }
  return out;
}

export function parseInboxMergeReply(raw: Record<string, Object>): InboxMergeReply {
  const obj = asObj(raw);
  const undo = asObj(obj['undo']);
  return {
    item: asObj(obj['item']),
    members: asStrList(obj, 'members'),
    skipped: parseSkips(obj['skipped']),
    undoId: asStr(undo, 'id')
  };
}

export function parseInboxTodoReply(raw: Record<string, Object>): InboxTodoReply {
  const obj = asObj(raw);
  const todos: InboxTodoMadeRef[] = [];
  for (const entry of asRows(obj, 'todos')) {
    const itemVal = entry['item'];
    const todoVal = entry['todo'];
    const itemId = typeof itemVal === 'string' ? itemVal : asStr(asObj(itemVal), 'id');
    const todoId = typeof todoVal === 'string' ? todoVal : asStr(asObj(todoVal), 'id');
    if (itemId && todoId) todos.push({ id: itemId, todo_id: todoId });
  }
  const undo = asObj(obj['undo']);
  const undoItems: InboxTodoMadeRef[] = [];
  for (const entry of asRows(undo, 'items')) {
    const id = asStr(entry, 'id');
    const todoId = asStr(entry, 'todo_id');
    if (id && todoId) undoItems.push({ id, todo_id: todoId });
  }
  return {
    changed: asRows(obj, 'changed'),
    unchanged: asStrList(obj, 'unchanged'),
    skipped: parseSkips(obj['skipped']),
    failed: asStrList(obj, 'failed'),
    todos,
    undoItems: undoItems.length ? undoItems : todos
  };
}

export function parseInboxBulkReply(raw: Record<string, Object>): InboxBulkReply {
  const obj = asObj(raw);
  const undo = asObj(obj['undo']);
  return {
    action: asStr(obj, 'action'),
    changed: asRows(obj, 'changed'),
    unchanged: asStrList(obj, 'unchanged'),
    skipped: parseSkips(obj['skipped']),
    failed: asStrList(obj, 'failed'),
    ids: asStrList(obj, 'ids'),
    undoAction: asStr(undo, 'action'),
    undoIds: asStrList(undo, 'ids')
  };
}

export function canMergeCount(selectedCount: number): boolean {
  return selectedCount >= INBOX_MERGE_MIN && selectedCount <= INBOX_MERGE_MAX;
}

// ---------------------------------------------------------------------------
// 3. Thread Tree & Same Matter Linking
// ---------------------------------------------------------------------------

export function inboxParentPath(itemId: string, managerId: string = ''): string {
  return '/api/v1/inbox/' + segment(itemId) + '/parent' + managerSuffix(managerId);
}

export function inboxTreePath(kind: string, id: string, managerId: string = ''): string {
  const idParts = id.split('/').filter((part: string): boolean => !!part).map(segment).join('/');
  return '/api/v1/inbox/tree/' + segment(kind) + '/' + idParts + managerSuffix(managerId);
}

export function buildInboxParentBody(parent: InboxParentRef | null): Record<string, Object> {
  if (!parent || !parent.id) return {};
  return { kind: parent.kind, id: parent.id };
}

export function parseInboxTreeData(raw: Record<string, Object>): InboxTreeData {
  const obj = asObj(raw);
  const nodeObj = asObj(obj['node']);
  const itemRaw = obj['item'];
  const item = itemRaw && typeof itemRaw === 'object' && !Array.isArray(itemRaw) ? asObj(itemRaw) : null;
  const ancestors: InboxTreeAncestor[] = [];
  for (const a of asRows(obj, 'ancestors')) {
    const aItemRaw = a['item'];
    ancestors.push({
      kind: asStr(a, 'kind'),
      id: asStr(a, 'id'),
      by: asStr(a, 'by'),
      item: aItemRaw && typeof aItemRaw === 'object' && !Array.isArray(aItemRaw) ? asObj(aItemRaw) : null
    });
  }
  return {
    node: { kind: asStr(nodeObj, 'kind'), id: asStr(nodeObj, 'id') },
    item,
    ancestors,
    children: asRows(obj, 'children')
  };
}

export function inboxLineKindLabelKey(kind: string): string {
  if (kind === 'todo') return 'todos';
  if (kind === 'session') return 'agent_session';
  return 'inbox_line_event';
}

interface SplitSessionRef {
  readonly machine: string;
  readonly session: string;
}

function splitSessionRef(id: string): SplitSessionRef {
  const slash = id.indexOf('/');
  if (slash > 0 && slash < id.length - 1) {
    return { machine: id.slice(0, slash), session: id.slice(slash + 1) };
  }
  return { machine: '', session: id };
}

export function buildInboxLineRows(
  tree: InboxTreeData,
  todoTitleLookup: (id: string) => string = () => '',
  sessionTitleLookup: (machine: string, sessionId: string) => string = () => ''
): InboxLineRow[] {
  const ups: InboxLineRow[] = [];
  for (let i = 0; i < tree.ancestors.length; i++) {
    const anc = tree.ancestors[i];
    const lowerKind = i === 0 ? tree.node.kind : tree.ancestors[i - 1].kind;
    const lowerId = i === 0 ? tree.node.id : tree.ancestors[i - 1].id;
    const detachId = lowerKind === 'inbox' ? lowerId : '';
    let title = '';
    let todoId = '';
    let sessionMachine = '';
    let sessionId = '';
    let itemData: Record<string, Object> | null = null;
    if (anc.kind === 'todo') {
      todoId = anc.id;
      title = todoTitleLookup(anc.id).trim();
    } else if (anc.kind === 'session') {
      const ref = splitSessionRef(anc.id);
      sessionMachine = ref.machine;
      sessionId = ref.session;
      title = ref.machine ? sessionTitleLookup(ref.machine, ref.session).trim() : '';
    } else {
      itemData = anc.item;
      title = anc.item ? asStr(anc.item, 'title') : '';
    }
    ups.push({
      id: `up:${anc.kind}:${anc.id}`,
      kind: anc.kind,
      labelKey: inboxLineKindLabelKey(anc.kind),
      title,
      itemData,
      todoId,
      sessionMachine,
      sessionId,
      detachItemId: detachId,
      up: true
    });
  }
  ups.reverse();
  const downs: InboxLineRow[] = [];
  for (const child of tree.children) {
    const childId = asStr(child, 'id');
    if (!childId) continue;
    downs.push({
      id: `down:${childId}`,
      kind: 'inbox',
      labelKey: 'inbox_line_next',
      title: asStr(child, 'title') || childId,
      itemData: child,
      todoId: '',
      sessionMachine: '',
      sessionId: '',
      detachItemId: childId,
      up: false
    });
  }
  return ups.concat(downs);
}

function hasInboxAncestor(
  candidate: Record<string, Object>,
  targetId: string,
  byId: Map<string, Record<string, Object>>
): boolean {
  const seen = new Set<string>();
  let parentObj = asObj(candidate['parent']);
  for (let depth = 0; depth < INBOX_MAX_PARENT_DEPTH; depth++) {
    const pKind = asStr(parentObj, 'kind');
    const pId = asStr(parentObj, 'id');
    if (pKind !== 'inbox' || !pId) return false;
    if (pId === targetId) return true;
    if (seen.has(pId)) return false;
    seen.add(pId);
    const nextItem = byId.get(pId);
    if (!nextItem) return false;
    parentObj = asObj(nextItem['parent']);
  }
  return false;
}

export function sameMatterCandidates(
  allItems: readonly Record<string, Object>[],
  item: Record<string, Object>,
  children: readonly Record<string, Object>[],
  query: string
): Record<string, Object>[] {
  const itemId = asStr(item, 'id');
  const itemManager = asStr(item, 'manager');
  const excluded = new Set<string>([itemId]);
  for (const c of children) {
    const cid = asStr(c, 'id');
    if (cid) excluded.add(cid);
  }
  const byId = new Map<string, Record<string, Object>>();
  for (const cand of allItems) {
    const cid = asStr(cand, 'id');
    if (cid && asStr(cand, 'manager') === itemManager) byId.set(cid, cand);
  }
  const needle = query.trim().toLocaleLowerCase();
  const filtered = allItems.filter((cand: Record<string, Object>): boolean => {
    const cid = asStr(cand, 'id');
    if (!cid || excluded.has(cid)) return false;
    if (asStr(cand, 'manager') !== itemManager) return false;
    if (asStr(cand, 'done_at')) return false;
    if (hasInboxAncestor(cand, itemId, byId)) return false;
    if (!needle) return true;
    const title = asStr(cand, 'title').toLocaleLowerCase();
    const where = asStr(cand, 'where').toLocaleLowerCase();
    return title.includes(needle) || where.includes(needle);
  });
  return filtered.sort((a: Record<string, Object>, b: Record<string, Object>): number => {
    const ta = Date.parse(asStr(a, 'updated_at') || asStr(a, 'started_at') || asStr(a, 'at'));
    const tb = Date.parse(asStr(b, 'updated_at') || asStr(b, 'started_at') || asStr(b, 'at'));
    const na = Number.isFinite(ta) ? ta : 0;
    const nb = Number.isFinite(tb) ? tb : 0;
    if (na !== nb) return nb - na;
    return asStr(a, 'id').localeCompare(asStr(b, 'id'));
  });
}

// ---------------------------------------------------------------------------
// 4. Policies & Mutes
// ---------------------------------------------------------------------------

export function inboxPoliciesPath(managerId: string = ''): string {
  return '/api/v1/inbox/policies' + managerSuffix(managerId);
}

export function inboxPolicyPath(id: string, managerId: string = ''): string {
  return '/api/v1/inbox/policies/' + segment(id) + managerSuffix(managerId);
}

export function inboxMutesPath(managerId: string = ''): string {
  return '/api/v1/inbox/mutes' + managerSuffix(managerId);
}

export function inboxMutePath(id: string, managerId: string = ''): string {
  return '/api/v1/inbox/mutes/' + segment(id) + managerSuffix(managerId);
}

export function parseInboxMuteOptions(item: Record<string, Object>): InboxMuteOption[] {
  const out: InboxMuteOption[] = [];
  for (const m of asRows(item, 'mutes')) {
    const tag = asStr(m, 'tag');
    const value = asStr(m, 'value');
    const name = asStr(m, 'name') || value;
    if (tag && value) out.push({ tag, value, name });
  }
  return out;
}

export function parseInboxPolicy(raw: Record<string, Object>): InboxPolicy | null {
  const id = asStr(raw, 'id');
  if (!id) return null;
  const tierRaw = asStr(raw, 'tier');
  const twinRaw = asStr(raw, 'twin');
  return {
    id,
    source: asStr(raw, 'source'),
    source_name: asStr(raw, 'source_name'),
    tag: asStr(raw, 'tag'),
    value: asStr(raw, 'value'),
    name: asStr(raw, 'name'),
    tier: (['action', 'fyi', 'noise'].includes(tierRaw) ? tierRaw : '') as InboxPolicyTier,
    twin: (['first', 'never'].includes(twinRaw) ? twinRaw : '') as InboxPolicyTwin,
    created_at: asStr(raw, 'created_at'),
    updated_at: asStr(raw, 'updated_at')
  };
}

export function parseInboxPoliciesList(raw: Record<string, Object>): InboxPolicy[] {
  const list: InboxPolicy[] = [];
  for (const row of asRows(raw, 'policies')) {
    const parsed = parseInboxPolicy(row);
    if (parsed) list.push(parsed);
  }
  return list.sort((a: InboxPolicy, b: InboxPolicy): number =>
    (Date.parse(b.updated_at || b.created_at) || 0) - (Date.parse(a.updated_at || a.created_at) || 0)
  );
}

export function parseInboxMute(raw: Record<string, Object>): InboxMute | null {
  const id = asStr(raw, 'id');
  if (!id) return null;
  return {
    id,
    source: asStr(raw, 'source'),
    source_name: asStr(raw, 'source_name'),
    tag: asStr(raw, 'tag'),
    value: asStr(raw, 'value'),
    name: asStr(raw, 'name'),
    created_at: asStr(raw, 'created_at')
  };
}

export function parseInboxMutesList(raw: Record<string, Object>): InboxMute[] {
  const list: InboxMute[] = [];
  for (const row of asRows(raw, 'mutes')) {
    const parsed = parseInboxMute(row);
    if (parsed) list.push(parsed);
  }
  return list.sort((a: InboxMute, b: InboxMute): number =>
    (Date.parse(b.created_at) || 0) - (Date.parse(a.created_at) || 0)
  );
}

export function buildCreateInboxPolicyBody(
  itemId: string,
  tag: string,
  tier: InboxPolicyTier,
  twin: InboxPolicyTwin
): Record<string, Object> {
  return { item_id: itemId, tag, tier, twin };
}

export function buildUpdateInboxPolicyBody(tier: InboxPolicyTier, twin: InboxPolicyTwin): Record<string, Object> {
  return { tier, twin };
}

export function buildCreateInboxMuteBody(itemId: string, tag: string): Record<string, Object> {
  return { item_id: itemId, tag };
}

export function inboxPolicyReachesItem(source: string, option: InboxMuteOption, item: Record<string, Object>): boolean {
  if (asStr(item, 'source') !== source) return false;
  if (asStr(item, 'done_at')) return false;
  const status = asStr(item, 'status');
  if (status === 'working' || status === 'untriaged' || (!asStr(item, 'tier') && !status)) return false;
  return parseInboxMuteOptions(item).some((m: InboxMuteOption): boolean => m.tag === option.tag && m.value === option.value);
}

export function previewPolicyMovedItems(
  tier: InboxPolicyTier,
  option: InboxMuteOption,
  source: string,
  items: readonly Record<string, Object>[],
  reasonPrefix: string
): Record<string, Object>[] {
  if (!tier) return [];
  const reason = reasonPrefix.replace('{name}', option.name);
  const out: Record<string, Object>[] = [];
  for (const item of items) {
    if (!inboxPolicyReachesItem(source, option, item)) continue;
    if (asStr(item, 'tier') === tier) continue;
    const copy: Record<string, Object> = JSON.parse(JSON.stringify(item)) as Record<string, Object>;
    copy['tier'] = tier;
    if (asStr(copy, 'status') && asStr(copy, 'status') !== 'working') copy['status'] = tier;
    copy['reason'] = reason;
    if (tier !== 'action') copy['urgent'] = false;
    out.push(copy);
  }
  return out;
}

// ---------------------------------------------------------------------------
// 5. AI Draft Reply & Agent Doc Changes
// ---------------------------------------------------------------------------

export function inboxDraftPath(itemId: string, managerId: string = ''): string {
  return '/api/v1/inbox/' + segment(itemId) + '/draft' + managerSuffix(managerId);
}

export function parseAgentDocChanges(detail: Record<string, Object>): InboxDocChange[] {
  const agent = asObj(detail['agent']);
  const draft = asStr(agent, 'draft');
  const changes = asRows(agent, 'changes');
  if (!draft && !changes.length) return [];
  const out: InboxDocChange[] = [];
  for (let i = 0; i < changes.length; i++) {
    const c = changes[i];
    const kind = asStr(c, 'kind');
    const target = asStr(c, 'target');
    const ref = asStr(c, 'ref') || target;
    const field = asStr(c, 'field');
    const value = asStr(c, 'value');
    const label = asStr(c, 'label') || [field, value].filter((v: string): boolean => !!v).join(' → ') || kind || ref;
    const key = JSON.stringify([i, ref, kind, target, field, value]);
    out.push({ ref, field, value, kind, target, label, key, raw: c });
  }
  return out;
}

export function buildReplyDocChangesPayload(changes: readonly InboxDocChange[]): Record<string, Object>[] {
  return changes
    .filter((chg: InboxDocChange): boolean => !!(chg.ref || chg.field || chg.value))
    .map((chg: InboxDocChange): Record<string, Object> => ({
      ref: chg.ref,
      field: chg.field,
      value: chg.value
    }));
}

export function isAgentSessionKeyAvailable(detail: Record<string, Object>): string {
  const agent = asObj(detail['agent']);
  return asStr(agent, 'session_key');
}

export function isParentCycleError(status: number, code: string = ''): boolean {
  return status === 409 || code === 'conflict' || code === 'cycle' || code === 'depth_exceeded';
}
