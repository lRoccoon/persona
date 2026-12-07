package persona.spacepro.state

import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.Todo
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.UsageDay
import persona.core.contracts.parseTime
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.voice.VoiceOrbState as RecognitionState

/** Super Rule 3: Assistant and Agents are the only primary home destinations. */
enum class PrimaryDestination { Assistant, Agents }

enum class SettingsSection { Connection, Language, SpatialHooks, About }

enum class AgentQuickFilter { All, NeedsYou, Working }

enum class SubwindowTab { Terminal, Chat, Approvals }

/** Curated Hub web UI destinations for 1:1 full-parity embedded views. */
enum class HubWebDestination(val routePath: String) {
    Inbox("/inbox"),
    Todos("/todos"),
    Knowledge("/kb"),
    Machines("/machines"),
    Extensions("/settings?tab=extensions"),
    TokenUsage("/overview"),
    Settings("/settings"),
}

sealed interface SubwindowMode {
    data object None : SubwindowMode
    data class AgentInspector(val sessionKey: SessionKey, val tab: SubwindowTab = SubwindowTab.Terminal) : SubwindowMode
    data class NeedsYouReviewer(val interactionId: String? = null) : SubwindowMode
    data object PicoHooks : SubwindowMode
}

sealed interface WorkspaceMode {
    data object Unpaired : WorkspaceMode
    data object Demo : WorkspaceMode
    data class Live(
        val hubAddress: String,
        val hubId: String,
        val connectionState: ConnectionState,
    ) : WorkspaceMode
}

enum class OptimisticStatus { Processing, Held, Delivered, Failed }

data class OptimisticMessage(
    val clientMessageId: String,
    val text: String,
    val status: OptimisticStatus,
    val error: String? = null,
    val photoPaths: List<String> = emptyList(),
)

data class RemoteScreenTarget(
    val machineId: String,
    val machineName: String,
    val hubUrl: String? = null,
    val bearerToken: String? = null,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val demoMode: Boolean = false,
    val viewOnly: Boolean = true,
    val phase: ScreenPhase = ScreenPhase.Unknown,
    val os: ComputerOs? = null,
) {
    override fun toString(): String =
        "RemoteScreenTarget(machineId=$machineId, machineName=$machineName, hubUrl=$hubUrl, demoMode=$demoMode, " +
            "viewOnly=$viewOnly, phase=$phase, os=$os, bearerToken=<redacted>)"
}

/** Authenticated Hub web access for full-parity embedded views; token stays redacted in logs. */
data class HubWebAccess(
    val hubUrl: String,
    val bearerToken: String,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val loopbackPreferred: Boolean = false,
) {
    override fun toString(): String =
        "HubWebAccess(hubUrl=$hubUrl, systemTrusted=$systemTrusted, loopbackPreferred=$loopbackPreferred, token=<redacted>)"
}

/** Result of cold-start loopback probe against `http://127.0.0.1:18660/api/v1/health`. */
data class LocalHubProbeState(
    val probing: Boolean = false,
    val detected: Boolean = false,
    val endpoint: String = "http://127.0.0.1:18660",
    val hubId: String? = null,
    val hubName: String? = null,
    val version: String? = null,
    val tlsPort: Int? = null,
    val fingerprint: String? = null,
    val lastError: String? = null,
)

enum class VoiceCaptureStatus { Idle, PermissionRequired, Listening, Processing, Error }

/** Which speech-to-text backend is currently transcribing microphone audio (provider-agnostic). */
enum class VoiceEngineSource { None, HubDictation, DeviceRecognizer, MicOnly }

/** Hub dictation capability advertised by `GET /api/v1/assistant` (`docs/protocol/protocol.md` #18439). */
data class HubDictationSettings(
    val mode: String = "auto",
    val ready: Boolean = false,
) {
    val shouldUseHub: Boolean get() = mode == "hub" || (mode == "auto" && ready)
    val allowDeviceFallback: Boolean get() = mode != "hub"
}

/**
 * High-frequency (~30 Hz) microphone amplitude & waveform frame published on a dedicated `StateFlow`
 * so live audio meters never force root recomposition across all 5 spatial windows.
 */
