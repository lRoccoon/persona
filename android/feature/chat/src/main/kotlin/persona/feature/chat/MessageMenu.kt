package persona.feature.chat

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.content.res.Resources
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import persona.core.contracts.Session
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.domain.ShareRedact
import persona.core.domain.rewind.EditActionLabel
import persona.core.domain.rewind.Rewind
import persona.core.domain.rewind.RewindEligibility
import persona.core.domain.sort.canSend
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JDialog
import persona.core.designsystem.LocalLargeWindowInput
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.swipeToReply
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.designsystem.onLongPress
import persona.core.designsystem.onSecondaryClickAt
import persona.core.designsystem.rememberCopy
import persona.core.designsystem.stableAlpha
import persona.core.moduleapi.PlacementAction
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.ConversationMenuSlots
import persona.core.moduleapi.asMenuActions

/**
 * A message the long-press menu is open for: [text] is what it says ("Copy" / "Select" / "Quote" / "Share" / "Use as context"
 * take it), [editText] what "Edit" puts back in the composer (its photos as attachments again), [user] for your own. [pending]: a
 * message only in the outbox (its id the client message id), in that delivery state. [time]: when it was said (the item's
 * `ts`), which its picture shows. "Forward" takes [raw] (the transcript's text, its quotes and tags included), [from] (who wrote
 * it when that is not the chat's Agent or Persona) and [cut] (the item the hub cut for the page, read whole when it goes).
 */
@Immutable
internal data class MessageTarget(
    val id: String, val text: String, val user: Boolean, val editText: String = text,
    val pending: DeliveryState? = null, val time: String? = null,
    val raw: String = text, val from: String? = null, val cut: String? = null,
    val starItem: persona.core.contracts.Item? = null,
    val hasImages: Boolean = false,
    val imageOnly: Boolean = false,
    val canonicalId: String = id,
    val selectionRowKey: String? = null,
)

/** Which message the long-press menu is open for (iOS `MessageMenu`); the page shows the menu, rows open it. */
@Stable
internal class MessageMenuState {
    val forwardPick = ForwardPick()
    var target by mutableStateOf<MessageTarget?>(null)
        private set

    /** The secondary press in window coordinates; touch and accessibility openings leave it null. */
    var pointerAnchor by mutableStateOf<Offset?>(null)
        private set

    /** What a swipe to the left or the quick action bar quotes with (iOS #1058); null where messages cannot be quoted (read-only). */
    var quote by mutableStateOf<((MessageTarget) -> Unit)?>(null)

    /** What "Quote" does with the words picked in a selected message (iOS Select Text › Quote): the message and the words; null where messages cannot be quoted. */
    var quoteWords by mutableStateOf<((MessageTarget, String) -> Unit)?>(null)

    /** What the user-bubble quick action bar edits with; null in read-only conversations. */
    var edit by mutableStateOf<((String) -> Unit)?>(null)

    /** Per-target edit dispatcher (in-place edit vs Edit as new, #18238); falls back to [edit]. */
    var editTarget by mutableStateOf<((MessageTarget) -> Unit)?>(null)

    /** Per-message rewind/edit eligibility evaluator (#18238); null preserves legacy action bar behavior. */
    var editEligibility by mutableStateOf<((MessageTarget) -> RewindEligibility?)?>(null)

    /** What the reply quick action bar branches to a new chat with; null when the session cannot fork. */
    var fork by mutableStateOf<((String) -> Unit)?>(null)

    /** Resolved by the same host that supplies the long-press menu. Read only for promoted actions. */
    var actionRows by mutableStateOf<((MessageTarget) -> List<Pair<MessageAction, JAction>>)?>(null)

    /** The historical sent user bubble whose compact action bar is currently expanded; at most one at a time. */
    var expandedUserBubbleId by mutableStateOf<String?>(null)
        private set

    fun toggleUserBubbleActions(id: String) {
        expandedUserBubbleId = if (expandedUserBubbleId == id) null else id
    }

    /**
     * The message whose words are selected where it is ("Select", iOS `LiftSelection.swift`, [SelectableWords]); at most one.
     * While it is, that message takes no long press, swipe or tap of its own: they would end the selection.
     */
    var selecting by mutableStateOf<MessageTarget?>(null)
        private set

    /** Where the selecting message is on the screen, for [endSelectionOnTapOutside]; written as it is laid out, not observed. */
    var selectingBounds: Rect = Rect.Zero

