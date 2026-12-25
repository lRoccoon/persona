package persona.core.domain.sort

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import persona.core.contracts.CoreText
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import java.util.UUID

/**
 * Resume in Terminal (#5521 / #5565, docs/integrations/engines.md "Agents run in a terminal"): what an Agent chat's ⋯
 * offers for an Agent that isn't running. Same rule as iOS `Session.terminalResume(on:)` and web `terminalResume`
 * (`web/src/lib/stopped-resume.ts`).
 */
enum class TerminalResume {
    /** A stopped Agent: the node marks one so only where a terminal engine can host the resume. */
    Available,
    /** Not running, on a computer that enables no terminal engine (the empty engine set, #3302): offered disabled, saying so. */
    NoEngine,
    /**
     * Not offered: it runs (in Persona's terminal or in one of its own), it starts, an assistant conversation, a desktop
     * app's session, another source, or a row from an older node, which does not say.
     */
    Hidden,
}

/**
 * A stopped Agent (#4754): its conversation and terminal stay, it takes no messages directly; sending from chat
 * transparently resumes it when eligible ([canResumeOnSend]), and Resume in Terminal stays available in the header menu.
 * A Codex thread nothing has open is marked the same way (#5521), though its row keeps its Codex history source.
 * Same as web `isStoppedAgent` (status `offline` or `interrupted` only; Android keeps the raw wire status).
 */
val Session.isStoppedAgent: Boolean
    get() {
        if (assistant || (!sourceKind.isNullOrEmpty() && sourceKind != "codex_history")) return false
        if (status != "offline" && status != "interrupted") return false
        val c = capabilities ?: return false
        return c.read && c.terminal && !c.send
    }

/** Whether the chat's ⋯ offers to bring [session] back in a terminal on [machine]. */
fun terminalResume(session: Session?, machine: Machine?): TerminalResume {
    if (session == null || session.unlisted || session.assistant || session.starting) return TerminalResume.Hidden
    if (session.status != "offline" && session.status != "interrupted") return TerminalResume.Hidden
    val agentRow = (session.sourceKind.isNullOrEmpty() || session.sourceKind == "codex_history") &&
        (session.agent.isNullOrEmpty() || session.agent == "claude" || session.agent == "codex" || session.agent == "traex")
    if (agentRow && session.agentSurface != "desktop" && machine?.engineHosts?.isEmpty() == true) return TerminalResume.NoEngine
    return if (session.isStoppedAgent) TerminalResume.Available else TerminalResume.Hidden
}

/**
 * Whether a stopped Agent chat can show the standard composer and transparently resume in the background when the user
 * sends a message (aligned with Web #40815 / #40706 `canResumeOnSend`).
 *
 * Returns false for non-stopped sessions, assistant chats, read-only / archived / deleted / guest / subagent sessions,
 * offline or pending-trust computers, computers without an enabled terminal engine ([TerminalResume.NoEngine]), or
 * Codex/driver read-only sessions requiring explicit takeover ([canContinueCodex]).
 */
fun canResumeOnSend(
    session: Session?,
    machine: Machine?,
    assistant: Boolean = false,
    readOnly: Boolean = false,
    archived: Boolean = false,
    subagent: Boolean = false,
): Boolean {
    if (session == null || assistant || readOnly || archived || subagent) return false
    if (session.assistant || session.archived || session.isArchivedAgent || session.deleted || session.guest || session.isSubagent) {
        return false
    }
    if (machine != null && (!machine.online || machine.pending)) return false
    if (!session.isStoppedAgent || session.canContinueCodex) return false
    return terminalResume(session, machine) == TerminalResume.Available
}

/**
 * Whether the chat composer accepts user input and sending: either [Session.canSend] allows direct delivery or
 * [canResumeOnSend] allows transparent background resume before delivering the message.
 */
fun canComposeSession(
    session: Session?,
    machine: Machine?,
    assistant: Boolean = false,
    readOnly: Boolean = false,
    archived: Boolean = false,
    subagent: Boolean = false,
): Boolean {
    if (readOnly || archived) return false
    if (session == null) return true
    return session.canSend || canResumeOnSend(
        session = session,
        machine = machine,
        assistant = assistant,
        readOnly = readOnly,
        archived = archived,
        subagent = subagent,
    )
}

/**
 * Builds the `POST /api/v1/sessions` resume request for a stopped Agent (#40706), prioritizing any queued
 * `pending_permission_mode` over legacy `bypassPending` and stale effective `permissionMode`
 * (docs/protocol/protocol.md "Session mode changes"), alongside saved model or effort changes.
 */
