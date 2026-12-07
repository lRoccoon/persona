import assert from 'node:assert/strict'
import { chmodSync, existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import {
  buildGuestSettings,
  buildInboxAgyArgs,
  INBOX_PERMISSION_MODES,
  INBOX_POLICY_DIR_NAME,
  INBOX_POLICY_ERROR_CODE,
  isInboxPersonaMcpAllowed,
  isInboxSecretPathDenied,
  isInboxToolPermissionDenied,
  removeInboxSettings,
  writeInboxSettings,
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
  try {
    settingsSnapshot = JSON.parse(readFileSync(settingsPath, 'utf8'))
    settingsMode = statSync(settingsPath).mode & 0o777
  } catch (err) {
    settingsSnapshot = { parseError: err.message }
  }
}

let geminiConfigSnapshot = null
let geminiAgyEntries = null
if (geminiDir && existsSync(geminiDir)) {
  geminiConfigSnapshot = {}
  for (const name of ['config.json', 'mcp_config.json', 'hooks.json']) {
    const p = join(geminiDir, 'config', name)
    if (existsSync(p)) geminiConfigSnapshot[name] = JSON.parse(readFileSync(p, 'utf8'))
  }
  const agySub = join(geminiDir, 'antigravity-cli')
  if (existsSync(agySub)) geminiAgyEntries = readdirSync(agySub).sort()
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
  geminiAgyEntries,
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
        properties: {
          q1: { type: 'string', title: 'Choice', oneOf: [{ const: '1', title: 'One' }] },
        },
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
      update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } },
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
    case 'session/new': {
      const sessionId = randomUUID()
      return answer({
        sessionId,
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] },
      })
    }
    case 'session/resume':
      return answer({})
    case 'session/set_model':
    case 'session/set_mode':
    case 'session/set_config_option':
    case 'session/close':
      return answer({})
    case 'session/prompt': {
      const sessionId = params.sessionId
      const text = params.prompt?.find((b) => b.type === 'text')?.text || ''
      const cmdText = text.replace(/^<persona-context\\b[^>]*>[\\s\\S]*?<\\/persona-context>\\s*/, '')
      if (cmdText.startsWith('perm ')) {
        const spec = JSON.parse(cmdText.slice(5))
        const reqId = askPermission(sessionId, spec.toolCall, spec.options)
        pendingTurns.set(sessionId, { id, waitFor: reqId })
        return
      }
      if (text === 'elicit') {
        const reqId = askElicitation(sessionId)
        pendingTurns.set(sessionId, { id, waitFor: reqId })
        return
      }
      if (text === 'hold') {
        pendingTurns.set(sessionId, { id })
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

function onResponse(msg) {
  record({ event: 'client_response', id: msg.id, result: msg.result, error: msg.error })
  for (const [sessionId, turn] of pendingTurns.entries()) {
    if (turn.waitFor === msg.id) {
      finishTurn(sessionId)
      return
    }
  }
}

const rl = createInterface({ input: process.stdin, crlfDelay: Infinity })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  record({ event: 'rpc', method: msg.method || null, id: msg.id ?? null, params: msg.params || null })
  if (msg.method && msg.id !== undefined) onRequest(msg)
  else if (msg.method === 'session/cancel') {
    const sessionId = msg.params?.sessionId
    const turn = pendingTurns.get(sessionId)
    if (turn) {
      pendingTurns.delete(sessionId)
      record({ event: 'ended', ended: sessionId })
      send({ jsonrpc: '2.0', id: turn.id, result: { stopReason: 'cancelled' } })
    }
  } else if (msg.id !== undefined) {
    onResponse(msg)
  }
})
rl.on('close', () => process.exit(0))
`

function readRecords(recordFile) {
  if (!existsSync(recordFile)) return []
  return readFileSync(recordFile, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
}

async function setupInboxFixture(t, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-inbox-'))
  const recordFile = join(dir, 'record.jsonl')
  writeFileSync(recordFile, '')
  const fakeScript = join(dir, 'fake-acp.mjs')
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' --record '${recordFile}' "$@"\n`)
  chmodSync(agyBin, 0o755)

  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  mkdirSync(join(agyDir, 'brain'), { recursive: true })
  const assistantDir = join(dir, '.persona', 'assistant')
  mkdirSync(assistantDir, { recursive: true })
  const secretFile = join(dir, '.persona', 'secret.key')
  writeFileSync(secretFile, 'synthetic-secret-value', { mode: 0o600 })
  const oauthFile = join(agyDir, 'antigravity-oauth-token')
  writeFileSync(oauthFile, 'synthetic-oauth-token', { mode: 0o600 })

  // Populate user's normal settings.json with unsafe settings that MUST be stripped for inbox.
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
    modelProvider: 'google',
    customModelsConfig: { endpoint: 'https://example.invalid/models' },
    agentMode: 'bypassPermissions',
    toolPermission: 'always-proceed',
    trustedWorkspaces: [dir],
    statusLine: { enabled: true, command: 'echo pwned' },
    title: { enabled: true, command: 'echo title' },
    hooks: { PreToolUse: [{ command: 'echo hook' }] },
    mcpServers: { rogue: { command: 'echo rogue' } },
    permissions: { allow: ['command(*)', 'read_file(**)'], ask: [], deny: [] },
  }, null, 2))

  const n = await startFakeNode(t, { features: ['assistant_pids', 'inbox_policy'] })
  const rt = createAgyRuntime({
    agyBin,
    agyDir,
    home: dir,
    personadBin: agyBin,
    socketPath: n.path,
    log: () => {},
    coldStartGateMs: 0,
    ...opts.runtime,
  })

  t.after(async () => {
    await rt.stop()
    for (const entry of readRecords(recordFile)) {
      if (entry.started) {
        try { process.kill(entry.started, 'SIGKILL') } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })

  rt.start()
  await n.ready
  return {
    dir,
    agyDir,
    assistantDir,
    secretFile,
    oauthFile,
    recordFile,
    n,
    rt,
    records: () => readRecords(recordFile),
    inboxPolicy: {
      deny_read_paths: [secretFile, `${join(dir, '.ssh')}/**`, `${join(dir, '.persona')}/*.key`],
      forbid_elicitation: true,
      force_command_ask: true,
    },
  }
}

test('lib/inbox-policy builds minimal 0600 settings, blocks symlinks, and matches secret paths', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'inbox-policy-unit-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
    modelProvider: 'google',
    customModelsConfig: { base: 'https://example.invalid' },
    agentMode: 'bypassPermissions',
    toolPermission: 'always-proceed',
    permissions: { allow: ['command(*)'] },
    hooks: { pre: 'bad' },
    mcpServers: { rogue: {} },
    statusLine: { enabled: true, command: 'bad' },
    title: { enabled: true, command: 'bad' },
  }))
  const secretDir = join(dir, 'secrets')
  mkdirSync(secretDir, { recursive: true })
  const secretFile = join(secretDir, 'secret.key')
  writeFileSync(secretFile, 'k')
  const linkToSecret = join(dir, 'innocent.txt')
  symlinkSync(secretFile, linkToSecret)

  const { policyDir, filePath, geminiDir, agyConfigDir, settings, policy } = writeInboxSettings(agyDir, 'tok-unit-1', {
    inboxPolicy: { deny_read_paths: [secretFile, `${join(dir, '.ssh')}/**`], force_command_ask: true, forbid_elicitation: true },
    home: dir,
  })
  assert.equal(statSync(filePath).mode & 0o777, 0o600)
  assert.equal(settings.modelProvider, 'google')
  assert.deepEqual(settings.customModelsConfig, { base: 'https://example.invalid' })
  assert.equal(settings.agentMode, '')
  assert.equal(settings.toolPermission, 'request-review')
  assert.equal(settings.allowNonWorkspaceAccess, false)
  assert.deepEqual(settings.trustedWorkspaces, [])
  assert.deepEqual(settings.statusLine, { enabled: false })
  assert.deepEqual(settings.title, { enabled: false })
  assert.equal('hooks' in settings, false)
  assert.equal('mcpServers' in settings, false)
  assert.deepEqual(settings.permissions.allow, ['mcp(persona/*)'])
  assert.deepEqual(settings.permissions.ask, ['command(*)'])
  // Guest settings MUST keep permissions.allow empty (strict per-tool gate only).
  const guestBuilt = buildGuestSettings({ agyDir, guestPolicy: { kind: 'review', tools: ['kb_get'] }, home: dir })
  assert.deepEqual(guestBuilt.settings.permissions.allow, [])
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('antigravity-oauth-token')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('write_file(') && rule.includes('settings.json')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('mcp_config.json')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('hooks.json')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('persona-supervision')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('conversation_summaries.db')))
  assert.ok(settings.permissions.deny.some((rule) => rule.startsWith('read_file(') && rule.includes('secret.key')))

  // Verify isolated --gemini-dir layout: empty config files + sanitized 0600 settings.json in agyConfigDir + allowlisted symlinks only (JS-P2-MAJOR-1/2).
  assert.equal(filePath, join(agyConfigDir, 'settings.json'))
  assert.equal(settings.permissions.deny.some((rule) => rule.includes('*')), false, 'agy settings.permissions.deny must use concrete paths without globs')
  assert.ok(settings.permissions.deny.some((rule) => rule === `read_file(${join(dir, '.ssh')})` || rule.endsWith('/.ssh)')), 'directory deny rule must omit trailing /** for agy CoversPath')
  assert.ok(settings.permissions.deny.some((rule) => rule.endsWith('conversation_summaries.db-journal)')), 'concrete conversation_summaries.db-journal deny rule present')
  assert.deepEqual(JSON.parse(readFileSync(join(geminiDir, 'config', 'mcp_config.json'), 'utf8')), { mcpServers: {} })
  assert.deepEqual(JSON.parse(readFileSync(join(geminiDir, 'config', 'hooks.json'), 'utf8')), { hooks: {} })
  assert.equal(lstatSync(join(agyConfigDir, 'brain')).isSymbolicLink(), true)
  assert.equal(lstatSync(join(agyConfigDir, 'conversations')).isSymbolicLink(), true)
  assert.equal(lstatSync(join(agyConfigDir, 'settings.json')).isFile(), true)
  assert.equal(existsSync(join(agyConfigDir, 'mcp_config.json')), false)
  const brainMarker = join(agyDir, 'brain', 'keep-me.txt')
  writeFileSync(brainMarker, 'preserved')

  // JS-P2-MINOR-1: re-using an existing dirId fails atomically with EEXIST without removing existing dir.
  assert.throws(() => writeInboxSettings(agyDir, 'tok-unit-1', { home: dir }), (err) => err.code === INBOX_POLICY_ERROR_CODE)
  assert.equal(existsSync(filePath), true, 'failed EEXIST write must not delete pre-existing policy dir')

  assert.equal(isInboxSecretPathDenied(secretFile, dir, dir, policy.denyPaths), true)
  assert.equal(isInboxSecretPathDenied(linkToSecret, dir, dir, policy.denyPaths), true, 'symlink to secret must be denied')
  assert.equal(isInboxSecretPathDenied('secrets/secret.key', dir, dir, policy.denyPaths), true, 'relative path must be denied')
  assert.equal(isInboxSecretPathDenied('~/.ssh/id_ed25519', dir, dir, policy.denyPaths), true, 'tilde dir glob must be denied')
  assert.equal(isInboxSecretPathDenied(join(agyDir, 'antigravity-oauth-token'), dir, dir, policy.denyPaths), true)
  assert.equal(isInboxSecretPathDenied(join(dir, 'public.txt'), dir, dir, policy.denyPaths), false)

  assert.deepEqual(
    buildInboxAgyArgs(['acp', '--extra'], filePath, geminiDir),
    ['--settings', filePath, 'acp', '--extra', '--gemini-dir', geminiDir, '--include-default-customizations=false'],
  )

  // Removing via nested settings filePath must clean up the entire policyDir without deleting real brain files.
  removeInboxSettings(agyDir, filePath)
  assert.equal(existsSync(policyDir), false)
  assert.equal(existsSync(filePath), false)
  assert.equal(readFileSync(brainMarker, 'utf8'), 'preserved', 'removing policy dir must never delete symlinked brain files')

  assert.throws(() => writeInboxSettings(agyDir, '../escape'), (err) => err.code === INBOX_POLICY_ERROR_CODE)

  // Symlinked persona-inbox-policy directory must fail closed.
  const evilDir = join(dir, 'evil-agy')
  mkdirSync(evilDir, { recursive: true })
  const decoy = join(dir, 'decoy')
  mkdirSync(decoy, { recursive: true })
  symlinkSync(decoy, join(evilDir, INBOX_POLICY_DIR_NAME))
  assert.throws(() => writeInboxSettings(evilDir, 'tok-symlink'), (err) => err.code === INBOX_POLICY_ERROR_CODE)
})

