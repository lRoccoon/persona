package persona.feature.assistant.settings

import android.content.Context
import android.content.res.Resources
import androidx.annotation.StringRes
import persona.feature.assistant.R
import persona.core.contracts.Machine
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.ModelLedBundleApplyRequest
import persona.core.contracts.api.ModelLedBundleApplyResult
import persona.core.contracts.api.ModelLedBundlePreview
import persona.core.contracts.api.ModelLedBundleSettingKey
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.contracts.api.StandingMemoryBytes
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.AssistantSkills
import persona.core.contracts.api.MemoryEdit
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.parseTime
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.ZoneId
import java.util.Locale
import java.util.TimeZone

/** The three bounded minute windows in the routine supervision digest (#24025). */
internal enum class SupervisionDigestMinutesField {
    Batch,
    TodoInterval,
    DedupWindow;

    fun value(config: AssistantConfig): Int? = when (this) {
        Batch -> config.supervisionBatchMinutes
        TodoInterval -> config.supervisionTodoIntervalMinutes
        DedupWindow -> config.supervisionDedupWindowMinutes
    }
}

/** The calls Settings › Assistant makes: narrower than [AssistantManagement], so it stays put while that one grows. */
internal interface AssistantSettingsApi {
    suspend fun config(): AssistantConfig
    suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig
    suspend fun modelLedBundlePreview(): ModelLedBundlePreview? = null
    suspend fun applyModelLedBundle(request: ModelLedBundleApplyRequest): ModelLedBundleApplyResult =
        throw UnsupportedOperationException("Model-led enablement bundle unavailable")
    suspend fun memory(): List<MemoryFile>
    suspend fun editMemory(name: String, edit: MemoryEdit): MemoryFile = throw UnsupportedOperationException("Memory editing unavailable")
    suspend fun deleteMemory(name: String)
    suspend fun places(): List<SavedPlace> = emptyList()
    suspend fun savePlace(place: SavedPlace): SavedPlace = throw UnsupportedOperationException("Saved places unavailable")
    suspend fun deletePlace(id: String): Unit = throw UnsupportedOperationException("Saved places unavailable")
    suspend fun skills(): AssistantSkills = throw UnsupportedOperationException("Skills unavailable")
}

internal fun AssistantManagement.settingsApi(): AssistantSettingsApi {
    val management = this
    return object : AssistantSettingsApi {
        override suspend fun config() = management.config()
        override suspend fun updateConfig(update: AssistantConfigUpdate) = management.updateConfig(update)
        override suspend fun modelLedBundlePreview() = management.modelLedBundlePreview()
        override suspend fun applyModelLedBundle(request: ModelLedBundleApplyRequest) = management.applyModelLedBundle(request)
        override suspend fun memory() = management.memoryCards()
        override suspend fun editMemory(name: String, edit: MemoryEdit) = management.editMemory(name, edit)
        override suspend fun deleteMemory(name: String) = management.deleteMemory(name)
        override suspend fun places() = management.places()
        override suspend fun savePlace(place: SavedPlace) = management.savePlace(place)
        override suspend fun deletePlace(id: String) = management.deletePlace(id)
        override suspend fun skills() = management.skills()
    }
}

/**
 * Whether the hub's time zone follows this phone's (the default, as on iOS). The hub keeps the choice too (#1855,
 * `timezone_picked`), so every device leaves a picked zone alone; the phone's copy is what a hub from before goes by.
 */
internal interface TimezoneChoice {
    val phoneZone: String
    var followPhone: Boolean
}

internal class StoredTimezoneChoice(context: Context) : TimezoneChoice {
    private val preferences = context.applicationContext.getSharedPreferences("persona-assistant", Context.MODE_PRIVATE)
    override val phoneZone: String get() = TimeZone.getDefault().id
    override var followPhone: Boolean
        get() = preferences.getBoolean("timezone.follow_phone", true)
        set(value) { preferences.edit().putBoolean("timezone.follow_phone", value).apply() }
}

/** The zone to send so the hub follows the phone; null when it already does or the user picked one. */
internal fun zoneToSync(choice: TimezoneChoice, hubZone: String?): String? =
    choice.phoneZone.takeIf { choice.followPhone && it.isNotBlank() && it != hubZone }

/**
 * Routines and the assistant's sense of "today" follow the phone's zone unless the user picked another one. The hub's
 * word on that wins and is kept on the phone (a zone picked on another phone stays); a hub that has none yet is told
 * this phone's choice once a zone was picked here, so other devices stop changing it.
 */
internal suspend fun followPhoneZone(api: AssistantSettingsApi, choice: TimezoneChoice, known: AssistantConfig? = null): AssistantConfig {
    val config = known ?: api.config()
    config.timezonePicked?.let { choice.followPhone = !it }
    if (config.timezonePicked == null && !choice.followPhone && !config.timezone.isNullOrBlank()) {
        return api.updateConfig(AssistantConfigUpdate(timezone = config.timezone, timezonePicked = true))
    }
    val zone = zoneToSync(choice, config.timezone) ?: return config
    return api.updateConfig(AssistantConfigUpdate(timezone = zone))
}

/** Moving the assistant to another machine, waiting for the user to confirm. */
internal data class MachineMove(val fromName: SettingsText, val to: Machine) {
    fun title(resources: Resources): String = resources.getString(R.string.assistant_settings_move_title, to.displayName)
    fun text(resources: Resources): String = machineMoveWarning(resources, fromName.resolve(resources), to.displayName, to.online)
}

