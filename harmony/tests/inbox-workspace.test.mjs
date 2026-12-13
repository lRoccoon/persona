import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { testFixture } from './support/test-resources.mjs';

globalThis.__inboxTestUUID = randomUUID;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'persona-inbox:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport'))
      return { url: 'persona-inbox:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore'))
      return { url: 'persona-inbox:local', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets'))
      return { url: 'persona-inbox:client', shortCircuit: true };
    if (context.parentURL?.endsWith('/MutationStore.ets') && specifier === '../core/StorageOwnership')
      return { url: new URL('../core/StorageOwnership.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/ConnectorThread')
      return { url: new URL('../core/ConnectorThread.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxActions')
      return { url: new URL('../core/InboxActions.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/InboxFolders')
      return { url: new URL('../core/InboxFolders.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/OutboundSenders')
      return { url: new URL('../core/OutboundSenders.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '../core/TasksKernel')
      return { url: new URL('../core/TasksKernel.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-inbox:arkts') return { format: 'module', source: `
      export const util = {
        generateRandomUUID: () => globalThis.__inboxTestUUID(),
        TextDecoder: { create(_encoding, options) { return { decodeToString(bytes) { return new TextDecoder('utf-8', options).decode(bytes); } }; } }
      };`, shortCircuit: true };
    if (url === 'persona-inbox:transport') return { format: 'module', source: `
      export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
          this.userMessage = userMessage; this.requestId = requestId; this.todoId = todoId; this.todoTitle = todoTitle; this.todoUrl = todoUrl; this.rawBody = rawBody;
        }
      }
      export class EndpointConfig { constructor(baseUrl = '', hubId = 'test-hub', token = '', pin = '', managerId = '') { Object.assign(this, {baseUrl, hubId, token, pin, managerId}); } }
      export class HubTransport {
        constructor(config) { this.config = config; }
        async request(path, method = 'GET', body = '', op = '', _limit, _timeout, extraHeaders) {
          const result = await globalThis.__inboxRequest({path, method, body: body ? JSON.parse(body) : {}, rawBody: body, op, extraHeaders, manager: this.config.managerId, transport: this});
          return JSON.stringify(result ?? {});
        }
        async requestBytes(path, method = 'GET', data = new ArrayBuffer(0), mime = '', op = '') {
          return globalThis.__inboxRequestBytes({path, method, data, mime, op, manager: this.config.managerId, transport: this});
        }
        close() {}
      }`, shortCircuit: true };
    if (url === 'persona-inbox:local') return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'persona-inbox:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let source = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) source = source.replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { InboxAttachmentDraft, InboxWorkspace, inboxRowSourceLabel, inboxTier } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const createInboxWorkspace = testFixture(InboxWorkspace, workspace => workspace.close());
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure, EndpointConfig } = await import('persona-inbox:transport');

class MemoryStore {
  values = new Map();
  async get(key) { return this.values.get(key) || ''; }
  async put(key, value) { this.values.set(key, value); }
  async remove(key) { this.values.delete(key); }
}

function item(id, fields = {}) {
  return {
    id, source: 'mail', kind: 'mail', account: 'mail-a', account_name: 'mail-a@example.test',
    title: 'Subject ' + id, sender: 'sender@example.test', preview: 'A preview', summary: 'A summary', manager: 'work',
    ...fields
  };
}

function mailDetail(id = 'mail-1', uid = 31, version = 'target-v1', fields = {}) {
  return {
    ...item(id), source: 'mail', mail: { account_id: 'mail-a', mailbox: 'INBOX', uids: [uid], message_id: '<m@example.test>',
      from: { name: 'Sender', email: 'sender@example.test' }, direct: true, thread: 'subject' },
    reply_target: { uid, version }, ...fields
  };
}

function conversationDetail(id = 'chat-1', options = {}) {
  const account = options.account || 'chat-a';
  return {
    ...item(id, { source: 'chat', account, account_name: 'Chat account', kind: 'message' }),
    source: 'chat', conversation: { source: 'chat', id: 'conversation-1', account, start_position: '10', topic: false },
    ...options.fields
  };
}

function rowFor(data) {
  const row = ResourceRow.from(data, 'inbox');
  row.manager = data.manager || 'work';
  return row;
}

function todoSourceRow({ channel = 'feishu', chatId = 'oc_source', messageId = 'om_source', anchor = '', account = '', title = 'Source request', manager = 'work' } = {}) {
  const row = new ResourceRow(chatId, title, 'todo_source');
  row.manager = manager; row.session = messageId; row.detail = channel;
  const data = { id: chatId, manager, channel, chat_id: chatId, message_id: messageId, anchor, title };
  if (account) data.account = account;
  row.raw = JSON.stringify(data);
  return row;
}

function todoThreadRow({ channel = 'feishu', chatId = 'oc_thread', threadId = 'omt_thread', rootMessageId = '', account = '', title = 'Bound topic', manager = 'work' } = {}) {
  const row = new ResourceRow(chatId, title, 'todo_thread');
  row.manager = manager; row.session = threadId; row.detail = channel;
  const data = { channel, chat_id: chatId, thread_id: threadId, title };
  if (account) data.account = account;
  if (rootMessageId) data.root_message_id = rootMessageId;
  row.raw = JSON.stringify(data);
  return row;
}

function message(id, position, text) {
  return { id, position, sender: { name: 'Alex' }, mine: false, text, parts: [{ kind: 'text', text }] };
}

function testStore() { return new MemoryStore(); }
function pathOnly(path) { return path.split('?')[0]; }
function queryValue(path, key) { return new URLSearchParams(path.split('?')[1] || '').get(key) || ''; }

function messagingReferenceHandler({ source = 'lark', account = 'acct-b', capabilities = ['accounts', 'threads', 'topics', 'reactions', 'attachments', 'attachment_replies'], positions = {}, messageIds = {}, messageAccounts = {} } = {}) {
  return async (call) => {
    const path = pathOnly(call.path);
    const activeAccount = typeof account === 'function' ? account() : account;
    if (path === '/api/v1/messaging') return { sources: [{ id: source, name: 'Lark', capabilities }] };
    if (path === '/api/v1/messaging/' + source + '/accounts') return { account: activeAccount, default: activeAccount, accounts: [{ id: activeAccount, name: 'Work chat' }] };
    if (path === '/api/v1/messaging/' + source + '/status') return { account: activeAccount, configured: true, connected: true, signed_in: true, name: 'Work chat' };
    if (path === '/api/v1/messaging/' + source + '/me') return { account: activeAccount, user_id: 'user-a', name: 'Me' };
    if (path === '/api/v1/messaging/' + source + '/reactions/quick') return { keys: ['👍'] };
    if (/^\/api\/v1\/messaging\/[^/]+\/messages\/[^/]+\/thread$/.test(path)) {
      const id = decodeURIComponent(path.split('/')[6]);
      return { account: activeAccount, root: { ...message(id, '20', 'Topic root'), can_reply: true }, messages: [message('reply-1', '21', 'Topic reply')], has_older: false };
    }
    if (/^\/api\/v1\/messaging\/[^/]+\/messages\/[^/]+$/.test(path)) {
      const id = decodeURIComponent(path.split('/')[6]);
      return { account: messageAccounts[id] || activeAccount, message: { ...message(messageIds[id] || id, positions[id] || '55', 'Source message'), can_reply: true } };
    }
    if (/^\/api\/v1\/messaging\/[^/]+\/conversations\/[^/]+\/messages$/.test(path) && call.method === 'GET')
      return { account: activeAccount, messages: [message('m-source', queryValue(call.path, 'around') || '55', 'Source message')], has_older: false };
    if (/^\/api\/v1\/messaging\/[^/]+\/conversations\/[^/]+\/messages$/.test(path) && call.method === 'POST') return { message_id: 'sent-1' };
    return undefined;
  };
}

function makeHarness({ rows = [], details = {}, handle = async () => undefined, bytes = async () => ({ data: new ArrayBuffer(0), contentType: 'application/octet-stream' }), manager = 'work', features = ['messaging'] } = {}) {
  const state = { manager, generation: 4, profileId: 'profile-1', repo: undefined, views: new Map(), calls: [], byteCalls: [] };
  const local = testStore();
  const repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', manager), local);
  state.repo = repo;
  globalThis.__inboxRequest = async (call) => {
    state.calls.push(call);
    const custom = await handle(call, state);
    if (custom !== undefined) return custom;
    if (pathOnly(call.path) === '/api/v1/inbox' && queryValue(call.path, 'sources') === 'all') return { items: rows };
    if (pathOnly(call.path) === '/api/v1/messaging') return { sources: [{ id: 'chat', name: 'Chat', capabilities: ['accounts', 'threads', 'topics', 'reactions', 'attachments', 'attachment_replies'] }] };
    if (call.path.startsWith('/api/v1/inbox/') && call.method === 'GET') {
      const id = decodeURIComponent(call.path.split('/')[4].split('?')[0]);
      return details[id] || rows.find((entry) => entry.id === id) || item(id);
    }
    if (pathOnly(call.path) === '/api/v1/mail/accounts') return { accounts: [{ id: 'mail-a', email: 'mail-a@example.test' }] };
    if (/^\/api\/v1\/mail\/messages\//.test(call.path) && call.method === 'GET') {
      const uid = Number(call.path.split('/')[6].split('?')[0]);
      return { message: { account_id: 'mail-a', mailbox: 'INBOX', uid, message_id: '<m@example.test>', subject: 'Subject',
        from: { name: 'Sender', email: 'sender@example.test' }, to: [{ email: 'me@example.test' }], date: '2026-11-11T10:00:00Z',
        text: 'Original message', seen: false, attachments: [] } };
    }
    if (pathOnly(call.path) === '/api/v1/messaging/chat/accounts') return { account: 'chat-a', default: 'chat-a', accounts: [{ id: 'chat-a', name: 'Work chat' }] };
    if (call.path.startsWith('/api/v1/messaging/chat/status')) return { account: 'chat-a', configured: true, connected: true, signed_in: true, name: 'Work chat' };
    if (call.path.startsWith('/api/v1/messaging/chat/me')) return { account: 'chat-a', user_id: 'user-a', name: 'Me' };
    if (call.path.startsWith('/api/v1/messaging/chat/reactions/quick')) return { keys: ['👍'] };
    if (call.path.includes('/api/v1/messaging/chat/conversations/conversation-1/messages'))
      return { account: 'chat-a', messages: [message('m-1', '10', 'Hello'), message('m-2', '11', 'World')], has_older: false };
    if (pathOnly(call.path) === '/api/v1/mail/send') return { state: 'sent' };
    if (call.path.includes('/reply')) return details[call.path.split('/')[4]] || item('mail-1');
    if (pathOnly(call.path).endsWith('/done')) {
      const id = decodeURIComponent(call.path.split('/')[4]);
      const current = details[id] || rows.find((entry) => entry.id === id) || item(id);
      return { ...current, id, manager: queryValue(call.path, 'manager') || current.manager || manager,
        done_at: call.body.done ? '2026-11-11T10:00:00Z' : null };
    }
    if (pathOnly(call.path).endsWith('/handoff') && call.method === 'POST') {
      const id = decodeURIComponent(call.path.split('/')[4]);
      const current = details[id] || rows.find((entry) => entry.id === id) || item(id);
      const handoffs = Array.isArray(current.handoffs) ? current.handoffs : [];
      return { item: { ...current, handoffs: handoffs.concat([{ machine_id: 'server', session_id: 'main-session', at: '2026-11-11T10:00:00Z' }]) },
        session: { machine_id: 'server', session_id: 'main-session' } };
    }
    if (call.method === 'POST') return { message_id: 'sent-message' };
    return {};
  };
  globalThis.__inboxRequestBytes = async (call) => { state.byteCalls.push(call); return bytes(call, state); };
  const client = {
    connected: true, demo: false, features, profile: { id: state.profileId, manager },
    scope() { return 'hub:' + state.manager; },
    connectionGeneration() { return state.generation; },
    repo() { if (!this.connected) throw new Error('offline'); return state.repo; },
    async loadView(key) { return state.views.get(this.scope() + ':' + key) || ''; },
    async saveView(key, value) { state.views.set(this.scope() + ':' + key, value); }
  };
  return { state, client, repo, local, calls: state.calls, byteCalls: state.byteCalls };
}

async function waitFor(predicate, limit = 1000) {
  const until = Date.now() + limit;
  while (!predicate()) {
    if (Date.now() >= until) throw new Error('fixture did not reach the expected request');
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

test('todo source references open the native generic conversation at the resolved message and scope drafts by source', async () => {
  const f = makeHarness({ manager: 'personal', handle: messagingReferenceHandler() });
  const row = todoSourceRow({ manager: 'work' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(row.data().account, undefined, 'the Todo source contract does not carry an account');
  assert.equal(workspace.selected.kind, 'todo_source');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.selected.session, 'om_source');
  assert.equal(workspace.selected.detail, 'feishu');
  assert.equal(workspace.detail.conversation.source, 'lark');
  assert.equal(workspace.detail.conversation.id, 'oc_source');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  assert.equal(workspace.detail.conversation.start_position, '55');
  const sourceMessage = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source');
  assert.ok(sourceMessage);
  assert.equal(queryValue(sourceMessage.path, 'manager'), 'work');
  assert.equal(queryValue(sourceMessage.path, 'account'), 'acct-b');
  assert.equal(sourceMessage.manager, 'personal', 'the selected manager is scoped on the route while transport owner stays captured');
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages' && call.method === 'GET');
  assert.ok(page);
  assert.equal(queryValue(page.path, 'around'), '55');
  assert.equal(queryValue(page.path, 'account'), 'acct-b');
  assert.equal(queryValue(page.path, 'manager'), 'work');
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);

  assert.equal(await workspace.processInbox(), false);
  assert.equal(await workspace.replyInbox('No synthetic reply', 'confirmation'), false);
  assert.equal(await workspace.handoff('No synthetic handoff'), undefined);
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);

  workspace.setReplyDraft('Source scoped draft'); await workspace.draftWrite; await workspace.close();
  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Source scoped draft');
  const otherSource = todoSourceRow({ messageId: 'om_other' });
  await restored.openRow(otherSource);
  assert.equal(restored.replyDraft, '', 'another message in the same chat has a separate draft');
  await restored.close();
});

test('todo source draft keys use the resolved account and only exact source or anchor identities', async () => {
  let activeAccount = 'acct-b';
  const f = makeHarness({ handle: messagingReferenceHandler({ account: () => activeAccount,
    positions: { om_source: '66', om_anchor: '77' }, messageIds: { om_source: 'om_other' } }) });
  const row = todoSourceRow({ anchor: 'om_anchor' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  const originRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source');
  const anchorRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_anchor');
  assert.ok(originRead);
  assert.ok(anchorRead);
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages' && call.method === 'GET');
  assert.equal(queryValue(page.path, 'around'), '77', 'a mismatched source message id cannot choose the position');
  workspace.setReplyDraft('Account scoped draft'); await workspace.draftWrite; await workspace.close();

  activeAccount = 'acct-c';
  await workspace.open(f.client, row);
  assert.equal(workspace.detail.account, 'acct-c');
  assert.equal(workspace.replyDraft, '', 'a draft for the old default account is not restored');
  await workspace.close();

  activeAccount = 'acct-b';
  await workspace.open(f.client, row);
  assert.equal(workspace.replyDraft, 'Account scoped draft');
  await workspace.close();
});

test('a scoped todo source draft restores the exact native thread and reply target', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  const sourceRoot = workspace.feedMessages.find((message) => message.id === 'm-source');
  assert.ok(sourceRoot);
  await workspace.openThread(sourceRoot);
  workspace.setThreadTarget('reply-1', true);
  workspace.setReplyDraft('Thread reply draft'); await workspace.draftWrite; await workspace.close();

  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Thread reply draft');
  assert.equal(restored.threadRoot, 'm-source');
  assert.equal(restored.threadReplyTo, 'reply-1');
  assert.equal(restored.threadReply, true);
  assert.deepEqual(restored.feedMessages.map((message) => message.id), ['reply-1']);
  await restored.close();
});

test('todo source refuses a source message read when its confirmed account differs', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler({ messageAccounts: { om_source: 'acct-other' } }) });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client, todoSourceRow());
  assert.equal(workspace.error, 'account_changed');
  assert.equal(workspace.hasConversation(), false);
  assert.equal(workspace.canSendGeneric(), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages'), false);
  await workspace.close();
});

test('a detail route mounted offline opens its pending row after the client becomes connected', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  f.client.connected = false;
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.error, 'offline');
  assert.equal(workspace.selectedKey, '');
  assert.equal(f.calls.length, 0);

  workspace.onDisconnected();
  f.state.generation++;
  f.state.repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', f.state.manager), f.local);
  f.client.connected = true;
  await workspace.reconnect(row);
  assert.equal(workspace.selected.kind, 'todo_source');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.selected.session, 'om_source');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.ok(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_source/messages'));
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await workspace.close();
});

test('a replaced connected repository reloads the selected reference without losing its draft or filters', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoSourceRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  const sourceRoot = workspace.feedMessages.find((message) => message.id === 'm-source');
  assert.ok(sourceRoot);
  await workspace.openThread(sourceRoot);
  workspace.setThreadTarget('reply-1', true);
  workspace.setReplyDraft('Reconnect draft'); await workspace.draftWrite;
  workspace.sourceFilter = 'lark'; workspace.accountFilter = 'acct-b'; workspace.statusFilter = 'done'; workspace.search = 'source';
  workspace.writeState = 'unknown';
  const oldRepo = f.state.repo, selectedKey = workspace.selected.key(), before = f.calls.length;
  f.client.connected = false; workspace.onDisconnected();
  f.state.generation++;
  f.state.repo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', f.state.manager), f.local);
  f.client.connected = true;

  await workspace.reconnect(row);
  assert.notEqual(f.client.repo(), oldRepo);
  assert.equal(workspace.selected.key(), selectedKey);
  assert.equal(workspace.replyDraft, 'Reconnect draft');
  assert.equal(workspace.threadRoot, 'm-source');
  assert.equal(workspace.threadReplyTo, 'reply-1');
  assert.equal(workspace.threadReply, true);
  assert.deepEqual(workspace.feedMessages.map((message) => message.id), ['reply-1']);
  assert.equal(workspace.sourceFilter, 'lark');
  assert.equal(workspace.accountFilter, 'acct-b');
  assert.equal(workspace.statusFilter, 'done');
  assert.equal(workspace.search, 'source');
  assert.equal(workspace.writeState, 'unknown', 'reconnection does not retry an unresolved send');
  assert.ok(f.calls.slice(before).some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om_source'));
  assert.equal(f.calls.slice(before).some((call) => call.method === 'POST'), false);
  await workspace.close();
});

test('todo thread references keep the actual thread ID and never guess it is a message ID', async () => {
  const f = makeHarness({ handle: messagingReferenceHandler() });
  const row = todoThreadRow(), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(row.data().account, undefined, 'the Todo thread contract does not carry an account');
  assert.equal(workspace.selected.kind, 'todo_thread');
  assert.equal(workspace.selected.detail, 'feishu');
  assert.equal(workspace.selected.session, 'omt_thread');
  assert.equal(workspace.referenceThreadId, 'omt_thread');
  assert.equal(workspace.detail.account, 'acct-b');
  assert.equal(workspace.detail.conversation.account, 'acct-b');
  assert.equal(workspace.hasConversation(), false);
  assert.equal(workspace.canSendGeneric(), false);
  assert.deepEqual(workspace.feedMessages, []);
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path).includes('/messages/omt_thread')), false);
  assert.equal(f.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_thread/messages'), false);
  const before = f.calls.length;
  assert.equal(await workspace.sendConversation('No guessed thread reply', 'omt_thread', true), false);
  assert.equal(await workspace.processInbox(), false);
  assert.equal(await workspace.replyInbox('No synthetic reply', 'confirmation'), false);
  assert.equal(await workspace.handoff('No synthetic handoff'), undefined);
  assert.equal(f.calls.length, before);
  await workspace.close();
});

test('an explicit root message opens and replies to exactly the bound native thread', async () => {
  const f = makeHarness({ manager: 'personal', handle: messagingReferenceHandler({ positions: { 'om-root': '20' } }) });
  const row = todoThreadRow({ rootMessageId: 'om-root', manager: 'work' }), workspace = createInboxWorkspace();
  await workspace.open(f.client, row);
  assert.equal(workspace.hasConversation(), true);
  assert.equal(workspace.threadRoot, 'om-root');
  assert.equal(workspace.threadReplyTo, 'om-root');
  assert.equal(workspace.threadReply, true);
  assert.equal(workspace.canSendGeneric(), true);
  const threadRead = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root/thread');
  assert.ok(threadRead);
  assert.equal(queryValue(threadRead.path, 'manager'), 'work');
  assert.equal(queryValue(threadRead.path, 'account'), 'acct-b');
  assert.equal(await workspace.sendConversation('Reply in bound thread', 'om-root', true), true);
  const sent = f.calls.find((call) => call.method === 'POST' && pathOnly(call.path) === '/api/v1/messaging/lark/conversations/oc_thread/messages');
  assert.ok(sent);
  assert.equal(sent.body.reply_to, 'om-root');
  assert.equal(sent.body.thread, true);
  assert.equal(queryValue(sent.path, 'manager'), 'work');
  assert.equal(queryValue(sent.path, 'account'), 'acct-b');
  assert.equal(f.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await workspace.close();
});

test('todo source fallback is Lark-only and thread capability gates root reads', async () => {
  const legacy = makeHarness({ features: [] });
  const larkRow = todoSourceRow();
  const legacyWorkspace = createInboxWorkspace(); await legacyWorkspace.open(legacy.client, larkRow);
  assert.equal(legacyWorkspace.hasConversation(), true);
  assert.ok(legacy.calls.some((call) => pathOnly(call.path) === '/api/v1/lark/conversations/oc_source/messages'));
  assert.equal(legacy.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await legacyWorkspace.close();

  const nonLark = makeHarness({ features: [] });
  const other = createInboxWorkspace(); await other.open(nonLark.client, todoSourceRow({ channel: 'slack' }));
  assert.equal(other.hasConversation(), false);
  assert.equal(other.error, 'messaging_source_unavailable');
  assert.equal(nonLark.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/lark/')), false);
  assert.equal(nonLark.calls.some((call) => pathOnly(call.path).startsWith('/api/v1/inbox/')), false);
  await other.close();

  const restricted = makeHarness({ handle: messagingReferenceHandler({ capabilities: ['accounts', 'reactions'] }) });
  const restrictedWorkspace = createInboxWorkspace();
  await restrictedWorkspace.open(restricted.client, todoThreadRow({ rootMessageId: 'om-root' }));
  assert.equal(restrictedWorkspace.hasConversation(), false);
  assert.equal(restrictedWorkspace.canSendGeneric(), false);
  assert.equal(restricted.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root'), false);
  assert.equal(restricted.calls.some((call) => pathOnly(call.path) === '/api/v1/messaging/lark/messages/om-root/thread'), false);
  await restrictedWorkspace.close();
});

test('source, account, and open/done filters keep generic connector rows out of mail', async () => {
  const rows = [
    item('mail-1'),
    item('chat-row', { source: 'chat', account: 'chat-a', account_name: 'Work chat', conversation: { source: 'chat', id: 'conversation-1', account: 'chat-a' } }),
    item('github-row', { source: 'github', account: 'github', account_name: 'GitHub', connector: { thread: 'pr-1', label: 'Review requested', can_reply: false } }),
    item('mail-done', { done_at: '2026-11-10T10:00:00Z' })
  ];
  const f = makeHarness({ rows });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  workspace.statusFilter = 'open';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-1', 'chat-row', 'github-row']);
  workspace.sourceFilter = 'mail';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-1']);
  workspace.sourceFilter = 'all'; workspace.accountFilter = 'chat-a';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['chat-row']);
  workspace.accountFilter = 'all'; workspace.statusFilter = 'done';
  assert.deepEqual(workspace.filteredItems.map((entry) => entry.id), ['mail-done']);
  assert.equal(workspace.isMail(rowFor(rows[2])), false);
  assert.ok(workspace.sourceOptions.includes('github'));
  await workspace.close();
});

test('mail rows and their loaded details show the named IMAP folder without changing the account filter', async () => {
  const message = mailDetail('filed');
  message.mail.mailbox = 'Projects/通知';
  const f = makeHarness({ rows: [message], details: { filed: message } });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  const row = workspace.filteredItems[0];
  const expected = 'Mail · mail-a@example.test · Projects/通知';
  assert.equal(inboxRowSourceLabel(row.data(), 'Mail'), expected);
  assert.deepEqual(workspace.accountOptions, ['all', 'mail-a']);
  await workspace.openRow(row);
  assert.equal(inboxRowSourceLabel(workspace.selected.data(), 'Mail'), expected);
  for (const folder of [undefined, '', 'InBoX']) {
    assert.equal(inboxRowSourceLabel(item('default', {mail: {mailbox: folder}}), 'Mail'), 'Mail · mail-a@example.test');
  }
  assert.equal(inboxRowSourceLabel(item('spaces', {mail: {mailbox: ' INBOX '}}), 'Mail'), 'Mail · mail-a@example.test ·  INBOX ');
  await workspace.close();
});

test('a merged row keeps its manager on detail and conversation reads without changing profile selection', async () => {
  const chat = conversationDetail('cross-manager-chat', { fields: { manager: 'work' } });
  const f = makeHarness({ manager: 'personal', rows: [chat], details: { 'cross-manager-chat': chat } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  const list = f.calls.find((call) => pathOnly(call.path) === '/api/v1/inbox');
  assert.ok(list);
  assert.equal(queryValue(list.path, 'manager'), 'personal');
  assert.equal(workspace.items[0].manager, 'work');
  await workspace.openRow(workspace.items[0]);
  assert.equal(f.client.profile.manager, 'personal');
  assert.equal(workspace.selected.manager, 'work');
  const detail = f.calls.find((call) => pathOnly(call.path) === '/api/v1/inbox/cross-manager-chat');
  assert.ok(detail);
  assert.equal(queryValue(detail.path, 'manager'), 'work');
  assert.equal(detail.manager, 'personal', 'the captured repository remains bound to the selected profile');
  const page = f.calls.find((call) => pathOnly(call.path) === '/api/v1/messaging/chat/conversations/conversation-1/messages');
  assert.ok(page);
  assert.equal(queryValue(page.path, 'manager'), 'work');
  assert.equal(f.client.profile.manager, 'personal');
  await workspace.close();
});

test('done, reopen, and handoff writes keep the selected row owner and route the acknowledged conversation', async () => {
  const detail = mailDetail('cross-manager-mail', 51, 'target-v1', { manager: 'work' });
  const f = makeHarness({ manager: 'personal', details: { 'cross-manager-mail': detail } });
  const workspace = createInboxWorkspace(), scoped = rowFor(detail); scoped.group=f.client.profile.id; await workspace.open(f.client, scoped);
  assert.equal(await workspace.processInbox(), true); assert.equal(workspace.selected.key(),scoped.key());
  assert.equal(await workspace.processInbox(), true);
  const target = await workspace.handoff('Review this with me');
  assert.ok(target);
  assert.equal(target.kind, 'conversation');
  assert.equal(target.id, 'main-session');
  assert.equal(target.session, 'main-session');
  assert.equal(target.machine, 'server');
  assert.equal(target.manager, 'work');
  assert.equal(workspace.selected.manager, 'work');
  assert.equal(workspace.detail.handoffs.length, 1);
  const writes = f.calls.filter((call) => call.method === 'POST');
  assert.deepEqual(writes.map((call) => [pathOnly(call.path), call.body.done]), [
    ['/api/v1/inbox/cross-manager-mail/done', true],
    ['/api/v1/inbox/cross-manager-mail/done', false],
    ['/api/v1/inbox/cross-manager-mail/handoff', undefined]
  ]);
  assert.deepEqual(writes.map((call) => queryValue(call.path, 'manager')), ['work', 'work', 'work']);
  assert.equal(f.client.profile.manager, 'personal');
  await workspace.close();
});

test('handoff recovers an ACK without a session target from the latest detail handoff', async () => {
  const detail = item('cross-manager-mail', { manager: 'work' });
  const f = makeHarness({ manager: 'personal', details: { 'cross-manager-mail': detail }, handle: async (call) => {
    if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) return { item: detail, session: {} };
    if (call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/cross-manager-mail') return {
      ...detail, handoffs: [{ machine_id: 'server', session_id: 'recovered-main', at: '2026-11-11T10:00:00Z' }]
    };
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  const target = await workspace.handoff('Review this with me');
  assert.ok(target);
  assert.equal(target.id, 'recovered-main');
  assert.equal(target.manager, 'work');
  assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
  assert.equal(f.calls.filter((call) => call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/cross-manager-mail').length, 2);
  await workspace.close();
});

test('pending and unknown handoff receipts preserve the draft and block another send', async () => {
  for (const receipt of [
    { name: 'pending', failure: new HttpFailure(202, 'result_unknown', true, true) },
    { name: 'unknown', failure: new HttpFailure(0, 'result_unknown', true, false) }
  ]) {
    const detail = item('mail-1');
    const f = makeHarness({ details: { 'mail-1': detail }, handle: async (call) => {
      if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) throw receipt.failure;
      return undefined;
    } });
    const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
    assert.equal(await workspace.handoff('Review this with me'), undefined);
    assert.equal(workspace.writeState, receipt.name);
    assert.equal(workspace.handoffDraft, 'Review this with me');
    assert.equal(await workspace.handoff('Review this with me'), undefined);
    assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
    await workspace.close();
  }
});

test('an acknowledged handoff with a failed target reread stays handed off', async () => {
  const detail = item('mail-1');
  let detailReads = 0;
  const f = makeHarness({ details: { 'mail-1': detail }, handle: async (call) => {
    if (call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')) return { item: detail, session: {} };
    if (call.method === 'GET' && pathOnly(call.path) === '/api/v1/inbox/mail-1') {
      detailReads++;
      if (detailReads > 1) throw new HttpFailure(503, 'temporary');
      return detail;
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  assert.equal(await workspace.handoff('Review this with me'), undefined);
  assert.equal(workspace.writeState, 'handed_off');
  assert.equal(workspace.handoffDraft, '');
  assert.equal(workspace.error, 'inbox_handoff_target_unavailable');
  assert.equal(detailReads, 2);
  assert.equal(f.calls.filter((call) => call.method === 'POST' && pathOnly(call.path).endsWith('/handoff')).length, 1);
  await workspace.close();
});

test('a confirmed mail reply sends the UID and version from the shown detail', async () => {
  const detail = mailDetail();
  const f = makeHarness({ rows: [detail], details: { 'mail-1': detail } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  workspace.setReplyDraft('Approved response'); await workspace.draftWrite;
  const fingerprint = workspace.replyConfirmationSnapshot('Approved response');
  assert.equal(await workspace.replyInbox('Approved response', fingerprint), true);
  const sent = f.calls.find((call) => call.path.includes('/inbox/mail-1/reply'));
  assert.ok(sent);
  assert.match(sent.path, /manager=work$/);
  assert.equal(sent.body.expected_uid, 31);
  assert.equal(sent.body.expected_version, 'target-v1');
  assert.equal(sent.body.text, 'Approved response');
  await workspace.close();
});

test('a stale confirmed mail target refreshes detail and rejects the old confirmation', async () => {
  const first = mailDetail('mail-1', 31, 'target-v1');
  const next = mailDetail('mail-1', 32, 'target-v2');
  let detailReads = 0;
  const f = makeHarness({ rows: [first], details: { 'mail-1': first }, handle: async (call) => {
    if (call.path.includes('/api/v1/inbox/mail-1?manager=')) {
      detailReads++;
      return detailReads === 1 ? first : next;
    }
    if (call.path.includes('/inbox/mail-1/reply')) throw new HttpFailure(409, 'mail_reply_target_changed');
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(first));
  workspace.setReplyDraft('Answer'); await workspace.draftWrite;
  const oldConfirmation = workspace.replyConfirmationSnapshot('Answer');
  assert.equal(await workspace.replyInbox('Answer', oldConfirmation), false);
  assert.equal(workspace.replyTargetChanged, true);
  assert.equal(workspace.replyTargetSnapshot(), JSON.stringify(['work', 'mail', 'mail-a', 'mail-a', 'INBOX', '32', 'target-v2', '', '', '', '', '', '', false, '',
    'inbox', '', '', '', '', '', '', '']));
  const replyCalls = f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply'));
  assert.equal(replyCalls.length, 1);
  assert.equal(await workspace.replyInbox('Answer', oldConfirmation), false);
  assert.equal(f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply')).length, 1);
  await workspace.close();
});

test('delayed detail from a replaced connection cannot update the selected item', async () => {
  const listItem = item('mail-1', { preview: 'List preview' });
  let releaseDetail, entered;
  const requestEntered = new Promise((resolve) => { entered = resolve; });
  const f = makeHarness({ rows: [listItem], handle: async (call) => {
    if (call.path.includes('/api/v1/inbox/mail-1?manager=')) {
      entered(); return new Promise((resolve) => { releaseDetail = resolve; });
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  const opening = workspace.openRow(rowFor(listItem)); await requestEntered;
  f.state.generation++; f.state.manager = 'personal'; f.client.profile.manager = 'personal';
  workspace.onDisconnected();
    releaseDetail({ ...listItem, preview: 'Stale detail' });
  await opening;
  assert.equal(WirePreview(workspace.detail), 'List preview');
  await workspace.close();
});

function WirePreview(detail) { return typeof detail.preview === 'string' ? detail.preview : ''; }

test('a delayed reply completion from the old scope never uses the replacement repository', async () => {
  const detail = mailDetail();
  let releaseSend, entered;
  const requestEntered = new Promise((resolve) => { entered = resolve; });
  const f = makeHarness({ rows: [detail], details: { 'mail-1': detail }, handle: async (call) => {
    if (call.path.includes('/inbox/mail-1/reply')) {
      entered(); return new Promise((resolve) => { releaseSend = resolve; });
    }
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(detail));
  const fingerprint = workspace.replyConfirmationSnapshot('A confirmed reply');
  const sending = workspace.replyInbox('A confirmed reply', fingerprint); await requestEntered;
  const oldRepo = f.state.repo;
  f.state.generation++; f.state.manager = 'personal'; f.client.profile.manager = 'personal';
  f.state.repo = new HubRepository(new EndpointConfig('https://other.example.test', 'hub-2', '', '', 'personal'), testStore());
  releaseSend({ ...detail, preview: 'Stale completion' });
  assert.equal(await sending, false);
  assert.equal(f.calls.filter((call) => call.path.includes('/inbox/mail-1/reply')).length, 1);
  assert.equal(f.state.repo === oldRepo, false);
  assert.equal(workspace.detail.preview, detail.preview);
  await workspace.close();
});

test('generic pagination keeps message IDs distinct and restores a target-scoped draft', async () => {
  const chat = conversationDetail();
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat }, handle: async (call) => {
    if (call.path.includes('/conversations/conversation-1/messages') && call.path.includes('before=opaque-cursor'))
      return { account: 'chat-a', messages: [message('m-0', '9', 'Older'), message('m-1', '10', 'Duplicate page copy')], has_older: false };
    if (call.path.includes('/conversations/conversation-1/messages'))
      return { account: 'chat-a', messages: [message('m-1', '10', 'Hello'), message('m-2', '11', 'World')], has_older: true, older_cursor: 'opaque-cursor' };
    return undefined;
  } });
  const row = rowFor(chat), workspace = createInboxWorkspace(); await workspace.open(f.client, row);
  assert.deepEqual(workspace.feedMessages.map((entry) => [entry.id, entry.position]), [['m-1', '10'], ['m-2', '11']]);
  await workspace.loadOlder();
  assert.deepEqual(workspace.feedMessages.map((entry) => [entry.id, entry.position]), [['m-0', '9'], ['m-1', '10'], ['m-2', '11']]);
  workspace.setThreadTarget('m-1', false); workspace.setReplyDraft('Draft reply'); await workspace.draftWrite;
  await workspace.close();
  const restored = createInboxWorkspace(); await restored.open(f.client, row);
  assert.equal(restored.replyDraft, 'Draft reply');
  assert.equal(restored.threadReplyTo, 'm-1');
  assert.equal(restored.threadReply, false);
  await restored.close();
});

test('generic message actions honor per-message reply and reaction permissions', async () => {
  const chat = conversationDetail();
  const restricted = { ...message('m-restricted', '10', 'Read only'), can_reply: false, can_react: false, reactions: [{ key: '👍', count: 1 }] };
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat }, handle: async (call) => {
    if (pathOnly(call.path) === '/api/v1/messaging/chat/conversations/conversation-1/messages')
      return { account: 'chat-a', messages: [restricted], has_older: false };
    return undefined;
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(chat));
  const target = workspace.feedMessages[0];
  assert.equal(workspace.canReplyToMessage(target), false);
  assert.equal(workspace.canReact(target), false);
  workspace.setThreadTarget(target.id, false);
  assert.equal(workspace.threadReplyTo, '');
  await workspace.close();
});

test('compose confirmation binds account and all recipients to the current draft', async () => {
  const f = makeHarness();
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  await workspace.openMailCompose();
  workspace.setMailComposeField('to', 'first@example.test');
  workspace.setMailComposeField('cc', 'copy@example.test');
  workspace.setMailComposeField('subject', 'Status');
  workspace.setMailComposeField('text', 'The approved message');
  await workspace.composeWrite;
  const old = workspace.mailComposeSnapshot(), oldConfirmation = workspace.mailComposeConfirmation(old);
  workspace.setMailComposeField('to', 'changed@example.test'); await workspace.composeWrite;
  assert.equal(await workspace.sendMailCompose(old, oldConfirmation), false);
  assert.equal(f.calls.filter((call) => pathOnly(call.path) === '/api/v1/mail/send').length, 0);
  const current = workspace.mailComposeSnapshot(), confirmation = workspace.mailComposeConfirmation(current);
  assert.equal(await workspace.sendMailCompose(current, confirmation), true);
  const send = f.calls.find((call) => pathOnly(call.path) === '/api/v1/mail/send');
  assert.deepEqual(send.body.to, [{ name: '', email: 'changed@example.test' }]);
  assert.deepEqual(send.body.cc, [{ name: '', email: 'copy@example.test' }]);
  assert.equal(send.body.account_id, 'mail-a');
  await workspace.close();
});

test('pending compose receipts retain the draft and prevent a second send after restore', async () => {
  const f = makeHarness({ handle: async (call) => pathOnly(call.path) === '/api/v1/mail/send' ? { state: 'pending' } : undefined });
  const workspace = createInboxWorkspace(); await workspace.open(f.client); await workspace.openMailCompose();
  workspace.setMailComposeField('to', 'first@example.test');
  workspace.setMailComposeField('subject', 'Status'); workspace.setMailComposeField('text', 'Keep this draft');
  await workspace.composeWrite;
  const first = workspace.mailComposeSnapshot();
  assert.equal(await workspace.sendMailCompose(first, workspace.mailComposeConfirmation(first)), false);
  assert.equal(workspace.mailComposeState, 'pending');
  assert.equal(workspace.mailComposeBlocked, true);
  workspace.closeMailCompose(); await workspace.openMailCompose();
  assert.equal(workspace.mailComposeText, 'Keep this draft');
  assert.equal(workspace.mailComposeBlocked, true);
  assert.equal(f.calls.filter((call) => pathOnly(call.path) === '/api/v1/mail/send').length, 1);
  await workspace.close();
});

test('a pending attachment upload blocks a different client ID for the same conversation', async () => {
  const chat = conversationDetail();
  let byteCount = 0;
  const f = makeHarness({ rows: [chat], details: { 'chat-1': chat },
    bytes: async () => {
      byteCount++;
      return { data: new TextEncoder().encode('{"state":"pending"}').buffer, contentType: 'application/json' };
    } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(chat));
  workspace.setAttachment(new InboxAttachmentDraft('notes.txt', 'text/plain', 'file', new TextEncoder().encode('hello').buffer));
  assert.equal(await workspace.sendAttachment(), false);
  assert.equal(workspace.writeState, 'pending');
  assert.ok(workspace.attachment);
  assert.equal(await workspace.sendAttachment(), false);
  assert.equal(byteCount, 1);
  assert.equal(f.byteCalls.length, 1);
  await workspace.close();
});

test('a superseded list metadata response cannot replace newer data or clear its loading state', async () => {
  let phase = 'initial', oldSources, newItems, enteredOld, enteredNew;
  const oldStarted = new Promise(resolve => { enteredOld = resolve; }), newStarted = new Promise(resolve => { enteredNew = resolve; });
  const f = makeHarness({ rows: [item('first')], handle: async call => {
    if (pathOnly(call.path) === '/api/v1/messaging' && phase === 'old') { enteredOld(); return new Promise(resolve => { oldSources = resolve; }); }
    if (pathOnly(call.path) === '/api/v1/inbox' && phase === 'new') { enteredNew(); return new Promise(resolve => { newItems = resolve; }); }
    if (pathOnly(call.path) === '/api/v1/messaging' && phase === 'new') return { sources: [{ id: 'fresh-source' }] };
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  workspace.search = 'retain search'; workspace.sourceFilter = 'mail'; workspace.replyDraft = 'retain draft';
  phase = 'old'; const older = workspace.refresh(); await oldStarted;
  phase = 'new'; const latest = workspace.refresh(); await newStarted;
  oldSources({ sources: [{ id: 'obsolete-source' }] }); await older;
  assert.equal(workspace.loading, true); assert.notEqual(workspace.sourceDefinitions[0].id, 'obsolete-source');
  newItems({ items: [item('foreign', { manager: 'other-manager' }), item('newest')] }); await latest;
  assert.deepEqual(workspace.items.map(row => row.id), ['foreign', 'newest']);
  assert.equal(workspace.items[0].manager, 'other-manager'); assert.equal(workspace.sourceDefinitions[0].id, 'fresh-source');
  assert.equal(workspace.loading, false); assert.equal(workspace.search, 'retain search'); assert.equal(workspace.sourceFilter, 'mail');
  assert.equal(workspace.replyDraft, 'retain draft'); await workspace.close();
});

test('a late failed inbox read cannot overwrite a newer refresh with an error', async () => {
  let phase = 'initial', rejectOld, resolveNew, enteredOld, enteredNew;
  const oldStarted = new Promise(resolve => { enteredOld = resolve; }), newStarted = new Promise(resolve => { enteredNew = resolve; });
  const f = makeHarness({ rows: [item('first')], handle: async call => {
    if (pathOnly(call.path) !== '/api/v1/inbox') return undefined;
    if (phase === 'old') { enteredOld(); return new Promise((_resolve, reject) => { rejectOld = reject; }); }
    if (phase === 'new') { enteredNew(); return new Promise(resolve => { resolveNew = resolve; }); }
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);
  phase = 'old'; const older = workspace.refresh(); await oldStarted;
  phase = 'new'; const latest = workspace.refresh(); await newStarted;
  rejectOld(new Error('obsolete_failure')); await older;
  assert.equal(workspace.loading, true); assert.equal(workspace.error, '');
  resolveNew({ items: [item('current')] }); await latest;
  assert.deepEqual(workspace.items.map(row => row.id), ['current']); assert.equal(workspace.error, ''); await workspace.close();
});

test('an inbox list refresh never dispatches through a repository replaced by a scope change', async () => {
  const f = makeHarness({ rows: [item('first')] }), workspace = createInboxWorkspace(); await workspace.open(f.client);
  f.calls.length = 0;
  f.state.repo = {};
  await workspace.refresh();
  assert.equal(f.calls.length, 0); assert.deepEqual(workspace.items.map(row => row.id), ['first']);
  await workspace.close();
});


test('refreshing an inbox detail preserves its captured Hub routing identity',async()=>{
 const data=item('scoped-detail'),{client}=makeHarness({rows:[data],details:{'scoped-detail':data}}),workspace=createInboxWorkspace(),row=rowFor(data);
 row.group=client.profile.id;await workspace.open(client,row);assert.equal(workspace.selected.key(),row.key());await workspace.close();
});


test('successful handoff keeps the captured Hub key for both direct and reread acknowledgments',async()=>{
 for(const direct of [true,false]){
  const data=item('scoped-handoff',{handoffs:[{machine_id:'server',session_id:'main-session'}]}),f=makeHarness({rows:[data],details:{'scoped-handoff':data},handle:async c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')?{item:data,session:direct?{machine_id:'server',session_id:'main-session'}:{}}:undefined}),w=createInboxWorkspace(),row=rowFor(data);
  row.group=f.client.profile.id;await w.open(f.client,row);const target=await w.handoff('Review');assert.equal(w.selected.key(),row.key());assert.equal(target.session,'main-session');assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')).length,1);await w.close();
 }
});


test('acknowledged reply retains the captured Hub key and clears its stored draft',async()=>{
 const data=mailDetail('scoped-reply'),f=makeHarness({rows:[data],details:{'scoped-reply':data}}),w=createInboxWorkspace(),row=rowFor(data);row.group=f.client.profile.id;await w.open(f.client,row);w.replyDraft='Reply once';w.setReplyDraft('Reply once');await w.draftWrite;
 assert.equal(await w.replyInbox('Reply once',w.replyConfirmationSnapshot('Reply once')),true);assert.equal(w.selected.key(),row.key());assert.equal(w.replyDraft,'');await w.close();
});

test('account lookup acquires send admission before awaiting and an unknown result cannot be cleared by Process',async()=>{
 const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
 const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
  if(hold&&pathOnly(call.path)==='/api/v1/messaging/chat/me')await gate;
  if(call.method==='POST'&&pathOnly(call.path).endsWith('/messages'))throw new HttpFailure(0,'result_unknown',true);
 }});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setReplyDraft('Keep this');await workspace.draftWrite;hold=true;
 const first=workspace.sendConversation('Keep this');assert.equal(workspace.writeState,'sending');assert.equal(workspace.canWrite(),false);
 assert.equal(await workspace.sendConversation('Keep this'),false);assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.handoff('Keep this'),undefined);
 release();assert.equal(await first,false);assert.equal(workspace.writeState,'unknown');assert.equal(workspace.replyDraft,'Keep this');
 assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.sendConversation('Keep this'),false);
 assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/messages')).length,1);await workspace.close();
});

test('attachment account lookup and a hidden handoff share the write gate',async()=>{
 for(const operation of ['attachment','handoff']){
  const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
  const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
   if(hold&&operation==='attachment'&&pathOnly(call.path)==='/api/v1/messaging/chat/me')await gate;
   if(hold&&operation==='handoff'&&pathOnly(call.path).endsWith('/handoff')){await gate;throw new HttpFailure(0,'result_unknown',true);}
  },bytes:async()=>({data:new TextEncoder().encode('{"state":"pending"}').buffer,contentType:'application/json'})});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));hold=true;
  const first=operation==='attachment'?workspace.sendAttachment():workspace.handoff('Synthetic handoff');
  assert.equal(workspace.canWrite(),false,operation);assert.equal(await workspace.sendConversation('Do not resend'),false);assert.equal(await workspace.sendAttachment(),false);assert.equal(await workspace.processInbox(),false);
  release();await first;assert.equal(workspace.writeState,operation==='attachment'?'pending':'unknown');assert.equal(workspace.canWrite(),false);
  assert.equal(await workspace.processInbox(),false);assert.equal(await workspace.handoff('Do not resend'),undefined);
  assert.equal(f.byteCalls.length,operation==='attachment'?1:0);assert.equal(f.calls.filter(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/handoff')).length,operation==='handoff'?1:0);await workspace.close();
 }
});

test('disconnect distinguishes a known-unsent account lookup from an outbound write',async()=>{
 for(const phase of ['lookup','outbound']){
  const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
  const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{
   if(hold&&((phase==='lookup'&&pathOnly(call.path).endsWith('/me'))||(phase==='outbound'&&call.method==='POST'&&pathOnly(call.path).endsWith('/messages'))))await gate;
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setReplyDraft('Retained');await workspace.draftWrite;hold=true;
  const request=workspace.sendConversation('Retained');
  if(phase==='outbound')await waitFor(()=>f.calls.some(c=>c.method==='POST'&&pathOnly(c.path).endsWith('/messages')));
  workspace.onDisconnected();f.state.generation++;hold=false;release();await request;
  assert.equal(workspace.writeState,phase==='lookup'?'failed':'unknown');await workspace.reconnect();
  assert.equal(workspace.writeState,phase==='lookup'?'failed':'unknown');assert.equal(workspace.canWrite(),phase==='lookup');assert.equal(workspace.replyDraft,'Retained');await workspace.close();
 }
});

test('an attachment freezes its confirmed reply target before the account lookup',async()=>{
 const chat=conversationDetail();let hold=false,release;const gate=new Promise(resolve=>release=resolve);
 const f=makeHarness({rows:[chat],details:{'chat-1':chat},handle:async call=>{if(hold&&pathOnly(call.path).endsWith('/me'))await gate;},bytes:async()=>({data:new TextEncoder().encode('{}').buffer,contentType:'application/json'})});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(chat));workspace.setThreadTarget('m-1',true);
 workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));hold=true;
 const request=workspace.sendAttachment();workspace.threadReplyTo='';workspace.threadReply=false;release();await request;
 assert.equal(f.byteCalls.length,1);assert.equal(queryValue(f.byteCalls[0].path,'reply_to'),'m-1');assert.equal(queryValue(f.byteCalls[0].path,'thread'),'1');await workspace.close();
});

test('a non-generic reply keeps its capability visible while an uncertain write blocks submission',async()=>{
 const data=mailDetail();const f=makeHarness({rows:[data],details:{'mail-1':data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
 workspace.replyDraft='Do not hide';workspace.writeState='unknown';assert.equal(workspace.canReplyToItem(),true);assert.equal(workspace.canWrite(),false);
 assert.equal(await workspace.replyInbox('Do not hide',workspace.replyConfirmationSnapshot('Do not hide')),false);assert.equal(workspace.replyDraft,'Do not hide');assert.equal(workspace.writeState,'unknown');await workspace.close();
});

test('disconnect during journal admission prevents every old item write from reaching transport',async()=>{
 for(const operation of ['conversation','reply','process','handoff']){
  const data=operation==='conversation'?conversationDetail():mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  let entered,release;const started=new Promise(resolve=>entered=resolve),gate=new Promise(resolve=>release=resolve),begin=f.repo.mutations.begin.bind(f.repo.mutations);
  f.repo.mutations.begin=async(...args)=>{entered();await gate;return begin(...args);};
  const request=operation==='conversation'?workspace.sendConversation('Synthetic'):operation==='reply'?workspace.replyInbox('Synthetic',workspace.replyConfirmationSnapshot('Synthetic')):operation==='process'?workspace.processInbox():workspace.handoff('Synthetic');
  await started;workspace.onDisconnected();f.state.generation++;release();await request;await workspace.reconnect();
  assert.equal(f.calls.filter(call=>call.method==='POST').length,0,operation);assert.equal(workspace.writeState,'failed',operation);assert.equal(workspace.canWrite(),true,operation);await workspace.close();
 }
});

test('processing and malformed attachment receipts retain uncertain-write protection',async()=>{
 for(const outcome of ['pending','unknown']){
  const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},handle:async call=>{
   if(call.method==='POST'&&pathOnly(call.path).endsWith('/done'))throw new HttpFailure(202,'result_unknown',true,outcome==='pending');
  }});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));assert.equal(await workspace.processInbox(),false);assert.equal(workspace.writeState,outcome);assert.equal(await workspace.processInbox(),false);assert.equal(workspace.canWrite(),false);await workspace.close();
 }
 for(const bytes of [new Uint8Array([255]),new TextEncoder().encode(JSON.stringify({extra:'x'.repeat(4*1024*1024)})),...['not JSON','','null','[]','42','"receipt"','{"message_id":42}','{"message_id":null}',JSON.stringify({message_id:'x'.repeat(201)})].map(value=>new TextEncoder().encode(value))]){
  const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},bytes:async()=>({data:bytes.buffer,contentType:'application/json'})});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));assert.equal(await workspace.sendAttachment(),false);assert.equal(workspace.writeState,'unknown');assert.equal(await workspace.sendAttachment(),false);assert.equal(f.byteCalls.length,1);assert.equal(workspace.canWrite(),false);await workspace.close();
 }
});

test('a successful reply stays sent if later local draft cleanup fails',async()=>{
 const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.replyDraft='One synthetic message';workspace.persistDraft=async()=>{throw new Error('local storage unavailable');};
 assert.equal(await workspace.sendConversation('One synthetic message'),true);assert.equal(workspace.writeState,'sent');assert.equal(workspace.replyDraft,'');assert.equal(f.calls.filter(call=>call.method==='POST'&&pathOnly(call.path).endsWith('/messages')).length,1);await workspace.close();
});

test('a new write resets outbound admission after a successful write in the same workspace',async()=>{
 for(const operation of ['reply','process','handoff']){
  const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data}});const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));
  assert.equal(await workspace.replyInbox('First',workspace.replyConfirmationSnapshot('First')),true);
  let entered,release;const started=new Promise(resolve=>entered=resolve),gate=new Promise(resolve=>release=resolve),begin=f.repo.mutations.begin.bind(f.repo.mutations);
  f.repo.mutations.begin=async(...args)=>{entered();await gate;return begin(...args);};
  const request=operation==='reply'?workspace.replyInbox('Second',workspace.replyConfirmationSnapshot('Second')):operation==='process'?workspace.processInbox():workspace.handoff('Second');
  await started;workspace.onDisconnected();f.state.generation++;release();await request;await workspace.reconnect();
  assert.equal(workspace.writeState,'failed',operation);assert.equal(workspace.canWrite(),true,operation);assert.equal(f.calls.filter(call=>call.method==='POST').length,1,operation);await workspace.close();
 }
});

test('a reply receipt for a different item is uncertain and cannot leave an actionable sending state',async()=>{
 const data=mailDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},handle:async call=>call.method==='POST'&&pathOnly(call.path).endsWith('/reply')?{item:mailDetail('another-item')}:undefined});
 const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.setReplyDraft('Keep this');await workspace.draftWrite;
 assert.equal(await workspace.replyInbox('Keep this',workspace.replyConfirmationSnapshot('Keep this')),false);assert.equal(workspace.writeState,'unknown');assert.equal(workspace.replyDraft,'Keep this');assert.equal(workspace.canWrite(),false);await workspace.close();
 const reopened=createInboxWorkspace();await reopened.open(f.client,rowFor(data));assert.equal(reopened.replyDraft,'Keep this');
 assert.equal(await reopened.replyInbox('Keep this',reopened.replyConfirmationSnapshot('Keep this')),false);assert.equal(reopened.writeState,'unknown');
 assert.equal(f.calls.filter(call=>call.method==='POST'&&pathOnly(call.path).endsWith('/reply')).length,1);await reopened.close();
});


test('attachment receipt accepts an empty object or a bounded Unicode message id without resending',async()=>{
 for(const receipt of [{},{message_id:'m-1'},{message_id:'😀'.repeat(200)}]){
  const data=conversationDetail();const f=makeHarness({rows:[data],details:{[data.id]:data},bytes:async()=>({data:new TextEncoder().encode(JSON.stringify(receipt)).buffer,contentType:'application/json'})});
  const workspace=createInboxWorkspace();await workspace.open(f.client,rowFor(data));workspace.setAttachment(new InboxAttachmentDraft('notes.txt','text/plain','file',new TextEncoder().encode('synthetic').buffer));
  assert.equal(await workspace.sendAttachment(),true);assert.equal(workspace.writeState,'sent');assert.equal(workspace.attachment,undefined);assert.equal(f.byteCalls.length,1);assert.equal(await workspace.sendAttachment(),false);assert.equal(f.byteCalls.length,1);await workspace.close();
 }
});

test('item writes keep malformed receipts unknown across restored storage without clearing drafts or dispatching twice', async () => {
  const session = { machine_id: 'server', session_id: 'untrusted-target' };
  for (const operation of ['reply', 'done', 'handoff']) {
    const receipts = ['', '{}', 'null', '[]', '42', '""', '{"id":""}', '{"id":42}', '{"id":"other-item"}',
      '{"item":{}}', '{"item":null}', '{"id":"mail-1","item":null}', '{"id":"mail-1","item":{}}', '{"item":[]}', '{"item":{"id":42}}', JSON.stringify({ item: { id: 'other-item' }, session })];
    if (operation === 'handoff') receipts.push(JSON.stringify({ id: 'mail-1', session }));
    for (const raw of receipts) {
      const data = mailDetail(), f = makeHarness({ rows: [data], details: { [data.id]: data } });
      const originalRequest = f.repo.transport.request.bind(f.repo.transport);
      f.repo.transport.request = async (path, method = 'GET', body = '', op = '') => {
        if (method === 'POST' && pathOnly(path).endsWith('/' + operation)) {
          f.calls.push({ path, method, body: body ? JSON.parse(body) : {}, op });
          return raw;
        }
        return originalRequest(path, method, body, op);
      };
      const run = (workspace) => operation === 'reply' ? workspace.replyInbox('Retain this draft', workspace.replyConfirmationSnapshot('Retain this draft')) :
        operation === 'done' ? workspace.processInbox() : workspace.handoff('Retain this draft');
      const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(data));
      workspace.setReplyDraft('Retain this draft'); await workspace.draftWrite;
      assert.equal(await run(workspace), operation === 'handoff' ? undefined : false, operation + ':' + raw);
      assert.equal(workspace.writeState, 'unknown'); assert.equal(workspace.replyDraft, 'Retain this draft');
      if (operation === 'handoff') assert.equal(workspace.handoffDraft, 'Retain this draft');
      const blocked = f.repo.mutations.blocked(); assert.equal(blocked.length, 1); assert.equal(blocked[0].state, 'unknown');
      await workspace.close();

      // A new store owner must restore the persisted journal, rather than use its in-memory records.
      const restoredLocal = { get: key => f.local.get(key), put: (key, value) => f.local.put(key, value), remove: key => f.local.remove(key) };
      const restoredRepo = new HubRepository(new EndpointConfig('https://hub.example.test', 'hub-1', '', '', 'work'), restoredLocal);
      f.state.repo = restoredRepo;
      const reopened = createInboxWorkspace(); await reopened.open(f.client, rowFor(data));
      assert.equal(reopened.replyDraft, 'Retain this draft');
      assert.equal(await run(reopened), operation === 'handoff' ? undefined : false);
      assert.equal(reopened.writeState, 'unknown'); assert.equal(restoredRepo.mutations.blocked()[0].state, 'unknown');
      assert.equal(f.calls.filter(call => call.method === 'POST').length, 1, operation + ':' + raw);
      assert.equal(reopened.replyDraft, 'Retain this draft'); await reopened.close();
    }
  }
});

test('reply and process accept a matching direct entry or item envelope before completing their journal', async () => {
  for (const operation of ['reply', 'done']) for (const wrapped of [false, true]) {
    const data = mailDetail(), updated = { ...data, done: operation === 'done' };
    const f = makeHarness({ rows: [data], details: { [data.id]: data }, handle: async call =>
      call.method === 'POST' && pathOnly(call.path).endsWith('/' + operation) ? (wrapped ? { item: updated } : updated) : undefined });
    const workspace = createInboxWorkspace(); await workspace.open(f.client, rowFor(data));
    workspace.setReplyDraft('One reply'); await workspace.draftWrite;
    assert.equal(operation === 'reply' ? await workspace.replyInbox('One reply', workspace.replyConfirmationSnapshot('One reply')) : await workspace.processInbox(), true);
    assert.equal(workspace.detail.id, data.id); assert.equal(f.repo.mutations.blocked().length, 0);
    if (operation === 'reply') { assert.equal(workspace.writeState, 'sent'); assert.equal(workspace.replyDraft, ''); }
    else assert.equal(workspace.detail.done, true);
    await workspace.close();
  }
});

test('the phone Inbox bar honors Hub status, legacy triage, Done and the stored search choice', () => {
  const workspace=createInboxWorkspace();
  const make=(id,extra={})=>rowFor({id,title:id,source:'lark',account:'a',...extra});
  workspace.items=[make('review',{status:'action',tier:'noise'}),make('processing',{status:'working'}),
    make('report',{tier:'fyi'}),make('bulk',{tier:'noise'}),make('before-triage',{tier:'working'}),
    make('archived',{tier:'action',done_at:'2026-11-17T04:00:00Z'})];
  assert.equal(inboxTier({status:'unrecognized',tier:'noise'}),'noise');
  const view=()=>workspace.listView();
  assert.deepEqual(view().choices.map(x=>[x.key,x.count]),[['action',2],['working',1],['fyi',1],['noise',1],['done',1],['all',0]]);
  assert.deepEqual(workspace.filteredItems.map(x=>x.id),['review','before-triage']);
  workspace.statusFilter='fyi';workspace.setSearch('archived');
  assert.equal(workspace.statusFilter,'all');assert.deepEqual(workspace.filteredItems.map(x=>x.id),['archived']);
  workspace.statusFilter='done';workspace.setSearch('');assert.equal(workspace.statusFilter,'fyi');
  workspace.statusFilter='all';assert.deepEqual(view().sections.map(x=>x.key),['action','working','fyi','noise','done']);
  workspace.sourceFilter='mail';workspace.statusFilter='working';
  assert.deepEqual(view().choices.map(x=>x.key),['action','working','all']);
});

test('Inbox groups each open card under its source, orders Agent requests by their own time and searches their own text',async()=>{
  const rows=[{id:'dm',source:'lark',account:'chat',kind:'dm',title:'A message',tier:'action'},
    {id:'thread',source:'mail',account:'box',kind:'mail',title:'A thread',tier:'action'},
    {id:'topic',source:'lark',account:'chat',kind:'bot',title:'A group discussion',tier:'action'}];
  const q=(id,kind,time,extra={})=>({id,kind,manager:'work',machine_id:'machine',session_id:'session',session_title:'Review',created_at:time,...extra});
  const asks=[q('q','question','2026-01-02T11:00Z',{questions:[{question:'Which format?'}]}),
    q('p','plan','2026-01-02T10:00Z',{plan:'\n ## Support photos\n\n1. Details'}),
    q('cmd','permission','2026-01-02T12:00Z',{tool_name:'Bash',tool_input:{command:'swift test'}}),
    q('muted','plan','2026-01-02T09:00Z',{muted:true})];
  const f=makeHarness({rows,handle:async call=>{
    if (pathOnly(call.path)==='/api/v1/interactions') return {interactions:asks};
    if (pathOnly(call.path)==='/api/v1/mail/accounts') return {accounts:[{id:'box',email:'me@example.com'}]};
  }});
  const session=ResourceRow.from({session_id:'session',machine_id:'machine',manager:'work',title:'Recent chat title',last_text:'Last chat text'},'session');
  session.group=f.client.profile.id; f.client.sessions=[session];
  const workspace=createInboxWorkspace();await workspace.open(f.client);await waitFor(()=>workspace.waitingAgents.length===3 && workspace.filterAddresses.box);
  const section=workspace.listView().sections[0];
  assert.deepEqual(section.groups.map(g=>[g.key,g.rows.length]),[['agents',3],['lark',2],['mail:box',1]]);
  assert.deepEqual(section.groups[0].rows.map(row=>row.detail),['Support photos','Which format?','swift test']);
  assert.deepEqual(section.groups[0].rows.map(row=>row.title),['Review','Review','Review']);
  assert.equal(workspace.filterAccountName('box'),'me@example.com');assert.deepEqual(workspace.sourceAccounts,['box']);
  workspace.setSearch('Which format');assert.deepEqual(workspace.filteredItems.map(row=>row.detail),['Which format?']);
  workspace.setSearch('');workspace.kindFilter='agent';assert.equal(workspace.filteredItems.length,3);
  workspace.kindFilter='group';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['topic']);
  workspace.kindFilter='dm';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['dm']);
  workspace.kindFilter='';workspace.accountFilter='box';assert.deepEqual(workspace.filteredItems.map(row=>row.id),['thread']);
  await workspace.close();
});

test('server done cursors are read in order, overlapping recent rows win, and duplicate history pages stop',async()=>{
  const seen=[];
  const old={id:'old',title:'Earlier',source:'mail',account:'a',done_at:'2026-11-11T06:00:00Z'};
  const current={...old,id:'current',title:'Current',done_at:'2026-11-16T06:00:00Z'};
  const f=makeHarness({rows:[current],handle:async req=>{
    const path=pathOnly(req.path);
    if (path==='/api/v1/inbox/done/days') return {days:[{day:'2026-11-11',count:1}]};
    if (path!=='/api/v1/inbox/done')return undefined;
    seen.push(req.path);return {items:[{...current,title:'Stale copy'},old],next:{before:old.done_at,before_id:'old'}};
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client);workspace.statusFilter='done';
  await workspace.loadOlderDone();await workspace.loadOlderDone();await workspace.loadOlderDone();
  assert.deepEqual(workspace.filteredItems.map(x=>x.title),['Current','Earlier']);assert.equal(seen.length,2);
  assert.equal(queryValue(seen[1],'before_id'),'old');assert.equal(queryValue(seen[1],'manager'),'work');assert.equal(workspace.historyEnded,true);
  await workspace.close();
});

test('an outstanding history request cannot populate a closed or newly bound Inbox',async()=>{
  let entered,finish;const arrived=new Promise(r=>{entered=r});
  const f=makeHarness({handle:async req=>{
    if(pathOnly(req.path)!=='/api/v1/inbox/done')return undefined;
    entered();return new Promise(r=>{finish=r});
  }});
  const workspace=createInboxWorkspace();await workspace.open(f.client);
  const loading=workspace.loadOlderDone();await arrived;await workspace.close();
  finish({items:[{id:'old',source:'mail',done_at:'2026-11-12T00:00:00Z'}]});await loading;
  assert.deepEqual(workspace.doneItems,[]);
});

test('grouping open Inbox items by local calendar day keeps waiting Agents first and restores source grouping', () => {
  const workspace = createInboxWorkspace();
  const now = new Date(2026, 10, 23, 1, 15);
  function dated(id, days, source = 'lark') {
    const date = new Date(now.getFullYear(), now.getMonth(), now.getDate()-days, 23, 30);
    return rowFor({id, title:id, source, account:'mailbox', tier:'action', updated_at:date.toISOString()});
  }
  const waiting = ResourceRow.from({session_id:'s',machine_id:'m',title:'Agent'},'session');
  workspace.waitingAgents = [waiting];
  workspace.items = [dated('last week',7), dated('two days',2,'mail'), dated('today',0), dated('yesterday',1),
    dated('six days',6), dated('last month',30), dated('today later',-1,'mail'), rowFor({id:'undated',title:'undated',source:'lark'})];
  const timed = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(timed.groups.map(g => g.key), ['agents','time:today','time:yesterday','time:d:2026-11-21','time:d:2026-11-17','time:week','time:month']);
  assert.deepEqual(timed.groups[0].rows, [waiting]);
  assert.deepEqual(timed.groups[1].rows.map(r => r.id), ['today','today later']);
  assert.deepEqual(timed.groups.at(-1).rows.map(r => r.id), ['last month','undated']);
  assert.deepEqual(workspace.listView().sections[0].groups.map(g => g.key), ['agents','lark','mail:mailbox']);
  workspace.kindFilter='agent';
  assert.deepEqual(workspace.listView('', () => '', true, now).sections[0].groups, []);
  assert.equal(workspace.filteredItems[0], waiting);
});

test('Inbox time grouping preserves applied filters, does not add a heading to a single open bucket, and leaves in-progress rows flat', () => {
  const workspace = createInboxWorkspace();
  const now = new Date(2026,10,23,12);
  workspace.items=['action','working'].flatMap(tier => ['lark','mail'].map(source =>
    rowFor({id: tier+source, title: tier+source, tier, status:tier, source, account:'work', updated_at:now.toISOString()})));
  workspace.sourceFilter='lark';
  const only = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(only.groups, []); assert.deepEqual(only.rows.map(r=>r.id),['actionlark']);
  workspace.sourceFilter='all'; workspace.statusFilter='working';
  const working = workspace.listView('', () => '', true, now).sections[0];
  assert.deepEqual(working.groups, []); assert.equal(working.rows.length,2);
});

test('both compact Inbox list routes select the phone presentation and keep source details separate', () => {
  const source=readFileSync(new URL('../entry/src/main/ets/pages/Index.ets',import.meta.url),'utf8');
  const calls=source.split('InboxWorkspacePage({').slice(1);
  assert.equal(calls.length,2);
  for (const call of calls) {
    const argumentsLine=call.split('\n')[0];
    const binding=/\bphoneList:\s*([^,}]+)/.exec(argumentsLine);
    assert.ok(binding, 'each Inbox entry passes its phone presentation');
    const phoneList=new Function('name','return '+binding[1]);
    assert.equal(phoneList.call({wide:()=>false},'resources'),true);
    assert.equal(phoneList.call({wide:()=>true},'resources'),false);
    if (argumentsLine.includes("'resources'")) {
      for (const detail of ['inbox','todo_source','todo_thread']) {
        assert.equal(phoneList.call({wide:()=>false},detail),false);
      }
    }
  }
});

test('InboxWorkspace decodes Stage 1/2/3 linked_tasks, follow targets, now states, and connector thread_state with suggested excluded from list status_line', async () => {
  const detailRecord = {
    ...item('inb-1', {
      now: 'done_superseded',
      connector: { thread: 'gh-42', thread_state: 'merged', label: 'PR #42' },
      follow: {
        target_kind: 'task',
        task_id: 'task-c1',
        check_at: '2026-12-08T09:00:00Z',
        note: 'Verify deploy'
      },
      linked_tasks: [
        {
          id: 'task-s1',
          title: 'Suggested candidate',
          phase: 'working',
          via: 'link',
          link_id: 'lnk-s1',
          link_state: 'suggested',
          source_kind: 'judge',
          confidence: 'medium',
          progress_state: 'working',
          status_line: 'MUST NEVER LEAK TO LIST ROW'
        },
        {
          id: 'task-c1',
          title: 'Ship auth fix',
          phase: 'working',
          via: 'link',
          link_id: 'lnk-c1',
          link_state: 'confirmed',
          source_kind: 'manual',
          confidence: 'high',
          progress_state: 'working',
          progress_summary: 'Running integration tests',
          progress_on: 'CI suite',
          progress_at: '2026-12-07T08:30:00Z',
          leader_name: 'Auth Leader',
          leader_machine_id: 'mac-1',
          leader_session_id: 'sess-9',
          status_line: 'Auth Leader · Running integration tests'
        }
      ]
    })
  };
  const f = makeHarness({
    rows: [detailRecord],
    details: { 'inb-1': detailRecord },
    features: ['messaging', 'tasks_inbox_v1']
  });
  const workspace = createInboxWorkspace();
  await workspace.open(f.client);
  assert.equal(workspace.items.length, 1);
  const row = workspace.items[0];
  const primary = workspace.rowPrimaryConfirmedTask(row);
  assert.ok(primary);
  assert.equal(primary.id, 'task-c1');
  assert.equal(primary.status_line, 'Auth Leader · Running integration tests');
  assert.equal(workspace.rowNowState(row), 'done_superseded');
  assert.equal(workspace.rowConnectorThreadState(row), 'merged');
  const rowTarget = workspace.rowFollowTarget(row);
  assert.deepEqual(rowTarget, {
    kind: 'task',
    taskId: 'task-c1',
    externalRef: '',
    label: 'Ship auth fix',
    checkAt: '2026-12-08T09:00:00Z',
    note: 'Verify deploy'
  });

  await workspace.openRow(row);
  assert.equal(workspace.detailLinkedTasks.length, 2);
  assert.equal(workspace.detailNowState, 'done_superseded');
  assert.equal(workspace.detailConnectorThreadState, 'merged');
  assert.equal(workspace.detailFollow?.target_kind, 'task');
  assert.equal(workspace.detailFollowTarget()?.label, 'Ship auth fix');
});

test('InboxWorkspace TaskInboxRoutes governance covers confirm, dismiss, unlink, rebind, stop-following, header preservation, role gating, concurrency, 401 reportError, and admit guards', async () => {
  const reportedErrors = [];
  let currentTasks = [
    { id: 't-sug', title: 'Candidate', phase: 'idle', via: 'link', link_state: 'suggested', link_id: 'l-1' },
    { id: 't-conf', title: 'Confirmed', phase: 'working', via: 'link', link_state: 'confirmed', link_id: 'l-2', status_line: 'Working' },
    { id: 't-ent', title: 'Followed PR', phase: 'working', via: 'entity', binding_id: 'bind-7', following: true, link_state: 'confirmed' }
  ];
  let failMode = '';
  let holdConfirm;

  const f = makeHarness({
    manager: 'work',
    features: ['messaging', 'tasks_inbox_v1'],
    handle: async (call) => {
      const p = pathOnly(call.path);
      if (p === '/api/v1/inbox/inb-gov' && call.method === 'GET') {
        return { ...item('inb-gov', { manager: 'work', linked_tasks: currentTasks }) };
      }
      if (p === '/api/v1/tasks/t-sug/inbox-items/inb-gov/confirm' && call.method === 'POST') {
        if (failMode === '401') throw new HttpFailure(401, 'unauthorized');
        if (failMode === '500') throw new HttpFailure(500, 'internal_error');
        if (holdConfirm) await holdConfirm;
        currentTasks = currentTasks.map((t) => (t.id === 't-sug' ? { ...t, link_state: 'confirmed' } : t));
        return { link: { id: 'l-1', state: 'confirmed' } };
      }
      if (p === '/api/v1/tasks/t-conf/inbox-items/inb-gov/rebind' && call.method === 'POST') {
        currentTasks = currentTasks.map((t) => (t.id === 't-conf' ? { ...t, id: call.body.to_task_id, title: 'Rebound' } : t));
        return { link: { id: 'l-2', state: 'confirmed' } };
      }
      if (p === '/api/v1/assistant/external-source-bindings/bind-7' && call.method === 'DELETE') {
        return {};
      }
      if (/^\/api\/v1\/tasks\/[^/]+\/inbox-items\/inb-gov$/.test(p) && call.method === 'DELETE') {
        const tid = decodeURIComponent(p.split('/')[4]);
        currentTasks = currentTasks.filter((t) => t.id !== tid);
        return {};
      }
      return undefined;
    }
  });
  f.client.viewerRole = 'full';
  f.client.rosterDefaultId = 'main';
  f.client.managers = [
    ResourceRow.from({ id: 'main', online: true, tasks_inbox_v1: true }, 'manager'),
    ResourceRow.from({ id: 'work', online: true, tasks_inbox_v1: true }, 'manager')
  ];
  f.client.reportError = (err) => { reportedErrors.push(err); };

  const workspace = createInboxWorkspace();
  const row = rowFor(item('inb-gov', { manager: 'work', linked_tasks: currentTasks }));
  await workspace.open(f.client, row);
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // Read-only viewerRole blocks governance
  f.client.viewerRole = 'read_only';
  assert.equal(workspace.canGovernLinkedTasks(), false);
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  f.client.viewerRole = 'answer_only';
  assert.equal(workspace.canGovernLinkedTasks(), false);
  f.client.viewerRole = 'full';
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // Concurrency guard: second call while in-flight is ignored
  let releaseConfirm;
  holdConfirm = new Promise((resolve) => { releaseConfirm = resolve; });
  const firstConfirm = workspace.confirmLinkedTask('t-sug');
  assert.equal(workspace.taskLinkActionBusy, true);
  const secondConfirm = await workspace.confirmLinkedTask('t-sug');
  assert.equal(secondConfirm, false);
  releaseConfirm();
  holdConfirm = undefined;
  assert.equal(await firstConfirm, true);
  assert.equal(workspace.taskLinkActionBusy, false);

  const confirmCalls = f.calls.filter((c) => pathOnly(c.path) === '/api/v1/tasks/t-sug/inbox-items/inb-gov/confirm');
  assert.equal(confirmCalls.length, 1);
  assert.equal(confirmCalls[0].method, 'POST');
  assert.equal(confirmCalls[0].rawBody, '');
  assert.equal(confirmCalls[0].extraHeaders['X-Persona-Manager'], 'work');
  assert.equal(workspace.detailLinkedTasks.find((t) => t.id === 't-sug')?.link_state, 'confirmed');

  // Rebind confirmed link
  assert.equal(await workspace.rebindLinkedTask('t-conf', 't-new'), true);
  const rebindCall = f.calls.find((c) => pathOnly(c.path) === '/api/v1/tasks/t-conf/inbox-items/inb-gov/rebind');
  assert.ok(rebindCall);
  assert.equal(rebindCall.method, 'POST');
  assert.deepEqual(rebindCall.body, { to_task_id: 't-new' });
  assert.equal(rebindCall.extraHeaders['X-Persona-Manager'], 'work');

  // Stop following entity-bound link deletes external binding THEN unlinks inbox item
  const entityTask = workspace.detailLinkedTasks.find((t) => t.id === 't-ent');
  assert.ok(entityTask);
  const beforeIdx = f.calls.length;
  assert.equal(await workspace.unlinkLinkedTask(entityTask), true);
  const entitySeq = f.calls.slice(beforeIdx).map((c) => c.method + ' ' + pathOnly(c.path));
  assert.equal(entitySeq[0], 'DELETE /api/v1/assistant/external-source-bindings/bind-7');
  assert.equal(entitySeq[1], 'DELETE /api/v1/tasks/t-ent/inbox-items/inb-gov');

  // Failure unlocks busy, preserves server error text, and HTTP 401 surfaces to client.reportError
  failMode = '500';
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.equal(workspace.isTaskLinkBusy('t-sug'), false);
  assert.equal(workspace.taskLinkError, 'failed');

  failMode = '401';
  const callsBefore401 = f.calls.length;
  assert.equal(await workspace.confirmLinkedTask('t-sug'), false);
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.equal(workspace.taskLinkError, 'permission_denied');
  assert.equal(reportedErrors.length, 1);
  assert.equal(reportedErrors[0].status, 401);
  // HTTP 401 must NOT trigger a follow-up projection refresh
  assert.equal(
    f.calls.slice(callsBefore401).filter((c) => c.method === 'GET' && pathOnly(c.path) === '/api/v1/inbox/inb-gov').length,
    0
  );

  // HubRepository.taskInboxHeaders 4-path matrix (P2-2)
  failMode = '';
  const secondaryRepo = new HubRepository(
    new EndpointConfig('https://hub.example.test', 'hub-1', '', '', 'active-profile'),
    f.local,
    () => {},
    'main'
  );
  // 1) Empty manager -> undefined (preserves active HubTransport profile)
  let beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', '');
  assert.equal(f.calls[beforeHdr].method, 'DELETE');
  assert.equal(f.calls[beforeHdr].rawBody, '');
  assert.equal(f.calls[beforeHdr].extraHeaders, undefined);
  // 2) Explicit defaultOwner -> { 'X-Persona-Manager': '' } (suppresses secondary profile header)
  beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'main');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': '' });
  // 3) Explicit non-default manager -> { 'X-Persona-Manager': 'work' }
  beforeHdr = f.calls.length;
  await secondaryRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'work');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': 'work' });
  // 4) Explicit manager when defaultOwner is empty -> { 'X-Persona-Manager': 'work' }
  const noDefaultRepo = new HubRepository(
    new EndpointConfig('https://hub.example.test', 'hub-1', '', '', ''),
    f.local,
    () => {},
    ''
  );
  beforeHdr = f.calls.length;
  await noDefaultRepo.unlinkInboxTaskLink('t-sug', 'inb-gov', 'work');
  assert.deepEqual(f.calls[beforeHdr].extraHeaders, { 'X-Persona-Manager': 'work' });

  // Ownership / admit guard: switching rows mid-flight cancels stale mutation writeback
  let releaseSecond;
  holdConfirm = new Promise((resolve) => { releaseSecond = resolve; });
  const staleConfirm = workspace.confirmLinkedTask('t-sug');
  await workspace.openRow(rowFor(item('inb-other', { manager: 'work' })));
  releaseSecond();
  holdConfirm = undefined;
  assert.equal(await staleConfirm, false);
  assert.equal(workspace.selected.id, 'inb-other');
  assert.equal(workspace.taskLinkActionBusy, false);
});

test('InboxWorkspace Pass 1 regressions: P0 deep-link routing, P1 errors/404 idempotency/conflict refresh/per-task A-B-A busy/waiting gating/fail-closed role & online', async () => {
  // ── P0-1: Leader session & task deep-link routing + cross-Manager & cross-group isolation ──
  const detailA = item('inb-a', {
    manager: 'work',
    now: 'needs_you',
    follow: { target_kind: 'task', task_id: 't-1', note: 'stale follow' },
    linked_tasks: [
      { id: 't-1', title: 'Task One', phase: 'working', via: 'link', link_state: 'suggested' },
      { id: 't-2', title: 'Task Two', phase: 'working', via: 'link', link_state: 'suggested' },
      { id: 't-ent-empty', title: 'Entity without binding', phase: 'working', via: 'entity', binding_id: '', link_state: 'confirmed' },
      { id: 't-ent-gone', title: 'Entity 404 binding', phase: 'working', via: 'entity', binding_id: 'bind-404', following: true, link_state: 'confirmed' }
    ]
  });
  const detailB = item('inb-b', {
    manager: 'work',
    now: 'waiting',
    follow: { target_kind: 'task', task_id: 't-b', note: 'active follow' },
    linked_tasks: [{ id: 't-b', title: 'Task B', phase: 'working', via: 'link', link_state: 'confirmed' }]
  });

  let refreshCountA = 0;
  let holdT1;
  let confirmError = null;
  let deleteBindingCalls = 0;
  let unlinkEntGoneCalls = 0;

  const f = makeHarness({
    manager: 'work',
    features: ['messaging', 'tasks_inbox_v1'],
    handle: async (call) => {
      const p = pathOnly(call.path);
      if (p === '/api/v1/inbox/inb-a' && call.method === 'GET') {
        refreshCountA++;
        return { ...detailA };
      }
      if (p === '/api/v1/inbox/inb-b' && call.method === 'GET') {
        return { ...detailB };
      }
      if (p === '/api/v1/tasks/t-1/inbox-items/inb-a/confirm' && call.method === 'POST') {
        if (confirmError) { const e = confirmError; confirmError = null; throw e; }
        if (holdT1) await holdT1;
        return { link: { state: 'confirmed' } };
      }
      if (p === '/api/v1/tasks/t-2/inbox-items/inb-a/confirm' && call.method === 'POST') {
        return { link: { state: 'confirmed' } };
      }
      if (p === '/api/v1/assistant/external-source-bindings/bind-404' && call.method === 'DELETE') {
        deleteBindingCalls++;
        throw new HttpFailure(404, 'binding_not_found');
      }
      if (p === '/api/v1/tasks/t-ent-gone/inbox-items/inb-a' && call.method === 'DELETE') {
        unlinkEntGoneCalls++;
        return {};
      }
      return undefined;
    }
  });
  f.client.rosterDefaultId = 'main';
  f.client.managers = [
    ResourceRow.from({ id: 'main', state: 'online', online: true, tasks_inbox_v1: true }, 'manager'),
    ResourceRow.from({ id: 'work', state: 'online', online: true, tasks_inbox_v1: true }, 'manager')
  ];

  // Fail-closed viewerRole (P1-6): undefined / blank must NOT pass governance
  f.client.viewerRole = '';
  const workspace = createInboxWorkspace();
  const rowA = rowFor(detailA);
  rowA.group = 'hub-1';
  await workspace.open(f.client, rowA);
  assert.equal(workspace.canGovernLinkedTasks(), false);

  // Fail-closed roster online (P1-6): omitted `online` with offline state must NOT pass
  f.client.viewerRole = 'full';
  const offlineMgr = ResourceRow.from({ id: 'work', tasks_inbox_v1: true }, 'manager');
  offlineMgr.state = 'offline';
  f.client.managers = [offlineMgr];
  assert.equal(workspace.canGovernLinkedTasks(), false);
  const onlineMgr = ResourceRow.from({ id: 'work', tasks_inbox_v1: true }, 'manager');
  onlineMgr.state = 'online';
  f.client.managers = [onlineMgr];
  assert.equal(workspace.canGovernLinkedTasks(), true);

  // P1-4: waiting gating & done_superseded without done_at
  assert.equal(workspace.isRowWaiting(rowA), false, 'now=needs_you must not render stale follow');
  assert.equal(workspace.isDetailWaiting(), false);
  const rowB = rowFor(detailB);
  rowB.group = 'hub-1';
  assert.equal(workspace.isRowWaiting(rowB), true);
  const rowSuperseded = rowFor(item('inb-sup', { manager: 'work', now: 'done_superseded', follow: { target_kind: 'task', task_id: 't-1' } }));
  assert.equal(workspace.isHandled(rowSuperseded), true, 'now=done_superseded without done_at must be handled');
  assert.equal(workspace.isRowWaiting(rowSuperseded), false);
  const rowLegacyWaiting = rowFor(item('inb-leg', { manager: 'work', handling: { state: 'waiting' }, follow: { who: 'Bob' } }));
  assert.equal(workspace.isRowWaiting(rowLegacyWaiting), true);
  const rowLegacySug = rowFor(item('inb-legsug', { manager: 'work', handling: { state: 'waiting' }, suggestion: { action: 'reply' } }));
  assert.equal(workspace.isRowWaiting(rowLegacySug), false);

  // P1-1: Server error verbatim preservation + 404 never becomes 'unsupported' + P1-2 conflict refresh
  const refreshBefore404 = refreshCountA;
  confirmError = new HttpFailure(404, 'task_not_found', false, false, '', '', '', '', '', '{"error":"task_not_found"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'inbox_linked_task_error_not_found');
  assert.equal(refreshCountA, refreshBefore404 + 1, '404 refreshes latest projection');

  const refreshBefore409 = refreshCountA;
  confirmError = new HttpFailure(409, 'conflict', false, false, '', '', '', '', '', '{"error":"conflict","message":"Already confirmed by Leader"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'Already confirmed by Leader');
  assert.equal(refreshCountA, refreshBefore409 + 1, '409 conflict refreshes latest projection');

  confirmError = new HttpFailure(400, 'invalid_request', false, false, '', '', '', '', '', '{"user_message":"Cannot link archived task"}');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'Cannot link archived task');

  confirmError = new HttpFailure(400, 'request_failed', false, false, '', '', '', '', '', 'invalid target task');
  assert.equal(await workspace.confirmLinkedTask('t-1'), false);
  assert.equal(workspace.taskLinkError, 'invalid target task');

  // P1-2: entity without binding_id rejected; entity binding 404 is idempotent and proceeds to unlink
  const emptyEntity = workspace.detailLinkedTasks.find((t) => t.id === 't-ent-empty');
  assert.ok(emptyEntity);
  assert.equal(await workspace.unlinkLinkedTask(emptyEntity), false);
  assert.equal(deleteBindingCalls, 0);

  const goneEntity = workspace.detailLinkedTasks.find((t) => t.id === 't-ent-gone');
  assert.ok(goneEntity);
  assert.equal(await workspace.unlinkLinkedTask(goneEntity), true);
  assert.equal(deleteBindingCalls, 1);
  assert.equal(unlinkEntGoneCalls, 1);

  // P1-3: Per-task lock allows parallel t-2 while t-1 is in flight, AND A -> B -> A preserves busy until finally
  let releaseT1;
  holdT1 = new Promise((resolve) => { releaseT1 = resolve; });
  const pT1 = workspace.confirmLinkedTask('t-1');
  assert.equal(workspace.isTaskLinkBusy('t-1'), true);
  assert.equal(workspace.isTaskLinkBusy('t-2'), false);
  assert.equal(await workspace.confirmLinkedTask('t-2'), true, 'different task on same item is not blocked');

  // Switch A -> B -> A while t-1 on A is still in flight
  await workspace.openRow(rowB);
  assert.equal(workspace.isTaskLinkBusy('t-1'), false, 'item B is not busy');
  await workspace.openRow(rowA);
  assert.equal(workspace.isTaskLinkBusy('t-1'), true, 'returning to A still reflects in-flight t-1');
  assert.equal(workspace.taskLinkActionBusy, true);
  const revBeforeDone = workspace.taskLinkBusyRevision;
  releaseT1();
  holdT1 = undefined;
  await pT1;
  assert.equal(workspace.isTaskLinkBusy('t-1'), false, 'finally unlocks A even after A->B->A revision bump');
  assert.equal(workspace.taskLinkActionBusy, false);
  assert.ok(workspace.taskLinkBusyRevision > revBeforeDone);

  // P0-1: Leader conversation lookup, cross-Manager/group isolation, and viewFor + resolveSessionByIds
  const hubId = f.client.profile.id;
  rowA.group = hubId;
  await workspace.openRow(rowA);
  const leaderConv = ResourceRow.from({ id: 'sess-leader', session_id: 'sess-leader', machine_id: 'mac-1', title: 'Direction Leader', assistant: true }, 'conversation');
  leaderConv.group = hubId;
  leaderConv.manager = 'work';
  const wrongMgrSess = ResourceRow.from({ id: 'sess-leader', session_id: 'sess-leader', machine_id: 'mac-1', title: 'Wrong Mgr' }, 'session');
  wrongMgrSess.group = hubId;
  wrongMgrSess.manager = 'other';
  const wrongGroupConv = ResourceRow.from({ id: 'sess-other-hub', session_id: 'sess-other-hub', machine_id: 'mac-1', title: 'Other Hub' }, 'conversation');
  wrongGroupConv.group = 'hub-2';
  wrongGroupConv.manager = 'work';

  f.client.conversations = [leaderConv, wrongGroupConv];
  f.client.sessions = [wrongMgrSess];
  f.client.directorySessions = [];
  f.client.todos = [
    Object.assign(new ResourceRow('t-1', 'Wrong Mgr Todo', 'todo'), { group: hubId, manager: 'other' }),
    Object.assign(new ResourceRow('t-1', 'Work Todo', 'todo'), { group: hubId, manager: 'work' })
  ];

  // Exact todo scope match skips other-manager todo
  const resolvedTodo = workspace.resolveLinkedTask('t-1', 'Fallback', rowA);
  assert.equal(resolvedTodo?.title, 'Work Todo');
  assert.equal(resolvedTodo?.manager, 'work');

  // Local conversation hit wins with kind='conversation'
  const taskObj = workspace.detailLinkedTasks[0];
  const resolvedLocal = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-1',
    sessionId: 'sess-leader',
    leaderName: 'Direction Leader'
  }, rowA);
  assert.equal(resolvedLocal?.kind, 'conversation');
  assert.equal(resolvedLocal?.title, 'Direction Leader');

  // Cross-manager item must NOT falsely match active client's empty-manager session; uses viewFor + resolveSessionByIds
  const secInboxRow = rowFor(item('inb-sec', { manager: 'secondary' }));
  secInboxRow.group = hubId;
  await workspace.openRow(secInboxRow);
  const blankMgrSession = ResourceRow.from({ id: 'sess-sec', session_id: 'sess-sec', machine_id: 'mac-2', title: 'Work Active Session' }, 'session');
  blankMgrSession.group = hubId;
  blankMgrSession.manager = '';
  f.client.sessions = [blankMgrSession];

  let viewForCalled = false;
  let resolveByIdsCalled = false;
  const secondaryResolved = ResourceRow.from({ id: 'sess-sec', session_id: 'sess-sec', machine_id: 'mac-2', title: 'Secondary Leader', assistant: true }, 'conversation');
  secondaryResolved.group = hubId;
  secondaryResolved.manager = 'secondary';
  f.client.viewFor = async (probe) => {
    viewForCalled = true;
    assert.equal(probe.manager, 'secondary');
    return {
      profile: { id: hubId, manager: 'secondary' },
      connected: true,
      conversations: [],
      sessions: [],
      resolveSessionByIds: async (mid, sid) => {
        resolveByIdsCalled = true;
        assert.equal(mid, 'mac-2');
        assert.equal(sid, 'sess-sec');
        return secondaryResolved;
      }
    };
  };
  const resolvedSecondary = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-2',
    sessionId: 'sess-sec',
    leaderName: 'Secondary Leader'
  });
  assert.equal(viewForCalled, true);
  assert.equal(resolveByIdsCalled, true);
  assert.equal(resolvedSecondary?.kind, 'conversation');
  assert.equal(resolvedSecondary?.manager, 'secondary');
  assert.equal(resolvedSecondary?.title, 'Secondary Leader');

  // Mid-flight row switch during viewFor cancels stale deep-link navigation
  let releaseViewFor;
  f.client.viewFor = async () => {
    await new Promise((resolve) => { releaseViewFor = resolve; });
    return {
      profile: { id: hubId, manager: 'secondary' },
      connected: true,
      conversations: [secondaryResolved],
      sessions: []
    };
  };
  const staleNav = workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-2',
    sessionId: 'sess-sec',
    leaderName: 'Secondary Leader'
  });
  await workspace.openRow(rowA);
  releaseViewFor();
  assert.equal(await staleNav, undefined, 'switching rows mid-flight cancels stale leader navigation');

  // Cross-group conversation must NOT match hubId inbox item
  f.client.resolveSessionByIds = async () => undefined;
  const resolvedCrossGroup = await workspace.resolveLinkedLeaderSession(taskObj, {
    machineId: 'mac-1',
    sessionId: 'sess-other-hub',
    leaderName: 'Hub1 Leader'
  });
  assert.equal(resolvedCrossGroup?.group, hubId);
  assert.equal(resolvedCrossGroup?.kind, 'conversation');
  assert.equal(resolvedCrossGroup?.title, 'Hub1 Leader');
});