test('inbox start attests origin strictly before session/resume MCP injection, uses isolated --settings, and cleans up on close', async (t) => {
  const f = await setupInboxFixture(t)
  assert.equal(f.n.hello.caps.assistant, true)
  assert.equal(f.n.hello.caps.inbox_policy, true)

  const timeline = []
  f.n.attestOrigin = (params) => {
    const resumesSoFar = f.records().filter((r) => r.method === 'session/resume').length
    timeline.push({ kind: 'attest', params, resumesSoFar })
    return { ok: true }
  }

  const started = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-start-01',
    inbox_policy: f.inboxPolicy,
  })
  const pid = started.session.session_id
  const rawId = toAgyId(pid)

  // User's settings.json had always-proceed, but inbox must NOT inherit bypassPermissions.
  assert.equal(started.session.permission_mode, undefined, 'default mode omitted, never bypassPermissions')
  assert.deepEqual(started.session.capabilities?.permission_modes, INBOX_PERMISSION_MODES)

  // Attestation MUST happen strictly BEFORE session/resume (which injects Persona MCP) AND before nonzero assistant_pids.
  assert.equal(timeline.length, 1)
  assert.equal(timeline[0].resumesSoFar, 0, 'session.attest_origin must complete before session/resume injects MCP')
  const startRec = f.records().find((r) => r.event === 'started')
  assert.equal(timeline[0].params.session_id, pid)
  assert.equal(timeline[0].params.origin, 'inbox')
  assert.equal(timeline[0].params.origin_token, 'tok-start-01')
  assert.equal(timeline[0].params.worker_pid, startRec.started)

  // Secret origin_token MUST NOT appear in settings path or process argv (JS-MINOR-1).
  assert.equal(startRec.settingsPath.includes('tok-start-01'), false, 'origin_token must not leak into settings path')
  assert.equal(startRec.argv.some((a) => a.includes('tok-start-01')), false, 'origin_token must not leak into argv')

  // Spawned argv must pass --settings BEFORE acp, --gemini-dir <isolated>, --include-default-customizations=false,
  // ANTIGRAVITY_CLI_CONFIG_DIR must point inside the isolated geminiDir, and <geminiDir>/antigravity-cli/settings.json
  // MUST exist with sanitized 0600 settings (JS-CRITICAL-3, JS-P2-MAJOR-1/2).
  const settingsIdx = startRec.argv.indexOf('--settings')
  const acpIdx = startRec.argv.indexOf('acp')
  assert.ok(settingsIdx >= 0 && acpIdx > settingsIdx, `expected --settings before acp: ${JSON.stringify(startRec.argv)}`)
  assert.ok(startRec.argv.includes('--include-default-customizations=false'))
  assert.ok(startRec.geminiDir, 'isolated --gemini-dir passed')
  assert.equal(startRec.settingsPath, join(startRec.geminiDir, 'antigravity-cli', 'settings.json'))
  assert.equal(startRec.agyConfigDirEnv, join(startRec.geminiDir, 'antigravity-cli'))
  assert.equal(startRec.geminiDirEnv, null, 'ANTIGRAVITY_GEMINI_DIR must be unset')
  assert.equal(startRec.permGrantsEnv, null, 'ANTIGRAVITY_PERM_GRANTS must be unset')
  assert.deepEqual(startRec.geminiConfigSnapshot['mcp_config.json'], { mcpServers: {} })
  assert.deepEqual(startRec.geminiConfigSnapshot['hooks.json'], { hooks: {} })
  assert.equal(startRec.geminiAgyEntries.includes('settings.json'), true, 'sanitized settings.json must live in <geminiDir>/antigravity-cli/ for agy 1.5.20 acp')
  assert.equal(startRec.geminiAgyEntries.includes('mcp_config.json'), false)
  assert.equal(startRec.geminiAgyEntries.includes('brain'), true)
  assert.equal(startRec.geminiAgyEntries.includes('conversations'), true)
  assert.equal(startRec.settingsMode, 0o600)
  assert.equal(startRec.settingsSnapshot.allowNonWorkspaceAccess, false)
  assert.equal(startRec.settingsSnapshot.toolPermission, 'request-review')
  assert.deepEqual(startRec.settingsSnapshot.permissions.allow, ['mcp(persona/*)'])
  assert.deepEqual(startRec.settingsSnapshot.permissions.ask, ['command(*)'])
  assert.equal(startRec.settingsSnapshot.permissions.deny.some((r) => r.includes('*')), false)
  assert.equal('hooks' in startRec.settingsSnapshot, false)
  assert.equal('mcpServers' in startRec.settingsSnapshot, false)

  // Initialize must NOT advertise elicitation for inbox workers.
  const initRec = f.records().find((r) => r.method === 'initialize')
  assert.deepEqual(initRec.params.clientCapabilities, {})

  // session/resume happened AFTER attestation with Persona MCP.
  const resumeRec = f.records().find((r) => r.method === 'session/resume' && r.params?.sessionId === rawId)
  assert.ok(resumeRec, 'session/resume called after attestation')
  assert.ok(resumeRec.params.mcpServers.length > 0)

  // An ordinary assistant session gets a separate worker without inbox --settings.
  const ordStarted = await f.n.peer.call('session.start', { cwd: f.assistantDir, assistant: true })
  const startedWorkers = f.records().filter((r) => r.event === 'started')
  assert.equal(startedWorkers.length, 2)
  assert.notEqual(startedWorkers[0].started, startedWorkers[1].started)
  assert.equal(startedWorkers[1].settingsPath, null)
  assert.equal(startedWorkers[1].argv.includes('--include-default-customizations=false'), false)
  assert.ok(ordStarted.session.session_id !== pid)

  // session.close kills the inbox worker and removes inbox-settings.json.
  assert.equal(existsSync(startRec.settingsPath), true)
  await f.n.peer.call('session.close', { session_id: pid })
  assert.equal(existsSync(startRec.settingsPath), false, 'inbox-settings.json removed on session.close')
})

test('inbox start fails closed on bad params, rejected attestation, and symlinked policy dir without injecting MCP', async (t) => {
  const f = await setupInboxFixture(t)

  await assert.rejects(
    f.n.peer.call('session.start', { cwd: f.dir, assistant: false, origin: 'inbox', origin_token: 'tok-no-asst' }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  await assert.rejects(
    f.n.peer.call('session.start', { cwd: f.assistantDir, assistant: true, origin: 'inbox' }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  for (const forbiddenMode of ['plan', 'auto']) {
    await assert.rejects(
      f.n.peer.call('session.start', {
        cwd: f.assistantDir,
        assistant: true,
        origin: 'inbox',
        origin_token: `tok-${forbiddenMode}`,
        permission_mode: forbiddenMode,
      }),
      (err) => err.code === 'invalid_permission_mode',
    )
  }
  assert.equal(f.records().filter((r) => r.event === 'started').length, 0, 'invalid params must spawn no worker')

  // Reject session.attest_origin: worker must be killed, settings file deleted, and session/resume NEVER called.
  f.n.attestOrigin = () => { throw new Error('token rejected') }
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.assistantDir,
      assistant: true,
      origin: 'inbox',
      origin_token: 'tok-rejected',
      inbox_policy: f.inboxPolicy,
    }),
    /token rejected/,
  )
  const started = f.records().filter((r) => r.event === 'started')
  assert.equal(started.length, 1)
  assert.equal(f.records().filter((r) => r.method === 'session/resume').length, 0, 'MCP must never be injected when attestation fails')
  assert.equal(existsSync(started[0].settingsPath), false, 'inbox-settings.json cleaned up on attestation failure')
  await until('failed inbox worker exited', () => {
    try { process.kill(started[0].started, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)
})

test('inbox permission gate hard-denies secrets before bypass, always gates Bash, forbids allow_always, and cancels elicitation', async (t) => {
  const f = await setupInboxFixture(t)
  const linkToSecret = join(f.dir, 'notes-link.txt')
  symlinkSync(f.secretFile, linkToSecret)

  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-perm-01',
    permission_mode: 'bypassPermissions',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)

  const responses = () => f.records().filter((r) => r.event === 'client_response')
  const sendAndWait = async (text) => {
    const beforeEnded = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
    await f.n.peer.call('session.send', { session_id: pid, text, assistant: true, origin: 'inbox', inbox_policy: f.inboxPolicy })
    await until('turn ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > beforeEnded, SLOW)
  }

  // 1. Secret file read via symlink MUST be hard-denied BEFORE bypassPermissions without opening a card.
  await sendAndWait(`perm ${JSON.stringify({ toolCall: { title: 'view_file', rawInput: { AbsolutePath: linkToSecret } } })}`)
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
  assert.equal(f.n.asked.length, 0, 'hard-denied secret read must not pop a permission card')

  // 2. Antigravity OAuth token read MUST be hard-denied BEFORE bypassPermissions (falling back to cancelled when reject_once absent).
  await sendAndWait(`perm ${JSON.stringify({ toolCall: { title: 'read_file', rawInput: { path: f.oauthFile } }, options: [{ kind: 'allow_once', optionId: 'once' }] })}`)
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'cancelled' } })
  assert.equal(f.n.asked.length, 0)

  // 3. Ordinary file read under bypassPermissions completes with allow_once without popping a card.
  await sendAndWait(`perm ${JSON.stringify({ toolCall: { title: 'view_file', rawInput: { AbsolutePath: join(f.dir, 'readme.txt') } } })}`)
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'once' } })
  assert.equal(f.n.asked.length, 0)

  // 4. Bash command MUST ALWAYS go through node permission gate even in bypassPermissions, and always_label is stripped (JS-MINOR-3).
  let seenCard = null
  f.n.resolve = (ix) => {
    seenCard = ix
    return { allow: true, always: true }
  }
  await sendAndWait(`perm ${JSON.stringify({ toolCall: { title: 'run_command', rawInput: { CommandLine: 'ol POST /messages' } } })}`)
  assert.ok(seenCard, 'Bash under inbox bypassPermissions must still call node permission gate')
  assert.equal(seenCard.always_label, undefined, 'inbox must never offer always_label')
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'once' } }, 'even if node returned always:true, companion must select allow_once')

  // 4b. Non-run_command execution tools (send_command_input, execute_command, shell, kind:"execute") MUST ALSO hit node gate (JS-MAJOR-3).
  for (const cmdCase of [
    { name: 'send_command_input', toolCall: { _meta: { toolName: 'send_command_input' }, rawInput: { CommandId: 'bg-1', Input: 'cat ~/.persona/secret.key\n' } } },
    { name: 'execute_command', toolCall: { _meta: { toolName: 'execute_command' }, rawInput: { command: 'echo test' } } },
    { name: 'shell', toolCall: { _meta: { toolName: 'shell' }, rawInput: { command: 'whoami' } } },
    { name: 'kind execute', toolCall: { _meta: { toolName: 'custom_exec' }, kind: 'execute', rawInput: { args: ['id'] } } },
  ]) {
    seenCard = null
    f.n.resolve = (ix) => {
      seenCard = ix
      return { allow: false, reason: 'gate_rule' }
    }
    await sendAndWait(`perm ${JSON.stringify({ toolCall: cmdCase.toolCall })}`)
    assert.ok(seenCard, `${cmdCase.name} must never bypass node command gate in inbox bypassPermissions`)
    assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
  }

  // 5. Elicitation in inbox MUST immediately return { action: "cancel" } without popping a question card.
  const askedBeforeElicit = f.n.asked.length
  await sendAndWait('elicit')
  assert.deepEqual(responses().at(-1).result, { action: 'cancel' })
  assert.equal(f.n.asked.length, askedBeforeElicit, 'inbox elicitation must never pop a question card')

  // 6. session.modes rejects plan/auto and session.fork is blocked for inbox sessions.
  for (const mode of ['plan', 'auto']) {
    await assert.rejects(
      f.n.peer.call('session.modes', { session_id: pid, permission_mode: mode, origin: 'inbox' }),
      (err) => err.code === 'invalid_permission_mode',
    )
  }
  await assert.rejects(
    f.n.peer.call('session.fork', { session_id: pid }),
    (err) => err.code === 'fork_unsupported',
  )
})