data class VoiceMeterFrame(
    val rms: Float = 0f,
    val bands: List<Float> = EMPTY_BANDS,
    val speechDetected: Boolean = false,
    val aecAttached: Boolean = false,
) {
    companion object {
        val EMPTY_BANDS: List<Float> = List(16) { 0f }
        val Silent = VoiceMeterFrame()
    }
}

/** Canonical Persona appearance preference (`DESIGN_SYSTEM.md` §2.1: System / Light / Dark). */
enum class SpatialAppearance(val prefKey: String) {
    System("system"),
    Light("light"),
    Dark("dark");

    companion object {
        fun fromPrefKey(raw: String?): SpatialAppearance = when (raw?.trim()?.lowercase()) {
            "light", "frost", "solid" -> Light
            "dark", "midnight" -> Dark
            else -> System
        }
    }
}

/** Discrete voice capture & dictation state (high-frequency RMS updates live in [VoiceMeterFrame]). */
data class VoiceOrbState(
    val status: VoiceCaptureStatus = VoiceCaptureStatus.Idle,
    val isListening: Boolean = false,
    val rmsAmplitude: Float = 0f,
    val waveformBands: List<Float> = VoiceMeterFrame.EMPTY_BANDS,
    val aecAttached: Boolean = false,
    val isSpeechDetected: Boolean = false,
    val speechRecognizerAvailable: Boolean = true,
    val engineSource: VoiceEngineSource = VoiceEngineSource.None,
    val permissionRequired: Boolean = false,
    val partialTranscript: String = "",
    val finalTranscript: String = "",
    val errorMessage: String? = null,
) {
    val activeTranscript: String
        get() = listOf(finalTranscript.trim(), partialTranscript.trim())
            .filter(String::isNotEmpty)
            .joinToString(" ")
}

private fun VoiceOrbState.recognitionState(): RecognitionState = when {
    status == VoiceCaptureStatus.PermissionRequired -> RecognitionState.Unavailable(RecognitionState.Reason.Permission)
    !speechRecognizerAvailable && engineSource != VoiceEngineSource.HubDictation -> RecognitionState.Unavailable(RecognitionState.Reason.Recognizer)
    status == VoiceCaptureStatus.Error -> RecognitionState.Error(android.speech.SpeechRecognizer.ERROR_CLIENT)
    isListening -> RecognitionState.Listening(activeTranscript)
    status == VoiceCaptureStatus.Processing -> RecognitionState.Dispatching(activeTranscript)
    else -> RecognitionState.Idle
}

internal fun SpatialUiState.withVoiceCapture(capture: VoiceOrbState): SpatialUiState = copy(
    voiceState = capture,
    voiceOrb = capture.recognitionState(),
    voiceListening = capture.isListening,
)

data class InboxItemSummary(
    val id: String,
    val title: String,
    val preview: String,
    val source: String,
    val sender: String? = null,
    val updatedAt: String? = null,
    val unread: Boolean = false,
    val done: Boolean = false,
    val manager: String? = null,
    val now: String? = null,
    val doneBy: String? = null,
    val threadState: String? = null,
    val linkedStatusLine: String? = null,
    val linkedLeaderName: String? = null,
    val linkedProgressState: String? = null,
)

data class DirectionSummary(
    val id: String,
    val name: String,
    val secretary: Boolean = false,
    val running: Boolean = false,
    val needsYouCount: Int = 0,
    val workingCount: Int = 0,
    val totalTasks: Int = 0,
)

data class TokenUsageSummary(
    val todayTokens: Long = 0L,
    val last7DaysTokens: Long = 0L,
    val last30DaysTokens: Long = 0L,
    val todayRequests: Int = 0,
    val recentDays: List<UsageDay> = emptyList(),
    val activeWindowsCount: Int = 0,
)

data class HubParitySnapshot(
    val inboxItems: List<InboxItemSummary> = emptyList(),
    val todos: List<Todo> = emptyList(),
    val directions: List<DirectionSummary> = emptyList(),
    val tokenUsage: TokenUsageSummary = TokenUsageSummary(),
    val extensions: List<HubExtension> = emptyList(),
    val machineLoads: Map<String, MetricSample> = emptyMap(),
    val loading: Boolean = false,
) {
    val openInboxCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { inboxItems.count { !it.done } }
    val openTodosCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { todos.count { it.doneAt.isNullOrBlank() } }
    val enabledExtensionsCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        extensions.count { it.enabled == true || (it.enabled == null && it.status == "running") }
    }
}

