import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';

import {
  buildConfirmInboxTaskLinkRequest,
  buildDeleteExternalBindingRequest,
  buildLinkInboxItemsToTaskRequest,
  buildRebindInboxTaskLinkRequest,
  buildUnlinkInboxTaskLinkRequest,
  canGovernInboxTaskLinks,
  CAPABILITY_TASKS_INBOX,
  connectorThreadStateLabelKey,
  connectorThreadStateTone,
  inboxNowLabelKey,
  inboxNowTone,
  isConfirmedLinkedTask,
  isFullViewerRole,
  isSuggestedLinkedTask,
  normalizeConnectorThreadState,
  normalizeInboxFollowTargetKind,
  normalizeInboxNowState,
  normalizeTasksKernelLinkState,
  normalizeTasksKernelTaskProgressState,
  normalizeTasksKernelTaskVia,
  parseInboxFollow,
  parseInboxLinkedTask,
  parseInboxLinkedTasks,
  partitionInboxLinkedTasks,
  primaryConfirmedLinkedTask,
  resolveInboxFollowTarget,
  resolveInboxTaskLinkGovernance,
  resolveInboxTaskSessionTarget,
  ROUTE_EXTERNAL_SOURCE_BINDINGS,
  ROUTE_TASK_BIND_INBOX,
  ROUTE_TASK_CONFIRM_INBOX,
  ROUTE_TASK_FROM_INBOX,
  ROUTE_TASK_LINK_INBOX,
  ROUTE_TASK_REBIND_INBOX,
  ROUTE_TASK_UNDO_INBOX,
  ROUTE_TASK_UNLINK_INBOX,
  supportsTasksInbox,
  TASK_REVISION_HEADER,
  taskProgressStateLabelKey,
  taskProgressStateTone,
  TASKS_MANAGER_HEADER
} from '../entry/src/main/ets/core/TasksKernel.ts';

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

function extractPlaceholders(text) {
  const matches = text.match(/\{[a-zA-Z0-9_]+\}/g) || [];
  return [...new Set(matches)].sort();
}

test('parseInboxLinkedTasks decodes Stage 1 + Stage 3 full fields, N-1 legacy omission, and unknown enums gracefully', () => {
  const raw = [
    {
      id: 'task-full',
      title: 'Fix OAuth race',
      phase: 'working',
      via: 'link',
      binding_id: 'bind-1',
      following: true,
      link_id: 'link-1',
      link_state: 'confirmed',
      source_kind: 'manual',
      confidence: 'high',
      progress_state: 'working',
      progress_summary: 'Running integration suite',
      progress_on: 'PR #42',
      progress_at: '2026-12-07T01:00:00Z',
      leader_name: 'OAuth Leader',
      leader_machine_id: 'mac-pro',
      leader_session_id: 'sess-oauth-1',
      status_line: 'OAuth Leader · Running integration suite'
    },
    // N-1 legacy server omits link_state, source_kind, confidence, and all Stage 3 fields
    {
      id: 'task-legacy',
      title: 'Legacy task',
      phase: 'needs_you',
      via: 'forward'
    },
    // Unknown future enums must degrade safely without throwing
    {
      id: 'task-future',
      title: 'Future task',
      phase: 'hyper_phase',
      via: 'teleport',
      link_state: 'speculative_v2',
      source_kind: 'telepathy',
      confidence: 'ultra',
      progress_state: 'quantum_stuck',
      status_line: 'Future status line'
    },
    // Missing id is ignored; duplicate id is deduplicated
    { title: 'Missing id' },
    { id: 'task-full', title: 'Duplicate ignored', phase: 'done', via: 'link' }
  ];

  const tasks = parseInboxLinkedTasks(raw);
  assert.equal(tasks.length, 3);

  const full = tasks[0];
  assert.equal(full.id, 'task-full');
  assert.equal(full.title, 'Fix OAuth race');
  assert.equal(full.phase, 'working');
  assert.equal(full.via, 'link');
  assert.equal(full.binding_id, 'bind-1');
  assert.equal(full.following, true);
  assert.equal(full.link_id, 'link-1');
  assert.equal(full.link_state, 'confirmed');
  assert.equal(full.source_kind, 'manual');
  assert.equal(full.confidence, 'high');
  assert.equal(full.progress_state, 'working');
  assert.equal(full.progress_summary, 'Running integration suite');
  assert.equal(full.progress_on, 'PR #42');
  assert.equal(full.progress_at, '2026-12-07T01:00:00Z');
  assert.equal(full.leader_name, 'OAuth Leader');
  assert.equal(full.leader_machine_id, 'mac-pro');
  assert.equal(full.leader_session_id, 'sess-oauth-1');
  assert.equal(full.status_line, 'OAuth Leader · Running integration suite');

  const legacy = tasks[1];
  assert.equal(legacy.id, 'task-legacy');
  assert.equal(legacy.link_state, 'confirmed');
  assert.equal(legacy.rawLinkState, '');
  assert.equal(legacy.progress_state, undefined);
  assert.equal(legacy.status_line, '');
  assert.equal(legacy.leader_machine_id, '');
  assert.equal(legacy.leader_session_id, '');

  const future = tasks[2];
  assert.equal(future.phase, 'unknown');
  assert.equal(future.rawPhase, 'hyper_phase');
  assert.equal(future.via, 'unknown');
  assert.equal(future.link_state, 'unknown');
  assert.equal(future.source_kind, '');
  assert.equal(future.confidence, '');
  assert.equal(future.progress_state, 'unknown');
  assert.equal(future.rawProgressState, 'quantum_stuck');

  // Also accepts an enclosing Inbox item object
  const wrapped = parseInboxLinkedTasks({ id: 'inb-1', linked_tasks: [raw[0]] });
  assert.equal(wrapped.length, 1);
  assert.equal(wrapped[0].id, 'task-full');
  assert.deepEqual(parseInboxLinkedTasks(undefined), []);
  assert.equal(parseInboxLinkedTask(null), undefined);
});