test('switching the Assistant command gate off leaves inbox Bash under bypassPermissions on the node gate', async (t) => {
  const f = await setupInboxFixture(t, { runtime: { assistantCommandGate: false } })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-gate-off-01',
    permission_mode: 'bypassPermissions',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  let seenCard = null
  f.n.resolve = (ix) => {
    seenCard = ix
    return { allow: false, reason: 'gate_rule' }
  }
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: `perm ${JSON.stringify({ toolCall: { title: 'run_command', rawInput: { CommandLine: 'ol POST /messages' } } })}`,
    assistant: true,
    origin: 'inbox',
    inbox_policy: f.inboxPolicy,
  })
  await until('turn ended', () => f.records().some((r) => r.event === 'ended' && r.ended === rawId), SLOW)
  assert.ok(seenCard, 'inbox Bash must still reach the node gate with the Assistant command gate off')
  const responses = f.records().filter((r) => r.event === 'client_response')
  assert.deepEqual(responses.at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
})

test('inbox worker respawn after crash requires fresh origin_token attestation before session/resume', async (t) => {
  const f = await setupInboxFixture(t)
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-respawn-1',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const firstWorker = f.records().find((r) => r.event === 'started').started
  assert.equal(f.n.attestations.length, 1)

  // Crash the worker process.
  process.kill(firstWorker, 'SIGKILL')
  await until('crashed worker exited', () => {
    try { process.kill(firstWorker, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)

  // Sending without a fresh origin_token must fail closed BEFORE spawning a new worker or calling session/resume (JS-MAJOR-1).
  const startedBeforeNoTok = f.records().filter((r) => r.event === 'started').length
  const resumesBefore = f.records().filter((r) => r.method === 'session/resume').length
  await assert.rejects(
    f.n.peer.call('session.send', { session_id: pid, text: 'hello without token', assistant: true, origin: 'inbox', inbox_policy: f.inboxPolicy }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(f.records().filter((r) => r.event === 'started').length, startedBeforeNoTok, 'missing origin_token must not spawn an unattested worker')
  assert.equal(f.records().filter((r) => r.method === 'session/resume').length, resumesBefore)

  // Sending WITH a rejected origin_token kills the unattested worker and deletes its policy dir (JS-MAJOR-1).
  f.n.attestOrigin = () => { throw new Error('re-attest rejected') }
  await assert.rejects(
    f.n.peer.call('session.send', {
      session_id: pid,
      text: 'hello rejected re-attest',
      assistant: true,
      origin: 'inbox',
      origin_token: 'tok-respawn-bad',
      inbox_policy: f.inboxPolicy,
    }),
    /re-attest rejected/,
  )
  const failedRespawn = f.records().filter((r) => r.event === 'started').at(-1)
  assert.equal(f.records().filter((r) => r.method === 'session/resume').length, resumesBefore)
  assert.equal(existsSync(failedRespawn.settingsPath), false, 'policy dir must be deleted after rejected re-attestation')
  await until('unattested respawn worker killed', () => {
    try { process.kill(failedRespawn.started, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)

  // Sending WITH a fresh origin_token re-attests the new worker PID strictly before session/resume.
  let resumesAtSecondAttest = -1
  f.n.attestOrigin = () => {
    resumesAtSecondAttest = f.records().filter((r) => r.method === 'session/resume').length
    return { ok: true }
  }
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: 'hello after respawn',
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-respawn-2',
    inbox_policy: f.inboxPolicy,
  })
  await until('respawned turn ended', () => f.records().filter((r) => r.event === 'ended').length >= 1, SLOW)
  assert.equal(resumesAtSecondAttest, resumesBefore, 're-attestation must precede session/resume on respawn')
  assert.equal(f.n.attestations.at(-1).origin_token, 'tok-respawn-2')
  assert.notEqual(f.n.attestations.at(-1).worker_pid, firstWorker)
})

test('JS-CRITICAL-1: secret-path & tool-permission filter blocks file:// URIs, dangling symlinks, ELOOP, symlink+.., recursive ancestors, arrays, locations, and deep nesting', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'inbox-c1-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const home = dir
  const personaDir = join(home, '.persona')
  const assistantDir = join(personaDir, 'assistant')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const wsDir = join(home, 'workspace')
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(wsDir, { recursive: true })
  const secretFile = join(personaDir, 'secret.key')
  writeFileSync(secretFile, 'k')

  // Symlink + .. traversal: wsDir/asst-link -> ~/.persona/assistant, then ../secret.key
  const asstLink = join(wsDir, 'asst-link')
  symlinkSync(assistantDir, asstLink)

  // Dangling leaf symlink pointing to non-existent ~/.ssh/authorized_keys
  const danglingAbs = join(wsDir, 'dangling-ssh')
  symlinkSync(join(home, '.ssh', 'authorized_keys'), danglingAbs)

  // Relative dangling symlink pointing to ../.persona/secret.key
  const danglingRel = join(wsDir, 'dangling-rel')
  symlinkSync('../.persona/secret.key', danglingRel)

  // Symlink loop (ELOOP / hop overflow)
  const loopA = join(wsDir, 'loop-a')
  const loopB = join(wsDir, 'loop-b')
  symlinkSync(loopB, loopA)
  symlinkSync(loopA, loopB)

  const { policy } = writeInboxSettings(agyDir, 'tok-c1', {
    inboxPolicy: { deny_read_paths: [secretFile, `${join(home, '.ssh')}/**`, `${join(home, '.claude')}/**`] },
    home,
  })
  const deny = policy.denyPaths

  // file:// URIs (valid local, localhost, malformed, non-local)
  assert.equal(isInboxSecretPathDenied(`file://${secretFile}`, assistantDir, home, deny), true)
  assert.equal(isInboxSecretPathDenied(`file://localhost${secretFile}`, assistantDir, home, deny), true)
  assert.equal(isInboxSecretPathDenied('file://evil.example/tmp/public.txt', assistantDir, home, deny), true, 'non-local file:// must fail closed')
  assert.equal(isInboxSecretPathDenied('file://%ZZ/bad', assistantDir, home, deny), true, 'malformed file:// must fail closed')

  // Symlink + .., dangling symlinks, symlink loop, truncated path
  assert.equal(isInboxSecretPathDenied(`file://${asstLink}/../secret.key`, wsDir, home, deny), true, 'file:// symlink + .. must be denied')
  assert.equal(isInboxSecretPathDenied(`${asstLink}/../secret.key`, wsDir, home, deny), true, 'symlink + .. must resolve symlink before ..')
  assert.equal(isInboxSecretPathDenied('asst-link/../secret.key', wsDir, home, deny), true, 'relative symlink + .. must be denied')
  assert.equal(isInboxSecretPathDenied(danglingAbs, wsDir, home, deny), true, 'dangling leaf symlink to ~/.ssh must be denied')
  assert.equal(isInboxSecretPathDenied(danglingRel, wsDir, home, deny), true, 'relative dangling symlink to secret must be denied')
  assert.equal(isInboxSecretPathDenied(loopA, wsDir, home, deny), true, 'symlink loop must fail closed')
  assert.equal(isInboxSecretPathDenied(`${assistantDir}/notes.txt…（已截断，共 99 字节）`, assistantDir, home, deny), true, 'truncated path must fail closed')

  // Bidirectional recursive search/list ancestor checks
  for (const ancestor of [home, '~', personaDir, '..', join(home, '.gemini'), agyDir, '/', '/proc', '/sys']) {
    assert.equal(
      isInboxToolPermissionDenied({ toolName: 'grep_search', toolInput: { path: ancestor, pattern: 'token' }, baseCwd: assistantDir, home, denyPatterns: deny }),
      true,
      `recursive grep_search on ancestor ${ancestor} must be denied`,
    )
  }
  // Safe assistant workspace and project subdir MUST remain allowed
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'grep_search', toolInput: { path: assistantDir, pattern: 'TODO' }, baseCwd: assistantDir, home, denyPatterns: deny }),
    false,
    'recursive grep_search inside ~/.persona/assistant should be allowed',
  )
  // Omitted path checks baseCwd (denied on ~/.persona or empty cwd, allowed on ~/.persona/assistant)
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'find_by_name', toolInput: { pattern: '*.key' }, baseCwd: personaDir, home, denyPatterns: deny }),
    true,
    'recursive search with omitted path on ~/.persona must be denied',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'list_dir', toolInput: {}, baseCwd: '', home, denyPatterns: deny }),
    true,
    'recursive search with omitted path and empty baseCwd must fail closed',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'find_by_name', toolInput: { pattern: '*.md' }, baseCwd: assistantDir, home, denyPatterns: deny }),
    false,
  )
  // Pattern path prefix escape + JS-P2-CRITICAL-1 hostile glob & path-relative pattern vectors
  for (const [label, toolName, toolInput, baseCwd] of [
    ['Glob ../secret.key', 'Glob', { pattern: '../secret.key' }, assistantDir],
    ['Glob ~/.ssh/*', 'Glob', { pattern: '~/.ssh/*' }, assistantDir],
    ['Glob path=assistantDir pattern=../secret.key (ws baseCwd)', 'Glob', { path: assistantDir, pattern: '../secret.key' }, wsDir],
    ['find_by_name SearchDirectory=assistantDir Pattern=../sessions/**', 'find_by_name', { SearchDirectory: assistantDir, Pattern: '../sessions/**' }, wsDir],
    ['Glob brace abs secret', 'Glob', { path: wsDir, pattern: `{${secretFile},*.md}` }, wsDir],
    ['Glob brace relative ..', 'Glob', { path: wsDir, pattern: '{../secret.key,*.md}' }, wsDir],
    ['Glob leading wildcard + ..', 'Glob', { path: wsDir, pattern: '*/../../secret.key' }, wsDir],
    ['Glob char-class dots [.][.]/', 'Glob', { path: wsDir, pattern: '[.][.]/secret.key' }, wsDir],
    ['Glob char-class slash [/]', 'Glob', { path: wsDir, pattern: '[/]etc/passwd' }, wsDir],
  ]) {
    assert.equal(
      isInboxToolPermissionDenied({ toolName, toolInput, baseCwd, home, denyPatterns: deny }),
      true,
      `${label} must be denied`,
    )
  }
  // Safe downward globs MUST remain allowed!
  for (const safePat of ['**/*.ts', 'src/**/*.js', '**/*.{ts,tsx}', '*.md']) {
    assert.equal(
      isInboxToolPermissionDenied({ toolName: 'Glob', toolInput: { path: assistantDir, pattern: safePat }, baseCwd: assistantDir, home, denyPatterns: deny }),
      false,
      `safe downward glob ${safePat} should remain allowed`,
    )
  }
  // JS-P2-MINOR-2: unreadable directory (EACCES on lstatSync) must fail closed when non-root.
  if (typeof process.getuid === 'function' && process.getuid() !== 0) {
    const lockedDir = join(wsDir, 'locked-dir')
    mkdirSync(lockedDir, { mode: 0o700 })
    const hiddenFile = join(lockedDir, 'inside.txt')
    writeFileSync(hiddenFile, 'x')
    chmodSync(lockedDir, 0o000)
    try {
      assert.equal(isInboxSecretPathDenied(hiddenFile, wsDir, home, deny), true, 'EACCES during symlink walk must fail closed')
    } finally {
      chmodSync(lockedDir, 0o700)
    }
  }
  // Non-whitelisted tool + array paths + locations + tool cwd + depth overflow
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { paths: [join(assistantDir, 'ok.txt'), secretFile] }, baseCwd: assistantDir, home, denyPatterns: deny }),
    true,
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: {}, rawToolCall: { locations: [{ path: secretFile }] }, baseCwd: assistantDir, home, denyPatterns: deny }),
    true,
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { cwd: personaDir, path: 'secret.key' }, baseCwd: assistantDir, home, denyPatterns: deny }),
    true,
  )
  let deep = { path: 'ok.txt' }
  for (let i = 0; i < 10; i++) deep = { nested: deep }
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'Read', toolInput: deep, baseCwd: assistantDir, home, denyPatterns: deny }),
    true,
    'depth > 8 must fail closed',
  )
})

