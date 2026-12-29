import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  decodePhoneChatSessionKey,
  encodePhoneChatSessionKey,
  filterPhoneHistoryRows,
  formatPhoneBarAccessibilityLabel,
  isPhoneChatsLayoutActive,
  makePhoneChatScope,
  matchPhoneBarCards,
  parsePhoneChatChoice,
  parsePhoneChatsEnabled,
  parseSavedBarOrder,
  partitionPhoneChatHistory,
  PHONE_CHATS_BAR_CAPACITY,
  PHONE_CHATS_FIXED_LEADING_ID,
  PHONE_CHATS_FIXED_TRAILING_ID,
  PHONE_CHATS_MIN_TOUCH_TARGET_VP,
  PHONE_CHATS_RESTING_INPUT_HEIGHT_VP,
  PHONE_CHATS_STORAGE_KEY,
  PhoneBarEditorModel,
  PhoneBarOrder,
  phoneChatBarKey,
  phoneChatChoiceKey,
  PhoneChatResumeState,
  PhoneStarterDraft,
  resolvePhoneHistorySwipeAction,
  serializePhoneChatChoice,
  serializePhoneChatsEnabled
} from '../entry/src/main/ets/core/PhoneChats.ts';
import {
  modifiedSettingsV2Categories,
  searchSettingsV2
} from '../entry/src/main/ets/core/SettingsV2Registry.ts';

const __dirname = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(__dirname, '../entry/src/main/ets');
const resRoot = resolve(__dirname, '../entry/src/main/resources');

class MemoryStore {
  constructor() {
    this.map = new Map();
  }
  get(key) {
    return this.map.has(key) ? this.map.get(key) : null;
  }
  set(key, value) {
    this.map.set(key, value);
  }
  remove(key) {
    this.map.delete(key);
  }
}

function makeRowMeta(session, overrides = {}) {
  return {
    key: { group: overrides.group ?? 'hub-a', machine: overrides.machine ?? 'box', session },
    assistant: overrides.assistant ?? true,
    archived: overrides.archived ?? false,
    deleted: overrides.deleted ?? false,
    unlisted: overrides.unlisted ?? false,
    inSpace: overrides.inSpace ?? false,
    isAside: overrides.isAside ?? false,
    manager: overrides.manager ?? 'assistant'
  };
}

function makeResumeContext(scope, rows, overrides = {}) {
  const byId = new Map();
  for (const r of rows) byId.set(`${r.key.group}|${r.key.machine}|${r.key.session}`, r);
  const activeAssistant = scope?.assistant || 'assistant';
  return {
    scope,
    mainKey: overrides.mainKey ?? { group: scope?.group || 'hub-a', machine: 'box', session: 'main' },
    assistantShowsManager: (mgr) => !mgr || mgr === activeAssistant,
    isDeleted: (key) => overrides.deletedIds?.has(key.session) === true || byId.get(`${key.group}|${key.machine}|${key.session}`)?.deleted === true,
    lookupRow: (key) => byId.get(`${key.group}|${key.machine}|${key.session}`) || null,
    otherAssistantOf: (key) => {
      const row = byId.get(`${key.group}|${key.machine}|${key.session}`);
      if (!row || !row.manager || row.manager === activeAssistant) return null;
      return row.manager;
    }
  };
}

function makeCard(id, title, overrides = {}) {
  return {
    id,
    spaceKind: overrides.spaceKind ?? id,
    title,
    count: overrides.count ?? 0,
    needs: overrides.needs ?? false,
    movable: overrides.movable ?? true
  };
}