test('bulk actions over a thousand named items go in batches one after another; a failed batch keeps its items (#31188)', async () => {
  const many = Array.from({ length: 2500 }, (_, i) => ({ id: 'bulk-' + i, version: 'v' + i }));
  const sent = [];
  let inFlight = 0;
  const f = makeHarness({ handle: async (call) => {
    if (pathOnly(call.path) !== '/api/v1/inbox/bulk') return undefined;
    const named = (call.body.items || call.body.ids || []).map((x) => typeof x === 'string' ? x : x.id);
    sent.push([call.body.action, call.body.filter ? 'filter' : named.length]);
    if (named.length > 1000) throw new HttpFailure(413, 'too_large'); // a hub from before #31188
    if (inFlight++) throw new Error('batches overlapped');
    await Promise.resolve();
    inFlight--;
    if (call.body.action === 'done' && named[0] === 'bulk-1000') throw new HttpFailure(503, 'assistant_offline');
    const chosen = call.body.filter ? many.map((x) => x.id) : named;
    return { action: call.body.action, changed: chosen.map((id) => item(id)), ids: chosen, unchanged: [], skipped: [],
      ...(call.body.action === 'reopen' ? {} : { undo: { action: 'reopen', ids: chosen } }) };
  } });
  const workspace = createInboxWorkspace(); await workspace.open(f.client);

  const reply = await workspace.bulkAction('done', many);
  assert.deepEqual(sent, [['done', 1000], ['done', 1000], ['done', 500]]);
  assert.equal(reply.ids.length, 1500);
  assert.deepEqual(reply.failed, many.slice(1000, 2000).map((x) => x.id), 'the failed batch keeps its items');
  assert.deepEqual(reply.undoIds, many.slice(0, 1000).concat(many.slice(2000)).map((x) => x.id));
  assert.ok(workspace.error, 'and says so');

  sent.length = 0;
  const back = await workspace.bulkAction('reopen', undefined, reply.undoIds);
  assert.deepEqual(sent, [['reopen', 1000], ['reopen', 500]], 'Undo goes in batches too');
  assert.equal(back.ids.length, 1500);
  assert.equal(workspace.error, '');

  // A filter is one request (the hub picks any number); the undo it hands back goes in batches.
  sent.length = 0;
  const all = await workspace.bulkAction('done', undefined, undefined, { tier: 'fyi' }, '2026-12-13T00:00:00Z');
  assert.equal(all.undoIds.length, 2500);
  await workspace.bulkAction('reopen', undefined, all.undoIds);
  assert.deepEqual(sent, [['done', 'filter'], ['reopen', 1000], ['reopen', 1000], ['reopen', 500]]);
});
