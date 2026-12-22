import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  explicitTodoItemType,
  filterTodosByScope,
  isWorkTodoRecord,
  normalizeTodoScope,
  preserveTodoClassificationOnWrite,
  TODO_SCOPE_OPTIONS,
  todoEffectiveItemType,
  todoMatchesScope,
  todoScopeLabelKey,
  todoScopeStorageKey
} from '../entry/src/main/ets/core/TodoScopeFilter.ts';

import {
  buildLabsSeenPayload,
  isConfigurationConflict,
  managerHeader
} from '../entry/src/main/ets/core/LabsSettings.ts';

import {
  buildCoreTaskAcceptRequest,
  buildCoreTaskCreateRequest,
  buildCoreTaskDeleteRequest,
  buildCoreTaskDetailRequest,
  buildCoreTaskDoneCheckRequest,
  buildCoreTaskEditRequest,
  buildCoreTaskQuietRequest,
  buildCoreTaskRetryRequest,
  buildCoreTaskSeenRequest,
  buildCoreTasksListRequest,
  buildCoreTasksRevisionRequest,
  CAPABILITY_TASKS_CONTRACTS,
  CORE_TASKS_SPLIT_TABS,
  CORE_TASKS_TAB_FILTERS,
  coreTaskPhaseLabelKey,
  coreTaskPhaseTone,
  coreTaskWaitLabelKey,
  extractTasksHttpHeaders,
  filterCoreTaskSummaries,
  isTaskManagerOffline,
  isTaskNotFound,
  isTasksContractsUnavailable,
  isTerminalCoreTaskPhase,
  mergeCoreTaskPages,
  parseCoreTaskDetailResponse,
  taskOptionEffect,
  taskStructuredQuestion,
  parseCoreTasksListResponse,
  resolveTasksCapability,
  shouldContinueCoreTaskPaging,
  TASK_REVISION_HEADER
} from '../entry/src/main/ets/core/TasksKernel.ts';