data class AgentWorktreeGroup(
    val worktreeLabel: String,
    val cwd: String,
    val sessions: List<Session>,
)

data class AgentRepoGroup(
    val repoLabel: String,
    val worktrees: List<AgentWorktreeGroup>,
)

data class MachineAgentTree(
    val machineId: String,
    val machineName: String,
    val online: Boolean,
    val repos: List<AgentRepoGroup>,
    val totalSessions: Int,
    val needsYouCount: Int,
    val workingCount: Int,
)

data class TerminalSnapshot(
    val cols: Int = TerminalGeometry.DEFAULT_COLS,
    val rows: Int = TerminalGeometry.DEFAULT_ROWS,
    val lines: List<String> = emptyList(),
    val isLive: Boolean = false,
)

sealed interface PairingStatus {
    data object Idle : PairingStatus
    data class Connecting(val stageLabel: String) : PairingStatus
    data class Failed(val message: String) : PairingStatus
}

/** Transcript projection enforcing Super Rule 2 (collapsed tool steps). */
sealed interface TranscriptRow {
    val stableId: String

    data class MessageRow(
        override val stableId: String,
        val isUser: Boolean,
        val text: String,
        val timestamp: String? = null,
        val optimisticStatus: OptimisticStatus? = null,
        val imageCount: Int = 0,
    ) : TranscriptRow

    data class ToolGroupRow(
        override val stableId: String,
        val steps: List<ToolStepSummary>,
    ) : TranscriptRow
}

data class ToolStepSummary(
    val id: String,
    val name: String,
    val detail: String,
    val isError: Boolean = false,
)

/** Per-session `/items` tail-load recovery state (#22336). */
data class SessionItemsLoadState(
    val anchored: Boolean = false,
    val partial: Boolean = false,
    val errorKind: ItemsErrorKind? = null,
    val errorMessage: String? = null,
    val retrying: Boolean = false,
    val autoRetryPending: Boolean = false,
)

/** Per-session state for explicit independent session reviews in SpacePro. */
data class SpatialSessionReviewState(
    val status: SessionReviewStateResponse? = null,
    val loading: Boolean = false,
    val starting: Boolean = false,
    val error: String? = null,
    val pickerOpen: Boolean = false,
)