    var fromFooter by mutableStateOf(false)
        private set

    var reactionsOnly by mutableStateOf(false)
        private set

    fun openReactions(target: MessageTarget) {
        open(target, fromFooter = true)
        reactionsOnly = true
    }

    fun open(target: MessageTarget, fromFooter: Boolean = false) {
        reactionsOnly = false
        this.fromFooter = fromFooter
        this.target = target
        pointerAnchor = null
    }

    fun openAt(target: MessageTarget, anchor: Offset) {
        reactionsOnly = false
        fromFooter = false
        this.target = target
        pointerAnchor = anchor
    }

    fun close() {
        reactionsOnly = false
        target = null
        pointerAnchor = null
    }

    /** "Select": the menu goes and the message's words are selected where they are. */
    fun select(target: MessageTarget) {
        this.target = null
        pointerAnchor = null
        selecting = target
    }

    /** The selection is over; [id] guards a message that has gone from ending the selection of the one that followed it. */
    fun endSelection(id: String? = null) {
        if (id == null || selecting?.id == id) selecting = null
    }
}

/**
 * The pressable part of a message: a long press (or a right click, docs/android/android-design.md 3.1, or the
 * "More actions" long-click action accessibility services get) opens the menu, and the message dims while it is
 * open. Taps on links and buttons inside go to them, not here. While its words are selected in place ("Select",
 * [SelectableWords]) it has none of this: the long press, the swipe to quote and the dimming would fight the selection.
 */
@Composable
internal fun Modifier.messageMenu(target: MessageTarget?): Modifier {
    if (target == null || (target.text.isBlank() && !target.imageOnly)) return this
    val latest by rememberUpdatedState(target)
    return messageMenu(target.id, target.pending == null) { latest }
}

/** Resolve the full target when a virtual block's action runs so a new tail need not recompose every settled block. */
@Composable
internal fun Modifier.messageMenu(id: String, canQuote: Boolean, target: () -> MessageTarget?): Modifier {
    val menu = LocalChatRowActions.current?.menu ?: return this
    if (rememberSelecting(menu, id)) return this
    val haptics = LocalHapticFeedback.current
    val largeWindow = LocalLargeWindowInput.current
    val linkMenu = LocalChatLinkMenu.current
    val latest by rememberUpdatedState(target)
    val open = remember(menu, id, linkMenu, haptics) {
        {
            if (linkMenu?.isPressingLink != true && linkMenu?.target == null) {
                latest()?.let {
                    haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                    menu.open(it)
                }
            }
        }
    }
    val openSecondary = remember(menu, id, largeWindow, linkMenu, haptics) {
        { anchor: Offset ->
            if (linkMenu?.isPressingLink != true && linkMenu?.target == null) {
                latest()?.let {
                    haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                    if (largeWindow) menu.openAt(it, anchor) else menu.open(it)
                }
            }
        }
    }
    val placement = messageFooterPlacement()
    val quote = menu.quote?.takeIf { placement.choice(MessageFooterAction.Quote) != UIPlacementVisibility.Hidden }
    val label = stringResource(R.string.chat_menu_quote)
    return this.stableAlpha(if (menu.target?.id == id) 0.6f else 1f)
        .onSecondaryClickAt(openSecondary)
        .onLongPress(open, stringResource(R.string.chat_chrome_more), open)
        .then(if (quote != null && canQuote) Modifier.swipeToReply(label) {
            latest()?.let { menu.close(); quote(it) }
        } else Modifier)
}

/**
 * "Rewind to here" on your messages (#2436): [block] is why the session cannot right now (shown on the disabled row), null
 * when it can; [code] offers "Code and conversation" too (false where the node puts no files back, `Rewind.restoresCode`);
 * [run] asks the node to go back to before the message.
 */
@Immutable
internal data class RewindMenu(
    val block: String?,
    val code: Boolean = true,
    val assistant: Boolean = false,
    val run: (MessageTarget, RewindRestore) -> Unit,
)

/**
 * The message actions: a long-press action sheet, or a pointer menu at the secondary press in a large window. "Copy",
 * "Select" (the message's words selected where it is, [SelectableWords]), "Quote", "Forward" (#3901: to Persona or any Agent,
 * [onForward]), "Share", "Hand to Persona", "Use as context", and "Edit" / "Edit as new" on your own messages.
 */
