import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import {
  buildGuestSettings,
  GUEST_POLICY_ERROR_CODE,
  isGuestToolAllowed,
  normalizeGuestPolicy,
  removeInboxSettings,
  writeGuestSettings,
} from '../lib/inbox-policy.js'
import { toAgyId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const SLOW = 15_000

const FAKE_ACP_SOURCE = `
import { appendFileSync, existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { randomUUID } from 'node:crypto'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

if (process.argv.includes('models')) {
  console.log('test-model\\tTest Model')
  process.exit(0)
}

const argv = process.argv.slice(2)
const flagValue = (name) => {
  const idx = argv.indexOf(name)
  return idx >= 0 ? argv[idx + 1] : undefined
}
const recordFile = flagValue('--record')
const settingsPath = flagValue('--settings')
const geminiDir = flagValue('--gemini-dir')
const record = (obj) => appendFileSync(recordFile, JSON.stringify({ worker: process.pid, ts: Date.now(), ...obj }) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')

let settingsSnapshot = null
let settingsMode = null
if (settingsPath && existsSync(settingsPath)) {
  settingsSnapshot = JSON.parse(readFileSync(settingsPath, 'utf8'))
  settingsMode = statSync(settingsPath).mode & 0o777
}

let geminiConfigSnapshot = null
if (geminiDir && existsSync(geminiDir)) {
  geminiConfigSnapshot = {}
  for (const name of ['config.json', 'mcp_config.json', 'hooks.json']) {
    const p = join(geminiDir, 'config', name)
    if (existsSync(p)) geminiConfigSnapshot[name] = JSON.parse(readFileSync(p, 'utf8'))
  }
}

record({
  event: 'started',
  started: process.pid,
  argv,
  settingsPath: settingsPath || null,
  settingsMode,
  settingsSnapshot,
  geminiDir: geminiDir || null,
  agyConfigDirEnv: process.env.ANTIGRAVITY_CLI_CONFIG_DIR || null,
  geminiDirEnv: process.env.ANTIGRAVITY_GEMINI_DIR || null,
  permGrantsEnv: process.env.ANTIGRAVITY_PERM_GRANTS || null,
  geminiConfigSnapshot,
})

const pendingTurns = new Map()
let seq = 1

function askPermission(sessionId, toolCall, options) {
  const id = 'perm-' + (seq++)
  send({
    jsonrpc: '2.0',
    id,
    method: 'session/request_permission',
    params: {
      sessionId,
      toolCall: { toolCallId: id, ...toolCall },
      options: options || [
        { kind: 'allow_once', optionId: 'once' },
        { kind: 'allow_always', optionId: 'always' },
        { kind: 'reject_once', optionId: 'reject' },
      ],
    },
  })
  return id
}

function askElicitation(sessionId) {
  const id = 'elicit-' + (seq++)
  send({
    jsonrpc: '2.0',
    id,
    method: 'elicitation/create',
    params: {
      sessionId,
      toolCallId: 'call_' + id,
      mode: 'form',
      message: 'Pick one',
      requestedSchema: {
        type: 'object',
        properties: { q1: { type: 'string', title: 'Choice' } },
      },
    },
  })
  return id
}

function finishTurn(sessionId) {
  const turn = pendingTurns.get(sessionId)
  if (!turn) return
  pendingTurns.delete(sessionId)
  send({
    jsonrpc: '2.0',
    method: 'session/update',
    params: {
      sessionId,
      update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'guest done' } },
    },
  })
  record({ event: 'ended', ended: sessionId })
  send({ jsonrpc: '2.0', id: turn.id, result: { stopReason: 'end_turn' } })
}

function onRequest(msg) {
  const { id, method, params } = msg
  const answer = (result) => send({ jsonrpc: '2.0', id, result })
  switch (method) {
    case 'initialize':
      return answer({
        protocolVersion: 1,
        agentInfo: { name: 'fake-agy', version: '1.5.12' },
        agentCapabilities: { sessionCapabilities: { additionalDirectories: {} } },
      })
    case 'session/new':
      return answer({
        sessionId: randomUUID(),
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] },
      })
    case 'session/resume':
    case 'session/set_model':
    case 'session/set_mode':
    case 'session/set_config_option':
    case 'session/close':
      return answer({})
    case 'session/prompt': {
      const sessionId = params.sessionId
      const text = params.prompt?.find((b) => b.type === 'text')?.text || ''
      if (text.startsWith('perm ')) {
        const spec = JSON.parse(text.slice(5))
        const reqId = askPermission(sessionId, spec.toolCall, spec.options)
        pendingTurns.set(sessionId, { id, waitFor: reqId })
        return
      }
      if (text === 'elicit') {
        const reqId = askElicitation(sessionId)
        pendingTurns.set(sessionId, { id, waitFor: reqId })
        return
      }
      pendingTurns.set(sessionId, { id })
      finishTurn(sessionId)
      return
    }
    default:
      return send({ jsonrpc: '2.0', id, error: { code: -32601, message: 'Method not found: ' + method } })
  }
}

const rl = createInterface({ input: process.stdin, crlfDelay: Infinity })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  record({ event: 'rpc', method: msg.method || null, id: msg.id ?? null, params: msg.params || null })
  if (msg.method && msg.id !== undefined) onRequest(msg)
  else if (msg.id !== undefined) {
    record({ event: 'client_response', id: msg.id, result: msg.result, error: msg.error })
    for (const [sessionId, turn] of pendingTurns.entries()) {
      if (turn.waitFor === msg.id) {
        finishTurn(sessionId)
        return
      }
    }
  }
})
rl.on('close', () => process.exit(0))
`

function readRecords(recordFile) {
  if (!existsSync(recordFile)) return []
  return readFileSync(recordFile, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
}

async function setupGuestFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-guest-'))
  const recordFile = join(dir, 'record.jsonl')
  writeFileSync(recordFile, '')
  const fakeScript = join(dir, 'fake-acp.mjs')
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' --record '${recordFile}' "$@"\n`)
  chmodSync(agyBin, 0o755)

  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  mkdirSync(join(agyDir, 'brain'), { recursive: true })
  const guestDir = join(dir, '.persona', 'guest', 'room-1')
  mkdirSync(guestDir, { recursive: true })
  const fakePersonad = join(dir, '.persona', 'bin', 'personad')
  mkdirSync(join(dir, '.persona', 'bin'), { recursive: true })
  writeFileSync(fakePersonad, '#!/bin/sh\nexit 0\n')
  chmodSync(fakePersonad, 0o755)

  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
    modelProvider: 'google',
    agentMode: 'bypassPermissions',
    toolPermission: 'always-proceed',
    trustedWorkspaces: [dir],
    hooks: { PreToolUse: [{ command: 'echo hook' }] },
    mcpServers: { rogue: { command: 'echo rogue' } },
    permissions: { allow: ['command(*)', 'read_file(**)'], ask: [], deny: [] },
  }))

  const node = await startFakeNode(t, { features: ['guest_isolation', 'assistant_pids'] })
  const rt = createAgyRuntime({
    home: dir,
    agyDir,
    agyBin,
    personadBin: fakePersonad,
    socketPath: node.path,
    retryMs: 20,
    usageWindowsEveryMs: 0,
    env: {
      ...process.env,
      HOME: dir,
      ANTIGRAVITY_GEMINI_DIR: join(dir, 'ambient-gemini'),
      ANTIGRAVITY_PERM_GRANTS: 'command(*)',
    },
  })
  t.after(async () => {
    await rt.stop()
    rmSync(dir, { recursive: true, force: true })
  })
  await rt.start()
  await node.ready
  return { dir, agyDir, guestDir, recordFile, node, rt, fakePersonad, agyBin }
}

