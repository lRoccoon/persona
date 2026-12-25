import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { stepsToItems } from '../lib/map.js'
import { POLICY_DIR_NAME } from '../lib/policy.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '22222222-3333-4444-8555-666666666666'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const SLOW = 15_000
const at = '2026-01-01T00:00:00Z'

const SUP_INPUT = '<persona-context kind="message-source" title="">\n{"kind":"supervision","relay_id":"relay-sup-1"}\n</persona-context>\nCheck task progress.'

const nativeRecord = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})

async function setup(t, { records, promptPlan = [], snapshotExtra = {}, beforeStart } = {}) {
  const baseRecords = (records || [
    { step_index: 0, type: 'USER_INPUT', content: 'First prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'First answer', model: 'gemini-neon-high' },
  ]).map((step) => ({ ...step, status: 'DONE', created_at: at }))
  const effectivePlan = promptPlan.length ? promptPlan : [{ export: true, reply: 'Done.' }, { export: true, reply: 'Done 2.' }]

  const home = mkdtempSync(join(tmpdir(), 'agy-sup-model-iso-'))
  const config = join(home, 'config')
  const brain = join(config, 'brain', RAW)
  const logs = join(brain, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    status: 'CASCADE_RUN_STATUS_IDLE',
    models: [
      { modelId: 'gemini-neon-high', name: 'Gemini Neon (High)' },
      { modelId: 'gemini-neon-low', name: 'Gemini Neon (Low)' },
      { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
      { modelId: 'gemini-carbon-high', name: 'Gemini Carbon (High)' },
    ],
    promptPlan: effectivePlan,
    trajectory: { cascadeId: RAW, steps: baseRecords.map(nativeRecord) },
    ...snapshotExtra,
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', baseRecords.length, 'Supervision isolation', JSON.stringify([`file://${home}`]), new Date().toISOString())

  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  beforeStart?.({ home, config, brain })

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir: config, agyBin: binary, policyRoot: join(config, POLICY_DIR_NAME), socketPath: node.path,
    log: () => {}, pendingModelCheckMs: 50,
  })
  runtime.start()
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  await until('initial inventory', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), SLOW)

  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const modelCalls = () => calls().filter((c) => c.method === 'session/set_model').map((c) => c.params?.modelId)
  const prompts = () => calls().filter((c) => c.method === 'session/prompt')
  const release = (name) => writeFileSync(join(home, name), '')

  return { home, config, brain, node, calls, row, modelCalls, prompts, release }
}

test('temporary supervision turn does not persist model/effort and restores live ACP worker', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      resumeDefaults: { model: 'gemini-neon-low' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-neon-low\n')
    },
  })

  // Establish owner model and effort via session.modes (also ensures .persona-session.json / explicit model / effort are recorded).
  await node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-neon-low', effort: 'low' })
  await until('owner model/effort listed', () => row()?.model === 'gemini-neon-low' && row()?.effort === 'low', SLOW)
  const beforeCalls = modelCalls().length

  // Send a temporary supervision turn on gemini-helium-high with effort high.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium-high',
    effort: 'high',
    temporary_model: true,
  })
  await until('supervision turn restored owner model', () => prompts().length === 1 && modelCalls().length >= beforeCalls + 2 && row()?.status !== 'working', SLOW)

  // ACP switched to gemini-helium-high for the supervision turn, then immediately restored gemini-neon-low.
  assert.deepEqual(modelCalls().slice(beforeCalls), ['gemini-helium-high', 'gemini-neon-low'])
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-neon-low')
  if (existsSync(join(brain, '.persona-session.json'))) {
    const saved = JSON.parse(readFileSync(join(brain, '.persona-session.json'), 'utf8'))
    assert.equal(saved.model, 'gemini-neon-low')
    assert.equal(saved.explicit_model, 'gemini-neon-low')
    assert.equal(saved.mode_info?.effort, 'low')
  }
  assert.equal(row()?.model, 'gemini-neon-low')
  assert.equal(row()?.effort, 'low')

  // Next ordinary turn without explicit model runs on the owner's restored gemini-neon-low without switching to helium.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Ordinary follow-up' })
  await until('ordinary turn settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  assert.deepEqual(modelCalls().slice(beforeCalls), ['gemini-helium-high', 'gemini-neon-low'])
  assert.equal(row()?.model, 'gemini-neon-low')
  assert.equal(row()?.effort, 'low')
})