@Composable
internal fun MessageMenuSheet(
    menu: MessageMenuState,
    writes: Boolean,
    /** "Quote": the message (its id and whose it is too), quoted over the composer. */
    onQuote: (MessageTarget) -> Unit,
    onEdit: (String) -> Unit,
    onContext: (String) -> Unit,
    /** "Forward": the message to Forward to; null where messages are not forwarded. */
    onForward: ((MessageTarget) -> Unit)?,
    onNotice: (String) -> Unit,
    onFork: ((String) -> Unit)? = null,
    rewind: RewindMenu? = null,
    /** "Delete" / "Cancel send" on a message only on this phone ([MessageTarget.pending]). */
    onDelete: ((MessageTarget) -> Unit)? = null,
    /** "Edit" on an unsent message only on this phone ([MessageTarget.pending]): pulls it out of the outbox into the composer. */
    onEditPending: ((MessageTarget) -> Unit)? = null,
    /** Who answers here and where: "Share" opens the message's picture across every style (iOS `MessageShareSheet`); without, it shares the text. */
    share: ShareCardSource? = null,
    /** Star state for the currently opened message: null = unavailable, false = offer Star, true = offer Unstar. */
    star: Boolean? = null,
    starFor: ((MessageTarget) -> Boolean?)? = null,
    /** Toggle star on [MessageTarget]; second argument is true when currently starred (unstar), false when unstarring -> star. */
    onStar: ((MessageTarget, Boolean) -> Unit)? = null,
    /** Per-target edit dispatcher (in-place edit vs Edit as new, #18238); null falls back to [onEdit]. */
    onEditTarget: ((MessageTarget) -> Unit)? = null,
    /** Per-message eligibility evaluator (#18238); null preserves legacy action behavior. */
    eligibilityOf: ((MessageTarget) -> RewindEligibility?)? = null,
    /** True while viewing a read-only historical branch (#18238). */
    viewingHistory: Boolean = false,
    /** "Select messages" (#9470): starts multi-select with the pressed message picked. */
    onSelectMessages: ((MessageTarget) -> Unit)? = null,
) {
    var sharing by remember { mutableStateOf<MessagePicture?>(null) }
    val pictures = share
    var rewinding by remember { mutableStateOf<MessageTarget?>(null) }
    var confirmCode by remember { mutableStateOf<MessageTarget?>(null) }
    val context = LocalContext.current
    val copy = rememberCopy()
    val target = menu.target
    val resources = LocalResources.current
    val layout = messageFooterPlacement()
    val usage = LocalReplyUsage.current
    val replyAnswers = LocalReplyAnswers.current
    val translationHost = LocalReplyTranslation.current
    val rowActions = LocalChatRowActions.current
    var usageOpen by remember { mutableStateOf<ReplyUsageView?>(null) }
    val separateCode = layout.separatesCodeRewind()
    val dontSend = PersonaTheme.style == AppStyle.Glass

    fun withPages(words: String, at: MessageTarget) = rowActions?.withPages(words, at, resources) ?: words
    fun actionRows(at: MessageTarget): List<Pair<MessageAction, JAction>> {
        val eligibility = eligibilityOf?.invoke(at)
        val replyUsage = usage[at.id]
        val starItem = at.starItem
        val canTranslateReply = translationHost != null &&
            !at.user &&
            at.pending == null &&
            starItem != null &&
            at.id in replyAnswers &&
            (at.text.isNotBlank() || at.cut != null)
        val translationState = if (canTranslateReply) translationHost?.stateOf(at.id) else null
        val translateChoice = layout.choice(MessageFooterAction.Translate)
        val showTranslateInMenu = canTranslateReply && when (translateChoice) {
            UIPlacementVisibility.More -> true
            UIPlacementVisibility.Pinned -> translationHost?.offersInlineButton(starItem) != true
            else -> false
        }
        val translateLabel = if (!showTranslateInMenu) null else when {
            translationState?.running == true -> resources.getString(R.string.chat_menu_stop_translating)
            translationState?.shown == true && translationState.visible -> resources.getString(R.string.chat_menu_show_original)
            else -> resources.getString(R.string.chat_menu_translate)
        }
        val extras = MessageExtras(
            fork = onFork != null, rewind = rewind != null, rewindBlock = rewind?.block,
            delete = onDelete != null, editPending = onEditPending != null, dontSend = dontSend,
            star = if (onStar == null) null else if (starFor == null) star else starFor(at),
            eligibility = eligibility, viewingHistory = viewingHistory,
            rewindCode = separateCode && (eligibility?.canRewindCode ?: (rewind?.code == true)),
            usage = replyUsage?.takeIf { layout.choice(MessageFooterAction.TurnUsage) == UIPlacementVisibility.More },
            translateLabel = translateLabel,
            selectMessages = onSelectMessages != null && canPickTarget(at),
        )
        return messageActionRows(at, writes, onForward != null, resources, extras) { action ->
            when (action) {
                MessageAction.Copy -> {
                    val copyText = if (translationState?.visible == true) translationState.copiedText() else at.text
                    copy(sanitizeMessageCopyOrShareText(withPages(copyText, at)), null)
                }
                MessageAction.Translate -> if (starItem != null) {
                    translationHost?.toggle(starItem, at, rowActions?.fullText)
                }
                MessageAction.Select -> menu.select(at)
                MessageAction.SelectMessages -> onSelectMessages?.invoke(at)
                MessageAction.Quote -> onQuote(at)
                MessageAction.Share -> {
                    val words = withPages(at.text, at)
                    if (pictures != null) { sharing = messagePicture(at, pictures, sharedText = words) }
                    else if (!shareText(context, words)) { onNotice(resources.getString(R.string.chat_menu_no_share)) }
                }
                MessageAction.Star -> onStar?.invoke(at, false)
                MessageAction.Unstar -> onStar?.invoke(at, true)
                MessageAction.Forward -> onForward?.invoke(at)
                MessageAction.Context -> onContext(withPages(at.text, at))
                MessageAction.Edit -> if (at.pending != null && onEditPending != null) onEditPending(at)
                    else onEditTarget?.invoke(at) ?: onEdit(at.editText)
                MessageAction.EditAsNew -> onEdit(at.editText)
                MessageAction.Fork -> onFork?.invoke(at.canonicalId)
                MessageAction.Rewind -> rewinding = at
                MessageAction.RewindCode -> confirmCode = at
                MessageAction.Delete -> onDelete?.invoke(at)
                MessageAction.Usage -> usageOpen = replyUsage
            }
        }
    }

    val latestRows by rememberUpdatedState<(MessageTarget) -> List<Pair<MessageAction, JAction>>> { actionRows(it) }
    val rowProvider = remember(menu) { { at: MessageTarget -> latestRows(at) } }
    SideEffect { menu.actionRows = rowProvider }
    val resolvedActions = target?.takeUnless { menu.reactionsOnly }?.let { at ->
        val native = actionRows(at).filter { (action, _) -> layout.inMessageMenu(action, menu.fromFooter) }
        // Modules keep their own availability and ordering at the end of the native menu.
        val moduleActions = ConversationMenuSlots.messageActions(at.canonicalId, at.text)
        layout.order(native) { it.first.placement.id }.map { it.second } + moduleActions.asMenuActions(menu::close)
    }.orEmpty()
    if (target != null) {
        val showPicker = menu.reactionsOnly || !menu.fromFooter ||
            layout.choice(MessageFooterAction.React) != UIPlacementVisibility.Pinned
        val reactions = if (showPicker) reactionsFor(target)?.takeIf { it.view.writable } else null
        if (resolvedActions.isNotEmpty() || reactions != null) {
            MessageMenuOverlay(menu.pointerAnchor, resolvedActions, reactions = reactions, onDismiss = menu::close)
        } else SideEffect { menu.close() }
    }
    usageOpen?.let { view ->
        persona.core.designsystem.JSheet(onDismiss = { usageOpen = null }, scrollable = true) { ReplyUsageDetails(view.lines) }
    }
    // Rewind confirmation: Agents supporting code rewind show the 2-option sheet; Assistant and conversation-only
    // Agents show a direct plain-language confirmation dialog (Track A, #18238).
    rewinding?.let { at ->
        val canCode = eligibilityOf?.invoke(at)?.canRewindCode ?: (rewind?.code != false)
        if (canCode && !separateCode && layout.choice(MessageFooterAction.RewindCode) != UIPlacementVisibility.Hidden) {
            JActionSheet(listOf(
                JAction(stringResource(R.string.chat_rewind_conversation), PhIcons.ArrowUUpLeft) { rewind?.run?.invoke(at, RewindRestore.Conversation) },
                JAction(stringResource(R.string.chat_rewind_code_and_conversation), PhIcons.ArrowUUpLeft, destructive = true) { confirmCode = at },
            ), onDismiss = { rewinding = null }, title = stringResource(R.string.chat_rewind_title))
        } else {
            JDialog(
                onDismiss = { rewinding = null },
                title = stringResource(R.string.chat_rewind_title),
                text = stringResource(
                    if (rewind?.assistant == true) R.string.chat_rewind_confirm_assistant_note
                    else R.string.chat_rewind_confirm_agent_note,
                ),
                confirm = stringResource(R.string.chat_rewind_conversation) to {
                    rewinding = null
                    rewind?.run?.invoke(at, RewindRestore.Conversation)
                },
            )
        }
    }
    confirmCode?.let { at ->
        JDialog(onDismiss = { confirmCode = null }, title = stringResource(R.string.chat_rewind_confirm_code),
            text = stringResource(R.string.chat_rewind_confirm_code_note),
            confirm = stringResource(R.string.chat_rewind_code_and_conversation) to {
                confirmCode = null
                rewind?.run?.invoke(at, RewindRestore.CodeAndConversation)
            }, destructive = true)
    }
    sharing?.let { MessageSharePage(it, onDismiss = { sharing = null }) }
}