test('device-local switch defaults to off, parses/serializes cleanly, and activates on compact phone only', () => {
  assert.equal(parsePhoneChatsEnabled(undefined), false);
  assert.equal(parsePhoneChatsEnabled(''), false);
  assert.equal(parsePhoneChatsEnabled('0'), false);
  assert.equal(parsePhoneChatsEnabled('false'), false);
  assert.equal(parsePhoneChatsEnabled('1'), true);
  assert.equal(parsePhoneChatsEnabled('TRUE'), true);
  assert.equal(serializePhoneChatsEnabled(true), '1');
  assert.equal(serializePhoneChatsEnabled(false), '0');

  assert.equal(isPhoneChatsLayoutActive(false, false, true), false);
  assert.equal(isPhoneChatsLayoutActive(true, true, true), false, 'wide/unfolded foldable stays standard');
  assert.equal(isPhoneChatsLayoutActive(true, false, false), false, 'unpaired stays standard');
  assert.equal(isPhoneChatsLayoutActive(true, false, true), true);
});

test('PhoneBarOrder caps at 4 visible shortcuts, preserves unavailable/unshown slots, and protects fixed ends & Messages', () => {
  const original = ['inbox', 'absent', 'kb', 'routines', 'future'];
  const order = new PhoneBarOrder(original, ['inbox', 'kb', 'agents', 'routines', 'home'], false);
  assert.equal(PhoneBarOrder.capacity, PHONE_CHATS_BAR_CAPACITY);
  assert.deepEqual(order.visible, ['inbox', 'kb', 'routines']);
  assert.equal(order.place('agents', 1), true);
  assert.deepEqual(order.all, ['inbox', 'absent', 'agents', 'kb', 'future', 'routines']);
  assert.equal(order.place('home', 1), false, 'bar is full at 4 shortcuts');
  assert.equal(order.place('absent', 1), false, 'unavailable item cannot be moved');
  assert.equal(order.place('routines', 0), true);
  assert.deepEqual(order.visible, ['routines', 'inbox', 'agents', 'kb']);
  assert.equal(order.place('agents', null), true);
  assert.deepEqual(order.visible, ['routines', 'inbox', 'kb']);
  assert.deepEqual(order.all.filter((id) => !order.available.has(id)), ['absent', 'future']);
  assert.deepEqual(new PhoneBarOrder([], order.available, false).visible, []);

  // Fixed ends (assistant / more) and Messages placement guard
  const withMessages = new PhoneBarOrder(
    ['assistant', 'more', 'inbox', 'inbox', 'kb', 'routines', 'home'],
    ['messages', 'inbox', 'agents', 'kb', 'routines', 'home'],
    true
  );
  assert.deepEqual(withMessages.visible, ['messages', 'inbox', 'kb', 'routines']);
  assert.equal(withMessages.place('messages', null), false);
  assert.equal(withMessages.place('more', 0), false);
  assert.equal(withMessages.place('assistant', null), false);
  assert.equal(withMessages.place('kb', null), true);
  assert.deepEqual(withMessages.visible, ['messages', 'inbox', 'routines', 'home']);
});

test('PhoneBarOrder.slotAtPoint separates grid and strip drop regions across phone widths and RTL', () => {
  for (const width of [320, 360, 375, 402, 440]) {
    const strip = { minX: 0, minY: 580, width, height: 52 };
    assert.equal(PhoneBarOrder.slotAtPoint(0, 600, strip, 3, false), 0);
    assert.equal(PhoneBarOrder.slotAtPoint(width, 600, strip, 3, false), 3);
    assert.equal(PhoneBarOrder.slotAtPoint(width, 600, strip, 3, true), 0);
    assert.equal(PhoneBarOrder.slotAtPoint(0, 600, strip, 3, true), 3);
    assert.equal(PhoneBarOrder.slotAtPoint(width / 2, 340, strip, 3, false), null);
    assert.notEqual(PhoneBarOrder.slotAtPoint(width / 2, strip.minY - 8, strip, 3, false), null);
  }
});

