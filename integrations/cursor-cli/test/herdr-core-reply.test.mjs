import assert from 'node:assert/strict'
import test from 'node:test'
import { cursorCoreReplies } from '../herdr-core-reply.mjs'

const sessionId = 'cursor-cli-11111111-1111-4111-8111-111111111111'
const nativeId = '11111111-1111-4111-8111-111111111111'

function userItem(seq, text, ts) {
  return { id: `${seq}#0`, seq, role: 'user', kind: 'text', text, ts }
}

function fakeTerminal() {
  const calls = []
  return {
    calls,
    async find(id) {
      assert.equal(id, nativeId)
      return { address: 't1', nativeId: id, createdMs: 100, pid: 200 }
    },
    async send(target, text, submitted) {
      calls.push({ target, text })
      submitted()
      return text
    },
  }
}

// Regression for the wave-2 timestamp fallback: a timestamp-less original record is stamped with the transcript
// file's mtime, which moves when Cursor rewrites the file (dropping a trailing record and reusing the line number).
// Delivery confirmation must compare the prefix's content, not that fallback ts, or a confirmed send burns the full
// 10-second confirmation deadline and reports send_failed/delivered:unknown.
test('confirms delivery when the rewritten prefix keeps content but its fallback ts moved', async () => {
  const before = {
    history: 'cursor-generation-before',
    toSeq: 2,
    items: [userItem(1, 'original prompt', '2026-01-01T00:00:00.000Z')],
  }
  const after = {
    history: 'cursor-generation-after-0123456789ab',
    toSeq: 2,
    items: [
      userItem(1, 'original prompt', '2026-01-02T00:00:00.000Z'),
      userItem(2, 'follow up from Persona', '2026-12-02T09:47:00.000Z'),
    ],
  }
  let reads = 0
  const store = {
    async read(id) {
      assert.equal(id, sessionId)
      reads += 1
      return reads === 1 ? before : after
    },
  }
  const terminal = fakeTerminal()
  const send = cursorCoreReplies(store, terminal)

  await assert.doesNotReject(send({ session_id: sessionId, text: 'follow up from Persona', client_msg_id: 'core-1' }))
  assert.equal(reads, 2, 'the receipt is found on the first confirmation poll')
  assert.deepEqual(terminal.calls, [{
    target: { address: 't1', nativeId, createdMs: 100, pid: 200 },
    text: 'follow up from Persona',
  }])
})

test('confirms delivery through the unchanged-history suffix path', async () => {
  const original = userItem(1, 'original prompt', '2026-01-01T00:00:00.000Z')
  const before = { history: 'cursor-same-history', toSeq: 1, items: [original] }
  const follow = userItem(2, 'another follow up', '2026-12-03T00:00:00.000Z')
  const after = { history: 'cursor-same-history', toSeq: 2, items: [original, follow] }
  let reads = 0
  const store = {
    async read() {
      reads += 1
      return reads === 1 ? before : after
    },
  }
  const send = cursorCoreReplies(store, fakeTerminal())
  await assert.doesNotReject(send({ session_id: sessionId, text: 'another follow up' }))
  assert.equal(reads, 2)
})

test('rejects a non-Cursor session id before touching the store or terminal', async () => {
  let reads = 0
  const store = { async read() { reads += 1; return null } }
  const terminal = fakeTerminal()
  const send = cursorCoreReplies(store, terminal)
  await assert.rejects(send({ session_id: 'cursor-cli-not-a-uuid', text: 'hello' }), { code: 'not_found' })
  assert.equal(reads, 0)
  assert.deepEqual(terminal.calls, [])
})