/** The message [target] as its picture says it, from [source]'s conversation; [sharedText] is what Share Text sends. */
internal fun messagePicture(target: MessageTarget, source: ShareCardSource, sharedText: String = target.text): MessagePicture =
    MessagePicture(target.text, target.user, source.source, persona.core.contracts.parseTime(target.time), source.agent, source.mark, sharedText)

internal enum class MessageAction(@StringRes val label: Int, val placement: PlacementAction) {
    Copy(R.string.chat_menu_copy, MessageFooterAction.Copy),
    Translate(R.string.chat_menu_translate, MessageFooterAction.Translate),
    Select(R.string.chat_menu_select, MessageFooterAction.SelectText),
    Quote(R.string.chat_menu_quote, MessageFooterAction.Quote),
    Forward(R.string.chat_menu_forward, MessageFooterAction.Forward),
    Share(R.string.chat_menu_share, MessageFooterAction.ShareImage),
    Star(R.string.chat_menu_star, MessageFooterAction.Star),
    Unstar(R.string.chat_menu_unstar, MessageFooterAction.Star),
    Context(R.string.chat_menu_context, MessageFooterAction.UseAsContext),
    Edit(R.string.chat_menu_edit, MessageFooterAction.Edit),
    EditAsNew(R.string.chat_menu_edit_as_new, MessageFooterAction.Edit),
    Fork(R.string.chat_menu_fork, MessageFooterAction.Fork),
    Rewind(R.string.chat_menu_rewind, MessageFooterAction.RewindConversation),
    RewindCode(R.string.chat_rewind_code_and_conversation, MessageFooterAction.RewindCode),
    Delete(R.string.chat_delivery_delete, MessageFooterAction.Delete),
    Usage(R.string.chat_reply_details, MessageFooterAction.TurnUsage),
    SelectMessages(R.string.chat_export_select_messages, SecondaryAction.SelectMessages),
}

