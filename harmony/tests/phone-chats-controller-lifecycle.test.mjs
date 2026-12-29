import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src.replace(/@ObservedV2\b|@Trace\b|@Computed\b/g, '');
      }
      return {
        format: 'module',
        source: stripTypeScriptTypes(src, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const { PhoneChatsController } = await import('../entry/src/main/ets/models/PhoneChatsController.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { encodePhoneChatSessionKey, phoneChatBarKey, phoneChatChoiceKey } = await import('../entry/src/main/ets/core/PhoneChats.ts');

function makeLook(initialEnabled = false) {
  const prefs = new Map();
  const gates = new Map();
  return {
    phoneChatsEnabled: initialEnabled,
    prefs,
    gates,
    async readDevicePreference(key) {
      if (gates.has(key)) await gates.get(key).promise;
      return prefs.get(key) || '';
    },
    async writeDevicePreference(key, value) {
      if (value) prefs.set(key, value);
      else prefs.delete(key);
      return true;
    }
  };
}

function makeConversation(session, overrides = {}) {
  const row = new ResourceRow(session, overrides.title || session, 'conversation');
  row.session = session;
  row.machine = overrides.machine || 'box';
  row.group = overrides.group || 'hub-1';
  row.manager = overrides.manager || 'assistant';
  row.raw = JSON.stringify({
    assistant: true,
    archived: overrides.archived === true,
    deleted: overrides.deleted === true,
    unlisted: overrides.unlisted === true,
    origin: overrides.origin || '',
    space: overrides.space || ''
  });
  return row;
}

function makeModel(overrides = {}) {
  const pairingRev = overrides.pairingRev ?? 1;
  return {
    profile: {
      id: overrides.group ?? 'hub-1',
      hubId: overrides.hubId ?? 'h-uuid-1',
      baseUrl: 'https://example.com',
      manager: overrides.manager ?? 'assistant'
    },
    rosterDefaultId: 'assistant',
    demo: overrides.demo === true,
    mainId: overrides.mainId ?? 'main',
    mainMachineId: overrides.mainMachineId ?? 'box',
    conversations: overrides.conversations ?? [makeConversation('main'), makeConversation('conv-a')],
    pairingRevision() { return pairingRev; }
  };
}

test('PhoneChatsController hydrates scoped choice and bar, resumes conversation, and leaves trial restoring prior section', async () => {
  const look = makeLook(false);
  const ctrl = new PhoneChatsController(look);
  const model = makeModel();
  const scope = ctrl.scopeFor(model);
  assert.ok(scope);

  const convKey = { group: 'hub-1', machine: 'box', session: 'conv-a' };
  look.prefs.set(phoneChatChoiceKey(scope), encodePhoneChatSessionKey(convKey));
  look.prefs.set(phoneChatBarKey(scope), JSON.stringify(['agents', 'inbox']));

  // Enter trial from Agents section (section 1)
  ctrl.noteEnteringTrial(1, makeConversation('main'));
  look.phoneChatsEnabled = true;

  const target = await ctrl.syncScope(model, false);
  assert.equal(target?.kind, 'conversation');
  assert.equal(target?.key?.session, 'conv-a');
  assert.deepEqual(ctrl.barOrder, ['agents', 'inbox']);

  // Wide mode stays inactive and returns null
  assert.equal(await ctrl.syncScope(model, true), null);

  // Reading position & draft round-trip under active scope
  const convRow = model.conversations[1];
  ctrl.recordReadingPosition(model, convRow, { id: 'line-9', offset: -40, atEnd: false, clearFloorSeq: 2 });
  assert.deepEqual(ctrl.savedReadingPosition(model, convRow), { id: 'line-9', offset: -40, atEnd: false, clearFloorSeq: 2 });

  // Optimistic unpin tracking
  ctrl.markOptimisticUnpin('conv-a', true);
  assert.equal(ctrl.isOptimisticUnpinActive('conv-a'), true);
  ctrl.markOptimisticUnpin('conv-a', false);
  assert.equal(ctrl.isOptimisticUnpinActive('conv-a'), false);

  // Leaving trial restores previous section & conversation choice
  const left = ctrl.leaveTrial(model);
  look.phoneChatsEnabled = false;
  assert.equal(left.section, 1);
  assert.equal(left.choice.kind, 'conversation');
  assert.equal(left.choice.key.session, 'main');
  assert.equal(ctrl.editingBar, false);
  assert.equal(ctrl.activeMoreShown, false);
});

test('PhoneChatsController fences stale async scope hydration when pairing or assistant switches mid-read', async () => {
  const look = makeLook(true);
  const ctrl = new PhoneChatsController(look);
  const model1 = makeModel({ manager: 'assistant', pairingRev: 1 });
  const model2 = makeModel({ manager: 'second', pairingRev: 1 });
  const scope1 = ctrl.scopeFor(model1);
  const scope2 = ctrl.scopeFor(model2);

  const gate = deferred();
  look.gates.set(phoneChatChoiceKey(scope1), gate);
  look.prefs.set(phoneChatChoiceKey(scope1), encodePhoneChatSessionKey({ group: 'hub-1', machine: 'box', session: 'conv-a' }));

  const firstRead = ctrl.syncScope(model1, false);
  // Switch to second assistant before first read settles
  const secondTarget = await ctrl.syncScope(model2, false);
  assert.equal(secondTarget?.kind, 'main');
  assert.equal(ctrl.currentScope?.assistant, 'second');

  gate.resolve();
  const staleResult = await firstRead;
  assert.equal(staleResult, null, 'stale hydration must be discarded');
  assert.equal(ctrl.currentScope?.assistant, 'second');
});

test('PhoneChatsController bar edits commit only on confirmBarEdit and isolate fallback on archived conversation', async () => {
  const look = makeLook(true);
  const ctrl = new PhoneChatsController(look);
  const model = makeModel();
  await ctrl.syncScope(model, false);

  ctrl.updateBarCatalog({
    scope: ctrl.scopeFor(model),
    main: [
      { id: 'agents', spaceKind: 'agents', title: 'Agents', count: 1, needs: true, movable: true },
      { id: 'inbox', spaceKind: 'inbox', title: 'Inbox', count: 2, needs: true, movable: true }
    ],
    away: [],
    savedOrder: [],
    messages: false,
    assistantCard: { id: 'assistant', spaceKind: 'persona', title: 'Chats', count: 0, needs: true, movable: false },
    moreCard: { id: 'more', spaceKind: 'more', title: 'More', count: 0, needs: false, movable: false }
  });

  ctrl.beginBarEdit();
  assert.equal(ctrl.editingBar, true);
  assert.equal(ctrl.chooseBarCard('agents'), 'added');
  ctrl.cancelBarEdit();
  assert.equal(ctrl.editingBar, false);
  assert.equal(ctrl.barOrder, null);

  ctrl.beginBarEdit();
  ctrl.chooseBarCard('agents');
  assert.equal(ctrl.confirmBarEdit(model, []), true);
  assert.deepEqual(ctrl.barOrder, ['agents']);
  assert.equal(ctrl.displayHasAgents, true);

  // Select conv-a, then mark it archived and reconcile -> fallback_main
  ctrl.noteConversationSelected(model, model.conversations[1]);
  const modelReloaded = makeModel({ conversations: [makeConversation('main'), makeConversation('conv-a', { archived: true })] });
  const freshCtrl = new PhoneChatsController(look);
  await freshCtrl.syncScope(makeModel({ conversations: [makeConversation('main')] }), false);
  assert.equal(freshCtrl.reconcileAfterDirectoryUpdate(modelReloaded), 'fallback_main');
});
