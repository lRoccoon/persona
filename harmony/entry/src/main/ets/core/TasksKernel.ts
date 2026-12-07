/**
 * Pure TypeScript Core Tasks Kernel client logic (#19908, #23118).
 *
 * Aligns with:
 * - `web/src/lib/labs-tasks-kernel.ts`
 * - `web/src/features/tasks/types.ts`
 * - `web/src/features/tasks/api.ts`
 * - `web/src/features/tasks/cache.ts`
 *
 * Uses Harmony-local type names (`TasksKernel*`) so zero type names collide with
 * `schema/wire/task-{core,wait,external-run}.schema.json`.
 * Zero ArkUI imports so Node host tests and ArkTS can import directly.
 */

import type { CardDeliverableLink } from './CardLinks.ts';
import {
  extractDecisionRecordDeliverables,
  extractTaskAskDeliverables,
  extractTodoDetailDeliverables
} from './CardLinks.ts';

export const CAPABILITY_TASKS_CONTRACTS: string = 'tasks_contracts_v1';
export const CAPABILITY_TASKS_WRITE_ROUTES: string = 'tasks_write_routes_v1';
export const CAPABILITY_TASKS_INBOX: string = 'tasks_inbox_v1';

export const TASK_REVISION_HEADER: string = 'X-Persona-Tasks-Revision';
export const TASKS_MANAGER_HEADER: string = 'X-Persona-Manager';
export const TASKS_OP_ID_HEADER: string = 'X-Persona-Op-Id';

export const CODE_TASK_NOT_FOUND: string = 'task_not_found';
export const CODE_TASKS_CONTRACTS_UNAVAILABLE: string = 'tasks_contracts_unavailable';
export const CODE_TASK_REVISION_UNAVAILABLE: string = 'task_revision_unavailable';
export const CODE_ASSISTANT_OFFLINE: string = 'assistant_offline';

export type CoreTasksTabFilter = 'active' | 'needs_you' | 'closed';
export type CoreTasksSplitTab = 'core_tasks' | 'personal_todos';

export const CORE_TASKS_TAB_FILTERS: readonly CoreTasksTabFilter[] = ['active', 'needs_you', 'closed'];
export const CORE_TASKS_SPLIT_TABS: readonly CoreTasksSplitTab[] = ['core_tasks', 'personal_todos'];

export type TasksKernelPhase =
  | 'idle'
  | 'working'
  | 'waiting'
  | 'needs_you'
  | 'pending_review'
  | 'done'
  | 'cancelled'
  | 'unknown';

export type TasksKernelWaitKind =
  | 'user'
  | 'external'
  | 'dependency'
  | 'date'
  | 'agent'
  | 'usage_limit'
  | 'parked'
  | 'unknown';

export interface TasksKernelManagerEntry {
  readonly id: string;
  readonly online: boolean;
  readonly tasks_contracts_v1?: boolean;
  readonly tasks_write_routes_v1?: boolean;
  readonly tasks_inbox_v1?: boolean;
}

export interface TasksKernelCapability {
  readonly canRead: boolean;
  readonly canWrite: boolean;
  readonly known: boolean;
}

export interface TasksKernelCapabilityInput {
  readonly features?: readonly string[];
  readonly assistantTasksKernel?: boolean | null;
  readonly roster?: readonly TasksKernelManagerEntry[];
  readonly defaultManager?: string;
  readonly targetManager?: string;
}

export interface TasksKernelWaitInfo {
  readonly kind: TasksKernelWaitKind;
  readonly rawKind: string;
  readonly reason: string;
  readonly wake_at: string;
  readonly until: string;
}

export interface TasksKernelItemSummary {
  readonly id: string;
  readonly manager: string;
  readonly title: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly updated_at: string;
  readonly wait?: TasksKernelWaitInfo;
}

export interface TasksKernelCounts {
  readonly open: number;
  readonly closed: number;
  readonly needs_you: number;
}

export interface TasksKernelListResponse {
  readonly notModified: boolean;
  readonly tasks: TasksKernelItemSummary[];
  readonly counts: TasksKernelCounts;
  readonly next_cursor: string;
  readonly etag: string;
  readonly revision: string;
}

export interface TasksKernelExternalRunInfo {
  readonly source: string;
  readonly run_id: string;
  readonly status: string;
  readonly updated_at: string;
  readonly summary: string;
  readonly url: string;
}

export interface TasksKernelDecisionItem {
  readonly id: string;
  readonly todo_id: string;
  readonly question: string;
  readonly choice: string;
  readonly reason: string;
  readonly source: string;
  readonly superseded_by: string;
  readonly created_at: string;
  readonly links?: CardDeliverableLink[];
}

export interface TasksKernelGateItem {
  readonly id: string;
  readonly kind: string;
  readonly target: string;
  readonly state: string;
}

export interface TasksKernelLinkItem {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly label: string;
  readonly url: string;
  readonly delivery_state: string;
}

export interface TasksKernelAskOption {
  readonly label: string;
  readonly leads_to: string;
}

export interface TasksKernelAskInfo {
  readonly verdict: string;
  readonly summary: string;
  readonly question: string;
  readonly headline?: string;
  readonly detail?: string;
  readonly outcome: string;
  readonly recommend: string;
  readonly why_owner?: string;
  readonly cost_of_waiting?: string;
  readonly asked_at: string;
  readonly options: TasksKernelAskOption[];
  readonly links?: CardDeliverableLink[];
}

export interface TasksKernelWaitStateInfo {
  readonly waiting_on: string;
  readonly reason: string;
  readonly until: string;
}

export interface TasksKernelDetailRecord {
  readonly id: string;
  readonly manager: string;
  readonly title: string;
  readonly notes: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly updated_at: string;
  readonly created_at: string;
  readonly done_at: string;
  readonly cancelled_at: string;
  readonly start_error: string;
  readonly quiet: boolean;
  readonly stage: string;
  readonly stage_kind: string;
  readonly wait?: TasksKernelWaitInfo;
  readonly wait_state?: TasksKernelWaitStateInfo;
  readonly external_run?: TasksKernelExternalRunInfo;
  readonly ask?: TasksKernelAskInfo;
}

export interface TasksKernelDetailResponse {
  readonly task: TasksKernelDetailRecord;
  readonly criteriaCount: number;
  readonly criteriaMetCount: number;
  readonly roundsCount: number;
  readonly decisions: TasksKernelDecisionItem[];
  readonly links: TasksKernelLinkItem[];
  readonly gates: TasksKernelGateItem[];
  readonly deliverableLinks?: CardDeliverableLink[];
}

export interface TasksKernelHttpRequest {
  readonly path: string;
  readonly method: string;
  readonly headers: Record<string, string>;
  readonly body?: Record<string, Object>;
}

