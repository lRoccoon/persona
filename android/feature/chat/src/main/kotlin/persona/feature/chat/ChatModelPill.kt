package persona.feature.chat

import android.content.Context
import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.snapshots.SnapshotStateMap
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.serialization.json.*
import persona.core.contracts.ModelPick
import persona.core.contracts.PaseoAgent
import persona.core.contracts.PendingSwitch
import persona.core.contracts.Session
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ExecutionConfig
import persona.core.contracts.api.LauncherModels
import persona.core.domain.models.ExecutionRules
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.isTraeCliId
import persona.core.contracts.unknownAgentName
import persona.core.designsystem.*
import persona.core.designsystem.R as DesignR
import persona.core.domain.models.AgentModelPanel
import persona.core.domain.models.ModeStep
import persona.core.domain.models.ModelList
import persona.core.domain.models.ModelVariantGroups
import persona.core.domain.models.PanelConfig
import persona.core.domain.models.PanelFavorite
import persona.core.domain.models.PanelNote
import persona.core.domain.models.PanelOverride
import persona.core.domain.models.PanelPrefs
import persona.core.domain.models.PanelReason
import persona.core.domain.models.PanelScope
import persona.core.domain.models.PersonaModelPanel
import persona.core.domain.models.PillSetup
import persona.core.domain.models.PillView
import persona.core.domain.models.SessionSpeed
import persona.core.domain.models.SpeedOption
import persona.core.domain.sort.isStoppedAgent
import java.io.IOException
import java.util.UUID

/**
 * What a chat's model pill and panel read (#5055, the web's `lib/session-models.ts`): the computers' launchers and each
 * launcher's /model list, kept for the page's life so a later opening shows them at once and reads them again behind,
 * at most three lists at a time (each may start the agent's CLI on the computer).
 */
internal class ModelLists(private val scope: CoroutineScope, private val errorText: (Exception) -> String) {
    private val reads = Semaphore(3)
    private val lists: SnapshotStateMap<String, ModelList> = mutableStateMapOf()
    private val running = mutableSetOf<String>()
    /** A computer's launchers (`agent.new`), by machine; absent until read. */
    val launchers: SnapshotStateMap<String, List<AgentLauncher>> = mutableStateMapOf()
    /** What a computer runs Persona chats on (`?purpose=assistant`), by machine; absent until read. */
    private val assistantCatalogs = mutableStateMapOf<Pair<String, Boolean>, JLoadable<AssistantLaunchers>>()

    private fun catalogKey(machine: String, main: Boolean) = machine to main
    fun assistantCatalog(machine: String, main: Boolean = false): JLoadable<AssistantLaunchers> =
        assistantCatalogs[catalogKey(machine, main)] ?: JLoadable.Loading

    fun readAssistantCatalog(machine: String, main: Boolean = false, fetch: suspend () -> AssistantLaunchers) {
        val key = catalogKey(machine, main)
        val cached = assistantCatalogs[key]
        if (cached == JLoadable.Loading || cached?.isRefreshing == true) return
        assistantCatalogs[key] = (cached as? JLoadable.Loaded)?.copy(refreshing = true, failure = null) ?: JLoadable.Loading
        scope.launch {
            try {
                assistantCatalogs[key] = JLoadable.Loaded(readAssistantRoute(fetch))
            } catch (cancelled: CancellationException) {
                if (cached == null) assistantCatalogs.remove(key) else assistantCatalogs[key] = cached
                throw cancelled
            } catch (error: Exception) {
                val message = errorText(error)
                assistantCatalogs[key] = if (cached is JLoadable.Loaded) cached.copy(failure = message) else JLoadable.Failed(message)
            }
        }
    }

    fun readAssistantModels(machine: String, launcher: String, again: Boolean, fetch: suspend () -> LauncherModels?) {
        read(machine, launcher, again) { readAssistantRoute(fetch) }
    }

    private suspend fun <T> readAssistantRoute(fetch: suspend () -> T): T = try {
        fetch()
    } catch (cancelled: CancellationException) {
        if (!currentCoroutineContext().isActive) throw cancelled
        // The Assistant API also rejects a response from an old route without cancelling the caller's coroutine.
        throw IOException(cancelled)
    }

    private fun listKey(machine: String, launcher: String, host: String? = null): String =
        if (host.isNullOrBlank()) "$machine/$launcher" else "$machine/$launcher:$host"

    fun list(machine: String, launcher: String, host: String? = null): ModelList = lists[listKey(machine, launcher, host)] ?: ModelList()

    /** Reads a launcher's list once, or [again] behind the one shown (an opening, Retry). */
    fun read(machine: String, launcher: String, again: Boolean = false, host: String? = null, fetch: suspend () -> LauncherModels?) {
        val key = listKey(machine, launcher, host)
        val had = lists[key]
        if (key in running || (had?.read == true && !again)) return
        running += key
        lists[key] = (had ?: ModelList()).copy(loading = true)
        scope.launch {
            try { lists[key] = ModelList(read = true, list = reads.withPermit { fetch() }) }
            catch (cancelled: CancellationException) { throw cancelled }
            // a list already shown stays: a newer one just didn't come
            catch (error: Exception) { lists[key] = if (had?.read == true) had.copy(loading = false) else ModelList(error = errorText(error)) }
            finally { running -= key }
        }
    }

    fun <T> readMachine(into: SnapshotStateMap<String, T>, machine: String, fetch: suspend () -> T, then: () -> Unit = {}) {
        val key = "m:$machine:" + System.identityHashCode(into)
        if (key in running) return
        running += key
        scope.launch {
            try { into[machine] = fetch(); then() }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (_: Exception) { /* the ones shown stay; with none, each group says it is loading */ }
            finally { running -= key }
        }
    }
}

/**
 * Favorites, Recent and per-model setups of one [scope], kept on this phone (the web keeps them in the browser,
 * `persona.modelPanel.<base>.agent.*`): the hub has no store for such preferences, so they don't follow you to another device.
 */
internal class PanelPrefsStore(context: Context, private val scope: PanelScope) {
    private val preferences = context.applicationContext.getSharedPreferences("persona.modelPanel", Context.MODE_PRIVATE)

    fun read(): PanelPrefs = runCatching { decode(preferences.getString(scope.key, null)) }.getOrNull() ?: PanelPrefs()
    fun write(prefs: PanelPrefs) { preferences.edit().putString(scope.key, encode(prefs).toString()).apply() }

    fun skipsEngineConfirmation(): Boolean = preferences.getBoolean("agent.skipEngineConfirmation", false)
    fun setSkipEngineConfirmation(skip: Boolean) { preferences.edit().putBoolean("agent.skipEngineConfirmation", skip).apply() }