import {
  buildKanbanBoardData,
  kanbanStatusLabelKey
} from '../entry/src/main/ets/core/TodoKanban.ts';
import {
  buildPersonalTodoCalendarRequest,
  buildPersonalTodoDelegateRequest,
  buildPersonalTodoHandoffOffersRequest,
  buildPersonalTodoHandoffRequest,
  buildPersonalTodoItemRequest,
  buildPersonalTodoItemsRequest,
  buildPersonalTodoRestoreRequest,
  buildPersonalTodoSomedayRequest,
  parsePersonalTodoCalendar,
  parsePersonalTodoHandoffOffers,
  parsePersonalTodoHandoffResult,
  parsePersonalTodoItemResponse,
  parsePersonalTodoPage
} from '../entry/src/main/ets/core/PersonalTodos.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w36c-stub:arkts', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w36c-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w36c-stub:mutation-store', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'w36c-stub:client', shortCircuit: true };
    }
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'w36c-stub:repository', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') {
      return { url: 'w36c-stub:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (specifier.endsWith('.ts') || specifier.endsWith('.ets')) {
        return { url: base.href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) {
        return { url: tsUrl.href, shortCircuit: true };
      }
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w36c-stub:arkts') {
      return { format: 'module', source: 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };', shortCircuit: true };
    }
    if (url === 'w36c-stub:local-store') {
      return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    }
    if (url === 'w36c-stub:mutation-store') {
      return { format: 'module', source: 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }', shortCircuit: true };
    }
    if (url === 'w36c-stub:client') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url === 'w36c-stub:repository') {
      return {
        format: 'module',
        source: `
          export function segment(value) { return encodeURIComponent(value); }
          export class HubRepository {}
        `,
        shortCircuit: true
      };
    }
    if (url === 'w36c-stub:transport') {
      return {
        format: 'module',
        source: `
          export class EndpointConfig {
            constructor(baseUrl, hubId, token, pin, managerId = '') {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId });
            }
          }
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false) {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            close() {}
          }
        `,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { TodoWorkspace, TodoWorkspaceItem } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { TODO_BOARD_SECTION_KEYS } = await import('../entry/src/main/ets/models/TodoBoardWire.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function makeTodoRow(id, fields = {}) {
  return {
    id,
    title: 'Todo ' + id,
    notes: '',
    manager: 'work',
    created_at: '2026-12-04T10:00:00Z',
    updated_at: '2026-12-04T10:00:00Z',
    agents: [],
    spaces: [],
    ...fields
  };
}

// Mirror server/internal/assistantwire.TaskWritten: the bare /tasks/{id} PATCH ack omits
// due_at/due_date/remind_at/priority/project. The wide fields only exist on /todos {todo}.
function narrowTaskWritten(row) {
  const out = {
    id: row.id,
    manager: row.manager || 'work',
    title: row.title,
    notes: row.notes || '',
    created_at: row.created_at || '2026-12-04T10:00:00Z',
    updated_at: row.updated_at
  };
  if (row.done_at) out.done_at = row.done_at;
  if (row.reopened_at) out.reopened_at = row.reopened_at;
  if (row.seen_at) out.seen_at = row.seen_at;
  out.quiet = !!row.quiet;
  if (row.external_run !== undefined) out.external_run = row.external_run;
  return structuredClone(out);
}

function makeWorkspaceHarness(todos = [], opts = {}) {
  const state = {
    manager: opts.manager || 'work',
    group: opts.group || 'profile-1',
    generation: 1,
    scope: 'hub:' + (opts.manager || 'work'),
    connected: true,
    todos: todos.map((t) => structuredClone(t)),
    views: new Map(opts.views || []),
    calls: [],
    sessions: opts.sessions || [],
    machines: opts.machines || [],
    conversations: opts.conversations || [],
    directions: opts.directions || []
  };
  const repo = {
    async call(path, method = 'GET', body = {}) {
      state.calls.push({ path, method, body: structuredClone(body) });
      const bare = path.split('?')[0];
      if (bare === '/api/v1/todos' && method === 'GET') {
        const res = { todos: structuredClone(state.todos) };
        if (opts.boardProjection) res.board = structuredClone(opts.boardProjection);
        if (opts.hubCounts) res.counts = structuredClone(opts.hubCounts);
        return res;
      }
      if (bare === '/api/v1/todos' && method === 'POST') {
        const created = makeTodoRow('created-' + String(state.todos.length + 1), {
          ...body,
          created_at: '2026-12-05T08:00:00Z',
          updated_at: '2026-12-05T08:00:00Z'
        });
        state.todos.unshift(created);
        return { todo: structuredClone(created) };
      }
      if ((bare.startsWith('/api/v1/todos/') || bare.startsWith('/api/v1/tasks/')) && method === 'PATCH') {
        const id = decodeURIComponent(bare.split('/')[4]);
        const idx = state.todos.findIndex((t) => t.id === id);
        const cur = idx >= 0 ? state.todos[idx] : makeTodoRow(id);
        const updated = { ...cur, ...body, updated_at: '2026-12-05T08:01:00Z' };
        if (idx >= 0) state.todos[idx] = updated;
        if (opts.minimalWriteReply) {
          const minimal = { id: updated.id, manager: updated.manager, title: updated.title, updated_at: updated.updated_at };
          return bare.startsWith('/api/v1/tasks/') ? { task: minimal } : { todo: minimal };
        }
        if (bare.startsWith('/api/v1/tasks/')) return { task: narrowTaskWritten(updated) };
        return { todo: structuredClone(updated) };
      }
      if (bare === '/api/v1/assistant/directions/tree' && method === 'GET') {
        return { directions: state.directions };
      }
      if (bare === '/api/v1/modules/task-workspace/board' && method === 'GET') {
        return opts.boardProjection ? structuredClone(opts.boardProjection) : {};
      }
      return { ok: true };
    }
  };
  const client = {
    connected: true,
    demo: false,
    sessions: state.sessions,
    machines: state.machines,
    conversations: state.conversations,
    knowledge: [],
    todosV2: opts.todosV2 ?? false,
    features: opts.features || [],
    managers: [],
    profile: { id: state.group, manager: state.manager },
    repo: () => repo,
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => g === state.generation && s === state.scope,
    operationBlocked: () => false,
    async loadView(key) { return state.views.get(state.scope + ':' + key) || ''; },
    viewRevision: () => 0,
    async saveView(key, value) { state.views.set(state.scope + ':' + key, value); },
    async viewFor() { return client; }
  };
  return { client, state };
}

// ── 1. Personal vs Work classifier parity & write-reply preservation ─────────

test('TodoScopeFilter classifier matches Web/Hub/iOS explicit item_type, audience, and agent-linked fields', () => {
  assert.deepEqual([...TODO_SCOPE_OPTIONS], ['all', 'work', 'personal']);
  assert.equal(normalizeTodoScope(undefined), 'all');
  assert.equal(normalizeTodoScope('bogus'), 'all');
  assert.equal(normalizeTodoScope('work'), 'work');
  assert.equal(normalizeTodoScope('personal'), 'personal');
  assert.equal(todoScopeLabelKey('all'), 'all');
  assert.equal(todoScopeLabelKey('work'), 'todo_scope_work');
  assert.equal(todoScopeLabelKey('personal'), 'todo_scope_personal');
  assert.equal(todoScopeStorageKey('prof-1', 'mgr-a'), 'todo:scope:["prof-1","mgr-a"]');

  for (const t of ['personal', 'quick', 'concern']) {
    assert.equal(explicitTodoItemType(t), 'personal');
    const row = { id: 'p', item_type: t, audience: 'autonomous', plan_id: 'plan-1', agents: [{ session_id: 's1' }] };
    assert.equal(isWorkTodoRecord(row), false, `explicit ${t} must override task signals`);
    assert.equal(todoEffectiveItemType(row), 'personal');
    assert.equal(todoMatchesScope(row, 'personal'), true);
    assert.equal(todoMatchesScope(row, 'work'), false);
    assert.equal(todoMatchesScope(row, 'all'), true);
  }

  for (const t of ['task', 'goal']) {
    assert.equal(explicitTodoItemType(t), 'task');
    const row = { id: 'w', item_type: t, audience: 'human' };
    assert.equal(isWorkTodoRecord(row), true, `explicit ${t} must override human audience`);
    assert.equal(todoEffectiveItemType(row), 'task');
    assert.equal(todoMatchesScope(row, 'work'), true);
    assert.equal(todoMatchesScope(row, 'personal'), false);
  }

  assert.equal(isWorkTodoRecord({ audience: 'autonomous' }), true);
  assert.equal(isWorkTodoRecord({ audience: 'human', brief: {}, origin: 'conv-1' }), false);

  const workSignals = [
    { agents: [{ machine_id: 'm1', session_id: 's1' }] },
    { supervision: {} },
    { brief: {} },
    { external_run: { source: 'gh', run_id: '1' } },
    { origin: 'conv-main' },
    { plan_id: 'plan-1' },
    { part_of: 'parent-1' },
    { start_error: 'agent failed' },
    { session_id: 'sess-9' },
    { worker: 'claude' },
    { agent: 'codex' },
    { kind: 'task' },
    { item_type: 'future_unknown', origin: 'conv-main' }
  ];
  for (const sig of workSignals) {
    assert.equal(isWorkTodoRecord(sig), true, `expected work for ${JSON.stringify(sig)}`);
    const item = new TodoWorkspaceItem(makeTodoRow('sig', sig));
    assert.equal(item.isWorkTodo(), true, `TodoWorkspaceItem.isWorkTodo() expected true for ${JSON.stringify(sig)}`);
  }

  const personalSignals = [
    { due_date: '2026-12-05' },
    { origin: '', plan_id: '', start_error: '', brief: null, supervision: null },
    { agents: [] }
  ];
  for (const sig of personalSignals) {
    assert.equal(isWorkTodoRecord(sig), false, `expected personal for ${JSON.stringify(sig)}`);
    const item = new TodoWorkspaceItem(makeTodoRow('pers', sig));
    assert.equal(item.isWorkTodo(), false, `TodoWorkspaceItem.isWorkTodo() expected false for ${JSON.stringify(sig)}`);
  }

  const mixed = [
    { id: '1', item_type: 'personal' },
    { id: '2', item_type: 'task' },
    { id: '3', session_id: 's-3' }
  ];
  assert.deepEqual(filterTodosByScope(mixed, 'all', isWorkTodoRecord).map((x) => x.id), ['1', '2', '3']);
  assert.deepEqual(filterTodosByScope(mixed, 'work', isWorkTodoRecord).map((x) => x.id), ['2', '3']);
  assert.deepEqual(filterTodosByScope(mixed, 'personal', isWorkTodoRecord).map((x) => x.id), ['1']);
});

test('preserveTodoClassificationOnWrite retains item_type, audience, and brief marker when PATCH omits them', async () => {
  const prevWithType = { id: 't1', title: 'Old', item_type: 'task', audience: 'autonomous' };
  const preservedType = preserveTodoClassificationOnWrite(prevWithType, { id: 't1', title: 'New' });
  assert.equal(preservedType.item_type, 'task');
  assert.equal(preservedType.audience, 'autonomous');
  assert.equal(isWorkTodoRecord(preservedType), true);

  const prevWithBrief = { id: 't2', title: 'Old', brief: {} };
  const preservedBrief = preserveTodoClassificationOnWrite(prevWithBrief, { id: 't2', title: 'New' });
  assert.ok(preservedBrief.brief && typeof preservedBrief.brief === 'object');
  assert.equal(isWorkTodoRecord(preservedBrief), true);

  const { client } = makeWorkspaceHarness(
    [
      makeTodoRow('w-type', { title: 'Work by type', item_type: 'task' }),
      makeTodoRow('w-brief', { title: 'Work by brief', brief: {} }),
      makeTodoRow('p-1', { title: 'Buy milk', item_type: 'personal' })
    ],
    { minimalWriteReply: true }
  );
  const ws = new TodoWorkspace();
  await ws.open(client);
  ws.setScopeFilter('work');

  const briefRow = ws.items.find((t) => t.id === 'w-brief');
  await ws.openRow(briefRow);
  ws.setTitleDraft('Work by brief edited');
  const saved = await ws.save();
  assert.equal(saved, true);

  const updated = ws.items.find((t) => t.id === 'w-brief');
  assert.equal(updated.title, 'Work by brief edited');
  assert.equal(updated.isWorkTodo(), true);
  assert.equal(ws.scopedItems().some((t) => t.id === 'w-brief'), true);
  ws.close();
});

// ── 2. List groupings, Kanban Board, Calendar, Due counts, Persistence, Show All ──

test('TodoWorkspace filters List (all groupings), Kanban Board, Calendar, and due counts consistently & persists scope', async () => {
  const now = Date.parse('2026-12-05T10:00:00Z');
  const workRow = makeTodoRow('w1', {
    title: 'Deploy service',
    item_type: 'task',
    due_date: '2026-12-05',
    project: 'proj-alpha',
    direction_id: 'dir-eng',
    effective_direction_id: 'dir-eng',
    effective_direction_name: 'Engineering',
    supervision: { state: 'needs_user' }
  });
  const personalRow = makeTodoRow('p1', {
    title: 'Dentist appointment',
    item_type: 'personal',
    due_date: '2026-12-05',
    project: 'proj-life',
    direction_id: 'dir-life',
    effective_direction_id: 'dir-life',
    effective_direction_name: 'Personal Life'
  });
  const personalNoDue = makeTodoRow('p2', {
    title: 'Order coffee beans',
    item_type: 'personal'
  });

  const boardProjection = {
    status_groups: [
      { key: 'needs_you', total_count: 1, visible_count: 1, entries: [{ todo_id: 'w1' }] },
      { key: 'todo', total_count: 2, visible_count: 2, entries: [{ todo_id: 'p1' }, { todo_id: 'p2' }] }
    ],
    direction_groups: [
      { direction_id: 'dir-eng', label: 'Engineering', counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 }, todo_ids: ['w1'] },
      { direction_id: 'dir-life', label: 'Personal Life', counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 2 }, todo_ids: ['p1', 'p2'] }
    ],
    sidebar_tree: [],
    counts: { needs_you: 1, can_wait: 0, in_progress: 0, pending_review: 0, waiting: 0, todo: 2, someday: 0, done: 0, cancelled: 0, open_total: 3 }
  };

  const { client, state } = makeWorkspaceHarness([workRow, personalRow, personalNoDue], { boardProjection });
  const ws = new TodoWorkspace();
  await ws.open(client);
  assert.equal(ws.scopeFilter, 'all');

  // Verify due counts over all vs personal vs work
  assert.equal(ws.dueFilterCount('all', now, 1), 3);
  assert.equal(ws.dueFilterCount('today', now, 1), 2);
  assert.equal(ws.dueFilterCount('no_due', now, 1), 1);
  assert.equal(ws.noDueCount(), 1);

  // Switch to personal
  ws.setScopeFilter('personal');
  assert.equal(ws.dueFilterCount('all', now, 1), 2);
  assert.equal(ws.dueFilterCount('today', now, 1), 1);
  assert.equal(ws.dueFilterCount('no_due', now, 1), 1);
  assert.equal(ws.noDueCount(), 1);

  for (const groupMode of ['status', 'direction', 'project']) {
    ws.setGroupBy(groupMode);
    const ids = ws.sections(now, 1).flatMap((s) => s.rows.flatMap((g) => g.members.map((m) => m.id)));
    assert.deepEqual(ids.sort(), ['p1', 'p2'], `group=${groupMode} should contain only personal items`);
  }

  // Calendar rows filter & task status preservation across scope switches
  const calItemAllBefore = ws.calendarRows().find((t) => t.id === 'p1');
  assert.ok(calItemAllBefore);
  const statusUnderPersonal = ws.state(calItemAllBefore);

  ws.setScopeFilter('work');
  assert.deepEqual(ws.calendarRows().map((t) => t.id), ['w1']);
  assert.equal(ws.dueFilterCount('all', now, 1), 1);
  assert.equal(ws.dueFilterCount('no_due', now, 1), 0);
  assert.equal(ws.noDueCount(), 0);
  const workCalItem = ws.calendarRows()[0];
  const workStatusUnderWork = ws.state(workCalItem);
  assert.equal(workStatusUnderWork, 'needs_you');

  // Kanban board filtering with server boardProjection
  const visibleOrder = TODO_BOARD_SECTION_KEYS.slice(0, 8);
  const scopedLookups = ws.scopedItems().map((item) => ({
    id: item.id,
    title: item.title,
    notes: item.notes,
    done: item.isDone(),
    statusKey: 'todo',
    directionId: item.effectiveDirectionId || item.directionId || '',
    directionName: item.effectiveDirectionName || '',
    partOf: '',
    priority: '',
    dueLabel: item.dueDate || '',
    updatedAt: item.updatedAt || '',
    hasPendingDecision: false
  }));
  const workBoard = buildKanbanBoardData(
    ws.boardProjection,
    visibleOrder,
    scopedLookups,
    new Map([['dir-eng', 'Engineering'], ['dir-life', 'Personal Life']]),
    {},
    'Unassigned',
    (k) => kanbanStatusLabelKey(k),
    ws.scopedTodoIdSet()
  );
  const boardCardIds = workBoard.statusColumns.flatMap((c) => c.cards.map((card) => card.id));
  assert.deepEqual(boardCardIds, ['w1']);
  assert.equal(workBoard.counts.openTotal, 1);

  // Switch back to all and verify Calendar status preserved
  ws.setScopeFilter('all');
  assert.equal(ws.state(ws.calendarRows().find((t) => t.id === 'p1')), statusUnderPersonal);
  assert.equal(ws.state(ws.calendarRows().find((t) => t.id === 'w1')), workStatusUnderWork);

  // Persist & reload across reopen
  ws.setScopeFilter('work');
  await ws.flushSelectedDraft();
  ws.close();

  const ws2 = new TodoWorkspace();
  await ws2.open({ ...client, loadView: (k) => state.views.get(state.scope + ':' + k) || '' });
  assert.equal(ws2.scopeFilter, 'work');
  ws2.close();
});

