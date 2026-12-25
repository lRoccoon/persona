package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CoroutineScope
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.AgentState
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.api.ChatRepository
import persona.core.designsystem.LocalHubFeatures
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ChatSnapshot
import persona.core.domain.lines.EmptyResponseGuards
import persona.core.domain.lines.compactResendKind
import persona.core.domain.sort.isStoppedAgent

/** Row actions prepared outside the large page composable, with the same state owners and remember keys. */
internal class ChatRowActionPreparation(
    val menu: MessageMenuState,
    val viewer: MutableState<ViewerRequest?>,
    val actions: ChatRowActions,
    val retryId: String?,
    val exhausted: ExhaustedRecovery?,
    val turnFix: TurnErrorFix?,
)

@Composable
internal fun rememberChatRowActionPreparation(
    key: SessionKey,
    repository: ChatRepository,
    chrome: ChatChromeBindings,
    scope: CoroutineScope,
    renderStyle: ChatRenderStyle,
    session: Session?,
    projection: ChatSnapshot,
    readOnly: Boolean,
    canSend: Boolean,
    pending: Boolean,
    currentItems: () -> List<Item>,
    menu: MessageMenuState,
    emptyGuards: EmptyResponseGuards = EmptyResponseGuards(),
    snapshotEnded: Boolean = false,
    snapshotReplaced: Boolean = false,
    onRetry: (String) -> Unit,
    compactResendController: CompactResendController? = null,
    blocked: Boolean = false,
    offline: Boolean = false,
    routed: Boolean = false,
    working: Boolean = false,
    outgoing: Boolean = false,
    conversationLauncher: String? = null,
    conversationModel: String? = null,
): ChatRowActionPreparation {
    val viewer = remember { mutableStateOf<ViewerRequest?>(null) }
    val photos = remember(chrome.files, key, session?.cwd) {
        chrome.files?.let { AttachedPhotos(it, key.machineId, session?.cwd.orEmpty()) }
    }
    val localCacheDir = androidx.compose.ui.platform.LocalContext.current.cacheDir
    val localImages = remember(chrome.files, chrome.hubScope, key.machineId, session?.cwd, localCacheDir) {
        chrome.files?.let { LocalMarkdownImages(it, chrome.hubScope, key.machineId, session?.cwd.orEmpty(), localCacheDir) }
    }
    val lastLine = projection.lines.lastOrNull()
    val lastApiError = lastLine as? ChatLine.ApiError
    val lastCompactEligibleRow = (lastLine as? ChatLine.Row)?.takeIf { it.row.type == "reply" || it.row.type == "notice" }
    val tailCompactLineId = when {
        lastApiError != null -> lastApiError.id
        lastCompactEligibleRow != null && compactResendKind(null, session?.turnErrorCode) != null -> lastCompactEligibleRow.id
        else -> null
    }
    val tailCompactKind = if (tailCompactLineId != null) {
        compactResendKind(lastApiError?.info?.code, session?.turnErrorCode)
    } else null
    val isAssistant = renderStyle == ChatRenderStyle.Assistant || session?.assistant == true
    val hubFeatures = chrome.connection?.lastHello?.features ?: LocalHubFeatures.current
    val compactSupport = remember(
        session, isAssistant, hubFeatures, chrome.assistantManagement != null,
        blocked, offline, readOnly, canSend, routed, working, outgoing, snapshotEnded, snapshotReplaced,
    ) {
        compactResendSupport(
            session = session,
            opts = CompactResendOptions(
                assistant = isAssistant,
                hubSupportsAssistantCompact = ASSISTANT_COMPACT_FEATURE in hubFeatures,
                hasAssistantManagement = chrome.assistantManagement != null,
                blocked = blocked,
                offline = offline,
                composerDisabled = readOnly || !canSend,
                routed = routed,
                working = working,
                outgoing = outgoing,
                stopped = session?.isStoppedAgent == true || snapshotEnded || snapshotReplaced,
            ),
        )
    }
    val compactUi = compactResendController?.uiState?.value ?: CompactResendUiState()
    LaunchedEffect(compactResendController, tailCompactLineId) {
        compactResendController?.clearErrorIfLineChanged(tailCompactLineId)
    }
    val compactResendAction: CompactResendAction? = if (tailCompactLineId != null && tailCompactKind != null) {
        val rawItems = currentItems()
        val candidate = compactResendController?.candidateFor(projection.lines, rawItems, tailCompactLineId)
            ?: failedTurnToResend(projection.lines, rawItems, tailCompactLineId)
        val effectivePhase = when {
            compactUi.lineId == tailCompactLineId && compactUi.busy -> compactUi.phase
            isAssistant && session?.compaction?.running == true -> CompactResendPhase.Compacting
            else -> CompactResendPhase.Idle
        }
        val offered = (effectivePhase != CompactResendPhase.Idle) ||
            (compactSupport.supported && canResendFailedTurn(candidate) && compactResendController != null)
        val errorMessage = compactUi.errorMessage?.takeIf { compactUi.lineId == tailCompactLineId }
        val mode = compactSupport.mode
        CompactResendAction(
            lineId = tailCompactLineId,
            kind = tailCompactKind,
            offered = offered,
            phase = effectivePhase,
            errorMessage = errorMessage,
            onTrigger = {
                if (mode != null && compactResendController != null) {
                    compactResendController.trigger(
                        lineId = tailCompactLineId,
                        mode = mode,
                        lines = projection.lines,
                        rawItems = currentItems(),
                        launcher = conversationLauncher,
                        model = conversationModel,
                    )
                }
            },
        )
    } else null
    val rawTurnFix = remember(projection.lines, tailCompactKind) {
        if (tailCompactKind != null) null
        else (projection.lines.lastOrNull() as? ChatLine.ApiError)
            ?.takeIf { it.info.toolSearchUnsupported }?.let { TurnErrorFix.ToolSearchUnsupported }
    }
    val turnFix = if (!readOnly && session?.unlisted != true && tailCompactKind == null && renderStyle == ChatRenderStyle.Assistant) {
        if (session?.turnErrorCode.isNullOrBlank()) rawTurnFix else TurnErrorFix.of(session.turnErrorCode)
    } else null
    val exhausted = remember(projection.lines, session?.modelFallback, tailCompactKind) {
        if (tailCompactKind != null) null else exhaustedRecovery(projection.lines, session?.modelFallback)
    }
    val retryAllowed = !readOnly && canSend && session?.turnErrorCode != FALLBACK_UNAVAILABLE && tailCompactKind == null
    val retryId = remember(projection.lines, pending, retryAllowed, exhausted != null, turnFix, session?.turnErrorCode) {
        retryLine(projection.lines, pending, retryAllowed, exhausted = exhausted != null, turnFix = turnFix,
            sessionTurnErrorCode = session?.turnErrorCode)
    }
    val pathPresence = remember(chrome.files, key, session?.cwd, chrome.onOpenPath != null) {
        val files = chrome.files
        val cwd = session?.cwd.orEmpty().ifBlank { "~" }
        if (files == null || key.machineId.isBlank() || chrome.onOpenPath == null) null
        else PathPresence(scope, { paths -> files.stat(key.machineId, cwd, paths) })
    }
    val continueText = stringResource(R.string.chat_screen_continue_message)
    val imageDescription = stringResource(R.string.chat_content_image)
    val replyImages = remember(key, repository) { (repository as? ChatLocalStorage)?.replyImages(key) }
        ?.collectAsStateWithLifecycle(initialValue = null)?.value
    val localHubFeatures = LocalHubFeatures.current
    val replyImageFeatures = replyImages?.features?.collectAsStateWithLifecycle()?.value.orEmpty()
    val effectiveFeatures = replyImageFeatures.ifEmpty {
        localHubFeatures.ifEmpty { chrome.connection?.lastHello?.features.orEmpty() }
    }
    val supportsFileThumb = FILE_THUMB_FEATURE in effectiveFeatures
    val currentViewer by rememberUpdatedState(viewer)
    val retryBusy = pending ||
        projection.liveTurnId != null ||
        session?.agentState == AgentState.Working ||
        session?.view?.phase == AgentPhase.Working
    val canRetryEmpty = canRetryEmptyResponse(
        readOnly = readOnly,
        canSend = canSend,
        pending = retryBusy,
        guards = emptyGuards,
        stoppedAgent = session?.isStoppedAgent == true,
        ended = snapshotEnded,
        replaced = snapshotReplaced,
    )
    val emptyRetryLineId = remember(projection.lines, canRetryEmpty) {
        emptyRetryLine(projection.lines, canRetryEmpty)
    }
    val currentSend by rememberUpdatedState(onRetry)
    val actions = rememberChatRowActions(key, repository, replyImages, localImages, photos, retryId, exhausted,
        chrome.onOpenPath, pathPresence, chrome.files, session?.cwd, chrome.onOpenPath,
        { images, index -> currentViewer.value = ViewerRequest(images, index) }, currentItems, menu,
        { currentSend(continueText) }, imageDescription,
        emptyRetryLineId = emptyRetryLineId, onRetryEmpty = { currentSend(it) },
        compactResend = compactResendAction, supportsFileThumb = supportsFileThumb)
    return ChatRowActionPreparation(menu, viewer, actions, retryId, exhausted, turnFix)
}
