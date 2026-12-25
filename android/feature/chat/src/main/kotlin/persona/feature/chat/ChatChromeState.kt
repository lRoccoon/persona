package persona.feature.chat

import androidx.compose.ui.platform.LocalResources
import android.content.res.Resources
import androidx.compose.runtime.*
import persona.core.designsystem.operationFeedback
import persona.core.domain.FailureAction
import persona.core.domain.answer.Delegated
import persona.core.contracts.*
import persona.core.contracts.api.*
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.domain.sort.PaneOrder
import persona.core.domain.engines.canRenameTab
import persona.core.domain.sort.SessionRename
import persona.core.domain.sort.SessionRenamer
import persona.core.domain.sort.launcherOf
import persona.core.domain.sort.tabKey

internal fun spaceCompanions(session: Session?, sessions: List<Session>): List<Session> {
    if (session == null) return emptyList()
    val space = session.spaceId?.takeIf(String::isNotBlank) ?: return emptyList()
    val listed = (sessions + session).mapTo(HashSet()) { it.key }
    return sessions.filter { other ->
        other.machineId == session.machineId && other.key != session.key && !other.assistant &&
            other.spaceId?.takeIf(String::isNotBlank) == space &&
            other.foldedUnderKey?.let { it in listed } != true
    // tab by tab, a tab's agents together by their place in it (#2515, as the web's tab groups): the launcher first
    }.sortedWith(compareBy<Session> { it.slotIndex ?: Int.MAX_VALUE }.thenBy { it.slotId.orEmpty() }.then(PaneOrder))
}

/** How a companion sits in its tab's group (#2515): the launcher, one of the panes it split off, or alone. */
internal enum class CompanionPlace { Launcher, Branch, Alone }

/**
 * Each companion's place, counting the open session too: a tab of two agents, this one and a companion, still has its
 * launcher (launcherOf). Without a launcher (the top-left pane is a shell) the tab's agents are peers, all [Alone].
 */
internal fun companionPlaces(session: Session?, companions: List<Session>): Map<SessionKey, CompanionPlace> {
    val all = (listOfNotNull(session) + companions).filter { it.tabKey != null }
    return all.groupBy { it.tabKey!! }.values.flatMap { tab ->
        val panes = tab.sortedWith(PaneOrder)
        val launcher = launcherOf(panes) { it }
        panes.map { it.key to when { launcher == null -> CompanionPlace.Alone; it.key == launcher.key -> CompanionPlace.Launcher; else -> CompanionPlace.Branch } }
    }.toMap()
}

internal fun connectionTitle(res: Resources, state: ConnectionState?): String? = when (state) {
    null, ConnectionState.Online -> null
    ConnectionState.Connecting -> res.getString(R.string.chat_connection_connecting)
    ConnectionState.Updating -> res.getString(R.string.chat_connection_updating)
    ConnectionState.WaitingForNetwork -> res.getString(R.string.chat_connection_waiting_network)
    ConnectionState.NeedsLocalNetworkPermission -> res.getString(R.string.chat_connection_local_network)
    ConnectionState.CertificateMismatch -> res.getString(R.string.chat_connection_certificate)
    ConnectionState.Revoked -> res.getString(R.string.chat_connection_revoked)
    ConnectionState.AppTooOld -> res.getString(R.string.chat_connection_app_too_old)
    ConnectionState.HubTooOld -> res.getString(R.string.chat_connection_hub_too_old)
}

/** The header's word for a connection that is not online, in the page's language. */
@Composable
internal fun connectionTitle(state: ConnectionState?): String? = connectionTitle(LocalResources.current, state)