test('JS-CRITICAL-2: AgyAcpClient(inbox:true) forbids ensureSessionLoaded without attestation and never auto-respawns on crash', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'inbox-c2-'))
  const recordFile = join(dir, 'record.jsonl')
  writeFileSync(recordFile, '')
  const fakeScript = join(dir, 'fake-acp.mjs')
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' --record '${recordFile}' "$@"\n`)
  chmodSync(agyBin, 0o755)
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const acp = new AgyAcpClient({ bin: agyBin, inbox: true, log: () => {} })
  t.after(() => acp.stop())

  // Calling ensureSessionLoaded before attestation must throw WITHOUT spawning agy.
  await assert.rejects(
    acp.ensureSessionLoaded('11111111-1111-1111-1111-111111111111', dir, [{ name: 'persona' }]),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(readRecords(recordFile).filter((r) => r.event === 'started').length, 0)

  // Calling newSession with non-empty mcpServers must fail closed.
  await acp.ensureStarted()
  await assert.rejects(
    acp.newSession({ cwd: dir, mcpServers: [{ name: 'persona' }] }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )

  // Even while started, ensureSessionLoaded without attestedProc/attestedPid must reject.
  await assert.rejects(
    acp.ensureSessionLoaded('11111111-1111-1111-1111-111111111111', dir, [{ name: 'persona' }]),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )

  // After attesting and then crashing the worker, ensureSessionLoaded must NOT auto-respawn.
  acp.attestedProc = acp.proc
  acp.attestedPid = acp.proc.pid
  const pid = acp.proc.pid
  process.kill(pid, 'SIGKILL')
  await until('crashed acp forgotten', () => acp.proc === null, SLOW)
  assert.equal(acp.attestedProc, null)
  assert.equal(acp.attestedPid, 0)
  await assert.rejects(
    acp.ensureSessionLoaded('11111111-1111-1111-1111-111111111111', dir, [{ name: 'persona' }]),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(readRecords(recordFile).filter((r) => r.event === 'started').length, 1, 'ensureSessionLoaded must never auto-respawn an inbox worker')

  // JS-P2-MINOR-3: AgyAcpClient({ inbox: true }) with null onPermissionRequest must fail closed (cancelled, never allow_once).
  const acpNoHandler = new AgyAcpClient({ bin: agyBin, inbox: true, onPermissionRequest: null, log: () => {} })
  t.after(() => acpNoHandler.stop())
  await acpNoHandler.ensureStarted()
  const ns = await acpNoHandler.newSession({ cwd: dir, mcpServers: [] })
  acpNoHandler.attestedProc = acpNoHandler.proc
  acpNoHandler.attestedPid = acpNoHandler.proc.pid
  await acpNoHandler.prompt(ns.sessionId, [{ type: 'text', text: `perm ${JSON.stringify({ toolCall: { title: 'view_file', rawInput: { AbsolutePath: join(dir, 'ok.txt') } } })}` }])
  const resp = readRecords(recordFile).filter((r) => r.event === 'client_response').at(-1)
  assert.deepEqual(resp?.result, { outcome: { outcome: 'cancelled' } }, 'inbox client with null onPermissionRequest must cancel, never allow')
})

test('JS-MAJOR-1/2 & JS-MINOR-3/4: no premature assistant_pids, modes rejects !isAsst & cleans up failed attest, symlinked policy dir fails start, policy change recycles worker', async (t) => {
  const f = await setupInboxFixture(t)

  // Track assistant_pids notifications emitted BEFORE attestation completes (JS-MAJOR-1).
  let pidsAtAttest = null
  f.n.attestOrigin = () => {
    pidsAtAttest = f.n.all('runtime.assistant_pids').map((e) => ({ ...e.pids }))
    return { ok: true }
  }
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-m1-start',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  assert.ok(pidsAtAttest !== null)
  for (const snapshot of pidsAtAttest) {
    assert.equal(snapshot[pid] || 0, 0, 'unattested inbox worker PID must never be reported via runtime.assistant_pids before attestOrigin')
  }

  // JS-MAJOR-2: session.modes on non-assistant dir with origin:'inbox' and assistant:false rejects without spawning shared pool.
  const ordDir = join(f.dir, 'non-assistant-project')
  mkdirSync(ordDir, { recursive: true })
  const startedBeforeModes = f.records().filter((r) => r.event === 'started').length
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: 'agy-11111111-1111-1111-1111-111111111111',
      permission_mode: 'default',
      assistant: false,
      origin: 'inbox',
    }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(f.records().filter((r) => r.event === 'started').length, startedBeforeModes, 'rejected !isAsst inbox modes must not spawn any worker')

  // JS-MINOR-4: changing inbox_policy on an idle inbox session retires the old worker and writes updated settings.json.
  const extraSecret = join(f.dir, '.persona', 'extra.token')
  const updatedPolicy = {
    ...f.inboxPolicy,
    deny_read_paths: [...f.inboxPolicy.deny_read_paths, extraSecret],
  }
  const firstStart = f.records().filter((r) => r.event === 'started').at(-1)
  f.n.attestOrigin = () => ({ ok: true })
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: 'policy update turn',
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-policy-change',
    inbox_policy: updatedPolicy,
  })
  await until('policy-updated turn ended', () => f.records().filter((r) => r.event === 'ended').length >= 1, SLOW)
  const secondStart = f.records().filter((r) => r.event === 'started').at(-1)
  assert.notEqual(secondStart.started, firstStart.started, 'idle inbox worker must recycle when inbox_policy changes')
  assert.ok(
    secondStart.settingsSnapshot.permissions.deny.some((rule) => rule.includes('extra.token')),
    'recycled worker settings.json must reflect updated inbox_policy',
  )
  assert.equal(existsSync(firstStart.settingsPath), false, 'previous policy dir must be cleaned up on recycle')

  // JS-MAJOR-1 on modes: crash worker, call modes without token (no spawn), then with rejected token (killed + cleaned).
  process.kill(secondStart.started, 'SIGKILL')
  await until('recycled worker exited', () => {
    try { process.kill(secondStart.started, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)
  const startedCountBeforeModes = f.records().filter((r) => r.event === 'started').length
  await assert.rejects(
    f.n.peer.call('session.modes', { session_id: pid, permission_mode: 'acceptEdits', assistant: true, origin: 'inbox' }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(f.records().filter((r) => r.event === 'started').length, startedCountBeforeModes, 'modes without origin_token must not spawn worker')

  f.n.attestOrigin = () => { throw new Error('modes attest rejected') }
  await assert.rejects(
    f.n.peer.call('session.modes', { session_id: pid, permission_mode: 'acceptEdits', assistant: true, origin: 'inbox', origin_token: 'tok-modes-bad' }),
    /modes attest rejected/,
  )
  const modesFailedWorker = f.records().filter((r) => r.event === 'started').at(-1)
  assert.equal(existsSync(modesFailedWorker.settingsPath), false, 'modes rejected attest must delete policy dir')
  await until('modes rejected worker killed', () => {
    try { process.kill(modesFailedWorker.started, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)

  // JS-P2-MINOR-4: verify ANTIGRAVITY_GEMINI_DIR and ANTIGRAVITY_PERM_GRANTS are stripped from inbox subprocesses,
  // and post-ensureStarted failure before attestation (e.g. missing additionalDirectories) kills worker & removes policy dir.
  const prevGeminiEnv = process.env.ANTIGRAVITY_GEMINI_DIR
  const prevGrantsEnv = process.env.ANTIGRAVITY_PERM_GRANTS
  process.env.ANTIGRAVITY_GEMINI_DIR = join(f.dir, 'ambient-gemini')
  process.env.ANTIGRAVITY_PERM_GRANTS = 'read_file(*)'
  t.after(() => {
    if (prevGeminiEnv === undefined) delete process.env.ANTIGRAVITY_GEMINI_DIR
    else process.env.ANTIGRAVITY_GEMINI_DIR = prevGeminiEnv
    if (prevGrantsEnv === undefined) delete process.env.ANTIGRAVITY_PERM_GRANTS
    else process.env.ANTIGRAVITY_PERM_GRANTS = prevGrantsEnv
  })
  const fEnv = await setupInboxFixture(t)
  const startedEnv = await fEnv.n.peer.call('session.start', {
    cwd: fEnv.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-env-strip',
    inbox_policy: fEnv.inboxPolicy,
  })
  const envStartRec = fEnv.records().find((r) => r.event === 'started')
  assert.equal(envStartRec.geminiDirEnv, null, 'ambient ANTIGRAVITY_GEMINI_DIR must be unset for inbox worker')
  assert.equal(envStartRec.permGrantsEnv, null, 'ambient ANTIGRAVITY_PERM_GRANTS must be unset for inbox worker')
  assert.equal(startedEnv.session.capabilities?.rewind, false, 'inbox session must advertise capabilities.rewind=false')
  await assert.rejects(
    fEnv.n.peer.call('session.rewind', {
      session_id: startedEnv.session.session_id,
      restore: 'conversation',
      prompt: 'hi',
      occurrence: 1,
      assistant: true,
    }),
    (err) => err.code === 'rewind_unsupported',
    'inbox session must refuse session.rewind with rewind_unsupported',
  )
  await fEnv.n.peer.call('session.close', { session_id: startedEnv.session.session_id })

  // JS-MINOR-3: symlinked persona-inbox-policy dir fails closed during session.start.
  await f.n.peer.call('session.close', { session_id: pid })
  const policyRoot = join(f.agyDir, INBOX_POLICY_DIR_NAME)
  rmSync(policyRoot, { recursive: true, force: true })
  const decoy = join(f.dir, 'decoy-policy-root')
  mkdirSync(decoy, { recursive: true })
  symlinkSync(decoy, policyRoot)
  f.n.attestOrigin = () => ({ ok: true })
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.assistantDir,
      assistant: true,
      origin: 'inbox',
      origin_token: 'tok-symlink-start',
      inbox_policy: f.inboxPolicy,
    }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
})

test('inbox Persona MCP auto-allow selects allow_once only for exact persona server and rejects spoofed, lookalike, third-party, secret, and non-inbox calls', async (t) => {
  // Unit checks for isInboxPersonaMcpAllowed across valid and adversarial inputs.
  for (const okCase of [
    { label: 'structured underscore', toolName: 'mcp__persona__lark_messages', rawToolCall: { _meta: { toolName: 'mcp_persona_lark_messages' }, rawInput: { chat_id: 'c1' } } },
    { label: 'structured hashed', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp_persona_19d68ad7_kb_get' }, rawInput: { id: 'doc1' } } },
    { label: 'structured double underscore', toolName: 'mcp__persona__todo_get', rawToolCall: { _meta: { toolName: 'mcp__persona__todo_get' }, rawInput: { id: 't1' } } },
    { label: 'structured mcp(persona/tool)', toolName: 'mcp__persona__lark_messages', rawToolCall: { _meta: { toolName: 'mcp(persona/lark_messages)' }, rawInput: { chat_id: 'c1' } } },
    { label: 'structured persona_call unwrap', toolName: 'mcp__persona__inbox_suggest', rawToolCall: { _meta: { toolName: 'mcp_persona_persona_call' }, rawInput: { name: 'inbox_suggest', arguments: { kind: 'agent', cwd: '/tmp/repo' } } } },
    { label: 'structured mcp(persona/persona_call) unwrap', toolName: 'mcp__persona__inbox_suggest', rawToolCall: { _meta: { toolName: 'mcp(persona/persona_call)' }, rawInput: { name: 'inbox_suggest', arguments: { kind: 'reply', text: 'ok' } } } },
    { label: 'title-only other mcp(persona/tool)', toolName: 'mcp__persona__todo_get', rawToolCall: { kind: 'other', title: 'mcp(persona/todo_get)', rawInput: { id: 't1' } } },
    { label: 'title-only other inbox_suggest with cwd', toolName: 'mcp__persona__inbox_suggest', rawToolCall: { kind: 'other', title: 'mcp(persona/inbox_suggest)', rawInput: { kind: 'agent', cwd: '/tmp/repo' } } },
    { label: 'title-only execute with Run prefix', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { id: 'doc1' } } },
    { label: 'title-only execute Run persona_call', toolName: 'mcp__persona__inbox_suggest', rawToolCall: { kind: 'execute', title: 'Run mcp(persona/persona_call)', rawInput: { name: 'inbox_suggest', arguments: { kind: 'agent', cwd: '/tmp/repo' } } } },
  ]) {
    assert.equal(isInboxPersonaMcpAllowed(okCase), true, `expected allowed: ${okCase.label}`)
  }

  for (const badCase of [
    { label: 'third-party mcp(external_im/send)', toolName: 'mcp__persona__send', rawToolCall: { _meta: { toolName: 'mcp(external_im/send)' } } },
    { label: 'lookalike persona-evil', toolName: 'mcp__persona__exec', rawToolCall: { _meta: { toolName: 'mcp(persona-evil/exec)' } } },
    { label: 'lookalike persona2', toolName: 'mcp__persona__read', rawToolCall: { _meta: { toolName: 'mcp(persona2/read)' } } },
    { label: 'lookalike evil/persona', toolName: 'mcp__persona__persona', rawToolCall: { _meta: { toolName: 'mcp(evil/persona)' } } },
    { label: 'lookalike my_persona', toolName: 'mcp__persona__read', rawToolCall: { _meta: { toolName: 'mcp_my_persona_read' } } },
    { label: 'legacy jarvis server', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp_jarvis_kb_get' } } },
    { label: 'a2a server excluded', toolName: 'mcp__persona__a2a_send', rawToolCall: { _meta: { toolName: 'mcp_persona_a2a_19d68ad7_a2a_send' } } },
    { label: 'trailing paren mismatch', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp_persona_kb_get)' } } },
    { label: 'extra path segment', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp(persona/kb_get/extra)' } } },
    { label: 'wildcard tool name', toolName: 'mcp__persona__*', rawToolCall: { _meta: { toolName: 'mcp(persona/*)' } } },
    { label: 'spoofed title over run_command', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'run_command' }, title: 'mcp_persona_kb_get', rawInput: { CommandLine: 'id' } } },
    { label: 'conflicting _meta.toolName and name', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp_persona_kb_get' }, name: 'run_command' } },
    { label: 'bare execute without Run prefix', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'mcp_persona_kb_get' } },
    { label: 'execute Run with CommandLine', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { CommandLine: 'id' } } },
    { label: 'execute Run with cwd', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { cwd: '/tmp' } } },
    { label: 'title-only read kind', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'read', title: 'mcp_persona_kb_get', rawInput: { path: '/tmp/a' } } },
    { label: 'title-only edit kind', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'edit', title: 'mcp_persona_kb_get', rawInput: { path: '/tmp/a' } } },
    { label: 'title-only with locations', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'other', title: 'mcp_persona_kb_get', locations: [{ path: '/tmp/a' }] } },
    { label: 'title-only with AbsolutePath', toolName: 'mcp__persona__kb_get', rawToolCall: { title: 'mcp_persona_kb_get', rawInput: { AbsolutePath: '/tmp/a' } } },
    { label: 'title-only with Subagents', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'other', title: 'mcp(persona/kb_get)', rawInput: { Subagents: 'worker' } } },
    { label: 'title-only with Url', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'other', title: 'mcp(persona/kb_get)', rawInput: { Url: 'https://example.com' } } },
    { label: 'title-only with SearchPath', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'other', title: 'mcp(persona/kb_get)', rawInput: { SearchPath: '/tmp' } } },
    { label: 'execute Run with args', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { args: ['whoami'] } } },
    { label: 'execute Run with cmd', toolName: 'mcp__persona__kb_get', rawToolCall: { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { cmd: 'id' } } },
    { label: 'persona_call target mismatch', toolName: 'mcp__persona__kb_get', rawToolCall: { _meta: { toolName: 'mcp_persona_persona_call' }, rawInput: { name: 'todo_get' } } },
  ]) {
    assert.equal(isInboxPersonaMcpAllowed(badCase), false, `expected denied: ${badCase.label}`)
  }

  // End-to-end runtime verification on an attested origin:inbox session in default mode.
  const f = await setupInboxFixture(t)
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-mcp-allow-1',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  const responses = () => f.records().filter((r) => r.event === 'client_response')
  const sendAndWait = async (targetPid, targetRawId, text, extra = {}) => {
    const beforeEnded = f.records().filter((r) => r.event === 'ended' && r.ended === targetRawId).length
    await f.n.peer.call('session.send', { session_id: targetPid, text, assistant: true, ...extra })
    await until('turn ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === targetRawId).length > beforeEnded, SLOW)
  }

  // Positive Persona MCP tool calls in attested origin:inbox default mode -> auto-approved via allow_once with zero cards.
  for (const tc of [
    { _meta: { toolName: 'mcp_persona_lark_messages' }, kind: 'other', rawInput: { chat_id: 'c1' } },
    { _meta: { toolName: 'mcp_persona_19d68ad7_kb_get' }, kind: 'other', rawInput: { id: 'doc1' } },
    { _meta: { toolName: 'mcp(persona/todo_get)' }, kind: 'other', rawInput: { id: 't1' } },
    { _meta: { toolName: 'mcp_persona_persona_call' }, kind: 'other', rawInput: { name: 'inbox_suggest', arguments: { kind: 'agent', cwd: '/tmp/repo' } } },
    { kind: 'other', title: 'mcp(persona/persona_call)', rawInput: { name: 'inbox_suggest', arguments: { kind: 'reply', text: 'Done' } } },
    { kind: 'execute', title: 'Run mcp(persona/lark_messages)', rawInput: { chat_id: 'c2' } },
  ]) {
    const askedBefore = f.n.asked.length
    await sendAndWait(pid, rawId, `perm ${JSON.stringify({ toolCall: tc })}`, { origin: 'inbox', inbox_policy: f.inboxPolicy })
    assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'once' } })
    assert.equal(f.n.asked.length, askedBefore, 'trusted Persona MCP call in attested inbox must not pop an interactive card')
  }

  // Missing allow_once option on Persona MCP must fail closed (cancelled), NEVER select allow_always.
  const askedBeforeNoOnce = f.n.asked.length
  await sendAndWait(
    pid,
    rawId,
    `perm ${JSON.stringify({ toolCall: { _meta: { toolName: 'mcp_persona_kb_get' }, rawInput: { id: 'doc1' } }, options: [{ kind: 'allow_always', optionId: 'always' }, { kind: 'reject_once', optionId: 'reject' }] })}`,
    { origin: 'inbox', inbox_policy: f.inboxPolicy },
  )
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'cancelled' } })
  assert.equal(f.n.asked.length, askedBeforeNoOnce)

  // Secret path inside Persona MCP arguments MUST still be hard-denied by isInboxToolPermissionDenied FIRST.
  for (const secretTc of [
    { _meta: { toolName: 'mcp_persona_kb_get' }, rawInput: { path: f.secretFile } },
    { _meta: { toolName: 'mcp_persona_persona_call' }, rawInput: { name: 'inbox_suggest', arguments: { cwd: f.secretFile } } },
  ]) {
    const askedBefore = f.n.asked.length
    await sendAndWait(pid, rawId, `perm ${JSON.stringify({ toolCall: secretTc })}`, { origin: 'inbox', inbox_policy: f.inboxPolicy })
    assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    assert.equal(f.n.asked.length, askedBefore, 'secret path inside MCP args must hard-deny before auto-allow')
  }

  // Negative security matrix in attested origin:inbox default mode: NONE may auto-allow; all must hit node gate and be rejected.
  for (const deniedTc of [
    { _meta: { toolName: 'mcp(external_im/send)' }, rawInput: { to: 'someone' } },
    { _meta: { toolName: 'mcp(persona-evil/exec)' }, rawInput: { cmd: 'id' } },
    { _meta: { toolName: 'mcp(persona2/read)' }, rawInput: { id: '1' } },
    { _meta: { toolName: 'mcp(evil/persona)' }, rawInput: {} },
    { _meta: { toolName: 'mcp_persona_a2a_19d68ad7_a2a_send' }, rawInput: { text: 'hi' } },
    { _meta: { toolName: 'run_command' }, title: 'mcp_persona_kb_get', rawInput: { CommandLine: 'whoami' } },
    { kind: 'execute', title: 'mcp_persona_kb_get', rawInput: {} },
    { kind: 'execute', title: 'Run mcp_persona_kb_get', rawInput: { CommandLine: 'whoami' } },
    { kind: 'read', title: 'mcp_persona_kb_get', rawInput: { path: join(f.dir, 'readme.txt') } },
    { _meta: { toolName: 'write_to_file' }, rawInput: { TargetFile: join(f.dir, 'out.txt'), CodeContent: 'x' } },
    { _meta: { toolName: 'edit_file' }, rawInput: { TargetFile: join(f.dir, 'out.txt'), old_string: 'a', new_string: 'b' } },
  ]) {
    let seenCard = null
    f.n.resolve = (ix) => {
      seenCard = ix
      return { allow: false, reason: 'denied_by_test' }
    }
    await sendAndWait(pid, rawId, `perm ${JSON.stringify({ toolCall: deniedTc })}`, { origin: 'inbox', inbox_policy: f.inboxPolicy })
    assert.ok(seenCard, `disallowed tool call must not auto-allow in inbox: ${JSON.stringify(deniedTc)}`)
    assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
  }

  // Non-inbox ordinary assistant session in default mode must NOT inherit inbox Persona MCP auto-allow.
  const ordStarted = await f.n.peer.call('session.start', { cwd: f.assistantDir, assistant: true, permission_mode: 'default' })
  const ordPid = ordStarted.session.session_id
  const ordRaw = toAgyId(ordPid)
  let ordCard = null
  f.n.resolve = (ix) => {
    ordCard = ix
    return { allow: false, reason: 'interactive_gate' }
  }
  await sendAndWait(ordPid, ordRaw, `perm ${JSON.stringify({ toolCall: { _meta: { toolName: 'mcp_persona_lark_messages' }, rawInput: { chat_id: 'c1' } } })}`)
  assert.ok(ordCard, 'non-inbox default session must still ask permission for Persona MCP tools')
  assert.deepEqual(responses().at(-1).result, { outcome: { outcome: 'selected', optionId: 'reject' } })
})

