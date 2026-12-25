package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.project
import persona.core.moduleapi.secondaryPlacementForm

/**
 * The optional surfaces of one Android conversation, shared with the Settings preview.
 * The header keeps its last snapshot. Action surfaces require an accepted writable layout.
 * Send, interrupt, pending decisions and recovery stay with the page, outside these projections.
 */
class ConversationShell(state: UIPlacementEditorState?, val form: UIPlacementFormFactor) {
    val actionSnapshot = state?.chatActionsSnapshot()
    internal val readOnlyLayout = state?.access == UIPlacementAccess.ReadOnly
    internal val reactionVisibility by lazy {
        if (readOnlyLayout) state?.snapshot?.let { layout ->
            layout.project(MessageFooterAction.region, form).entries
                .firstOrNull { it.id == MessageFooterAction.React.id }?.visibility ?: MessageFooterAction.React.defaultVisibility
        } else actionSnapshot?.let { messages.choice(MessageFooterAction.React) }
    }
    val header by lazy { ConversationHeaderPlacement(state?.snapshot, form) }
    val messages by lazy { ChatActionPlacement(actionSnapshot, form, MessageFooterAction.region) }
    val composer by lazy { ChatActionPlacement(actionSnapshot, form, ComposerTool.region) }
    val sidebar by lazy { SecondaryPlacement(actionSnapshot, form, SecondaryPlacementRegion.SidebarConversations) }
    val delivery by lazy { SecondaryPlacement(actionSnapshot, form, SecondaryPlacementRegion.Delivery) }
}

// A page collects its own Hub once, including embedded chats. Standalone controls read their ambient Hub.
internal val LocalConversationShell = compositionLocalOf<ConversationShell?> { null }

@Composable
internal fun currentConversationShell(): ConversationShell {
    return LocalConversationShell.current ?: rememberConversationShell()
}

@Composable
fun rememberConversationShell(): ConversationShell {
    val source = LocalUIPlacementState.current
    val state = key(source) { source?.collectAsStateWithLifecycle()?.value }
    val form = secondaryPlacementForm()
    return remember(state, form) { ConversationShell(state, form) }
}
