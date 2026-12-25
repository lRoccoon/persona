package persona.core.domain.sort

import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.AgentState
import persona.core.contracts.DriverFamily
import persona.core.contracts.DriverProtocol
import persona.core.contracts.DriverTakeoverKind
import persona.core.contracts.Session
import persona.core.contracts.Interaction
import persona.core.contracts.TakeoverCapability
import persona.core.contracts.isTraeCliId

/*
 * Where a session comes from and what the phone may do with it (docs/protocol/protocol.md "Codex sources and capabilities", the same rules
 * as iOS `Session`). Older sources carry no source_kind and can do everything unless explicitly marked stopped; a session with a source only gets
 * what its capabilities explicitly allow, so a missing field is a refusal. The hub and the node refuse the same
 * operations: these only keep the phone from offering what would fail.
 */

val Session.hasSource: Boolean get() = !sourceKind.isNullOrEmpty()
val Session.canRead: Boolean get() = !hasSource || capabilities?.read == true
val Session.canSend: Boolean get() = !unlisted && !isArchivedAgent && !isStoppedAgent && (!hasSource || capabilities?.send == true)
/**
 * Working only because background work (tasks, subagents, workflows, or waiting commands) outlived the foreground turn:
 * there is no active foreground turn to interrupt or queue behind (aligned with Web #17647 / #17656).
 */
fun Session.isBackgroundOnly(): Boolean =
    agentState == AgentState.Working &&
        (backgroundWorking == true || backgroundWaiting || view?.reason?.kind == "background")

/** Active foreground turn (not merely background tasks or waiting commands). */
val Session.isForegroundWorking: Boolean
    get() = status == "working" && !isBackgroundOnly()

val Session.canInterrupt: Boolean
    get() = !unlisted && !isStoppedAgent && !isBackgroundOnly() && (!hasSource || capabilities?.interrupt == true)
val Session.canApprove: Boolean get() = !unlisted && !isStoppedAgent && (!hasSource || capabilities?.approve == true)

/** A desktop Codex (or app-server/driver-declared) async question is answered by sending a message to its owning window. */
fun Session.canAnswerInteraction(request: Interaction): Boolean {
    if (canApprove) return true
    if (!canSend || capabilities?.answerQuestions != true) return false
    if (key != request.sessionKey || request.kind != "question") return false
    if (request.toolName != "request_user_input_async" || request.questions.isNullOrEmpty()) return false
    val d = driver
    return when {
        d != null -> d.family == DriverFamily.Codex ||
            d.protocol == DriverProtocol.AppServer ||
            (!d.family.known && (request.agent.isNullOrEmpty() || request.agent == agent))
        else -> request.agent == "codex"
    }
}

/** A pane in a terminal engine: the terminal and its keys; closing and renaming where the node says nothing else ([canClose], [canRename]). */
val Session.canTerminal: Boolean get() = !unlisted && (!hasSource || capabilities?.terminal == true)
/**
 * Close the agent: the node's capabilities.close where it says (a runtime's session closes without a terminal, #6294),
 * else a terminal's, as before.
 */
val Session.canClose: Boolean get() = capabilities?.close ?: canTerminal
/**
 * Rename it: the node's capabilities.rename where it says (a runtime's session renames without a terminal, #6294), else a
 * terminal's: its tab and Claude's /rename.
 */
val Session.canRename: Boolean get() = capabilities?.rename ?: canTerminal
/** Join a Codex app-server thread live: offered until it is attached. */
val Session.canAttach: Boolean get() = hasSource && capabilities?.attach == true && !attached
/**
 * Unified takeover capability for a read-only session (w7-f5), reconciling [Session.driver]'s
 * [persona.core.contracts.DriverTakeoverWire] affordance with per-session eligibility (`capabilities.takeover`
 * for Codex / driver takeover, or `capabilities.claude_takeover` for Claude). Fails closed when the driver
 * reports `supported == false` or an unrecognized [DriverTakeoverKind.Unknown].
 */
