import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync, existsSync, chmodSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { isSupervisionUserText, promptWithContext, v1SessionItems, visibleUserText } from '../lib/map.js'
import { createSupervisionStore } from '../lib/supervision.js'

async function fixture(t, { append = false, probeFails = false, openDb } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'opencode-runtime-policy-'))
  const cwd = join(home, '.persona', 'assistant')
  mkdirSync(cwd, { recursive: true })
  writeFileSync(join(cwd, 'AGENTS.md'), 'shared original')
  const record = join(home, 'record.jsonl')
  writeFileSync(record, '')
  const env = { ...process.env, OPENCODE_CONFIG_CONTENT: '{}', FAKE_OPENCODE_RECORD: record, FAKE_OPENCODE_VERSION: '1.19.6', ...(append ? { FAKE_OPENCODE_SYSTEM_PROMPT: '1' } : {}) }
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
  let refusedText
  const store = createSupervisionStore({ home, env, bin: 'fake-probe', directory: join(home, 'policies'),
    run: async (_, args, { env }) => {
      if (args[0] === '--version') return { stdout: '1.19.6' }
      const config = JSON.parse(env.OPENCODE_CONFIG_CONTENT)
      if (refusedText && config.instructions.some((file) => readFileSync(file, 'utf8') === refusedText)) throw new Error('fake rebuild failure')
      return { stdout: JSON.stringify({ ...config, ...(probeFails ? { instructions: [] } : {}) }) }
    },
    acpFactory: () => ({ ensureStarted: async () => ({ capabilities: { sessionCapabilities: append ? { systemPrompt: {} } : {} }, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
  })
  const companion = createOpencodeCompanion({ home, env, bin: process.execPath, args: [fileURLToPath(new URL('./fake-acp-worker.mjs', import.meta.url))],
    socketPath: node.path, retryMs: 20, pushDelayMs: 5, policyStore: store,
    openDb: openDb || (async () => ({ all: () => [], close() {} })),
    discoverModels: async () => [{ providerID: 'mock', id: 'one', name: 'One' }, { providerID: 'mock', id: 'two', name: 'Two', variants: { high: {} } }],
  })
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start(); await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const start = async (params = {}) => (await node.peer.call('session.start', { cwd, ...params })).session.session_id
  const call = (method, id, params = {}) => node.peer.call('session.' + method, { session_id: id, ...params })
  const settled = (id) => until('turn settled', () => !companion.live.get(id).running && !companion.live.get(id).queued)
  return { home, cwd, companion, node, store, calls, start, call, settled, refuse(text) { refusedText = text } }
}

test('startup effectiveness failure advertises no supervision capability and starts or sends nothing for policy deliveries', async (t) => {
  const f = await fixture(t, { probeFails: true })
  assert.equal(f.node.hello.caps.supervision_policy, undefined)
  await assert.rejects(f.start({ assistant: true, supervision_instructions: 'policy' }), (error) => error.code === 'assistant_supervision_runtime')
  assert.equal(f.calls().length, 0)
})

test('concurrent policies stay in dedicated process configuration; ordinary Agents and shared workspace bytes stay unchanged', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.supervision_policy, true)
  assert.equal(f.node.hello.caps.supervision_policy_rotates, undefined, '1.x keeps its native session across policy changes')
  const a = await f.start({ assistant: true, supervision_instructions: 'policy A' })
  const b = await f.start({ assistant: true, supervision_instructions: 'policy B' })
  const agent = await f.start({ cwd: join(f.home, 'ordinary') })
  const workers = f.calls().filter((call) => call.started)
  assert.equal(workers.length, 3)
  assert.deepEqual(workers.map((call) => call.instructions.map((file) => file.text)), [['policy A'], ['policy B'], []])
  await Promise.all([f.call('send', a, { text: 'hello A', supervision_instructions: 'policy A' }), f.call('send', b, { text: 'hello B', supervision_instructions: 'policy B' }), f.call('send', agent, { text: 'hello Agent' })])
  await Promise.all([f.settled(a), f.settled(b), f.settled(agent)])
  for (const call of f.calls().filter((call) => call.method === 'session/prompt')) assert.equal(JSON.stringify(call.params.prompt).includes('policy '), false)
  assert.equal(readFileSync(join(f.cwd, 'AGENTS.md'), 'utf8'), 'shared original')
})

test('idle policy changes resume without transcript replay, restore options, clear on demotion and roll back a failed rebuild without sending', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, supervision_instructions: 'policy A', model: 'mock/two', effort: 'high', mode: 'plan' })
  const original = f.companion.live.get(id).policyRecord
  const firstPID = f.companion.live.get(id).worker.acp.pid
  await f.call('send', id, { text: 'hold', supervision_instructions: 'policy A' })
  await until('active turn', () => f.calls().some((call) => call.method === 'session/prompt'))
  await assert.rejects(f.call('send', id, { text: 'must not run', supervision_instructions: 'policy B' }), (error) => error.code === 'busy')
  await f.call('interrupt', id)
  await f.call('send', id, { text: 'new policy input', supervision_instructions: 'policy B' })
  await f.settled(id)
  const state = f.companion.live.get(id)
  assert.notEqual(state.worker.acp.pid, firstPID)
  assert.equal(state.policy, 'policy B')
  assert.equal(existsSync(original.file), false)
  assert.equal(state.model, 'mock/two'); assert.equal(state.effort, 'high'); assert.equal(state.mode, 'plan')
  assert.equal(f.calls().some((call) => call.method === 'session/load'), false)
  assert.ok(f.calls().some((call) => call.method === 'session/resume' && call.params.sessionId === id))
  const previous = state.policyRecord
  await assert.rejects(f.call('send', id, { text: 'invalid input', model: 'unknown-model', supervision_instructions: 'must not commit' }), (error) => error.code === 'bad_request')
  assert.equal(state.policyRecord, previous)
  assert.equal(state.policy, 'policy B')
  f.refuse('failing policy')
  await assert.rejects(f.call('send', id, { text: 'failed input', supervision_instructions: 'failing policy' }), (error) => error.code === 'assistant_supervision_runtime')
  assert.equal(state.policy, 'policy B'); assert.equal(readFileSync(previous.file, 'utf8'), 'policy B')
  assert.equal(f.calls().some((call) => call.method === 'session/prompt' && JSON.stringify(call.params).includes('failed input')), false)
  await f.call('send', id, { text: 'ordinary input', supervision_instructions: '' })
  await f.settled(id)
  assert.equal(state.policyRecord, null); assert.equal(existsSync(previous.file), false)
  const last = f.calls().findLast((call) => call.started)
  assert.deepEqual(last.instructions, [])
  await f.call('close', id)
})

test('ACP systemPrompt append takes precedence over process instructions and is replayed on resume', async (t) => {
  const f = await fixture(t, { append: true })
  const id = await f.start({ assistant: true, supervision_instructions: 'append policy' })
  assert.deepEqual(f.calls().find((call) => call.method === 'session/new').params.systemPrompt, { mode: 'append', content: [{ type: 'text', text: 'append policy' }] })
  assert.deepEqual(f.calls().find((call) => call.started).instructions, [])
  await f.companion.assistantWorkers.discard(f.companion.live.get(id).worker)
  await f.call('send', id, { text: 'resume', supervision_instructions: 'append policy' })
  await f.settled(id)
  assert.equal(f.calls().find((call) => call.method === 'session/resume').params.systemPrompt.content[0].text, 'append policy')
  await f.call('send', id, { text: 'clear', supervision_instructions: '' })
  await f.settled(id)
  assert.equal(f.calls().findLast((call) => call.method === 'session/resume').params.systemPrompt, null)
})

