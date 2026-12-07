package persona.feature.inbox

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.InboxDoneTarget
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.inbox.buildInboxList
import persona.core.domain.inbox.orderHubInbox
import persona.core.inbox.InboxFoldedState
import persona.core.inbox.InboxSnapshot
import persona.core.inbox.LarkContentSource

internal data class InboxBulkView(
    val source: LarkContentSource?,
    val choice: AssistantManagerChoice.Choice,
    val filters: InboxListSettings,
)

@Composable
internal fun rememberInboxFoldedActions(
    repository: InboxRepository,
    view: InboxBulkView,
    assistant: CurrentAssistant,
    open: Boolean,
    active: Boolean,
): InboxFoldedActions {
    val scope = rememberCoroutineScope()
    val currentView = rememberUpdatedState(view)
    val currentAssistant = rememberUpdatedState(assistant)
    val currentActive = rememberUpdatedState(active)
    val actions = remember(repository, view.source) {
        InboxFoldedActions(repository, scope, view.source, { currentView.value }, { currentAssistant.value }, { currentActive.value })
    }
    LaunchedEffect(actions, open, active) { if (open && active) actions.open() }
    return actions
}

internal class InboxFoldedActions(
    private val repository: InboxRepository,
    private val scope: CoroutineScope,
    private val source: LarkContentSource?,
    private val currentView: () -> InboxBulkView,
    private val assistant: () -> CurrentAssistant,
    private val active: () -> Boolean,
) {
    private var reading by mutableStateOf(false)
    var showBulkRead by mutableStateOf(false)
        private set

    fun busy(state: InboxFoldedState): Boolean = reading || state == InboxFoldedState.Loading

    fun open() = readWhen(InboxFoldedState.Omitted)
    fun retry() = readWhen(InboxFoldedState.Failed)

    private fun readWhen(state: InboxFoldedState) {
        val before = repository.snapshot.value
        if (before.contentSource !== source || before.folded != state || reading) return
        launchRead()
    }

    // Confirm or send only after the complete projection has reached the same view that requested the action.
    fun withCompleteTargets(view: InboxBulkView, onlyFolded: Boolean = false, take: (List<InboxDoneTarget>) -> Unit) {
        val before = repository.snapshot.value
        if (before.contentSource !== source || busy(before.folded) || !active() || view != currentView()) return
        if (before.folded == InboxFoldedState.Loaded) {
            take(targets(before, view.filters, onlyFolded))
            return
        }
        showBulkRead = true
        launchRead {
            // The app's repository publishes an asynchronously mapped list, after the load call may have returned.
            val latest = repository.snapshot.first { it.contentSource !== source || it.folded == InboxFoldedState.Loaded }
            if (latest.contentSource === source && active() && view == currentView()) {
                take(targets(latest, view.filters, onlyFolded))
            }
        }
    }

    private fun launchRead(onLoaded: suspend () -> Unit = {}) {
        reading = true
        scope.launch {
            try {
                // The repository reports failed reads in the snapshot and preserves the visible list.
                try { repository.loadFolded(source) }
                catch (e: CancellationException) { throw e }
                catch (_: Exception) { return@launch }
                onLoaded()
            } finally {
                reading = false
            }
        }
    }

    private fun targets(snapshot: InboxSnapshot, filters: InboxListSettings, onlyFolded: Boolean): List<InboxDoneTarget> {
        val records = snapshot.ofAssistant(assistant()).records
        val byId = records.associateBy { it.item.id }
        val groups = buildInboxList(orderHubInbox(records.map { it.item }), settings = filters).groups
        if (!onlyFolded) return bulkTargets(groups, byId)
        // Older hubs use the working flag instead of the hub section. Those rows are shown under In progress.
        return bulkTargets(groups.filter { it.id == InboxBar.NOISE }, byId)
            .filterNot { byId[it.id]?.agentWorking == true }
    }
}
