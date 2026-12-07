package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.AndroidUriHandler
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.launch
import persona.core.contracts.api.ExtensionViewItem
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.VisualAnswersDensity
import persona.core.contracts.generated.ExtensionViewActionKind
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JFullScreen
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JTextButton
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.LocalAssistantCards
import persona.core.designsystem.LocalAssistantVisualSettings
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.designsystem.rowPadding
import persona.core.domain.views.AssistantAction
import persona.core.domain.views.AssistantCard
import persona.core.domain.views.AssistantCards
import persona.core.domain.views.AssistantFences
import persona.core.domain.views.AssistantOpen
import persona.core.domain.views.AssistantOpenTarget
import persona.core.domain.views.CardOutcome
import persona.core.domain.views.StreamingSurface
import persona.core.domain.views.SurfaceStreamState
import persona.core.domain.views.ViewExpr

// An assistant's card in its conversation (docs/assistant/assistant-views.md, #2022): the extensions' renderer with the
// assistant's actions — reply (once per card, with the version the user saw), open in the app, push / pop its pages,
// zero-roundtrip local `set` (UI v14) — its answer from the hub's store, and its fallback whenever it cannot be drawn.

/** A ```persona-view block of a reply under its key: the card when it is a whole one, else its words. */
@Composable
internal fun AssistantBlock(key: String, raw: String, complete: Boolean, modifier: Modifier = Modifier) {
    val index = key.substringAfterLast('/').toIntOrNull() ?: 0
    val card = remember(raw, complete, index) { if (complete && index < AssistantFences.MostPerText) AssistantCards.parse(raw) else null }
    // A block from before cards had to carry a fallback keeps its old read-only drawing; a new one that fails is its words.
    val legacy = remember(raw, complete, card) {
        if (card != null || !complete || raw.contains("\"fallback\"")) null else PersonaViewBlocks.parse(PersonaViewBlocks.View, raw)
    }
    if (legacy != null) PersonaViewBlock(legacy, modifier)
    else if (card == null) AssistantFallback(remember(raw) { AssistantFences.fallback(raw) }, modifier)
    // A reply's card never changes: its version is 1. It answers only once the hub registered it from the transcript.
    else AssistantViewCard(key, 1L, card, live = false, modifier = modifier)
}

/**
 * A reply's card block in a picture (Share as a picture, #7261): a ```persona-view as [AssistantBlock] draws it, outside
 * any conversation so nothing on it answers, its replies drawn as they look; one with an HTML page, which only runs live,
 * is its fallback. UI v14 native primitives draw directly at their initial model snapshot.
 */
@Composable
internal fun AssistantPictureBlock(language: String, raw: String, complete: Boolean, index: Int, modifier: Modifier = Modifier) {
    if (language != AssistantFences.View) {
        val parsed = remember(language, raw, complete) { if (complete) PersonaViewBlocks.blocks.parse(language, raw) else null }
        if (parsed != null) PersonaViewBlocks.blocks.draw(parsed) else AssistantFallback(null, modifier)
    } else {
        val card = remember(raw, complete, index) { if (complete && index in 0 until AssistantFences.MostPerText) AssistantCards.parse(raw) else null }
        val legacy = remember(raw, complete, card) {
            if (card != null || !complete || raw.contains("\"fallback\"")) null else PersonaViewBlocks.parse(PersonaViewBlocks.View, raw)
        }
        when {
            legacy != null -> PersonaViewBlock(legacy, modifier)
            card == null -> AssistantFallback(remember(raw) { AssistantFences.fallback(raw) }, modifier)
            !card.drawsInPicture -> AssistantFallback(card.fallback, modifier)
            else -> CompositionLocalProvider(LocalAssistantCards provides null) {
                AssistantViewCard("picture/$index", 1L, card, live = false, modifier = modifier, picture = true)
            }
        }
    }
}

