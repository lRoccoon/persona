import {
  chmodSync,
  existsSync,
  lstatSync,
  mkdtempSync,
  readdirSync,
  realpathSync,
  rmSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs'
import { homedir, tmpdir } from 'node:os'
import { basename, dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { createRuntime, interactionId, RpcError, defaultSocketPath } from '../../../runtime-sdk/index.js'
import { extractShellGates, matchShellGate } from '../../../runtime-sdk/lib/shell-gates.js'
import { isMemoryNote, memoryPrompt } from '../../../runtime-sdk/lib/assistant-memory.js'
import { assertValidSessionId, ensureSafeDir, createSessionStore } from './store.js'
import { createProjector } from './projection.js'
import { createLlmProxy } from './llm-proxy.js'
import {
  loadProviderConfig,
  normalizeProviderConfig,
  buildLauncherModels,
  extractProviderEnvNames,
  projectProviderForChild,
  writeRuntimeAgentDir,
  resolveModelSpec,
} from './models.js'
import {
  buildPiSpawnSpec as defaultBuildPiSpawnSpec,
  probeBwrap as defaultProbeBwrap,
  resolveDefaultNodeBin,
  resolveDefaultPiCli,
  resolveDefaultBwrapBin,
  isSensitiveEnvName,
} from './sandbox.js'
import { createPiRpcClient } from './client.js'
import { createWorkerPool } from './pool.js'
import { createBridgeIpcServer } from './ipc-server.js'
import { fileURLToPath } from 'node:url'

const DEFAULT_BRIDGE_PATH = fileURLToPath(new URL('./ext-bridge.js', import.meta.url))

export const COMPANION_RUNTIME = 'pi-companion'
export const COMPANION_NAME = 'Pi Companion'
export const COMPANION_AGENT = 'pi'
export const COMPANION_LAUNCHER = 'pi-companion'
export const PERMISSION_MODES = ['default', 'plan', 'bypassPermissions']

// Internal control-channel variables intentionally carried into the child
// even in proxy mode; the scrub below removes every other credential-like name.
const INTERNAL_PASSTHROUGH_ENV = new Set(['PERSONA_PI_BRIDGE_TOKEN'])

// Common shell tool entry names across coding-agent runtimes.
const SHELL_TOOL_NAMES = new Set([
  'bash',
  'sh',
  'zsh',
  'fish',
  'dash',
  'ksh',
  'powershell',
  'pwsh',
  'cmd',
  'shell',
  'terminal',
  'exec',
  'exec_command',
  'execute_command',
  'run_command',
  'run_terminal_command',
])
const WRITE_TOOL_NAMES = new Set(['write', 'edit', 'multi_edit', 'multiedit', 'notebookedit', 'notebook_edit'])

export function defaultDataDir() {
  return process.env.PI_COMPANION_DATA_DIR
    || join(homedir(), '.persona', 'pi-companion')
}

function isShellToolName(name) {
  if (typeof name !== 'string' || !name) return false
  const n = name.trim().toLowerCase()
  if (SHELL_TOOL_NAMES.has(n)) return true
  if (n.endsWith('__bash')) return true
  // Tool namespacing such as "persona_bash" / "acme.bash".
  return /(^|[._-])bash$/.test(n) || n.includes('shell')
}

function isWriteToolName(name) {
  if (typeof name !== 'string' || !name) return false
  return WRITE_TOOL_NAMES.has(name.trim().toLowerCase().replace(/[-\s]/g, '_'))
}

function toolIsExplicitlyReadonly(tool) {
  if (!tool || typeof tool !== 'object') return false
  if (tool.read_only === true || tool.readonly === true || tool.readOnly === true) return true
  const hint = tool.annotations?.readOnlyHint
  return hint === true
}

// A readonly/locked session can never be upgraded to a writable mode through
// any entry point (start, send permission_mode override, modes).
export function validatePermissionTransition(row, nextMode) {
  if (!row || typeof nextMode !== 'string') return
  const locked = row.readonly === true || row.enforceReadonly === true
  if (locked && (nextMode === 'default' || nextMode === 'bypassPermissions')) {
    throw new RpcError('readonly session cannot be upgraded to writable mode', 'unsupported')
  }
}

// decide whether a model/effort switch failure is a *clean synchronous
// rejection* whose process state is still known. Fail-closed: only the explicit
// rejection codes below with a message that carries no timeout/disconnect
// signature qualify. A timeout (PiRpcClient.command rejects code 'timeout'
// after its deadline while the late command may still apply), abort, write
// failure, closed/exited process, or any unknown error means the old process's
// model is indeterminate and must be retired instead of rolled back in place.
const CLEAN_SWITCH_CODES = new Set([
  'command_failed',
  'mode_switch_failed',
  'unsupported',
  'bad_request',
])
const UNCERTAIN_SWITCH_RE = /timed?\s*out|timeout|aborted|closed|exited|epipe|broken pipe|not writable/i

export function isCleanSwitchRejection(err) {
  if (!err || typeof err !== 'object') return false
  if (!CLEAN_SWITCH_CODES.has(err.code)) return false
  if (UNCERTAIN_SWITCH_RE.test(String(err.message || ''))) return false
  return true
}

// Authoritative availability check for a catalog tool. Any explicit disabled /
// inactive / offline marker means the tool must be refused at call time.
export function isToolEnabled(tool) {
  if (!tool || typeof tool !== 'object') return false
  return tool.enabled !== false
    && tool.active !== false
    && tool.available !== false
    && tool.offline !== true
    && tool.status !== 'offline'
    && tool.state !== 'offline'
}

function normalizeOption(opt) {
  if (typeof opt === 'string') return { label: opt, description: '' }
  if (opt && typeof opt === 'object') {
    return {
      label: typeof opt.label === 'string' ? opt.label : (opt.value ?? String(opt)),
      description: typeof opt.description === 'string' ? opt.description : '',
    }
  }
  return { label: String(opt), description: '' }
}

// Official ask questions carry options as { label, description } objects;
// normalize bare strings and legacy shapes before they reach the phone.
export function normalizeAskQuestions(questions) {
  if (!Array.isArray(questions)) return questions
  return questions.map((q) => {
    if (typeof q === 'string') return { question: q }
    if (!q || typeof q !== 'object') return q
    const out = { ...q }
    if (Array.isArray(out.options)) out.options = out.options.map(normalizeOption)
    return out
  })
}

// Permission/confirm UI requests must reach the phone as the official Pi
// kind:'permission' payload with the tool identity fields populated.
export function isPermissionRequest(request = {}) {
  const kind = String(request.kind || '').toLowerCase()
  const method = String(request.method || '').toLowerCase().replace(/[-\s]/g, '_')
  return kind === 'permission' || kind === 'confirm'
    || method === 'confirm' || method === 'permission'
}

export function normalizePermissionRequest(request = {}, sessionId = '') {
  const out = { ...request }
  out.kind = 'permission'
  out.session_id = sessionId || out.session_id || request.session_id || ''
  const toolName = request.tool_name ?? request.toolName ?? request.name ?? ''
  const toolUseId = request.tool_use_id ?? request.toolUseId
    ?? request.toolCallId ?? request.tool_call_id ?? request.id ?? ''
  const rawInput = request.tool_input ?? request.toolInput
    ?? request.input ?? request.arguments ?? request.args ?? {}
  const toolInput = rawInput && typeof rawInput === 'object' ? rawInput : { value: rawInput }
  out.tool_name = typeof toolName === 'string' ? toolName : String(toolName ?? '')
  out.tool_use_id = typeof toolUseId === 'string' ? toolUseId : String(toolUseId ?? '')
  out.tool_input = toolInput
  const title = request.title ?? (toolName ? `Allow ${out.tool_name}?` : 'Allow tool?')
  const summary = request.summary ?? request.summary_text ?? title
  out.title = typeof title === 'string' ? title : String(title)
  out.summary = typeof summary === 'string' ? summary : out.title
  if (request.message !== undefined) {
    out.message = typeof request.message === 'string' ? request.message : String(request.message)
  } else if (request.detail !== undefined) {
    out.message = typeof request.detail === 'string' ? request.detail : String(request.detail)
  } else if (typeof out.tool_input === 'string') {
    out.message = out.tool_input
  } else {
    try { out.message = JSON.stringify(out.tool_input ?? {}) } catch { out.message = '' }
  }
  if (Array.isArray(out.questions)) out.questions = normalizeAskQuestions(out.questions)
  return out
}

// Single source of truth for assistant identity, inbox/guest isolation,
// policy, memory and standing context. Used by both start() and the idle
// performSend() path so a send-time identity change is persisted and applied
// exactly like a start-time one.
export function computeTurnIdentity(params = {}, existing = null, config = {}, dataDir = '') {
  const p = params && typeof params === 'object' ? params : {}
  const e = existing && typeof existing === 'object' ? existing : {}
  const cfg = config && typeof config === 'object' ? config : {}

  const isolated = p.guest_policy !== undefined
    || p.guest_token !== undefined
    || p.origin === 'inbox'
    || p.inbox_policy !== undefined

  let assistant
  if (p.assistant === false) assistant = false
  else if (p.assistant === true) assistant = true
  else assistant = e.assistant === true

  let policy
  const policyOverrideKey = ['supervision_instructions', 'supervision_policy', 'policy']
    .find((key) => typeof p[key] === 'string')
  if (policyOverrideKey) policy = p[policyOverrideKey]
  else policy = e.policy || cfg.policy || ''

  let memoryDir = ''
  let memoryInstructions = ''
  if (assistant === true && !isolated) {
    if (p.memory_dir !== undefined) {
      memoryDir = p.memory_dir == null ? '' : String(p.memory_dir)
    } else if (p.memoryDir !== undefined) {
      memoryDir = p.memoryDir == null ? '' : String(p.memoryDir)
    } else {
      memoryDir = e.memoryDir || cfg.memoryDir || (dataDir ? join(dataDir, 'memory') : '')
    }
    if (p.memory_instructions !== undefined) {
      memoryInstructions = p.memory_instructions == null ? '' : String(p.memory_instructions)
    } else if (p.memoryInstructions !== undefined) {
      memoryInstructions = p.memoryInstructions == null ? '' : String(p.memoryInstructions)
    } else {
      memoryInstructions = e.memoryInstructions || cfg.memoryInstructions || ''
    }
  }

  let context
  if (p.context !== undefined) {
    context = (p.context === null || p.context === '') ? null : p.context
  } else if (isolated || p.assistant === false) {
    // Entering an isolated source or an explicit assistant:false cancelling
    // assistant standing must drop the previous standing context rather than
    // carry it across boundaries. A plain send on a normal assistant:false
    // session (p.assistant undefined) must preserve its explicit context.
    context = null
  } else {
    context = e.context ?? null
  }

  return { assistant, isolated, policy, memoryDir, memoryInstructions, context }
}

// Resolve a provider apiKey reference ($NAME / ${NAME}) in the parent process.
// config.extraEnv wins over the ambient process environment.
export function resolveApiKeyRef(apiKeyRef, extraEnv = {}) {
  if (typeof apiKeyRef !== 'string') return apiKeyRef
  const m = /^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$/.exec(apiKeyRef.trim())
    || /^\$([A-Za-z_][A-Za-z0-9_]*)$/.exec(apiKeyRef.trim())
  if (!m) return apiKeyRef
  const name = m[1]
  if (extraEnv && Object.prototype.hasOwnProperty.call(extraEnv, name) && extraEnv[name] !== undefined) {
    return String(extraEnv[name])
  }
  if (process.env[name] !== undefined) return process.env[name]
  return ''
}

function resolveHeaderValue(value, extraEnv) {
  if (typeof value === 'string') return resolveApiKeyRef(value, extraEnv)
  if (Array.isArray(value)) return value.map((item) => resolveHeaderValue(item, extraEnv))
  return value
}

function resolveProviderHeaders(headers, extraEnv) {
  if (!headers || typeof headers !== 'object' || Array.isArray(headers)) return {}
  const resolved = {}
  for (const [name, value] of Object.entries(headers)) {
    if (name.toLowerCase() === 'host') continue
    resolved[name] = resolveHeaderValue(value, extraEnv)
  }
  return resolved
}

// Resolve a target path against cwd and the real filesystem, walking up to the
// nearest existing ancestor so not-yet-created files still cannot escape via a
// symlinked parent directory.
export function resolveRealTargetPath(filePath, cwd) {
  if (typeof filePath !== 'string' || !filePath) return ''
  const base = cwd && isAbsolute(cwd) ? cwd : (cwd || process.cwd())
  const absolute = isAbsolute(filePath) ? resolve(filePath) : resolve(base, filePath)
  try {
    return realpathSync(absolute)
  } catch {
    let current = absolute
    const pending = []
    for (let guard = 0; guard < 64; guard += 1) {
      let exists = true
      try {
        lstatSync(current)
      } catch {
        exists = false
      }
      if (exists) {
        // Nearest existing ancestor (possibly a symlink): resolve it fully and
        // append the not-yet-created remaining segments.
        try {
          return join(realpathSync(current), ...pending)
        } catch {
          return absolute
        }
      }
      const parent = dirname(current)
      if (parent === current) return absolute
      pending.unshift(basename(current))
      current = parent
    }
    return absolute
  }
}

function inspectShellCommands(container) {
  const containers = []
  if (container && typeof container === 'object' && !Array.isArray(container)) {
    containers.push(container)
  }
  if (container && typeof container === 'object' && Array.isArray(container.commands)) {
    for (const c of container.commands) if (typeof c === 'string') containers.push({ command: c })
  }
  const commands = []
  for (const c of containers) {
    for (const key of ['command', 'cmd']) {
      const value = c[key]
      if (value == null) continue
      if (typeof value !== 'string' || !value.trim()) return null
      commands.push(value)
    }
  }
  return commands.length ? commands : null
}

function normalizeImages(images) {
  return (Array.isArray(images) ? images : [])
    .filter((i) => i && typeof i.data === 'string' && i.data)
    .map((i) => ({ type: 'image', data: i.data, mimeType: i.mime || i.mimeType || 'image/jpeg' }))
}

function resolveModel(catalog, raw, envModule = null, providerConfig = null) {
  if (!raw || typeof raw !== 'string') return null
  // Prefer the shared env package resolver (handles slash-prefixed bare ids
  // and nested provider/model ids consistently with the launcher catalog).
  if (envModule && typeof envModule.resolveModelSpec === 'function' && providerConfig) {
    try {
      const resolved = envModule.resolveModelSpec(providerConfig, raw)
      if (resolved) {
        return {
          fullId: resolved.fullId,
          provider: resolved.provider,
          modelId: resolved.modelId,
          spec: resolved.spec || {},
          efforts: Array.isArray(resolved.efforts) ? resolved.efforts : [],
          defaultEffort: resolved.spec?.default_effort || resolved.spec?.defaultEffort || '',
        }
      }
    } catch {
      // fall through to catalog matching
    }
  }
  const sep = raw.indexOf('/')
  const provider = sep > 0 ? raw.slice(0, sep) : ''
  const modelId = sep > 0 ? raw.slice(sep + 1) : raw
  const spec = catalog.find((m) => m && m.id === raw)
    || catalog.find((m) => m && m.id === `${provider}/${modelId}`)
    || catalog.find((m) => m && m.id.endsWith(`/${modelId}`) && (provider ? m.id.startsWith(`${provider}/`) : true))
  if (!spec) return null
  const fullId = spec.id || raw
  const [p, ...rest] = fullId.split('/')
  return {
    fullId,
    provider: spec.provider || p || provider,
    modelId: spec.modelId || rest.join('/') || modelId,
    spec,
    efforts: Array.isArray(spec.efforts) ? spec.efforts : [],
    defaultEffort: spec.default_effort || spec.defaultEffort || '',
  }
}

function compatibleEffort(previous, spec) {
  if (previous && (!spec?.efforts?.length || spec.efforts.includes(previous))) return previous
  return spec?.defaultEffort || ''
}

function splitModel(fullId) {
  const sep = String(fullId).indexOf('/')
  if (sep <= 0) return { provider: '', modelId: fullId }
  return { provider: fullId.slice(0, sep), modelId: fullId.slice(sep + 1) }
}

function withinDir(dir, path) {
  if (!dir || typeof path !== 'string' || !isAbsolute(path)) return false
  const rel = relative(resolve(dir), resolve(path))
  if (rel === '') return true
  return !rel.startsWith('..') && !isAbsolute(rel)
}

export function mapUiResponse(method, res) {
  if (!res || res.dismiss === true || res.unavailable === true) return { cancelled: true }
  if (res.cancelled === true) return { cancelled: true }
  if (method === 'confirm' || method === 'permission') {
    // an explicit denial must beat a stray ok:true / confirmed:true.
    if (res.allow === false
      || res.confirmed === false
      || res.approved === false
      || res.allowed === false) {
      return { confirmed: false }
    }
    return {
      confirmed: res.confirmed === true
        || res.allow === true
        || res.approved === true
        || res.allowed === true
        || res.ok === true,
    }
  }
  if (method === 'select') return { value: res.value ?? res.option ?? res.choice ?? null }
  if (method === 'input') return { value: res.value ?? res.text ?? res.input ?? null }
  return { value: res.value ?? null }
}

export function createPiCompanion(config = {}, deps = {}) {
  let normalizedProviderConfig
  if (config.providerConfig !== undefined && config.providerConfig !== null) {
    normalizedProviderConfig = normalizeProviderConfig(config.providerConfig)
  }

  const log = config.log || deps.log || (() => {})
  const dataDir = config.dataDir || deps.dataDir || defaultDataDir()
  const socketPath = config.socketPath || defaultSocketPath()
  const runtimeId = config.runtime || COMPANION_RUNTIME
  const launcherId = config.launcher || COMPANION_LAUNCHER
  const resolvedConfig = {
    ...config,
    socketPath,
    runtime: runtimeId,
    launcher: launcherId,
    bridgePath: config.bridgePath || DEFAULT_BRIDGE_PATH,
    nodeBin: config.nodeBin || resolveDefaultNodeBin(),
    piCli: config.piCli || resolveDefaultPiCli(),
    bwrapBin: config.bwrapBin || resolveDefaultBwrapBin(),
  }
  if (normalizedProviderConfig !== undefined) {
    resolvedConfig.providerConfig = normalizedProviderConfig
  }
  config = resolvedConfig
  const store = createSessionStore({ dataDir })
  const projector = createProjector({ store, log, getRt: () => rt })
  const live = new Map()
  const recovering = new Map()
  const sessionLocks = new Map() // id -> Promise tail serializing lifecycle ops
  const sessionGen = new Map() // id -> monotonic generation
  const sessionTools = new Map() // id -> cached gate tool catalog
  const pendingSessions = new Map() // id -> latest uncommitted meta
  const pendingByEpoch = new Map() // `${id}:${epoch}` -> epoch-scoped meta
  const checks = new Set()
  const stopChecks = new AbortController()
  let stopping = false
  let stopPromise = null
  let workerEpochSeq = 0

  function nextWorkerEpoch() {
    workerEpochSeq += 1
    return workerEpochSeq
  }

  let rt = null
  let bridgeServer = null
  let bridgePromise = null
  let bridgePkg = deps.rpcBridge || null
  const envModule = deps.env || null
  const bridgeModule = deps.rpcBridge || null
  let pool = null
  let poolPromise = null
  let llmProxy = null
  let proxyPromise = null
  let activeProviderConfig = null

  function pendingKey(id, epoch) {
    return `${id}:${epoch}`
  }

  // Register an uncommitted generation in both the id-latest and epoch-scoped
  // indexes. The epoch-scoped copy lets a bridge handshake carrying its own
  // epoch resolve exactly the generation that spawned it.
  function registerPendingMeta(meta) {
    pendingSessions.set(meta.id, meta)
    if (meta.epoch !== undefined && meta.epoch !== null) {
      pendingByEpoch.set(pendingKey(meta.id, meta.epoch), meta)
    }
  }

  // Remove exactly this epoch. A newer generation's pending meta must survive.
  function unregisterPendingMeta(id, epoch) {
    if (epoch !== undefined && epoch !== null) {
      const key = pendingKey(id, epoch)
      const scoped = pendingByEpoch.get(key)
      if (scoped && scoped.epoch === epoch) pendingByEpoch.delete(key)
    }
    const latest = pendingSessions.get(id)
    if (latest && (epoch === undefined || epoch === null || latest.epoch === epoch)) {
      pendingSessions.delete(id)
    }
  }

  // Meta lookup for bridge/tool paths.
  //  - epoch supplied: resolve that EXACT attempt. A pending hit is uncommitted
  //    (committed:false). Otherwise the epoch is authoritative only when the
  //    matching LIVE generation is still active and the durable row exists and
  //    is not closed. There is deliberately NO fallback to the bare store row:
  //    a non-empty epoch must never resurrect a retired/older persistence
  // generation.
  //  - epoch omitted: the latest pending generation wins so a rebuild handshake
  //    never observes a stale committed row from the previous generation.
  function getSessionMeta(id, epoch = null) {
    if (!id) return null
    if (epoch !== null && epoch !== undefined && epoch !== '') {
      const pending = pendingByEpoch.get(pendingKey(id, epoch))
      if (pending) return { ...pending, committed: false }
      const liveState = live.get(id)
      const row = store.get(id)
      if (
        liveState
        && liveState.epoch === epoch
        && liveState.retired !== true
        && liveState.closed !== true
        && row
        && row.closed !== true
      ) {
        return { ...row, committed: true }
      }
      return null
    }
    const pending = pendingSessions.get(id)
    if (pending) return { ...pending, committed: false }
    const row = store.get(id)
    return row ? { ...row, committed: true } : null
  }

  function assertNotStopping() {
    if (stopping) throw new RpcError('runtime is stopping', 'runtime_away')
  }

  // single post-catalog fence for every bridge path. The
  // catalog round-trip is an await window: a permission tightening, identity
  // flip, readonly/enforce change, isolation change, retirement, epoch loss
  // or commit fence landing inside it must invalidate the OLD authorization
  // captured before the fetch. Returns a plain result object so callers map
  // the code to their own wire semantics (authorize denies, call_tool throws
  // forbidden, tools rethrows the typed code).
  function recheckBridgeAuth(id, epoch, beforeRow, { requireCommitted = true, signal } = {}) {
    if (signal?.aborted) {
      return { ok: false, code: 'revoked', message: 'request cancelled after revocation' }
    }
    const fresh = getSessionMeta(id, epoch)
    if (!fresh) return { ok: false, code: 'not_found', message: 'unknown session' }
    if (fresh.closed) {
      return { ok: false, code: 'conversation_retired', message: 'conversation retired' }
    }
    if (requireCommitted && fresh.committed === false) {
      return { ok: false, code: 'forbidden', message: 'session startup not committed' }
    }
    if (
      !beforeRow
      || fresh.assistant !== beforeRow.assistant
      || Boolean(fresh.readonly || fresh.enforceReadonly) !== Boolean(beforeRow.readonly || beforeRow.enforceReadonly)
      || Boolean(fresh.enforceReadonly) !== Boolean(beforeRow.enforceReadonly)
      || (fresh.permissionMode || 'default') !== (beforeRow.permissionMode || 'default')
      || Boolean(fresh.isolated) !== Boolean(beforeRow.isolated)
    ) {
      return { ok: false, code: 'forbidden', message: 'session authorization changed during catalog fetch' }
    }
    return { ok: true, row: fresh }
  }

  function generationOf(id) {
    return sessionGen.get(id) ?? 0
  }

  function bumpGeneration(id) {
    const next = generationOf(id) + 1
    sessionGen.set(id, next)
    return next
  }

  // Serialize all lifecycle operations for one session. The returned promise
  // resolves to the operation result; the chain tail never rejects.
  function withSessionLock(id, fn) {
    const previous = sessionLocks.get(id) || Promise.resolve()
    const run = previous.catch(() => {}).then(() => fn())
    const tail = run.then(() => {}, () => {})
    sessionLocks.set(id, tail)
    return run
  }

  function makeBinding({ sandboxed = false, readonly = false, enforceReadonly = false, cwd = '', assistant = false, directProvider = '' } = {}) {
    return Object.freeze({
      sandboxed: sandboxed === true,
      readonly: readonly === true,
      enforceReadonly: enforceReadonly === true,
      cwd: cwd ? resolve(cwd) : '',
      assistant: assistant === true,
      // Direct mode bakes one provider's credentials into the worker, so the
      // provider identity is part of the immutable binding. Proxy mode keeps
      // it empty because the parent owns all upstream credentials.
      directProvider: typeof directProvider === 'string' ? directProvider : '',
    })
  }

  function bindingCompatible(current, next) {
    if (!current || !next) return false
    return current.sandboxed === next.sandboxed
      && current.readonly === next.readonly
      && current.enforceReadonly === next.enforceReadonly
      && current.cwd === next.cwd
      && current.assistant === next.assistant
      && current.directProvider === next.directProvider
  }

  // Mirror env.buildPiSpawnSpec's sandbox decision before the spawn plan is
  // built: any readonly request routes through bwrap exactly when the probe
  // passes. This lets the pre-rebuild binding compare against the real
  // spec.sandboxed instead of only the enforce flag, so a compatible soft
  // readonly (plan) session is not torn down twice while a writable process is
  // never reused for a readonly request.
  async function predictSandboxed(readonly, enforceReadonly) {
    if (readonly !== true && enforceReadonly !== true) return false
    try {
      const probe = await probeReadonly()
      return probe?.ok === true
    } catch {
      return false
    }
  }

  function removeTokenFile(tokenFile) {
    if (!tokenFile) return
    try { unlinkSync(tokenFile) } catch { /* already gone */ }
  }

  // remove every residual bootstrap file for one agent directory
  // (current per-epoch names plus the legacy flat name). ENOENT is expected
  // after a worker burned its file; any other failure is best-effort logged.
  function sweepBootstrapFiles(id) {
    const agentDir = join(dataDir, 'agents', id)
    let names = []
    try {
      names = readdirSync(agentDir)
    } catch (err) {
      if (err?.code === 'ENOENT') return
      log(`pi-companion: bootstrap sweep readdir failed: ${err?.message || err}`)
      return
    }
    for (const name of names) {
      if (name === '.bridge-token' || name.startsWith('.bridge-token.')) {
        try { unlinkSync(join(agentDir, name)) } catch (err) {
          if (err?.code !== 'ENOENT') log(`pi-companion: bootstrap sweep unlink failed: ${err?.message || err}`)
        }
      }
    }
  }

  function proxyEnabled() {
    return config.useLlmProxy !== false
  }

  async function resolveProxyUpstream(providerId) {
    // Always go through the shared resolver so an explicit config.providerConfig
    // is normalized and rejected before the proxy can forward a request.
    let providerConfig = null
    try {
      providerConfig = await resolveProviderConfig()
    } catch {
      providerConfig = null
    }
    const providers = providerConfig?.providers
    if (!providers || typeof providers !== 'object'
      || !Object.hasOwn(providers, providerId)) {
      return null
    }
    const provider = providers[providerId]
    if (!provider || typeof provider !== 'object') return null
    return {
      baseUrl: provider.baseUrl,
      apiKey: resolveApiKeyRef(provider.apiKey, config.extraEnv || {}),
      headers: resolveProviderHeaders(provider.headers, config.extraEnv || {}),
      authHeader: provider.authHeader === true,
      api: provider.api,
      compat: provider.compat,
    }
  }

  function ensureLlmProxy() {
    if (!proxyEnabled()) return Promise.resolve(null)
    if (llmProxy) return Promise.resolve(llmProxy)
    if (proxyPromise) return proxyPromise
    const pending = (async () => {
      const factory = typeof deps.createLlmProxy === 'function' ? deps.createLlmProxy : createLlmProxy
      const instance = factory({ resolveUpstream: resolveProxyUpstream, log })
      try {
        await instance.start()
      } catch (err) {
        if (proxyPromise === pending) proxyPromise = null
        try { await instance.close?.() } catch {}
        throw err
      }
      if (stopping) {
        if (proxyPromise === pending) proxyPromise = null
        try { await instance.close?.() } catch {}
        throw new RpcError('runtime is stopping', 'runtime_away')
      }
      llmProxy = instance
      return llmProxy
    })()
    proxyPromise = pending
    return pending
  }

  // Revoke exactly the credentials issued for one worker epoch in both the
  // bridge IPC token registry and the LLM proxy key registry.
  function revokeEpochCredentials(id, epoch) {
    if (epoch === undefined || epoch === null) return
    try { bridgeServer?.revokeToken?.(id, { epoch }) } catch (err) {
      log(`pi-companion: epoch token revoke failed: ${err?.message || err}`)
    }
    try { llmProxy?.revokeKey?.(id, { epoch }) } catch (err) {
      log(`pi-companion: epoch proxy key revoke failed: ${err?.message || err}`)
    }
  }

  // close() must invalidate EVERY generation's credentials even when the
  // durable closed-marker write fails. Calling the registries without an
  // epoch revokes all tokens/keys for the session and aborts in-flight
  // authentication IPC.
  function revokeSessionCredentials(id) {
    try { bridgeServer?.revokeToken?.(id) } catch (err) {
      log(`pi-companion: session token revoke failed: ${err?.message || err}`)
    }
    try { llmProxy?.revokeKey?.(id) } catch (err) {
      log(`pi-companion: session proxy key revoke failed: ${err?.message || err}`)
    }
  }

  async function discardStateWorker(state) {
    const worker = state?.worker
    state.worker = null
    if (worker && pool) {
      try { await pool.discard(worker) } catch (err) {
        log(`pi-companion: worker discard failed: ${err?.message || err}`)
      }
    } else if (state?.client) {
      try { await state.client.stop?.(3000) } catch {}
    }
    revokeEpochCredentials(state?.id, state?.epoch)
    removeTokenFile(state?.tokenFile)
  }

  // Static default adapter over the shipped RPC modules. Tests may inject
  // `deps.env` / `deps.rpcBridge` doubles; otherwise every capability is local.
  const defaultEnv = {
    resolveModelSpec,
    writeRuntimeAgentDir,
    buildPiSpawnSpec: defaultBuildPiSpawnSpec,
    probeBwrap: (bwrapBin) => defaultProbeBwrap(bwrapBin || config.bwrapBin),
    buildProviderConfig: () => resolveProviderConfig(),
  }
  const defaultBridgePkg = {
    createWorkerPool,
    createPiRpcClient,
    createBridgeIpcServer,
    BRIDGE_EXT_PATH: DEFAULT_BRIDGE_PATH,
  }

  async function resolveProviderConfig() {
    if (config.providerConfig !== undefined && config.providerConfig !== null) {
      return normalizeProviderConfig(config.providerConfig)
    }
    if (envModule && typeof envModule.buildProviderConfig === 'function') {
      const built = await envModule.buildProviderConfig(config.providerOptions || {})
      return built && built.providers ? normalizeProviderConfig(built) : built
    }
    if (activeProviderConfig) return activeProviderConfig
    return loadProviderConfig({
      modelsFile: config.modelsFile,
      agentDir: config.agentDir,
      env: process.env,
    })
  }

  function catalog() {
    return config.launcherModels || deps.launcherModels || []
  }

  async function loadEnv() {
    if (envModule) return envModule
    return defaultEnv
  }

  async function loadBridgePkg() {
    if (bridgeModule) return bridgeModule
    return defaultBridgePkg
  }

  async function safeEnv() {
    try {
      return await loadEnv()
    } catch (err) {
      // Security configuration is mandatory: never silently start with a bare
      // pi fallback when the env/sandbox module cannot be loaded.
      throw new RpcError(`runtime environment unavailable: ${err?.message || err}`, 'start_failed')
    }
  }

  function clientFactory() {
    return deps.createPiRpcClient || bridgePkg?.createPiRpcClient || bridgeModule?.createPiRpcClient
  }

  function isHealthyState(state) {
    if (!state || !state.client) return false
    if (state.client.exitHandled === true) return false
    if (state.client.alive === false) return false
    return true
  }

  async function createClientForState(state) {
    const factory = clientFactory()
    if (typeof factory !== 'function') {
      throw new RpcError('Pi RPC client is not available', 'not_implemented')
    }
    let client
    try {
      client = await factory({
        spawnSpec: state.spec,
        spawnFn: deps.spawnFn,
        onEvent: (typeOrEvent, maybeEvent) => handleClientEvent(
          state.id,
          (maybeEvent && typeof maybeEvent === 'object') ? maybeEvent : typeOrEvent,
          state,
        ),
        onUiRequest: (request) => handleUiRequest(state.id, request, { state }),
        onExit: (info) => handleExit(state.id, info, state),
        requestTimeoutMs: config.requestTimeoutMs ?? 30_000,
        log,
      })
      await client.start?.()
    } catch (err) {
      try { await client?.stop?.() } catch {}
      if (err instanceof RpcError) throw err
      throw new RpcError(`failed to start pi process: ${err?.message || err}`, 'start_failed')
    }
    state.client = client
    return client
  }

  function poolBusy(session) {
    return Boolean(session?.running || session?.busy || session?.client?.running)
  }

  async function handleWorkerRetire(worker) {
    const id = worker?.session?.id
    if (!id) return
    const epoch = worker?.session?.epoch
    try { bridgeServer?.revokeToken?.(id, epoch ? { epoch } : undefined) } catch {}
    try { llmProxy?.revokeKey?.(id, epoch ? { epoch } : undefined) } catch {}
    removeTokenFile(worker?.session?.tokenFile)
    const state = live.get(id)
    // only the canonical object the pool actually bound may clear the
    // live slot, zero the assistant pid, or settle compaction. A stale worker
    // retiring after a newer generation took over must leave the new live slot
    // intact.
    if (!state || state === worker.session) {
      settleCompactionFailed(id, 'process_exited')
      try { rt?.assistantPid?.(id, 0) } catch {}
    }
    if (state && state === worker.session) {
      state.retired = true
      revokeEpochCredentials(id, state.epoch)
      removeTokenFile(state.tokenFile)
      live.delete(id)
      // Keep the pushed cursor so a cold-recovered worker does not re-push
      // history; only in-flight stream blocks are discarded.
      try { projector.clearStreams(id) } catch {}
    }
    try { rt?.sessionsChanged?.(0) } catch {}
  }

  function ensurePool() {
    if (pool) return Promise.resolve(pool)
    if (poolPromise) return poolPromise
    const pending = (async () => {
      try {
        const options = {
          limit: config.workerLimit ?? 8,
          idleMs: config.workerIdleMs ?? 300_000,
          busy: poolBusy,
          retiring: handleWorkerRetire,
          create: (worker, seed) => createClientForState(seed),
        }
        if (Number.isFinite(config.workerReapIntervalMs)) {
          options.reapIntervalMs = config.workerReapIntervalMs
        }
        if (typeof deps.createWorkerPool === 'function') {
          pool = deps.createWorkerPool(options)
          return pool
        }
        const pkg = await loadBridgePkg()
        if (typeof pkg.createWorkerPool !== 'function') {
          throw new RpcError('worker pool is not available', 'not_implemented')
        }
        pool = pkg.createWorkerPool(options)
        return pool
      } catch (err) {
        if (poolPromise === pending) poolPromise = null
        throw err
      }
    })()
    poolPromise = pending
    return pending
  }

  function toBusyRpcError(err) {
    if (err && err.code === 'busy') {
      return new RpcError(err.message || 'all Pi worker processes are busy; try again shortly', 'busy')
    }
    return err
  }

  async function acquireState(state) {
    const p = await ensurePool()
    let worker
    try {
      worker = await p.acquire(state)
    } catch (err) {
      throw toBusyRpcError(err)
    }
    state.worker = worker
    // Same-id re-acquire can hit the pool's warm fast path, which returns the
    // existing worker without invoking create(); adopt its client.
    if (!state.client && worker?.acp) state.client = worker.acp

    // Defense in depth: a warm worker may still be bound to a state with
    // an incompatible security binding. Never reuse that process; retire it
    // and acquire a freshly spawned worker for this state.
    const bound = worker?.session
    if (bound && bound !== state && state.binding && bound.binding
      && !bindingCompatible(bound.binding, state.binding)) {
      try { p.release(worker) } catch {}
      try { await p.discard(worker) } catch (err) {
        log(`pi-companion: incompatible warm worker discard failed: ${err?.message || err}`)
      }
      worker = await p.acquire(state)
      state.worker = worker
      if (!state.client && worker?.acp) state.client = worker.acp
    }
    return worker
  }

  function releaseWorker(worker) {
    if (!worker || !pool) return
    try { pool.release(worker) } catch {}
  }

  function writeBootstrapFile(tokenFile, { bridgeToken, proxyKey, providerConfig, proxy }) {
    const bootstrapProviders = {}
    if (proxy && providerConfig?.providers && typeof providerConfig.providers === 'object') {
      for (const [pid, provider] of Object.entries(providerConfig.providers)) {
        // Whitelist projection: upstream custom headers and any other
        // provider-only fields stay in the parent process; the child receives
        // only the loopback base URL and its per-epoch proxy key.
        bootstrapProviders[pid] = projectProviderForChild(provider, {
          baseUrl: proxy.baseUrlFor(pid),
          apiKey: proxyKey,
        })
      }
    }
    const bootstrap = JSON.stringify({
      token: bridgeToken,
      providers: bootstrapProviders,
    }, null, 2) + '\n'
    let existing = null
    try {
      existing = lstatSync(tokenFile)
    } catch {
      existing = null
    }
    if (existing?.isSymbolicLink()) {
      throw new RpcError('symlink path rejected', 'bad_request')
    }
    if (existing) {
      writeFileSync(tokenFile, bootstrap, { mode: 0o600 })
    } else {
      writeFileSync(tokenFile, bootstrap, { mode: 0o600, flag: 'wx' })
    }
    try { chmodSync(tokenFile, 0o600) } catch {}
  }

  // Build the spawn spec for a session. start() uses freshly validated
  // parameters; cold recovery reconstructs everything from the persisted row
  // and resumes via row.nativeSessionFile (Pi --session <jsonl>).
  async function buildSpawnForSession({
    id,
    cwd,
    check = false,
    modelFullId,
    effort = '',
    permissionMode = 'default',
    readonly = false,
    enforceReadonly = false,
    sessionFile = '',
    memoryDir = '',
    assistant = false,
    epoch = null,
  }) {
    assertValidSessionId(id)

    // Validate and normalize the provider catalog BEFORE creating the agent
    // directory, writing models.json/bootstrap files or spawning anything.
    // Every entry point (including embedded config.providerConfig) goes
    // through the same resolver so invalid configs reject synchronously.
    let providerConfig
    try {
      providerConfig = await resolveProviderConfig()
      activeProviderConfig = providerConfig
    } catch (err) {
      if (err instanceof RpcError) throw err
      if (err?.code === 'invalid_provider_config' || err?.code === 'unsafe_api_key') throw err
      throw new RpcError(`agent directory setup failed: ${err?.message || err}`, 'start_failed')
    }

    // A launcher check needs provider bootstrap only. Never give its worker
    // a session, a bridge credential or access to the hub's tools.
    let bridgeToken = '', bridgeSocketPath = ''
    if (!check) {
      const bridge = await ensureBridge()
      bridgeToken = typeof bridge.issueToken === 'function'
        ? bridge.issueToken(id, { epoch })
        : (deps.bridgeToken || `token-${id}`)
      bridgeSocketPath = bridge.socketPath || config.bridgeSocketPath || join(dataDir, 'bridge', 'bridge.sock')
    }

    const env = await safeEnv()

    // Per-session agent directory (0700) holding models.json and the 0600
    // bridge token bootstrap. Every path component is lstat-checked so a
    // pre-planted symlink cannot redirect the directory.
    const agentDir = check ? join(cwd, 'agent') : join(dataDir, 'agents', id)
    ensureSafeDir(agentDir)

    // Bare model ids have no provider prefix; resolve the catalog match so
    // direct mode can allow the credential names of the provider that owns it.
    const { provider, modelId } = splitModel(modelFullId || '')
    let effectiveProvider = provider
    if (!effectiveProvider && modelId) {
      effectiveProvider = resolveModelSpec(providerConfig, modelId)?.provider || ''
    }

    // Dynamically collect every provider-referenced credential env name so no
    // provider-specific names are hardcoded. With the loopback proxy enabled,
    // the child needs none of them (the parent injects the real key); without
    // the proxy, only the names referenced by the currently selected provider
    // are allowed, while every other provider's names remain blocked.
    const proxyEnabledNow = proxyEnabled()
    const allProviderEnvNames = extractProviderEnvNames(providerConfig)
    const currentProviderEnvNames = effectiveProvider
      ? extractProviderEnvNames(providerConfig, effectiveProvider)
      : []
    const allowedProviderEnvNames = proxyEnabledNow ? [] : currentProviderEnvNames
    const blockedProviderEnvNames = allProviderEnvNames.filter(
      (name) => !allowedProviderEnvNames.includes(name),
    )

    // The LLM proxy owns the upstream credentials in the parent process.
    // Child Pi only ever sees a per-epoch random key and a loopback base URL.
    const proxy = proxyEnabledNow ? await ensureLlmProxy() : null
    const proxyKey = proxy ? proxy.issueKey(id, { epoch }) : ''

    // models.json is written through the env package's guarded atomic writer.
    // In proxy mode every provider is rewritten to the loopback proxy and an
    // env-reference key, and only the whitelisted provider fields are copied:
    // upstream custom headers (which may carry secrets) never reach the child.
    // In direct mode the child reads the selected provider's credentials from
    // its own environment, so all providers are projected too; only the
    // selected provider keeps its custom headers, while other providers'
    // headers are stripped as defense in depth.
    let modelsConfig = providerConfig
    if (providerConfig?.providers && typeof providerConfig.providers === 'object') {
      const providers = Object.create(null)
      for (const [pid, provider] of Object.entries(providerConfig.providers)) {
        if (proxy) {
          providers[pid] = projectProviderForChild(provider, {
            baseUrl: proxy.baseUrlFor(pid),
            apiKey: '$PERSONA_PI_PROXY_KEY',
          })
        } else {
          providers[pid] = projectProviderForChild(provider, {
            includeHeaders: pid === effectiveProvider,
          })
        }
      }
      modelsConfig = { ...providerConfig, providers }
    }

    try {
      if (modelsConfig) {
        const writer = typeof env?.writeRuntimeAgentDir === 'function'
          ? env.writeRuntimeAgentDir
          : writeRuntimeAgentDir
        await writer({ agentDir, providerConfig: modelsConfig })
      }
    } catch (err) {
      if (err instanceof RpcError) throw err
      throw new RpcError(`agent directory setup failed: ${err?.message || err}`, 'start_failed')
    }

    // one bootstrap file per worker epoch. Retiring an old epoch only
    // removes its own file; a newer epoch's file is never swept away.
    const tokenFile = join(agentDir, `.bridge-token.${epoch}`)
    try {
      writeBootstrapFile(tokenFile, { bridgeToken, proxyKey, providerConfig, proxy })
    } catch (err) {
      if (err instanceof RpcError) throw err
      throw new RpcError(`bridge token file setup failed: ${err?.message || err}`, 'start_failed')
    }

    // ext-bridge consumes PERSONA_PI_BLOCKED_ENV at load time to scrub these
    // names from process.env before any tool subprocess spawns. In direct mode
    // only the non-selected providers are blocked; the selected provider's
    // names are explicitly allowlisted so Pi can read its own credentials.
    const blockedEnvNames = blockedProviderEnvNames.join(',')
    const allowedEnvNames = allowedProviderEnvNames.join(',')
    const childExtraEnv = {
      ...(config.extraEnv || {}),
      ...(blockedEnvNames ? { PERSONA_PI_BLOCKED_ENV: blockedEnvNames } : {}),
      ...(allowedEnvNames ? { PERSONA_PI_ALLOWED_ENV: allowedEnvNames } : {}),
    }
    const spawnInput = {
      cwd,
      check,
      sessionDir: check ? cwd : store.sessionDir(id),
      sessionId: id,
      sessionFile: sessionFile || undefined,
      agentDir,
      bridgeTokenFile: tokenFile,
      bridgePath: config.bridgePath,
      provider,
      modelId,
      thinking: effort || undefined,
      readonly,
      enforceReadonly,
      bridgeSocketPath,
      bridgeToken: bridgeToken,
      personaSessionId: check ? undefined : id,
      nodeBin: config.nodeBin,
      piCli: config.piCli,
      bwrapBin: config.bwrapBin,
      extraEnv: childExtraEnv,
      stripGatewayKeys: proxyEnabledNow,
      allProviderEnvNames,
      allowedProviderEnvNames,
    }

    let spec
    try {
      if (typeof deps.buildPiSpawnSpec === 'function') {
        spec = deps.buildPiSpawnSpec(spawnInput)
      } else if (env && typeof env.buildPiSpawnSpec === 'function') {
        spec = env.buildPiSpawnSpec(spawnInput)
      } else if (enforceReadonly) {
        // Safety boundary: with enforcement requested there is no sanctioned
        // sandbox spec, so never fall back to a bare pi process.
        throw new RpcError('readonly enforcement requires a sandbox spawn spec', 'start_failed')
      } else {
        spec = {
          command: config.piCli || 'pi',
          args: ['--mode', 'rpc'],
          cwd,
          env: { ...(config.extraEnv || {}) },
          sandboxed: false,
          writeProfile: null,
        }
      }
    } catch (err) {
      if (err instanceof RpcError) throw err
      if (err?.code === 'readonly_unsupported') {
        throw new RpcError(err.message || 'readonly unsupported', 'readonly_unsupported')
      }
      throw new RpcError(`spawn spec construction failed: ${err?.message || err}`, 'start_failed')
    }

    // Defense in depth for spec builders that do not implement credential
    // filtering (or injected test/fake builders): the child env must never
    // carry provider credential names that were not explicitly allowed.
    if (spec && typeof spec === 'object' && spec.env && typeof spec.env === 'object') {
      const allowedNames = new Set(allowedProviderEnvNames)
      for (const name of allProviderEnvNames) {
        if (!allowedNames.has(name)) delete spec.env[name]
      }
      if (proxyEnabledNow) {
        // Also drop generic credential-like names that an injected builder
        // may have copied from extraEnv; the proxy owns all upstream secrets.
        for (const name of Object.keys(spec.env)) {
          if (INTERNAL_PASSTHROUGH_ENV.has(name)) continue
          if (isSensitiveEnvName(name)) delete spec.env[name]
        }
      }
      // The per-epoch proxy key reaches Pi solely through the one-shot JSON
      // bootstrap file consumed by the bridge extension, which registers the
      // provider in memory with that key. It must not be exported into the
      // child environment either (verified against real Pi 1.6.0).
      delete spec.env.PERSONA_PI_PROXY_KEY
      if (check) {
        spec.env.HOME = cwd
        delete spec.env.PERSONA_PI_BRIDGE_SOCK
        delete spec.env.PERSONA_PI_BRIDGE_TOKEN
        delete spec.env.PERSONA_PI_SESSION_ID
      }
    }

    return {
      spec,
      spawnInput,
      token: bridgeToken,
      tokenFile,
      bridgeSocketPath,
      memoryDir: memoryDir || undefined,
      epoch,
      bridgeTokenValue: bridgeToken,
      proxyKey,
      // In direct mode the child env carries only this provider's credential
      // names, so a later provider switch must spawn a different worker. In
      // proxy mode the parent owns all upstream credentials instead.
      directProvider: proxyEnabledNow ? '' : effectiveProvider,
    }
  }

  function reportPid(id, client, spec) {
    const pid = Number(client?.pid)
    if (Number.isSafeInteger(pid) && pid > 1) {
      rt.assistantPid(id, pid, {
        writeSandboxed: spec?.sandboxed === true,
        writeProfile: typeof spec?.writeProfile === 'string' ? spec.writeProfile : undefined,
      })
    }
  }

  async function recoverSession(row, { myGen = generationOf(row.id), candidatePatch = null } = {}) {
    // a candidate patch is applied to an IN-MEMORY row only. The new
    // process is spawned and validated from this effective config, but the
    // durable row is rewritten exactly once (atomically) after every handshake
    // and retirement check passes. Any pre-commit failure leaves the persisted
    // model/effort/mode and every existing readonly lock untouched.
    const hasCandidate = Boolean(candidatePatch && Object.keys(candidatePatch).length > 0)
    const effectiveRow = hasCandidate ? { ...row, ...candidatePatch } : row
    const current = live.get(row.id)
    if (!hasCandidate && isHealthyState(current) && generationOf(row.id) === myGen) return current

    const cwd = effectiveRow.cwd || config.cwd || process.cwd()
    const epoch = nextWorkerEpoch()
    const tokenFilePath = join(dataDir, 'agents', row.id, `.bridge-token.${epoch}`)
    let state = null
    let worker = null

    // epoch-scoped pending meta makes the rebuild handshake fail-closed
    // and resolvable before the worker is acquired.
    const pendingMeta = {
      id: row.id,
      epoch,
      assistant: effectiveRow.assistant === true,
      isolated: effectiveRow.isolated === true,
      readonly: Boolean(effectiveRow.readonly || effectiveRow.enforceReadonly),
      enforceReadonly: Boolean(effectiveRow.enforceReadonly),
      permissionMode: effectiveRow.permissionMode || 'default',
      policy: effectiveRow.policy || '',
      memoryDir: effectiveRow.memoryDir || '',
      memoryInstructions: effectiveRow.memoryInstructions || '',
      context: effectiveRow.context ?? null,
      closed: false,
      committed: false,
    }
    registerPendingMeta(pendingMeta)

    try {
      // classify before any spawn. A tampered/illegal file (bad
      // header, escape, EACCES, budget overflow) throws bad_request with zero
      // spawns. Only a persisted valid file is passed as --session realpath;
      // a prospective not-yet-created file yields '' so sandbox uses
      // --session-id <id> and Pi preserves the companion id.
      const inspectedFile = store.inspectSessionFile(row.id, effectiveRow.nativeSessionFile || '')

      // when we are about to launch with --session-id (no
      // validated persisted binding), prove the id directory holds no illegal
      // or persisted *.jsonl that Pi's findById could rediscover. Throws
      // bad_request with zero spawns.
      if (inspectedFile.persisted !== true) {
        store.assertSessionDirCleanForCreate(row.id)
      }

      const plan = await buildSpawnForSession({
        id: row.id,
        cwd,
        modelFullId: effectiveRow.model || '',
        effort: effectiveRow.effort || '',
        permissionMode: effectiveRow.permissionMode || 'default',
        readonly: Boolean(effectiveRow.readonly || effectiveRow.enforceReadonly),
        enforceReadonly: Boolean(effectiveRow.enforceReadonly),
        sessionFile: inspectedFile.persisted === true ? inspectedFile.path : '',
        memoryDir: effectiveRow.memoryDir || '',
        assistant: effectiveRow.assistant === true,
        epoch,
      })

      state = {
        id: row.id,
        client: null,
        worker: null,
        spec: plan.spec,
        binding: makeBinding({
          sandboxed: plan.spec?.sandboxed === true,
          readonly: Boolean(effectiveRow.readonly || effectiveRow.enforceReadonly),
          enforceReadonly: Boolean(effectiveRow.enforceReadonly),
          cwd,
          assistant: effectiveRow.assistant === true,
          directProvider: plan.directProvider,
        }),
        tokenFile: plan.tokenFile,
        epoch,
        bridgeToken: plan.bridgeTokenValue,
        proxyKey: plan.proxyKey,
        directProvider: plan.directProvider,
        running: false,
        pid: 0,
        seq: 0,
        model: effectiveRow.model || '',
        effort: effectiveRow.effort || '',
        policy: effectiveRow.policy || '',
        permissionMode: effectiveRow.permissionMode || 'default',
        memoryDir: effectiveRow.memoryDir || '',
        memoryInstructions: effectiveRow.memoryInstructions || '',
        context: effectiveRow.context ?? null,
        assistant: effectiveRow.assistant === true,
        isolated: effectiveRow.isolated === true,
        ui: new Map(),
        closed: false,
        recovered: true,
      }

      worker = await acquireState(state)

      // adopt the pool's canonical session object on a warm hit so
      // live.get(id) === worker.session after recovery.
      const warmReused = Boolean(worker?.session && worker.session !== state)
      if (warmReused) {
        const canonical = worker.session
        revokeEpochCredentials(row.id, epoch)
        removeTokenFile(plan.tokenFile)
        state = canonical
        state.worker = worker
        state.model = effectiveRow.model || ''
        state.effort = effectiveRow.effort || ''
        state.policy = effectiveRow.policy || ''
        state.permissionMode = effectiveRow.permissionMode || 'default'
        state.memoryDir = effectiveRow.memoryDir || ''
        state.memoryInstructions = effectiveRow.memoryInstructions || ''
        state.context = effectiveRow.context ?? null
        state.assistant = effectiveRow.assistant === true
        state.isolated = effectiveRow.isolated === true
        state.readonly = Boolean(effectiveRow.readonly || effectiveRow.enforceReadonly)
        state.enforceReadonly = Boolean(effectiveRow.enforceReadonly)
        if (state.client == null && worker?.acp) state.client = worker.acp
      }

      // fresh real workers must burn the epoch bootstrap file.
      const verifyBurn = !warmReused
        && (config.verifyBootstrapBurned === true || typeof deps.createPiRpcClient !== 'function')
      if (verifyBurn && existsSync(plan.tokenFile)) {
        removeTokenFile(plan.tokenFile)
        throw new RpcError('bootstrap credential file was not consumed by worker', 'start_failed')
      }

      // Async spawn window: close()/stop() may have won while the process was
      // starting. Never adopt the freshly created worker into a retired session.
      const stale = stopping
        || store.get(row.id)?.closed === true
        || state?.closed === true
        || generationOf(row.id) !== myGen
      if (stale) {
        throw new RpcError('conversation retired', 'conversation_retired')
      }

      const client = state.client
      const pid = Number(client?.pid)
      state.pid = Number.isSafeInteger(pid) ? pid : 0
      reportPid(row.id, client, plan.spec)

      // reject a native session id minted by Pi under a nonexistent
      // --session path rather than binding the row to the wrong JSONL.
      const nativeSessionId = client?.state?.sessionId
      if (typeof nativeSessionId === 'string' && nativeSessionId !== '' && nativeSessionId !== row.id) {
        throw new RpcError(`Pi native sessionId mismatch: expected ${row.id}, got ${nativeSessionId}`, 'bad_request')
      }

      const nativeSessionFile = client?.sessionFile || row.nativeSessionFile || ''
      const reportedInspection = store.inspectSessionFile(row.id, nativeSessionFile)
      const safeFile = reportedInspection.path || ''

      // the inspection/report await is another cancellation point;
      // re-prove retirement immediately before writing closed:false.
      if (
        stopping
        || store.get(row.id)?.closed === true
        || state?.closed === true
        || generationOf(row.id) !== myGen
      ) {
        throw new RpcError('conversation retired', 'conversation_retired')
      }

      // single atomic commit of the candidate config together with the
      // lifecycle fields. Every await/check above has passed and this call is
      // synchronous, so there is no await window between the final stale
      // proof and the commit. A failed attempt never reaches this write.
      store.update(row.id, {
        ...(hasCandidate ? candidatePatch : {}),
        closed: false,
        busy: false,
        nativeSessionFile: safeFile,
        nativeSessionDir: row.nativeSessionDir || store.sessionDir(row.id),
        nativeSessionFileError: undefined,
      })
      state.nativeSessionFile = safeFile
      if (hasCandidate) {
        state.readonly = Boolean(effectiveRow.readonly || effectiveRow.enforceReadonly)
        state.enforceReadonly = Boolean(effectiveRow.enforceReadonly)
      }
      unregisterPendingMeta(row.id, epoch)
      projector.prime(row.id)
      live.set(row.id, state)
      projector.bumpRev(row.id)
      rt.sessionsChanged?.(0)
      return state
    } catch (err) {
      // Every pre-commit failure (bad header, spawn plan, pool acquire
      // busy/start_failed, stale generation, safe-file resolution) must retire
      // the worker and reclaim this epoch's credentials and bootstrap file
      //.
      if (state) {
        await discardStateWorker(state)
      } else {
        revokeEpochCredentials(row.id, epoch)
        removeTokenFile(tokenFilePath)
      }
      if (!live.has(row.id) || (state && live.get(row.id) === state)) {
        live.delete(row.id)
        try { rt.assistantPid?.(row.id, 0) } catch {}
      }
      throw err instanceof RpcError ? err : new RpcError(`session recovery failed: ${err?.message || err}`, 'start_failed')
    } finally {
      if (worker) releaseWorker(worker)
      unregisterPendingMeta(row.id, epoch)
    }
  }

  async function ensureLive(id, { candidatePatch = null, myGen = null } = {}) {
    assertValidSessionId(id)
    assertNotStopping()
    const hasCandidate = Boolean(candidatePatch && Object.keys(candidatePatch).length > 0)
    const state = live.get(id)
    // a candidate rebuild must never take the healthy fast path; the
    // caller has either discarded an incompatible worker or the session is
    // already cold, and recoverSession spawns from the candidate config.
    if (!hasCandidate && isHealthyState(state)) return state
    if (recovering.has(id)) return recovering.get(id)
    const row = store.get(id)
    if (!row) throw new RpcError('session not found', 'not_found')
    if (row.closed) throw new RpcError('conversation retired', 'conversation_retired')
    if (state) {
      live.delete(id)
      if (state.worker && pool) {
        pool.discard(state.worker).catch(() => {})
      }
    }
    const gen = myGen ?? generationOf(id)
    const promise = recoverSession(row, {
      myGen: gen,
      candidatePatch: hasCandidate ? candidatePatch : null,
    })
    recovering.set(id, promise)
    try {
      return await promise
    } finally {
      recovering.delete(id)
    }
  }

  function launcherEntry() {
    const models = catalog()
    const defaultModel = config.defaultModel || models[0]?.id || ''
    return {
      name: launcherId,
      agent: COMPANION_AGENT,
      display_name: COMPANION_NAME,
      model: defaultModel,
      models,
      permission_modes: [...PERMISSION_MODES],
      prompt_optional: true,
    }
  }

  function rowToWire(row) {
    const s = live.get(row.id)
    const running = Boolean(s?.running || s?.client?.running)
    const wire = {
      session_id: row.id,
      title: row.title || projector.firstText(row.id) || basename(row.cwd || dataDir),
      cwd: row.cwd,
      status: row.closed ? 'offline' : running ? 'working' : 'idle',
      created_at: row.createdAt,
      updated_at: row.updatedAt,
      rev: projector.revOf(row.id) || s?.seq || 0,
      space_id: row.cwd || '',
      space_name: basename(row.cwd || '') || 'workspace',
      permission_mode: row.permissionMode,
      assistant: Boolean(row.assistant),
      readonly: Boolean(row.readonly),
      enforce_readonly: Boolean(row.enforceReadonly),
    }
    // runtime.check_idle only accepts compaction {state:'done'|'failed'} or an
    // absent field; an explicit {state:'idle'} makes every idle row look busy.
    if (row.compactionState === 'running' || row.compactionState === 'done' || row.compactionState === 'failed') {
      wire.compaction = { state: row.compactionState }
    }
    if (row.model) wire.model = row.model
    if (row.effort) wire.effort = row.effort
    if (row.policy) wire.policy = row.policy
    if (row.memoryDir) wire.memory_dir = row.memoryDir
    if (row.nativeSessionFile) wire.native_session_file = row.nativeSessionFile
    return wire
  }

  function listSessions() {
    return store.list().map(rowToWire)
  }

  function listHistory(params = {}) {
    const rows = store.list().map((r) => rowToWire(r))
    return rt.history(rows, params, {
      id: (r) => r.session_id,
      updatedAt: (r) => Date.parse(r.updated_at) || 0,
    })
  }

  async function models() {
    const models0 = catalog()
    if (typeof deps.buildLauncherModels === 'function') {
      return { agent: COMPANION_AGENT, models: deps.buildLauncherModels() }
    }
    return { agent: COMPANION_AGENT, models: models0 }
  }

  async function probeReadonly() {
    if (typeof deps.probeBwrap === 'function') return await deps.probeBwrap(config.bwrapBin)
    try {
      const env = await loadEnv()
      if (typeof env.probeBwrap === 'function') return await env.probeBwrap(config.bwrapBin)
    } catch (err) {
      if (deps.env) throw err
    }
    // No sandbox capability is available: enforcement must fail closed.
    return { ok: false, error: 'bwrap sandbox probe is unavailable' }
  }

  function normalizeMode(params) {
    const raw = params.permission_mode ?? params.mode ?? params.permissionMode
    if (raw === undefined || raw === null || raw === '') return undefined
    if (typeof raw !== 'string') throw new RpcError('permission_mode must be a string', 'bad_request')
    if (!PERMISSION_MODES.includes(raw)) {
      throw new RpcError(`unsupported permission mode: ${raw}`, 'unsupported')
    }
    return raw
  }

  async function start(params = {}, onEarlyId, startCtx) {
    if (!params || typeof params !== 'object') {
      throw new RpcError('session.start needs parameters', 'bad_request')
    }
    assertNotStopping()
    const signal = startCtx?.signal
    const throwIfAborted = () => {
      if (signal?.aborted) throw new RpcError('start cancelled', 'cancelled')
    }
    throwIfAborted()

    // Derive and validate the id BEFORE any directory/chmod/token/mount side
    // effect.
    // The node sends resume instead of session_id when continuing an existing
    // session. Lock that row so its permission and sandbox bindings still apply.
    const resuming = params.resume !== undefined
    if (resuming && params.session_id && params.session_id !== params.resume) {
      throw new RpcError('resume and session_id disagree', 'bad_request')
    }
    const id = resuming ? params.resume
      : (typeof params.session_id === 'string' && params.session_id ? params.session_id : randomId())
    assertValidSessionId(id)

    return withSessionLock(id, async () => {
      assertNotStopping()
      throwIfAborted()
      const myGen = generationOf(id)

      const explicitMode = normalizeMode(params)
      const planRequested = explicitMode === 'plan' || params.mode === 'plan'
        || params.permission_mode === 'plan'
      const enforceRequested = params.enforce_readonly === true || params.enforceReadonly === true
      const readonlyRequested = planRequested || enforceRequested
        || params.readonly === true || params.read_only === true

      if (enforceRequested) {
        const probe = await probeReadonly()
        throwIfAborted()
        if (!probe || probe.ok !== true) {
          throw new RpcError(
            `readonly enforcement unavailable: ${probe?.error || 'sandbox probe failed'}`,
            'readonly_unsupported',
          )
        }
      }
      throwIfAborted()

      const cat = catalog()
      const env = await safeEnv()
      // Always normalize, including an explicit embedded config.providerConfig;
      // never short-circuit the validation with `config.providerConfig || ...`.
      const providerConfig = await resolveProviderConfig()
      throwIfAborted()
      const existing = store.get(id)
      if (resuming && !existing) throw new RpcError('session not found', 'not_found')
      if (existing?.closed) {
        throw new RpcError('conversation retired; start a new session', 'conversation_retired')
      }
      const saved = resuming ? existing : undefined
      const cwd = typeof params.cwd === 'string' && params.cwd.trim()
        ? resolve(params.cwd)
        : resolve(saved?.cwd || config.cwd || process.cwd())
      const requestedModel = params.model || saved?.model || config.defaultModel
        || cat.find((m) => m?.default)?.id || cat[0]?.id || ''
      let modelSpec = requestedModel ? resolveModel(cat, requestedModel, env, providerConfig) : null
      if (params.model && !modelSpec) {
        throw new RpcError(`unknown model: ${params.model}`, 'bad_request')
      }
      if (requestedModel && !modelSpec) {
        modelSpec = { fullId: requestedModel, provider: '', modelId: requestedModel, efforts: [], defaultEffort: '' }
      }

      let effort = ''
      if (params.effort !== undefined && params.effort !== null && params.effort !== '') {
        if (typeof params.effort !== 'string') {
          throw new RpcError('effort must be a string', 'bad_request')
        }
        if (modelSpec?.efforts?.length && !modelSpec.efforts.includes(params.effort)) {
          throw new RpcError(
            `model ${modelSpec.fullId} does not support effort ${params.effort}`,
            'bad_request',
          )
        }
        effort = params.effort
      } else {
        effort = compatibleEffort(saved?.effort, modelSpec)
      }

      onEarlyId?.(id)

      // Single identity/normalization path shared with idle send.
      const identity = computeTurnIdentity(params, existing, config, dataDir)
      const { assistant, policy, memoryDir, memoryInstructions, context } = identity

      const epoch = nextWorkerEpoch()
      // contradictory permission combinations are rejected outright. A
      // readonly/enforce request (explicit or persisted) paired with an
      // explicit writable mode is unsupported; every other locked request is
      // forced onto plan instead of silently inheriting a writable mode.
      const lockedReadonly = readonlyRequested
        || existing?.readonly === true
        || enforceRequested
        || existing?.enforceReadonly === true
      const explicitWritable = explicitMode === 'default'
        || explicitMode === 'bypassPermissions'
      if (lockedReadonly && explicitWritable) {
        throw new RpcError('readonly session cannot use writable permission_mode', 'unsupported')
      }
      let permissionMode = explicitMode
        || (readonlyRequested ? 'plan' : (existing?.permissionMode || 'default'))
      if (lockedReadonly && !explicitMode) permissionMode = 'plan'
      const readonly = readonlyRequested || existing?.readonly === true
      const enforceReadonly = enforceRequested || existing?.enforceReadonly === true
      // start must reject a writable downgrade of a readonly session.
      validatePermissionTransition(existing, permissionMode)

      // Register authoritative metadata BEFORE any worker acquisition so
      // concurrent bridge calls during the spawn window cannot default to
      // assistant:true or treat the session as unknown. The epoch tags
      // the exact generation and committed:false blocks tool execution until
      // the store commit lands.
      const meta = {
        id,
        epoch,
        assistant,
        isolated: identity.isolated === true,
        readonly,
        enforceReadonly,
        permissionMode,
        policy,
        memoryDir,
        memoryInstructions,
        context,
        closed: false,
        committed: false,
      }
      registerPendingMeta(meta)

      const agentDir = join(dataDir, 'agents', id)
      const tokenFilePath = join(agentDir, `.bridge-token.${epoch}`)
      let state = null
      let worker = null
      let oldState = null
      let priorPreserved = false
      let adoptedHealthy = false
      let adoptedSnapshot = null
      // A: once a hot-reused worker has received model/effort RPCs
      // whose outcome is uncertain or whose rollback failed, or the post-RPC
      // durable commit failed, its in-process config can no longer be trusted to
      // match the last committed row. The outer catch must retire it instead of
      // keeping the canonical warm slot.
      let workerTainted = false

      // every await boundary in the spawn/commit/send window must
      // re-prove the generation is still current. close() publishes a closed
      // tombstone and bumps the generation BEFORE taking the lock, so this
      // fires even when close is queued behind the start chain.
      const assertStillActive = () => {
        if (
          stopping
          || store.get(id)?.closed === true
          || state?.closed === true
          || generationOf(id) !== myGen
        ) {
          throw new RpcError('conversation retired', 'conversation_retired')
        }
        if (signal?.aborted) throw new RpcError('start cancelled', 'cancelled')
      }

      try {
        // a running session cannot be hot-restarted. Restarting into a
        // detached state object while the pool still tracks the canonical
        // worker session split-brains the busy predicate and the live map.
        oldState = live.get(id)
        // A healthy prior worker is preserved unless the immutable binding is
        // incompatible and it must be torn down first. Record this BEFORE
        // any rejection so a busy restart can never evict the live slot in the
        // catch path.
        priorPreserved = isHealthyState(oldState)
        if (isHealthyState(oldState) && poolBusy(oldState)) {
          throw new RpcError('session busy: cannot restart while running', 'busy', { delivered: 'none' })
        }
        // an incompatible binding must never reuse the live worker. Stop and
        // fully retire the old process first, then build the new spec. The
        // candidate sandboxed flag is predicted from the same probe the env spec
        // builder uses, so soft-readonly sessions under bwrap compare equal and
        // are not needlessly rebuilt.
        const predictedSandboxed = await predictSandboxed(readonly, enforceReadonly)
        // predictSandboxed awaits the bwrap probe; close() can land while
        // that await is in flight, so re-prove the generation before building
        // the spawn spec to ensure a retired conversation never spawns a worker.
        assertStillActive()
        throwIfAborted()
        const candidateBinding = makeBinding({
          sandboxed: predictedSandboxed,
          readonly,
          enforceReadonly,
          cwd,
          assistant,
          directProvider: proxyEnabled() ? '' : (modelSpec?.provider || ''),
        })
        if (isHealthyState(oldState) && !bindingCompatible(oldState.binding, candidateBinding)) {
          await discardStateWorker(oldState)
          live.delete(id)
          priorPreserved = false
          projector.clearStreams(id)
        }
        throwIfAborted()

        // classify the native session file BEFORE spawning Pi. An
        // illegal state (symlink/escape/EACCES/budget overflow/bad header)
        // throws bad_request here with zero spawns. Only a PERSISTED, header-
        // bound file may be passed via --session <realpath>; a not-yet-created
        // prospective file (empty cold session) must instead make sandbox add
        // --session-id <id>, because a nonexistent --session path makes real Pi
        // mint a random session id.
        const rawSessionFile = existing?.nativeSessionFile || ''
        const inspectedSession = store.inspectSessionFile(id, rawSessionFile)
        throwIfAborted()
        // empty/--session-id launches must not rediscover an
        // illegal or persisted jsonl left in sessions/<id>/. Zero-byte files
        // are allowed (Pi findById skips them); anything else throws
        // bad_request before buildSpawnForSession and any spawn.
        if (inspectedSession.persisted !== true) {
          store.assertSessionDirCleanForCreate(id)
        }

        const nativeSessionDir = store.sessionDir(id)
        const modelFullId = modelSpec?.fullId || requestedModel
        const plan = await buildSpawnForSession({
          id,
          cwd,
          modelFullId,
          effort,
          permissionMode,
          readonly,
          enforceReadonly,
          sessionFile: inspectedSession.persisted === true ? inspectedSession.path : '',
          memoryDir,
          assistant,
          epoch,
        })
        throwIfAborted()
        const spec = plan.spec

        state = {
          id,
          client: null,
          worker: null,
          spec,
          binding: makeBinding({
            sandboxed: spec?.sandboxed === true,
            readonly,
            enforceReadonly,
            cwd,
            assistant,
            directProvider: plan.directProvider,
          }),
          tokenFile: plan.tokenFile,
          epoch,
          bridgeToken: plan.bridgeTokenValue,
          proxyKey: plan.proxyKey,
          directProvider: plan.directProvider,
          running: false,
          pid: 0,
          seq: 0,
          policy,
          permissionMode,
          memoryDir,
          memoryInstructions,
          context,
          assistant,
          isolated: identity.isolated === true,
          ui: new Map(),
          closed: false,
        }

        try {
          worker = await acquireState(state)
        } catch (err) {
          if (err instanceof RpcError && err.code === 'busy') throw err
          if (err?.code === 'readonly_unsupported') {
            throw new RpcError(err.message || 'readonly unsupported', 'readonly_unsupported')
          }
          throw new RpcError(`failed to start pi process: ${err?.message || err}`, 'start_failed')
        }

        // The pool's warm path returns the worker bound to the canonical
        // previous session object. Adopt THAT object in place so
        // live.get(id) === worker.session and the pool busy predicate and the
        // live map can never diverge. The freshly issued attempt epoch is
        // unused and must be revoked together with its one-shot token file
        // rather than accumulated.
        const warmReused = Boolean(worker?.session && worker.session !== state)
        if (warmReused) {
          const canonical = worker.session
          revokeEpochCredentials(id, epoch)
          removeTokenFile(plan.tokenFile)
          adoptedSnapshot = {
            policy: canonical.policy,
            permissionMode: canonical.permissionMode,
            memoryDir: canonical.memoryDir,
            memoryInstructions: canonical.memoryInstructions,
            context: canonical.context,
            assistant: canonical.assistant,
            isolated: canonical.isolated,
            readonly: canonical.readonly,
            enforceReadonly: canonical.enforceReadonly,
          }
          state = canonical
          state.worker = worker
          adoptedHealthy = isHealthyState(state)
          // the requested policy/identity fields are NOT published
          // onto the canonical object here. They are synced only after the
          // durable store.commit below succeeds, so a commit failure on a
          // permission/context-only warm start (no model RPC, worker kept via
          // keepCanonical) cannot leave live state ahead of the index.
          if (state.client == null && worker?.acp) state.client = worker.acp
        }

        // a freshly spawned real worker must have consumed (burned)
        // its per-epoch bootstrap file by the time client.start() resolves.
        // A leftover file means the worker never read the credential: refuse
        // the start and tear this generation down. Injected fake clients do
        // not burn files unless the test explicitly opts in.
        const verifyBurn = !warmReused
          && (config.verifyBootstrapBurned === true || typeof deps.createPiRpcClient !== 'function')
        if (verifyBurn && existsSync(plan.tokenFile)) {
          removeTokenFile(plan.tokenFile)
          throw new RpcError('bootstrap credential file was not consumed by worker', 'start_failed')
        }

        // The acquire/warm-adopt await window can overlap
        // stop()/close(). Never resurrect a retired generation.
        assertStillActive()

        const client = state.client
        if (!client) {
          throw new RpcError('failed to start pi process: client was not created', 'start_failed')
        }
        const pid = Number(client.pid)
        state.pid = Number.isSafeInteger(pid) ? pid : 0
        reportPid(id, client, spec)

        // a warm-reused process keeps its old model/effort. Apply the new
        // target over RPC and verify success before persisting; on failure roll
        // the client back and never write the phantom model to the store.
        const modelChanged = Boolean(modelFullId) && modelFullId !== (existing?.model || '')
        const effortChanged = effort !== (existing?.effort || '')
        if (warmReused && (modelChanged || effortChanged)) {
          // Mark the worker tainted BEFORE the first switch RPC. The
          // flag stays true through the forward RPCs, the activity re-proof,
          // the nativeSessionId check, the post-switch history re-inspection
          // and the durable commit. It is cleared only on a fully confirmed
          // clean rollback or after the index commit succeeds. Any exception
          // in between therefore makes the outer catch discard this worker.
          workerTainted = true
          const prevModel = existing?.model || ''
          const prevEffort = existing?.effort || ''
          const { provider: nextProvider, modelId: nextModelId } = splitModel(modelFullId)
          try {
            await client.setModel(nextProvider, nextModelId)
            // close can land while setModel is in flight.
            // Never issue the follow-up setThinkingLevel into a retired process.
            assertStillActive()
            await client.setThinkingLevel(effort)
            assertStillActive()
          } catch (switchErr) {
            // cancellation thrown by the forward RPC wins immediately.
            if (switchErr?.code === 'cancelled') {
              throw switchErr instanceof RpcError
                ? switchErr
                : new RpcError('start cancelled', 'cancelled')
            }
            // re-prove activity before any rollback RPC. A close that
            // landed after the forward failure means zero rollback calls.
            assertStillActive()
            // if retirement/cancellation won during the switch, do NOT send
            // any rollback RPC to the closed/retired process and do not mutate
            // the canonical snapshot; surface the terminal error directly.
            const retiredDuringSwitch = stopping
              || store.get(id)?.closed === true
              || state?.closed === true
              || generationOf(id) !== myGen
            const cancelledDuringSwitch = signal?.aborted === true
            if (retiredDuringSwitch || cancelledDuringSwitch) {
              if (cancelledDuringSwitch && !retiredDuringSwitch) {
                throw new RpcError('start cancelled', 'cancelled')
              }
              throw new RpcError('conversation retired', 'conversation_retired')
            }
            if (!isCleanSwitchRejection(switchErr)) {
              // timeout/abort/write/closed/unknown outcomes leave the
              // old process's model indeterminate (a late command may still
              // land). Never trust an in-place rollback: taint the worker so
              // the outer catch revokes its epoch credentials and discards it.
              workerTainted = true
              if (adoptedSnapshot && state) {
                Object.assign(state, adoptedSnapshot)
              }
              if (switchErr instanceof RpcError) throw switchErr
              throw new RpcError(switchErr?.message || 'model switch failed', switchErr?.code || 'mode_switch_failed')
            }
            // every rollback instruction is fenced before and after its
            // await. A close landing while the rollback setModel is in flight
            // aborts before setThinkingLevel and the terminal error propagates
            // instead of being swallowed by the rollback log.
            let rollbackComplete = true
            try {
              if (prevModel) {
                assertStillActive()
                const rollback = splitModel(prevModel)
                await client.setModel(rollback.provider, rollback.modelId)
                assertStillActive()
              }
              if (prevEffort) {
                assertStillActive()
                await client.setThinkingLevel(prevEffort)
                assertStillActive()
              }
            } catch (rollbackErr) {
              if (
                rollbackErr?.code === 'conversation_retired'
                || rollbackErr?.code === 'cancelled'
                || stopping
                || store.get(id)?.closed === true
                || state?.closed === true
                || generationOf(id) !== myGen
                || signal?.aborted === true
              ) {
                assertStillActive()
                throw rollbackErr
              }
              // a failed rollback cannot prove the process is back on
              // the last committed config. Taint it; the outer catch discards
              // the worker and revokes this generation's credentials.
              rollbackComplete = false
              workerTainted = true
              log(`pi-companion: start model rollback failed: ${rollbackErr?.message || rollbackErr}`)
            }
            assertStillActive()
            // clear point (a): clean rejection plus EVERY rollback RPC
            // succeeded and the generation is still active. Only now is the
            // canonical worker proven to match the committed row again.
            if (rollbackComplete) workerTainted = false
            // The healthy worker stays live with its old model only when the
            // rollback fully succeeded; roll the synced identity/policy fields
            // back to the adopted snapshot so the canonical object matches the
            // committed row.
            if (adoptedSnapshot && state) {
              Object.assign(state, adoptedSnapshot)
            }
            if (switchErr instanceof RpcError) throw switchErr
            throw new RpcError(switchErr?.message || 'model switch failed', switchErr?.code || 'mode_switch_failed')
          }
        }

        // Model/effort RPCs are await points; a close
        // landing during them must abort before the store commit writes
        // closed:false over the retirement tombstone.
        assertStillActive()

        // the native session id reported by Pi must be the id we launched
        // with. A nonexistent --session path makes real Pi mint a random id;
        // accepting it would bind the companion session to the wrong JSONL.
        // Fake/injected clients may omit state entirely.
        const nativeSessionId = client?.state?.sessionId
        if (typeof nativeSessionId === 'string' && nativeSessionId !== '' && nativeSessionId !== id) {
          throw new RpcError(`Pi native sessionId mismatch: expected ${id}, got ${nativeSessionId}`, 'bad_request')
        }

        // Re-classify the path Pi actually reported (its get_state sessionFile)
        // before committing it. Pending paths are stored as the prospective
        // canonical location; persisted paths are the validated realpath.
        const nativeSessionFile = client.sessionFile || existing?.nativeSessionFile || ''
        const reportedInspection = store.inspectSessionFile(id, nativeSessionFile)
        const safeNativeFile = reportedInspection.path || ''
        const patch = {
          cwd,
          title: params.title || existing?.title || '',
          model: modelFullId,
          effort,
          permissionMode,
          assistant,
          isolated: identity.isolated === true,
          readonly,
          enforceReadonly,
          policy,
          context,
          memoryDir,
          memoryInstructions,
          closed: false,
          nativeSessionDir,
          nativeSessionFile: safeNativeFile,
          nativeSessionFileError: undefined,
          compactionState: 'idle',
          busy: false,
        }
        let row
        try {
          row = existing ? store.update(id, patch) : store.create({ id, ...patch })
          // clear point (b): the durable index now matches the process
          // config, so the hot worker is safe to keep. This is the only other
          // place workerTainted may be cleared.
          workerTainted = false
        } catch (commitErr) {
          // the hot process already accepted the model/effort RPCs while
          // the durable index commit failed. Its in-process config has diverged
          // from the last committed row; taint it so the outer catch reclaims
          // the process and its epoch credentials instead of keeping a split
          // warm slot. A permission/policy-only patch never touched the process,
          // so the worker stays valid (workerTainted is still false there).
          if (warmReused && (modelChanged || effortChanged)) workerTainted = true
          throw commitErr
        }
        state.nativeSessionFile = safeNativeFile
        // publish policy/identity fields onto the canonical live
        // object only after the index commit is durable. On commit failure
        // the original values stay on state and the kept warm worker never
        // diverges from store.get(id).
        if (warmReused) {
          state.policy = policy
          state.permissionMode = permissionMode
          state.memoryDir = memoryDir
          state.memoryInstructions = memoryInstructions
          state.context = context
          state.assistant = assistant
          state.isolated = identity.isolated === true
          state.readonly = readonly
          state.enforceReadonly = enforceReadonly
        }

        // Store is now authoritative; drop exactly this epoch's pending meta.
        unregisterPendingMeta(id, epoch)
        live.set(id, state)
        projector.prime(id)
        projector.bumpRev(id)
        rt.sessionsChanged?.(0)

        const initialText = typeof params.prompt === 'string' ? params.prompt
          : (typeof params.text === 'string' ? params.text : '')
        const initialImages = normalizeImages(params.images)
        if (initialText.trim() || initialImages.length > 0) {
          // Close can land in the commit/prime window
          // right before the first prompt.
          assertStillActive()
          await performSend(
            { session_id: id, text: initialText, images: initialImages },
            { holdLease: false, signal, skipIdentityRecompute: true },
          )
          // Re-check after the prompt round-trip. The
          // parent start request may also have been cancelled while the first
          // prompt was in flight: never report success.
          assertStillActive()
        }

        return { session: rowToWire(row) }
      } catch (err) {
        const cancelled = signal?.aborted === true || err?.code === 'cancelled'
        const retired = err?.code === 'conversation_retired'
        // a durable closed tombstone (or a retirement error) means
        // close() already won; the canonical worker must be torn down and the
        // closed:true row must never be overwritten with a resurrected state.
        const closedByClose = store.get(id)?.closed === true
        if (cancelled && state?.client) {
          try { await state.client.abort?.() } catch {}
        }

        // a warm-adopted canonical worker IS the pre-existing healthy
        // session. Ordinary failures (model switch clean rejection with a
        // successful rollback, bootstrap burn, first prompt) keep it intact;
        // only explicit retirement/cancellation/close or a tainted worker
        // (uncertain switch / failed rollback / failed post-RPC commit) tears
        // it down.
        const keepCanonical = adoptedHealthy
          && state === oldState
          && !workerTainted
          && !retired
          && !closedByClose
          && !cancelled
        if (keepCanonical) {
          try { store.setBusy(id, false) } catch {}
          if (err instanceof RpcError) throw err
          throw new RpcError(`failed to start pi process: ${err?.message || err}`, 'start_failed')
        }

        if (state) {
          // invariant 1: release the pool lease first (and drop the
          // local reference so the finally does not release twice), then let
          // discardStateWorker retire the process and revoke this epoch's
          // bridge token + proxy key.
          if (worker) {
            releaseWorker(worker)
            worker = null
          }
          await discardStateWorker(state)
        } else {
          revokeEpochCredentials(id, epoch)
          removeTokenFile(tokenFilePath)
        }
        // Before warm adoption failed, the preserved old live slot belongs to
        // the untouched prior worker: reclaim only this attempt's epoch/token
        // and never evict the slot or zero its pid.
        const preserveOldLive = priorPreserved && state !== oldState
        if (!preserveOldLive) {
          live.delete(id)
          try { rt.assistantPid?.(id, 0) } catch {}
        }
        try { store.setBusy(id, false) } catch {}
        if (cancelled) throw new RpcError('start cancelled', 'cancelled')
        throw err instanceof RpcError
          ? err
          : new RpcError(`failed to start pi process: ${err?.message || err}`, 'start_failed')
      } finally {
        if (worker) releaseWorker(worker)
        unregisterPendingMeta(id, epoch)
      }
    })
  }

  // Core send path. Callers that already hold the per-session lock (start's
  // first prompt) pass `locked: true`. Otherwise send() wraps it in the lock.
  async function performSend(params = {}, { holdLease = true, signal, skipIdentityRecompute = false } = {}) {
    const id = params.session_id
    const row = store.get(id)
    if (!row) throw new RpcError('session not found', 'not_found')
    if (row.closed) throw new RpcError('conversation retired', 'conversation_retired')
    // capture the generation before the first await so a close
    // that bumps the epoch is detectable at every later instruction fence.
    const genAtEntry = generationOf(id)
    const isRetired = () => stopping
      || store.get(id)?.closed === true
      || live.get(id)?.closed === true
      || generationOf(id) !== genAtEntry
    const assertSendActive = () => {
      if (isRetired()) throw new RpcError('conversation retired', 'conversation_retired')
    }

    const text = typeof params.text === 'string' ? params.text
      : (typeof params.message === 'string' ? params.message : '')
    const images = normalizeImages(params.images)
    if (!text.trim() && images.length === 0) {
      throw new RpcError('empty message', 'bad_request')
    }

    let state = await ensureLive(id)
    // ensureLive may have spawned/rebuilt the process across an await window;
    // a close landing there must stop before mode/patch persistence.
    assertSendActive()
    let client = state.client
    const running = Boolean(state.running || client?.running)

    const rawMode = params.permission_mode ?? params.mode ?? params.permissionMode
    const wantedMode = (rawMode === undefined || rawMode === null || rawMode === '')
      ? undefined
      : normalizeMode({ permission_mode: rawMode })
    // close the session.send permission_mode downgrade hole.
    if (wantedMode) validatePermissionTransition(row, wantedMode)

    const hasPolicyOverride = ['supervision_instructions', 'supervision_policy', 'policy']
      .some((key) => typeof params[key] === 'string')
    // start's first send already normalized/persisted identity from the same
    // params; skip recomputation so normalized identity isn't re-derived from
    // a partial send payload.
    const identity = skipIdentityRecompute
      ? {
        assistant: row.assistant === true,
        isolated: row.isolated === true,
        policy: row.policy || '',
        memoryDir: row.memoryDir || '',
        memoryInstructions: row.memoryInstructions || '',
        context: row.context ?? null,
      }
      : computeTurnIdentity(params, row, config, dataDir)
    const wantedPolicy = hasPolicyOverride ? identity.policy : undefined

    if (running) {
      if (wantedMode !== undefined && wantedMode !== '' && wantedMode !== row.permissionMode) {
        throw new RpcError('session busy: mode cannot change while running', 'busy', { delivered: 'none' })
      }
      if (wantedPolicy !== undefined && wantedPolicy !== row.policy) {
        throw new RpcError('session busy: policy cannot change while running', 'busy', { delivered: 'none' })
      }
      // identity/isolation/memory/context are part of the immutable
      // worker binding. A busy steer must never silently cross that boundary;
      // reject before touching client.steer().
      const identityChangedWhileRunning = identity.assistant !== (row.assistant === true)
        || Boolean(identity.isolated) !== Boolean(row.isolated)
        || identity.memoryDir !== (row.memoryDir || '')
        || identity.memoryInstructions !== (row.memoryInstructions || '')
        || identity.context !== (row.context ?? null)
      if (identityChangedWhileRunning) {
        throw new RpcError(
          'session busy: identity or isolation cannot change while running',
          'busy',
          { delivered: 'none' },
        )
      }
      const lease = holdLease ? await acquireState(state) : null
      try {
        // close() can land while a busy steer is waiting on the lease;
        // never deliver a steer into a retired/closed conversation.
        // Generation drift counts too (close bumps the epoch before the lock).
        assertSendActive()
        await client?.steer?.(text, images)
      } finally {
        if (lease) releaseWorker(lease)
      }
      return { queued: true }
    }

    // Idle: persist mode/identity overrides before dispatching the prompt.
    // start's first send already persisted the normalized identity/mode, so it
    // skips this block entirely.
    const patch = {}
    if (!skipIdentityRecompute) {
      if (wantedPolicy !== undefined && wantedPolicy !== row.policy) patch.policy = wantedPolicy
      let nextMode = row.permissionMode
      if (wantedMode !== undefined && wantedMode !== '' && wantedMode !== row.permissionMode) {
        nextMode = wantedMode
        patch.permissionMode = nextMode
        if (nextMode === 'plan') patch.readonly = true
        if ((nextMode === 'default' || nextMode === 'bypassPermissions')) {
          // re-check the persisted lock immediately before clearing
          // readonly; a lock flipped concurrently must never be downgraded.
          if (row.readonly === true || row.enforceReadonly === true) {
            throw new RpcError('readonly session cannot be upgraded to writable mode', 'unsupported')
          }
          patch.readonly = false
        }
      }

      // every identity field supplied on this send is normalized through the
      // same function as start and persisted immediately when it changed.
      if (identity.assistant !== (row.assistant === true)) patch.assistant = identity.assistant
      if (Boolean(identity.isolated) !== Boolean(row.isolated)) patch.isolated = identity.isolated
      if (identity.memoryDir !== (row.memoryDir || '')) patch.memoryDir = identity.memoryDir
      if (identity.memoryInstructions !== (row.memoryInstructions || '')) {
        patch.memoryInstructions = identity.memoryInstructions
      }
      if (identity.context !== (row.context ?? null)) patch.context = identity.context
    }

    const bindingChanged = patch.assistant !== undefined
      || patch.isolated !== undefined
      || patch.readonly !== undefined
      || (patch.permissionMode !== undefined && patch.permissionMode === 'plan')

    // re-check immediately before the deferred patch is
    // persisted; identity/mode computation is synchronous but the earlier
    // ensureLive await already crossed one window.
    assertSendActive()
    if (Object.keys(patch).length) {
      const syncStatePatch = () => {
        if (patch.policy !== undefined) state.policy = patch.policy
        if (patch.permissionMode) state.permissionMode = patch.permissionMode
        if (patch.assistant !== undefined) state.assistant = patch.assistant
        if (patch.isolated !== undefined) state.isolated = patch.isolated
        if (patch.memoryDir !== undefined) state.memoryDir = patch.memoryDir
        if (patch.memoryInstructions !== undefined) state.memoryInstructions = patch.memoryInstructions
        if (patch.context !== undefined) state.context = patch.context
        if (patch.readonly !== undefined) state.readonly = patch.readonly
      }

      if (bindingChanged) {
        // evaluate the desired binding from the in-memory merged row
        // BEFORE any durable write. An incompatible binding rebuilds from the
        // candidate patch inside ensureLive/recoverSession, which commits the
        // patch atomically only after the new handshake and all stale checks
        // pass. A failed rebuild therefore leaves the old row (and any
        // pre-existing readonly lock) untouched.
        const candidateRow = { ...row, ...patch }
        const desiredSandboxed = await predictSandboxed(
          candidateRow.readonly === true,
          candidateRow.enforceReadonly === true,
        )
        assertSendActive()
        const desiredBinding = makeBinding({
          sandboxed: desiredSandboxed,
          readonly: candidateRow.readonly === true,
          enforceReadonly: candidateRow.enforceReadonly === true,
          cwd: candidateRow.cwd || row.cwd || '',
          assistant: candidateRow.assistant === true,
          // A prompt never changes the selected provider; keep the worker's
          // direct-mode provider so only the fields that actually changed
          // drive the rebuild decision.
          directProvider: state.binding?.directProvider || '',
        })
        if (!bindingCompatible(state.binding, desiredBinding)) {
          await discardStateWorker(state)
          live.delete(id)
          assertSendActive()
          projector.clearStreams(id)
          state = await ensureLive(id, { candidatePatch: patch, myGen: genAtEntry })
          assertSendActive()
          client = state.client
        } else {
          assertSendActive()
          store.update(id, patch)
          syncStatePatch()
        }
      } else {
        store.update(id, patch)
        syncStatePatch()
      }
      projector.bumpRev(id)
      rt.sessionsChanged?.(0)
    }

    const lease = holdLease ? await acquireState(state) : null
    // The pool may queue this acquire behind another session's slow create;
    // a close during that queue wait must block prompt() entirely.
    assertSendActive()
    state.running = true
    try {
      store.setBusy(id, true)
    } catch {}
    try {
      // a close can land during lease acquisition or the mode
      // patch awaits. Never dispatch prompt() to a retired worker.
      // generation drift is retirement too.
      assertSendActive()
      const outcome = await client?.prompt?.(text, { images, signal })
      if (outcome && typeof outcome === 'object' && outcome.disposition === 'handled') {
        state.running = false
        state.client && (state.client.running = false)
        try { store.setBusy(id, false) } catch {}
        projector.bumpRev(id)
      }
      return outcome
    } catch (err) {
      state.running = false
      if (state.client) state.client.running = false
      try { store.setBusy(id, false) } catch {}
      throw err instanceof RpcError ? err : new RpcError(err?.message || 'prompt failed', 'prompt_failed')
    } finally {
      if (lease) releaseWorker(lease)
    }
  }

  async function send(params = {}) {
    const id = params.session_id
    assertValidSessionId(id)
    assertNotStopping()
    return withSessionLock(id, () => performSend(params))
  }

  function settleCompactionFailed(id, errText = 'process_exited') {
    const row = store.get(id)
    if (!row || row.compactionState !== 'running') return false
    try { store.update(id, { compactionState: 'failed' }) } catch {}
    try { rt?.compactionSettled?.(id, errText || 'compaction aborted') } catch {}
    try { rt?.sessionsChanged?.(0) } catch {}
    return true
  }

  async function interrupt(params = {}) {
    const id = params.session_id
    assertValidSessionId(id)
    const state = live.get(id)
    if (!state?.client) return { settled: true }
    try {
      await state.client.abort?.()
    } catch (err) {
      // Never report a successful settle when the abort RPC itself failed.
      throw err instanceof RpcError
        ? err
        : new RpcError(err?.message || 'abort failed', 'interrupt_failed')
    }
    return { settled: true }
  }

  async function close(params = {}) {
    const id = params.session_id
    assertValidSessionId(id)
    // Bump the generation FIRST so every in-flight spawn/send/modes/start
    // operation immediately observes the retirement, even before the lock is
    // acquired and even if the tombstone write fails.
    bumpGeneration(id)

    // Persist the closed marker. A disk failure (ENOSPC/EACCES/...) is captured
    // and MUST NOT short-circuit the credential/process cleanup below; it is
    // rethrown only after the lock-protected teardown completes.
    let persistErr = null
    try {
      if (store.get(id)) {
        store.update(id, { closed: true, busy: false })
      } else {
        store.create({ id, closed: true, busy: false })
      }
    } catch (err) {
      persistErr = err
    }

    // Publish terminal state on the live object and revoke EVERY generation's
    // credentials immediately, regardless of the persist outcome.
    const immediate = live.get(id)
    if (immediate) immediate.closed = true
    revokeSessionCredentials(id)
    rt.sessionsChanged?.(0)

    await withSessionLock(id, async () => {
      const state = live.get(id)
      if (state) {
        if (store.get(id)?.compactionState === 'running' || state.compactionState === 'running') {
          settleCompactionFailed(id, 'session_closed')
        }
        state.closed = true
        try { await state.client?.abort?.() } catch {}
        await discardStateWorker(state)
        live.delete(id)
        try { rt.assistantPid?.(id, 0) } catch {}
      } else if (store.get(id)?.compactionState === 'running') {
        settleCompactionFailed(id, 'session_closed')
      }
      // Revoke again inside the lock: a generation that published between the
      // pre-lock revocation and this point is covered too.
      revokeSessionCredentials(id)
      // the worker may have exited without burning its token (or an
      // older epoch file may linger). Sweep every per-epoch bootstrap name for
      // this agent after teardown; ENOENT is ignored inside the helper.
      sweepBootstrapFiles(id)
      // Close is terminal: drop the pushed baseline too so a later same-id
      // start begins a fresh branch view.
      projector.reset(id)
      const row = store.get(id)
      if (!persistErr && row && (row.closed !== true || row.busy !== false)) {
        try {
          store.update(id, { closed: true, busy: false })
        } catch (err) {
          persistErr = err
        }
      }
      rt.sessionsChanged?.(0)
    })

    if (persistErr) throw persistErr
    return {}
  }

  async function rename(params = {}) {
    const id = params.session_id
    assertValidSessionId(id)
    assertNotStopping()
    const title = typeof params.title === 'string' ? params.title : params.name
    if (!title || !title.trim()) throw new RpcError('title is required', 'bad_request')
    const clean = title.trim()
    // (c): serialize with lifecycle ops so a close racing rename
    // publishes its tombstone/generation first; never call the process RPC on
    // a retired conversation.
    return withSessionLock(id, async () => {
      const row = store.get(id)
      if (!row) throw new RpcError('session not found', 'not_found')
      if (row.closed) throw new RpcError('conversation retired', 'conversation_retired')
      store.update(id, { title: clean })
      const state = live.get(id)
      if (state?.client?.setSessionName) {
        if (stopping || store.get(id)?.closed === true || state.closed === true) {
          throw new RpcError('conversation retired', 'conversation_retired')
        }
        try {
          await state.client.setSessionName(clean)
        } catch (err) {
          throw err instanceof RpcError
            ? err
            : new RpcError(err?.message || 'rename failed', 'rename_failed')
        }
      }
      rt.sessionsChanged?.(0)
      return {}
    })
  }

  async function modes(params = {}) {
    const id = params.session_id
    assertValidSessionId(id)
    assertNotStopping()
    return withSessionLock(id, () => modesLocked(params))
  }

  async function modesLocked(params = {}) {
    const id = params.session_id
    const row = store.get(id)
    if (!row) throw new RpcError('session not found', 'not_found')
    if (row.closed) throw new RpcError('conversation retired', 'conversation_retired')
    // close() bumps the generation and writes the closed tombstone before
    // taking the session lock; remember the entry generation so the
    // post-probe await can detect that race even though close's locked body is
    // still queued behind this modesLocked run.
    const genAtEntry = generationOf(id)
    // every await boundary re-proves the session is still the
    // active generation. A close landing in any wait window flips the tombstone
    // and bumps the generation before its lock body runs.
    const isRetired = () => stopping
      || store.get(id)?.closed === true
      || live.get(id)?.closed === true
      || generationOf(id) !== genAtEntry
    const assertModesActive = () => {
      if (isRetired()) throw new RpcError('conversation retired', 'conversation_retired')
    }

    const cat = catalog()
    const env = await safeEnv()
    assertModesActive()
    // start() and modes() share one asynchronous config resolver so an
    // injected buildProviderConfig returning a Promise is awaited here too.
    const providerConfig = await resolveProviderConfig()
    // The await may span a close()/generation bump; re-prove before resolving
    // the requested model against this configuration.
    assertModesActive()

    // Capture the real previous mode BEFORE any store mutation so modeSet
    // reports the genuine before/after pair.
    const prevMode = row.permissionMode
    const prevModel = row.model
    const prevEffort = row.effort || ''
    const nextMode = normalizeMode(params)
    let modeChanged = false
    // whenever a mode is supplied it must pass the transition guard,
    // including a repeat of the current mode; the guard is never nested inside
    // the changed-equality check.
    if (nextMode) {
      validatePermissionTransition(row, nextMode)
      if (nextMode !== prevMode) modeChanged = true
    }

    const nextModelRaw = params.model !== undefined && params.model !== '' ? params.model : undefined
    const nextEffortRaw = params.effort !== undefined && params.effort !== '' ? params.effort : undefined

    let newModelSpec = null
    if (nextModelRaw) {
      newModelSpec = resolveModel(cat, nextModelRaw, env, providerConfig)
      if (!newModelSpec) throw new RpcError(`unknown model: ${nextModelRaw}`, 'bad_request')
    }
    const effectiveSpec = newModelSpec || resolveModel(cat, row.model, env, providerConfig)

    let resolvedEffort
    if (nextEffortRaw !== undefined) {
      if (effectiveSpec?.efforts?.length && !effectiveSpec.efforts.includes(nextEffortRaw)) {
        throw new RpcError(
          `model ${effectiveSpec.fullId} does not support effort ${nextEffortRaw}`,
          'bad_request',
        )
      }
      resolvedEffort = nextEffortRaw
    } else if (nextModelRaw) {
      // Model switched without an explicit effort: keep the old effort only if
      // the new model supports it; otherwise reset to the model default/empty.
      resolvedEffort = compatibleEffort(row.effort, effectiveSpec)
    }

    const patch = {}
    if (nextModelRaw) patch.model = newModelSpec.fullId
    if (resolvedEffort !== undefined) patch.effort = resolvedEffort
    if (nextMode) {
      patch.permissionMode = nextMode
      if (nextMode === 'plan') patch.readonly = true
      if (nextMode === 'default' || nextMode === 'bypassPermissions') {
        // never clear a persisted readonly/enforce lock on the way to a
        // writable mode, even when the mode equals the previous one.
        if (row.readonly === true || row.enforceReadonly === true) {
          throw new RpcError('readonly session cannot be upgraded to writable mode', 'unsupported')
        }
        patch.readonly = false
      }
    }

    // A writable -> readonly/plan flip changes the immutable process binding.
    // The warm worker must be retired and rebuilt from the new row spec rather
    // than reused with stale permissions. Compare against the real predicted
    // sandboxed flag so an already-bwrap'd plan session is not rebuilt again.
    const desiredReadonly = patch.readonly !== undefined ? patch.readonly : Boolean(row.readonly)
    const desiredEnforce = row.enforceReadonly === true
    const candidateSandboxed = await predictSandboxed(desiredReadonly, desiredEnforce)
    // the sandbox probe is an await boundary; a close landing during it
    // must stop before any store write or process instruction.
    assertModesActive()
    const currentState = live.get(id)
    // The provider is part of the immutable binding in direct mode: an
    // empty provider (no model at spawn) differs from a selected one, and a
    // provider switch must rebuild the worker through the same atomic
    // candidate-patch path as any binding change. With no model in this call
    // the provider is the row's resolved provider, falling back to the live
    // binding so an effort-only change never rebuilds. Proxy mode keeps it
    // empty because the parent owns all upstream credentials.
    const candidateDirectProvider = proxyEnabled()
      ? ''
      : (newModelSpec?.provider
        || effectiveSpec?.provider
        || currentState?.binding?.directProvider
        || '')
    const candidateBinding = makeBinding({
      sandboxed: candidateSandboxed,
      readonly: desiredReadonly,
      enforceReadonly: desiredEnforce,
      cwd: row.cwd || '',
      assistant: row.assistant === true,
      directProvider: candidateDirectProvider,
    })
    const rebuildNeeded = isHealthyState(currentState)
      && !bindingCompatible(currentState.binding, candidateBinding)

    // rebuild/cold-spawn branches pass the candidate patch straight
    // into recoverSession, which spawns from the in-memory candidate config
    // and commits the patch atomically only after the handshake, lease and
    // every stale check succeed. The hot-compatible branch keeps the deferred
    // RPC-then-commit ordering.
    let state
    let lease = null
    // a hot worker whose switch outcome is uncertain or whose rollback
    // failed, or whose post-RPC commit failed after model RPCs were sent, must
    // be retired rather than kept with a diverged in-process model.
    let taintWorker = false
    try {
      if (rebuildNeeded) {
        await discardStateWorker(currentState)
        live.delete(id)
        // If close won during the destruction window, never spawn or commit:
        // the closed tombstone/generation must survive untouched.
        assertModesActive()
        projector.clearStreams(id)
        state = await ensureLive(id, { candidatePatch: patch, myGen: genAtEntry })
        // recoverSession already held the lease through startup validation and
        // performed the single atomic commit; there is no second acquire/RPC
        // and no await window between the final stale proof and the write.
        assertModesActive()
      } else if (!isHealthyState(currentState) && (nextModelRaw || nextEffortRaw)) {
        // Cold session that must be pulled up for a model/effort change: spawn
        // once directly with the target config (e.g. plan + beta together)
        // instead of first launching the old writable process.
        state = await ensureLive(id, { candidatePatch: patch, myGen: genAtEntry })
        assertModesActive()
      } else if (isHealthyState(currentState)) {
        // Hot compatible worker: switch over RPC and commit only after the
        // switch succeeds and the generation is still current.
        state = currentState
        lease = await acquireState(state)
        // Critical fence: the real pool may queue this acquire behind another
        // session's slow create; a close during that queue wait must prevent
        // every model instruction below.
        assertModesActive()

        // Compute exactly which switch RPCs will be emitted and taint BEFORE
        // the first one. The flag stays true until a fully confirmed clean
        // rollback or the deferred commit succeeds; the outer finally is the
        // single eviction exit for every other path.
        const willSwitchModel = Boolean(nextModelRaw)
        const willSwitchEffort = (nextEffortRaw !== undefined && resolvedEffort !== undefined)
          || (Boolean(nextModelRaw) && resolvedEffort !== undefined && resolvedEffort !== prevEffort)
        if (state?.client && (willSwitchModel || willSwitchEffort)) {
          taintWorker = true
          try {
            if (willSwitchModel) {
              assertModesActive()
              const { provider, modelId } = splitModel(newModelSpec.fullId)
              await state.client.setModel(provider, modelId)
              // A close landing inside setModel must block setThinkingLevel.
              assertModesActive()
            }
            if (willSwitchEffort) {
              assertModesActive()
              await state.client.setThinkingLevel(resolvedEffort)
              assertModesActive()
            }
          } catch (err) {
            // Retirement wins: never send rollback RPCs to a closed/retired
            // process and never write the store. The deferred commit means the
            // row still holds prevModel/prevEffort; taint stays true and the
            // unified finally evicts the worker.
            if (err?.code === 'conversation_retired' || isRetired()) {
              throw new RpcError('conversation retired', 'conversation_retired')
            }
            // re-check before rollback and fence every instruction
            // before/after its await so a close mid-rollback propagates
            // conversation_retired instead of a swallowed rollback log.
            assertModesActive()
            if (!isCleanSwitchRejection(err)) {
              // Timeout/abort/write/closed/unknown: the old process may already
              // carry the late-applied target config. Do not attempt an
              // in-place rollback; taint remains set for the finally eviction.
            } else {
              let rollbackComplete = true
              try {
                if (prevModel) {
                  assertModesActive()
                  const { provider, modelId } = splitModel(prevModel)
                  await state.client.setModel(provider, modelId)
                  assertModesActive()
                }
                if (prevEffort) {
                  assertModesActive()
                  await state.client.setThinkingLevel(prevEffort)
                  assertModesActive()
                }
              } catch (rollbackErr) {
                if (rollbackErr?.code === 'conversation_retired' || isRetired()) {
                  throw new RpcError('conversation retired', 'conversation_retired')
                }
                // a failed rollback leaves the process config unknown;
                // keep taint set so the unified finally discards it.
                rollbackComplete = false
                log(`pi-companion: mode rollback failed: ${rollbackErr?.message || rollbackErr}`)
              }
              assertModesActive()
              // clear point (a): clean rejection plus EVERY rollback RPC
              // succeeded and the generation is still active.
              if (rollbackComplete) taintWorker = false
            }
            if (err instanceof RpcError) throw err
            throw new RpcError(err?.message || 'mode switch failed', err?.code || 'mode_switch_failed')
          }
        }
        // All RPCs succeeded and no retirement landed: commit the deferred
        // patch and sync the canonical live object.
        assertModesActive()
        if (Object.keys(patch).length) store.update(id, patch)
        // clear point (b): the index commit succeeded (or there is no
        // patch to write after the active re-proof); the process now matches
        // the row and may stay warm. If store.update throws, taintWorker stays
        // true and the outer finally evicts the diverged process.
        taintWorker = false
        if (state) {
          if (patch.model) state.model = patch.model
          if (patch.effort !== undefined) state.effort = patch.effort
          if (patch.permissionMode) state.permissionMode = patch.permissionMode
          if (patch.readonly !== undefined) state.readonly = patch.readonly
        }
      } else {
        // Cold session with a metadata-only change and no model/effort pull-up:
        // persist the patch without spawning; the next send cold-recovers from
        // the committed row.
        assertModesActive()
        if (Object.keys(patch).length) store.update(id, patch)
      }
    } finally {
      if (lease) {
        releaseWorker(lease)
        lease = null
      }
      // unified eviction exit: every hot-switch path that emitted
      // model/effort RPCs and neither committed nor confirmed a complete clean
      // rollback converges here — including conversation_retired from a
      // concurrent close even when close's own tombstone write failed.
      // Revoke the epoch credentials, retire the process and clear the
      // canonical live slot/pid exactly once.
      if (taintWorker && state) {
        await discardStateWorker(state)
        if (live.get(id) === state) {
          live.delete(id)
          try { rt.assistantPid?.(id, 0) } catch {}
        }
      }
    }

    // Final fence before observers are notified / success is returned.
    assertModesActive()
    const updated = store.get(id)
    if (modeChanged) rt.modeSet?.(id, prevMode, updated.permissionMode)
    projector.bumpRev(id)
    rt.sessionsChanged?.(0)
    return { permission_mode: updated.permissionMode }
  }

  async function items(params, ctx) {
    return projector.items(params, ctx)
  }
  async function item(params, ctx) {
    return projector.item(params, ctx)
  }
  async function image(params, ctx) {
    return projector.image(params, ctx)
  }
  function cursor(sessionId, ctx) {
    return projector.cursor(sessionId, ctx)
  }

  async function ensureBridge() {
    if (bridgeServer) return bridgeServer
    if (bridgePromise) return bridgePromise
    const pending = (async () => {
      // The IPC layer authenticates the token and derives the session id from
      // the token record; never let params.session_id spoof another session.
      // The token record's epoch is forwarded so every handler can resolve the
      // exact spawn generation that owns the credential.
      const withAuth = (fn) => async (p = {}, ctx) => {
        const hasAuthCtx = Boolean(ctx && Object.prototype.hasOwnProperty.call(ctx, 'sessionId'))
        const sid = hasAuthCtx ? ctx.sessionId : p?.session_id
        // Never allow untrusted params.epoch to spoof an authenticated IPC token's epoch.
        const forwardCtx = {
          ...(ctx || {}),
          epoch: hasAuthCtx ? (ctx.epoch ?? null) : (ctx?.epoch ?? p?.epoch ?? null),
        }
        const safeParams = { ...(p || {}), session_id: sid }
        if (hasAuthCtx) delete safeParams.epoch
        return fn(safeParams, forwardCtx)
      }
      const handlers = {
        'bridge.state': withAuth((p, ctx) => bridgeState(p, ctx)),
        'bridge.tools': withAuth((p, ctx) => bridgeTools(p, ctx)),
        'bridge.call_tool': withAuth((p, ctx) => bridgeCallTool(p, ctx)),
        'bridge.authorize': withAuth((p, ctx) => authorize(p, ctx)),
        'bridge.ask': withAuth((p, ctx) => askBridge(p, ctx)),
      }
      let instance
      try {
        if (typeof deps.createBridgeIpcServer === 'function') {
          instance = deps.createBridgeIpcServer({
            socketDir: join(dataDir, 'bridge'),
            handlers,
            log,
          })
        } else {
          const pkg = await loadBridgePkg()
          bridgePkg = pkg
          instance = pkg.createBridgeIpcServer({
            socketDir: join(dataDir, 'bridge'),
            handlers,
            log,
          })
        }
        await instance.start?.()
      } catch (err) {
        if (bridgePromise === pending) bridgePromise = null
        try { await instance?.close?.() } catch {}
        throw err
      }
      if (stopping) {
        if (bridgePromise === pending) bridgePromise = null
        try { await instance?.close?.() } catch {}
        throw new RpcError('runtime is stopping', 'runtime_away')
      }
      bridgeServer = instance
      return bridgeServer
    })()
    bridgePromise = pending
    return pending
  }

  function normalizeInteraction(params = {}) {
    const sessionId = params.session_id || params.sessionId || ''
    const kind = params.kind || params.method || 'ask'
    const id = params.id
      || interactionId(COMPANION_RUNTIME, sessionId, kind, String(params.key || params.tool_use_id || Date.now()))
    return {
      id,
      session_id: sessionId,
      kind,
      ...params,
      id,
      session_id: sessionId,
    }
  }

  async function askBridge(params = {}, ctx = {}) {
    const sessionId = params.session_id || params.sessionId || ''
    let interaction = normalizeInteraction(params)
    const signal = ctx?.signal
    // permission/confirm asks become the official permission payload;
    // every question's options are normalized to { label, description }.
    if (isPermissionRequest(interaction)) {
      interaction = normalizePermissionRequest(interaction, sessionId)
    } else if (Array.isArray(interaction.questions)) {
      interaction = { ...interaction, questions: normalizeAskQuestions(interaction.questions) }
    }
    if (typeof deps.ask === 'function') return await deps.ask(interaction, { signal })
    return await rt.ask(interaction, { signal })
  }

  async function bridgeState(params = {}, ctx = {}) {
    const id = params.session_id
    const epoch = ctx?.epoch ?? params?.epoch ?? null
    // a session that exists only in the spawn window still answers via its
    // epoch-scoped pending meta; a completely unknown id must fail, never default
    // to assistant:true.
    const row = getSessionMeta(id, epoch)
    if (!row) throw new RpcError('unknown session', 'not_found')
    const memory = memoryPrompt(row.memoryDir || '', row.memoryInstructions || '')
    // Expose only tools explicitly marked read-only, as plain name strings:
    // the rpc-bridge extension matches state.readonlyTools.includes(name)
    // against tool names. Best effort: a catalog outage must not break
    // state.
    let readonlyTools = []
    try {
      const tools = await fetchGateTools(id, { epoch })
      if (Array.isArray(tools)) {
        readonlyTools = tools.filter((tool) => isToolEnabled(tool) && toolIsExplicitlyReadonly(tool))
          .map(toolNameOf).filter(Boolean)
      }
    } catch {
      readonlyTools = []
    }
    // the catalog await is a cancellation/retirement window.
    // A revoked request must not even build the state payload, and the latest
    // epoch meta must still exist and be open.
    if (ctx?.signal?.aborted) {
      throw new RpcError('request cancelled after revocation', 'forbidden')
    }
    const freshStateMeta = getSessionMeta(id, epoch)
    if (!freshStateMeta) throw new RpcError('unknown session', 'not_found')
    if (freshStateMeta.closed) throw new RpcError('conversation retired', 'conversation_retired')
    return {
      session_id: id,
      readonly: Boolean(row.readonly || row.enforceReadonly),
      enforce_readonly: Boolean(row.enforceReadonly),
      permission_mode: row.permissionMode,
      policy: row.policy || '',
      memory_dir: row.memoryDir || '',
      readonlyTools,
      readonly_tools: readonlyTools,
      // The extension reads memoryPrompt (camelCase) while older payloads used
      // memory_prompt; provide both. hiddenContext is the standing context blob.
      memoryPrompt: memory,
      memory_prompt: memory,
      hiddenContext: row.context ?? undefined,
    }
  }

  async function bridgeTools(params = {}, ctx = {}) {
    const id = params.session_id
    const epoch = ctx?.epoch ?? params?.epoch ?? null
    const row = getSessionMeta(id, epoch)
    if (!row) throw new RpcError('unknown session', 'not_found')
    const tools = await fetchGateTools(id, { useCache: false, epoch })
    // unified post-catalog recheck. Tool discovery stays
    // allowed during the uncommitted handshake window (requireCommitted:false,
    // ); every other authorization change still fails closed.
    const recheck = recheckBridgeAuth(id, epoch, row, { requireCommitted: false, signal: ctx?.signal })
    if (!recheck.ok) {
      throw new RpcError(
        recheck.message,
        recheck.code === 'revoked' ? 'forbidden' : recheck.code,
      )
    }
    const fresh = recheck.row
    const list = (Array.isArray(tools) ? tools : []).filter(isToolEnabled)
    const readonly = Boolean(fresh.readonly || fresh.enforceReadonly)
    return { tools: readonly ? list.filter(toolIsExplicitlyReadonly) : list }
  }

  function toolNameOf(tool) {
    return tool?.name || tool?.function?.name || ''
  }

  async function bridgeCallTool(params = {}, ctx = {}) {
    const sid = params.session_id
    const epoch = ctx?.epoch ?? params?.epoch ?? null
    // every call is authorized against the authoritative session meta and
    // a fresh catalog, never a cached/assumed one.
    let row = sid ? getSessionMeta(sid, epoch) : null
    if (!row) throw new RpcError('unknown session', 'not_found')
    if (row.closed) throw new RpcError('conversation retired', 'conversation_retired')
    // The store commit is the fence that proves startup completed; tool
    // execution during the pending handshake window is forbidden by default.
    if (row.committed === false) {
      throw new RpcError('session startup not committed; tool execution forbidden', 'forbidden')
    }

    const name = params.name || params.tool
    const tools = await fetchGateTools(sid, { useCache: false, epoch })
    // unified post-catalog fence. Any abort, retirement,
    // epoch loss, commit flip or authorization-field change during the fetch
    // refuses the call with forbidden BEFORE rt.callTool can be reached.
    const recheck = recheckBridgeAuth(sid, epoch, row, { requireCommitted: true, signal: ctx?.signal })
    if (!recheck.ok) {
      throw new RpcError(recheck.message, 'forbidden')
    }
    row = recheck.row

    if (!Array.isArray(tools) || tools.length === 0) {
      throw new RpcError('tool catalog is unavailable; refusing to call tool', 'forbidden')
    }

    const tool = tools.find((candidate) => toolNameOf(candidate) === name)
    if (!tool) {
      throw new RpcError(`tool not available in session catalog: ${name}`, 'forbidden')
    }
    if (!isToolEnabled(tool)) {
      throw new RpcError(`tool is disabled: ${name}`, 'forbidden')
    }

    const readonly = Boolean(row.readonly || row.enforceReadonly)
    if (readonly && !toolIsExplicitlyReadonly(tool)) {
      throw new RpcError('tool not allowed in readonly session', 'forbidden')
    }

    const args = params.arguments ?? params.args ?? params.input ?? {}
    return await rt.callTool({
      name,
      args,
      session_id: sid,
      assistant: Boolean(row.assistant),
    }, { signal: ctx?.signal })
  }

  // Fetch the authoritative gate catalog. Bridge surfaces always fetch live so
  // a removed/disabled tool is rejected on the next call; the cache is only a
  // short-lived convenience for non-gate consumers.
  async function fetchGateTools(id, { useCache = false, epoch = null } = {}) {
    if (useCache && id && sessionTools.has(id)) return sessionTools.get(id)
    const meta = id ? getSessionMeta(id, epoch) : null
    if (!meta) {
      throw new RpcError('unknown session', 'not_found')
    }
    let tools
    if (typeof deps.fetchTools === 'function') {
      tools = await deps.fetchTools(id, { assistant: Boolean(meta.assistant) })
    } else {
      tools = await rt.tools({ assistant: Boolean(meta.assistant), sessionId: id })
    }
    if (id && Array.isArray(tools)) sessionTools.set(id, tools)
    return tools
  }

  function deny(code, reason) {
    return { allow: false, block: true, decision: 'block', code, reason }
  }
  function allow(code) {
    return { allow: true, block: false, decision: 'allow', ...(code ? { code } : {}) }
  }
  function needConfirm(title, message, reason) {
    return {
      allow: false,
      needConfirm: true,
      confirmTitle: title,
      confirmMessage: message,
      reason: reason || 'default permission mode requires confirmation',
    }
  }

  async function authorize(params = {}, ctx = {}) {
    const id = params.session_id
    const epoch = ctx?.epoch ?? params?.epoch ?? null
    // authorize against the epoch-scoped meta so the spawn window is
    // fail-closed. An uncommitted generation denies every tool by default.
    const row = id ? getSessionMeta(id, epoch) : null
    if (!row) return deny('unknown_session', 'unknown session; blocked by default')
    if (row.committed === false) {
      return deny('uncommitted_session', 'session startup not committed; blocked by default')
    }
    if (row.closed) return deny('retired', 'conversation is retired')

    const name = params.tool_name ?? params.name ?? params.tool ?? params.toolName ?? ''
    const input = params.tool_input ?? params.input ?? params.args ?? params.arguments ?? {}
    const readonly = Boolean(row.readonly || row.enforceReadonly)
    const mode = row.permissionMode || 'default'

    // Without an injected catalog seam, a disconnected runtime must fail closed:
    // an empty fetch must never be read as "no gates".
    if (
      typeof deps.fetchTools !== 'function'
      && rt
      && (rt.connected === false || rt.hubConnected === false)
    ) {
      return deny('runtime_disconnected', 'persona runtime is disconnected; blocked by default')
    }

    if (isShellToolName(name)) {
      if (readonly) {
        return deny('readonly', 'shell is disabled in readonly sessions')
      }
      const commands = inspectShellCommands(input)
      if (!commands) {
        return deny('uncheckable_command', 'shell command could not be inspected; blocked')
      }
      let tools
      try {
        tools = await fetchGateTools(id, { epoch })
      } catch {
        return deny('rules_unavailable', 'command rules are unavailable; blocked')
      }
      if (!Array.isArray(tools)) {
        return deny('rules_unavailable', 'command rules are unavailable; blocked')
      }
      // unified post-catalog recheck. An abort maps to
      // 'revoked'; every other invalidation (retirement, epoch loss, commit
      // fence, identity/readonly/isolation/mode tightening) maps to
      // 'authorization_changed' so a stale bypass decision is never emitted.
      const recheck = recheckBridgeAuth(id, epoch, row, { requireCommitted: true, signal: ctx?.signal })
      if (!recheck.ok) {
        return deny(
          recheck.code === 'revoked' ? 'revoked' : 'authorization_changed',
          recheck.message,
        )
      }
      const gates = extractShellGates(tools)
      for (const command of commands) {
        if (matchShellGate(command, gates)) {
          return deny('shell_gate', 'use the Persona action tool for this command')
        }
      }
      // there is no read-only shell exemption. Any command that passes
      // the shell-gate list is gated by the permission mode: default always
      // asks for confirmation, only bypassPermissions runs unattended, and
      // plan/readonly is denied above.
      if (mode === 'bypassPermissions') return allow('shell_bypass')
      if (mode === 'plan') return deny('readonly', 'shell commands are disabled in plan mode')
      return needConfirm(
        `Allow shell command?`,
        commands.map((c) => `$ ${c}`).join('\n'),
        'default permission mode requires confirmation',
      )
    }

    if (isWriteToolName(name)) {
      if (readonly) {
        return deny('readonly', 'write/edit is disabled in readonly sessions')
      }

      const rawPath = input?.path ?? input?.file_path ?? input?.filePath
      if (typeof rawPath === 'string' && rawPath.trim()) {
        // Absolute-ize the untrusted target first. A final component that is
        // itself a symlink is never writable, even if its lexical path sits
        // inside the memory directory: allowing the raw path to match would let
        // the link escape the directory boundary.
        const cwdBase = row.cwd || process.cwd()
        const rawTarget = isAbsolute(rawPath) ? resolve(rawPath) : resolve(cwdBase, rawPath)
        try {
          const rawStat = lstatSync(rawTarget)
          if (rawStat.isSymbolicLink()) {
            return deny('symlink_target', 'writing through a symbolic link is not allowed')
          }
        } catch (err) {
          if (err?.code !== 'ENOENT') {
            return deny('target_uninspectable', `write target could not be inspected: ${err?.message || err}`)
          }
          // Not created yet: no symlink to refuse.
        }
        // Resolve symlinked parents / relative segments so an escaping target
        // cannot masquerade as an in-memory note. Only the normalized real
        // target is used for the note decision.
        const realTarget = resolveRealTargetPath(rawTarget, cwdBase)
        if (row.memoryDir) {
          if (isMemoryNote(row.memoryDir, realTarget)) {
            return allow('memory_note')
          }
          if (withinDir(row.memoryDir, realTarget)) {
            return deny('memory_boundary', 'memory writes must be regular notes directly under the memory directory')
          }
        }
        if (mode === 'bypassPermissions') return allow('write_bypass')
        if (mode === 'plan') return deny('readonly', 'file writes are disabled in plan mode')
        return needConfirm(
          `Allow ${name}?`,
          `Write target: ${realTarget}`,
          'default permission mode requires confirmation',
        )
      }

      if (mode === 'bypassPermissions') return allow('ok')
      if (mode === 'plan') return deny('readonly', 'write tools are disabled in plan mode')
      return needConfirm(
        `Allow ${name}?`,
        `The ${name} tool mutates files but no explicit path was provided.`,
        'default permission mode requires confirmation',
      )
    }

    // Non-write / read-only tools are not gated by the default-mode prompt.
    return allow('ok')
  }

  const INTERACTIVE_UI_METHODS = new Set(['confirm', 'select', 'input', 'editor'])
  const NOTIFY_UI_METHODS = new Set([
    'notify', 'setstatus', 'set_widget', 'setwidget', 'settitle', 'set_title',
    'setworkingmessage', 'set_working_message', 'seteditortext', 'set_editor_text',
  ])

  async function handleUiRequest(id, request = {}, ctx = {}) {
    const current = live.get(id)
    const state = ctx?.state ?? current
    if (!state || current !== state || state.closed || !request?.id) return null
    if (state.ui.has(request.id)) return state.ui.get(request.id)
    const rawMethod = String(request.method || request.kind || 'confirm')
    const methodKey = rawMethod.toLowerCase().replace(/[-\s]/g, '_')

    // One-way UI notifications are logged only; they must never reach the
    // phone/ask path.
    if (NOTIFY_UI_METHODS.has(methodKey) || NOTIFY_UI_METHODS.has(rawMethod.toLowerCase())) {
      log(`pi-companion: ui notification ${rawMethod} for ${id}`)
      return { acknowledged: true, method: rawMethod }
    }

    // permission/confirm requests are bridged as the official
    // kind:'permission' payload with tool identity fields.
    const permissionLike = isPermissionRequest(request) || methodKey === 'confirm'
    let interaction
    let responseMethod
    if (permissionLike) {
      responseMethod = 'permission'
      interaction = normalizePermissionRequest({
        ...request,
        session_id: id,
        key: request.id,
      }, id)
    } else {
      const method = INTERACTIVE_UI_METHODS.has(methodKey) ? methodKey : 'confirm'
      responseMethod = method
      interaction = normalizeInteraction({
        ...request,
        session_id: id,
        kind: method,
        key: request.id,
      })
      if (Array.isArray(interaction.questions)) {
        interaction = { ...interaction, questions: normalizeAskQuestions(interaction.questions) }
      }
    }
    const signal = ctx?.signal
    const promise = (async () => {
      let response
      try {
        response = typeof deps.ask === 'function'
          ? await deps.ask(interaction, { signal })
          : await rt.ask(interaction, { signal })
      } catch {
        response = { dismiss: true, unavailable: true }
      }
      const payload = mapUiResponse(responseMethod, response)
      if (!state.closed && !state.retired && live.get(id) === state) {
        try {
          await state.client?.respondUi?.(request.id, payload)
        } catch (err) {
          log(`pi-companion: respondUi failed: ${err?.message || err}`)
        }
      }
      return payload
    })()
    state.ui.set(request.id, promise)
    return promise
  }

  function handleExit(id, info = {}, expectedState = null) {
    const current = live.get(id)
    if (expectedState && current !== expectedState) {
      // Stale generation exited after a replacement took over (or after
      // retirement): tear down only the exiting generation's own resources and
      // never mutate or discard the replacement live slot.
      expectedState.running = false
      if (expectedState.client) expectedState.client.running = false
      if (expectedState.worker && pool) {
        pool.discard(expectedState.worker).catch((err) => {
          log(`pi-companion: stale worker discard after exit failed for ${id}: ${err?.message || err}`)
        })
      }
      revokeEpochCredentials(id, expectedState.epoch)
      removeTokenFile(expectedState.tokenFile)
      return
    }
    const state = current
    // A process death settles any in-flight compaction as failed.
    settleCompactionFailed(id, 'process_exited')
    if (!state) return
    state.running = false
    state.client && (state.client.running = false)
    rt.assistantPid(id, 0)
    try { store.update(id, { busy: false }) } catch {}
    projector.sync(id).catch(() => {})
    rt.sessionsChanged?.(0)
    if (info?.code !== 0 || info?.crashed) {
      log(`pi-companion: pi process exited for ${id}: ${info?.code ?? 'crash'} ${info?.signal || ''}`)
    }
    // Drop the dead worker from the pool so ensureLive can cold-recover on the
    // next send/modes call. discard is idempotent with an explicit close().
    if (state.worker && pool) {
      pool.discard(state.worker).catch((err) => {
        log(`pi-companion: worker discard after exit failed for ${id}: ${err?.message || err}`)
      })
    }
    // Precise epoch cleanup for the dead generation (the pool retire hook also
    // runs this; revokes are idempotent).
    revokeEpochCredentials(id, state.epoch)
    removeTokenFile(state.tokenFile)
  }

  function handleClientEvent(id, event, expectedState = null) {
    if (!event || typeof event.type !== 'string') return
    if (event.type === 'exit' || event.type === 'process_exit') {
      handleExit(id, event, expectedState)
      return
    }
    const state = live.get(id)
    if (!state || state.closed) return
    if (expectedState && state !== expectedState) return

    switch (event.type) {
      case 'agent_start':
        state.running = true
        try { store.setBusy(id, true) } catch {}
        rt.sessionsChanged?.(0)
        break
      case 'agent_settled':
        state.running = false
        try { store.setBusy(id, false) } catch {}
        break
      case 'compaction_start':
        state.compactionState = 'running'
        store.update(id, { compactionState: 'running' })
        rt.compactionCheckpoint?.(id)
        rt.sessionsChanged?.(0)
        break
      case 'compaction_end': {
        const errText = event.errorMessage
          || (typeof event.error === 'string' ? event.error : event.error?.message)
          || ''
        const failed = Boolean(errText || event.failed || event.aborted)
        // every compaction_end terminates the compaction attempt. A
        // willRetry hint must not keep the row running or suppress settlement;
        // the next compaction_start opens a fresh cycle. Busy/idle is owned
        // independently by agent_start/agent_settled.
        state.compactionState = failed ? 'failed' : 'done'
        store.update(id, { compactionState: failed ? 'failed' : 'done' })
        rt.compactionSettled?.(id, failed ? (errText || 'compaction aborted') : undefined)
        rt.sessionsChanged?.(0)
        break
      }
      case 'extension_ui_request':
        void handleUiRequest(id, event, expectedState ? { state: expectedState } : undefined)
        return
      default:
        break
    }
    projector.handleEvent(id, event)
  }

  // Use a disposable RPC process outside the session store, worker pool and
  // transcript projector. A prompt acknowledgement precedes the model's answer.
  async function checkLauncher(params, caller) {
    if (params.launcher !== launcherId || typeof params.prompt !== 'string' || !params.prompt.trim()) {
      throw new RpcError('Pi check requires a known launcher and prompt', 'bad_request')
    }
    const timeout = Number.isFinite(params.timeout_ms) && params.timeout_ms > 0
      ? Math.min(params.timeout_ms, 120_000) : 120_000
    const deadline = AbortSignal.timeout(Math.ceil(timeout))
    const signal = AbortSignal.any([deadline, stopChecks.signal, ...(caller ? [caller] : [])])
    const id = randomId()
    const epoch = nextWorkerEpoch()
    let cwd, client, model, reply
    try {
      signal.throwIfAborted()
      const cat = catalog()
      const requested = params.model || config.defaultModel || cat.find((m) => m.default)?.id || cat[0]?.id
      model = resolveModel(cat, requested, await safeEnv(), await resolveProviderConfig())?.fullId
      if (!model) return { ok: false, error: 'Unknown Pi model' }
      signal.throwIfAborted()
      cwd = realpathSync(mkdtempSync(join(tmpdir(), 'pi-check-')))
      const { spec, tokenFile } = await buildSpawnForSession({ id, epoch, cwd, modelFullId: model, check: true })
      signal.throwIfAborted()
      const factory = clientFactory() || createPiRpcClient
      client = await factory({
        spawnSpec: spec,
        spawnFn: deps.spawnFn,
        onEvent(type, event) {
          if (type === 'message_end' && event.message?.role === 'assistant') reply = event.message
        },
        onUiRequest(request) { void client.respondUi(request.id, { cancelled: true }) },
      })
      signal.throwIfAborted()
      const cancelled = new Promise((_, reject) => { signal.onabort = () => reject(signal.reason) })
      await Promise.race([client.start(), cancelled])
      if (existsSync(tokenFile)) return { ok: false, model, error: 'Pi check failed to load provider settings' }
      await Promise.race([client.prompt(params.prompt, { signal }), cancelled])
      await Promise.race([client.waitSettled(), cancelled])
      signal.throwIfAborted()
      if (reply?.stopReason !== 'stop' || reply.errorMessage) {
        return { ok: false, model, error: 'Pi provider did not complete the check' }
      }
      if (`${reply.provider}/${reply.model}` !== model) {
        return { ok: false, model, error: 'Pi answered with a different model' }
      }
      const answer = reply.content.filter((part) => part.type === 'text' && typeof part.text === 'string')
        .map((part) => part.text).join('').trim()
      return answer ? { ok: true, model, answer: answer.slice(0, 400) } : { ok: false, model, error: 'Pi returned no text' }
    } catch {
      // Provider errors and worker stderr can contain secrets.
      const error = deadline.aborted ? 'Pi check timed out' : signal.aborted ? 'Pi check cancelled' : 'Pi check failed'
      return { ok: false, model, error }
    } finally {
      signal.onabort = null
      revokeEpochCredentials(id, epoch)
      try { await client?.stop(250) } finally {
        if (cwd) rmSync(cwd, { recursive: true, force: true })
      }
    }
  }

  function check(params, signal) {
    assertNotStopping()
    const pending = checkLauncher(params, signal)
    checks.add(pending)
    return pending.finally(() => checks.delete(pending))
  }

  const driver = {
    check,
    checkIdle: () => checks.size === 0,
    listSessions,
    listHistory,
    items,
    item,
    image,
    cursor,
    start,
    send,
    interrupt,
    close,
    rename,
    models,
    modes,
  }

  // Capability declaration: enforce_readonly is advertised only when the
  // caller explicitly opts in OR a real sandbox probe succeeds. The probe is
  // synchronous (spawnSync) and runs once at construction; an explicit
  // boolean always wins so embedders can declare a verified capability.
  const explicitEnforceReadonly = typeof config.enforceReadonly === 'boolean'
    ? config.enforceReadonly
    : (typeof deps.enforceReadonly === 'boolean' ? deps.enforceReadonly : undefined)
  let capEnforceReadonly = explicitEnforceReadonly
  if (capEnforceReadonly === undefined) {
    try {
      capEnforceReadonly = defaultProbeBwrap(config.bwrapBin).ok === true
    } catch {
      capEnforceReadonly = false
    }
  }

  const runtimeOptions = {
    runtime: runtimeId,
    name: COMPANION_NAME,
    agent: COMPANION_AGENT,
    launcher: launcherId,
    launchers: [launcherEntry()],
    assistant: true,
    readonly: true,
    enforceReadonly: capEnforceReadonly,
    modelSwitch: true,
    standingMemory: true,
    supervisionPolicy: true,
    socketPath,
    dataDir,
    log,
    ...(deps.runtimeOptions || {}),
  }

  rt = typeof deps.createRuntime === 'function'
    ? deps.createRuntime(driver, runtimeOptions)
    : createRuntime(driver, runtimeOptions)

  // The runtime dials the node immediately; tests await fake-node readiness.
  rt.start()

  async function stop() {
    if (stopPromise) return stopPromise
    // Flip the gate first: every new start/send/modes/ensureLive fails fast
    // with runtime_away instead of spawning into a shutting-down runtime.
    stopping = true
    stopPromise = (async () => {
      stopChecks.abort()
      await Promise.allSettled(checks)
      // Drain in-flight per-session lifecycle chains before tearing the pool
      // down. Two passes cover tails registered while the first drain awaited.
      for (let pass = 0; pass < 2; pass += 1) {
        const tails = [...sessionLocks.values()]
        await Promise.allSettled(tails)
      }

      const activePool = pool
      pool = null
      poolPromise = null
      if (activePool) {
        try {
          await activePool.stop()
        } catch (err) {
          log(`pi-companion: worker pool stop failed: ${err?.message || err}`)
        }
      }
      // Fallback for any state not tracked by the pool (or if pool stop missed it).
      for (const [id, state] of live) {
        settleCompactionFailed(id, 'process_exited')
        state.closed = true
        try { await state.client?.abort?.() } catch {}
        try { await state.client?.stop?.(1500) } catch {}
        try { rt.assistantPid(id, 0) } catch {}
        revokeEpochCredentials(id, state.epoch)
        removeTokenFile(state.tokenFile)
      }
      live.clear()
      pendingSessions.clear()
      pendingByEpoch.clear()
      for (const id of sessionLocks.keys()) projector.reset(id)
      try { await bridgeServer?.close?.() } catch {}
      bridgeServer = null
      bridgePromise = null
      // Close the loopback LLM proxy and drop every per-epoch proxy key.
      try { await llmProxy?.close?.() } catch (err) {
        log(`pi-companion: llm proxy close failed: ${err?.message || err}`)
      }
      llmProxy = null
      proxyPromise = null
      try { rt.stop() } catch {}
    })()
    return stopPromise
  }

  return {
    rt,
    store,
    projector,
    driver,
    items: (params, ctx) => projector.items(params, ctx),
    item: (params, ctx) => projector.item(params, ctx),
    image: (params, ctx) => projector.image(params, ctx),
    cursor: (sessionId, ctx) => projector.cursor(sessionId, ctx),
    stop,
    startBridge: ensureBridge,
    handleBridgeAuthorize: authorize,
    handleBridgeAsk: askBridge,
    authorize,
    ask: askBridge,
    bridgeState,
    bridgeTools,
    bridgeCallTool,
    handleUiRequest,
    getLive: (id) => live.get(id) || null,
    getPool: () => pool,
    getLlmProxy: () => llmProxy,
    getSessionMeta,
    listLive: () => [...live.values()],
    launcher: launcherEntry,
  }
}

function randomId() {
  return globalThis.crypto?.randomUUID?.() || `pi-${Date.now()}-${Math.random().toString(16).slice(2)}`
}