    companion object {
        private fun config(c: PanelConfig) = buildJsonObject {
            put("provider", c.provider); put("model", c.model)
            c.effort?.let { put("effort", it) }
            c.fast?.let { put("fast", it) }
            c.speed?.let { put("speed", it) }
        }
        private fun JsonObject.text(key: String) = (this[key] as? JsonPrimitive)?.contentOrNull
        private fun configOf(o: JsonObject) = PanelConfig(o.text("provider").orEmpty(), o.text("model").orEmpty(), o.text("effort"),
            (o["fast"] as? JsonPrimitive)?.booleanOrNull, o.text("speed"))

        fun encode(p: PanelPrefs): JsonObject = buildJsonObject {
            put("favorites", JsonArray(p.favorites.map { f -> JsonObject(config(f.setup) + ("uid" to JsonPrimitive(f.uid))) }))
            put("recent", JsonArray(p.recent.map(::config)))
            put("overrides", JsonObject(p.overrides.mapValues { (_, o) ->
                buildJsonObject { o.effort?.let { put("effort", it) }; o.fast?.let { put("fast", it) }; o.speed?.let { put("speed", it) } }
            }))
        }

        fun decode(raw: String?): PanelPrefs {
            // what an older or damaged copy left is no reason to lose the panel: it starts empty
            val o = raw?.let { runCatching { JsonCodecs.json.parseToJsonElement(it) }.getOrNull() as? JsonObject } ?: return PanelPrefs()
            return PanelPrefs(
                favorites = (o["favorites"] as? JsonArray).orEmpty().mapNotNull { it as? JsonObject }
                    .mapNotNull { f -> f.text("uid")?.let { PanelFavorite(it, configOf(f)) } }.filter { it.setup.provider.isNotEmpty() },
                recent = (o["recent"] as? JsonArray).orEmpty().mapNotNull { (it as? JsonObject)?.let(::configOf) }.filter { it.provider.isNotEmpty() },
                overrides = (o["overrides"] as? JsonObject).orEmpty().mapValues { (_, v) ->
                    val e = v as? JsonObject
                    PanelOverride(e?.text("effort"), (e?.get("fast") as? JsonPrimitive)?.booleanOrNull, e?.text("speed"))
                },
            )
        }
    }
}

private object JsonCodecs { val json = Json { ignoreUnknownKeys = true } }

@Composable
internal fun rememberPanelPrefs(scope: PanelScope): MutableState<PanelPrefs> {
    val context = LocalContext.current
    val store = remember(context, scope) { PanelPrefsStore(context, scope) }
    val state = remember(store) { mutableStateOf(store.read()) }
    LaunchedEffect(store) { snapshotFlow { state.value }.collect { store.write(it) } }
    return state
}

/**
 * An engine's mark (claude, codex, api…) as the pill and the rows draw it: direct API providers receive the neutral
 * direct API icon instead of an Agent brand mark; known engines draw their design-system mark; others draw the letter
 * of [name] (a Paseo provider's, [AgentModelPanel.engineNames]), or of the engine's id.
 */
internal fun engineMark(engine: String, name: String? = null, directApiLabel: String? = null): AgentMarkSpec {
    if (AgentModelPanel.isDirectApiEngine(engine)) {
        val title = directApiLabel?.takeIf(String::isNotBlank) ?: name?.takeIf(String::isNotBlank) ?: "Direct API"
        return AgentMarkSpec(kind = null, name = title, surface = null, directApi = true)
    }
    val kind = knownAgentMark(engine)
    val title = when {
        isTraeCliId(engine) -> unknownAgentName(PaseoAgent, name, engine)
        kind == AgentMarkKind.Claude -> "Claude Code"
        kind == AgentMarkKind.Codex -> "Codex"
        kind == AgentMarkKind.Trae -> "TRAE"
        kind == AgentMarkKind.OpenCode -> name?.takeIf(String::isNotBlank) ?: "OpenCode"
        else -> name?.takeIf(String::isNotBlank) ?: engine
    }
    return AgentMarkSpec(kind, title, null)
}

/** An effort as the pill says it: Very high is "Extra" there (the web's pill-only word), the rest their names. */
internal fun pillEffort(id: String, res: Resources): String =
    if (id == "xhigh") res.getString(R.string.chat_modelpill_effort_xhigh_short) else SessionModes.effortLabel(id, res) ?: id

/** Localized label for a speed tier (`standard`, `fast`, `ultrafast`, or custom native tier, #14495). */
internal fun speedLabel(option: SpeedOption, res: Resources): String = when (option.id) {
    SessionSpeed.STANDARD -> res.getString(DesignR.string.designsystem_modelpanel_speed_standard)
    SessionSpeed.FAST -> res.getString(DesignR.string.designsystem_modelpanel_speed_fast)
    SessionSpeed.ULTRAFAST -> res.getString(DesignR.string.designsystem_modelpanel_speed_ultrafast)
    else -> option.name.ifEmpty { option.id }
}

/** Localized detail line for a speed choice (Claude Fast keeps its account/persistence note, #14495). */
internal fun speedNote(engine: String, option: SpeedOption, res: Resources): String? = when {
    engine == "claude" && option.id == SessionSpeed.FAST -> res.getString(DesignR.string.designsystem_modelpanel_claude_fast)
    !option.description.isNullOrBlank() -> option.description
    option.id == SessionSpeed.FAST -> res.getString(DesignR.string.designsystem_modelpanel_speed_fast_detail)
    option.id == SessionSpeed.ULTRAFAST -> res.getString(DesignR.string.designsystem_modelpanel_speed_ultrafast_detail)
    else -> null
}

/**
 * The panel's words of a chat: why rows are off, the efforts' and engines' names, the waiting switch's note. [names]:
 * what the chat calls the engines that are a provider of their own ([AgentModelPanel.engineNames]).
 */
internal fun panelWords(res: Resources, names: Map<String, String> = emptyMap()): ModelPanelWords {
    val directApiName = res.getString(DesignR.string.designsystem_modelpanel_direct_api)
    fun mark(engine: String) = engineMark(engine, names[engine], directApiName)
    return ModelPanelWords(
        reason = { reason ->
            when (reason) {
                PanelReason.OtherProvider -> res.getString(R.string.chat_modelpanel_other_provider)
                is PanelReason.OtherEngine -> res.getString(R.string.chat_modelpanel_other_engine, mark(reason.from).name, mark(reason.to).name)
                is PanelReason.ModelFixed -> res.getString(R.string.chat_modelpanel_model_fixed, mark(reason.engine).name)
                PanelReason.Locked -> res.getString(R.string.chat_modelpanel_locked)
                PanelReason.Busy -> res.getString(R.string.chat_modelpanel_busy)
                PanelReason.ProviderGone -> res.getString(R.string.chat_modelpill_provider_gone)
                PanelReason.SupervisionUnavailable -> res.getString(R.string.chat_modelpanel_supervision_unavailable)
                is PanelReason.Hub -> reason.words
            }
        },
        effort = { SessionModes.effortLabel(it, res) ?: it },
        engine = { mark(it).name },
        note = { note ->
            when (note) {
                is PanelNote.Pending -> res.getString(R.string.chat_modelpanel_pending_note, note.provider)
                PanelNote.Engine -> res.getString(R.string.chat_modelpanel_engine_note)
                PanelNote.NextStart -> res.getString(R.string.chat_modes_next_start)
            }
        },
        mark = { mark(it) },
        speed = { speedLabel(it, res) },
        speedNote = { engine, option -> speedNote(engine, option, res) },
    )
}