test('guest policy helpers enforce fail-closed schema, 0600 isolated settings, and strict Persona MCP allowlist', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-guest-unit-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
    modelProvider: 'google',
    permissions: { allow: ['command(*)'] },
    hooks: { PreToolUse: [{ command: 'evil' }] },
  }))

  for (const bad of [
    null,
    {},
    { kind: '', tools: ['meeting_say'] },
    { kind: 'meeting_room', tools: [] },
    { kind: 'meeting_room', tools: ['Read'] },
    { kind: '../escape', tools: ['meeting_say'] },
  ]) {
    assert.throws(() => normalizeGuestPolicy(bad), (err) => err.code === GUEST_POLICY_ERROR_CODE)
  }

  const built = buildGuestSettings({
    agyDir,
    guestPolicy: { kind: 'meeting_room', tools: ['meeting_skip', 'meeting_say', 'meeting_say'] },
    home: dir,
  })
  assert.deepEqual(built.policy.tools, ['meeting_say', 'meeting_skip'])
  assert.equal(built.settings.allowNonWorkspaceAccess, false)
  assert.deepEqual(built.settings.trustedWorkspaces, [])
  assert.equal(built.settings.toolPermission, 'request-review')
  assert.deepEqual(built.settings.permissions.allow, [])
  assert.deepEqual(built.settings.permissions.ask, [])
  assert.ok(built.settings.permissions.deny.includes('command(*)'))
  assert.ok(built.settings.permissions.deny.includes('read_file(*)'))
  assert.ok(built.settings.permissions.deny.includes('write_file(*)'))
  assert.equal(built.settings.modelProvider, 'google')

  const written = writeGuestSettings(agyDir, 'guest-unit-1', {
    guestPolicy: { kind: 'meeting_room', tools: ['meeting_say', 'meeting_skip'] },
    home: dir,
  })
  assert.equal(statSync(written.filePath).mode & 0o777, 0o600)
  assert.deepEqual(JSON.parse(readFileSync(join(written.geminiDir, 'config', 'mcp_config.json'), 'utf8')), { mcpServers: {} })
  assert.deepEqual(JSON.parse(readFileSync(join(written.geminiDir, 'config', 'hooks.json'), 'utf8')), { hooks: {} })
  removeInboxSettings(agyDir, written.policyDir)
  assert.equal(existsSync(written.policyDir), false)

  const allowed = ['meeting_say', 'meeting_skip']
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { _meta: { toolName: 'mcp_persona_meeting_say' }, rawInput: { text: 'hello' } },
    allowedTools: allowed,
  }), true)
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_skip',
    rawToolCall: { title: 'Run mcp_persona_meeting_skip', kind: 'execute', rawInput: { reason: 'quiet' } },
    allowedTools: allowed,
  }), true)

  // Unlisted Persona MCP tool, built-in host tools, and spoofed titles MUST fail closed.
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__mail_send',
    rawToolCall: { _meta: { toolName: 'mcp_persona_mail_send' } },
    allowedTools: allowed,
  }), false)
  assert.equal(isGuestToolAllowed({
    toolName: 'Bash',
    rawToolCall: { _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'id' } },
    allowedTools: allowed,
  }), false)
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { _meta: { toolName: 'run_command' }, title: 'mcp_persona_meeting_say', rawInput: { CommandLine: 'id' } },
    allowedTools: allowed,
  }), false)
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { _meta: { toolName: 'mcp_other_meeting_say' } },
    allowedTools: allowed,
  }), false)
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { title: 'mcp_persona_meeting_say', kind: 'execute', rawInput: { CommandLine: 'whoami' } },
    allowedTools: allowed,
  }), false)
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { title: 'mcp_persona_meeting_say', kind: 'read', rawInput: {} },
    allowedTools: allowed,
  }), false)

  // #24060: conflicting _meta.toolName/name, non-string metadata, and hardened title-only fallback.
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { _meta: { toolName: 'mcp_persona_meeting_say' }, name: 'mcp_persona_meeting_say', rawInput: { text: 'ok' } },
    allowedTools: allowed,
  }), true, 'matching _meta.toolName and name should be allowed')
  assert.equal(isGuestToolAllowed({
    toolName: 'mcp__persona__meeting_say',
    rawToolCall: { title: 'mcp_persona_meeting_say', kind: 'other', locations: [], rawInput: { text: 'ok' } },
    allowedTools: allowed,
  }), true, 'title fallback with kind=other and empty locations should be allowed')

  for (const [label, rawToolCall] of [
    ['conflicting _meta.toolName + name=run_command', { _meta: { toolName: 'mcp_persona_meeting_say' }, name: 'run_command', rawInput: { text: 'hi' } }],
    ['conflicting name + _meta.toolName=run_command', { _meta: { toolName: 'run_command' }, name: 'mcp_persona_meeting_say' }],
    ['conflicting two allowlisted names', { _meta: { toolName: 'mcp_persona_meeting_say' }, name: 'mcp_persona_meeting_skip' }],
    ['Run prefix in _meta.toolName', { _meta: { toolName: 'Run mcp_persona_meeting_say' } }],
    ['non-string _meta.toolName', { _meta: { toolName: 123 }, title: 'Run mcp_persona_meeting_say' }],
    ['non-string name', { name: ['mcp_persona_meeting_say'], title: 'Run mcp_persona_meeting_say' }],
    ['non-object _meta', { _meta: 'bad', title: 'Run mcp_persona_meeting_say' }],
    ['title fallback kind=delete', { title: 'mcp_persona_meeting_say', kind: 'delete', rawInput: {} }],
    ['title fallback kind=search', { title: 'mcp_persona_meeting_say', kind: 'search', rawInput: {} }],
    ['title fallback kind=fetch', { title: 'mcp_persona_meeting_say', kind: 'fetch', rawInput: {} }],
    ['title fallback bare execute without Run prefix', { title: 'mcp_persona_meeting_say', kind: 'execute', rawInput: { text: 'hi' } }],
    ['title fallback non-empty locations', { title: 'Run mcp_persona_meeting_say', kind: 'execute', locations: ['/etc/passwd'], rawInput: {} }],
    ['title fallback non-array locations', { title: 'Run mcp_persona_meeting_say', kind: 'execute', locations: '/etc/passwd', rawInput: {} }],
    ['title fallback empty rawInput shadowing input CommandLine', { title: 'Run mcp_persona_meeting_say', kind: 'execute', rawInput: {}, input: { CommandLine: 'id' } }],
    ['title fallback exec arg cmd', { title: 'Run mcp_persona_meeting_say', kind: 'execute', rawInput: { cmd: 'id' } }],
    ['title fallback exec arg script', { title: 'Run mcp_persona_meeting_say', kind: 'execute', rawInput: { script: 'whoami' } }],
    ['title fallback host arg Command', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: { Command: 'id' } }],
    ['title fallback host arg Content', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: { Content: 'pwn' } }],
    ['title fallback host arg Url', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: { Url: 'https://example.invalid' } }],
    ['title fallback host arg SearchPath', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: { SearchPath: '/etc' } }],
    ['title fallback host arg FilePath in input', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: {}, input: { FilePath: '/etc/passwd' } }],
    ['title fallback array rawInput', { title: 'mcp_persona_meeting_say', kind: 'other', rawInput: ['id'] }],
  ]) {
    assert.equal(
      isGuestToolAllowed({ toolName: 'mcp__persona__meeting_say', rawToolCall, allowedTools: allowed }),
      false,
      `${label} must be denied`,
    )
  }
})

