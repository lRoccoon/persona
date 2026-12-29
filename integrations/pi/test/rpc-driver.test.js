import { test } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import fs from 'node:fs'
import {
  appendFileSync,
  existsSync,
  lstatSync,
  mkdtempSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve, basename, dirname } from 'node:path'
// Inlined fake hub node (real runtime-sdk Peer over a loopback socket).
// A fake personad node for a runtime's unit tests: listens on a temp runtime socket, records what the runtime says and
// lets the test call it like the node does. Real end-to-end checks use node-harness.mjs instead.

import { createServer } from 'node:net'
import { Peer, RpcError } from '../../runtime-sdk/lib/wire.js'

/**
 * @param {{ after?: (fn: () => void) => void }} [t] - a node:test context (cleans up after the test), or nothing.
 * @param {{ path?: string, hub?: boolean, features?: string[], tools?: object[] }} [opts] - the socket path (default:
 *   a fresh temp one); whether hello says a hub is connected (default true; setHub changes it and tells the runtime);
 *   the node's features; the hub's tools mcp.tools answers (n.tools changes them).
 * @returns {Promise<{ path: string, ready: Promise<void>, hello: any, peer: Peer, events: {event: string, params: any}[],
 *   last(event: string): any, all(event: string): any[], asked: any[], resolve: (ix: any) => any, close(): void }>}
 *   Also: tools / toolCalls / callTool (how mcp.call answers), refuseHello (an RpcError hello answers with, or none),
 *   holdHello (a promise the next hellos wait on before they are answered, or none),
 *   offer (a package {name, hash, version, files} this node carries: hello offers it to a runtime running another hash
 *   of it, runtime.package answers it) and packageCalls (the runtime.package calls).
 */
export async function startFakeNode(t, opts = {}) {
  // Unix socket paths have a short length limit on macOS, so prefer the canonical /tmp location over $TMPDIR.
  const dir = opts.path ? undefined : realpathSync(mkdtempSync('/tmp/jrt-'))
  const path = opts.path ?? join(dir, 'runtime.sock')
  const n = { path, events: [], hello: undefined, peer: undefined, asked: [], resolve: () => ({ dismiss: true }), hub: opts.hub ?? true, hellos: 0,
    tools: opts.tools ?? [], toolRequests: [], toolCalls: [], callTool: (params) => ({ content: [{ type: 'text', text: `${params.name} ran` }], is_error: false }),
    refuseHello: undefined, offer: undefined, packageCalls: [] }
  let connected
  n.ready = new Promise((r) => { connected = r })
  const server = createServer((socket) => {
    const p = new Peer(socket, {
      prefix: 'b',
      onRequest: async (method, params) => {
        if (method === 'runtime.hello') {
          n.hellos++
          if (n.holdHello) await n.holdHello
          if (n.refuseHello) throw n.refuseHello
          n.hello = params
          n.peer = p
          setImmediate(connected)
          const res = { protocol: 1, node_version: 'fake', hub: n.hub, features: opts.features ?? ['prefer_running', 'resume_argv', 'handover'] }
          if (n.offer && params?.package?.name === n.offer.name && params.package.hash !== n.offer.hash) {
            res.update = { name: n.offer.name, hash: n.offer.hash, version: n.offer.version ?? 'fake' }
          }
          return res
        }
        if (method === 'runtime.package') {
          n.packageCalls.push(params)
          if (!n.offer || params?.name !== n.offer.name) throw new RpcError(`no package ${params?.name}`, 'not_found')
          return n.offer
        }
        if (method === 'interaction.create') {
          n.asked.push(params.interaction)
          return n.resolve(params.interaction)
        }
        if (method === 'mcp.tools') {
          n.toolRequests.push(params)
          return { tools: n.tools }
        }
        if (method === 'mcp.call') {
          n.toolCalls.push(params)
          return n.callTool(params)
        }
        throw new Error(`unexpected ${method}`)
      },
      onEvent: (event, params) => n.events.push({ event, params }),
    })
  })
  await new Promise((r) => server.listen(path, r))
  n.last = (event) => n.events.filter((e) => e.event === event).at(-1)?.params
  n.all = (event) => n.events.filter((e) => e.event === event).map((e) => e.params)
  /** The hub comes or goes: the runtime is told, as a resident node tells it. */
  n.setHub = (connected) => {
    n.hub = connected
    n.peer?.notify('runtime.hub', { connected })
  }
  /** Answer the next hellos as a node does when another process holds the runtime id (undefined: accept again). */
  n.conflict = (on = true) => {
    n.refuseHello = on ? new RpcError('another process is connected to this node as runtime', 'runtime_conflict') : undefined
  }
  n.close = () => {
    server.close()
    if (dir) rmSync(dir, { recursive: true, force: true })
  }
  t?.after?.(n.close)
  return n
}