val Session.takeoverCapability: TakeoverCapability?
    get() {
        if (canSend) return null
        val caps = capabilities ?: return null
        val d = driver
        val driverTakeover = d?.takeover
        caps.takeover?.let { codex ->
            val kind = when {
                driverTakeover != null -> {
                    if (!driverTakeover.supported) return null
                    val k = driverTakeover.kind ?: DriverTakeoverKind.Unknown("")
                    if (k != DriverTakeoverKind.Codex && k != DriverTakeoverKind.Driver) return null
                    k
                }
                d != null -> if (d.family == DriverFamily.Codex) DriverTakeoverKind.Codex else return null
                isCodex -> DriverTakeoverKind.Codex
                else -> return null
            }
            return TakeoverCapability(
                supported = true,
                kind = kind,
                running = codex.running,
                canResume = codex.canResume,
                reason = codex.reason,
            )
        }
        caps.claudeTakeover?.let { claude ->
            val eligible = when {
                driverTakeover != null -> driverTakeover.supported && driverTakeover.kind == DriverTakeoverKind.Claude
                d != null -> d.family == DriverFamily.Claude
                else -> isClaude
            }
            if (!eligible) return null
            return TakeoverCapability(
                supported = true,
                kind = DriverTakeoverKind.Claude,
                running = claude.running,
                canResume = claude.canResume,
                reason = claude.reason,
            )
        }
        return null
    }

/** Read-only session whose node offers explicit Codex or driver takeover/continuation (`takeoverCapability`). */
val Session.canContinueCodex: Boolean
    get() = takeoverCapability?.let {
        it.supported && (it.kind == DriverTakeoverKind.Codex || it.kind == DriverTakeoverKind.Driver)
    } == true

/** Explicit in-place takeover is available for this read-only session (`takeoverCapability.canResume`). */
val Session.canTakeover: Boolean
    get() = canContinueCodex && takeoverCapability?.canResume == true

/** A declared modes capability wins; an older hub that omits it keeps the agent-based rule. */
val Session.canChangeModes: Boolean get() = isLive && canSend && (capabilities?.modes ?: isClaude)
/**
 * Whether this session is a stopped or offline Claude Code terminal session whose permission mode, model,
 * and effort can be saved now to take effect on its next start (web `stoppedClaudeModes`, #28557 / #28559).
 */
val Session.stoppedClaudeModes: Boolean
    get() {
        if (!canTerminal || capabilities?.terminal == false || assistant || isArchivedAgent ||
            starting || hasSource || agentSurface == "desktop") return false
        if (!isClaude) return false
        if (capabilities?.modes == false && capabilities?.model == false) return false
        return isStoppedAgent || agentState == AgentState.Offline || !isLive
    }
/** Whether a stopped or offline Claude Code terminal session can save permission mode / effort for its next start. */
val Session.canConfigureStoppedClaudeModes: Boolean
    get() = stoppedClaudeModes && capabilities?.modes != false
/**
 * The permission modes the chat switches it between when they are not Claude Code's (#8261, the node's
 * `capabilities.permission_modes`: Paseo's Grok, OpenCode or Codex): its own approval (`default`) and Allow everything.
 * Null with fewer than two, for a Persona conversation, and where Claude Code's modes stand ([canChangeModes]' rule),
 * as the web's `listedModesOf` and iOS read it.
 */
val Session.listedModes: List<String>? get() = capabilities?.permissionModes
    ?.takeIf { it.size >= 2 && !assistant && capabilities?.modes != true && (capabilities?.modes != null || !isClaude) }
/** Its [listedModes] can be switched now: it runs and takes messages. */
val Session.canSwitchListedModes: Boolean get() = isLive && canSend && listedModes != null
/**
 * Only the effort changes, among the session's own [Session.efforts]: a Codex thread the hub drives through its
 * app-server (the hub lists the levels only then; the iOS `Session.setsEffortOnly`). A runtime that declares
 * `capabilities.modes` (such as Antigravity) changes both and is not effort-only.
 */