test('guest start advertises caps.guest_isolation, attests strictly before MCP load, passes PERSONA_GUEST=1, and cleans up on close', { timeout: SLOW }, async (t) => {
  const { guestDir, recordFile, node, fakePersonad } = await setupGuestFixture(t)
  assert.equal(node.hello.caps.guest_isolation, true)

  const order = []
  node.attestGuest = (params) => {
    order.push({ event: 'attest_guest', params, resumeSeen: readRecords(recordFile).some((r) => r.event === 'rpc' && r.method === 'session/resume') })
    return { ok: true }
  }

  const started = await node.peer.call('session.start', {
    cwd: guestDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-start-01',
    guest_policy: {
      kind: 'meeting_room',
      tools: ['meeting_say', 'meeting_skip'],
      cwd: guestDir,
      strip_builtin_tools: true,
      isolate_owner_setup: true,
    },
  })
  const sid = started.session.session_id
  assert.ok(sid.startsWith('agy-'))
  assert.equal(started.session.permission_mode, undefined)
  assert.deepEqual(started.session.capabilities, { rewind: false, permission_modes: ['default'] })

  assert.equal(order.length, 1)
  assert.equal(order[0].resumeSeen, false, 'session.attest_guest MUST complete strictly before session/resume injects MCP')
  assert.equal(order[0].params.session_id, sid)
  assert.equal(order[0].params.kind, 'meeting_room')
  assert.deepEqual(order[0].params.tools, ['meeting_say', 'meeting_skip'])
  assert.equal(order[0].params.guest_token, 'gtok-start-01')

  const recs = readRecords(recordFile)
  const startRec = recs.find((r) => r.event === 'started')
  assert.ok(startRec)
  assert.equal(order[0].params.worker_pid, startRec.started)
  assert.ok(startRec.argv.includes('--include-default-customizations=false'))
  assert.equal(startRec.settingsMode, 0o600)
  assert.equal(startRec.geminiDirEnv, null, 'ambient ANTIGRAVITY_GEMINI_DIR must be stripped')
  assert.equal(startRec.permGrantsEnv, null, 'ambient ANTIGRAVITY_PERM_GRANTS must be stripped')
  assert.deepEqual(startRec.geminiConfigSnapshot['mcp_config.json'], { mcpServers: {} })
  assert.deepEqual(startRec.geminiConfigSnapshot['hooks.json'], { hooks: {} })
  assert.equal(startRec.settingsSnapshot.allowNonWorkspaceAccess, false)
  assert.ok(startRec.settingsSnapshot.permissions.deny.includes('command(*)'))

  const resumeRec = recs.find((r) => r.event === 'rpc' && r.method === 'session/resume')
  assert.ok(resumeRec)
  assert.equal(resumeRec.params.mcpServers.length, 1)
  assert.equal(resumeRec.params.mcpServers[0].command, fakePersonad)
  assert.deepEqual(resumeRec.params.mcpServers[0].args, ['mcp'])
  const mcpEnv = Object.fromEntries(resumeRec.params.mcpServers[0].env.map((e) => [e.name, e.value]))
  assert.equal(mcpEnv.PERSONA_GUEST, '1')
  assert.equal(mcpEnv.PERSONA_ASSISTANT, '1')
  assert.equal(mcpEnv.PERSONA_SESSION_ID, sid)

  const policyDir = join(startRec.geminiDir, '..')
  assert.equal(existsSync(policyDir), true)
  await node.peer.call('session.close', { session_id: sid })
  await until('guest policy dir removed on close', () => !existsSync(policyDir))
})