test('temporary supervision turn preserves queued user pendingModels change', async (t) => {
  const { node, modelCalls, prompts, row, release } = await setup(t, {
    promptPlan: [{ holdUntil: 'release-1', export: true, reply: 'First.' }, { export: true, reply: 'Supervised.' }],
    snapshotExtra: { resumeDefaults: { model: 'gemini-neon-high' } },
  })

  // Start Turn 1 and hold it open so user can queue a pending model switch.
  const firstTurn = node.peer.call('session.send', { session_id: SESSION, text: 'User turn 1' })
  await until('turn 1 reached agy', () => prompts().length === 1, SLOW)

  const queued = await node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-carbon-high' })
  assert.equal(queued.queued, true)
  await until('row names the pending model', () => row()?.pending_model?.model === 'gemini-carbon-high', SLOW)

  // Queue a temporary supervision turn behind Turn 1.
  const supQueued = await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium-high',
    temporary_model: true,
  })
  assert.equal(supQueued.queued, true)

  // Release Turn 1: supervision runs on gemini-helium-high, restores gemini-neon-high, and does NOT drop pending_model.
  release('release-1')
  await firstTurn
  await until('supervision ran and pending model applied', () => prompts().length === 2 && modelCalls().includes('gemini-carbon-high') && !row()?.pending_model, SLOW)

  assert.equal(row()?.model, 'gemini-carbon-high')
  assert.ok(modelCalls().includes('gemini-helium-high'))
  assert.equal(modelCalls().at(-1), 'gemini-carbon-high')
})

test('cold listSessions and runTurn transcript fallback skip trailing supervision turn model', async (t) => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', content: 'Build the dashboard', status: 'DONE', created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Done', model: 'gemini-neon-high', status: 'DONE', created_at: at },
    { step_index: 2, type: 'USER_INPUT', content: SUP_INPUT, status: 'DONE', created_at: at },
    { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Supervised', model: 'gemini-helium-high', status: 'DONE', created_at: at },
  ]
  const mapped = stepsToItems(steps, { full: false, summaryOnly: true })
  assert.equal(mapped.usage.model, 'gemini-helium-high')
  assert.equal(mapped.usage.ownerModel, 'gemini-neon-high')
  assert.equal(mapped.usage.hasSupervision, true)

  const { node, modelCalls, prompts, row } = await setup(t, {
    records: steps,
    snapshotExtra: { resumeDefaults: { model: 'gemini-carbon-high' } },
  })
  // Cold listSessions reports the last non-supervision model (gemini-neon-high), never gemini-helium-high.
  assert.equal(row()?.model, 'gemini-neon-high')

  // Cold runTurn canApplyDefault restores gemini-neon-high, never gemini-helium-high.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Resume after restart' })
  await until('resumed turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)
  assert.deepEqual(modelCalls(), ['gemini-neon-high'])
  assert.equal(row()?.model, 'gemini-neon-high')
})

test('supervision-only transcript never leaks supervision model into cold listSessions or runTurn', async (t) => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', content: SUP_INPUT, status: 'DONE', created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Supervised only', model: 'gemini-helium-high', status: 'DONE', created_at: at },
  ]
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    records: steps,
    snapshotExtra: { resumeDefaults: { model: 'gemini-neon-high' } },
  })
  assert.equal(row()?.model, undefined)

  await node.peer.call('session.send', { session_id: SESSION, text: 'First real user turn' })
  await until('user turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)
  assert.equal(modelCalls().includes('gemini-helium-high'), false)
  assert.equal(existsSync(join(brain, '.persona-model')), false)
})

test('cold modes effort-only change skips trailing supervision turn model', async (t) => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', content: 'Build the dashboard', status: 'DONE', created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Done', model: 'gemini-neon-high', status: 'DONE', created_at: at },
    { step_index: 2, type: 'USER_INPUT', content: SUP_INPUT, status: 'DONE', created_at: at },
    { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Supervised', model: 'gemini-helium-high', status: 'DONE', created_at: at },
  ]
  const { brain, node, modelCalls, row } = await setup(t, {
    records: steps,
    snapshotExtra: {
      models: [
        { modelId: 'gemini-neon-high', name: 'Gemini Neon (High)' },
        { modelId: 'gemini-neon-low', name: 'Gemini Neon (Low)' },
        { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
        { modelId: 'gemini-helium-low', name: 'Gemini Helium (Low)' },
      ],
      resumeDefaults: { model: 'gemini-carbon-high' },
    },
  })

  await node.peer.call('session.modes', { session_id: SESSION, effort: 'low' })
  await until('effort switch settled', () => row()?.model === 'gemini-neon-low', SLOW)
  assert.deepEqual(modelCalls(), ['gemini-neon-low'])
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-neon-low')
})