private fun ChatActionPlacement.separatesCodeRewind(): Boolean =
    choice(MessageFooterAction.RewindCode) == UIPlacementVisibility.Pinned ||
        choice(MessageFooterAction.RewindConversation) == UIPlacementVisibility.Hidden || orders(MessageFooterAction.RewindCode.id)

internal fun ChatActionPlacement.inMessageMenu(action: MessageAction, fromFooter: Boolean): Boolean =
    when (choice(action.placement)) {
        UIPlacementVisibility.Hidden -> false
        // The long-press menu remains available even when a message has no visible toolbar.
        // Translate is only emitted into actionRows when its inline button is hidden by text_lang (#21713).
        UIPlacementVisibility.Pinned -> !fromFooter || action == MessageAction.Translate || action.placement.defaultVisibility == UIPlacementVisibility.Pinned
        else -> true
    }

/**
 * The menu's session-wide extras (web MessageActions' ⋯): [fork] when the session can branch, [rewind] when "Rewind to here"
 * is offered (blocked for [rewindBlock] while it cannot), and optional per-message [eligibility] (#18238).
 */
internal data class MessageExtras(
    val fork: Boolean = false,
    val rewind: Boolean = false,
    val rewindBlock: String? = null,
    val delete: Boolean = false,
    /** Editing a message still in the local outbox pulls it back into the composer instead of duplicating it. */
    val editPending: Boolean = false,
    /** Deleting one still waiting reads "Don't send", the word of its mark's menu on Glass ([OutboxBubble], iOS); else "Cancel send". */
    val dontSend: Boolean = false,
    /** Starred messages state: null = unavailable, false = offer Star, true = offer Unstar. */
    val star: Boolean? = null,
    /** Per-message rewind/edit eligibility (#18238); null preserves legacy rules. */
    val eligibility: RewindEligibility? = null,
    /** True while viewing a read-only historical branch (#18238). */
    val viewingHistory: Boolean = false,
    val rewindCode: Boolean = false,
    val usage: ReplyUsageView? = null,
    val translateLabel: String? = null,
    val selectMessages: Boolean = false,
)