test('Creating a personal to-do while scopeFilter=work triggers Show All recovery banner and clears on Show All', async () => {
  const { client } = makeWorkspaceHarness([
    makeTodoRow('w1', { title: 'Work item', item_type: 'task' })
  ]);
  const ws = new TodoWorkspace();
  await ws.open(client);
  ws.setScopeFilter('work');
  assert.equal(ws.outOfScopeTodoTitle, '');

  const created = await ws.createQuick('Pick up dry cleaning', '2026-12-06');
  assert.ok(created);
  assert.equal(created.isWorkTodo(), false);
  assert.equal(ws.scopeFilter, 'work');
  assert.equal(ws.outOfScopeTodoTitle, 'Pick up dry cleaning');
  assert.equal(ws.outOfScopeTodoId, created.id);
  assert.equal(ws.scopedItems().some((t) => t.id === created.id), false);

  // Show All restores visibility and clears the banner
  ws.setScopeFilter('all');
  assert.equal(ws.outOfScopeTodoTitle, '');
  assert.equal(ws.outOfScopeTodoId, '');
  assert.equal(ws.scopedItems().some((t) => t.id === created.id), true);
  ws.close();
});

// ── 3. Labs and Core Tasks graduation ──

test('Labs preserves manager scope and conflict detection for remaining controls', () => {
  assert.deepEqual(managerHeader('mgr-secondary'), { 'X-Persona-Manager': 'mgr-secondary' });
  assert.deepEqual(managerHeader(''), {});
  assert.equal(isConfigurationConflict(409, ''), true);
  assert.equal(isConfigurationConflict(200, 'configuration_conflict'), true);
  assert.equal(isConfigurationConflict(500, 'internal_error'), false);
  assert.deepEqual(buildLabsSeenPayload(['timeline_highlights']), { labs_seen: ['timeline_highlights'] });
});