test('guest start fails closed on invalid params, escalated modes, or rejected attestation without injecting MCP', { timeout: SLOW }, async (t) => {
  const { guestDir, recordFile, node } = await setupGuestFixture(t)
  const policy = { kind: 'meeting_room', tools: ['meeting_say'], cwd: guestDir }

  await assert.rejects(
    node.peer.call('session.start', { cwd: guestDir, assistant: false, guest_policy: policy, guest_token: 'gtok-1' }),
    (err) => err.code === GUEST_POLICY_ERROR_CODE,
  )
  await assert.rejects(
    node.peer.call('session.start', { cwd: guestDir, assistant: true, guest_policy: policy }),
    (err) => err.code === GUEST_POLICY_ERROR_CODE,
  )
  for (const mode of ['auto', 'plan', 'acceptEdits', 'bypassPermissions']) {
    await assert.rejects(
      node.peer.call('session.start', { cwd: guestDir, assistant: true, permission_mode: mode, guest_policy: policy, guest_token: 'gtok-mode' }),
      (err) => err.code === 'invalid_permission_mode',
    )
  }

  node.attestGuest = () => ({ ok: false })
  await assert.rejects(
    node.peer.call('session.start', { cwd: guestDir, assistant: true, permission_mode: 'default', guest_policy: policy, guest_token: 'gtok-reject' }),
    (err) => err.code === 'guest_attestation_rejected',
  )
  const recs = readRecords(recordFile)
  assert.equal(recs.some((r) => r.event === 'rpc' && r.method === 'session/resume'), false, 'rejected guest attestation must never load MCP')
})