/** Conversations and memory are files on the machine the assistant runs on: they never move with it. */
internal fun machineMoveWarning(resources: Resources, from: String, to: String, online: Boolean): String = buildString {
    append(resources.getString(R.string.assistant_settings_move_text,
        resources.getString(R.string.assistant_settings_move_stays), resources.getString(R.string.assistant_settings_move_fresh, to, from)))
    if (!online) append("\n\n").append(resources.getString(R.string.assistant_settings_move_offline, to))
}

/**
 * Text the state hands the page: a string resource and its arguments, resolved in the page's language. An argument
 * may itself be a [SettingsText] (a fallback name such as "the original machine").
 */
internal class SettingsText(@StringRes val id: Int, vararg val args: Any) {
    fun resolve(resources: Resources): String =
        resources.getString(id, *args.map { if (it is SettingsText) it.resolve(resources) else it }.toTypedArray())

    override fun equals(other: Any?): Boolean = other is SettingsText && other.id == id && other.args.contentEquals(args)
    override fun hashCode(): Int = 31 * id + args.contentHashCode()

    companion object {
        /** A name the user or the hub gave: shown as it is in every language. */
        fun plain(text: String) = SettingsText(R.string.assistant_settings_plain, text)
    }
}

internal data class SettingsNotice(val text: SettingsText, val error: Boolean)

internal data class MemoryState(
    val entries: List<MemoryEntry>? = null,
    val loading: Boolean = false,
    val failed: Boolean = false,
)

/** Saved places list (#9293); [error] is kept when a reload fails so the page can still show what it had. */
internal data class PlacesState(
    val entries: List<SavedPlace>? = null,
    val loading: Boolean = false,
    val failed: Boolean = false,
    val error: String? = null,
)

/**
 * The skills on the assistant's machine (Skills, like iOS): null until read. [failed] when they could not be read,
 * with the hub's own reason when it gave one ([reason], shown as it is).
 */
internal data class SkillsState(
    val list: AssistantSkills? = null,
    val loading: Boolean = false,
    val failed: Boolean = false,
    val reason: String? = null,
) {
    /** The page shows the empty state once it has an answer (or a failure) and no skill to list. */
    val empty: Boolean get() = !loading && (failed || list != null) && list?.skills.isNullOrEmpty()
}

internal data class ModelLedBundleUiState(
    val preview: ModelLedBundlePreview? = null,
    val loading: Boolean = false,
    val applying: Boolean = false,
    val error: String? = null,
)

internal data class AssistantSettingsUiState(
    val config: AssistantConfig? = null,
    val loading: Boolean = false,
    val loadFailed: Boolean = false,
    val busy: Boolean = false,
    val notice: SettingsNotice? = null,
    val move: MachineMove? = null,
    val memory: MemoryState = MemoryState(),
    val places: PlacesState = PlacesState(),
    val skills: SkillsState = SkillsState(),
    val modelLedBundle: ModelLedBundleUiState = ModelLedBundleUiState(),
    val followPhone: Boolean = true
) {
    val permissionSupported: Boolean get() = !loading && !loadFailed &&
        config?.permissionDefaults?.supports(config.manager) == true
}

