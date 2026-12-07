// Protection of active main, direction lead, and bound logical physical sessions under
// high-volume short-lived Antigravity session churn, with strict fail-closed handling for
// genuinely deleted or closed physical sessions. All fixtures are synthetic temp directories.
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const MIN = 60_000
const DAY = 86_400_000
const U = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`

function writeSession(agyDir, rawId, mtimeMs, { cwd, personaState } = {}) {
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript.jsonl')
  const iso = new Date(mtimeMs).toISOString()
  writeFileSync(
    file,
    JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: iso, content: 'ok' }) + '\n',
  )
  utimesSync(file, new Date(mtimeMs), new Date(mtimeMs))
  if (personaState) {
    writeFileSync(
      join(brainDir, '.persona-session.json'),
      JSON.stringify({
        version: 1,
        raw_id: rawId,
        runtime: 'agy',
        launcher: 'agy',
        prefix: 'agy-',
        created_at: mtimeMs,
        cwd: cwd || brainDir,
        awaiting_first_message: false,
        assistant: false,
        deferred: false,
        ...personaState,
      }) + '\n',
    )
  }
}

test('agy listSessions keeps active physical sessions past 80+ short-lived sessions while staying fail-closed for deleted/closed ones', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-keep-sessions-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const workDir = join(home, 'workspace')
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(workDir, { recursive: true })

  const now = Date.now()
  const mainRaw = U(1)
  const leadRaw = U(2)
  const logicalRaw = U(3)
  const closedRaw = U(4)
  const deletedRaw = U(5)

  // Active physical segments older than 90 incoming short-lived sessions (including one older than 14d).
  writeSession(agyDir, mainRaw, now - 2 * 60 * MIN, { cwd: workDir, personaState: { assistant: false } })
  writeSession(agyDir, leadRaw, now - 3 * 60 * MIN, { cwd: workDir, personaState: { assistant: false } })
  writeSession(agyDir, logicalRaw, now - 20 * DAY, { cwd: workDir, personaState: { assistant: false } })
  // Explicitly closed/archived conversation on disk: must remain excluded even if named in keep_sessions.
  writeSession(agyDir, closedRaw, now - 10 * MIN, { cwd: workDir, personaState: { assistant: false, closed: true } })
  // deletedRaw has no brain directory or transcript on disk at all.

  // 90 newer short-lived sessions flood the 80-row recent window.
  for (let i = 0; i < 90; i++) {
    writeSession(agyDir, U(100 + i), now - i * 1000, { cwd: workDir })
  }

  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    agyDir,
    socketPath: n.path,
    log: () => {},
    runtime: 'agy',
    launcher: 'agy',
    prefix: 'agy-',
    refreshMs: 0,
  })
  t.after(async () => { await runtime.stop() })
  runtime.start()
  await n.ready
  await waitUntil('initial session list pushed', () => n.all('runtime.sessions').length >= 1, 10_000)

  const initialIds = new Set(n.last('runtime.sessions').sessions.map((s) => s.session_id))
  assert.equal(initialIds.size, 80, 'without keep_sessions, listSessions caps at 80 rows')
  assert.equal(initialIds.has('agy-' + mainRaw), false, 'premise: main physical session evicted past rank 80')
  assert.equal(initialIds.has('agy-' + leadRaw), false, 'premise: lead physical session evicted past rank 80')
  assert.equal(initialIds.has('agy-' + logicalRaw), false, 'premise: old logical physical session evicted past 14d/80')

  const beforeKeep = n.all('runtime.sessions').length
  n.setKeep([
    'agy-' + mainRaw,
    'agy-' + leadRaw,
    'agy-' + logicalRaw,
    'agy-' + closedRaw,
    'agy-' + deletedRaw,
  ])
  await waitUntil('session list refreshed after runtime.keep', () => n.all('runtime.sessions').length > beforeKeep, 10_000)

  const keptIds = new Set(n.last('runtime.sessions').sessions.map((s) => s.session_id))
  assert.equal(keptIds.has('agy-' + mainRaw), true, 'main physical segment must be protected from 80-row eviction')
  assert.equal(keptIds.has('agy-' + leadRaw), true, 'direction lead physical segment must be protected from 80-row eviction')
  assert.equal(keptIds.has('agy-' + logicalRaw), true, 'active logical physical segment past 14d must be protected')
  assert.equal(keptIds.has('agy-' + deletedRaw), false, 'deleted physical session must stay fail-closed and unlisted')
  assert.equal(keptIds.has('agy-' + closedRaw), false, 'closed physical session must stay fail-closed and unlisted')
  assert.equal(keptIds.size, 83, 'kept physical sessions do not consume the 80-row recent quota')
})

test('agy listSessions applies keep_sessions from runtime.hello on first push', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-keep-hello-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const workDir = join(home, 'workspace')
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(workDir, { recursive: true })

  const now = Date.now()
  const mainRaw = U(201)
  const deletedRaw = U(202)
  writeSession(agyDir, mainRaw, now - 4 * 60 * MIN, { cwd: workDir })
  for (let i = 0; i < 85; i++) {
    writeSession(agyDir, U(300 + i), now - i * 1000, { cwd: workDir })
  }

  const n = await startFakeNode(t, { keepSessions: ['agy-' + mainRaw, 'agy-' + deletedRaw] })
  const runtime = createAgyRuntime({
    home,
    agyDir,
    socketPath: n.path,
    log: () => {},
    runtime: 'agy',
    launcher: 'agy',
    prefix: 'agy-',
    refreshMs: 0,
  })
  t.after(async () => { await runtime.stop() })
  runtime.start()
  await n.ready
  await waitUntil('first session list pushed', () => n.all('runtime.sessions').length >= 1, 10_000)

  const ids = new Set(n.last('runtime.sessions').sessions.map((s) => s.session_id))
  assert.equal(ids.has('agy-' + mainRaw), true, 'hello keep_sessions protects active session on initial push')
  assert.equal(ids.has('agy-' + deletedRaw), false, 'missing physical session stays fail-closed on initial push')
  assert.equal(ids.size, 81, '80 recent sessions plus 1 kept physical session')
})