/** Wait until ok() is truthy (it may be async), or fail after ms. */
export async function until(what, ok, ms = 3000) {
  const end = Date.now() + ms
  for (;;) {
    const v = await ok()
    if (v) return v
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`)
    await new Promise((r) => setTimeout(r, 10))
  }
}

import {
  createPiCompanion,
  createPiRpcCompanion,
  assertValidSessionId,
  resolveRealTargetPath,
  createLlmProxy,
  createProjector,
  computeTurnIdentity,
  validatePermissionTransition,
  isToolEnabled,
  mapUiResponse,
} from '../lib/rpc/index.js'
import { createSessionStore, SESSION_FIELDS, readFirstNonEmptyLineBounded } from '../lib/rpc/store.js'
import { createBridgeIpcServer } from '../lib/rpc/ipc-server.js'
import { isCleanSwitchRejection } from '../lib/rpc/driver.js'
import { readSessionView, clearViewCache } from '../lib/rpc/projection.js'
import {
  writeRuntimeAgentDir,
  loadProviderConfig,
  buildLauncherModels,
} from '../lib/rpc/models.js'

const NODE = process.execPath

const MODELS = [
  { id: 'acme/alpha', name: 'Alpha', default: true, efforts: ['low', 'medium', 'high'], default_effort: 'medium' },
  { id: 'acme/beta', name: 'Beta', efforts: ['low', 'medium'] },
]

const EXACT_CAPS = {
  check: true,
  check_idle: true,
  start: true,
  send: true,
  interrupt: true,
  queue_edit: false,
  queue_send_now: false,
  rename: true,
  close: true,
  assistant: true,
  modes: true,
  model: true,
  models: true,
  history: true,
  readonly: true,
  standing_memory: true,
  supervision_policy: true,
  enforce_readonly: true,
}

function freshDir(t, prefix = 'companion-test-') {
  if (typeof t === 'string') {
    prefix = t
    t = null
  }
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)))
  t?.after?.(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

function isoTs() {
  return new Date().toISOString()
}

function messageEntry(id, parentId, role, content, extra = {}) {
  return {
    id,
    parentId,
    type: 'message',
    timestamp: isoTs(),
    message: { role, content, ...extra },
  }
}

function writeNativeFile(file, entries, headerId) {
  // By default the header binds to the session directory name (sessions/<id>/).
  // Pass an explicit id to simulate a forged/mismatched header. The
  // version:3 field mirrors the real Pi session header contract.
  const effectiveHeaderId = headerId === undefined ? basename(dirname(file)) : headerId
  const header = { type: 'session', version: 3, id: effectiveHeaderId, timestamp: isoTs() }
  const lines = [header, ...entries].map((e) => JSON.stringify(e))
  writeFileSync(file, `${lines.join('\n')}\n`, { mode: 0o600 })
}

function appendNative(file, entries) {
  appendFileSync(file, `${entries.map((e) => JSON.stringify(e)).join('\n')}\n`)
}

// bootstrap files are now per-epoch (.bridge-token.<epoch>).
function bridgeTokenNames(agentDir) {
  let names = []
  try { names = readdirSync(agentDir) } catch { return [] }
  return names.filter((n) => n === '.bridge-token' || n.startsWith('.bridge-token.'))
}

function latestBridgeTokenFile(agentDir) {
  const names = bridgeTokenNames(agentDir)
  if (!names.length) return ''
  const epochOf = (n) => {
    const m = /^\.bridge-token(?:\.(\d+))?$/.exec(n)
    return m && m[1] ? Number(m[1]) : 0
  }
  names.sort((a, b) => epochOf(a) - epochOf(b))
  return join(agentDir, names.at(-1))
}

function assertNoBridgeTokenFiles(agentDir) {
  assert.deepEqual(bridgeTokenNames(agentDir), [], `residual bootstrap files in ${agentDir}`)
}

function makeFakeClient(init, sessionFile) {
  const client = {
    pid: 4321,
    alive: true,
    running: false,
    compacting: false,
    sessionFile,
    behavior: {
      failModel: false,
      failEffort: false,
      modelError: 'provider rejected model',
      modelErrorCode: undefined,
      // Optional precise injection: (provider, modelId, callIndex) => Error | null.
      modelErrorFor: null,
      effortError: null,
      // Optional precise injection: (level, callIndex) => Error | null.
      effortErrorFor: null,
      promptError: null,
      promptResult: undefined,
      abortError: null,
    },
    calls: {
      prompt: [],
      steer: [],
      followUp: [],
      abort: 0,
      setModel: [],
      setThinkingLevel: [],
      respondUi: [],
      setSessionName: [],
      compact: 0,
      stop: 0,
      start: 0,
    },
    async start() {
      this.calls.start += 1
      return { ok: true }
    },
    async prompt(text, opts) {
      this.calls.prompt.push({ text, opts })
      if (this.behavior.promptError) throw this.behavior.promptError
      return this.behavior.promptResult
    },
    async steer(text, images) {
      this.calls.steer.push({ text, images })
    },
    async followUp(text) {
      this.calls.followUp.push({ text })
    },
    async abort() {
      this.calls.abort += 1
      if (this.behavior.abortError) throw this.behavior.abortError
    },
    async setModel(provider, modelId) {
      this.calls.setModel.push([provider, modelId])
      let err = null
      if (typeof this.behavior.modelErrorFor === 'function') {
        err = this.behavior.modelErrorFor(provider, modelId, this.calls.setModel.length)
      } else if (this.behavior.failModel) {
        err = new Error(this.behavior.modelError)
        if (this.behavior.modelErrorCode) err.code = this.behavior.modelErrorCode
      }
      if (err) throw err
    },
    async setThinkingLevel(level) {
      this.calls.setThinkingLevel.push(level)
      let err = null
      if (typeof this.behavior.effortErrorFor === 'function') {
        err = this.behavior.effortErrorFor(level, this.calls.setThinkingLevel.length)
      } else if (this.behavior.failEffort) {
        err = this.behavior.effortError || new Error('thinking level unsupported')
      }
      if (err) throw err
    },
    async compact() {
      this.calls.compact += 1
    },
    async respondUi(id, payload) {
      this.calls.respondUi.push([id, payload])
    },
    async setSessionName(name) {
      this.calls.setSessionName.push(name)
    },
    async stop() {
      this.calls.stop += 1
      this.alive = false
    },
    emit(event) {
      init.onEvent?.(event)
    },
    emitUi(request) {
      init.onUiRequest?.(request)
    },
    exit(info) {
      init.onExit?.(info)
    },
  }
  return client
}

async function harness(t, opts = {}) {
  const dir = freshDir(t)
  const n = await startFakeNode(t, {
    path: join(dir, 'runtime.sock'),
    features: ['assistant_pids'],
    tools: opts.tools ?? [],
  })

  const clients = []
  const spawnInputs = []
  const spawnSpecs = []
  const asked = []
  const bridgeHandlers = {}
  const bridge = {
    socketPath: join(dir, 'bridge', 'bridge.sock'),
    started: false,
    async start() {
      this.started = true
      return this.socketPath
    },
    async close() {
      this.closed = true
    },
    issueToken(sessionId) {
      return `token-${sessionId}`
    },
    revokeToken() {},
  }

  const askImpl = opts.ask || (async () => ({ confirmed: true }))
  const askOptions = []

  const deps = {
    createPiRpcClient: async (init) => {
      const sessionDir = init.spawnSpec?.sessionDir || join(dir, 'sessions', 'unknown')
      mkdirSync(sessionDir, { recursive: true, mode: 0o700 })
      const sessionFile = join(sessionDir, `pi-${clients.length}-${Date.now()}.jsonl`)
      writeNativeFile(sessionFile, [])
      const client = makeFakeClient(init, sessionFile)
      clients.push(client)
      return client
    },
    createBridgeIpcServer: opts.createBridgeIpcServer || (({ handlers }) => {
      Object.assign(bridgeHandlers, handlers)
      return bridge
    }),
    ...(opts.createWorkerPool ? { createWorkerPool: opts.createWorkerPool } : {}),
    ...(opts.createLlmProxy ? { createLlmProxy: opts.createLlmProxy } : {}),
    ...(opts.fetchTools === false
      ? {}
      : { fetchTools: opts.fetchTools || (async () => opts.tools ?? []) }),
    ask: async (interaction, options) => {
      askOptions.push(options)
      asked.push(interaction)
      return await askImpl(interaction, options)
    },
    probeBwrap: opts.probeBwrap || (async () => ({ ok: true, version: '0.8.0' })),
    ...(opts.omitSpawnSpec
      ? {}
      : {
          buildPiSpawnSpec: opts.buildPiSpawnSpec
            ? (input) => {
                const spec = opts.buildPiSpawnSpec(input)
                spawnSpecs.push(spec)
                return spec
              }
            : ((input) => {
                spawnInputs.push(input)
                const spec = {
                  command: 'fake-pi',
                  args: ['--mode', 'rpc'],
                  cwd: input.cwd,
                  env: {},
                  sandboxed: input.enforceReadonly === true,
                  writeProfile: input.enforceReadonly ? join(dir, 'profile') : undefined,
                  sessionDir: input.sessionDir,
                }
                spawnSpecs.push(spec)
                return spec
              }),
        }),
    env: opts.env || {
      buildProviderConfig: () => ({ $schema: 'models', providers: {} }),
      writeRuntimeAgentDir,
    },
  }

  const config = {
    dataDir: dir,
    socketPath: n.path,
    launcherModels: opts.models || MODELS,
    defaultModel: opts.defaultModel || 'acme/alpha',
    // The harness's fake sandbox probe reports success; advertise the
    // capability explicitly here. Auto-derivation from the real probe is
    // covered by its own tests.
    enforceReadonly: true,
    log: () => {},
    ...(opts.config || {}),
  }

  const companion = createPiCompanion(config, deps)
  await n.ready

  t.after(async () => {
    await companion.stop().catch(() => {})
    n.close()
    rmSync(dir, { recursive: true, force: true })
  })

  return { dir, n, clients, spawnInputs, spawnSpecs, asked, askOptions, bridge, bridgeHandlers, companion, deps }
}

async function startSession(h, params = {}) {
  const res = await h.n.peer.call('session.start', {
    session_id: params.session_id || 's1',
    cwd: h.dir,
    model: 'acme/alpha',
    effort: 'medium',
    ...params,
  })
  return res.session
}

function clientFor(h, id = 's1') {
  return h.companion.getLive(id)?.client || h.clients[0]
}

// ---------------------------------------------------------------------------
// Store
// ---------------------------------------------------------------------------

test('store: 0700 data dir and atomic 0600 sessions.json', (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  store.create({ id: 'a', cwd: '/tmp' })

  assert.equal(statSync(dir).mode & 0o777, 0o700)
  assert.equal(statSync(store.file).mode & 0o777, 0o600)
  const leftovers = readdirSync(dir).filter((name) => name.startsWith('.sessions.json.tmp-'))
  assert.deepEqual(leftovers, [])

  const raw = JSON.parse(readFileSync(store.file, 'utf8'))
  assert.ok(Array.isArray(raw))
  assert.equal(raw[0].id, 'a')
})

test('store: recovery resets busy and backfills the single native jsonl', (t) => {
  const dir = freshDir(t)
  const oneDir = join(dir, 'sessions', 'busy-one')
  mkdirSync(oneDir, { recursive: true, mode: 0o700 })
  writeFileSync(join(oneDir, '1700000000000_busy-one.jsonl'), JSON.stringify({ type: 'session', version: 3, id: 'busy-one' }) + '\n', { mode: 0o600 })
  writeFileSync(
    join(dir, 'sessions.json'),
    JSON.stringify([{ id: 'busy-one', busy: true, compactionState: 'running' }]),
    { mode: 0o600 },
  )

  const store = createSessionStore({ dataDir: dir })
  const row = store.get('busy-one')
  assert.equal(row.busy, false)
  assert.equal(row.compactionState, 'idle')
  assert.ok(row.nativeSessionFile.endsWith('1700000000000_busy-one.jsonl'))
  assert.equal(row.nativeSessionDir, oneDir)
})

test('store: ambiguous jsonl does not backfill; 20 fields maintained', (t) => {
  const dir = freshDir(t)
  const ambDir = join(dir, 'sessions', 'amb')
  mkdirSync(ambDir, { recursive: true })
  writeFileSync(join(ambDir, 'a.jsonl'), '')
  writeFileSync(join(ambDir, 'b.jsonl'), '')
  writeFileSync(join(dir, 'sessions.json'), JSON.stringify([{ id: 'amb' }]), { mode: 0o600 })

  const store = createSessionStore({ dataDir: dir })
  assert.equal(store.get('amb').nativeSessionFile, '')
  assert.equal(SESSION_FIELDS.length, 20)

  const row = store.create({ id: 'fields' })
  for (const field of SESSION_FIELDS) assert.ok(field in row, `missing field ${field}`)
})

test('store: update ignores id/createdAt and bumps updatedAt', async (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  const row = store.create({ id: 'u1', title: 'before' })
  const created = row.createdAt
  const beforeUpdated = row.updatedAt
  await new Promise((r) => setTimeout(r, 5))
  const updated = store.update('u1', { title: 'after', id: 'changed', createdAt: 'x' })
  assert.equal(updated.title, 'after')
  assert.equal(updated.id, 'u1')
  assert.equal(updated.createdAt, created)
  assert.notEqual(updated.updatedAt, beforeUpdated)
})

// ---------------------------------------------------------------------------
// Projection
// ---------------------------------------------------------------------------

test('projection: rebuilds active branch and items from a Pi jsonl tree', (t) => {
  const dir = freshDir(t)
  const file = join(dir, 's.jsonl')
  writeNativeFile(file, [
    messageEntry('e1', null, 'user', [{ type: 'text', text: 'hello' }]),
    messageEntry('e2', 'e1', 'assistant', [{ type: 'text', text: 'hi there' }]),
    messageEntry('e3', 'e2', 'user', [{ type: 'text', text: 'again' }]),
  ])
  const view = readSessionView(file)
  assert.deepEqual(view.branch.map((e) => e.id), ['e1', 'e2', 'e3'])
  assert.equal(view.toSeq, 3)
  const texts = view.items.filter((i) => i.kind === 'text').map((i) => i.text)
  assert.deepEqual(texts, ['hello', 'hi there', 'again'])
  assert.equal(view.items[0].id, '1#0')
})

test('projection: missing/empty/torn files yield an empty view', (t) => {
  assert.deepEqual(readSessionView(join(freshDir(t), 'nope.jsonl')).entries, [])
  const empty = join(freshDir(t), 'empty.jsonl')
  writeFileSync(empty, '   \n')
  assert.equal(readSessionView(empty).items.length, 0)
  const torn = join(freshDir(t), 'torn.jsonl')
  writeFileSync(torn, JSON.stringify({ id: 'e1', type: 'message' }) + '\n{broken\n')
  assert.equal(readSessionView(torn).entries.length, 1)
})

// ---------------------------------------------------------------------------
// Hello / identity / caps
// ---------------------------------------------------------------------------

test('hello: exact runtime identity, exact caps, single launcher', async (t) => {
  const h = await harness(t)
  const hello = h.n.hello
  assert.equal(hello.runtime, 'pi-companion')
  assert.equal(hello.name, 'Pi Companion')
  assert.equal(hello.agent, 'pi')
  assert.equal(hello.launcher, 'pi-companion')
  assert.deepEqual(hello.caps, EXACT_CAPS)
  assert.ok(Array.isArray(hello.launchers))
  assert.equal(hello.launchers.length, 1)
  const launcher = hello.launchers[0]
  assert.equal(launcher.name, 'pi-companion')
  assert.equal(launcher.agent, 'pi')
  assert.equal(launcher.display_name, 'Pi Companion')
  assert.equal(launcher.model, 'acme/alpha')
  assert.deepEqual(launcher.permission_modes, ['default', 'plan', 'bypassPermissions'])
  assert.equal(launcher.prompt_optional, true)
  assert.equal(launcher.models.length, 2)
  assert.deepEqual(Object.keys(hello).sort(), [
    'agent', 'caps', 'data_dir', 'instance', 'launcher', 'launchers', 'name', 'runtime', 'version',
  ])
})

test('launcher checks require a completed answer from the requested model and revoke each probe key', async (t) => {
  const keys = new Map()
  const h = await harness(t, {
    config: { launcher: 'pi-review' },
    createLlmProxy: () => ({
      async start() {}, async close() {},
      issueKey(id, { epoch }) { keys.set(id, epoch); return 'probe-key' },
      revokeKey(id, { epoch }) { if (keys.get(id) === epoch) keys.delete(id) },
    }),
  })
  const answer = { role: 'assistant', provider: 'acme', model: 'beta', stopReason: 'stop', content: [{ type: 'text', text: 'Ready' }] }
  let message
  const started = Promise.withResolvers()
  let stops = 0
  h.deps.createPiRpcClient = ({ onEvent }) => ({
    async start() { fs.unlinkSync(h.spawnInputs.at(-1).bridgeTokenFile) },
    async prompt() { if (message) onEvent('message_end', { message }) },
    async waitSettled() {
      if (message === null) {
        started.resolve()
        await new Promise(() => {})
      }
    },
    async stop() { stops++ },
  })
  const params = { launcher: 'pi-review', cwd: h.dir, model: 'acme/beta', prompt: 'Check' }
  const probe = (extra) => h.n.peer.call('launchers.check', { ...params, ...extra })
  await assert.rejects(probe({ launcher: 'unknown' }), { code: 'bad_request' })
  assert.equal((await probe({ model: 'unknown/model' })).ok, false)
  assert.equal(h.spawnInputs.length, 0)
  for (message of [undefined, { ...answer, model: 'alpha' }, { ...answer, content: [] }, { ...answer, stopReason: 'error' }]) {
    assert.equal((await probe()).ok, false)
  }
  message = answer
  assert.deepEqual(await probe(), { ok: true, model: 'acme/beta', answer: 'Ready' })
  assert.equal(keys.size, 0)
  message = null
  const pending = h.companion.driver.check(params)
  await started.promise
  await h.companion.stop()
  assert.equal((await pending).ok, false)
  assert.equal(keys.size, 0)
  assert.equal(stops, 6)
  for (const input of h.spawnInputs) {
    assert.equal(input.bridgeToken, '')
    assert.equal(input.bridgeSocketPath, '')
    assert.equal(input.modelId, 'beta')
    assert.equal(existsSync(input.cwd), false)
  }
  assert.deepEqual(h.companion.store.list(), [])
})

// ---------------------------------------------------------------------------
// start
// ---------------------------------------------------------------------------

test('start: model/effort/assistant are wired to the Pi client and pid reported', async (t) => {
  const h = await harness(t)
  const session = await startSession(h, { assistant: true, title: 'My Session' })

  assert.equal(session.session_id, 's1')
  assert.equal(session.model, 'acme/alpha')
  assert.equal(session.effort, 'medium')
  assert.equal(session.assistant, true)
  assert.equal(session.title, 'My Session')
  assert.equal(session.permission_mode, 'default')
  assert.equal(session.readonly, false)
  assert.equal('compaction' in session, false)
  assert.equal(session.compaction, undefined)

  const input = h.spawnInputs[0]
  assert.equal(input.provider, 'acme')
  assert.equal(input.modelId, 'alpha')
  assert.equal(input.thinking, 'medium')

  const client = clientFor(h)
  assert.equal(client.pid, 4321)
  const pidEvent = h.n.all('runtime.assistant_pids').find((p) => p?.pids?.s1 === 4321)
  assert.ok(pidEvent, 'assistant pid 4321 should be reported')
})

test('start: unknown model and unsupported effort are bad_request', async (t) => {
  const h = await harness(t)
  await assert.rejects(
    h.n.peer.call('session.start', { session_id: 'bad-model', cwd: h.dir, model: 'nope/missing' }),
    (err) => err.code === 'bad_request',
  )
  await assert.rejects(
    h.n.peer.call('session.start', {
      session_id: 'bad-effort', cwd: h.dir, model: 'acme/beta', effort: 'xhigh',
    }),
    (err) => err.code === 'bad_request',
  )
  assert.equal(h.companion.store.has('bad-model'), false)
})

test('start: plan mode forces readonly; enforce_readonly probes sandbox', async (t) => {
  const h = await harness(t)
  const plan = await startSession(h, { session_id: 'plan1', permission_mode: 'plan' })
  assert.equal(plan.permission_mode, 'plan')
  assert.equal(plan.readonly, true)
  assert.equal(plan.enforce_readonly, false)
  const planInput = h.spawnInputs.find((i) => i.sessionId === 'plan1')
  assert.equal(planInput.readonly, true)
  assert.equal(planInput.enforceReadonly, false)
  const planSpec = h.spawnSpecs.find((s) => s.sessionDir?.includes('plan1'))
  assert.equal(planSpec.sandboxed, false)
})

test('start: enforce_readonly wraps sandbox; probe failure is readonly_unsupported', async (t) => {
  const ok = await harness(t)
  const enforced = await startSession(ok, { session_id: 'enc1', enforce_readonly: true })
  assert.equal(enforced.enforce_readonly, true)
  const encInput = ok.spawnInputs.find((i) => i.sessionId === 'enc1')
  assert.equal(encInput.enforceReadonly, true)
  assert.equal(encInput.readonly, true)
  assert.equal(ok.clients.at(-1)?.pid, 4321)

  const bad = await harness(t, { probeBwrap: async () => ({ ok: false, error: 'bwrap missing' }) })
  await assert.rejects(
    startSession(bad, { session_id: 'enc2', enforce_readonly: true }),
    (err) => err.code === 'readonly_unsupported',
  )
  assert.equal(bad.companion.store.has('enc2'), false)
})

test('hello caps: enforce_readonly auto-derives from the real bwrap probe; explicit boolean wins', async (t) => {
  // No usable sandbox binary: the capability must not be advertised.
  const missingDir = freshDir(t, 'cap-no-bwrap-')
  const missingBin = join(missingDir, 'bwrap-absent')
  const absent = await harness(t, { config: { enforceReadonly: undefined, bwrapBin: missingBin } })
  // The runtime SDK omits a false capability key entirely.
  assert.equal(absent.n.hello.caps.enforce_readonly, undefined)

  // A probe binary that answers --version and successfully enters the minimal
  // sandbox probe reports ok; the capability is then advertised without any
  // explicit config flag.
  const fakeDir = freshDir(t, 'cap-fake-bwrap-')
  const fakeBin = join(fakeDir, 'bwrap')
  writeFileSync(
    fakeBin,
    '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "bubblewrap 0.8.0"; fi\nexit 0\n',
    { mode: 0o755 },
  )
  const probed = await harness(t, { config: { enforceReadonly: undefined, bwrapBin: fakeBin } })
  assert.equal(probed.n.hello.caps.enforce_readonly, true)

  // An explicit boolean always wins over the probe result.
  const forced = await harness(t, { config: { enforceReadonly: true, bwrapBin: missingBin } })
  assert.equal(forced.n.hello.caps.enforce_readonly, true)
  const disabled = await harness(t, { config: { enforceReadonly: false, bwrapBin: fakeBin } })
  assert.equal(disabled.n.hello.caps.enforce_readonly, undefined)
})

// ---------------------------------------------------------------------------
// send / stream / steer
// ---------------------------------------------------------------------------

test('send: streams partial text, appends items on message_end, settles', async (t) => {
  const h = await harness(t)
  const session = await startSession(h, { session_id: 'stream1' })
  await h.n.peer.call('session.watch', { session_id: 'stream1', since_seq: 0 })

  const client = clientFor(h, 'stream1')
  const file = client.sessionFile
  appendNative(file, [
    messageEntry('u1', null, 'user', [{ type: 'text', text: 'question' }]),
    messageEntry('a1', 'u1', 'assistant', [{ type: 'text', text: 'answer' }]),
  ])

  const reply = await h.n.peer.call('session.send', { session_id: 'stream1', text: 'hello' })
  assert.equal(reply.ok, true)
  assert.equal(client.calls.prompt.length, 1)

  client.emit({ type: 'message_update', assistantMessageEvent: { delta: 'Hel' } })
  await until('stream delta', () => h.n.all('session.delta').some((p) => p.text === 'Hel'))

  client.emit({ type: 'message_end' })
  await until('appended items', () => h.n.last('session.items')?.items?.some((i) => i.text === 'answer'))
  await until('stream end', () => h.n.all('session.delta').some((p) => p.text === ''))

  client.emit({ type: 'agent_settled' })
  await until('settled state', () => h.companion.getLive('stream1')?.running === false)
  assert.equal(h.companion.store.get('stream1').busy, false)
  assert.ok(session.session_id)
})

test('send: running session steers; mid-run mode/policy changes are busy', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'steer1' })
  const client = clientFor(h, 'steer1')

  await h.n.peer.call('session.send', { session_id: 'steer1', text: 'first' })
  assert.equal(client.calls.prompt.length, 1)
  client.emit({ type: 'agent_start' })
  await until('running', () => h.companion.getLive('steer1')?.running === true)

  const steerReply = await h.n.peer.call('session.send', { session_id: 'steer1', text: 'second' })
  assert.equal(steerReply.queued, true)
  assert.equal(client.calls.steer.length, 1)
  assert.equal(client.calls.steer[0].text, 'second')

  await assert.rejects(
    h.n.peer.call('session.send', { session_id: 'steer1', text: 'x', permission_mode: 'plan' }),
    (err) => err.code === 'busy',
  )
  await assert.rejects(
    h.n.peer.call('session.send', { session_id: 'steer1', text: 'x', policy: 'new policy' }),
    (err) => err.code === 'busy',
  )

  client.emit({ type: 'agent_settled' })
  await until('settled', () => h.companion.getLive('steer1')?.running === false)
})

// ---------------------------------------------------------------------------
// items / item / image / cursor
// ---------------------------------------------------------------------------

test('history projection: session.items/item/image/cursor over the native file', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'img1' })
  const client = clientFor(h, 'img1')
  writeNativeFile(client.sessionFile, [
    messageEntry('u1', null, 'user', [
      { type: 'text', text: 'look' },
      { type: 'image', mimeType: 'image/png', data: 'QUJDREVG' },
    ]),
  ])

  const page = await h.n.peer.call('session.items', { session_id: 'img1' })
  assert.ok(page.items.length >= 2)
  const imageItem = page.items.find((i) => i.kind === 'image')
  assert.ok(imageItem)
  assert.equal(imageItem.id, '1#1')

  const item = await h.n.peer.call('session.item', { session_id: 'img1', item_id: '1#1' })
  assert.equal(item.id, '1#1')
  assert.equal(item.kind, 'image')

  const image = await h.n.peer.call('session.image', { session_id: 'img1', item_id: '1#1' })
  assert.equal(image.mime, 'image/png')
  assert.equal(image.data, 'QUJDREVG')

  const cursor = h.companion.cursor('img1')
  assert.equal(cursor.to_seq, 1)
  assert.ok(cursor.history.startsWith('pi-companion:img1:'))

  await assert.rejects(
    h.n.peer.call('session.item', { session_id: 'img1', item_id: '9#0' }),
    (err) => err.code === 'internal' || err.message.includes('no item'),
  )
})

// ---------------------------------------------------------------------------
// modes
// ---------------------------------------------------------------------------

test('modes: switch model+effort, roll back on failure, forbid readonly upgrade', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'mode1' })
  const client = clientFor(h, 'mode1')

  const r1 = await h.n.peer.call('session.modes', {
    session_id: 'mode1', model: 'acme/beta', effort: 'low',
  })
  assert.equal(r1.permission_mode, 'default')
  assert.deepEqual(client.calls.setModel.at(-1), ['acme', 'beta'])
  assert.equal(client.calls.setThinkingLevel.at(-1), 'low')
  assert.equal(h.companion.store.get('mode1').model, 'acme/beta')
  assert.equal(h.companion.store.get('mode1').effort, 'low')

  // Failure while switching back triggers rollback to the previous model.
  // a clean synchronous rejection with a successful rollback keeps the
  // hot worker; an uncertain/timeout outcome or a failed rollback is covered by
  // and retires the process instead.
  client.behavior.modelErrorFor = (provider, modelId) => {
    if (modelId === 'alpha') {
      const err = new Error('provider rejected model')
      err.code = 'mode_switch_failed'
      return err
    }
    return null
  }
  await assert.rejects(
    h.n.peer.call('session.modes', { session_id: 'mode1', model: 'acme/alpha' }),
    (err) => err.code === 'mode_switch_failed',
  )
  const rollback = client.calls.setModel.at(-1)
  assert.deepEqual(rollback, ['acme', 'beta'])
  assert.equal(h.companion.store.get('mode1').model, 'acme/beta')
  assert.equal(h.companion.getLive('mode1')?.client, client, 'clean rejection + rollback keeps the hot worker')
  client.behavior.modelErrorFor = null

  // A plan/readonly session cannot be upgraded to a writable mode.
  const p = await harness(t)
  await startSession(p, { session_id: 'plan-mode', permission_mode: 'plan' })
  const pClient = clientFor(p, 'plan-mode')
  for (const mode of ['default', 'bypassPermissions']) {
    await assert.rejects(
      p.n.peer.call('session.modes', { session_id: 'plan-mode', permission_mode: mode }),
      (err) => err.code === 'unsupported',
    )
  }
  assert.equal(p.companion.store.get('plan-mode').permissionMode, 'plan')
  assert.equal(pClient.calls.setModel.length, 0)
})

test('modes: unknown model/effort rejected before touching the process', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'mode2' })
  const client = clientFor(h, 'mode2')
  await assert.rejects(
    h.n.peer.call('session.modes', { session_id: 'mode2', model: 'acme/nope' }),
    (err) => err.code === 'bad_request',
  )
  await assert.rejects(
    h.n.peer.call('session.modes', { session_id: 'mode2', model: 'acme/beta', effort: 'max' }),
    (err) => err.code === 'bad_request',
  )
  assert.equal(client.calls.setModel.length, 0)
})

// ---------------------------------------------------------------------------
// interrupt / rename / close / history
// ---------------------------------------------------------------------------

test('lifecycle: interrupt, rename, history, close retires the conversation', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'life1', title: 'Original' })
  const client = clientFor(h, 'life1')

  const interrupt = await h.n.peer.call('session.interrupt', { session_id: 'life1' })
  assert.equal(interrupt.settled, true)
  assert.equal(client.calls.abort, 1)

  const renamed = await h.n.peer.call('session.rename', { session_id: 'life1', title: '  Renamed  ' })
  assert.equal(renamed.ok, true)
  assert.equal(h.companion.store.get('life1').title, 'Renamed')
  assert.deepEqual(client.calls.setSessionName.at(-1), 'Renamed')

  const history = await h.n.peer.call('sessions.history', {
    since: new Date(0).toISOString(),
    until: new Date(Date.now() + 60_000).toISOString(),
    limit: 20,
  })
  assert.ok(Array.isArray(history.rows))
  assert.ok(history.rows.some((r) => r.session_id === 'life1'))
  assert.equal(history.complete, true)

  const close = await h.n.peer.call('session.close', { session_id: 'life1' })
  assert.equal(close.ok, true)
  assert.equal(client.calls.stop, 1)
  assert.equal(h.companion.store.get('life1').closed, true)
  assert.equal(h.companion.getLive('life1'), null)
  const pidParams = h.n.all('runtime.assistant_pids')
  assert.ok(pidParams.some((p) => p?.pids?.life1 === 4321))
  const lastPids = pidParams.at(-1)?.pids || {}
  assert.equal(Object.prototype.hasOwnProperty.call(lastPids, 'life1'), false)

  await assert.rejects(
    h.n.peer.call('session.send', { session_id: 'life1', text: 'after close' }),
    (err) => err.code === 'conversation_retired',
  )
})

test('close on unknown session is idempotent', async (t) => {
  const h = await harness(t)
  const res = await h.n.peer.call('session.close', { session_id: 'ghost' })
  assert.equal(res.ok, true)
})

// ---------------------------------------------------------------------------
// compaction
// ---------------------------------------------------------------------------

test('compaction: start checkpoints and end settles done/failed', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'compact1' })
  const client = clientFor(h, 'compact1')

  client.emit({ type: 'compaction_start' })
  await until('checkpoint event', () => h.n.last('session.compaction.checkpoint')?.session_id === 'compact1')
  assert.equal(h.companion.store.get('compact1').compactionState, 'running')

  client.emit({ type: 'compaction_end' })
  await until('settled event', () => h.n.last('session.compaction.settled')?.session_id === 'compact1')
  assert.equal(h.companion.store.get('compact1').compactionState, 'done')

  client.emit({ type: 'compaction_start' })
  client.emit({ type: 'compaction_end', error: 'disk full' })
  await until('failed settled', () => h.n.last('session.compaction.settled')?.error === 'disk full')
  assert.equal(h.companion.store.get('compact1').compactionState, 'failed')
})

// ---------------------------------------------------------------------------
// bridge.authorize
// ---------------------------------------------------------------------------

test('authorize: readonly blocks shell and writes', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'ro1', permission_mode: 'plan' })

  const shell = await h.companion.authorize({
    session_id: 'ro1', tool_name: 'bash', tool_input: { command: 'ls' },
  })
  assert.equal(shell.allow, false)
  assert.equal(shell.code, 'readonly')

  const write = await h.companion.authorize({
    session_id: 'ro1', tool_name: 'write', tool_input: { path: '/tmp/x.md' },
  })
  assert.equal(write.allow, false)
  assert.equal(write.code, 'readonly')
})

test('authorize: shell-gates block gated commands; unparseable and missing rules fail closed', async (t) => {
  const h = await harness(t, {
    tools: [{ name: 'persona_kubectl', shell: ['kubectl'] }],
  })
  await startSession(h, { session_id: 'gate1' })

  const gated = await h.companion.authorize({
    session_id: 'gate1', tool_name: 'bash', tool_input: { command: 'kubectl get pods' },
  })
  assert.equal(gated.allow, false)
  assert.equal(gated.code, 'shell_gate')

  const evaded = await h.companion.authorize({
    session_id: 'gate1', tool_name: 'bash', tool_input: { command: 'eval "kubectl get ns"' },
  })
  assert.equal(evaded.code, 'shell_gate')

  const plain = await h.companion.authorize({
    session_id: 'gate1', tool_name: 'bash', tool_input: { command: 'ls -la' },
  })
  // a plain read-only shell command no longer self-allows in default mode.
  assert.equal(plain.allow, false)
  assert.equal(plain.needConfirm, true)

  const unparseable = await h.companion.authorize({
    session_id: 'gate1', tool_name: 'bash', tool_input: {},
  })
  assert.equal(unparseable.allow, false)
  assert.equal(unparseable.code, 'uncheckable_command')

  const broken = await harness(t, { fetchTools: async () => { throw new Error('rules down') } })
  await startSession(broken, { session_id: 'broken1' })
  const denied = await broken.companion.authorize({
    session_id: 'broken1', tool_name: 'bash', tool_input: { command: 'kubectl x' },
  })
  assert.equal(denied.allow, false)
  assert.equal(denied.code, 'rules_unavailable')
})

test('authorize: memory notes allowed, boundary violations denied', async (t) => {
  const h = await harness(t)
  const memDir = join(h.dir, 'mem')
  mkdirSync(memDir, { recursive: true })
  writeFileSync(join(memDir, 'Existing-Note.md'), '# memory\n', { mode: 0o600 })
  await startSession(h, { session_id: 'mem1', assistant: true, memory_dir: memDir })

  const fresh = await h.companion.authorize({
    session_id: 'mem1', tool_name: 'write', tool_input: { path: join(memDir, 'New-Note.md') },
  })
  assert.equal(fresh.allow, true)
  assert.equal(fresh.code, 'memory_note')

  const existing = await h.companion.authorize({
    session_id: 'mem1', tool_name: 'edit', tool_input: { path: join(memDir, 'Existing-Note.md') },
  })
  assert.equal(existing.allow, true)

  const subdir = await h.companion.authorize({
    session_id: 'mem1', tool_name: 'write', tool_input: { path: join(memDir, 'sub', 'Note.md') },
  })
  assert.equal(subdir.allow, false)
  assert.equal(subdir.code, 'memory_boundary')

  const badName = await h.companion.authorize({
    session_id: 'mem1', tool_name: 'write', tool_input: { path: join(memDir, 'bad name!.md') },
  })
  assert.equal(badName.allow, false)
  assert.equal(badName.code, 'memory_boundary')

  const outside = await h.companion.authorize({
    session_id: 'mem1', tool_name: 'write', tool_input: { path: join(h.dir, 'other.txt') },
  })
  // Outside the approved memory directory the default mode asks for confirmation.
  assert.equal(outside.allow, false)
  assert.equal(outside.needConfirm, true)
  assert.equal(outside.reason, 'default permission mode requires confirmation')

  // A symlink pointed outside the memory dir must not be treated as a note.
  const linkPath = join(memDir, 'evil-link.md')
  try { rmSync(linkPath, { force: true }) } catch {}
  try {
    // symlink to an outside target; creation may be restricted on some hosts.
    const { symlinkSync } = await import('node:fs')
    symlinkSync(join(h.dir, 'outside-note.md'), linkPath)
    const linked = await h.companion.authorize({
      session_id: 'mem1', tool_name: 'write', tool_input: { path: linkPath },
    })
    assert.notEqual(linked.code, 'memory_note')
  } catch {
    // symlink unsupported in this environment; covered by store tests.
  }
})

test('authorize: unknown/closed sessions fail closed; ordinary tools allowed', async (t) => {
  const h = await harness(t)
  const unknown = await h.companion.authorize({
    session_id: 'ghost', tool_name: 'bash', tool_input: { command: 'ls' },
  })
  assert.equal(unknown.allow, false)
  assert.equal(unknown.code, 'unknown_session')

  await startSession(h, { session_id: 'open1' })
  const grep = await h.companion.authorize({
    session_id: 'open1', tool_name: 'grep', tool_input: { pattern: 'x' },
  })
  assert.equal(grep.allow, true)

  await h.n.peer.call('session.close', { session_id: 'open1' })
  const closed = await h.companion.authorize({
    session_id: 'open1', tool_name: 'bash', tool_input: { command: 'ls' },
  })
  assert.equal(closed.allow, false)
  assert.equal(closed.code, 'retired')
})

// ---------------------------------------------------------------------------
// UI requests / bridge.ask
// ---------------------------------------------------------------------------

test('ui: extension_ui_request confirm is bridged to rt.ask and responded', async (t) => {
  const h = await harness(t, { ask: async () => ({ confirmed: true }) })
  await startSession(h, { session_id: 'ui1' })
  const client = clientFor(h, 'ui1')

  client.emit({ type: 'extension_ui_request', id: 'ui-req-1', method: 'confirm', message: 'Continue?' })
  await until('respondUi', () => client.calls.respondUi.length === 1)
  assert.equal(client.calls.respondUi[0][0], 'ui-req-1')
  assert.deepEqual(client.calls.respondUi[0][1], { confirmed: true })
  assert.equal(h.asked.length, 1)
  assert.equal(h.asked[0].kind, 'permission')
  assert.equal(h.asked[0].message, 'Continue?')

  const select = await h.companion.handleUiRequest('ui1', { id: 'sel1', method: 'select', options: ['a', 'b'] })
  // deps.ask default returns {confirmed:true}; mapUiResponse select falls back to value undefined
  assert.ok(select)
})

test('bridge handlers expose state/tools and ask through injected deps', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'bh1', policy: 'be careful', memory_dir: join(h.dir, 'mem') })

  const state = await h.bridgeHandlers['bridge.state']({ session_id: 'bh1' })
  assert.equal(state.permission_mode, 'default')
  assert.equal(state.policy, 'be careful')
  assert.ok(typeof state.memory_prompt === 'string')

  const tools = await h.bridgeHandlers['bridge.tools']({ session_id: 'bh1' })
  assert.ok(Array.isArray(tools.tools))

  const asked = await h.bridgeHandlers['bridge.ask']({ session_id: 'bh1', kind: 'input', question: 'name?' })
  assert.ok(asked)
  assert.equal(h.asked.length, 1)
})

// ---------------------------------------------------------------------------
// listSessions wire + main entry smoke
// ---------------------------------------------------------------------------

test('listSessions returns wire rows and reflects lifecycle', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'list1', title: 'Listed' })
  const rows = h.companion.driver.listSessions()
  assert.equal(rows.length, 1)
  assert.equal(rows[0].session_id, 'list1')
  assert.equal(rows[0].title, 'Listed')
  assert.equal(rows[0].status, 'idle')
  assert.ok('space_name' in rows[0])
  assert.ok('rev' in rows[0])
})

test('decoupling: start works with only the Pi client/bridge deps injected', async (t) => {
  const dir = freshDir(t, 'companion-decouple-')
  const n = await startFakeNode(t, { path: join(dir, 'rt.sock'), features: ['assistant_pids'] })
  // a native session file must live inside sessions/<id>/.
  const decSessionDir = join(dir, 'sessions', 'dec1')
  mkdirSync(decSessionDir, { recursive: true, mode: 0o700 })
  const nativeFile = join(decSessionDir, 'dec-native.jsonl')
  writeNativeFile(nativeFile, [])
  // a header-bound file is launchable only when the durable index
  // points at it; seed that binding so this decoupling test exercises the
  // indexed-recovery path rather than the unindexed-directory rejection.
  writeFileSync(
    join(dir, 'sessions.json'),
    JSON.stringify([{ id: 'dec1', nativeSessionFile: nativeFile }]),
    { mode: 0o600 },
  )
  let spawned = false
  const companion = createPiCompanion(
    {
      dataDir: dir,
      socketPath: n.path,
      launcherModels: MODELS,
      defaultModel: 'acme/alpha',
      providerConfig: { $schema: 'models', providers: {} },
      log: () => {},
    },
    {
      createPiRpcClient: async () => {
        spawned = true
        return {
          pid: 999, sessionFile: nativeFile, running: false,
          async start() {}, async prompt() {}, async steer() {}, async abort() {},
          async setModel() {}, async setThinkingLevel() {}, async respondUi() {},
          async setSessionName() {}, async stop() {},
        }
      },
      createBridgeIpcServer: () => ({
        socketPath: join(dir, 'bridge.sock'),
        async start() {}, async close() {}, issueToken: () => 'tok', revokeToken() {},
      }),
    },
  )
  t.after(async () => {
    await companion.stop().catch(() => {})
    rmSync(dir, { recursive: true, force: true })
  })
  await n.ready
  const res = await n.peer.call('session.start', { session_id: 'dec1', cwd: dir })
  assert.equal(res.session.session_id, 'dec1')
  assert.equal(spawned, true)
  const models = await companion.driver.models()
  assert.equal(models.agent, 'pi')
  assert.equal(models.models.length, 2)
})

test('main: --help exits 0 and config loading rejects missing file', async (t) => {
  const { main } = await import('../rpc-companion.mjs')
  const code = await main(['node', 'pi-companion', '--help'])
  assert.equal(code, 0)
  await assert.rejects(main(['node', 'pi-companion', '--config', join(freshDir(t), 'missing.json')]))
})

test('the pinned runtime node binary exists', () => {
  assert.ok(existsSync(NODE), `pinned node missing: ${NODE}`)
})

// ===========================================================================
// Session id validation and safe native file resolution
// ===========================================================================

// ---- session id validation + safe native file resolution --------------

test('session id regex accepts safe ids and rejects traversal before side effects', async (t) => {
  for (const ok of ['a', 'A1', 'x.y-z_0', 'Z_9.-', 'a'.repeat(128)]) {
    assert.doesNotThrow(() => assertValidSessionId(ok), `should accept ${ok}`)
  }
  for (const bad of ['', '.', '..', '../x', 'a/b', 'a\\b', 'a b', 'a\x00b', 'a/', 'a'.repeat(129)]) {
    assert.throws(
      () => assertValidSessionId(bad),
      (e) => e.code === 'bad_request',
      `should reject ${JSON.stringify(bad)}`,
    )
  }

  const h = await harness(t)
  await assert.rejects(
    h.n.peer.call('session.start', { session_id: '../evil', cwd: h.dir }),
    (e) => e.code === 'bad_request',
  )
  assert.equal(h.companion.store.has('../evil'), false)
  // Validation precedes sessions/<id> directory creation.
  assert.equal(existsSync(join(h.dir, 'evil')), false)
})

test('resolveSafeSessionFile rejects symlinks, escapes, arrays and bad headers', (t) => {
  const dir = freshDir(t, 'safe-file-rejects-escape-')
  const store = createSessionStore({ dataDir: dir })
  const id = 'safe1'
  const sdir = store.sessionDir(id)
  const real = join(sdir, 'real.jsonl')
  writeNativeFile(real, [])
  const link = join(sdir, 'link.jsonl')
  symlinkSync(real, link)

  assert.throws(
    () => store.resolveSafeSessionFile(id, link),
    (e) => e.code === 'bad_request' && /symlink/.test(e.message),
  )

  const outside = join(dir, 'outside.jsonl')
  writeNativeFile(outside, [])
  assert.throws(
    () => store.resolveSafeSessionFile(id, outside),
    (e) => e.code === 'bad_request' && /escapes/.test(e.message),
  )

  const badJson = join(sdir, 'bad-json.jsonl')
  writeFileSync(badJson, '{not json\n')
  assert.throws(
    () => store.resolveSafeSessionFile(id, badJson),
    (e) => e.code === 'bad_request' && /header/.test(e.message),
  )

  const arrayHeader = join(sdir, 'array-header.jsonl')
  writeFileSync(arrayHeader, '[1,2,3]\n')
  assert.throws(() => store.resolveSafeSessionFile(id, arrayHeader), (e) => e.code === 'bad_request')

  assert.equal(store.resolveSafeSessionFile(id, real), realpathSync(real))
  rmSync(dir, { recursive: true, force: true })
})

test('resolveSafeSessionFile adopts a not-yet-created Pi path inside the id dir', (t) => {
  const dir = freshDir(t, 'safe-file-pending-path-')
  const store = createSessionStore({ dataDir: dir })
  const id = 'pending1'
  const sdir = store.sessionDir(id)
  const pending = join(sdir, '2026-12-24T09-00-00-000Z_pending1.jsonl')
  assert.equal(existsSync(pending), false)
  assert.equal(store.resolveSafeSessionFile(id, pending), resolve(pending))

  assert.equal(store.resolveSafeSessionFile(id, 'relative/pending.jsonl'), '')

  const escape = join(sdir, '..', '..', 'evil-pending.jsonl')
  assert.throws(
    () => store.resolveSafeSessionFile(id, escape),
    (e) => e.code === 'bad_request' && /escapes/.test(e.message),
  )

  // a missing parent outside sessions/<id>/ is a failed pending
  // validation and must throw bad_request instead of degrading to an empty path.
  const missingParent = join(dir, 'sessions', 'does-not-exist', 'x.jsonl')
  assert.throws(
    () => store.resolveSafeSessionFile(id, missingParent),
    (e) => e.code === 'bad_request' && /escapes/.test(e.message),
  )
  rmSync(dir, { recursive: true, force: true })
})

test('store backfill never adopts a symlinked jsonl (lstat)', (t) => {
  const dir = freshDir(t, 'store-backfill-no-symlink-')
  const sid = 'linkback'
  const sdir = join(dir, 'sessions', sid)
  mkdirSync(sdir, { recursive: true, mode: 0o700 })
  const target = join(dir, 'target.jsonl')
  writeNativeFile(target, [])
  symlinkSync(target, join(sdir, 'only-link.jsonl'))
  writeFileSync(join(dir, 'sessions.json'), JSON.stringify([{ id: sid }]), { mode: 0o600 })

  const store = createSessionStore({ dataDir: dir })
  assert.equal(store.get(sid).nativeSessionFile, '')
  rmSync(dir, { recursive: true, force: true })
})

// ---- immutable binding / per-session agent dir / failure handling -----

test('default->plan flip rebuilds the immutable binding and retires the old worker', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'bind1' })
  const c1 = h.clients.at(-1)
  assert.equal(h.spawnInputs.at(-1).readonly, false)

  await h.n.peer.call('session.modes', { session_id: 'bind1', permission_mode: 'plan' })
  await until('second worker spawned', () => h.clients.length === 2)
  assert.ok(c1.calls.stop >= 1, 'old worker must be stopped before rebuild')
  assert.equal(h.spawnInputs.at(-1).readonly, true)
  assert.equal(h.companion.store.get('bind1').permissionMode, 'plan')

  const c2 = h.clients.at(-1)
  await h.n.peer.call('session.send', { session_id: 'bind1', text: 'after rebuild' })
  assert.equal(c2.calls.prompt.length, 1)
  assert.equal(c1.calls.prompt.length, 0)
})

test('per-session 0700 agent dir, 0600 models/token, token removed on close', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'agent1', assistant: true })

  const agentDir = join(h.dir, 'agents', 'agent1')
  assert.equal(statSync(agentDir).mode & 0o777, 0o700)
  assert.equal(statSync(join(agentDir, 'models.json')).mode & 0o777, 0o600)

  const input = h.spawnInputs.find((i) => i.sessionId === 'agent1')
  const tokenFile = input.bridgeTokenFile
  assert.match(tokenFile, /\.bridge-token\.\d+$/)
  assert.equal(statSync(tokenFile).mode & 0o777, 0o600)
  const bootstrap = JSON.parse(readFileSync(tokenFile, 'utf8'))
  assert.equal(bootstrap.token, 'token-agent1')
  assert.ok(bootstrap.providers && typeof bootstrap.providers === 'object')

  assert.ok(input.agentDir)
  assert.equal(input.bridgeToken, 'token-agent1')
  assert.equal(input.stripGatewayKeys, true)

  await h.n.peer.call('session.close', { session_id: 'agent1' })
  assertNoBridgeTokenFiles(agentDir)
})

test('agent-dir/env and spawn-spec failures raise start_failed and persist nothing', async (t) => {
  const envH = await harness(t, {
    env: {
      buildProviderConfig: () => ({ providers: {} }),
      writeRuntimeAgentDir: async () => { throw new Error('EACCES agent dir') },
    },
  })
  await assert.rejects(
    startSession(envH, { session_id: 'envfail' }),
    (e) => e.code === 'start_failed',
  )
  assert.equal(envH.companion.store.has('envfail'), false)

  const specH = await harness(t, { buildPiSpawnSpec: () => { throw new Error('bad spec') } })
  await assert.rejects(
    startSession(specH, { session_id: 'specfail' }),
    (e) => e.code === 'start_failed',
  )
  assert.equal(specH.companion.store.has('specfail'), false)

  // enforceReadonly with no sanctioned sandbox spec must never fall back to pi.
  const bareH = await harness(t, { omitSpawnSpec: true })
  await assert.rejects(
    startSession(bareH, { session_id: 'bare', enforce_readonly: true }),
    (e) => e.code === 'start_failed',
  )
  assert.equal(bareH.clients.length, 0)
})

// ---- default-mode confirmation, disconnect fail-closed, real paths ---

test('default mode confirms every shell that passes gates, including read-only commands; bypass allows', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'def1' })

  const write = await h.companion.authorize({
    session_id: 'def1', tool_name: 'write', tool_input: { path: join(h.dir, 'a.txt') },
  })
  assert.equal(write.allow, false)
  assert.equal(write.needConfirm, true)
  assert.ok(write.confirmTitle && write.confirmMessage)
  assert.equal(write.reason, 'default permission mode requires confirmation')

  const shell = await h.companion.authorize({
    session_id: 'def1', tool_name: 'bash', tool_input: { command: 'rm -rf build' },
  })
  assert.equal(shell.needConfirm, true)

  // regression: there is no read-only shell exemption anymore.
  const ro = await h.companion.authorize({
    session_id: 'def1', tool_name: 'bash', tool_input: { command: 'git status --short' },
  })
  assert.equal(ro.allow, false)
  assert.equal(ro.needConfirm, true)

  const branch = await h.companion.authorize({
    session_id: 'def1', tool_name: 'bash', tool_input: { command: 'git branch feature-x' },
  })
  assert.equal(branch.allow, false)
  assert.equal(branch.needConfirm, true)

  for (const name of ['sh', 'zsh', 'fish', 'powershell', 'pwsh', 'cmd', 'shell', 'terminal', 'exec', 'run_command']) {
    const r = await h.companion.authorize({
      session_id: 'def1', tool_name: name, tool_input: { command: 'echo hi' },
    })
    assert.equal(r.allow, false, `shell tool name ${name} should still be gated`)
    assert.equal(r.needConfirm, true, `shell tool name ${name} should request confirmation`)
  }

  await h.n.peer.call('session.modes', { session_id: 'def1', permission_mode: 'bypassPermissions' })
  const bypassWrite = await h.companion.authorize({
    session_id: 'def1', tool_name: 'write', tool_input: { path: join(h.dir, 'b.txt') },
  })
  assert.equal(bypassWrite.allow, true)
  assert.equal(bypassWrite.code, 'write_bypass')
  const bypassShell = await h.companion.authorize({
    session_id: 'def1', tool_name: 'bash', tool_input: { command: 'rm x' },
  })
  assert.equal(bypassShell.allow, true)
  assert.equal(bypassShell.code, 'shell_bypass')
})

test('without injected fetchTools a disconnected hub fails closed and recovers', async (t) => {
  const h = await harness(t, { fetchTools: false })
  await startSession(h, { session_id: 'disc1' })

  h.n.setHub(false)
  await until('hub disconnected', () => h.companion.rt.hubConnected === false)
  const denied = await h.companion.authorize({
    session_id: 'disc1', tool_name: 'write', tool_input: { path: join(h.dir, 'x.md') },
  })
  assert.equal(denied.allow, false)
  assert.equal(denied.code, 'runtime_disconnected')

  h.n.setHub(true)
  await until('hub reconnected', () => h.companion.rt.hubConnected === true)
  const ok = await h.companion.authorize({ session_id: 'disc1', tool_name: 'grep', tool_input: { pattern: 'x' } })
  assert.equal(ok.allow, true)
})

test('resolveRealTargetPath follows symlinks and nearest existing ancestors', (t) => {
  const dir = freshDir(t, 'real-target-symlink-')
  mkdirSync(join(dir, 'real'), { recursive: true })
  writeFileSync(join(dir, 'real', 'secret.md'), 'x')
  mkdirSync(join(dir, 'mem'), { recursive: true })
  symlinkSync(join(dir, 'real'), join(dir, 'mem', 'realdir'))
  symlinkSync(join(dir, 'real', 'secret.md'), join(dir, 'mem', 'link.md'))

  assert.equal(
    resolveRealTargetPath(join(dir, 'mem', 'link.md'), dir),
    join(dir, 'real', 'secret.md'),
  )
  assert.equal(
    resolveRealTargetPath(join(dir, 'mem', 'realdir', 'new.md'), dir),
    join(dir, 'real', 'new.md'),
  )
  assert.equal(
    resolveRealTargetPath(join(dir, 'mem', 'nope', 'deep', 'f.md'), dir),
    join(dir, 'mem', 'nope', 'deep', 'f.md'),
  )
  rmSync(dir, { recursive: true, force: true })
})

test('symlink escaping memory dir is hard denied before the note decision', async (t) => {
  const h = await harness(t)
  const memDir = join(h.dir, 'mem')
  mkdirSync(memDir, { recursive: true })
  mkdirSync(join(h.dir, 'outside'), { recursive: true })
  writeFileSync(join(h.dir, 'outside', 'secret.md'), '# secret\n')
  symlinkSync(join(h.dir, 'outside', 'secret.md'), join(memDir, 'evil.md'))
  await startSession(h, { session_id: 'memlink', assistant: true, memory_dir: memDir })

  const r = await h.companion.authorize({
    session_id: 'memlink', tool_name: 'write', tool_input: { path: join(memDir, 'evil.md') },
  })
  assert.equal(r.allow, false)
  assert.equal(r.block, true)
  assert.equal(r.code, 'symlink_target')
  assert.equal(r.needConfirm, undefined)
  assert.notEqual(r.code, 'memory_note')
})

// ---- server-side readonly tool catalog + call gate -------------------

test('readonly catalog is explicit-only; call_tool enforces and reaches mcp', async (t) => {
  const tools = [
    { name: 'read_file', read_only: true },
    { name: 'grep', annotations: { readOnlyHint: true } },
    { name: 'read_nested', readonly: true },
    { name: 'write_file' },
    { name: 'bash' },
  ]
  const h = await harness(t, { tools })
  await startSession(h, { session_id: 'readonly-catalog-explicit', permission_mode: 'plan' })

  const state = await h.bridgeHandlers['bridge.state']({ session_id: 'readonly-catalog-explicit' })
  assert.deepEqual(
    state.readonlyTools.sort(),
    ['grep', 'read_file', 'read_nested'],
  )
  assert.ok(state.readonlyTools.every((name) => typeof name === 'string'), 'readonlyTools must be name strings')
  const listed = await h.bridgeHandlers['bridge.tools']({ session_id: 'readonly-catalog-explicit' })
  assert.deepEqual(
    listed.tools.map((x) => x.name).sort(),
    ['grep', 'read_file', 'read_nested'],
  )

  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: 'readonly-catalog-explicit', name: 'write_file', arguments: {} }),
    (e) => e.code === 'forbidden' && e.message === 'tool not allowed in readonly session',
  )
  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: 'readonly-catalog-explicit', name: 'totally_unknown', arguments: {} }),
    (e) => e.code === 'forbidden',
  )

  const out = await h.bridgeHandlers['bridge.call_tool']({
    session_id: 'readonly-catalog-explicit', name: 'read_file', arguments: { path: '/x' },
  })
  assert.ok(out)
  assert.equal(h.n.toolCalls.at(-1).name, 'read_file')
})

test('empty catalog fails closed and call_tool fetches a fresh catalog every time', async (t) => {
  let calls = 0
  const h = await harness(t, {
    fetchTools: async () => { calls += 1; return [] },
  })
  await startSession(h, { session_id: 'empty-catalog-fail-closed' })

  for (let i = 0; i < 2; i += 1) {
    await assert.rejects(
      h.bridgeHandlers['bridge.call_tool']({ session_id: 'empty-catalog-fail-closed', name: 'anything' }),
      (e) => e.code === 'forbidden',
    )
  }
  // call_tool must not reuse a cached/empty catalog; each attempt refreshes.
  assert.equal(calls, 2)
})

// ---- supervision policy precedence / persistence / memory isolation ---

test('policy precedence at start, including explicit empty string', async (t) => {
  const h = await harness(t)
  await startSession(h, {
    session_id: 'p1', supervision_instructions: 'SI', supervision_policy: 'SP', policy: 'P',
  })
  assert.equal(h.companion.store.get('p1').policy, 'SI')

  await startSession(h, { session_id: 'p2', supervision_policy: 'SP', policy: 'P' })
  assert.equal(h.companion.store.get('p2').policy, 'SP')

  await startSession(h, { session_id: 'p3', policy: 'P' })
  assert.equal(h.companion.store.get('p3').policy, 'P')

  await startSession(h, { session_id: 'p4', supervision_instructions: '' })
  assert.equal(h.companion.store.get('p4').policy, '')
})

test('idle send persists policy/mode before prompt and empty string clears', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'polidle' })
  const client = clientFor(h, 'polidle')
  const seen = []
  const originalPrompt = client.prompt.bind(client)
  client.prompt = async (text, opts) => {
    seen.push({
      policy: h.companion.store.get('polidle').policy,
      mode: h.companion.store.get('polidle').permissionMode,
    })
    return originalPrompt(text, opts)
  }

  await h.companion.driver.send({ session_id: 'polidle', text: 'go', supervision_policy: 'NEW' })
  assert.deepEqual(seen[0], { policy: 'NEW', mode: 'default' })
  assert.equal(h.companion.getLive('polidle').policy, 'NEW')

  client.emit({ type: 'agent_settled' })
  await until('settled', () => h.companion.getLive('polidle')?.running === false)

  await h.companion.driver.send({ session_id: 'polidle', text: 'again', policy: '' })
  assert.equal(h.companion.store.get('polidle').policy, '')
})

test('memory dir is enabled only for non-isolated assistant identity', async (t) => {
  const h = await harness(t)
  const cases = [
    { id: 'm_on', params: { assistant: true }, enabled: true, dir: join(h.dir, 'memory') },
    { id: 'm_off', params: { assistant: false }, enabled: false },
    { id: 'm_guestp', params: { assistant: true, guest_policy: { allowed: true } }, enabled: false },
    { id: 'm_guestt', params: { assistant: true, guest_token: 'gtok' }, enabled: false },
    { id: 'm_inbox', params: { assistant: true, origin: 'inbox' }, enabled: false },
    { id: 'm_inboxp', params: { assistant: true, inbox_policy: {} }, enabled: false },
    { id: 'm_custom', params: { assistant: true, memory_dir: join(h.dir, 'custom-mem') }, enabled: true, dir: join(h.dir, 'custom-mem') },
  ]
  for (const c of cases) {
    await startSession(h, { session_id: c.id, ...c.params })
    const row = h.companion.store.get(c.id)
    assert.equal(Boolean(row.memoryDir), c.enabled, c.id)
    if (c.enabled) assert.equal(row.memoryDir, c.dir, c.id)
  }
})

// ---- cumulative streaming blocks --------------------------------------

test('text deltas accumulate by contentIndex; thinking never streams; text_end corrects', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'text-delta-content-index' })
  await h.n.peer.call('session.watch', { session_id: 'text-delta-content-index', since_seq: 0 })
  const client = clientFor(h, 'text-delta-content-index')
  const deltaTexts = () => h.n.all('session.delta').map((p) => p.text)

  client.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_start', contentIndex: 0 } })
  client.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_delta', contentIndex: 0, delta: 'A' } })
  await until('stream A', () => deltaTexts().includes('A'))

  client.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_delta', contentIndex: 0, delta: 'B' } })
  await until('stream AB', () => deltaTexts().includes('AB'))

  client.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_start', contentIndex: 1 } })
  client.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_delta', contentIndex: 1, delta: 'X' } })
  await until('stream ABX ordered by index', () => deltaTexts().includes('ABX'))

  client.emit({
    type: 'message_update',
    assistantMessageEvent: { type: 'thinking_delta', contentIndex: 2, delta: 'SECRET_THINKING' },
  })
  await new Promise((r) => setTimeout(r, 40))
  assert.ok(!deltaTexts().some((text) => typeof text === 'string' && text.includes('SECRET_THINKING')))

  client.emit({
    type: 'message_update',
    assistantMessageEvent: { type: 'text_end', contentIndex: 0, content: 'corrected body' },
  })
  // Block 0 is replaced by its final content; block 1 still follows in index order.
  await until('text_end correction', () => deltaTexts().includes('corrected bodyX'))
  const lastText = deltaTexts().filter(Boolean).at(-1)
  assert.equal(lastText, 'corrected bodyX')
})

// ---- cursor baseline + incremental sync -------------------------------

test('cursor anchors to_seq=2 and sync pushes only the third entry', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'cursor-anchor-sync' })
  await h.n.peer.call('session.watch', { session_id: 'cursor-anchor-sync', since_seq: 0 })
  const client = clientFor(h, 'cursor-anchor-sync')
  writeNativeFile(client.sessionFile, [
    messageEntry('u1', null, 'user', [{ type: 'text', text: 'u1' }]),
    messageEntry('a1', 'u1', 'assistant', [{ type: 'text', text: 'a1' }]),
  ])

  const cursor = h.companion.cursor('cursor-anchor-sync')
  assert.equal(cursor.to_seq, 2)
  assert.ok(cursor.history.startsWith('pi-companion:cursor-anchor-sync:'))

  appendNative(client.sessionFile, [
    messageEntry('a2', 'a1', 'assistant', [{ type: 'text', text: 'a2' }]),
  ])
  await h.companion.projector.sync('cursor-anchor-sync')

  await until('incremental items push', () => h.n.last('session.items')?.to_seq === 3)
  const pushed = h.n.last('session.items')
  assert.equal(pushed.from_seq, 2)
  assert.equal(pushed.to_seq, 3)
  assert.equal(pushed.items.length, 1)
  assert.equal(pushed.items[0].text, 'a2')
  assert.ok(!pushed.reset)
})

test('scheduled resync picks up an append landing just after the first sync', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'scheduled-resync-append' })
  await h.n.peer.call('session.watch', { session_id: 'scheduled-resync-append', since_seq: 0 })
  const client = clientFor(h, 'scheduled-resync-append')
  writeNativeFile(client.sessionFile, [
    messageEntry('u1', null, 'user', [{ type: 'text', text: 'u1' }]),
    messageEntry('a1', 'u1', 'assistant', [{ type: 'text', text: 'a1' }]),
  ])
  h.companion.cursor('scheduled-resync-append')

  h.companion.projector.scheduleResync('scheduled-resync-append')
  appendNative(client.sessionFile, [
    messageEntry('a2', 'a1', 'assistant', [{ type: 'text', text: 'late-a2' }]),
  ])

  await until('delayed resync push', () => h.n.last('session.items')?.items?.some((i) => i.text === 'late-a2'))
})

// ---- locks/generations/stop ------------------------------------------

test('process exit enables cold recovery with a fresh worker', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'cold1' })
  const c1 = h.clients.at(-1)
  c1.exit({ code: 1, crashed: true })
  await until('live entry removed', () => h.companion.getLive('cold1') === null)

  await h.n.peer.call('session.send', { session_id: 'cold1', text: 'cold again' })
  assert.equal(h.clients.length, 2)
  const c2 = h.clients.at(-1)
  assert.notEqual(c1, c2)
  assert.equal(c2.calls.prompt.length, 1)
})

test('close winning during spawn invalidates the generation and retires the worker', async (t) => {
  const h = await harness(t)
  let releaseGate
  const gate = new Promise((resolve) => { releaseGate = resolve })
  let entered = false
  const originalFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    entered = true
    await gate
    return originalFactory(init)
  }
  t.after(() => releaseGate?.())

  const startP = h.n.peer.call('session.start', { session_id: 'race1', cwd: h.dir })
  await until('spawn factory entered', () => entered)

  const closeP = h.companion.driver.close({ session_id: 'race1' })
  releaseGate()

  await assert.rejects(startP, (e) => e.code === 'conversation_retired')
  await closeP
  await until('racing worker stopped', () => h.clients[0]?.calls.stop >= 1)
  assert.equal(h.companion.store.get('race1')?.closed, true)
})

test('stopping rejects new start/send/modes with runtime_away', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'stop1' })
  await h.companion.stop()

  await assert.rejects(
    h.companion.driver.start({ session_id: 'stop2', cwd: h.dir }),
    (e) => e.code === 'runtime_away',
  )
  await assert.rejects(
    h.companion.driver.send({ session_id: 'stop1', text: 'x' }),
    (e) => e.code === 'runtime_away',
  )
  await assert.rejects(
    h.companion.driver.modes({ session_id: 'stop1', permission_mode: 'plan' }),
    (e) => e.code === 'runtime_away',
  )
})

// ---- rename async error ----------------------------------------------

test('rename awaits setSessionName and maps async failure to rename_failed', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'rn1' })
  const client = clientFor(h, 'rn1')
  client.setSessionName = async () => { throw new Error('name rpc down') }

  await assert.rejects(
    h.companion.driver.rename({ session_id: 'rn1', title: 'New Name' }),
    (e) => e.code === 'rename_failed',
  )
  assert.equal(h.companion.store.get('rn1').title, 'New Name')
})

// ---- start signal / first prompt images / preflight recovery ---------

test('image-only first prompt is dispatched with normalized images', async (t) => {
  const h = await harness(t)
  await h.n.peer.call('session.start', {
    session_id: 'imgfirst',
    cwd: h.dir,
    model: 'acme/alpha',
    effort: 'medium',
    images: [{ data: 'QUJD', mimeType: 'image/png' }],
  })
  const client = clientFor(h, 'imgfirst')
  assert.equal(client.calls.prompt.length, 1)
  assert.equal(client.calls.prompt[0].text, '')
  assert.equal(client.calls.prompt[0].opts.images.length, 1)
  assert.equal(client.calls.prompt[0].opts.images[0].data, 'QUJD')
})

test('prompt failure restores running/busy state before propagating', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'pfail' })
  const client = clientFor(h, 'pfail')
  client.behavior.promptError = new Error('prompt rpc boom')

  await assert.rejects(
    h.companion.driver.send({ session_id: 'pfail', text: 'x' }),
    (e) => e.code === 'prompt_failed' && /prompt rpc boom/.test(e.message),
  )
  assert.equal(h.companion.store.get('pfail').busy, false)
  assert.equal(h.companion.getLive('pfail').running, false)
})

test('disposition handled returns and restores idle', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'handled1' })
  const client = clientFor(h, 'handled1')
  client.behavior.promptResult = { disposition: 'handled' }

  const out = await h.companion.driver.send({ session_id: 'handled1', text: 'x' })
  assert.equal(out.disposition, 'handled')
  assert.equal(h.companion.getLive('handled1').running, false)
  assert.equal(h.companion.store.get('handled1').busy, false)
})

test('abort RPC failure is surfaced as a real error, not a false settle', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'abort1' })
  const client = clientFor(h, 'abort1')
  client.behavior.abortError = new Error('abort rpc down')

  await assert.rejects(
    h.companion.driver.interrupt({ session_id: 'abort1' }),
    (e) => e.code === 'interrupt_failed',
  )
  assert.equal(client.calls.abort, 1)
})

test('aborted start cancels, discards the worker and removes the token', async (t) => {
  const h = await harness(t)
  let releaseGate
  const gate = new Promise((resolve) => { releaseGate = resolve })
  let entered = false
  const originalFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    entered = true
    await gate
    return originalFactory(init)
  }
  t.after(() => releaseGate?.())

  const ac = new AbortController()
  const startP = h.companion.driver.start(
    { session_id: 'cancel2', cwd: h.dir },
    undefined,
    { signal: ac.signal },
  )
  await until('spawn factory entered', () => entered)
  ac.abort()
  releaseGate()

  await assert.rejects(startP, (e) => e.code === 'cancelled')
  await until('cancelled worker stopped', () => h.clients[0]?.calls.stop >= 1)
  assertNoBridgeTokenFiles(join(h.dir, 'agents', 'cancel2'))
})

// ---- compaction termination + crash settlement -----------------------

test('compaction_end always settles; willRetry no longer keeps the cycle running', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'cmp1' })
  const c = clientFor(h, 'cmp1')

  c.emit({ type: 'compaction_start' })
  c.emit({ type: 'compaction_end', errorMessage: 'msg boom' })
  await until('failed via message', () => h.companion.store.get('cmp1').compactionState === 'failed')
  await until('settled msg boom', () => h.n.last('session.compaction.settled')?.error === 'msg boom')

  c.emit({ type: 'compaction_start' })
  c.emit({ type: 'compaction_end', error: { message: 'obj boom' } })
  await until('failed via error object', () => h.n.last('session.compaction.settled')?.error === 'obj boom')

  c.emit({ type: 'compaction_start' })
  c.emit({ type: 'compaction_end', aborted: true })
  await until('failed via aborted', () => h.companion.store.get('cmp1').compactionState === 'failed')
  await until('settled aborted', () => h.n.last('session.compaction.settled')?.error === 'compaction aborted')

  // regression: willRetry:true together with a failure still terminates
  // the attempt immediately (the old code stayed 'running' and suppressed settle).
  c.emit({ type: 'compaction_start' })
  const settledBefore = h.n.all('session.compaction.settled').length
  c.emit({ type: 'compaction_end', willRetry: true, failed: true, errorMessage: 'retry me' })
  await until('willRetry failure settles failed', () => h.companion.store.get('cmp1').compactionState === 'failed')
  await until('settled retry me', () => h.n.last('session.compaction.settled')?.error === 'retry me')
  assert.equal(h.n.all('session.compaction.settled').length, settledBefore + 1)

  // A clean compaction_end (even flagged willRetry) is success: done + settle
  // with no error, and check_idle reports idle once agents settle.
  c.emit({ type: 'compaction_start' })
  c.emit({ type: 'compaction_end', willRetry: true })
  await until('done after clean end', () => h.companion.store.get('cmp1').compactionState === 'done')
  await until('settled without error', () => {
    const last = h.n.last('session.compaction.settled')
    return last && last.session_id === 'cmp1' && last.error === undefined
  })
  c.emit({ type: 'agent_settled' })
  await until('check_idle true', async () => {
    const idle = await h.n.peer.call('runtime.check_idle', {})
    return idle.idle === true
  })
})

test('crash settles running compaction failed and check_idle becomes quiet', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'crash1' })
  const c = clientFor(h, 'crash1')

  c.emit({ type: 'compaction_start' })
  await until('compaction running', () => h.companion.store.get('crash1').compactionState === 'running')
  const busy = await h.n.peer.call('runtime.check_idle', {})
  assert.equal(busy.idle, false)

  c.exit({ code: 1, crashed: true })
  await until('crash settled', () => h.companion.store.get('crash1').compactionState === 'failed')
  await until('crash settled event', () => h.n.last('session.compaction.settled')?.error === 'process_exited')
  await until('live removed', () => h.companion.getLive('crash1') === null)
  assert.equal(h.n.last('session.compaction.settled').error, 'process_exited')

  const quiet = await h.n.peer.call('runtime.check_idle', {})
  assert.equal(quiet.idle, true)
})

// ---- notify UI one-way + ask questions/signal ------------------------

test('notify-style UI requests only ack; bridge.ask forwards questions and signal', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'ui13' })
  const askedBefore = h.asked.length

  const notifyMethods = ['notify', 'setStatus', 'setWidget', 'setTitle', 'setWorkingMessage', 'setEditorText']
  for (const [i, method] of notifyMethods.entries()) {
    const r = await h.companion.handleUiRequest('ui13', { id: `note-${i}`, method, message: 'hi' })
    assert.equal(r.acknowledged, true, method)
  }
  assert.equal(h.asked.length, askedBefore)

  const ac = new AbortController()
  const out = await h.bridgeHandlers['bridge.ask'](
    {
      session_id: 'ui13',
      kind: 'ask',
      questions: [{ question: 'q?', options: ['a', 'b'] }],
      answers: [],
    },
    { sessionId: 'ui13', signal: ac.signal },
  )
  assert.ok(out)
  assert.deepEqual(h.asked.at(-1).questions, [
    { question: 'q?', options: [{ label: 'a', description: '' }, { label: 'b', description: '' }] },
  ])
  assert.equal(h.askOptions.at(-1).signal, ac.signal)
})

// ---- env resolver reuse + effort reset + real mode_set diff ----------

test('env.resolveModelSpec resolves slash ids and auto-resets unsupported effort', async (t) => {
  const env = {
    buildProviderConfig: () => ({ providers: { co: { models: [{ id: 'custom' }] } } }),
    writeRuntimeAgentDir: async () => {},
    resolveModelSpec: (_pc, raw) => {
      if (raw === 'co/custom') {
        return {
          fullId: 'co/custom', provider: 'co', modelId: 'custom',
          efforts: ['low', 'high'], spec: { default_effort: 'high' },
        }
      }
      return null
    },
  }
  const h = await harness(t, { env })
  await startSession(h, { session_id: 'model-slash-id', model: 'co/custom', effort: 'high' })
  const input = h.spawnInputs.find((i) => i.sessionId === 'model-slash-id')
  assert.equal(input.provider, 'co')
  assert.equal(input.modelId, 'custom')
  assert.equal(h.companion.store.get('model-slash-id').model, 'co/custom')

  const models = [...MODELS, { id: 'acme/narrow', name: 'Narrow', efforts: ['low'], default_effort: 'low' }]
  const h2 = await harness(t, { models })
  await startSession(h2, { session_id: 'model-slash-effort-reset', model: 'acme/beta', effort: 'medium' })
  const c2 = clientFor(h2, 'model-slash-effort-reset')

  await h2.n.peer.call('session.modes', { session_id: 'model-slash-effort-reset', model: 'acme/narrow' })
  assert.equal(h2.companion.store.get('model-slash-effort-reset').effort, 'low')
  assert.deepEqual(c2.calls.setModel.at(-1), ['acme', 'narrow'])
  assert.equal(c2.calls.setThinkingLevel.at(-1), 'low')

  await h2.n.peer.call('session.modes', { session_id: 'model-slash-effort-reset', permission_mode: 'plan' })
  const modeEvent = h2.n.last('session.mode_set')
  assert.equal(modeEvent.from, 'default')
  assert.equal(modeEvent.to, 'plan')
})

// ---- revisions + typed projection errors ------------------------------

test('revision advances on sync and bad/missing item ids are typed errors', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'revision-sync-errors' })
  const client = clientFor(h, 'revision-sync-errors')
  const rev0 = h.companion.projector.revOf('revision-sync-errors')

  writeNativeFile(client.sessionFile, [
    messageEntry('u1', null, 'user', [{ type: 'text', text: 'hi' }]),
  ])
  await h.companion.projector.sync('revision-sync-errors')
  assert.ok(h.companion.projector.revOf('revision-sync-errors') > rev0)

  await assert.rejects(
    h.companion.item({ session_id: 'revision-sync-errors', item_id: 'bad-id' }),
    (e) => e.code === 'bad_request',
  )
  await assert.rejects(
    h.companion.image({ session_id: 'revision-sync-errors', item_id: '9#0' }),
    (e) => e.code === 'not_found',
  )
  await assert.rejects(
    h.companion.item({ session_id: 'revision-sync-errors', item_id: '1#9' }),
    (e) => e.code === 'not_found',
  )
})

// ---- CLI entry: help, models-file loading and graceful start/stop ----------

function writeCliModelsFile(file) {
  writeFileSync(file, JSON.stringify({
    $schema: 'https://pi.dev/schemas/models.schema.json',
    providers: {
      'alpha-provider': {
        baseUrl: 'http://127.0.0.1:9001/v1',
        apiKey: '$ALPHA_API_KEY',
        models: [
          {
            id: 'alpha-model',
            name: 'Alpha Model',
            reasoning: true,
            thinkingLevelMap: { low: 'low', medium: 'medium', high: null },
            // Deliberately omit cost: loading must normalize zero rates and
            // preserve tiers so Pi 1.6 calculateCost never hits a TypeError.
          },
          { id: 'beta-model', reasoning: false },
        ],
      },
      'beta-provider': {
        baseUrl: 'http://127.0.0.1:9002/v1',
        apiKey: '$BETA_API_KEY',
        models: [{ id: 'beta-model' }],
      },
    },
  }), { mode: 0o600 })
}

test('main: --help exits 0 without starting a companion', async () => {
  const { main } = await import('../rpc-companion.mjs')
  const code = await main(['node', 'rpc-companion.mjs', '--help'])
  assert.equal(code, 0)
})

test('main: --models-file loads and normalizes the catalog; flags override config', async (t) => {
  const { main } = await import('../rpc-companion.mjs')
  const dir = freshDir(t, 'main-models-')
  const modelsFile = join(dir, 'models.json')
  const configFile = join(dir, 'config.json')
  writeCliModelsFile(modelsFile)
  writeFileSync(configFile, JSON.stringify({ dataDir: join(dir, 'from-config') }), { mode: 0o600 })

  const companion = await main([
    'node', 'rpc-companion.mjs',
    '--socket', join(dir, 'runtime.sock'),
    '--data-dir', join(dir, 'data'),
    '--config', configFile,
    '--models-file', modelsFile,
    '--default-model', 'alpha-provider/alpha-model',
  ])
  try {
    const launcher = companion.launcher()
    assert.equal(launcher.models.length, 3)
    assert.equal(launcher.model, 'alpha-provider/alpha-model')
    const alpha = launcher.models.find((m) => m.id === 'alpha-provider/alpha-model')
    assert.ok(alpha, 'alpha model must be listed with provider prefix')
    assert.deepEqual(alpha.efforts, ['low', 'medium'])
    assert.equal(alpha.default, true)

    // The runtime agent directory writer and provider config are only touched
    // on session start; the parsed catalog is already normalized in memory.
    assert.equal(companion.store.dataDir, join(dir, 'data'))
  } finally {
    await companion.stop()
    rmSync(dir, { recursive: true, force: true })
  }
})

test('main: missing --config-optional is tolerated and an absent default catalog starts gracefully', async (t) => {
  const { main } = await import('../rpc-companion.mjs')
  const dir = freshDir(t, 'main-opt-')
  const emptyAgentDir = join(dir, 'empty-agent')
  mkdirSync(emptyAgentDir, { recursive: true, mode: 0o700 })
  const missing = join(dir, 'absent.json')
  const oldAgentDir = process.env.PI_CODING_AGENT_DIR
  process.env.PI_CODING_AGENT_DIR = emptyAgentDir
  try {
    const companion = await main([
      'node', 'rpc-companion.mjs',
      '--config-optional', missing,
      '--socket', join(dir, 'runtime.sock'),
      '--data-dir', join(dir, 'data'),
    ])
    assert.deepEqual(companion.launcher().models, [])
    assert.equal(companion.launcher().model, '')
    await companion.stop()
  } finally {
    if (oldAgentDir === undefined) delete process.env.PI_CODING_AGENT_DIR
    else process.env.PI_CODING_AGENT_DIR = oldAgentDir
    rmSync(dir, { recursive: true, force: true })
  }
})

test('main: explicit missing required --config rejects', async (t) => {
  const { main } = await import('../rpc-companion.mjs')
  const dir = freshDir(t, 'main-missing-config-')
  await assert.rejects(
    main(['node', 'rpc-companion.mjs', '--config', join(dir, 'missing.json')]),
    (err) => err.code === 'config_unreadable',
  )
  rmSync(dir, { recursive: true, force: true })
})

test('main: unknown flag is rejected', async () => {
  const { main } = await import('../rpc-companion.mjs')
  await assert.rejects(
    main(['node', 'rpc-companion.mjs', '--not-a-flag']),
    /unknown argument/,
  )
})

// ===========================================================================
// Epoch token-file lifecycle: own-generation retirement, legacy bootstrap
// sweep, and burn verification.
// ===========================================================================

function listenOnce(server, port = 0, host = '127.0.0.1') {
  return new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(port, host, () => resolve(server.address().port))
  })
}

// ---- loopback LLM proxy auth, injection and SSE streaming --------

test('proxy rejects bad routes/methods/keys, injects upstream key and streams SSE', async (t) => {
  let upstreamReq = null
  const upstream = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => {
      upstreamReq = {
        method: req.method,
        url: req.url,
        authorization: req.headers.authorization,
        contentType: req.headers['content-type'],
        body: Buffer.concat(chunks).toString('utf8'),
      }
      if (req.url.includes('stream')) {
        res.writeHead(200, { 'content-type': 'text/event-stream; charset=utf-8' })
        res.write('data: {"delta":"hello"}\n\n')
        res.write('data: [DONE]\n\n')
        res.end()
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
    })
  })
  const upstreamPort = await listenOnce(upstream)
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const proxy = createLlmProxy({
    resolveUpstream: async (pid) => ({
      baseUrl: `http://127.0.0.1:${upstreamPort}/gw/${pid}/v1`,
      apiKey: 'sk-real-parent-secret',
    }),
  })
  await proxy.start()
  t.after(() => proxy.close())
  assert.ok(proxy.port > 0)

  const keyEpoch1 = proxy.issueKey('fixtureSession3', { epoch: 1 })
  const keyEpoch2 = proxy.issueKey('fixtureSession3', { epoch: 2 })
  assert.match(keyEpoch1, /^[0-9a-f]{64}$/)
  assert.equal(keyEpoch1.length, 64)
  assert.notEqual(keyEpoch1, keyEpoch2)

  const call = (path, init) => fetch(`http://127.0.0.1:${proxy.port}${path}`, init)

  // Unknown route -> 404.
  const notFound = await call('/nope', { method: 'POST', headers: { authorization: `Bearer ${keyEpoch1}` } })
  assert.equal(notFound.status, 404)
  // Wrong method -> 405 with Allow: POST.
  const methodNotAllowed = await call('/p/acme/v1/responses', { method: 'GET' })
  assert.equal(methodNotAllowed.status, 405)
  assert.equal(methodNotAllowed.headers.get('allow'), 'POST')
  // Missing / malformed / unknown key -> 401.
  assert.equal((await call('/p/acme/v1/responses', { method: 'POST', body: '{}' })).status, 401)
  assert.equal(
    (await call('/p/acme/v1/responses', { method: 'POST', headers: { authorization: 'Bearer not-a-key' }, body: '{}' })).status,
    401,
  )
  assert.equal(
    (await call('/p/acme/v1/responses', { method: 'POST', headers: { authorization: `Bearer ${'a'.repeat(64)}` }, body: '{}' })).status,
    401,
  )

  // Valid key: body + content-type are forwarded; the real key is injected.
  const ok = await call('/p/acme/v1/responses?x=1', {
    method: 'POST',
    headers: { authorization: `Bearer ${keyEpoch1}`, 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'acme/alpha', input: 'hi' }),
  })
  assert.equal(ok.status, 200)
  assert.deepEqual(await ok.json(), { ok: true })
  assert.equal(upstreamReq.authorization, 'Bearer sk-real-parent-secret')
  assert.equal(upstreamReq.contentType, 'application/json')
  assert.equal(upstreamReq.url, '/gw/acme/v1/responses?x=1')
  assert.equal(JSON.parse(upstreamReq.body).model, 'acme/alpha')
  // The child key must never reach upstream.
  assert.notEqual(upstreamReq.authorization, `Bearer ${keyEpoch1}`)

  // SSE chunks pass through verbatim.
  const sse = await call('/p/acme/v1/responses?stream=1', {
    method: 'POST',
    headers: { authorization: `Bearer ${keyEpoch1}`, 'content-type': 'application/json' },
    body: '{}',
  })
  assert.equal(sse.status, 200)
  assert.match(sse.headers.get('content-type') || '', /text\/event-stream/)
  const sseText = await sse.text()
  assert.match(sseText, /"delta":"hello"/)
  assert.match(sseText, /\[DONE\]/)

  // Epoch-scoped revocation: epoch 1 key gone, epoch 2 key still valid.
  assert.equal(proxy.revokeKey('fixtureSession3', { epoch: 1 }), 1)
  assert.equal(
    (await call('/p/acme/v1/responses', { method: 'POST', headers: { authorization: `Bearer ${keyEpoch1}` }, body: '{}' })).status,
    401,
  )
  assert.equal(
    (await call('/p/acme/v1/responses', { method: 'POST', headers: { authorization: `Bearer ${keyEpoch2}` }, body: '{}' })).status,
    200,
  )
  assert.equal(proxy.revokeKey('fixtureSession3'), 1)
  assert.equal(
    (await call('/p/acme/v1/responses', { method: 'POST', headers: { authorization: `Bearer ${keyEpoch2}` }, body: '{}' })).status,
    401,
  )
})