const KNOWN_PHASES: readonly string[] = [
  'idle',
  'working',
  'waiting',
  'needs_you',
  'pending_review',
  'done',
  'cancelled'
];

const KNOWN_WAIT_KINDS: readonly string[] = [
  'user',
  'external',
  'dependency',
  'date',
  'agent',
  'usage_limit',
  'parked'
];

function asObj(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object> | undefined, key: string, fallback: string = ''): string {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'string' ? v : fallback;
}

function asInt(obj: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.max(0, Math.trunc(v)) : fallback;
}

function asBool(obj: Record<string, Object> | undefined, key: string, fallback: boolean = false): boolean {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'boolean' ? v : fallback;
}

function enc(value: string): string {
  return encodeURIComponent(value);
}

export function normalizeTasksKernelPhase(raw: string | undefined | null): TasksKernelPhase {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_PHASES.includes(clean) ? (clean as TasksKernelPhase) : 'unknown';
}

export function normalizeTasksKernelWaitKind(raw: string | undefined | null): TasksKernelWaitKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_WAIT_KINDS.includes(clean) ? (clean as TasksKernelWaitKind) : 'unknown';
}

export function isTerminalCoreTaskPhase(phase: string | undefined | null): boolean {
  const normalized = normalizeTasksKernelPhase(phase);
  return normalized === 'done' || normalized === 'cancelled';
}

export function coreTaskPhaseLabelKey(phase: string | undefined | null): string {
  const normalized = normalizeTasksKernelPhase(phase);
  return 'core_tasks_phase_' + normalized;
}

export function coreTaskWaitLabelKey(kind: string | undefined | null): string {
  const normalized = normalizeTasksKernelWaitKind(kind);
  return 'core_tasks_wait_' + normalized;
}

export function coreTaskPhaseTone(phase: string | undefined | null): 'needs' | 'working' | 'unread' | 'teal' | 'neutral' {
  const normalized = normalizeTasksKernelPhase(phase);
  if (normalized === 'needs_you') return 'needs';
  if (normalized === 'working' || normalized === 'waiting') return 'working';
  if (normalized === 'pending_review') return 'unread';
  if (normalized === 'done') return 'teal';
  return 'neutral';
}

function capabilityOfManager(
  entry: TasksKernelManagerEntry,
  assistantTasksKernel: boolean | null | undefined,
  isDefault: boolean
): TasksKernelCapability {
  const canRead = entry.tasks_contracts_v1 === true ||
    (isDefault && assistantTasksKernel === true && entry.tasks_contracts_v1 !== false);
  const canWrite = entry.tasks_write_routes_v1 === true ||
    (canRead && entry.tasks_write_routes_v1 !== false && isDefault && assistantTasksKernel === true);
  return { canRead, canWrite, known: true };
}

/**
 * Negotiates Core Task read/write capabilities against the Hub's roster, features,
 * and assistant `tasks_kernel` flag (parity with `web/src/features/tasks/api.ts`).
 */
export function resolveTasksCapability(input: TasksKernelCapabilityInput): TasksKernelCapability {
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || '').trim();
  const defaultMgr = (input.defaultManager || '').trim();

  if (roster.length > 0) {
    if (target) {
      const entry = roster.find((m: TasksKernelManagerEntry) => m.id === target);
      if (entry) {
        return capabilityOfManager(entry, input.assistantTasksKernel, target === defaultMgr);
      }
    } else {
      const online = roster.filter((m: TasksKernelManagerEntry) => m.online);
      if (online.length > 0) {
        const canRead = online.every((m: TasksKernelManagerEntry) => m.tasks_contracts_v1 === true);
        const canWrite = canRead && online.every((m: TasksKernelManagerEntry) => m.tasks_write_routes_v1 === true);
        return { canRead, canWrite, known: true };
      }
    }
  }

  const hubRead = features.includes(CAPABILITY_TASKS_CONTRACTS);
  const hubWrite = features.includes(CAPABILITY_TASKS_WRITE_ROUTES);
  const assistantOn = input.assistantTasksKernel === true;
  const known = hubRead || typeof input.assistantTasksKernel === 'boolean';
  return {
    canRead: hubRead || assistantOn,
    canWrite: hubWrite || assistantOn,
    known
  };
}

/**
 * Shows the Core Tasks | Personal To-dos switcher ONLY when `tasks_kernel === true`
 * AND the hub/target manager explicitly advertises `tasks_contracts_v1`.
 */
export function shouldShowCoreTasksSwitcher(input: TasksKernelCapabilityInput): boolean {
  if (input.assistantTasksKernel !== true) return false;
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || '').trim();

  if (roster.length > 0) {
    if (target) {
      const entry = roster.find((m: TasksKernelManagerEntry) => m.id === target);
      if (entry) {
        return entry.tasks_contracts_v1 === true || features.includes(CAPABILITY_TASKS_CONTRACTS);
      }
    } else {
      const online = roster.filter((m: TasksKernelManagerEntry) => m.online);
      if (online.length > 0 && online.every((m: TasksKernelManagerEntry) => m.tasks_contracts_v1 === true)) {
        return true;
      }
    }
  }
  return features.includes(CAPABILITY_TASKS_CONTRACTS);
}

export function isTaskNotFound(status: number, code: string = ''): boolean {
  return status === 404 && code.trim() === CODE_TASK_NOT_FOUND;
}

export function isTasksContractsUnavailable(status: number, code: string = ''): boolean {
  return status === 409 && code.trim() === CODE_TASKS_CONTRACTS_UNAVAILABLE;
}

export function isTaskManagerOffline(status: number, code: string = ''): boolean {
  return status === 503 && code.trim() === CODE_ASSISTANT_OFFLINE;
}

export function buildTasksManagerHeaders(
  manager?: string,
  extra?: Record<string, string>
): Record<string, string> {
  const headers: Record<string, string> = {};
  const clean = (manager || '').trim();
  if (clean) headers[TASKS_MANAGER_HEADER] = clean;
  if (extra) {
    for (const k of Object.keys(extra)) {
      if (extra[k]) headers[k] = extra[k];
    }
  }
  return headers;
}

