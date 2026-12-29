package persona.core.designsystem

import androidx.compose.ui.res.stringResource
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.getValue
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.DpOffset
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons

/** A [JMenu]'s group title ([JAction.section]): lined up with the items' labels. */
object MenuTokens {
    /** A menu item's side padding (Material's), which a group's title shares. */
    val itemPadding = 12.dp
    /** Above and below a group's title. */
    val sectionPadding = 6.dp
    /** A disabled choice's subtitle, fainter than its label. */
    const val disabledSubtitle = 0.7f
}

/** [JActionSheet]'s preview: as many lines as iOS's conversation preview shows (`AssistantSidebar.row`). */
object ActionSheetTokens {
    const val previewLines = 6
}

/** A sheet orders all its rows together, including navigation rows with a second line of context. */
sealed interface JActionSheetEntry {
    val label: String
    val icon: PhIcon?
    val enabled: Boolean
    val checked: Boolean get() = false
    val destructive: Boolean get() = false
    val section: String?
    val separatorBefore: Boolean
    val onClick: () -> Unit
    fun inSection(title: String): JActionSheetEntry

    @Immutable
    data class Detail(
        override val label: String, val subtitle: String?, override val icon: PhIcon? = null,
        override val enabled: Boolean = true, override val section: String? = null, override val separatorBefore: Boolean = false,
        override val onClick: () -> Unit,
    ) : JActionSheetEntry {
        override fun inSection(title: String) = copy(section = title)
    }
}

/** One action in a menu or action sheet. */
@Immutable
data class JAction(
    override val label: String,
    override val icon: PhIcon? = null,
    override val destructive: Boolean = false,
    override val enabled: Boolean = true,
    override val checked: Boolean = false,
    /** Draw a rule above this action, to group menus. */
    override val separatorBefore: Boolean = false,
    /** A quiet line under the label (how many a choice would show: "20 to-dos"). */
    val subtitle: String? = null,
    /** A group's title drawn above this action, with a rule above it unless it is the first: "Show", "Sort by". */
    override val section: String? = null,
    override val onClick: () -> Unit,
) : JActionSheetEntry {
    override fun inSection(title: String) = copy(section = title)
}