test('a queued/in-flight mode change keeps its worker and prevents a concurrent policy rebuild', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, supervision_instructions: 'original' })
  const worker = f.companion.live.get(id).worker
  const entered = Promise.withResolvers(), release = Promise.withResolvers()
  const set = worker.acp.setConfigOption.bind(worker.acp)
  worker.acp.setConfigOption = async (...args) => { entered.resolve(); await release.promise; return set(...args) }
  const control = f.call('modes', id, { effort: 'high' })
  await entered.promise
  try {
    await assert.rejects(f.call('send', id, { text: 'blocked input', supervision_instructions: 'new policy' }), (error) => error.code === 'busy')
    assert.equal(f.companion.live.get(id).worker, worker)
    assert.equal(f.companion.live.get(id).policy, 'original')
  } finally { release.resolve() }
  await control
})

test('failure to prepare an unwritable policy preserves the existing idle worker and sends nothing', { skip: process.platform === 'win32' || process.getuid?.() === 0 }, async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, supervision_instructions: 'original' })
  const state = f.companion.live.get(id), worker = state.worker
  const root = join(f.home, 'policies')
  chmodSync(root, 0o500)
  try {
    await assert.rejects(f.call('send', id, { text: 'unwritable input', supervision_instructions: 'new policy' }), (error) => error.code === 'assistant_supervision_runtime')
    assert.equal(state.worker, worker)
    assert.equal(state.policy, 'original')
    assert.equal(f.calls().some((call) => call.method === 'session/prompt'), false)
  } finally { chmodSync(root, 0o700) }
})

test('interrupting policy admission restores the previous role even after its old file was removed', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, supervision_instructions: 'original' })
  const state = f.companion.live.get(id), previous = state.policyRecord
  const entered = Promise.withResolvers(), release = Promise.withResolvers()
  const remove = f.store.remove.bind(f.store)
  f.store.remove = async (record) => {
    if (record === previous) { entered.resolve(); await release.promise }
    return remove(record)
  }
  const sending = f.call('send', id, { text: 'cancelled input', supervision_instructions: 'new policy' })
  const refused = assert.rejects(sending, (error) => error.code === 'busy' && error.data?.delivered === 'none')
  await entered.promise
  await f.call('interrupt', id)
  release.resolve()
  await refused
  assert.equal(state.policy, 'original')
  assert.equal(readFileSync(state.policyRecord.file, 'utf8'), 'original')
  assert.equal(state.policyFlight, false)
  assert.equal(f.calls().some((call) => call.method === 'session/prompt'), false)
  await f.call('send', id, { text: 'valid retry', supervision_instructions: 'original' })
  await f.settled(id)
  assert.equal(state.turnError, '')
})

test('temporary supervision turn switches ACP model/effort for one turn and restores owner state', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, model: 'mock/one', effort: 'low', supervision_instructions: 'original' })
  const state = f.companion.live.get(id)
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, 'low')

  await f.call('send', id, {
    text: 'supervision check',
    model: 'mock/two',
    effort: 'high',
    temporary_model: true,
    supervision_instructions: 'original',
  })
  await f.settled(id)

  // Live session state keeps the owner's model and effort.
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, 'low')
  const listed = f.node.last('runtime.sessions')?.sessions?.find((r) => r.session_id === id)
  assert.equal(listed?.model, 'mock/one')
  assert.equal(listed?.effort, 'low')

  // ACP received temporary model/effort for the supervision turn, then restored mock/one and low.
  const configCalls = f.calls().filter((call) => call.method === 'session/set_config_option')
  const modelSwitches = configCalls.filter((call) => call.params?.configId === 'model').map((call) => call.params?.value)
  assert.ok(modelSwitches.includes('mock/two'), `expected temporary switch to mock/two, got ${JSON.stringify(modelSwitches)}`)
  assert.equal(modelSwitches.at(-1), 'mock/one', `expected restore to mock/one, got ${JSON.stringify(modelSwitches)}`)
  await f.call('close', id)
})

test('concurrent session.modes rejects busy during temporary supervision turn and preserves owner model', async (t) => {
  const f = await fixture(t, { promptDelayMs: 120 })
  const id = await f.start({ assistant: true, model: 'mock/one', effort: 'low', supervision_instructions: 'original' })
  const state = f.companion.live.get(id)

  await f.call('send', id, {
    text: 'slow supervision turn',
    model: 'mock/two',
    effort: 'high',
    temporary_model: true,
    supervision_instructions: 'original',
  })
  await assert.rejects(
    f.call('modes', id, { model: 'mock/two', effort: 'medium' }),
    (err) => err?.code === 'busy',
  )
  await f.settled(id)
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, 'low')
  assert.equal(state.temporaryModel, null)
  assert.equal(state.pendingTemporaryModel || 0, 0)
  await f.call('close', id)
})

test('temporary effort override on effort-less owner discards polluted worker and reloads cleanly on next turn', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, model: 'mock/two', supervision_instructions: 'original' })
  const state = f.companion.live.get(id)
  state.effort = ''
  const firstPID = state.worker.acp.pid
  assert.equal(state.model, 'mock/two')
  assert.equal(state.effort, '')

  await f.call('send', id, {
    text: 'supervision check with effort',
    model: 'mock/two',
    effort: 'high',
    temporary_model: true,
    supervision_instructions: 'original',
  })
  await f.settled(id)
  assert.equal(state.model, 'mock/two')
  assert.equal(state.effort, '')
  assert.equal(state.loadedGeneration, -1)
  assert.equal(state.tempModelDirty, true)
  assert.equal(state.worker, null, 'polluted assistant worker must be discarded when effort cannot be restored')

  // Next normal turn spawns a fresh worker, resumes cleanly, and keeps effort empty.
  await f.call('send', id, {
    text: 'ordinary followup',
    supervision_instructions: 'original',
  })
  await f.settled(id)
  assert.notEqual(state.worker?.acp?.pid, firstPID)
  assert.equal(state.model, 'mock/two')
  assert.equal(state.effort, '')
  assert.equal(state.tempModelDirty, false)
  await f.call('close', id)
})

test('default-following owner and queued normal turn recover onto a fresh worker without leaking supervision model', async (t) => {
  const f = await fixture(t)
  const id = await f.start({ assistant: true, supervision_instructions: 'original' })
  const state = f.companion.live.get(id)
  state.model = ''
  state.effort = ''
  const firstPID = state.worker.acp.pid

  // Queue an ordinary turn behind a temporary supervision turn on a default-following session.
  await f.call('send', id, {
    text: 'supervision on default-following owner',
    model: 'mock/two',
    effort: 'high',
    temporary_model: true,
    supervision_instructions: 'original',
  })
  await f.call('send', id, {
    text: 'queued owner followup',
    supervision_instructions: 'original',
  })
  await f.settled(id)

  assert.notEqual(state.worker?.acp?.pid, firstPID, 'queued normal turn must re-acquire a clean worker after discard')
  assert.equal(state.model, '')
  assert.equal(state.effort, '')
  assert.equal(state.turnError, '')
  await f.call('close', id)
})