/** A live card of the conversation (a feed `view` item or an active stream protocol 2 surface): redrawn in place. */
@Composable
internal fun AssistantLiveCard(id: String, modifier: Modifier = Modifier) {
    val host = LocalAssistantCards.current ?: return
    val all by host.store.state.collectAsState()
    val conv = all[host.conversation] ?: return
    val live = conv.views[id]
    if (live != null) {
        val card = remember(live.id, live.version) { AssistantCards.parse(live.view) }
        if (card == null) AssistantFallback(remember(live.view) { AssistantFences.fallback(live.view.toString()) }, modifier)
        else AssistantViewCard(id, live.version, card, live = true, modifier = modifier)
        return
    }
    val surface = conv.surfaces[id] ?: return
    AssistantStreamingSurface(surface, modifier)
}

/** Incremental UI v14 stream protocol 2 surface: progressive rendering with persistent actions locked before `surface_commit`. */
@Composable
internal fun AssistantStreamingSurface(surface: StreamingSurface, modifier: Modifier = Modifier) {
    val card = surface.card
    if (surface.state == SurfaceStreamState.Aborted || card == null) {
        AssistantFallback(surface.fallback, modifier)
        return
    }
    Column(modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        AssistantViewCard(
            key = surface.viewKey ?: surface.surfaceId,
            version = surface.version.coerceAtLeast(1L),
            card = card,
            live = surface.registered,
            streamingReadOnly = surface.readOnly,
        )
        if (surface.state == SurfaceStreamState.Streaming) {
            Text(
                stringResource(R.string.settings_card_streaming),
                style = PersonaTheme.type.micro,
                color = PersonaTheme.palette.ink3,
            )
        }
    }
}

/** A card's plain words, where it cannot be drawn (still coming in, broken, or one this app refuses). */
@Composable
internal fun AssistantFallback(text: String?, modifier: Modifier = Modifier) {
    JGroupItem(GroupPosition.Single, modifier, separate = true) {
        Text(text ?: stringResource(R.string.settings_card_placeholder), Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.m),
            style = PersonaTheme.type.body, color = PersonaTheme.palette.ink2)
    }
}

/** A confirm on its way: the action, what it sends, and the card's version the user is looking at. */
private data class Confirming(val item: ExtensionViewItem, val action: AssistantAction, val values: Map<String, String>, val version: Long)

/**
 * The card [key] at [version]. Its page stack, local reactive `View.model` edits, and fields typed in stay while a live
 * card is updated; what the hub recorded is what shows once it is answered.
 */
@Composable
internal fun AssistantViewCard(
    key: String,
    version: Long,
    card: AssistantCard,
    live: Boolean,
    modifier: Modifier = Modifier,
    picture: Boolean = false,
    streamingReadOnly: Boolean = false,
) {
    val visualSettings = LocalAssistantVisualSettings.current
    if (!picture && visualSettings.density == VisualAnswersDensity.TextOnly) {
        AssistantFallback(card.fallback, modifier)
        return
    }
    var compactExpanded by rememberSaveable(key) { mutableStateOf(false) }
    if (!picture && visualSettings.density == VisualAnswersDensity.Compact && card.hasComplexVisual && !compactExpanded) {
        CompactVisualCardSummary(
            title = card.root.title,
            fallback = card.fallback,
            onExpand = { compactExpanded = true },
            modifier = modifier,
        )
        return
    }
    var fullScreen by rememberSaveable(key) { mutableStateOf(false) }
    val canFullScreen = !picture && (card.displayMode == "fullscreen" || card.displayMode == "side_panel")

    AssistantViewCardBody(
        key = key,
        version = version,
        card = card,
        live = live,
        modifier = modifier,
        picture = picture,
        streamingReadOnly = streamingReadOnly,
        compactCollapsible = !picture && visualSettings.density == VisualAnswersDensity.Compact && card.hasComplexVisual && compactExpanded,
        onCollapseCompact = { compactExpanded = false },
        onExpandFullScreen = if (canFullScreen && !fullScreen) ({ fullScreen = true }) else null,
    )

    if (fullScreen) {
        JFullScreen(onDismiss = { fullScreen = false }) {
            Column(Modifier.fillMaxSize().safeDrawingPadding()) {
                Row(
                    Modifier.fillMaxWidth().padding(horizontal = rowPadding, vertical = Tokens.Space.s),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        card.root.title?.takeIf { it.isNotBlank() } ?: stringResource(R.string.settings_card_visual_badge),
                        Modifier.weight(1f),
                        style = PersonaTheme.type.headline,
                        color = PersonaTheme.palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    JIconButton(PersonaIcons.close, stringResource(R.string.settings_card_close_fullscreen), { fullScreen = false })
                }
                Column(
                    Modifier.fillMaxWidth().weight(1f).verticalScroll(rememberScrollState()).padding(horizontal = rowPadding, vertical = Tokens.Space.s),
                ) {
                    AssistantViewCardBody(
                        key = key,
                        version = version,
                        card = card,
                        live = live,
                        picture = picture,
                        streamingReadOnly = streamingReadOnly,
                    )
                }
            }
        }
    }
}