data class SpatialUiState(
    val workspaceMode: WorkspaceMode = WorkspaceMode.Unpaired,
    val primaryDestination: PrimaryDestination = PrimaryDestination.Assistant,
    val settingsOpen: Boolean = false,
    val settingsSection: SettingsSection = SettingsSection.Connection,
    val machines: List<Machine> = emptyList(),
    val sessions: List<Session> = emptyList(),
    val mainAssistantSessionId: String? = null,
    val selectedAssistantSessionKey: SessionKey? = null,
    val selectedAgentSessionKey: SessionKey? = null,
    val selectedMachineFilterId: String? = null,
    val agentFilter: AgentQuickFilter = AgentQuickFilter.All,
    val itemsBySession: Map<SessionKey, List<Item>> = emptyMap(),
    val itemsLoadBySession: Map<SessionKey, SessionItemsLoadState> = emptyMap(),
    val pendingInteractions: List<Interaction> = emptyList(),
    val resolvingInteractionIds: Set<String> = emptySet(),
    val reviewedPlanIds: Set<String> = emptySet(),
    val subwindowMode: SubwindowMode = SubwindowMode.None,
    val poppedAgentWindowKey: SessionKey? = null,
    val remoteScreenTargets: Map<String, RemoteScreenTarget> = emptyMap(),
    val remoteScreenCredentials: RemoteScreenCredentials? = null,
    val activeRemoteScreenMachineId: String? = null,
    val hubWebAccess: HubWebAccess? = null,
    val activeWebDestination: HubWebDestination? = null,
    val localHubProbe: LocalHubProbeState = LocalHubProbeState(),
    val autoPairingInProgress: Boolean = false,
    val startingQuickAgent: Boolean = false,
    val hubParity: HubParitySnapshot = HubParitySnapshot(),
    val drafts: Map<SessionKey, String> = emptyMap(),
    val optimisticMessages: Map<SessionKey, List<OptimisticMessage>> = emptyMap(),
    val pendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val sendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val photoNotice: PhotoFailure? = null,
    val expandedToolGroups: Set<String> = emptySet(),
    val terminalSnapshots: Map<SessionKey, TerminalSnapshot> = emptyMap(),
    val voiceState: VoiceOrbState = VoiceOrbState(),
    val voiceOrb: RecognitionState = voiceState.recognitionState(),
    val voiceListening: Boolean = voiceState.isListening || voiceOrb.isListening,
    /** Session currently dictating inline inside its composer (null when Voice Orb or idle). */
    val activeDictationSessionKey: SessionKey? = null,
    val dictationSettings: HubDictationSettings = HubDictationSettings(),
    val sidebarCollapsed: Boolean = false,
    val spatialAppearance: SpatialAppearance = SpatialAppearance.System,
    val selectedLanguageTag: String = "",
    val pairingLinkInput: String = "",
    val pairingTokenInput: String = "",
    val pairingStatus: PairingStatus = PairingStatus.Idle,
    val pendingPairLinkConfirmation: String? = null,
    val bannerNotice: String? = null,
    val approvalReceipt: SpatialApprovalReceipt? = null,
    val overviewWindowOpen: Boolean = false,
    val hubFeatures: Set<String> = emptySet(),
    val sessionReviews: Map<SessionKey, SpatialSessionReviewState> = emptyMap(),
) {
    /** Clears strictly the top-most visible notice (`bannerNotice`, then `photoNotice`, then `approvalReceipt`). */
    fun withShownNoticeDismissed(): SpatialUiState = when {
        bannerNotice != null -> copy(bannerNotice = null)
        photoNotice != null -> copy(photoNotice = null)
        else -> copy(approvalReceipt = null)
    }

    val remoteScreenTarget: RemoteScreenTarget?
        get() = RemoteScreenTargets.resolveUnbound(this)

    fun remoteScreenTargetFor(machineId: String): RemoteScreenTarget? = RemoteScreenTargets.resolve(this, machineId)

    /** Memoized per-snapshot index of assistant session keys (O(1) reuse across badge & filter reads). */
    private val assistantSessionKeySet: Set<SessionKey> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        sessions.asSequence().filter { it.assistant }.map { it.key }.toHashSet()
    }

    /** Authoritative pending interactions sorted oldest-first (memoized once per immutable snapshot). */
    val actionableInteractions: List<Interaction> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        pendingInteractions
            .filterNot { it.isDisplayMirror || it.isSupervisorHeld }
            .map { it to (parseTime(it.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE) }
            .sortedBy { it.second }
            .map { it.first }
    }

    /** Actionable count indexed per session key (O(1) lookup for sidebar rows). */
    val actionableCountBySession: Map<SessionKey, Int> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        actionableInteractions.groupingBy { it.sessionKey }.eachCount()
    }

    /** Actionable count indexed per machine id (O(1) lookup for machine sidebar rows). */
    val actionableCountByMachine: Map<String, Int> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        actionableInteractions.groupingBy { it.sessionKey.machineId }.eachCount()
    }

    val assistantNeedsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val keys = assistantSessionKeySet
        actionableInteractions.count { it.sessionKey in keys }
    }

    val agentNeedsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val keys = assistantSessionKeySet
        actionableInteractions.count { it.sessionKey !in keys }
    }

    val needsYouCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        pendingInteractions.count { !it.isDisplayMirror && !it.isSupervisorHeld }
    }

    val assistantSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        sessions
            .filter { it.assistant }
            .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedByDescending { it.second }
            .map { it.first }
    }

    val agentSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        sessions
            .filter { !it.assistant }
            .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedWith(compareBy<Pair<Session, Long>>({ it.first.foldedState.priority }, { -it.second }))
            .map { it.first }
    }

    val filteredAgentSessions: List<Session> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        agentSessions.filter { session ->
            val machineOk = selectedMachineFilterId == null || session.machineId == selectedMachineFilterId
            val stateOk = when (agentFilter) {
                AgentQuickFilter.All -> true
                AgentQuickFilter.NeedsYou -> session.foldedState == AgentState.NeedsYou
                AgentQuickFilter.Working -> session.foldedState == AgentState.Working
            }
            machineOk && stateOk
        }
    }

    val agentTree: List<MachineAgentTree> by lazy(LazyThreadSafetyMode.PUBLICATION) {
        buildAgentTree(machines, filteredAgentSessions)
    }

    val activeAssistantSession: Session? by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val list = assistantSessions
        selectedAssistantSessionKey?.let { key -> list.firstOrNull { it.key == key } }
            ?: mainAssistantSessionId?.let { id -> list.firstOrNull { it.sessionId == id } }
            ?: list.firstOrNull()
    }

    val activeConversationSession: Session? by lazy(LazyThreadSafetyMode.PUBLICATION) {
        val inspected = (subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey
            ?.let { key -> sessions.firstOrNull { it.key == key } }
        inspected
            ?: activeDictationSessionKey?.let { key -> sessions.firstOrNull { it.key == key } }
            ?: activeAssistantSession
    }
}