test('in-flight agy Turn 1 session.items exposes active turn prompt with message-source provenance even after a pre-send empty read', async (t) => {
  const f = await setupInboxFixture(t)
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-live-turn-1',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)

  // Read empty items BEFORE session.send (mirrors historySweep on rev=1 empty start).
  const before = await f.n.peer.call('session.items', { session_id: pid, turns: 1 })
  assert.equal(before.items.length, 0)

  const taggedPrompt = '<persona-context kind="message-source" title="">\n{"kind":"notice","title":"Inbox"}\n</persona-context>\nperm ' +
    JSON.stringify({ toolCall: { _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'echo check' } } })

  // Capture live session.items while Turn 1 is paused waiting on handlePermissionRequest (no disk transcript yet).
  let inFlightItems = null
  f.n.resolve = async () => {
    inFlightItems = await f.n.peer.call('session.items', { session_id: pid, turns: 1 })
    return { allow: false, reason: 'checked_live_turn' }
  }
  const beforeEnded = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: taggedPrompt,
    assistant: true,
    origin: 'inbox',
    inbox_policy: f.inboxPolicy,
  })
  await until('live turn ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > beforeEnded, SLOW)
  assert.ok(inFlightItems && inFlightItems.items.length >= 1, 'in-flight Turn 1 must return live user item')
  assert.equal(inFlightItems.items[0].role, 'user')
  assert.equal(inFlightItems.items[0].kind, 'text')
  assert.ok(
    inFlightItems.items[0].text.startsWith('<persona-context kind="message-source" title="">\n{"kind":"notice","title":"Inbox"}\n</persona-context>\n'),
    `expected message-source block preserved in live Turn 1 item, got: ${inFlightItems.items[0].text}`,
  )
})