/** The menu's actions for [target]: [writes] for the composer ones, [forward] when "Forward" is offered. */
internal fun messageActions(target: MessageTarget, writes: Boolean, forward: Boolean,
    extras: MessageExtras = MessageExtras()): List<MessageAction> = buildList {
    target.pending?.let { state ->
        addAll(listOf(MessageAction.Copy, MessageAction.Select, MessageAction.Share))
        if (writes && extras.editPending && state.allows(DeliveryAction.Edit, canSend = writes)) add(MessageAction.Edit)
        if (writes && extras.delete && (state.allows(DeliveryAction.Cancel) || state.allows(DeliveryAction.Delete))) add(MessageAction.Delete)
        return@buildList
    }
    if (target.text.isNotBlank()) {
        add(MessageAction.Copy)
        if (extras.translateLabel != null) add(MessageAction.Translate)
        add(MessageAction.Select)
        if (writes) add(MessageAction.Quote)
        if (extras.usage != null) add(MessageAction.Usage)
        if (forward) add(MessageAction.Forward)
        add(MessageAction.Share)
        if (!extras.viewingHistory) {
            extras.star?.let { starred -> add(if (starred) MessageAction.Unstar else MessageAction.Star) }
            if (writes) add(MessageAction.Context)
        }
    }
    val eligibility = extras.eligibility
    if (!extras.viewingHistory) {
        if (eligibility != null) {
            if (target.user && eligibility.showEditAction) {
                when (eligibility.actionLabel) {
                    EditActionLabel.Edit -> add(MessageAction.Edit)
                    EditActionLabel.EditAsNew -> add(MessageAction.EditAsNew)
                    EditActionLabel.None -> Unit
                }
            }
            if (extras.fork && !target.user && Rewind.forkable(target.canonicalId)) add(MessageAction.Fork)
            if (extras.rewind && target.user && (eligibility.canRewind || (eligibility.isTransientBlock && !target.imageOnly))) {
                add(MessageAction.Rewind)
            }
        } else {
            if (writes && target.user && target.text.isNotBlank()) add(MessageAction.Edit)
            // "Branch to new chat" on a reply that is a transcript line of its own; "Rewind to here" on your messages.
            if (extras.fork && !target.user && Rewind.forkable(target.canonicalId)) add(MessageAction.Fork)
            if (extras.rewind && writes && target.user) add(MessageAction.Rewind)
        }
    }
    if (extras.rewindCode && MessageAction.Rewind in this) add(MessageAction.RewindCode)
    if (extras.selectMessages) add(MessageAction.SelectMessages)
}

internal fun messageMenuActions(target: MessageTarget, writes: Boolean, forward: Boolean, resources: Resources,
    extras: MessageExtras, run: (MessageAction) -> Unit): List<JAction> =
    messageActionRows(target, writes, forward, resources, extras, run).map { it.second }