/** A bottom sheet in the style's shape and surface. Ordinary sheets are opaque; adaptive Settings may clear the full-window container. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun JSheet(
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
    title: String? = null,
    skipPartiallyExpanded: Boolean = true,
    /** False while an operation must finish (the sheet ignores drags, the scrim and back). */
    dismissible: Boolean = true,
    /** Called when a drag, the scrim or back tries to close a sheet that is not [dismissible] (to ask about unsaved edits). */
    onBlockedDismiss: (() -> Unit)? = null,
    /** Scroll the whole content; leave false when the content has its own lazy list. */
    scrollable: Boolean = false,
    contentPadding: androidx.compose.ui.unit.Dp? = null,
    bottomPadding: androidx.compose.ui.unit.Dp? = null,
    /** Leave the window-sized container transparent so a page-sized Settings card can supply the only opaque surface. */
    clearContainer: Boolean = false,
    /** The page-sized Settings frame already draws the window scrim; do not blend a second one over it. */
    clearScrim: Boolean = false,
    /** Marks an intentional blank-tap focus clear, distinct from a presentation-driven focus transfer. */
    onClearFocus: () -> Unit = {},
    showDragHandle: Boolean = true,
    /** False disables downward drag dismissal while keeping button, scrim and system Back dismissal intact. */
    sheetGesturesEnabled: Boolean = true,
    toastModifier: Modifier = Modifier,
    content: @Composable ColumnScope.() -> Unit,
) {
    val palette = PersonaTheme.palette
    val canDismiss by androidx.compose.runtime.rememberUpdatedState(dismissible)
    val blocked by androidx.compose.runtime.rememberUpdatedState(onBlockedDismiss)
    // Brief's surface is its card grey, the fill of its text fields and chips: on a grey sheet they vanish (no border
    // either), so its sheets are paper like its pages.
    val container = when {
        clearContainer -> palette.surfaceOpaque.copy(alpha = 0f)
        PersonaTheme.style == AppStyle.Brief -> palette.background
        else -> palette.surfaceOpaque
    }
    // A window without an activity token (the assistant overlay) draws it in place (InWindowLayers.kt).
    if (inWindowLayer {
        InWindowScrim({ if (canDismiss) onDismiss() else blocked?.invoke() }, Alignment.BottomCenter, tag = "in-window-sheet") { height ->
            Column(
                modifier.fillMaxWidth().heightIn(max = height * 0.9f).clip(PersonaTheme.shapes.sheetShape).background(container)
                    .layerSurface()
                    .then(if (scrollable) Modifier.verticalScroll(androidx.compose.foundation.rememberScrollState()) else Modifier)
                    .padding(horizontal = contentPadding ?: pagePadding).padding(top = Tokens.Space.l, bottom = bottomPadding ?: Tokens.Space.l),
            ) {
                InterfaceContent {
                    androidx.compose.runtime.CompositionLocalProvider(LocalReadingInset provides Tokens.Space.flush, LocalGlassSource provides null) {
                        title?.let {
                            Text(it, style = PersonaTheme.type.title, color = palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis)
                            Spacer(Modifier.height(Tokens.Space.m))
                        }
                        content()
                    }
                }
            }
        }
    }) return
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = skipPartiallyExpanded, confirmValueChange = {
        (it != SheetValue.Hidden || canDismiss).also { ok -> if (!ok) blocked?.invoke() }
    })
    val shortcutHelpOwner = androidx.compose.runtime.remember { Any() }
    val settle = androidx.compose.runtime.remember { SheetSettle() }
    var settleRequest by remember { mutableIntStateOf(0) }
    LaunchedEffect(settleRequest) {
        settleExpandedSheet(
            request = settleRequest,
            awaitFrame = { withFrameNanos { } },
            isAnimationRunning = snapshotFlow { sheetState.isAnimationRunning },
            shouldExpand = { skipPartiallyExpanded && sheetState.targetValue == SheetValue.Expanded },
            expand = { sheetState.expand() },
        )
    }
    val densities = currentTextDensities()
    val toastHosts = LocalSheetToastHosts.current
    val toast = if (toastHosts != null) rememberToastState() else null
    if (toastHosts != null && toast != null) {
        DisposableEffect(toastHosts, toast) {
            toastHosts.attach(toast)
            onDispose { toastHosts.detach(toast) }
        }
    }
    // Deduct top status-bar space outside ModalBottomSheet's draggableAnchors and offset-based consumeWindowInsets,
    // and pass only bottom safe-drawing insets to contentWindowInsets: otherwise a near-full-screen sheet whose spring
    // overshoots 0 <-> +1 px toggles top status-bar padding by 1 px, mutates anchors, and restarts the upward spring.
    ModalBottomSheet(
        onDismissRequest = { if (canDismiss) onDismiss() },
        modifier = if (clearContainer) modifier else modifier.statusBarsPadding(),
        sheetState = sheetState,
        sheetGesturesEnabled = sheetGesturesEnabled,
        shape = PersonaTheme.shapes.sheetShape, containerColor = container, contentColor = palette.ink,
        scrimColor = if (clearScrim) palette.scrim.copy(alpha = 0f) else palette.scrim, tonalElevation = 0.dp,
        dragHandle = if (!showDragHandle) null else ({ Box(Modifier.padding(top = 10.dp.dense, bottom = 6.dp.dense).size(36.dp, 4.dp).clip(CircleShape).background(palette.ink3.copy(alpha = 0.5f))) }),
        contentWindowInsets = { WindowInsets.safeDrawing.only(WindowInsetsSides.Bottom) },
    ) {
        RetainedTextDensity(densities) {
        InterfaceContent {
        // Opaque over a scrim: glass inside the sheet must not sample (and show through) the page behind it.
        androidx.compose.runtime.CompositionLocalProvider(
            LocalReadingInset provides 0.dp,
            LocalGlassSource provides null,
            LocalSplitDetail provides null,
            LocalHardwareShortcutHelpOwner provides shortcutHelpOwner,
        ) {
        var titleHeight by remember { mutableIntStateOf(0) }
        val titleGap = 12.dp.dense
        Box(Modifier.fillMaxWidth()) {
            Column(Modifier.fillMaxWidth().hardwareShortcutDismiss({
                if (canDismiss) onDismiss() else blocked?.invoke()
            }, shortcutHelpOwner).dismissKeyboardOnBlankTap(onClearFocus)
                // Content that grows once the sheet is open ("Session info" after it loads) would stay where the opening left the
                // sheet, its rest below the screen and out of reach: settle the sheet again at its new height. Only growth past
                // the tallest height so far counts (SheetSettle), and requests coalesce across layout frames and wait for any
                // active sheet animation to stop so dismissing an open keyboard never re-enters expand() mid-flight.
                .onSizeChanged {
                    if (settle.grew(it.height) && skipPartiallyExpanded && sheetState.targetValue == SheetValue.Expanded) {
                        settleRequest++
                    }
                }
                .then(if (scrollable) Modifier.verticalScroll(androidx.compose.foundation.rememberScrollState()) else Modifier).padding(horizontal = contentPadding ?: pagePadding).padding(bottom = bottomPadding ?: 16.dp.dense)) {
                title?.let {
                    Text(
                        it, modifier = Modifier.onSizeChanged { size -> titleHeight = size.height },
                        style = PersonaTheme.type.title, color = palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis,
                    )
                    Spacer(Modifier.height(titleGap))
                }
                content()
            }
            if (toast != null) {
                val titleClearance = if (title != null) with(LocalDensity.current) { titleHeight.toDp() } + titleGap else Tokens.Space.flush
                Box(Modifier.matchParentSize().padding(top = titleClearance)) {
                    JToastHost(toast, Modifier.align(Alignment.TopCenter).then(toastModifier))
                }
            }
        }
        }
        }
        }
    }
    HardwareShortcutHelp(shortcutHelpOwner)
}

