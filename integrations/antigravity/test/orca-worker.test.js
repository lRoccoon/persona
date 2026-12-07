import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { isOrcaWorkerHead, ORCA_WORKER_PREAMBLE } from '../lib/summary-db.js'

// A worker an Orca coordinator dispatched reports to that coordinator (docs/integrations/orca.md "Mapping"
// workers", #25242): its conversation opens with Orca's dispatch preamble, and its row is a subagent.
const preamble = `${ORCA_WORKER_PREAMBLE}
Your coordinator's Orca session ID is: orca_session_id:00000000-0000-4000-8000-000000000001
Your task ID is: task_000000000001

Polish the draft.`

test('isOrcaWorkerHead reads the first prompt only', () => {
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: preamble }]), true)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', content: `\n  ${preamble}` }]), true)
  // as agy stores a typed prompt (#25337)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: `<USER_REQUEST>\n${preamble}\n</USER_REQUEST>` }]), true)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', content: `<USER_REQUEST>\nQuote: ${preamble}` }]), false)
  assert.equal(isOrcaWorkerHead([{ type: 'PLANNER_RESPONSE', content: 'x' }, { type: 'USER_INPUT', content: preamble }]), true)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', content: 'hi' }, { type: 'USER_INPUT', content: preamble }]), false)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', content: `Quote: ${preamble}` }]), false)
  assert.equal(isOrcaWorkerHead([{ type: 'USER_INPUT', content: { text: preamble } }]), false)
  assert.equal(isOrcaWorkerHead([]), false)
  assert.equal(isOrcaWorkerHead(null), false)
})

test('a conversation Orca dispatched is listed as a subagent, any other is not', { timeout: 30_000 }, async (t) => {
  const worker = '11111111-1111-4111-8111-111111111111'
  const own = '22222222-2222-4222-8222-222222222222'
  const home = mkdtempSync(join(tmpdir(), 'agy-orca-worker-'))
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir)
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({ model: 'test-model' }))
  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'test-model', name: 'Test' }] }))
  writeFileSync(join(home, 'calls.jsonl'), '')
  const agyBin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`, { mode: 0o700 })
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle NUMERIC,
    killed NUMERIC, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)`)
  for (const [id, prompt] of [[worker, `<USER_REQUEST>\n${preamble}\n</USER_REQUEST>`], [own, '<USER_REQUEST>\nPolish the draft.\n</USER_REQUEST>']]) {
    const logs = join(agyDir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript_full.jsonl'), [
      { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-01T00:00:00.000Z', content: prompt },
      { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-01T00:00:01.000Z', content: 'Done.' },
    ].map(step => JSON.stringify(step)).join('\n') + '\n')
    db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)')
      .run(id, 'CASCADE_RUN_STATUS_IDLE', 'Polish Draft', '[]', '2026-12-01T00:00:01Z')
  }
  db.close()
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin, personadBin: join(home, 'missing'), socketPath: n.path, log: () => {} })
  runtime.start()
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await n.ready
  const row = (id) => n.last('runtime.sessions')?.sessions.find(s => s.session_id === `agy-${id}`)
  await until('both conversations listed', () => row(worker) && row(own))
  assert.equal(row(worker).is_subagent, true)
  assert.equal(row(worker).agent_introduced, true)
  assert.equal(row(own).is_subagent, undefined)
  assert.equal(row(own).agent_introduced, undefined)
})
