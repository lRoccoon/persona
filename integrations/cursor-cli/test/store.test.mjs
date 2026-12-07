import assert from 'node:assert/strict'
import { appendFile, mkdir, mkdtemp, rm, utimes, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { cursorStore } from '../store.mjs'

const cli = '11111111-1111-4111-8111-111111111111'
const editor = '22222222-2222-4222-8222-222222222222'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } })

test('discovers only CLI sessions and reads new records without moving old IDs', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-test-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)
  await store.refresh()
  assert.deepEqual(store.rows(), [])

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'editor only') + '\n')
  const file = join(transcripts, cli, cli + '.jsonl')
  const wrapped = '<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>'
  await writeFile(file, line('user', wrapped) + '\n')
  assert.equal(await store.refresh(), true)
  const [row] = store.rows()
  assert.equal(store.rows().length, 1)
  assert.equal(row.title, 'CLI prompt')
  assert.equal(row.cwd, root)
  assert.equal(row.status, 'unknown')
  assert.ok(Number.isSafeInteger(row.rev))
  const params = { session_id: row.session_id, limit: 10 }
  const initial = await store.items(params)
  assert.equal(initial.to_seq, 1)
  assert.deepEqual(initial.items.map(item => item.text), ['CLI prompt'])
  assert.equal(initial.items[0].ts, '2026-12-02T09:47:00.000Z')

  await appendFile(file, line('assistant', 'completed answer'))
  assert.equal(await store.refresh(), true)
  assert.equal((await store.items(params)).to_seq, 1)
  await appendFile(file, '\n')
  await store.refresh()
  const delta = await store.items({ ...params, after_seq: 1 })
  assert.equal(delta.history, initial.history)
  assert.equal(delta.from_seq, 1)
  assert.equal(delta.to_seq, 2)
  assert.deepEqual(delta.items.map(item => item.text), ['completed answer'])
  // A record without any timestamp field now keeps the transcript file's stable mtime instead of omitting ts.
  assert.ok(Number.isFinite(Date.parse(delta.items[0].ts)), 'appended record carries a valid fallback ts')

  await writeFile(file, line('user', 'replacement') + '\n')
  await store.refresh()
  const replaced = await store.items(params)
  assert.notEqual(replaced.history, initial.history)
  assert.equal(replaced.to_seq, 1)
  assert.deepEqual(replaced.items.map(item => item.text), ['replacement'])

  await rm(file)
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
  await assert.rejects(store.items(params), { code: 'not_found' })
})

test('read reflects appended and deleted transcripts between inventory refreshes', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-live-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  const file = join(transcripts, cli, cli + '.jsonl')
  await writeFile(file, line('user', 'first prompt') + '\n')
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const params = { session_id: row.session_id, limit: 10 }
  const first = await store.items(params)
  assert.equal(first.to_seq, 1)
  assert.deepEqual(first.items.map(item => item.text), ['first prompt'])

  // Append a committed record without running store.refresh().
  await appendFile(file, line('assistant', 'live reply') + '\n')
  const second = await store.items(params)
  assert.equal(second.history, first.history)
  assert.equal(second.to_seq, 2)
  assert.deepEqual(second.items.map(item => item.text), ['first prompt', 'live reply'])
  // Subsequent read at the same live revision reuses the cached snapshot object.
  assert.equal(await store.read(row.session_id), await store.read(row.session_id))
  // Background refresh still observes the catalog fileRev change for row metadata.
  assert.equal(await store.refresh(), true)

  // Deleting the transcript before the next refresh immediately rejects with not_found.
  await rm(file)
  await assert.rejects(store.items(params), { code: 'not_found' })
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
})

test('item timestamps follow the real-record chain and fall back to the file mtime', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-ts-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await mkdir(dir, { recursive: true })
  const file = join(dir, cli + '.jsonl')
  const fixedMtime = new Date('2026-03-04T05:06:07.000Z')
  const records = [
    { role: 'user', timestamp: '2026-01-02T03:04:05.000Z', message: { content: [{ type: 'text', text: 'iso timestamp wins' }] } },
    { role: 'assistant', ts: 1704164645, message: { content: [{ type: 'text', text: 'seconds timestamp' }] } },
    { role: 'user', created_at: '2026-05-06T07:08:09.000Z', message: { content: [{ type: 'text', text: 'created at fallback' }] } },
    { role: 'assistant', message: { content: [{ type: 'text', text: 'no timestamp fields' }] } },
  ]
  await writeFile(file, records.map(record => JSON.stringify(record)).join('\n') + '\n')
  await utimes(file, fixedMtime, fixedMtime)
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 50 })
  assert.equal(page.items.length, 4)
  assert.equal(page.items[0].ts, '2026-01-02T03:04:05.000Z')
  assert.equal(page.items[1].ts, new Date(1704164645 * 1000).toISOString())
  assert.equal(page.items[2].ts, '2026-05-06T07:08:09.000Z')
  // The record with no persisted time uses the transcript file's stable mtime, never the read clock.
  assert.equal(page.items[3].ts, fixedMtime.toISOString())
  for (const item of page.items) assert.ok(Number.isFinite(Date.parse(item.ts)), `item ${item.id} has a valid ts`)
})

test('the <timestamp> prompt envelope supplies ts when the record has none', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-envelope-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', editor)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', editor)
  await mkdir(dir, { recursive: true })
  const file = join(dir, editor + '.jsonl')
  const wrapped = '<timestamp>Thursday, Jan 15, 2026, 10:30 AM (UTC+0)</timestamp>\n<user_query>\nenvelope time\n</user_query>'
  await writeFile(file, JSON.stringify({ role: 'user', message: { content: [{ type: 'text', text: wrapped }] } }) + '\n')
  await store.refresh()

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 10 })
  assert.deepEqual(page.items.map(item => item.text), ['envelope time'])
  assert.equal(page.items[0].ts, '2026-01-15T10:30:00.000Z')
})