val Session.canChangeEffortOnly: Boolean get() = isLive && !isClaude && !assistant && !canChangeModes && canSend && efforts.isNotEmpty()
/** /model and /clear are typed into Claude's pane: Claude in a terminal engine, not Persona's conversations. */
val Session.canTypeClaudeCommands: Boolean get() = canChangeModes && !assistant && !paneId.isNullOrBlank() && canTerminal
/**
 * Its queue can be sent now (iOS `Session.steersQueue`; `docs/protocol/protocol.md`, POST …/queue/send-now):
 * honors `capabilities.queue_send_now` when the node declares it (including runtimes like Cursor ACP),
 * else falls back to Claude Code in a terminal pane.
 */
val Session.steersQueue: Boolean
    get() = canSend && (capabilities?.queueSendNow ?: (isClaude && !assistant && !hasSource && !paneId.isNullOrBlank()))
/**
 * Its queue can be edited, deleted or reordered through `POST …/queue`: honors `capabilities.queue_edit` when declared,
 * else falls back to a Persona conversation or Claude Code in a terminal pane.
 */
val Session.canEditQueue: Boolean
    get() = canSend && (capabilities?.queueEdit ?: (assistant || (isClaude && !hasSource && !paneId.isNullOrBlank())))
/**
 * How many of [Session.queued] are the user's own (iOS `Session.ownQueuedCount`): they come first, and only they are
 * taken back, moved, deleted or sent now. The rest, a Persona conversation's last `queued_relayed`, came from other
 * conversations or the system and are only shown and copied (docs/protocol/protocol.md, `queued_relayed`).
 */
val Session.ownQueued: Int get() = (queued?.size ?: 0).let { count -> count - (queuedRelayed ?: 0).coerceIn(0, count) }

/** A session's source as the app names it: its label, the agent's name there, and why it is read-only. */
data class SessionSourceInfo(
    val label: CoreText,
    val agentName: String? = null,
    /** Set only when the phone cannot send: the source's reason, or a generic one. */
    val readOnlyReason: CoreText? = null,
) {
    val readOnly: Boolean get() = readOnlyReason != null
}

val Session.source: SessionSourceInfo?
    get() {
        val label = when (sourceKind) {
            "codex_app_server" -> CoreText.of(Key.SourceCodexLive)
            "codex_history" -> CoreText.of(Key.SourceCodexHistory)
            "identity_conflict" -> CoreText.of(Key.SourceIdentityConflict)
            "claude_bg" -> CoreText.of(Key.SourceClaudeBackground)
            // Claude outside Persona's terminals (docs/integrations/claude-integration.md "Claude outside Persona's terminals").
            "claude_desktop" -> CoreText.of(Key.SourceClaudeDesktop)
            "claude_cli" -> CoreText.of(Key.SourceClaudeTerminal)
            // An agent runtime's session (docs/integrations/runtimes.md): its own name, "DSH".
            "runtime" -> CoreText.plain(agentLabel)
            else -> sourceKind?.takeIf(String::isNotEmpty)?.let(CoreText::plain)
        } ?: return null
        // The node writes some reasons with their own Chinese "Read-only: " prefix, which the subtitle adds already.
        val reason = readOnlyReason?.removePrefix(READ_ONLY_PREFIX)?.trim()?.takeIf(String::isNotEmpty)
        return SessionSourceInfo(label,
            agentName.takeIf { sourceKind != "identity_conflict" }?.takeIf(String::isNotEmpty),
            if (canSend) null else reason?.let(CoreText::plain) ?: CoreText.of(Key.SourceNoSend))
    }

/** "Codex history · <agent> · Read-only: <reason>", as iOS writes it, for notices that are one line of text. */
val Session.sourceSubtitle: CoreText?
    get() = source?.let { source ->
        val named = CoreText.joined(" · ", listOfNotNull(source.label, source.agentName?.let(CoreText::plain)))
        source.readOnlyReason?.let { CoreText.joined(" · ", listOf(named, CoreText.of(Key.ReadOnlyBecause, it))) } ?: named
    }

/** Why nothing can be typed: what the composer and refused operations say. */
val Session.readOnlyNotice: CoreText get() = sourceSubtitle?.takeIf { !canSend } ?: READ_ONLY