/**
 * The pill's content and spoken words for a setup ([pending]: the next message's, while a switch waits); [names] as in
 * [panelWords]. [runtime]: name the launcher the setup runs on (a Persona chat, where one model runs on several
 * runtimes) in the pill and in its spoken words.
 */
internal fun pillContent(view: PillView, pending: PillSetup?, ultracode: Boolean, res: Resources,
    names: Map<String, String> = emptyMap(), runtime: Boolean = false): Pair<ModelPillContent, String> {
    val shown = pending ?: view.setup
    val runtimeName = shown.provider.takeIf { runtime && it.isNotBlank() }
    val normalizedEffort = persona.core.domain.models.ModelPanel.normalizeEffort(shown.effort)
    val model = ModelVariantGroups.pillDisplayName(shown.model, normalizedEffort, shown.engine)
    val mark = engineMark(shown.engine, names[shown.engine], res.getString(DesignR.string.designsystem_modelpanel_direct_api))
    val handoff = pending != null && pending.engine != view.setup.engine
    val provider = if (handoff) mark.name else shown.provider
    val activeSpeed = shown.speed?.takeIf { pending == null }
    val content = ModelPillContent(provider, model, mark, normalizedEffort?.let { pillEffort(it, res) },
        ultracode = ultracode && pending == null, pending = pending != null, pendingEngine = handoff,
        loading = res.getString(R.string.chat_modelpill_loading).takeIf { view.loading && pending == null },
        failed = view.failed && pending == null, speed = activeSpeed, runtime = runtimeName)
    val effort = normalizedEffort?.let { SessionModes.effortLabel(it, res) ?: it }
    val spokenModel = if (runtimeName != null && model != null) "$runtimeName · $model" else model
    val loading = content.loading
    val baseSpoken = when {
        loading != null -> loading
        content.failed -> res.getString(R.string.chat_modelpill_failed)
        pending != null -> if (effort != null) res.getString(R.string.chat_modelpill_spoken_pending_effort, provider, model.orEmpty(), effort)
            else res.getString(R.string.chat_modelpill_spoken_pending, provider, model.orEmpty())
        effort != null -> res.getString(R.string.chat_modelpill_spoken_effort, spokenModel ?: shown.provider, effort)
        else -> res.getString(R.string.chat_modelpill_spoken, spokenModel ?: shown.provider)
    }
    val spoken = if (activeSpeed != null && loading == null && !content.failed) {
        "$baseSpoken · ${speedLabel(SpeedOption(activeSpeed), res)}"
    } else baseSpoken
    return content to spoken
}

/** How long a requested runtime switch is drawn on a Persona chat's pill at most while the hub carries it out. */
internal const val SWITCH_DRAWN_MILLIS = 120_000L

/** Immediate local feedback until a fresh authority observes the switch, independent of transcript size. */
internal data class DrawnSwitch(val switch: PendingSwitch?, val observation: Long)

internal fun DrawnSwitch?.over(session: Session, observed: Long): Session =
    if (this == null || observed != observation) session else session.copy(pendingSwitch = switch)

/** The user's next message from the chat carries out a launcher or engine switch waiting on [session] ([on]: an Agent chat). */
internal fun switchesNext(session: Session?, on: Boolean): Boolean = on && session != null &&
    session.pendingSwitch?.launcher?.let { it.isNotEmpty() && it != AgentModelPanel.launcher(session) } == true

/**
 * An Agent chat's model pill and its panel (#5055, the web's `ModelPill` and `lib/session-panel.ts`, shared across every
 * style): what runs, or the switch the next message carries out; a tap opens the panel. A pick on the session's own
 * launcher switches its model at once (`POST …/modes {model}` then `{effort}`); on a hub with `launcher_switch` or
 * `engine_switch` an Agent may pick a model of another launcher or engine, which is recorded for the user's next message
 * ([onSwitch] draws it at once). The flyout's effort of the model that runs applies at once, and ultracode is there too.
 */