test('PhoneChatResumeState starts in Main Chat, resumes conversation/draft/reading across partial list, and falls back only on authoritative removal', () => {
  const store = new MemoryStore();
  const resume = new PhoneChatResumeState(store, true);
  assert.equal(resume.enabled, false, 'off by default');

  const scope = makePhoneChatScope('hub-a', 'acct-1', 'assistant');
  const main = makeRowMeta('main');
  const ordinary = makeRowMeta('ordinary');
  const ctxFull = makeResumeContext(scope, [main, ordinary]);

  resume.setEnabled(true);
  const first = resume.resume(scope, ctxFull);
  assert.equal(first?.kind, 'main');
  assert.equal(first?.key?.session, 'main');

  // Select ordinary conversation, record draft & reading position
  resume.selected(ordinary.key, ctxFull);
  resume.setScopedDraft(scope, ordinary.key, 'Unsent reply');
  resume.setReadingPosition(scope, ordinary.key, { id: 'msg-42', offset: -120, atEnd: false, clearFloorSeq: 3 });
  assert.equal(store.get(phoneChatChoiceKey(scope)), encodePhoneChatSessionKey(ordinary.key));

  // Reopen with partial/empty list: must NOT fall back to Main Chat
  resume.setEnabled(false);
  resume.setEnabled(true);
  const partialCtx = makeResumeContext(scope, []);
  const resumed = resume.resume(scope, partialCtx);
  assert.equal(resumed?.kind, 'conversation');
  assert.equal(resumed?.key?.session, 'ordinary');
  assert.equal(resumed?.draft, 'Unsent reply');
  assert.deepEqual(resumed?.reading, { id: 'msg-42', offset: -120, atEnd: false, clearFloorSeq: 3 });

  // Authoritative archived row arrives -> falls back to Main Chat and clears saved choice
  const archivedCtx = makeResumeContext(scope, [main, makeRowMeta('ordinary', { archived: true })]);
  assert.equal(resume.reconcile(archivedCtx), 'fallback_main');
  assert.equal(resume.current?.session, 'main');
  assert.equal(store.get(phoneChatChoiceKey(scope)), null);
});

test('explicit opens supersede restoration, wait for late rows, and isolate scopes across pairings and assistants', () => {
  const store = new MemoryStore();
  const resume = new PhoneChatResumeState(store, true);
  const scope1 = makePhoneChatScope('hub-a', 'acct-1', 'assistant');
  const scope2 = makePhoneChatScope('hub-a', 'acct-1', 'second');
  const replaced = makePhoneChatScope('hub-a', 'acct-2', 'assistant');
  const main = makeRowMeta('main');
  const ordinary = makeRowMeta('ordinary');
  const late = makeRowMeta('late');
  const otherAssistantRow = makeRowMeta('other', { manager: 'second' });

  resume.setEnabled(true);
  const ctx1 = makeResumeContext(scope1, [main, ordinary, otherAssistantRow]);
  resume.resume(scope1, ctx1);
  resume.selected(ordinary.key, ctx1);
  resume.saveBar(['agents'], scope1);

  // Explicit reopen of same key cancels pending restoration fallback
  resume.setEnabled(false);
  resume.setEnabled(true);
  resume.resume(scope1, ctx1);
  resume.selected(ordinary.key, ctx1);
  assert.equal(resume.fallBack(ordinary.key, ctx1), false);
  assert.equal(resume.current?.session, 'ordinary');

  // Deep link to another assistant never overwrites active assistant's choice
  resume.selected(otherAssistantRow.key, ctx1);
  assert.equal(store.get(phoneChatChoiceKey(scope1)), encodePhoneChatSessionKey(ordinary.key));

  // Direct open for a late row waits until row arrives without enabling auto-fallback
  resume.selected(late.key, ctx1);
  assert.equal(store.get(phoneChatChoiceKey(scope1)), encodePhoneChatSessionKey(ordinary.key));
  const ctxWithLate = makeResumeContext(scope1, [main, ordinary, late]);
  assert.equal(resume.reconcile(ctxWithLate), 'persisted');
  assert.equal(store.get(phoneChatChoiceKey(scope1)), encodePhoneChatSessionKey(late.key));

  // History-only (unlisted) row ends restoration, but NOT an explicit open
  const unlistedRow = makeRowMeta('hist', { unlisted: true });
  store.set(phoneChatChoiceKey(scope1), encodePhoneChatSessionKey(unlistedRow.key));
  resume.setEnabled(false);
  resume.setEnabled(true);
  resume.resume(scope1, makeResumeContext(scope1, [main]));
  assert.equal(resume.reconcile(makeResumeContext(scope1, [main, unlistedRow])), 'fallback_main');
  resume.selected(unlistedRow.key, makeResumeContext(scope1, [main, unlistedRow]));
  assert.equal(resume.fallBack(unlistedRow.key, makeResumeContext(scope1, [main, unlistedRow])), false);
  assert.equal(resume.current?.session, 'hist');

  // Other assistant and replacement pairing cannot see scope1's choice or bar
  for (const foreign of [scope2, replaced]) {
    assert.equal(store.get(phoneChatChoiceKey(foreign)), null);
    resume.resume(foreign, makeResumeContext(foreign, [main]));
    assert.equal(resume.bar, null);
    assert.equal(resume.saveBar(['kb'], scope1), false, 'stale scope cannot write bar');
  }

  // Switching off restores regular saved choice without rewriting regular keys
  const savedRegular = encodePhoneChatSessionKey(ordinary.key);
  const restored = resume.leave(savedRegular, 'hub-a', ctx1);
  assert.equal(resume.enabled, false);
  assert.equal(restored.kind, 'conversation');
  assert.equal(restored.key.session, 'ordinary');
  assert.deepEqual(parseSavedBarOrder(store.get(phoneChatBarKey(scope1))), ['agents']);
});