fun stoppedResumeStartRequest(session: Session): AgentStartRequest {
    val pendingPermissionMode = session.pendingPermissionMode?.trim()?.takeIf(String::isNotBlank)
    val permissionMode = when {
        pendingPermissionMode != null -> pendingPermissionMode
        session.bypassPending -> "bypassPermissions"
        else -> session.permissionMode?.trim()?.takeIf(String::isNotBlank)
    }
    val model = session.pendingSwitch?.model?.takeIf(String::isNotBlank)
        ?: session.requestedModel?.takeIf(String::isNotBlank)
    val effort = session.pendingSwitch?.effort?.takeIf(String::isNotBlank)
        ?: session.effort?.takeIf(String::isNotBlank)
    return AgentStartRequest(
        machineId = session.machineId,
        cwd = session.cwd,
        launcher = session.launcher.orEmpty(),
        permissionMode = permissionMode,
        effort = effort,
        resumeSessionId = session.sessionId,
        model = model,
    )
}

/** Classification of why background resume of a stopped Agent did not yield a ready session. */
enum class StoppedResumeFailureKind {
    Rejected,
    Unavailable,
    Pending,
    Uncertain,
}

/**
 * Failure raised when background resume of a stopped Agent cannot complete before sending a message.
 * Kept top-level so release shrinkers preserve its name cleanly.
 */
class StoppedAgentResumeException(
    val kind: StoppedResumeFailureKind,
    val hubMessage: CoreText? = null,
    cause: Throwable? = null,
) : Exception(hubMessage?.shown ?: kind.name, cause)

/**
 * Coordinates background resume of stopped Agents with per-session single-flight deduplication (#40706).
 *
 * Concurrent callers for the same [SessionKey] await the active resume instead of issuing duplicate
 * `POST /api/v1/sessions` requests. If the owning caller is cancelled while another caller is still waiting,
 * the waiting caller cleanly takes over and starts a fresh attempt.
 */
class StoppedAgentResumeCoordinator(
    private val creation: () -> AgentCreationService?,
    private val operationIdFactory: () -> String = { UUID.randomUUID().toString() },
    private val onResumed: (suspend (previous: SessionKey, resumed: Session) -> Unit)? = null,
) {
    private val lock = Mutex()
    private val inFlight = LinkedHashMap<SessionKey, CompletableDeferred<Result<Session>>>()
    private val activeKeys = HashSet<SessionKey>()

    /** True while a resume request is currently in flight for [key]. */
    fun isResuming(key: SessionKey): Boolean = synchronized(activeKeys) { key in activeKeys }

    suspend fun resume(session: Session): Session {
        val key = session.key
        while (true) {
            currentCoroutineContext().ensureActive()
            var owner = false
            val deferred = lock.withLock {
                inFlight[key]?.let { return@withLock it }
                owner = true
                synchronized(activeKeys) { activeKeys.add(key) }
                CompletableDeferred<Result<Session>>().also { inFlight[key] = it }
            }
            if (!owner) {
                val joined = deferred.await()
                val error = joined.exceptionOrNull()
                if (error is CancellationException && currentCoroutineContext().isActive) {
                    continue
                }
                return joined.getOrThrow()
            }
            var outcome: Result<Session>? = null
            try {
                val service = creation() ?: throw StoppedAgentResumeException(StoppedResumeFailureKind.Unavailable)
                val request = stoppedResumeStartRequest(session)
                val result = service.start(request, operationIdFactory())
                val resumed = when (result) {
                    is AgentStartResult.Created -> result.session
                    is AgentStartResult.Rejected ->
                        throw StoppedAgentResumeException(StoppedResumeFailureKind.Rejected, result.message)
                    AgentStartResult.Pending ->
                        throw StoppedAgentResumeException(StoppedResumeFailureKind.Pending)
                    AgentStartResult.Unknown ->
                        throw StoppedAgentResumeException(StoppedResumeFailureKind.Uncertain)
                }
                onResumed?.invoke(key, resumed)
                outcome = Result.success(resumed)
                return resumed
            } catch (cancelled: CancellationException) {
                outcome = Result.failure(cancelled)
                throw cancelled
            } catch (error: Throwable) {
                outcome = Result.failure(error)
                throw error
            } finally {
                withContext(NonCancellable) {
                    lock.withLock {
                        if (inFlight[key] === deferred) {
                            inFlight.remove(key)
                            synchronized(activeKeys) { activeKeys.remove(key) }
                        }
                    }
                }
                deferred.complete(outcome ?: Result.failure(CancellationException("Resume cancelled")))
            }
        }
    }
}