/** Mutations run one at a time; every outcome lands in [state] (the page shows it, nothing is thrown). */
internal class AssistantSettingsState(
    private val api: AssistantSettingsApi,
    private val timezone: TimezoneChoice,
    /**
     * After a move, before [onMoved]: the hub has no main conversation now, so the outbox must forget the one it bound
     * on the old machine ([persona.core.contracts.api.MainConversationSender.mainChanged]); otherwise the next message
     * to the main conversation goes to that one, an ordinary conversation now.
     */
    private val mainChanged: suspend () -> Unit = {},
    private val recentTaskChatsChanged: suspend () -> suspend (Boolean?) -> Unit = { {} },
    /** After a move: the conversation list now comes from the other machine. */
    private val onMoved: suspend () -> Unit = {},
) {
    private val mutable = MutableStateFlow(AssistantSettingsUiState(followPhone = timezone.followPhone))
    val state = mutable.asStateFlow()
    val phoneZone: String get() = timezone.phoneZone

    private var configRevision = 0L
    private val recentTaskChatsLock = Mutex()

    private fun set(change: AssistantSettingsUiState.() -> AssistantSettingsUiState) = mutable.update(change)

    fun clearNotice() = set { copy(notice = null) }

    suspend fun load() = recentTaskChatsLock.withLock {
        val revision = ++configRevision
        set { copy(loading = true, loadFailed = false) }
        try {
            val config = api.config()
            currentCoroutineContext().ensureActive()
            if (revision != configRevision) return@withLock
            set { copy(config = config) }
            // Like iOS: opening the page brings the hub's zone along with the phone's.
            quietly {
                val synced = followPhoneZone(api, timezone, config)
                currentCoroutineContext().ensureActive()
                if (revision == configRevision) set { copy(config = synced, followPhone = timezone.followPhone) }
            }
        } catch (error: CancellationException) { throw error }
        catch (_: Exception) { if (revision == configRevision) set { copy(loadFailed = true) } }
        finally { if (revision == configRevision) set { copy(loading = false) } }
    }

    fun requestMove(to: Machine, machines: List<Machine>) {
        val config = state.value.config ?: return
        if (state.value.busy || to.id == config.machineId) return
        val from = machines.firstOrNull { it.id == config.machineId }?.displayName ?: config.machineId.ifBlank { null }
        set { copy(move = MachineMove(from?.let(SettingsText::plain) ?: SettingsText(R.string.assistant_settings_move_from_unknown), to)) }
    }

    fun cancelMove() = set { copy(move = null) }

    suspend fun confirmMove() {
        val move = state.value.move ?: return
        set { copy(move = null) }
        val moved = perform(SettingsText(R.string.assistant_settings_move_failed, move.fromName)) {
            // The main conversation is a transcript on the old machine; the next message starts a new one here.
            val config = api.updateConfig(AssistantConfigUpdate(machineId = move.to.id, main = AssistantConfigUpdate.CLEAR_MAIN))
            set { copy(config = config, memory = MemoryState()) }
            done(SettingsText(R.string.assistant_settings_move_done, move.to.displayName))
        }
        if (!moved) return
        quietly { mainChanged() }
        quietly { onMoved() }
        loadMemory()
    }

    /** A default for future conversations; never writes the current conversation's mode. */
    suspend fun setDefaultPermission(mode: String) {
        val config = state.value.config ?: return
        val owner = config.manager?.takeIf(String::isNotBlank) ?: return
        if (!state.value.permissionSupported ||
            (config.defaultPermissionMode ?: "default") == mode) return
        require(mode in persona.core.contracts.api.AssistantPermissionDefaults.MODES)
        val revision = configRevision
        fun verify(value: AssistantConfig) {
            check(value.manager == owner) { "Assistant identity changed" }
            check(value.permissionDefaults?.supports(owner) == true) { "Assistant permission support changed" }
            check(value.defaultPermissionMode == mode || (mode == "default" && value.defaultPermissionMode.isNullOrBlank())) {
                "The hub did not save the permission default"
            }
        }
        perform(SettingsText(R.string.assistant_settings_permission_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(defaultPermissionMode = mode))
            currentCoroutineContext().ensureActive()
            if (revision != configRevision) return@perform
            verify(updated)
            val persisted = api.config()
            currentCoroutineContext().ensureActive()
            if (revision != configRevision) return@perform
            verify(persisted)
            set { copy(config = persisted) }
        }
    }

    /**
     * Match phone: on, the hub takes this phone's zone and follows the devices again; off, the zone in effect becomes the
     * picked one, which no device changes (#1855). Either way the hub is told, so every device goes by it; when it can't
     * be, the switch goes back and says so.
     */
    suspend fun setFollowPhone(follow: Boolean) {
        if (state.value.busy || follow == state.value.followPhone) return
        timezone.followPhone = follow
        set { copy(followPhone = follow) }
        val failed = if (follow) R.string.assistant_settings_zone_sync_failed else R.string.assistant_settings_save_failed
        val saved = perform(SettingsText(failed)) {
            val update = if (follow) {
                AssistantConfigUpdate(timezone = timezone.phoneZone.takeIf { it.isNotBlank() }, timezonePicked = false)
            } else {
                AssistantConfigUpdate(timezone = state.value.config?.timezone, timezonePicked = true)
            }
            val updated = api.updateConfig(update)
            set { copy(config = updated) }
        }
        if (!saved) {
            timezone.followPhone = !follow
            set { copy(followPhone = !follow) }
        }
    }

    suspend fun chooseZone(zone: String) {
        if (state.value.followPhone || zone.isBlank() || zone == state.value.config?.timezone) return
        perform(SettingsText(R.string.assistant_settings_zone_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(timezone = zone, timezonePicked = true))
            set { copy(config = updated) }
            done(SettingsText(R.string.assistant_settings_zone_done, zone))
        }
    }

    /** "Notify only in main chat": moves at once; a failure puts it back and says so. */
    suspend fun setMainTasksQuiet(on: Boolean) {
        val config = state.value.config ?: return
        if (config.mainTasksQuiet == null || config.mainTasksQuiet == on) return
        set { copy(config = config.copy(mainTasksQuiet = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(mainTasksQuiet = on))
            set { copy(config = updated) }
        }
        if (!ok) set { copy(config = this.config?.copy(mainTasksQuiet = !on)) }
    }

    /** "Fold background rounds" (#4314): moves at once; a failure puts it back and says so. */
    suspend fun setMainBackgroundFolded(on: Boolean) {
        val config = state.value.config ?: return
        if (config.mainBackgroundFolded == null || config.mainBackgroundFolded == on) return
        set { copy(config = config.copy(mainBackgroundFolded = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(mainBackgroundFolded = on))
            set { copy(config = updated) }
        }
        if (!ok) set { copy(config = this.config?.copy(mainBackgroundFolded = !on)) }
    }

    /** "Follow-up messages while replying" (#3278, #23266): moves at once, confirms echo, and rolls back on failure or mismatch. */
    suspend fun setInterjectBackground(on: Boolean) {
        val config = state.value.config ?: return
        val was = config.interjectBackground ?: return
        if (state.value.busy || was == on) return
        val revision = configRevision
        set { copy(config = config.copy(interjectBackground = on)) }
        var confirmed = true
        val ok = try {
            perform(SettingsText(R.string.assistant_settings_save_failed), preferMessage = true) {
                val updated = api.updateConfig(AssistantConfigUpdate(interjectBackground = on))
                currentCoroutineContext().ensureActive()
                if (revision != configRevision) return@perform
                val ownerMatches = config.manager == null || updated.manager == config.manager
                if (!ownerMatches || updated.interjectBackground != on) {
                    confirmed = false
                    return@perform
                }
                set { copy(config = updated) }
            }
        } catch (cancelled: CancellationException) {
            if (revision == configRevision) set { copy(config = this.config?.copy(interjectBackground = was)) }
            throw cancelled
        }
        if ((!ok || !confirmed) && revision == configRevision) {
            set {
                copy(
                    config = this.config?.copy(interjectBackground = was),
                    notice = if (ok && !confirmed) SettingsNotice(SettingsText(R.string.assistant_settings_follow_up_behavior_unconfirmed), error = true) else notice,
                )
            }
        }
    }

    /** Show scheduled task chats in Recent: bind one snapshot updater for the write and every later outcome. */
    suspend fun setRecentTaskChats(on: Boolean) = recentTaskChatsLock.withLock {
        val config = state.value.config ?: return@withLock
        val was = config.recentTaskChats ?: return@withLock
        if (state.value.busy || was == on) return@withLock
        set { copy(config = config.copy(recentTaskChats = on)) }
        var applied = on
        var updateRecent: suspend (Boolean?) -> Unit = {}
        val ok = try {
            perform(SettingsText(R.string.assistant_settings_save_failed)) {
                updateRecent = recentTaskChatsChanged()
                updateRecent(on)
                val updated = api.updateConfig(AssistantConfigUpdate(recentTaskChats = on))
                applied = updated.recentTaskChats ?: on
                set { copy(config = updated.copy(recentTaskChats = applied)) }
            }
        } catch (cancelled: CancellationException) {
            set { copy(config = this.config?.copy(recentTaskChats = was)) }
            withContext(NonCancellable) { quietly { updateRecent(was) } }
            throw cancelled
        }
        if (!ok) {
            set { copy(config = this.config?.copy(recentTaskChats = was)) }
            quietly { updateRecent(was) }
        } else {
            // The hub accepted the write; a local snapshot sync failure is not a refusal and must not roll it back.
            quietly { updateRecent(applied) }
        }
    }

    /** Suggest the next message: moves at once, follows the hub's answer, and rolls back on failure. */
    suspend fun setNextSuggestions(on: Boolean) {
        val config = state.value.config ?: return
        val was = config.nextSuggestions ?: return
        if (state.value.busy || was == on) return
        set { copy(config = config.copy(nextSuggestions = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(nextSuggestions = on))
            set { copy(config = updated.copy(nextSuggestions = updated.nextSuggestions ?: on)) }
        }
        if (!ok) set { copy(config = this.config?.copy(nextSuggestions = was)) }
    }

    /**
     * "The main chat supervises its own tasks" (#4927): off, the background supervisor follows them up. Moves at once;
     * a failure puts it back and says so.
     */
    suspend fun setMainSupervisesOwnTasks(on: Boolean) {
        val config = state.value.config ?: return
        if (config.mainSupervisesOwnTasks == null || config.mainSupervisesOwnTasks == on) return
        set { copy(config = config.copy(mainSupervisesOwnTasks = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(mainSupervisesOwnTasks = on))
            set { copy(config = updated) }
        }
        if (!ok) set { copy(config = this.config?.copy(mainSupervisesOwnTasks = !on)) }
    }

    /** Task orchestration policy (#18766): confirmed by hub echo. */
    suspend fun setOrchestrationPolicy(policy: OrchestrationPolicy) {
        val config = state.value.config ?: return
        val current = config.effectiveOrchestrationPolicy ?: return
        if (state.value.busy || current == policy || policy !in OrchestrationPolicy.OPTIONS) return
        confirmConfigUpdate(
            AssistantConfigUpdate(orchestrationPolicy = policy),
            SettingsText(R.string.assistant_settings_orchestration_policy_unconfirmed),
        ) { it.effectiveOrchestrationPolicy == policy }
    }

    /**
     * Picks an orchestration policy from the settings UI. Switching into Model-led first previews the
     * recommended companion bundle; older hubs (404 -> null) or already-satisfied hubs switch directly.
     */
    suspend fun chooseOrchestrationPolicy(policy: OrchestrationPolicy) {
        val config = state.value.config ?: return
        val current = config.effectiveOrchestrationPolicy ?: return
        if (state.value.busy || state.value.modelLedBundle.loading || current == policy || policy !in OrchestrationPolicy.OPTIONS) return
        if (policy != OrchestrationPolicy.ModelLed) {
            setOrchestrationPolicy(policy)
            return
        }
        val revision = configRevision
        set { copy(busy = true, notice = null, modelLedBundle = ModelLedBundleUiState(loading = true)) }
        val preview = try {
            api.modelLedBundlePreview()
        } catch (cancelled: CancellationException) {
            set { copy(busy = false, modelLedBundle = ModelLedBundleUiState()) }
            throw cancelled
        } catch (err: Exception) {
            if (revision == configRevision) {
                val message = err.message?.takeIf { it.isNotBlank() }?.let { SettingsText.plain(it) }
                    ?: SettingsText(R.string.assistant_settings_save_failed)
                set { copy(busy = false, notice = SettingsNotice(message, error = true), modelLedBundle = ModelLedBundleUiState()) }
            }
            return
        }
        currentCoroutineContext().ensureActive()
        if (revision != configRevision) return
        val ownerMatches = config.manager == null || preview == null || preview.manager.isEmpty() || preview.manager == config.manager
        if (preview != null && ownerMatches && preview.hasPendingItems) {
            set { copy(busy = false, modelLedBundle = ModelLedBundleUiState(preview = preview)) }
            return
        }
        set { copy(busy = false, modelLedBundle = ModelLedBundleUiState()) }
        setOrchestrationPolicy(policy)
    }

    /** Opens the recommended companion bundle while already in Model-led mode. */
    suspend fun openModelLedBundle() {
        val config = state.value.config ?: return
        if (state.value.busy || state.value.modelLedBundle.loading || state.value.modelLedBundle.applying) return
        val revision = configRevision
        set { copy(notice = null, modelLedBundle = ModelLedBundleUiState(loading = true)) }
        val preview = try {
            api.modelLedBundlePreview()
        } catch (cancelled: CancellationException) {
            set { copy(modelLedBundle = ModelLedBundleUiState()) }
            throw cancelled
        } catch (err: Exception) {
            if (revision == configRevision) {
                val message = err.message?.takeIf { it.isNotBlank() }?.let { SettingsText.plain(it) }
                    ?: SettingsText(R.string.assistant_settings_save_failed)
                set { copy(notice = SettingsNotice(message, error = true), modelLedBundle = ModelLedBundleUiState()) }
            }
            return
        }
        currentCoroutineContext().ensureActive()
        if (revision != configRevision) return
        val ownerMatches = config.manager == null || preview == null || preview.manager.isEmpty() || preview.manager == config.manager
        if (preview == null || !ownerMatches || !preview.hasPendingItems) {
            set {
                copy(
                    notice = SettingsNotice(SettingsText(R.string.assistant_settings_model_led_bundle_all_met_notice), error = false),
                    modelLedBundle = ModelLedBundleUiState(),
                )
            }
            return
        }
        set { copy(modelLedBundle = ModelLedBundleUiState(preview = preview)) }
    }

    fun dismissModelLedBundle() {
        if (state.value.modelLedBundle.applying) return
        set { copy(modelLedBundle = ModelLedBundleUiState()) }
    }

    /** Applies the selected companion settings and bound project trust directories atomically. */
    suspend fun applyModelLedBundle(
        settingKeys: List<ModelLedBundleSettingKey>,
        directoryKeys: List<String>,
    ) {
        val config = state.value.config ?: return
        val bundle = state.value.modelLedBundle
        if (bundle.preview == null || bundle.applying) return
        val revision = configRevision
        set { copy(modelLedBundle = modelLedBundle.copy(applying = true, error = null)) }
        val result = try {
            api.applyModelLedBundle(ModelLedBundleApplyRequest(settingKeys = settingKeys, directoryKeys = directoryKeys))
        } catch (cancelled: CancellationException) {
            set { copy(modelLedBundle = modelLedBundle.copy(applying = false)) }
            throw cancelled
        } catch (err: Exception) {
            if (revision == configRevision) {
                set { copy(modelLedBundle = modelLedBundle.copy(applying = false, error = err.message ?: "")) }
            }
            return
        }
        currentCoroutineContext().ensureActive()
        if (revision != configRevision) return
        val ownerMatches = config.manager == null || result.manager.isEmpty() || result.manager == config.manager
        if (!ownerMatches || result.orchestrationPolicy != OrchestrationPolicy.ModelLed.wire) {
            set {
                copy(
                    modelLedBundle = modelLedBundle.copy(applying = false),
                    notice = SettingsNotice(SettingsText(R.string.assistant_settings_orchestration_policy_unconfirmed), error = true),
                )
            }
            return
        }
        val nextSupervisionMode = AutoSupervisionMode.fromWire(result.autoSupervisionMode).takeIf { result.autoSupervisionMode.isNotBlank() }
        set {
            copy(
                config = this.config?.copy(
                    orchestrationPolicy = OrchestrationPolicy.ModelLed,
                    agentCardSupervision = result.agentCardSupervision.ifBlank { this.config.agentCardSupervision },
                    taskLessons = result.taskLessons,
                    autoSupervisionMode = nextSupervisionMode ?: this.config.autoSupervisionMode,
                    autoSupervisionMessages = nextSupervisionMode?.let { it != AutoSupervisionMode.Off } ?: this.config.autoSupervisionMessages,
                    autopullIdleDirections = result.autopullIdleDirections,
                    supervisionBatchMinutes = result.supervisionBatchMinutes,
                ),
                modelLedBundle = ModelLedBundleUiState(),
                notice = SettingsNotice(SettingsText(R.string.assistant_settings_model_led_bundle_saved_notice), error = false),
            )
        }
    }

    /** Automatic supervision messages (#16475): confirmed by hub echo; older hubs write the boolean switch. */
    suspend fun setAutoSupervisionMode(mode: AutoSupervisionMode) {
        val config = state.value.config ?: return
        val current = config.effectiveSupervisionMode ?: return
        if (state.value.busy || current == mode || mode !in config.supervisionModeChoices) return
        val update = if (config.supportsSupervisionOutcomes) {
            AssistantConfigUpdate(autoSupervisionMode = mode)
        } else {
            AssistantConfigUpdate(autoSupervisionMessages = mode != AutoSupervisionMode.Off)
        }
        confirmConfigUpdate(update, SettingsText(R.string.assistant_settings_auto_supervision_mode_unconfirmed)) {
            it.effectiveSupervisionMode == mode
        }
    }

    /** Routine supervision digest (#24025): one switch and three 0–1440 minute windows, confirmed by hub echo. */
    suspend fun setSupervisionDigestEnabled(on: Boolean) {
        val config = state.value.config ?: return
        val current = config.supervisionDigestEnabled ?: return
        if (state.value.busy || current == on) return
        confirmConfigUpdate(
            AssistantConfigUpdate(supervisionDigestEnabled = on),
            SettingsText(R.string.assistant_settings_supervision_digest_unconfirmed),
        ) { it.supervisionDigestEnabled == on }
    }

    suspend fun setSupervisionDigestMinutes(field: SupervisionDigestMinutesField, minutes: Int) {
        val config = state.value.config ?: return
        if (state.value.busy || minutes !in 0..1440 || field.value(config) == minutes) return
        val update = when (field) {
            SupervisionDigestMinutesField.Batch -> AssistantConfigUpdate(supervisionBatchMinutes = minutes)
            SupervisionDigestMinutesField.TodoInterval -> AssistantConfigUpdate(supervisionTodoIntervalMinutes = minutes)
            SupervisionDigestMinutesField.DedupWindow -> AssistantConfigUpdate(supervisionDedupWindowMinutes = minutes)
        }
        confirmConfigUpdate(update, SettingsText(R.string.assistant_settings_supervision_digest_unconfirmed)) {
            field.value(it) == minutes
        }
    }

    /** Memory extension standing memory budget (#17862): confirmed by hub echo. */
    suspend fun setStandingMemoryBytes(bytes: StandingMemoryBytes) {
        val config = state.value.config ?: return
        val current = config.memoryExtensionStandingBytes ?: return
        if (state.value.busy || current == bytes || bytes !in StandingMemoryBytes.OPTIONS) return
        confirmConfigUpdate(
            AssistantConfigUpdate(memoryExtensionStandingBytes = bytes),
            SettingsText(R.string.assistant_settings_standing_memory_unconfirmed),
        ) { it.memoryExtensionStandingBytes == bytes }
    }

    /** Consolidate durable preferences from the idle main chat into memory (#18472): confirmed by hub echo. */
    suspend fun setMemoryDreaming(on: Boolean) {
        val config = state.value.config ?: return
        val current = config.memoryDreaming ?: return
        if (state.value.busy || current == on) return
        confirmConfigUpdate(
            AssistantConfigUpdate(memoryDreaming = on),
            SettingsText(R.string.assistant_settings_memory_dreaming_unconfirmed),
        ) { it.memoryDreaming == on }
    }

    private suspend fun confirmConfigUpdate(
        update: AssistantConfigUpdate,
        unconfirmed: SettingsText,
        matches: (AssistantConfig) -> Boolean,
    ) {
        val config = state.value.config ?: return
        val revision = configRevision
        if (state.value.busy) return
        var confirmed = true
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed), preferMessage = true) {
            val updated = api.updateConfig(update)
            currentCoroutineContext().ensureActive()
            if (revision != configRevision) return@perform
            val ownerMatches = config.manager == null || updated.manager == config.manager
            if (!ownerMatches || !matches(updated)) {
                confirmed = false
                return@perform
            }
            set { copy(config = updated) }
        }
        if (ok && !confirmed && revision == configRevision) {
            set { copy(notice = SettingsNotice(unconfirmed, error = true)) }
        }
    }

    /**
     * "Close an Agent's terminal when it ends" (#10355): off by default. Moves at once; a failure puts it back and says
     * so.
     */
    suspend fun setCloseEndedTerminals(on: Boolean) {
        val config = state.value.config ?: return
        if (config.closeEndedTerminals == null || config.closeEndedTerminals == on) return
        set { copy(config = config.copy(closeEndedTerminals = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(closeEndedTerminals = on))
            set { copy(config = updated) }
        }
        if (!ok) set { copy(config = this.config?.copy(closeEndedTerminals = !on)) }
    }

    /** "Let Persona make dashboards" (#15017): off by default and when the hub leaves it out; only the owner changes it. */
    suspend fun setDashboards(on: Boolean) {
        val config = state.value.config ?: return
        if ((config.dashboards ?: false) == on) return
        set { copy(config = config.copy(dashboards = on)) }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(dashboards = on))
            set { copy(config = updated) }
        }
        if (!ok) set { copy(config = this.config?.copy(dashboards = !on)) }
    }

    /** Exact owner replies: default off, reversible, and accepted only after both the write and a fresh read agree. */
    suspend fun setOwnerReplyApproval(on: Boolean) = setOwnerApprovalSwitch(reply = true, on = on)

    /** Persistent proposals: default off; existing durable grants remain the server's responsibility when turned off. */
    suspend fun setPersistentOwnerActionCards(on: Boolean) = setOwnerApprovalSwitch(reply = false, on = on)

    private suspend fun setOwnerApprovalSwitch(reply: Boolean, on: Boolean) {
        val config = state.value.config ?: return
        val was = if (reply) config.ownerReplyApproval else config.persistentOwnerActionCards
        if (state.value.busy || was == null || was == on) return
        set {
            copy(config = if (reply) config.copy(ownerReplyApproval = on) else config.copy(persistentOwnerActionCards = on))
        }
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val update = if (reply) AssistantConfigUpdate(ownerReplyApproval = on)
            else AssistantConfigUpdate(persistentOwnerActionCards = on)
            val updated = api.updateConfig(update)
            check(updated.manager == config.manager) { "Assistant identity changed" }
            check((if (reply) updated.ownerReplyApproval else updated.persistentOwnerActionCards) == on) {
                "The hub did not save the owner-approval setting"
            }
            val persisted = api.config()
            check(persisted.manager == config.manager) { "Assistant identity changed" }
            check((if (reply) persisted.ownerReplyApproval else persisted.persistentOwnerActionCards) == on) {
                "The owner-approval setting did not persist"
            }
            set { copy(config = persisted) }
        }
        if (!ok) set {
            copy(config = config?.let {
                if (reply) it.copy(ownerReplyApproval = was) else it.copy(persistentOwnerActionCards = was)
            })
        }
    }

    /** Saves the exact full-reply phrases; an empty list disables phrase approval without touching ordinary cards. */
    suspend fun setOwnerApprovalPhrases(phrases: List<String>) {
        val config = state.value.config ?: return
        if (state.value.busy || config.ownerReplyApprovalPhrases == null || config.ownerReplyApprovalPhrases == phrases) return
        perform(SettingsText(R.string.assistant_settings_save_failed)) {
            val updated = api.updateConfig(AssistantConfigUpdate(ownerReplyApprovalPhrases = phrases))
            check(updated.manager == config.manager && updated.ownerReplyApprovalPhrases == phrases) {
                "The hub did not save the exact approval phrases"
            }
            val persisted = api.config()
            check(persisted.manager == config.manager && persisted.ownerReplyApprovalPhrases == phrases) {
                "The exact approval phrases did not persist"
            }
            set { copy(config = persisted) }
        }
    }

    suspend fun saveNotes(text: String): Boolean = perform(SettingsText(R.string.assistant_settings_save_failed)) {
        val updated = api.updateConfig(AssistantConfigUpdate(notes = text))
        set { copy(config = updated) }
        done(SettingsText(R.string.assistant_settings_notes_saved))
    }

    suspend fun loadMemory() {
        set { copy(memory = memory.copy(loading = true, failed = false)) }
        try {
            val entries = memoryEntries(api.memory())
            set { copy(memory = MemoryState(entries)) }
        } catch (error: CancellationException) { throw error }
        catch (_: Exception) { set { copy(memory = memory.copy(loading = false, failed = true)) } }
    }

    /** A failed reload keeps the list it had, like iOS; the reason shows only while there is nothing to list. */
    suspend fun loadSkills() {
        set { copy(skills = skills.copy(loading = true)) }
        try {
            val list = api.skills()
            set { copy(skills = SkillsState(list)) }
        } catch (error: CancellationException) { throw error }
        catch (error: Exception) {
            val reason = (error as? AssistantRefused)?.message?.trim()?.ifEmpty { null }
            set { copy(skills = skills.copy(loading = false, failed = true, reason = reason)) }
        }
    }

    suspend fun saveMemory(name: String, edit: MemoryEdit): Boolean {
        val saved = perform(SettingsText(R.string.assistant_settings_save_failed), preferMessage = true) {
            val updated = api.editMemory(name, edit)
            set { copy(memory = memory.copy(entries = memory.entries?.map { if (it.file.name == name) parseMemory(updated) else it })) }
            done(SettingsText(R.string.assistant_settings_memory_saved))
        }
        if (saved) loadMemory()
        return saved
    }

    suspend fun deleteMemory(name: String): Boolean {
        val deleted = perform(SettingsText(R.string.assistant_settings_delete_failed)) {
            api.deleteMemory(name)
            set { copy(memory = memory.copy(entries = memory.entries?.filterNot { it.file.name == name })) }
            done(SettingsText(R.string.assistant_settings_memory_deleted))
        }
        if (deleted) loadMemory()
        return deleted
    }

    /** A failed reload keeps the list it had; [PlacesState.error] is shown only while there is nothing to list. */
    suspend fun loadPlaces() {
        set { copy(places = places.copy(loading = true, failed = false)) }
        try {
            val entries = api.places()
            set { copy(places = PlacesState(entries = entries)) }
        } catch (error: CancellationException) { throw error }
        catch (error: Exception) {
            val reason = error.message?.trim()?.ifEmpty { null }
            set {
                copy(places = places.copy(loading = false, failed = true, error = reason ?: places.error))
            }
        }
    }

    /** Adds or updates a place; null when the hub refused (busy, duplicate name, …). Trims name and address first. */
    suspend fun savePlace(place: SavedPlace): SavedPlace? {
        if (state.value.busy) return null
        val draft = place.copy(
            name = place.name.trim(),
            address = place.address.trim(),
        )
        var saved: SavedPlace? = null
        // Prefer the hub's reason (409 name taken, 400 too long / 50 places) over the generic save-failed text (#9293 R1).
        val ok = perform(SettingsText(R.string.assistant_settings_save_failed), preferMessage = true) {
            val result = api.savePlace(draft)
            saved = result
            set {
                val list = places.entries.orEmpty()
                val next = if (list.any { it.id == result.id }) list.map { if (it.id == result.id) result else it }
                else list + result
                copy(places = places.copy(entries = next, failed = false, error = null))
            }
            done(SettingsText(R.string.assistant_settings_places_saved, result.name))
        }
        return if (ok) saved else null
    }

    /** Optimistic: the row goes at once; a failure reports and reloads what the hub has. */
    suspend fun deletePlace(place: SavedPlace): Boolean {
        // Busy first: otherwise an optimistic remove rolls back with a reload and no message (#9293 R7).
        if (place.id.isBlank() || state.value.busy) return false
        val before = state.value.places.entries
        set { copy(places = places.copy(entries = places.entries?.filterNot { it.id == place.id })) }
        val deleted = perform(SettingsText(R.string.assistant_settings_delete_failed)) {
            api.deletePlace(place.id)
            done(SettingsText(R.string.assistant_settings_places_deleted, place.name))
        }
        if (!deleted) {
            set { copy(places = places.copy(entries = before)) }
            loadPlaces()
        }
        return deleted
    }

    private fun done(text: SettingsText) = set { copy(notice = SettingsNotice(text, error = false)) }

    private suspend fun perform(
        failure: SettingsText,
        preferMessage: Boolean = false,
        block: suspend () -> Unit,
    ): Boolean {
        if (state.value.busy) return false
        set { copy(busy = true, notice = null) }
        return try { block(); true }
        catch (error: CancellationException) { throw error }
        catch (error: Exception) {
            val text = if (preferMessage) {
                error.message?.trim()?.takeIf { it.isNotEmpty() }?.let(SettingsText::plain) ?: failure
            } else failure
            set { copy(notice = SettingsNotice(text, error = true)) }
            false
        }
        finally { set { copy(busy = false) } }
    }

    private suspend fun quietly(block: suspend () -> Unit) {
        try { block() } catch (error: CancellationException) { throw error } catch (_: Exception) { }
    }
}

