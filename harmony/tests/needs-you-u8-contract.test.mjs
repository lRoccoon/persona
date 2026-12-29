// U8 cross-surface needs-you conservation contract (HarmonyOS): replays every shared fixture scenario from
// spec/fixtures/needs-you/u8/cases.json through the real Harmony production models (AssistantTrays, AgentAttention,
// TodoWorkspace and CountsView) and asserts the expected per-request, surface, total and counts-view observations.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'phone:arkts', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-todo:client', shortCircuit: true };
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-todo:repository', shortCircuit: true };
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-todo:transport', shortCircuit: true };
    if (specifier === '../core/ModelSpeed')
      return { url: new URL('../core/ModelSpeed.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'phone:arkts') return { format: 'module', source: 'export const util={generateRandomUUID:()=>crypto.randomUUID()}', shortCircuit: true };
    if (url === 'persona-todo:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-todo:repository') return { format: 'module', source: `
      export function segment(value) { return encodeURIComponent(value); }
      export class HubRepository {}
    `, shortCircuit: true };
    if (url === 'persona-todo:transport') return { format: 'module', source: `
      export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false) {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
        }
      }
    `, shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { assistantTrayRows, needsTrayCount, rolePipelineDockOwnsCount, rolePipelineNeedsOwner, todoBelongsToConversation, TaskTrayRow, TrayRequest } = await import('../entry/src/main/ets/models/AssistantTrays.ets');
const { agentAttentionCards, waitingAgentBadge, waitingAgentBadgeTally } = await import('../entry/src/main/ets/models/AgentAttention.ets');
const { TodoWorkspaceItem } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { parseCountsViewObject, metricValueFromView, canonicalAgentsNeedsYouCount } = await import('../entry/src/main/ets/core/CountsView.ts');

const AT = '2026-12-27T10:00:00Z';
const LATER = '2099-01-01T00:00:00Z';
const NOW = Date.parse(AT);
const MANAGER = 'owner';
const GROUP = 'group';
const MAIN = 'main';
const D1 = 'd1';
const MACHINE = 'machine';

const REQUIRED_SCENARIOS = [
  'supervised_failed_start_suppressed',
  'supervised_interruption_handoff_suppressed',
  'unsupervised_failed_start_counted',
  'superseded_replacement_suppressed',
  'cardless_pipeline_owner_action_dock_view',
  'cardless_pipeline_owns_dock_slot',
  'parent_waiting_child_action_once',
  'parent_parked_child_action_visible',
  'briefing_held_suppressed',
  'can_wait_suppressed',
  'dismissed_decision_suppressed',
  'later_deferred_suppressed',
  'stale_snapshot_generation_fenced',
  'overflow_visibility_header_not_counted',
  'muted_listed_not_counted',
  'archived_suppressed_not_listed',
  'bot_home_listed_and_counted',
  'main_tray_and_badge_scope_partition',
  'main_and_direction_scope_disjoint',
  'quiet_task_supervisor_routing',
  'unknown_count_remains_unknown',
  'optional_field_absent_counts_stay_available',
  'push_snapshot_converges',
  'stale_push_generation_fenced',
];

const FIXTURE_PATH = new URL('../../spec/fixtures/needs-you/u8/cases.json', import.meta.url);
const fixture = JSON.parse(readFileSync(FIXTURE_PATH, 'utf8'));

// ---------------------------------------------------------------------------------------------------------------
// Fixture event replay (generation fencing, snapshots and client view)
// ---------------------------------------------------------------------------------------------------------------

function phasesOf(state) {
  const out = {};
  for (const id of state.order) out[id] = state.requests[id].phase;
  return out;
}

function initialState(c) {
  const requests = {};
  const order = [];
  for (const req of c.initial.requests) {
    requests[req.id] = { ...req };
    order.push(req.id);
  }
  const snapshots = new Map();
  snapshots.set(c.initial.generation, phasesOf({ requests, order }));
  return {
    requests,
    order,
    rollup: c.initial.rollup,
    generation: c.initial.generation,
    applied_generation: c.initial.applied_generation,
    client_view: { ...c.initial.client_view },
    fenced: {},
    pending_reads: [],
    snapshots,
    counts_view: c.initial.counts_view,
  };
}

function converged(state) {
  if (state.applied_generation !== state.generation) return false;
  if (state.pending_reads.length) return false;
  return state.order.every((id) => state.client_view[id] === state.requests[id].phase);
}

function localActionPhase(action) {
  switch (action) {
    case 'answer': return 'resolved';
    case 'dismiss': return 'dismissed';
    case 'later': return 'deferred';
    case 'supervisor_handoff': return 'supervisor_held';
    case 'supersede': return 'superseded';
    case 'escalate': return 'active';
    case 'release_briefing': return 'active';
    default: throw new Error(`unknown local action ${action}`);
  }
}

function bump(state) {
  state.generation += 1;
  state.snapshots.set(state.generation, phasesOf(state));
}

function applyEvent(state, event) {
  switch (event.type) {
    case 'server_update': {
      const req = state.requests[event.request];
      if (!req) throw new Error(`unknown request ${event.request}`);
      req[event.field] = event.value;
      bump(state);
      break;
    }
    case 'local_action': {
      const req = state.requests[event.request];
      if (!req) throw new Error(`unknown request ${event.request}`);
      const target = localActionPhase(event.action);
      req.phase = target;
      state.client_view[req.id] = target;
      state.fenced[req.id] = target !== 'active';
      bump(state);
      state.applied_generation = state.generation;
      break;
    }
    case 'rollup_action': {
      if (event.action === 'attach') {
        state.rollup = 'parent_waiting';
        bump(state);
      } else if (event.action === 'park_parent') {
        state.rollup = 'parent_parked';
        state.requests.r1.phase = 'parked';
        state.client_view.r1 = 'parked';
        bump(state);
        state.applied_generation = state.generation;
      } else if (event.action === 'escalate_parent') {
        state.rollup = 'parent_waiting';
        state.requests.r1.phase = 'active';
        state.client_view.r1 = 'active';
        state.fenced.r1 = false;
        bump(state);
        state.applied_generation = state.generation;
      } else if (event.action === 'detach') {
        state.rollup = 'none';
        bump(state);
      } else {
        throw new Error(`unknown rollup action ${event.action}`);
      }
      break;
    }
    case 'start_read': {
      state.pending_reads.push({ generation: state.generation, payload: phasesOf(state) });
      break;
    }
    case 'deliver_snapshot': {
      const index = state.pending_reads.findIndex((read) => read.generation === event.generation);
      if (index < 0) throw new Error(`deliver_snapshot generation ${event.generation} is not in flight`);
      const [read] = state.pending_reads.splice(index, 1);
      if (event.generation >= state.applied_generation) {
        state.client_view = { ...read.payload };
        state.applied_generation = read.generation;
      }
      break;
    }
    case 'push_snapshot': {
      const payload = state.snapshots.get(event.generation);
      if (!payload) throw new Error(`push_snapshot generation ${event.generation} was never produced`);
      if (event.generation >= state.applied_generation) {
        state.client_view = { ...payload };
        state.applied_generation = event.generation;
      }
      break;
    }
    default:
      throw new Error(`unknown event type ${event.type}`);
  }
}

// ---------------------------------------------------------------------------------------------------------------
// Harmony production adapter: canonical request -> real Harmony model inputs
// ---------------------------------------------------------------------------------------------------------------

function needsUser() {
  return {
    supervisor: MAIN,
    state: 'needs_user',
    updated_at: AT,
    reviews: [{ at: AT, verdict: 'needs_user' }],
  };
}

function pipelineSummary(overrides = {}) {
  return {
    state: 'needs_user',
    effective_state: 'needs_user',
    owner_action_required: true,
    visible_in_dock: true,
    current: 1,
    total: 1,
    rework_rounds: 0,
    max_rework_rounds: 1,
    stages: [],
    updated_at: AT,
    ...overrides,
  };
}

function testTodo(id, overrides = {}) {
  return {
    id,
    manager: MANAGER,
    title: 'Request ' + id,
    origin: MAIN,
    created_at: AT,
    updated_at: AT,
    ...overrides,
  };
}

function activeTodo(id, overrides = {}) {
  return testTodo(id, {
    origin: D1,
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    ...overrides,
  });
}

function sessionRow(id, options = {}) {
  const data = {
    id,
    session_id: id,
    machine_id: MACHINE,
    manager: MANAGER,
    state: options.state || 'idle',
    updated_at: AT,
    state_since: AT,
  };
  if (options.turn_error) data.turn_error = options.turn_error;
  if (options.turn_error_kind) data.turn_error_kind = options.turn_error_kind;
  if (options.archived) data.archived = true;
  if (options.bot) data.bot = options.bot;
  if (options.view) data.view = options.view;
  const row = ResourceRow.from(data, 'session');
  row.group = GROUP;
  row.manager = MANAGER;
  return row;
}

function requestKind(req) {
  if (req.phase === 'briefing_held') return 'badge_held';
  if (req.visibility === 'muted') return 'badge_muted';
  if (req.cardless || req.slot === 'dock') return 'pipeline';
  if (req.slot === 'main_badge') return 'badge_main';
  return 'todo';
}

function buildRequestInput(req, rollup, caseName) {
  const kind = requestKind(req);
  const input = { kind, raw: undefined, traySessions: [], badgeEnvelopes: [], badgeSessions: [], botHomeSession: undefined };
  if (kind === 'badge_muted') {
    input.badgeEnvelopes.push({ manager: MANAGER, interaction: { id: req.id, machine_id: MACHINE, session_id: '', kind: 'question', muted: true } });
    return input;
  }
  if (kind === 'badge_held') {
    input.badgeEnvelopes.push({ manager: MANAGER, interaction: { id: req.id, machine_id: MACHINE, session_id: '', kind: 'question', delegating: true } });
    return input;
  }
  if (kind === 'badge_main') {
    const sid = 's_' + req.id;
    input.badgeSessions.push(sessionRow(sid, {
      state: 'needs_you',
      view: { phase: 'needs_you', reason: { kind: 'cards', n: 1 }, counted: true, rank: 10 },
    }));
    input.badgeEnvelopes.push({ manager: MANAGER, interaction: { id: req.id, machine_id: MACHINE, session_id: sid, kind: 'question' } });
    return input;
  }
  const raw = {
    id: req.id,
    manager: MANAGER,
    title: 'Request ' + req.id,
    origin: req.slot === 'dock' ? '' : req.owner,
    created_at: AT,
    updated_at: AT,
    quiet: req.quiet_task,
  };
  input.raw = raw;
  if (kind === 'pipeline') {
    raw.role_pipeline = {
      state: 'needs_user',
      effective_state: 'needs_user',
      owner_action_required: true,
      visible_in_dock: true,
      current: 1,
      total: 1,
      rework_rounds: 0,
      max_rework_rounds: 1,
      stages: [],
      updated_at: AT,
    };
    if (req.slot === 'dock') raw.origin = '';
    return input;
  }
  if ((caseName === 'supervised_failed_start_suppressed' || caseName === 'quiet_task_supervisor_routing') &&
    req.id === 'r1' && req.phase === 'supervisor_held') {
    raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
    raw.start_error = 'Worker failed to boot';
    raw.done_at = AT;
    return input;
  }
  if (caseName === 'supervised_interruption_handoff_suppressed' && req.id === 'r1') {
    raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
    raw.agents = [{ machine_id: MACHINE, session_id: 's_r1', linked_at: AT }];
    input.traySessions.push(sessionRow('s_r1', {
      state: 'idle',
      turn_error: 'API Error: 503 Service Unavailable',
      turn_error_kind: 'transient',
    }));
    return input;
  }
  if (caseName === 'unsupervised_failed_start_counted' && req.id === 'r1') {
    raw.origin = MAIN;
    raw.start_error = 'Worker failed to boot';
    raw.done_at = AT;
    return input;
  }
  if (caseName === 'superseded_replacement_suppressed' && req.id === 'r1') {
    raw.origin = MAIN;
    raw.start_error = 'Worker failed to boot';
    raw.done_at = AT;
    raw.failed_start_superseded = true;
    raw.view = { phase: 'done', section: 'done', reason: 'superseded', rank: 0 };
    return input;
  }
  if (caseName === 'archived_suppressed_not_listed' && req.id === 'r1') {
    raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
    raw.agents = [{ machine_id: MACHINE, session_id: 's_r1', linked_at: AT }];
    input.traySessions.push(sessionRow('s_r1', {
      state: 'idle',
      turn_error: 'API Error: 503 Service Unavailable',
      turn_error_kind: 'transient',
      archived: true,
    }));
    return input;
  }
  if (caseName === 'bot_home_listed_and_counted' && req.id === 'r1') {
    raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
    raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' };
    raw.agents = [{ machine_id: MACHINE, session_id: 's_r1', linked_at: AT }];
    input.traySessions.push(sessionRow('s_r1', { state: 'needs_you' }));
    input.botHomeSession = sessionRow('s_r1', {
      state: 'needs_you',
      bot: { home: true },
      view: { phase: 'needs_you', reason: { kind: 'cards', n: 1 }, counted: true, rank: 10 },
    });
    return input;
  }
  if (caseName === 'core_main_scope_verify_ask' && req.id === 'r1') {
    raw.origin = MAIN;
    raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
    raw.ask = { outcome: 'verify', verdict: 'Please verify', asked_at: AT };
    return input;
  }
  switch (req.phase) {
    case 'active':
      raw.supervision = needsUser();
      raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' };
      break;
    case 'can_wait':
      raw.supervision = needsUser();
      raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one', for_briefing: true };
      raw.view = { phase: 'needs_you', section: 'can_wait', reason: 'can_wait', rank: 0 };
      break;
    case 'dismissed':
      raw.supervision = needsUser();
      raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' };
      raw.decision_review = { review_at: AT, dismissal_id: 'dismiss-1' };
      raw.view = { phase: 'todo', section: 'todo', reason: 'rest', rank: 0 };
      break;
    case 'deferred':
      raw.supervision = needsUser();
      raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' };
      raw.decision_later = { round_at: AT, later_until: LATER, receipt: 'later-1' };
      raw.view = { phase: 'todo', section: 'todo', reason: 'rest', rank: 0 };
      break;
    case 'parked':
      raw.supervision = {
        supervisor: MAIN,
        state: 'parked',
        updated_at: AT,
        parked: { reason: 'Waiting on upstream', until: LATER, waiting_on: 'external_event', count: 1 },
        reviews: [{ at: AT, verdict: 'parked' }],
      };
      raw.view = { phase: 'waiting', section: 'waiting', reason: 'parked', rank: 0 };
      break;
    case 'superseded':
      raw.origin = MAIN;
      raw.start_error = 'Worker failed to boot';
      raw.done_at = AT;
      raw.failed_start_superseded = true;
      raw.view = { phase: 'done', section: 'done', reason: 'superseded', rank: 0 };
      break;
    case 'supervisor_held':
      raw.supervision = { supervisor: MAIN, state: '', updated_at: AT };
      raw.start_error = 'Worker failed to boot';
      raw.done_at = AT;
      break;
    case 'resolved':
      raw.done_at = AT;
      raw.view = { phase: 'done', section: 'done', reason: 'completed', rank: 0 };
      break;
    default:
      raw.supervision = needsUser();
      raw.ask = { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' };
      break;
  }
  if (rollup !== 'none' && req.id === 'r2') raw.part_of = 'r1';
  return input;
}

function reportedFor(serverKnown, totalCount) {
  if (!serverKnown) {
    const view = parseCountsViewObject({ epoch: 'u8', rev: 1, as_of: 1, build: 'u8', counts: {} });
    if (!view) throw new Error('counts view did not parse');
    const n = canonicalAgentsNeedsYouCount({ hub: { m1: view } }, 'hub', ['counts_view'],
      [{ id: 'm1', online: true, counts_view: true }], 'm1');
    if (n === undefined) return 'unknown';
    throw new Error('unknown server count collapsed to ' + n);
  }
  const view = parseCountsViewObject({
    epoch: 'u8', rev: 1, as_of: 1, build: 'u8', counts: { agents_needs_you: { n: totalCount } },
  });
  if (!view) throw new Error('counts view did not parse');
  const n = canonicalAgentsNeedsYouCount({ hub: { m1: view } }, 'hub', ['counts_view'],
    [{ id: 'm1', online: true, counts_view: true }], 'm1');
  if (n !== totalCount) throw new Error(`counts view mismatch: ${n} vs ${totalCount}`);
  return totalCount;
}

function observeCountsView(spec) {
  const counts = {};
  for (const [id, n] of Object.entries(spec.present)) counts[id] = { n };
  const view = parseCountsViewObject({ epoch: 'u8', rev: 1, as_of: 1, build: 'u8', counts });
  if (!view) throw new Error('counts view did not parse');
  const available = {};
  const unavailable = [];
  for (const id of [...spec.required, ...spec.optional]) {
    const n = metricValueFromView(view, id);
    if (n !== undefined) available[id] = n;
    else unavailable.push(id);
  }
  return { available, unavailable };
}

function observe(state, caseName) {
  const entries = new Map();
  for (const id of state.order) {
    entries.set(id, buildRequestInput(state.requests[id], state.rollup, caseName));
  }
  const allTodoRaws = [];
  const mainTodoRaws = [];
  const mainItems = [];
  const traySessions = [];
  for (const id of state.order) {
    const req = state.requests[id];
    const entry = entries.get(id);
    if (entry.kind !== 'todo' && entry.kind !== 'pipeline') continue;
    allTodoRaws.push(entry.raw);
    if (req.owner === 'main' && req.slot !== 'main_badge') {
      mainTodoRaws.push(entry.raw);
      if (!entry.raw.origin) mainItems.push({ id: 'item_' + req.id, kind: 'task', ref: req.id, at: AT });
    }
    for (const session of entry.traySessions) traySessions.push(session);
  }
  const mainRows = assistantTrayRows(mainTodoRaws, traySessions, mainItems, {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const d1Rows = assistantTrayRows(allTodoRaws, traySessions, [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);

  const allBadgeEnvelopes = [];
  const allBadgeSessions = [];
  for (const id of state.order) {
    const entry = entries.get(id);
    for (const envelope of entry.badgeEnvelopes) allBadgeEnvelopes.push(envelope);
    for (const session of entry.badgeSessions) allBadgeSessions.push(session);
  }
  const allBadgeCards = agentAttentionCards(allBadgeEnvelopes, MANAGER);
  const badgeFull = waitingAgentBadgeTally(allBadgeSessions, [], allBadgeCards, GROUP, MANAGER, () => false, true);
  const badgeWithout = (excludeId) => {
    const envelopes = [];
    const sessions = [];
    for (const id of state.order) {
      if (id === excludeId) continue;
      const entry = entries.get(id);
      for (const envelope of entry.badgeEnvelopes) envelopes.push(envelope);
      for (const session of entry.badgeSessions) sessions.push(session);
    }
    const cards = agentAttentionCards(envelopes, MANAGER);
    return waitingAgentBadgeTally(sessions, [], cards, GROUP, MANAGER, () => false, true);
  };

  const botHomeSessions = [];
  for (const id of state.order) {
    const req = state.requests[id];
    const entry = entries.get(id);
    if (entry.botHomeSession && req.bot_home && req.phase === 'active' &&
      (req.visibility === 'visible' || req.visibility === 'folded')) {
      botHomeSessions.push(entry.botHomeSession);
    }
  }
  const botHomeTally = waitingAgentBadgeTally(botHomeSessions, [], [], GROUP, MANAGER, () => false, true);

  const requests = {};
  for (const id of state.order) {
    const req = state.requests[id];
    const entry = entries.get(id);
    let listed = false;
    let countedOnTray = false;
    let badgeContribution = 0;
    if (entry.kind === 'todo' || entry.kind === 'pipeline') {
      const rows = req.owner === 'main' ? mainRows : d1Rows;
      const row = rows.find((candidate) => candidate.kind === 'todo' && candidate.id === req.id);
      const listedByProduction = !!row && row.bucket === 'needs';
      listed = listedByProduction && req.visibility !== 'archived' && req.visibility !== 'overflow';
      countedOnTray = listedByProduction && !row.uncounted;
    } else {
      const card = allBadgeCards.find((candidate) => candidate.id === req.id);
      listed = !!card && req.visibility !== 'archived' && req.visibility !== 'overflow';
      badgeContribution = Math.max(0, badgeFull.count - badgeWithout(req.id).count);
    }
    const countable = req.server_known && req.visibility !== 'archived' && req.visibility !== 'muted';
    const counts = { main_tray: 0, main_badge: 0, d1_tree: 0, dock: 0 };
    if (entry.kind === 'badge_muted' || entry.kind === 'badge_held' || entry.kind === 'badge_main') {
      if (countable && badgeContribution > 0) counts.main_badge = Math.min(1, badgeContribution);
    } else if (countable) {
      if (req.slot === 'main_tray') counts.main_tray = countedOnTray ? 1 : 0;
      else if (req.slot === 'd1_tree') counts.d1_tree = countedOnTray ? 1 : 0;
      else if (req.slot === 'dock') {
        const todo = new TodoWorkspaceItem(entry.raw, MANAGER);
        counts.dock = rolePipelineDockOwnsCount(todo) ? 1 : 0;
        counts.main_tray = countedOnTray ? 1 : 0;
      } else if (req.slot === 'main_badge') {
        counts.main_badge = countedOnTray ? 1 : 0;
      }
    }
    const total_count = counts.main_tray + counts.main_badge + counts.d1_tree + counts.dock;
    requests[id] = {
      phase: req.phase,
      client_view: state.client_view[id],
      listed,
      listed_not_counted: listed && req.server_known && total_count === 0,
      counts,
      total_count,
      header_count: req.server_known && req.visibility !== 'overflow' ? total_count : 0,
      reported: reportedFor(req.server_known, total_count),
      suppressed: req.phase !== 'active',
      bot_home: req.bot_home,
    };
  }
  const surface_totals = { main_tray: 0, main_badge: 0, d1_tree: 0, dock: 0, section_header: 0 };
  const totals = { counted: 0, listed: 0, listed_not_counted: 0, bot_homes: botHomeTally.botHomes };
  for (const id of state.order) {
    const row = requests[id];
    surface_totals.main_tray += row.counts.main_tray;
    surface_totals.main_badge += row.counts.main_badge;
    surface_totals.d1_tree += row.counts.d1_tree;
    surface_totals.dock += row.counts.dock;
    surface_totals.section_header += row.header_count;
    totals.counted += row.total_count;
    if (row.listed) totals.listed += 1;
    if (row.listed_not_counted) totals.listed_not_counted += 1;
  }
  const out = { converged: converged(state), requests, surface_totals, totals };
  if (state.counts_view) out.counts_view = observeCountsView(state.counts_view);
  return out;
}

function checkpointView(observation, expected) {
  const requests = {};
  for (const id of Object.keys(expected.requests)) {
    const got = observation.requests[id];
    requests[id] = {
      phase: got.phase,
      client_view: got.client_view,
      total_count: got.total_count,
      reported: got.reported,
      listed: got.listed,
      listed_not_counted: got.listed_not_counted,
    };
  }
  return { requests, surface_totals: observation.surface_totals };
}

function replayCase(c) {
  const state = initialState(c);
  const checkpoints = {};
  for (const event of c.events) {
    applyEvent(state, event);
    if (event.checkpoint) checkpoints[event.checkpoint] = observe(state, c.name);
  }
  return { final: observe(state, c.name), checkpoints };
}

test('loads the shared U8 fixture with all 24 required scenarios and no Harmony drift marks', () => {
  assert.equal(fixture.version, 1);
  assert.deepEqual(fixture.cases.map((c) => c.name), REQUIRED_SCENARIOS);
  assert.equal(fixture.cases.length, 24);
  const harmonyMarks = fixture.cases.flatMap((c) =>
    (c.known_differences || []).filter((mark) => mark.client === 'harmony').map((mark) => `${c.name}:${mark.decision}`));
  assert.deepEqual(harmonyMarks, []);
});

test('runs every scenario without skips', () => {
  assert.equal(fixture.cases.length, REQUIRED_SCENARIOS.length);
  for (const c of fixture.cases) {
    assert.ok(c.events.length > 0, `${c.name} has events`);
    assert.ok(Object.keys(c.expected.checkpoints).length > 0, `${c.name} has checkpoints`);
  }
});

for (const c of fixture.cases) {
  test(`replays ${c.name}`, () => {
    const { final, checkpoints } = replayCase(c);
    for (const [name, expected] of Object.entries(c.expected.checkpoints)) {
      const got = checkpoints[name];
      assert.ok(got, `checkpoint ${name} was recorded`);
      assert.deepEqual(Object.keys(got.requests).sort(), Object.keys(expected.requests).sort());
      assert.deepEqual(checkpointView(got, expected), expected);
    }
    assert.equal(final.converged, c.expected.converged);
    assert.deepEqual(final.requests, c.expected.requests);
    assert.deepEqual(final.surface_totals, c.expected.surface_totals);
    assert.deepEqual(final.totals, c.expected.totals);
    assert.deepEqual(final.counts_view, c.expected.counts_view);
  });
}

test('waitingAgentBadge stays the count of waitingAgentBadgeTally', () => {
  const row = sessionRow('s_badge', {
    state: 'needs_you',
    bot: { home: true },
    view: { phase: 'needs_you', reason: { kind: 'cards', n: 1 }, counted: true, rank: 10 },
  });
  const tally = waitingAgentBadgeTally([row], [], [], GROUP, MANAGER, () => false, true);
  assert.equal(tally.count, 1);
  assert.equal(tally.botHomes, 1);
  assert.equal(waitingAgentBadge([row], [], [], GROUP, MANAGER, () => false, true), 1);
});

test('needsTrayCount excludes uncounted Needs you rows from the badge count', () => {
  const rows = [
    new TaskTrayRow('todo', 'counted', 'needs', 'needs_you', 'Counted', '', {}),
    new TaskTrayRow('todo', 'can-wait', 'needs', 'needs_you', 'Can wait', '', {}),
    new TaskTrayRow('todo', 'quiet', 'needs', 'needs_you', 'Quiet', '', {}),
    new TaskTrayRow('todo', 'dock', 'needs', 'needs_you', 'Dock', '', {}),
    new TaskTrayRow('todo', 'progress', 'progress', 'working', 'Progress', '', {}),
  ];
  rows[1].uncounted = true;
  rows[2].uncounted = true;
  rows[3].uncounted = true;
  assert.equal(needsTrayCount(rows), 1);

  const canWait = testTodo('canwait', {
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one', for_briefing: true },
    view: { phase: 'needs_you', section: 'can_wait', reason: 'can_wait', rank: 0 },
  });
  const projected = assistantTrayRows([canWait], [], [], {}, [], MANAGER, GROUP, MAIN, '', NOW);
  const row = projected.find((candidate) => candidate.id === 'canwait');
  assert.ok(row && row.bucket === 'needs' && row.uncounted === true);
  assert.equal(needsTrayCount(projected), 0);
});

test('a waiting parent outside the current conversation does not swallow its child', () => {
  const parent = activeTodo('parent', { origin: 'other' });
  const child = activeTodo('child', { part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(rows.some((row) => row.id === 'parent'), false);
  const childRow = rows.find((row) => row.id === 'child');
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a visible waiting parent in the same conversation still carries its child', () => {
  const parent = activeTodo('parent');
  const child = activeTodo('child', { part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const parentRow = rows.find((row) => row.id === 'parent');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false);
  assert.equal(rows.some((row) => row.id === 'child'), false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a quiet parent does not swallow its child', () => {
  const parent = activeTodo('parent', { quiet: true });
  const child = activeTodo('child', { part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const parentRow = rows.find((row) => row.id === 'parent');
  const childRow = rows.find((row) => row.id === 'child');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === true);
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a dock-owned pipeline parent does not swallow its child', () => {
  const parent = testTodo('parent', { origin: '', role_pipeline: pipelineSummary({ attention_state: 'owner_action_required' }) });
  const child = activeTodo('child', { origin: MAIN, part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const parentRow = rows.find((row) => row.id === 'parent');
  const childRow = rows.find((row) => row.id === 'child');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === true);
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a parent routed out of the main conversation does not swallow its child', () => {
  const parent = testTodo('parent', {
    origin: 'other',
    start_error: 'Worker failed to boot',
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const child = activeTodo('child', { origin: MAIN, part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(rows.some((row) => row.id === 'parent' && row.bucket === 'needs'), false);
  const childRow = rows.find((row) => row.id === 'child');
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
});

test('rolePipeline visibility rejects superseded, closed and done non-failed tasks and allows failed closed pipelines', () => {
  const base = { ...testTodo('pipeline'), role_pipeline: pipelineSummary({ attention_state: 'owner_action_required' }) };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(base, MANAGER)), true);
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem({ ...base, failed_start_superseded: true }, MANAGER)), false);
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem({ ...base, phase: 'done' }, MANAGER)), false);
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem({ ...base, phase: 'cancelled' }, MANAGER)), false);
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem({ ...base, done_at: AT }, MANAGER)), false);
  const failedClosed = {
    ...base,
    done_at: AT,
    role_pipeline: pipelineSummary({ state: 'failed', effective_state: 'failed', attention_state: 'owner_action_required' }),
  };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(failedClosed, MANAGER)), true);
});

test('rolePipelineNeedsOwner suppresses an old manager dismissed or deferred supervisor round', () => {
  const base = {
    ...testTodo('pipeline'),
    role_pipeline: {
      state: 'needs_user',
      effective_state: 'needs_user',
      current: 1,
      total: 1,
      rework_rounds: 0,
      max_rework_rounds: 1,
      stages: [],
      updated_at: AT,
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(base, MANAGER)), true);
  const dismissed = { ...base, decision_review: { review_at: AT, dismissal_id: 'dismiss-1' } };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(dismissed, MANAGER)), false);
  const deferred = { ...base, decision_later: { round_at: AT, later_until: LATER, receipt: 'later-1' } };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(deferred, MANAGER)), false);
  const newer = {
    ...dismissed,
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
  };
  assert.equal(rolePipelineNeedsOwner(new TodoWorkspaceItem(newer, MANAGER)), true);
});

test('rolePipelineDockOwnsCount honors conversation_id, live asks and tray task requests', () => {
  const base = { ...testTodo('pipeline', { origin: '' }), role_pipeline: pipelineSummary({ attention_state: 'owner_action_required' }) };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(base, MANAGER)), true);
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem({ ...base, conversation_id: 'conv-home' }, MANAGER)), false);
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem({ ...base, origin: 'main' }, MANAGER)), false);
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(base, MANAGER), true), false);
  const heldDelivery = { ...base, delivery: { state: 'pr', unblock: 'user' } };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(heldDelivery, MANAGER)), false);
  const needsView = { ...base, view: { phase: 'needs_you', section: 'needs_you', reason: 'owner_decides', rank: 0 } };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(needsView, MANAGER)), false);
  const askDecide = { ...base, ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT } };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(askDecide, MANAGER)), false);
  const todoViewAsk = {
    ...base,
    view: { phase: 'todo', section: 'todo', reason: 'rest', rank: 0 },
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT },
  };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(todoViewAsk, MANAGER)), true);
  const quietAsk = { ...base, quiet: true, ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT } };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(quietAsk, MANAGER)), true);
  const dismissedAsk = {
    ...base,
    supervision: { state: 'needs_user', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT },
    decision_review: { review_at: AT, dismissal_id: 'dismiss-1' },
  };
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(dismissedAsk, MANAGER)), true);
});