/**
 * When [JSheet] settles again after its content changes height. Material's sheet pads its whole window by the keyboard
 * and feeds its own offset back as consumed insets, so while the keyboard slides in or out (and while the sheet moves)
 * the content shrinks and regrows on every frame; settling on each of those frames restarts the sheet's animation and a
 * focused field jumps with it. Only content taller than it has been since the sheet opened (it loaded more) settles it.
 */
internal class SheetSettle {
    private var tallest = 0

    /** True once for each height above every height before it. */
    fun grew(height: Int): Boolean {
        if (height <= tallest) return false
        tallest = height
        return true
    }
}

/**
 * Coalesces consecutive [SheetSettle] height increases across layout frames (such as an active keyboard dismissing when
 * the sheet opens) and waits for any in-flight sheet animation to stop before re-expanding from zero velocity.
 */
internal suspend fun settleExpandedSheet(
    request: Int,
    awaitFrame: suspend () -> Unit,
    isAnimationRunning: Flow<Boolean>,
    shouldExpand: () -> Boolean,
    expand: suspend () -> Unit,
) {
    if (request == 0) return
    awaitFrame()
    isAnimationRunning.first { !it }
    if (shouldExpand()) {
        expand()
    }
}

/**
 * A long-press or overflow menu as a bottom sheet: easy to reach, room for a note under the actions. [preview] is what
 * the thing pressed last said, under the [title] and above the actions, with [previewCaption] (when) under it: iOS's
 * context-menu preview of a conversation (`AssistantSidebar.row`).
 */