@Composable
internal fun AgentModelPill(
    session: Session,
    state: ChatChromeState,
    creation: AgentCreationService?,
    online: Boolean,
    width: ModelPillWidth,
    onSwitch: (DrawnSwitch) -> Unit,
    onOverlay: (Boolean) -> Unit,
    switchObservation: Long = 0L,
    openRequested: Boolean = false,
    onOpenHandled: () -> Unit = {},
    onConfigure: (() -> Unit)? = null,
) {
    if (session.unlisted) return
    val res = LocalResources.current
    val features = LocalHubFeatures.current
    val scope = rememberCoroutineScope()
    val lists = remember(creation) { ModelLists(scope) { operationFeedback(it).text.resolve(res) } }
    val machine = session.machineId
    val own = AgentModelPanel.launcher(session)
    val ownHost = AgentModelPanel.modelHost(session)
    fun listFor(provider: String): ModelList = lists.list(machine, provider, if (provider == own) ownHost else null)
    var open by remember { mutableStateOf(false) }
    var picking by remember { mutableStateOf(false) }
    var speedApplying by remember(session.key) { mutableStateOf(false) }
    var prefs by rememberPanelPrefs(PanelScope.Agent)
    val context = LocalContext.current.applicationContext
    val panelSettings = remember(context) { PanelPrefsStore(context, PanelScope.Agent) }
    var skipConfirmation by remember(panelSettings) { mutableStateOf(panelSettings.skipsEngineConfirmation()) }
    LaunchedEffect(openRequested) { if (openRequested) { open = true; onOverlay(true); onOpenHandled() } }
    LaunchedEffect(open) { onOverlay(open) }
    DisposableEffect(Unit) { onDispose { onOverlay(false) } }
    LaunchedEffect(machine, own, ownHost, creation) {
        creation?.let { c -> lists.read(machine, own, host = ownHost) { c.launcherModels(machine, own, refresh = false, host = ownHost) } }
    }
    // the launcher a waiting switch moves to: its list names the model the next message runs on
    val switchTo = session.pendingSwitch?.launcher?.takeIf { it.isNotEmpty() && it != own }
    LaunchedEffect(machine, switchTo, creation) { val to = switchTo ?: return@LaunchedEffect; creation?.let { c -> lists.read(machine, to) { c.launcherModels(machine, to) } } }
    LaunchedEffect(open, creation, machine, own, ownHost) {
        val c = creation ?: return@LaunchedEffect
        if (!open) return@LaunchedEffect
        // each opening reads every list again behind the ones shown, the session's own first
        lists.read(machine, own, again = true, host = ownHost) { c.launcherModels(machine, own, refresh = false, host = ownHost) }
        lists.readMachine(lists.launchers, machine, { c.launchers(machine) }) {
            lists.launchers[machine].orEmpty().filter { it.name != own }.forEach { l -> lists.read(machine, l.name, again = true) { c.launcherModels(machine, l.name) } }
        }
    }
    val launchers = lists.launchers[machine]
    // A Paseo provider is named and marked as itself, never as Paseo (#8143): its own by its label, the others by their launcher's.
    val names = remember(session.agent, session.agentLabelHint, session.launcher, launchers) { AgentModelPanel.engineNames(session, launchers) }
    val view = AgentModelPanel.pill(session, listFor(own), launchers)
    val pending = AgentModelPanel.pendingPill(session, ::listFor, launchers, res.getString(R.string.chat_modelpill_default_model))
    val (content, spoken) = pillContent(view, pending, Ultracode.on(session), res, names)
    val (model, effort) = AgentModelPanel.switches(session)
    val canSpeed = AgentModelPanel.canSwitchSpeed(session)
    val canOpen = model || effort || canSpeed || pending != null || AgentModelPanel.switchesEngine(session, features)
    val editable = online && state.available && canOpen
    val placement = LocalComposerModelAccess.current
    LaunchedEffect(placement?.openRequested) {
        if (placement?.openRequested == true) {
            if (editable && !picking) open = true
            placement.onOpenHandled()
        }
    }
    if (placement?.show != false) {
        JModelPill(content, spoken, if (canOpen) ({ open = true }) else null, Modifier.testTag("model-pill"), width = width, open = open,
            enabled = editable && !picking)
    }
    if (!open) return
    val panel = AgentModelPanel.panel(session, launchers, ::listFor, features)
    fun step(s: ModeStep) = when (s) {
        is ModeStep.Model -> ChatAction.Modes(model = s.model)
        is ModeStep.Effort -> ChatAction.Modes(effort = s.effort)
        is ModeStep.Speed -> ChatAction.Modes(serviceTier = s.serviceTier)
        is ModeStep.Launcher -> ChatAction.Modes(launcher = s.launcher, from = s.from, model = s.model, effort = s.effort)
    }
    val latest by rememberUpdatedState(session)
    fun run(steps: List<ModeStep>, done: (Boolean) -> Unit) {
        if (steps.isEmpty()) return done(true)
        if (!state.available) return done(false)
        state.run(latest, step(steps.first())) { ok -> if (ok) run(steps.drop(1), done) else done(false) }
    }
    var ultracodeAsk by remember(session.key) { mutableStateOf<Ultracode.Ask?>(null) }
    LaunchedEffect(session, ultracodeAsk) { ultracodeAsk?.let { ask -> if (Ultracode.spent(session, ask)) ultracodeAsk = null } }
    var ask by remember(session.key) { mutableStateOf<Pair<PanelConfig, ModeStep.Launcher>?>(null) }
    val running = isRunningSession(session)
    fun plan(config: PanelConfig): List<ModeStep>? =
        AgentModelPanel.pickPlan(session, config, { listFor(it).list }, features, launchers)
    fun apply(config: PanelConfig, steps: List<ModeStep>) {
        picking = true
        run(steps) { ok ->
            picking = false
            if (!ok) return@run
            prefs = prefs.pushRecent(config)
            open = false
            val effortNotice = effortNotKeptMessage(config, panel.providers, panel.state, running, res)
            var switchNotice: String? = null
            steps.filterIsInstance<ModeStep.Launcher>().firstOrNull()?.let { s ->
                if (s.launcher == s.from) onSwitch(DrawnSwitch(null, switchObservation))
                else {
                    onSwitch(DrawnSwitch(PendingSwitch(s.launcher, s.model, s.effort, agent = s.agent), switchObservation))
                    val target = s.agent?.let { engineMark(it, names[it]).name }
                        ?: launchers.orEmpty().firstOrNull { it.name == s.launcher }?.title ?: s.launcher
                    val models = listFor(s.launcher).list?.models.orEmpty()
                    val modelName = s.model?.let { id -> models.firstOrNull { it.id == id }?.label ?: AgentModelPanel.modelLabel(id) }
                        ?: AgentModelPanel.defaultModel(models)?.label
                    switchNotice = res.getString(R.string.chat_modelpanel_switch_scheduled, listOfNotNull(target, modelName).joinToString(" · "))
                }
            }
            listOfNotNull(switchNotice, effortNotice).joinToString(" · ").takeIf(String::isNotEmpty)?.let { state.notice = it }
        }
    }
    JModelPanel(panel.providers, panel.state, prefs, { prefs = it }, remember(res, names) { panelWords(res, names) },
        onPick = { config ->
            if (editable && !picking) {
                plan(config)?.let { steps ->
                    val switch = steps.filterIsInstance<ModeStep.Launcher>().singleOrNull()
                    if (!skipConfirmation && switch != null && AgentModelPanel.needsEngineConfirmation(session, switch)) ask = config to switch
                    else apply(config, steps)
                }
            }
        },
        onDismiss = { open = false }, picking = picking,
        header = {
            if (pending != null && pending.engine != view.setup.engine) {
                JTextButton(stringResource(R.string.chat_engine_switch_cancel_pending),
                    onClick = {
                        picking = true
                        run(listOf(ModeStep.Launcher(own, own))) { ok ->
                            picking = false
                            if (ok) onSwitch(DrawnSwitch(null, switchObservation))
                        }
                    }, modifier = Modifier.padding(horizontal = Tokens.Space.m),
                    enabled = editable && !picking && AgentModelPanel.busy(session) == null)
            }
            if (skipConfirmation && AgentModelPanel.switchesEngine(session, features)) {
                JTextButton(stringResource(R.string.chat_engine_switch_ask_again), onClick = {
                    panelSettings.setSkipEngineConfirmation(false)
                    skipConfirmation = false
                }, modifier = Modifier.padding(horizontal = Tokens.Space.m))
            }
        },
        onApplyCurrent = if (effort && editable) ({ e ->
            if (e.isNotEmpty()) {
                val resolvedVariant = if (AgentModelPanel.engine(session) == "agy") {
                    ModelVariantGroups.resolveAgyEffortVariant(panel.state.current?.model, e)
                } else null
                val ownModels = listFor(own).list?.models.orEmpty()
                if (resolvedVariant != null && (ownModels.isEmpty() || ownModels.any { it.id.equals(resolvedVariant, ignoreCase = true) })) {
                    state.run(session, ChatAction.Modes(model = resolvedVariant))
                } else {
                    state.run(session, ChatAction.Modes(effort = e))
                }
            }
        }) else null,
        onApplySpeed = if (canSpeed && editable) ({ chosen ->
            if (!speedApplying) {
                SessionSpeed.step(latest, chosen, always = true)?.let { s ->
                    speedApplying = true
                    state.run(latest, ChatAction.Modes(serviceTier = s.serviceTier)) { speedApplying = false }
                }
            }
        }) else null,
        speedApplying = speedApplying,
        currentExtra = if (Ultracode.offered(session, features)) ({
            UltracodeSwitchRow(session, ultracodeAsk, editable) { on ->
                ultracodeAsk = Ultracode.Ask(on)
                state.run(session, ChatAction.Modes(ultracode = on)) { ok -> ultracodeAsk = if (ok) Ultracode.Ask(on, sending = false, answered = latest) else null }
            }
        }) else null,
        onReload = { provider ->
            creation?.let { c ->
                val host = if (provider == own) ownHost else null
                lists.read(machine, provider, again = true, host = host) { c.launcherModels(machine, provider, refresh = true, host = host) }
            }
        },
        onConfigure = onConfigure)
    ask?.let { (config, requested) ->
        val steps = plan(config)?.takeIf { it.singleOrNull() == requested }
        EngineSwitchConfirmation(
            onDismiss = { ask = null },
            confirmEnabled = editable && !picking && steps != null,
            onConfirm = { skip ->
                ask = null
                if (editable && !picking && steps != null) {
                    if (skip) {
                        panelSettings.setSkipEngineConfirmation(true)
                        skipConfirmation = true
                    }
                    apply(config, steps)
                }
            },
        )
    }
}