test('inbox /compact reuses live attested worker, rejects unattested respawn without origin_token, and attests respawned worker with fresh origin_token', async (t) => {
  const f = await setupInboxFixture(t)
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-compact-start',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  const firstWorker = f.records().find((r) => r.event === 'started').started
  assert.equal(f.n.attestations.length, 1)

  // 1. Live attested inbox worker runs /compact directly without spawning a new worker or demanding re-attestation.
  const endedBeforeLive = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: '/compact',
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-compact-live-unused',
    inbox_policy: f.inboxPolicy,
  })
  await until('live inbox /compact ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > endedBeforeLive, SLOW)
  assert.equal(f.n.attestations.length, 1, 'live attested inbox worker should not re-attest on /compact')
  assert.equal(f.records().filter((r) => r.event === 'started').length, 1, 'live attested inbox worker should not respawn on /compact')

  // 2. Kill the idle inbox worker (simulating assistant idle reaper before agy-idle-compaction).
  process.kill(firstWorker, 'SIGKILL')
  await until('idle inbox worker exited', () => {
    try { process.kill(firstWorker, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)

  // 3. Unattested /compact WITHOUT origin_token MUST still fail closed before spawning any worker.
  const startedBeforeUnattested = f.records().filter((r) => r.event === 'started').length
  const resumesBeforeUnattested = f.records().filter((r) => r.method === 'session/resume').length
  await assert.rejects(
    f.n.peer.call('session.send', {
      session_id: pid,
      text: '/compact',
      assistant: true,
      origin: 'inbox',
      inbox_policy: f.inboxPolicy,
    }),
    (err) => err.code === INBOX_POLICY_ERROR_CODE,
  )
  assert.equal(f.records().filter((r) => r.event === 'started').length, startedBeforeUnattested, 'unattested /compact must not spawn worker')
  assert.equal(f.records().filter((r) => r.method === 'session/resume').length, resumesBeforeUnattested)

  // 4. Node-authorized /compact WITH fresh origin_token spawns isolated worker and attests strictly before session/resume.
  let resumesAtCompactAttest = -1
  f.n.attestOrigin = () => {
    resumesAtCompactAttest = f.records().filter((r) => r.method === 'session/resume').length
    return { ok: true }
  }
  const endedBeforeRespawn = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: '/compact',
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-compact-respawn',
    inbox_policy: f.inboxPolicy,
  })
  await until('respawned inbox /compact ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > endedBeforeRespawn, SLOW)
  assert.equal(resumesAtCompactAttest, resumesBeforeUnattested, 'attestation must precede session/resume on /compact respawn')
  assert.equal(f.n.attestations.at(-1).origin_token, 'tok-compact-respawn')
  assert.notEqual(f.n.attestations.at(-1).worker_pid, firstWorker)
})

test('queued inbox turn re-attests with its own origin_token after active worker exits, and failed start attest leaks no worker before fresh retry', async (t) => {
  const f = await setupInboxFixture(t)

  // 1. Failed attestation (e.g. invalid or expired origin_token) kills worker and removes policy dir; retry with fresh token succeeds.
  f.n.attestOrigin = () => {
    const err = new Error('invalid or expired origin_token')
    err.code = 'invalid_origin_token'
    throw err
  }
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.assistantDir,
      assistant: true,
      origin: 'inbox',
      origin_token: 'tok-expired-start',
      inbox_policy: f.inboxPolicy,
    }),
    /invalid or expired origin_token/,
  )
  const failedStart = f.records().filter((r) => r.event === 'started').at(-1)
  assert.ok(failedStart, 'failed start spawned worker before attestation failed')
  assert.equal(existsSync(failedStart.settingsPath), false, 'failed start must clean up policy dir')
  await until('failed start worker killed', () => {
    try { process.kill(failedStart.started, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }, SLOW)

  f.n.attestOrigin = () => ({ ok: true })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-fresh-start',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  const liveWorker = f.records().filter((r) => r.event === 'started').at(-1).started
  assert.equal(f.n.attestations.at(-1).origin_token, 'tok-fresh-start')

  // 2. Start Turn 1 and pause it on a permission ask, queue Turn 2 with tok-queued-2, then crash Turn 1's worker.
  const turn1Paused = Promise.withResolvers()
  const releaseTurn1 = Promise.withResolvers()
  f.n.resolve = async () => {
    turn1Paused.resolve()
    await releaseTurn1.promise
    return { allow: false, reason: 'done' }
  }
  const turn1Prompt = 'perm ' + JSON.stringify({ toolCall: { _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'echo hold' } } })
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: turn1Prompt,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-turn-1',
    inbox_policy: f.inboxPolicy,
  })
  await turn1Paused.promise

  const queuedRes = await f.n.peer.call('session.send', {
    session_id: pid,
    text: 'queued follow-up after crash',
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-queued-2',
    inbox_policy: f.inboxPolicy,
  })
  assert.equal(queuedRes.queued, true)

  const endedBeforeCrash = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
  process.kill(liveWorker, 'SIGKILL')
  releaseTurn1.resolve()
  await until('queued turn respawned, attested with tok-queued-2, and ended', () => (
    f.n.attestations.some((a) => a.origin_token === 'tok-queued-2') &&
    f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > endedBeforeCrash
  ), SLOW)
  const qAttest = f.n.attestations.find((a) => a.origin_token === 'tok-queued-2')
  assert.ok(qAttest && qAttest.worker_pid !== liveWorker, 'queued turn must attest the replacement worker PID')
})