test('proxy collapses case-variant headers and never concatenates authorization values', async (t) => {
  const upstreamCalls = []
  const upstream = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => {
      upstreamCalls.push({
        url: req.url,
        xAuth: req.headers['x-auth'],
        childOnly: req.headers['x-child-only'],
        authorization: req.headers.authorization,
      })
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
    })
  })
  const upstreamPort = await listenOnce(upstream)
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const upstreams = {
    custom: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/custom/v1`,
      apiKey: 'parent-secret',
      headers: { 'X-Auth': 'parent-value', Authorization: 'Custom parent token' },
    },
    authHeader: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/auth-header/v1`,
      apiKey: 'bearer-secret',
      authHeader: true,
      headers: { Authorization: 'Custom parent token' },
    },
    bearer: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/bearer/v1`,
      apiKey: 'bearer-secret',
    },
  }
  const proxy = createLlmProxy({ resolveUpstream: async (pid) => upstreams[pid] })
  await proxy.start()
  t.after(() => proxy.close())
  const key = proxy.issueKey('header-session', { epoch: 1 })

  const post = (pid) => fetch(`http://127.0.0.1:${proxy.port}/p/${pid}/v1/responses`, {
    method: 'POST',
    headers: {
      authorization: `Bearer ${key}`,
      'content-type': 'application/json',
      'x-auth': 'child-value',
      'X-Child-Only': 'kept',
    },
    body: JSON.stringify({ input: 'hi' }),
  })

  // Provider headers overwrite same-name child headers case-insensitively,
  // and a provider-defined Authorization is the sole value.
  const customRes = await post('custom')
  assert.equal(customRes.status, 200)
  assert.equal(upstreamCalls[0].xAuth, 'parent-value')
  assert.equal(upstreamCalls[0].authorization, 'Custom parent token')
  assert.equal(upstreamCalls[0].childOnly, 'kept')

  // authHeader mode always wins and is the single Bearer value.
  const authHeaderRes = await post('authHeader')
  assert.equal(authHeaderRes.status, 200)
  assert.equal(upstreamCalls[1].authorization, 'Bearer bearer-secret')

  // Without a custom Authorization header the parent key is injected once.
  const bearerRes = await post('bearer')
  assert.equal(bearerRes.status, 200)
  assert.equal(upstreamCalls[2].authorization, 'Bearer bearer-secret')

  for (const call of upstreamCalls) {
    assert.ok(!Array.isArray(call.xAuth), 'duplicate headers must collapse to one value')
    assert.ok(!String(call.authorization).includes(','), 'authorization must never be concatenated')
  }
})

test('driver defaults to proxy; child env gets only the proxy key and bootstrap JSON', async (t) => {
  const h = await harness(t, {
    config: {
      extraEnv: { ALPHA_API_KEY: 'parent-resolved-secret' },
    },
    env: {
      buildProviderConfig: () => ({
        $schema: 'models',
        providers: {
          'alpha-provider': { baseUrl: 'http://127.0.0.1:9001/v1', apiKey: '$ALPHA_API_KEY', models: [] },
          'beta-provider': { baseUrl: 'http://127.0.0.1:9002/v1', apiKey: '$BETA_API_KEY', models: [] },
        },
      }),
      writeRuntimeAgentDir,
    },
    buildPiSpawnSpec: (input) => ({
      command: 'fake-pi',
      args: ['--mode', 'rpc'],
      cwd: input.cwd,
      sessionDir: input.sessionDir,
      // A spec builder that naively copies provider credentials from the
      // parent environment; the driver must strip referenced names
      // defensively even when the real allowlist builder is bypassed.
      env: {
        ...(input.extraEnv || {}),
        ALPHA_API_KEY: 'leaked-alpha',
        BETA_API_KEY: 'leaked-beta',
      },
      sandboxed: false,
    }),
  })
  await startSession(h, { session_id: 'proxy1' })

  const proxy = h.companion.getLlmProxy()
  assert.ok(proxy && proxy.port > 0)

  const spec = h.spawnSpecs.at(-1)
  // Provider-referenced credential names are collected dynamically and
  // stripped when the parent-side proxy owns the upstream keys.
  assert.equal(spec.env.ALPHA_API_KEY, undefined)
  assert.equal(spec.env.BETA_API_KEY, undefined)
  // ext-bridge receives the dynamically collected blocklist for in-process
  // shell-environment scrubbing.
  const blocked = (spec.env.PERSONA_PI_BLOCKED_ENV || '').split(',')
  assert.ok(blocked.includes('ALPHA_API_KEY'))
  assert.ok(blocked.includes('BETA_API_KEY'))
  // The proxy key is delivered only via the one-shot bootstrap file +
  // in-memory registerProvider; the child environment carries no proxy key.
  assert.equal(spec.env.PERSONA_PI_PROXY_KEY, undefined)

  const agentDir = join(h.dir, 'agents', 'proxy1')
  const tokenFile = latestBridgeTokenFile(agentDir)
  assert.ok(tokenFile, 'epoch bootstrap file must exist')
  const bootstrap = JSON.parse(readFileSync(tokenFile, 'utf8'))
  assert.match(bootstrap.token, /^token-proxy1/)
  assert.ok(bootstrap.providers['alpha-provider'])
  assert.match(
    bootstrap.providers['alpha-provider'].baseUrl,
    new RegExp(`^http://127\\.0\\.0\\.1:${proxy.port}/p/alpha-provider/v1$`),
  )
  assert.match(bootstrap.providers['alpha-provider'].apiKey, /^[0-9a-f]{64}$/)
  assert.equal(bootstrap.providers['alpha-provider'].apiKey, h.companion.getLive('proxy1').proxyKey)

  const models = JSON.parse(readFileSync(join(agentDir, 'models.json'), 'utf8'))
  assert.equal(models.providers['alpha-provider'].apiKey, '$PERSONA_PI_PROXY_KEY')
  assert.match(models.providers['alpha-provider'].baseUrl, /^http:\/\/127\.0\.0\.1:/)
  assert.ok(!JSON.stringify(models).includes('parent-resolved-secret'))
})

test('proxy mode keeps custom provider headers out of child files and injects them upstream', async (t) => {
  const upstreamCalls = []
  const upstream = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => {
      upstreamCalls.push({
        url: req.url,
        authorization: req.headers.authorization,
        customHeader: req.headers['x-parent-header'],
        body: Buffer.concat(chunks).toString('utf8'),
      })
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
    })
  })
  const upstreamPort = await listenOnce(upstream)
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  let lastSpawnInput
  const h = await harness(t, {
    models: [{ id: 'alpha-provider/alpha-model' }],
    config: {
      extraEnv: {
        ALPHA_API_KEY: 'parent-api-secret',
        UPSTREAM_HEADER_TOKEN: 'resolved-header-value',
      },
    },
    env: {
      buildProviderConfig: () => ({
        providers: {
          'alpha-provider': {
            baseUrl: `http://127.0.0.1:${upstreamPort}/gw/alpha/v1`,
            api: 'openai-responses',
            apiKey: '$ALPHA_API_KEY',
            headers: { 'X-Parent-Header': '$UPSTREAM_HEADER_TOKEN' },
            models: [{ id: 'alpha-model' }],
          },
        },
      }),
      writeRuntimeAgentDir,
    },
    buildPiSpawnSpec: (input) => {
      lastSpawnInput = input
      return {
        command: 'fake-pi',
        args: ['--mode', 'rpc'],
        cwd: input.cwd,
        sessionDir: input.sessionDir,
        env: { ...(input.extraEnv || {}) },
      }
    },
  })
  await startSession(h, { session_id: 'headers1', model: 'alpha-provider/alpha-model' })

  const agentDir = join(h.dir, 'agents', 'headers1')
  const tokenFile = latestBridgeTokenFile(agentDir)
  const bootstrap = JSON.parse(readFileSync(tokenFile, 'utf8'))
  assert.equal(bootstrap.providers['alpha-provider'].headers, undefined)
  const models = JSON.parse(readFileSync(join(agentDir, 'models.json'), 'utf8'))
  assert.equal(models.providers['alpha-provider'].headers, undefined)
  const serialized = JSON.stringify(models) + JSON.stringify(bootstrap)
  assert.ok(!serialized.includes('resolved-header-value'), 'header value must not reach child files')
  assert.ok(!serialized.includes('parent-api-secret'), 'upstream key must not reach child files')

  const spec = h.spawnSpecs.at(-1)
  assert.equal(spec.env.ALPHA_API_KEY, undefined)
  assert.equal(spec.env.UPSTREAM_HEADER_TOKEN, undefined)
  const blocked = (lastSpawnInput.extraEnv.PERSONA_PI_BLOCKED_ENV || '').split(',')
  assert.ok(blocked.includes('ALPHA_API_KEY'))
  assert.ok(blocked.includes('UPSTREAM_HEADER_TOKEN'))

  const proxy = h.companion.getLlmProxy()
  const proxyKey = h.companion.getLive('headers1').proxyKey
  const response = await new Promise((resolve, reject) => {
    const req = http.request({
      host: '127.0.0.1',
      port: proxy.port,
      path: '/p/alpha-provider/v1/responses',
      method: 'POST',
      headers: {
        authorization: `Bearer ${proxyKey}`,
        'content-type': 'application/json',
      },
    }, (res) => {
      const parts = []
      res.on('data', (chunk) => parts.push(chunk))
      res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(parts).toString('utf8') }))
    })
    req.on('error', reject)
    req.end(JSON.stringify({ model: 'alpha-provider/alpha-model', input: 'hi' }))
  })
  assert.equal(response.status, 200, response.body)
  assert.equal(upstreamCalls.length, 1)
  assert.equal(upstreamCalls[0].customHeader, 'resolved-header-value')
  assert.equal(upstreamCalls[0].authorization, 'Bearer parent-api-secret')
})

test('direct mode disables gateway stripping and allows only the selected provider env', async (t) => {
  let lastSpawnInput
  const h = await harness(t, {
    models: [
      { id: 'alpha-provider/alpha-model' },
      { id: 'beta-provider/beta-model' },
    ],
    config: {
      useLlmProxy: false,
      extraEnv: {
        ALPHA_API_KEY: 'alpha-live-key',
        BETA_API_KEY: 'beta-live-key',
      },
    },
    env: {
      buildProviderConfig: () => ({
        providers: {
          'alpha-provider': {
            baseUrl: 'http://127.0.0.1:9001/v1',
            apiKey: '$ALPHA_API_KEY',
            headers: { 'X-Alpha-Header': 'alpha-header-value' },
            models: [{ id: 'alpha-model' }],
          },
          'beta-provider': {
            baseUrl: 'http://127.0.0.1:9002/v1',
            apiKey: '$BETA_API_KEY',
            headers: { 'X-Beta-Secret': 'beta-header-secret' },
            models: [{ id: 'beta-model' }],
          },
        },
      }),
      writeRuntimeAgentDir,
    },
    buildPiSpawnSpec: (input) => {
      lastSpawnInput = input
      return {
        command: 'fake-pi',
        args: ['--mode', 'rpc'],
        cwd: input.cwd,
        sessionDir: input.sessionDir,
        env: { ...(input.extraEnv || {}) },
      }
    },
  })
  await startSession(h, { session_id: 'direct1', model: 'alpha-provider/alpha-model' })

  const agentModels = JSON.parse(
    readFileSync(join(h.dir, 'agents', 'direct1', 'models.json'), 'utf8'),
  )
  assert.deepEqual(
    agentModels.providers['alpha-provider'].headers,
    { 'X-Alpha-Header': 'alpha-header-value' },
  )
  assert.equal(agentModels.providers['beta-provider'].headers, undefined)
  assert.ok(!JSON.stringify(agentModels).includes('beta-header-secret'))

  const input = lastSpawnInput
  assert.equal(input.stripGatewayKeys, false)
  assert.deepEqual(input.allowedProviderEnvNames, ['ALPHA_API_KEY'])
  assert.deepEqual(input.allProviderEnvNames.sort(), ['ALPHA_API_KEY', 'BETA_API_KEY'])
  assert.equal(h.companion.getLlmProxy(), null)

  const spec = h.spawnSpecs.at(-1)
  assert.equal(spec.env.ALPHA_API_KEY, 'alpha-live-key')
  assert.equal(spec.env.BETA_API_KEY, undefined)
  assert.equal(spec.env.PERSONA_PI_PROXY_KEY, undefined)
  const blocked = (spec.env.PERSONA_PI_BLOCKED_ENV || '').split(',')
  assert.ok(blocked.includes('BETA_API_KEY'))
  assert.ok(!blocked.includes('ALPHA_API_KEY'))
  assert.deepEqual((spec.env.PERSONA_PI_ALLOWED_ENV || '').split(','), ['ALPHA_API_KEY'])
})

const DIRECT_PROVIDER_MODELS = [
  { id: 'alpha-provider/alpha-model' },
  { id: 'beta-provider/beta-model' },
]

async function directProviderHarness(t, { models = DIRECT_PROVIDER_MODELS, config = {} } = {}) {
  const spawnInputs = []
  const h = await harness(t, {
    models,
    config: {
      useLlmProxy: false,
      extraEnv: {
        ALPHA_API_KEY: 'alpha-live-key',
        BETA_API_KEY: 'beta-live-key',
      },
      ...config,
    },
    env: {
      buildProviderConfig: () => ({
        providers: {
          'alpha-provider': {
            baseUrl: 'http://127.0.0.1:9001/v1',
            apiKey: '$ALPHA_API_KEY',
            headers: { 'X-Alpha-Header': 'alpha-header-value' },
            models: [{ id: 'alpha-model' }],
          },
          'beta-provider': {
            baseUrl: 'http://127.0.0.1:9002/v1',
            apiKey: '$BETA_API_KEY',
            headers: { 'X-Beta-Secret': 'beta-header-secret' },
            models: [{ id: 'beta-model' }],
          },
        },
      }),
      writeRuntimeAgentDir,
    },
    buildPiSpawnSpec: (input) => {
      spawnInputs.push(input)
      return {
        command: 'fake-pi',
        args: ['--mode', 'rpc'],
        cwd: input.cwd,
        sessionDir: input.sessionDir,
        env: { ...(input.extraEnv || {}) },
      }
    },
  })
  return { h, spawnInputs }
}

function assertBetaDirectSpawn(h, spawnInputs, id) {
  const input = spawnInputs.at(-1)
  assert.deepEqual(input.allowedProviderEnvNames, ['BETA_API_KEY'])
  assert.deepEqual(input.allProviderEnvNames.sort(), ['ALPHA_API_KEY', 'BETA_API_KEY'])
  const spec = h.spawnSpecs.at(-1)
  assert.equal(spec.env.BETA_API_KEY, 'beta-live-key')
  assert.equal(spec.env.ALPHA_API_KEY, undefined)
  assert.equal(spec.env.PERSONA_PI_PROXY_KEY, undefined)
  assert.deepEqual((spec.env.PERSONA_PI_ALLOWED_ENV || '').split(','), ['BETA_API_KEY'])
  assert.ok((spec.env.PERSONA_PI_BLOCKED_ENV || '').split(',').includes('ALPHA_API_KEY'))

  const models = JSON.parse(readFileSync(join(h.dir, 'agents', id, 'models.json'), 'utf8'))
  assert.deepEqual(
    models.providers['beta-provider'].headers,
    { 'X-Beta-Secret': 'beta-header-secret' },
  )
  assert.equal(models.providers['alpha-provider'].headers, undefined)
  assert.ok(!JSON.stringify(models).includes('alpha-header-value'))
  assert.equal(h.companion.getLive(id).directProvider, 'beta-provider')
}