test('PhoneStarterDraft prevents late async read from clobbering typing, erasure, or sent draft', () => {
  const draft = new PhoneStarterDraft();
  assert.equal(draft.restore('Saved', 0), true);
  assert.equal(draft.text, 'Saved');
  draft.edit('Typing');
  assert.equal(draft.restore('Earlier', 0), false);
  assert.equal(draft.text, 'Typing');
  draft.edit('');
  assert.equal(draft.restore('Earlier', 0), false);
  assert.equal(draft.text, '');

  const sent = new PhoneStarterDraft();
  sent.markSent();
  assert.equal(sent.restore('Earlier', 0), false);
  assert.equal(sent.text, '');
});

test('PhoneBarEditorModel transactions commit only on Done, discard on Cancel/stop/scope change, and keep Agents reachable in More', () => {
  const scope = makePhoneChatScope('hub-a', 'acct-1', 'assistant');
  const otherScope = makePhoneChatScope('hub-a', 'acct-1', 'second');
  let persisted = [];
  const editor = new PhoneBarEditorModel();

  const buildInput = (s, saved) => ({
    scope: s,
    main: [
      makeCard('agents', 'Agents', { count: 2, needs: true }),
      makeCard('inbox', 'Inbox', { count: 3, needs: true }),
      makeCard('todos', 'Todos', { count: 1, needs: true }),
      makeCard('kb', 'Knowledge'),
      makeCard('home', 'Overview')
    ],
    away: [makeCard('machines', 'Computers')],
    savedOrder: saved,
    messages: false,
    assistantCard: makeCard(PHONE_CHATS_FIXED_LEADING_ID, 'Chats', { count: 1, needs: true, movable: false }),
    moreCard: makeCard(PHONE_CHATS_FIXED_TRAILING_ID, 'More', { movable: false })
  });

  editor.updateCatalog(buildInput(scope, persisted));
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'more']);
  assert.equal(editor.display.hasAgents, false);
  assert.equal(editor.display.main.some((c) => c.id === 'agents'), true, 'Agents directly reachable in More');
  assert.equal(editor.display.waiting, true, 'More tracks waiting state for screen reader announcement');

  // Search narrows cards; entering edit mode clears search and restores grid
  editor.setQuery('no-such-page');
  assert.equal(editor.display.main.length, 0);
  editor.beginEdit();
  assert.equal(editor.query, '');
  assert.equal(editor.display.main.length, 5);

  // Add via tap, cancel discards without persisting
  assert.equal(editor.choose('agents'), 'added');
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'agents', 'more']);
  editor.cancel();
  assert.equal(editor.editing, false);
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'more']);
  assert.deepEqual(persisted, []);

  // Add two shortcuts, reorder via step, confirm commits
  editor.beginEdit();
  editor.choose('agents');
  editor.choose('inbox');
  assert.equal(editor.canStep('inbox', -1), true);
  assert.equal(editor.step('inbox', -1), true);
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'inbox', 'agents', 'more']);
  const committed = editor.confirm(scope, persisted, (next) => {
    persisted = next;
    return true;
  });
  assert.equal(committed, true);
  assert.deepEqual(persisted, ['inbox', 'agents']);
  assert.equal(editor.display.hasAgents, true);

  // Drag reorder & drag-back-to-More inside edit mode, discarded on stop()
  editor.beginDrag('agents', true);
  editor.updateDragSlot(null);
  editor.endDrag(false, true);
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'inbox', 'more']);
  editor.stop();
  assert.deepEqual(editor.display.tabs.map((c) => c.id), ['assistant', 'inbox', 'agents', 'more']);

  // Scope switch while editing discards draft
  editor.beginEdit();
  editor.place('inbox', null);
  editor.updateCatalog(buildInput(otherScope, []));
  assert.equal(editor.editing, false);

  // Quick unpin outside edit commits immediately with owner check
  editor.updateCatalog(buildInput(scope, persisted));
  assert.equal(editor.unpinOutsideEdit('agents', scope, persisted, (next) => {
    persisted = next;
    return true;
  }), true);
  assert.deepEqual(persisted, ['inbox']);

  // Accessibility label announces waiting work on More without adding a visual badge
  const moreLabel = formatPhoneBarAccessibilityLabel(
    makeCard('more', 'More', { movable: false }),
    true,
    false,
    false,
    { waitingForYou: 'Waiting for You', needsYouCount: (n) => `${n} waiting`, edit: 'Edit', separator: ', ' }
  );
  assert.equal(moreLabel, 'More, Waiting for You');
});

