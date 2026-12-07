import assert from 'node:assert/strict'
import { test } from 'node:test'
import { addItem, applyUpdate, eventTs, flush, transcript } from '../lib/items.js'

// Synthetic, fully sanitized fixtures: fixed ancient instants and generic placeholder text.
const ANCIENT_ISO = '2025-01-01T00:00:00.000Z'
const ANCIENT_MS = Date.parse(ANCIENT_ISO)
const DAY_MS = 24 * 60 * 60 * 1000
const ISO_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/

const textUpdate = (sessionUpdate, text, extra = {}) => ({
  sessionUpdate,
  content: { type: 'text', text },
  ...extra,
})

test('eventTs parses epoch seconds, epoch milliseconds, numeric strings and RFC 3339', () => {
  assert.equal(eventTs(1735689600), ANCIENT_ISO) // 2025-01-01T00:00:00Z in seconds
  assert.equal(eventTs(1735689600000), ANCIENT_ISO)
  assert.equal(eventTs('1735689600'), ANCIENT_ISO)
  assert.equal(eventTs('1735689600000'), ANCIENT_ISO)
  assert.equal(eventTs('2025-01-01T00:00:00Z'), ANCIENT_ISO)
  assert.equal(eventTs('2025-01-01T08:00:00+08:00'), ANCIENT_ISO)
  assert.equal(eventTs('not-a-time'), undefined)
  assert.equal(eventTs(''), undefined)
  assert.equal(eventTs(null), undefined)
  assert.equal(eventTs(undefined), undefined)
  assert.equal(eventTs(Number.NaN), undefined)
})

test('addItem stamps replay items with the stable session fallback, never the read moment', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, { role: 'user', kind: 'text', text: 'synthetic user prompt' })
  assert.equal(item.ts, ANCIENT_ISO)
  assert.match(item.ts, ISO_RE)
  assert.ok(Date.now() - Date.parse(item.ts) > DAY_MS, 'fallback stamp must stay in the past')
})

test('addItem prefers an explicit persisted item timestamp over the fallback', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, {
    role: 'assistant', kind: 'text', text: 'synthetic reply', ts: '2025-06-01T12:00:00Z',
  })
  assert.equal(item.ts, '2025-06-01T12:00:00.000Z')
})

test('addItem repairs a non-parseable item.ts instead of emitting an invalid stamp', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, { role: 'user', kind: 'text', text: 'synthetic prompt', ts: 'garbage' })
  assert.equal(item.ts, ANCIENT_ISO)
})

test('a live state without a fallback keeps the observation timestamp', () => {
  const state = transcript()
  const before = Date.now()
  const item = addItem(state, { role: 'user', kind: 'text', text: 'live prompt' })
  assert.match(item.ts, ISO_RE)
  assert.ok(Date.parse(item.ts) >= before - 1000)
})

test('replayed chunked messages keep the first chunk persisted timestamp', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, textUpdate('agent_message_chunk', 'first ', {
    messageId: 'synthetic-message-1', timestamp: '2025-03-01T08:00:00Z',
  }), true)
  applyUpdate(state, textUpdate('agent_message_chunk', 'second', {
    messageId: 'synthetic-message-1', timestamp: '2025-03-01T08:00:05Z',
  }), true)
  flush(state)
  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].text, 'first second')
  assert.equal(state.items[0].ts, '2025-03-01T08:00:00.000Z')
})

test('replayed events without timestamps inherit the session fallback across text and tool pairs', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, textUpdate('user_message_chunk', 'synthetic user prompt'), true)
  flush(state)
  applyUpdate(state, {
    sessionUpdate: 'tool_call', toolCallId: 'synthetic-tool-1', kind: 'execute',
    title: 'Echo', rawInput: { command: 'echo synthetic' },
  }, true)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update', toolCallId: 'synthetic-tool-1',
    status: 'completed', rawOutput: 'synthetic tool output',
  }, true)
  assert.equal(state.items.length, 3)
  assert.deepEqual(state.items.map((i) => i.kind), ['text', 'tool_use', 'tool_result'])
  for (const item of state.items) {
    assert.equal(item.ts, ANCIENT_ISO)
    assert.ok(Date.now() - Date.parse(item.ts) > DAY_MS)
  }
})

test('the notification envelope timestamp is used when the update carries none', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const envelopeTs = Date.parse('2025-03-01T00:00:00Z')
  applyUpdate(state, textUpdate('agent_message_chunk', 'enveloped reply'), true, { timestamp: envelopeTs })
  flush(state)
  assert.equal(state.items[0].ts, '2025-03-01T00:00:00.000Z')
})

test('an explicit update timestamp on a tool call wins over the session fallback', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, {
    sessionUpdate: 'tool_call', toolCallId: 'synthetic-tool-2', kind: 'execute',
    rawInput: { command: 'true' }, timestamp: 1741392000000, // 2025-03-08T00:00:00Z
  }, true)
  const toolUse = state.items.find((i) => i.kind === 'tool_use')
  assert.equal(toolUse.ts, '2025-03-08T00:00:00.000Z')
})

test('live chunked messages without persisted times stamp the observation moment', () => {
  const state = transcript()
  const before = Date.now()
  applyUpdate(state, textUpdate('agent_message_chunk', 'live ', { messageId: 'live-1' }), false)
  applyUpdate(state, textUpdate('agent_message_chunk', 'reply', { messageId: 'live-1' }), false)
  flush(state)
  assert.equal(state.items[0].text, 'live reply')
  assert.ok(Date.parse(state.items[0].ts) >= before - 1000)
})