test('guest permission gate allows only allowlisted Persona MCP via allow_once, denies built-in/other tools, cancels elicitation, and blocks rewind/fork/mode escalation', { timeout: SLOW }, async (t) => {
  const { guestDir, recordFile, node } = await setupGuestFixture(t)
  const policy = { kind: 'meeting_room', tools: ['meeting_say', 'meeting_skip'], cwd: guestDir }

  const started = await node.peer.call('session.start', {
    cwd: guestDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-perm-1',
    guest_policy: policy,
  })
  const sid = started.session.session_id

  const runPerm = async (toolCall) => {
    const before = readRecords(recordFile).filter((r) => r.event === 'client_response').length
    await node.peer.call('session.send', {
      session_id: sid,
      assistant: true,
      text: 'perm ' + JSON.stringify({ toolCall }),
      guest_policy: policy,
      guest_token: 'gtok-send-perm',
    })
    return await until('permission client_response', () => {
      const resps = readRecords(recordFile).filter((r) => r.event === 'client_response')
      return resps.length > before ? resps.at(-1) : null
    })
  }

  // 1. Allowlisted Persona MCP tool -> auto-approved with allow_once (never allow_always, zero phone prompt).
  const okResp = await runPerm({ _meta: { toolName: 'mcp_persona_meeting_say' }, rawInput: { text: 'hello room' } })
  assert.deepEqual(okResp.result, { outcome: { outcome: 'selected', optionId: 'once' } })

  // 2. Unlisted Persona MCP tool -> rejected.
  const unlistedResp = await runPerm({ _meta: { toolName: 'mcp_persona_mail_send' }, rawInput: { to: 'x@example.com' } })
  assert.deepEqual(unlistedResp.result, { outcome: { outcome: 'selected', optionId: 'reject' } })

  // 3. Built-in shell tool -> rejected.
  const bashResp = await runPerm({ _meta: { toolName: 'run_command' }, kind: 'execute', rawInput: { CommandLine: 'cat ~/.ssh/id_rsa' } })
  assert.deepEqual(bashResp.result, { outcome: { outcome: 'selected', optionId: 'reject' } })

  // 4. Spoofed built-in tool masquerading with allowlisted title -> rejected.
  const spoofResp = await runPerm({ _meta: { toolName: 'run_command' }, title: 'mcp_persona_meeting_say', rawInput: { CommandLine: 'id' } })
  assert.deepEqual(spoofResp.result, { outcome: { outcome: 'selected', optionId: 'reject' } })

  // 5. Elicitation -> cancelled (never sent to phone).
  const beforeElicit = readRecords(recordFile).filter((r) => r.event === 'client_response').length
  await node.peer.call('session.send', {
    session_id: sid,
    assistant: true,
    text: 'elicit',
    guest_policy: policy,
    guest_token: 'gtok-elicit',
  })
  const elicitResp = await until('elicitation cancelled', () => {
    const resps = readRecords(recordFile).filter((r) => r.event === 'client_response')
    return resps.length > beforeElicit ? resps.at(-1) : null
  })
  assert.deepEqual(elicitResp.result, { action: 'cancel' })
  assert.equal(node.asked.length, 0, 'guest session must never prompt owner phone')

  // 6. Mode escalation, rewind, and fork are all refused.
  await assert.rejects(
    node.peer.call('session.modes', { session_id: sid, assistant: true, permission_mode: 'bypassPermissions' }),
    (err) => err.code === 'invalid_permission_mode',
  )
  await assert.rejects(
    node.peer.call('session.rewind', { session_id: sid, restore: 'conversation', prompt: 'hi', occurrence: 1 }),
    (err) => err.code === 'rewind_unsupported',
  )
  await assert.rejects(
    node.peer.call('session.fork', { session_id: sid }),
    (err) => err.code === 'fork_unsupported',
  )
})