private fun pathBasename(path: String?): String {
    val trimmed = path?.trim()?.trimEnd('/', '\\').orEmpty()
    if (trimmed.isEmpty()) return ""
    val slash = maxOf(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
    return if (slash >= 0) trimmed.substring(slash + 1) else trimmed
}

internal fun buildAgentTree(
    machines: List<Machine>,
    sessions: List<Session>,
): List<MachineAgentTree> {
    if (sessions.isEmpty()) return emptyList()
    val machineLookup = machines.associateBy { it.id }
    val updatedMs = sessions.associate { it.key to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
    return sessions
        .groupBy { it.machineId }
        .entries
        .map { (machineId, machineSessions) ->
            val machine = machineLookup[machineId]
            val repoGroups = machineSessions
                .groupBy { session ->
                    val rootName = pathBasename(session.repoRoot)
                    val worktreeName = pathBasename(session.worktree)
                    val folder = session.folderName.takeIf(String::isNotBlank) ?: pathBasename(session.cwd)
                    rootName.ifEmpty { worktreeName.ifEmpty { folder.ifEmpty { "Workspace" } } }
                }
                .entries
                .map { (repoLabel, repoSessions) ->
                    val worktrees = repoSessions
                        .groupBy { session ->
                            val wt = session.worktree?.takeIf(String::isNotBlank) ?: session.cwd
                            val branch = session.branch?.takeIf(String::isNotBlank)
                            val wtBase = pathBasename(wt).ifEmpty { repoLabel }
                            val label = if (branch != null) "$wtBase ($branch)" else wtBase
                            label to wt
                        }
                        .entries
                        .map { (wtKey, wtSessions) ->
                            AgentWorktreeGroup(
                                worktreeLabel = wtKey.first,
                                cwd = wtKey.second,
                                sessions = wtSessions.sortedWith(
                                    compareBy<Session>({ it.foldedState.priority }, { -(updatedMs[it.key] ?: 0L) }),
                                ),
                            )
                        }
                        .sortedBy { it.sessions.minOfOrNull { s -> s.foldedState.priority } ?: Int.MAX_VALUE }
                    AgentRepoGroup(repoLabel = repoLabel, worktrees = worktrees)
                }
                .sortedWith(
                    compareBy<AgentRepoGroup>(
                        { repo -> repo.worktrees.minOfOrNull { wt -> wt.sessions.minOfOrNull { it.foldedState.priority } ?: Int.MAX_VALUE } ?: Int.MAX_VALUE },
                        { it.repoLabel.lowercase() },
                    ),
                )
            MachineAgentTree(
                machineId = machineId,
                machineName = machine?.displayName ?: machineId,
                online = machine?.online ?: machineSessions.any { it.isLive },
                repos = repoGroups,
                totalSessions = machineSessions.size,
                needsYouCount = machineSessions.count { it.foldedState == AgentState.NeedsYou },
                workingCount = machineSessions.count { it.foldedState == AgentState.Working },
            )
        }
        .sortedWith(
            compareByDescending<MachineAgentTree> { it.needsYouCount }
                .thenByDescending { it.workingCount }
                .thenByDescending { it.online }
                .thenBy { it.machineName.lowercase() },
        )
}

private fun userPhotoCount(sorted: List<Item>, index: Int, raw: String): Int {
    val paths = PhotoMessage.echoedPaths(raw)
    if (paths.isNotEmpty() || !PhotoMessage.hasImageBlock(raw)) return paths.size
    fun isUserImage(i: Int) = sorted.getOrNull(i)?.let { it.role == "user" && it.kind == "image" } == true
    var count = 0
    var before = index - 1
    while (isUserImage(before)) { count++; before-- }
    var after = index + 1
    while (isUserImage(after)) { count++; after++ }
    return count
}

private fun isSeqSorted(items: List<Item>): Boolean {
    for (i in 1 until items.size) {
        if (items[i].seq < items[i - 1].seq) return false
    }
    return true
}

/**
 * Projects raw wire items + optimistic local bubbles into UI rows while enforcing Super Rule 2:
 * tool calls, thinking, and folded runs collapse into a single summary row by default.
 */
fun projectTranscriptRows(
    items: List<Item>,
    optimistic: List<OptimisticMessage>,
): List<TranscriptRow> {
    if (items.isEmpty() && optimistic.isEmpty()) return emptyList()
    val rows = ArrayList<TranscriptRow>(items.size + optimistic.size)
    val pendingSteps = mutableListOf<ToolStepSummary>()

    fun flushTools() {
        if (pendingSteps.isEmpty()) return
        rows += TranscriptRow.ToolGroupRow(stableId = "tools-${pendingSteps.first().id}", steps = pendingSteps.toList())
        pendingSteps.clear()
    }

    val sorted = if (isSeqSorted(items)) items else items.sortedBy { it.seq }
    for (index in sorted.indices) {
        val item = sorted[index]
        when (item.kind) {
            "tool_use", "tool_result", "thinking", "fold" -> {
                val count = item.fold?.let { maxOf(1, it.tools + it.thoughts + it.items) } ?: 1
                val stepName = item.toolName?.takeIf(String::isNotBlank) ?: item.kind
                val stepDetail = item.text?.trim()?.take(180).orEmpty()
                if (item.kind == "fold" && count > 1) {
                    repeat(count) { idx ->
                        pendingSteps += ToolStepSummary(
                            id = "${item.id}-$idx",
                            name = stepName,
                            detail = if (idx == 0) stepDetail else "",
                            isError = item.isError == true,
                        )
                    }
                } else {
                    pendingSteps += ToolStepSummary(
                        id = item.id,
                        name = stepName,
                        detail = stepDetail,
                        isError = item.isError == true,
                    )
                }
            }
            "text", "notice", "recap" -> {
                val isUser = item.role == "user"
                val raw = item.text.orEmpty()
                val shown = if (isUser && item.kind == "text") PhotoMessage.shown(raw) else null
                val body = (shown?.text ?: raw).trim()
                val imageCount = if (isUser && item.kind == "text") userPhotoCount(sorted, index, raw) else 0
                if (body.isEmpty() && imageCount == 0) continue
                flushTools()
                rows += TranscriptRow.MessageRow(
                    stableId = item.id,
                    isUser = isUser,
                    text = body,
                    timestamp = item.ts,
                    imageCount = imageCount,
                )
            }
            else -> Unit
        }
    }
    flushTools()

    if (optimistic.isNotEmpty()) {
        val echoedIds = HashSet<String>(items.size)
        for (item in items) {
            echoedIds.add(item.clientMsgId ?: item.id)
        }
        for (msg in optimistic) {
            if (msg.clientMessageId in echoedIds) continue
            rows += TranscriptRow.MessageRow(
                stableId = "opt-${msg.clientMessageId}",
                isUser = true,
                text = msg.text,
                optimisticStatus = msg.status,
                imageCount = msg.photoPaths.size,
            )
        }
    }
    return rows
}

data class SpatialApprovalReceipt(
    val sessionKey: SessionKey,
    val interactionId: String,
    val kind: Kind,
    val edited: Boolean = false,
    val senderLabel: String? = null,
    val denyReason: String? = null,
) {
    enum class Kind { Allowed, AlwaysAllowed, Denied }
}

/** Keep a visible review on its current request, or advance after the hub removes it. */
internal fun SpatialUiState.withPendingInteractions(pending: List<Interaction>): SpatialUiState {
    val next = copy(pendingInteractions = pending)
    val reviewer = subwindowMode as? SubwindowMode.NeedsYouReviewer ?: return next
    val actionable = next.actionableInteractions
    val current = actionable.firstOrNull { it.id == reviewer.interactionId } ?: actionable.firstOrNull()
    return next.copy(
        subwindowMode = SubwindowMode.NeedsYouReviewer(current?.id),
        selectedAgentSessionKey = current?.sessionKey ?: selectedAgentSessionKey,
    )
}