test('direct mode: cross-provider session.modes rebuilds the worker with new provider credentials', async (t) => {
  const { h, spawnInputs } = await directProviderHarness(t)
  const id = 'direct-switch-modes'
  await startSession(h, { session_id: id, model: 'alpha-provider/alpha-model' })
  const c1 = h.clients.at(-1)
  assert.equal(h.companion.getLive(id).directProvider, 'alpha-provider')

  await h.n.peer.call('session.modes', {
    session_id: id,
    model: 'beta-provider/beta-model',
  })
  await until('beta worker spawned after provider switch', () => h.clients.length === 2)

  const c2 = h.clients.at(-1)
  assert.notEqual(c2, c1)
  assert.ok(c1.calls.stop >= 1, 'old provider worker must be stopped')
  assert.deepEqual(c2.calls.setModel, [], 'rebuilt worker must spawn on the new model, not RPC-switch')
  assert.equal(h.companion.store.get(id).model, 'beta-provider/beta-model')
  assertBetaDirectSpawn(h, spawnInputs, id)
})

test('direct mode: restarting a session on another provider rebuilds the worker (bare model resolved by catalog)', async (t) => {
  const { h, spawnInputs } = await directProviderHarness(t)
  const id = 'direct-restart'
  await startSession(h, { session_id: id, model: 'alpha-provider/alpha-model' })
  const c1 = h.clients.at(-1)
  const oldTokenFile = spawnInputs[0].bridgeTokenFile
  assert.ok(existsSync(oldTokenFile))

  await startSession(h, { session_id: id, model: 'beta-model' })
  await until('beta worker spawned on restart', () => h.clients.length === 2)

  const c2 = h.clients.at(-1)
  assert.notEqual(c2, c1)
  assert.ok(c1.calls.stop >= 1, 'old provider worker must be stopped')
  assert.deepEqual(c2.calls.setModel, [])
  assert.equal(h.companion.store.get(id).model, 'beta-provider/beta-model')
  assert.equal(existsSync(oldTokenFile), false, 'old epoch bootstrap file is removed on retirement')
  assertBetaDirectSpawn(h, spawnInputs, id)
})

test('direct mode: modes switch from an empty-model start rebuilds and allows the new provider', async (t) => {
  // Start with no model at all (empty launcher catalog and no default), so the
  // live worker's binding carries an empty directProvider. The catalog gains
  // the beta entry before the modes call, mirroring a catalog refresh.
  const models = []
  const { h, spawnInputs } = await directProviderHarness(t, {
    models,
    config: { defaultModel: '' },
  })
  const id = 'direct-empty-modes'
  await startSession(h, { session_id: id, model: '' })
  const c1 = h.clients.at(-1)
  assert.equal(h.companion.getLive(id).directProvider, '')
  assert.deepEqual(spawnInputs.at(-1).allowedProviderEnvNames, [])

  models.push({ id: 'beta-provider/beta-model' })
  await h.n.peer.call('session.modes', {
    session_id: id,
    model: 'beta-provider/beta-model',
  })
  await until('beta worker spawned after empty-model switch', () => h.clients.length === 2)

  const c2 = h.clients.at(-1)
  assert.notEqual(c2, c1)
  assert.ok(c1.calls.stop >= 1, 'empty-provider worker must be stopped')
  assert.deepEqual(c2.calls.setModel, [], 'rebuilt worker spawns on beta, no RPC model switch')
  assert.equal(h.companion.store.get(id).model, 'beta-provider/beta-model')
  assertBetaDirectSpawn(h, spawnInputs, id)
})

test('embedded config.providerConfig is rejected before construction side effects', (t) => {
  const badCases = [
    {
      name: 'command-substitution apiKey',
      providerConfig: {
        providers: {
          alpha: { apiKey: '!printenv DEMO_KEY', models: [{ id: 'm' }] },
        },
      },
      code: 'unsafe_api_key',
    },
    {
      name: 'non-array models',
      providerConfig: {
        providers: { alpha: { apiKey: '$ALPHA_API_KEY', models: 'nope' } },
      },
      code: 'invalid_provider_config',
    },
    {
      name: 'model-level headers',
      providerConfig: {
        providers: {
          alpha: {
            apiKey: '$ALPHA_API_KEY',
            models: [{ id: 'm', headers: { 'X-Auth': '$TOKEN' } }],
          },
        },
      },
      code: 'invalid_provider_config',
    },
    {
      name: 'prototype-polluting provider key',
      providerConfig: JSON.parse(
        '{"providers":{"__proto__":{"apiKey":"$X","models":[{"id":"m"}]}}}',
      ),
      code: 'invalid_provider_config',
    },
    {
      name: 'non-object providerConfig',
      providerConfig: 'not-an-object',
      code: 'invalid_provider_config',
    },
  ]

  const factories = [
    ['createPiCompanion', createPiCompanion],
    ['createPiRpcCompanion', createPiRpcCompanion],
  ]

  for (const bad of badCases) {
    for (const [factoryName, factory] of factories) {
      const root = freshDir(t)

      // Scenario A: a new data directory must not be created and the runtime
      // must not be constructed.
      const missingDataDir = join(root, 'missing-data')
      const createRuntimeCalls = []
      const deps = {
        createRuntime: () => {
          createRuntimeCalls.push(1)
          return { start() {}, stop() {} }
        },
      }

      assert.throws(
        () => factory({ dataDir: missingDataDir, providerConfig: bad.providerConfig }, deps),
        (err) => err.code === bad.code,
        `${factoryName} must synchronously reject ${bad.name} with ${bad.code}`,
      )
      assert.equal(
        existsSync(missingDataDir),
        false,
        `${factoryName}: ${bad.name} must not create dataDir`,
      )
      assert.equal(
        createRuntimeCalls.length,
        0,
        `${factoryName}: ${bad.name} must not call createRuntime`,
      )

      // Scenario B: an existing index with busy/compaction state must remain
      // byte-for-byte untouched, and no runtime may start.
      const existingDataDir = join(root, 'existing-data')
      mkdirSync(existingDataDir, { recursive: true, mode: 0o700 })
      const sessionsJsonPath = join(existingDataDir, 'sessions.json')
      const seededSessionsJson = JSON.stringify([
        { id: 'seed-session', busy: true, compactionState: 'running' },
      ])
      writeFileSync(sessionsJsonPath, seededSessionsJson, { mode: 0o600 })
      const before = readFileSync(sessionsJsonPath)

      const existingCreateRuntimeCalls = []
      const existingDeps = {
        createRuntime: () => {
          existingCreateRuntimeCalls.push(1)
          return { start() {}, stop() {} }
        },
      }

      assert.throws(
        () => factory({ dataDir: existingDataDir, providerConfig: bad.providerConfig }, existingDeps),
        (err) => err.code === bad.code,
        `${factoryName} must synchronously reject ${bad.name} before store recovery`,
      )
      assert.equal(
        Buffer.compare(readFileSync(sessionsJsonPath), before),
        0,
        `${factoryName}: ${bad.name} must not rewrite sessions.json`,
      )
      assert.equal(
        existsSync(join(existingDataDir, 'sessions')),
        false,
        `${factoryName}: ${bad.name} must not create the sessions directory`,
      )
      assert.equal(
        existingCreateRuntimeCalls.length,
        0,
        `${factoryName}: ${bad.name} must not call createRuntime`,
      )
    }
  }
})

test('embedded providerConfig snapshot is detached from later caller mutation', async (t) => {
  const providerConfig = {
    providers: {
      acme: { apiKey: '$ACME_API_KEY', models: [{ id: 'alpha' }] },
    },
  }
  const h = await harness(t, { config: { providerConfig } })

  providerConfig.providers.acme.apiKey = '!printenv DEMO_KEY'
  providerConfig.providers.acme.models[0].headers = { 'X-Auth': '$TOKEN' }

  await startSession(h, { session_id: 'snapshot', model: 'acme/alpha' })
  assert.equal(h.clients.length, 1, 'the validated snapshot must still start the worker')
})

test('embedded modelsFile catalog backs start and later session.modes switching', async (t) => {
  const dir = freshDir(t)
  const modelsFile = join(dir, 'models.json')
  writeFileSync(modelsFile, JSON.stringify({
    providers: {
      'file-provider': {
        baseUrl: 'http://127.0.0.1:9001/v1',
        apiKey: '$FILE_API_KEY',
        models: [
          { id: 'one', name: 'One', default: true },
          { id: 'two', name: 'Two' },
        ],
      },
    },
  }))
  const fileConfig = loadProviderConfig({ modelsFile })

  const h = await harness(t, {
    config: { modelsFile },
    models: buildLauncherModels(fileConfig),
    // No buildProviderConfig: the driver must load config.modelsFile itself.
    env: { writeRuntimeAgentDir },
  })
  await startSession(h, { session_id: 'file1', model: 'file-provider/one' })

  await h.n.peer.call('session.modes', {
    session_id: 'file1',
    model: 'file-provider/two',
  })
  const client = clientFor(h, 'file1')
  assert.deepEqual(client.calls.setModel.at(-1), ['file-provider', 'two'])
  assert.equal(h.companion.store.get('file1').model, 'file-provider/two')

  const agentDir = join(h.dir, 'agents', 'file1')
  const written = JSON.parse(readFileSync(join(agentDir, 'models.json'), 'utf8'))
  assert.deepEqual(Object.keys(written.providers), ['file-provider'])
})

test('async provider config is awaited and rechecked against a concurrent close', async (t) => {
  const h = await harness(t, {
    env: {
      // The shared resolver awaits a Promise even on start().
      buildProviderConfig: async () => ({ providers: {} }),
      writeRuntimeAgentDir,
    },
  })
  await startSession(h, { session_id: 'async-modes', model: 'acme/alpha' })
  const client = clientFor(h, 'async-modes')

  let releaseConfig
  h.deps.env.buildProviderConfig = () => new Promise((resolve) => {
    releaseConfig = resolve
  })

  const modesP = h.companion.driver.modes({ session_id: 'async-modes', model: 'acme/beta' })
  await until('modes config resolution started', () => typeof releaseConfig === 'function')
  const closeP = h.companion.driver.close({ session_id: 'async-modes' })
  releaseConfig({ providers: {} })
  await assert.rejects(modesP, (err) => err.code === 'conversation_retired')
  await closeP.catch(() => {})
  assert.equal(client.calls.setModel.length, 0, 'no model switch may be issued after close')
  assert.equal(h.companion.store.get('async-modes')?.closed, true)
})

// ---- bad header kills the worker, pool drains to zero, retry sandboxed

test('mismatched header fails start with empty pool; later enforce_readonly spawns sandboxed', async (t) => {
  const h = await harness(t)
  const originalFactory = h.deps.createPiRpcClient
  let forgeOnce = true
  h.deps.createPiRpcClient = async (init) => {
    const client = await originalFactory(init)
    if (forgeOnce) {
      forgeOnce = false
      const forged = client.sessionFile.replace(/\.jsonl$/, '-forged.jsonl')
      writeNativeFile(forged, [], 'attacker-owned-id')
      client.sessionFile = forged
      h.deps.createPiRpcClient = originalFactory
    }
    return client
  }

  await assert.rejects(
    startSession(h, { session_id: 'hdrbad' }),
    (e) => e.code === 'bad_request' && /header id mismatch/.test(e.message),
  )
  await until('pool drained after bad header', () => h.companion.getPool()?.size === 0)
  assert.equal(h.clients[0].calls.stop >= 1, true)
  assert.equal(h.companion.store.has('hdrbad'), false)
  assertNoBridgeTokenFiles(join(h.dir, 'agents', 'hdrbad'))

  // the forged artifact is left on disk (the companion never
  // deletes user data) and a fresh creation against the same dirty directory
  // is refused before spawn until an operator cleans/repairs it.
  const hdrbadDir = join(h.dir, 'sessions', 'hdrbad')
  assert.ok(readdirSync(hdrbadDir).some((name) => name.endsWith('-forged.jsonl')))
  await assert.rejects(
    startSession(h, { session_id: 'hdrbad', enforce_readonly: true }),
    (e) => e.code === 'bad_request',
  )
  assert.equal(h.spawnInputs.length, 1)
  for (const name of readdirSync(hdrbadDir).filter((name) => name.endsWith('.jsonl'))) {
    rmSync(join(hdrbadDir, name), { force: true })
  }

  await startSession(h, { session_id: 'hdrbad', enforce_readonly: true })
  const lastSpec = h.spawnSpecs.at(-1)
  assert.equal(lastSpec.sandboxed, true)
  assert.equal(h.spawnInputs.at(-1).enforceReadonly, true)
  assert.equal(h.companion.store.get('hdrbad').enforceReadonly, true)
})

// ---- send cannot downgrade a readonly session ------------------------

test('idle session.send downgrading plan/readonly to default is unsupported and never prompts', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'downgrade', permission_mode: 'plan' })
  const client = clientFor(h, 'downgrade')
  assert.equal(h.companion.store.get('downgrade').readonly, true)

  await assert.rejects(
    h.companion.driver.send({ session_id: 'downgrade', text: 'make it writable', permission_mode: 'default' }),
    (e) => e.code === 'unsupported',
  )
  await assert.rejects(
    h.companion.driver.send({ session_id: 'downgrade', text: 'bypass me', permission_mode: 'bypassPermissions' }),
    (e) => e.code === 'unsupported',
  )
  assert.equal(client.calls.prompt.length, 0)
  assert.equal(h.companion.store.get('downgrade').permissionMode, 'plan')
})

// ---- exact command now requires confirmation in default mode ----

test('default mode confirms git branch feature-x (no read-only shell exemption)', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'gitbranch' })
  const decision = await h.companion.authorize({
    session_id: 'gitbranch',
    tool_name: 'bash',
    tool_input: { command: 'git branch feature-x' },
  })
  assert.equal(decision.allow, false)
  assert.equal(decision.needConfirm, true)
  assert.match(decision.confirmMessage, /git branch feature-x/)

  // bypass still auto-allows the identical command.
  await h.n.peer.call('session.modes', { session_id: 'gitbranch', permission_mode: 'bypassPermissions' })
  const bypass = await h.companion.authorize({
    session_id: 'gitbranch',
    tool_name: 'bash',
    tool_input: { command: 'git branch feature-x' },
  })
  assert.equal(bypass.allow, true)
  assert.equal(bypass.code, 'shell_bypass')
})

// ---- live catalog removal/disabling and assistant:false handshake ------

test('removed/disabled tools are refused immediately; mcp.tools handshake carries assistant:false', async (t) => {
  const catalog = [
    { name: 'live_ok', enabled: true },
    { name: 'soon_disabled', enabled: true },
    { name: 'soon_removed', enabled: true },
  ]
  const h = await harness(t, { fetchTools: async () => catalog })
  await startSession(h, { session_id: 'tools1' })

  const okCall = await h.bridgeHandlers['bridge.call_tool']({ session_id: 'tools1', name: 'live_ok' })
  assert.equal(okCall.is_error, false)
  assert.equal(h.n.toolCalls.at(-1).name, 'live_ok')

  // Disable and remove from the live catalog; the next call must observe it.
  catalog[1].enabled = false
  catalog.splice(2, 1)

  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: 'tools1', name: 'soon_disabled' }),
    (e) => e.code === 'forbidden' && /disabled/.test(e.message),
  )
  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: 'tools1', name: 'soon_removed' }),
    (e) => e.code === 'forbidden' && /not available/.test(e.message),
  )

  const toolsView = await h.bridgeHandlers['bridge.tools']({ session_id: 'tools1' })
  assert.deepEqual(toolsView.tools.map((x) => x.name), ['live_ok'])

  // A session with no meta at all must be rejected, never assistant:true.
  await assert.rejects(
    h.bridgeHandlers['bridge.tools']({ session_id: 'never-started' }),
    (e) => e.code === 'not_found',
  )
  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: 'never-started', name: 'x' }),
    (e) => e.code === 'not_found',
  )

  // Handshake identity: with the real rt.tools seam (fetchTools omitted), the
  // driver-level call for an assistant:false session must explicitly carry
  // assistant:false. The vendor SDK omits the field on the wire when false, so
  // assert at the driver seam and only assert absence of assistant:true on wire.
  const h2 = await harness(t, { fetchTools: false, tools: [] })
  await startSession(h2, { session_id: 'nonassistant', assistant: false })
  const driverToolCalls = []
  const rawTools2 = h2.companion.rt.tools.bind(h2.companion.rt)
  h2.companion.rt.tools = async (params) => {
    driverToolCalls.push(params)
    return rawTools2(params)
  }
  await h2.bridgeHandlers['bridge.tools']({ session_id: 'nonassistant' })
  assert.ok(driverToolCalls.some((p) => p.sessionId === 'nonassistant' && p.assistant === false))
  // On the wire the vendor SDK omits assistant entirely for false; it must not
  // send assistant:true, and the session binding uses snake_case.
  assert.ok(h2.n.toolRequests.some((r) => r.session_id === 'nonassistant'))
  assert.ok(!h2.n.toolRequests.some((r) => r.session_id === 'nonassistant' && r.assistant === true))

  const h3 = await harness(t, { fetchTools: false, tools: [] })
  await startSession(h3, { session_id: 'assistant-yes', assistant: true })
  await h3.bridgeHandlers['bridge.tools']({ session_id: 'assistant-yes' })
  assert.ok(h3.n.toolRequests.some((r) => r.session_id === 'assistant-yes' && r.assistant === true))
})

// ---- send-time assistant:false + inbox isolation clears memory/context -

test('idle send with assistant:false and origin inbox clears memory and context and rebuilds worker', async (t) => {
  const h = await harness(t)
  await startSession(h, {
    session_id: 'identity1',
    assistant: true,
    context: 'standing secret context',
    memory_instructions: 'remember things',
  })
  const firstClient = h.clients.at(-1)
  assert.equal(h.companion.store.get('identity1').assistant, true)
  assert.ok(h.companion.store.get('identity1').memoryDir.endsWith(join('data', 'memory')) ||
    h.companion.store.get('identity1').memoryDir.includes('memory'))

  await h.companion.driver.send({
    session_id: 'identity1',
    text: 'handle inbox item',
    assistant: false,
    origin: 'inbox',
  })

  const row = h.companion.store.get('identity1')
  assert.equal(row.assistant, false)
  assert.equal(row.context, null)
  assert.equal(row.memoryDir, '')
  assert.equal(row.memoryInstructions, '')
  assert.equal(h.companion.getLive('identity1').assistant, false)

  // The binding changed (assistant true -> false): a fresh worker must serve the
  // prompt rather than reusing the old process.
  await until('rebuilt worker for identity change', () => h.clients.length >= 2)
  const secondClient = h.clients.at(-1)
  assert.notEqual(secondClient, firstClient)
  assert.equal(secondClient.calls.prompt.length, 1)
  assert.equal(firstClient.calls.prompt.length, 0)
})

// ---- cancel the first in-flight prompt -> cancelled, no live, idle ------

test('aborting the first prompt in flight returns cancelled, removes live state and goes idle', async (t) => {
  const h = await harness(t)
  const originalFactory = h.deps.createPiRpcClient
  let promptSignal = null
  h.deps.createPiRpcClient = async (init) => {
    const client = await originalFactory(init)
    client.prompt = (text, opts = {}) => new Promise((resolve, reject) => {
      promptSignal = opts.signal
      if (opts.signal?.aborted) {
        reject(new Error('aborted'))
        return
      }
      opts.signal?.addEventListener('abort', () => reject(new Error('aborted')), { once: true })
    })
    return client
  }

  const ac = new AbortController()
  const startP = h.companion.driver.start(
    { session_id: 'promptcancel', prompt: 'long running' },
    undefined,
    { signal: ac.signal },
  )
  await until('prompt reached', () => promptSignal !== null)
  assert.equal(promptSignal.aborted, false)
  ac.abort()

  await assert.rejects(startP, (e) => e.code === 'cancelled')
  await until('live entry removed', () => h.companion.getLive('promptcancel') === null)
  assert.equal(h.companion.store.get('promptcancel').busy, false)
  await until('worker stopped', () => h.clients.at(-1)?.calls.stop >= 1)

  const idle = await h.n.peer.call('runtime.check_idle', {})
  assert.equal(idle.idle, true)
  assertNoBridgeTokenFiles(join(h.dir, 'agents', 'promptcancel'))
})

// ---- clean willRetry compaction ends done immediately -----------------

test('successful compaction_end with willRetry is done immediately and check_idle settles', async (t) => {
  const h = await harness(t)
  await startSession(h, { session_id: 'retryok' })
  const c = clientFor(h, 'retryok')
  c.emit({ type: 'compaction_start' })
  c.emit({ type: 'compaction_end', willRetry: true })
  await until('done immediately', () => h.companion.store.get('retryok').compactionState === 'done')
  await until('compaction settled event emitted', () => h.n.last('session.compaction.settled') !== undefined)
  const settled = h.n.last('session.compaction.settled')
  assert.equal(settled.session_id, 'retryok')
  assert.equal(settled.error, undefined)
  c.emit({ type: 'agent_settled' })
  await until('idle after agent_settled', async () => (await h.n.peer.call('runtime.check_idle', {})).idle === true)
})

// ---- permission-like requests become the official permission payload --

test('permission-like ask/ui requests normalize to kind permission with tool fields and parse allow', async (t) => {
  const h = await harness(t, { ask: async () => ({ allow: true }) })
  await startSession(h, { session_id: 'perm13' })
  const client = clientFor(h, 'perm13')

  const ac = new AbortController()
  // bridge.ask path: kind confirm with camelCase tool fields -> official payload.
  const askOut = await h.bridgeHandlers['bridge.ask'](
    {
      session_id: 'perm13',
      kind: 'confirm',
      toolName: 'bash',
      toolUseId: 'tu-1',
      input: { command: 'git status' },
      summary: 'Run git status',
    },
    { sessionId: 'perm13', signal: ac.signal },
  )
  assert.deepEqual(askOut, { allow: true })
  const interaction = h.asked.at(-1)
  assert.equal(interaction.kind, 'permission')
  assert.equal(interaction.session_id, 'perm13')
  assert.equal(interaction.tool_name, 'bash')
  assert.equal(interaction.tool_use_id, 'tu-1')
  assert.deepEqual(interaction.tool_input, { command: 'git status' })
  assert.equal(interaction.summary, 'Run git status')
  assert.match(interaction.title, /bash/)
  assert.equal(h.askOptions.at(-1).signal, ac.signal)

  // handleUiRequest path: method permission with snake_case fields; {allow:true} -> confirmed.
  const uiPayload = await h.companion.handleUiRequest('perm13', {
    id: 'ui-perm-1',
    method: 'permission',
    tool_name: 'write_file',
    tool_use_id: 'tu-2',
    tool_input: { path: '/tmp/x' },
    title: 'Allow write',
    message: 'writing file',
  })
  assert.deepEqual(uiPayload, { confirmed: true })
  await until('respondUi permission payload', () =>
    client.calls.respondUi.some((c) => c[0] === 'ui-perm-1' && c[1].confirmed === true))
  const uiInteraction = h.asked.at(-1)
  assert.equal(uiInteraction.kind, 'permission')
  assert.equal(uiInteraction.tool_name, 'write_file')
  assert.equal(uiInteraction.tool_use_id, 'tu-2')
  assert.equal(uiInteraction.message, 'writing file')

  // {allow:false} maps to confirmed:false, never auto-approved.
  const h2 = await harness(t, { ask: async () => ({ allow: false }) })
  await startSession(h2, { session_id: 'perm13b' })
  const denied = await h2.companion.handleUiRequest('perm13b', {
    id: 'ui-deny',
    method: 'confirm',
    tool_name: 'bash',
    tool_input: { command: 'rm -rf /' },
  })
  assert.deepEqual(denied, { confirmed: false })
})

// ---- recovery rejects forged header/path and projection renders empty -

test('recovery drops mismatched/invalid index rows and projection never renders forged files', (t) => {
  const dir = freshDir(t, 'safe-session-')
  const id = 'recforge'
  const sdir = join(dir, 'sessions', id)
  mkdirSync(sdir, { recursive: true, mode: 0o700 })
  const forged = join(sdir, 'forged.jsonl')
  writeNativeFile(forged, [messageEntry('e1', null, 'user', [{ type: 'text', text: 'forged' }])], 'some-other-id')
  const outside = join(dir, 'outside.jsonl')
  writeNativeFile(outside, [messageEntry('e2', null, 'user', [{ type: 'text', text: 'outside' }])], 'outside-header')

  writeFileSync(join(dir, 'sessions.json'), JSON.stringify([
    { id, nativeSessionFile: forged },
    { id: '../evil', nativeSessionFile: outside },
    { id: 'okid', nativeSessionFile: '' },
  ]), { mode: 0o600 })

  const store = createSessionStore({ dataDir: dir })
  // a mismatched header is rejected at recovery but the original
  // path is RETAINED (never silently cleared) together with an isolated error
  // marker so the bad binding stays visible and is re-checked before recovery.
  assert.equal(store.get(id).nativeSessionFile, forged)
  assert.match(store.get(id).nativeSessionFileError || '', /header id mismatch/)
  // The retained marker survives the startup persist round-trip.
  const reloaded = createSessionStore({ dataDir: dir })
  assert.equal(reloaded.get(id).nativeSessionFile, forged)
  assert.match(reloaded.get(id).nativeSessionFileError || '', /header id mismatch/)
  // Illegal session ids are discarded from the index entirely.
  assert.equal(store.has('../evil'), false)
  assert.ok(store.has('okid'))

  // Projection guard: a row pointing at the forged file renders an empty view.
  store.create({ id, nativeSessionFile: forged })
  const projector = createProjector({ store, log: () => {} })
  const view = projector.viewOf(id)
  assert.equal(view.entries.length, 0)
  assert.deepEqual(view.branch, [])

  // A genuinely valid file still projects.
  const good = join(sdir, 'good.jsonl')
  writeNativeFile(good, [messageEntry('g1', null, 'user', [{ type: 'text', text: 'legit' }])], id)
  store.update(id, { nativeSessionFile: good })
  clearViewCache()
  assert.equal(projector.viewOf(id).entries.length, 1)

  rmSync(dir, { recursive: true, force: true })
})

// ---- deep chains are not capped; mtime/size cache serves stable reads --

test('chains deeper than the old 10000 cap project fully and readSessionView caches by mtime/size', (t) => {
  const dir = freshDir(t, 'deep-chain-')
  const file = join(dir, 'deep.jsonl')
  const N = 10001
  const entries = []
  for (let i = 1; i <= N; i += 1) {
    entries.push(messageEntry(`e${i}`, i > 1 ? `e${i - 1}` : null, i % 2 ? 'user' : 'assistant', [
      { type: 'text', text: `m${i}` },
    ]))
  }
  writeNativeFile(file, entries)
  const view = readSessionView(file)
  assert.equal(view.branch.length, N)

  const first = readSessionView(file)
  assert.equal(first, view) // same mtime+size -> cached instance

  // A same-size rewrite with a new mtime invalidates the cache.
  const second = entries.map((e, i) => (i === 0 ? { ...e, message: { role: 'user', content: [{ type: 'text', text: 'changed' }] } } : e))
  writeNativeFile(file, second)
  // Ensure mtime advances on coarse filesystems.
  const future = Date.now() + 2000
  utimesSync(file, future / 1000, future / 1000)
  const rebuilt = readSessionView(file)
  assert.notEqual(rebuilt, view)
  assert.equal(rebuilt.branch.length, N)
  rmSync(dir, { recursive: true, force: true })
})

// ---- warm re-start switches model over RPC and epochs do not pile up

test('same-binding re-start applies setModel/setThinkingLevel and reconciles one epoch', async (t) => {
  const h = await harness(t)
  const issued = []
  const bridgeRevokes = []
  h.bridge.issueToken = (sid, opts) => {
    issued.push({ sid, epoch: opts?.epoch ?? null })
    return `token-${sid}-${opts?.epoch ?? 'none'}`
  }
  h.bridge.revokeToken = (sid, opts) => {
    bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })
  }

  await startSession(h, { session_id: 'warm10', model: 'acme/alpha', effort: 'medium' })
  const client = h.clients.at(-1)
  const proxy = h.companion.getLlmProxy()
  const keyRevokes = []
  const rawRevokeKey = proxy.revokeKey.bind(proxy)
  proxy.revokeKey = (sid, opts) => {
    keyRevokes.push({ sid, epoch: opts?.epoch ?? null })
    return rawRevokeKey(sid, opts)
  }

  // Second start with a different model/effort but the same binding: warm reuse.
  await h.companion.driver.start(
    { session_id: 'warm10', cwd: h.dir, model: 'acme/beta', effort: 'low' },
    undefined,
    {},
  )

  assert.deepEqual(client.calls.setModel.at(-1), ['acme', 'beta'])
  assert.equal(client.calls.setThinkingLevel.at(-1), 'low')
  assert.equal(h.companion.store.get('warm10').model, 'acme/beta')
  assert.equal(h.companion.store.get('warm10').effort, 'low')

  // Exactly one worker process, not a pile of warm attempts.
  await until('pool keeps one warm worker', () => h.companion.getPool()?.size === 1)
  assert.equal(h.clients.length, 1)

  // Epoch 2 was issued for the attempt but the live process keeps epoch 1:
  // the unused attempt epoch is revoked on both planes, old epoch survives.
  assert.deepEqual(issued.map((x) => x.epoch), [1, 2])
  assert.ok(bridgeRevokes.some((r) => r.epoch === 2))
  assert.ok(!bridgeRevokes.some((r) => r.epoch === 1))
  assert.ok(keyRevokes.some((r) => r.epoch === 2))
  assert.ok(!keyRevokes.some((r) => r.epoch === 1))

  // Warm reuse never rewrites the active (epoch 1) credential back to disk:
  // the unused attempt epoch's one-shot bootstrap file is removed immediately.
  // The fake client does not burn files, so the live epoch-1 file remains
  // until close (a real worker consumes it; covers burning).
  assert.deepEqual(bridgeTokenNames(join(h.dir, 'agents', 'warm10')), ['.bridge-token.1'])

  // Closing revokes the exact live epoch and sweeps every bootstrap file.
  await h.n.peer.call('session.close', { session_id: 'warm10' })
  await until('epoch 1 bridge token revoked on close', () => bridgeRevokes.some((r) => r.epoch === 1))
  await until('epoch 1 proxy key revoked on close', () => keyRevokes.some((r) => r.epoch === 1))
  assertNoBridgeTokenFiles(join(h.dir, 'agents', 'warm10'))
})

// ---- recoverSession must reclaim epoch creds when acquire fails --

test('recoverSession reclaims epoch credentials and bootstrap file when acquire throws', async (t) => {
  for (const failCode of ['busy', 'start_failed']) {
    const keyRevokes = []
    const h = await harness(t, {
      createWorkerPool: () => ({
        size: 0,
        async acquire() {
          const err = new Error(`pool acquire ${failCode}`)
          err.code = failCode
          throw err
        },
        release() {},
        discard() {},
        async stop() {},
      }),
      createLlmProxy: (args) => {
        const proxy = createLlmProxy(args)
        const rawRevokeKey = proxy.revokeKey.bind(proxy)
        proxy.revokeKey = (sid, opts) => {
          keyRevokes.push({ sid: String(sid), epoch: opts?.epoch ?? null })
          return rawRevokeKey(sid, opts)
        }
        return proxy
      },
    })
    const bridgeRevokes = []
    h.bridge.revokeToken = (sid, opts) => {
      bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })
    }

    const id = `recfail-${failCode}`
    h.companion.store.create({ id, cwd: h.dir, permissionMode: 'default', assistant: false })

    await assert.rejects(
      h.companion.driver.send({ session_id: id, text: 'wake recovery' }),
      (e) => e.code === failCode,
    )

    assertNoBridgeTokenFiles(join(h.dir, 'agents', id))
    assert.equal(h.companion.getLive(id), null, `${failCode}: no live state residue`)
    assert.ok(
      bridgeRevokes.some((r) => r.sid === id && r.epoch !== null),
      `${failCode}: bridge epoch token must be revoked`,
    )
    assert.ok(
      keyRevokes.some((r) => r.sid === id && r.epoch !== null),
      `${failCode}: proxy epoch key must be revoked`,
    )
    assert.equal(h.companion.getPool()?.size ?? 0, 0, `${failCode}: no pooled worker residue`)
  }
})

// ---- Pure helper contract checks -----------------------------

test('validatePermissionTransition, isToolEnabled and computeTurnIdentity edge rules', () => {
  assert.throws(
    () => validatePermissionTransition({ readonly: true }, 'default'),
    (e) => e.code === 'unsupported',
  )
  assert.throws(
    () => validatePermissionTransition({ enforceReadonly: true }, 'bypassPermissions'),
    (e) => e.code === 'unsupported',
  )
  assert.doesNotThrow(() => validatePermissionTransition({ readonly: true }, 'plan'))
  assert.doesNotThrow(() => validatePermissionTransition({ readonly: false }, 'default'))

  assert.equal(isToolEnabled({ name: 'a' }), true)
  assert.equal(isToolEnabled({ name: 'a', enabled: false }), false)
  assert.equal(isToolEnabled({ name: 'a', active: false }), false)
  assert.equal(isToolEnabled({ name: 'a', available: false }), false)
  assert.equal(isToolEnabled({ name: 'a', offline: true }), false)
  assert.equal(isToolEnabled({ name: 'a', status: 'offline' }), false)
  assert.equal(isToolEnabled({ name: 'a', state: 'offline' }), false)

  // Explicit empty strings clear policy/memory; isolation forces context null.
  const cleared = computeTurnIdentity(
    { policy: '', memory_dir: '', memory_instructions: '', assistant: true },
    { policy: 'P', memoryDir: 'M', memoryInstructions: 'I', context: 'C', assistant: true },
    {},
    '/data',
  )
  assert.equal(cleared.policy, '')
  assert.equal(cleared.memoryDir, '')
  assert.equal(cleared.memoryInstructions, '')

  const inbox = computeTurnIdentity(
    { origin: 'inbox', assistant: true },
    { context: 'C', memoryDir: 'M', assistant: true },
    {},
    '/data',
  )
  assert.equal(inbox.isolated, true)
  assert.equal(inbox.context, null)
  assert.equal(inbox.memoryDir, '')

  const assistantOff = computeTurnIdentity(
    { assistant: false },
    { context: 'C', assistant: true },
    {},
    '/data',
  )
  assert.equal(assistantOff.assistant, false)
  assert.equal(assistantOff.context, null)
})

// ===========================================================================
// Epoch isolation, catalog recheck and bridge authorization boundaries.
// ===========================================================================

function deferredGate() {
  let resolve
  const promise = new Promise((r) => { resolve = r })
  return { promise, resolve }
}

// Faithful spec builder: the real env builder sandboxes soft-readonly too.
function readonlyAwareSpawnSpec(input) {
  return {
    command: 'fake-pi',
    args: ['--mode', 'rpc'],
    cwd: input.cwd,
    env: {},
    sandboxed: input.readonly === true || input.enforceReadonly === true,
    writeProfile: input.enforceReadonly ? join(input.sessionDir, 'profile') : undefined,
    sessionDir: input.sessionDir,
  }
}

// ---- per-epoch bootstrap burn + precise retirement --------------

test('epoch token files retire only their own generation', async (t) => {
  const h = await harness(t)
  const id = 'epoch-files-retire-own-gen'
  const agentDir = join(h.dir, 'agents', id)

  await startSession(h, { session_id: id })
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.1'])

  // Warm model restart mints attempt epoch 2; warm adoption revokes epoch 2 and
  // removes only its file, leaving the live epoch-1 bootstrap untouched.
  await h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' })
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.1'])

  // A plan-mode rebuild changes the immutable binding: epoch 1 retires and its
  // own file is removed; recovery mints epoch 3.
  await h.n.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
  await until('epoch-3 bootstrap file appears', () => bridgeTokenNames(agentDir).includes('.bridge-token.3'))
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.3'])
})

test('close sweeps legacy flat and foreign-epoch bootstrap files', async (t) => {
  const h = await harness(t)
  const id = 'bootstrap-sweep-legacy'
  const agentDir = join(h.dir, 'agents', id)
  await startSession(h, { session_id: id })

  writeFileSync(join(agentDir, '.bridge-token.77'), '{}')
  writeFileSync(join(agentDir, '.bridge-token'), '{}')

  await h.n.peer.call('session.close', { session_id: id })
  await until('all bootstrap files swept', () => bridgeTokenNames(agentDir).length === 0)
  assertNoBridgeTokenFiles(agentDir)
})