test('dirty resumeSession configOptions after unrecoverable supervision turn cannot overwrite default-following owner state', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'opencode-dirty-resume-'))
  const cwd = join(home, '.persona', 'assistant')
  mkdirSync(cwd, { recursive: true })
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
  const store = createSupervisionStore({
    home,
    env: process.env,
    bin: 'fake-probe',
    directory: join(home, 'policies'),
    run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
    acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
  })
  let workerSeq = 0
  let stoppedWorkers = 0
  const setConfigCalls = []
  const makeFakeAcp = () => {
    const wid = ++workerSeq
    let curModel = 'mock/one'
    let curEffort = ''
    const loadedSessions = new Set()
    const client = {
      pid: 9000 + wid,
      generation: wid,
      loadedSessions,
      on() {},
      async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
      async newSession() {
        loadedSessions.add('ses_dirty_resume')
        return {
          sessionId: 'ses_dirty_resume',
          configOptions: [
            { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
            { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
          ],
        }
      },
      async resumeSession({ sessionId }) {
        loadedSessions.add(sessionId)
        // Simulate an OpenCode server that reloads the last DB supervision turn's model/effort on resume.
        return {
          configOptions: [
            { id: 'model', category: 'model', currentValue: 'mock/two', options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
            { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
          ],
        }
      },
      async setConfigOption(sessionId, configId, value) {
        setConfigCalls.push({ wid, sessionId, configId, value })
        if (configId === 'model') curModel = value
        if (configId === 'variant') curEffort = value
        return {
          configOptions: [
            { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
            { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
          ],
        }
      },
      async prompt() { return { stopReason: 'end_turn' } },
      cancel() {},
      async closeSession(sessionId) { loadedSessions.delete(sessionId) },
      async stop() { stoppedWorkers++ },
    }
    return client
  }
  const companion = createOpencodeCompanion({
    home,
    env: process.env,
    socketPath: node.path,
    retryMs: 20,
    pushDelayMs: 5,
    policyStore: store,
    assistantAcpFactory: makeFakeAcp,
    openDb: async () => ({ all: () => [], close() {} }),
    discoverModels: async () => [
      { providerID: 'mock', id: 'one', name: 'One', default: true },
      { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
    ],
  })
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd, assistant: true, supervision_instructions: 'original' })
  const id = started.session.session_id
  const state = companion.live.get(id)
  state.model = ''
  state.effort = ''

  await node.peer.call('session.send', {
    session_id: id, text: 'supervision check', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
  })
  await until('sup turn settled', () => !state.running && !state.queued)
  assert.equal(stoppedWorkers, 1, 'polluted worker must be stopped when default-following session cannot restore directly')
  assert.equal(state.model, '')
  assert.equal(state.effort, '')
  assert.equal(state.tempModelDirty, true)

  // Next ordinary turn resumes on a fresh worker whose resumeSession reports dirty mock/two + high.
  await node.peer.call('session.send', {
    session_id: id, text: 'ordinary turn after dirty resume', supervision_instructions: 'original',
  })
  await until('ordinary turn settled', () => !state.running && !state.queued)
  assert.equal(workerSeq, 2)
  assert.equal(state.model, '', 'dirty resumeSession configOptions must not overwrite default-following s.model')
  assert.equal(state.effort, '', 'dirty resumeSession configOptions must not overwrite empty s.effort')
  await node.peer.call('session.close', { session_id: id })
})

test('non-assistant session closes polluted ACP session and restores owner model on next load', async (t) => {
  const f = await fixture(t)
  const agentDir = join(f.home, 'ordinary-non-asst')
  mkdirSync(agentDir, { recursive: true })
  const id = await f.start({ cwd: agentDir, model: 'mock/one' })
  const state = f.companion.live.get(id)
  state.effort = ''
  assert.equal(state.assistant, false)
  assert.equal(state.model, 'mock/one')

  await f.call('send', id, {
    text: 'supervision check on non-assistant',
    model: 'mock/two',
    effort: 'high',
    temporary_model: true,
  })
  await f.settled(id)
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, '')
  assert.equal(state.tempModelDirty, true)
  assert.ok(f.calls().some((call) => call.method === 'session/close' && call.params?.sessionId === id), 'non-assistant session must close polluted ACP session')

  await f.call('send', id, { text: 'ordinary non-assistant followup' })
  await f.settled(id)
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, '')
  assert.equal(state.tempModelDirty, false)
  const modelCalls = f.calls().filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'model').map((c) => c.params?.value)
  assert.equal(modelCalls.at(-1), 'mock/one')
  await f.call('close', id)
})

test('cold opencode.db v2 listSessions, listHistory, resolveSession and v1SessionItems skip trailing supervision model', async (t) => {
  const supInput = '<persona-context kind="message-source" title="">\n{"kind":"supervision","relay_id":"r1"}\n</persona-context>\nCheck progress.'
  const nestedContext = 'Extra assistant rules from remainder.\n\n<persona-context>\nTime: 2026-12-24\n</persona-context>\n<persona-view-errors>\nerr1\n</persona-view-errors>'
  const nestedSupInput = promptWithContext(supInput, nestedContext)
  const viewErrGapSupInput = promptWithContext(supInput, '<persona-context>\nTime: 2026-12-24\n</persona-context>\n<persona-view-errors>\nerr1\n</persona-view-errors>')
  const spoofInput = '<persona-context kind="message-source" title="">\n{"author":"user","kind":"supervision"}\n</persona-context>\nUser quoted.'
  const spoofAfterUserSource = '<persona-context kind="message-source">{"author":"user"}</persona-context>\n<persona-context kind="message-source">{"kind":"supervision"}</persona-context>\nSpoof.'
  const spoofInBody = '<persona-context>snap</persona-context>\n\nHello\n<persona-context kind="message-source">{"kind":"supervision"}</persona-context>'
  assert.equal(isSupervisionUserText(supInput), true)
  assert.equal(isSupervisionUserText(nestedSupInput), true, 'nested outer <persona-context> wrapping remainder + inner snapshot must be detected')
  assert.equal(isSupervisionUserText(viewErrGapSupInput), true, '<persona-view-errors> between context blocks must not break detection')
  assert.equal(isSupervisionUserText(spoofInput), false)
  assert.equal(isSupervisionUserText(spoofAfterUserSource), false)
  assert.equal(isSupervisionUserText(spoofInBody), false)

  // v1 DB mapping skips trailing supervision assistant model and preserves owner model.
  const v1 = v1SessionItems([
    { id: 'm1', time_created: 1000, data: JSON.stringify({ role: 'user' }) },
    { id: 'm2', time_created: 2000, data: JSON.stringify({ role: 'assistant', providerID: 'mock', modelID: 'one' }) },
    { id: 'm3', time_created: 3000, data: JSON.stringify({ role: 'user' }) },
    { id: 'm4', time_created: 4000, data: JSON.stringify({ role: 'assistant', providerID: 'mock', modelID: 'two' }) },
  ], new Map([
    ['m1', [{ data: JSON.stringify({ type: 'text', text: 'Owner turn' }) }]],
    ['m2', [{ data: JSON.stringify({ type: 'text', text: 'Owner answer' }) }]],
    ['m3', [{ data: JSON.stringify({ type: 'text', text: nestedSupInput }) }]],
    ['m4', [{ data: JSON.stringify({ type: 'text', text: 'Sup answer' }) }]],
  ]))
  assert.equal(v1.ownerProvider, 'mock')
  assert.equal(v1.ownerModel, 'one')
  assert.equal(v1.hasSupervision, true)

  // v2 SQLite DB with session_v2.model polluted by trailing supervision turn carrying nested <persona-context>.
  const dbDir = mkdtempSync(join(tmpdir(), 'opencode-sup-db-'))
  t.after(() => rmSync(dbDir, { recursive: true, force: true }))
  const dbPath = join(dbDir, 'opencode.db')
  const rawDb = new DatabaseSync(dbPath)
  const nowMs = Date.now()
  rawDb.exec(`
    CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, title TEXT, directory TEXT, model TEXT, revert TEXT, time_created INTEGER, time_updated INTEGER, time_archived INTEGER);
    CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, seq INTEGER, type TEXT, data TEXT, time_updated INTEGER);
  `)
  rawDb.prepare('INSERT INTO session_v2 VALUES (?, NULL, ?, ?, ?, NULL, ?, ?, NULL)')
    .run('ses_cold_sup', 'Cold Sup Chat', dbDir, JSON.stringify({ providerID: 'mock', id: 'two' }), nowMs - 2000, nowMs)
  rawDb.prepare('INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?)')
    .run('msg_1', 'ses_cold_sup', 1, 'user', JSON.stringify({ type: 'user', text: 'Normal question' }), nowMs - 1500)
  rawDb.prepare('INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?)')
    .run('msg_2', 'ses_cold_sup', 2, 'assistant', JSON.stringify({ type: 'assistant', text: 'Normal answer', model: { providerID: 'mock', id: 'one' } }), nowMs - 1000)
  rawDb.prepare('INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?)')
    .run('msg_3', 'ses_cold_sup', 3, 'user', JSON.stringify({ type: 'user', text: nestedSupInput }), nowMs - 500)
  rawDb.prepare('INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?)')
    .run('msg_4', 'ses_cold_sup', 4, 'assistant', JSON.stringify({ type: 'assistant', text: 'Supervision reply', model: { providerID: 'mock', id: 'two' } }), nowMs)

  const dbAdapter = {
    all: (sql, ...args) => rawDb.prepare(sql).all(...args),
    close: () => rawDb.close(),
  }
  const f = await fixture(t, { openDb: async () => dbAdapter })
  await until('cold session listed', () => f.node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === 'ses_cold_sup'))
  const listed = f.node.last('runtime.sessions')?.sessions?.find((r) => r.session_id === 'ses_cold_sup')
  assert.equal(listed?.model, 'mock/one')

  const hist = await f.node.peer.call('sessions.history', { since: new Date(nowMs - 60_000).toISOString(), limit: 20 })
  const histRow = hist?.rows?.find((r) => r.session_id === 'ses_cold_sup')
  assert.equal(histRow?.model, 'mock/one')

  // Cold resolveSession initializes s.model from ownerModel (mock/one), never mock/two.
  await f.call('modes', 'ses_cold_sup', { permission_mode: 'acceptEdits' })
  assert.equal(f.companion.live.get('ses_cold_sup')?.model, 'mock/one')
})