@Composable
private fun CompactVisualCardSummary(
    title: String?,
    fallback: String,
    onExpand: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    JGroupItem(GroupPosition.Single, modifier, separate = true) {
        Column(
            Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (!title.isNullOrBlank()) {
                Text(title, style = type.headline, color = palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            Text(fallback, style = type.body, color = palette.ink2, maxLines = 4, overflow = TextOverflow.Ellipsis)
            JButton(
                stringResource(R.string.settings_card_expand),
                onExpand,
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
                icon = PersonaIcons.expandMessage,
            )
        }
    }
}

@Composable
private fun AssistantViewCardBody(
    key: String,
    version: Long,
    card: AssistantCard,
    live: Boolean,
    modifier: Modifier = Modifier,
    picture: Boolean = false,
    streamingReadOnly: Boolean = false,
    compactCollapsible: Boolean = false,
    onCollapseCompact: () -> Unit = {},
    onExpandFullScreen: (() -> Unit)? = null,
) {
    val host = LocalAssistantCards.current
    val feedback = LocalAppFeedback.current
    val uri = LocalUriHandler.current
    val scope = rememberCoroutineScope()
    val changedText = stringResource(R.string.settings_card_changed)
    val answeredText = stringResource(R.string.settings_card_answered)
    val cannotAnswerText = stringResource(R.string.settings_card_cannot_answer)
    val badLinkText = stringResource(R.string.settings_card_bad_link)
    val unsupportedText = stringResource(R.string.settings_card_target_unsupported)
    val busyText = stringResource(R.string.settings_card_busy)
    val notSentText = stringResource(R.string.settings_card_not_sent)
    val words = AssistantCardWords(stringResource(R.string.settings_card_chosen), stringResource(R.string.settings_card_on),
        stringResource(R.string.settings_card_off), stringResource(R.string.settings_ext_load_more))
    fun say(outcome: CardOutcome) {
        when (outcome) {
            CardOutcome.AlreadyAnswered -> feedback?.notice(answeredText)
            CardOutcome.Changed -> feedback?.notice(changedText)
            CardOutcome.Busy -> feedback?.notice(busyText)
            CardOutcome.Unsupported -> feedback?.notice(cannotAnswerText)
            is CardOutcome.Failed -> feedback?.notice(outcome.message ?: notSentText)
            CardOutcome.Recorded, is CardOutcome.Open -> Unit
        }
    }
    val all = host?.store?.state?.collectAsState()?.value
    val cards = all?.get(host.conversation)
    val answer = cards?.answers?.get(key)
    val busyKeys = host?.actions?.busy?.collectAsState()?.value.orEmpty()
    val busy = host != null && host.actions.busyKey(host.conversation, key) in busyKeys
    // A reply's block takes answers only once the hub registered it from a trusted transcript; a live card is the hub's.
    val registered = (live && !streamingReadOnly) || cards?.blocks?.contains(key) == true
    val features = host?.actions?.features?.collectAsState()?.value.orEmpty()
    val hubAnswers = host?.actions?.answers(features) == true
    val locked = streamingReadOnly || host == null || !host.interactive || !hubAnswers || !registered || answer != null
    var pushed by rememberSaveable(key) { mutableStateOf(listOf<String>()) }
    val stack = pushed.takeWhile { it in card.pages }
    val pageName = stack.lastOrNull()
    var localModel by remember(key, version, card.model) { mutableStateOf(card.model) }
    val resolvedPage = remember(card, pageName, localModel) { card.resolvePage(pageName, localModel) }
    val edits = remember(key) { mutableStateMapOf<String, String>() }
    var confirming by remember(key) { mutableStateOf<Confirming?>(null) }
    var choosing by remember(key) { mutableStateOf<ExtensionViewItem?>(null) }
    var sending by remember(key) { mutableStateOf<String?>(null) }
    val currentVersion by rememberUpdatedState(version)
    LaunchedEffect(version) {
        if (confirming != null && confirming?.version != version) {
            confirming = null
            feedback?.notice(changedText)
        }
    }
    val shownLocked = locked && !picture
    val presented = remember(resolvedPage, card, answer, shownLocked, words) {
        AssistantCardPresentation.page(resolvedPage, card, answer, shownLocked, words)
    }
    val initial = remember(resolvedPage) { ExtensionViewText.fields(resolvedPage) + card.searchValues(resolvedPage) }
    val values = initial + edits.filterKeys { it in initial }
    val state = ExtensionViewState(view = presented, values = values, acting = sending.takeIf { busy }, visibilityModel = localModel)

    fun openInAppUri(targetUrl: String) {
        // Assistant card links always open inside the app (ChatLinkHost / shell navigation), never the external browser.
        if (uri is AndroidUriHandler) {
            feedback?.notice(unsupportedText)
            return
        }
        val _ = runCatching { uri.openUri(targetUrl) }.onFailure { feedback?.notice(unsupportedText) }
    }
    fun open(url: String) {
        when (val target = AssistantOpen.target(url)) {
            is AssistantOpenTarget.Web -> openInAppUri(target.url)
            is AssistantOpenTarget.Session -> openInAppUri("persona://session/${segment(target.machine)}/${segment(target.session)}")
            is AssistantOpenTarget.Task -> openInAppUri("persona://task/${segment(target.id)}")
            is AssistantOpenTarget.Knowledge -> {
                val parts = target.path.split('/')
                val kind = parts.firstOrNull()?.let(KnowledgeKind::fromWire)
                when {
                    kind == null -> feedback?.notice(unsupportedText)
                    parts.size == 1 -> openInAppUri("persona://open/kb/${segment(kind.wire)}")
                    else -> openInAppUri("persona://kb/${segment(kind.wire)}/${parts.drop(1).joinToString("/") { segment(it) }}")
                }
            }
            is AssistantOpenTarget.File -> {
                val opener = host?.openFile
                if (opener != null) opener(target.machine, target.path)
                else feedback?.notice(unsupportedText)
            }
            null -> feedback?.notice(badLinkText)
        }
    }
    fun send(action: AssistantAction, sent: Map<String, String>, confirmed: Boolean, seen: Long) {
        val h = host ?: return
        if (seen != currentVersion) { feedback?.notice(changedText); return }
        sending = action.id
        scope.launch {
            say(h.actions.submit(h.conversation, key, action, sent, confirmed, seen))
            sending = null
        }
    }
    fun reply(item: ExtensionViewItem, action: AssistantAction, sent: Map<String, String>) {
        if (locked || busy) {
            feedback?.notice(if (answer != null) answeredText else cannotAnswerText)
            return
        }
        val bound = ViewExpr.evalActionValues(action.boundValues, localModel)
        val merged = sent + bound
        if (action.confirm != null) confirming = Confirming(item, action, merged, version)
        else send(action, merged, confirmed = false, seen = version)
    }
    fun press(item: ExtensionViewItem, id: String) {
        val action = card.actions[id] ?: return
        val setMap = action.set
        val pushPage = action.push
        val openUrl = action.open
        when {
            !setMap.isNullOrEmpty() -> if (!picture) {
                localModel = ViewExpr.applySet(localModel, setMap)
            }
            pushPage != null -> if (!streamingReadOnly && stack.size < AssistantCards.MostDepth) pushed = stack + pushPage
            action.pop -> if (!streamingReadOnly) pushed = stack.dropLast(1)
            openUrl != null -> {
                if (streamingReadOnly) {
                    feedback?.notice(cannotAnswerText)
                } else if (action.confirm != null) {
                    confirming = Confirming(item, action, emptyMap(), version)
                } else {
                    open(openUrl)
                }
            }
            action.reply != null -> reply(item, action, card.fields(action).associateWith { values[it].orEmpty() })
        }
    }
    // HTML pages run only where the hub advertises `assistant_html_bridge` and not in offscreen picture mode.
    val htmlEnabled = host != null && host.actions.bridges(features) && !picture
    // An HTML page's two calls, after the user confirmed them natively: reply shares the card's one answer with
    // declarative replies; open validates at the confirmed card version and opens inside the app without locking replies.
    val bridge = if (htmlEnabled && host.interactive && registered && !streamingReadOnly) {
        HtmlBridgeHost(
            reply = if (locked || busy) null else { componentKey, text ->
                say(host.actions.html(host.conversation, key, componentKey, pageName, version, text = text))
            },
            open = { componentKey, url ->
                val seen = currentVersion
                when (val outcome = host.actions.html(host.conversation, key, componentKey, pageName, seen, url = url)) {
                    is CardOutcome.Open -> if (seen == currentVersion) open(outcome.url) else feedback?.notice(changedText)
                    else -> say(outcome)
                }
            },
        )
    } else null
    val handle = ExtensionViewHandle(
        press = { item, a -> press(item, a.id) },
        edit = { name, value -> if (!locked) edits[name] = value },
        choose = { if (!locked) choosing = it },
        open = { url -> if (!streamingReadOnly && ExtensionViewText.isHttps(url)) openInAppUri(url) },
        segment = { item, value ->
            val action = item.action?.id?.let { card.actions[it] }
            if (action?.reply != null && !locked) {
                edits[item.name.orEmpty()] = value
                reply(item, action, card.fields(action).associateWith { name -> if (name == item.name) value else values[name].orEmpty() })
            }
        },
        search = { query -> if (!locked) edits[AssistantCard.SearchField] = query },
        filter = { value ->
            val f = resolvedPage.filter
            val action = f?.action?.id?.let { card.actions[it] }
            if (f != null && action?.reply != null && !locked) {
                edits[f.name] = value
                reply(ExtensionViewItem("button", title = f.title), action,
                    card.fields(action).associateWith { name -> if (name == f.name) value else values[name].orEmpty() })
            }
        },
    )
    val reactiveState = ReactiveViewModelState(
        model = localModel,
        onBind = { bind, value -> if (!picture) localModel = ViewExpr.applyControlBind(localModel, bind, value) },
        interactive = !picture,
    )
    val unifiedV35 = remember(card, resolvedPage) { isUnifiedV35Card(card, resolvedPage) }
    val searchAction = resolvedPage.search?.action?.id?.let { card.actions[it] }?.takeIf { it.reply != null }
    val searchLabel = stringResource(R.string.settings_card_search)
    val cardInner: @Composable () -> Unit = {
        if (pageName != null || onExpandFullScreen != null || compactCollapsible) {
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                if (pageName != null) {
                    JTextButton(stringResource(R.string.settings_card_back), { pushed = stack.dropLast(1) }, icon = PhIcons.CaretLeft)
                } else {
                    Row {}
                }
                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs), verticalAlignment = Alignment.CenterVertically) {
                    if (compactCollapsible) {
                        JTextButton(stringResource(R.string.settings_card_collapse), onCollapseCompact)
                    }
                    if (onExpandFullScreen != null) {
                        JIconButton(PersonaIcons.expandMessage, stringResource(R.string.settings_card_fullscreen), onExpandFullScreen)
                    }
                }
            }
        }
        if (AssistantCardPresentation.searchable(presented)) key(pageName) {
            ExtensionSearchBar(presented, state, handle, submit = searchAction?.let { action ->
                SearchSubmit(searchLabel, sending = busy && sending == action.id) { query ->
                    edits[AssistantCard.SearchField] = query
                    reply(ExtensionViewItem("button", title = searchLabel), action,
                        card.fields(action).associateWith { name -> if (name == AssistantCard.SearchField) query else values[name].orEmpty() })
                }
            })
        }
        CompositionLocalProvider(
            LocalViewHtml provides { item, m -> AssistantHtmlItem(item, card, m, bridge) },
            LocalReactiveViewModel provides reactiveState,
            LocalIntelligentCardSurface provides unifiedV35,
            LocalExtensionCard provides (LocalExtensionCard.current || unifiedV35),
        ) {
            ExtensionViewColumn(state, handle)
        }
        AssistantCardPresentation.status(answer)?.let { status ->
            val text = when (status) {
                AssistantCardStatus.Sending -> stringResource(R.string.settings_card_sending)
                AssistantCardStatus.Sent -> stringResource(R.string.settings_card_sent)
                AssistantCardStatus.Failed -> answer?.error?.takeIf { it.isNotBlank() }?.let { stringResource(R.string.settings_card_failed_reason, it) }
                    ?: stringResource(R.string.settings_card_failed)
            }
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    JIcon(if (status == AssistantCardStatus.Failed) PhIcons.WarningCircle else PhIcons.CheckCircle, null,
                        size = Tokens.Space.l, tint = PersonaTheme.palette.ink3)
                    Text(text, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
                }
                if (answer?.kind == ExtensionViewActionKind.HTML && !answer.text.isNullOrBlank()) {
                    Text(answer.text.orEmpty(), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink)
                }
            }
        }
    }
    if (unifiedV35) {
        IntelligentCardContainer(modifier) { cardInner() }
    } else {
        Column(modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) { cardInner() }
    }
    confirming?.let { c ->
        val res = androidx.compose.ui.platform.LocalResources.current
        val words = listOfNotNull(c.action.confirm, c.action.reply?.let { stringResource(R.string.settings_card_will_send, it) },
            c.action.open?.let { stringResource(R.string.settings_card_will_open, it) }).joinToString("\n\n")
        JDialog({ confirming = null }, title = ExtensionViewText.confirmTitle(res, c.item), text = words,
            confirm = ExtensionViewText.confirmLabel(res, c.item) to {
                confirming = null
                val openUrl = c.action.open
                if (openUrl != null) open(openUrl) else send(c.action, c.values, confirmed = true, seen = c.version)
            }, destructive = c.item.role == "destructive")
    }
    choosing?.let { item ->
        val name = item.name.orEmpty()
        JActionSheet(item.choices.orEmpty().map { choice ->
            JAction(choice.label, checked = values[name] == choice.value, onClick = { edits[name] = choice.value })
        }, { choosing = null }, title = item.label ?: name)
    }
}

/** One path segment of an app link, escaped once. */
private fun segment(value: String): String = java.net.URLEncoder.encode(value, "UTF-8").replace("+", "%20")
