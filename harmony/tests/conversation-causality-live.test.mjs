import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { liveConversation } from './support/live-conversation-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');

const user = { id: 'u1', seq: 1, kind: 'text', text: 'start', role: 'user', ts: '2026-10-10T10:00:01Z' };
const use = { id: 'use', seq: 2, kind: 'tool_use', role: 'assistant', tool_use_id: 's', tool_name: 'Read',
  tool_input: { file_path: 'project' }, ts: '2026-10-10T10:00:02Z' };
const result = { id: 'result', seq: 3, kind: 'tool_result', role: 'user', tool_use_id: 's',
  text: 'report', ts: '2026-10-10T10:00:03Z' };
const answer = { id: 'answer', seq: 4, kind: 'text', text: 'finished', role: 'assistant', ts: '2026-10-10T10:00:04Z' };
const next = { ...user, id: 'u2', seq: 5, text: 'next', ts: '2026-10-10T10:00:05Z' };
const card = { id: 'done', kind: 'notice', at: '2026-10-10T10:00:08Z', causal_seq: 777, after_item_id: 'u1' };

function fixture(t) {
  const { model, view } = liveConversation(t, 'conversation');
  const feed = new AssistantFeedModel();
  view.host.feed = () => feed;
  model.itemsAnchored = model.transcriptHistoryReady = true;
  const ids = () => view.lines.map(row => row.card?.id ?? row.message?.itemId).filter(Boolean);
  function publish(items, deliveries, history = 'first') {
    model.publishTranscript(items, false, true, false, history);
    feed.mergeItems(deliveries);
    view.syncTimeline();
    return ids();
  }
  return { model, view, feed, ids, publish };
}

test('B22 publishTranscript and feed delivery keep a receipt with its folded tool result', t => {
  const { publish } = fixture(t);
  const activity = { ...card, after_item_id: 'result' };
  assert.deepEqual(publish([user, use, result, answer, next], [activity]), ['u1', 'answer', 'done', 'u2']);
});

test('B22 stale catch-up cannot restore a retired branch while a surviving turn is still eligible', t => {
  const { publish } = fixture(t);
  const old = { ...next, turn_id: 'retired' };
  const replacement = { ...next, id: 'edited', turn_id: 'replacement' };
  const bad = { ...card, after_item_id: undefined, turn_id: 'retired', causal_seq: 1 };
  const good = { ...card, id: 'retained', after_item_id: undefined, turn_id: 'alive', causal_seq: 900 };
  const kept = { ...user, turn_id: 'alive' };
  assert.deepEqual(publish([kept, answer, old], [bad]), ['u1', 'answer', 'u2', 'done']);
  assert.deepEqual(publish([kept, answer, replacement], [], 'revision'), ['u1', 'answer', 'edited']);
  assert.deepEqual(publish([kept, answer, replacement], [bad, good], 'revision'), ['u1', 'answer', 'edited', 'retained']);
});

test('B22 a missing anchor is held during a retry and resolves without a timer once the item arrives', t => {
  const { model, publish } = fixture(t);
  model.itemsPageError = 'read_failed';
  model.itemsAutoRetryPending = true;
  assert.deepEqual(publish([next], [card]), ['u2']);
  model.itemsAutoRetryPending = false;
  model.itemsPageError = '';
  assert.deepEqual(publish([user, answer, next], [card]), ['u1', 'answer', 'done', 'u2']);
});

test('B22 a causal receipt cannot flash ahead of the delayed user echo during a working turn', t => {
  const { model, publish } = fixture(t);
  model.selected.state = 'working';
  model.conversations = [model.selected];
  assert.equal(model.turnWorking(), true);
  assert.deepEqual(publish([user, answer], [{ ...card, after_item_id: 'u2' }]), ['u1', 'answer']);
  assert.deepEqual(publish([user, answer, next], []), ['u1', 'answer', 'u2', 'done']);
});

// Dispatch exactly the fields watched by the production method. The method body, feed and
// projection run unchanged. Native ArkUI notification batching is outside this host test.
function onModelChange(view, model, field) {
  const source = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const method = /@Monitor\(([^)]*)\)\s+(messagesChanged\([^)]*\): void \{[\s\S]*?\n  \})/.exec(source);
  if (!method[1].includes("'model." + field + "'")) return;
  const Controller = Function('return ' + stripTypeScriptTypes('class Controller { ' + method[2] + ' }'))();
  const controller = Object.assign(new Controller(), {
    model, active: true, feed: view.host.feed(), reading: { userScrolling: false, timelinePositionChanged() {} },
    syncRevision() {}, refreshFeed() { assert.fail('read-only timeline notification triggered another request'); }, syncTimeline: () => view.syncTimeline()
  });
  controller.messagesChanged({ dirty: ['model.' + field] });
}