export function buildCoreTasksListRequest(opts: {
  filter?: CoreTasksTabFilter;
  limit?: number;
  cursor?: string;
  manager?: string;
  etag?: string;
} = {}): TasksKernelHttpRequest {
  const params: string[] = [];
  if (opts.filter && CORE_TASKS_TAB_FILTERS.includes(opts.filter)) {
    params.push('filter=' + enc(opts.filter));
  }
  if (opts.limit !== undefined && Number.isFinite(opts.limit) && opts.limit > 0) {
    params.push('limit=' + enc(String(Math.trunc(opts.limit))));
  }
  if (opts.cursor && opts.cursor.trim()) {
    params.push('cursor=' + enc(opts.cursor.trim()));
  }
  const path = '/api/v1/tasks' + (params.length > 0 ? '?' + params.join('&') : '');
  const extra: Record<string, string> = {};
  if (opts.etag && opts.etag.trim()) {
    extra['If-None-Match'] = opts.etag.trim();
  }
  return {
    path,
    method: 'GET',
    headers: buildTasksManagerHeaders(opts.manager, extra)
  };
}

export function buildCoreTasksRevisionRequest(opts: {
  manager?: string;
  etag?: string;
} = {}): TasksKernelHttpRequest {
  const extra: Record<string, string> = {};
  if (opts.etag && opts.etag.trim()) {
    extra['If-None-Match'] = opts.etag.trim();
  }
  return {
    path: '/api/v1/tasks/revision',
    method: 'GET',
    headers: buildTasksManagerHeaders(opts.manager, extra)
  };
}

export function buildCoreTaskDetailRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'GET',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskTimelineRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/timeline',
    method: 'GET',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskCreateRequest(
  title: string,
  notes: string = '',
  manager?: string,
  opId: string = ''
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['title'] = title.trim();
  if (notes !== undefined && notes.length > 0) {
    body['notes'] = notes;
  }
  const extra: Record<string, string> = {};
  if (opId.trim()) extra[TASKS_OP_ID_HEADER] = opId.trim();
  return {
    path: '/api/v1/tasks',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager, extra),
    body
  };
}

export function buildCoreTaskEditRequest(
  id: string,
  patch: { readonly title?: string; readonly notes?: string; readonly done?: boolean },
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  if (patch.title !== undefined) body['title'] = patch.title;
  if (patch.notes !== undefined) body['notes'] = patch.notes;
  if (patch.done !== undefined) body['done'] = patch.done;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'PATCH',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskDeleteRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskQuietRequest(id: string, quiet: boolean, manager?: string): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['quiet'] = quiet;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/quiet',
    method: 'PUT',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskSeenRequest(id: string, seen: boolean, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/seen',
    method: seen ? 'PUT' : 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskAcceptRequest(
  id: string,
  input: { readonly asked_at: string; readonly option?: string; readonly response?: string },
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['asked_at'] = input.asked_at;
  if (input.option !== undefined) body['option'] = input.option;
  if (input.response !== undefined) body['response'] = input.response;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/accept',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskDoneCheckRequest(id: string, apply: boolean = true, manager?: string): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['apply'] = apply;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/done-check',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskRetryRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/retry',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function extractTasksHttpHeaders(
  headers: Record<string, string | readonly string[] | undefined> | undefined
): { readonly etag: string; readonly revision: string } {
  if (!headers) return { etag: '', revision: '' };
  let etag = '';
  let revision = '';
  for (const key of Object.keys(headers)) {
    const lower = key.toLowerCase();
    const rawVal = headers[key];
    const val = typeof rawVal === 'string'
      ? rawVal.trim()
      : Array.isArray(rawVal) && rawVal.length > 0 && typeof rawVal[0] === 'string'
        ? rawVal[0].trim()
        : '';
    if (lower === 'etag' && val) etag = val;
    if (lower === TASK_REVISION_HEADER.toLowerCase() && val) revision = val;
  }
  return { etag, revision };
}

function parseTaskWait(raw: Object | undefined): TasksKernelWaitInfo | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const rawKind = asStr(obj, 'kind').trim();
  if (!rawKind) return undefined;
  return {
    kind: normalizeTasksKernelWaitKind(rawKind),
    rawKind,
    reason: asStr(obj, 'reason').trim(),
    wake_at: asStr(obj, 'wake_at').trim(),
    until: asStr(obj, 'until').trim()
  };
}

export function parseCoreTaskSummary(raw: Object | undefined): TasksKernelItemSummary | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const id = asStr(obj, 'id').trim();
  if (!id) return undefined;
  const rawPhase = asStr(obj, 'phase').trim();
  return {
    id,
    manager: asStr(obj, 'manager').trim(),
    title: asStr(obj, 'title'),
    phase: normalizeTasksKernelPhase(rawPhase),
    rawPhase,
    updated_at: asStr(obj, 'updated_at').trim(),
    wait: parseTaskWait(obj['wait'])
  };
}

export function parseCoreTasksListResponse(
  raw: Record<string, Object> | undefined,
  status: number = 200,
  headers: Record<string, string | readonly string[] | undefined> = {},
  previousEtag: string = '',
  previousRevision: string = ''
): TasksKernelListResponse {
  const meta = extractTasksHttpHeaders(headers);
  if (status === 304) {
    return {
      notModified: true,
      tasks: [],
      counts: { open: 0, closed: 0, needs_you: 0 },
      next_cursor: '',
      etag: meta.etag || previousEtag,
      revision: meta.revision || previousRevision
    };
  }
  const tasksRaw = raw && Array.isArray(raw['tasks']) ? (raw['tasks'] as Object[]) : [];
  const tasks: TasksKernelItemSummary[] = [];
  for (const row of tasksRaw) {
    const parsed = parseCoreTaskSummary(row);
    if (parsed) tasks.push(parsed);
  }
  const countsObj = asObj(raw ? raw['counts'] : undefined);
  return {
    notModified: false,
    tasks,
    counts: {
      open: asInt(countsObj, 'open'),
      closed: asInt(countsObj, 'closed'),
      needs_you: asInt(countsObj, 'needs_you')
    },
    next_cursor: asStr(raw, 'next_cursor').trim(),
    etag: meta.etag,
    revision: meta.revision
  };
}

