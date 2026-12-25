package persona.feature.chat

import androidx.compose.runtime.*
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.flow.dropWhile
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.map
import persona.core.contracts.GroupKeys
import persona.core.contracts.MessageReactionsEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MessageReactionsApi
import persona.core.contracts.api.ReactionCache
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.MessageReactionStrip
import persona.core.designsystem.R as DesignR

class ReactionService(
    val connection: HubConnection,
    val hubId: String,
    val api: (SessionKey, String) -> MessageReactionsApi,
    val cache: (SessionKey, String) -> ReactionCache,
)

internal val LocalMessageReactions = compositionLocalOf<ChatReactions?> { null }
internal class ChatReactions(val store: MessageReactionStore, val writable: Boolean)

@Composable
internal fun rememberChatReactions(
    service: ReactionService?,
    session: SessionKey,
    history: String?,
    manager: String?,
    choice: AssistantManagerChoice.Choice,
    writable: Boolean,
    shell: ConversationShell,
    onNotice: (String) -> Unit,
): ChatReactions? {
    if (service == null) return null
    val roster = choice.takeIf { it.hubId == service.hubId }
    val defaultId = roster?.defaultId?.takeIf { it.isNotBlank() } ?: ManagerRoster.ASSISTANT_MANAGER
    val owner = manager?.takeIf { it.isNotBlank() } ?: roster?.shown ?: defaultId
    val connection = service.connection
    val socket = connection.currentHello.collectAsState().value
    val hello = socket?.hello
    if (hello != null && "message_reactions" !in hello.features) return null
    // On disconnect the public placement reader drops its snapshot. Preserve only the last
    // accepted visibility in this exact scope, never the permission to mutate.
    var visibleOffline by remember(service, session, history, owner, choice.generation, shell.form) { mutableStateOf(false) }
    val visibility = shell.reactionVisibility
    if (visibility != null) SideEffect { visibleOffline = visibility != UIPlacementVisibility.Hidden }
    // Read-only principals do not receive a public layout owner. Their session GET authorizes
    // passive rows only. An explicit layout, including Hidden, always takes precedence.
    val passive = hello?.readOnly == true && shell.readOnlyLayout
    if (visibility == UIPlacementVisibility.Hidden || visibility == null && !passive && !(hello == null && visibleOffline)) return null
    val remote = GroupKeys.rawKey(session)
    val error = stringResource(DesignR.string.designsystem_reaction_failed)
    val failure by rememberUpdatedState { onNotice(error) }
    return key(service, session, history, owner, defaultId, choice.generation) {
        val scope = rememberCoroutineScope()
        val store = remember {
            MessageReactionStore(service.api(remote, owner), service.cache(remote, owner), history, scope) { failure() }
        }
        LaunchedEffect(store) {
            val changes = connection.events.filterIsInstance<MessageReactionsEvent>().filter {
                it.machineId == remote.machineId && it.sessionId == remote.sessionId &&
                    (it.manager?.takeIf(String::isNotBlank) ?: defaultId) == owner
            }
            val reconnects = connection.currentHello.dropWhile { it === socket }.filterNotNull().map { Unit }
            store.observe(changes, reconnects)
        }
        val enabled = writable && hello != null && !hello.readOnly && shell.actionSnapshot != null
        remember(store, enabled) { ChatReactions(store, enabled) }
    }
}

internal class MessageReactions(val view: ReactionView, val select: (String) -> Unit) {
    @Composable
    fun Summary(interactive: Boolean = true) {
        val owner = view.owner
        MessageReactionStrip(owner, view.assistant, view.pending,
            if (interactive && view.writable && owner != null) ({ select(owner) }) else null)
    }
}

@Composable
internal fun reactionsFor(target: MessageTarget): MessageReactions? {
    val chat = LocalMessageReactions.current ?: return null
    if (target.pending != null || target.id == LocalLiveAnswerId.current || LocalInPicture.current) return null
    val source = LocalStarredChatContext.current?.reactionSource(target.starItem) ?: return null
    val state = chat.store.state.collectAsState()
    val view by remember(state, source) { derivedStateOf { state.value.view(source) } }
    return MessageReactions(view.copy(writable = view.writable && chat.writable)) { key ->
        if (chat.writable) chat.store.choose(source, key)
    }
}