test('assistantTrayRows keeps a dock pipeline with a live direct ask on the tray count', () => {
  const pipeline = testTodo('dock-live', {
    origin: '',
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required' }),
    agents: [{ machine_id: MACHINE, session_id: 's_live', linked_at: AT }],
  });
  const withoutAsk = assistantTrayRows([pipeline], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const dockRow = withoutAsk.find((row) => row.id === 'dock-live');
  assert.ok(dockRow && dockRow.bucket === 'needs' && dockRow.uncounted === true);
  assert.equal(needsTrayCount(withoutAsk), 0);
  const ask = new TrayRequest(MACHINE, 's_live', 'ask', 'Choose one', NOW, true);
  const withAsk = assistantTrayRows([pipeline], [], [], {}, [ask], MANAGER, GROUP, MAIN, MAIN, NOW);
  const askedRow = withAsk.find((row) => row.id === 'dock-live');
  assert.ok(askedRow && askedRow.bucket === 'needs' && askedRow.uncounted === false);
  assert.equal(needsTrayCount(withAsk), 1);
});

test('a pure recheck decision is hidden from the Needs you count and does not carry a child', () => {
  const recheck = testTodo('recheck', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const rows = assistantTrayRows([recheck], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(rows), 0);
  const row = rows.find((candidate) => candidate.id === 'recheck');
  assert.equal(Boolean(row && row.bucket === 'needs' && row.uncounted === false), false);

  const needsOnly = testTodo('needs-recheck', {
    origin: D1,
    freshness: 'recheck',
    needs: { kind: 'decision' },
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const needsRows = assistantTrayRows([needsOnly], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(needsRows), 0);

  const oldHub = testTodo('old-hub', {
    origin: D1,
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const oldHubRows = assistantTrayRows([oldHub], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(oldHubRows), 1);

  const child = activeTodo('child', { part_of: 'recheck' });
  const parentAndChild = assistantTrayRows([recheck, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const childRow = parentAndChild.find((candidate) => candidate.id === 'child');
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
  assert.equal(needsTrayCount(parentAndChild), 1);
});

test('a home-less recheck role_pipeline task is dock-owned and uncounted on the tray', () => {
  const raw = testTodo('recheck-pipeline', {
    origin: '',
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(raw, MANAGER), false), true);
  const rows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const row = rows.find((candidate) => candidate.id === 'recheck-pipeline');
  assert.ok(row && row.bucket === 'needs' && row.uncounted === true);
  assert.equal(needsTrayCount(rows), 0);
});

test('recheckDecision does not suppress non-decision asks, delivery approval or live asks', () => {
  const nonDecision = testTodo('non-decision-ask', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'question', home: 'todo' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const nonTodo = testTodo('non-todo-ask', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'chat' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const askRows = assistantTrayRows([nonDecision, nonTodo], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const nonDecisionRow = askRows.find((candidate) => candidate.id === 'non-decision-ask');
  const nonTodoRow = askRows.find((candidate) => candidate.id === 'non-todo-ask');
  assert.ok(nonDecisionRow && nonDecisionRow.bucket === 'needs' && nonDecisionRow.uncounted === false);
  assert.ok(nonTodoRow && nonTodoRow.bucket === 'needs' && nonTodoRow.uncounted === false);
  assert.equal(needsTrayCount(askRows), 2);

  const delivery = testTodo('delivery-approval', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const deliveryRows = assistantTrayRows([delivery], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const deliveryRow = deliveryRows.find((candidate) => candidate.id === 'delivery-approval');
  assert.ok(deliveryRow && deliveryRow.bucket === 'needs' && deliveryRow.uncounted === false);
  assert.equal(needsTrayCount(deliveryRows), 1);

  const pipelineDelivery = testTodo('pipeline-delivery', {
    origin: '',
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    delivery: { state: 'pr', unblock: 'user' },
  });
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(pipelineDelivery, MANAGER), false), false);

  const recheckLive = testTodo('recheck-live', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    agents: [{ machine_id: MACHINE, session_id: 's_recheck', linked_at: AT }],
  });
  const liveAsk = new TrayRequest(MACHINE, 's_recheck', 'ask-live', 'Choose one', NOW, true);
  const liveRows = assistantTrayRows([recheckLive], [], [], {}, [liveAsk], MANAGER, GROUP, D1, MAIN, NOW);
  const liveRow = liveRows.find((candidate) => candidate.id === 'recheck-live');
  assert.ok(liveRow && liveRow.bucket === 'needs' && liveRow.uncounted === false);
  assert.equal(needsTrayCount(liveRows), 1);
});

test('a home role_pipeline task in recheck is not counted on the Needs you tray', () => {
  const raw = testTodo('recheck-home-pipeline', {
    origin: D1,
    freshness: 'recheck',
    view: {
      phase: 'needs_you',
      section: 'needs_you',
      reason: 'owner_decides',
      rank: 0,
      asks: [{ kind: 'decision', home: 'todo' }],
    },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const rows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(rows), 0);
  const row = rows.find((candidate) => candidate.id === 'recheck-home-pipeline');
  assert.equal(Boolean(row && row.bucket === 'needs' && row.uncounted === false), false);
});

test('a home modern role_pipeline task with dismissed or Later decision is not counted', () => {
  const dismissed = testTodo('dismissed-home-pipeline', {
    origin: D1,
    role_pipeline: pipelineSummary({ owner_action_required: true }),
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    decision_review: { review_at: AT, dismissal_id: 'dismiss-1' },
  });
  const deferred = testTodo('later-home-pipeline', {
    origin: D1,
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
    decision_later: { round_at: AT, later_until: LATER, receipt: 'later-1' },
  });
  const rows = assistantTrayRows([dismissed, deferred], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(rows), 0);
  for (const id of ['dismissed-home-pipeline', 'later-home-pipeline']) {
    const row = rows.find((candidate) => candidate.id === id);
    assert.equal(Boolean(row && row.bucket === 'needs' && row.uncounted === false), false);
  }
});

test('a home role_pipeline task held for briefing or superseded is not counted', () => {
  const briefing = testTodo('briefing-home-pipeline', {
    origin: D1,
    child_summary: { working: 1 },
    view: { phase: 'needs_you', section: 'needs_you', reason: 'can_wait', rank: 0 },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one', for_briefing: true },
  });
  const superseded = testTodo('superseded-home-pipeline', {
    origin: D1,
    failed_start_superseded: true,
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
  });
  const rows = assistantTrayRows([briefing, superseded], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(needsTrayCount(rows), 0);
  for (const id of ['briefing-home-pipeline', 'superseded-home-pipeline']) {
    const row = rows.find((candidate) => candidate.id === id);
    assert.equal(Boolean(row && row.bucket === 'needs' && row.uncounted === false), false);
  }
});

test('the main tray replay passes MAIN so non-direct main rows are routed out of it', () => {
  const state = {
    order: ['r1'],
    requests: {
      r1: {
        id: 'r1', owner: 'main', phase: 'active', visibility: 'visible', slot: 'main_tray',
        cardless: false, bot_home: false, quiet_task: false, server_known: true,
      },
    },
    rollup: 'none',
    generation: 1,
    applied_generation: 1,
    pending_reads: [],
    client_view: { r1: 'active' },
  };
  const got = observe(state, 'core_main_scope_verify_ask');
  assert.equal(got.requests.r1.listed, false);
  assert.equal(got.requests.r1.total_count, 0);
  assert.equal(got.requests.r1.counts.main_tray, 0);
  assert.equal(got.surface_totals.main_tray, 0);
});

test('a child with a live Agent question is carried by a visible waiting parent', () => {
  const parent = activeTodo('parent');
  const child = testTodo('child', {
    origin: D1,
    part_of: 'parent',
    agents: [{ machine_id: MACHINE, session_id: 's_child', linked_at: AT }],
  });
  const ask = new TrayRequest(MACHINE, 's_child', 'ask-child', 'Choose one', NOW, true);
  const rows = assistantTrayRows([parent, child], [], [], {}, [ask], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(rows.some((row) => row.id === 'child'), false);
  const parentRow = rows.find((row) => row.id === 'parent');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a child with an authoritative needs-you view or Core phase is carried by a visible waiting parent', () => {
  const variants = [
    { view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 } },
    { phase: 'needs_you', needs: { kind: 'verify' } },
  ];
  for (const extra of variants) {
    const parent = activeTodo('parent');
    const child = testTodo('child', {
      origin: D1,
      part_of: 'parent',
      agents: [{ machine_id: MACHINE, session_id: 's_child', linked_at: AT }],
      ...extra,
    });
    const session = sessionRow('s_child', { state: 'needs_you' });
    const rows = assistantTrayRows([parent, child], [session], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
    assert.equal(rows.some((row) => row.id === 'child'), false, JSON.stringify(extra));
    const parentRow = rows.find((row) => row.id === 'parent');
    assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false);
    assert.equal(needsTrayCount(rows), 1);
  }
});

test('a parent visible only through a needs-you view or Core phase carries its child', () => {
  const variants = [
    { view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 } },
    { phase: 'needs_you', needs: { kind: 'question' } },
  ];
  for (const extra of variants) {
    const parent = testTodo('parent', {
      origin: MAIN,
      agents: [{ machine_id: MACHINE, session_id: 's_parent', linked_at: AT }],
      ...extra,
    });
    const child = activeTodo('child', { origin: MAIN, part_of: 'parent' });
    const session = sessionRow('s_parent', { state: 'needs_you' });
    const rows = assistantTrayRows([parent, child], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
    assert.equal(rows.some((row) => row.id === 'child'), false, JSON.stringify(extra));
    const parentRow = rows.find((row) => row.id === 'parent');
    assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false, JSON.stringify(extra));
    assert.equal(needsTrayCount(rows), 1);
  }
});

test('a child with only a held delivery approval is carried by a visible waiting parent', () => {
  const parent = activeTodo('parent');
  const child = testTodo('child', {
    origin: D1,
    part_of: 'parent',
    delivery: { state: 'pr', unblock: 'user' },
  });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(rows.some((row) => row.id === 'child'), false);
  const parentRow = rows.find((row) => row.id === 'parent');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a home-less Core pipeline with a needs_you phase and owner-request kind counts on the tray', () => {
  const kinds = ['decision', 'verify', 'retry', 'signin', 'steps_proposed', 'duplicate', 'question', 'plan', 'tool', 'secret', 'form', 'terminal'];
  for (const kind of kinds) {
    const id = 'core-pipeline-' + kind;
    const raw = testTodo(id, {
      origin: '',
      phase: 'needs_you',
      needs: { kind },
      role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    });
    assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(raw, MANAGER), false), false, kind);
    const rows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
    const row = rows.find((candidate) => candidate.id === id);
    assert.ok(row && row.bucket === 'needs' && row.uncounted === false, kind);
    assert.equal(needsTrayCount(rows), 1, kind);
  }
  const working = testTodo('core-pipeline-working', {
    origin: '',
    phase: 'working',
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
  });
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(working, MANAGER), false), true);
});

test('quiet tasks keep independent delivery approvals counted', () => {
  const projections = [
    { view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 } },
    { phase: 'pending_review' },
  ];
  for (const state of ['pr', 'merged', 'off']) {
    for (const [index, projection] of projections.entries()) {
      const id = `quiet-delivery-${state}-${index}`;
      const raw = testTodo(id, {
        origin: D1,
        quiet: true,
        ...projection,
        supervision: { supervisor: D1, state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
        delivery: { state, unblock: 'user' },
      });
      const rows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
      const row = rows.find((candidate) => candidate.id === id);
      assert.ok(row && row.bucket === 'needs' && row.uncounted === false, id);
      assert.equal(needsTrayCount(rows), 1, id);
      const mainRows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
      const mainRow = mainRows.find((candidate) => candidate.id === id);
      // Web parity (web/src/lib/todo-triage.ts:373): Main gathers requests across Assistant unless Main itself handed the task to another supervisor.
      assert.ok(mainRow && mainRow.bucket === 'needs' && mainRow.uncounted === false, id + ' main');
      assert.equal(needsTrayCount(mainRows), 1, id + ' main');
    }
  }
  const noSupervisor = testTodo('quiet-delivery-no-supervisor', {
    origin: D1,
    quiet: true,
    delivery: { state: 'pr', unblock: 'user' },
  });
  const noSupervisorRows = assistantTrayRows([noSupervisor], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const noSupervisorRow = noSupervisorRows.find((candidate) => candidate.id === 'quiet-delivery-no-supervisor');
  assert.ok(noSupervisorRow && noSupervisorRow.bucket === 'needs' && noSupervisorRow.uncounted === false);
  assert.equal(needsTrayCount(noSupervisorRows), 1);
  const elsewhere = testTodo('quiet-delivery-elsewhere', {
    origin: D1,
    quiet: true,
    supervision: { supervisor: MAIN, state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const elsewhereRows = assistantTrayRows([elsewhere], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const elsewhereRow = elsewhereRows.find((candidate) => candidate.id === 'quiet-delivery-elsewhere');
  assert.ok(elsewhereRow && elsewhereRow.bucket === 'needs' && elsewhereRow.uncounted === true);
  assert.equal(needsTrayCount(elsewhereRows), 0);
  const supervisorRows = assistantTrayRows([elsewhere], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const supervisorRow = supervisorRows.find((candidate) => candidate.id === 'quiet-delivery-elsewhere');
  assert.ok(supervisorRow && supervisorRow.bucket === 'needs' && supervisorRow.uncounted === false);
  assert.equal(needsTrayCount(supervisorRows), 1);
  const quietDecision = testTodo('quiet-decision', {
    origin: D1,
    quiet: true,
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const quietRows = assistantTrayRows([quietDecision], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const quietRow = quietRows.find((candidate) => candidate.id === 'quiet-decision');
  assert.ok(quietRow && quietRow.bucket === 'needs' && quietRow.uncounted === true);
  assert.equal(needsTrayCount(quietRows), 0);
});

test('a quiet parent with an independent held delivery carries its child and counts once', () => {
  const parent = testTodo('parent', {
    origin: D1,
    quiet: true,
    supervision: { supervisor: D1, state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const child = activeTodo('child', { part_of: 'parent' });
  const rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(rows.some((row) => row.id === 'child'), false);
  const parentRow = rows.find((row) => row.id === 'parent');
  assert.ok(parentRow && parentRow.bucket === 'needs' && parentRow.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
});

test('a quiet held delivery supervised by another conversation routes to its supervisor and does not hide its child', () => {
  const parent = testTodo('parent', {
    origin: D1,
    quiet: true,
    supervision: { supervisor: MAIN, state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const child = activeTodo('child', { part_of: 'parent' });
  const d1Rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Parent = d1Rows.find((row) => row.id === 'parent');
  const d1Child = d1Rows.find((row) => row.id === 'child');
  assert.ok(d1Parent && d1Parent.bucket === 'needs' && d1Parent.uncounted === true);
  assert.ok(d1Child && d1Child.bucket === 'needs' && d1Child.uncounted === false);
  assert.equal(needsTrayCount(d1Rows), 1);
  const mainRows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const mainParent = mainRows.find((row) => row.id === 'parent');
  assert.ok(mainParent && mainParent.bucket === 'needs' && mainParent.uncounted === false);
  assert.equal(mainRows.some((row) => row.id === 'child'), false);
  assert.equal(needsTrayCount(mainRows), 1);
});

test('a quiet held delivery handed from Main to D1 counts only in D1 and does not hide a Main child', () => {
  const parent = testTodo('handoff-parent', {
    origin: MAIN,
    quiet: true,
    supervision: { supervisor: D1, state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const mainOnly = assistantTrayRows([parent], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(needsTrayCount(mainOnly), 0);
  const mainChild = testTodo('main-child', {
    origin: MAIN,
    part_of: 'handoff-parent',
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const d1Child = activeTodo('d1-child', { part_of: 'handoff-parent' });
  const mainRows = assistantTrayRows([parent, mainChild], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const mainParent = mainRows.find((row) => row.id === 'handoff-parent');
  assert.ok(!mainParent || mainParent.uncounted === true);
  const mainChildRow = mainRows.find((row) => row.id === 'main-child');
  assert.ok(mainChildRow && mainChildRow.bucket === 'needs' && mainChildRow.uncounted === false);
  assert.equal(needsTrayCount(mainRows), 1);
  const d1Rows = assistantTrayRows([parent, d1Child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Parent = d1Rows.find((row) => row.id === 'handoff-parent');
  assert.ok(d1Parent && d1Parent.bucket === 'needs' && d1Parent.uncounted === false);
  assert.equal(d1Rows.some((row) => row.id === 'd1-child'), false);
  assert.equal(needsTrayCount(d1Rows), 1);
  const d1AllRows = assistantTrayRows([parent, mainChild, d1Child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1AllParent = d1AllRows.find((row) => row.id === 'handoff-parent');
  assert.ok(d1AllParent && d1AllParent.bucket === 'needs' && d1AllParent.uncounted === false);
  assert.equal(d1AllRows.some((row) => row.id === 'd1-child'), false);
  assert.equal(needsTrayCount(d1AllRows), 1);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(parent, MANAGER), D1), true);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(parent, MANAGER), MAIN), true);
});

test('a quiet held delivery handed from D1 to D2 counts only in D2 and does not hide a D1 child', () => {
  const parent = testTodo('handoff-d2', {
    origin: D1,
    quiet: true,
    supervision: { supervisor: 'd2', state: 'user_check', updated_at: AT, reviews: [{ at: AT, verdict: 'needs_user' }] },
    delivery: { state: 'pr', unblock: 'user' },
  });
  const d1Only = assistantTrayRows([parent], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1ParentOnly = d1Only.find((row) => row.id === 'handoff-d2');
  assert.ok(d1ParentOnly && d1ParentOnly.bucket === 'needs' && d1ParentOnly.uncounted === true);
  assert.equal(needsTrayCount(d1Only), 0);
  const child = activeTodo('handoff-child', { part_of: 'handoff-d2' });
  const d1Rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Parent = d1Rows.find((row) => row.id === 'handoff-d2');
  assert.ok(d1Parent && d1Parent.bucket === 'needs' && d1Parent.uncounted === true);
  const d1Child = d1Rows.find((row) => row.id === 'handoff-child');
  assert.ok(d1Child && d1Child.bucket === 'needs' && d1Child.uncounted === false);
  assert.equal(needsTrayCount(d1Rows), 1);
  const d2Rows = assistantTrayRows([parent, child], [], [], {}, [], MANAGER, GROUP, 'd2', MAIN, NOW);
  const d2Parent = d2Rows.find((row) => row.id === 'handoff-d2');
  assert.ok(d2Parent && d2Parent.bucket === 'needs' && d2Parent.uncounted === false);
  assert.equal(needsTrayCount(d2Rows), 1);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(parent, MANAGER), 'd2'), true);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(parent, MANAGER), D1), true);
});

test('a non-direct needs_you direction task counts only in its direction conversation', () => {  const direction = testTodo('direction-permission', {
    origin: D1,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_perm', linked_at: AT }],
  });
  const session = sessionRow('s_perm', { state: 'needs_you' });
  const request = new TrayRequest(MACHINE, 's_perm', 'perm-1', 'Allow Bash', NOW, false);
  const mainRows = assistantTrayRows([direction], [session], [], {}, [request], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(mainRows.some((row) => row.id === 'direction-permission'), false);
  assert.equal(needsTrayCount(mainRows), 0);
  const d1Rows = assistantTrayRows([direction], [session], [], {}, [request], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Row = d1Rows.find((row) => row.id === 'direction-permission');
  assert.ok(d1Row && d1Row.bucket === 'needs' && d1Row.uncounted === false);
  assert.equal(needsTrayCount(d1Rows), 1);
  assert.equal(needsTrayCount(mainRows) + needsTrayCount(d1Rows), 1);
});

test('a non-direct needs_you main-origin task stays in the main conversation', () => {
  const mainTask = testTodo('main-permission', {
    origin: MAIN,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_perm_main', linked_at: AT }],
  });
  const session = sessionRow('s_perm_main', { state: 'needs_you' });
  const request = new TrayRequest(MACHINE, 's_perm_main', 'perm-main', 'Allow Bash', NOW, false);
  const mainRows = assistantTrayRows([mainTask], [session], [], {}, [request], MANAGER, GROUP, MAIN, MAIN, NOW);
  const mainRow = mainRows.find((row) => row.id === 'main-permission');
  assert.ok(mainRow && mainRow.bucket === 'needs' && mainRow.uncounted === false);
  assert.equal(needsTrayCount(mainRows), 1);
});

test('a non-direct needs_you direction parent does not fold a main-origin child on the main surface', () => {
  const parent = testTodo('parent', {
    origin: D1,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_perm', linked_at: AT }],
  });
  const child = testTodo('child', {
    origin: MAIN,
    part_of: 'parent',
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const session = sessionRow('s_perm', { state: 'needs_you' });
  const request = new TrayRequest(MACHINE, 's_perm', 'perm-1', 'Allow Bash', NOW, false);
  const mainRows = assistantTrayRows([parent, child], [session], [], {}, [request], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(mainRows.some((row) => row.id === 'parent'), false);
  const mainChild = mainRows.find((row) => row.id === 'child');
  assert.ok(mainChild && mainChild.bucket === 'needs' && mainChild.uncounted === false);
  assert.equal(needsTrayCount(mainRows), 1);
  const d1Rows = assistantTrayRows([parent, child], [session], [], {}, [request], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Parent = d1Rows.find((row) => row.id === 'parent');
  assert.ok(d1Parent && d1Parent.bucket === 'needs' && d1Parent.uncounted === false);
  assert.equal(d1Rows.some((row) => row.id === 'child'), false);
  assert.equal(needsTrayCount(d1Rows), 1);
});

test('an unreadable view on a home-less role_pipeline task with ask decide falls back to the tray', () => {
  const unreadableView = { phase: 'needs_you', section: 'future_section', reason: 'agent_asks', rank: 0 };
  const raw = testTodo('unreadable-pipeline', {
    origin: '',
    view: unreadableView,
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT },
  });
  const todo = new TodoWorkspaceItem(raw, MANAGER);
  assert.equal(todo.hubView, undefined);
  assert.equal(rolePipelineDockOwnsCount(todo, false), false);
  const rows = assistantTrayRows([raw], [], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const row = rows.find((candidate) => candidate.id === 'unreadable-pipeline');
  assert.ok(row && row.bucket === 'needs' && row.uncounted === false);
  assert.equal(needsTrayCount(rows), 1);
  const incomplete = testTodo('incomplete-pipeline', {
    origin: '',
    view: { section: 'needs_you', reason: 'agent_asks', rank: 0 },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT },
  });
  assert.equal(new TodoWorkspaceItem(incomplete, MANAGER).hubView, undefined);
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(incomplete, MANAGER), false), false);
  const readable = testTodo('readable-pipeline', {
    origin: '',
    view: { phase: 'todo', section: 'todo', reason: 'rest', rank: 0 },
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT },
  });
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(readable, MANAGER), false), true);
  const verifyAsk = testTodo('unreadable-verify-pipeline', {
    origin: '',
    view: unreadableView,
    role_pipeline: pipelineSummary({ attention_state: 'owner_action_required', owner_action_required: true }),
    ask: { outcome: 'verify', verdict: 'Please verify', asked_at: AT },
  });
  assert.equal(rolePipelineDockOwnsCount(new TodoWorkspaceItem(verifyAsk, MANAGER), false), true);
});

test('a non-direct needs_you main-origin task linked to a direction conversation is conserved on Main', () => {
  const todo = testTodo('conv-linked', {
    origin: MAIN,
    conversation_id: D1,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_conv', linked_at: AT }],
  });
  const session = sessionRow('s_conv', { state: 'needs_you' });
  const mainRows = assistantTrayRows([todo], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const mainRow = mainRows.find((row) => row.id === 'conv-linked');
  assert.ok(mainRow && mainRow.bucket === 'needs' && mainRow.uncounted === false);
  assert.equal(needsTrayCount(mainRows), 1);
  const d1Rows = assistantTrayRows([todo], [session], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(d1Rows.some((row) => row.id === 'conv-linked'), false);
  assert.equal(needsTrayCount(d1Rows), 0);
  assert.equal(needsTrayCount(mainRows) + needsTrayCount(d1Rows), 1);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(todo, MANAGER), MAIN), true);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(todo, MANAGER), D1), false);
});

test('effective_direction_id takes precedence over direction_id for scope routing', () => {
  const routed = testTodo('effective-routed', {
    origin: MAIN,
    direction_id: D1,
    effective_direction_id: 'd2',
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_eff_routed', linked_at: AT }],
  });
  const routedSession = sessionRow('s_eff_routed', { state: 'needs_you' });
  const mainRows = assistantTrayRows([routed], [routedSession], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(mainRows.some((row) => row.id === 'effective-routed'), false);
  assert.equal(needsTrayCount(mainRows), 0);
  const d2Rows = assistantTrayRows([routed], [routedSession], [], {}, [], MANAGER, GROUP, 'd2', MAIN, NOW);
  const d2Row = d2Rows.find((row) => row.id === 'effective-routed');
  assert.ok(d2Row && d2Row.bucket === 'needs' && d2Row.uncounted === false);
  assert.equal(needsTrayCount(d2Rows), 1);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(routed, MANAGER), 'd2'), true);
  const inMain = testTodo('effective-main', {
    origin: MAIN,
    direction_id: D1,
    effective_direction_id: MAIN,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_eff_main', linked_at: AT }],
  });
  const inMainSession = sessionRow('s_eff_main', { state: 'needs_you' });
  const inMainRows = assistantTrayRows([inMain], [inMainSession], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const inMainRow = inMainRows.find((row) => row.id === 'effective-main');
  assert.ok(inMainRow && inMainRow.bucket === 'needs' && inMainRow.uncounted === false);
  assert.equal(needsTrayCount(inMainRows), 1);
  assert.equal(todoBelongsToConversation(new TodoWorkspaceItem(inMain, MANAGER), MAIN), true);
});

test('a non-direct needs_you main-origin parent attributed to D1 folds its D1 child and counts once', () => {
  const parent = testTodo('parent-d1', {
    origin: MAIN,
    direction_id: D1,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_parent_d1', linked_at: AT }],
  });
  const session = sessionRow('s_parent_d1', { state: 'needs_you' });
  const d1Child = activeTodo('child-d1', { part_of: 'parent-d1' });
  const d1Rows = assistantTrayRows([parent, d1Child], [session], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  const d1Parent = d1Rows.find((row) => row.id === 'parent-d1');
  assert.ok(d1Parent && d1Parent.bucket === 'needs' && d1Parent.uncounted === false);
  assert.equal(d1Rows.some((row) => row.id === 'child-d1'), false);
  assert.equal(needsTrayCount(d1Rows), 1);
  const mainOnly = assistantTrayRows([parent], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(mainOnly.some((row) => row.id === 'parent-d1'), false);
  assert.equal(needsTrayCount(mainOnly), 0);
  const mainChild = testTodo('main-child-under-d1-parent', {
    origin: MAIN,
    part_of: 'parent-d1',
    supervision: needsUser(),
    ask: { outcome: 'decide', verdict: 'Choose', asked_at: AT, question: 'Choose one' },
  });
  const mainRows = assistantTrayRows([parent, mainChild], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  assert.equal(mainRows.some((row) => row.id === 'parent-d1'), false);
  const mainChildRow = mainRows.find((row) => row.id === 'main-child-under-d1-parent');
  assert.ok(mainChildRow && mainChildRow.bucket === 'needs' && mainChildRow.uncounted === false);
  assert.equal(needsTrayCount(mainRows), 1);
});

test('a non-direct needs_you main-origin parent attributed to D2 does not hide its D1 child', () => {
  const parent = testTodo('parent-d2', {
    origin: MAIN,
    direction_id: 'd2',
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_parent_d2', linked_at: AT }],
  });
  const session = sessionRow('s_parent_d2', { state: 'needs_you' });
  const child = activeTodo('child-under-d2', { part_of: 'parent-d2' });
  const d1Rows = assistantTrayRows([parent, child], [session], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(d1Rows.some((row) => row.id === 'parent-d2'), false);
  const childRow = d1Rows.find((row) => row.id === 'child-under-d2');
  assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false);
  assert.equal(needsTrayCount(d1Rows), 1);
});

test('a non-direct needs_you pure Main parent counts on Main and folds its D1 child', () => {
  const parent = testTodo('parent-pure-main', {
    origin: MAIN,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_pure_main', linked_at: AT }],
  });
  const session = sessionRow('s_pure_main', { state: 'needs_you' });
  const d1Child = activeTodo('child-pure-main', { part_of: 'parent-pure-main' });
  const mainRows = assistantTrayRows([parent, d1Child], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
  const mainParent = mainRows.find((row) => row.id === 'parent-pure-main');
  assert.ok(mainParent && mainParent.bucket === 'needs' && mainParent.uncounted === false);
  assert.equal(mainRows.some((row) => row.id === 'child-pure-main'), false);
  assert.equal(needsTrayCount(mainRows), 1);
  const d1Rows = assistantTrayRows([parent, d1Child], [session], [], {}, [], MANAGER, GROUP, D1, MAIN, NOW);
  assert.equal(d1Rows.some((row) => row.id === 'parent-pure-main'), false);
  assert.equal(d1Rows.some((row) => row.id === 'child-pure-main'), false);
  assert.equal(needsTrayCount(d1Rows), 0);
});

test('every non-empty scope home belongs to its own conversation and comparisons trim whitespace', () => {
  const cases = [
    { todo: testTodo('scope-effective', { origin: ' origin-a ', direction_id: ' direction-b ', effective_direction_id: ' effective-c ' }), home: 'effective-c' },
    { todo: testTodo('scope-direction', { origin: ' origin-a ', direction_id: ' direction-b ' }), home: 'direction-b' },
    { todo: testTodo('scope-origin', { origin: ' origin-a ' }), home: 'origin-a' },
    { todo: testTodo('scope-supervisor', { origin: '', supervision: { supervisor: ' supervisor-d ' } }), home: 'supervisor-d' },
    { todo: testTodo('todo_ask_scope', { origin: '', ask: { ask_conversation: ' ask-e ' } }), home: 'ask-e' },
  ];
  for (const entry of cases) {
    const todo = new TodoWorkspaceItem(entry.todo, MANAGER);
    assert.equal(todoBelongsToConversation(todo, entry.home), true, entry.todo.id);
    assert.equal(todoBelongsToConversation(todo, ' ' + entry.home + ' '), true, entry.todo.id + ' padded');
    assert.equal(todoBelongsToConversation(todo, 'other-conversation'), false, entry.todo.id + ' other');
  }
  const askNoConversation = new TodoWorkspaceItem(testTodo('todo_ask_no_conv', { origin: '', ask: {} }), MANAGER);
  assert.equal(todoBelongsToConversation(askNoConversation, 'other-conversation'), false);
  const emptyScope = new TodoWorkspaceItem(testTodo('empty-scope', { origin: '   ' }), MANAGER);
  assert.equal(todoBelongsToConversation(emptyScope, 'main'), false);
});

function needsYouTask(id, overrides = {}) {
  return testTodo(id, {
    origin: MAIN,
    view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
    agents: [{ machine_id: MACHINE, session_id: 's_' + id, linked_at: AT }],
    ...overrides,
  });
}

function d1Membership(kind, id) {
  if (kind === 'card') {
    return { items: [{ id: 'card-' + id, kind: 'task', ref: id, at: AT }], plans: {} };
  }
  if (kind === 'plan_slot') {
    return { items: [], plans: { p: { id: 'p', conversation: D1, state: 'started', tasks: [{ todo_id: id }] } } };
  }
  return { items: [], plans: {} };
}

function surfaceNeedsCounts(todo, options = {}) {
  const session = sessionRow('s_' + todo.id, { state: 'needs_you' });
  const requests = options.nonDirectReq
    ? [new TrayRequest(MACHINE, 's_' + todo.id, 'perm-' + todo.id, 'Allow Bash', NOW, false)]
    : [];
  const membership = d1Membership(options.membership || 'none', todo.id);
  const count = (conversation, items, plans) =>
    needsTrayCount(assistantTrayRows([todo], [session], items, plans, requests, MANAGER, GROUP, conversation, MAIN, NOW));
  return {
    main: count(MAIN, [], {}),
    d1: count(D1, membership.items, membership.plans),
    d2: count('d2', [], {}),
  };
}

test('a main-origin direction-linked task with a D1 card or plan slot is conserved on Main', () => {
  for (const membership of ['card', 'plan_slot', 'card_and_plan_slot']) {
    for (const nonDirectReq of [false, true]) {
      const id = 'p1-' + membership + (nonDirectReq ? '-req' : '-none');
      const todo = needsYouTask(id, { origin: MAIN, conversation_id: D1 });
      const session = sessionRow('s_' + id, { state: 'needs_you' });
      const requests = nonDirectReq
        ? [new TrayRequest(MACHINE, 's_' + id, 'perm-' + id, 'Allow Bash', NOW, false)]
        : [];
      const items = membership === 'plan_slot'
        ? []
        : [{ id: 'card-' + id, kind: 'task', ref: id, at: AT }];
      const plans = membership === 'card'
        ? {}
        : { p: { id: 'p', conversation: D1, state: 'started', tasks: [{ todo_id: id }] } };
      const mainRows = assistantTrayRows([todo], [session], [], {}, requests, MANAGER, GROUP, MAIN, MAIN, NOW);
      const d1Rows = assistantTrayRows([todo], [session], items, plans, requests, MANAGER, GROUP, D1, MAIN, NOW);
      const label = membership + (nonDirectReq ? ' with non-direct request' : ' without request');
      const mainRow = mainRows.find((row) => row.id === id);
      assert.ok(mainRow && mainRow.bucket === 'needs' && mainRow.uncounted === false, label + ' Main row');
      assert.equal(needsTrayCount(mainRows), 1, label + ' Main count');
      assert.equal(d1Rows.some((row) => row.id === id), false, label + ' D1 row');
      assert.equal(needsTrayCount(d1Rows), 0, label + ' D1 count');
      assert.equal(needsTrayCount(mainRows) + needsTrayCount(d1Rows), 1, label + ' total');
    }
  }
});

test('stale direction fields and supervisor links count the task on one surface only', () => {
  const cases = [
    { id: 'p2-eff-main', overrides: { origin: MAIN, direction_id: D1, effective_direction_id: MAIN }, expected: { main: 1, d1: 0, d2: 0 } },
    { id: 'p2-eff-d2', overrides: { origin: MAIN, direction_id: D1, effective_direction_id: 'd2' }, expected: { main: 0, d1: 0, d2: 1 } },
    { id: 'p2-origin-d1-eff-main', overrides: { origin: D1, effective_direction_id: MAIN }, expected: { main: 1, d1: 0, d2: 0 } },
    { id: 'p2-supervisor-d1', overrides: { origin: MAIN, supervision: { supervisor: D1 } }, expected: { main: 1, d1: 0, d2: 0 } },
  ];
  for (const entry of cases) {
    for (const nonDirectReq of [false, true]) {
      const todo = needsYouTask(entry.id + (nonDirectReq ? '-req' : ''), entry.overrides);
      const counts = surfaceNeedsCounts(todo, { nonDirectReq });
      const label = entry.id + (nonDirectReq ? ' with non-direct request' : ' without request');
      assert.equal(counts.main, entry.expected.main, label + ' Main');
      assert.equal(counts.d1, entry.expected.d1, label + ' D1');
      assert.equal(counts.d2, entry.expected.d2, label + ' D2');
      assert.equal(counts.main + counts.d1 + counts.d2, 1, label + ' total');
    }
  }
});

test('a home-less needs-you task with a D1 card or plan slot is conserved on Main', () => {
  for (const membership of ['card', 'plan_slot', 'card_and_plan_slot']) {
    for (const nonDirectReq of [false, true]) {
      const id = 'homeless-' + membership + (nonDirectReq ? '-req' : '-none');
      const todo = needsYouTask(id, { origin: '' });
      const session = sessionRow('s_' + id, { state: 'needs_you' });
      const requests = nonDirectReq
        ? [new TrayRequest(MACHINE, 's_' + id, 'perm-' + id, 'Allow Bash', NOW, false)]
        : [];
      const items = membership === 'plan_slot'
        ? []
        : [{ id: 'card-' + id, kind: 'task', ref: id, at: AT }];
      const plans = membership === 'card'
        ? {}
        : { p: { id: 'p', conversation: D1, state: 'started', tasks: [{ todo_id: id }] } };
      const mainRows = assistantTrayRows([todo], [session], [], {}, requests, MANAGER, GROUP, MAIN, MAIN, NOW);
      const d1Rows = assistantTrayRows([todo], [session], items, plans, requests, MANAGER, GROUP, D1, MAIN, NOW);
      const d2Rows = assistantTrayRows([todo], [session], [], {}, requests, MANAGER, GROUP, 'd2', MAIN, NOW);
      const label = membership + (nonDirectReq ? ' with non-direct request' : ' without request');
      assert.equal(needsTrayCount(mainRows), 1, label + ' Main');
      assert.equal(needsTrayCount(d1Rows), 0, label + ' D1');
      assert.equal(needsTrayCount(d2Rows), 0, label + ' D2');
      assert.equal(needsTrayCount(mainRows) + needsTrayCount(d1Rows) + needsTrayCount(d2Rows), 1, label + ' total');
    }
  }
});

test('a D2-routed parent with a D1 card or slot and non-direct request does not hide its D1 child', () => {
  for (const membership of ['card', 'plan_slot']) {
    const parentId = 'parent-p1-' + membership;
    const childId = 'child-p1-' + membership;
    const parent = needsYouTask(parentId, {
      origin: MAIN,
      direction_id: D1,
      effective_direction_id: 'd2',
    });
    const child = activeTodo(childId, { part_of: parentId });
    const session = sessionRow('s_' + parentId, { state: 'needs_you' });
    const request = new TrayRequest(MACHINE, 's_' + parentId, 'perm-' + parentId, 'Allow Bash', NOW, false);
    const membershipInput = d1Membership(membership, parentId);
    const d1Rows = assistantTrayRows([parent, child], [session], membershipInput.items, membershipInput.plans, [request], MANAGER, GROUP, D1, MAIN, NOW);
    assert.equal(d1Rows.some((row) => row.id === parentId), false, membership + ' D1 parent row');
    const childRow = d1Rows.find((row) => row.id === childId);
    assert.ok(childRow && childRow.bucket === 'needs' && childRow.uncounted === false, membership + ' D1 child row');
    assert.equal(needsTrayCount(d1Rows), 1, membership + ' D1 count');
  }
});

test('a Main-carried parent folds its D1 child and stays conserved across Main and D1', () => {
  const cases = [
    { name: 'conversation-linked-card', overrides: { origin: MAIN, conversation_id: D1 }, membership: 'card' },
    { name: 'conversation-linked-slot', overrides: { origin: MAIN, conversation_id: D1 }, membership: 'plan_slot' },
    { name: 'origin-d1-effective-main', overrides: { origin: D1, effective_direction_id: MAIN }, membership: 'none' },
  ];
  for (const entry of cases) {
    const parentId = 'parent-p1-main-' + entry.name;
    const childId = 'child-p1-main-' + entry.name;
    const parent = needsYouTask(parentId, entry.overrides);
    const child = activeTodo(childId, { part_of: parentId });
    const session = sessionRow('s_' + parentId, { state: 'needs_you' });
    const membershipInput = d1Membership(entry.membership, parentId);
    const mainRows = assistantTrayRows([parent, child], [session], [], {}, [], MANAGER, GROUP, MAIN, MAIN, NOW);
    const d1Rows = assistantTrayRows([parent, child], [session], membershipInput.items, membershipInput.plans, [], MANAGER, GROUP, D1, MAIN, NOW);
    const mainParent = mainRows.find((row) => row.id === parentId);
    assert.ok(mainParent && mainParent.bucket === 'needs' && mainParent.uncounted === false, entry.name + ' Main parent');
    assert.equal(mainRows.some((row) => row.id === childId), false, entry.name + ' Main child folded');
    assert.equal(needsTrayCount(mainRows), 1, entry.name + ' Main count');
    assert.equal(d1Rows.some((row) => row.id === parentId), false, entry.name + ' D1 parent');
    assert.equal(d1Rows.some((row) => row.id === childId), false, entry.name + ' D1 child');
    assert.equal(needsTrayCount(d1Rows), 0, entry.name + ' D1 count');
    assert.equal(needsTrayCount(mainRows) + needsTrayCount(d1Rows), 1, entry.name + ' total');
  }
});

test('live cross-surface conservation holds across scope fields and D1 memberships', () => {
  const surfaces = [MAIN, D1, 'd2'];
  const origins = ['', MAIN, D1, 'd2'];
  const directions = ['', MAIN, D1, 'd2'];
  const effectives = ['', MAIN, D1, 'd2'];
  const conversations = ['', D1];
  const supervisors = ['', MAIN, D1, 'd2'];
  const memberships = ['none', 'card', 'plan_slot'];
  let cases = 0;
  for (const origin of origins) {
    for (const direction_id of directions) {
      for (const effective_direction_id of effectives) {
        for (const conversation_id of conversations) {
          for (const supervisor of supervisors) {
            for (const membership of memberships) {
              for (const nonDirectReq of [false, true]) {
                cases++;
                const id = 'grid-' + cases;
                const raw = {
                  id,
                  manager: MANAGER,
                  title: 'Grid ' + cases,
                  origin,
                  direction_id,
                  effective_direction_id,
                  conversation_id,
                  created_at: AT,
                  updated_at: AT,
                  view: { phase: 'needs_you', section: 'needs_you', reason: 'agent_asks', rank: 0 },
                  agents: [{ machine_id: MACHINE, session_id: 's_' + id, linked_at: AT }],
                };
                if (supervisor) raw.supervision = { supervisor };
                const session = sessionRow('s_' + id, { state: 'needs_you' });
                const requests = nonDirectReq
                  ? [new TrayRequest(MACHINE, 's_' + id, 'req-' + id, 'Allow Bash', NOW, false)]
                  : [];
                const membershipInput = d1Membership(membership, id);
                const counts = {};
                for (const surface of surfaces) {
                  const items = surface === D1 ? membershipInput.items : [];
                  const plans = surface === D1 ? membershipInput.plans : {};
                  counts[surface] = needsTrayCount(
                    assistantTrayRows([raw], [session], items, plans, requests, MANAGER, GROUP, surface, MAIN, NOW)
                  );
                }
                const expectedHome = (effective_direction_id || direction_id || origin || supervisor || '').trim() || MAIN;
                const total = counts[MAIN] + counts[D1] + counts['d2'];
                const label = JSON.stringify({ origin, direction_id, effective_direction_id, conversation_id, supervisor, membership, nonDirectReq });
                assert.equal(total, 1, 'conservation ' + label + ' ' + JSON.stringify(counts));
                for (const surface of surfaces) {
                  assert.equal(counts[surface], surface === expectedHome ? 1 : 0, 'surface ' + surface + ' ' + label + ' ' + JSON.stringify(counts));
                }
              }
            }
          }
        }
      }
    }
  }
  assert.ok(cases >= 2000, 'grid size ' + cases);
});