export function parseCoreTaskDetailResponse(
  raw: Record<string, Object> | undefined
): TasksKernelDetailResponse | undefined {
  const taskObj = asObj(raw ? raw['task'] : undefined);
  if (!taskObj) return undefined;
  const id = asStr(taskObj, 'id').trim();
  if (!id) return undefined;

  const rawPhase = asStr(taskObj, 'phase').trim();
  const waitStateObj = asObj(taskObj['wait_state']);
  const waitState: TasksKernelWaitStateInfo | undefined = waitStateObj
    ? {
        waiting_on: asStr(waitStateObj, 'waiting_on').trim(),
        reason: asStr(waitStateObj, 'reason').trim(),
        until: asStr(waitStateObj, 'until').trim()
      }
    : undefined;

  const extObj = asObj(taskObj['external_run']);
  const externalRun: TasksKernelExternalRunInfo | undefined = extObj && asStr(extObj, 'source').trim()
    ? {
        source: asStr(extObj, 'source').trim(),
        run_id: asStr(extObj, 'run_id').trim(),
        status: asStr(extObj, 'status').trim(),
        updated_at: asStr(extObj, 'updated_at').trim(),
        summary: asStr(extObj, 'summary').trim(),
        url: asStr(extObj, 'url').trim()
      }
    : undefined;

  const askObj = asObj(taskObj['ask']);
  const askOptionsRaw = askObj && Array.isArray(askObj['options']) ? (askObj['options'] as Object[]) : [];
  const askOptions: TasksKernelAskOption[] = [];
  for (const rawOpt of askOptionsRaw) {
    const optObj = asObj(rawOpt);
    const label = asStr(optObj, 'label').trim();
    if (label) {
      askOptions.push({ label, leads_to: asStr(optObj, 'leads_to').trim() });
    }
  }
  const askLinks = extractTaskAskDeliverables(askObj, id);
  const ask: TasksKernelAskInfo | undefined = askObj && (asStr(askObj, 'verdict').trim() || asStr(askObj, 'question').trim() || askLinks.length > 0)
    ? {
        verdict: asStr(askObj, 'verdict').trim(),
        summary: asStr(askObj, 'summary').trim(),
        question: asStr(askObj, 'question').trim(),
        headline: asStr(askObj, 'headline').trim() || undefined,
        detail: asStr(askObj, 'detail').trim() || undefined,
        outcome: asStr(askObj, 'outcome').trim(),
        recommend: asStr(askObj, 'recommend').trim(),
        why_owner: asStr(askObj, 'why_owner').trim() || undefined,
        cost_of_waiting: asStr(askObj, 'cost_of_waiting').trim() || undefined,
        asked_at: asStr(askObj, 'asked_at').trim(),
        options: askOptions,
        links: askLinks
      }
    : undefined;

  const criteriaRaw = raw && Array.isArray(raw['criteria']) ? (raw['criteria'] as Object[]) : [];
  let criteriaMet = 0;
  for (const c of criteriaRaw) {
    const cObj = asObj(c);
    if (asBool(cObj, 'met')) criteriaMet++;
  }

  const roundsRaw = raw && Array.isArray(raw['rounds']) ? (raw['rounds'] as Object[]) : [];

  const decisionsRaw = raw && Array.isArray(raw['decisions']) ? (raw['decisions'] as Object[]) : [];
  const decisions: TasksKernelDecisionItem[] = [];
  for (const d of decisionsRaw) {
    const dObj = asObj(d);
    const dId = asStr(dObj, 'id').trim();
    if (!dId) continue;
    decisions.push({
      id: dId,
      todo_id: asStr(dObj, 'todo_id').trim(),
      question: asStr(dObj, 'question').trim(),
      choice: asStr(dObj, 'choice').trim(),
      reason: asStr(dObj, 'reason').trim(),
      source: asStr(dObj, 'source').trim(),
      superseded_by: asStr(dObj, 'superseded_by').trim(),
      created_at: asStr(dObj, 'created_at').trim(),
      links: extractDecisionRecordDeliverables(dObj, asStr(dObj, 'todo_id').trim() || id)
    });
  }

  const linksRaw = raw && Array.isArray(raw['links']) ? (raw['links'] as Object[]) : [];
  const links: TasksKernelLinkItem[] = [];
  for (const l of linksRaw) {
    const lObj = asObj(l);
    const lId = asStr(lObj, 'id').trim();
    if (!lId) continue;
    links.push({
      id: lId,
      kind: asStr(lObj, 'kind').trim(),
      role: asStr(lObj, 'role').trim(),
      label: asStr(lObj, 'label').trim(),
      url: asStr(lObj, 'url').trim(),
      delivery_state: asStr(lObj, 'delivery_state').trim()
    });
  }

  const gatesRaw = raw && Array.isArray(raw['gates']) ? (raw['gates'] as Object[]) : [];
  const gates: TasksKernelGateItem[] = [];
  for (const g of gatesRaw) {
    const gObj = asObj(g);
    const gId = asStr(gObj, 'id').trim();
    if (!gId) continue;
    gates.push({
      id: gId,
      kind: asStr(gObj, 'kind').trim(),
      target: asStr(gObj, 'target').trim(),
      state: asStr(gObj, 'state').trim()
    });
  }

  const rawLinksObjs: Record<string, Object>[] = [];
  for (const l of linksRaw) {
    const lObj = asObj(l);
    if (lObj) rawLinksObjs.push(lObj);
  }
  const deliverableLinks = extractTodoDetailDeliverables(taskObj, askObj, rawLinksObjs);

  return {
    task: {
      id,
      manager: asStr(taskObj, 'manager').trim(),
      title: asStr(taskObj, 'title'),
      notes: asStr(taskObj, 'notes'),
      phase: normalizeTasksKernelPhase(rawPhase),
      rawPhase,
      updated_at: asStr(taskObj, 'updated_at').trim(),
      created_at: asStr(taskObj, 'created_at').trim(),
      done_at: asStr(taskObj, 'done_at').trim(),
      cancelled_at: asStr(taskObj, 'cancelled_at').trim(),
      start_error: asStr(taskObj, 'start_error').trim(),
      quiet: asBool(taskObj, 'quiet'),
      stage: asStr(taskObj, 'stage').trim(),
      stage_kind: asStr(taskObj, 'stage_kind').trim(),
      wait: parseTaskWait(taskObj['wait']),
      wait_state: waitState,
      external_run: externalRun,
      ask
    },
    criteriaCount: criteriaRaw.length,
    criteriaMetCount: criteriaMet,
    roundsCount: roundsRaw.length,
    decisions,
    links,
    gates,
    deliverableLinks
  };
}

export function matchesCoreTaskFilter(
  task: TasksKernelItemSummary,
  filter: CoreTasksTabFilter,
  query: string = ''
): boolean {
  const terminal = isTerminalCoreTaskPhase(task.phase);
  if (filter === 'active' && terminal) return false;
  if (filter === 'needs_you' && task.phase !== 'needs_you') return false;
  if (filter === 'closed' && !terminal) return false;

  const q = query.trim().toLocaleLowerCase();
  if (!q) return true;
  return (
    task.title.toLocaleLowerCase().includes(q) ||
    task.id.toLocaleLowerCase().includes(q) ||
    (task.wait?.reason || '').toLocaleLowerCase().includes(q)
  );
}

export function filterCoreTaskSummaries(
  tasks: readonly TasksKernelItemSummary[],
  filter: CoreTasksTabFilter,
  query: string = ''
): TasksKernelItemSummary[] {
  return tasks.filter((task: TasksKernelItemSummary) => matchesCoreTaskFilter(task, filter, query));
}