/**
 * What picks the conversation up again in a terminal on that computer, or null where there is no terminal (an agent
 * runtime's sessions are picked up in its own UI). A Codex thread resumes by its own thread id, not the hub's id.
 */
fun Session.resumeCommand(cwd: String = this.cwd, id: String = sourceThreadId?.takeIf(String::isNotBlank) ?: sessionId): String? {
    if (!canTerminal) return null
    val d = driver
    if (d?.uses?.resumeSession == false) return null
    fun quote(value: String) = "'" + value.replace("'", "'\"'\"'") + "'"
    val command = if (d != null) {
        when (d.family) {
            DriverFamily.Codex -> "codex resume"
            DriverFamily.Traex -> "traex resume"
            DriverFamily.Claude -> "claude --resume"
            DriverFamily.Agy, is DriverFamily.Unknown -> return null
        }
    } else {
        when {
            isCodex -> "codex resume"
            isTraeCliId(agent) -> "traex resume"
            else -> "claude --resume"
        }
    }
    return (cwd.takeIf(String::isNotBlank)?.let { "cd -- ${quote(it)} && " } ?: "") + "$command ${quote(id)}"
}

/**
 * Where an agent was opened (#2526): a botmux session is a Feishu group's topic, a terminal engine's pane (herdr, Herdr App,
 * Orca, Tern, Rex) a terminal, an Orca chat (Orca's own, with no terminal) a desktop app (#17054, the web's `sessionSource`).
 */
enum class AgentSource { Feishu, Terminal, Desktop }

/**
 * The terminal host a pane id names (`orca:…`, `tern:…`, `botmux:…`), herdr for a bare id; empty without a pane (web
 * `sessionHost`).
 */
val Session.hostKind: String
    get() {
        val pane = paneId?.takeIf(String::isNotEmpty) ?: return ""
        val kind = pane.substringBefore(':', "")
        return if (kind in HOST_KINDS) kind else "herdr"
    }
val Session.isBotmux: Boolean get() = hostKind == "botmux"
/** A pane of Tern: its tab is renamed in Tern, not herdr (the rename dialogs say so, as on iOS). */
val Session.isTern: Boolean get() = hostKind == "tern"
/** A pane of Rex: its tab is renamed in Rex, not herdr (the rename dialogs say so, as on iOS). */
val Session.isRex: Boolean get() = hostKind == "rex"
/** Null for the rest (other runtimes and apps), which carry no source label (iOS `Session.source`). */
val Session.agentSource: AgentSource?
    get() = when {
        isOrcaChat -> AgentSource.Desktop
        hostKind == "botmux" -> AgentSource.Feishu
        hostKind in TERMINAL_HOSTS -> AgentSource.Terminal
        else -> null
    }
private val TERMINAL_HOSTS = setOf("herdr", "herdr-core", "orca", "tern", "rex")
/** An Orca chat: Orca's own conversation around an agent, listed by the node's Orca bridge with no terminal (#17054). */
val Session.isOrcaChat: Boolean get() = sourceKind == "runtime" && sourceInstanceId == "orca"
// The kinds a pane id may be prefixed with: keep in step with Kinds in server/internal/host/host.go.
private val HOST_KINDS = setOf("orca", "herdr-core", "tern", "rex", "botmux")

// The engines that make a session's own worktree (#6115): worktree/status and worktree/remove take one as their kind.
private val WORKTREE_ENGINES = setOf("herdr", "herdr-core", "orca", "tern", "rex", "paseo", "cindy")

/**
 * The engine a session runs in, which made its own worktree (Paseo makes its own): its terminal's host, else the runtime
 * engine its space is; null when it names neither, and the computer's default decides (iOS `AgentWorktree.engine(of:)`;
 * the web sends the session's `host`).
 */
val Session.worktreeKind: String?
    get() = hostKind.takeIf { it in WORKTREE_ENGINES } ?: spaceKind?.takeIf { it in WORKTREE_ENGINES }

val READ_ONLY = CoreText.of(Key.SessionReadOnly)
private const val READ_ONLY_PREFIX = "仅查看：" // i18n-ignore: the node's prefix it strips