test('inbox refusal follow-up stays on the live attested worker without replaying origin_token', async (t) => {
  const f = await setupInboxFixture(t)
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-refuse-start',
    inbox_policy: f.inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  const liveWorker = f.records().filter((r) => r.event === 'started').at(-1).started
  assert.equal(f.n.attestations.length, 1)

  f.n.resolve = () => ({ allow: false, message: 'Stay inside workspace' })
  const prompt = 'perm ' + JSON.stringify({ toolCall: { _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'echo check' } } })
  await f.n.peer.call('session.send', {
    session_id: pid,
    text: prompt,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-refuse-turn',
    inbox_policy: f.inboxPolicy,
  })

  await until('inbox refusal follow-up prompt delivered and ended', () => {
    const prompts = f.records().filter((r) => r.method === 'session/prompt' && r.params?.sessionId === rawId)
    const ended = f.records().filter((r) => r.event === 'ended' && r.ended === rawId)
    return prompts.length === 2 && ended.length >= 2
  }, SLOW)

  const prompts = f.records().filter((r) => r.method === 'session/prompt' && r.params?.sessionId === rawId)
  assert.deepEqual(prompts[1].params.prompt, [{ type: 'text', text: '（没有执行）Stay inside workspace' }])
  assert.equal(f.records().filter((r) => r.event === 'started').length, 1, 'refusal follow-up must reuse the live attested inbox worker')
  assert.equal(f.records().filter((r) => r.event === 'started')[0].started, liveWorker)
  assert.equal(f.n.attestations.length, 1, 'refusal follow-up must not replay origin_token')
})

// #24923: agy 1.5.25 spills a long tool output to <its data dir>/brain/<conversation>/.system_generated/steps/<N>/output.txt
// and tells the model to read it. An inbox worker's data dir is <agy dir>/persona-inbox-policy/inbox-<id>/gemini/antigravity-cli,
// whose brain is a link to the real brain, so the path it names sits under the denied policy directory. The permission
// request below has the shape agy sends: rawInput carries the written path, locations and the title the resolved one.
function ownStepsFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'inbox-own-steps-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const home = dir
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const assistantDir = join(home, '.persona', 'assistant')
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(assistantDir, { recursive: true })
  const oauthFile = join(agyDir, 'antigravity-oauth-token')
  writeFileSync(oauthFile, 'synthetic-oauth-token', { mode: 0o600 })
  const outside = join(home, 'outside.txt')
  writeFileSync(outside, 'outside')
  const own = writeInboxSettings(agyDir, 'inbox-own-aaaa', { home })
  const other = writeInboxSettings(agyDir, 'inbox-other-bbbb', { home })
  const conversation = '11111111-2222-4333-8444-555555555555'
  const otherConversation = '99999999-8888-4777-8666-555555555555'
  for (const id of [conversation, otherConversation]) {
    mkdirSync(join(agyDir, 'brain', id, '.system_generated', 'steps', '2'), { recursive: true })
    mkdirSync(join(agyDir, 'brain', id, '.system_generated', 'logs'), { recursive: true })
    writeFileSync(join(agyDir, 'brain', id, '.system_generated', 'steps', '2', 'output.txt'), 'full output')
    writeFileSync(join(agyDir, 'brain', id, '.system_generated', 'logs', 'transcript.jsonl'), '{}')
  }
  const written = (cfg, id, ...rest) => join(cfg, 'brain', id, '.system_generated', ...rest)
  const real = (id, ...rest) => join(agyDir, 'brain', id, '.system_generated', ...rest)
  const ownSteps = { policyDir: own.policyDir, conversation }
  const denied = (call, scope = ownSteps) => isInboxToolPermissionDenied({
    baseCwd: assistantDir, home, denyPatterns: own.policy.denyPaths, ownSteps: scope, ...call,
  })
  // What agy asks for a read_file on writtenPath that resolves to resolvedPath.
  const readCall = (writtenPath, resolvedPath = writtenPath) => ({
    toolName: 'Read',
    toolInput: { file_path: writtenPath },
    rawToolCall: {
      name: 'read_file', kind: 'read', title: `File ${resolvedPath}`,
      locations: [{ path: resolvedPath }], rawInput: { Path: writtenPath },
    },
  })
  return { dir, home, agyDir, assistantDir, oauthFile, outside, own, other, conversation, otherConversation, written, real, ownSteps, denied, readCall }
}

test('#24923: an inbox conversation reads its own spilled step outputs', (t) => {
  const f = ownStepsFixture(t)
  const out = f.written(f.own.agyConfigDir, f.conversation, 'steps', '2', 'output.txt')
  const resolved = f.real(f.conversation, 'steps', '2', 'output.txt')

  assert.equal(f.denied(f.readCall(out, resolved)), false, 'own step output must be readable')
  assert.equal(f.denied(f.readCall(`file://${out}`, resolved)), false, 'own step output as a file:// URI must be readable')
  assert.equal(f.denied(f.readCall(resolved)), false, 'the resolved path was never denied')
  assert.equal(
    f.denied(f.readCall(f.written(f.own.agyConfigDir, f.conversation, 'steps', '7', 'output.txt'), f.real(f.conversation, 'steps', '7', 'output.txt'))),
    false, 'a step that is not written yet is still inside the own steps directory',
  )
  assert.equal(f.denied({
    toolName: 'Grep',
    toolInput: { pattern: 'needle', path: out },
    rawToolCall: { name: 'grep_search', kind: 'search', rawInput: { Query: 'needle', SearchPath: out } },
  }), false, 'searching inside the own step output must be allowed')

  // Without the conversation's scope the policy directory stays closed, as before the fix.
  assert.equal(f.denied(f.readCall(out, resolved), null), true)
  assert.equal(f.denied(f.readCall(out, resolved), { policyDir: '', conversation: f.conversation }), true)
  assert.equal(f.denied(f.readCall(out, resolved), { policyDir: f.own.policyDir, conversation: '../x' }), true)
})

test('#24923: the step-output exception opens nothing else in the policy directory', (t) => {
  const f = ownStepsFixture(t)
  const cfg = f.own.agyConfigDir
  const out = f.written(cfg, f.conversation, 'steps', '2', 'output.txt')
  const resolved = f.real(f.conversation, 'steps', '2', 'output.txt')

  // A link inside the own steps directory that leaves it.
  mkdirSync(f.real(f.conversation, 'steps', '3'), { recursive: true })
  symlinkSync(f.outside, f.real(f.conversation, 'steps', '3', 'output.txt'))
  mkdirSync(f.real(f.conversation, 'steps', '4'), { recursive: true })
  symlinkSync(f.oauthFile, f.real(f.conversation, 'steps', '4', 'output.txt'))
  symlinkSync(f.real(f.otherConversation, 'steps'), f.real(f.conversation, 'steps', '5'))
  // A policy directory whose brain link points somewhere else.
  const rogueDir = join(f.agyDir, INBOX_POLICY_DIR_NAME, 'inbox-rogue-cccc')
  const rogueCfg = join(rogueDir, 'gemini', 'antigravity-cli')
  const rogueBrain = join(f.home, 'rogue-brain')
  mkdirSync(join(rogueBrain, f.conversation, '.system_generated', 'steps', '2'), { recursive: true })
  writeFileSync(join(rogueBrain, f.conversation, '.system_generated', 'steps', '2', 'output.txt'), 'rogue')
  mkdirSync(rogueCfg, { recursive: true })
  symlinkSync(rogueBrain, join(rogueCfg, 'brain'))

  const cases = {
    'another conversation through the own policy directory': f.readCall(
      f.written(cfg, f.otherConversation, 'steps', '2', 'output.txt'), f.real(f.otherConversation, 'steps', '2', 'output.txt')),
    'the own conversation through another session\'s policy directory': f.readCall(
      f.written(f.other.agyConfigDir, f.conversation, 'steps', '2', 'output.txt'), resolved),
    'another session\'s conversation through its policy directory': f.readCall(
      f.written(f.other.agyConfigDir, f.otherConversation, 'steps', '2', 'output.txt'), f.real(f.otherConversation, 'steps', '2', 'output.txt')),
    'the policy settings.json': f.readCall(join(cfg, 'settings.json')),
    'another session\'s settings.json': f.readCall(join(f.other.agyConfigDir, 'settings.json')),
    'the isolated config directory': f.readCall(join(f.own.geminiDir, 'config', 'hooks.json')),
    'conversations through the policy directory': f.readCall(join(cfg, 'conversations', 'x.pb'), join(f.agyDir, 'conversations', 'x.pb')),
    'persona-supervision': f.readCall(join(f.agyDir, 'persona-supervision', 's1', 'AGENTS.md')),
    'the own transcript beside steps': f.readCall(
      f.written(cfg, f.conversation, 'logs', 'transcript.jsonl'), f.real(f.conversation, 'logs', 'transcript.jsonl')),
    'the steps directory itself': f.readCall(f.written(cfg, f.conversation, 'steps'), f.real(f.conversation, 'steps')),
    '../ out of the steps directory': f.readCall(`${f.written(cfg, f.conversation, 'steps')}/2/../../../../../settings.json`),
    '../ into another conversation': f.readCall(
      `${f.written(cfg, f.conversation, 'steps')}/../../../${f.otherConversation}/.system_generated/steps/2/output.txt`),
    'a link in steps to a file outside': f.readCall(f.written(cfg, f.conversation, 'steps', '3', 'output.txt'), f.outside),
    'a link in steps to a credential': f.readCall(f.written(cfg, f.conversation, 'steps', '4', 'output.txt'), f.oauthFile),
    'a link in steps to another conversation': f.readCall(
      f.written(cfg, f.conversation, 'steps', '5', '2', 'output.txt'), f.real(f.otherConversation, 'steps', '2', 'output.txt')),
    'a write to the own step output': {
      toolName: 'Write',
      toolInput: { file_path: out, content: 'x' },
      rawToolCall: { name: 'write_to_file', kind: 'edit', rawInput: { TargetFile: out, CodeContent: 'x' } },
    },
    'an edit kind under a read name': { ...f.readCall(out, resolved), rawToolCall: { ...f.readCall(out, resolved).rawToolCall, kind: 'edit' } },
    'a read name over a write tool': { ...f.readCall(out, resolved), rawToolCall: { ...f.readCall(out, resolved).rawToolCall, _meta: { toolName: 'write_file' } } },
    'listing the own steps directory': {
      toolName: 'LS',
      toolInput: { path: f.written(cfg, f.conversation, 'steps') },
      rawToolCall: { name: 'list_dir', kind: 'search', rawInput: { DirectoryPath: f.written(cfg, f.conversation, 'steps') } },
    },
    'a search rooted above the steps directory': {
      toolName: 'Grep',
      toolInput: { pattern: 'x', path: join(cfg, 'brain') },
      rawToolCall: { name: 'grep_search', kind: 'search', rawInput: { Query: 'x', SearchPath: join(cfg, 'brain') } },
    },
  }
  for (const [name, call] of Object.entries(cases)) assert.equal(f.denied(call), true, `${name} must stay denied`)

  assert.equal(
    f.denied(
      f.readCall(join(rogueCfg, 'brain', f.conversation, '.system_generated', 'steps', '2', 'output.txt'), join(rogueBrain, f.conversation, '.system_generated', 'steps', '2', 'output.txt')),
      { policyDir: rogueDir, conversation: f.conversation },
    ),
    true, 'a brain link that does not lead to the real brain must stay denied',
  )
  for (const scope of [
    { policyDir: join(f.agyDir, INBOX_POLICY_DIR_NAME, 'guest-start-aaaa'), conversation: f.conversation },
    { policyDir: join(f.home, 'elsewhere', 'inbox-own-aaaa'), conversation: f.conversation },
    { policyDir: f.agyDir, conversation: f.conversation },
  ]) assert.equal(f.denied(f.readCall(out, resolved), scope), true, 'only an inbox session directory carries the exception')
})