export function coreTaskCompositeKey(manager: string, id: string): string {
  return (manager || '').trim() + '\u0000' + (id || '').trim();
}

export function mergeCoreTaskPages(
  existing: readonly TasksKernelItemSummary[],
  incoming: readonly TasksKernelItemSummary[]
): TasksKernelItemSummary[] {
  const seen = new Set<string>();
  const out: TasksKernelItemSummary[] = [];
  for (const item of existing) {
    const key = coreTaskCompositeKey(item.manager, item.id);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  for (const item of incoming) {
    const key = coreTaskCompositeKey(item.manager, item.id);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  return out;
}

export function shouldContinueCoreTaskPaging(opts: {
  filter: CoreTasksTabFilter;
  tasks: readonly TasksKernelItemSummary[];
  counts: TasksKernelCounts;
  nextCursor?: string;
}): boolean {
  if (!opts.nextCursor || !opts.nextCursor.trim()) return false;
  if (opts.filter === 'active') {
    return opts.tasks.filter((t: TasksKernelItemSummary) => !isTerminalCoreTaskPhase(t.phase)).length < opts.counts.open;
  }
  if (opts.filter === 'needs_you') {
    return opts.tasks.filter((t: TasksKernelItemSummary) => t.phase === 'needs_you').length < opts.counts.needs_you;
  }
  return opts.tasks.filter((t: TasksKernelItemSummary) => isTerminalCoreTaskPhase(t.phase)).length < opts.counts.closed;
}

// ── Inbox linked-task progress projection, follow targets & TaskInboxRoutes (#23350 Stage 1/2/3) ──

export const ROUTE_TASK_LINK_INBOX: string = '/api/v1/tasks/{id}/inbox-items';
export const ROUTE_TASK_UNLINK_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}';
export const ROUTE_TASK_CONFIRM_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}/confirm';
export const ROUTE_TASK_REBIND_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}/rebind';
export const ROUTE_TASK_UNDO_INBOX: string = '/api/v1/tasks/{id}/inbox-items/undo';
export const ROUTE_TASK_FROM_INBOX: string = '/api/v1/tasks/from-inbox';
export const ROUTE_TASK_BIND_INBOX: string = '/api/v1/tasks/{id}/inbox-entity-binding';
export const ROUTE_EXTERNAL_SOURCE_BINDINGS: string = '/api/v1/assistant/external-source-bindings';

export type TasksKernelLinkState = 'confirmed' | 'suggested' | 'unknown';
export type TasksKernelTaskVia = 'link' | 'entity' | 'forward' | 'agent' | 'unknown';
export type TasksKernelLinkSourceKind =
  | 'manual'
  | 'url'
  | 'judge'
  | 'forward'
  | 'handoff'
  | 'plan'
  | 'binding'
  | '';
export type TasksKernelLinkConfidence = 'high' | 'medium' | 'low' | '';
export type TasksKernelTaskProgressState =
  | 'working'
  | 'waiting_on_you'
  | 'done_for_review'
  | 'stuck'
  | 'unknown';
export type TasksKernelInboxFollowTargetKind =
  | 'counterparty'
  | 'task'
  | 'external_entity'
  | ''
  | 'unknown';
export type TasksKernelConnectorThreadState = 'open' | 'merged' | 'closed' | 'draft' | '';
export type TasksKernelInboxNowState =
  | 'confirm_reply'
  | 'confirm_agent'
  | 'confirm_handoff'
  | 'confirm_todo'
  | 'decide'
  | 'queued'
  | 'looking'
  | 'agent_working'
  | 'waiting'
  | 'follow_up_ask'
  | 'check_due'
  | 'failed'
  | 'needs_you'
  | 'fyi'
  | 'folded'
  | 'done_replied'
  | 'done_manager'
  | 'done_user'
  | 'done_read'
  | 'done_dismissed'
  | 'done_muted'
  | 'done_superseded'
  | 'done_aged_out'
  | '';

export interface TasksKernelLinkedTask {
  readonly id: string;
  readonly title: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly via: TasksKernelTaskVia;
  readonly rawVia: string;
  readonly binding_id: string;
  readonly following: boolean;
  readonly link_id: string;
  readonly link_state: TasksKernelLinkState;
  readonly rawLinkState: string;
  readonly source_kind: TasksKernelLinkSourceKind;
  readonly rawSourceKind: string;
  readonly confidence: TasksKernelLinkConfidence;
  readonly rawConfidence: string;
  readonly progress_state?: TasksKernelTaskProgressState;
  readonly rawProgressState: string;
  readonly progress_summary: string;
  readonly progress_on: string;
  readonly progress_at: string;
  readonly leader_name: string;
  readonly leader_machine_id: string;
  readonly leader_session_id: string;
  readonly status_line: string;
}

export interface TasksKernelLinkedTaskGroups {
  readonly confirmed: TasksKernelLinkedTask[];
  readonly suggested: TasksKernelLinkedTask[];
}

export interface TasksKernelSessionTarget {
  readonly machineId: string;
  readonly sessionId: string;
  readonly leaderName: string;
}

export interface TasksKernelInboxFollow {
  readonly target_kind: TasksKernelInboxFollowTargetKind;
  readonly rawTargetKind: string;
  readonly task_id: string;
  readonly external_ref: string;
  readonly who: string;
  readonly next: string;
  readonly note: string;
  readonly check_at: string;
  readonly checks: number;
  readonly due: boolean;
}

export interface TasksKernelInboxFollowTarget {
  readonly kind: 'task' | 'external_entity';
  readonly taskId: string;
  readonly externalRef: string;
  readonly label: string;
  readonly checkAt: string;
  readonly note: string;
}

export interface TasksKernelInboxSelection {
  readonly id: string;
  readonly version?: string;
}

export interface TasksKernelLinkInboxOptions {
  readonly mark_done?: boolean;
  readonly forward_once?: boolean;
  readonly manager?: string;
}

export interface TasksKernelInboxLinkGovernance {
  readonly canConfirm: boolean;
  readonly canDismiss: boolean;
  readonly canUnlink: boolean;
  readonly canRebind: boolean;
  readonly canStopFollowing: boolean;
}