@Composable
internal fun EngineSwitchConfirmation(onDismiss: () -> Unit, confirmEnabled: Boolean = true, onConfirm: (Boolean) -> Unit) {
    var skip by remember { mutableStateOf(false) }
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.chat_engine_switch_title),
        text = stringResource(R.string.chat_engine_switch_explanation),
        confirm = stringResource(R.string.chat_engine_switch_confirm) to { onConfirm(skip) },
        dismiss = stringResource(R.string.chat_engine_switch_keep) to onDismiss,
        confirmEnabled = confirmEnabled,
    ) {
        JRow(stringResource(R.string.chat_engine_switch_skip),
            trailing = { JCheckbox(skip, null) }, onClick = { skip = !skip }, role = Role.Checkbox, titleLines = 2)
    }
}

/** Whether [session] is an active running chat whose effort carry-over notice applies (#26575 #5). */
internal fun isRunningSession(session: Session?): Boolean =
    session != null && session.isLive && !session.isStoppedAgent && !session.isArchivedAgent && (!session.assistant || !session.agent.isNullOrBlank())

/** Localized effort-not-kept notice for an actually applied switch on a running chat; null otherwise. */
private fun effortNotKeptMessage(
    config: PanelConfig,
    providers: List<persona.core.domain.models.PanelProvider>,
    state: persona.core.domain.models.PanelState,
    running: Boolean,
    res: Resources,
): String? = persona.core.domain.models.ModelPanel.effortNotKept(config, providers, state, running)?.let { (modelName, dropped) ->
    res.getString(DesignR.string.designsystem_modelpanel_effort_not_kept, modelName, SessionModes.effortLabel(dropped, res) ?: dropped)
}

/**
 * A pick this page drew for a Persona chat ([pick] null: dropped) until the session's next push ([rev] the row's
 * revision when it was drawn) says what the hub kept.
 */
internal data class DrawnPick(val pick: ModelPick?, val rev: Long?)

private class ConversationSwitchUnavailableException : Exception()

/**
 * A Persona chat's model pill and its panel (#5055, the web's `AssistantModelPill` and `AssistantModelPanel` from #5033;
 * Glass): what the chat's next message runs on and, in the panel's strip, where that comes from. On a hub with
 * `assistant_model_pick` a pick is kept for the conversation (`PUT …/model`, drawn at once, put back with the hub's
 * words if it says no) and Follow default / Undo pick drops it (`DELETE`); on a hub with `assistant_segments`, switching
 * an existing conversation across engines or runtimes confirms first and submits `POST …/switch`; on an older hub the
 * pick lives on this page ([pagePick]) and goes with each message. Every Assistant conversation exposes the pill (#9248,
 * #13956); [session] null is the new-chat page, whose pick goes with the start.
 */