test('effort-only temporary turn marks worker dirty so next normal turn re-applies owner model', async (t) => {
  const { brain, node, calls, modelCalls, prompts, row } = await setup(t, {
    records: [
      { step_index: 0, type: 'USER_INPUT', content: 'Hello', status: 'DONE', created_at: at },
      { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Hi', model: 'gemini-plain', status: 'DONE', created_at: at },
    ],
    promptPlan: [
      { export: true, reply: 'Owner reply.' },
      { export: true, reply: 'Sup reply.' },
      { export: true, reply: 'Next normal reply.' },
    ],
    snapshotExtra: {
      models: [
        { modelId: 'gemini-plain', name: 'Gemini Plain' },
        { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
      ],
      resumeDefaults: { model: 'gemini-plain' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-plain\n')
    },
  })

  // Establish warm worker on gemini-plain without explicit effort.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Warm owner turn' })
  await until('owner turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)

  // Effort-only temporary supervision turn on the same model (no default_effort to restore to).
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-plain',
    effort: 'high',
    temporary_model: true,
  })
  await until('supervision turn settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  assert.equal(calls().some((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level' && c.params?.value === 'high'), true)
  assert.equal(row()?.effort, undefined)
  const afterSupModels = modelCalls().length

  // Because effort-only restore fell through to tempModelDirty + modelReady=false, the next normal turn
  // re-applies gemini-plain on ACP instead of leaving thought_level stuck at high.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Next normal turn' })
  await until('next normal turn settled', () => prompts().length === 3 && row()?.status !== 'working', SLOW)
  assert.equal(modelCalls().length, afterSupModels + 1)
  assert.equal(modelCalls().at(-1), 'gemini-plain')
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-plain')
})

test('tempModelDirty shields modes permission change and restores non-explicit session without writing .persona-model', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    records: [
      { step_index: 0, type: 'USER_INPUT', content: 'Hello', status: 'DONE', created_at: at },
      { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Hi', model: 'gemini-plain', status: 'DONE', created_at: at },
    ],
    promptPlan: [
      { export: true, reply: 'Owner reply.' },
      { export: true, reply: 'Sup reply.' },
      { export: true, reply: 'After modes reply.' },
    ],
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      models: [
        { modelId: 'gemini-plain', name: 'Gemini Plain' },
        { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
      ],
      resumeDefaults: { model: 'gemini-plain' },
    },
  })
  // No .persona-model on disk (default-following / non-explicit session).
  assert.equal(existsSync(join(brain, '.persona-model')), false)

  // 1. Warm owner turn sets sessionModels without persisting .persona-model.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Warm turn' })
  await until('warm turn settled', () => prompts().length === 1 && row()?.last_text === 'Owner reply.' && row()?.status !== 'working', SLOW)
  assert.equal(existsSync(join(brain, '.persona-model')), false)

  // 2. Effort-only temporary turn leaves loaded.tempModelDirty = true.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-plain',
    effort: 'high',
    temporary_model: true,
  })
  await until('sup turn settled', () => prompts().length === 2 && row()?.last_text === 'Sup reply.' && row()?.status !== 'working', SLOW)
  const afterSupModels = modelCalls().length

  // 3. Permission-only session.modes while tempModelDirty restores gemini-plain on ACP without writing .persona-model.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' })
  await until('plan mode listed', () => row()?.permission_mode === 'plan', SLOW)
  assert.equal(modelCalls().length, afterSupModels + 1)
  assert.equal(modelCalls().at(-1), 'gemini-plain')
  assert.equal(row()?.model, 'gemini-plain')
  assert.equal(row()?.effort, undefined)
  assert.equal(existsSync(join(brain, '.persona-model')), false)
})