private fun messageActionRows(target: MessageTarget, writes: Boolean, forward: Boolean, resources: Resources,
    extras: MessageExtras, run: (MessageAction) -> Unit): List<Pair<MessageAction, JAction>> {
    val eligibility = extras.eligibility
    val editBlockText = if (target.pending != null) null else eligibility?.takeIf { it.isEditDisabled }?.blockReason?.let { editBlockLabel(it, resources) }
    val rewindBlockText = if (eligibility != null) {
        eligibility.takeIf { !it.canRewind }?.blockReason?.let { editBlockLabel(it, resources) }
    } else extras.rewindBlock
    return messageActions(target, writes, forward, extras).mapIndexed { index, action ->
        val label = when {
            action == MessageAction.Edit && editBlockText != null ->
                resources.getString(R.string.chat_menu_edit_blocked, editBlockText)
            action == MessageAction.Rewind && rewindBlockText != null ->
                resources.getString(R.string.chat_menu_rewind_blocked, rewindBlockText)
            // Still waiting to go: the words of its own action in the status panel.
            action == MessageAction.Delete && target.pending?.allows(DeliveryAction.Cancel) == true ->
                resources.getString(if (extras.dontSend) R.string.chat_outbox_dont_send else R.string.chat_delivery_cancel)
            action == MessageAction.Usage -> requireNotNull(extras.usage).actionLabel
            action == MessageAction.Translate -> requireNotNull(extras.translateLabel)
            else -> resources.getString(action.label)
        }
        val enabled = when (action) {
            MessageAction.Edit -> editBlockText == null
            MessageAction.Rewind, MessageAction.RewindCode -> rewindBlockText == null
            else -> true
        }
        action to JAction(label, when (action) {
            MessageAction.Copy -> PhIcons.Copy
            MessageAction.Translate -> PersonaIcons.translate
            MessageAction.Select -> PhIcons.CursorText
            MessageAction.SelectMessages -> PersonaIcons.success
            MessageAction.Quote -> PhIcons.Quotes
            MessageAction.Forward -> PhIcons.ArrowBendUpRight
            MessageAction.Share -> PhIcons.ShareNetwork
            MessageAction.Star, MessageAction.Unstar -> PersonaIcons.pluginStar
            MessageAction.Context -> PhIcons.Paperclip
            MessageAction.Edit, MessageAction.EditAsNew -> PhIcons.PencilSimple
            MessageAction.Fork -> PhIcons.GitBranch
            MessageAction.Rewind, MessageAction.RewindCode -> PhIcons.ArrowUUpLeft
            MessageAction.Usage -> PersonaIcons.info
            MessageAction.Delete -> PersonaIcons.delete
        }, destructive = action == MessageAction.Delete, enabled = enabled,
            // The session-wide ones under a rule, as web's ⋯ items after the message's own.
            separatorBefore = index > 0 && action in setOf(MessageAction.Fork, MessageAction.Rewind)) { run(action) }
    }
}

/**
 * Whether the menu may touch this conversation's composer ("Quote" / "Use as context" / "Edit"): not in read-only ones (a sub-agent,
 * history). Session capabilities (a source that cannot send) also turn it off once the session carries them.
 */
// A session that takes no messages (a source without send, docs/protocol/protocol.md "Codex sources and capabilities") offers no quote, edit or context.
internal fun messageMenuWrites(readOnly: Boolean, session: Session?, canCompose: Boolean = session?.canSend != false): Boolean =
    !readOnly && canCompose

/** "Edit": the message back in the composer (after a draft already there), its photos as attachments again. */
internal fun ChatComposerState.edit(message: String) {
    restoreMessage(message)
    focusRequest++
}

/** The context "Use as context" adds to the composer: the message, titled by its conversation. */
internal fun messageContext(title: String, text: String, resources: Resources): ChatLinkContext =
    ChatLinkContext("context", resources.getString(R.string.chat_menu_context_title, title), "", text)

/** Strips hub URL `token`/`sig` credentials before copying or sharing message text while preserving pairing links. */
internal fun sanitizeMessageCopyOrShareText(text: String): String =
    ShareRedact.stripHubCredentialsInText(text)

/** The system share sheet with [text]; false when nothing can share it. */
internal fun shareText(context: Context, text: String): Boolean {
    val sanitized = sanitizeMessageCopyOrShareText(text)
    val send = Intent(Intent.ACTION_SEND).apply {
        type = "text/plain"
        putExtra(Intent.EXTRA_TEXT, sanitized)
    }
    val chooser = Intent.createChooser(send, context.getString(R.string.chat_menu_share))
    if (context.findActivity() == null) chooser.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    return try {
        context.startActivity(chooser)
        true
    } catch (_: Exception) {
        false
    }
}

private tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}