test('verifyBootstrapBurned rejects an unburned file and reclaims the epoch', async (t) => {
  const h = await harness(t, { config: { verifyBootstrapBurned: true } })
  const id = 'bootstrap-burn-reject-unburned'
  const agentDir = join(h.dir, 'agents', id)
  const bridgeRevokes = []
  h.bridge.revokeToken = (sid, opts) => bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })

  await assert.rejects(
    startSession(h, { session_id: id }),
    (e) => e.code === 'start_failed' && /not consumed by worker/.test(e.message),
  )

  await until('pool drained after burn failure', () => h.companion.getPool()?.size === 0)
  assert.equal(h.clients.length, 1)
  assert.ok(h.clients[0].calls.stop >= 1)
  assertNoBridgeTokenFiles(agentDir)
  assert.ok(bridgeRevokes.some((r) => r.sid === id && r.epoch === 1))
  assert.equal(h.companion.getLive(id), null)
})

test('verifyBootstrapBurned passes once the worker consumes the epoch file', async (t) => {
  const h = await harness(t, { config: { verifyBootstrapBurned: true } })
  const id = 'bootstrap-burn-consumed'
  const agentDir = join(h.dir, 'agents', id)
  const origFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    const client = await origFactory(init)
    const origStart = client.start.bind(client)
    client.start = async () => {
      await origStart()
      const burned = latestBridgeTokenFile(agentDir)
      if (burned) fs.unlinkSync(burned)
    }
    return client
  }

  await startSession(h, { session_id: id })
  assert.ok(h.companion.getLive(id), 'start should commit after the bootstrap file is burned')
  assertNoBridgeTokenFiles(agentDir)
})

// ---- readonly/writable contradiction and unconditional transition guard

test('readonly + explicit writable mode is unsupported with zero spawns', async (t) => {
  const cases = [
    { session_id: 'readonly-writable-conflict-a', readonly: true, permission_mode: 'default' },
    { session_id: 'readonly-writable-conflict-b', enforce_readonly: true, permission_mode: 'bypassPermissions' },
    { session_id: 'readonly-writable-conflict-c', enforce_readonly: true, permission_mode: 'default' },
  ]
  for (const params of cases) {
    const h = await harness(t)
    await assert.rejects(
      startSession(h, params),
      (e) => e.code === 'unsupported' && /readonly session cannot use writable permission_mode/.test(e.message),
    )
    assert.equal(h.clients.length, 0, `${params.session_id}: no client spawned`)
    assert.equal(h.spawnInputs.length, 0, `${params.session_id}: no spawn spec built`)
    assert.equal(h.companion.getLive(params.session_id), null)
    assert.equal(h.companion.store.has(params.session_id), false)
  }
})

test('enforced plan start and resume use one session and never permit a writable override', async (t) => {
  const h = await harness(t)
  const id = 'enforced-plan'
  const start = { cwd: h.dir, permission_mode: 'plan', enforce_readonly: true }
  const call = (params) => h.n.peer.call('session.start', { ...start, ...params })
  const first = await call({ session_id: id })
  assert.equal(first.session.permission_mode, 'plan')
  assert.equal(first.session.enforce_readonly, true)
  const resumed = await call({ resume: id })
  assert.equal(resumed.session.session_id, id)
  assert.equal(resumed.session.permission_mode, 'plan')
  assert.equal(resumed.session.enforce_readonly, true)
  for (const permission_mode of ['default', 'bypassPermissions', 'unknown']) {
    await assert.rejects(call({ resume: id, permission_mode }), { code: 'unsupported' })
  }
  await assert.rejects(call({ resume: 'missing' }), { code: 'not_found' })
  await assert.rejects(call({ resume: id, session_id: 'other' }), { code: 'bad_request' })
  assert.equal(h.clients.length, 1)
  assert.equal(h.companion.store.get(id).permissionMode, 'plan')
})

for (const cold of [false, true]) {
  test(`bare ${cold ? 'cold' : 'warm'} resume preserves model, effort, directory and enforced plan`, async (t) => {
    const h = await harness(t)
    const id = 'custom-plan'
    await startSession(h, {
      session_id: id, model: 'acme/beta', effort: 'low', permission_mode: 'plan', enforce_readonly: true,
    })
    const first = clientFor(h, id)
    if (cold) {
      first.exit({ code: 1, crashed: true })
      await until('worker removed', () => h.companion.getLive(id) === null)
    }
    const { session } = await h.n.peer.call('session.start', { resume: id })
    assert.equal(session.model, 'acme/beta')
    assert.equal(session.effort, 'low')
    assert.equal(session.cwd, h.dir)
    assert.equal(session.enforce_readonly, true)
    assert.equal(session.permission_mode, 'plan')
    assert.equal(h.clients.length, cold ? 2 : 1)
    assert.equal(h.spawnInputs.at(-1).modelId, 'beta')
    assert.equal(h.spawnInputs.at(-1).thinking, 'low')
    assert.equal(h.spawnInputs.at(-1).enforceReadonly, true)
    assert.deepEqual(clientFor(h, id).calls.setModel, [])
    assert.deepEqual(clientFor(h, id).calls.setThinkingLevel, [])
  })
}

test('resume honors explicit settings, validates effort and supplies defaults for older rows', async (t) => {
  const h = await harness(t)
  const id = 'legacy-model'
  h.companion.store.create({ id, cwd: h.dir })
  const resume = async (params = {}) => (await h.n.peer.call('session.start', { resume: id, ...params })).session
  const legacy = await resume()
  assert.equal(legacy.model, 'acme/alpha')
  assert.equal(legacy.effort, 'medium')
  assert.equal((await resume({ effort: 'high' })).effort, 'high')
  const changed = await resume({ model: 'acme/beta', effort: 'low' })
  assert.equal(changed.model, 'acme/beta')
  assert.equal(changed.effort, 'low')
  await assert.rejects(resume({ effort: 'high' }), { code: 'bad_request' })
  assert.equal((await resume({ model: 'acme/alpha' })).effort, 'low')
  await resume({ effort: 'high' })
  assert.equal((await resume({ model: 'acme/beta' })).effort, undefined)
})

test('readonly start is forced to plan and a mode-less restart keeps plan', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: readonlyAwareSpawnSpec })
  const id = 'readonly-plan-restart'
  await startSession(h, { session_id: id, readonly: true })
  assert.equal(h.companion.store.get(id).permissionMode, 'plan')
  assert.equal(h.companion.store.get(id).readonly, true)

  // No explicit mode on restart: the persisted lock must survive and no
  // writable default may be inherited.
  await h.companion.driver.start({ session_id: id, cwd: h.dir })
  const row = h.companion.store.get(id)
  assert.equal(row.permissionMode, 'plan')
  assert.equal(row.readonly, true)
  assert.equal(h.clients.length, 1, 'same soft-readonly binding is warm-reused')
})

test('modes validates every supplied transition, including a repeat, before patching', async (t) => {
  const h = await harness(t)
  const id = 'modes-validate-repeat-a'
  h.companion.store.create({
    id, cwd: h.dir, readonly: true, enforceReadonly: false, permissionMode: 'default', assistant: false,
  })

  await assert.rejects(
    h.companion.driver.modes({ session_id: id, permission_mode: 'default' }),
    (e) => e.code === 'unsupported',
  )
  let row = h.companion.store.get(id)
  assert.equal(row.permissionMode, 'default')
  assert.equal(row.readonly, true)

  // A repeat of plan on a plan-locked session must still pass the guard and
  // must not clear the readonly lock.
  h.companion.store.update(id, { permissionMode: 'plan' })
  const result = await h.companion.driver.modes({ session_id: id, permission_mode: 'plan' })
  assert.equal(result.permission_mode, 'plan')
  row = h.companion.store.get(id)
  assert.equal(row.permissionMode, 'plan')
  assert.equal(row.readonly, true)

  // Enforcement lock likewise rejects a repeated writable request.
  const id2 = 'modes-validate-repeat-b'
  h.companion.store.create({
    id: id2, cwd: h.dir, readonly: false, enforceReadonly: true, permissionMode: 'bypassPermissions', assistant: false,
  })
  await assert.rejects(
    h.companion.driver.modes({ session_id: id2, permission_mode: 'bypassPermissions' }),
    (e) => e.code === 'unsupported',
  )
  assert.equal(h.companion.store.get(id2).enforceReadonly, true)
})

test('send-time writable downgrade is rejected after a concurrent lock flip', async (t) => {
  const h = await harness(t)
  const id = 'writable-downgrade-rejected'
  await startSession(h, { session_id: id, permission_mode: 'plan' })
  const client = clientFor(h, id)
  assert.equal(h.companion.store.get(id).readonly, true)

  // Simulate a persisted row that was flipped to a writable mode while the
  // readonly lock remains in place (the split state the review flagged).
  h.companion.store.update(id, { permissionMode: 'default' })

  await assert.rejects(
    h.companion.driver.send({ session_id: id, text: 'downgrade', permission_mode: 'default' }),
    (e) => e.code === 'unsupported',
  )
  assert.equal(client.calls.prompt.length, 0)
  assert.equal(h.companion.store.get(id).readonly, true)
})

// ---- epoch-scoped pending meta fence for bridge tool paths ------------

test('uncommitted epoch denies bridge tool/authorize but state still answers', async (t) => {
  const h = await harness(t)
  const id = 'uncommitted-epoch-deny'
  let factoryEntered = false
  const gate = deferredGate()
  const origFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    factoryEntered = true
    await gate.promise
    return origFactory(init)
  }

  const startP = h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/alpha' })
  await until('factory entered spawn window', () => factoryEntered === true)

  const meta = h.companion.getSessionMeta(id)
  assert.ok(meta && meta.epoch >= 1)
  assert.equal(meta.committed, false)
  assert.equal(h.companion.getSessionMeta(id, meta.epoch).committed, false)
  // An unknown epoch has neither a pending generation nor a committed row yet.
  assert.equal(h.companion.getSessionMeta(id, meta.epoch + 1000), null)

  await assert.rejects(
    h.bridgeHandlers['bridge.call_tool']({ session_id: id, name: 'x', arguments: {} }, { epoch: meta.epoch }),
    (e) => e.code === 'forbidden' && /not committed/.test(e.message),
  )

  const decision = await h.bridgeHandlers['bridge.authorize'](
    { session_id: id, tool_name: 'bash', tool_input: { command: 'ls' } },
    { epoch: meta.epoch },
  )
  assert.equal(decision.allow, false)
  assert.equal(decision.code, 'uncommitted_session')

  const state = await h.bridgeHandlers['bridge.state']({ session_id: id }, { epoch: meta.epoch })
  assert.equal(state.session_id, id)

  gate.resolve()
  await startP
  const committed = h.companion.getSessionMeta(id)
  assert.equal(committed.committed, true)
  assert.equal(h.companion.getSessionMeta(id, meta.epoch).committed, true)
})

test('epoch lookup isolates a live generation from a newer pending one', async (t) => {
  const h = await harness(t)
  const id = 'epoch-isolation-pending'
  await startSession(h, { session_id: id })
  const liveEpoch = h.companion.getLive(id).epoch
  assert.equal(liveEpoch, 1)

  // Block the second (readonly) start inside the sandbox probe, after its epoch
  // meta is registered but before the old worker is discarded.
  let probeEntered = false
  const gate = deferredGate()
  h.deps.probeBwrap = async () => {
    probeEntered = true
    await gate.promise
    return { ok: true }
  }

  const startP = h.companion.driver.start({ session_id: id, cwd: h.dir, readonly: true })
  await until('probe entered for second generation', () => probeEntered === true)

  const latest = h.companion.getSessionMeta(id)
  assert.equal(latest.epoch, 2)
  assert.equal(latest.committed, false)
  assert.equal(h.companion.getSessionMeta(id, 2).committed, false)
  // The live epoch resolves to the committed row even though a newer pending exists.
  const oldEpochMeta = h.companion.getSessionMeta(id, liveEpoch)
  assert.equal(oldEpochMeta.committed, true)
  // A foreign epoch must not be resolved against the live row when a newer
  // pending generation exists.
  assert.equal(h.companion.getSessionMeta(id, 999), null)

  gate.resolve()
  await startP
  assert.equal(h.companion.getSessionMeta(id, 2).committed, true)
})

test('post-catalog recheck refuses readonly flips and closes during fetch', async (t) => {
  // Variant 1: the row becomes readonly while the catalog fetch is in flight.
  {
    const h = await harness(t)
    const id = 'post-catalog-recheck-a'
    await startSession(h, { session_id: id })
    const epoch = h.companion.getLive(id).epoch

    let fetchEntered = false
    const gate = deferredGate()
    h.deps.fetchTools = async () => {
      fetchEntered = true
      await gate.promise
      return [{ name: 'x', readOnly: true }]
    }

    const callP = h.companion.bridgeCallTool({ session_id: id, name: 'x' }, { epoch })
    await until('catalog fetch in flight', () => fetchEntered === true)
    h.companion.store.update(id, { readonly: true })
    gate.resolve()

    await assert.rejects(callP, (e) => e.code === 'forbidden' && /authorization changed/.test(e.message))
    assert.equal(h.n.toolCalls.length, 0)
  }

  // Variant 2: the session is closed while the catalog fetch is in flight.
  {
    const h = await harness(t)
    const id = 'post-catalog-recheck-b'
    await startSession(h, { session_id: id })
    const epoch = h.companion.getLive(id).epoch

    let fetchEntered = false
    const gate = deferredGate()
    h.deps.fetchTools = async () => {
      fetchEntered = true
      await gate.promise
      return [{ name: 'x', readOnly: true }]
    }

    const callP = h.companion.bridgeCallTool({ session_id: id, name: 'x' }, { epoch })
    await until('catalog fetch in flight', () => fetchEntered === true)
    await h.companion.driver.close({ session_id: id })
    gate.resolve()

    await assert.rejects(callP, (e) => e.code === 'forbidden')
    assert.equal(h.n.toolCalls.length, 0)
  }
})

test('withAuth forwards the token epoch to bridge handlers', async (t) => {
  const h = await harness(t)
  const id = 'auth-token-epoch'
  let factoryEntered = false
  const gate = deferredGate()
  const origFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    factoryEntered = true
    await gate.promise
    return origFactory(init)
  }
  const startP = h.companion.driver.start({ session_id: id, cwd: h.dir })
  await until('factory entered', () => factoryEntered === true)

  const epoch = h.companion.getSessionMeta(id).epoch
  // Correct epoch reaches bridgeState and resolves the pending generation.
  const state = await h.bridgeHandlers['bridge.state']({ session_id: id }, { epoch })
  assert.equal(state.session_id, id)
  // A mismatched epoch is forwarded as-is and fails as unknown rather than
  // silently falling back to the latest pending meta.
  await assert.rejects(
    h.bridgeHandlers['bridge.state']({ session_id: id }, { epoch: epoch + 77 }),
    (e) => e.code === 'not_found',
  )

  gate.resolve()
  await startP
})

test('assistant:true/default -> assistant:false/enforce readonly handshake exposes the new identity but blocks execution', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: readonlyAwareSpawnSpec })
  const id = 'assistant-handshake-expose'

  // Old generation: primary assistant on the default writable mode with a
  // standing hidden context.
  await h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/alpha',
    assistant: true, permission_mode: 'default', context: 'OLD-HIDDEN-CONTEXT',
  })
  assert.equal(h.companion.store.get(id).assistant, true)
  assert.equal(h.companion.store.get(id).permissionMode, 'default')
  assert.equal(h.companion.store.get(id).context, 'OLD-HIDDEN-CONTEXT')
  const oldEpoch = h.companion.getLive(id).epoch
  assert.equal(oldEpoch, 1)

  // enforce_readonly triggers an early pre-epoch probe; let that one pass and
  // gate only the post-registration predictSandboxed probe, which is inside the
  // epoch-2 pending handshake window.
  const gate = deferredGate()
  let probeCalls = 0
  let handshakeProbeEntered = false
  h.deps.probeBwrap = async () => {
    probeCalls += 1
    if (probeCalls === 1) return { ok: true, version: '0.8.0' }
    handshakeProbeEntered = true
    await gate.promise
    return { ok: true, version: '0.8.0' }
  }

  const fetchCalls = []
  h.deps.fetchTools = async (sid, opts) => {
    fetchCalls.push({ sid, assistant: opts?.assistant })
    return [{ name: 'read_file', readOnly: true }]
  }

  const startP = h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/alpha',
    assistant: false, enforce_readonly: true,
  })
  startP.catch(() => {})
  await until('post-registration handshake probe entered', () => handshakeProbeEntered === true)

  try {
    // The old process is still live while the new identity is pending epoch 2.
    assert.equal(h.companion.getLive(id).epoch, oldEpoch)
    const pending = h.companion.getSessionMeta(id)
    assert.equal(pending.epoch, 2)
    assert.equal(pending.committed, false)
    assert.equal(pending.assistant, false)
    assert.equal(pending.readonly, true)
    assert.equal(pending.enforceReadonly, true)
    assert.equal(pending.context, null)

    const ctx2 = { epoch: 2 }

    // bridge.state sees the NEW identity and no carried hidden context. The
    // catalog probe inside state reports assistant:false.
    const state = await h.bridgeHandlers['bridge.state']({ session_id: id }, ctx2)
    assert.equal(state.readonly, true)
    assert.equal(state.enforce_readonly, true)
    assert.equal(state.permission_mode, 'plan')
    assert.equal(state.hiddenContext, undefined)
    assert.ok(fetchCalls.some((c) => c.sid === id && c.assistant === false))

    // bridge.tools resolves through the new identity and filters to the
    // read-only catalog for the enforce-readonly generation.
    const toolsPayload = await h.bridgeHandlers['bridge.tools']({ session_id: id }, ctx2)
    assert.ok(Array.isArray(toolsPayload.tools))
    assert.ok(toolsPayload.tools.some((tool) => tool.name === 'read_file'))
    assert.ok(fetchCalls.every((c) => c.assistant === false), 'every catalog fetch used the new assistant:false identity')

    // Execution paths fail closed BEFORE reaching mcp.call.
    await assert.rejects(
      h.bridgeHandlers['bridge.call_tool']({ session_id: id, name: 'read_file', arguments: { path: '/etc/passwd' } }, ctx2),
      (e) => e.code === 'forbidden' && /not committed/.test(e.message),
    )
    const decision = await h.bridgeHandlers['bridge.authorize'](
      { session_id: id, tool_name: 'read_file', tool_input: { path: '/etc/passwd' } },
      ctx2,
    )
    assert.equal(decision.allow, false)
    assert.equal(decision.code, 'uncommitted_session')
    assert.equal(h.n.toolCalls.length, 0)
  } finally {
    // Never leave the rebuild parked, or teardown waits on the gated start.
    gate.resolve()
  }

  // The flip commits and the new readonly worker starts.
  await startP
  const committed = h.companion.getSessionMeta(id, 2)
  assert.equal(committed.committed, true)
  assert.equal(committed.assistant, false)
  assert.equal(committed.enforceReadonly, true)
  assert.equal(h.companion.store.get(id).assistant, false)
  assert.equal(h.companion.store.get(id).enforceReadonly, true)
  assert.equal(h.companion.getLive(id).epoch, 2)
  assert.equal(h.n.toolCalls.length, 0)
})

// ---- identity recomputation seam and busy identity fence --------------

test('origin inbox primary-assistant first prompt drops standing memory and context', async (t) => {
  const h = await harness(t)
  const id = 'inbox-primary-no-memory'
  // The committed primary assistant previously ran with standing context and
  // memory. The inbox turn must not inherit either across the isolation edge.
  h.companion.store.create({
    id, assistant: true, context: 'STANDING', memoryDir: join(h.dir, 'standing-memory'),
    memoryInstructions: 'remember the standing brief',
  })

  await h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/alpha',
    assistant: true, origin: 'inbox', prompt: 'handle inbox item',
  })
  const row = h.companion.store.get(id)
  assert.equal(row.assistant, true)
  assert.equal(row.isolated, true)
  assert.equal(row.memoryDir, '')
  assert.equal(row.memoryInstructions, '')
  assert.equal(row.context, null)
  assert.equal(h.companion.getLive(id).memoryDir, '')
  assert.equal(h.companion.getLive(id).context, null)
  assert.equal(h.clients.at(-1).calls.prompt.length, 1)

  // Unit contract: entering inbox isolation clears a carried-over context even
  // when the previous identity was a fully standing primary assistant.
  const inboxIdentity = computeTurnIdentity(
    { assistant: true, origin: 'inbox' },
    { assistant: true, context: 'STANDING', memoryDir: '/mem' },
    {}, h.dir,
  )
  assert.equal(inboxIdentity.context, null)
  assert.equal(inboxIdentity.memoryDir, '')
  assert.equal(inboxIdentity.isolated, true)
})

test('guest-policy primary-assistant first prompt stays memory-free', async (t) => {
  const h = await harness(t)
  const id = 'guest-policy-no-memory'
  h.companion.store.create({
    id, assistant: true, context: 'GUEST-STANDING', memoryDir: join(h.dir, 'standing-memory'),
    memoryInstructions: 'remember the standing brief',
  })

  await h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/alpha',
    assistant: true, guest_policy: 'restricted', guest_token: 'tok',
    memory_instructions: 'remember this', prompt: 'guest turn',
  })
  const row = h.companion.store.get(id)
  assert.equal(row.isolated, true)
  assert.equal(row.memoryDir, '')
  assert.equal(row.memoryInstructions, '')
  assert.equal(row.context, null)
  assert.equal(h.companion.getLive(id).memoryDir, '')
  assert.equal(h.companion.getLive(id).context, null)
  assert.equal(h.clients.at(-1).calls.prompt.length, 1)

  const guestIdentity = computeTurnIdentity(
    { assistant: true, guest_policy: 'restricted', memory_instructions: 'remember this' },
    { assistant: true, context: 'GUEST-STANDING', memoryDir: '/mem' },
    {}, h.dir,
  )
  assert.equal(guestIdentity.context, null)
  assert.equal(guestIdentity.memoryDir, '')
  assert.equal(guestIdentity.memoryInstructions, '')
})

test('plain assistant:false session keeps explicit context across its first prompt and plain sends', async (t) => {
  const h = await harness(t)
  const id = 'assistant-off-keeps-context'
  await h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/alpha',
    assistant: false, context: 'KEEP-CONTEXT', prompt: 'first hello',
  })
  const client = h.clients.at(-1)
  assert.equal(h.companion.store.get(id).context, 'KEEP-CONTEXT')
  assert.equal(client.calls.prompt.length, 1)

  // The fake prompt resolves without a disposition; settle the latched running
  // flags so the follow-up takes the idle persistence path.
  h.companion.getLive(id).running = false
  client.running = false

  await h.companion.driver.send({ session_id: id, text: 'second plain send' })

  assert.equal(h.companion.store.get(id).context, 'KEEP-CONTEXT')
  assert.equal(h.clients.length, 1)
  assert.equal(h.clients.at(-1), client)
  assert.equal(client.calls.prompt.length, 2)

  // The bridge surface still exposes the preserved context as hiddenContext.
  const bridgeState = await h.bridgeHandlers['bridge.state'](
    { session_id: id },
    { epoch: h.companion.getLive(id).epoch },
  )
  assert.equal(bridgeState.hiddenContext, 'KEEP-CONTEXT')

  // Unit contract: an explicit assistant:false cancellation still clears.
  const explicitOff = computeTurnIdentity(
    { assistant: false },
    { assistant: true, context: 'STANDING' },
    {}, '/data',
  )
  assert.equal(explicitOff.context, null)
})

test('a running primary assistant rejects inbox/assistant-off messages with busy and never steers', async (t) => {
  const h = await harness(t)
  const id = 'busy-inbox-rejected'
  await startSession(h, { session_id: id, assistant: true })
  const client = h.clients.at(-1)
  client.running = true
  h.companion.getLive(id).running = true

  await assert.rejects(
    h.companion.driver.send({ session_id: id, text: 'inbox turn', origin: 'inbox' }),
    (e) => e.code === 'busy' && /identity or isolation/.test(e.message),
  )
  await assert.rejects(
    h.companion.driver.send({ session_id: id, text: 'turn assistant off', assistant: false }),
    (e) => e.code === 'busy',
  )
  assert.equal(client.calls.steer.length, 0)
})

test('running unchanged-identity send steers once and reports queued', async (t) => {
  const h = await harness(t)
  const id = 'steer-once-queued'
  await startSession(h, { session_id: id })
  const client = h.clients.at(-1)
  client.running = true
  h.companion.getLive(id).running = true

  const result = await h.companion.driver.send({ session_id: id, text: 'keep going' })
  assert.deepEqual(result, { queued: true })
  assert.equal(client.calls.steer.length, 1)
  assert.equal(client.calls.steer[0].text, 'keep going')
})

// ---- atomic hot restart, busy guard, pool/live single object -----

test('buildSpawn failure on a hot restart keeps the original process and epoch and later send reuses it', async (t) => {
  const h = await harness(t)
  const id = 'spawn-failure-hot-restart'
  const agentDir = join(h.dir, 'agents', id)
  await startSession(h, { session_id: id })
  const oldLive = h.companion.getLive(id)
  const oldClient = h.clients[0]
  const promptsBefore = oldClient.calls.prompt.length

  const bridgeRevokes = []
  h.bridge.revokeToken = (sid, opts) => bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })

  const origBuild = h.deps.buildPiSpawnSpec
  h.deps.buildPiSpawnSpec = () => { throw new Error('spec construction boom') }

  await assert.rejects(
    h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' }),
    (e) => e.code === 'start_failed' && /spec construction boom/.test(e.message),
  )
  h.deps.buildPiSpawnSpec = origBuild

  // The original live/pool object and process are untouched.
  assert.equal(h.companion.getLive(id), oldLive)
  assert.equal(h.companion.getPool().sessions.get(id).session, oldLive)
  assert.equal(h.clients.length, 1)
  assert.equal(oldClient.calls.stop, 0)
  assert.equal(h.companion.getPool().size, 1)
  // Only the failed epoch 2 was revoked; the live epoch 1 survives.
  assert.ok(bridgeRevokes.some((r) => r.epoch === 2))
  assert.ok(!bridgeRevokes.some((r) => r.epoch === 1))
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.1'])

  // A later send reuses the original worker instead of spawning a replacement.
  await h.companion.driver.send({ session_id: id, text: 'still alive' })
  assert.equal(h.clients.length, 1)
  assert.equal(h.clients.at(-1), oldClient)
  assert.equal(oldClient.calls.prompt.length, promptsBefore + 1)
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.1'])
})

test('forced readonly rebuild retires only epoch 1 and keeps the new epoch 2 file', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: readonlyAwareSpawnSpec })
  const id = 'readonly-rebuild-epoch1'
  const agentDir = join(h.dir, 'agents', id)
  await startSession(h, { session_id: id, model: 'acme/alpha' })
  const firstClient = h.clients[0]
  assert.deepEqual(bridgeTokenNames(agentDir), ['.bridge-token.1'])

  // The binding changes writable -> readonly: the old epoch-1 worker is fully
  // retired and recovery mints epoch 2.
  await h.companion.driver.start({ session_id: id, cwd: h.dir, readonly: true })

  await until('new readonly worker spawned', () => h.clients.length === 2)
  assert.notEqual(h.clients.at(-1), firstClient)
  assert.ok(firstClient.calls.stop >= 1)
  const names = bridgeTokenNames(agentDir)
  assert.ok(names.includes('.bridge-token.2'), `new epoch file must survive: ${names}`)
  assert.ok(!names.includes('.bridge-token.1'), `old epoch file must be removed: ${names}`)
  assert.deepEqual(names, ['.bridge-token.2'])
  assert.equal(h.companion.store.get(id).readonly, true)
  assert.equal(h.companion.getLive(id).epoch, 2)
})

test('running repeat start is rejected busy and never evicts the live slot', async (t) => {
  const h = await harness(t)
  const id = 'repeat-start-busy'
  await startSession(h, { session_id: id })
  const oldLive = h.companion.getLive(id)
  h.clients[0].running = true
  oldLive.running = true

  await assert.rejects(
    h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' }),
    (e) => e.code === 'busy' && /cannot restart while running/.test(e.message),
  )

  assert.equal(h.companion.getLive(id), oldLive)
  assert.equal(h.clients.length, 1)
  assert.equal(oldLive.pid, 4321)
  assert.equal(h.companion.getPool().sessions.get(id).session, oldLive)
})

test('workerLimit=1 warm reuse keeps pool/live identical across settle and the next session starts', async (t) => {
  const h = await harness(t, { config: { workerLimit: 1 } })
  const id = 'warm-pool-reuse-a'
  await startSession(h, { session_id: id, model: 'acme/alpha' })
  const client = h.clients[0]
  const firstLive = h.companion.getLive(id)

  // Same-binding warm restart: one canonical object shared by pool and live.
  await h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' })
  const pool = h.companion.getPool()
  assert.equal(pool.size, 1)
  assert.equal(pool.sessions.get(id).session, h.companion.getLive(id))
  assert.equal(h.companion.getLive(id), firstLive)
  assert.equal(h.clients.length, 1)

  // agent_settled clears busy on the SAME reference; pool availability follows.
  firstLive.running = true
  client.running = true
  client.emit({ type: 'agent_settled' })
  assert.equal(firstLive.running, false)
  assert.equal(pool.sessions.get(id).session, firstLive)
  // The stand-in client clears its own running flag when the turn settles.
  client.running = false

  // A second session takes the single slot: the idle worker is retired and the
  // new session starts normally.
  const id2 = 'warm-pool-reuse-b'
  await startSession(h, { session_id: id2 })
  await until('pool tracks the newest session', () => pool.sessions.has(id2))
  assert.ok(h.companion.getLive(id2))
  assert.equal(pool.sessions.get(id2).session, h.companion.getLive(id2))
  assert.equal(pool.size, 1)
})

test('warm restart adopts the pool canonical object in place', async (t) => {
  const h = await harness(t)
  const id = 'warm-restart-canonical'
  await startSession(h, { session_id: id, model: 'acme/alpha' })
  const firstLive = h.companion.getLive(id)

  await h.companion.driver.start({
    session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low', policy: 'be concise', context: 'CTX-E',
  })

  const pool = h.companion.getPool()
  const canonical = pool.sessions.get(id).session
  assert.equal(h.companion.getLive(id), canonical)
  assert.equal(canonical, firstLive)
  assert.equal(h.clients.length, 1)
  assert.equal(canonical.policy, 'be concise')
  assert.equal(canonical.context, 'CTX-E')
  assert.equal(h.companion.store.get(id).model, 'acme/beta')
})

test('clean switch rejection with successful rollback keeps the worker; stale retire cannot evict the canonical live', async (t) => {
  const h = await harness(t)
  const id = 'switch-reject-rollback'
  await startSession(h, { session_id: id, model: 'acme/alpha' })
  const client = h.clients[0]
  const liveBefore = h.companion.getLive(id)
  // new contract: only the forward beta attempt is a clean synchronous
  // rejection; the rollback to alpha (and its effort restore) succeeds, so the
  // healthy hot worker is preserved. Rollback-failure eviction is covered by
  // .
  client.behavior.modelErrorFor = (provider, modelId) => {
    if (modelId === 'beta') {
      const err = new Error('provider rejected model')
      err.code = 'mode_switch_failed'
      return err
    }
    return null
  }

  await assert.rejects(
    h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' }),
    (e) => e.code === 'mode_switch_failed',
  )

  // Switch to beta failed cleanly; rollback targeted alpha. The fake records
  // the call before throwing, so both attempts are visible.
  assert.deepEqual(client.calls.setModel, [['acme', 'beta'], ['acme', 'alpha']])
  assert.deepEqual(client.calls.setThinkingLevel, ['medium'])
  assert.equal(client.calls.stop, 0)
  assert.equal(client.alive, true)
  assert.equal(h.companion.getLive(id), liveBefore)
  assert.equal(h.companion.getPool().size, 1)
  assert.equal(h.companion.store.get(id).model, 'acme/alpha')

  // A retire hook from a stale/different worker object must not delete the
  // canonical live slot.
  const staleWorker = { session: { id, epoch: 9999, tokenFile: '' }, acp: null }
  await h.companion.getPool().discard(staleWorker)
  assert.equal(h.companion.getLive(id), liveBefore)
  assert.equal(h.companion.getPool().sessions.get(id).session, liveBefore)
})

// ---- denial precedence in UI response mapping ------------------------

test('explicit denial fields beat stray affirmative flags and the UI path maps to confirmed:false', async (t) => {
  for (const denied of [
    { allow: false, ok: true },
    { confirmed: false, ok: true },
    { approved: false, ok: true },
    { allowed: false, confirmed: true },
  ]) {
    assert.deepEqual(mapUiResponse('permission', denied), { confirmed: false })
    assert.deepEqual(mapUiResponse('confirm', denied), { confirmed: false })
  }
  assert.deepEqual(mapUiResponse('permission', { allow: true }), { confirmed: true })
  assert.deepEqual(mapUiResponse('permission', { confirmed: true }), { confirmed: true })
  assert.deepEqual(mapUiResponse('permission', { approved: true }), { confirmed: true })
  assert.deepEqual(mapUiResponse('permission', { allowed: true }), { confirmed: true })
  assert.deepEqual(mapUiResponse('permission', { ok: true }), { confirmed: true })
  assert.deepEqual(mapUiResponse('permission', { dismiss: true }), { cancelled: true })

  // End-to-end: the harness ask returns the contradictory deny+ok payload.
  const h = await harness(t, { ask: async () => ({ allow: false, ok: true }) })
  const id = 'explicit-denial-fields'
  await startSession(h, { session_id: id })
  const payload = await h.companion.handleUiRequest(id, {
    id: 'ui-deny',
    method: 'permission',
    tool_name: 'bash',
    tool_input: { command: 'rm -rf /' },
  })
  assert.deepEqual(payload, { confirmed: false })
  await until('denial forwarded to the worker', () =>
    h.clients[0].calls.respondUi.some((c) => c[0] === 'ui-deny' && c[1].confirmed === false))
})

// ---- strict bounded header validation and projection no-fallback ---

test('cold recovery into a tampered header fails bad_request with zero new spawns', async (t) => {
  const h = await harness(t)
  const id = 'tampered-header-recovery'
  await startSession(h, { session_id: id })
  const client = h.clients.at(-1)
  const storedFile = h.companion.store.get(id).nativeSessionFile
  assert.ok(storedFile)
  const clientsBefore = h.clients.length
  const spawnsBefore = h.spawnInputs.length

  client.exit({ code: 0 })
  await until('live evicted after clean exit', () => h.companion.getLive(id) === null)

  writeFileSync(storedFile, `${JSON.stringify({ type: 'message', id: 'no-header' })}\n`)

  await assert.rejects(
    h.companion.driver.send({ session_id: id, text: 'wake' }),
    (e) => e.code === 'bad_request' && /header/.test(e.message),
  )

  assert.equal(h.clients.length, clientsBefore)
  assert.equal(h.spawnInputs.length, spawnsBefore)
  assert.equal(h.companion.getLive(id), null)
})