internal const val MEMORY_INDEX = "MEMORY.md"

/** A memory card, with display-only parsing for older hubs. */
internal data class MemoryEntry(
    val file: MemoryFile,
    val title: String,
    val description: String?,
    val type: String?,
    val body: String,
) {
    fun typeLabel(resources: Resources): String = resources.getString(memoryCategoryLabel(type.orEmpty()))
    val updated: Instant? get() = parseTime(file.updatedAt)
}

internal val memoryCategories = listOf("", "user", "feedback", "project", "reference")

@StringRes
internal fun memoryCategoryLabel(category: String): Int = when (category) {
    "" -> R.string.assistant_settings_memory_uncategorized
    "user" -> R.string.assistant_settings_memory_type_user
    "feedback" -> R.string.assistant_settings_memory_type_feedback
    "project" -> R.string.assistant_settings_memory_type_project
    "reference" -> R.string.assistant_settings_memory_type_reference
    else -> R.string.assistant_settings_memory_other_category
}

/** The memories newest first. Older hubs include their table of contents in the response. */
internal fun memoryEntries(files: List<MemoryFile>): List<MemoryEntry> {
    val index = files.firstOrNull { it.name == MEMORY_INDEX }
    val titles = index?.let { memoryIndexLines(it.content) }.orEmpty()
    return files.filter { it.name != MEMORY_INDEX }.map { parseMemory(it, titles[it.name]) }
        .sortedWith(compareByDescending<MemoryEntry> { it.updated ?: Instant.EPOCH }.thenBy { it.file.name })
}