const KNOWN_TASK_VIAS: readonly string[] = ['link', 'entity', 'forward', 'agent'];
const KNOWN_LINK_SOURCE_KINDS: readonly string[] = [
  'manual',
  'url',
  'judge',
  'forward',
  'handoff',
  'plan',
  'binding'
];
const KNOWN_LINK_CONFIDENCES: readonly string[] = ['high', 'medium', 'low'];
const KNOWN_PROGRESS_STATES: readonly string[] = [
  'working',
  'waiting_on_you',
  'done_for_review',
  'stuck'
];
const KNOWN_FOLLOW_TARGET_KINDS: readonly string[] = [
  'counterparty',
  'task',
  'external_entity'
];
const KNOWN_CONNECTOR_THREAD_STATES: readonly string[] = ['open', 'merged', 'closed', 'draft'];
const KNOWN_INBOX_NOW_STATES: readonly string[] = [
  'confirm_reply',
  'confirm_agent',
  'confirm_handoff',
  'confirm_todo',
  'decide',
  'queued',
  'looking',
  'agent_working',
  'waiting',
  'follow_up_ask',
  'check_due',
  'failed',
  'needs_you',
  'fyi',
  'folded',
  'done_replied',
  'done_manager',
  'done_user',
  'done_read',
  'done_dismissed',
  'done_muted',
  'done_superseded',
  'done_aged_out'
];

export function normalizeTasksKernelTaskVia(raw: string | undefined | null): TasksKernelTaskVia {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_TASK_VIAS.includes(clean) ? (clean as TasksKernelTaskVia) : 'unknown';
}

/**
 * Normalizes active `link_state`. Older (N-1) backends omit `link_state` on active links,
 * which gracefully normalizes to `'confirmed'`; unknown future non-empty values map to `'unknown'`
 * and are excluded from confirmed progress projection.
 */
export function normalizeTasksKernelLinkState(raw: string | undefined | null): TasksKernelLinkState {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (clean === '' || clean === 'confirmed') return 'confirmed';
  if (clean === 'suggested') return 'suggested';
  return 'unknown';
}

export function normalizeTasksKernelLinkSourceKind(raw: string | undefined | null): TasksKernelLinkSourceKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_LINK_SOURCE_KINDS.includes(clean) ? (clean as TasksKernelLinkSourceKind) : '';
}

export function normalizeTasksKernelLinkConfidence(raw: string | undefined | null): TasksKernelLinkConfidence {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_LINK_CONFIDENCES.includes(clean) ? (clean as TasksKernelLinkConfidence) : '';
}

export function normalizeTasksKernelTaskProgressState(
  raw: string | undefined | null
): TasksKernelTaskProgressState | undefined {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (!clean) return undefined;
  return KNOWN_PROGRESS_STATES.includes(clean) ? (clean as TasksKernelTaskProgressState) : 'unknown';
}

export function normalizeInboxFollowTargetKind(
  raw: string | undefined | null
): TasksKernelInboxFollowTargetKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (!clean) return '';
  return KNOWN_FOLLOW_TARGET_KINDS.includes(clean) ? (clean as TasksKernelInboxFollowTargetKind) : 'unknown';
}

export function normalizeConnectorThreadState(
  raw: string | undefined | null
): TasksKernelConnectorThreadState {
  const clean = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  return KNOWN_CONNECTOR_THREAD_STATES.includes(clean) ? (clean as TasksKernelConnectorThreadState) : '';
}

export function normalizeInboxNowState(raw: string | undefined | null): TasksKernelInboxNowState {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_INBOX_NOW_STATES.includes(clean) ? (clean as TasksKernelInboxNowState) : '';
}

export function isSuggestedLinkedTask(task: TasksKernelLinkedTask): boolean {
  return task.via !== 'entity' && task.link_state === 'suggested';
}

export function isConfirmedLinkedTask(task: TasksKernelLinkedTask): boolean {
  return task.link_state === 'confirmed';
}

export function parseInboxLinkedTask(raw: Object | undefined | null): TasksKernelLinkedTask | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const id = asStr(obj, 'id').trim();
  if (!id) return undefined;

  const rawPhase = asStr(obj, 'phase').trim();
  const rawVia = asStr(obj, 'via').trim();
  const rawLinkState = asStr(obj, 'link_state').trim();
  const rawSourceKind = asStr(obj, 'source_kind').trim();
  const rawConfidence = asStr(obj, 'confidence').trim();
  const rawProgressState = asStr(obj, 'progress_state').trim();

  const parsed: TasksKernelLinkedTask = {
    id,
    title: asStr(obj, 'title').trim(),
    phase: normalizeTasksKernelPhase(rawPhase),
    rawPhase,
    via: normalizeTasksKernelTaskVia(rawVia),
    rawVia,
    binding_id: asStr(obj, 'binding_id').trim(),
    following: asBool(obj, 'following', false),
    link_id: asStr(obj, 'link_id').trim(),
    link_state: normalizeTasksKernelLinkState(rawLinkState),
    rawLinkState,
    source_kind: normalizeTasksKernelLinkSourceKind(rawSourceKind),
    rawSourceKind,
    confidence: normalizeTasksKernelLinkConfidence(rawConfidence),
    rawConfidence,
    progress_state: normalizeTasksKernelTaskProgressState(rawProgressState),
    rawProgressState,
    progress_summary: asStr(obj, 'progress_summary').trim(),
    progress_on: asStr(obj, 'progress_on').trim(),
    progress_at: asStr(obj, 'progress_at').trim(),
    leader_name: asStr(obj, 'leader_name').trim(),
    leader_machine_id: asStr(obj, 'leader_machine_id').trim(),
    leader_session_id: asStr(obj, 'leader_session_id').trim(),
    status_line: asStr(obj, 'status_line').trim()
  };
  return parsed;
}

/**
 * Tolerant decoder for `linked_tasks`: accepts either the `linked_tasks` array directly
 * or an enclosing Inbox item object containing `linked_tasks`.
 */
export function parseInboxLinkedTasks(raw: Object | undefined | null): TasksKernelLinkedTask[] {
  let rows: Object[] = [];
  if (Array.isArray(raw)) {
    rows = raw as Object[];
  } else {
    const obj = asObj(raw);
    if (obj && Array.isArray(obj['linked_tasks'])) {
      rows = obj['linked_tasks'] as Object[];
    }
  }
  const out: TasksKernelLinkedTask[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < rows.length; i++) {
    const parsed = parseInboxLinkedTask(rows[i]);
    if (!parsed || seen.has(parsed.id)) continue;
    seen.add(parsed.id);
    out.push(parsed);
  }
  return out;
}

export function partitionInboxLinkedTasks(
  tasks: readonly TasksKernelLinkedTask[]
): TasksKernelLinkedTaskGroups {
  const confirmed: TasksKernelLinkedTask[] = [];
  const suggested: TasksKernelLinkedTask[] = [];
  for (let i = 0; i < tasks.length; i++) {
    const task = tasks[i];
    if (isConfirmedLinkedTask(task)) {
      confirmed.push(task);
    } else if (isSuggestedLinkedTask(task)) {
      suggested.push(task);
    }
  }
  const groups: TasksKernelLinkedTaskGroups = { confirmed, suggested };
  return groups;
}