test('autonomous wake after a supervision turn preserves supTurn and does not overwrite ownerModel', async () => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', content: 'Owner task', status: 'DONE', created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Owner reply', model: 'gemini-neon-high', status: 'DONE', created_at: at },
    { step_index: 2, type: 'USER_INPUT', content: SUP_INPUT, status: 'DONE', created_at: at },
    { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Sup spawned bg', model: 'gemini-helium-high', status: 'DONE', created_at: at },
    { step_index: 4, type: 'PERSONA_AUTONOMOUS_WAKE', content: '', status: 'DONE', created_at: at },
    { step_index: 5, type: 'PLANNER_RESPONSE', content: 'Wake followup', model: 'gemini-helium-high', status: 'DONE', created_at: at },
  ]
  const mapped = stepsToItems(steps, { full: false, summaryOnly: true })
  assert.equal(mapped.usage.ownerModel, 'gemini-neon-high')
  assert.equal(mapped.usage.hasSupervision, true)
})

test('consecutive queued temporary supervision turns do not continue without runSetup and restore owner model', async (t) => {
  const { brain, node, modelCalls, prompts, release, row } = await setup(t, {
    promptPlan: [
      { holdUntil: 'release-sup-1', export: true, reply: 'Sup 1 done.' },
      { export: true, reply: 'Sup 2 done.' },
    ],
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      resumeDefaults: { model: 'gemini-neon-low' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-neon-low\n')
    },
  })
  await node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-neon-low', effort: 'low' })
  await until('owner model ready', () => row()?.model === 'gemini-neon-low', SLOW)

  await node.peer.call('session.send', {
    session_id: SESSION, text: SUP_INPUT, model: 'gemini-helium-high', effort: 'high', temporary_model: true,
  })
  await until('first sup prompt started', () => prompts().length === 1, SLOW)
  await node.peer.call('session.send', {
    session_id: SESSION, text: SUP_INPUT, model: 'gemini-helium-high', effort: 'high', temporary_model: true,
  })
  release('release-sup-1')
  await until('both sup prompts settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  await until('owner model restored after second sup turn', () => modelCalls().at(-1) === 'gemini-neon-low', SLOW)
  assert.equal(row()?.model, 'gemini-neon-low')
  assert.equal(row()?.effort, 'low')
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-neon-low')
})

test('swallowed restored_model failure keeps tempModelDirty so later config_option_update cannot leak supervision model', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    records: [
      { step_index: 0, type: 'USER_INPUT', content: 'Hello', status: 'DONE', created_at: at },
      { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Hi', model: 'gemini-neon-low', status: 'DONE', created_at: at },
    ],
    promptPlan: [
      { export: true, reply: 'Sup reply.' },
      { export: true, reply: 'Owner reply after failed restore.' },
      { export: true, reply: 'Owner reply after clean restore.' },
    ],
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      emitConfigUpdateOnMode: true,
      // 1st fail: post-supervision restoreTemporaryModel fails -> sets tempModelDirty = true, worker stays on gemini-helium-high.
      // 2nd fail: modes(permission_mode='plan') restored_model fails and is swallowed -> MUST keep tempModelDirty = true!
      // 3rd fail: runSetup restored_model on normal send fails and is swallowed -> MUST keep tempModelDirty = true!
      // 4th call: next normal send succeeds and clears tempModelDirty inside applyModel before sessionConfiguration.
      failModelsOnce: ['gemini-neon-low', 'gemini-neon-low', 'gemini-neon-low'],
      resumeDefaults: { model: 'gemini-neon-low' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-neon-low\n')
    },
  })

  // 1. Temporary supervision turn switches worker to gemini-helium-high; post-turn restore fails -> tempModelDirty=true.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium-high',
    effort: 'high',
    temporary_model: true,
  })
  await until('sup turn settled', () => prompts().length === 1 && row()?.last_text === 'Sup reply.' && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, 'gemini-neon-low')

  // 2. Permission-only modes() tries to restore gemini-neon-low, fails (swallowed), then set_mode emits
  // config_option_update with gemini-helium-high/high. tempModelDirty MUST remain true and shield sessionModels/sessionModes.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' })
  await until('plan mode applied', () => row()?.permission_mode === 'plan', SLOW)
  assert.equal(row()?.model, 'gemini-neon-low', 'swallowed restore failure in modes() must not clear tempModelDirty')
  assert.notEqual(row()?.effort, 'high')

  // 3. First normal send also hits a transient restore failure (swallowed) and still keeps owner state unpolluted.
  await node.peer.call('session.send', { session_id: SESSION, text: 'First normal turn' })
  await until('first normal turn settled', () => prompts().length === 2 && row()?.last_text === 'Owner reply after failed restore.' && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, 'gemini-neon-low')
  assert.notEqual(row()?.effort, 'high')

  // 4. Subsequent normal send retries restore (because tempModelDirty stayed true) and succeeds cleanly.
  const beforeSuccess = modelCalls().length
  await node.peer.call('session.send', { session_id: SESSION, text: 'Second normal turn' })
  await until('second normal turn settled', () => prompts().length === 3 && row()?.last_text === 'Owner reply after clean restore.' && row()?.status !== 'working', SLOW)
  assert.equal(modelCalls().length, beforeSuccess + 1, 'tempModelDirty must stay armed until applyModel actually succeeds')
  assert.equal(modelCalls().at(-1), 'gemini-neon-low')
  assert.equal(row()?.model, 'gemini-neon-low')
  assert.equal(row()?.effort, 'low')
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-neon-low')
})