@Composable
fun JActionSheet(
    actions: List<JActionSheetEntry>, onDismiss: () -> Unit, title: String? = null, note: String? = null,
    preview: String? = null, previewCaption: String? = null,
    /** Keep the distinguishing part of a choice label visible at large text sizes. */
    multilineActions: Boolean = false,
    header: (@Composable () -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    // When some actions have an icon, the others keep its place, so every label starts in one column.
    val iconColumn = actions.any { it.icon != null }
    JSheet(onDismiss, title = title) {
        if (preview != null || previewCaption != null) {
            Column(Modifier.padding(horizontal = Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                preview?.let { Text(it, style = PersonaTheme.type.callout, color = palette.ink2, maxLines = ActionSheetTokens.previewLines, overflow = TextOverflow.Ellipsis) }
                previewCaption?.let { Text(it, style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1) }
            }
            JDivider(Modifier.padding(vertical = Tokens.Space.s))
        }
        Column(Modifier.weight(1f, fill = false).verticalScroll(androidx.compose.foundation.rememberScrollState())) {
        header?.invoke()
        actions.forEachIndexed { index, action ->
            if (action.separatorBefore || (action.section != null && index > 0)) JDivider(Modifier.padding(vertical = 6.dp.dense))
            // A group's title, as [JMenu] draws it (the Agents page's Display), over its labels' column.
            action.section?.let {
                Text(it, style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(start = Tokens.Space.s + if (iconColumn) Tokens.Size.iconS + Tokens.Space.l else Tokens.Space.flush,
                        end = Tokens.Space.s, top = MenuTokens.sectionPadding, bottom = MenuTokens.sectionPadding).semantics { heading() })
            }
            val rowHeight = 52.dp.row.let { if (multilineActions) maxOf(it, Tokens.MinTouch.android) else it }
            Row(
                Modifier.fillMaxWidth().heightIn(min = rowHeight).clip(PersonaTheme.shapes.controlShape)
                    .then(if (multilineActions) Modifier.semantics { selected = action.checked } else Modifier)
                    .clickable(enabled = action.enabled, role = Role.Button) { onDismiss(); action.onClick() }
                    .stableAlpha(if (action.enabled) 1f else 0.4f).padding(horizontal = 8.dp.dense),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                val color = if (action.destructive) palette.danger.text else palette.ink
                val icon = action.icon
                if (icon != null) { JIcon(icon, null, size = 22.dp, tint = if (action.destructive) palette.danger.dot else palette.ink2); Spacer(Modifier.width(16.dp.dense)) }
                else if (iconColumn) Spacer(Modifier.width(22.dp + 16.dp))
                if (action is JActionSheetEntry.Detail) {
                    Column(Modifier.weight(1f).padding(vertical = Tokens.Space.s)) {
                        Text(action.label, style = PersonaTheme.type.body, color = color)
                        action.subtitle?.let { Text(it, style = PersonaTheme.type.caption, color = palette.detailInk) }
                    }
                    JIcon(PhIcons.CaretRight, null, size = Tokens.Size.iconS, tint = palette.ink3, decorative = true)
                } else Text(
                    action.label, style = PersonaTheme.type.body, color = color, modifier = Modifier.weight(1f),
                    maxLines = if (multilineActions) Int.MAX_VALUE else 1,
                    overflow = if (multilineActions) TextOverflow.Clip else TextOverflow.Ellipsis,
                )
                if (action.checked) JIcon(persona.core.designsystem.icons.PhIcons.Check, null, size = 18.dp, tint = palette.ink)
            }
        }
        }
        note?.let {
            Spacer(Modifier.height(8.dp.dense))
            Text(it, style = PersonaTheme.type.caption, color = palette.ink3, modifier = Modifier.padding(horizontal = 8.dp.dense))
        }
    }
}

/**
 * A small anchored menu for a few choices next to the control that opened it. A tap outside closes it; what does not
 * fit the window scrolls. [content] goes above the [actions], with a rule between them: choices that are more than a
 * label (the sidebar's assistant switcher lists its assistants there, then New assistant and Manage assistants…).
 */
@Composable
fun JMenu(
    expanded: Boolean, onDismiss: () -> Unit, actions: List<JAction>, modifier: Modifier = Modifier, offset: DpOffset = DpOffset(0.dp, 4.dp),
    /** Wrap long labels and subtitles instead of losing their meaning at accessibility text sizes. */
    multilineActions: Boolean = false,
    content: (@Composable ColumnScope.() -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val densities = currentTextDensities()
    DropdownMenu(
        expanded, onDismiss, modifier, offset = offset, shape = PersonaTheme.shapes.controlShape,
        containerColor = palette.surfaceOpaque, tonalElevation = 0.dp, shadowElevation = 12.dp,
    ) {
        RetainedTextDensity(densities) {
        InterfaceContent {
        content?.let {
            it()
            if (actions.isNotEmpty()) HorizontalDivider(color = palette.line)
        }
        actions.forEachIndexed { index, action ->
            // [content] draws its own rule under it
            if (action.separatorBefore || (action.section != null && index > 0)) HorizontalDivider(color = palette.line)
            action.section?.let {
                Text(it, style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(horizontal = MenuTokens.itemPadding, vertical = MenuTokens.sectionPadding).semantics { heading() })
            }
            DropdownMenuItem(
                text = {
                    // a disabled choice reads as one (its own colors would hide Material's)
                    val ink = when {
                        !action.enabled -> palette.ink3
                        action.destructive -> palette.danger.text
                        else -> palette.ink
                    }
                    val label = @Composable {
                        Text(action.label, style = PersonaTheme.type.body, color = ink,
                            maxLines = if (multilineActions) Int.MAX_VALUE else 1,
                            overflow = if (multilineActions) TextOverflow.Clip else TextOverflow.Ellipsis)
                    }
                    if (action.subtitle == null) label()
                    else Column {
                        label()
                        Text(action.subtitle, style = PersonaTheme.type.caption, color = if (action.enabled) palette.ink3 else palette.ink3.copy(alpha = MenuTokens.disabledSubtitle),
                            maxLines = if (multilineActions) Int.MAX_VALUE else 1,
                            overflow = if (multilineActions) TextOverflow.Clip else TextOverflow.Ellipsis)
                    }
                },
                leadingIcon = action.icon?.let { { JIcon(it, null, size = 20.dp, tint = if (!action.enabled) palette.ink3 else if (action.destructive) palette.danger.dot else palette.ink2) } },
                trailingIcon = if (action.checked) ({ JIcon(persona.core.designsystem.icons.PhIcons.Check, null, size = 18.dp, tint = palette.ink) }) else null,
                enabled = action.enabled, onClick = { onDismiss(); action.onClick() },
            )
        }
        }
        }
    }
}

/** A confirmation dialog. [confirm] is the primary action; mark it [destructive] for irreversible ones. */
@Composable
fun JDialog(
    onDismiss: () -> Unit,
    title: String,
    text: String? = null,
    confirm: Pair<String, () -> Unit>? = null,
    dismiss: Pair<String, () -> Unit>? = stringResource(R.string.designsystem_cancel) to onDismiss,
    destructive: Boolean = false,
    confirmEnabled: Boolean = true,
    confirmLoading: Boolean = false,
    dismissEnabled: Boolean = !confirmLoading,
    content: (@Composable ColumnScope.() -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val shortcutHelpOwner = androidx.compose.runtime.remember { Any() }
    val densities = currentTextDensities()
    val dismissRequest: () -> Unit = if (!dismissEnabled) ({}) else onDismiss
    // A window without an activity token (the assistant overlay) draws it in place (InWindowLayers.kt).
    if (inWindowLayer {
        InWindowScrim(dismissRequest, Alignment.Center, tag = "in-window-dialog") {
            Column(
                Modifier.padding(horizontal = Tokens.Space.l).widthIn(max = Tokens.Size.readable).fillMaxWidth()
                    .clip(PersonaTheme.shapes.panelShape).background(palette.surfaceOpaque).layerSurface()
                    .padding(Tokens.Space.l),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
            ) {
                InterfaceContent {
                    Text(title, style = PersonaTheme.type.title, color = palette.ink)
                    text?.let { Text(it, style = PersonaTheme.type.callout, color = palette.ink2) }
                    content?.invoke(this)
                    Row(Modifier.align(Alignment.End), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        dismiss?.let { (label, action) -> JButton(label, action, kind = JButtonKind.Quiet, size = JButtonSize.Medium, enabled = dismissEnabled) }
                        confirm?.let { (label, action) ->
                            JButton(label, action, kind = if (destructive) JButtonKind.Destructive else JButtonKind.Primary,
                                size = JButtonSize.Medium, enabled = confirmEnabled, loading = confirmLoading)
                        }
                    }
                }
            }
        }
    }) return
    androidx.compose.runtime.CompositionLocalProvider(
        LocalReadingInset provides 0.dp,
        LocalHardwareShortcutHelpOwner provides shortcutHelpOwner,
    ) {
    AlertDialog(
        onDismissRequest = dismissRequest, modifier = Modifier.hardwareShortcutDismiss(dismissRequest, shortcutHelpOwner),
        containerColor = palette.surfaceOpaque, shape = PersonaTheme.shapes.panelShape, tonalElevation = 0.dp,
        title = { RetainedTextDensity(densities) { InterfaceContent { Text(title, style = PersonaTheme.type.title, color = palette.ink) } } },
        text = if (text == null && content == null) null else ({
            RetainedTextDensity(densities) {
                InterfaceContent {
                    Column {
                        text?.let { Text(it, style = PersonaTheme.type.callout, color = palette.ink2) }
                        content?.let { Spacer(Modifier.height(if (text == null) 0.dp else 12.dp)); it() }
                    }
                }
            }
        }),
        confirmButton = {
            RetainedTextDensity(densities) {
                InterfaceContent {
                    confirm?.let { (label, action) ->
                        JButton(label, action, kind = if (destructive) JButtonKind.Destructive else JButtonKind.Primary,
                            size = JButtonSize.Medium, enabled = confirmEnabled, loading = confirmLoading)
                    }
                }
            }
        },
        dismissButton = dismiss?.let { (label, action) -> {
            RetainedTextDensity(densities) { InterfaceContent { JButton(label, action, kind = JButtonKind.Quiet, size = JButtonSize.Medium, enabled = dismissEnabled) } }
        } },
    )
    HardwareShortcutHelp(shortcutHelpOwner)
    }
}

/** Translucent-safe colour for Material components that draw their own surfaces. */
internal val PersonaPalette.opaqueSurface: Color get() = surfaceOpaque