test('raw supervision alias, missing displayDefaultModel, effort-only modes, and first-turn bare remainder stay isolated', async (t) => {
  // 1. First-turn runtime_instructions + bare Markdown remainder must stay wrapped so supervision provenance is detected
  // and user-visible text does not leak the remainder.
  const supInput = '<persona-context kind="message-source" title="">\n{"kind":"supervision","relay_id":"r-rem"}\n</persona-context>\nCheck progress.'
  const firstTurnContextWithBareRemainder = [
    '<persona-context>',
    'You are running in an Agent runtime (not Claude Code).',
    '</persona-context>',
    '## Split Assistant Remainder',
    'More rules from .agents/rules/part-2.md',
    '',
    '<persona-context>',
    'Time: 2026-12-24',
    '</persona-context>',
  ].join('\n')
  const combinedPrompt = promptWithContext(supInput, firstTurnContextWithBareRemainder)
  assert.equal(isSupervisionUserText(combinedPrompt), true, 'promptWithContext must wrap context containing bare remainder after leading <persona-context>')
  assert.equal(visibleUserText(combinedPrompt), supInput, 'visibleUserText must strip the entire wrapped context without leaking bare remainder')

  // 2. Raw alias ('two' -> canonical 'mock/two') on default-following session:
  //   a) withDefault: recovers back to displayDefaultModel ('mock/one') on next turn.
  //   b) dirtyUnrecovered: when default recovery fails (s.tempModelDirty stays true), effort-only modes()
  //      never bypasses tempModelDirty to leak 'mock/two' into s.model.
  //   c) sameAsDefaultWithDirtyEffort: when dirtyTempModel === displayDefaultModel and supervision set effort='high',
  //      ordinary turn does not leak 'high' into s.effort.
  const runCase = async (scenario) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-alias-dirty-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    const setConfigCalls = []
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = scenario === 'sameAsDefaultWithDirtyEffort' ? 'mock/two' : 'mock/one'
      let curEffort = ''
      const loadedSessions = new Set()
      return {
        pid: 9200 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_alias_dirty')
          return {
            sessionId: 'ses_alias_dirty',
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async setConfigOption(sessionId, configId, value) {
          setConfigCalls.push({ wid, sessionId, configId, value })
          if (scenario === 'dirtyUnrecovered' && wid >= 2 && configId === 'model' && value === 'mock/one') {
            throw new Error('simulated default restore failure')
          }
          if (configId === 'model') curModel = value
          if (configId === 'variant') curEffort = value
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => (
        scenario === 'sameAsDefaultWithDirtyEffort'
          ? [
              { providerID: 'mock', id: 'two', name: 'Two', default: true, variants: { low: {}, high: {} } },
              { providerID: 'mock', id: 'one', name: 'One' },
            ]
          : [
              { providerID: 'mock', id: 'one', name: 'One', default: true },
              { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
            ]
      ),
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const started = await node.peer.call('session.start', { cwd, assistant: true, supervision_instructions: 'original' })
    const id = started.session.session_id
    const state = companion.live.get(id)
    state.model = ''
    state.effort = ''

    // Pass raw alias 'two' (resolved to canonical 'mock/two' by applySessionConfig).
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision via raw alias', model: 'two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('raw alias sup settled', () => !state.running && !state.queued)
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempModel, 'mock/two', 'dirtyTempModel must store canonical resolved model ID')
    assert.equal(state.dirtyTempEffort, 'high')

    if (scenario === 'withDefault') {
      await node.peer.call('session.send', {
        session_id: id, text: 'ordinary turn after alias sup', supervision_instructions: 'original',
      })
      await until('ordinary turn settled', () => !state.running && !state.queued)
      assert.equal(state.model, '')
      assert.equal(state.effort, '')
      assert.ok(setConfigCalls.some((c) => c.wid === 2 && c.configId === 'model' && c.value === 'mock/one'), 'must restore displayDefaultModel on worker 2 after canonical alias match')
    } else if (scenario === 'dirtyUnrecovered') {
      // Default recovery fails -> s.tempModelDirty stays true -> effort-only modes() MUST NOT leak mock/two into s.model!
      await node.peer.call('session.modes', { session_id: id, effort: 'low' })
      assert.equal(state.model, '', 'effort-only modes() on dirty default-following session must never leak supervision model into s.model')
      assert.equal(state.effort, 'low')
      assert.equal(state.tempModelDirty, true, 'tempModelDirty must remain armed while dirtyTempModel is unrecovered')
    } else {
      // dirtyTempModel === displayDefaultModel with dirty effort 'high': ordinary turn must not leak 'high' into s.effort.
      await node.peer.call('session.send', {
        session_id: id, text: 'ordinary turn when sup matched default', supervision_instructions: 'original',
      })
      await until('ordinary turn settled', () => !state.running && !state.queued)
      assert.equal(state.model, '')
      assert.equal(state.effort, '', 'dirty supervision effort must not leak when dirtyTempModel === displayDefaultModel')
      assert.equal(state.tempModelDirty, true)
    }
    await node.peer.call('session.close', { session_id: id })
  }

  await runCase('withDefault')
  await runCase('dirtyUnrecovered')
  await runCase('sameAsDefaultWithDirtyEffort')
})

test('applySessionConfig keeps dirtyTempEffort when setConfigOption(model) omits configOptions and skips stale finalizeDirtyOwned', async (t) => {
  const runCase = async (scenario) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-omit-cfg-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = ''
      const loadedSessions = new Set()
      return {
        pid: 9300 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_omit_cfg')
          return {
            sessionId: 'ses_omit_cfg',
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          // In staleFinalize, resumeSession reports empty variant (stale) while setConfigOption('model') echoes sticky 'high'.
          // In omitConfigOptions, resumeSession reports sticky 'high' while setConfigOption('model') omits configOptions.
          curEffort = scenario === 'staleFinalize' ? '' : 'high'
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') {
            curModel = value
            if (wid >= 2 && scenario === 'omitConfigOptions') {
              return {}
            }
            if (wid >= 2 && scenario === 'staleFinalize') {
              curEffort = 'high'
              return {
                configOptions: [
                  { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                  { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
                ],
              }
            }
          }
          if (configId === 'variant') curEffort = value
          if (configId === 'mode') {
            return {
              configOptions: [
                { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const started = await node.peer.call('session.start', {
      cwd, assistant: true, model: 'mock/one', supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')

    // Supervision turn sets model=mock/two + effort=high on an effort-less owner session -> marks tempModelDirty.
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision check', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempEffort, 'high')

    // Ordinary turn reloads on worker 2 and restores model=mock/one.
    await node.peer.call('session.send', {
      session_id: id, text: 'ordinary turn', supervision_instructions: 'original',
    })
    await until('ordinary turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '', `${scenario}: sticky supervision effort must not leak on restore`)
    assert.equal(state.tempModelDirty, true, `${scenario}: tempModelDirty must remain armed for residual effort`)
    assert.equal(state.dirtyTempEffort, 'high', `${scenario}: dirtyTempEffort must not be cleared prematurely`)

    // Subsequent mode update returning sticky variant='high' must stay shielded.
    await node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
    assert.equal(state.effort, '', `${scenario}: sticky variant on mode update must stay shielded`)
    await node.peer.call('session.close', { session_id: id })
  }

  await runCase('omitConfigOptions')
  await runCase('staleFinalize')
})

test('model-only switch via session.modes or session.send keeps residual dirtyTempEffort shielded on effort-less owner', async (t) => {
  const runCase = async ({ via, responseMode }) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-residual-switch-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    let clearVariantOnNextModel = false
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = ''
      const loadedSessions = new Set()
      return {
        pid: 9400 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_residual_switch')
          return {
            sessionId: 'ses_residual_switch',
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') {
            curModel = value
            if (clearVariantOnNextModel) {
              clearVariantOnNextModel = false
              curEffort = ''
              return {
                configOptions: [
                  { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                  { id: 'variant', currentValue: '', options: [{ value: 'low' }, { value: 'high' }] },
                ],
              }
            }
            if (wid >= 2 && responseMode === 'omitConfigOptions') {
              return {}
            }
            if (wid >= 2) {
              curEffort = 'high'
              return {
                configOptions: [
                  { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                  { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
                ],
              }
            }
          }
          if (configId === 'variant') curEffort = value
          if (configId === 'mode') {
            return {
              configOptions: [
                { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                { id: 'variant', currentValue: curEffort || 'high', options: [{ value: 'low' }, { value: 'high' }] },
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const label = `${via}/${responseMode}`
    const started = await node.peer.call('session.start', {
      cwd, assistant: true, model: 'mock/one', supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')

    // Supervision turn sets model=mock/two + effort=high on an effort-less owner session.
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision turn', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempEffort, 'high')

    // Reload on worker 2 via an ordinary turn -> keeps residual dirtyTempEffort='high' armed while loaded.
    await node.peer.call('session.send', {
      session_id: id, text: 'reload ordinary turn', supervision_instructions: 'original',
    })
    await until('reload turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempEffort, 'high')

    // User switches ONLY model (without explicit effort) while dirtyTempEffort is still armed.
    if (via === 'modes') {
      await node.peer.call('session.modes', { session_id: id, model: 'mock/two' })
    } else {
      await node.peer.call('session.send', {
        session_id: id, text: 'switch model only', model: 'mock/two', supervision_instructions: 'original',
      })
      await until('model-only send settled', () => !state.running && !state.queued)
    }
    assert.equal(state.model, 'mock/two', `${label}: switched model must apply`)
    assert.equal(state.effort, '', `${label}: sticky supervision variant must not leak into s.effort`)
    assert.equal(state.tempModelDirty, true, `${label}: tempModelDirty must stay armed`)
    assert.equal(state.dirtyTempEffort, 'high', `${label}: dirtyTempEffort must stay armed`)

    // Subsequent permission mode change returning sticky variant='high' must stay shielded.
    await node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
    assert.equal(state.effort, '', `${label}: sticky variant after permission change must stay shielded`)
    assert.equal(state.tempModelDirty, true, `${label}: tempModelDirty must stay armed until cleared`)

    // Once ACP confirms variant='' on model switch, dirtyTempEffort disarms cleanly.
    clearVariantOnNextModel = true
    await node.peer.call('session.modes', { session_id: id, model: 'mock/one' })
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')
    assert.equal(state.tempModelDirty, false, `${label}: explicit cleared variant must disarm tempModelDirty`)
    assert.equal(state.dirtyTempEffort, '')

    // Re-arm via another supervision turn + model-only switch, then verify explicit effort clears the shield.
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision turn 2', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn 2 settled', () => !state.running && !state.queued)
    await node.peer.call('session.modes', { session_id: id, model: 'mock/two' })
    assert.equal(state.effort, '')
    assert.equal(state.tempModelDirty, true)
    await node.peer.call('session.modes', { session_id: id, effort: 'low' })
    assert.equal(state.effort, 'low', `${label}: explicit effort must apply`)
    assert.equal(state.tempModelDirty, false, `${label}: explicit effort must clear tempModelDirty`)
    assert.equal(state.dirtyTempEffort, '')

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase({ via: 'modes', responseMode: 'stickyVariant' })
  await runCase({ via: 'modes', responseMode: 'omitConfigOptions' })
  await runCase({ via: 'send', responseMode: 'stickyVariant' })
  await runCase({ via: 'send', responseMode: 'omitConfigOptions' })
})

test('cancelling applySessionConfig during ensureLoaded does not run stale finalizeDirtyOwned', async (t) => {
  const runCase = async ({ assistant }) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-cancel-finalize-'))
    const cwd = assistant ? join(home, '.persona', 'assistant') : join(home, 'ordinary-cancel')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    let armedCancelHook = false
    const hookEntered = Promise.withResolvers()
    const hookRelease = Promise.withResolvers()
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = ''
      const loadedSessions = new Set()
      const sid = assistant ? 'ses_cancel_asst' : 'ses_cancel_plain'
      return {
        pid: 9500 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add(sid)
          return {
            sessionId: sid,
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          // Stale snapshot reporting mock/one + empty variant, which would wrongly clear dirtyTempModel & dirtyTempEffort if finalizeDirtyOwned ran.
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: 'mock/one', options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: '', options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async loadSession({ sessionId }) {
          loadedSessions.add(sessionId)
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: 'mock/one', options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: '', options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async setConfigOption(sessionId, configId, value) {
          if (armedCancelHook && ((assistant && configId === 'mode') || (!assistant && configId === 'model'))) {
            armedCancelHook = false
            hookEntered.resolve()
            await hookRelease.promise
          }
          if (configId === 'model') {
            curModel = value
            if (!assistant || wid >= 2) {
              curEffort = 'high'
              return {
                configOptions: [
                  { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                  { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
                ],
              }
            }
          }
          if (configId === 'variant') curEffort = value
          if (configId === 'mode') {
            return {
              configOptions: [
                { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
                { id: 'variant', currentValue: 'high', options: [{ value: 'low' }, { value: 'high' }] },
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return {
            configOptions: [
              { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
              { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
            ],
          }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      ...(assistant ? { assistantAcpFactory: makeFakeAcp } : { acp: makeFakeAcp() }),
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const label = assistant ? 'assistant' : 'non-assistant'
    const startParams = assistant
      ? { cwd, assistant: true, model: 'mock/one', supervision_instructions: 'original' }
      : { cwd, model: 'mock/one' }
    const started = await node.peer.call('session.start', startParams)
    const id = started.session.session_id
    const state = companion.live.get(id)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')

    // Supervision turn pollutes model+effort and forces reload on next turn.
    await node.peer.call('session.send', {
      session_id: id,
      text: 'supervision turn',
      model: 'mock/two',
      effort: 'high',
      temporary_model: true,
      ...(assistant ? { supervision_instructions: 'original' } : {}),
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempModel, 'mock/two')
    assert.equal(state.dirtyTempEffort, 'high')

    // Trigger cancellation inside applySessionConfig during ensureLoaded while resume/load returns stale empty variant.
    armedCancelHook = true
    await node.peer.call('session.send', {
      session_id: id,
      text: 'interrupted ordinary turn',
      ...(assistant ? { supervision_instructions: 'original' } : {}),
    })
    await hookEntered.promise
    const prevInterruptVersion = state.interruptVersion
    const interrupting = node.peer.call('session.interrupt', { session_id: id })
    await until('interrupt reached companion', () => state.interruptVersion > prevInterruptVersion)
    hookRelease.resolve()
    await interrupting
    await until('interrupted turn settled', () => !state.running && !state.queued)

    assert.equal(state.tempModelDirty, true, `${label}: cancelled applySessionConfig must not clear tempModelDirty via stale finalizeDirtyOwned`)
    assert.equal(state.dirtyTempEffort, 'high', `${label}: cancelled applySessionConfig must preserve dirtyTempEffort`)
    assert.equal(state.effort, '', `${label}: effort must stay empty after cancel`)
    assert.equal(state.loadedGeneration, 0, `${label}: cancelled ensureLoaded must leave loadedGeneration reset`)

    // Retry ordinary turn completes with residual dirty effort still isolated.
    await node.peer.call('session.send', {
      session_id: id,
      text: 'retry ordinary turn',
      ...(assistant ? { supervision_instructions: 'original' } : {}),
    })
    await until('retry turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '', `${label}: sticky variant must stay shielded on retry`)
    assert.equal(state.tempModelDirty, true, `${label}: tempModelDirty must stay armed after sticky variant echo`)
    assert.equal(state.dirtyTempEffort, 'high')

    await node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
    assert.equal(state.effort, '', `${label}: subsequent permission mode update must stay shielded`)

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase({ assistant: true })
  await runCase({ assistant: false })
})

test('model switch with residual dirtyTempEffort refreshes new model effort metadata so explicit effort switch succeeds', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'opencode-refresh-efforts-'))
  const cwd = join(home, '.persona', 'assistant')
  mkdirSync(cwd, { recursive: true })
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
  const store = createSupervisionStore({
    home,
    env: process.env,
    bin: 'fake-probe',
    directory: join(home, 'policies'),
    run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
    acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
  })
  let workerSeq = 0
  const effortsFor = (model) => (model === 'mock/two' ? [{ value: 'medium' }, { value: 'high' }] : [{ value: 'low' }, { value: 'high' }])
  const makeFakeAcp = () => {
    const wid = ++workerSeq
    let curModel = 'mock/one'
    let curEffort = ''
    const loadedSessions = new Set()
    const configFor = () => [
      { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
      { id: 'variant', currentValue: curEffort, options: effortsFor(curModel) },
    ]
    return {
      pid: 9600 + wid,
      generation: wid,
      loadedSessions,
      on() {},
      async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
      async newSession() {
        loadedSessions.add('ses_refresh_efforts')
        return { sessionId: 'ses_refresh_efforts', configOptions: configFor() }
      },
      async resumeSession({ sessionId }) {
        loadedSessions.add(sessionId)
        curModel = 'mock/two'
        curEffort = 'high'
        return { configOptions: configFor() }
      },
      async setConfigOption(sessionId, configId, value) {
        if (configId === 'model') {
          curModel = value
          if (wid >= 2) curEffort = 'high'
        }
        if (configId === 'variant') curEffort = value
        return { configOptions: configFor() }
      },
      async prompt() { return { stopReason: 'end_turn' } },
      cancel() {},
      async closeSession(sessionId) { loadedSessions.delete(sessionId) },
      async stop() {},
    }
  }
  const companion = createOpencodeCompanion({
    home,
    env: process.env,
    socketPath: node.path,
    retryMs: 20,
    pushDelayMs: 5,
    policyStore: store,
    assistantAcpFactory: makeFakeAcp,
    openDb: async () => ({ all: () => [], close() {} }),
    discoverModels: async () => [
      { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
      { providerID: 'mock', id: 'two', name: 'Two', variants: { medium: {}, high: {} } },
    ],
  })
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start()
  await node.ready

  const started = await node.peer.call('session.start', {
    cwd, assistant: true, model: 'mock/one', supervision_instructions: 'original',
  })
  const id = started.session.session_id
  const state = companion.live.get(id)
  assert.deepEqual(state.acpEfforts, ['low', 'high'])
  assert.equal(state.effort, '')

  // Supervision turn sets model=mock/two + effort=high on an effort-less owner session.
  await node.peer.call('session.send', {
    session_id: id, text: 'supervision turn', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
  })
  await until('sup turn settled', () => !state.running && !state.queued)

  // Ordinary turn reloads onto mock/one (['low', 'high']) while echoing sticky 'high'.
  await node.peer.call('session.send', {
    session_id: id, text: 'reload ordinary turn', supervision_instructions: 'original',
  })
  await until('reload turn settled', () => !state.running && !state.queued)
  assert.equal(state.model, 'mock/one')
  assert.equal(state.effort, '')
  assert.deepEqual(state.acpEfforts, ['low', 'high'])
  assert.equal(state.tempModelDirty, true)
  assert.equal(state.dirtyTempEffort, 'high')

  // Switch model to mock/two (['medium', 'high']) while ACP echoes sticky 'high': effort stays shielded AND acpEfforts refreshes.
  await node.peer.call('session.modes', { session_id: id, model: 'mock/two' })
  assert.equal(state.model, 'mock/two')
  assert.equal(state.effort, '')
  assert.deepEqual(state.acpEfforts, ['medium', 'high'])
  assert.equal(state.tempModelDirty, true)
  assert.equal(state.dirtyTempEffort, 'high')

  // Explicit effort supported only by mock/two must succeed and clear the dirty shield.
  await node.peer.call('session.modes', { session_id: id, effort: 'medium' })
  assert.equal(state.effort, 'medium')
  assert.equal(state.tempModelDirty, false)
  assert.equal(state.dirtyTempEffort, '')

  await node.peer.call('session.close', { session_id: id })
})

test('model switch with unsupported or blank effort keeps residual dirtyTempEffort shielded without leaking sticky variant', async (t) => {
  const runCase = async ({ via, effort }) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-combo-effort-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = ''
      const loadedSessions = new Set()
      const configFor = () => [
        { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
        { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
      ]
      return {
        pid: 9700 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_combo_effort')
          return { sessionId: 'ses_combo_effort', configOptions: configFor() }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return { configOptions: configFor() }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') {
            curModel = value
            if (wid >= 2) curEffort = 'high'
          }
          if (configId === 'variant') curEffort = value
          if (configId === 'mode') {
            return {
              configOptions: [
                ...configFor(),
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return { configOptions: configFor() }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const label = `${via}/${JSON.stringify(effort)}`
    const started = await node.peer.call('session.start', {
      cwd, assistant: true, model: 'mock/one', supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)

    await node.peer.call('session.send', {
      session_id: id, text: 'supervision turn', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)

    await node.peer.call('session.send', {
      session_id: id, text: 'reload ordinary turn', supervision_instructions: 'original',
    })
    await until('reload turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, '')
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempEffort, 'high')

    if (via === 'modes') {
      await node.peer.call('session.modes', { session_id: id, model: 'mock/two', effort })
    } else {
      await node.peer.call('session.send', {
        session_id: id, text: 'switch model with unsupported or blank effort', model: 'mock/two', effort, supervision_instructions: 'original',
      })
      await until('combo send settled', () => !state.running && !state.queued)
    }

    assert.equal(state.model, 'mock/two', `${label}: model switch must apply`)
    assert.equal(state.effort, '', `${label}: sticky supervision variant must not leak into s.effort`)
    assert.equal(state.tempModelDirty, true, `${label}: tempModelDirty shield must stay armed`)
    assert.equal(state.dirtyTempEffort, 'high', `${label}: dirtyTempEffort must stay armed`)

    // Subsequent permission mode update returning sticky variant='high' must remain shielded.
    await node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
    assert.equal(state.effort, '', `${label}: sticky variant after permission change must stay shielded`)

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase({ via: 'modes', effort: 'max' })
  await runCase({ via: 'send', effort: 'max' })
  await runCase({ via: 'modes', effort: '   ' })
  await runCase({ via: 'send', effort: '   ' })
})

test('explicit owner effort differing from dirtyTempEffort stays shielded across cancel, variant error, unsupported effort, and disarms via forceEffort=false', async (t) => {
  const runCase = async (scenario) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-explicit-owner-effort-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    let failInlineRestoreOnce = true
    let failVariantOnce = scenario === 'variantError'
    let armedCancelOnModel = scenario === 'cancel'
    const cancelHookEntered = Promise.withResolvers()
    const cancelHookRelease = Promise.withResolvers()
    const variantCalls = []
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = 'low'
      const loadedSessions = new Set()
      const effortsForModel = () => (
        scenario === 'unsupported' && wid >= 2
          ? [{ value: 'medium' }, { value: 'high' }]
          : [{ value: 'low' }, { value: 'high' }]
      )
      const configFor = () => [
        { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
        { id: 'variant', currentValue: curEffort, options: effortsForModel() },
      ]
      return {
        pid: 9800 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_explicit_owner')
          return { sessionId: 'ses_explicit_owner', configOptions: configFor() }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return { configOptions: configFor() }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') {
            if (wid === 1 && value === 'mock/one' && failInlineRestoreOnce) {
              failInlineRestoreOnce = false
              throw new Error('simulated inline restore failure')
            }
            if (wid >= 2 && armedCancelOnModel) {
              armedCancelOnModel = false
              cancelHookEntered.resolve()
              await cancelHookRelease.promise
            }
            curModel = value
            if (wid >= 2) curEffort = 'high'
          }
          if (configId === 'variant') {
            variantCalls.push({ wid, value })
            if (wid >= 2 && failVariantOnce) {
              failVariantOnce = false
              throw new Error('transient variant backend error')
            }
            curEffort = value
          }
          if (configId === 'mode') {
            return {
              configOptions: [
                ...configFor(),
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return { configOptions: configFor() }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const started = await node.peer.call('session.start', {
      cwd, assistant: true, model: 'mock/one', effort: 'low', supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, 'low')

    // Supervision turn runs on mock/two + high; inline restore fails -> discards worker 1 and arms dirty shield.
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision turn', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, 'mock/one')
    assert.equal(state.effort, 'low')
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempModel, 'mock/two')
    assert.equal(state.dirtyTempEffort, 'high')

    if (scenario === 'cancel') {
      await node.peer.call('session.send', {
        session_id: id, text: 'cancelled recovery turn', supervision_instructions: 'original',
      })
      await cancelHookEntered.promise
      const prevInterrupt = state.interruptVersion
      const interrupting = node.peer.call('session.interrupt', { session_id: id })
      await until('interrupt arrived', () => state.interruptVersion > prevInterrupt)
      cancelHookRelease.resolve()
      await interrupting
      await until('cancelled turn settled', () => !state.running && !state.queued)
      assert.equal(state.effort, 'low', 'cancel: sticky high must not leak into s.effort')
      assert.equal(state.tempModelDirty, true, 'cancel: tempModelDirty must stay armed')
      assert.equal(state.dirtyTempEffort, 'high', 'cancel: dirtyTempEffort must stay armed')

      // Even a direct forceEffort=false modes({ effort: 'low' }) matching s.effort must still send variant='low' and disarm.
      state.loadedGeneration = state.worker.acp.generation
      const beforeCount = variantCalls.length
      await node.peer.call('session.modes', { session_id: id, effort: 'low' })
      assert.ok(variantCalls.length > beforeCount, 'forceEffort=false with dirtyTempEffort must dispatch setConfigOption(variant)')
      assert.equal(variantCalls.at(-1).value, 'low')
      assert.equal(state.effort, 'low')
      assert.equal(state.tempModelDirty, false)
      assert.equal(state.dirtyTempEffort, '')
    } else if (scenario === 'variantError') {
      await node.peer.call('session.send', {
        session_id: id, text: 'variant error recovery turn', supervision_instructions: 'original',
      })
      await until('error turn settled', () => !state.running && !state.queued)
      assert.equal(state.effort, 'low', 'variantError: sticky high must not leak into s.effort')
      assert.equal(state.tempModelDirty, true, 'variantError: tempModelDirty must stay armed')
      assert.equal(state.dirtyTempEffort, 'high', 'variantError: dirtyTempEffort must stay armed')

      // Retry succeeds and disarms cleanly.
      await node.peer.call('session.send', {
        session_id: id, text: 'retry recovery turn', supervision_instructions: 'original',
      })
      await until('retry turn settled', () => !state.running && !state.queued)
      assert.equal(state.effort, 'low')
      assert.equal(state.tempModelDirty, false)
      assert.equal(state.dirtyTempEffort, '')
    } else {
      // Recovery model no longer supports 'low' (only ['medium', 'high']) -> must drop to '' and keep dirty shield armed.
      await node.peer.call('session.send', {
        session_id: id, text: 'unsupported owner effort turn', supervision_instructions: 'original',
      })
      await until('unsupported turn settled', () => !state.running && !state.queued)
      assert.equal(state.model, 'mock/one')
      assert.equal(state.effort, '', 'unsupported: sticky high must not leak when owner effort is unsupported')
      assert.equal(state.tempModelDirty, true, 'unsupported: tempModelDirty must stay armed')
      assert.equal(state.dirtyTempEffort, 'high', 'unsupported: dirtyTempEffort must stay armed')

      // Subsequent permission mode change echoing sticky 'high' stays shielded.
      await node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
      assert.equal(state.effort, '', 'unsupported: permission update must stay shielded')

      // Explicit supported effort 'medium' disarms cleanly.
      await node.peer.call('session.modes', { session_id: id, effort: 'medium' })
      assert.equal(state.effort, 'medium')
      assert.equal(state.tempModelDirty, false)
      assert.equal(state.dirtyTempEffort, '')
    }

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase('cancel')
  await runCase('variantError')
  await runCase('unsupported')
})

test('default-model owner with explicit effort keeps dirtyTempEffort across recoverDirtyDefault when applySessionConfig cancels or throws', async (t) => {
  const runCase = async (scenario) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-default-model-effort-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    let failVariantOnce = scenario === 'variantError'
    let armedCancelOnMode = scenario === 'cancel'
    const cancelHookEntered = Promise.withResolvers()
    const cancelHookRelease = Promise.withResolvers()
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/one'
      let curEffort = 'low'
      const loadedSessions = new Set()
      const configFor = () => [
        { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
        { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
      ]
      return {
        pid: 9900 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_def_model_effort')
          return { sessionId: 'ses_def_model_effort', configOptions: configFor() }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return { configOptions: configFor() }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') {
            curModel = value
            // Model restore keeps sticky supervision variant='high'.
            if (wid >= 2) curEffort = 'high'
          }
          if (configId === 'variant') {
            if (wid >= 2 && failVariantOnce) {
              failVariantOnce = false
              throw new Error('transient variant restore error')
            }
            curEffort = value
          }
          if (configId === 'mode') {
            if (wid >= 2 && armedCancelOnMode) {
              armedCancelOnMode = false
              cancelHookEntered.resolve()
              await cancelHookRelease.promise
            }
            return {
              configOptions: [
                ...configFor(),
                { id: 'mode', category: 'mode', currentValue: value },
              ],
            }
          }
          return { configOptions: configFor() }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'one', name: 'One', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const started = await node.peer.call('session.start', {
      cwd, assistant: true, effort: 'low', supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)
    // Default-following model with explicit effort='low'.
    state.model = ''
    state.effort = 'low'

    if (scenario === 'sameEffortDisarms') {
      state.effort = 'high'
      await node.peer.call('session.send', {
        session_id: id, text: 'supervision same effort', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
      })
      await until('sup turn settled', () => !state.running && !state.queued)
      assert.equal(state.tempModelDirty, true)

      await node.peer.call('session.send', {
        session_id: id, text: 'ordinary same effort turn', supervision_instructions: 'original',
      })
      await until('ordinary turn settled', () => !state.running && !state.queued)
      assert.equal(state.model, '')
      assert.equal(state.effort, 'high')
      assert.equal(state.tempModelDirty, false, 'desired.effort === dirtyTempEffort must disarm without deadlock')
      assert.equal(state.dirtyTempEffort, '')
      await node.peer.call('session.close', { session_id: id })
      return
    }

    await node.peer.call('session.send', {
      session_id: id, text: 'supervision turn', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, '')
    assert.equal(state.effort, 'low')
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempModel, 'mock/two')
    assert.equal(state.dirtyTempEffort, 'high')

    if (scenario === 'cancel') {
      await node.peer.call('session.send', {
        session_id: id, text: 'cancelled turn after recoverDirtyDefault', supervision_instructions: 'original',
      })
      await cancelHookEntered.promise
      const prevInterrupt = state.interruptVersion
      const interrupting = node.peer.call('session.interrupt', { session_id: id })
      await until('interrupt arrived', () => state.interruptVersion > prevInterrupt)
      cancelHookRelease.resolve()
      await interrupting
      await until('cancelled turn settled', () => !state.running && !state.queued)
    } else {
      await node.peer.call('session.send', {
        session_id: id, text: 'error turn after recoverDirtyDefault', supervision_instructions: 'original',
      })
      await until('error turn settled', () => !state.running && !state.queued)
    }

    assert.equal(state.model, '')
    assert.equal(state.effort, 'low', `${scenario}: sticky high must not leak after recoverDirtyDefault`)
    assert.equal(state.tempModelDirty, true, `${scenario}: tempModelDirty must remain armed until variant restore succeeds`)
    assert.equal(state.dirtyTempEffort, 'high', `${scenario}: dirtyTempEffort must remain armed`)

    // Retry completes variant='low' and disarms cleanly.
    await node.peer.call('session.send', {
      session_id: id, text: 'retry ordinary turn', supervision_instructions: 'original',
    })
    await until('retry turn settled', () => !state.running && !state.queued)
    assert.equal(state.model, '')
    assert.equal(state.effort, 'low')
    assert.equal(state.tempModelDirty, false)
    assert.equal(state.dirtyTempEffort, '')

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase('cancel')
  await runCase('variantError')
  await runCase('sameEffortDisarms')
})

test('recoverDirtyDefault clears dirtyTempModel when default matches dirtyTempModel so explicit effort disarms without deadlock', async (t) => {
  const runCase = async ({ ownerEffort }) => {
    const home = mkdtempSync(join(tmpdir(), 'opencode-same-default-deadlock-'))
    const cwd = join(home, '.persona', 'assistant')
    mkdirSync(cwd, { recursive: true })
    const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'] })
    const store = createSupervisionStore({
      home,
      env: process.env,
      bin: 'fake-probe',
      directory: join(home, 'policies'),
      run: async (_, args, { env }) => (args[0] === '--version' ? { stdout: '1.19.6' } : { stdout: env.OPENCODE_CONFIG_CONTENT }),
      acpFactory: () => ({ ensureStarted: async () => ({ capabilities: {}, agentInfo: { version: '1.19.6' } }), stop: async () => {} }),
    })
    let workerSeq = 0
    const makeFakeAcp = () => {
      const wid = ++workerSeq
      let curModel = 'mock/two'
      let curEffort = ownerEffort
      const loadedSessions = new Set()
      const configFor = () => [
        { id: 'model', category: 'model', currentValue: curModel, options: [{ value: 'mock/one' }, { value: 'mock/two' }] },
        { id: 'variant', currentValue: curEffort, options: [{ value: 'low' }, { value: 'high' }] },
      ]
      return {
        pid: 9950 + wid,
        generation: wid,
        loadedSessions,
        on() {},
        async ensureStarted() { return { capabilities: {}, agentInfo: { version: '1.19.6' } } },
        async newSession() {
          loadedSessions.add('ses_same_default_deadlock')
          return { sessionId: 'ses_same_default_deadlock', configOptions: configFor() }
        },
        async resumeSession({ sessionId }) {
          loadedSessions.add(sessionId)
          curModel = 'mock/two'
          curEffort = 'high'
          return { configOptions: configFor() }
        },
        async setConfigOption(sessionId, configId, value) {
          if (configId === 'model') curModel = value
          if (configId === 'variant') curEffort = value
          return { configOptions: configFor() }
        },
        async prompt() { return { stopReason: 'end_turn' } },
        cancel() {},
        async closeSession(sessionId) { loadedSessions.delete(sessionId) },
        async stop() {},
      }
    }
    const companion = createOpencodeCompanion({
      home,
      env: process.env,
      socketPath: node.path,
      retryMs: 20,
      pushDelayMs: 5,
      policyStore: store,
      assistantAcpFactory: makeFakeAcp,
      openDb: async () => ({ all: () => [], close() {} }),
      discoverModels: async () => [
        { providerID: 'mock', id: 'two', name: 'Two', default: true, variants: { low: {}, high: {} } },
        { providerID: 'mock', id: 'one', name: 'One', variants: { low: {}, high: {} } },
      ],
    })
    t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
    await companion.start()
    await node.ready

    const label = ownerEffort ? `ownerEffort=${ownerEffort}` : 'ownerEffort=empty'
    const started = await node.peer.call('session.start', {
      cwd, assistant: true, ...(ownerEffort ? { effort: ownerEffort } : {}), supervision_instructions: 'original',
    })
    const id = started.session.session_id
    const state = companion.live.get(id)
    state.model = ''
    state.effort = ownerEffort

    // Supervision runs on default model mock/two with effort='high'.
    await node.peer.call('session.send', {
      session_id: id, text: 'supervision on default model', model: 'mock/two', effort: 'high', temporary_model: true, supervision_instructions: 'original',
    })
    await until('sup turn settled', () => !state.running && !state.queued)
    assert.equal(state.tempModelDirty, true)
    assert.equal(state.dirtyTempModel, 'mock/two')
    assert.equal(state.dirtyTempEffort, 'high')

    // Ordinary turn reloads on worker 2 where resumedModel === defaultCanonical === 'mock/two'.
    await node.peer.call('session.send', {
      session_id: id, text: 'ordinary turn on default model', supervision_instructions: 'original',
    })
    await until('ordinary turn settled', () => !state.running && !state.queued)

    if (ownerEffort) {
      assert.equal(state.model, '', `${label}: default-following model must stay empty`)
      assert.equal(state.effort, 'low', `${label}: explicit owner effort must be restored`)
      assert.equal(state.tempModelDirty, false, `${label}: tempModelDirty must disarm without deadlock`)
      assert.equal(state.dirtyTempModel, '', `${label}: dirtyTempModel must be cleared`)
      assert.equal(state.dirtyTempEffort, '', `${label}: dirtyTempEffort must be cleared`)
    } else {
      assert.equal(state.model, '', `${label}: default-following model must stay empty`)
      assert.equal(state.effort, '', `${label}: sticky supervision effort must stay shielded`)
      assert.equal(state.dirtyTempModel, '', `${label}: dirtyTempModel must be cleared when model already matches default`)
      assert.equal(state.tempModelDirty, true, `${label}: tempModelDirty must stay armed while effort is still dirty`)
      assert.equal(state.dirtyTempEffort, 'high')

      // Explicit effort switch via session.modes must disarm cleanly with no deadlock.
      await node.peer.call('session.modes', { session_id: id, effort: 'low' })
      assert.equal(state.effort, 'low')
      assert.equal(state.tempModelDirty, false, `${label}: explicit modes(effort) must disarm tempModelDirty without deadlock`)
      assert.equal(state.dirtyTempModel, '')
      assert.equal(state.dirtyTempEffort, '')
    }

    await node.peer.call('session.close', { session_id: id })
  }

  await runCase({ ownerEffort: 'low' })
  await runCase({ ownerEffort: '' })
})