test('Core Tasks has no Labs row, reset action, seen marker, or assistant write path', () => {
  for (const file of ['components/LabsSettingsPage.ets', 'models/ClientModel.ets', 'core/LabsSettings.ts']) {
    const source = readFileSync(new URL('../entry/src/main/ets/' + file, import.meta.url), 'utf8');
    assert.doesNotMatch(source, /tasks_kernel|setTasksKernel|toggleTasksKernel|tasksKernelConflict/i, file);
  }
});

// ── 4. TasksKernel capability negotiation, request builders & ETag/304/Revision parsing ──

test('Core Tasks reads and writes follow the target Manager’s advertised routes', () => {
  const input = {
    features: [CAPABILITY_TASKS_CONTRACTS, 'tasks_write_routes_v1'],
    defaultManager: 'main',
    roster: [
      { id: 'main', online: true, tasks_contracts_v1: true },
      { id: 'work', online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true },
      { id: 'old', online: true },
      { id: 'offline', online: false, tasks_contracts_v1: true, tasks_write_routes_v1: true },
      { id: 'write-only', online: true, tasks_write_routes_v1: true }
    ]
  };
  const capability = targetManager => resolveTasksCapability({ ...input, targetManager });
  assert.deepEqual(capability('main'), { canRead: true, canWrite: false });
  assert.deepEqual(capability('work'), { canRead: true, canWrite: true });
  for (const id of ['old', 'offline', 'write-only', 'missing']) {
    assert.deepEqual(capability(id), { canRead: false, canWrite: false }, id);
  }
  assert.deepEqual(resolveTasksCapability({ ...input, targetManager: 'work', roster: [] }),
    { canRead: false, canWrite: false });
  assert.deepEqual(resolveTasksCapability({ features: input.features }), { canRead: true, canWrite: false });
  assert.equal(resolveTasksCapability({ roster: input.roster }).canRead, false);
  assert.equal(resolveTasksCapability({ roster: input.roster.slice(0, 2) }).canRead, true);
});