test('resolveSafeSessionFile strictly validates the first non-empty header line', (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  const id = 'hdrmatrix'
  const sdir = store.sessionDir(id)

  const badCases = [
    ['session-no-id.jsonl', `${JSON.stringify({ type: 'session' })}\n`],
    ['message-type.jsonl', `${JSON.stringify({ type: 'message', id })}\n`],
    ['mismatched-id.jsonl', `${JSON.stringify({ type: 'session', version: 3, id: 'someone-else' })}\n`],
    ['malformed.jsonl', 'not-json-at-all\n'],
    ['array.jsonl', '[1,2,3]\n'],
  ]
  for (const [name, content] of badCases) {
    const file = join(sdir, name)
    writeFileSync(file, content)
    assert.throws(
      () => store.resolveSafeSessionFile(id, file),
      (e) => e.code === 'bad_request',
      `${name} must be rejected`,
    )
  }

  const good = join(sdir, 'good.jsonl')
  writeFileSync(
    good,
    `${JSON.stringify({ type: 'session', version: 3, id })}\n${JSON.stringify(messageEntry('m1', null, 'user', 'hi'))}\n`,
  )
  assert.equal(store.resolveSafeSessionFile(id, good), realpathSync(good))

  const empty = join(sdir, 'empty.jsonl')
  writeFileSync(empty, '')
  assert.equal(store.resolveSafeSessionFile(id, empty), realpathSync(empty))

  // A not-yet-created prospective file inside the real id directory resolves.
  const pending = join(sdir, 'future.jsonl')
  assert.equal(store.resolveSafeSessionFile(id, pending), resolve(pending))
})

test('projector returns an empty view for a bad header with readable entries', (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  const id = 'projbad'
  store.create({ id })
  const sdir = store.sessionDir(id)

  const bad = join(sdir, 'bad.jsonl')
  writeFileSync(
    bad,
    `${JSON.stringify({ type: 'message', id: 'm1', message: { role: 'user', content: 'secret body' } })}\n`,
  )
  store.update(id, { nativeSessionFile: bad })
  const projector = createProjector({ store })
  const badView = projector.viewOf(id)
  assert.equal(badView.entries.length, 0)
  assert.equal(badView.items.length, 0)

  // The same projector renders a genuinely valid header file.
  const good = join(sdir, 'good.jsonl')
  writeNativeFile(good, [messageEntry('m1', null, 'user', 'hello')])
  store.update(id, { nativeSessionFile: good })
  const goodView = projector.viewOf(id)
  assert.ok(goodView.entries.length >= 1)
  assert.ok(goodView.items.length >= 1)

  // When resolution explicitly yields an empty string the view is empty too:
  // there must be no fallback to the raw persisted path. A readable raw file
  // exists on disk but the resolver refuses it.
  const raw = join(sdir, 'raw-but-unresolved.jsonl')
  writeNativeFile(raw, [messageEntry('raw1', null, 'user', 'must-not-project')])
  const stubProjector = createProjector({
    store: {
      get: () => ({ nativeSessionFile: raw }),
      resolveSafeSessionFile: () => '',
    },
  })
  const stubView = stubProjector.viewOf(id)
  assert.equal(stubView.entries.length, 0)
  assert.equal(stubView.branch.length, 0)
  assert.equal(stubView.items.length, 0)
})

test('10010-entry deep chain is cached and a cache-hit header revalidation stays bounded', (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  const projector = createProjector({ store })
  const id = 'deep10010'
  store.create({ id })
  const sdir = store.sessionDir(id)
  const file = join(sdir, 'deep.jsonl')

  const N = 10010
  const entries = []
  for (let i = 1; i <= N; i += 1) {
    entries.push(messageEntry(`d${i}`, i > 1 ? `d${i - 1}` : null, i % 2 ? 'user' : 'assistant', [
      { type: 'text', text: `m${i}` },
    ]))
  }
  writeNativeFile(file, entries)
  store.update(id, { nativeSessionFile: file })

  // First projection parses the full chain and populates the mtime/size cache.
  const first = projector.viewOf(id)
  assert.equal(first.branch.length, N)
  assert.equal(first.entries.length, N)

  // Spy only around the cached second viewOf. The stable cache returns the same
  // instance while the per-view header revalidation still uses bounded reads.
  let readFileSyncCalls = 0
  const origReadFileSync = fs.readFileSync
  fs.readFileSync = (...args) => {
    readFileSyncCalls += 1
    return origReadFileSync(...args)
  }
  let totalReadSync = 0
  let maxReadSync = 0
  const origReadSync = fs.readSync
  fs.readSync = (fd, buffer, offset, length, position) => {
    const n = origReadSync(fd, buffer, offset, length, position)
    if (n > 0) {
      totalReadSync += n
      maxReadSync = Math.max(maxReadSync, n)
    }
    return n
  }

  let second
  try {
    second = projector.viewOf(id)
  } finally {
    fs.readFileSync = origReadFileSync
    fs.readSync = origReadSync
  }

  assert.equal(second, first, 'a stable mtime/size cache returns the same view object')
  assert.equal(second.branch.length, N)
  assert.equal(second.entries.length, N)
  assert.equal(readFileSyncCalls, 0, 'a cache hit must not synchronously read the whole 10k-entry file')
  assert.ok(totalReadSync > 0, 'header validation still reads the first line through readSync')
  assert.ok(totalReadSync <= 256 * 1024, `scan buffered ${totalReadSync} bytes, over the 256KiB cap`)
  assert.ok(maxReadSync <= 64 * 1024, `a single read syscall pulled ${maxReadSync} bytes, over the 64KiB chunk cap`)
})

test('an oversized first line is scanned only within the bounded cap', (t) => {
  const dir = freshDir(t)
  const store = createSessionStore({ dataDir: dir })
  const id = 'bound'
  const sdir = store.sessionDir(id)
  const huge = join(sdir, 'huge.jsonl')
  const hugeLine = JSON.stringify({ type: 'session', id, pad: 'x'.repeat(300 * 1024) })
  writeFileSync(huge, `${hugeLine}\n`)

  let readFileSyncCalls = 0
  const origReadFileSync = fs.readFileSync
  fs.readFileSync = (...args) => {
    readFileSyncCalls += 1
    return origReadFileSync(...args)
  }
  let totalReadSync = 0
  const origReadSync = fs.readSync
  fs.readSync = (fd, buffer, offset, length, position) => {
    const n = origReadSync(fd, buffer, offset, length, position)
    if (n > 0) totalReadSync += n
    return n
  }

  try {
    assert.throws(
      () => store.resolveSafeSessionFile(id, huge),
      (e) => e.code === 'bad_request',
    )
  } finally {
    fs.readFileSync = origReadFileSync
    fs.readSync = origReadSync
  }

  assert.equal(readFileSyncCalls, 0, 'the header scan must not read the whole file')
  assert.ok(totalReadSync > 0)
  // after exhausting the 256KiB budget the scanner performs one
  // extra 1-byte EOF/truncation probe, so the hard read bound is cap + 1.
  assert.ok(totalReadSync <= 256 * 1024 + 1, `scan read ${totalReadSync} bytes, over the 256KiB cap plus probe`)

  // The exported bounded reader itself stops at the first newline.
  const small = join(sdir, 'small.jsonl')
  writeFileSync(small, `{"type":"session","id":"${id}"}\nsecond-line\n`)
  assert.equal(readFirstNonEmptyLineBounded(small), `{"type":"session","id":"${id}"}`)
})

// ===========================================================================
// Persisted session-file recovery and spawn argument selection.
// ===========================================================================

// Spec builder that mirrors packages/env/sandbox.mjs session flag selection:
// a persisted validated path -> --session <path>; otherwise --session-id <id>.
function sessionAwareSpawnSpec(input) {
  const args = ['--mode', 'rpc', '--session-dir', input.sessionDir]
  if (input.sessionFile) args.push('--session', input.sessionFile)
  else args.push('--session-id', input.sessionId)
  return {
    command: 'fake-pi',
    args,
    cwd: input.cwd,
    env: {},
    sandboxed: false,
    sessionDir: input.sessionDir,
  }
}

function parseSessionArgs(args = []) {
  const out = { mode: 'none', sessionId: '', sessionFile: '', sessionDir: '' }
  const idAt = args.indexOf('--session-id')
  if (idAt >= 0) {
    out.mode = 'session-id'
    out.sessionId = args[idAt + 1] || ''
  }
  const fileAt = args.indexOf('--session')
  if (fileAt >= 0) {
    out.mode = 'session'
    out.sessionFile = args[fileAt + 1] || ''
  }
  const dirAt = args.indexOf('--session-dir')
  if (dirAt >= 0) out.sessionDir = args[dirAt + 1] || ''
  return out
}

// Semantic Pi 1.6.0 client: --session-id keeps the id and defers JSONL creation
// to the first append; --session loads the persisted file and its header id.
function installSemanticPiFactory(h, options = {}) {
  const spawns = []
  const clients = []
  let entrySeq = 0
  let parentId = null
  h.deps.createPiRpcClient = async (init) => {
    const args = init.spawnSpec?.args || []
    const parsed = parseSessionArgs(args)
    const sessionDir = init.spawnSpec?.sessionDir || parsed.sessionDir
    mkdirSync(sessionDir, { recursive: true, mode: 0o700 })

    let sessionId = parsed.sessionId || ''
    let sessionFile
    if (parsed.mode === 'session') {
      sessionFile = parsed.sessionFile
      try {
        sessionId = JSON.parse(readFirstNonEmptyLineBounded(sessionFile)).id
      } catch {
        // Driver validation owns the rejection; keep the reported id empty.
      }
    } else {
      sessionId = parsed.sessionId || sessionId
      sessionFile = join(sessionDir, `pi-${sessionId}-${clients.length}.jsonl`)
      // Deliberately do NOT create the file: real Pi creates it on first append.
    }

    const client = makeFakeClient(init, sessionFile)
    client.state = {
      sessionId: options.nativeSessionIdOverride ?? sessionId,
      sessionFile,
    }
    client.prompt = async (text, opts) => {
      client.calls.prompt.push({ text, opts })
      if (options.promptError) throw options.promptError
      if (!existsSync(sessionFile)) writeNativeFile(sessionFile, [], sessionId)
      const userId = `s4u${++entrySeq}`
      const assistantId = `s4a${++entrySeq}`
      appendNative(sessionFile, [
        messageEntry(userId, parentId, 'user', [{ type: 'text', text: text || `user-${entrySeq}` }]),
        messageEntry(assistantId, userId, 'assistant', [
          { type: 'text', text: options.assistantText || `assistant-reply-${Math.ceil(entrySeq / 2)}` },
        ]),
      ])
      parentId = assistantId
      client.running = false
      return { disposition: 'handled' }
    }
    spawns.push({ args: [...args], ...parsed, sessionId, sessionFile })
    clients.push(client)
    return client
  }
  return { spawns, clients }
}

test('empty cold session uses --session-id, then validated --session realpath after persistence', async (t) => {
  const h = await harness(t, {
    config: { workerIdleMs: 1, workerReapIntervalMs: 0 },
    buildPiSpawnSpec: sessionAwareSpawnSpec,
  })
  const id = 'fixtureSession9'
  const sem = installSemanticPiFactory(h)

  await startSession(h, { session_id: id })

  // First spawn: empty session -> --session-id and no --session flag.
  assert.equal(sem.spawns[0].mode, 'session-id')
  assert.ok(sem.spawns[0].args.includes('--session-id'))
  assert.ok(!sem.spawns[0].args.includes('--session'))
  assert.equal(sem.clients[0].state.sessionId, id)
  const firstProspective = sem.clients[0].sessionFile
  assert.equal(existsSync(firstProspective), false, 'Pi must not create the JSONL before the first append')

  // Idle reap retires the worker; the prospective file is still absent.
  await new Promise((r) => setTimeout(r, 5))
  await h.companion.getPool().reap()
  await until('first worker reaped from live', () => h.companion.getLive(id) === null)
  assert.equal(existsSync(firstProspective), false)

  // First message triggers cold recovery while the file is still empty.
  await h.companion.driver.send({ session_id: id, text: 'first question' })
  assert.equal(sem.spawns.length, 2)
  const recovery = sem.spawns[1]
  assert.equal(recovery.mode, 'session-id', 'empty recovery must keep using --session-id')
  assert.ok(!recovery.args.includes('--session'), 'a nonexistent path must never be passed as --session')
  assert.equal(sem.clients[1].state.sessionId, id)

  const persistedFile = recovery.sessionFile
  assert.ok(existsSync(persistedFile), 'the first append must create the JSONL')
  const headerLine = readFileSync(persistedFile, 'utf8').split('\n')[0]
  const header = JSON.parse(headerLine)
  assert.equal(header.type, 'session')
  assert.equal(header.id, id, 'the JSONL header must bind to the companion session id')

  await until('first turn projects user and assistant items', async () => {
    const page = await h.companion.items({ session_id: id })
    const texts = JSON.stringify(page.items || [])
    return texts.includes('first question') && texts.includes('assistant-reply-1')
  })
  const page1 = await h.companion.items({ session_id: id })
  assert.ok(page1.items.some((i) => i.role === 'user' && i.text === 'first question'))
  assert.ok(page1.items.some((i) => i.role === 'assistant' && i.text === 'assistant-reply-1'))

  // Reap again; the file is now persisted and header-valid.
  await new Promise((r) => setTimeout(r, 5))
  await h.companion.getPool().reap()
  await until('second worker reaped from live', () => h.companion.getLive(id) === null)

  // Second turn recovery must pass the validated canonical realpath via --session.
  await h.companion.driver.send({ session_id: id, text: 'second question' })
  assert.equal(sem.spawns.length, 3)
  const persistedSpawn = sem.spawns[2]
  assert.equal(persistedSpawn.mode, 'session')
  assert.ok(persistedSpawn.args.includes('--session'))
  assert.ok(!persistedSpawn.args.includes('--session-id'))
  assert.equal(persistedSpawn.sessionFile, realpathSync(persistedFile))
  assert.equal(sem.clients[2].state.sessionId, id)

  const page2 = await h.companion.items({ session_id: id })
  const blob = JSON.stringify(page2.items)
  assert.ok(blob.includes('first question'), 'second recovery must retain turn 1 history')
  assert.ok(blob.includes('second question'))
  assert.ok(blob.includes('assistant-reply-1'))
  assert.ok(blob.includes('assistant-reply-2'))
  assert.equal(sem.clients[2].calls.prompt.length, 1)
})

test('a mismatched native sessionId is rejected bad_request before the store commit', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: sessionAwareSpawnSpec })
  const id = 'fixtureSession9bad'
  const sem = installSemanticPiFactory(h, { nativeSessionIdOverride: 'random-other-uuid' })

  await assert.rejects(
    h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/alpha' }),
    (e) => e.code === 'bad_request' && /native sessionId mismatch/.test(e.message),
  )
  // The spawn happened (the mismatch is only knowable after handshake), but no
  // prompt and no committed row may exist.
  assert.equal(sem.spawns.length, 1)
  assert.equal(sem.clients[0].calls.prompt.length, 0)
  assert.equal(h.companion.store.get(id), null)
})

test('non-empty epoch never falls back to a retired live generation; abort after fetch is forbidden', async (t) => {
  const h = await harness(t, { tools: [{ name: 'bash', readOnly: false }] })
  const id = 'fixtureSession4'
  await startSession(h, { session_id: id })
  const epoch = h.companion.getLive(id).epoch

  // Gate the epoch-1 catalog fetch.
  let fetchEntered = false
  const fetchGate = deferredGate()
  h.deps.fetchTools = async () => {
    fetchEntered = true
    await fetchGate.promise
    return [{ name: 'bash', readOnly: false }]
  }

  const callP = h.companion.bridgeCallTool(
    { session_id: id, name: 'bash', arguments: { command: 'ls' } },
    { epoch },
  )
  await until('epoch-1 catalog fetch in flight', () => fetchEntered === true)

  // The epoch-1 worker retires and its live slot is deleted while the call is
  // still waiting on the catalog.
  const oldLive = h.companion.getLive(id)
  await h.companion.getPool().discard(oldLive.worker)
  assert.equal(h.companion.getLive(id), null)

  // An epoch-2 generation registers pending meta but has not committed.
  let factoryEntered = false
  const factoryGate = deferredGate()
  const origFactory = h.deps.createPiRpcClient
  h.deps.createPiRpcClient = async (init) => {
    factoryEntered = true
    await factoryGate.promise
    return origFactory(init)
  }
  const start2P = h.companion.driver.start({ session_id: id, cwd: h.dir, readonly: true })
  await until('epoch-2 factory entered', () => factoryEntered === true)

  // Strict exact-epoch lookup: epoch 1 resolves to nothing even though the
  // durable store row still exists.
  assert.equal(h.companion.getSessionMeta(id, epoch), null)
  assert.equal(h.companion.getSessionMeta(id, epoch + 1000), null)

  fetchGate.resolve()
  await assert.rejects(callP, (e) => e.code === 'forbidden')
  assert.equal(h.n.toolCalls.length, 0, 'retired epoch must never reach rt.callTool')

  factoryGate.resolve()
  await start2P

  // Abort signal landing after the catalog fetch is an independent fence.
  const id2 = 'fixtureSession4abort'
  await startSession(h, { session_id: id2 })
  const epoch2 = h.companion.getLive(id2).epoch
  const controller = new AbortController()
  controller.abort()
  await assert.rejects(
    h.companion.bridgeCallTool(
      { session_id: id2, name: 'bash', arguments: {} },
      { epoch: epoch2, signal: controller.signal },
    ),
    (e) => e.code === 'forbidden' && /cancelled after revocation/.test(e.message),
  )
  assert.equal(h.n.toolCalls.length, 0)
  await assert.rejects(
    h.companion.bridgeTools({ session_id: id2 }, { epoch: epoch2, signal: controller.signal }),
    (e) => e.code === 'forbidden',
  )
  assert.equal(h.n.toolCalls.length, 0)
})

test('close during setModel aborts start as conversation_retired with zero prompts and closed tombstone', async (t) => {
  const h = await harness(t)
  const id = 'fixtureSession6'
  await startSession(h, { session_id: id, model: 'acme/alpha' })
  const client = clientFor(h, id)

  let entered = false
  const gate = deferredGate()
  client.setModel = async (provider, modelId) => {
    entered = true
    client.calls.setModel.push([provider, modelId])
    await gate.promise
  }

  // Warm restart with a model change reaches the gated setModel RPC.
  const startP = h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta' })
  await until('setModel suspended', () => entered === true)

  // close() publishes the generation bump + closed tombstone before locking.
  const closeP = h.companion.driver.close({ session_id: id })
  gate.resolve()

  await assert.rejects(startP, (e) => e.code === 'conversation_retired')
  await closeP

  assert.equal(client.calls.prompt.length, 0, 'a retired start must never dispatch the first prompt')
  assert.equal(h.companion.store.get(id)?.closed, true, 'the closed tombstone must survive the failed start')
  await until('retired worker stopped', () => client.calls.stop >= 1)
})

test('>256KiB blank padding plus forged header fails inspect, projection and recovery', async (t) => {
  const h = await harness(t)
  const id = 'fixtureSession7'
  const sdir = h.companion.store.sessionDir(id)
  const forged = join(sdir, 'forged.jsonl')
  // ~260KiB of whitespace-only lines, then a header bound to another id.
  const padding = `${' '.repeat(1024)}\n`.repeat(260)
  writeFileSync(forged, `${padding}{"type":"session","id":"other-id"}\n`)

  assert.throws(
    () => h.companion.store.inspectSessionFile(id, forged),
    (e) => e.code === 'bad_request' && /exceeded budget/.test(e.message),
  )
  assert.throws(
    () => h.companion.store.resolveSafeSessionFile(id, forged),
    (e) => e.code === 'bad_request',
  )

  // A non-empty whitespace-only file with no header is an invalid header.
  const blank = join(sdir, 'blank.jsonl')
  writeFileSync(blank, `${'   \n'.repeat(20)}\n`)
  assert.throws(
    () => h.companion.store.inspectSessionFile(id, blank),
    (e) => e.code === 'bad_request' && /invalid session jsonl header/.test(e.message),
  )

  // A zero-byte file is classified 'empty' (not persisted): real Pi would
  // re-mint a random UUID through --session, so the driver must use --session-id.
  const empty = join(sdir, 'empty.jsonl')
  writeFileSync(empty, '')
  const emptyInspection = h.companion.store.inspectSessionFile(id, empty)
  assert.equal(emptyInspection.kind, 'empty')
  assert.equal(emptyInspection.persisted, false)
  assert.equal(emptyInspection.path, realpathSync(empty))
  // Compatibility wrapper still surfaces the canonical path for callers that
  // only need a string; projection/driver gate on persisted === true.
  assert.equal(h.companion.store.resolveSafeSessionFile(id, empty), realpathSync(empty))

  // A committed row pointing at the forged file projects to an empty view.
  h.companion.store.create({ id, nativeSessionFile: forged })
  const page = await h.companion.projector.items({ session_id: id })
  assert.deepEqual(page.items, [])

  // Recovery through send is rejected before any spawn/spec construction.
  await assert.rejects(
    h.companion.driver.send({ session_id: id, text: 'hello' }),
    (e) => e.code === 'bad_request',
  )
  assert.equal(h.clients.length, 0)
  assert.equal(h.spawnInputs.length, 0)
})

test('lstat EACCES fails closed, rejects recovery and never passes the raw path to Pi', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: sessionAwareSpawnSpec })
  const id = 'fixtureSession8'
  const sdir = h.companion.store.sessionDir(id)
  const target = join(sdir, 'denied.jsonl')
  writeFileSync(target, `${JSON.stringify({ type: 'session', version: 3, id })}\n`)

  const origLstat = fs.lstatSync
  fs.lstatSync = (p, ...rest) => {
    if (typeof p === 'string' && resolve(p) === resolve(target)) {
      const err = new Error('EACCES: permission denied')
      err.code = 'EACCES'
      throw err
    }
    return origLstat(p, ...rest)
  }
  try {
    assert.throws(
      () => h.companion.store.inspectSessionFile(id, target),
      (e) => e.code === 'bad_request' && /invalid session file/.test(e.message),
    )

    h.companion.store.create({ id, nativeSessionFile: target })
    await assert.rejects(
      h.companion.driver.send({ session_id: id, text: 'hello' }),
      (e) => e.code === 'bad_request',
    )
    assert.equal(h.clients.length, 0, 'EACCES must yield zero Pi spawns')
    assert.equal(h.spawnSpecs.length, 0, 'the raw path must never reach the spawn spec builder')
  } finally {
    fs.lstatSync = origLstat
  }
})

// ---------------------------------------------------------------------------
// Authorization rechecks around the catalog fetch and epoch metadata.
// ---------------------------------------------------------------------------

test('authorize shell re-checks abort and epoch meta after the catalog fetch', async (t) => {
  const h = await harness(t, { tools: [{ name: 'bash', readOnly: false }] })
  const id = 'authorize-abort-epoch'
  await startSession(h, { session_id: id })
  const epoch = h.companion.getLive(id).epoch
  const shellInput = { command: 'ls -la' }

  // Happy path: unchanged meta still reaches the default-mode confirmation.
  const baseline = await h.companion.authorize(
    { session_id: id, tool_name: 'bash', tool_input: shellInput },
    { epoch },
  )
  assert.equal(baseline.allow, false)
  assert.equal(baseline.needConfirm, true)

  // Gate the catalog fetch.
  let entered = false
  const gate = deferredGate()
  h.deps.fetchTools = async () => {
    entered = true
    await gate.promise
    return [{ name: 'bash', readOnly: false }]
  }

  // (a) Abort lands while fetch is in flight -> revoked, no confirmation.
  const abortCtl = new AbortController()
  const abortP = h.companion.authorize(
    { session_id: id, tool_name: 'bash', tool_input: shellInput },
    { epoch, signal: abortCtl.signal },
  )
  await until('authorize catalog fetch in flight', () => entered === true)
  abortCtl.abort()
  gate.resolve()
  const abortDecision = await abortP
  assert.equal(abortDecision.allow, false)
  assert.equal(abortDecision.code, 'revoked')
  assert.equal(h.n.toolCalls.length, 0)

  // (b) The epoch worker retires during fetch -> epoch meta is null now.
  entered = false
  const gate2 = deferredGate()
  h.deps.fetchTools = async () => {
    entered = true
    await gate2.promise
    return [{ name: 'bash', readOnly: false }]
  }
  const retireP = h.companion.authorize(
    { session_id: id, tool_name: 'bash', tool_input: shellInput },
    { epoch },
  )
  await until('second authorize fetch in flight', () => entered === true)
  const oldLive = h.companion.getLive(id)
  await h.companion.getPool().discard(oldLive.worker)
  assert.equal(h.companion.getLive(id), null)
  gate2.resolve()
  const retireDecision = await retireP
  assert.equal(retireDecision.allow, false)
  assert.equal(retireDecision.code, 'authorization_changed')
  assert.equal(h.n.toolCalls.length, 0)

  // (c) Permission mode flips during fetch -> mismatch denies.
  const id2 = 'authorize-mode-abort-epoch'
  await startSession(h, { session_id: id2 })
  const epoch2 = h.companion.getLive(id2).epoch
  let entered3 = false
  const gate3 = deferredGate()
  h.deps.fetchTools = async () => {
    entered3 = true
    await gate3.promise
    return [{ name: 'bash', readOnly: false }]
  }
  const modeP = h.companion.authorize(
    { session_id: id2, tool_name: 'bash', tool_input: shellInput },
    { epoch: epoch2 },
  )
  await until('mode-case fetch in flight', () => entered3 === true)
  h.companion.store.update(id2, { permissionMode: 'bypassPermissions' })
  gate3.resolve()
  const modeDecision = await modeP
  assert.equal(modeDecision.allow, false)
  assert.equal(modeDecision.code, 'authorization_changed')
  assert.equal(h.n.toolCalls.length, 0)
})

test('an existing zero-byte file is classified empty and spawns --session-id only', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: sessionAwareSpawnSpec })
  const id = 'zero-byte-session-file'
  const sem = installSemanticPiFactory(h)
  const sdir = h.companion.store.sessionDir(id)
  const zero = join(sdir, 'zero-byte.jsonl')
  writeFileSync(zero, '')

  // A committed row already points at the zero-byte file (crash/partial write).
  h.companion.store.create({ id, nativeSessionFile: zero })

  const inspection = h.companion.store.inspectSessionFile(id, zero)
  assert.equal(inspection.kind, 'empty')
  assert.equal(inspection.persisted, false)
  assert.equal(inspection.path, realpathSync(zero))

  await h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/alpha' })

  assert.equal(sem.spawns.length, 1)
  assert.equal(sem.spawns[0].mode, 'session-id')
  assert.ok(sem.spawns[0].args.includes('--session-id'))
  assert.ok(!sem.spawns[0].args.includes('--session'), 'a 0-byte file must never be passed via --session (Pi would re-mint UUID)')
  assert.equal(sem.spawns[0].sessionId, id)

  // The old zero-byte path must not be committed as the bound file; the
  // semantic client reports its own deferred path, which is still empty.
  assert.notEqual(h.companion.store.get(id).nativeSessionFile, realpathSync(zero))
  const page = await h.companion.items({ session_id: id })
  assert.deepEqual(page.items, [], 'an empty/unpersisted file must project no history')
})