/** The index's lines `- [title](file.md) — description`, by file. */
internal fun memoryIndexLines(content: String): Map<String, Pair<String, String?>> = buildMap {
    for (line in content.lines()) {
        val open = line.indexOf('[').takeIf { it >= 0 } ?: continue
        val close = line.indexOf("](", open).takeIf { it > open } ?: continue
        val paren = line.indexOf(')', close + 2).takeIf { it > close } ?: continue
        val title = line.substring(open + 1, close).trim()
        val file = line.substring(close + 2, paren).trim()
        val hook = line.substring(paren + 1).trimStart(' ', '—', '–', '-', ':').trim()
        if (title.isNotEmpty() && file.isNotEmpty()) put(file, title to hook.ifEmpty { null })
    }
}

internal fun parseMemory(file: MemoryFile, indexed: Pair<String, String?>? = null): MemoryEntry {
    file.card?.let { return MemoryEntry(file, it.title, it.description, it.category, it.body) }
    val lines = file.content.removePrefix("\uFEFF").lines()
    val end = if (lines.firstOrNull()?.trimEnd() == "---") {
        lines.drop(1).indexOfFirst { it.trimEnd() in listOf("---", "...") } + 1
    } else 0
    val fields = mutableMapOf<String, String>()
    if (end > 0) for (line in lines.subList(1, end)) {
        val colon = line.indexOf(':').takeIf { it > 0 } ?: continue
        // `type` sits under `metadata:` (indented) in newer files and at the top level in older ones.
        val key = line.substring(0, colon).trim()
        var value = line.substring(colon + 1).trim()
        if (value.length >= 2 && (value.first() == '"' || value.first() == '\'') && value.last() == value.first())
            value = value.substring(1, value.length - 1)
        if (value.isNotEmpty() && key in setOf("name", "title", "description", "type")) fields.putIfAbsent(key, value)
    }
    val body = (if (end > 0) lines.drop(end + 1) else lines).joinToString("\n").trim()
    return MemoryEntry(
        file, title = indexed?.first ?: fields["title"] ?: fields["name"] ?: file.name.removeSuffix(".md").replace('-', ' ').replace('_', ' '),
        description = fields["description"] ?: indexed?.second, type = fields["type"], body = body,
    )
}

