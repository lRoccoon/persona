// Wave 1 (runtime coverage audit B1): driver.listHistory for the Antigravity CLI (`agy`) and the Antigravity
// Desktop companion (`antigravity-desktop`). All fixtures are synthetic temp directories and fake node RPCs;
// no real Antigravity binary, account or conversation is touched.
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { createDesktopRuntime } from '../lib/desktop.js'
import { historyMs } from '../lib/history.js'

const DAY = 86_400_000
const NOW = Date.parse('2026-12-06T12:00:00Z')
const iso = (ms) => new Date(ms).toISOString()
// Deterministic synthetic UUIDs of the form the Antigravity readers accept.
const U = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`

function writeTranscript(root, id, ageDays) {
  const logs = join(root, 'brain', id, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript.jsonl')
  const at = NOW - ageDays * DAY
  writeFileSync(file, JSON.stringify({
    step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: iso(at), content: 'synthetic step',
  }) + '\n')
  utimesSync(file, new Date(at), new Date(at))
  return file
}

async function startAgy(t, home, agyDir, extra = {}) {
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: n.path, log: () => {},
    runtime: 'agy', launcher: 'agy', prefix: 'agy-', ...extra,
  })
  t.after(async () => { await runtime.stop() })
  runtime.start()
  await n.ready
  return { n, runtime }
}

async function startDesktop(t, dir, extra = {}) {
  const n = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir, socketPath: n.path, refreshMs: 0, pollMs: 25, workingPollMs: 1000,
    log: () => {}, discover: async () => null, call: async () => ({ trajectorySummaries: {} }), ...extra,
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  return { n, runtime }
}

// ---- agy (Antigravity CLI) ----

test('agy declares caps.history and pages the full disk catalog in the window with real timestamps', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeTranscript(agyDir, U(1), 2)    // newest
  writeTranscript(agyDir, U(2), 6)
  writeTranscript(agyDir, U(3), 30)
  writeTranscript(agyDir, U(4), 100)  // beyond the live 7d/80 window
  writeTranscript(agyDir, U(5), -10)  // future row: outside until
  const { n } = await startAgy(t, home, agyDir)
  assert.equal(n.hello.caps?.history, true, 'the hello must advertise caps.history once listHistory exists')

  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 120 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.deepEqual(page.rows.map((r) => r.session_id), ['agy-' + U(1), 'agy-' + U(2), 'agy-' + U(3), 'agy-' + U(4)],
    'full disk catalog windowed newest-first; the future row is excluded')
  assert.equal(page.complete, true)
  const byId = Object.fromEntries(page.rows.map((r) => [r.session_id, r]))
  assert.equal(byId['agy-' + U(3)].updated_at, iso(NOW - 30 * DAY), 'real transcript mtime survives')
  assert.equal(byId['agy-' + U(4)].updated_at, iso(NOW - 100 * DAY))
  assert.equal(byId['agy-' + U(1)].status, 'offline')
})

test('agy history pages with a cursor and clamps the limit through the shared helper', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-page-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  for (let i = 1; i <= 5; i++) writeTranscript(agyDir, U(10 + i), i) // U11 newest (1d) … U15 oldest (5d)
  const { n } = await startAgy(t, home, agyDir)
  const params = { since: iso(NOW - 30 * DAY), until: iso(NOW), limit: 2 }
  const first = await n.peer.call('sessions.history', params)
  assert.deepEqual(first.rows.map((r) => r.session_id), ['agy-' + U(11), 'agy-' + U(12)])
  assert.ok(first.next_cursor, 'a cursor is returned when more rows exist')
  const second = await n.peer.call('sessions.history', { ...params, cursor: first.next_cursor })
  assert.deepEqual(second.rows.map((r) => r.session_id), ['agy-' + U(13), 'agy-' + U(14)])
  const third = await n.peer.call('sessions.history', { ...params, cursor: second.next_cursor })
  assert.deepEqual(third.rows.map((r) => r.session_id), ['agy-' + U(15)])
  assert.equal(third.next_cursor, '')
})

test('agy history marks Persona-closed/archived and assistant conversations', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-arch-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  const id = U(21)
  writeTranscript(agyDir, id, 3)
  // The runtime's persisted Persona session state (schema enforced by lib/session-state.js).
  const stateDir = join(agyDir, 'brain', id)
  writeFileSync(join(stateDir, '.persona-session.json'), JSON.stringify({
    version: 1, raw_id: id, runtime: 'agy', launcher: 'agy', prefix: 'agy-',
    created_at: NOW - 4 * DAY, cwd: join(home, '.persona', 'assistant'),
    awaiting_first_message: false, assistant: true, deferred: false, closed: true,
  }) + '\n')
  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW + DAY) })
  const row = page.rows.find((r) => r.session_id === 'agy-' + id)
  assert.ok(row, 'the archived conversation is listed by history')
  assert.equal(row.archived, true)
  assert.equal(row.assistant, true)
  assert.equal(row.updated_at, iso(NOW - 3 * DAY), 'transcript mtime is the row time, not the state write')
})

test('agy history reports complete=false when the brain catalog cannot be read', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-fail-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(join(agyDir, 'brain'), 'not a directory') // ENOTDIR on readdir
  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW) })
  assert.equal(page.complete, false, 'a failed catalog scan must not claim a complete window')
  assert.deepEqual(page.rows, [])
})

// ---- antigravity-desktop ----

test('antigravity-desktop declares caps.history and pages the disk catalog with real timestamps', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeTranscript(dir, U(1), 2)
  writeTranscript(dir, U(2), 6)
  writeTranscript(dir, U(3), 30)
  writeTranscript(dir, U(4), 100)
  writeTranscript(dir, U(5), -10)
  const { n } = await startDesktop(t, dir)
  assert.equal(n.hello.caps?.history, true)
  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 120 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.deepEqual(page.rows.map((r) => r.session_id), ['desktop-agy-' + U(1), 'desktop-agy-' + U(2), 'desktop-agy-' + U(3), 'desktop-agy-' + U(4)])
  assert.equal(page.complete, true)
  const byId = Object.fromEntries(page.rows.map((r) => [r.session_id, r]))
  assert.equal(byId['desktop-agy-' + U(3)].updated_at, iso(NOW - 30 * DAY))
  assert.equal(byId['desktop-agy-' + U(4)].updated_at, iso(NOW - 100 * DAY))
  assert.equal(byId['desktop-agy-' + U(1)].agent_label, 'Antigravity Desktop')
})

test('antigravity-desktop history pages with a cursor', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-page-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (let i = 1; i <= 5; i++) writeTranscript(dir, U(30 + i), i)
  const { n } = await startDesktop(t, dir)
  const params = { since: iso(NOW - 30 * DAY), until: iso(NOW), limit: 2 }
  const first = await n.peer.call('sessions.history', params)
  assert.deepEqual(first.rows.map((r) => r.session_id), ['desktop-agy-' + U(31), 'desktop-agy-' + U(32)])
  const second = await n.peer.call('sessions.history', { ...params, cursor: first.next_cursor })
  assert.deepEqual(second.rows.map((r) => r.session_id), ['desktop-agy-' + U(33), 'desktop-agy-' + U(34)])
  const third = await n.peer.call('sessions.history', { ...params, cursor: second.next_cursor })
  assert.deepEqual(third.rows.map((r) => r.session_id), ['desktop-agy-' + U(35)])
})

test('antigravity-desktop history includes hub-archived conversations with archived:true and hub titles', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-arch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = U(41)
  writeTranscript(dir, id, 3)
  const listCalls = []
  // The fake Desktop returns the archived conversation with its annotation for both the live list's
  // includeArchived:false request (the real API still marks it, which is how listSessions excludes it) and the
  // history scan's includeArchived:true request.
  const conversationCall = async (hub, method, body) => {
    if (method === 'ListConversations') {
      listCalls.push(body?.includeArchived === true)
      return {
        conversations: [{
          id,
          annotations: { archived: true, title: 'Archived desktop chat' },
          state: { runState: 'RUN_STATE_IDLE', updateTime: iso(NOW - 3 * DAY) },
          metadata: { createTime: iso(NOW - 4 * DAY) },
        }],
        nextPageToken: '',
      }
    }
    return {}
  }
  const call = async (hub, method) => method === 'GetAllCascadeTrajectories'
    ? { trajectorySummaries: { [id]: { lastModifiedTime: iso(NOW - 3 * DAY), createdTime: iso(NOW - 4 * DAY) } } }
    : {}
  const { n } = await startDesktop(t, dir, {
    discover: async () => ({ httpPort: 1, csrfToken: 'synthetic-token', dir }),
    conversationCall, call,
  })
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 60 * DAY), until: iso(NOW + DAY) })
  const row = page.rows.find((r) => r.session_id === 'desktop-agy-' + id)
  assert.ok(row, 'the hub-archived conversation is listed by history')
  assert.equal(row.archived, true)
  assert.equal(row.title, 'Archived desktop chat')
  assert.equal(page.complete, true)
  assert.ok(listCalls.at(-1) === true, 'the history enrichment asks ListConversations with includeArchived:true')
  // The live list still hides the archived conversation (its existing behavior is unchanged).
  await waitUntil('initial runtime.sessions push', () => n.last('runtime.sessions'), 3000)
  const live = n.last('runtime.sessions')?.sessions ?? []
  assert.ok(!live.some((r) => r.session_id === 'desktop-agy-' + id), 'listSessions keeps excluding archived rows')
})

test('antigravity-desktop history reports complete=false when the brain catalog cannot be read', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-fail-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'brain'), 'not a directory')
  const { n } = await startDesktop(t, dir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW) })
  assert.equal(page.complete, false)
  assert.deepEqual(page.rows, [])
})

test('historyMs rejects Go zero times including the space form V8 mis-parses as 2001 and trims whitespace', () => {
  // The exact value conversation_summaries.db stores for a 0-step session. Raw Date.parse on V8
  // returns 978307200000 (2001-01-01T00:00:00Z); historyMs must treat it as missing.
  for (const zero of [
    '0001-01-01 00:00:00+00:00',
    ' 0001-01-01 00:00:00+00:00',
    '0001-01-01T00:00:00Z',
    '0000-12-31T00:00:00Z',
    '   ',
    '',
  ]) {
    assert.equal(historyMs(zero), 0, `zero/blank timestamp ${JSON.stringify(zero)} must normalize to 0`)
  }
  // A real recent timestamp survives, including surrounding whitespace.
  const real = '2026-12-07T08:00:00.000Z'
  assert.equal(historyMs(real), Date.parse(real))
  assert.equal(historyMs(`  ${real}\n`), Date.parse(real))
  // Date and number inputs keep their existing contract.
  assert.equal(historyMs(new Date(real)), Date.parse(real))
  assert.equal(historyMs(Date.parse(real)), Date.parse(real))
  assert.equal(historyMs(Number.NaN), 0)
})