test('cold load after trailing supervision shields polluted ACP resume across supervision, modes, and normal turns', async (t) => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', content: SUP_INPUT, status: 'DONE', created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Supervised only', model: 'gemini-helium-high', status: 'DONE', created_at: at },
  ]
  const { brain, node, prompts, row } = await setup(t, {
    records: steps,
    promptPlan: [
      { export: true, reply: 'Second sup reply.' },
      { export: true, reply: 'First normal reply.' },
    ],
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      emitConfigUpdateOnMode: true,
      resumeDefaults: {
        model: 'gemini-helium-high',
        configOptions: [
          { id: 'model', category: 'model', currentValue: 'gemini-helium-high' },
          { id: 'thought_level', currentValue: 'high' },
        ],
      },
    },
  })
  assert.equal(row()?.model, undefined)

  // 1. Cold supervision turn loads a session whose ACP persisted state still carries gemini-helium-high / high.
  // temporaryModelTurns must be armed before loadSession so sessionConfiguration cannot pollute owner state.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium-high',
    effort: 'high',
    temporary_model: true,
  })
  await until('cold sup turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, undefined, 'cold supervision load must not capture polluted ACP model into owner state')
  assert.equal(row()?.effort, undefined, 'cold supervision load must not capture polluted ACP effort into owner state')

  // 2. Permission-only modes() on a default-following session with no restore target stays shielded.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' })
  await until('plan mode applied', () => row()?.permission_mode === 'plan', SLOW)
  assert.equal(row()?.model, undefined)
  assert.equal(row()?.effort, undefined)
  assert.equal(existsSync(join(brain, '.persona-model')), false)

  // 3. Normal turn without explicit model still never leaks gemini-helium-high / high.
  await node.peer.call('session.send', { session_id: SESSION, text: 'Ordinary user message' })
  await until('normal turn settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, undefined)
  assert.equal(row()?.effort, undefined)
  assert.equal(existsSync(join(brain, '.persona-model')), false)
})

test('applyModel shields residual thought_level from dirty supervision turn and keeps later updates clean', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    records: [
      { step_index: 0, type: 'USER_INPUT', content: 'Hello', status: 'DONE', created_at: at },
      { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Hi', model: 'gemini-plain', status: 'DONE', created_at: at },
    ],
    promptPlan: [
      { export: true, reply: 'Warm reply.' },
      { export: true, reply: 'Sup reply.' },
      { export: true, reply: 'Normal reply.' },
    ],
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      emitConfigUpdateOnMode: true,
      stickyThoughtLevel: true,
      models: [
        { modelId: 'gemini-plain', name: 'Gemini Plain' },
        { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
      ],
      resumeDefaults: { model: 'gemini-plain' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-plain\n')
    },
  })

  // 1. Warm owner turn on gemini-plain (no effort).
  await node.peer.call('session.send', { session_id: SESSION, text: 'Warm turn' })
  await until('warm turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, 'gemini-plain')
  assert.equal(row()?.effort, undefined)

  // 2. Effort-only temporary supervision turn sets thought_level=high -> leaves worker tempModelDirty.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-plain',
    effort: 'high',
    temporary_model: true,
  })
  await until('sup turn settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.effort, undefined)

  // 3. Next normal turn calls applyModel('gemini-plain'); fake ACP echoes sticky thought_level=high in set_model result.
  // applyModel must NOT adopt residual thought_level=high into sessionModes.
  const beforeModels = modelCalls().length
  await node.peer.call('session.send', { session_id: SESSION, text: 'Normal turn after sticky effort' })
  await until('normal turn settled', () => prompts().length === 3 && row()?.status !== 'working', SLOW)
  assert.equal(modelCalls().length, beforeModels + 1)
  assert.equal(row()?.model, 'gemini-plain')
  assert.equal(row()?.effort, undefined, 'residual thought_level on set_model must not leak into sessionModes')

  // 4. Subsequent mode change emitting sticky thought_level=high stays shielded until an explicit effort is chosen.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' })
  await until('plan mode settled', () => row()?.permission_mode === 'plan', SLOW)
  assert.equal(row()?.effort, undefined, 'residual effortOnly shield must block sticky thought_level updates')
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-plain')
})