test('primaryConfirmedLinkedTask strictly excludes suggested and unknown links and prioritizes confirmed status_line', () => {
  const onlySuggested = parseInboxLinkedTasks([
    {
      id: 's-1',
      title: 'Candidate',
      phase: 'working',
      via: 'link',
      link_state: 'suggested',
      status_line: 'Should NEVER surface on list row'
    },
    {
      id: 'u-1',
      title: 'Unknown state',
      phase: 'working',
      via: 'link',
      link_state: 'future_candidate',
      status_line: 'Also excluded'
    }
  ]);
  assert.equal(primaryConfirmedLinkedTask(onlySuggested), undefined);

  const mixed = parseInboxLinkedTasks([
    {
      id: 's-1',
      title: 'Suggested first',
      phase: 'working',
      via: 'link',
      link_state: 'suggested',
      status_line: 'Suggested progress'
    },
    {
      id: 'c-no-line',
      title: 'Confirmed legacy without status_line',
      phase: 'idle',
      via: 'link',
      link_state: 'confirmed'
    },
    {
      id: 'c-with-line',
      title: 'Confirmed active with status_line',
      phase: 'working',
      via: 'link',
      link_state: 'confirmed',
      progress_state: 'done_for_review',
      status_line: 'Ready for review'
    }
  ]);
  const primary = primaryConfirmedLinkedTask(mixed);
  assert.ok(primary);
  assert.equal(primary.id, 'c-with-line');
  assert.equal(primary.status_line, 'Ready for review');

  const groups = partitionInboxLinkedTasks(mixed);
  assert.deepEqual(groups.confirmed.map((t) => t.id), ['c-no-line', 'c-with-line']);
  assert.deepEqual(groups.suggested.map((t) => t.id), ['s-1']);
  assert.equal(isConfirmedLinkedTask(groups.confirmed[0]), true);
  assert.equal(isSuggestedLinkedTask(groups.suggested[0]), true);

  // N-1 fallback: returns first confirmed task even when none has status_line
  const legacyOnly = parseInboxLinkedTasks([{ id: 'c-legacy', title: 'Legacy', phase: 'idle', via: 'link' }]);
  assert.equal(primaryConfirmedLinkedTask(legacyOnly)?.id, 'c-legacy');
  assert.equal(primaryConfirmedLinkedTask(legacyOnly)?.status_line, '');

  // Deterministic cross-platform urgency ranking (backend sorts linked_tasks by ID):
  // 1) non-empty status_line > blank, 2) non-terminal > terminal,
  // 3) waiting_on_you > stuck > done_for_review > working > other,
  // 4) following === true > newer progress_at > stable input order.
  const terminalVsActive = parseInboxLinkedTasks([
    { id: 'a-done', title: 'Done', phase: 'done', via: 'link', link_state: 'confirmed', progress_state: 'waiting_on_you', following: true, status_line: 'Done status' },
    { id: 'b-cancelled', title: 'Cancelled', phase: 'cancelled', via: 'link', link_state: 'confirmed', progress_state: 'stuck', status_line: 'Cancelled status' },
    { id: 'z-active', title: 'Active', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', status_line: 'Active status' }
  ]);
  assert.equal(primaryConfirmedLinkedTask(terminalVsActive)?.id, 'z-active');

  const urgencyPool = parseInboxLinkedTasks([
    { id: 't-1', title: 'None', phase: 'working', via: 'link', link_state: 'confirmed', status_line: 'Plain' },
    { id: 't-2', title: 'Working', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', status_line: 'Working' },
    { id: 't-3', title: 'Review', phase: 'pending_review', via: 'link', link_state: 'confirmed', progress_state: 'done_for_review', status_line: 'Review' },
    { id: 't-4', title: 'Stuck', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'stuck', status_line: 'Stuck' },
    { id: 't-5', title: 'Waiting', phase: 'needs_you', via: 'link', link_state: 'confirmed', progress_state: 'waiting_on_you', status_line: 'Waiting' }
  ]);
  assert.equal(primaryConfirmedLinkedTask(urgencyPool)?.id, 't-5');
  assert.equal(primaryConfirmedLinkedTask(urgencyPool.slice(0, 4))?.id, 't-4');
  assert.equal(primaryConfirmedLinkedTask(urgencyPool.slice(0, 3))?.id, 't-3');
  assert.equal(primaryConfirmedLinkedTask(urgencyPool.slice(0, 2))?.id, 't-2');

  const tieBreakers = parseInboxLinkedTasks([
    { id: 't-a', title: 'A', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', following: false, progress_at: '2026-12-07T09:00:00Z', status_line: 'A' },
    { id: 't-b', title: 'B', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', following: true, progress_at: '2026-12-07T08:00:00Z', status_line: 'B' },
    { id: 't-c', title: 'C', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', following: true, progress_at: '2026-12-07T08:30:00Z', status_line: 'C' },
    { id: 't-d', title: 'D', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', following: true, progress_at: '2026-12-07T08:30:00Z', status_line: 'D' }
  ]);
  assert.equal(primaryConfirmedLinkedTask(tieBreakers)?.id, 't-c');

  // Non-empty status_line beats blank status_line even when blank has higher urgency
  const blankVsFilled = parseInboxLinkedTasks([
    { id: 't-blank', title: 'Blank', phase: 'needs_you', via: 'link', link_state: 'confirmed', progress_state: 'waiting_on_you', status_line: '' },
    { id: 't-filled', title: 'Filled', phase: 'working', via: 'link', link_state: 'confirmed', progress_state: 'working', status_line: 'Working on fix' }
  ]);
  assert.equal(primaryConfirmedLinkedTask(blankVsFilled)?.id, 't-filled');
});

test('resolveInboxTaskSessionTarget validates both leader_machine_id and leader_session_id', () => {
  const full = parseInboxLinkedTask({
    id: 't-1',
    title: 'Task',
    phase: 'working',
    via: 'link',
    leader_name: 'Release Lead',
    leader_machine_id: 'mbp-01',
    leader_session_id: 'sess-88'
  });
  assert.deepEqual(resolveInboxTaskSessionTarget(full), {
    machineId: 'mbp-01',
    sessionId: 'sess-88',
    leaderName: 'Release Lead'
  });

  const missingSession = parseInboxLinkedTask({
    id: 't-2',
    title: 'Task',
    phase: 'working',
    via: 'link',
    leader_machine_id: 'mbp-01'
  });
  assert.equal(resolveInboxTaskSessionTarget(missingSession), undefined);

  const missingMachine = parseInboxLinkedTask({
    id: 't-3',
    title: 'Task',
    phase: 'working',
    via: 'link',
    leader_session_id: 'sess-88'
  });
  assert.equal(resolveInboxTaskSessionTarget(missingMachine), undefined);
  assert.equal(resolveInboxTaskSessionTarget(undefined), undefined);
});

test('parseInboxFollow and resolveInboxFollowTarget handle task, external_entity, legacy counterparty, and empty items', () => {
  const linked = parseInboxLinkedTasks([
    { id: 't-42', title: 'Land stage 3', phase: 'working', via: 'link', link_state: 'confirmed' }
  ]);

  const taskFollow = parseInboxFollow({
    target_kind: 'task',
    task_id: 't-42',
    check_at: '2026-12-08T10:00:00Z',
    note: 'Ping after merge'
  });
  assert.ok(taskFollow);
  assert.equal(taskFollow.target_kind, 'task');
  assert.equal(taskFollow.task_id, 't-42');
  assert.equal(taskFollow.note, 'Ping after merge');
  assert.deepEqual(resolveInboxFollowTarget(taskFollow, linked), {
    kind: 'task',
    taskId: 't-42',
    externalRef: '',
    label: 'Land stage 3',
    checkAt: '2026-12-08T10:00:00Z',
    note: 'Ping after merge'
  });

  const externalFollow = parseInboxFollow({
    id: 'inb-9',
    source: 'github',
    follow: {
      target_kind: 'external_entity',
      external_ref: 'github:nwverse/persona#23350',
      who: 'PR #23350',
      check_at: '2026-12-09T09:00:00Z',
      next: 'Check CI status'
    }
  });
  assert.ok(externalFollow);
  assert.equal(externalFollow.target_kind, 'external_entity');
  assert.deepEqual(resolveInboxFollowTarget(externalFollow, linked), {
    kind: 'external_entity',
    taskId: '',
    externalRef: 'github:nwverse/persona#23350',
    label: 'PR #23350',
    checkAt: '2026-12-09T09:00:00Z',
    note: 'Check CI status'
  });

  const legacyFollow = parseInboxFollow({ who: 'Alex', next: 'Follow up tomorrow', checks: 2, due: false });
  assert.ok(legacyFollow);
  assert.equal(legacyFollow.target_kind, '');
  assert.equal(legacyFollow.checks, 2);
  assert.equal(resolveInboxFollowTarget(legacyFollow, linked), undefined);

  // Enclosing Inbox item without follow returns undefined (even when source is omitted)
  assert.equal(parseInboxFollow({ id: 'inb-no-follow', source: 'mail', note: 'unrelated' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-title', title: 'Item without source', note: 'unrelated' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-now', now: 'needs_you', who: 'Alice' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-tier', tier: 'action', next: 'reply' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-done', done_at: '2026-12-07T00:00:00Z', note: 'done' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-links', linked_tasks: [], note: 'has links' }), undefined);
  assert.equal(parseInboxFollow({ id: 'inb-null-follow', source: 'mail', follow: null }), undefined);
  assert.equal(normalizeInboxFollowTargetKind('future_kind'), 'unknown');
});

test('now state, connector thread_state, and progress_state normalizers and tone/label mappers stay aligned', () => {
  for (const now of ['confirm_handoff', 'confirm_todo', 'done_superseded', 'done_aged_out', 'waiting', 'failed']) {
    assert.equal(normalizeInboxNowState(now), now);
    assert.equal(inboxNowLabelKey(now), 'inbox_now_' + now);
  }
  assert.equal(normalizeInboxNowState('unknown_future_now'), '');
  assert.equal(inboxNowLabelKey('unknown_future_now'), '');
  assert.equal(inboxNowTone('failed'), 'danger');
  assert.equal(inboxNowTone('confirm_handoff'), 'needs');
  assert.equal(inboxNowTone('confirm_todo'), 'needs');
  assert.equal(inboxNowTone('waiting'), 'working');
  assert.equal(inboxNowTone('done_superseded'), 'neutral');

  for (const state of ['open', 'merged', 'closed', 'draft']) {
    assert.equal(normalizeConnectorThreadState(state.toUpperCase()), state);
    assert.equal(connectorThreadStateLabelKey(state), 'connector_thread_state_' + state);
  }
  assert.equal(connectorThreadStateTone('merged'), 'ai');
  assert.equal(connectorThreadStateTone('closed'), 'danger');
  assert.equal(connectorThreadStateTone('open'), 'unread');
  assert.equal(normalizeConnectorThreadState('archived'), '');

  for (const ps of ['working', 'waiting_on_you', 'done_for_review', 'stuck']) {
    assert.equal(normalizeTasksKernelTaskProgressState(ps), ps);
    assert.equal(taskProgressStateLabelKey(ps), 'inbox_task_progress_' + ps);
  }
  assert.equal(taskProgressStateTone('working'), 'working');
  assert.equal(taskProgressStateTone('waiting_on_you'), 'needs');
  assert.equal(taskProgressStateTone('done_for_review'), 'teal');
  assert.equal(taskProgressStateTone('stuck'), 'danger');
  assert.equal(taskProgressStateLabelKey('unknown'), '');
  assert.equal(normalizeTasksKernelTaskVia('entity'), 'entity');
  assert.equal(normalizeTasksKernelLinkState(''), 'confirmed');
});

test('TaskInboxRoutes builders match server/internal/assistant/task/taskapp/routes.go paths, methods, payloads, and manager headers', () => {
  assert.equal(CAPABILITY_TASKS_INBOX, 'tasks_inbox_v1');
  assert.equal(ROUTE_TASK_LINK_INBOX, '/api/v1/tasks/{id}/inbox-items');
  assert.equal(ROUTE_TASK_UNLINK_INBOX, '/api/v1/tasks/{id}/inbox-items/{inbox_id}');
  assert.equal(ROUTE_TASK_CONFIRM_INBOX, '/api/v1/tasks/{id}/inbox-items/{inbox_id}/confirm');
  assert.equal(ROUTE_TASK_REBIND_INBOX, '/api/v1/tasks/{id}/inbox-items/{inbox_id}/rebind');
  assert.equal(ROUTE_TASK_UNDO_INBOX, '/api/v1/tasks/{id}/inbox-items/undo');
  assert.equal(ROUTE_TASK_FROM_INBOX, '/api/v1/tasks/from-inbox');
  assert.equal(ROUTE_TASK_BIND_INBOX, '/api/v1/tasks/{id}/inbox-entity-binding');
  assert.equal(ROUTE_EXTERNAL_SOURCE_BINDINGS, '/api/v1/assistant/external-source-bindings');
  assert.equal(TASK_REVISION_HEADER, 'X-Persona-Tasks-Revision');

  const confirm = buildConfirmInboxTaskLinkRequest('task/1', 'inbox/2', 'work');
  assert.equal(confirm.method, 'POST');
  assert.equal(confirm.path, '/api/v1/tasks/task%2F1/inbox-items/inbox%2F2/confirm');
  assert.deepEqual(confirm.headers, { [TASKS_MANAGER_HEADER]: 'work' });
  assert.equal(confirm.body, undefined);

  const unlink = buildUnlinkInboxTaskLinkRequest('task-1', 'inbox-2');
  assert.equal(unlink.method, 'DELETE');
  assert.equal(unlink.path, '/api/v1/tasks/task-1/inbox-items/inbox-2');
  assert.deepEqual(unlink.headers, {});
  assert.equal(TASKS_MANAGER_HEADER in unlink.headers, false, 'omitted manager must not inject empty X-Persona-Manager');

  const rebind = buildRebindInboxTaskLinkRequest('task-1', 'inbox-2', 'task-9', 'work');
  assert.equal(rebind.method, 'POST');
  assert.equal(rebind.path, '/api/v1/tasks/task-1/inbox-items/inbox-2/rebind');
  assert.deepEqual(rebind.body, { to_task_id: 'task-9' });
  assert.deepEqual(rebind.headers, { [TASKS_MANAGER_HEADER]: 'work' });

  const link = buildLinkInboxItemsToTaskRequest(
    'task-1',
    [{ id: 'inb-1', version: 'v2' }, { id: 'inb-2' }],
    { mark_done: true, forward_once: true, manager: 'work' }
  );
  assert.equal(link.method, 'POST');
  assert.equal(link.path, '/api/v1/tasks/task-1/inbox-items');
  assert.deepEqual(link.body, {
    items: [{ id: 'inb-1', version: 'v2' }, { id: 'inb-2' }],
    mark_done: true,
    forward_once: true
  });

  const stopFollow = buildDeleteExternalBindingRequest('bind/42', 'work');
  assert.equal(stopFollow.method, 'DELETE');
  assert.equal(stopFollow.path, '/api/v1/assistant/external-source-bindings/bind%2F42');
  assert.deepEqual(stopFollow.headers, { [TASKS_MANAGER_HEADER]: 'work' });
});

test('supportsTasksInbox, viewerRole gating, and resolveInboxTaskLinkGovernance enforce write boundaries', () => {
  const roster = [
    { id: 'current', online: true, tasks_inbox_v1: true },
    { id: 'older', online: true, tasks_inbox_v1: false },
    { id: 'away', online: false, tasks_inbox_v1: true }
  ];
  assert.equal(supportsTasksInbox({ roster, targetManager: 'current', features: [] }), true);
  assert.equal(supportsTasksInbox({ roster, targetManager: 'older', features: ['tasks_inbox_v1'] }), false);
  assert.equal(supportsTasksInbox({ roster, targetManager: 'away', features: ['tasks_inbox_v1'] }), false);
  assert.equal(supportsTasksInbox({ features: ['tasks_inbox_v1'] }), true);
  assert.equal(supportsTasksInbox({ features: [] }), false);

  assert.equal(isFullViewerRole('full'), true);
  assert.equal(isFullViewerRole('read_only'), false);
  assert.equal(isFullViewerRole('answer_only'), false);
  assert.equal(isFullViewerRole(''), false);

  assert.equal(canGovernInboxTaskLinks({ features: ['tasks_inbox_v1'] }, 'full'), true);
  assert.equal(canGovernInboxTaskLinks({ features: ['tasks_inbox_v1'] }, 'read_only'), false);
  assert.equal(canGovernInboxTaskLinks({ features: ['tasks_inbox_v1'] }, 'answer_only'), false);
  assert.equal(canGovernInboxTaskLinks({ features: [] }, 'full'), false);

  const suggested = parseInboxLinkedTask({ id: 's', title: 'S', phase: 'idle', via: 'link', link_state: 'suggested' });
  const confirmed = parseInboxLinkedTask({ id: 'c', title: 'C', phase: 'working', via: 'link', link_state: 'confirmed' });
  const entity = parseInboxLinkedTask({ id: 'e', title: 'E', phase: 'working', via: 'entity', binding_id: 'b-1', following: true });

  assert.deepEqual(resolveInboxTaskLinkGovernance(suggested, true), {
    canConfirm: true,
    canDismiss: true,
    canUnlink: false,
    canRebind: true,
    canStopFollowing: false
  });
  assert.deepEqual(resolveInboxTaskLinkGovernance(confirmed, true), {
    canConfirm: false,
    canDismiss: false,
    canUnlink: true,
    canRebind: true,
    canStopFollowing: false
  });
  assert.deepEqual(resolveInboxTaskLinkGovernance(entity, true), {
    canConfirm: false,
    canDismiss: false,
    canUnlink: false,
    canRebind: false,
    canStopFollowing: true
  });
  assert.deepEqual(resolveInboxTaskLinkGovernance(suggested, false), {
    canConfirm: false,
    canDismiss: false,
    canUnlink: false,
    canRebind: false,
    canStopFollowing: false
  });
});

test('4-locale inbox_linked_progress.json parity, placeholder consistency, zero collisions, and ArkTS UI wiring checks', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const parsedByLocale = new Map();

  for (const locale of locales) {
    const dir = new URL(`${locale}/element/`, resRoot);
    const seen = new Map();
    for (const file of readdirSync(dir).filter((f) => f.endsWith('.json'))) {
      const json = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      if (!Array.isArray(json.string)) continue;
      for (const entry of json.string) {
        assert.equal(seen.has(entry.name), false, `${locale}/element/${file} duplicate key: ${entry.name}`);
        seen.set(entry.name, entry.value);
      }
    }
    const target = JSON.parse(readFileSync(new URL('inbox_linked_progress.json', dir), 'utf8'));
    assert.ok(Array.isArray(target.string) && target.string.length >= 40);
    const map = new Map();
    for (const entry of target.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${locale} empty value for ${entry.name}`);
      if (locale === 'zh_CN') {
        assert.equal(/[\u3040-\u30ff]/.test(entry.value), false, `zh_CN contains kana in ${entry.name}: ${entry.value}`);
      }
      map.set(entry.name, entry.value);
    }
    parsedByLocale.set(locale, { own: map, all: seen });
  }

  const baseKeys = [...parsedByLocale.get('base').own.keys()].sort();
  for (const locale of locales) {
    const localeKeys = [...parsedByLocale.get(locale).own.keys()].sort();
    assert.deepEqual(localeKeys, baseKeys, `${locale} keys mismatch base`);
    for (const key of baseKeys) {
      const expectedPh = extractPlaceholders(parsedByLocale.get('base').own.get(key));
      const actualPh = extractPlaceholders(parsedByLocale.get(locale).own.get(key));
      assert.deepEqual(actualPh, expectedPh, `${locale} placeholder mismatch for ${key}`);
    }
  }

  // Static ArkTS & design-system checks on new/modified components
  const cardSrc = readEts('components/InboxLinkedTasksCard.ets');
  const pageSrc = readEts('components/InboxWorkspacePage.ets');
  const kernelSrc = readEts('core/TasksKernel.ts');
  const repoSrc = readEts('models/HubRepository.ets');
  const clientSrc = readEts('models/ClientModel.ets');
  const wsSrc = readEts('models/InboxWorkspace.ets');

  // Every tr('inbox_...') referenced in InboxLinkedTasksCard.ets exists in all 4 locales
  const allBaseKeys = parsedByLocale.get('base').all;
  for (const m of cardSrc.matchAll(/\btr\('([a-z0-9_]+)'\)/g)) {
    assert.equal(allBaseKeys.has(m[1]), true, `InboxLinkedTasksCard.ets references missing string key: ${m[1]}`);
  }
  // No dead rebind key in inbox_linked_progress.json (P2-1)
  assert.equal(allBaseKeys.has('inbox_linked_task_rebind'), false, 'dead key inbox_linked_task_rebind must stay removed');
  for (const errKey of [
    'inbox_linked_task_error_not_found',
    'inbox_linked_task_error_conflict',
    'inbox_linked_task_error_invalid',
    'inbox_linked_task_error_unavailable'
  ]) {
    assert.equal(allBaseKeys.has(errKey), true, `missing error string key: ${errKey}`);
  }

  // Zero hardcoded hex literals in InboxLinkedTasksCard.ets
  assert.deepEqual(cardSrc.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], 'InboxLinkedTasksCard.ets must have zero hex literals');

  // Zero `any` / `unknown` type annotations in strict ArkTS modules
  for (const [label, src] of [
    ['core/TasksKernel.ts', kernelSrc],
    ['components/InboxLinkedTasksCard.ets', cardSrc]
  ]) {
    assert.doesNotMatch(src, /:\s*(any|unknown)\b|\bas\s+(any|unknown)\b/, `${label} must not use any/unknown`);
  }

  // Wiring & Pass 1 invariant checks
  assert.match(clientSrc, /@Trace\s+viewerRole:\s*ViewerRole\s*=\s*'full'/);
  assert.match(pageSrc, /InboxLinkedTasksCard\(\{/);
  assert.match(pageSrc, /onOpenLeaderSession:/);
  assert.match(pageSrc, /this\.workspace\.resolveLinkedLeaderSession\(/);
  assert.match(pageSrc, /this\.workspace\.resolveLinkedTask\(/);
  assert.match(pageSrc, /this\.workspace\.isRowWaiting\(row\)/);
  assert.match(pageSrc, /if \(!inboxNowLabelKey\(this\.workspace\.detailNowState\)\)/);
  assert.match(pageSrc, /rowPrimaryConfirmedTask\(/);
  assert.match(cardSrc, /resolveInboxTaskSessionTarget\(/);
  assert.match(cardSrc, /this\.workspace\.isDetailWaiting\(\)/);
  assert.match(cardSrc, /this\.workspace\.isTaskLinkBusy\(task\.id\)/);
  assert.match(cardSrc, /confirmedTaskRenderKey\(task\)/);
  assert.match(cardSrc, /suggestedTaskRenderKey\(task\)/);
  assert.doesNotMatch(cardSrc, /\btrError\(/);
  assert.match(cardSrc, /inbox\.linked_task\.confirm\./);
  assert.match(cardSrc, /inbox\.linked_task\.dismiss\./);
  assert.match(cardSrc, /inbox\.linked_task\.unlink\./);
  assert.match(cardSrc, /inbox\.linked_task\.stop_following\./);
  assert.match(cardSrc, /inbox\.linked_task\.leader\./);
  assert.doesNotMatch(wsSrc, /client\.viewerRole\s*\|\|\s*'full'/);

  // HubRepository taskInboxHeaders aligns with secondOpinionHeaders:
  // empty manager returns undefined (preserves active profile), defaultOwner sends '', explicit non-default sends clean.
  const taskInboxHdrBlock = repoSrc.slice(
    repoSrc.indexOf('private taskInboxHeaders('),
    repoSrc.indexOf('async confirmInboxTaskLink(')
  );
  assert.ok(taskInboxHdrBlock.length > 0);
  assert.match(taskInboxHdrBlock, /if \(!clean\)\s*\{\s*return undefined;\s*\}/);
  assert.match(taskInboxHdrBlock, /if \(defaultMgr && clean === defaultMgr\)/);
});