test('partitionPhoneChatHistory separates Main, Pinned, custom groups, and Chats; resolvePhoneHistorySwipeAction blocks pinned archive', () => {
  const row = (id, opts = {}) => ({
    id,
    machine: 'box',
    group: 'hub-a',
    manager: 'assistant',
    title: opts.title ?? id,
    lastText: opts.lastText ?? '',
    updatedAt: opts.updatedAt ?? '2026-12-29T10:00:00Z',
    archived: opts.archived ?? false,
    deleted: opts.deleted ?? false,
    unlisted: opts.unlisted ?? false,
    isAside: opts.isAside ?? false,
    isTaskChat: opts.isTaskChat ?? false,
    listedInAgents: opts.listedInAgents ?? false,
    needsYou: opts.needsYou ?? false,
    tags: opts.tags ?? []
  });

  const rows = [
    row('main'),
    row('pin-1', { tags: ['Work'] }),
    row('grp-1', { tags: ['Work'] }),
    row('chat-b', { updatedAt: '2026-12-29T09:00:00Z' }),
    row('chat-a', { updatedAt: '2026-12-29T11:00:00Z' }),
    row('task-quiet', { isTaskChat: true }),
    row('task-needs', { isTaskChat: true, needsYou: true }),
    row('closed', { archived: true }),
    row('bg')
  ];

  const groups = [{ tag: 'Work', color: 'blue' }];
  const sidebarConfig = {
    main: 'main',
    background_supervisor: 'bg',
    conversation_pins_supported: true,
    pinned_conversations: [{ conversation_id: 'main', machine_id: 'box' }, { conversation_id: 'pin-1', machine_id: 'box' }, { conversation_id: 'closed', machine_id: 'box' }]
  };

  const part = partitionPhoneChatHistory(rows, {
    mainId: 'main',
    mainMachineId: 'box',
    sidebarConfig,
    groups,
    order: ['chat-b', 'chat-a'],
    includeTasks: false,
    scopeGroup: 'hub-a',
    scopeManager: 'assistant'
  });

  assert.equal(part.main?.id, 'main');
  assert.deepEqual(part.pinned.map((r) => r.id), ['pin-1']);
  assert.equal(part.groups.length, 1);
  assert.equal(part.groups[0].group.tag, 'Work');
  assert.deepEqual(part.groups[0].rows.map((r) => r.id), ['grp-1'], 'pinned chat never repeats in group');
  assert.deepEqual(part.chats.map((r) => r.id), ['chat-b', 'chat-a', 'task-needs'], 'user order kept and unanswered task chat stays visible');
  assert.deepEqual(filterPhoneHistoryRows(part.chats, 'CHAT-A').map((r) => r.id), ['chat-a']);

  // Pinned swipe invariant: Unpin only, never Archive
  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'pinned', isMain: false, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: true, currentlyPinned: true, pinWritePending: false, groupWritePending: false, optimisticUnpinActive: false
  }), 'unpin');

  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'pinned', isMain: false, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: false, currentlyPinned: true, pinWritePending: false, groupWritePending: false, optimisticUnpinActive: false
  }), 'none', 'unsupported pins never fall back to archive');

  // During optimistic unpin or pending group write, row in Chats cannot be archived
  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'chats', isMain: false, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: true, currentlyPinned: false, pinWritePending: false, groupWritePending: false, optimisticUnpinActive: true
  }), 'none');

  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'chats', isMain: false, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: true, currentlyPinned: false, pinWritePending: false, groupWritePending: true, optimisticUnpinActive: false
  }), 'none');

  // Ordinary non-pinned chat allows Archive
  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'chats', isMain: false, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: true, currentlyPinned: false, pinWritePending: false, groupWritePending: false, optimisticUnpinActive: false
  }), 'archive');

  // Main Chat and background supervisor never expose swipe actions
  assert.equal(resolvePhoneHistorySwipeAction({
    section: 'chats', isMain: true, isBackgroundSupervisor: false, canWrite: true,
    pinsSupported: true, currentlyPinned: false, pinWritePending: false, groupWritePending: false, optimisticUnpinActive: false
  }), 'none');
});