@Composable
fun PersonaModelPill(
    session: Session?,
    machineId: String,
    management: AssistantManagement?,
    width: ModelPillWidth,
    pagePick: ModelPick?,
    onPagePick: (ModelPick?) -> Unit,
    onNotice: (String) -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    onOverlay: (Boolean) -> Unit = {},
    onConfigure: (() -> Unit)? = null,
    /** An effort on an older hub, which keeps it on the session (`POST …/modes`); null: not offered. */
    onEffort: ((String) -> Unit)? = null,
    /** A one-off request from this page's model-route remedy to open this same picker. */
    openRequested: Boolean = false,
    onOpenHandled: () -> Unit = {},
    /** A one-off request to follow the default, using the same optimistic clear as the panel's strip. */
    clearRequested: Boolean = false,
    onClearHandled: () -> Unit = {},
    /** Known leader conversation ids for this manager, used to label Follow default vs Undo pick before config arrives. */
    leaderConversations: Set<String> = emptySet(),
    /** Called after a confirmed cross-engine conversation switch so the page can refresh authoritative state. */
    onSwitched: () -> Unit = {},
    /** Four-dimension execution catalog & validation API; null or 404 falls back directly to JModelPanel. */
    execution: ExecutionConfig? = null,
    /** Draft wire `service_tier` (`priority`, `ultrafast`, …) selected on the new-chat starter. */
    pageServiceTier: String? = null,
    /** Updates the draft wire `service_tier` on the new-chat starter (null for Standard / unsupported). */
    onPageServiceTier: ((String?) -> Unit)? = null,
    /** True when the new-chat caller can forward `service_tier` to `POST /api/v1/assistant/conversations`. */
    startSpeedSupported: Boolean = false,
    /** Sends a standalone live `POST …/modes {service_tier}` on a running Assistant session. */
    onServiceTier: ((String, (Boolean) -> Unit) -> Unit)? = null,
) {
    if (session?.unlisted == true) return
    val res = LocalResources.current
    val features = LocalHubFeatures.current
    val scope = rememberCoroutineScope()
    val lists = remember(management) { ModelLists(scope) { operationFeedback(it).text.resolve(res) } }
    var open by remember { mutableStateOf(false) }
    var forceClassicPanel by remember { mutableStateOf(false) }
    var prefs by rememberPanelPrefs(PanelScope.Assistant)
    var config by remember(management) { mutableStateOf<persona.core.contracts.api.AssistantConfig?>(null) }
    var configLoaded by remember(management) { mutableStateOf(false) }
    var drawn by remember(session?.key) { mutableStateOf<DrawnPick?>(null) }
    var supervisionRequired by remember(session?.key) { mutableStateOf(false) }
    var switchPick by remember(session?.key) { mutableStateOf<ModelPick?>(null) }
    var switchConfig by remember(session?.key) { mutableStateOf<PanelConfig?>(null) }
    var switchRequest by remember(session?.key) { mutableStateOf<ConversationSwitchRequest?>(null) }
    var switchError by remember(session?.key) { mutableStateOf<String?>(null) }
    var switching by remember(session?.key) { mutableStateOf(false) }
    var switchUncertain by remember(session?.key) { mutableStateOf(false) }
    var speedApplying by remember(session?.key) { mutableStateOf(false) }
    var pinBusy by remember(session?.key) { mutableStateOf(false) }
    val latestSession by rememberUpdatedState(session)
    // A runtime switch this page asked for, drawn on the pill at once until the conversation runs on it (or a while passed).
    var requestedSwitch by remember(session?.key) { mutableStateOf<ModelPick?>(null) }
    LaunchedEffect(open) { onOverlay(open); if (!open) forceClassicPanel = false }
    LaunchedEffect(openRequested) {
        if (openRequested) { open = true; onOverlay(true); onOpenHandled() }
    }
    DisposableEffect(Unit) { onDispose { onOverlay(false) } }
    LaunchedEffect(management) {
        try { config = management?.config() }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) { }
        finally { configLoaded = true }
    }
    val loadedConfig = config
    val roleReady = session == null || configLoaded
    val isMain = session != null && loadedConfig?.main == session.sessionId
    val followsDefault = session != null && (isMain ||
        loadedConfig?.backgroundSupervisor == session.sessionId ||
        session.sessionId in loadedConfig?.leaders.orEmpty() ||
        session.sessionId in leaderConversations ||
        session.origin == "task")
    fun readCatalog(refresh: Boolean = false) {
        if (!roleReady) return // Wait until the conversation's role is known.
        val api = management ?: return
        if (machineId.isNotBlank()) lists.readAssistantCatalog(machineId, main = isMain) {
            if (isMain) api.mainAssistantLauncherList(machineId, refresh) else api.assistantLauncherList(machineId, refresh)
        }
    }
    fun readModels(provider: String, again: Boolean = false) {
        val api = management ?: return
        if (machineId.isNotBlank()) lists.readAssistantModels(machineId, provider, again) { api.launcherModels(machineId, provider) }
    }
    LaunchedEffect(management, machineId, session?.rev, isMain, roleReady) {
        // Hub pushes can change the effective Main chat model even while the panel is closed (#6542).
        readCatalog()
    }
    LaunchedEffect(management, machineId, open, isMain, roleReady) {
        if (open) {
            val previous = lists.assistantCatalog(machineId, main = isMain)
            readCatalog(refresh = previous is JLoadable.Failed || previous is JLoadable.Loaded && previous.failure != null)
        }
    }
    val kept = PersonaModelPanel.MODEL_PICK in features
    val canSwitch = PersonaModelPanel.SEGMENTS in features
    LaunchedEffect(open, canSwitch, management, session?.key) {
        val s = session ?: return@LaunchedEffect
        val api = management ?: return@LaunchedEffect
        if (!canSwitch) {
            supervisionRequired = false
            return@LaunchedEffect
        }
        if (!open) return@LaunchedEffect
        try {
            supervisionRequired = api.conversationSwitchState(s.key).supervisionRequired
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            // Keep existing supervision state; the hub re-attests on switch submission.
        }
    }
    val shownSession = session?.let { s -> drawn?.takeIf { it.rev == s.rev }?.let { s.copy(modelPick = it.pick) } ?: s }
    val starterSpeedAllowed = shownSession == null && startSpeedSupported && PersonaModelPanel.START_SERVICE_TIER in features
    val chat = PersonaModelPanel.Chat(shownSession, isMain = isMain, kept = kept,
        config = config?.launcher, pagePick = pagePick, followsDefault = followsDefault,
        pageSpeed = pageServiceTier?.let(SessionSpeed::speedId)?.takeIf(String::isNotEmpty),
        startSpeedSupported = starterSpeedAllowed)
    val catalog = lists.assistantCatalog(machineId, main = isMain)
    val info = (catalog as? JLoadable.Loaded)?.value
    val setup = PersonaModelPanel.setup(chat, info)
    LaunchedEffect(management, machineId, setup.provider) { readModels(setup.provider) }
    LaunchedEffect(open, management, machineId, info) {
        if (open) info?.launchers.orEmpty().forEach { readModels(it.name, again = true) }
    }
    val view = PersonaModelPanel.pill(chat, setup, info, lists.list(machineId, setup.provider))
    val waitingSwitch = requestedSwitch?.takeUnless { PersonaModelPanel.switchSettled(session, it.launcher) }
    LaunchedEffect(requestedSwitch, session?.launcher) {
        val target = requestedSwitch ?: return@LaunchedEffect
        if (PersonaModelPanel.switchSettled(session, target.launcher)) { requestedSwitch = null; return@LaunchedEffect }
        // A switch the hub expired or refused never lands: stop drawing it, the row says what runs.
        kotlinx.coroutines.delay(SWITCH_DRAWN_MILLIS)
        requestedSwitch = null
    }
    val pendingSetup = waitingSwitch?.let { PersonaModelPanel.pendingPill(chat, it, info, lists.list(machineId, it.launcher)) }
    val (content, spoken) = pillContent(view, pendingSetup, false, res, runtime = true)
    val placement = LocalComposerModelAccess.current
    LaunchedEffect(placement?.openRequested) {
        if (placement?.openRequested == true) {
            if (enabled && management != null) open = true
            placement.onOpenHandled()
        }
    }
    if (placement?.show != false) {
        JModelPill(content, spoken, if (management != null) ({ open = true }) else null, modifier.testTag("model-pill"), width = width, open = open,
            enabled = enabled)
    }
    suspend fun drawWhile(next: DrawnPick, write: suspend () -> Unit) =
        drawWhileWriting(drawn, next, { drawn = it }, { onNotice(operationFeedback(it).text.resolve(res)) }, write)
    fun keep(pick: ModelPick?, after: () -> Unit = {}) {
        val s = session
        if (s == null || !kept) { onPagePick(pick); after(); return }
        val before = drawn
        // a pinned pick stays pinned when another model is picked (the hub keeps the pin)
        drawn = DrawnPick(pick?.let { if (shownSession?.modelPick?.pinned == true) it.copy(pinned = true) else it }, s.rev)
        scope.launch {
            try {
                if (pick == null) management?.clearModelPick(s.key) else management?.setModelPick(s.key, pick)
                after()
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) { drawn = before; onNotice(operationFeedback(error).text.resolve(res)) }
        }
    }
    LaunchedEffect(clearRequested) {
        if (!clearRequested) return@LaunchedEffect
        val s = session
        if (s == null || !kept) {
            onPagePick(null)
            onClearHandled()
            return@LaunchedEffect
        }
        try { drawWhile(DrawnPick(null, s.rev)) { management?.clearModelPick(s.key) } } finally { onClearHandled() }
    }
    val executionCatalog = rememberExecutionCatalog(execution, machineId, enabled = open && execution != null)
    val recommended = remember(executionCatalog) { ExecutionRules.recommendedPicks(executionCatalog) }
    if (!open) return
    val running = isRunningSession(session)
    val panel = PersonaModelPanel.panel(
        setup,
        info,
        { lists.list(machineId, it) },
        typed = PersonaModelPanel.TYPED_MODELS in features,
        engine = session?.let(AgentModelPanel::engine) ?: "claude",
        running = running,
        switching = canSwitch && kept && session != null,
        supervision = supervisionRequired,
        session = shownSession,
        starting = starterSpeedAllowed,
    )
    val currentRowName = panel.providers.firstOrNull { it.id == setup.provider }?.models
        ?.firstOrNull { it.id == panel.state.current?.model }
        ?.let { m ->
            if (ModelVariantGroups.effortVariantBase(m.id, m.defaultEffort) != null) {
                ModelVariantGroups.withoutEffortQualifier(m.name)
            } else m.name
        }
    val named = listOfNotNull(
        info?.launchers?.firstOrNull { it.name == setup.provider }?.title ?: setup.provider,
        currentRowName ?: view.setup.model,
    ).joinToString(" · ")
    // Pin the chat's own pick (feature assistant_model_pick_pin): Switch all models then leaves it on this model.
    val canPin = PersonaModelPanel.PICK_PIN in features && kept && shownSession?.modelPick != null
    val pinComposable: @Composable () -> Unit = {
        val s = session
        val current = shownSession?.modelPick
        if (canPin && s != null && current != null) {
            PickPinRow(current.pinned, pinBusy) { next ->
                if (pinBusy) return@PickPinRow
                pinBusy = true
                // Undispatched: the pin is drawn in this frame, before the write suspends.
                scope.launch(start = kotlinx.coroutines.CoroutineStart.UNDISPATCHED) {
                    try {
                        drawWhile(DrawnPick(current.copy(pinned = next), s.rev)) { management?.setModelPickPinned(s.key, next) }
                            .let { saved -> if (saved) onNotice(pinNotice(res, s, next, named)) }
                    } finally { pinBusy = false }
                }
            }
        }
    }
    fun needsExplicitSwitch(pick: ModelPick): Boolean {
        val s = session ?: return false
        if (!kept || !canSwitch) return false
        val provider = panel.providers.firstOrNull { it.id == pick.launcher } ?: return false
        val target = info?.launchers?.firstOrNull { it.name == pick.launcher } ?: return false
        return PersonaModelPanel.switchNeeded(s, target, provider.engine)
    }
    fun queueSwitch(pick: ModelPick, config: PanelConfig, classic: Boolean = false) {
        switchPick = pick
        switchConfig = config
        switchRequest = null
        switchError = null
        switchUncertain = false
        if (classic) forceClassicPanel = true
    }
    fun cancelSwitch() {
        if (switching) return
        switchPick = null; switchConfig = null; switchRequest = null; switchError = null; switchUncertain = false
    }
    fun confirmSwitch() {
        val s = session ?: return
        val pick = switchPick ?: return
        val api = management ?: return
        if (switching) return
        switching = true
        switchError = null
        scope.launch {
            var submitted = false
            try {
                val request = switchRequest ?: run {
                    val state = api.conversationSwitchState(s.key)
                    PersonaModelPanel.buildSwitchRequest(s, pick, state, UUID.randomUUID().toString())
                        ?: throw ConversationSwitchUnavailableException()
                }.also { switchRequest = it }
                submitted = true
                val confirmedConfig = switchConfig
                api.submitConversationSwitch(s.key, request)
                requestedSwitch = pick
                confirmedConfig?.let { prefs = prefs.pushRecent(it) }
                switchPick = null
                switchConfig = null
                switchRequest = null
                switchError = null
                switchUncertain = false
                open = false
                val effortNotice = confirmedConfig?.let { effortNotKeptMessage(it, panel.providers, panel.state, running, res) }
                onNotice(listOfNotNull(res.getString(R.string.chat_modelpanel_switch_requested), effortNotice).joinToString(" · "))
                onSwitched()
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val detail = if (error is ConversationSwitchUnavailableException) {
                    res.getString(R.string.chat_modelpanel_switch_unavailable)
                } else {
                    hubReason(error) ?: operationFeedback(error).text.resolve(res)
                }
                val uncertain = submitted && hubCodedFailure(error)?.delivered != "none"
                switchUncertain = uncertain
                switchError = if (uncertain) {
                    res.getString(R.string.chat_modelpanel_switch_unconfirmed, detail)
                } else {
                    detail
                }
            } finally {
                switching = false
            }
        }
    }
    if (executionCatalog != null && recommended.isNotEmpty() && !forceClassicPanel && switchPick == null) {
        SimpleModelSheet(
            catalog = executionCatalog,
            picks = recommended,
            machine = machineId,
            current = shownSession?.modelPick?.let { pick ->
                if (pick.launcher == setup.provider && ModelVariantGroups.splitAgyEffortVariant(setup.model) != null) {
                    pick.copy(model = panel.state.current?.model ?: setup.model, effort = panel.state.current?.effort ?: setup.effort)
                } else pick
            } ?: ModelPick(
                launcher = setup.provider,
                model = panel.state.current?.model ?: setup.model,
                effort = panel.state.current?.effort ?: setup.effort,
            ),
            keptSession = if (kept) session else null,
            management = management,
            execution = execution,
            header = {
                PickStrip(chat, setup, named) {
                    keep(null) { open = false }
                }
                pinComposable()
            },
            onApply = { pick ->
                if (needsExplicitSwitch(pick)) {
                    queueSwitch(pick, PanelConfig(pick.launcher, pick.model.orEmpty(), pick.effort), classic = true)
                    false
                } else {
                    val recent = if (pick.launcher.isNotBlank() && !pick.model.isNullOrBlank()) {
                        PanelConfig(pick.launcher, pick.model.orEmpty(), pick.effort)
                    } else null
                    val s = session
                    if (s == null || !kept) {
                        recent?.let { prefs = prefs.pushRecent(it) }
                        onPagePick(pick)
                        if (pick.effort != null && pick.effort != session?.effort) onEffort?.invoke(pick.effort!!)
                        true
                    } else {
                        drawWhile(DrawnPick(if (shownSession?.modelPick?.pinned == true) pick.copy(pinned = true) else pick, s.rev)) {
                            management?.setModelPick(s.key, pick)
                            recent?.let { prefs = prefs.pushRecent(it) }
                            onSwitched()
                        }
                    }
                }
            },
            onRestored = { restored ->
                val s = session
                if (s != null && kept) {
                    drawn = DrawnPick(restored, s.rev)
                    onSwitched()
                } else {
                    onPagePick(restored)
                }
            },
            onNotice = onNotice,
            onMore = { forceClassicPanel = true },
            onDismiss = { open = false },
        )
        return
    }
    JModelPanel(panel.providers, panel.state, prefs, { prefs = it }, remember(res) { panelWords(res) },
        onPick = { picked ->
            val targetList = lists.list(machineId, picked.provider).list
            val pick = PersonaModelPanel.pickOf(picked, targetList, panel.state.current)
            if (pick == null) {
                if (shownSession == null && onPageServiceTier != null) {
                    val row = targetList?.models?.firstOrNull { it.id == picked.model }
                    onPageServiceTier(if (starterSpeedAllowed) PersonaModelPanel.startServiceTier(row, picked.effectiveSpeed) else null)
                }
                open = false
                return@JModelPanel
            }
            if (needsExplicitSwitch(pick)) {
                queueSwitch(pick, picked)
                return@JModelPanel
            }
            prefs = prefs.pushRecent(picked)
            keep(pick) {
                effortNotKeptMessage(picked, panel.providers, panel.state, running, res)?.let(onNotice)
            }
            if (shownSession == null && onPageServiceTier != null) {
                val row = targetList?.models?.firstOrNull { it.id == picked.model }
                onPageServiceTier(if (starterSpeedAllowed) PersonaModelPanel.startServiceTier(row, picked.effectiveSpeed) else null)
            }
            // an older hub keeps the effort on the session (what the effort chip did)
            if ((!kept || session == null) && pick.effort != null && pick.effort != session?.effort) onEffort?.invoke(pick.effort!!)
            open = false
        },
        onDismiss = {
            if (!switching) {
                cancelSwitch()
                open = false
            }
        },
        picking = switching,
        header = {
            PickStrip(chat, setup, named) {
                keep(null)
                if (shownSession == null) onPageServiceTier?.invoke(null)
            }
            pinComposable()
        },
        onApplyCurrent = panel.state.current?.let { now -> { effort: String ->
            val nextEffort = persona.core.domain.models.ModelPanel.normalizeEffort(effort)
            PersonaModelPanel.pickOf(now.copy(effort = nextEffort), lists.list(machineId, now.provider).list, null)?.let { pick ->
                if (needsExplicitSwitch(pick)) {
                    queueSwitch(pick, now.copy(model = pick.model ?: now.model, effort = pick.effort))
                } else if (session != null && kept) {
                    keep(pick)
                } else {
                    onPagePick(pick)
                    if (pick.model == null || pick.model == now.model || !pick.effort.isNullOrEmpty()) {
                        onEffort?.invoke(pick.effort.orEmpty())
                    }
                }
            }
        } },
        onApplySpeed = when {
            shownSession != null && SessionSpeed.canSwitchAssistant(shownSession) && enabled && onServiceTier != null -> ({ chosen ->
                val currentSession = latestSession ?: shownSession
                if (!speedApplying) {
                    SessionSpeed.assistantStep(currentSession, chosen, always = true)?.let { step ->
                        speedApplying = true
                        onServiceTier(step.serviceTier) { speedApplying = false }
                    }
                }
            })
            shownSession == null && starterSpeedAllowed && onPageServiceTier != null -> ({ chosen ->
                val now = panel.state.current
                val list = now?.let { lists.list(machineId, it.provider).list }
                val row = now?.let { AgentModelPanel.currentModelRow(list?.models.orEmpty(), it.model) }
                val wireTier = PersonaModelPanel.startServiceTier(row, chosen)
                if (wireTier != null && pagePick == null && now != null) {
                    PersonaModelPanel.pickOf(now, list, null)?.let(onPagePick)
                }
                onPageServiceTier(wireTier)
            })
            else -> null
        },
        speedApplying = speedApplying,
        onReload = { readModels(it, again = true) },
        onConfigure = onConfigure,
        catalog = when {
            machineId.isBlank() -> JLoadable.Loaded(Unit)
            catalog is JLoadable.Failed -> catalog.copy(title = stringResource(R.string.chat_conversation_models_failed))
            else -> catalog
        },
        onRetryCatalog = if (machineId.isNotBlank()) ({ readCatalog(refresh = true) }) else null)
    switchPick?.let { pendingSwitch ->
        val targetName = panel.providers.firstOrNull { it.id == pendingSwitch.launcher }?.name ?: pendingSwitch.launcher
        PersonaSwitchConfirmation(
            targetName = targetName,
            error = switchError,
            switching = switching,
            uncertain = switchUncertain,
            onDismiss = ::cancelSwitch,
            onConfirm = ::confirmSwitch,
        )
    }
}