function taskProgressUrgencyRank(state: TasksKernelTaskProgressState | undefined): number {
  if (state === 'waiting_on_you') return 4;
  if (state === 'stuck') return 3;
  if (state === 'done_for_review') return 2;
  if (state === 'working') return 1;
  return 0;
}

function parseProgressTimestamp(iso: string): number {
  const clean = (iso || '').trim();
  if (!clean) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(clean);
  return Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
}

function comparePrimaryConfirmedTasks(
  left: TasksKernelLinkedTask,
  leftIndex: number,
  right: TasksKernelLinkedTask,
  rightIndex: number
): number {
  // 1. Prefer non-empty status_line over blank status_line.
  const leftHasStatus = left.status_line.trim().length > 0 ? 1 : 0;
  const rightHasStatus = right.status_line.trim().length > 0 ? 1 : 0;
  if (leftHasStatus !== rightHasStatus) return rightHasStatus - leftHasStatus;

  // 2. Non-terminal phases outrank terminal phases (done / cancelled).
  const leftActive = isTerminalCoreTaskPhase(left.phase) ? 0 : 1;
  const rightActive = isTerminalCoreTaskPhase(right.phase) ? 0 : 1;
  if (leftActive !== rightActive) return rightActive - leftActive;

  // 3. progress_state urgency: waiting_on_you > stuck > done_for_review > working > other.
  const leftUrgency = taskProgressUrgencyRank(left.progress_state);
  const rightUrgency = taskProgressUrgencyRank(right.progress_state);
  if (leftUrgency !== rightUrgency) return rightUrgency - leftUrgency;

  // 4. following === true first, then newer progress_at, then preserve input order stably.
  const leftFollowing = left.following ? 1 : 0;
  const rightFollowing = right.following ? 1 : 0;
  if (leftFollowing !== rightFollowing) return rightFollowing - leftFollowing;

  const leftAt = parseProgressTimestamp(left.progress_at);
  const rightAt = parseProgressTimestamp(right.progress_at);
  if (leftAt !== rightAt) return rightAt > leftAt ? 1 : -1;

  return leftIndex - rightIndex;
}

/**
 * Selects the primary confirmed linked task for list-row `status_line` projection using
 * deterministic cross-platform priority (matching Web & backend ID-ordered `linked_tasks`):
 * 1. Strictly excludes `suggested` and `unknown` links; prefers non-empty `status_line`.
 * 2. Non-terminal phase (`done`/`cancelled` last).
 * 3. `progress_state` urgency (`waiting_on_you` > `stuck` > `done_for_review` > `working` > other).
 * 4. `following === true` -> newer `progress_at` -> stable input order.
 */
export function primaryConfirmedLinkedTask(
  tasks: readonly TasksKernelLinkedTask[]
): TasksKernelLinkedTask | undefined {
  let best: TasksKernelLinkedTask | undefined = undefined;
  let bestIndex = -1;
  for (let i = 0; i < tasks.length; i++) {
    const task = tasks[i];
    if (!isConfirmedLinkedTask(task)) continue;
    if (best === undefined || comparePrimaryConfirmedTasks(task, i, best, bestIndex) < 0) {
      best = task;
      bestIndex = i;
    }
  }
  return best;
}

/**
 * Resolves the deep-link session target `(leader_machine_id, leader_session_id)` for a linked task.
 * Returns `undefined` when either coordinate is missing (e.g., N-1 hubs or idle tasks without a leader session).
 */
export function resolveInboxTaskSessionTarget(
  task: TasksKernelLinkedTask | undefined | null
): TasksKernelSessionTarget | undefined {
  if (!task) return undefined;
  const machineId = task.leader_machine_id.trim();
  const sessionId = task.leader_session_id.trim();
  if (!machineId || !sessionId) return undefined;
  const target: TasksKernelSessionTarget = {
    machineId,
    sessionId,
    leaderName: task.leader_name.trim()
  };
  return target;
}

function parseInboxFollowObject(obj: Record<string, Object>): TasksKernelInboxFollow | undefined {
  const rawTargetKind = asStr(obj, 'target_kind').trim();
  const taskId = asStr(obj, 'task_id').trim();
  const externalRef = asStr(obj, 'external_ref').trim();
  const who = asStr(obj, 'who').trim();
  const next = asStr(obj, 'next').trim();
  const note = asStr(obj, 'note').trim();
  const checkAt = asStr(obj, 'check_at').trim();
  const checks = asInt(obj, 'checks', 0);
  const due = asBool(obj, 'due', false);

  if (!rawTargetKind && !taskId && !externalRef && !who && !next && !note && !checkAt && checks === 0 && !due) {
    return undefined;
  }
  const parsed: TasksKernelInboxFollow = {
    target_kind: normalizeInboxFollowTargetKind(rawTargetKind),
    rawTargetKind,
    task_id: taskId,
    external_ref: externalRef,
    who,
    next,
    note,
    check_at: checkAt,
    checks,
    due
  };
  return parsed;
}

const ENCLOSING_INBOX_ITEM_MARKERS: readonly string[] = [
  'source',
  'title',
  'tier',
  'done_at',
  'linked_tasks',
  'now'
];

function isEnclosingInboxItemKeys(keys: readonly string[]): boolean {
  if (!keys.includes('id')) return false;
  for (let i = 0; i < ENCLOSING_INBOX_ITEM_MARKERS.length; i++) {
    if (keys.includes(ENCLOSING_INBOX_ITEM_MARKERS[i])) return true;
  }
  return false;
}

/**
 * Tolerant decoder for Stage 2 `InboxFollow`: accepts either the `follow` object directly
 * or an enclosing Inbox item object containing `follow`.
 */
export function parseInboxFollow(raw: Object | undefined | null): TasksKernelInboxFollow | undefined {
  const top = asObj(raw);
  if (!top) return undefined;
  const keys = Object.keys(top);
  if (keys.includes('follow')) {
    const nested = asObj(top['follow']);
    if (!nested) return undefined;
    return parseInboxFollowObject(nested);
  }
  if (isEnclosingInboxItemKeys(keys)) {
    return undefined;
  }
  return parseInboxFollowObject(top);
}