test('Settings v2 marks labs modified when phoneChatsEnabled is on and finds Chats first via trilingual search', () => {
  const modifiedOff = modifiedSettingsV2Categories({}, { phoneChatsEnabled: false });
  assert.equal(modifiedOff.has('labs'), false);
  const modifiedOn = modifiedSettingsV2Categories({}, { phoneChatsEnabled: true });
  assert.equal(modifiedOn.has('labs'), true);

  const ctx = { pairedHub: true, connected: true, features: [], hasScreenSharing: false, hasAlarms: false };
  for (const term of ['chats first', '对话优先', 'チャットを優先']) {
    const res = searchSettingsV2(term, ctx);
    assert.equal(res.entries.some((m) => m.entry.id === 'labs'), true, `expected labs hit for "${term}"`);
  }
});

test('choice & session key serialization round-trips and rejects cross-group keys', () => {
  const key = { group: 'hub-a', machine: 'box', session: 's1' };
  const encoded = encodePhoneChatSessionKey(key);
  assert.deepEqual(decodePhoneChatSessionKey(encoded), key);
  assert.deepEqual(parsePhoneChatChoice(encoded, 'hub-a'), { kind: 'conversation', key });
  assert.deepEqual(parsePhoneChatChoice(encoded, 'hub-b'), { kind: 'main' });
  assert.deepEqual(parsePhoneChatChoice('', 'hub-a'), { kind: 'starter' });
  assert.deepEqual(parsePhoneChatChoice(null, 'hub-a'), { kind: 'main' });
  assert.equal(serializePhoneChatChoice({ kind: 'main' }), null);
  assert.equal(serializePhoneChatChoice({ kind: 'starter' }), '');
  assert.equal(serializePhoneChatChoice({ kind: 'conversation', key }), encoded);
  assert.equal(PHONE_CHATS_STORAGE_KEY, 'labs.phoneChats');
  assert.equal(PHONE_CHATS_MIN_TOUCH_TARGET_VP >= 48, true);
  assert.equal(PHONE_CHATS_RESTING_INPUT_HEIGHT_VP >= 48, true);
  assert.equal(matchPhoneBarCards([makeCard('kb', 'Knowledge Base')], 'base').length, 1);
});