@Composable
internal fun PersonaSwitchConfirmation(
    targetName: String,
    error: String?,
    switching: Boolean,
    uncertain: Boolean,
    onDismiss: () -> Unit,
    onConfirm: () -> Unit,
) {
    val palette = PersonaTheme.palette
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.chat_modelpanel_switch_title),
        text = stringResource(R.string.chat_modelpanel_switch_explanation, targetName),
        confirm = stringResource(R.string.chat_modelpanel_switch_confirm) to onConfirm,
        dismiss = stringResource(if (uncertain) DesignR.string.designsystem_close else DesignR.string.designsystem_cancel) to onDismiss,
        confirmEnabled = !switching,
        dismissEnabled = !switching,
        confirmLoading = switching,
        content = error?.takeIf(String::isNotBlank)?.let { message ->
            {
                Text(
                    message,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Assertive }.testTag("switch-error"),
                    style = PersonaTheme.type.caption,
                    color = palette.danger.text,
                )
            }
        },
    )
}

/** Draws [next] on the pill at once and runs [write]; a refusal puts [before] back and is told through [onFail]. True when
 *  the write went through. Cancellation puts [before] back too and passes on. */
internal suspend fun drawWhileWriting(before: DrawnPick?, next: DrawnPick, draw: (DrawnPick?) -> Unit, onFail: (Exception) -> Unit,
    write: suspend () -> Unit): Boolean {
    draw(next)
    return try {
        write()
        true
    } catch (cancelled: CancellationException) {
        draw(before)
        throw cancelled
    } catch (error: Exception) {
        draw(before)
        onFail(error)
        false
    }
}