export function resolveInboxFollowTarget(
  follow: TasksKernelInboxFollow | undefined | null,
  linkedTasks: readonly TasksKernelLinkedTask[] = []
): TasksKernelInboxFollowTarget | undefined {
  if (!follow) return undefined;
  const note = follow.note || follow.next;
  if (follow.target_kind === 'task') {
    if (!follow.task_id) return undefined;
    let linkedTitle = '';
    for (let i = 0; i < linkedTasks.length; i++) {
      if (linkedTasks[i].id === follow.task_id && linkedTasks[i].title) {
        linkedTitle = linkedTasks[i].title;
        break;
      }
    }
    const label = linkedTitle || follow.who || follow.task_id;
    const target: TasksKernelInboxFollowTarget = {
      kind: 'task',
      taskId: follow.task_id,
      externalRef: '',
      label,
      checkAt: follow.check_at,
      note
    };
    return target;
  }
  if (follow.target_kind === 'external_entity') {
    if (!follow.external_ref) return undefined;
    const label = follow.who || follow.external_ref;
    const target: TasksKernelInboxFollowTarget = {
      kind: 'external_entity',
      taskId: '',
      externalRef: follow.external_ref,
      label,
      checkAt: follow.check_at,
      note
    };
    return target;
  }
  return undefined;
}

export function taskProgressStateLabelKey(
  state: TasksKernelTaskProgressState | undefined
): string {
  if (state === 'working') return 'inbox_task_progress_working';
  if (state === 'waiting_on_you') return 'inbox_task_progress_waiting_on_you';
  if (state === 'done_for_review') return 'inbox_task_progress_done_for_review';
  if (state === 'stuck') return 'inbox_task_progress_stuck';
  return '';
}

export function taskProgressStateTone(
  state: TasksKernelTaskProgressState | undefined
): 'needs' | 'working' | 'unread' | 'danger' | 'teal' | 'neutral' {
  if (state === 'waiting_on_you') return 'needs';
  if (state === 'working') return 'working';
  if (state === 'done_for_review') return 'teal';
  if (state === 'stuck') return 'danger';
  return 'neutral';
}

export function inboxNowLabelKey(raw: string | undefined | null): string {
  const normalized = normalizeInboxNowState(raw);
  return normalized ? 'inbox_now_' + normalized : '';
}

export function inboxNowTone(
  raw: string | undefined | null
): 'needs' | 'working' | 'danger' | 'teal' | 'neutral' {
  const normalized = normalizeInboxNowState(raw);
  if (normalized === 'failed') return 'danger';
  if (
    normalized === 'confirm_reply' ||
    normalized === 'confirm_agent' ||
    normalized === 'confirm_handoff' ||
    normalized === 'confirm_todo' ||
    normalized === 'decide' ||
    normalized === 'follow_up_ask' ||
    normalized === 'check_due' ||
    normalized === 'needs_you'
  ) {
    return 'needs';
  }
  if (
    normalized === 'queued' ||
    normalized === 'looking' ||
    normalized === 'agent_working' ||
    normalized === 'waiting'
  ) {
    return 'working';
  }
  return 'neutral';
}

export function connectorThreadStateLabelKey(raw: string | undefined | null): string {
  const normalized = normalizeConnectorThreadState(raw);
  return normalized ? 'connector_thread_state_' + normalized : '';
}

export function connectorThreadStateTone(
  raw: string | undefined | null
): 'ai' | 'danger' | 'unread' | 'neutral' {
  const normalized = normalizeConnectorThreadState(raw);
  if (normalized === 'merged') return 'ai';
  if (normalized === 'closed') return 'danger';
  if (normalized === 'open') return 'unread';
  return 'neutral';
}

/**
 * Checks whether the target manager (or single-manager Hub) explicitly advertises `tasks_inbox_v1`.
 * Parity with `supportsTasksInbox` in `web/src/features/tasks/api.ts`.
 */
export function supportsTasksInbox(input: TasksKernelCapabilityInput): boolean {
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || input.defaultManager || '').trim();
  if (roster.length > 0 && target) {
    const entry = roster.find((m: TasksKernelManagerEntry) => m.id === target);
    if (entry) {
      return entry.online && entry.tasks_inbox_v1 === true;
    }
  }
  return features.includes(CAPABILITY_TASKS_INBOX);
}

export function isFullViewerRole(viewerRole: string | undefined | null): boolean {
  return (viewerRole || '').trim().toLowerCase() === 'full';
}

/**
 * Governance actions on Inbox task links require BOTH `tasks_inbox_v1` capability
 * AND a full-access viewer role (`viewerRole === 'full'`).
 */
export function canGovernInboxTaskLinks(
  input: TasksKernelCapabilityInput,
  viewerRole: string | undefined | null
): boolean {
  return isFullViewerRole(viewerRole) && supportsTasksInbox(input);
}

export function resolveInboxTaskLinkGovernance(
  task: TasksKernelLinkedTask,
  canGovern: boolean
): TasksKernelInboxLinkGovernance {
  const isEntity = task.via === 'entity';
  const suggested = isSuggestedLinkedTask(task);
  const gov: TasksKernelInboxLinkGovernance = {
    canConfirm: canGovern && suggested,
    canDismiss: canGovern && !isEntity && suggested,
    canUnlink: canGovern && !isEntity && !suggested,
    canRebind: canGovern && !isEntity,
    canStopFollowing: canGovern && isEntity && task.binding_id.length > 0
  };
  return gov;
}

// ── TaskInboxRoutes request builders (aligned with server/internal/assistant/task/taskapp/routes.go) ──

export function buildConfirmInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()) + '/confirm',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}

/**
 * Builds the `DELETE /api/v1/tasks/{id}/inbox-items/{inbox_id}` request used by the server
 * for both dismissing a suggested link and unlinking a confirmed link.
 */
export function buildUnlinkInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}

export function buildRebindInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  toTaskId: string,
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['to_task_id'] = (toTaskId || '').trim();
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()) + '/rebind',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
  return req;
}

export function buildLinkInboxItemsToTaskRequest(
  taskId: string,
  items: readonly TasksKernelInboxSelection[],
  opts?: TasksKernelLinkInboxOptions
): TasksKernelHttpRequest {
  const wireItems: Record<string, Object>[] = [];
  for (let i = 0; i < items.length; i++) {
    const cleanId = (items[i].id || '').trim();
    if (!cleanId) continue;
    const entry: Record<string, Object> = {};
    entry['id'] = cleanId;
    const cleanVer = (items[i].version || '').trim();
    if (cleanVer) entry['version'] = cleanVer;
    wireItems.push(entry);
  }
  const body: Record<string, Object> = {};
  body['items'] = wireItems;
  if (opts && opts.mark_done === true) body['mark_done'] = true;
  if (opts && opts.forward_once === true) body['forward_once'] = true;
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items',
    method: 'POST',
    headers: buildTasksManagerHeaders(opts ? opts.manager : undefined),
    body
  };
  return req;
}

export function buildDeleteExternalBindingRequest(
  bindingId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: ROUTE_EXTERNAL_SOURCE_BINDINGS + '/' + enc((bindingId || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}