internal class ChatChromeState(
    private val res: Resources,
    private val actions: ChatActions?, private val scope: CoroutineScope,
    private val refresh: suspend () -> Unit, private val onClosed: () -> Unit,
    private val renamer: SessionRenamer? = null,
    /** The answers the assistant gave and Change answer, for Session info's questions it answered; none in previews. */
    val interactions: InteractionCenter? = null,
    /** Immediately reconciles local session state when `POST …/modes` returns `applied == "resume"` (#28559). */
    private val onModesReconciled: ((Session, ChatAction.Modes) -> Unit)? = null,
) {
    var busy by mutableStateOf(false); private set
    var muted by mutableStateOf<Boolean?>(null); private set
    var notice by mutableStateOf<String?>(null)
    var pending by mutableStateOf<ChatAction?>(null); private set
    val available get() = actions != null && !busy && pending == null
    val canRename get() = renamer != null && !busy && pending == null

    fun rename(
        session: Session,
        title: String?,
        tabName: String?,
        canRenameTab: Boolean = session.canRenameTab(),
    ) {
        if (session.unlisted) return
        val service = renamer ?: return
        val edit = SessionRename.changes(session, title, tabName, canRenameTab = canRenameTab)
        if (!canRename || !edit.changed) return
        busy = true
        scope.launch {
            try {
                if (service.rename(session, edit.title, edit.tabName, canRenameTab = canRenameTab)) notice = res.getString(R.string.chat_action_renamed)
            } catch (error: CancellationException) { throw error }
            catch (error: Exception) { notice = operationFeedback(error).text.resolve(res) }
            finally { busy = false }
        }
    }

    fun renameUnified(
        session: Session,
        name: String,
        canRenameTab: Boolean = session.canRenameTab(),
    ) {
        if (session.unlisted) return
        val service = renamer ?: return
        val edit = SessionRename.unifiedChanges(session, name, canRenameTab = canRenameTab)
        if (!canRename || !edit.changed) return
        busy = true
        scope.launch {
            try {
                if (service.renameUnified(session, name, canRenameTab = canRenameTab)) notice = res.getString(R.string.chat_action_renamed)
            } catch (error: CancellationException) { throw error }
            catch (error: Exception) { notice = operationFeedback(error).text.resolve(res) }
            finally { busy = false }
        }
    }

    /** "Session info" (GET …/info); fails when the actions are not wired, which the sheet says. */
    suspend fun info(session: Session): SessionInfo =
        actions?.info(session) ?: throw UnsupportedOperationException(res.getString(R.string.chat_action_info_unavailable))

    /** Session info's questions the assistant answered for this session ([Delegated.history]); none without the actions. */
    suspend fun delegatedAnswers(session: Session): List<DelegatedAnswer> =
        Delegated.history(actions?.interactionHistory(session).orEmpty())

    /** Session info's standing authorizations for the hub/manager owning [session]; null when unavailable. */
    suspend fun standingAuthorizations(session: Session): StandingAuthorizationList? =
        actions?.standingAuthorizations(session)

    /** Revokes one standing authorization on the hub/manager owning [session]. */
    suspend fun revokeStandingAuthorization(session: Session, id: String) {
        actions?.revokeStandingAuthorization(session, id)
            ?: throw UnsupportedOperationException(res.getString(R.string.chat_action_info_unavailable))
    }

    suspend fun loadMute(session: Session) {
        if (session.unlisted) return
        try { muted = actions?.isMuted(session) }
        catch (error: CancellationException) { throw error }
        catch (_: Exception) { muted = null }
    }

    /** [onFinish]: called once the action ran, with whether it went through; not called when nothing was sent. */
    fun run(session: Session, action: ChatAction, verify: Boolean = false, onFinish: (Boolean) -> Unit = {}) {
        val service = actions ?: return
        if (session.unlisted || busy || (!verify && pending != null)) return
        busy = true
        var done = false
        scope.launch {
            try {
                when (val result = if (verify) service.verify(session, action) else service.execute(session, action)) {
                    ChatActionResult.Done, is ChatActionResult.ModesDone -> {
                        done = true
                        pending = null
                        val applied = result.modesApplied
                        if (action is ChatAction.Modes && applied == ChatActionResult.APPLIED_RESUME) {
                            onModesReconciled?.invoke(SessionModes.reconcileResume(session, action), action)
                        }
                        notice = res.getString(when (action) {
                            ChatAction.Interrupt -> R.string.chat_action_interrupt_sent
                            is ChatAction.Rename -> R.string.chat_action_renamed
                            is ChatAction.Mute -> if (action.muted) R.string.chat_action_muted else R.string.chat_action_unmuted
                            is ChatAction.Modes -> if (applied == ChatActionResult.APPLIED_RESUME) {
                                R.string.chat_action_modes_saved_next_start
                            } else {
                                R.string.chat_action_modes_updated
                            }
                            ChatAction.Close -> R.string.chat_action_closed
                            ChatAction.Attach -> R.string.chat_action_attached
                            ChatAction.Delete -> R.string.chat_action_deleted
                        })
                        if (action is ChatAction.Mute) muted = action.muted
                        if (action == ChatAction.Close || action == ChatAction.Delete) onClosed()
                        else try { refresh() } catch (error: CancellationException) { throw error }
                        catch (_: Exception) {
                            if (applied != ChatActionResult.APPLIED_RESUME) {
                                notice = res.getString(R.string.chat_action_done_refresh_later)
                            }
                        }
                    }
                    ChatActionResult.Unknown -> { pending = action; notice = res.getString(R.string.chat_action_unknown) }
                    is ChatActionResult.Failed -> {
                        val feedback = result.cause?.let { operationFeedback(it) }
                        pending = action.takeIf { feedback?.action == FailureAction.Verify }
                        notice = feedback?.text?.resolve(res) ?: result.reason.shown
                    }
                }
            } catch (error: CancellationException) { throw error }
            catch (error: Exception) {
                val feedback = operationFeedback(error)
                pending = action.takeIf { feedback.action == FailureAction.Verify }
                notice = feedback.text.resolve(res)
            }
            finally { busy = false; onFinish(done) }
        }
    }
}