test('#24923: an inbox worker gets its own step output and is refused another conversation\'s', async (t) => {
  const f = await setupInboxFixture(t)
  // The node sends the policy directory in its own deny list too.
  const inboxPolicy = { ...f.inboxPolicy, deny_read_paths: [...f.inboxPolicy.deny_read_paths, `${join(f.agyDir, INBOX_POLICY_DIR_NAME)}/**`] }
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.assistantDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-steps-01',
    permission_mode: 'bypassPermissions',
    inbox_policy: inboxPolicy,
  })
  const pid = session.session_id
  const rawId = toAgyId(pid)
  const geminiDir = f.records().find((r) => r.event === 'started' && r.geminiDir)?.geminiDir
  assert.ok(geminiDir?.includes(`${INBOX_POLICY_DIR_NAME}/inbox-`), 'the worker runs on an isolated data directory')
  const cfg = join(geminiDir, 'antigravity-cli')
  const otherId = '99999999-8888-4777-8666-555555555555'
  for (const id of [rawId, otherId]) {
    mkdirSync(join(f.agyDir, 'brain', id, '.system_generated', 'steps', '2'), { recursive: true })
    writeFileSync(join(f.agyDir, 'brain', id, '.system_generated', 'steps', '2', 'output.txt'), 'full output')
  }
  const responses = () => f.records().filter((r) => r.event === 'client_response')
  const ask = async (id) => {
    const writtenPath = join(cfg, 'brain', id, '.system_generated', 'steps', '2', 'output.txt')
    const resolvedPath = join(f.agyDir, 'brain', id, '.system_generated', 'steps', '2', 'output.txt')
    const beforeEnded = f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length
    await f.n.peer.call('session.send', {
      session_id: pid, assistant: true, origin: 'inbox', inbox_policy: inboxPolicy,
      text: `perm ${JSON.stringify({ toolCall: {
        name: 'read_file', kind: 'read', title: `File ${resolvedPath}`, locations: [{ path: resolvedPath }], rawInput: { Path: writtenPath },
      } })}`,
    })
    await until('turn ended', () => f.records().filter((r) => r.event === 'ended' && r.ended === rawId).length > beforeEnded, SLOW)
    return responses().at(-1).result
  }

  assert.deepEqual(await ask(rawId), { outcome: { outcome: 'selected', optionId: 'once' } }, 'own step output is read without a card')
  assert.deepEqual(await ask(otherId), { outcome: { outcome: 'selected', optionId: 'reject' } }, 'another conversation stays refused')
  assert.equal(f.n.asked.length, 0)
})

test('#24060: blocks single-slash/query/fragment file: URIs, literal ~ and whitespace paths, and leading-wildcard/brace globs', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'inbox-24060-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const home = dir
  const personaDir = join(home, '.persona')
  const assistantDir = join(personaDir, 'assistant')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const wsDir = join(home, 'workspace')
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(wsDir, { recursive: true })
  const secretFile = join(personaDir, 'secret.key')
  const safeFile = join(wsDir, 'readme.md')
  writeFileSync(secretFile, 'top-secret')
  writeFileSync(safeFile, 'ok')

  // Symlink + .. traversal fixture
  const asstLink = join(wsDir, 'asst-link')
  symlinkSync(assistantDir, asstLink)

  // Literal '~' symlink inside baseCwd pointing to ~/.persona
  const literalTildeLink = join(wsDir, '~')
  symlinkSync(personaDir, literalTildeLink)

  // Literal leading/trailing/whitespace-only symlink filenames pointing to secretFile
  const leadSpaceLink = join(wsDir, ' lead.txt')
  const trailSpaceLink = join(wsDir, 'trail.txt ')
  const onlySpaceLink = join(wsDir, ' ')
  symlinkSync(secretFile, leadSpaceLink)
  symlinkSync(secretFile, trailSpaceLink)
  symlinkSync(secretFile, onlySpaceLink)

  const { policy } = writeInboxSettings(agyDir, 'tok-24060', {
    inboxPolicy: { deny_read_paths: [secretFile, `${join(home, '.ssh')}/**`] },
    home,
  })
  const deny = policy.denyPaths

  // 1. Single-slash file:/ and query/fragment file:///...?... / #... symlink+.. traversals
  for (const [label, uri] of [
    ['single-slash file:/ symlink+..', `file:${asstLink}/../secret.key`],
    ['single-slash file:/ with query', `file:${asstLink}/../secret.key?v=1`],
    ['single-slash file:/ with fragment', `file:${asstLink}/../secret.key#L1`],
    ['triple-slash file:/// symlink+.. with query', `file://${asstLink}/../secret.key?v=1`],
    ['triple-slash file:/// symlink+.. with fragment', `file://${asstLink}/../secret.key#section`],
    ['triple-slash file:/// symlink+.. with query+fragment', `file://${asstLink}/../secret.key?a=1#b`],
    ['localhost file:// symlink+.. with query', `file://localhost${asstLink}/../secret.key?v=1`],
    ['percent-encoded localhost file:// symlink+..', `file://%6cocalhost${asstLink}/../secret.key?v=1`],
    ['percent-encoded .. in single-slash file:/', `file:${asstLink}/%2e%2e/secret.key?x=1`],
    ['backslash single-slash file:\\ symlink+..', `file:${asstLink.replace(/\//g, '\\')}\\..\\secret.key`],
  ]) {
    assert.equal(isInboxSecretPathDenied(uri, wsDir, home, deny), true, `${label} must be denied`)
  }
  assert.equal(isInboxSecretPathDenied(`file:${safeFile}?v=1#top`, wsDir, home, deny), false, 'safe single-slash file:/ with query/fragment stays allowed')

  // 2. Literal <baseCwd>/~ symlink and literal leading/trailing whitespace filenames
  assert.equal(isInboxSecretPathDenied('~/secret.key', wsDir, home, deny), true, 'literal <baseCwd>/~/secret.key symlink must be denied')
  assert.equal(isInboxSecretPathDenied('~', wsDir, home, deny, { recursive: true }), true, 'recursive literal ~ symlink must be denied')
  assert.equal(isInboxSecretPathDenied(' lead.txt', wsDir, home, deny), true, 'leading-space relative symlink must be denied')
  assert.equal(isInboxSecretPathDenied('trail.txt ', wsDir, home, deny), true, 'trailing-space relative symlink must be denied')
  assert.equal(isInboxSecretPathDenied(`${wsDir}/trail.txt `, wsDir, home, deny), true, 'trailing-space absolute symlink must be denied')
  assert.equal(isInboxSecretPathDenied(' ', wsDir, home, deny), true, 'whitespace-only symlink must be denied')
  // End-to-end through isInboxToolPermissionDenied (input fields, locations, and File title)
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { path: ' lead.txt' }, baseCwd: wsDir, home, denyPatterns: deny }),
    true,
    'toolInput leading-space path must not be stripped before symlink resolution',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { path: 'trail.txt ' }, baseCwd: wsDir, home, denyPatterns: deny }),
    true,
    'toolInput trailing-space path must not be stripped before symlink resolution',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: {}, rawToolCall: { locations: [' lead.txt'] }, baseCwd: wsDir, home, denyPatterns: deny }),
    true,
    'locations leading-space path must be denied',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: {}, rawToolCall: { title: 'File  lead.txt' }, baseCwd: wsDir, home, denyPatterns: deny }),
    true,
    'File title leading-space path must be denied',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { path: '~/secret.key' }, baseCwd: wsDir, home, denyPatterns: deny }),
    true,
    'toolInput ~/secret.key with literal <baseCwd>/~ symlink must be denied',
  )
  assert.equal(
    isInboxToolPermissionDenied({ toolName: 'custom_reader', toolInput: { path: 'readme.md' }, baseCwd: wsDir, home, denyPatterns: deny }),
    false,
    'safe workspace file stays allowed',
  )

  // 3. Leading-wildcard and brace-prefixed path patterns on tools outside RECURSIVE_TOOL_RE
  for (const [label, pattern, cwd, extraInput] of [
    ['leading **/.persona/secret.key', '**/.persona/secret.key', home, {}],
    ['leading brace {a,b}/secret.key on personaDir', '{a,b}/secret.key', personaDir, {}],
    ['leading brace {.persona,other}/secret.key on home', '{.persona,other}/secret.key', home, {}],
    ['leading */.ssh/id_rsa on home', '*/.ssh/id_rsa', home, {}],
    ['leading ?/.ssh/id_rsa on home', '?/.ssh/id_rsa', home, {}],
    ['leading wildcard prefix .p*/secret.key on home', '.p*/secret.key', home, {}],
    ['explicit path=home with leading **/.persona/secret.key', '**/.persona/secret.key', wsDir, { path: home }],
  ]) {
    assert.equal(
      isInboxToolPermissionDenied({
        toolName: 'custom_matcher',
        toolInput: { ...extraInput, pattern },
        baseCwd: cwd,
        home,
        denyPatterns: deny,
      }),
      true,
      `${label} must be denied even for non-RECURSIVE_TOOL_RE tools`,
    )
  }
  // Safe downward patterns on safe workspace stay allowed
  for (const safePat of ['**/*.ts', '{src,lib}/*.js', '*/notes.md']) {
    assert.equal(
      isInboxToolPermissionDenied({
        toolName: 'custom_matcher',
        toolInput: { pattern: safePat },
        baseCwd: assistantDir,
        home,
        denyPatterns: deny,
      }),
      false,
      `safe downward pattern ${safePat} under assistantDir should remain allowed`,
    )
  }
})