test('TasksKernel request builders, ETag/304/X-Persona-Tasks-Revision parsing & isolation from /todos', () => {
  const listReq = buildCoreTasksListRequest({
    filter: 'needs_you',
    limit: 25,
    cursor: 'cur-1',
    manager: 'mgr-1',
    etag: '"rev-9"'
  });
  assert.equal(listReq.method, 'GET');
  assert.equal(listReq.path, '/api/v1/tasks?filter=needs_you&limit=25&cursor=cur-1');
  assert.equal(listReq.headers['X-Persona-Manager'], 'mgr-1');
  assert.equal(listReq.headers['If-None-Match'], '"rev-9"');
  assert.ok(!listReq.path.includes('/todos') && !listReq.path.includes('board'));

  const revReq = buildCoreTasksRevisionRequest({ manager: 'mgr-1', etag: '"rev-9"' });
  assert.equal(revReq.path, '/api/v1/tasks/revision');
  assert.equal(revReq.headers['If-None-Match'], '"rev-9"');

  const detailReq = buildCoreTaskDetailRequest('task/1', 'mgr-1');
  assert.equal(detailReq.path, '/api/v1/tasks/task%2F1');
  assert.equal(detailReq.headers['X-Persona-Manager'], 'mgr-1');

  const createReq = buildCoreTaskCreateRequest('  Run tests  ', 'Details', 'mgr-1', 'op-123');
  assert.equal(createReq.path, '/api/v1/tasks');
  assert.equal(createReq.method, 'POST');
  assert.equal(createReq.headers['X-Persona-Op-Id'], 'op-123');
  assert.deepEqual(createReq.body, { title: 'Run tests', notes: 'Details' });

  assert.equal(buildCoreTaskEditRequest('t1', { done: true }, 'mgr-1').method, 'PATCH');
  assert.equal(buildCoreTaskDeleteRequest('t1', 'mgr-1').method, 'DELETE');
  assert.equal(buildCoreTaskQuietRequest('t1', true, 'mgr-1').path, '/api/v1/tasks/t1/quiet');
  assert.equal(buildCoreTaskSeenRequest('t1', true, 'mgr-1').method, 'PUT');
  assert.equal(buildCoreTaskSeenRequest('t1', false, 'mgr-1').method, 'DELETE');
  assert.equal(buildCoreTaskAcceptRequest('t1', { asked_at: '2026-12-05T00:00:00Z', option: 'Ship' }, 'mgr-1').path, '/api/v1/tasks/t1/accept');
  assert.equal(buildCoreTaskDoneCheckRequest('t1', true, 'mgr-1').path, '/api/v1/tasks/t1/done-check');
  assert.equal(buildCoreTaskRetryRequest('t1', 'mgr-1').path, '/api/v1/tasks/t1/retry');

  const headersMeta = extractTasksHttpHeaders({
    etag: '"e-42"',
    [TASK_REVISION_HEADER.toLowerCase()]: 'r-42'
  });
  assert.deepEqual(headersMeta, { etag: '"e-42"', revision: 'r-42' });

  const parsed200 = parseCoreTasksListResponse(
    {
      tasks: [
        { id: 't1', manager: 'mgr-1', title: 'Investigate CI', phase: 'needs_you', updated_at: '2026-12-05T00:00:00Z', wait: { kind: 'user', reason: 'Approve release' } },
        { id: 't2', manager: 'mgr-1', title: 'Build APK', phase: 'done', updated_at: '2026-12-04T00:00:00Z' }
      ],
      counts: { open: 1, closed: 1, needs_you: 1 },
      next_cursor: 'page-2'
    },
    200,
    { ETag: '"e-42"', [TASK_REVISION_HEADER]: 'r-42' }
  );
  assert.equal(parsed200.notModified, false);
  assert.equal(parsed200.tasks.length, 2);
  assert.equal(parsed200.etag, '"e-42"');
  assert.equal(parsed200.revision, 'r-42');
  assert.equal(parsed200.next_cursor, 'page-2');
  assert.equal(coreTaskPhaseLabelKey(parsed200.tasks[0].phase), 'core_tasks_phase_needs_you');
  assert.equal(coreTaskPhaseTone('needs_you'), 'needs');
  assert.equal(coreTaskWaitLabelKey('user'), 'core_tasks_wait_user');
  assert.equal(isTerminalCoreTaskPhase('done'), true);
  assert.equal(isTerminalCoreTaskPhase('working'), false);

  const parsed304 = parseCoreTasksListResponse({}, 304, { [TASK_REVISION_HEADER]: 'r-43' }, '"e-42"', 'r-42');
  assert.equal(parsed304.notModified, true);
  assert.equal(parsed304.etag, '"e-42"');
  assert.equal(parsed304.revision, 'r-43');

  assert.deepEqual(filterCoreTaskSummaries(parsed200.tasks, 'needs_you', 'ci').map((t) => t.id), ['t1']);
  assert.deepEqual(filterCoreTaskSummaries(parsed200.tasks, 'closed').map((t) => t.id), ['t2']);

  const merged = mergeCoreTaskPages([parsed200.tasks[0]], parsed200.tasks);
  assert.deepEqual(merged.map((t) => t.id), ['t1', 't2']);
  assert.equal(shouldContinueCoreTaskPaging({
    filter: 'active',
    tasks: [parsed200.tasks[0]],
    counts: { open: 3, closed: 1, needs_you: 1 },
    nextCursor: 'page-2'
  }), true);

  const detail = parseCoreTaskDetailResponse({
    task: {
      id: 't1',
      manager: 'mgr-1',
      title: 'Investigate CI',
      notes: 'Check logs',
      phase: 'needs_you',
      updated_at: '2026-12-05T00:00:00Z',
      created_at: '2026-12-04T00:00:00Z',
      quiet: false,
      ask: { question: 'Proceed with rollback?', asked_at: '2026-12-05T00:00:00Z', recommend: 'Rollback', options: [{ label: 'Rollback', leads_to: 'Reverts commit' }] },
      external_run: { source: 'github', run_id: 'run-9', status: 'failed', updated_at: '2026-12-05T00:00:00Z', summary: 'Lint failed', url: 'https://example.com/run/9' }
    },
    criteria: [{ criterion: 'CI green', met: false }, { criterion: 'Reviewed', met: true }],
    rounds: [{ round: 1 }],
    decisions: [{ id: 'd1', todo_id: 't1', question: 'Branch?', choice: 'main', source: 'manual', created_at: '2026-12-05T00:00:00Z' }],
    gates: [{ id: 'g1', kind: 'pr_merged', target: '#12', state: 'active' }],
    links: [{ id: 'l1', kind: 'pr', role: 'delivery', label: 'PR #12', url: 'https://example.com/pr/12', delivery_state: 'open' }]
  });
  assert.ok(detail);
  assert.equal(detail.task.ask?.recommend, 'Rollback');
  assert.equal(detail.task.external_run?.source, 'github');
  assert.equal(detail.criteriaCount, 2);
  assert.equal(detail.criteriaMetCount, 1);
  assert.equal(detail.decisions.length, 1);
  assert.equal(detail.gates.length, 1);
  assert.equal(detail.links.length, 1);

  assert.equal(isTasksContractsUnavailable(409, 'tasks_contracts_unavailable'), true);
  assert.equal(isTaskNotFound(404, 'task_not_found'), true);
  assert.equal(isTaskManagerOffline(503, 'assistant_offline'), true);
  assert.deepEqual([...CORE_TASKS_TAB_FILTERS], ['active', 'needs_you', 'closed']);
  assert.deepEqual([...CORE_TASKS_SPLIT_TABS], ['core_tasks', 'personal_todos']);
});