test('omitted configOptions on set_model keeps tempEffortDirty shield across restoreTemporaryModel and applyModel', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    records: [
      { step_index: 0, type: 'USER_INPUT', content: 'Hello', status: 'DONE', created_at: at },
      { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Hi', model: 'gemini-plain', status: 'DONE', created_at: at },
    ],
    promptPlan: [
      { export: true, reply: 'Warm reply.' },
      { export: true, reply: 'Sup 1 reply.' },
      { export: true, reply: 'Sup 2 reply.' },
      { export: true, reply: 'Normal after applyModel.' },
    ],
    snapshotExtra: {
      // set_model returns {} (omits configOptions), while set_mode emits config_option_update with sticky thought_level.
      emitConfigUpdateOnModel: false,
      emitConfigUpdateOnMode: true,
      stickyThoughtLevel: true,
      // Second supervision turn's restore fails once so the next normal turn exercises applyModel() with omitted configOptions.
      failModelsOnce: [],
      models: [
        { modelId: 'gemini-plain', name: 'Gemini Plain' },
        { modelId: 'gemini-helium', name: 'Gemini Helium' },
      ],
      resumeDefaults: { model: 'gemini-plain' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-plain\n')
    },
  })

  // 1. Warm owner turn on gemini-plain (no default_effort, no explicit effort).
  await node.peer.call('session.send', { session_id: SESSION, text: 'Warm turn' })
  await until('warm turn settled', () => prompts().length === 1 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.model, 'gemini-plain')
  assert.equal(row()?.effort, undefined)

  // 2. Supervision turn switches model+effort; restoreTemporaryModel calls set_model('gemini-plain') which omits configOptions.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium',
    effort: 'high',
    temporary_model: true,
  })
  await until('sup 1 settled', () => prompts().length === 2 && row()?.status !== 'working', SLOW)
  await until('owner model restored after sup 1', () => modelCalls().at(-1) === 'gemini-plain', SLOW)
  assert.equal(row()?.model, 'gemini-plain')
  assert.equal(row()?.effort, undefined)

  // 3. Subsequent mode change emits sticky thought_level=high -> MUST stay shielded by tempEffortDirty.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' })
  await until('plan mode settled after restoreTemporaryModel', () => row()?.permission_mode === 'plan', SLOW)
  assert.equal(row()?.effort, undefined, 'restoreTemporaryModel must keep tempEffortDirty when set_model omits configOptions')

  // 4. Same-model effort-only supervision turn leaves tempModelDirty -> next normal send runs applyModel('gemini-plain')
  //    whose set_model also omits configOptions; subsequent sticky config_option_update must still stay shielded.
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-plain',
    effort: 'high',
    temporary_model: true,
  })
  await until('sup 2 settled', () => prompts().length === 3 && row()?.status !== 'working', SLOW)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Normal turn after applyModel' })
  await until('normal turn settled', () => prompts().length === 4 && row()?.status !== 'working', SLOW)
  assert.equal(row()?.effort, undefined)

  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'default' })
  await until('default mode settled after applyModel', () => row()?.permission_mode !== 'plan', SLOW)
  assert.equal(row()?.effort, undefined, 'applyModel must keep tempEffortDirty when set_model omits configOptions')

  // 5. Explicit user effort selection clears the shield cleanly.
  await node.peer.call('session.modes', { session_id: SESSION, effort: 'low' })
  await until('explicit effort applied', () => row()?.effort === 'low', SLOW)
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-plain')
})