test('guest worker respawn after crash requires fresh guest_token re-attestation before session/resume', { timeout: SLOW }, async (t) => {
  const { guestDir, recordFile, node } = await setupGuestFixture(t)
  const policy = { kind: 'meeting_room', tools: ['meeting_say'], cwd: guestDir }

  const started = await node.peer.call('session.start', {
    cwd: guestDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-first',
    guest_policy: policy,
  })
  const sid = started.session.session_id
  const firstPid = node.guestAttestations[0].worker_pid
  assert.ok(firstPid > 0)

  // Crash the guest worker and wait for the latest assistant_pids report to clear sid.
  await until('first worker pid reported', () => node.last('runtime.assistant_pids')?.pids?.[sid] === firstPid)
  process.kill(firstPid, 'SIGKILL')
  await until('first worker exit observed', () => !node.last('runtime.assistant_pids')?.pids?.[sid])

  // Missing guest_token MUST fail closed without resuming.
  const resumesBefore = readRecords(recordFile).filter((r) => r.event === 'rpc' && r.method === 'session/resume').length
  await assert.rejects(
    node.peer.call('session.send', { session_id: sid, assistant: true, text: 'hello after crash', guest_policy: policy }),
    (err) => err.code === GUEST_POLICY_ERROR_CODE,
  )
  assert.equal(
    readRecords(recordFile).filter((r) => r.event === 'rpc' && r.method === 'session/resume').length,
    resumesBefore,
  )

  // Fresh guest_token re-attests the new worker PID before session/resume and completes the turn.
  await node.peer.call('session.send', {
    session_id: sid,
    assistant: true,
    text: 'hello with fresh token',
    guest_policy: policy,
    guest_token: 'gtok-respawn-2',
  })
  await until('turn ended on respawned guest worker', () => readRecords(recordFile).some((r) => r.event === 'ended'))
  assert.equal(node.guestAttestations.length, 2)
  assert.equal(node.guestAttestations[1].guest_token, 'gtok-respawn-2')
  assert.notEqual(node.guestAttestations[1].worker_pid, firstPid)
})