// ── 5. Static UI, Design System, 4-Morph, A11y & Isolation invariants ────────

test('CoreTasksView.ets and TodoWorkspacePage.ets satisfy design-system, 4-Morph, a11y, and isolation checks', () => {
  const coreTasksSrc = readFileSync(new URL('../entry/src/main/ets/components/CoreTasksView.ets', import.meta.url), 'utf8');
  const todoPageSrc = readFileSync(new URL('../entry/src/main/ets/components/TodoWorkspacePage.ets', import.meta.url), 'utf8');
  const tasksKernelSrc = readFileSync(new URL('../entry/src/main/ets/core/TasksKernel.ts', import.meta.url), 'utf8');

  // Zero hardcoded hex literals in CoreTasksView.ets
  assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(coreTasksSrc), false, 'CoreTasksView.ets must contain zero hardcoded hex literals');
  // Zero JSON.stringify keys in CoreTasksView.ets
  assert.equal(/JSON\.stringify/.test(coreTasksSrc), false, 'CoreTasksView.ets must contain zero JSON.stringify keys');
  // Uses Colors.* and Tokens.* and 4-Morph scaling
  assert.match(coreTasksSrc, /\bColors\./);
  assert.match(coreTasksSrc, /\bTokens\.typeSize\(/);
  assert.match(coreTasksSrc, /\.minFontScale\(Tokens\.typeMinScale\(/);
  assert.match(coreTasksSrc, /\.maxFontScale\(Tokens\.typeMaxScale\(/);
  assert.match(coreTasksSrc, /Tokens\.controlBar/);
  // Strict isolation from /api/v1/todos and board
  assert.equal(/\/api\/v1\/todos/.test(coreTasksSrc), false, 'CoreTasksView.ets must never request /api/v1/todos');
  assert.equal(/\/api\/v1\/todos/.test(tasksKernelSrc), false, 'TasksKernel.ts must never request /api/v1/todos');
  assert.equal(/task-workspace\/board/.test(coreTasksSrc), false, 'CoreTasksView.ets must never request board');

  // TodoWorkspacePage.ets: switcher gated by coreTasksSwitcherEnabled() + Show All banner + scope filter + route/create isolation
  assert.match(todoPageSrc, /coreTasksSwitcherEnabled\(\)/);
  assert.match(todoPageSrc, /todos\.kernel\.switcher/);
  assert.match(todoPageSrc, /todos\.scope\.show_all/);
  assert.match(todoPageSrc, /todos\.scope\.recovery_banner/);
  assert.match(todoPageSrc, /this\.workspace\.dueFilterCount\(/);
  assert.match(todoPageSrc, /routeChanged\(\):\s*void\s*\{[\s\S]*?this\.reconcileWorkspaceSource\(true\)/);
  assert.match(todoPageSrc, /reconcileWorkspaceSource\([\s\S]*?if \(this\.isCoreTasksTabActive\(\)\)[\s\S]*?else if \(!hasWorkspace \|\| changed \|\| reopen\) \{\s*this\.openWorkspace\(\)/);
  assert.match(todoPageSrc, /createRequested\(\):\s*void\s*\{[\s\S]*?if\s*\(this\.isCoreTasksTabActive\(\)\)\s*\{\s*this\.coreTaskCreateRevision\+\+;\s*return;\s*\}/);
  assert.match(todoPageSrc, /CoreTasksView\(\{[\s\S]*?createRevision:\s*this\.coreTaskCreateRevision/);

  // CoreTasksView.ets: scope-switch ETag/cache reset + owner.owns(gen, scope) guards across delete & catch/finally
  assert.match(coreTasksSrc, /private\s+lastScope:\s*string\s*=\s*''/);
  assert.match(coreTasksSrc, /if\s*\(currentScope\s*!==\s*this\.lastScope\)\s*\{[\s\S]*?this\.resetScopeState\(\);[\s\S]*?this\.loadList\(true\)/);
  assert.match(coreTasksSrc, /resetScopeState\(\):\s*void\s*\{[\s\S]*?this\.etag\s*=\s*'';[\s\S]*?this\.selectedTaskId\s*=\s*'';[\s\S]*?this\.detail\s*=\s*undefined;/);
  assert.match(coreTasksSrc, /performDeleteTask\([\s\S]*?owner\.owns\(gen,\s*scope\)[\s\S]*?catch\s*\(err\)\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)[\s\S]*?finally\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)/);
  assert.match(coreTasksSrc, /createNewTask\([\s\S]*?catch\s*\(err\)\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)[\s\S]*?finally\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)/);
  assert.match(coreTasksSrc, /runTaskMutation\([\s\S]*?catch\s*\(err\)\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)[\s\S]*?finally\s*\{[\s\S]*?owner\.owns\(gen,\s*scope\)/);
});

test('DemoRepository advertises GA Core Tasks and serves /api/v1/tasks with ETag/304 immediately', async () => {
  const demo = new DemoRepository();
  assert.equal((await demo.call('/api/v1/assistant')).tasks_kernel, true);
  const { managers } = await demo.call('/api/v1/managers');
  assert.deepEqual(resolveTasksCapability({ roster: managers, targetManager: 'demo' }),
    { canRead: true, canWrite: true });

  const list200 = await demo.callWithHeaders('/api/v1/tasks?filter=active', 'GET', {}, '', { 'X-Persona-Manager': 'demo' }, true);
  assert.equal(list200.status, 200);
  assert.ok(list200.headers.etag);
  assert.ok(list200.headers['x-persona-tasks-revision']);

  const list304 = await demo.callWithHeaders('/api/v1/tasks?filter=active', 'GET', {}, '', {
    'X-Persona-Manager': 'demo',
    'If-None-Match': list200.headers.etag
  }, true);
  assert.equal(list304.status, 304);

  const created = await demo.call('/api/v1/tasks', 'POST', { title: 'Core Demo Task', notes: 'Verify kernel' }, '', undefined, false, undefined, false, undefined, { 'X-Persona-Manager': 'demo' });
  assert.equal(created.task.title, 'Core Demo Task');

  const detail = await demo.call('/api/v1/tasks/' + created.task.id, 'GET', {}, '', undefined, false, undefined, false, undefined, { 'X-Persona-Manager': 'demo' });
  assert.equal(detail.task.id, created.task.id);
  assert.equal(detail.task.notes, 'Verify kernel');
});

test('Demo Personal To-dos simulate the scoped contract and create one independently readable Core Task', async () => {
  const demo = new DemoRepository(), manager = 'demo';
  const list = buildPersonalTodoItemsRequest(manager);
  assert.ok((await demo.call('/api/v1/managers')).managers[0].module_features.includes('module.personal-todos'));
  await assert.rejects(() => demo.callPersonalTodo(buildPersonalTodoItemsRequest('other')), (error) => error.status === 403);

  const created = parsePersonalTodoItemResponse(await demo.callPersonalTodo(buildPersonalTodoItemsRequest(manager, 'POST', {
    title: 'Book an appointment', due_date: '2026-12-11'
  })));
  const id = created.id;
  assert.ok(parsePersonalTodoPage(await demo.callPersonalTodo(list)).items.some(item => item.id === id));
  assert.ok(!(await demo.call('/api/v1/tasks')).tasks.some(item => item.id === id));
  const edited = parsePersonalTodoItemResponse(await demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id, 'PATCH', {
    done: true, notes: 'After lunch'
  })), id);
  assert.ok(edited.done_at);
  const calendar = parsePersonalTodoCalendar(await demo.callPersonalTodo(
    buildPersonalTodoCalendarRequest(manager, '2026-12-11', '2026-12-12', true)));
  assert.equal(calendar.entries.find(entry => entry.id === id)?.day, created.due_date);
  await demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id, 'PATCH', { done: false }));
  assert.ok(parsePersonalTodoItemResponse(await demo.callPersonalTodo(buildPersonalTodoSomedayRequest(manager, id, true)), id).someday_until);
  const cleared = await demo.callPersonalTodo(buildPersonalTodoSomedayRequest(manager, id, false));
  assert.equal(Object.hasOwn(cleared.item, 'someday_until'), false);
  await demo.callPersonalTodo(buildPersonalTodoSomedayRequest(manager, id, true));
  const reopened = await demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id, 'PATCH', { done: false }));
  assert.equal(Object.hasOwn(reopened.item, 'someday_until'), false);
  assert.ok(parsePersonalTodoItemResponse(await demo.callPersonalTodo(buildPersonalTodoRestoreRequest(manager, id)), id).restored_at);

  const delegate = buildPersonalTodoDelegateRequest(manager, id);
  const delegated = await demo.callPersonalTodo(delegate);
  assert.notEqual(delegated.task_id, id);
  assert.deepEqual(await demo.callPersonalTodo(delegate), delegated);
  const core = await demo.call('/api/v1/tasks/' + delegated.task_id);
  assert.equal(core.task.title, created.title);
  assert.equal(core.task.notes, edited.notes);
  assert.equal(parsePersonalTodoItemResponse(await demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id)), id).done_at, undefined);

  const offers = parsePersonalTodoHandoffOffers(await demo.callPersonalTodo(buildPersonalTodoHandoffOffersRequest(manager, id)));
  const handoff = buildPersonalTodoHandoffRequest(manager, id, { text: 'Suggest a time', client_id: 'demo-op' });
  const delivered = parsePersonalTodoHandoffResult(await demo.callPersonalTodo(handoff), id);
  assert.deepEqual(delivered.session, offers.main);
  assert.equal(delivered.reused, false);
  assert.equal(parsePersonalTodoHandoffResult(await demo.callPersonalTodo(handoff), id).reused, true);
  await demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id, 'DELETE'));
  await assert.rejects(() => demo.callPersonalTodo(buildPersonalTodoItemRequest(manager, id)), (error) => error.status === 404);
});

test('TodoWorkspacePage.phoneListControls uses wrapping Flex without flexShrink or layoutWeight squeeze', () => {
  const pageSrc = readFileSync(new URL('../entry/src/main/ets/components/TodoWorkspacePage.ets', import.meta.url), 'utf8');
  const start = pageSrc.indexOf('@Builder phoneListControls()');
  const end = pageSrc.indexOf('  @Builder listContent()');
  assert.ok(start >= 0 && end > start);
  const block = pageSrc.slice(start, end);
  assert.match(block, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap,\s*alignItems:\s*ItemAlign\.Center,\s*alignContent:\s*FlexAlign\.Center/);
  assert.doesNotMatch(block, /Blank\(\)\.layoutWeight/);
  assert.doesNotMatch(block, /\.flexShrink\(1\)/);

  const listStart = pageSrc.indexOf('  @Builder listContent()');
  const listSearch = pageSrc.indexOf('Search({value:this.workspace.search', listStart);
  assert.ok(listStart >= 0 && listSearch > listStart);
  const listControls = pageSrc.slice(listStart, listSearch);
  assert.doesNotMatch(listControls, /Row\(\{\s*space:\s*Tokens\.gap\s*\}\)/);
  assert.doesNotMatch(listControls, /\}\)\.layoutWeight\(1\)/);
  assert.match(listControls, /\.maxLines\(1\)\.textOverflow\(\{\s*overflow:\s*TextOverflow\.Ellipsis\s*\}\)/);
});

