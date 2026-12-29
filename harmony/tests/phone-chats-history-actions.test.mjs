import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('/models/AllChatActions.ets')) {
      return { url: 'data:text/javascript,export class HttpFailure extends Error {}', shortCircuit: true };
    }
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

const phoneChats = await import('../entry/src/main/ets/core/PhoneChats.ts');
const convGroups = await import('../entry/src/main/ets/core/ConversationGroups.ts');
const convPins = await import('../entry/src/main/ets/core/ConversationPins.ts');
const removalRules = await import('../entry/src/main/ets/core/RemovalRules.ts');
const { AllChatActions, ChatActionTarget } = await import('../entry/src/main/ets/models/AllChatActions.ets');
const { assistantChatSource, assistantChatState, sidebarConversationTitle, SidebarTaskHistory } = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');
const { PhoneChatsController } = await import('../entry/src/main/ets/models/PhoneChatsController.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function compileHistoryLayerLogic() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/settings/PhoneFirstTrialViews.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct PhoneChatsHistoryLayer {') + 'export struct PhoneChatsHistoryLayer {'.length;
  const stop = raw.indexOf('  @Builder private swipeTrailing(', start);
  assert.ok(start > 0 && stop > start, 'PhoneChatsHistoryLayer logic slice must exist');
  const body = raw.slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...phoneChats,
    ...convGroups,
    ...convPins,
    ...removalRules,
    AllChatActions,
    ChatActionTarget,
    assistantChatSource,
    assistantChatState,
    sidebarConversationTitle,
    SidebarTaskHistory,
    ResourceRow,
    Wire,
    TextInputController: class { stopEditing() {} },
    nativeEnvironment: { isCompactSlab: false, dark: false, reduceMotion: false },
    tr: (k) => (k === 'phone_new_chat_title' ? 'New Chat' : k)
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  return new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
}

const HistoryLayerSubject = compileHistoryLayerLogic();

function makeConv(id, title, extra = {}) {
  const row = ResourceRow.from({ session_id: id, machine_id: 'box', title, assistant: true, ...extra }, 'conversation');
  row.session = id;
  row.machine = 'box';
  row.group = 'hub-1';
  row.manager = 'assistant';
  return row;
}

function makeHarness(conversations, extraConfig = {}) {
  let gen = 1;
  const calls = [];
  let pinGate;
  const client = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    profile: { id: 'hub-1', hubId: 'h1', baseUrl: 'https://example.com', manager: 'assistant' },
    rosterDefaultId: 'assistant',
    mainId: 'main',
    mainMachineId: 'box',
    conversationOrder: [],
    conversations,
    sidebarConfig: JSON.stringify({
      main: 'main',
      background_supervisor: 'bg',
      conversation_pins_supported: true,
      pinned_conversations: [{ conversation_id: 'pinned-1', machine_id: 'box' }],
      ...extraConfig
    }),
    scope: () => 'hub-1:assistant',
    connectionGeneration: () => gen,
    pairingRevision: () => 1,
    owns: (g, s) => g === gen && s === 'hub-1:assistant',
    operationBlocked: () => false,
    refresh: async () => {},
    refreshAssistantSettings: async () => ({}),
    repo: () => ({
      call: async (path, method, body, _tok, admit) => {
        if (admit && !admit()) throw new Error('request_updated');
        calls.push({ path, method });
        return { ok: true };
      },
      unpinConversation: async (sid, _mgr, admit) => {
        if (admit && !admit()) throw new Error('request_updated');
        if (pinGate) await pinGate.promise;
        if (admit && !admit()) throw new Error('request_updated');
        calls.push({ path: `/pin/${sid}`, method: 'DELETE' });
        return { ok: true };
      },
      pinConversation: async (sid, _mgr, admit) => {
        if (admit && !admit()) throw new Error('request_updated');
        calls.push({ path: `/pin/${sid}`, method: 'POST' });
        return { ok: true };
      }
    })
  };
  const look = {
    phoneChatsEnabled: true,
    readDevicePreference: async () => '',
    writeDevicePreference: async () => true
  };
  const controller = new PhoneChatsController(look);
  const layer = new HistoryLayerSubject();
  layer.model = client;
  layer.look = look;
  layer.controller = controller;
  layer.taskHistory = new SidebarTaskHistory();
  layer.visible = true;
  layer.aboutToAppear();
  return {
    layer,
    client,
    controller,
    calls,
    setPinGate(g) { pinGate = g; },
    retire() { gen++; }
  };
}

test('PhoneChatsHistoryLayer.buildPartition translates empty and "Claude Code" titles via tr without throwing', () => {
  const { layer } = makeHarness([
    makeConv('main', 'Main'),
    makeConv('empty-title', ''),
    makeConv('claude-default', 'Claude Code'),
    makeConv('named-chat', 'Weekend Trip')
  ]);
  const part = layer.buildPartition();
  const byId = new Map(part.chats.map((entry) => [entry.id, entry.title]));
  assert.equal(byId.get('empty-title'), 'New Chat');
  assert.equal(byId.get('claude-default'), 'New Chat');
  assert.equal(byId.get('named-chat'), 'Weekend Trip');
});

test('PhoneChatsHistoryLayer.runArchive is blocked during optimistic unpin and when layer becomes hidden', async () => {
  const pinnedRow = makeConv('pinned-1', 'Pinned Chat');
  const ordinaryRow = makeConv('ordinary-1', 'Ordinary Chat');
  const { layer, controller, calls, setPinGate } = makeHarness([
    makeConv('main', 'Main'),
    pinnedRow,
    ordinaryRow
  ]);

  const part = layer.buildPartition();
  const pinnedEntry = part.pinned[0];
  const ordinaryEntry = part.chats[0];
  assert.equal(pinnedEntry.id, 'pinned-1');
  assert.equal(ordinaryEntry.id, 'ordinary-1');

  // Hold unpin in flight so optimisticUnpinActive stays true for pinned-1.
  const gate = Promise.withResolvers();
  setPinGate(gate);
  const unpinPromise = layer.runUnpin(pinnedEntry);
  assert.equal(controller.isOptimisticUnpinActive('pinned-1'), true);

  // Even if the row is temporarily treated as being in 'chats', swipeActionFor and runArchive must refuse.
  assert.equal(layer.swipeActionFor(pinnedEntry, 'chats'), 'none');
  await layer.runArchive(pinnedEntry, 'chats');
  assert.equal(calls.length, 0, 'archive must never dispatch during optimistic unpin');

  gate.resolve();
  await unpinPromise;
  assert.equal(controller.isOptimisticUnpinActive('pinned-1'), false);
  assert.deepEqual(calls, [{ path: '/pin/pinned-1', method: 'DELETE' }]);

  // Hidden history layer refuses pin and archive via extraAdmit fence.
  layer.visible = false;
  await layer.runPin(ordinaryEntry);
  await layer.runArchive(ordinaryEntry, 'chats');
  assert.equal(calls.length, 1, 'hidden layer must not dispatch pin or archive');

  // Visible layer dispatches pin and archive normally.
  layer.visible = true;
  await layer.runPin(ordinaryEntry);
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[1], { path: '/pin/ordinary-1', method: 'POST' });
});