test('B22 anchor exhaustion alone reprojects a held receipt in the conversation observer', t => {
  const { model, view, publish, ids } = fixture(t);
  model.hasMoreMessages = true;
  assert.deepEqual(publish([next], [card]), ['u2']);
  model.hasMoreMessages = false;
  onModelChange(view, model, 'hasMoreMessages');
  assert.deepEqual(ids(), ['u2', 'done']);
});

test('B22 terminal page failure alone releases an unanchored receipt through the same observer', t => {
  const { model, view, publish, ids } = fixture(t);
  model.transcriptHistoryReady = model.itemsAnchored = false;
  assert.deepEqual(publish([], [card]), []);
  model.itemsPageError = 'read_failed';
  onModelChange(view, model, 'itemsPageError');
  assert.deepEqual(ids(), ['done']);
});


test('B22 a same-ID feed replacement invalidates the live projection without a transcript revision', t => {
  const { publish, feed, view, ids, model } = fixture(t);
  assert.deepEqual(publish([user, answer, next], [card]), ['u1', 'answer', 'done', 'u2']);
  const version = model.transcriptVersion;
  feed.mergeItems([{ ...card, after_item_id: 'u2', causal_epoch: 4, causal_seq: 888 }]);
  view.syncTimeline();
  assert.deepEqual(ids(), ['u1', 'answer', 'u2', 'done']);
  assert.equal(model.transcriptVersion, version);
});

test('B22 cache observes folded anchor coverage even if only a displayed work row changes', t => {
  const { publish, view, ids, model } = fixture(t);
  const activity = { ...card, after_item_id: 'result' };
  assert.deepEqual(publish([user, use, result, answer, next], [activity]), ['u1', 'answer', 'done', 'u2']);
  const work = model.messages.find(row => row.work);
  work.work = { ...work.work, inspectionSteps: [] };
  view.syncTimeline();
  assert.deepEqual(ids(), ['u1', 'answer', 'u2', 'done']);
});

test('B22 an optimistic user bubble is not an authoritative anchor and cannot be overtaken by a receipt', t => {
  const { publish, view, ids, model, feed } = fixture(t);
  assert.deepEqual(publish([user, answer], []), ['u1', 'answer']);
  model.messages.push({ ...model.messages[0], id: 'local:n', itemId: 'pending', localOperation: 'n', at: Date.parse(next.ts) });
  feed.mergeItems([{ ...card, after_item_id: 'u2' }]);
  view.syncTimeline();
  assert.deepEqual(ids(), ['u1', 'answer', 'pending']);
  assert.deepEqual(publish([user, answer, next], []), ['u1', 'answer', 'u2', 'done']);
});

test('B22 the wire clear floor clips an old cached user and never compares it to the independent feed counter', t => {
  const { publish, view, ids, feed } = fixture(t);
  const accepted = { ...card, after_item_id: next.id, causal_seq: 1 };
  assert.deepEqual(publish([user, answer, next], [accepted]), ['u1', 'answer', 'u2', 'done']);
  feed.timeline?.observeClear(4, Date.parse(answer.ts));
  view.syncTimeline();
  assert.deepEqual(ids(), ['u2', 'done']);
});

test('B22 a roster-only transition to idle settles a missing anchor without refreshing the feed', t => {
  const { model, view, publish, ids } = fixture(t);
  model.selected.state = 'working';
  model.conversations = [model.selected];
  assert.deepEqual(publish([user], [{ ...card, after_item_id: 'gone' }]), ['u1']);
  model.selected.state = 'idle';
  model.conversations = [model.selected];
  assert.equal(model.turnWorking(), false);
  onModelChange(view, model, 'conversations');
  assert.deepEqual(ids(), ['u1', 'done']);
});