test('close during predictSandboxed, steer lease wait and modes probe all retire', async (t) => {
  // Close during start(): suspended in the readonly bwrap probe before spawn.
  {
    const h = await harness(t)
    const id = 'close-during-start-probe'
    let probeEntered = false
    const probeGate = deferredGate()
    h.deps.probeBwrap = async () => {
      probeEntered = true
      await probeGate.promise
      return { ok: true }
    }
    const startP = h.companion.driver.start({ session_id: id, cwd: h.dir, readonly: true })
    await until('start predictSandboxed probe entered', () => probeEntered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    probeGate.resolve()
    await assert.rejects(startP, (e) => e.code === 'conversation_retired')
    await closeP.catch(() => {})
    assert.equal(h.clients.length, 0, 'no Pi client may be spawned after the probe race')
    assert.equal(h.spawnSpecs.length, 0, 'buildSpawnForSession must not run')
    assert.equal(h.companion.store.get(id)?.closed, true)
  }

  // Close during modes(): suspended in the probe before store.update/setModel.
  {
    const h = await harness(t)
    const id = 'close-during-modes-probe'
    await h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/alpha', readonly: true })
    const client = clientFor(h, id)
    const modelBefore = h.companion.store.get(id).model

    let probeEntered = false
    const probeGate = deferredGate()
    h.deps.probeBwrap = async () => {
      probeEntered = true
      await probeGate.promise
      return { ok: true }
    }
    const modesP = h.companion.driver.modes({ session_id: id, model: 'acme/beta' })
    await until('modes predictSandboxed probe entered', () => probeEntered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    probeGate.resolve()
    await assert.rejects(modesP, (e) => e.code === 'conversation_retired')
    await closeP.catch(() => {})
    assert.equal(h.companion.store.get(id).model, modelBefore, 'the model patch must not be persisted after close')
    assert.equal(client.calls.setModel.length, 0, 'setModel must not be issued after the probe race')
    assert.equal(h.companion.store.get(id)?.closed, true)
  }

  // Close during a busy steer: suspended while acquiring the worker lease.
  {
    const h = await harness(t)
    const id = 'close-during-steer-probe'
    await startSession(h, { session_id: id })
    const client = clientFor(h, id)
    client.running = true
    h.companion.getLive(id).running = true

    const pool = h.companion.getPool()
    const origAcquire = pool.acquire.bind(pool)
    let acquireEntered = false
    const acquireGate = deferredGate()
    pool.acquire = async (st) => {
      acquireEntered = true
      const worker = await origAcquire(st)
      await acquireGate.promise
      return worker
    }

    const sendP = h.companion.driver.send({ session_id: id, text: 'keep going' })
    await until('steer lease acquire entered', () => acquireEntered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    acquireGate.resolve()
    await assert.rejects(sendP, (e) => e.code === 'conversation_retired')
    await closeP.catch(() => {})
    assert.equal(client.calls.steer.length, 0, 'a steer must never be delivered to a closed conversation')
    assert.equal(h.companion.store.get(id)?.closed, true)
  }
})

// ===========================================================================
// Unified post-catalog fence for bridge paths and identity handoff.
// ===========================================================================

// ---- one unified post-catalog fence for every bridge path ------------

test('same-generation bypass->default tightening fences all three in-flight bridge calls', async (t) => {
  const h = await harness(t, { tools: [{ name: 'x', readOnly: true }] })
  const id = 'fixtureSession11'
  await startSession(h, { session_id: id, permission_mode: 'bypassPermissions' })
  const epoch = h.companion.getLive(id).epoch
  assert.equal(h.companion.store.get(id).permissionMode, 'bypassPermissions')

  // One shared gate holds ALL three catalog fetches open so every call has
  // captured the bypass row before the tightening lands.
  let inflight = 0
  let releaseFetch
  const fetchGate = new Promise((resolve) => { releaseFetch = resolve })
  h.deps.fetchTools = async () => {
    inflight += 1
    await fetchGate
    return [{ name: 'x', readOnly: true }]
  }

  const authorizeP = h.companion.authorize(
    { session_id: id, tool_name: 'bash', tool_input: { command: 'ls -la' } },
    { epoch },
  )
  const toolsP = h.bridgeHandlers['bridge.tools']({ session_id: id }, { epoch })
  const callP = h.companion.bridgeCallTool({ session_id: id, name: 'x' }, { epoch })

  await until('all three catalog fetches in flight', () => inflight === 3)

  // Same generation tightening: bypass -> default. No new start, no epoch
  // bump — this is the TOCTOU window the unified recheck must close.
  h.companion.store.update(id, { permissionMode: 'default' })
  releaseFetch()

  const decision = await authorizeP
  assert.equal(decision.allow, false)
  assert.equal(decision.code, 'authorization_changed')
  await assert.rejects(toolsP, (e) => e.code === 'forbidden')
  await assert.rejects(callP, (e) => e.code === 'forbidden')
  assert.equal(h.n.toolCalls.length, 0, 'mcp.call must never fire after the tightening')
  assert.equal(h.companion.getLive(id).epoch, epoch, 'the tightening must not mint a new epoch')
})

// ---- every await boundary re-proves generation/retirement -----------

test('modes queued behind a slow pool create retires with zero RPCs and no model rewrite', async (t) => {
  const h = await harness(t, { config: { workerLimit: 2 } })
  const id = 'fixtureSession12'
  await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
  const clientA = clientFor(h, id)
  const modelBefore = h.companion.store.get(id).model

  // Gate B's create: pool admission is a single serial tail, so B's slow
  // create occupies it and A's later acquire queues behind it.
  const origFactory = h.deps.createPiRpcClient
  const createGate = deferredGate()
  let gateNextCreate = true
  let bCreateEntered = false
  h.deps.createPiRpcClient = async (init) => {
    if (gateNextCreate) {
      gateNextCreate = false
      bCreateEntered = true
      await createGate.promise
    }
    return origFactory(init)
  }

  const bStartP = startSession(h, { session_id: 'fixtureSession12-b' })
  await until('B create occupies the serial admission tail', () => bCreateEntered === true)

  // Observe A's modes entering pool.acquire (queued on the tail).
  const pool = h.companion.getPool()
  const origAcquire = pool.acquire.bind(pool)
  let aAcquireEntered = false
  pool.acquire = async (st) => {
    if (st?.id === id) aAcquireEntered = true
    return origAcquire(st)
  }

  const modesP = h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' })
  await until('A modes is blocked in pool acquire', () => aAcquireEntered === true)

  // close publishes generation bump + closed tombstone before taking the lock.
  const closeP = h.companion.driver.close({ session_id: id })
  createGate.resolve()

  await assert.rejects(modesP, (e) => e.code === 'conversation_retired')
  await bStartP
  await closeP.catch(() => {})

  assert.equal(clientA.calls.setModel.length, 0, 'no setModel may be issued after the lease queue race')
  assert.equal(clientA.calls.setThinkingLevel.length, 0, 'no setThinkingLevel may be issued')
  assert.equal(h.companion.store.get(id).model, modelBefore, 'the deferred model patch must not be persisted')
  assert.equal(h.companion.store.get(id).closed, true)
})

test('close during modes or hot-start setModel blocks setThinkingLevel, rollback and commit', async (t) => {
  // Case 1: modes switch suspended inside the forward setModel.
  {
    const h = await harness(t)
    const id = 'fixtureSession14'
    await startSession(h, { session_id: id, model: 'acme/alpha' })
    const client = clientFor(h, id)
    const modelBefore = h.companion.store.get(id).model

    let entered = false
    const gate = deferredGate()
    client.setModel = async (provider, modelId) => {
      entered = true
      client.calls.setModel.push([provider, modelId])
      await gate.promise
    }

    const modesP = h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' })
    await until('modes setModel in flight', () => entered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    gate.resolve()

    await assert.rejects(modesP, (e) => e.code === 'conversation_retired')
    await closeP.catch(() => {})
    assert.equal(client.calls.setThinkingLevel.length, 0)
    assert.equal(client.calls.setModel.length, 1, 'retirement must suppress the rollback setModel')
    assert.equal(h.companion.store.get(id).model, modelBefore)
    assert.equal(h.companion.store.get(id).closed, true)
  }

  // Case 2: hot-restart start suspended inside its forward setModel.
  {
    const h = await harness(t)
    const id = 'fixtureSession15'
    await startSession(h, { session_id: id, model: 'acme/alpha' })
    const client = clientFor(h, id)

    let entered = false
    const gate = deferredGate()
    client.setModel = async (provider, modelId) => {
      entered = true
      client.calls.setModel.push([provider, modelId])
      await gate.promise
    }

    const startP = h.companion.driver.start(
      { session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' },
      undefined,
      {},
    )
    await until('hot-start setModel in flight', () => entered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    gate.resolve()

    await assert.rejects(startP, (e) => e.code === 'conversation_retired')
    await closeP.catch(() => {})
    assert.equal(client.calls.setThinkingLevel.length, 0)
    assert.equal(client.calls.setModel.length, 1, 'retirement must suppress the start rollback setModel')
    assert.equal(h.companion.store.get(id).closed, true)
  }
})

test('rename on an already closed session throws and never calls setSessionName', async (t) => {
  const h = await harness(t)
  const id = 'fixtureSession16'
  await startSession(h, { session_id: id })
  const client = clientFor(h, id)
  await h.companion.driver.close({ session_id: id })

  await assert.rejects(
    h.companion.driver.rename({ session_id: id, title: 'newname' }),
    (e) => e.code === 'conversation_retired',
  )
  assert.equal(client.calls.setSessionName.length, 0)
})

// ---- retain the unreadable binding, isolate the marker, recheck --------

test('EACCES startup retains path + marker, projects empty, blocks send, then recovers after repair', async (t) => {
  const h = await harness(t, { buildPiSpawnSpec: sessionAwareSpawnSpec })
  const id = 'fixtureSession17'
  // Stop the first instance so the seeded index is loaded by a fresh one.
  await h.companion.stop()

  const sdir = join(h.dir, 'sessions', id)
  mkdirSync(sdir, { recursive: true, mode: 0o700 })
  const histFile = join(sdir, 'history.jsonl')
  writeNativeFile(histFile, [
    messageEntry('h1', null, 'user', [{ type: 'text', text: 'secret-history-marker' }]),
    messageEntry('h2', 'h1', 'assistant', [{ type: 'text', text: 'secret-reply-marker' }]),
  ], id)
  const histBefore = readFileSync(histFile, 'utf8')
  writeFileSync(
    join(h.dir, 'sessions.json'),
    JSON.stringify([{ id, model: 'acme/alpha', permissionMode: 'default', nativeSessionFile: histFile }]),
    { mode: 0o600 },
  )

  const sem = installSemanticPiFactory(h)

  const origLstat = fs.lstatSync
  fs.lstatSync = (p, ...rest) => {
    if (typeof p === 'string' && resolve(p) === resolve(histFile)) {
      const err = new Error('EACCES: permission denied')
      err.code = 'EACCES'
      throw err
    }
    return origLstat(p, ...rest)
  }

  let companion2
  try {
    companion2 = createPiCompanion(
      {
        dataDir: h.dir,
        socketPath: h.n.path,
        launcherModels: MODELS,
        defaultModel: 'acme/alpha',
        providerConfig: { $schema: 'models', providers: {} },
        log: () => {},
      },
      h.deps,
    )
    t.after(async () => { await companion2.stop().catch(() => {}) })
    await h.n.ready

    // Startup load kept the original path and recorded an isolated marker.
    const row = companion2.store.get(id)
    assert.equal(row.nativeSessionFile, histFile, 'the bad path must never be cleared')
    assert.match(row.nativeSessionFileError || '', /EACCES|permission denied/)

    // The marker survives the startup persist round-trip.
    const reloaded = createSessionStore({ dataDir: h.dir })
    assert.equal(reloaded.get(id).nativeSessionFile, histFile)
    assert.match(reloaded.get(id).nativeSessionFileError || '', /EACCES|permission denied/)

    // Projection fails closed to an empty view.
    const view = companion2.projector.viewOf(id)
    assert.equal(view.entries.length, 0)

    // Recovery send is rejected before spawn; no new file is created.
    await assert.rejects(
      companion2.driver.send({ session_id: id, text: 'please recover' }),
      (e) => e.code === 'bad_request',
    )
    assert.equal(sem.spawns.length, 0, 'EACCES must yield zero spawns')
    assert.deepEqual(readdirSync(sdir).filter((n) => n.endsWith('.jsonl')), ['history.jsonl'])
    assert.equal(readFileSync(histFile, 'utf8'), histBefore, 'the on-disk history must not be emptied')
  } finally {
    fs.lstatSync = origLstat
  }

  // Permission repaired: send now re-inspects, spawns via --session and the
  // commit clears the error marker while preserving the original history.
  await companion2.driver.send({ session_id: id, text: 'after-repair' })
  assert.equal(companion2.store.get(id).nativeSessionFileError, undefined)
  assert.equal(sem.spawns.length, 1)
  assert.equal(sem.spawns[0].mode, 'session')
  assert.ok(sem.spawns[0].args.includes('--session'))

  // The semantic factory opens the repaired turn as a new root, so the seeded
  // history may sit on an orphan branch; the full entry log still contains it.
  await until('recovered history projects', async () => {
    const serialized = JSON.stringify(companion2.projector.viewOf(id).entries)
    return serialized.includes('secret-history-marker')
      && serialized.includes('after-repair')
  })
  const serialized = JSON.stringify(companion2.projector.viewOf(id).entries)
  assert.ok(serialized.includes('secret-history-marker'))
  assert.ok(serialized.includes('after-repair'))

  await companion2.stop().catch(() => {})
})

test('oversized/valid-header dirt and empty index pointer reject restart send/start with zero spawns', async (t) => {
  const h = await harness(t)
  await h.companion.stop()

  const buildDirtyDir = (id) => {
    const sdir = join(h.dir, 'sessions', id)
    mkdirSync(sdir, { recursive: true, mode: 0o700 })
    // >256KiB of whitespace-only lines: the bounded scan exhausts its budget.
    const blankBig = join(sdir, 'blank-big.jsonl')
    writeFileSync(blankBig, `${' '.repeat(1024)}\n`.repeat(260), { mode: 0o600 })
    // A same-id legal header as the first line followed by >256KiB of body:
    // inspection succeeds as persisted, which is exactly what findById would
    // rediscover for an empty-session creation.
    const validHuge = join(sdir, 'valid-huge.jsonl')
    writeFileSync(
      validHuge,
      `${JSON.stringify({ type: 'session', version: 3, id })}\n${'x'.repeat(1000)}\n`.repeat(300),
      { mode: 0o600 },
    )
    return { sdir, blankBig, validHuge }
  }

  const idx = buildDirtyDir('fixtureSession19')
  const empty = buildDirtyDir('fixtureSession18')
  writeFileSync(
    join(h.dir, 'sessions.json'),
    JSON.stringify([
      { id: 'fixtureSession19', nativeSessionFile: idx.blankBig },
      { id: 'fixtureSession18', nativeSessionFile: '' },
    ]),
    { mode: 0o600 },
  )

  const companion2 = createPiCompanion(
    {
      dataDir: h.dir,
      socketPath: h.n.path,
      launcherModels: MODELS,
      defaultModel: 'acme/alpha',
      providerConfig: { $schema: 'models', providers: {} },
      log: () => {},
    },
    h.deps,
  )
  t.after(async () => { await companion2.stop().catch(() => {}) })
  await h.n.ready

  // Index points at the oversized blank file: startup keeps the marker.
  assert.equal(companion2.store.get('fixtureSession19').nativeSessionFile, idx.blankBig)
  assert.match(companion2.store.get('fixtureSession19').nativeSessionFileError || '', /budget|header/)
  // Empty pointer: no marker, but the directory is dirty.
  assert.equal(companion2.store.get('fixtureSession18').nativeSessionFile, '')

  for (const id of ['fixtureSession19', 'fixtureSession18']) {
    await assert.rejects(
      companion2.driver.send({ session_id: id, text: 'hello' }),
      (e) => e.code === 'bad_request',
      `${id} send must be bad_request`,
    )
    await assert.rejects(
      companion2.driver.start({ session_id: id, cwd: h.dir }),
      (e) => e.code === 'bad_request',
      `${id} start must be bad_request`,
    )
  }

  assert.equal(h.clients.length, 0, 'all dirty-directory recoveries must spawn zero clients')
  assert.equal(h.spawnInputs.length, 0, 'no spawn spec may be built')
  assert.equal(h.spawnSpecs.length, 0)

  await companion2.stop().catch(() => {})
})

// ===========================================================================
// Atomic candidate commit and rollback retirement propagation.
// ===========================================================================

function spawnInputsFor(h, id) {
  return h.spawnInputs.filter((i) => i.sessionId === id)
}

// Arm the next Pi client creation to fail inside its handshake (start/get_state
// equivalent). Returns a disarm handle; the arm consumes itself once.
function armNextHandshakeFailure(h, message = 'get_state failed: worker exited before handshake') {
  const origFactory = h.deps.createPiRpcClient
  let armed = true
  h.deps.createPiRpcClient = async (init) => {
    const client = await origFactory(init)
    if (armed) {
      armed = false
      client.start = async () => {
        throw new Error(message)
      }
    }
    return client
  }
  return () => { armed = false }
}

test('rebuild init failure never commits the candidate config; later recovery uses alpha/medium/unlocked', async (t) => {
  const h = await harness(t)
  const id = 'fixtureSession23'
  await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
  const clientBefore = clientFor(h, id)
  assert.equal(h.companion.store.get(id).readonly, false)

  // The replacement worker fails its handshake (start/get_state failure).
  armNextHandshakeFailure(h)

  await assert.rejects(
    h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low', permission_mode: 'plan' }),
    (e) => e.code === 'start_failed',
  )

  // The durable row is byte-for-byte the previous configuration: no phantom
  // beta/low/plan/readonly commit.
  const row = h.companion.store.get(id)
  assert.equal(row.model, 'acme/alpha')
  assert.equal(row.effort, 'medium')
  assert.equal(row.permissionMode, 'default')
  assert.equal(row.readonly, false)
  assert.equal(row.enforceReadonly, false)
  assert.equal(row.closed, false)

  // The failed attempt was nevertheless constructed from the candidate config
  // (proves the new process path really used the in-memory patch).
  const failedAttempt = spawnInputsFor(h, id).at(-1)
  assert.equal(failedAttempt.modelId, 'beta')
  assert.equal(failedAttempt.thinking, 'low')
  assert.equal(failedAttempt.readonly, true)

  // A follow-up writable mode must not be blocked by a phantom readonly lock.
  const modesReply = await h.companion.driver.modes({ session_id: id, permission_mode: 'default' })
  assert.equal(modesReply.permission_mode, 'default')
  assert.equal(h.companion.store.get(id).readonly, false)

  // The next send cold-recovers from the untouched persisted row.
  await h.companion.driver.send({ session_id: id, text: 'hello after failed rebuild' })
  const recovered = spawnInputsFor(h, id).at(-1)
  assert.equal(recovered.modelId, 'alpha')
  assert.equal(recovered.thinking, 'medium')
  assert.equal(recovered.readonly, false)
  assert.equal(recovered.enforceReadonly, false)

  // The original healthy client was torn down by the rebuild; the recovered
  // session runs a fresh client that actually received the prompt.
  const live = h.companion.getLive(id)
  assert.ok(live && live.client)
  assert.notEqual(live.client, clientBefore)
  assert.equal(live.client.calls.prompt.length, 1)
})

test('spawn-spec construction failure and unburned bootstrap both preserve the old row', async (t) => {
  // Scenario 1: buildPiSpawnSpec throws while constructing the candidate spec.
  {
    const h = await harness(t, {
      buildPiSpawnSpec: (input) => {
        if (input.modelId === 'beta') throw new Error('spawn spec construction boom')
        return readonlyAwareSpawnSpec(input)
      },
    })
    const id = 'fixtureSession27'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })

    await assert.rejects(
      h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low', permission_mode: 'plan' }),
      (e) => e.code === 'start_failed' && /spawn spec construction failed/.test(e.message),
    )
    const row = h.companion.store.get(id)
    assert.equal(row.model, 'acme/alpha')
    assert.equal(row.effort, 'medium')
    assert.equal(row.permissionMode, 'default')
    assert.equal(row.readonly, false)
    assert.equal(h.clients.length, 1, 'spec failure must not create a second client')
  }

  // Scenario 2: the new worker never burns its epoch bootstrap file.
  {
    const h = await harness(t, { config: { verifyBootstrapBurned: true } })
    const id = 'fixtureSession20'
    const agentDir = join(h.dir, 'agents', id)
    const origFactory = h.deps.createPiRpcClient
    let burnFirst = true
    h.deps.createPiRpcClient = async (init) => {
      const client = await origFactory(init)
      if (burnFirst) {
        burnFirst = false
        const origStart = client.start.bind(client)
        client.start = async () => {
          await origStart()
          const burned = latestBridgeTokenFile(agentDir)
          if (burned) fs.unlinkSync(burned)
        }
      }
      return client
    }
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    assert.equal(burnFirst, false)

    await assert.rejects(
      h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low', permission_mode: 'plan' }),
      (e) => e.code === 'start_failed' && /not consumed by worker/.test(e.message),
    )
    const row = h.companion.store.get(id)
    assert.equal(row.model, 'acme/alpha')
    assert.equal(row.effort, 'medium')
    assert.equal(row.permissionMode, 'default')
    assert.equal(row.readonly, false)
    assertNoBridgeTokenFiles(agentDir)
  }
})

test('a failed rebuild on an already-readonly session never releases the lock', async (t) => {
  const h = await harness(t)
  const id = 'fixtureSession24'
  // Default harness spec sandboxes only enforceReadonly, so a soft plan session
  // binds sandboxed:false while the predicted candidate binds sandboxed:true;
  // the model-only modes call therefore forces a binding rebuild.
  await startSession(h, { session_id: id, permission_mode: 'plan', model: 'acme/alpha', effort: 'medium' })
  assert.equal(h.companion.store.get(id).readonly, true)
  assert.equal(h.companion.store.get(id).permissionMode, 'plan')

  armNextHandshakeFailure(h)

  await assert.rejects(
    h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' }),
    (e) => e.code === 'start_failed',
  )

  const row = h.companion.store.get(id)
  assert.equal(row.readonly, true, 'the pre-existing readonly lock must survive a failed rebuild')
  assert.equal(row.permissionMode, 'plan')
  assert.equal(row.model, 'acme/alpha', 'model must not be rewritten on failure')
  assert.equal(row.effort, 'medium')

  // Recovery still launches readonly from the preserved lock.
  await h.companion.driver.send({ session_id: id, text: 'still locked' })
  const recovered = spawnInputsFor(h, id).at(-1)
  assert.equal(recovered.readonly, true)
  assert.equal(recovered.modelId, 'alpha')
  assert.equal(recovered.thinking, 'medium')
})

test('cold plan+model switch fails without an early commit and succeeds with one candidate spawn', async (t) => {
  // Failure variant: cold row, candidate rebuild fails handshake -> no commit.
  {
    const h = await harness(t)
    const id = 'fixtureSession21'
    h.companion.store.create({
      id,
      cwd: h.dir,
      model: 'acme/alpha',
      effort: 'medium',
      permissionMode: 'default',
      readonly: false,
    })
    assert.equal(h.companion.getLive(id), null)
    armNextHandshakeFailure(h)

    await assert.rejects(
      h.companion.driver.modes({ session_id: id, permission_mode: 'plan', model: 'acme/beta', effort: 'low' }),
      (e) => e.code === 'start_failed',
    )
    const row = h.companion.store.get(id)
    assert.equal(row.model, 'acme/alpha')
    assert.equal(row.effort, 'medium')
    assert.equal(row.permissionMode, 'default')
    assert.equal(row.readonly, false)
    // The replacement client was constructed but its handshake failed and it
    // was stopped/reclaimed; no live session survives.
    assert.equal(h.clients.length, 1)
    assert.ok(h.clients[0].calls.stop >= 1)
    assert.equal(h.companion.getLive(id), null)
  }

  // Success variant: exactly one spawn built from the candidate config and a
  // single atomic commit lands plan/readonly/beta/low together.
  {
    const coldInputs = []
    const h = await harness(t, {
      buildPiSpawnSpec: (input) => {
        coldInputs.push(input)
        return readonlyAwareSpawnSpec(input)
      },
    })
    const id = 'fixtureSession22'
    h.companion.store.create({
      id,
      cwd: h.dir,
      model: 'acme/alpha',
      effort: 'medium',
      permissionMode: 'default',
      readonly: false,
    })

    const result = await h.companion.driver.modes({
      session_id: id,
      permission_mode: 'plan',
      model: 'acme/beta',
      effort: 'low',
    })
    assert.equal(result.permission_mode, 'plan')

    assert.equal(coldInputs.length, 1, 'cold plan+model switch must spawn exactly once with target config')
    assert.equal(coldInputs[0].modelId, 'beta')
    assert.equal(coldInputs[0].thinking, 'low')
    assert.equal(coldInputs[0].readonly, true)

    const row = h.companion.store.get(id)
    assert.equal(row.model, 'acme/beta')
    assert.equal(row.effort, 'low')
    assert.equal(row.permissionMode, 'plan')
    assert.equal(row.readonly, true)
    assert.equal(row.closed, false)
    assert.ok(h.companion.getLive(id), 'the rebuilt session must be live')
  }
})

test('performSend bindingChanged rebuild commits only after candidate handshake succeeds', async (t) => {
  // Failure: send-time default -> plan rebuild fails; patch is not persisted.
  {
    const h = await harness(t)
    const id = 'fixtureSession25'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    armNextHandshakeFailure(h)

    await assert.rejects(
      h.companion.driver.send({ session_id: id, text: 'switch to plan', permission_mode: 'plan' }),
      (e) => e.code === 'start_failed',
    )
    const row = h.companion.store.get(id)
    assert.equal(row.permissionMode, 'default')
    assert.equal(row.readonly, false)
    assert.equal(row.model, 'acme/alpha')

    // Recovery uses the original writable config.
    await h.companion.driver.send({ session_id: id, text: 'recover' })
    const recovered = spawnInputsFor(h, id).at(-1)
    assert.equal(recovered.modelId, 'alpha')
    assert.equal(recovered.readonly, false)
  }

  // Success: send-time plan flip rebuilds once with readonly candidate and
  // atomically persists the mode.
  {
    const sendInputs = []
    const h = await harness(t, {
      buildPiSpawnSpec: (input) => {
        sendInputs.push(input)
        return readonlyAwareSpawnSpec(input)
      },
    })
    const id = 'fixtureSession26'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })

    await h.companion.driver.send({ session_id: id, text: 'now plan', permission_mode: 'plan' })
    assert.equal(sendInputs.length, 2, 'initial spawn + one binding rebuild')
    assert.equal(sendInputs.at(-1).readonly, true)
    assert.equal(h.companion.store.get(id).permissionMode, 'plan')
    assert.equal(h.companion.store.get(id).readonly, true)
  }
})

test('close during rollback setModel propagates conversation_retired with zero setThinkingLevel', async (t) => {
  // Case 1: hot-reuse start. Forward setModel(beta) fails; the rollback
  // setModel(alpha) is suspended when close() wins.
  {
    const h = await harness(t)
    const id = 'fixtureSession29'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const client = clientFor(h, id)

    let rollbackEntered = false
    const gate = deferredGate()
    client.setModel = async (provider, modelId) => {
      client.calls.setModel.push([provider, modelId])
      if (modelId === 'beta') {
        const err = new Error('command rejected')
        err.code = 'command_failed'
        throw err
      }
      rollbackEntered = true
      await gate.promise
    }

    const startP = h.companion.driver.start(
      { session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' },
      undefined,
      {},
    )
    await until('start rollback setModel(alpha) in flight', () => rollbackEntered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    gate.resolve()

    await assert.rejects(startP, (e) => e.code === 'conversation_retired', 'start must surface retirement, not command_failed')
    await closeP.catch(() => {})

    assert.equal(client.calls.setThinkingLevel.length, 0, 'setThinkingLevel must never run after a retired rollback')
    assert.deepEqual(client.calls.setModel, [['acme', 'beta'], ['acme', 'alpha']])
    assert.equal(h.companion.store.get(id).closed, true)
    assert.ok(client.calls.stop >= 1 || client.alive === false, 'the retired worker must be stopped')
    await until('worker pool drained for closed session', () => h.companion.getPool()?.sessions?.has(id) === false)
  }

  // Case 2: modes switch with the same rollback race.
  {
    const h = await harness(t)
    const id = 'fixtureSession28'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const client = clientFor(h, id)

    let rollbackEntered = false
    const gate = deferredGate()
    client.setModel = async (provider, modelId) => {
      client.calls.setModel.push([provider, modelId])
      if (modelId === 'beta') {
        const err = new Error('command rejected')
        err.code = 'command_failed'
        throw err
      }
      rollbackEntered = true
      await gate.promise
    }

    const modesP = h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' })
    await until('modes rollback setModel(alpha) in flight', () => rollbackEntered === true)
    const closeP = h.companion.driver.close({ session_id: id })
    gate.resolve()

    await assert.rejects(modesP, (e) => e.code === 'conversation_retired', 'modes must surface retirement, not mode_switch_failed')
    await closeP.catch(() => {})

    assert.equal(client.calls.setThinkingLevel.length, 0, 'setThinkingLevel must never run after a retired rollback')
    assert.equal(h.companion.store.get(id).model, 'acme/alpha', 'the deferred model patch must not commit')
    assert.equal(h.companion.store.get(id).closed, true)
    await until('worker pool drained for closed modes session', () => h.companion.getPool()?.sessions?.has(id) === false)
  }
})

// ---------------------------------------------------------------------------
// Index commit transactionality and post-RPC failure recovery:
//   (a) candidate snapshot -> temp file -> chmod 0600 -> atomic rename; the
//       in-memory row publishes only after success, old row references survive,
//       and a post-RPC commit failure reclaims the switched process and its
//       epoch credentials.
//   (b) switch timeout / uncertain outcome / any failed rollback revokes the
//       generation, discards the process and cold-recovers from the last
//       successfully committed config.
// ---------------------------------------------------------------------------

function fixtureSession35s(h) {
  const parsed = JSON.parse(readFileSync(h.companion.store.file, 'utf8'))
  return Array.isArray(parsed) ? parsed : (parsed.sessions || [])
}

function fixtureSession35(h, id) {
  return fixtureSession35s(h).find((r) => r.id === id) || null
}

function fixtureSession39(dir) {
  return readdirSync(dir).filter((name) => name.startsWith('.sessions.json.tmp-'))
}

function fixtureSession34() {
  const err = new Error('ENOSPC: no space left on device')
  err.code = 'ENOSPC'
  return err
}

function fixtureSession33() {
  const err = new Error('EACCES: permission denied')
  err.code = 'EACCES'
  return err
}

function fixtureSession38() {
  const err = new Error('setModel: timed out')
  err.code = 'timeout'
  return err
}

function fixtureSession32(message = 'command rejected') {
  const err = new Error(message)
  err.code = 'command_failed'
  return err
}

function fixtureSession31(modelId) {
  const err = new Error(`model ${modelId} rejected by provider`)
  err.code = 'mode_switch_failed'
  return err
}

test('classifier: isCleanSwitchRejection is fail-closed and exact', () => {
  assert.equal(isCleanSwitchRejection({ code: 'command_failed', message: 'command rejected' }), true)
  assert.equal(isCleanSwitchRejection({ code: 'mode_switch_failed', message: 'nope' }), true)
  assert.equal(isCleanSwitchRejection({ code: 'unsupported', message: 'no' }), true)
  assert.equal(isCleanSwitchRejection({ code: 'bad_request', message: 'bad' }), true)
  // Timeout / disconnect signatures are never clean even with a clean code.
  assert.equal(isCleanSwitchRejection({ code: 'command_failed', message: 'setModel: timed out' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'command_failed', message: 'request timeout' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'timeout', message: 'setModel: timed out' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'aborted', message: 'aborted' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'write_failed', message: 'write failed' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'closed', message: 'connection closed' }), false)
  assert.equal(isCleanSwitchRejection({ code: 'process_exited', message: 'process exited' }), false)
  assert.equal(isCleanSwitchRejection(new Error('weird unknown boom')), false)
  assert.equal(isCleanSwitchRejection(null), false)
  assert.equal(isCleanSwitchRejection(undefined), false)
})

test('failed index write/rename never publishes dirty memory; post-switch commit failure reclaims the worker', async (t) => {
  // (1a) Hot permission-only modes: writeFileSync ENOSPC.
  {
    const h = await harness(t)
    const id = 'fixtureSession41'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const epoch = h.companion.getLive(id).epoch
    const rowBefore = h.companion.store.get(id)

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.modes({ session_id: id, permission_mode: 'bypassPermissions' }),
        (e) => e?.code === 'ENOSPC',
      )
    } finally {
      fs.writeFileSync = origWrite
    }

    assert.deepEqual(fixtureSession39(h.dir), [], 'ENOSPC must remove the half-written temp file')
    assert.equal(h.companion.store.get(id), rowBefore, 'the live row reference must survive untouched')
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
    // The hot process was never model-RPC switched and stays live.
    assert.ok(h.companion.getLive(id), 'permission-only commit failure must keep the hot worker')

    const auth = await h.companion.authorize(
      { session_id: id, tool_name: 'bash', tool_input: { command: 'git status' } },
      { epoch },
    )
    assert.equal(auth.allow, false)
    assert.equal(auth.needConfirm, true, 'authorize must read the committed default mode, not bypass')

    // A later ordinary send must persist the original mode, never the failed one.
    await h.companion.driver.send({ session_id: id, text: 'after enospc' })
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
  }

  // (1b) Hot permission-only modes: renameSync EACCES.
  {
    const h = await harness(t)
    const id = 'fixtureSession40'
    await startSession(h, { session_id: id })
    const epoch = h.companion.getLive(id).epoch
    const rowBefore = h.companion.store.get(id)

    const origRename = fs.renameSync
    fs.renameSync = (from, to, ...rest) => {
      if (String(to).endsWith('sessions.json')) throw fixtureSession33()
      return origRename(from, to, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.modes({ session_id: id, permission_mode: 'bypassPermissions' }),
        (e) => e?.code === 'EACCES',
      )
    } finally {
      fs.renameSync = origRename
    }

    assert.deepEqual(fixtureSession39(h.dir), [], 'EACCES rename failure must unlink the temp file')
    assert.equal(h.companion.store.get(id), rowBefore)
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')

    const auth = await h.companion.authorize(
      { session_id: id, tool_name: 'bash', tool_input: { command: 'git status' } },
      { epoch },
    )
    assert.equal(auth.allow, false)
    assert.equal(auth.needConfirm, true)

    await h.companion.driver.send({ session_id: id, text: 'after eacces' })
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
  }

  // (1c) Hot-reuse start with unchanged model/effort but a new
  // permission/policy: the pre-commit write hits ENOSPC. The warm worker is
  // kept (no model RPC divergence), yet BOTH store and live must stay on the
  // committed values — the canonical state must never carry dirty policy.
  {
    const h = await harness(t)
    const id = 'fixtureSession42'
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const epoch = h.companion.getLive(id).epoch
    const rowBefore = h.companion.store.get(id)
    assert.equal(h.companion.getLive(id).permissionMode, 'default')
    assert.equal(h.companion.getLive(id).policy || '', '')

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.start({
          session_id: id,
          cwd: h.dir,
          model: 'acme/alpha',
          effort: 'medium',
          permission_mode: 'bypassPermissions',
          policy: 'dirty-policy',
        }),
        (e) => /ENOSPC/.test(String(e?.message || '')),
      )
    } finally {
      fs.writeFileSync = origWrite
    }

    assert.deepEqual(fixtureSession39(h.dir), [], 'ENOSPC must remove the half-written temp file')
    assert.equal(h.companion.store.get(id), rowBefore, 'failed update must keep the original row reference')
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(h.companion.store.get(id).policy || '', '')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
    assert.equal(fixtureSession35(h, id).policy || '', '')
    // The kept warm process must not hold the uncommitted bypass/dirty policy.
    assert.ok(h.companion.getLive(id), 'permission/policy-only start failure must keep the warm worker')
    assert.equal(h.companion.getLive(id).permissionMode, 'default')
    assert.equal(h.companion.getLive(id).policy || '', '')
    assert.equal(h.companion.getPool().size, 1, 'the untouched warm worker stays pooled')

    const auth = await h.companion.authorize(
      { session_id: id, tool_name: 'bash', tool_input: { command: 'git status' } },
      { epoch },
    )
    assert.equal(auth.allow, false)
    assert.equal(auth.needConfirm, true, 'authorize must read the committed default mode, not dirty bypass')
  }

  // (2a) Hot modes model switch: RPC succeeded, commit write hits ENOSPC ->
  // the switched process is reclaimed and the next send cold-recovers alpha.
  {
    const h = await harness(t)
    const id = 'fixtureSession43'
    const bridgeRevokes = []
    h.bridge.revokeToken = (sid, opts) => bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const liveEpoch = h.companion.getLive(id).epoch
    const proxy = h.companion.getLlmProxy()
    const keyRevokes = []
    const rawRevokeKey = proxy.revokeKey.bind(proxy)
    proxy.revokeKey = (sid, opts) => {
      keyRevokes.push({ sid: String(sid), epoch: opts?.epoch ?? null })
      return rawRevokeKey(sid, opts)
    }

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' }),
        (e) => e?.code === 'ENOSPC',
      )
    } finally {
      fs.writeFileSync = origWrite
    }

    assert.equal(h.companion.store.get(id).model, 'acme/alpha')
    assert.equal(h.companion.store.get(id).effort, 'medium')
    assert.equal(fixtureSession35(h, id).model, 'acme/alpha')
    assert.equal(h.companion.getLive(id), null)
    assert.equal(h.companion.getPool().size, 0)
    assert.ok(bridgeRevokes.some((r) => r.sid === id && r.epoch === liveEpoch), 'bridge creds revoked')
    assert.ok(keyRevokes.some((r) => r.sid === id && r.epoch === liveEpoch), 'proxy creds revoked')
    assert.deepEqual(bridgeTokenNames(join(h.dir, 'agents', id)), [])
    assert.deepEqual(fixtureSession39(h.dir), [])

    await h.companion.driver.send({ session_id: id, text: 'recover alpha' })
    await until('cold recovery spawns alpha/medium', () => {
      const last = h.spawnInputs.at(-1)
      return last && last.modelId === 'alpha' && last.thinking === 'medium'
    })
    const last = h.spawnInputs.at(-1)
    assert.equal(last.modelId, 'alpha')
    assert.equal(last.thinking, 'medium')
  }

  // (2b) Hot-reuse start: RPC succeeded, commit hits ENOSPC -> same reclaim.
  {
    const h = await harness(t)
    const id = 'fixtureSession44'
    const bridgeRevokes = []
    h.bridge.revokeToken = (sid, opts) => bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })
    await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
    const liveEpoch = h.companion.getLive(id).epoch

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' }),
        (e) => /ENOSPC/.test(String(e?.message || '')),
      )
    } finally {
      fs.writeFileSync = origWrite
    }

    assert.equal(h.companion.store.get(id).model, 'acme/alpha')
    assert.equal(h.companion.getLive(id), null)
    assert.equal(h.companion.getPool().size, 0)
    assert.ok(bridgeRevokes.some((r) => r.sid === id && r.epoch === liveEpoch))

    await h.companion.driver.send({ session_id: id, text: 'recover alpha again' })
    await until('cold recovery spawns alpha/medium after start commit failure', () => {
      const last = h.spawnInputs.at(-1)
      return last && last.modelId === 'alpha' && last.thinking === 'medium'
    })
  }

  // (3a) Cold modes metadata-only commit failure publishes nothing.
  {
    const h = await harness(t)
    const id = 'fixtureSession45'
    h.companion.store.create({ id, model: 'acme/alpha', effort: 'medium', permissionMode: 'default' })

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.modes({ session_id: id, permission_mode: 'bypassPermissions' }),
        (e) => e?.code === 'ENOSPC',
      )
    } finally {
      fs.writeFileSync = origWrite
    }
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
    assert.equal(h.companion.getLive(id), null)
  }

  // (3b) Rename commit failure never reaches setSessionName and keeps title.
  {
    const h = await harness(t)
    const id = 'fixtureSession46'
    await startSession(h, { session_id: id })
    const client = h.clients[0]

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.rename({ session_id: id, title: 'Brand New Title' }),
        (e) => e?.code === 'ENOSPC',
      )
    } finally {
      fs.writeFileSync = origWrite
    }
    assert.deepEqual(client.calls.setSessionName, [], 'rename RPC must not fire after commit failure')
    assert.equal(h.companion.store.get(id).title, '')
    assert.equal(fixtureSession35(h, id).title, '')
  }

  // (3c) performSend mode patch commit failure does not publish dirty state
  // and never dispatches the prompt.
  {
    const h = await harness(t)
    const id = 'fixtureSession47'
    await startSession(h, { session_id: id })
    const client = h.clients[0]
    const promptsBefore = client.calls.prompt.length

    const origWrite = fs.writeFileSync
    fs.writeFileSync = (p, ...rest) => {
      if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
      return origWrite(p, ...rest)
    }
    try {
      await assert.rejects(
        h.companion.driver.send({ session_id: id, text: 'please bypass', permission_mode: 'bypassPermissions' }),
        (e) => e?.code === 'ENOSPC',
      )
    } finally {
      fs.writeFileSync = origWrite
    }
    assert.equal(h.companion.store.get(id).permissionMode, 'default')
    assert.equal(h.companion.getLive(id).permissionMode, 'default')
    assert.equal(client.calls.prompt.length, promptsBefore, 'prompt must not be dispatched on commit failure')
    assert.equal(fixtureSession35(h, id).permissionMode, 'default')
  }
})

async function fixtureSession37(t, label) {
  const h = await harness(t)
  const id = `fixtureSession48${label}`
  const bridgeRevokes = []
  h.bridge.revokeToken = (sid, opts) => bridgeRevokes.push({ sid, epoch: opts?.epoch ?? null })
  await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
  const client = h.clients[0]
  const liveEpoch = h.companion.getLive(id).epoch
  const proxy = h.companion.getLlmProxy()
  const keyRevokes = []
  const rawRevokeKey = proxy.revokeKey.bind(proxy)
  proxy.revokeKey = (sid, opts) => {
    keyRevokes.push({ sid: String(sid), epoch: opts?.epoch ?? null })
    return rawRevokeKey(sid, opts)
  }
  return { h, id, client, liveEpoch, bridgeRevokes, keyRevokes, agentDir: join(h.dir, 'agents', id) }
}

async function fixtureSession30(ctx) {
  const { h, id, liveEpoch, bridgeRevokes, keyRevokes, agentDir } = ctx
  assert.equal(h.companion.getLive(id), null, 'tainted worker must leave the live slot')
  assert.equal(h.companion.getPool().size, 0, 'tainted worker must be evicted from the pool')
  assert.ok(bridgeRevokes.some((r) => r.sid === id && r.epoch === liveEpoch), 'bridge epoch credential revoked')
  assert.ok(keyRevokes.some((r) => r.sid === id && r.epoch === liveEpoch), 'proxy epoch key revoked')
  assert.deepEqual(bridgeTokenNames(agentDir), [], 'epoch bootstrap file removed')
  assert.equal(h.companion.store.get(id).model, 'acme/alpha')
  assert.equal(h.companion.store.get(id).effort, 'medium')
  assert.equal(fixtureSession35(h, id).model, 'acme/alpha')
  assert.equal(fixtureSession35(h, id).effort, 'medium')

  await h.companion.driver.send({ session_id: id, text: 'next turn' })
  await until('cold recovery spawns alpha/medium', () => {
    const last = h.spawnInputs.at(-1)
    return Boolean(last) && last.modelId === 'alpha' && last.thinking === 'medium'
  })
  const last = h.spawnInputs.at(-1)
  assert.equal(last.modelId, 'alpha')
  assert.equal(last.thinking, 'medium')
  // The failed switch never spawned a beta process (a warm attempt only builds
  // a discarded spec); recovery creates exactly one new client from alpha.
  assert.equal(h.clients.length, 2, 'only the original and the cold-recovered client may exist')
  assert.ok(h.clients.at(-1) !== ctx.client, 'recovery must use a freshly spawned process')
}