/** `~/.persona/assistant` rather than the full path, when it is under the machine's home. */
internal fun homeRelative(path: String, home: String?): String {
    val root = home?.trimEnd('/')?.takeIf { it.isNotEmpty() } ?: return path
    return when {
        path == root -> "~"
        path.startsWith("$root/") -> "~" + path.removePrefix(root)
        else -> path
    }
}

/** "UTC+8", "UTC+5:30", "UTC" for a zone right now; null for an id Java does not know. */
internal fun zoneOffset(zone: String, at: Instant = Instant.now()): String? = runCatching {
    val seconds = ZoneId.of(zone).rules.getOffset(at).totalSeconds
    if (seconds == 0) return@runCatching "UTC"
    val sign = if (seconds < 0) "-" else "+"
    val hours = Math.abs(seconds) / 3600
    val minutes = Math.abs(seconds) % 3600 / 60
    "UTC$sign$hours" + if (minutes != 0) String.format(Locale.ROOT, ":%02d", minutes) else ""
}.getOrNull()

/** The zone's name in [locale] ("China Standard Time" in English, its own name in Chinese), when the system has one. */
internal fun zoneName(zone: String, locale: Locale): String? = runCatching {
    TimeZone.getTimeZone(ZoneId.of(zone)).getDisplayName(locale).takeIf { it.isNotBlank() && !it.startsWith("GMT") }
}.getOrNull()

/** Region zones (Asia/Shanghai …) by offset, then name: what the picker lists. */
internal fun pickableZones(at: Instant = Instant.now()): List<String> = ZoneId.getAvailableZoneIds()
    .filter { '/' in it && !it.startsWith("Etc/") && !it.startsWith("SystemV/") && it.first().isUpperCase() }
    .sortedWith(compareBy<String> { runCatching { ZoneId.of(it).rules.getOffset(at).totalSeconds }.getOrDefault(0) }.thenBy { it })

internal fun zoneMatches(zone: String, query: String, locale: Locale): Boolean {
    val q = query.trim()
    return q.isEmpty() || zone.contains(q, ignoreCase = true) || zone.replace('_', ' ').contains(q, ignoreCase = true) ||
        zoneName(zone, locale)?.contains(q, ignoreCase = true) == true || zoneOffset(zone)?.contains(q, ignoreCase = true) == true
}