test('B22 a card without an anchor shows at once, stays in its exchange and never settles', t => {
  const { model, view, feed, publish, ids } = fixture(t);
  const free = { ...card, after_item_id: undefined, at: '2026-10-10T10:00:03Z' };
  model.transcriptHistoryReady = model.itemsAnchored = false;
  assert.deepEqual(publish([user], [free]), ['u1']);
  assert.deepEqual([...feed.timeline.heldIds], ['done']);
  model.transcriptHistoryReady = model.itemsAnchored = true;
  model.selected.state = 'working';
  model.conversations = [model.selected];
  view.syncTimeline();
  assert.deepEqual(ids(), ['u1', 'done']);
  assert.deepEqual(publish([user, answer], []), ['u1', 'answer', 'done']);
  model.selected.state = 'idle';
  view.syncTimeline();
  assert.deepEqual(publish([user, answer, next], []), ['u1', 'answer', 'done', 'u2']);
});

test('B22 a card without an anchor stays above a message still being sent, whatever the clocks say', t => {
  const { publish, view, ids, model } = fixture(t);
  assert.deepEqual(publish([user, answer], [{ ...card, after_item_id: undefined }]), ['u1', 'answer', 'done']);
  model.messages.push({ ...model.messages[0], id: 'local:n', itemId: 'pending', localOperation: 'n', at: Date.parse(next.ts) });
  view.syncTimeline();
  assert.deepEqual(ids(), ['u1', 'answer', 'done', 'pending']);
});

test('B22 a settled card waits while its page is unloaded and comes back to the same place', t => {
  const { model, publish } = fixture(t);
  const early = { ...card, after_item_id: 'gone', at: '2026-10-10T10:00:02Z' };
  assert.deepEqual(publish([next], [early]), ['u2', 'done']);
  model.hasMoreMessages = true;
  model.itemsPageError = 'read_failed';
  assert.deepEqual(publish([next], []), ['u2']);
  model.hasMoreMessages = false;
  assert.deepEqual(publish([next], []), ['u2', 'done']);
});

// The cases every client shares, from raw items and deliveries through the production projection.
const placement = JSON.parse(readFileSync(new URL('../../spec/fixtures/chat-timeline/time_placement.json', import.meta.url)));
const placementTime = ms => new Date(Date.parse('2026-10-10T10:00:00Z') + ms).toISOString();
for (const scenario of placement.cases) {
  // Cards from before the hub stamped them have no anchor either, and keep the same places.
  for (const stamped of scenario.cards.some(row => row.after_item_id) ? [true] : [true, false]) {
    test('B22 time placement: ' + scenario.name + (stamped ? '' : ' (old hub)'), t => {
      const { model, publish } = fixture(t);
      model.hasMoreMessages = scenario.has_more;
      model.itemsPageError = scenario.error ? 'read_failed' : '';
      const items = scenario.items.map(({ at_ms, drawn, ...row }) => ({ text: row.id, ...row, ts: placementTime(at_ms) }));
      const cards = scenario.cards.map(({ at_ms, causal_seq, causal_epoch, ...row }) => ({
        ...row, kind: 'notice', at: placementTime(at_ms), ...(stamped ? { causal_seq, causal_epoch } : {})
      }));
      const shown = publish(items, cards);
      // Tools, compactions and folds share the row of the reply after them here. Every message has its own.
      const folded = new Set(scenario.items.filter(row => row.kind !== 'text' && !shown.includes(row.id)).map(row => row.id));
      const undrawn = new Set(scenario.items.filter(row => row.drawn === false).map(row => row.id));
      assert.deepEqual(shown.filter(id => !undrawn.has(id)), scenario.expected_order.filter(id => !folded.has(id)));
    });
  }
}

test('B22 a newer feed epoch can reuse a retired ID but cannot resurrect a retracted anchor', t => {
  const { publish } = fixture(t);
  const old = { ...card, after_item_id: next.id, causal_epoch: 8, causal_seq: 1 };
  const edited = { ...next, id: 'edited' };
  const replacement = { ...old, after_item_id: edited.id, causal_epoch: 9 };
  assert.deepEqual(publish([user, answer, next], [old]), ['u1', 'answer', 'u2', 'done']);
  assert.deepEqual(publish([user, answer, edited], [], 'revision'), ['u1', 'answer', 'edited']);
  assert.deepEqual(publish([user, answer, edited], [{ ...old, causal_epoch: 9 }], 'revision'), ['u1', 'answer', 'edited']);
  assert.deepEqual(publish([user, answer, edited], [replacement], 'revision'), ['u1', 'answer', 'edited', 'done']);
  assert.deepEqual(publish([user, answer, edited], [old], 'revision'), ['u1', 'answer', 'edited', 'done']);
});