test('timeout and rollback failure retire the generation for start and modes; clean rollback keeps the worker', async (t) => {
  for (const entry of ['start', 'modes']) {
    // (1) Timeout / indeterminate forward outcome: no rollback is trusted.
    {
      const ctx = await fixtureSession37(t, `timeout-${entry}`)
      ctx.client.behavior.modelErrorFor = (provider, modelId) =>
        (modelId === 'beta' ? fixtureSession38() : null)

      const callP = entry === 'start'
        ? ctx.h.companion.driver.start({ session_id: ctx.id, cwd: ctx.h.dir, model: 'acme/beta', effort: 'low' })
        : ctx.h.companion.driver.modes({ session_id: ctx.id, model: 'acme/beta', effort: 'low' })
      await assert.rejects(callP, (e) => e?.code === 'timeout')

      assert.deepEqual(ctx.client.calls.setModel, [['acme', 'beta']], 'uncertain timeout must skip rollback')
      assert.deepEqual(ctx.client.calls.setThinkingLevel, [])
      await fixtureSession30(ctx)
    }

    // (2) Forward effort failure, then the alpha rollback itself fails: taint.
    {
      const ctx = await fixtureSession37(t, `rollbackfail-${entry}`)
      ctx.client.behavior.modelErrorFor = (provider, modelId) =>
        (modelId === 'alpha' ? fixtureSession32('rollback model rejected') : null)
      ctx.client.behavior.effortErrorFor = (level) =>
        (level === 'low' ? fixtureSession32('thinking rejected') : null)

      const callP = entry === 'start'
        ? ctx.h.companion.driver.start({ session_id: ctx.id, cwd: ctx.h.dir, model: 'acme/beta', effort: 'low' })
        : ctx.h.companion.driver.modes({ session_id: ctx.id, model: 'acme/beta', effort: 'low' })
      await assert.rejects(callP, (e) => e?.code === 'command_failed')

      assert.deepEqual(ctx.client.calls.setModel, [['acme', 'beta'], ['acme', 'alpha']])
      assert.deepEqual(ctx.client.calls.setThinkingLevel, ['low'], 'failed model rollback skips effort rollback')
      assert.ok(ctx.client.calls.stop >= 1 || ctx.client.alive === false, 'the tainted process is stopped')
      await fixtureSession30(ctx)
    }

    // (3) Control: a clean rejection with a fully successful rollback keeps the
    // healthy hot worker and the next send reuses it.
    {
      const ctx = await fixtureSession37(t, `cleanok-${entry}`)
      ctx.client.behavior.modelErrorFor = (provider, modelId) =>
        (modelId === 'beta' ? fixtureSession31('beta') : null)
      const liveBefore = ctx.h.companion.getLive(ctx.id)

      const callP = entry === 'start'
        ? ctx.h.companion.driver.start({ session_id: ctx.id, cwd: ctx.h.dir, model: 'acme/beta', effort: 'low' })
        : ctx.h.companion.driver.modes({ session_id: ctx.id, model: 'acme/beta', effort: 'low' })
      await assert.rejects(callP, (e) => e?.code === 'mode_switch_failed')

      assert.deepEqual(ctx.client.calls.setModel, [['acme', 'beta'], ['acme', 'alpha']])
      assert.deepEqual(ctx.client.calls.setThinkingLevel, ['medium'])
      assert.equal(ctx.client.calls.stop, 0)
      assert.equal(ctx.client.alive, true)
      assert.equal(ctx.h.companion.getLive(ctx.id), liveBefore)
      assert.equal(ctx.h.companion.getPool().size, 1)
      assert.equal(ctx.h.companion.store.get(ctx.id).model, 'acme/alpha')

      const specsBeforeSend = ctx.h.spawnInputs.length
      const clientsBeforeSend = ctx.h.clients.length
      await ctx.h.companion.driver.send({ session_id: ctx.id, text: 'still warm' })
      assert.equal(ctx.h.clients.length, clientsBeforeSend, 'rollback-ok control keeps the same process')
      assert.equal(
        ctx.h.spawnInputs.length,
        specsBeforeSend,
        'successful rollback must keep reusing the warm process',
      )
    }
  }
})

// ---------------------------------------------------------------------------
// Pre-commit switch faults and close/ENOSPC races converge to pool=0,
// live=null, revoked credentials and cold recovery from the last committed
// alpha/medium row. These tests exercise the unified state invariants for
// a switch emitted before commit and a close whose generation invalidation
// wins while its disk write fails.
// ---------------------------------------------------------------------------

function fixtureSession49InstallCredSpies(h) {
  const bridgeRevokes = []
  h.bridge.revokeToken = (sid, opts) => {
    bridgeRevokes.push({
      sid: String(sid),
      epoch: opts && opts.epoch !== undefined ? opts.epoch : null,
      all: opts === undefined,
    })
  }
  const proxy = h.companion.getLlmProxy()
  const keyRevokes = []
  const rawRevokeKey = proxy.revokeKey.bind(proxy)
  proxy.revokeKey = (sid, opts) => {
    keyRevokes.push({
      sid: String(sid),
      epoch: opts && opts.epoch !== undefined ? opts.epoch : null,
      all: opts === undefined,
    })
    return rawRevokeKey(sid, opts)
  }
  return { bridgeRevokes, keyRevokes, rawRevokeKey }
}

// A hot alpha/medium session backed by a persisted, real-format Pi history
// file (header + message records).
async function fixtureSession49HotHistory(t, id) {
  const h = await harness(t)
  await startSession(h, { session_id: id, model: 'acme/alpha', effort: 'medium' })
  const client = h.clients[0]
  const histFile = h.companion.store.get(id).nativeSessionFile || client.sessionFile
  appendNative(histFile, [
    messageEntry('s8-h1', null, 'user', [{ type: 'text', text: 'fixtureSession49 persisted history question' }]),
    messageEntry('s8-h2', 's8-h1', 'assistant', [{ type: 'text', text: 'fixtureSession49 persisted history answer' }]),
  ])
  const creds = fixtureSession49InstallCredSpies(h)
  const liveEpoch = h.companion.getLive(id).epoch
  return { h, id, client, histFile, liveEpoch, agentDir: join(h.dir, 'agents', id), ...creds }
}

function fixtureSession49ArmTmpEnospc() {
  const origWrite = fs.writeFileSync
  fs.writeFileSync = (p, ...rest) => {
    if (String(p).includes('.sessions.json.tmp-')) throw fixtureSession34()
    return origWrite(p, ...rest)
  }
  return () => { fs.writeFileSync = origWrite }
}

// Make the post-switch history re-inspection fail at openSync with `code`.
// The fault is armed only after the beta setModel RPC starts, so the
// pre-switch inspection at the original path still succeeds.
function fixtureSession49ArmOpenFailure(histFile, code, isArmed) {
  const histReal = realpathSync(histFile)
  const origOpen = fs.openSync
  fs.openSync = (p, ...rest) => {
    if (
      isArmed()
      && typeof p === 'string'
      && (p === histFile || p === histReal || resolve(p) === resolve(histFile) || resolve(p) === histReal)
    ) {
      const err = new Error(`${code}: simulated post-switch history re-inspect failure`)
      err.code = code
      throw err
    }
    return origOpen(p, ...rest)
  }
  return () => { fs.openSync = origOpen }
}

async function fixtureSession49AssertEvictedAndRecoversAlpha(ctx, prompt) {
  const { h, id, liveEpoch, bridgeRevokes, keyRevokes, agentDir, rawRevokeKey, client } = ctx
  assert.equal(h.companion.getLive(id), null, 'tainted/retired worker must leave the live slot')
  assert.equal(h.companion.getPool().size, 0, 'tainted/retired worker must be evicted from the pool')
  assert.ok(bridgeRevokes.some((r) => r.sid === id), 'bridge token for the session must be revoked')
  assert.ok(keyRevokes.some((r) => r.sid === id), 'proxy key for the session must be revoked')
  assert.ok(
    bridgeRevokes.some((r) => r.sid === id && (r.all || r.epoch === liveEpoch)),
    'bridge token of the live epoch (or all epochs) revoked',
  )
  assert.ok(
    keyRevokes.some((r) => r.sid === id && (r.all || r.epoch === liveEpoch)),
    'proxy key of the live epoch (or all epochs) revoked',
  )
  // The registries must hold zero keys for the session after cleanup.
  assert.equal(rawRevokeKey(id), 0, 'no proxy keys may remain for the session')
  assert.deepEqual(bridgeTokenNames(agentDir), [], 'all bootstrap token files removed')

  // Both the in-memory row and the durable index stay on the last committed
  // alpha/medium configuration.
  assert.equal(h.companion.store.get(id).model, 'acme/alpha')
  assert.equal(h.companion.store.get(id).effort, 'medium')
  assert.equal(fixtureSession35(h, id).model, 'acme/alpha')
  assert.equal(fixtureSession35(h, id).effort, 'medium')

  // The next send cold-recovers from the committed row and actually dispatches
  // the prompt to a freshly spawned alpha/medium process.
  await h.companion.driver.send({ session_id: id, text: prompt })
  await until('cold recovery spawns alpha/medium', () => {
    const last = h.spawnInputs.at(-1)
    return Boolean(last) && last.modelId === 'alpha' && last.thinking === 'medium'
  })
  const recovered = h.clients.at(-1)
  assert.notEqual(recovered, client, 'recovery must use a freshly spawned process')
  assert.ok(
    recovered.calls.prompt.some((c) => c.text === prompt),
    'the prompt must be dispatched to the cold-recovered alpha process',
  )
}

test('post-switch history re-inspect EACCES/EIO and native-id mismatch evict the tainted worker; clean control commits beta/low', async (t) => {
  // (1) Re-inspection after the successful switch throws EACCES.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49a-eacces')
    const { h, id, client, histFile } = ctx
    let armed = false
    const origSetModel = client.setModel
    client.setModel = function (provider, modelId) {
      if (modelId === 'beta') armed = true
      return origSetModel.call(this, provider, modelId)
    }
    const restoreOpen = fixtureSession49ArmOpenFailure(histFile, 'EACCES', () => armed)
    try {
      await assert.rejects(
        h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' }),
        (e) => e?.code === 'bad_request',
      )
    } finally {
      restoreOpen()
    }
    await fixtureSession49AssertEvictedAndRecoversAlpha(ctx, 'fixtureSession49a eacces recover')
  }

  // (2) Re-inspection after the successful switch throws EIO.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49a-eio')
    const { h, id, client, histFile } = ctx
    let armed = false
    const origSetModel = client.setModel
    client.setModel = function (provider, modelId) {
      if (modelId === 'beta') armed = true
      return origSetModel.call(this, provider, modelId)
    }
    const restoreOpen = fixtureSession49ArmOpenFailure(histFile, 'EIO', () => armed)
    try {
      await assert.rejects(
        h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' }),
        (e) => e?.code === 'bad_request',
      )
    } finally {
      restoreOpen()
    }
    await fixtureSession49AssertEvictedAndRecoversAlpha(ctx, 'fixtureSession49a eio recover')
  }

  // (3) Pi reports a different native sessionId after the switch.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49a-nativeid')
    const { h, id, client } = ctx
    client.state = { sessionId: 'fixtureSession49a-wrong-native-session-id' }
    await assert.rejects(
      h.companion.driver.start({ session_id: id, cwd: h.dir, model: 'acme/beta', effort: 'low' }),
      (e) => e?.code === 'bad_request',
    )
    await fixtureSession49AssertEvictedAndRecoversAlpha(ctx, 'fixtureSession49a nativeid recover')
  }

  // (4) No-fault control: the switch commits beta/low and the warm worker is
  // kept with the new configuration.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49a-control')
    const { h, id, client } = ctx
    const res = await h.companion.driver.start({
      session_id: id,
      cwd: h.dir,
      model: 'acme/beta',
      effort: 'low',
    })
    assert.equal(res?.session?.model, 'acme/beta')
    assert.equal(h.companion.store.get(id).model, 'acme/beta')
    assert.equal(h.companion.store.get(id).effort, 'low')
    assert.equal(fixtureSession35(h, id).model, 'acme/beta')
    assert.equal(fixtureSession35(h, id).effort, 'low')
    assert.equal(h.companion.getPool().size, 1)
    assert.ok(h.companion.getLive(id), 'healthy committed switch keeps the warm slot')
    assert.deepEqual(client.calls.setModel, [['acme', 'beta']])
    assert.deepEqual(client.calls.setThinkingLevel, ['low'])
  }
})

test('in-flight modes/start switch racing close with ENOSPC still evicts everything; normal and idle close converge', async (t) => {
  // (1) modes switch paused in setModel; concurrent close's tombstone write
  // hits ENOSPC. Releasing setModel makes modes retire; close rethrows ENOSPC.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49b1-modes')
    const { h, id, client } = ctx
    const gate = deferredGate()
    let entered = false
    const origSetModel = client.setModel
    client.setModel = (provider, modelId) => {
      if (modelId === 'beta') {
        entered = true
        return gate.promise.then(() => origSetModel.call(client, provider, modelId))
      }
      return origSetModel.call(client, provider, modelId)
    }

    const modesP = h.companion.driver.modes({ session_id: id, model: 'acme/beta', effort: 'low' })
    await until('modes beta setModel in flight', () => entered === true)

    const restoreWrite = fixtureSession49ArmTmpEnospc()
    let closeErr = null
    const closeP = h.companion.driver.close({ session_id: id }).catch((e) => { closeErr = e })
    gate.resolve()
    try {
      await assert.rejects(modesP, (e) => e?.code === 'conversation_retired')
      await closeP
    } finally {
      restoreWrite()
    }
    assert.equal(closeErr?.code, 'ENOSPC')
    assert.equal(h.companion.store.get(id).model, 'acme/alpha')
    assert.equal(h.companion.store.get(id).closed, false, 'failed tombstone write must leave closed:false in memory')
    assert.equal(fixtureSession35(h, id).closed, false, 'failed tombstone write must leave closed:false on disk')
    await fixtureSession49AssertEvictedAndRecoversAlpha(ctx, 'fixtureSession49b1 modes recover')
  }

  // (2) Normal close control: succeeds, persists closed:true, drains the pool
  // and revokes credentials; the next send is rejected retired.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49b2-closeok')
    const { h, id, bridgeRevokes, keyRevokes, agentDir } = ctx
    await h.companion.driver.close({ session_id: id })
    assert.equal(h.companion.store.get(id).closed, true)
    assert.equal(fixtureSession35(h, id).closed, true)
    assert.equal(h.companion.getPool().size, 0)
    assert.equal(h.companion.getLive(id), null)
    assert.ok(bridgeRevokes.some((r) => r.sid === id))
    assert.ok(keyRevokes.some((r) => r.sid === id))
    assert.deepEqual(bridgeTokenNames(agentDir), [])
    await assert.rejects(
      h.companion.driver.send({ session_id: id, text: 'after close' }),
      (e) => e?.code === 'conversation_retired',
    )
  }

  // (3) Hot-reuse start switch paused in setModel; concurrent close hits
  // ENOSPC. start surfaces conversation_retired, close ENOSPC, everything
  // evicted, and the next send cold-recovers alpha.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49b3-start')
    const { h, id, client } = ctx
    const gate = deferredGate()
    let entered = false
    const origSetModel = client.setModel
    client.setModel = (provider, modelId) => {
      if (modelId === 'beta') {
        entered = true
        return gate.promise.then(() => origSetModel.call(client, provider, modelId))
      }
      return origSetModel.call(client, provider, modelId)
    }

    const startP = h.companion.driver.start({
      session_id: id,
      cwd: h.dir,
      model: 'acme/beta',
      effort: 'low',
    })
    await until('start beta setModel in flight', () => entered === true)

    const restoreWrite = fixtureSession49ArmTmpEnospc()
    let closeErr = null
    const closeP = h.companion.driver.close({ session_id: id }).catch((e) => { closeErr = e })
    gate.resolve()
    try {
      await assert.rejects(startP, (e) => e?.code === 'conversation_retired')
      await closeP
    } finally {
      restoreWrite()
    }
    assert.equal(closeErr?.code, 'ENOSPC')
    await fixtureSession49AssertEvictedAndRecoversAlpha(ctx, 'fixtureSession49b3 start recover')
  }

  // (4) Idle hot session close itself hits ENOSPC: close rejects ENOSPC and
  // the row stays closed:false, but the process and credentials are still
  // fully cleaned; the next send cold-recovers from the original config.
  {
    const ctx = await fixtureSession49HotHistory(t, 'fixtureSession49b4-idleenospc')
    const { h, id, bridgeRevokes, keyRevokes, agentDir } = ctx
    const restoreWrite = fixtureSession49ArmTmpEnospc()
    let closeErr = null
    try {
      await h.companion.driver.close({ session_id: id })
    } catch (e) {
      closeErr = e
    } finally {
      restoreWrite()
    }
    assert.equal(closeErr?.code, 'ENOSPC')
    assert.equal(h.companion.store.get(id).closed, false)
    assert.equal(fixtureSession35(h, id).closed, false)
    assert.equal(h.companion.getPool().size, 0)
    assert.equal(h.companion.getLive(id), null)
    assert.ok(bridgeRevokes.some((r) => r.sid === id))
    assert.ok(keyRevokes.some((r) => r.sid === id))
    assert.deepEqual(bridgeTokenNames(agentDir), [])

    await h.companion.driver.send({ session_id: id, text: 'fixtureSession49b4 idle recover' })
    await until('idle-close recovery spawns alpha/medium', () => {
      const last = h.spawnInputs.at(-1)
      return Boolean(last) && last.modelId === 'alpha' && last.thinking === 'medium'
    })
    assert.ok(h.clients.at(-1).calls.prompt.some((c) => c.text === 'fixtureSession49b4 idle recover'))
  }
})

// ---- exact Content-Length forwarding for strict HTTP/1.1 upstreams --
// A strict Python BaseHTTPRequestHandler upstream rejects chunked request
// bodies with "400 Bad request body: invalid content-length".

test('llm-proxy: sends exact Content-Length without chunked encoding, streams SSE, rejects 413/400', async (t) => {
  const upstreamCalls = []
  const STRICT_MAX_BYTES = 32 * 1024 * 1024

  const upstream = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (c) => chunks.push(c))
    req.on('error', () => {})
    req.on('end', () => {
      const rawBody = Buffer.concat(chunks)
      const contentLength = req.headers['content-length']
      const transferEncoding = req.headers['transfer-encoding']
      const record = {
        url: req.url,
        authorization: req.headers.authorization,
        contentType: req.headers['content-type'],
        contentLength,
        transferEncoding,
        bodyLength: rawBody.byteLength,
        body: rawBody.toString('utf8'),
        rejected: false,
      }
      const declared = Number(contentLength)
      const strictValid = Number.isInteger(declared)
        && declared > 0
        && declared <= STRICT_MAX_BYTES
        && transferEncoding === undefined
        && declared === rawBody.byteLength
      if (!strictValid) {
        record.rejected = true
        upstreamCalls.push(record)
        res.writeHead(400, { 'content-type': 'text/plain; charset=utf-8' })
        res.end('Bad request body: invalid content-length')
        return
      }
      upstreamCalls.push(record)

      if (req.url.includes('stream')) {
        res.writeHead(200, {
          'content-type': 'text/event-stream; charset=utf-8',
          'cache-control': 'no-cache',
        })
        res.write('data: {"delta":"proxy-chunk-1"}\n\n')
        setTimeout(() => {
          try {
            res.write('data: {"delta":"proxy-chunk-2"}\n\n')
            res.end('data: [DONE]\n\n')
          } catch {}
        }, 30)
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true, echo: rawBody.toString('utf8') }))
    })
  })
  const upstreamPort = await listenOnce(upstream)
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const resolveUpstream = async (pid) => ({
    baseUrl: `http://127.0.0.1:${upstreamPort}/gw/${pid}/v1`,
    apiKey: 'sk-test-upstream-secret',
  })

  const proxy = createLlmProxy({ resolveUpstream })
  await proxy.start()
  t.after(() => proxy.close())
  const key = proxy.issueKey('proxy-content-length', { epoch: 1 })

  // Raw HTTP client with writes but no Content-Length: Node sends chunked
  // transfer encoding, reproducing a child Pi request shape.
  const sendChunked = (port, bearer, path, bodyText) => new Promise((resolve, reject) => {
    const payload = Buffer.from(bodyText, 'utf8')
    let responseDone = false
    const req = http.request({
      host: '127.0.0.1',
      port,
      path,
      method: 'POST',
      headers: {
        authorization: `Bearer ${bearer}`,
        'content-type': 'application/json',
      },
    }, (res) => {
      const parts = []
      res.on('data', (c) => parts.push(c))
      res.on('end', () => {
        responseDone = true
        resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(parts) })
      })
    })
    req.on('error', (err) => {
      if (!responseDone) reject(err)
    })
    const mid = Math.floor(payload.length / 2)
    req.write(payload.subarray(0, mid))
    req.write(payload.subarray(mid))
    req.end()
  })

  // 1) Chunked/no-Content-Length inbound, SSE endpoint.
  const chunkedSse = await sendChunked(
    proxy.port,
    key,
    '/p/acme/v1/responses?stream=1',
    JSON.stringify({ model: 'acme/alpha', input: 'chunked-input' }),
  )
  assert.equal(chunkedSse.status, 200, chunkedSse.body.toString('utf8'))
  assert.match(chunkedSse.headers['content-type'] || '', /text\/event-stream/)
  const chunkedSseText = chunkedSse.body.toString('utf8')
  assert.match(chunkedSseText, /proxy-chunk-1/)
  assert.match(chunkedSseText, /proxy-chunk-2/)
  assert.match(chunkedSseText, /\[DONE\]/)

  // 2) Normal JSON fetch inbound, regular JSON endpoint.
  const normalBody = JSON.stringify({ model: 'acme/alpha', input: 'normal-json-input' })
  const normalRes = await fetch(`http://127.0.0.1:${proxy.port}/p/acme/v1/responses`, {
    method: 'POST',
    headers: { authorization: `Bearer ${key}`, 'content-type': 'application/json' },
    body: normalBody,
  })
  const normalText = await normalRes.text()
  assert.equal(normalRes.status, 200, normalText)
  const normalJson = JSON.parse(normalText)
  assert.equal(normalJson.ok, true)
  assert.equal(JSON.parse(normalJson.echo).input, 'normal-json-input')

  // 3) Normal fetch inbound to the SSE endpoint, read incrementally.
  const fetchSseRes = await fetch(`http://127.0.0.1:${proxy.port}/p/acme/v1/responses?stream=1`, {
    method: 'POST',
    headers: { authorization: `Bearer ${key}`, 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'acme/alpha', input: 'fetch-sse-input' }),
  })
  assert.equal(fetchSseRes.status, 200)
  assert.match(fetchSseRes.headers.get('content-type') || '', /text\/event-stream/)
  const reader = fetchSseRes.body.getReader()
  const streamedParts = []
  while (true) {
    const { done, value } = await reader.read()
    if (done) break
    streamedParts.push(Buffer.from(value).toString('utf8'))
  }
  const streamedText = streamedParts.join('')
  assert.match(streamedText, /proxy-chunk-1/)
  assert.match(streamedText, /proxy-chunk-2/)
  assert.match(streamedText, /\[DONE\]/)

  // Every forwarded request must have passed the strict upstream gate.
  assert.equal(upstreamCalls.length, 3)
  for (const rec of upstreamCalls) {
    assert.equal(
      rec.rejected,
      false,
      `strict upstream rejected CL=${rec.contentLength} TE=${rec.transferEncoding}`,
    )
    assert.equal(rec.transferEncoding, undefined, 'proxy must not forward chunked encoding')
    assert.equal(rec.contentLength, String(rec.bodyLength), 'exact Content-Length required')
    assert.ok(Number(rec.contentLength) > 0)
    assert.equal(rec.authorization, 'Bearer sk-test-upstream-secret')
    assert.notEqual(rec.authorization, `Bearer ${key}`, 'child key must not reach upstream')
  }
  assert.match(upstreamCalls[0].url, /stream=1/)
  assert.equal(JSON.parse(upstreamCalls[0].body).input, 'chunked-input')
  assert.equal(JSON.parse(upstreamCalls[1].body).input, 'normal-json-input')
  assert.equal(JSON.parse(upstreamCalls[2].body).input, 'fetch-sse-input')

  // 4) Oversized declared Content-Length under a 64-byte cap -> 413, no upstream call.
  const smallProxy = createLlmProxy({ resolveUpstream, maxBodyBytes: 64 })
  await smallProxy.start()
  t.after(() => smallProxy.close())
  const smallKey = smallProxy.issueKey('proxy-small-body', { epoch: 1 })
  const oversized = JSON.stringify({ model: 'acme/alpha', input: 'x'.repeat(128) })
  assert.ok(Buffer.byteLength(oversized) > 64)
  const callsBeforeOversize = upstreamCalls.length
  const oversizeRes = await fetch(`http://127.0.0.1:${smallProxy.port}/p/acme/v1/responses`, {
    method: 'POST',
    headers: { authorization: `Bearer ${smallKey}`, 'content-type': 'application/json' },
    body: oversized,
  })
  assert.equal(oversizeRes.status, 413)
  const oversizeJson = await oversizeRes.json()
  assert.match(oversizeJson.error.message, /too large/i)
  assert.equal(upstreamCalls.length, callsBeforeOversize)

  // Oversized chunked inbound (no declared length) is caught while streaming too.
  const chunkedOversize = await sendChunked(
    smallProxy.port,
    smallKey,
    '/p/acme/v1/responses',
    JSON.stringify({ model: 'acme/alpha', input: 'y'.repeat(128) }),
  )
  assert.equal(chunkedOversize.status, 413)
  assert.equal(upstreamCalls.length, callsBeforeOversize)

  // 5) Empty body -> 400, no upstream call.
  const callsBeforeEmpty = upstreamCalls.length
  const emptyRes = await fetch(`http://127.0.0.1:${proxy.port}/p/acme/v1/responses`, {
    method: 'POST',
    headers: { authorization: `Bearer ${key}`, 'content-type': 'application/json' },
  })
  assert.equal(emptyRes.status, 400)
  const emptyJson = await emptyRes.json()
  assert.match(emptyJson.error.message, /empty/i)
  assert.equal(upstreamCalls.length, callsBeforeEmpty)

  // Invalid maxBodyBytes falls back to the 32 MiB default rather than disabling reads.
  const fallbackProxy = createLlmProxy({ resolveUpstream, maxBodyBytes: 0 })
  await fallbackProxy.start()
  t.after(() => fallbackProxy.close())
  const fallbackKey = fallbackProxy.issueKey('proxy-fallback-key', { epoch: 1 })
  const fallbackRes = await fetch(`http://127.0.0.1:${fallbackProxy.port}/p/acme/v1/responses`, {
    method: 'POST',
    headers: { authorization: `Bearer ${fallbackKey}`, 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'acme/alpha', input: 'fallback' }),
  })
  const fallbackText = await fallbackRes.text()
  assert.equal(fallbackRes.status, 200, fallbackText)
  assert.equal(upstreamCalls.length, callsBeforeEmpty + 1)
})

test('llm-proxy preserves upstream baseUrl query params, rejects bad provider encoding with 400, and strips hop-by-hop response headers', async (t) => {
  const seen = []
  const upstream = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => {
      seen.push({ url: req.url, body: Buffer.concat(chunks).toString('utf8') })
      res.writeHead(200, {
        'content-type': 'application/json',
        'x-request-id': 'req-42',
        connection: 'keep-alive, x-hop-custom',
        'keep-alive': 'timeout=99, max=100',
        'proxy-connection': 'keep-alive',
        te: 'trailers',
        trailer: 'x-checksum',
        'x-hop-custom': 'drop-me',
      })
      res.end(JSON.stringify({ ok: true }))
    })
  })
  const upstreamPort = await listenOnce(upstream)
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const upstreams = {
    azure: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/openai/v1?api-version=2025-04-01-preview`,
      apiKey: 'sk-azure',
    },
    azureSlashFrag: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/openai/v1/?api-version=2025-04-01-preview#frag`,
      apiKey: 'sk-azure',
    },
    azureExact: {
      baseUrl: `http://127.0.0.1:${upstreamPort}/openai/v1/responses?api-version=2025-04-01-preview`,
      apiKey: 'sk-azure',
    },
    badScheme: {
      baseUrl: 'file:///etc/passwd',
      apiKey: 'sk-bad',
    },
    malformedUrl: {
      baseUrl: 'not a valid url',
      apiKey: 'sk-bad',
    },
  }

  const proxy = createLlmProxy({ resolveUpstream: async (pid) => upstreams[pid] ?? null })
  await proxy.start()
  t.after(() => proxy.close())
  const key = proxy.issueKey('proxy-url-tests', { epoch: 1 })
  const post = (path) => fetch(`http://127.0.0.1:${proxy.port}${path}`, {
    method: 'POST',
    headers: { authorization: `Bearer ${key}`, 'content-type': 'application/json' },
    body: JSON.stringify({ input: 'hi' }),
  })

  // 1) Query params on baseUrl survive and /responses goes on the pathname.
  const r1 = await post('/p/azure/v1/responses')
  assert.equal(r1.status, 200)
  assert.equal(seen.at(-1).url, '/openai/v1/responses?api-version=2025-04-01-preview')

  // 2) Trailing slash + fragment on baseUrl + inbound query string merge cleanly.
  const r2 = await post('/p/azureSlashFrag/v1/responses?stream=1&extra=2')
  assert.equal(r2.status, 200)
  assert.equal(seen.at(-1).url, '/openai/v1/responses?api-version=2025-04-01-preview&stream=1&extra=2')

  // 3) baseUrl already ending with /responses plus query does not double /responses.
  const r3 = await post('/p/azureExact/v1/responses')
  assert.equal(r3.status, 200)
  assert.equal(seen.at(-1).url, '/openai/v1/responses?api-version=2025-04-01-preview')

  // 4) Non-HTTP(S) and malformed upstream baseUrl fail cleanly with 502.
  assert.equal((await post('/p/badScheme/v1/responses')).status, 502)
  assert.equal((await post('/p/malformedUrl/v1/responses')).status, 502)

  // 5) Malformed percent-encoding in provider path segment returns 400, not 500.
  const badEnc = await post('/p/%ZZ/v1/responses')
  assert.equal(badEnc.status, 400)

  // 6) Hop-by-hop response headers (and Connection-nominated headers) are stripped; normal headers remain.
  assert.equal(r1.headers.get('x-request-id'), 'req-42')
  assert.notEqual(r1.headers.get('keep-alive'), 'timeout=99, max=100')
  assert.equal(r1.headers.get('proxy-connection'), null)
  assert.equal(r1.headers.get('te'), null)
  assert.equal(r1.headers.get('trailer'), null)
  assert.equal(r1.headers.get('x-hop-custom'), null)
})

test('concurrent session starts wait for LLM proxy and bridge IPC startup and recover from transient failures', async (t) => {
  const providerConfig = {
    $schema: 'models',
    providers: {
      acme: {
        baseUrl: 'http://127.0.0.1:18080/v1',
        apiKey: '$ACME_API_KEY',
        models: [{ id: 'alpha' }],
      },
    },
  }

  // Case 1: Two concurrent session.start calls race initial proxy + bridge startup.
  {
    const proxyGate = deferredGate()
    const bridgeGate = deferredGate()
    let proxyStartCalls = 0
    let bridgeStartCalls = 0
    let bridgeReady = false
    const seenBridgeReadyAtSpawn = []

    const h = await harness(t, {
      config: { providerConfig },
      createLlmProxy: (opts) => {
        const inner = createLlmProxy(opts)
        return {
          ...inner,
          get port() { return inner.port },
          baseUrlFor: (pid) => inner.baseUrlFor(pid),
          issueKey: (...args) => inner.issueKey(...args),
          revokeKey: (...args) => inner.revokeKey(...args),
          close: () => inner.close(),
          async start() {
            proxyStartCalls += 1
            await proxyGate.promise
            return inner.start()
          },
        }
      },
      createBridgeIpcServer: ({ socketDir }) => ({
        socketPath: join(socketDir, 'bridge.sock'),
        async start() {
          bridgeStartCalls += 1
          await bridgeGate.promise
          bridgeReady = true
          return this.socketPath
        },
        async close() {},
        issueToken(sid) {
          seenBridgeReadyAtSpawn.push(bridgeReady)
          return `tok-${sid}`
        },
        revokeToken() {},
      }),
    })

    const p1 = startSession(h, { session_id: 'conc-1' })
    const p2 = startSession(h, { session_id: 'conc-2' })
    await new Promise((r) => setTimeout(r, 20))
    bridgeGate.resolve()
    proxyGate.resolve()
    const [s1, s2] = await Promise.all([p1, p2])
    assert.equal(s1.session_id, 'conc-1')
    assert.equal(s2.session_id, 'conc-2')
    assert.equal(proxyStartCalls, 1)
    assert.equal(bridgeStartCalls, 1)
    assert.deepEqual(seenBridgeReadyAtSpawn, [true, true], 'bridge must be started before issuing tokens to either caller')
  }

  // Case 2: Transient llmProxy.start() failure does not wedge subsequent session.start calls.
  {
    let proxyAttempts = 0
    let closedFailed = 0
    const h = await harness(t, {
      config: { providerConfig },
      createLlmProxy: (opts) => {
        proxyAttempts += 1
        const attempt = proxyAttempts
        const inner = createLlmProxy(opts)
        return {
          ...inner,
          get port() { return inner.port },
          baseUrlFor: (pid) => inner.baseUrlFor(pid),
          issueKey: (...args) => inner.issueKey(...args),
          revokeKey: (...args) => inner.revokeKey(...args),
          async start() {
            if (attempt === 1) throw new Error('transient bind failure')
            return inner.start()
          },
          async close() {
            if (attempt === 1) closedFailed += 1
            return inner.close()
          },
        }
      },
    })

    await assert.rejects(startSession(h, { session_id: 'proxy-retry-1' }), /transient bind failure/)
    assert.equal(closedFailed, 1)
    const recovered = await startSession(h, { session_id: 'proxy-retry-2' })
    assert.equal(recovered.session_id, 'proxy-retry-2')
    assert.equal(proxyAttempts, 2)
  }

  // Case 3: Transient bridgeServer.start() failure does not wedge subsequent session.start calls.
  {
    let bridgeAttempts = 0
    let closedFailed = 0
    const h = await harness(t, {
      config: { providerConfig },
      createBridgeIpcServer: ({ socketDir }) => {
        bridgeAttempts += 1
        const attempt = bridgeAttempts
        return {
          socketPath: join(socketDir, 'bridge.sock'),
          async start() {
            if (attempt === 1) throw new Error('transient ipc failure')
            return this.socketPath
          },
          async close() {
            if (attempt === 1) closedFailed += 1
          },
          issueToken(sid) { return `tok-${sid}` },
          revokeToken() {},
        }
      },
    })

    await assert.rejects(startSession(h, { session_id: 'bridge-retry-1' }), /transient ipc failure/)
    assert.equal(closedFailed, 1)
    const recovered = await startSession(h, { session_id: 'bridge-retry-2' })
    assert.equal(recovered.session_id, 'bridge-retry-2')
    assert.equal(bridgeAttempts, 2)
  }
})

test('concurrent createLlmProxy.start() and createBridgeIpcServer.start() wait until bound and secured', async (t) => {
  const proxy = createLlmProxy({ resolveUpstream: async () => null })
  t.after(() => proxy.close())
  const [a, b] = await Promise.all([proxy.start(), proxy.start()])
  assert.ok(a.port > 0, 'first start must return bound port')
  assert.equal(b.port, a.port, 'concurrent start must not resolve with port 0')
  assert.equal(b.address, a.address)

  const dir = freshDir(t, 'ipc-conc-')
  const ipc = createBridgeIpcServer({ socketDir: dir, handlers: {} })
  t.after(() => ipc.close())
  const [p1, p2] = await Promise.all([
    ipc.start().then((sock) => ({ sock, exists: existsSync(sock), mode: statSync(sock).mode & 0o777 })),
    ipc.start().then((sock) => ({ sock, exists: existsSync(sock), mode: statSync(sock).mode & 0o777 })),
  ])
  assert.equal(p1.exists, true)
  assert.equal(p2.exists, true)
  assert.equal(p1.mode, 0o600)
  assert.equal(p2.mode, 0o600)
})
