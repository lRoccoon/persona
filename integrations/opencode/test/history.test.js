// Wave 2 (#24036): driver.listHistory for the opencode companion and the in-process plugin host.
// Every database is an in-memory synthetic SQLite catalog; no real opencode data or home directory is read.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { createOpencodeHost } from '../lib/opencode.js'

const NOW = Date.now()
const DAY = 24 * 60 * 60 * 1000

/** Minimal opencode 1.x catalog: session/message/part with the columns the companion reads. */
function fakeV1Catalog() {
  const db = new DatabaseSync(':memory:')
  db.exec(`
    create table session (
      id text primary key, parent_id text, directory text not null, title text, model text, revert text,
      time_created integer not null, time_updated integer not null, time_archived integer
    );
    create table message (
      id text primary key, session_id text not null, time_created integer not null, time_updated integer not null, data text not null
    );
    create table part (
      id text primary key, message_id text not null, session_id text not null,
      time_created integer not null, time_updated integer not null, data text not null
    );
  `)
  const insert = db.prepare(
    'insert into session (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)',
  )
  return {
    db,
    session(id, o = {}) {
      insert.run(
        id, o.parent ?? null, o.directory ?? '/work/app', o.title ?? `Session ${id}`, o.model ?? null, o.revert ?? null,
        o.created ?? NOW - DAY, o.updated ?? NOW, o.archived ?? null,
      )
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

/** Minimal opencode 2.x catalog: session_v2/session_message with the columns both hosts read. */
function fakeV2Catalog() {
  const db = new DatabaseSync(':memory:')
  db.exec(`
    create table session_v2 (
      id text primary key, parent_id text, directory text not null, title text, model text, revert text,
      time_created integer not null, time_updated integer not null, time_idle integer, time_busy integer, time_archived integer
    );
    create table session_message (
      id text primary key, session_id text not null, type text not null, seq integer not null,
      time_created integer not null, time_updated integer not null, data text not null
    );
  `)
  const insert = db.prepare(
    'insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_idle, time_busy, time_archived) values (?,?,?,?,?,?,?,?,?,?,?)',
  )
  return {
    db,
    session(id, o = {}) {
      insert.run(
        id, o.parent ?? null, o.directory ?? '/work/app', o.title ?? `Session ${id}`, o.model ?? null, o.revert ?? null,
        o.created ?? NOW - DAY, o.updated ?? NOW, o.timeIdle ?? null, o.timeBusy ?? null, o.archived ?? null,
      )
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

// A stand-in ACP event emitter: history tests never spawn the opencode binary.
function fakeAcp() {
  const acp = new EventEmitter()
  acp.stop = async () => {}
  return acp
}

async function startCompanion(t, options) {
  const n = await startFakeNode(t)
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/synthetic/home',
    log: () => {},
    acp: fakeAcp(),
    discoverModels: async () => [],
    ...options,
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready
  return { n, companion }
}

test('opencode companion history lists the full uncapped v1 catalog with real timestamps and archived rows', async (t) => {
  const cat = fakeV1Catalog()
  // More than the live list's 80-session window: every root must still reach history.
  for (let i = 0; i < 85; i++) {
    cat.session(`cap_${String(i).padStart(3, '0')}`, {
      title: `Capped window session ${i}`,
      updated: NOW - i * 60_000,
      created: NOW - i * 60_000 - 1000,
    })
  }
  const oldUpdated = NOW - 40 * DAY
  cat.session('old_session', { title: 'Thirty-plus days old', updated: oldUpdated, created: oldUpdated - 1000 })
  const archivedUpdated = NOW - 2 * DAY
  cat.session('archived_session', {
    title: 'Archived conversation', updated: archivedUpdated, created: archivedUpdated - 1000, archived: NOW - DAY,
  })
  cat.session('child_session', { parent: 'cap_000', title: 'Subagent thread', updated: NOW - 1000 })

  const { n } = await startCompanion(t, { openDb: cat.openDb })
  assert.equal(n.hello.caps.history, true, 'listHistory must declare caps.history')

  const res = await n.peer.call('sessions.history', { since: new Date(NOW - 45 * DAY).toISOString(), limit: 500 })
  assert.equal(res.complete, true)
  const ids = res.rows.map((r) => r.session_id)
  assert.equal(ids.length, 87, '85 recent roots plus the old and archived roots; the child is excluded')
  assert.ok(!ids.includes('child_session'), 'parent_id rows are subagent threads, not root sessions')
  assert.ok(ids.includes('old_session') && ids.includes('archived_session'))

  const old = res.rows.find((r) => r.session_id === 'old_session')
  assert.equal(old.updated_at, new Date(oldUpdated).toISOString(), 'persisted time_updated is preserved, not read time')
  assert.equal(old.started_at, new Date(oldUpdated - 1000).toISOString())
  assert.equal(old.cwd, '/work/app')
  assert.equal(old.space_kind, 'opencode')

  const archived = res.rows.find((r) => r.session_id === 'archived_session')
  assert.equal(archived.archived, true, 'time_archived maps to archived:true')
  assert.equal(archived.updated_at, new Date(archivedUpdated).toISOString())

  // Newest-first ordering by the real persisted time.
  const times = res.rows.map((r) => Date.parse(r.updated_at))
  for (let i = 1; i < times.length; i++) assert.ok(times[i - 1] >= times[i], 'rows are newest first')
})

test('opencode companion history honors since/until and pages with cursor without duplicates', async (t) => {
  const cat = fakeV1Catalog()
  const base = NOW - 60_000
  for (let i = 0; i < 25; i++) {
    const at = base - i * 1000
    cat.session(`page_${String(i).padStart(2, '0')}`, { title: `Page ${i}`, updated: at, created: at })
  }
  const { n } = await startCompanion(t, { openDb: cat.openDb })

  // Window filter: only the four newest rows (i=0..3) are at or after base-3500ms.
  const windowed = await n.peer.call('sessions.history', {
    since: new Date(base - 3500).toISOString(),
    until: new Date(NOW + DAY).toISOString(),
    limit: 50,
  })
  assert.deepEqual(windowed.rows.map((r) => r.session_id), ['page_00', 'page_01', 'page_02', 'page_03'])

  // Cursor paging with limit 10 across the whole catalog.
  const collected = []
  let cursor
  let pages = 0
  for (;;) {
    const page = await n.peer.call('sessions.history', {
      since: new Date(NOW - 40 * DAY).toISOString(),
      limit: 10,
      ...(cursor ? { cursor } : {}),
    })
    pages++
    collected.push(...page.rows.map((r) => r.session_id))
    if (!page.next_cursor) break
    cursor = page.next_cursor
    assert.ok(pages <= 10, 'paging must terminate')
  }
  assert.equal(pages, 3, '25 rows at limit 10 take three pages')
  assert.equal(collected.length, 25)
  assert.equal(new Set(collected).size, 25, 'cursor pages never repeat a session')
  assert.deepEqual(collected.slice(0, 5), ['page_00', 'page_01', 'page_02', 'page_03', 'page_04'], 'order stays newest first')
})

test('opencode companion history reports complete:false when the database cannot be opened', async (t) => {
  const n = await startFakeNode(t)
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    home: '/synthetic/home',
    log: () => {},
    acp: fakeAcp(),
    discoverModels: async () => [],
    openDb: async () => { throw new Error('synthetic: database missing') },
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready
  assert.equal(n.hello.caps.history, true)
  const res = await n.peer.call('sessions.history', { since: new Date(NOW - DAY).toISOString() })
  assert.deepEqual(res.rows, [])
  assert.equal(res.complete, false, 'an unreadable catalog must not be claimed complete')
})

test('opencode plugin host history lists the full v2 catalog including archived roots', async (t) => {
  const cat = fakeV2Catalog()
  for (let i = 0; i < 12; i++) {
    cat.session(`v2_${String(i).padStart(2, '0')}`, { title: `V2 session ${i}`, updated: NOW - i * 60_000 })
  }
  const oldUpdated = NOW - 20 * DAY
  cat.session('v2_old', { title: 'Old v2 chat', updated: oldUpdated, created: oldUpdated })
  cat.session('v2_archived', { title: 'Archived v2 chat', updated: NOW - 3 * DAY, archived: NOW - 2 * DAY })
  cat.session('v2_child', { parent: 'v2_00' })

  const n = await startFakeNode(t)
  const host = createOpencodeHost({ openDb: cat.openDb, pid: 4242, log: () => {} }, {
    socketPath: n.path, retryMs: 20, pushDelayMs: 5,
  })
  t.after(() => host.stop())
  const ctx = {
    location: { directory: '/work/app' },
    session: {},
    permission: {},
    model: { list: async () => [] },
    event: {
      async *subscribe({ signal }) {
        while (!signal.aborted) {
          await new Promise((resolve) => signal.addEventListener('abort', resolve, { once: true }))
        }
      },
    },
  }
  host.register(ctx)
  await n.ready
  assert.equal(n.hello.caps.history, true)

  const res = await n.peer.call('sessions.history', { since: new Date(NOW - 30 * DAY).toISOString(), limit: 200 })
  assert.equal(res.complete, true)
  const ids = res.rows.map((r) => r.session_id)
  assert.equal(ids.length, 14, '12 recent + old + archived; child excluded')
  assert.ok(!ids.includes('v2_child'))
  const archived = res.rows.find((r) => r.session_id === 'v2_archived')
  assert.equal(archived.archived, true)
  assert.equal(archived.updated_at, new Date(NOW - 3 * DAY).toISOString())
  const old = res.rows.find((r) => r.session_id === 'v2_old')
  assert.equal(old.updated_at, new Date(oldUpdated).toISOString())
})
