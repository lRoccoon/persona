package persona.feature.assistant

import android.content.res.Resources
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.ConversationPin
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.Haptic
import persona.core.designsystem.JToastState
import persona.core.designsystem.operationFeedback

/** Existing hub conversation mutations, with the page's optimistic state and feedback callbacks. */
internal class AssistantConversationMutations(
    private val management: AssistantManagement?,
    private val repository: AssistantRepository,
    private val scope: CoroutineScope,
    private val haptics: (Haptic) -> Unit,
    private val feedback: AppFeedback?,
    private val toast: JToastState,
    private val resources: Resources,
    private val onFailure: ((Exception) -> Unit)? = null,
) {
    private fun failed(error: Exception) {
        onFailure?.invoke(error)
        if (feedback?.failure(error) != true) toast.show(FeedbackNotice(
            operationFeedback(error).text.resolve(resources), style = FeedbackStyle.Error))
    }

    // One archive/undo state machine for both the page root and the standalone sidebar (#33698).
    private val archiveCoordinator = ConversationArchiveCoordinator(
        scope = scope,
        repository = repository,
        management = management,
        haptics = haptics,
        feedback = feedback,
        toast = toast,
        presentError = { error -> failed(error) },
        // The page scope can be a multi-thread IO scope; all mask/navigation/toast callbacks must stay on the main
        // thread even though the write state machine runs on that scope (#33698 third-round P0).
        uiContext = Dispatchers.Main.immediate,
    )

    fun archive(
        session: Session,
        archivedWords: String,
        undoWords: String,
        interaction: ConversationArchiveCoordinator.Interaction,
    ) {
        // No hub management (demo / unavailable): keep the old silent no-op instead of showing an Undo notice.
        if (session.unlisted) return
        management ?: return
        archiveCoordinator.archive(session.key, archivedWords, undoWords, interaction)
    }

    private fun notifySuccess(message: String) {
        if (feedback?.notice(message, FeedbackStyle.Success) != true) {
            toast.show(FeedbackNotice(message, style = FeedbackStyle.Success))
        }
    }

    fun togglePin(session: Session, currentlyPinned: Boolean, currentPins: List<ConversationPin>) {
        if (session.unlisted) return
        val api = management ?: return
        val nextPins = if (currentlyPinned) {
            currentPins.filterNot { it.conversationId == session.sessionId }
        } else {
            listOf(ConversationPin(session.sessionId, session.machineId)) +
                currentPins.filterNot { it.conversationId == session.sessionId }
        }
        haptics(Haptic.Tap)
        scope.launch {
            var updatePins: suspend (List<ConversationPin>) -> Unit = {}
            try {
                updatePins = repository.conversationPinsUpdater()
                updatePins(nextPins)
                if (currentlyPinned) api.unpinConversation(session.key) else api.pinConversation(session.key)
                notifySuccess(resources.getString(
                    if (currentlyPinned) R.string.assistant_unpinned_notice else R.string.assistant_pinned_notice,
                ))
                assistantAttempt { repository.refresh() }
            } catch (cancelled: CancellationException) {
                withContext(NonCancellable) { updatePins(currentPins) }
                throw cancelled
            } catch (error: Exception) {
                updatePins(currentPins)
                assistantAttempt { repository.refresh() }
                failed(error)
            }
        }
    }

    fun setLeader(session: Session, leaders: List<String>) {
        if (session.unlisted) return
        val api = management ?: return
        val leader = session.sessionId in leaders
        scope.launch {
            try {
                if (leader) api.endDirection(session.key) else api.makeDirection(session.key)
                notifySuccess(resources.getString(
                    if (leader) R.string.assistant_ended_direction_notice else R.string.assistant_made_direction_notice,
                ))
                assistantAttempt { repository.refresh() }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                failed(error)
            }
        }
    }

    fun endDirectionAndPin(session: Session) {
        if (session.unlisted) return
        val api = management ?: return
        scope.launch {
            try {
                api.endDirectionAndPin(session.key)
                notifySuccess(resources.getString(R.string.assistant_converted_to_pin_notice))
                assistantAttempt { repository.refresh() }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                assistantAttempt { repository.refresh() }
                failed(error)
            }
        }
    }

    fun fileToDirection(session: Session, directionId: String, directionName: String?) {
        if (session.unlisted) return
        val api = management ?: return
        scope.launch {
            try {
                api.fileSessionToDirection(session.key, directionId)
                notifySuccess(
                    if (directionId.isBlank()) {
                        resources.getString(R.string.assistant_direction_removed_notice)
                    } else {
                        resources.getString(R.string.assistant_direction_filed_notice, directionName ?: directionId)
                    },
                )
                assistantAttempt { repository.refresh() }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                assistantAttempt { repository.refresh() }
                failed(error)
            }
        }
    }
}