/** What the page says after a pin or unpin of [session]'s pick, [named] being the model it keeps. */
private fun pinNotice(res: Resources, session: Session, pinned: Boolean, named: String): String {
    val name = session.title.ifBlank { res.getString(R.string.chat_modelpanel_pin_this_chat) }
    return if (pinned) res.getString(R.string.chat_modelpanel_pin_saved, name, named) else res.getString(R.string.chat_modelpanel_pin_cleared, name)
}

/** The strip on top of a Persona chat's panel (the web's `PickStrip`): where the setup comes from and, for a pick, the way back. */
/** "Keep this model when switching all models", under the strip, while the chat keeps a pick of its own. */
@Composable
internal fun PickPinRow(pinned: Boolean, busy: Boolean, onChange: (Boolean) -> Unit) {
    Column(Modifier.fillMaxWidth().testTag("pick-pin")) {
        JSwitchRow(stringResource(R.string.chat_modelpanel_pin_label), pinned, onChange, Modifier.testTag("pick-pin-toggle"),
            subtitle = stringResource(R.string.chat_modelpanel_pin_hint), enabled = !busy, titleLines = 2, subtitleLines = 3)
        JDivider()
    }
}

@Composable
private fun PickStrip(chat: PersonaModelPanel.Chat, setup: PersonaModelPanel.Setup, named: String, onBack: () -> Unit) {
    val palette = PersonaTheme.palette
    val text = when {
        chat.session == null -> stringResource(R.string.chat_modelpill_header_new, named)
        setup.source == PersonaModelPanel.Source.Pick ->
            stringResource(if (chat.kept) R.string.chat_modelpill_header_picked else R.string.chat_modelpill_header_picked_page, named)
        setup.source == PersonaModelPanel.Source.Default -> stringResource(R.string.chat_modelpill_header_default, named)
        else -> stringResource(R.string.chat_modelpill_header_own, named)
    }
    // the main chat, leaders, supervisor, task chats and the new one go back to the default; another chat's pick is undone (it then keeps what it runs)
    val back = stringResource(if (chat.session != null && !chat.followsDefault) R.string.chat_modelpill_undo_pick else R.string.chat_modelpill_follow_default)
    Column(Modifier.fillMaxWidth().testTag("pick-strip")) {
        Row(Modifier.fillMaxWidth().padding(horizontal = pagePadding, vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(text, Modifier.weight(1f), style = PersonaTheme.type.micro, color = palette.ink2)
            if (setup.source == PersonaModelPanel.Source.Pick) JTextButton(back, onBack)
        }
        JDivider()
    }
}