test('all four HarmonyOS resource directories define complete Chats first trilingual keys and ArkUI wiring exists', () => {
  const requiredKeys = [
    'labs_this_device_title',
    'labs_phone_chats_title',
    'labs_phone_chats_hint',
    'labs_phone_chats_scope',
    'labs_phone_chats_activation',
    'labs_phone_chats_rollback',
    'labs_phone_chats_preview_default',
    'phone_chats_tab_chats',
    'phone_chats_history',
    'phone_chats_history_chats',
    'phone_chats_edit_tab_bar',
    'phone_chats_move_left',
    'phone_chats_move_right',
    'phone_chats_return_to_more',
    'phone_chats_pin_to_bar',
    'phone_chats_put_away',
    'phone_chats_bar_full_hint',
    'phone_chats_bar_edit_hint',
    'phone_chats_waiting_for_you',
    'phone_chats_needs_you_count'
  ];

  for (const dir of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readFileSync(resolve(resRoot, dir, 'element/phone_chats_first.json'), 'utf8'));
    const map = new Map(json.string.map((entry) => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      assert.ok(map.has(key) && map.get(key).trim().length > 0, `missing ${key} in ${dir}/element/phone_chats_first.json`);
    }
  }

  const labsSrc = readFileSync(resolve(etsRoot, 'components/LabsSettingsPage.ets'), 'utf8');
  assert.match(labsSrc, /phoneChatsTrialSection/);
  assert.match(labsSrc, /settings\.labs\.phone_chats/);
  assert.match(labsSrc, /PhoneChatsLabPreview/);

  const viewsSrc = readFileSync(resolve(etsRoot, 'components/settings/PhoneFirstTrialViews.ets'), 'utf8');
  assert.match(viewsSrc, /export struct PhoneChatsBarStrip/);
  assert.match(viewsSrc, /export struct PhoneChatsMorePage/);
  assert.match(viewsSrc, /export struct PhoneChatsHistoryLayer/);
  assert.match(viewsSrc, /export struct PhoneChatsTrialHost/);

  const overlaySrc = readFileSync(resolve(etsRoot, 'components/FloatingToastOverlay.ets'), 'utf8');
  assert.match(overlaySrc, /PhoneChatsTrialHost/);

  const indexSrc = readFileSync(resolve(etsRoot, 'pages/Index.ets'), 'utf8');
  assert.match(indexSrc, /phoneChatsOn\(\)/);
  assert.match(indexSrc, /navigationHistory/);

  const slotsJson = JSON.parse(readFileSync(resolve(__dirname, '../../spec/ui-governance/slots.json'), 'utf8'));
  const harmonySlots = slotsJson.slots.filter((s) => s.client === 'harmony');
  assert.ok(harmonySlots.some((s) => s.surface === 'settings-navigation' && s.binding['harmony/entry/src/main/ets/components/SettingsV2View.ets']));
});