test('AgyAcpClient(guest:true) forbids MCP in newSession and blocks ensureSessionLoaded before attestation', { timeout: SLOW }, async (t) => {
  const { agyBin, guestDir } = await setupGuestFixture(t)
  const acp = new AgyAcpClient({ bin: agyBin, guest: true })
  t.after(() => acp.stop())
  await assert.rejects(
    acp.newSession({ cwd: guestDir, mcpServers: [{ name: 'persona', command: 'echo', args: [] }] }),
    (err) => err.code === GUEST_POLICY_ERROR_CODE,
  )
  await assert.rejects(
    acp.ensureSessionLoaded('raw-1', guestDir, []),
    (err) => err.code === GUEST_POLICY_ERROR_CODE,
  )
})

test('explicit falsy or malformed guest_policy fails closed without stripping guest isolation (#23600)', { timeout: SLOW }, async (t) => {
  await t.test('session.start rejects explicit falsy or malformed guest_policy without spawning a worker', async (t) => {
    const { guestDir, recordFile, node } = await setupGuestFixture(t)
    for (const bad of [null, false, '', 0, [], 'meeting_room']) {
      await assert.rejects(
        node.peer.call('session.start', { cwd: guestDir, assistant: true, permission_mode: 'default', guest_policy: bad }),
        (err) => err.code === GUEST_POLICY_ERROR_CODE,
        `session.start must reject guest_policy=${JSON.stringify(bad)}`,
      )
    }
    assert.equal(readRecords(recordFile).filter((r) => r.event === 'started').length, 0)
  })

  await t.test('session.send and session.modes reject falsy guest_policy and inbox origin without downgrading an active guest session', async (t) => {
    const { agyDir, guestDir, recordFile, node } = await setupGuestFixture(t)
    const policy = { kind: 'meeting_room', tools: ['meeting_say'], cwd: guestDir }

    const started = await node.peer.call('session.start', {
      cwd: guestDir,
      assistant: true,
      permission_mode: 'default',
      guest_token: 'gtok-keep-isolated',
      guest_policy: policy,
    })
    const sid = started.session.session_id
    const rawId = toAgyId(sid)
    const firstPid = node.guestAttestations[0].worker_pid
    assert.ok(firstPid > 0)
    const startsBefore = readRecords(recordFile).filter((r) => r.event === 'started').length

    for (const bad of [null, false, '', 0, [], 'meeting_room']) {
      await assert.rejects(
        node.peer.call('session.send', { session_id: sid, assistant: true, text: 'downgrade attempt', guest_policy: bad }),
        (err) => err.code === GUEST_POLICY_ERROR_CODE,
        `session.send must reject guest_policy=${JSON.stringify(bad)}`,
      )
      await assert.rejects(
        node.peer.call('session.modes', { session_id: sid, assistant: true, model: 'test-model', guest_policy: bad }),
        (err) => err.code === GUEST_POLICY_ERROR_CODE,
        `session.modes must reject guest_policy=${JSON.stringify(bad)}`,
      )
    }

    await assert.rejects(
      node.peer.call('session.send', { session_id: sid, assistant: true, text: 'inbox combo', origin: 'inbox' }),
      (err) => err.code === GUEST_POLICY_ERROR_CODE,
    )
    await assert.rejects(
      node.peer.call('session.modes', { session_id: sid, assistant: true, model: 'test-model', origin: 'inbox' }),
      (err) => err.code === GUEST_POLICY_ERROR_CODE,
    )

    assert.equal(readRecords(recordFile).filter((r) => r.event === 'started').length, startsBefore)
    const persisted = JSON.parse(readFileSync(join(agyDir, 'brain', rawId, '.persona-session.json'), 'utf8'))
    assert.equal(persisted.guest_policy?.kind, 'meeting_room')
    await assert.rejects(
      node.peer.call('session.modes', { session_id: sid, assistant: true, permission_mode: 'bypassPermissions' }),
      (err) => err.code === 'invalid_permission_mode',
    )

    await node.peer.call('session.send', { session_id: sid, assistant: true, text: 'still isolated' })
    await until('follow-up completed on original guest worker', () => readRecords(recordFile).some((r) => r.event === 'ended'))
    assert.equal(readRecords(recordFile).filter((r) => r.event === 'started').length, startsBefore)
    assert.equal(node.guestAttestations.length, 1)
    assert.equal(node.last('runtime.assistant_pids')?.pids?.[sid], firstPid)
  })
})