test('decision keeps all drop IDs alongside execution permission and removes only exact fallbacks', () => {
  const ids = Array.from({ length: 30 }, (_, i) => 'finding-' + String(i).padStart(40, '0'));
  const label = 'Very long label '.repeat(20).trim();
  const notice = 'Scope: ' + ids.join(', ');
  const option = { label, drops_findings: ids, execution_permission: { mode: 'auto' },
    leads_to: notice + '\nStop', finding_drop_notice: notice };
  const detail = parseCoreTaskDetailResponse({ task: { id: 't1', title: 'Review',
    ask: { question: 'Choose\n\n' + notice, options: [option, { label: 'Keep' }] } } });
  const ask = detail.task.ask;
  assert.deepEqual(ask.options[0].drops_findings, ids);
  assert.equal(ask.options[0].label, label);
  assert.equal(ask.options[0].execution_permission.mode, 'auto');
  assert.equal(taskOptionEffect(ask.options[0]), 'Stop');
  assert.equal(taskStructuredQuestion(ask), 'Choose');
  assert.equal(taskOptionEffect({ ...option, leads_to: 'Different' }), 'Different');
  assert.equal(taskOptionEffect({ ...option, leads_to: notice }), '');
  const next = { label: 'Other', drops_findings: ['other'], finding_drop_notice: 'Other scope' };
  assert.equal(taskStructuredQuestion({ ...ask, question: ask.question + '\n\nOther scope', options: [...ask.options, next] }), 'Choose');
});
