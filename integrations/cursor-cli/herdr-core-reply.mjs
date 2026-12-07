import { setTimeout as delay } from 'node:timers/promises'
import { isDeepStrictEqual } from 'node:util'
import { RpcError } from '../runtime-sdk/index.js'
import { cursorPrompt, nativeCursorSessionId } from './store.mjs'

function refused(message, code) {
  return new RpcError(message, code, { delivered: 'none' })
}

export function cursorCoreReplies(store, terminal) {
  const sending = new Set()

  return async function send({ session_id: id, text, images }) {
    const nativeId = nativeCursorSessionId(id)
    if (!nativeId) throw refused('Cursor CLI session not found', 'not_found')
    if (typeof text !== 'string' || !text.trim() || images?.length) {
      throw refused('Cursor terminal replies require plain text', 'unsupported')
    }
    if (sending.has(id)) throw refused('A reply is already being sent to this Cursor session', 'cursor_cli_busy')
    sending.add(id)
    try {
      const target = await terminal.find(nativeId)
      if (!target) throw refused('This Cursor session has no verified Herdr Core terminal', 'cursor_terminal_unavailable')
      const before = await store.read(id)
      let dispatched = false
      try {
        await terminal.send(target, text, () => { dispatched = true })
      } catch (error) {
        if (!dispatched || error.data?.delivered === 'none') throw error
        // A disconnected sender can still have submitted the prompt.
      }
      const submittedText = cursorPrompt(text).text.trim()
      const until = Date.now() + 10_000
      do {
        const now = await store.read(id).catch(() => null)
        if (now && receiptItems(before, now).some(item =>
          item.role === 'user' && item.text.trim() === submittedText)) return {}
        await delay(200)
      } while (Date.now() < until)
      throw new RpcError('Cursor CLI delivery could not be confirmed. Check the conversation before retrying.',
        'send_failed', { delivered: 'unknown' })
    } finally {
      sending.delete(id)
    }
  }
}

function receiptItems(before, now) {
  if (now.history === before.history) return now.items.filter(item => item.seq > before.toSeq)
  // Cursor may drop its trailing turn_ended record and reuse the line number.
  // Only a new suffix after the complete visible transcript proves receipt.
  if (before.items.length && sameContentPrefix(now.items, before.items)) {
    return now.items.slice(before.items.length)
  }
  return []
}

// Delivery receipt identity is the records' content and positions, not their timestamps. A record without a native
// time carries the transcript file's mtime as a stable-enough fallback ts, and that mtime moves when Cursor rewrites
// the file (the dropped trailing record / reused line case above); comparing ts would turn an unchanged prefix into a
// mismatch and make a confirmed delivery burn the whole confirmation deadline.
function receiptIdentity(item) {
  const { ts, ...identity } = item
  return identity
}

function sameContentPrefix(nowItems, beforeItems) {
  if (nowItems.length < beforeItems.length) return false
  return beforeItems.every((beforeItem, index) =>
    isDeepStrictEqual(receiptIdentity(nowItems[index]), receiptIdentity(beforeItem)))
}
