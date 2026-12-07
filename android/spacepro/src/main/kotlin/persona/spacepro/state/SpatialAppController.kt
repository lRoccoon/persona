package persona.spacepro.state

import android.content.Context
import android.view.View
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.CoreText
import persona.core.contracts.CoreTextFailure
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.SessionsEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.Todo
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ComposerOperationException
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.TunnelException
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.UsageDay
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.domain.ServerWordedRefusalCodes
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundSenderRules
import persona.core.domain.tasks.SessionReviewPresentation
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.HttpAgentOperations
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpChatComposerService
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMachineMetricsApi
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpReviewApi
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.PairedHub
import persona.core.hub.endpointKey
import persona.core.hub.HubTerminalTransport
import persona.core.hub.OkHttpHubConnection
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TerminalText
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoAttachmentReducer
import persona.spacepro.photo.PhotoCaptureActivity
import persona.spacepro.photo.PhotoEvent
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoSizingPolicy
import persona.spacepro.photo.PhotoStager
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.platform.LaunchActivity
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.tunnel.SpaceProTunnelStore
import persona.spacepro.tunnel.SshTunnelForm
import persona.spacepro.ui.SpatialDictationHold
import persona.spacepro.voice.HubDictationConfig
import persona.spacepro.voice.ImeVoiceTriggerOutcome
import persona.spacepro.voice.PicoImeVoiceBridge
import persona.spacepro.voice.SpaceProVoiceEngine
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import java.io.File
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Single state holder coordinating Persona's native PICO Space Pro multi-window cockpit.
 * Reuses Persona's real `:core:contracts`, `:core:domain`, `:core:hub`, `:core:demo`, and `:core:terminal`.
 */
class SpatialAppController(
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private val _state = MutableStateFlow(SpatialUiState())
    val state: StateFlow<SpatialUiState> = _state.asStateFlow()

    /** High-frequency (~30 Hz) microphone meter stream isolated from [state] to avoid full-tree recompositions. */
    private val _voiceMeter = MutableStateFlow(VoiceMeterFrame.Silent)
    val voiceMeter: StateFlow<VoiceMeterFrame> = _voiceMeter.asStateFlow()

    @Volatile
    private var appContext: Context? = null

    private var activeDemoHub: DemoHub? = null
    @Volatile private var activeLiveConnection: OkHttpHubConnection? = null
    private var activeChatTransport: ChatTransport? = null
    private var activeMessageTransport: MessageTransport? = null
    /** Uploads headset photos to the session's computer; live hubs only (Demo has no upload path). */
    @Volatile private var activeComposerService: ChatComposerService? = null
    /** The hub's hello `image_limits` table; [imageLimitsFor] picks the session agent's row, as the phone does. */
    @Volatile private var activeImageLimits: () -> ImageLimitsTable = { ImageLimitsTable.Standard }
    /** Photo-only stand-in words in the app's language, refreshed whenever a photo is attached. */
    @Volatile private var photoOnlyWords: String = PhotoMessage.ENGLISH_PHOTO_ONLY
    /** Turns a capture into the JPEG that goes up; replaced in tests, which cannot decode images. */
    internal var photoStager: suspend (File, ImageLimits) -> File = PhotoStager::stage
    @Volatile private var activeTerminalTransport: HubTerminalTransport? = null
    private var activeInboxTransport: HttpInboxAssistantTransport? = null
    private var activeTasksApi: HttpTasksApi? = null
    @Volatile private var activeReviewApi: ReviewApi? = null
    /** Injectable override for deterministic unit tests of SpacePro independent session reviews. */
    internal var reviewApiOverride: ReviewApi? = null
    private var activeExtensionManagement: HttpExtensionManagement? = null
    @Volatile private var activeHubScope: HubScope? = null
    private var activeHubId: String? = null
    private var activeHubUrl: String? = null
    private var activeCandidates: List<String> = emptyList()
    private var activeToken: String? = null
    private var activeFingerprint: String? = null
    private var activeSystemOrigins: Set<String> = emptySet()
    private var hubJob: Job? = null
    @Volatile private var hubCoroutineScope: CoroutineScope? = null
    private var pendingExternalPairing: ParsedPairingInput? = null
    private var localProbeJob: Job? = null
    private var paritySyncJob: Job? = null
    private var eventCollectorJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var routeStateJob: Job? = null
    private var featureStateJob: Job? = null
    private var tunnelStatusJob: Job? = null
    private val reviewLoadSeq = mutableMapOf<SessionKey, Long>()
    private val reviewLoadJobs = mutableMapOf<SessionKey, Job>()
    private val reviewStartingKeys = mutableSetOf<SessionKey>()
    private val resolvingInteractionCounts = mutableMapOf<String, Int>()
    private val terminalGridsLock = Any()
    private val hubStorageLock = Any()
    private val pairing = PairingJobs(hubStorageLock)
    /** The headset's SSH tunnel: its route and device key, and the tunnels pairing and the live connection go through. */
    private val sshTunnel = SpaceProSshTunnel().also { tunnel -> tunnel.onRouteChanged = { applySshRoute() } }
    /** Settings › Connection › SSH tunnel, with the tunnel's status. */
    val sshTunnelView: Flow<SshTunnelForm> get() = sshTunnel.view
    // Monotonic hub-lifecycle generation guarded by hubStorageLock (lock order: hubStorageLock -> terminalGridsLock).
    private var lifecycleGen: Long = 0L
    // Monotonic approval-receipt sequence guarded by hubStorageLock so out-of-order resolves never clobber newer receipts.
    private var nextResolveReceiptSeq: Long = 0L
    private var appliedResolveReceiptSeq: Long = 0L
    private val terminalGrids = mutableMapOf<SessionKey, ScrollbackGrid>()
    private val subscribedSessions = mutableSetOf<SessionKey>()
    private val activeTerminalSessions = mutableSetOf<SessionKey>()
    /** Reference count per session key so multiple detached windows for the same session don't drop subscriptions. */
    private val detachedAgentWindows = mutableMapOf<SessionKey, Int>()
    /** Pre-dictation draft snapshot for inline WeChat-style dictation cancel/join semantics. */
    private val dictationLock = Any()
    private var dictationBaseDraft: String = ""
    private var dictationHostViewRef: java.lang.ref.WeakReference<View> = java.lang.ref.WeakReference(null)
    private var dictationSendAfterStop: Boolean = false
    private var dictationHandedOffToIme: Boolean = false
    /** Grid each terminal panel measured itself at (guarded by [terminalGridsLock]); 88×26 until measured. */
    private val terminalViewports = mutableMapOf<SessionKey, TerminalSize>()
    /** Which visible panel of a session sets its terminal size (guarded by [terminalGridsLock]). */
    private val terminalViewportArbiter = TerminalViewportArbiter()
    /** The command typed so far on each Demo terminal's prompt line (guarded by [terminalGridsLock]). */
    private val demoTerminalLines = mutableMapOf<SessionKey, String>()

    /** One terminal key request, queued so keystrokes reach the hub in the order they were typed. */
    private class TerminalKeySend(
        val transport: HubTerminalTransport,
        val hubScope: HubScope?,
        val sessionKey: SessionKey,
        val keys: List<String>,
        val text: String,
    )
    private val terminalKeyQueue = Channel<TerminalKeySend>(Channel.UNLIMITED)

    init {
        scope.launch { drainTerminalKeys() }
    }

    private suspend fun drainTerminalKeys() {
        for (send in terminalKeyQueue) {
            val active = synchronized(hubStorageLock) {
                activeHubScope === send.hubScope && activeTerminalTransport === send.transport
            }
            if (!active) continue
            val failed = runCatching { send.transport.keys(send.sessionKey, send.keys, send.text) }.exceptionOrNull() ?: continue
            if (failed is CancellationException) {
                currentCoroutineContext().ensureActive()
                continue
            }
            synchronized(hubStorageLock) {
                if (activeHubScope === send.hubScope && activeTerminalTransport === send.transport) {
                    _state.update { it.copy(bannerNotice = formatUserFacingError(failed, it.selectedLanguageTag)) }
                }
            }
        }
    }

    private val retryOpIds = mutableMapOf<SessionKey, Pair<String, String>>()
    private val itemsAutoRetryJobs = mutableMapOf<SessionKey, Job>()
    private val itemsAutoRetryAttempts = mutableMapOf<SessionKey, Int>()
    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast deterministic tests. */
    internal var itemsAutoRetryDelaysMs: LongArray = ITEMS_AUTO_RETRY_DELAYS_MS

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private val voiceEngine: SpaceProVoiceEngine by lazy {
        SpaceProVoiceEngine(
            scope = scope,
            onStateChanged = ::handleVoiceStateChanged,
            onAutoSendTranscript = { transcript ->
                // Inline composer dictation completes exclusively through handleVoiceStateChanged(autoSend = false).
                if (_state.value.activeDictationSessionKey == null) {
                    dispatchVoicePrompt(transcript)
                }
            },
            onMeterChanged = { frame -> _voiceMeter.value = frame },
            hubDictationProvider = ::currentHubDictationConfig,
            allowDeviceFallbackProvider = { _state.value.dictationSettings.allowDeviceFallback },
        )
    }

    private fun handleVoiceStateChanged(nextVoice: VoiceOrbState) {
        val inlineKey = _state.value.activeDictationSessionKey
        if (inlineKey != null) {
            // If neither Hub dictation nor OS SpeechRecognizer is available, seamlessly hand off to active system IME on main thread.
            if (nextVoice.isListening && nextVoice.engineSource == VoiceEngineSource.MicOnly && nextVoice.activeTranscript.isEmpty()) {
                val shouldHandOff = synchronized(dictationLock) {
                    if (!dictationHandedOffToIme) {
                        dictationHandedOffToIme = true
                        true
                    } else false
                }
                if (shouldHandOff) {
                    val ctx = appContext
                    val view = synchronized(dictationLock) { dictationHostViewRef.get() }
                    if (ctx != null) {
                        val runHandOff: () -> Boolean = {
                            if (_state.value.activeDictationSessionKey != inlineKey) {
                                false
                            } else {
                                val outcome = PicoImeVoiceBridge.triggerVoiceInput(ctx, view)
                                if (outcome == ImeVoiceTriggerOutcome.PicoVoiceBroadcastSent || outcome == ImeVoiceTriggerOutcome.SoftInputShown) {
                                    _state.update { it.copy(activeDictationSessionKey = null) }
                                    voiceEngine.cancel()
                                    true
                                } else {
                                    false
                                }
                            }
                        }
                        if (android.os.Looper.myLooper() == android.os.Looper.getMainLooper()) {
                            if (runHandOff()) return
                        } else {
                            val _ = android.os.Handler(android.os.Looper.getMainLooper()).post { val _ = runHandOff() }
                        }
                    }
                }
            }
            val baseDraft = synchronized(dictationLock) { dictationBaseDraft }
            val heard = nextVoice.activeTranscript
            val liveDraft = if (heard.isNotEmpty()) SpatialDictationHold.joinDraft(baseDraft, heard) else baseDraft
            val waitingPermission = nextVoice.status == VoiceCaptureStatus.PermissionRequired
            val endedNaturally = !nextVoice.isListening &&
                nextVoice.status != VoiceCaptureStatus.Processing &&
                !waitingPermission
            val sendAfter = if (endedNaturally) {
                synchronized(dictationLock) {
                    val send = dictationSendAfterStop
                    dictationSendAfterStop = false
                    dictationHandedOffToIme = false
                    send
                }
            } else {
                false
            }
            _state.update { current ->
                current.withVoiceCapture(nextVoice).copy(
                    drafts = current.drafts + (inlineKey to liveDraft),
                    activeDictationSessionKey = if (endedNaturally) null else inlineKey,
                )
            }
            if (endedNaturally) {
                val photos = _state.value.pendingPhotos[inlineKey].orEmpty()
                if (sendAfter && PhotoMessage.canSend(liveDraft, photos) == SendGate.Ready) {
                    sendMessage(inlineKey, liveDraft)
                }
                voiceEngine.clearTranscript()
            }
            return
        }
        _state.update { current -> current.withVoiceCapture(nextVoice) }
    }

    private fun finishInlineDictationSession(sessionKey: SessionKey, transcript: String, sendNow: Boolean) {
        val baseDraft = synchronized(dictationLock) {
            dictationSendAfterStop = false
            dictationHandedOffToIme = false
            dictationBaseDraft
        }
        val finalDraft = SpatialDictationHold.joinDraft(baseDraft, transcript)
        _state.update { current ->
            current.copy(
                activeDictationSessionKey = null,
                drafts = current.drafts + (sessionKey to finalDraft),
            )
        }
        val photos = _state.value.pendingPhotos[sessionKey].orEmpty()
        if (sendNow && PhotoMessage.canSend(finalDraft, photos) == SendGate.Ready) {
            sendMessage(sessionKey, finalDraft)
        }
    }

    private fun currentHubDictationConfig(): HubDictationConfig? = synchronized(hubStorageLock) {
        if (!_state.value.dictationSettings.shouldUseHub) return@synchronized null
        val connection = activeLiveConnection ?: return@synchronized null
        val token = activeToken?.takeIf(String::isNotBlank) ?: return@synchronized null
        val url = (connection.route.value?.endpoint?.url ?: activeHubUrl)?.takeIf(String::isNotBlank)
            ?: return@synchronized null
        HubDictationConfig(
            hubBaseUrl = url,
            bearerToken = token,
            httpClient = connection.http.client,
        )
    }

    fun bootstrap(context: Context) {
        val app = context.applicationContext
        appContext = app
        val savedLang = SpatialLocale.loadSavedSelection(app)
        val savedAppearance = SpatialAppearance.fromPrefKey(SpatialLocale.loadAppearanceKey(app))
        val savedCollapsed = SpatialLocale.loadSidebarCollapsed(app)
        _state.update {
            it.copy(
                selectedLanguageTag = savedLang,
                spatialAppearance = savedAppearance,
                sidebarCollapsed = savedCollapsed,
            )
        }
        val captures = File(app.cacheDir, PhotoCaptureActivity.CAPTURE_DIRECTORY)
        scope.launch(Dispatchers.IO) { sweepPhotoCaptures(captures) }
        sshTunnel.attach(SpaceProTunnelStore(app))
        val restored = restoreSavedHubIfPresent(app)
        if (!restored) {
            probeLocalMacHub()
        }
    }

    fun selectPrimaryDestination(destination: PrimaryDestination) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update {
            it.copy(
                primaryDestination = destination,
                settingsOpen = false,
                activeWebDestination = null,
            )
        }
    }

    fun openHubWebDestination(destination: HubWebDestination?) {
        _state.update {
            it.copy(
                activeWebDestination = destination,
                settingsOpen = false,
            )
        }
    }

    fun openSettings(section: SettingsSection = SettingsSection.Connection) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(settingsOpen = true, settingsSection = section, activeWebDestination = null) }
    }

    fun closeSettings() {
        _state.update { it.copy(settingsOpen = false) }
    }

    /**
     * Dismisses the topmost spatial modal/detail layer (Subwindow -> Settings -> Secondary WebView) for
     * 6DoF controller Back / Y / B interception without terminating the main cockpit window.
     */
    fun handleBackNavigation(): Boolean {
        val current = _state.value
        if (current.subwindowMode != SubwindowMode.None) {
            closeSubwindow()
            return true
        }
        if (current.settingsOpen) {
            closeSettings()
            return true
        }
        if (current.activeWebDestination != null) {
            openHubWebDestination(null)
            return true
        }
        return false
    }

    fun selectSettingsSection(section: SettingsSection) {
        _state.update { it.copy(settingsSection = section) }
    }

    fun reconnectHub() {
        synchronized(hubStorageLock) { activeLiveConnection }?.reconnect()
    }

    fun openManualPairingSettings() {
        _state.update { it.copy(settingsOpen = true, settingsSection = SettingsSection.Connection, activeWebDestination = null) }
    }

    fun updatePairingLinkInput(value: String) {
        _state.update { it.copy(pairingLinkInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun updatePairingTokenInput(value: String) {
        _state.update { it.copy(pairingTokenInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun setLanguageSelection(context: Context, tag: String) {
        SpatialLocale.saveSelection(context, tag)
        _state.update { it.copy(selectedLanguageTag = tag) }
        if (_state.value.workspaceMode == WorkspaceMode.Demo) {
            enterDemo(SpatialLocale.wrapContext(context, tag))
        }
    }

    /** Dismisses the strip on screen: the banner when there is one (a camera notice behind it stays), else the camera notice or approval receipt. */
    fun dismissBannerNotice() {
        synchronized(hubStorageLock) {
            var clearedReceipt = false
            _state.update { current ->
                val next = current.withShownNoticeDismissed()
                if (current.approvalReceipt != null && next.approvalReceipt == null) {
                    clearedReceipt = true
                }
                next
            }
            if (clearedReceipt) appliedResolveReceiptSeq = ++nextResolveReceiptSeq
        }
    }

    /** Dismisses only the approval receipt strip (used by detached windows that do not show the cockpit photo strip). */
    fun dismissApprovalReceipt() {
        synchronized(hubStorageLock) {
            appliedResolveReceiptSeq = ++nextResolveReceiptSeq
            _state.update { it.copy(approvalReceipt = null) }
        }
    }

    /**
     * Probes `http://127.0.0.1:18660/api/v1/health` on cold start (or manual retry) when unpaired so Space Pro
     * surfaces a calm 1-tap "Local Mac Hub Detected" state instead of an empty form.
     */
    fun probeLocalMacHub(endpoint: String = DEFAULT_LOCAL_HUB_URL) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        val expectedGen = synchronized(hubStorageLock) {
            if (_state.value.workspaceMode is WorkspaceMode.Live) return
            localProbeJob?.cancel()
            lifecycleGen
        }
        _state.update { current ->
            current.copy(
                localHubProbe = current.localHubProbe.copy(
                    probing = true,
                    endpoint = normalized,
                    lastError = null,
                ),
            )
        }
        val launched = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                localProbeHttp.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IllegalStateException("http_${resp.code}")
                    }
                    val bodyText = resp.body?.string().orEmpty()
                    parseLocalHealthPayload(normalized, bodyText)
                }
            }
            synchronized(hubStorageLock) {
                if (!isActive || lifecycleGen != expectedGen) return@launch
                if (_state.value.workspaceMode is WorkspaceMode.Live) return@launch
                val nextProbe = result.getOrElse { err ->
                    LocalHubProbeState(
                        probing = false,
                        detected = false,
                        endpoint = normalized,
                        lastError = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    )
                }
                _state.update { it.copy(localHubProbe = nextProbe) }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == expectedGen) {
                localProbeJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    /**
     * 1-tap action from the "Local Mac Hub Detected" card:
     * - If a durable token is already stored, restores and connects immediately.
     * - If the user already entered a pairing link or token, connects immediately against the local Mac Hub.
     * - Otherwise opens Connection settings pre-filled with `http://127.0.0.1:18660` and refreshes the health probe.
     */
    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (restoreSavedHubIfPresent(app)) {
            _state.update { it.copy(settingsOpen = false, activeWebDestination = null) }
            return
        }
        val current = _state.value
        val link = current.pairingLinkInput.trim()
        val token = current.pairingTokenInput.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { DEFAULT_LOCAL_HUB_URL }
        if (link.isNotEmpty() && PairingInputParser.parse(link, token) != null) {
            pairFromInputs(app, link, token)
            return
        }
        if (token.isNotEmpty()) {
            pairFromInputs(app, probeEndpoint, token)
            return
        }
        _state.update {
            it.copy(
                pairingLinkInput = it.pairingLinkInput.ifBlank { probeEndpoint },
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                activeWebDestination = null,
            )
        }
        probeLocalMacHub(probeEndpoint)
    }

    /** Called only after LaunchActivity has consumed the one-use file in this app's private cache. */
    internal fun pairFromPrivateHandoff(context: Context, link: String) {
        val parsed = PairingInputParser.parse(link)
        if (parsed == null || !PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = true)) {
            _state.update { it.copy(autoPairingInProgress = false, pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        appContext = app
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    /**
     * Starts OPAQUE browser-assisted RFC 7636 PKCE password login for a remote HTTPS Persona Hub.
     * Callback `persona://password-login?state=...&code=...` completes inside [LaunchActivity].
     */
    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        startPairing(app, isAutoPair = false, passwordLogin = true) {
            SpaceProPasswordLogin.login(app, hubAddress)
        }
    }

    fun selectAssistantSession(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            val previous = _state.value.selectedAssistantSessionKey
            _state.update {
                it.copy(
                    selectedAssistantSessionKey = sessionKey,
                    settingsOpen = false,
                    activeWebDestination = null,
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = if (previous != null && previous != sessionKey) listOf(previous) else emptyList(),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
    }

    fun selectMachineFilter(machineId: String?) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(selectedMachineFilterId = machineId) }
    }

    fun selectAgentFilter(filter: AgentQuickFilter) {
        _state.update { it.copy(agentFilter = filter) }
    }

    fun updateDraft(sessionKey: SessionKey, draft: String) {
        _state.update { current ->
            current.copy(drafts = current.drafts + (sessionKey to draft))
        }
    }

    fun toggleToolGroupExpanded(groupId: String) {
        _state.update { current ->
            val updated = if (groupId in current.expandedToolGroups) {
                current.expandedToolGroups - groupId
            } else {
                current.expandedToolGroups + groupId
            }
            current.copy(expandedToolGroups = updated)
        }
    }

    fun markPlanReviewed(interactionId: String) {
        _state.update { it.copy(reviewedPlanIds = it.reviewedPlanIds + interactionId) }
    }

    private fun subwindowSessionKey(state: SpatialUiState): SessionKey? = when (val mode = state.subwindowMode) {
        is SubwindowMode.AgentInspector -> mode.sessionKey
        is SubwindowMode.NeedsYouReviewer -> mode.interactionId?.let { id ->
            state.pendingInteractions.firstOrNull { it.id == id }?.sessionKey
        }
        SubwindowMode.None, SubwindowMode.PicoHooks -> null
    }

    fun openAgentInSubwindow(sessionKey: SessionKey, tab: SubwindowTab = SubwindowTab.Chat) {
        val delta = synchronized(hubStorageLock) {
            val previous = subwindowSessionKey(_state.value)
            _state.update {
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    activeWebDestination = null,
                    settingsOpen = false,
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(sessionKey, tab),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        if (tab == SubwindowTab.Terminal) ensureTerminalPreview(sessionKey)
    }

    fun switchSubwindowTab(tab: SubwindowTab) {
        val sessionKey: SessionKey
        val delta = synchronized(hubStorageLock) {
            val mode = _state.value.subwindowMode as? SubwindowMode.AgentInspector ?: return
            if (mode.tab == tab) return
            sessionKey = mode.sessionKey
            _state.update { it.copy(subwindowMode = mode.copy(tab = tab)) }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
        if (tab == SubwindowTab.Terminal) ensureTerminalPreview(sessionKey)
    }

    fun closeSubwindow() {
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            _state.update { it.copy(subwindowMode = SubwindowMode.None) }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        dispatchWireDelta(delta)
    }

    /** Matches visionOS Needs You behavior: jumps to oldest pending interaction, or cycles to the next one. */
    fun reviewNextNeedsYou() {
        var nextKeyToLoad: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            val pending = _state.value.actionableInteractions
            if (pending.isEmpty()) {
                _state.update { it.copy(subwindowMode = SubwindowMode.NeedsYouReviewer(null)) }
                buildCleanupDeltaLocked(listOfNotNull(closingKey))
            } else {
                val currentId = (_state.value.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId
                val currentIdx = pending.indexOfFirst { it.id == currentId }
                val next = if (currentIdx >= 0 && pending.size > 1) {
                    pending[(currentIdx + 1) % pending.size]
                } else {
                    pending.first()
                }
                _state.update {
                    it.copy(
                        selectedAgentSessionKey = next.sessionKey,
                        subwindowMode = SubwindowMode.NeedsYouReviewer(next.id),
                    )
                }
                nextKeyToLoad = next.sessionKey
                // buildCleanupDeltaLocked drops unused terminal streams even when closingKey == next.sessionKey.
                buildCleanupDeltaLocked(
                    candidateKeys = listOfNotNull(closingKey),
                    subscribeKey = next.sessionKey,
                )
            }
        }
        dispatchWireDelta(delta)
        nextKeyToLoad?.let(::loadSessionItems)
    }

    fun popOutAgentWindow(context: Context, sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            _state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    poppedAgentWindowKey = sessionKey,
                )
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
        PicoOsHooks.openDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun attachDetachedAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                detachedAgentWindows[sessionKey] = (detachedAgentWindows[sessionKey] ?: 0) + 1
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
    }

    fun detachAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                val remaining = (detachedAgentWindows[sessionKey] ?: 0) - 1
                if (remaining > 0) detachedAgentWindows[sessionKey] = remaining
                else detachedAgentWindows.remove(sessionKey)
            }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
    }

    fun openRemoteScreenWindow(context: Context, machine: Machine) {
        synchronized(hubStorageLock) {
            val currentState = _state.value
            val isDemo = currentState.workspaceMode == WorkspaceMode.Demo
            val existing = currentState.remoteScreenTargets[machine.id]
            val webAccess = resolveHubWebAccessLocked()
            val liveUrl = webAccess?.hubUrl ?: activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl
            val isSystemTrusted = webAccess?.systemTrusted
                ?: RemoteScreenTargets.systemTrusted(activeFingerprint, liveUrl, activeSystemOrigins)
            val target = RemoteScreenTarget(
                machineId = machine.id,
                machineName = machine.displayName,
                hubUrl = liveUrl,
                bearerToken = activeToken,
                hubFingerprint = webAccess?.hubFingerprint ?: activeFingerprint,
                systemTrusted = isSystemTrusted,
                demoMode = isDemo,
                viewOnly = existing?.viewOnly ?: true,
                phase = existing?.phase ?: ScreenPhase.Unknown,
                os = RemoteScreenTargets.osOf(machine),
            )
            _state.update { current ->
                current.copy(
                    remoteScreenTargets = current.remoteScreenTargets + (machine.id to target),
                    activeRemoteScreenMachineId = machine.id,
                )
            }
        }
        PicoOsHooks.openDetachedRemoteScreenWindow(context, machine.id)
    }

    fun toggleRemoteScreenViewOnly(machineId: String? = null) {
        _state.update { current ->
            val target = if (machineId == null) current.remoteScreenTarget else current.remoteScreenTargetFor(machineId)
            if (target == null) return@update current
            val updated = target.copy(viewOnly = !target.viewOnly)
            current.copy(remoteScreenTargets = current.remoteScreenTargets + (target.machineId to updated))
        }
    }

    /** The Remote Screen page's phase for [machineId]; never creates a target for a machine this client doesn't know. */
    fun setRemoteScreenPhase(machineId: String, phase: ScreenPhase) {
        _state.update { current -> RemoteScreenTargets.withPhase(current, machineId, phase) }
    }

    // ---- Spatial Layout & Appearance Controls ----

    fun toggleSidebarCollapsed(context: Context? = null) {
        val nextCollapsed = !_state.value.sidebarCollapsed
        _state.update { it.copy(sidebarCollapsed = nextCollapsed) }
        (context ?: appContext)?.let { SpatialLocale.saveSidebarCollapsed(it.applicationContext, nextCollapsed) }
    }

    fun setSpatialAppearance(context: Context, appearance: SpatialAppearance) {
        SpatialLocale.saveAppearanceKey(context.applicationContext, appearance.prefKey)
        _state.update { it.copy(spatialAppearance = appearance) }
    }

    // ---- Lightweight WeChat / Persona-Aligned Inline Dictation & 3D Voice Orb Controls ----

    /** Starts inline dictation inside [sessionKey]'s composer (tap or hold-to-talk), restoring draft on cancel. */
    fun startInlineDictation(context: Context, sessionKey: SessionKey, hostView: View? = null) {
        val app = context.applicationContext
        appContext = app
        val existingDraft = _state.value.drafts[sessionKey].orEmpty()
        synchronized(dictationLock) {
            dictationBaseDraft = existingDraft
            dictationHostViewRef = java.lang.ref.WeakReference(hostView)
            dictationSendAfterStop = false
            dictationHandedOffToIme = false
        }
        voiceEngine.clearTranscript()
        _state.update { it.copy(activeDictationSessionKey = sessionKey) }
        voiceEngine.start(app, _state.value.selectedLanguageTag)
    }

    /** Stops inline dictation: keeps joined words in draft when [sendNow] is false, or sends immediately when true. */
    fun stopInlineDictation(sendNow: Boolean = false) {
        val inlineKey = _state.value.activeDictationSessionKey ?: return
        synchronized(dictationLock) { dictationSendAfterStop = sendNow }
        if (!_state.value.voiceState.isListening && _state.value.voiceState.status != VoiceCaptureStatus.Processing) {
            finishInlineDictationSession(inlineKey, _state.value.voiceState.activeTranscript, sendNow)
            voiceEngine.clearTranscript()
            return
        }
        // Always pass autoSend = false so finalizeToIdle preserves finalTranscript for handleVoiceStateChanged
        // to send once to inlineKey without triggering the 3D Voice Orb's assistant-only onAutoSendTranscript.
        voiceEngine.stop(autoSend = false)
    }

    /** Cancels inline dictation and restores the exact pre-dictation draft untouched. */
    fun cancelInlineDictation() {
        val inlineKey = _state.value.activeDictationSessionKey
        val restoreDraft = synchronized(dictationLock) {
            dictationSendAfterStop = false
            dictationHandedOffToIme = false
            dictationBaseDraft
        }
        // Clear activeDictationSessionKey and restore draft BEFORE cancelling engine so no intermediate
        // handleVoiceStateChanged event can momentarily overwrite the restored draft.
        if (inlineKey != null) {
            _state.update { current ->
                current.copy(
                    activeDictationSessionKey = null,
                    drafts = current.drafts + (inlineKey to restoreDraft),
                )
            }
        }
        voiceEngine.cancel()
        voiceEngine.clearTranscript()
    }

    fun startVoiceListening(context: Context) {
        val app = context.applicationContext
        appContext = app
        _state.update { it.copy(activeDictationSessionKey = null) }
        voiceEngine.start(app, _state.value.selectedLanguageTag)
    }

    fun stopVoiceListening(autoSend: Boolean = false) {
        voiceEngine.stop(autoSend = autoSend)
    }

    fun toggleVoiceListening(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (_state.value.voiceState.isListening || _state.value.voiceState.status == VoiceCaptureStatus.Processing) {
            voiceEngine.stop(autoSend = false)
        } else {
            _state.update { it.copy(activeDictationSessionKey = null) }
            voiceEngine.start(app, _state.value.selectedLanguageTag)
        }
    }

    /** Zero-arg compatibility overload delegating to the real AudioRecord engine when bootstrapped. */
    fun toggleVoiceListening() {
        val ctx = appContext
        if (ctx != null) {
            toggleVoiceListening(ctx)
        } else {
            _state.update { current ->
                current.withVoiceCapture(
                    current.voiceState.copy(
                        status = VoiceCaptureStatus.PermissionRequired,
                        isListening = false,
                        permissionRequired = true,
                        errorMessage = "record_audio_permission_required",
                    ),
                )
            }
        }
    }

    fun cancelVoiceListening() {
        synchronized(dictationLock) {
            dictationSendAfterStop = false
            dictationHandedOffToIme = false
        }
        voiceEngine.cancel()
        _state.update { it.copy(activeDictationSessionKey = null) }
    }

    fun clearVoiceTranscript() {
        voiceEngine.clearTranscript()
    }

    fun requestRecordAudioPermission(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (voiceEngine.hasRecordAudioPermission(app)) {
            voiceEngine.onPermissionResult(app, true, _state.value.selectedLanguageTag)
            return
        }
        _state.update { current ->
            current.withVoiceCapture(current.voiceState.copy(status = VoiceCaptureStatus.PermissionRequired, permissionRequired = true))
        }
        if (!LaunchActivity.requestRecordAudioPermission(app)) {
            persona.spacepro.voice.VoicePermissionActivity.launch(app)
        }
    }

    fun onRecordAudioPermissionResult(context: Context, granted: Boolean) {
        val app = context.applicationContext
        appContext = app
        if (!granted) {
            val inlineKey = _state.value.activeDictationSessionKey
            if (inlineKey != null) {
                val restoreDraft = synchronized(dictationLock) {
                    dictationSendAfterStop = false
                    dictationHandedOffToIme = false
                    dictationBaseDraft
                }
                _state.update { it.copy(activeDictationSessionKey = null, drafts = it.drafts + (inlineKey to restoreDraft)) }
            }
        }
        if (_state.value.voiceState.status == VoiceCaptureStatus.PermissionRequired) {
            voiceEngine.onPermissionResult(app, granted, _state.value.selectedLanguageTag)
        }
    }

    fun onVoicePermissionResult(context: Context, granted: Boolean) {
        onRecordAudioPermissionResult(context, granted)
    }

    fun sendVoiceTranscript() {
        val transcript = _state.value.voiceState.activeTranscript.trim()
        voiceEngine.cancel()
        if (transcript.isEmpty()) return
        voiceEngine.clearTranscript()
        dispatchVoicePrompt(transcript)
    }

    fun interruptVoiceOrAssistant() {
        voiceEngine.cancel()
        val assistantKey = _state.value.activeAssistantSession?.key ?: return
        interruptSession(assistantKey)
    }

    fun dispatchQuickVoicePrompt(context: Context, prompt: String) {
        cancelVoiceListening()
        dispatchVoicePrompt(prompt)
    }

    /**
     * Sends [prompt] to the Assistant; false when there is no Assistant conversation to send it to yet. The spoken
     * words go on their own: a photo waiting in the composer, and the typed draft, stay where they are. When nothing
     * can be sent, the words wait in an empty composer field so they are not lost; a typed draft is never replaced.
     */
    fun dispatchVoicePrompt(prompt: String): Boolean {
        val text = prompt.trim()
        if (text.isEmpty()) return false
        synchronized(hubStorageLock) {
            val target = _state.value.activeAssistantSession?.key
            if (target == null || activeMessageTransport == null || activeHubScope == null) {
                _state.update { current ->
                    val fillKey = target?.takeIf { current.drafts[it].isNullOrBlank() }
                    current.copy(
                        primaryDestination = PrimaryDestination.Assistant,
                        activeWebDestination = null,
                        drafts = if (fillKey == null) current.drafts else current.drafts + (fillKey to text),
                        voiceState = current.voiceState.copy(status = VoiceCaptureStatus.Idle, isListening = false),
                        voiceOrb = RecognitionState.Unavailable(RecognitionState.Reason.NotConnected),
                        bannerNotice = appContext?.getString(R.string.spacepro_voice_orb_not_connected),
                    )
                }
                return false
            }
            _state.update { it.copy(primaryDestination = PrimaryDestination.Assistant, activeWebDestination = null) }
            return submitMessage(target, text, withComposer = false) == SubmitResult.Sent
        }
    }

    // ---- Agent Interrupt & Live Hub Parity Actions ----

    /** Read the launchers for the selected computer only when its picker is open. */
    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> {
        val service = synchronized(hubStorageLock) {
            val connection = checkNotNull(activeLiveConnection)
            val generation = lifecycleGen
            HttpAgentCreationService(
                scope = checkNotNull(activeHubId),
                baseUrl = checkNotNull(connection.route.value?.endpoint?.url ?: activeHubUrl),
                token = checkNotNull(activeToken),
                client = connection.http.client,
                isCurrent = { isCurrentLiveConnection(generation, connection) },
            )
        }
        return service.launchers(machineId)
    }

    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val targetMachineId: String?
        val existingCwd: String?
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            val current = _state.value
            if (current.startingQuickAgent) return
            targetMachineId = machineId?.takeIf(String::isNotBlank)
                ?: current.selectedMachineFilterId
                ?: current.machines.firstOrNull { it.online }?.id
                ?: current.machines.firstOrNull()?.id
            existingCwd = cwd?.takeIf(String::isNotBlank)
                ?: current.agentSessions
                    .firstOrNull { it.machineId == targetMachineId && it.cwd.isNotBlank() }
                    ?.cwd
            if (connection != null && hubId != null && token != null && baseUrl != null && targetMachineId != null) {
                _state.update { it.copy(startingQuickAgent = true) }
            }
        }
        if (connection == null || hubId == null || token == null || baseUrl == null || targetMachineId == null) {
            val demoState = _state.value.takeIf { it.workspaceMode == WorkspaceMode.Demo }
            val existingDemo = demoState?.agentSessions?.firstOrNull()?.key
            if (existingDemo != null) {
                openAgentInSubwindow(existingDemo, SubwindowTab.Chat)
            }
            return
        }

        val normalizedAgent = normalizeQuickAgentId(agent)

        activeScope.launch(Dispatchers.IO) {
            try {
                val creator = HttpAgentCreationService(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                val matchedLauncher = launcherName ?: creator.launchers(targetMachineId).firstOrNull { launcher ->
                    launcher.name.equals(normalizedAgent, ignoreCase = true) ||
                        launcher.agentType.equals(normalizedAgent, ignoreCase = true)
                }?.name ?: normalizedAgent

                val targetCwd = existingCwd ?: runCatching {
                    val dirs = creator.directories(targetMachineId, "")
                    dirs.recent.firstOrNull { it.path.isNotBlank() }?.path
                        ?: dirs.entries.firstOrNull { it.isGit && it.path.isNotBlank() }?.path
                        ?: dirs.path.takeIf(String::isNotBlank)
                }.getOrNull() ?: "~"

                val result = creator.start(
                    request = AgentStartRequest(
                        machineId = targetMachineId,
                        cwd = targetCwd,
                        launcher = matchedLauncher,
                        agentType = normalizedAgent,
                        async = true,
                    ),
                    operationId = UUID.randomUUID().toString(),
                )
                var createdKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (!isCurrentLiveConnection(hubGen, connection)) return@launch
                    when (result) {
                        is AgentStartResult.Created -> {
                            val session = if (result.session.machineId.isBlank()) {
                                result.session.copy(machineId = targetMachineId)
                            } else {
                                result.session
                            }
                            createdKey = session.key
                            _state.update { current ->
                                val others = current.sessions.filterNot { it.key == session.key }
                                current.copy(
                                    sessions = listOf(session) + others,
                                    primaryDestination = PrimaryDestination.Agents,
                                    selectedAgentSessionKey = session.key,
                                    startingQuickAgent = false,
                                )
                            }
                        }
                        is AgentStartResult.Rejected -> {
                            _state.update {
                                it.copy(
                                    startingQuickAgent = false,
                                    bannerNotice = formatCoreText(result.message, it.selectedLanguageTag),
                                )
                            }
                        }
                        AgentStartResult.Pending, AgentStartResult.Unknown -> {
                            _state.update { it.copy(startingQuickAgent = false) }
                        }
                    }
                }
                createdKey?.let { key ->
                    openAgentInSubwindow(key, SubwindowTab.Chat)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (isCurrentLiveConnection(hubGen, connection)) {
                        _state.update {
                            it.copy(
                                startingQuickAgent = false,
                                bannerNotice = formatUserFacingError(err, it.selectedLanguageTag),
                            )
                        }
                    }
                }
            }
        }
    }

    fun interruptSession(sessionKey: SessionKey) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            isDemo = activeDemoHub != null
        }
        if (connection != null && hubId != null && token != null && baseUrl != null) {
            activeScope.launch(Dispatchers.IO) {
                val ops = HttpAgentOperations(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                runCatching { ops.interruptSession(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (isCurrentLiveConnection(hubGen, connection)) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                        }
                    }
                }
            }
            return
        }
        if (isDemo) {
            sendTerminalKeys(sessionKey, listOf("ctrl+c"), "")
        }
    }

    /** The Overview glance window reports whether it is open, so the cockpit offers to bring it back instead of a second one. */
    fun setOverviewWindowOpen(open: Boolean) {
        _state.update { if (it.overviewWindowOpen == open) it else it.copy(overviewWindowOpen = open) }
    }

    fun refreshHubParity() {
        val hubGen: Long
        val connection: OkHttpHubConnection
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            connection = activeLiveConnection ?: return
            hubGen = lifecycleGen
            activeScope = hubCoroutineScope ?: scope
        }
        refreshHubParityFor(hubGen, connection, activeScope)
    }

    // ---- Demo & Pairing Lifecycle ----

    fun enterDemo(context: Context) {
        val app = context.applicationContext
        appContext = app
        val demoGen: Long
        val childScope: CoroutineScope
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>
        synchronized(hubStorageLock) {
            previousResources = teardownActiveHubLocked(cancelPairing = true)
            demoGen = lifecycleGen
            childScope = createHubCoroutineScopeLocked()
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val attached = synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen) {
                    false
                } else {
                    activeDemoHub = demo
                    activeChatTransport = demo
                    activeMessageTransport = demo
                    activeHubScope = demo.hubScope
                    activeHubId = null
                    activeHubUrl = null
                    activeCandidates = emptyList()
                    activeToken = null
                    activeFingerprint = null
                    activeSystemOrigins = emptySet()
                    true
                }
            }
            if (!attached) {
                demo.close()
                return@launch
            }

            val assistantInfo = runCatching { demo.assistant() }.getOrNull()
            val mainId = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
            val machines = runCatching { demo.machines() }.getOrDefault(emptyList())
            val sessions = runCatching { demo.sessions() }.getOrDefault(emptyList())
            val interactions = runCatching { demo.interactions() }.getOrDefault(emptyList())
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
            val initialAgent = sessions.firstOrNull { !it.assistant }
            val initialScreen = machines.firstOrNull()?.let { m ->
                RemoteScreenTarget(
                    machineId = m.id,
                    machineName = m.displayName,
                    demoMode = true,
                    viewOnly = true,
                    os = RemoteScreenTargets.osOf(m),
                )
            }

            synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen || activeDemoHub !== demo) return@launch
                _state.update { current ->
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        spatialAppearance = current.spatialAppearance,
                        sidebarCollapsed = current.sidebarCollapsed,
                        overviewWindowOpen = current.overviewWindowOpen,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        remoteScreenCredentials = RemoteScreenTargets.demoCredentials,
                        activeRemoteScreenMachineId = initialScreen?.machineId,
                    )
                }
                attachHubCollectorsLocked(
                    connection = demo,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demo,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(hubStorageLock) {
                            if (lifecycleGen != demoGen || activeDemoHub !== demo) return@collect
                            _state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
                ensureTerminalPreview(key)
            }

            if (isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        probeLocalMacHub()
    }

    fun onQrPairingScanned(context: Context, scannedText: String) {
        val parsed = PairingInputParser.parse(scannedText)
        if (parsed == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        appContext = app
        synchronized(hubStorageLock) {
            if (queueReplacementIfPaired(parsed, SecureHubStore.hasStoredHub(app))) return
            pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
        }
    }

    /** Keep the exact request being confirmed stable and keep its one-use code out of the UI. */
    internal fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        synchronized(hubStorageLock) {
            if (!hasStoredHub && _state.value.workspaceMode !is WorkspaceMode.Live) return@synchronized false
            if (pendingExternalPairing == null) {
                pendingExternalPairing = parsed
                _state.update {
                    it.copy(
                        pendingPairLinkConfirmation = parsed.url,
                        settingsOpen = true,
                        settingsSection = SettingsSection.Connection,
                        pairingStatus = PairingStatus.Idle,
                    )
                }
            }
            true
        }

    fun confirmPendingPairLink(context: Context) {
        synchronized(hubStorageLock) {
            val parsed = pendingExternalPairing ?: return
            pairWithParsed(context.applicationContext, parsed, isAutoPair = false)
        }
    }

    fun dismissPendingPairLink() {
        synchronized(hubStorageLock) {
            pendingExternalPairing = null
            _state.update { it.copy(pendingPairLinkConfirmation = null) }
        }
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = _state.value.pairingLinkInput,
        manualToken: String = _state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
    }

    private fun pairWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        isAutoPair: Boolean,
    ) {
        startPairing(context, isAutoPair, passwordLogin = false) { parsed }
    }

    private fun startPairing(
        context: Context,
        isAutoPair: Boolean,
        passwordLogin: Boolean,
        resolveInput: suspend () -> ParsedPairingInput,
    ) {
        val stage = when {
            passwordLogin -> "password_login"
            isAutoPair -> "auto_pair"
            else -> "probe"
        }
        synchronized(hubStorageLock) {
            dismissPendingPairLink()
            pairing.start(scope) { attempt ->
                pairing.whileCurrent(attempt) {
                    _state.update {
                        it.copy(
                            autoPairingInProgress = isAutoPair,
                            settingsOpen = if (isAutoPair) false else it.settingsOpen,
                            activeWebDestination = if (isAutoPair) null else it.activeWebDestination,
                            pairingStatus = PairingStatus.Connecting(stage),
                        )
                    }
                } ?: return@start
                try {
                    val parsed = resolveInput()
                    currentCoroutineContext().ensureActive()
                    completePairingWithParsed(context, parsed, attempt, isAutoPair)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    pairing.whileCurrent(attempt) {
                        _state.update { it.copy(pairingStatus = PairingStatus.Failed(formatPairingFailure(error, it.selectedLanguageTag))) }
                    }
                } finally {
                    pairing.whileCurrent(attempt) {
                        _state.update { it.copy(autoPairingInProgress = false) }
                    }
                }
            }
        }
    }

    private suspend fun completePairingWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        attempt: Job,
        isAutoPair: Boolean,
    ) {
        val isLoopbackInitiated = PairingInputParser.isLoopbackPairing(parsed)
        val paired = pairThroughWay(parsed, attempt)
        val activation = pairing.whileCurrent(attempt) {
            val allowedUrls = pairedHubUrls(paired, SecureHubStore.load(context), isLoopbackInitiated)
            if (allowedUrls.isEmpty()) {
                _state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("invalid_hub_endpoint"),
                    )
                }
                return@whileCurrent null
            }
            val primaryAddress = allowedUrls.first()
            val filteredCandidates = allowedUrls.drop(1)
            val persisted = persistPairedHub(
                context = context,
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
            )
            if (!persisted) {
                _state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("secure_storage_unavailable"),
                    )
                }
                return@whileCurrent null
            }
            connectLiveHubLocked(
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
                landOnAssistant = isAutoPair,
            )
        } ?: return
        cancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
    }

    /** Pairs at the link's addresses, or through the SSH tunnel when they do not answer ([SpaceProSshTunnel.pair]). */
    private suspend fun pairThroughWay(parsed: ParsedPairingInput, attempt: Job): PairedHub = sshTunnel.pair(
        addresses = listOf(parsed.url) + parsed.alternates,
        loopbackLink = PairingInputParser.isLoopbackPairing(parsed),
        onTunnel = {
            pairing.whileCurrent(attempt) {
                _state.update { it.copy(pairingStatus = PairingStatus.Connecting(SSH_TUNNEL_STAGE)) }
            }
        },
    ) { addresses, onStage -> redeemPairing(parsed, addresses, attempt, onStage) }

    private suspend fun redeemPairing(
        parsed: ParsedPairingInput,
        addresses: List<String>,
        attempt: Job,
        onStage: (PairingStage) -> Unit,
    ): PairedHub = HubPairingClient(
        expectedHubId = parsed.hubId,
        fingerprint = parsed.fingerprint,
        addresses = addresses,
        version = BuildConfig.VERSION_NAME,
        systemOrigins = parsed.systemOrigins,
    ).use { client ->
        client.pair(
            token = parsed.token,
            deviceName = SpaceProSshTunnel.DEVICE_NAME,
            deviceId = parsed.deviceId,
        ) { progress ->
            onStage(progress.stage)
            pairing.whileCurrent(attempt) {
                _state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
            }
        }
    }

    fun loadSshKey() {
        scope.launch { sshTunnel.loadKey() }
    }

    fun editSshTunnel(
        host: String? = null,
        port: String? = null,
        user: String? = null,
        targetHost: String? = null,
        targetPort: String? = null,
    ) = sshTunnel.edit(host, port, user, targetHost, targetPort)

    fun setSshAlways(on: Boolean) {
        scope.launch { val _ = sshTunnel.setAlways(on) }
    }

    /** [trust]: the server key the user confirmed after the first test showed it. */
    fun testAndSaveSshTunnel(trust: SshHostKey? = null) {
        scope.launch { val _ = sshTunnel.testAndSave(trust) }
    }

    fun dismissSshQuestion() = sshTunnel.dismissQuestion()

    fun deleteSshTunnel() {
        scope.launch { val _ = sshTunnel.delete() }
    }

    /** A saved, switched or removed route reaches the live connection, which picks its way again when that may change. */
    private fun applySshRoute() {
        val (connection, tunnels) = synchronized(hubStorageLock) {
            val connection = activeLiveConnection ?: return
            val hubId = activeHubId ?: return
            val address = activeHubUrl ?: return
            connection to sshTunnel.tunnelsFor(hubId, address)
        }
        connection.updateTunnels(tunnels)
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        var previousHubId: String? = null
        val previousResources = synchronized(hubStorageLock) {
            previousHubId = activeHubId
            val resources = teardownActiveHubLocked(cancelPairing = true)
            clearPersistedHub(app)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        // Unpaired: its tunnel is not started early next time, and its last failure goes.
        previousHubId?.let { sshTunnel.ways.close(it) }
        probeLocalMacHub()
    }

    fun sendMessage(sessionKey: SessionKey, rawText: String) {
        val _ = submitMessage(sessionKey, rawText)
    }

    /**
     * A quick-prompt chip: sends its fixed words on their own, leaving the composer's draft and photos untouched, so a
     * photo still on its way neither blocks the chip nor rides along with it.
     */
    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String) {
        val _ = submitMessage(sessionKey, prompt, withComposer = false)
    }

    /** Why [submitMessage] did or did not send, so no hub is never confused with a photo still on its way. */
    internal enum class SubmitResult { Sent, NoHub, NothingToSend, PhotosNotReady }

    /**
     * Sends the typed words with the conversation's ready photos. The photos' paths ride in an `<attached_images>`
     * block, as the phone writes. With [withComposer] false only [rawText] goes (a voice or quick prompt): the
     * composer's draft and photos are neither sent nor cleared.
     */
    internal fun submitMessage(sessionKey: SessionKey, rawText: String, withComposer: Boolean = true): SubmitResult {
        val words = rawText.trim()
        val hubGen: Long
        val transport: MessageTransport
        val chatTransport: ChatTransport?
        val hubScope: HubScope
        val activeScope: CoroutineScope
        val clientMsgId: String
        val text: String
        val sentPhotos: List<PendingPhoto>
        val sentIds: Set<String>
        synchronized(hubStorageLock) {
            transport = activeMessageTransport ?: return SubmitResult.NoHub
            hubScope = activeHubScope ?: return SubmitResult.NoHub
            chatTransport = activeChatTransport
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            val photos = if (withComposer) _state.value.pendingPhotos[sessionKey].orEmpty() else emptyList()
            when (PhotoMessage.canSend(words, photos)) {
                SendGate.Ready -> Unit
                SendGate.Empty -> return SubmitResult.NothingToSend
                SendGate.PhotosNotReady -> return SubmitResult.PhotosNotReady
            }
            sentPhotos = photos.filter { it.state is PhotoState.Ready }
            sentIds = sentPhotos.map { it.id }.toSet()
            val photoPaths = sentPhotos.mapNotNull { (it.state as? PhotoState.Ready)?.remotePath }
            text = if (photoPaths.isEmpty()) words else PhotoMessage.compose(words, photoPaths, photoOnlyWords)

            // Reuse the same opId/clientMessageId when retrying an identical restored draft after NoReceipt. Only the
            // composer's own sends read or write the saved id: a voice or quick prompt neither reuses nor overwrites it,
            // so resending the restored draft after one still goes out under its original id.
            clientMsgId = synchronized(terminalGridsLock) {
                val saved = if (withComposer) retryOpIds[sessionKey] else null
                if (saved != null && saved.first == text) {
                    saved.second
                } else {
                    UUID.randomUUID().toString()
                }
            }
            val optimistic = OptimisticMessage(
                clientMessageId = clientMsgId,
                text = PhotoMessage.shown(text).text,
                status = OptimisticStatus.Processing,
                photoPaths = photoPaths,
            )
            // Super Rule 5: immediate local feedback ("Processing") before network scheduling or model output.
            _state.update { current ->
                val prevList = current.optimisticMessages[sessionKey].orEmpty()
                    .filterNot { it.clientMessageId == clientMsgId }
                val leftPhotos = current.pendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                current.copy(
                    drafts = if (withComposer) current.drafts + (sessionKey to "") else current.drafts,
                    optimisticMessages = current.optimisticMessages + (sessionKey to (prevList + optimistic)),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, leftPhotos),
                    // Still this message's until the hub answers: they hold the composer's photo slot meanwhile.
                    sendingPhotos = current.sendingPhotos.withPhotos(
                        sessionKey,
                        current.sendingPhotos[sessionKey].orEmpty() + sentPhotos,
                    ),
                )
            }
        }

        activeScope.launch {
            val result = runCatching {
                transport.send(
                    MessageRequest(
                        scope = hubScope,
                        session = sessionKey,
                        text = text,
                        clientMessageId = clientMsgId,
                        opId = clientMsgId,
                    ),
                )
            }.getOrElse { err ->
                if (err is CancellationException) throw err
                MessageTransportResult.HubError(
                    error = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    retryable = true,
                )
            }
            var shouldReload = false
            synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen || activeHubScope !== hubScope) {
                    // The workspace was replaced while sending; its photos are of no further use.
                    sentPhotos.forEach { deleteLocalPhoto(it) }
                    return@launch
                }
                _state.update { current ->
                    val left = current.sendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                    current.copy(sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, left))
                }
                when (result) {
                    MessageTransportResult.Accepted, MessageTransportResult.Kept -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { deleteLocalPhoto(it) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Delivered) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.Held -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { deleteLocalPhoto(it) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Held) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.NoReceipt, MessageTransportResult.NotSent -> {
                        // Preserve retryOpIds on both NoReceipt and offline NotSent so retries stay idempotent.
                        if (withComposer) synchronized(terminalGridsLock) { retryOpIds[sessionKey] = text to clientMsgId }
                        val code = if (result == MessageTransportResult.NoReceipt) "no_receipt" else "not_sent"
                        restoreUnsent(sessionKey, clientMsgId, code, words, sentPhotos)
                    }
                    else -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        val reason = (result as? MessageTransportResult.HubError)?.error
                        restoreUnsent(sessionKey, clientMsgId, reason, words, sentPhotos)
                    }
                }
            }
            if (shouldReload && chatTransport != null) {
                loadSessionItemsFor(sessionKey, hubGen, chatTransport, hubScope, activeScope)
            }
        }
        return SubmitResult.Sent
    }

    private fun forgetRetryOpId(sessionKey: SessionKey, withComposer: Boolean) {
        if (withComposer) synchronized(terminalGridsLock) { val _ = retryOpIds.remove(sessionKey) }
    }

    /**
     * A message that did not get through: its bubble turns Failed, the typed [words] (never the composed text with its
     * image block) go back into the field, and its photos come back as ready. They are already on the computer, so
     * sending again does not upload them twice.
     */
    private fun restoreUnsent(
        sessionKey: SessionKey,
        clientMsgId: String,
        error: String?,
        words: String,
        photos: List<PendingPhoto>,
    ) {
        _state.update { current ->
            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Failed, error = error) else it
            }
            val restoredDraft = current.drafts[sessionKey].orEmpty().ifEmpty { words }
            val held = current.pendingPhotos[sessionKey].orEmpty()
            val restoredPhotos = photos.filterNot { photo -> held.any { it.id == photo.id } } + held
            current.copy(
                drafts = current.drafts + (sessionKey to restoredDraft),
                optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
            )
        }
    }

    /**
     * The composer's camera button: takes a photo for [sessionKey] through [PhotoCaptureActivity]. Demo mode has no
     * computer to send it to, so it only explains that.
     */
    fun attachPhoto(context: Context, sessionKey: SessionKey) {
        photoOnlyWords = SpatialLocale.wrapContext(context.applicationContext).getString(R.string.spacepro_photo_only_text)
        val photoId = beginPhotoCapture(sessionKey) ?: return
        try {
            PhotoCaptureActivity.launch(context.applicationContext, sessionKey, photoId)
        } catch (_: RuntimeException) {
            onPhotoCaptureFailed(sessionKey, photoId, PhotoFailure.CaptureFailed)
        }
    }

    /** Adds a Capturing tile and returns its id, or null when no photo can be taken now (Demo, offline, no room). */
    internal fun beginPhotoCapture(sessionKey: SessionKey): String? {
        val current = _state.value
        if (current.workspaceMode == WorkspaceMode.Demo) {
            _state.update { it.copy(photoNotice = PhotoFailure.DemoMode) }
            return null
        }
        if (activeComposerService == null || activeHubScope == null) {
            _state.update { it.copy(photoNotice = PhotoFailure.Offline) }
            return null
        }
        // Photos of a message still on its way keep their slot: a failed send brings them back to the composer.
        val held = current.pendingPhotos[sessionKey].orEmpty().size + current.sendingPhotos[sessionKey].orEmpty().size
        if (PhotoSizingPolicy.roomFor(held, imageLimitsFor(sessionKey)) <= 0) return null
        val photoId = "photo-${UUID.randomUUID()}"
        reducePhotos(sessionKey, PhotoEvent.CaptureStarted(photoId, "$photoId.jpg"))
        // A new attempt replaces an earlier camera notice; a failure sets it again.
        _state.update { it.copy(photoNotice = null) }
        return photoId
    }

    /** The image limits for [sessionKey]'s agent: its own row of the hub's table, else the top level (phone: `forAgent`). */
    private fun imageLimitsFor(sessionKey: SessionKey): ImageLimits =
        activeImageLimits().forAgent(_state.value.sessions.firstOrNull { it.key == sessionKey }?.agent)

    /** The camera wrote [file] for [photoId]: stage it as a JPEG and send it to the session's computer. */
    fun onPhotoCaptured(sessionKey: SessionKey, photoId: String, file: File) {
        // The camera worked (for example after a Retry that allowed it): an earlier camera notice is no longer true.
        _state.update { it.copy(photoNotice = null) }
        if (!reducePhotos(sessionKey, PhotoEvent.Captured(photoId, file.absolutePath))) {
            // No tile waits for this photo any more, typically because Android ended Persona while the camera was
            // open. It cannot be matched to a message, so say so instead of dropping it silently.
            deleteFile(file)
            _state.update { it.copy(photoNotice = PhotoFailure.CaptureFailed) }
            return
        }
        val hubScope = activeHubScope
        val activeScope = hubCoroutineScope ?: scope
        val limits = imageLimitsFor(sessionKey)
        activeScope.launch {
            val staged = try {
                photoStager(file, limits)
            } catch (cancelled: CancellationException) {
                // The workspace went away mid-staging: the stager may already have written its copy.
                deleteFile(file)
                deleteFile(stagedFileFor(file))
                throw cancelled
            } catch (_: Exception) {
                deleteFile(file)
                if (activeHubScope === hubScope) reducePhotos(sessionKey, PhotoEvent.CaptureFailed(photoId, PhotoFailure.CaptureFailed))
                return@launch
            }
            if (activeHubScope !== hubScope || !reducePhotos(sessionKey, PhotoEvent.Staged(photoId, staged.absolutePath))) {
                deleteFile(staged)
                return@launch
            }
            uploadStagedPhoto(sessionKey, photoId, staged)
        }
    }

    /**
     * Uploads a staged photo into the computer's attachments, waiting a little for the connection to catch up (it often
     * lags after the camera Activity). A failure keeps the file, so the tile's Retry sends it again.
     */
    internal suspend fun uploadStagedPhoto(sessionKey: SessionKey, photoId: String, staged: File) {
        val hubScope = activeHubScope
        val service = activeComposerService
        if (service == null) {
            reducePhotos(sessionKey, PhotoEvent.UploadFailed(photoId, PhotoFailure.UploadOffline, retryable = true))
            return
        }
        (service as? MessageTransport)?.readyToSend?.let { ready ->
            val _ = withTimeoutOrNull(UPLOAD_READY_WAIT_MILLIS) { ready.first { it } }
        }
        val event = try {
            PhotoEvent.Uploaded(photoId, service.upload(sessionKey, "$photoId.jpg", staged, "attachment"))
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: ComposerOperationException) {
            val reason = PhotoAttachmentReducer.uploadFailureFor(error.text.key)
            PhotoEvent.UploadFailed(photoId, reason, reason.retryable)
        } catch (_: Exception) {
            PhotoEvent.UploadFailed(photoId, PhotoFailure.UploadFailed, retryable = true)
        }
        if (activeHubScope !== hubScope) return
        if (!reducePhotos(sessionKey, event)) deleteFile(staged)
    }

    /** The capture did not produce a photo: Cancelled drops the tile silently; anything else stays as a Failed tile. */
    fun onPhotoCaptureFailed(sessionKey: SessionKey, photoId: String, reason: PhotoFailure) {
        val _ = reducePhotos(sessionKey, PhotoEvent.CaptureFailed(photoId, reason))
        if (reason in setOf(PhotoFailure.NoCamera, PhotoFailure.NoCameraApp, PhotoFailure.PermissionDenied)) {
            _state.update { it.copy(photoNotice = reason) }
        }
    }

    fun removePendingPhoto(sessionKey: SessionKey, photoId: String) {
        val photo = _state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
        val _ = reducePhotos(sessionKey, PhotoEvent.Removed(photoId))
        deleteLocalPhoto(photo)
    }

    /** The tile's Retry: sends a kept photo again, or opens the camera again when there is nothing to send. */
    fun retryPendingPhoto(context: Context, sessionKey: SessionKey, photoId: String) {
        val before = _state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
        val failed = before.state as? PhotoState.Failed ?: return
        if (!reducePhotos(sessionKey, PhotoEvent.RetryRequested(photoId))) return
        val after = _state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
        when (after.state) {
            PhotoState.Uploading -> {
                val staged = File(after.localPath)
                (hubCoroutineScope ?: scope).launch { uploadStagedPhoto(sessionKey, photoId, staged) }
            }
            PhotoState.Capturing -> try {
                PhotoCaptureActivity.launch(
                    context.applicationContext,
                    sessionKey,
                    photoId,
                    openSettingsIfBlocked = failed.reason == PhotoFailure.PermissionDenied,
                )
            } catch (_: RuntimeException) {
                onPhotoCaptureFailed(sessionKey, photoId, PhotoFailure.CaptureFailed)
            }
            else -> Unit
        }
    }

    /** Applies [event] to [sessionKey]'s photos; false when the photo is no longer there (removed or sent). */
    private fun reducePhotos(sessionKey: SessionKey, event: PhotoEvent): Boolean {
        var known = false
        _state.update { current ->
            val list = current.pendingPhotos[sessionKey].orEmpty()
            known = event is PhotoEvent.CaptureStarted || list.any { it.id == event.id }
            if (!known) return@update current
            current.copy(pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, PhotoAttachmentReducer.reduce(list, event)))
        }
        return known
    }

    private fun Map<SessionKey, List<PendingPhoto>>.withPhotos(
        sessionKey: SessionKey,
        photos: List<PendingPhoto>,
    ): Map<SessionKey, List<PendingPhoto>> = if (photos.isEmpty()) this - sessionKey else this + (sessionKey to photos)

    private fun deleteLocalPhoto(photo: PendingPhoto) {
        if (photo.localPath.isNotBlank()) deleteFile(File(photo.localPath))
    }

    /** Where [PhotoStager.stage] writes the upload copy of [source]. */
    private fun stagedFileFor(source: File): File = File(source.parentFile, "upload-${source.nameWithoutExtension}.jpg")

    /**
     * Clears what earlier runs left in the capture [directory] (a process killed mid-send, a cancelled staging), keeping
     * the files a photo in the composer, or one being sent, still points at. Files written since [sweptBefore] stay too:
     * the camera may still be writing one for a capture that outlived the app's process.
     */
    internal fun sweepPhotoCaptures(
        directory: File,
        sweptBefore: Long = System.currentTimeMillis() - CAPTURE_SWEEP_GRACE_MILLIS,
    ) {
        val current = _state.value
        val kept = (current.pendingPhotos.values.flatten() + current.sendingPhotos.values.flatten())
            .mapNotNull { photo -> photo.localPath.takeIf { it.isNotBlank() }?.let { File(it).absoluteFile } }
            .toSet()
        directory.listFiles()
            ?.filter { it.isFile && it.absoluteFile !in kept && it.lastModified() < sweptBefore }
            ?.forEach(::deleteFile)
    }

    private fun deleteFile(file: File) {
        if (file.exists() && !file.delete()) file.deleteOnExit()
    }

    /** Wires live transports without a hub connection, so the composer's send and photo paths run on the JVM. */
    internal fun installLiveTransportsForTest(
        hubScope: HubScope,
        transport: MessageTransport,
        composer: ChatComposerService?,
        workspaceMode: WorkspaceMode = WorkspaceMode.Live("https://hub.example.com", hubScope.hubId, ConnectionState.Online),
        imageLimits: ImageLimitsTable = ImageLimitsTable.Standard,
        sessions: List<Session> = emptyList(),
        chatTransport: ChatTransport? = null,
    ) {
        synchronized(hubStorageLock) {
            activeHubScope = hubScope
            activeMessageTransport = transport
            activeComposerService = composer
            if (chatTransport != null) activeChatTransport = chatTransport
            activeImageLimits = { imageLimits }
            itemsAutoRetryJobs.values.forEach { it.cancel() }
            itemsAutoRetryJobs.clear()
            itemsAutoRetryAttempts.clear()
            resolvingInteractionCounts.clear()
        }
        _state.update { it.copy(workspaceMode = workspaceMode, sessions = sessions, resolvingInteractionIds = emptySet()) }
    }

    fun toggleSessionReviewPicker(sessionKey: SessionKey) {
        val currentlyOpen = _state.value.sessionReviews[sessionKey]?.pickerOpen == true
        if (currentlyOpen) {
            closeSessionReviewPicker(sessionKey)
        } else {
            openSessionReviewPicker(sessionKey)
        }
    }

    fun openSessionReviewPicker(sessionKey: SessionKey) {
        _state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
            current.copy(sessionReviews = current.sessionReviews + (sessionKey to existing.copy(pickerOpen = true)))
        }
        refreshSessionReview(sessionKey)
    }

    fun closeSessionReviewPicker(sessionKey: SessionKey) {
        _state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: return@update current
            current.copy(sessionReviews = current.sessionReviews + (sessionKey to existing.copy(pickerOpen = false)))
        }
    }

    /** Refreshes `GET /api/v1/sessions/{mid}/{sid}/review` strictly scoped to [sessionKey], clearing any prior error. */
    fun refreshSessionReview(sessionKey: SessionKey) {
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        val seq: Long
        synchronized(hubStorageLock) {
            api = reviewApiOverride ?: activeReviewApi ?: return
            activeScope = hubCoroutineScope ?: scope
            expectedGen = lifecycleGen
            reviewLoadJobs[sessionKey]?.cancel()
            seq = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
            reviewLoadSeq[sessionKey] = seq
        }
        _state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
            current.copy(
                sessionReviews = current.sessionReviews + (
                    sessionKey to existing.copy(loading = true, error = null)
                    ),
            )
        }
        val launched = activeScope.launch {
            val outcome = runCatching { api.getSessionReviewState(sessionKey.machineId, sessionKey.sessionId) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (lifecycleGen != expectedGen || reviewLoadSeq[sessionKey] != seq) return@launch
                reviewLoadJobs.remove(sessionKey)
                _state.update { current ->
                    val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                    val next = if (outcome.isSuccess) {
                        existing.copy(status = outcome.getOrThrow(), loading = false, error = null)
                    } else {
                        existing.copy(
                            loading = false,
                            error = formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(sessionReviews = current.sessionReviews + (sessionKey to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == expectedGen && reviewLoadSeq[sessionKey] == seq) {
                reviewLoadJobs[sessionKey] = launched
            } else {
                launched.cancel()
            }
        }
    }

    /** Starts an independent review strictly scoped to [sessionKey], never polluting another session's `running` state. */
    fun startSessionReview(sessionKey: SessionKey, request: SessionReviewRequest = SessionReviewRequest()) {
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        synchronized(hubStorageLock) {
            api = reviewApiOverride ?: activeReviewApi ?: return
            if (!reviewStartingKeys.add(sessionKey)) return
            activeScope = hubCoroutineScope ?: scope
            expectedGen = lifecycleGen
            reviewLoadJobs.remove(sessionKey)?.cancel()
            reviewLoadSeq[sessionKey] = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
        }
        _state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
            current.copy(
                sessionReviews = current.sessionReviews + (
                    sessionKey to existing.copy(loading = false, starting = true, error = null, pickerOpen = false)
                    ),
            )
        }
        activeScope.launch {
            val outcome = runCatching { api.startSessionReview(sessionKey.machineId, sessionKey.sessionId, request) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) {
                synchronized(hubStorageLock) { reviewStartingKeys.remove(sessionKey) }
                throw err
            }
            synchronized(hubStorageLock) {
                reviewStartingKeys.remove(sessionKey)
                if (lifecycleGen != expectedGen) return@launch
                if (outcome.isSuccess) {
                    reviewLoadJobs.remove(sessionKey)?.cancel()
                    reviewLoadSeq[sessionKey] = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
                }
                _state.update { current ->
                    val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                    if (outcome.isSuccess) {
                        val started = outcome.getOrThrow()
                        val updatedStatus = (existing.status ?: SessionReviewStateResponse(hasChanges = true)).copy(
                            running = started.running || true,
                            startedAt = started.startedAt ?: existing.status?.startedAt,
                            hasChanges = existing.status?.hasChanges ?: true,
                        )
                        current.copy(
                            sessionReviews = current.sessionReviews + (
                                sessionKey to existing.copy(status = updatedStatus, loading = false, starting = false, error = null)
                                ),
                        )
                    } else {
                        val message = formatUserFacingError(err!!, current.selectedLanguageTag)
                        current.copy(
                            sessionReviews = current.sessionReviews + (
                                sessionKey to existing.copy(starting = false, error = message)
                                ),
                            bannerNotice = message,
                        )
                    }
                }
            }
        }
    }

    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
    ) {
        val hasReviewedNonBlankPlan = !interaction.plan.isNullOrBlank() && interaction.id in _state.value.reviewedPlanIds
        val context = AnswerContext(
            fullPlanRead = interaction.kind != "plan" || hasReviewedNonBlankPlan,
        )
        val built = AnswerBuilder.build(interaction, action, draft, context)
        val resolution = built.resolution ?: return
        val resolveKey = SessionReviewPresentation.occurrenceKey(interaction)
        val hubGen: Long
        val receiptSeq: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (interaction.isSessionReview && resolveKey in resolvingInteractionCounts) return
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            receiptSeq = ++nextResolveReceiptSeq
            resolvingInteractionCounts[resolveKey] = (resolvingInteractionCounts[resolveKey] ?: 0) + 1
            val snapshot = resolvingInteractionCounts.keys.toSet()
            _state.update { it.copy(resolvingInteractionIds = snapshot) }
        }
        activeScope.launch {
            try {
                val outcome = transport.resolveOccurrence(interaction, resolution)
                if (!outcome.queued) {
                    val receipt = buildApprovalReceipt(interaction, resolution, outcome)
                    if (receipt != null) {
                        synchronized(hubStorageLock) {
                            if (lifecycleGen == hubGen && activeHubScope === hubScope && receiptSeq >= appliedResolveReceiptSeq) {
                                appliedResolveReceiptSeq = receiptSeq
                                _state.update { it.copy(bannerNotice = null, approvalReceipt = receipt) }
                            }
                        }
                    }
                    updatePendingInteraction(
                        interactionId = interaction.id,
                        fallbackSessionKey = interaction.sessionKey,
                        expectedHubGen = hubGen,
                        expectedHubScope = hubScope,
                        chatTransport = transport,
                        childScope = activeScope,
                        reloadResolvedSession = true,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (lifecycleGen == hubGen && activeHubScope === hubScope) {
                        val clearReceipt = receiptSeq >= appliedResolveReceiptSeq
                        if (clearReceipt) appliedResolveReceiptSeq = receiptSeq
                        _state.update {
                            it.copy(
                                bannerNotice = formatUserFacingError(err, it.selectedLanguageTag),
                                approvalReceipt = if (clearReceipt) null else it.approvalReceipt,
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (lifecycleGen == hubGen && activeHubScope === hubScope) {
                        val remaining = (resolvingInteractionCounts[resolveKey] ?: 0) - 1
                        if (remaining > 0) resolvingInteractionCounts[resolveKey] = remaining
                        else resolvingInteractionCounts.remove(resolveKey)
                        val snapshot = resolvingInteractionCounts.keys.toSet()
                        _state.update { it.copy(resolvingInteractionIds = snapshot) }
                    }
                }
            }
        }
    }

    fun sendTerminalKeys(sessionKey: SessionKey, keys: List<String>, text: String = "") {
        synchronized(hubStorageLock) {
            activeTerminalTransport?.let { terminal ->
                terminalKeyQueue.trySend(TerminalKeySend(terminal, activeHubScope, sessionKey, keys, text))
                return
            }
            if (_state.value.workspaceMode != WorkspaceMode.Demo) return
            // Demo Mode: typed text joins the current prompt line and Enter submits it (herdr/orca key names).
            val snapshot = synchronized(terminalGridsLock) {
                val input = DemoTerminalInput.apply(demoTerminalLines[sessionKey].orEmpty(), keys, text)
                demoTerminalLines[sessionKey] = input.line
                if (input.bytes.isEmpty()) return
                val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
                val size = terminalSizeForLocked(sessionKey)
                grid.apply(full = false, cols = size.cols, rows = size.rows, bytes = input.bytes.toByteArray(), keep = true)
                buildTerminalSnapshotLocked(grid, isLive = false)
            }
            publishTerminalSnapshot(sessionKey, snapshot)
        }
    }

    /**
     * The terminal panel measured itself at [size]: remember it for later subscribes and, when it differs from the
     * grid the panel was drawn at, ask the hub to resize the terminal (`terminal_input` with `control`, #21529).
     * Demo terminals redraw their sample at the new width.
     */
    fun setTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole, size: TerminalSize) {
        val outcome = synchronized(terminalGridsLock) {
            terminalViewportArbiter.report(sessionKey, role, size)
        }
        // Only the driving panel sizes the terminal: a second panel of another size would fight it (#21529 review).
        if (!outcome.isDriver) return
        applyTerminalViewport(sessionKey, outcome.effective ?: return, outcome.changed)
    }

    /** A terminal panel left the screen; the session's next panel, if any, takes over the size. */
    fun releaseTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole) {
        val outcome = synchronized(terminalGridsLock) { terminalViewportArbiter.release(sessionKey, role) }
        if (outcome.changed) applyTerminalViewport(sessionKey, outcome.effective ?: return, arbiterChanged = true)
    }

    private fun applyTerminalViewport(sessionKey: SessionKey, size: TerminalSize, arbiterChanged: Boolean) {
        val changed = synchronized(terminalGridsLock) {
            val previous = terminalViewports.put(sessionKey, size)
            arbiterChanged || previous != size
        }
        val current = _state.value.terminalSnapshots[sessionKey]
        if (!changed && !TerminalGeometry.shouldResize(current, size)) return
        val liveTerminal = activeTerminalTransport
        if (liveTerminal != null) {
            val active = synchronized(terminalGridsLock) { sessionKey in activeTerminalSessions }
            if (active && TerminalGeometry.shouldResize(current, size)) {
                liveTerminal.input(sessionKey, "", size)
            }
            return
        }
        if (_state.value.workspaceMode != WorkspaceMode.Demo || current == null || !TerminalGeometry.shouldResize(current, size)) return
        val snapshot = synchronized(terminalGridsLock) {
            val grid = createDemoTerminalGrid(sessionKey, size)
            terminalGrids[sessionKey] = grid
            demoTerminalLines.remove(sessionKey)
            buildTerminalSnapshotLocked(grid, isLive = false)
        }
        publishTerminalSnapshot(sessionKey, snapshot)
    }

    private fun terminalSizeForLocked(sessionKey: SessionKey): TerminalSize =
        terminalViewports[sessionKey] ?: TerminalGeometry.defaultSize

    fun handleIncomingCommand(context: Context, command: PicoOsHooks.ResolvedIntentCommand) {
        when (command) {
            PicoOsHooks.ResolvedIntentCommand.OpenAssistant -> selectPrimaryDestination(PrimaryDestination.Assistant)
            PicoOsHooks.ResolvedIntentCommand.OpenAgents -> selectPrimaryDestination(PrimaryDestination.Agents)
            PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou -> reviewNextNeedsYou()
            PicoOsHooks.ResolvedIntentCommand.StartQrPairing -> QrPairingScanActivity.launch(context)
            PicoOsHooks.ResolvedIntentCommand.StartVoiceInput -> {
                PicoOsHooks.openVoiceOrbWindow(context)
                startVoiceListening(context)
            }
            PicoOsHooks.ResolvedIntentCommand.EnterDemo -> enterDemo(context)
            is PicoOsHooks.ResolvedIntentCommand.PairLink -> onQrPairingScanned(context, command.link)
            is PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow -> {
                val target = if (!command.machineId.isNullOrBlank() && !command.sessionId.isNullOrBlank()) {
                    SessionKey(command.machineId, command.sessionId)
                } else {
                    _state.value.agentSessions.firstOrNull()?.key
                }
                if (target != null) popOutAgentWindow(context, target)
            }
            is PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen -> {
                val requestedId = command.machineId?.trim()?.takeIf(String::isNotEmpty)
                // Never falls back to a different machine when an explicit machineId is unknown; without one, the
                // computer already chosen comes first.
                val machine = RemoteScreenTargets.machineForRequest(_state.value, requestedId)
                val boundId = requestedId ?: _state.value.activeRemoteScreenMachineId
                when {
                    machine != null -> openRemoteScreenWindow(context, machine)
                    // Cold start: the hub reconnect has not delivered machines yet. Open the window bound to the
                    // requested (or already chosen) machine; it hydrates its target once that machine appears (#21529).
                    boundId != null -> PicoOsHooks.openDetachedRemoteScreenWindow(context, boundId)
                }
            }
        }
    }

    private fun isCurrentHubGen(hubGen: Long): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen
    }

    private fun isCurrentLiveConnection(hubGen: Long, connection: OkHttpHubConnection): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen && activeLiveConnection === connection
    }

    fun loadSessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
        )
    }

    fun retrySessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (_state.value.itemsLoadBySession[sessionKey]?.retrying == true) return
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            _state.update { current ->
                val prev = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                current.copy(
                    itemsLoadBySession = current.itemsLoadBySession + (
                        sessionKey to prev.copy(retrying = true, autoRetryPending = false)
                    ),
                )
            }
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
            fromRetry = true,
        )
    }

    private fun loadSessionItemsFor(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
        fromRetry: Boolean = false,
    ) {
        activeScope.launch {
            try {
                val response = transport.items(sessionKey, ItemsQuery())
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                    val prevLoad = _state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    if (!response.fallback) {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        itemsAutoRetryAttempts.remove(sessionKey)
                    }
                    val fallbackRetryArmed = if (response.fallback && prevLoad.errorKind != ItemsErrorKind.Unavailable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        if (response.fallback) itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    _state.update { current ->
                        val merged = mergeSessionItems(current.itemsBySession[sessionKey].orEmpty(), response.items)
                        val nextLoad = if (response.fallback) {
                            prevLoad.copy(partial = true, retrying = false, autoRetryPending = fallbackRetryArmed)
                        } else {
                            SessionItemsLoadState(
                                anchored = true,
                                partial = false,
                                errorKind = null,
                                errorMessage = null,
                                retrying = false,
                                autoRetryPending = false,
                            )
                        }
                        current.copy(
                            itemsBySession = current.itemsBySession + (sessionKey to merged),
                            itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad),
                        )
                    }
                }
            } catch (cancelled: CancellationException) {
                if (fromRetry) {
                    synchronized(hubStorageLock) {
                        if (lifecycleGen == hubGen && activeHubScope === hubScope) {
                            _state.update { current ->
                                val prev = current.itemsLoadBySession[sessionKey] ?: return@update current
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prev.copy(retrying = false)))
                            }
                        }
                    }
                }
                throw cancelled
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                    val existingItems = _state.value.itemsBySession[sessionKey].orEmpty()
                    val prevLoad = _state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    val needsRecovery = existingItems.isEmpty() || !prevLoad.anchored
                    if (!needsRecovery) {
                        if (fromRetry) {
                            _state.update { current ->
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prevLoad.copy(retrying = false)))
                            }
                        }
                        return@launch
                    }
                    val (kind, retryable) = classifySpatialItemsError(err)
                    val canScheduleAuto = if (retryable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    val nextLoad = prevLoad.copy(
                        errorKind = kind,
                        errorMessage = formatUserFacingError(err, _state.value.selectedLanguageTag),
                        retrying = false,
                        autoRetryPending = canScheduleAuto,
                    )
                    _state.update { current ->
                        current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad))
                    }
                }
            }
        }
    }

    /** Holding [hubStorageLock]: schedules the next bounded `/items` recovery attempt, or returns false once budget is exhausted. */
    private fun armSpatialItemsAutoRetryLocked(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ): Boolean {
        val current = _state.value
        val hasActiveSelection = synchronized(terminalGridsLock) {
            current.selectedAssistantSessionKey != null ||
                current.subwindowMode != SubwindowMode.None ||
                detachedAgentWindows.isNotEmpty()
        }
        if (hasActiveSelection && !synchronized(terminalGridsLock) { isSessionInUseLocked(current, sessionKey) }) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            return false
        }
        val attempts = itemsAutoRetryAttempts[sessionKey] ?: 0
        if (attempts >= itemsAutoRetryDelaysMs.size) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            return false
        }
        if (itemsAutoRetryJobs[sessionKey]?.isActive == true) return true
        val delayMs = itemsAutoRetryDelaysMs[attempts]
        itemsAutoRetryJobs[sessionKey] = activeScope.launch {
            delay(delayMs)
            val selfJob = currentCoroutineContext()[Job]
            val runNow = synchronized(hubStorageLock) {
                if (itemsAutoRetryJobs[sessionKey] === selfJob) {
                    itemsAutoRetryJobs.remove(sessionKey)
                }
                if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@synchronized false
                val load = _state.value.itemsLoadBySession[sessionKey]
                val count = itemsAutoRetryAttempts[sessionKey] ?: 0
                val needsRecovery = load != null && !load.anchored &&
                    (load.errorKind != null || load.partial) &&
                    load.errorKind != ItemsErrorKind.Unavailable
                if (!needsRecovery || load.retrying || count >= itemsAutoRetryDelaysMs.size) {
                    if (load != null && load.autoRetryPending) {
                        _state.update { current ->
                            current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to load.copy(autoRetryPending = false)))
                        }
                    }
                    return@synchronized false
                }
                itemsAutoRetryAttempts[sessionKey] = count + 1
                _state.update { current ->
                    current.copy(
                        itemsLoadBySession = current.itemsLoadBySession + (
                            sessionKey to load.copy(retrying = true, autoRetryPending = false)
                        ),
                    )
                }
                true
            }
            if (runNow) {
                loadSessionItemsFor(
                    sessionKey = sessionKey,
                    hubGen = hubGen,
                    transport = transport,
                    hubScope = hubScope,
                    activeScope = activeScope,
                    fromRetry = true,
                )
            }
        }
        return true
    }

    internal fun activeItemsAutoRetryCountForTest(): Int = synchronized(hubStorageLock) { itemsAutoRetryJobs.size }

    private data class SubscriptionWireDelta(
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val terminalTransport: HubTerminalTransport?,
        val subscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeTerminals: List<SessionKey> = emptyList(),
    )

    private fun isSessionInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val usedByAssistant = state.selectedAssistantSessionKey == sessionKey
        val usedByInspector = (state.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByReviewer = subwindowSessionKey(state) == sessionKey
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByAssistant || usedByInspector || usedByReviewer || usedByDetached
    }

    private fun isTerminalInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val inspector = state.subwindowMode as? SubwindowMode.AgentInspector
        val usedByInspector = inspector?.sessionKey == sessionKey && inspector.tab == SubwindowTab.Terminal
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByInspector || usedByDetached
    }

    private fun buildCleanupDeltaLocked(
        candidateKeys: Collection<SessionKey>,
        subscribeKey: SessionKey? = null,
    ): SubscriptionWireDelta {
        val current = _state.value
        val unsubTerms = mutableListOf<SessionKey>()
        val unsubSess = mutableListOf<SessionKey>()
        val subSess = mutableListOf<SessionKey>()
        synchronized(terminalGridsLock) {
            for (key in candidateKeys.distinct()) {
                if (!isTerminalInUseLocked(current, key) && activeTerminalSessions.remove(key)) {
                    unsubTerms += key
                }
                if (!isSessionInUseLocked(current, key)) {
                    if (subscribedSessions.remove(key)) {
                        unsubSess += key
                    }
                    itemsAutoRetryJobs.remove(key)?.cancel()
                    itemsAutoRetryAttempts.remove(key)
                    val prevLoad = _state.value.itemsLoadBySession[key]
                    if (prevLoad != null && prevLoad.autoRetryPending) {
                        _state.update { state ->
                            val cur = state.itemsLoadBySession[key] ?: return@update state
                            state.copy(itemsLoadBySession = state.itemsLoadBySession + (key to cur.copy(autoRetryPending = false)))
                        }
                    }
                }
            }
            if (subscribeKey != null) {
                subscribedSessions += subscribeKey
                subSess += subscribeKey
            }
        }
        return SubscriptionWireDelta(
            hubGen = lifecycleGen,
            connection = activeLiveConnection,
            terminalTransport = activeTerminalTransport,
            subscribeSessions = subSess,
            unsubscribeSessions = unsubSess,
            unsubscribeTerminals = unsubTerms,
        )
    }

    private fun dispatchWireDelta(delta: SubscriptionWireDelta) {
        val terminal = delta.terminalTransport
        if (terminal != null) {
            delta.unsubscribeTerminals.forEach { key ->
                unsubscribeTerminalIfUntracked(terminal, key, delta.hubGen)
            }
        }
        val conn = delta.connection
        if (conn != null) {
            delta.unsubscribeSessions.forEach { key ->
                sendSessionUnsubscribeIfUntracked(conn, key, delta.hubGen)
            }
            delta.subscribeSessions.forEach { key ->
                sendSessionSubscribeIfStillTracked(conn, key, delta.hubGen)
            }
        }
    }

    internal fun buildSessionSubscribePayload(sessionKey: SessionKey): JsonObject {
        val state = _state.value
        val anchored = state.itemsLoadBySession[sessionKey]?.anchored == true
        val highestSeq = if (anchored) state.itemsBySession[sessionKey]?.lastOrNull()?.seq else null
        return buildJsonObject {
            put("type", "subscribe")
            put("machine_id", sessionKey.machineId)
            put("session_id", sessionKey.sessionId)
            if (highestSeq != null && highestSeq > 0L) {
                put("since_seq", highestSeq)
            }
        }
    }

    private fun sendSessionSubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(buildSessionSubscribePayload(sessionKey))
    }

    private fun sendSessionUnsubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(
            buildJsonObject {
                put("type", "unsubscribe")
                put("machine_id", sessionKey.machineId)
                put("session_id", sessionKey.sessionId)
            },
        )
    }

    /**
     * Lock-free wire dispatch with double-checked reconciliation: checks connection + [isTracked] == [wantTracked]
     * under locks, executes [perform] off-lock, then re-checks atomically and runs [compensate] if tracking flipped
     * while the connection stayed live.
     */
    private inline fun <T> reconcileWireAction(
        isSameConn: () -> Boolean,
        isTracked: () -> Boolean,
        wantTracked: Boolean,
        perform: () -> T,
        compensate: () -> Unit,
        fallback: T,
    ): T {
        val okBefore = synchronized(hubStorageLock) {
            isSameConn() && synchronized(terminalGridsLock) { isTracked() == wantTracked }
        }
        if (!okBefore) return fallback
        val result = perform()
        val flipped = synchronized(hubStorageLock) {
            isSameConn() && synchronized(terminalGridsLock) { isTracked() != wantTracked }
        }
        if (flipped) {
            compensate()
            return fallback
        }
        return result
    }

    private fun sendSessionSubscribeIfStillTracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = true,
        perform = { sendSessionSubscribe(connection, sessionKey) },
        compensate = { sendSessionUnsubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    private fun sendSessionUnsubscribeIfUntracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = false,
        perform = { sendSessionUnsubscribe(connection, sessionKey) },
        compensate = { sendSessionSubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    private fun subscribeTerminalIfStillTracked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
    ): Boolean = reconcileWireAction(
        isSameConn = {
            lifecycleGen == hubGen &&
                (connection == null || activeLiveConnection === connection) &&
                activeTerminalTransport === terminalTransport
        },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = true,
        perform = {
            terminalTransport.subscribe(
                key = sessionKey,
                epoch = null,
                after = 0,
                size = synchronized(terminalGridsLock) { terminalSizeForLocked(sessionKey) },
                takeover = false,
            )
        },
        compensate = { terminalTransport.unsubscribe(sessionKey) },
        fallback = false,
    )

    private fun unsubscribeTerminalIfUntracked(
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeTerminalTransport === terminalTransport },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = false,
        perform = { terminalTransport.unsubscribe(sessionKey) },
        compensate = {
            terminalTransport.subscribe(
                key = sessionKey,
                epoch = null,
                after = 0,
                size = synchronized(terminalGridsLock) { terminalSizeForLocked(sessionKey) },
                takeover = false,
            )
        },
        fallback = Unit,
    )

    private fun updatePendingInteraction(
        interactionId: String,
        replacement: Interaction? = null,
        fallbackSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedHubScope: HubScope? = null,
        chatTransport: ChatTransport? = null,
        childScope: CoroutineScope? = null,
        reloadResolvedSession: Boolean = false,
    ) {
        var keyToLoadNext: SessionKey? = null
        var keyToReloadResolved: SessionKey? = null
        var reviewKeyToRefresh: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (expectedHubScope != null && activeHubScope !== expectedHubScope) return
            var removedSessionKey: SessionKey? = null
            var previousSubwindowKey: SessionKey? = null
            var nextSubwindowKey: SessionKey? = null
            var reviewerAdvanced = false
            _state.update { current ->
                val removed = current.pendingInteractions.firstOrNull { it.id == interactionId }
                removedSessionKey = removed?.sessionKey
                val reviewAffectedKey = when {
                    replacement?.isSessionReview == true -> replacement.sessionKey
                    removed?.isSessionReview == true -> removed.sessionKey
                    else -> null
                }
                if (reviewAffectedKey != null && current.sessionReviews[reviewAffectedKey]?.status?.running == true) {
                    reviewKeyToRefresh = reviewAffectedKey
                }
                previousSubwindowKey = subwindowSessionKey(current)
                val remaining = current.pendingInteractions.filterNot { it.id == interactionId }
                val pending = if (replacement == null) remaining else remaining + replacement
                val updated = current.withPendingInteractions(pending)
                nextSubwindowKey = subwindowSessionKey(updated)
                reviewerAdvanced = current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                    (updated.subwindowMode != current.subwindowMode || previousSubwindowKey != nextSubwindowKey)
                updated
            }
            val departedKeys = buildSet {
                removedSessionKey?.let(::add)
                fallbackSessionKey?.let(::add)
                previousSubwindowKey?.let(::add)
            }
            val nextKey = nextSubwindowKey
            val subscribeNext = if (reviewerAdvanced && nextKey != null && nextKey != previousSubwindowKey) nextKey else null
            keyToLoadNext = subscribeNext
            val computedDelta = buildCleanupDeltaLocked(
                candidateKeys = departedKeys,
                subscribeKey = subscribeNext,
            )
            val resolvedKey = removedSessionKey ?: fallbackSessionKey
            if (reloadResolvedSession && resolvedKey != null && resolvedKey != subscribeNext) {
                val stillRelevant = synchronized(terminalGridsLock) {
                    isSessionInUseLocked(_state.value, resolvedKey)
                }
                if (stillRelevant) {
                    keyToReloadResolved = resolvedKey
                }
            }
            computedDelta
        }
        dispatchWireDelta(delta)
        keyToLoadNext?.let { nextKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(nextKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(nextKey)
            }
        }
        keyToReloadResolved?.let { resolvedKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(resolvedKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(resolvedKey)
            }
        }
        reviewKeyToRefresh?.let(::refreshSessionReview)
    }

    private fun ensureTerminalPreview(sessionKey: SessionKey) {
        val hubGen: Long
        val liveTerminal: HubTerminalTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            liveTerminal = activeTerminalTransport
            hubScope = activeHubScope
            activeScope = hubCoroutineScope ?: scope
            if (liveTerminal != null) {
                val current = _state.value
                synchronized(terminalGridsLock) {
                    val terminalExpected = isTerminalInUseLocked(current, sessionKey) ||
                        current.poppedAgentWindowKey == sessionKey
                    if (!terminalExpected) return
                    activeTerminalSessions += sessionKey
                }
            }
        }
        if (liveTerminal != null) {
            activeScope.launch {
                runCatching { liveTerminal.screen(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                }.onSuccess { screen ->
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@onSuccess
                        val snapshot = synchronized(terminalGridsLock) {
                            if (sessionKey !in activeTerminalSessions) return@onSuccess
                            val grid = terminalGrids.getOrPut(sessionKey) { ScrollbackGrid() }
                            val size = terminalSizeForLocked(sessionKey)
                            grid.apply(
                                full = true,
                                cols = size.cols,
                                rows = size.rows,
                                bytes = screen.text.toByteArray(),
                                keep = false,
                            )
                            buildTerminalSnapshotLocked(grid, isLive = true)
                        }
                        publishTerminalSnapshot(sessionKey, snapshot)
                    }
                }
                val subscribed = subscribeTerminalIfStillTracked(
                    hubGen = hubGen,
                    connection = null,
                    terminalTransport = liveTerminal,
                    sessionKey = sessionKey,
                )
                if (!subscribed) {
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                        // Keep genuine captured text readable after a stream ends.
                        _state.update { current ->
                            val snapshot = current.terminalSnapshots[sessionKey] ?: return@update current
                            current.copy(terminalSnapshots = current.terminalSnapshots + (sessionKey to snapshot.copy(isLive = false)))
                        }
                    }
                }
            }
            return
        }
        if (_state.value.workspaceMode != WorkspaceMode.Demo) return
        val snapshot = synchronized(terminalGridsLock) {
            val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
            buildTerminalSnapshotLocked(grid, isLive = false)
        }
        publishTerminalSnapshot(sessionKey, snapshot)
    }

    private fun createDemoTerminalGrid(
        sessionKey: SessionKey,
        size: TerminalSize = terminalSizeForLocked(sessionKey),
    ): ScrollbackGrid {
        val session = _state.value.sessions.firstOrNull { it.key == sessionKey }
        val title = session?.displayTitle ?: sessionKey.sessionId
        val machine = _state.value.machines.firstOrNull { it.id == sessionKey.machineId }?.displayName
            ?: sessionKey.machineId
        val sample = buildString {
            append("persona-node · ").append(machine).append(" · ").append(title).append("\r\n")
            append("------------------------------------------------------------\r\n")
            append("$ git status -sb\r\n")
            append("## main...origin/main\r\n")
            append("$ ./gradlew :spacepro:testDebugUnitTest\r\n")
            append("BUILD SUCCESSFUL in 4s\r\n")
            append("agent> Waiting for approval in Spatial Subwindow...\r\n")
            append("$ ")
        }
        return ScrollbackGrid().apply {
            apply(
                full = true,
                cols = size.cols,
                rows = size.rows,
                bytes = sample.toByteArray(),
                keep = false,
            )
        }
    }

    internal fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) {
        val key = SessionKey(event.machineId, event.sessionId)
        if (event.streamEnded) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
                _state.update { current ->
                    val prev = current.terminalSnapshots[key]
                    val updated = if (prev != null) {
                        current.terminalSnapshots + (key to prev.copy(isLive = false))
                    } else {
                        current.terminalSnapshots
                    }
                    current.copy(
                        terminalSnapshots = updated,
                        bannerNotice = event.error?.takeIf(String::isNotBlank) ?: current.bannerNotice,
                    )
                }
            }
            return
        }
        val bytes = event.frameBytes ?: return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            val snapshot = synchronized(terminalGridsLock) {
                val grid = terminalGrids.getOrPut(key) { ScrollbackGrid() }
                val cols = (if (event.cols > 0) event.cols else (grid.cols.takeIf { it > 0 } ?: terminalSizeForLocked(key).cols)).coerceIn(1, MAX_TERMINAL_DIM)
                val rows = (if (event.rows > 0) event.rows else (grid.rows.takeIf { it > 0 } ?: terminalSizeForLocked(key).rows)).coerceIn(1, MAX_TERMINAL_DIM)
                grid.apply(
                    full = event.full,
                    cols = cols,
                    rows = rows,
                    bytes = bytes,
                    keep = !event.full,
                )
                buildTerminalSnapshotLocked(grid, isLive = true)
            }
            publishTerminalSnapshot(key, snapshot)
        }
    }

    private fun buildTerminalSnapshotLocked(grid: ScrollbackGrid, isLive: Boolean): TerminalSnapshot {
        val shown = TerminalText.shownRows(grid.screen, grid.cursor?.row)
        val plain = TerminalText.readable(TerminalText.plain(grid.screen.take(shown)))
        return TerminalSnapshot(
            cols = grid.cols,
            rows = grid.rows,
            lines = plain.lines(),
            isLive = isLive,
        )
    }

    private fun publishTerminalSnapshot(sessionKey: SessionKey, snapshot: TerminalSnapshot) {
        _state.update { current ->
            current.copy(terminalSnapshots = current.terminalSnapshots + (sessionKey to snapshot))
        }
    }

    private fun createHubCoroutineScopeLocked(): CoroutineScope {
        hubJob?.cancel()
        val childJob = SupervisorJob(scope.coroutineContext[Job])
        val childScope = CoroutineScope(scope.coroutineContext + childJob)
        hubJob = childJob
        hubCoroutineScope = childScope
        return childScope
    }

    /**
     * Resolves authenticated WebView access for the active live Hub.
     * When paired over local loopback with a self-signed TLS port (`https://127.0.0.1:18662`) and an allowed
     * loopback HTTP endpoint (`http://127.0.0.1:18660`) is present, prefers loopback HTTP for WebView so
     * embedded web UI WebSockets (`ws://127.0.0.1:18660/api/v1/ws`) work without self-signed WSS failures.
     */
    private fun resolveHubWebAccessLocked(): HubWebAccess? {
        val token = activeToken?.takeIf(String::isNotBlank) ?: return null
        val liveUrl = activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl ?: return null
        return resolveHubWebAccess(
            liveUrl = liveUrl,
            allAllowedUrls = (listOfNotNull(activeHubUrl) + activeCandidates).distinct(),
            token = token,
            fingerprint = activeFingerprint,
            systemOrigins = activeSystemOrigins,
        )
    }

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>,
    )

    private fun connectLiveHubLocked(
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
        landOnAssistant: Boolean = false,
    ): LiveHubActivation? {
        val allowedUrls = filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_hub_endpoint")) }
            return null
        }
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(cancelPairing = false)
        val hubGen = lifecycleGen
        val childScope = createHubCoroutineScopeLocked()
        val hubScope = HubScope(hubId, UUID.randomUUID().toString())
        val endpoints = allowedUrls.map { Endpoint(it, if (PairingInputParser.isLoopbackUrl(it)) "lan" else "manual") }
        val config = HubConnectionConfig(
            hubId = hubId,
            fingerprint = fingerprint,
            token = token,
            endpoints = endpoints,
            version = BuildConfig.VERSION_NAME,
            systemOrigins = systemOrigins,
            deviceId = deviceId,
            tunnels = sshTunnel.tunnelsFor(hubId, activeAddress),
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = HubNetwork(id = "spacepro", available = true),
            onReady = { conn ->
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = conn,
                    hubScope = hubScope,
                    childScope = childScope,
                    chatTransport = chatTransport,
                    messageTransport = messageTransport,
                    terminalTransport = terminalTransport,
                    inboxTransport = inboxTransport,
                )
            },
            connectOnCreation = false,
            ways = sshTunnel.ways,
        )
        chatTransport = HubChatTransport(connection)
        messageTransport = HttpMessageTransport(hubScope, connection, childScope)
        terminalTransport = HubTerminalTransport(connection)
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { isCurrentLiveConnection(hubGen, connection) }
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        // The public constructor brings the 10-minute file timeouts, `upload_attachment` gating and the single
        // `unknown dest` retry with it. Sending still goes through [messageTransport]; this only uploads photos.
        val composerService = HttpChatComposerService(
            hubScope,
            messageTransport,
            connection,
            token,
            onRetryDelivery = { _, _, _, _ -> },
            // The connection itself records an expired pairing and the Settings connection row reports it.
            onPairingExpired = {},
            isCurrent = { activeHubScope === hubScope },
        )

        activeLiveConnection = connection
        activeChatTransport = chatTransport
        activeMessageTransport = messageTransport
        activeComposerService = composerService
        activeImageLimits = { connection.imageLimits.value }
        activeTerminalTransport = terminalTransport
        activeInboxTransport = inboxTransport
        activeTasksApi = tasksApi
        activeReviewApi = HttpReviewApi(connection) { isCurrentLiveConnection(hubGen, connection) }
        activeExtensionManagement = extensionMgmt
        activeHubScope = hubScope
        activeHubId = hubId
        activeHubUrl = activeAddress
        activeCandidates = allowedUrls.drop(1)
        activeToken = token
        activeFingerprint = fingerprint
        activeSystemOrigins = systemOrigins

        val initialWebAccess = resolveHubWebAccessLocked()

        _state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                spatialAppearance = current.spatialAppearance,
                sidebarCollapsed = current.sidebarCollapsed,
                overviewWindowOpen = current.overviewWindowOpen,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
                remoteScreenCredentials = RemoteScreenTargets.credentialsFor(activeAddress, token, fingerprint, systemOrigins),
            )
        }

        attachHubCollectorsLocked(
            connection = connection,
            hubGen = hubGen,
            activeScope = childScope,
            chatTransport = chatTransport,
            hubScope = hubScope,
        )
        connectionStateJob?.cancel()
        connectionStateJob = childScope.launch {
            connection.state.collect { connState ->
                var reviewsToRefresh = emptyList<SessionKey>()
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        if (connState == ConnectionState.Online) {
                            reviewsToRefresh = current.sessionReviews.entries
                                .filter { (_, st) -> st.status?.running == true || st.error != null || st.pickerOpen }
                                .map { it.key }
                        }
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(liveUrl, token, fingerprint, systemOrigins),
                        )
                    }
                }
                reviewsToRefresh.forEach(::refreshSessionReview)
            }
        }
        featureStateJob?.cancel()
        featureStateJob = childScope.launch {
            connection.serverFeatures.collect { features ->
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    _state.update { it.copy(hubFeatures = features) }
                }
            }
        }
        tunnelStatusJob?.cancel()
        tunnelStatusJob = childScope.launch {
            combine(connection.state, connection.tunnel) { connState, tunnel -> (connState == ConnectionState.Online) to (tunnel != null) }
                .collect { (online, routed) ->
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                        sshTunnel.show(hubId, online, routed)
                    }
                }
        }
        sshTunnel.show(hubId)
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url ?: return@collect
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = url),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(url, token, fingerprint, systemOrigins),
                        )
                    }
                }
            }
        }
        return LiveHubActivation(
            generation = hubGen,
            connection = connection,
            previousResources = previousResources,
        )
    }

    private data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val departedSubscriptions: SubscriptionWireDelta?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
    )

    private fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
    ): SnapshotReconcileResult {
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: _state.value.mainAssistantSessionId
        val initialAssistant = sessions?.firstOrNull { it.assistant && it.sessionId == effectiveMainId }
            ?: sessions?.firstOrNull { it.assistant }
        _state.update { current ->
            val selected = current.selectedAssistantSessionKey ?: initialAssistant?.key
            newlySelectedAssistant = selected.takeIf { current.selectedAssistantSessionKey == null }
            val refreshed = current.copy(
                machines = machines ?: current.machines,
                sessions = sessions ?: current.sessions,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: current.mainAssistantSessionId,
                selectedAssistantSessionKey = selected,
            )
            val updated = if (interactions == null) refreshed else refreshed.withPendingInteractions(interactions)
            val previousKey = subwindowSessionKey(current)
            nextReviewerKey = subwindowSessionKey(updated)
            reviewerChanged = interactions != null && current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                (updated.subwindowMode != current.subwindowMode || previousKey != nextReviewerKey)
            departedReviewerKey = previousKey?.takeIf { reviewerChanged && it != nextReviewerKey }
            updated
        }
        val departed = departedReviewerKey?.let { buildCleanupDeltaLocked(listOf(it)) }
        val subPair = synchronized(terminalGridsLock) {
            newlySelectedAssistant?.let { subscribedSessions += it }
            if (reviewerChanged) {
                nextReviewerKey?.let { subscribedSessions += it }
            }
            subscribedSessions.toList() to activeTerminalSessions.toList()
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            departedSubscriptions = departed,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
        )
    }

    private suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: HubTerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) {
        if (!isCurrentLiveConnection(hubGen, connection)) return
        // Parallel snapshot hydration cuts reconnect latency up to 4x vs sequential fetches.
        val (machines, sessions, interactions, assistantInfo) = coroutineScope {
            val m = async { runCatching { chatTransport.machines() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val s = async { runCatching { chatTransport.sessions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val i = async { runCatching { chatTransport.interactions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val a = async { runCatching { inboxTransport.assistant() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            Quadruple(m.await(), s.await(), i.await(), a.await())
        }
        val mainAssistantId: String? = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
        val dictationSettings: HubDictationSettings? = assistantInfo?.let(::parseHubDictationSettings)
        val reconciled = synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            if (dictationSettings != null) {
                _state.update { it.copy(dictationSettings = dictationSettings) }
            }
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
        if (!isCurrentLiveConnection(hubGen, connection)) return
        messageTransport.onReady()
        reconciled.departedSubscriptions?.let(::dispatchWireDelta)
        reconciled.newlySelectedAssistant?.let { key ->
            loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        // Re-subscribe only sessions/terminals still tracked under hubStorageLock -> terminalGridsLock.
        val alreadyLoading = buildSet {
            reconciled.newlySelectedAssistant?.let(::add)
            if (reconciled.reviewerChanged) reconciled.nextReviewerKey?.let(::add)
        }
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            sendSessionSubscribeIfStillTracked(connection, key, hubGen)
            val needsReconnectRecovery = synchronized(hubStorageLock) {
                lifecycleGen == hubGen && activeHubScope === hubScope &&
                    key !in alreadyLoading &&
                    _state.value.itemsLoadBySession[key]?.anchored != true &&
                    _state.value.itemsLoadBySession[key]?.errorKind != ItemsErrorKind.Unavailable
            }
            if (needsReconnectRecovery) {
                loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
            )
        }
        refreshHubParityFor(hubGen, connection, childScope)
    }

    private fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        val inbox: HttpInboxAssistantTransport?
        val tasks: HttpTasksApi?
        val extMgmt: HttpExtensionManagement?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            paritySyncJob?.cancel()
            inbox = activeInboxTransport
            tasks = activeTasksApi
            extMgmt = activeExtensionManagement
            token = activeToken
            baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrl
            _state.update { it.copy(hubParity = it.hubParity.copy(loading = true)) }
        }

        val job = childScope.launch(Dispatchers.IO) {
            coroutineScope {
                val inboxDeferred = async {
                    if (inbox == null) null
                    else runCatching { parseInboxItems(inbox.inbox("0", InboxFolded.Include)) }.getOrNull()
                }
                val todosDeferred = async {
                    if (tasks == null) null
                    else runCatching { tasks.todos() }.getOrNull()
                }
                val usageDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        val assistantMgmt = HttpAssistantManagement(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        )
                        summarizeTokenUsage(assistantMgmt.usageDays(30).days, 0)
                    }.getOrNull()
                }
                val extensionsDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.listing().extensions }.getOrNull()
                }
                val loadsDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        HttpMachineMetricsApi(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        ).dashboard().machines.mapNotNull { m -> m.latest?.let { m.machineId to it } }.toMap()
                    }.getOrNull()
                }

                val inboxItems = inboxDeferred.await()
                val todos = todosDeferred.await()
                val usage = usageDeferred.await()
                val extensions = extensionsDeferred.await()
                val loads = loadsDeferred.await()

                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@coroutineScope
                    _state.update { current ->
                        val prev = current.hubParity
                        current.copy(
                            hubParity = HubParitySnapshot(
                                inboxItems = inboxItems ?: prev.inboxItems,
                                todos = todos ?: prev.todos,
                                directions = prev.directions,
                                tokenUsage = usage ?: prev.tokenUsage,
                                extensions = extensions ?: prev.extensions,
                                machineLoads = loads ?: prev.machineLoads,
                                loading = false,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == hubGen && activeLiveConnection === connection) {
                paritySyncJob = job
            } else {
                job.cancel()
            }
        }
    }

    private fun attachHubCollectorsLocked(
        connection: HubConnection,
        hubGen: Long,
        activeScope: CoroutineScope,
        chatTransport: ChatTransport,
        hubScope: HubScope,
    ) {
        eventCollectorJob?.cancel()
        eventCollectorJob = activeScope.launch {
            connection.events.collect { event ->
                if (!isCurrentHubGen(hubGen)) return@collect
                when (event) {
                    is MachinesEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { it.copy(machines = event.machines) }
                    }
                    is SessionsEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        _state.update { current ->
                            val others = current.sessions.filterNot { it.machineId == event.machineId }
                            current.copy(sessions = others + event.sessions)
                        }
                    }
                    is ItemsEvent -> synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen) return@collect
                        val key = SessionKey(event.machineId, event.sessionId)
                        val authoritativeBacklog = event.backlog && !event.fallback
                        if (authoritativeBacklog) {
                            itemsAutoRetryJobs.remove(key)?.cancel()
                            itemsAutoRetryAttempts.remove(key)
                        }
                        _state.update { current ->
                            val merged = mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                            val nextLoads = if (authoritativeBacklog) {
                                current.itemsLoadBySession + (
                                    key to SessionItemsLoadState(
                                        anchored = true,
                                        partial = false,
                                        errorKind = null,
                                        errorMessage = null,
                                        retrying = false,
                                        autoRetryPending = false,
                                    )
                                )
                            } else {
                                // Incremental WS push must NEVER clear an unanchored `/items` error or mark anchored.
                                current.itemsLoadBySession
                            }
                            current.copy(
                                itemsBySession = current.itemsBySession + (key to merged),
                                itemsLoadBySession = nextLoads,
                            )
                        }
                    }
                    is InteractionEvent -> updatePendingInteraction(
                        interactionId = event.interaction.id,
                        replacement = event.interaction,
                        expectedHubGen = hubGen,
                        expectedHubScope = hubScope,
                        chatTransport = chatTransport,
                        childScope = activeScope,
                    )
                    is InteractionResolvedEvent -> updatePendingInteraction(
                        interactionId = event.id,
                        expectedHubGen = hubGen,
                        expectedHubScope = hubScope,
                        chatTransport = chatTransport,
                        childScope = activeScope,
                        reloadResolvedSession = false,
                    )
                    is TerminalEvent -> applyTerminalEvent(event, expectedHubGen = hubGen)
                    else -> Unit
                }
            }
        }
    }

    private fun teardownActiveHubLocked(cancelPairing: Boolean = true): Pair<DemoHub?, OkHttpHubConnection?> {
        pendingExternalPairing = null
        lifecycleGen += 1
        if (cancelPairing) pairing.cancel()
        localProbeJob?.cancel()
        localProbeJob = null
        paritySyncJob?.cancel()
        paritySyncJob = null
        eventCollectorJob?.cancel()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        routeStateJob?.cancel()
        featureStateJob?.cancel()
        tunnelStatusJob?.cancel()
        hubJob?.cancel()
        tunnelStatusJob = null
        sshTunnel.show(null)
        eventCollectorJob = null
        noticeCollectorJob = null
        connectionStateJob = null
        routeStateJob = null
        featureStateJob = null
        hubJob = null
        hubCoroutineScope = null
        val previousDemo = activeDemoHub
        activeDemoHub = null
        // The rebuilt workspace starts with an empty composer: drop the photos this one was holding or sending.
        (_state.value.pendingPhotos.values.flatten() + _state.value.sendingPhotos.values.flatten()).forEach(::deleteLocalPhoto)
        val previousLive = activeLiveConnection
        activeLiveConnection = null
        activeChatTransport = null
        activeMessageTransport = null
        activeComposerService = null
        activeImageLimits = { ImageLimitsTable.Standard }
        activeTerminalTransport = null
        activeInboxTransport = null
        activeTasksApi = null
        activeReviewApi = null
        reviewLoadJobs.values.forEach { it.cancel() }
        reviewLoadJobs.clear()
        reviewLoadSeq.clear()
        reviewStartingKeys.clear()
        resolvingInteractionCounts.clear()
        activeExtensionManagement = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        itemsAutoRetryJobs.values.forEach { it.cancel() }
        itemsAutoRetryJobs.clear()
        itemsAutoRetryAttempts.clear()
        appliedResolveReceiptSeq = ++nextResolveReceiptSeq
        _state.update {
            it.copy(
                approvalReceipt = null,
                hubFeatures = emptySet(),
                sessionReviews = emptyMap(),
                resolvingInteractionIds = emptySet(),
            )
        }
        synchronized(terminalGridsLock) {
            terminalGrids.clear()
            terminalViewports.clear()
            terminalViewportArbiter.clear()
            demoTerminalLines.clear()
            subscribedSessions.clear()
            activeTerminalSessions.clear()
            retryOpIds.clear()
        }
        return previousDemo to previousLive
    }

    private fun persistPairedHub(
        context: Context,
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
    ): Boolean = SecureHubStore.save(
        context,
        SecureHubStore.StoredHub(
            hubId = hubId,
            address = address,
            token = token,
            fingerprint = fingerprint,
            deviceId = deviceId,
            candidates = candidates,
            systemOrigins = systemOrigins,
        ),
    )

    private fun clearPersistedHub(context: Context) {
        SecureHubStore.clear(context)
    }

    private fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(hubStorageLock) {
            if (activeLiveConnection != null || activeDemoHub != null || pairing.hasAttempt) return activeLiveConnection != null
            val stored = SecureHubStore.load(context) ?: return false
            connectLiveHubLocked(
                hubId = stored.hubId,
                address = stored.address,
                token = stored.token,
                fingerprint = stored.fingerprint,
                deviceId = stored.deviceId,
                candidates = stored.candidates,
                systemOrigins = stored.systemOrigins,
            ) ?: return false
        }
        cancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
        return true
    }

    internal fun activeTerminalSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { activeTerminalSessions.toSet() }

    internal fun subscribedSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { subscribedSessions.toSet() }

    internal fun currentLifecycleGenForTest(): Long =
        synchronized(hubStorageLock) { lifecycleGen }

    internal fun seedTestStateForTest(
        state: SpatialUiState,
        subscribed: Set<SessionKey> = emptySet(),
        activeTerminals: Set<SessionKey> = emptySet(),
    ) {
        synchronized(hubStorageLock) {
            _state.value = state
            synchronized(terminalGridsLock) {
                subscribedSessions.clear()
                subscribedSessions += subscribed
                activeTerminalSessions.clear()
                activeTerminalSessions += activeTerminals
            }
        }
    }

    internal fun simulateInlineDictationForTest(sessionKey: SessionKey, baseDraft: String, voice: VoiceOrbState) {
        synchronized(dictationLock) {
            dictationBaseDraft = baseDraft
            dictationSendAfterStop = false
            dictationHandedOffToIme = false
        }
        _state.update {
            it.copy(
                activeDictationSessionKey = sessionKey,
                drafts = it.drafts + (sessionKey to baseDraft),
            )
        }
        voiceEngine.seedListeningStateForTest(voice)
    }

    internal fun applyInteractionResolvedForTest(interactionId: String) {
        updatePendingInteraction(interactionId = interactionId)
    }

    internal fun reconcileLiveSnapshotForTest(
        machines: List<Machine>? = null,
        sessions: List<Session>? = null,
        interactions: List<Interaction>? = null,
        mainAssistantId: String? = null,
    ) {
        synchronized(hubStorageLock) {
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
    }

    companion object {
        private const val MAX_TERMINAL_DIM = 1000
        /** How long a photo upload waits for the connection to catch up after the camera (the phone waits as long). */
        private const val UPLOAD_READY_WAIT_MILLIS = 15_000L
        /** How old a capture file must be before the start-up sweep may delete it. */
        private const val CAPTURE_SWEEP_GRACE_MILLIS = 10 * 60 * 1000L
        const val DEFAULT_LOCAL_HUB_URL = "http://127.0.0.1:18660"
        /** Pairing's stage while it goes through the SSH tunnel. */
        internal const val SSH_TUNNEL_STAGE = "ssh_tunnel"
        /** Pairing failed in the SSH tunnel; [localizedPairingError] points at the tunnel's section. */
        internal const val SSH_TUNNEL_FAILED = "ssh_tunnel_failed"
        val shared: SpatialAppController = SpatialAppController()

        /**
         * O(k) fast-path incremental merge when [incoming] items strictly append after [existing] with unique IDs
         * (the 99% streaming WS case); falls back to full dedupe+sort for out-of-order or updated items.
         */
        internal fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> {
            if (incoming.isEmpty()) return existing
            if (existing.isEmpty()) {
                return if (incoming.size == 1) incoming else incoming.associateBy { it.id }.values.sortedBy { it.seq }
            }
            val lastExistingSeq = existing.last().seq
            var existingSorted = true
            for (i in 1 until existing.size) {
                if (existing[i].seq < existing[i - 1].seq) {
                    existingSorted = false
                    break
                }
            }
            if (existingSorted) {
                var strictlyAfter = true
                var prevSeq = lastExistingSeq
                for (item in incoming) {
                    if (item.seq <= prevSeq) {
                        strictlyAfter = false
                        break
                    }
                    prevSeq = item.seq
                }
                if (strictlyAfter) {
                    // Verify incoming has distinct IDs internally AND no ID collision against existing (O(k)).
                    val incomingDistinct = when (incoming.size) {
                        1 -> true
                        2 -> incoming[0].id != incoming[1].id
                        else -> {
                            val seen = HashSet<String>(incoming.size)
                            incoming.all { seen.add(it.id) }
                        }
                    }
                    if (incomingDistinct) {
                        val existingIds = if (existing.size <= 32) null else HashSet<String>(existing.size).apply { existing.forEach { add(it.id) } }
                        val noCollision = incoming.all { inc ->
                            if (existingIds != null) inc.id !in existingIds else existing.none { it.id == inc.id }
                        }
                        if (noCollision) {
                            return ArrayList<Item>(existing.size + incoming.size).apply {
                                addAll(existing)
                                addAll(incoming)
                            }
                        }
                    }
                }
            }
            return (existing + incoming)
                .associateBy { it.id }
                .values
                .sortedBy { it.seq }
        }

        internal fun parseHubDictationSettings(assistantJson: JsonObject): HubDictationSettings {
            val rawMode = (assistantJson["dictation_transcription_mode"] as? JsonPrimitive)?.contentOrNull?.trim()?.lowercase().orEmpty()
            val mode = if (rawMode in setOf("auto", "hub", "device")) rawMode else "auto"
            val ready = (assistantJson["dictation_transcription_ready"] as? JsonPrimitive)?.booleanOrNull == true
            return HubDictationSettings(mode = mode, ready = ready)
        }

        private data class Quadruple<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

        internal fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
            (listOf(address) + candidates)
                .mapNotNull(PairingInputParser::normalizeConnectionUrl)
                .distinctBy(::endpointKey)

        internal fun pairedHubUrls(paired: PairedHub, previous: SecureHubStore.StoredHub?, loopback: Boolean): List<String> {
            val saved = previous?.takeIf { it.hubId == paired.hubId }
            val urls = filterAllowedHubUrls(paired.address, paired.candidates + listOfNotNull(saved?.address) + saved?.candidates.orEmpty())
            return if (loopback) prioritizeLoopbackUrls(urls) else urls
        }

        /** Keeps loopback endpoints ahead of LAN/remote fallbacks when paired over wireless adb reverse. */
        internal fun prioritizeLoopbackUrls(urls: List<String>): List<String> {
            val allowed = urls
                .mapNotNull(PairingInputParser::normalizeConnectionUrl)
                .distinctBy(::endpointKey)
            val loopback = allowed.filter(PairingInputParser::isLoopbackUrl)
            val others = allowed.filterNot(PairingInputParser::isLoopbackUrl)
            return (loopback + others).distinct()
        }

        /**
         * Selects the safest functional WebView endpoint for the active Hub.
         * Prefers loopback HTTP (`http://127.0.0.1:18660`) over self-signed loopback HTTPS (`https://127.0.0.1:18662`)
         * when paired with loopback so Android WebView WebSockets (`ws://`) connect without self-signed cert blocks.
         */
        internal fun resolveHubWebAccess(
            liveUrl: String,
            allAllowedUrls: List<String>,
            token: String,
            fingerprint: String?,
            systemOrigins: Set<String>,
        ): HubWebAccess? {
            if (token.isBlank()) return null
            val normalizedLive = PairingInputParser.normalizeUrl(liveUrl)
                ?.takeIf(HubScreenPage::isAllowedHubUrl)
                ?: return null
            val liveSystemTrusted = fingerprint == null ||
                (HubScreenPage.originKey(normalizedLive)?.let { it in systemOrigins } == true)
            val loopbackHttp = allAllowedUrls
                .mapNotNull(PairingInputParser::normalizeUrl)
                .firstOrNull { url ->
                    url.startsWith("http://", ignoreCase = true) && PairingInputParser.isLoopbackUrl(url)
                }
            if (
                loopbackHttp != null &&
                PairingInputParser.isLoopbackUrl(normalizedLive) &&
                normalizedLive.startsWith("https://", ignoreCase = true) &&
                !liveSystemTrusted
            ) {
                return HubWebAccess(
                    hubUrl = loopbackHttp,
                    bearerToken = token,
                    hubFingerprint = null,
                    systemTrusted = true,
                    loopbackPreferred = true,
                )
            }
            return HubWebAccess(
                hubUrl = normalizedLive,
                bearerToken = token,
                hubFingerprint = fingerprint,
                systemTrusted = liveSystemTrusted,
                loopbackPreferred = PairingInputParser.isLoopbackUrl(normalizedLive),
            )
        }

        /**
         * Builds an authenticated Hub web URL for embedded full-parity views, placing the bearer token strictly
         * in the URL fragment (`#token=...`) so `web/src/lib/auth.ts` `takeToken()` consumes and strips it cleanly.
         */
        fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? {
            if (access.bearerToken.isBlank()) return null
            val base = PairingInputParser.normalizeUrl(access.hubUrl)
                ?.takeIf(HubScreenPage::isAllowedHubUrl)
                ?.trimEnd('/')
                ?: return null
            // Only the app's own workspace entries receive the sign-in fragment.
            val destination = HubWebDestination.entries.firstOrNull { it.routePath == path } ?: return null
            val baseUri = runCatching { java.net.URI(base) }.getOrNull() ?: return null
            if (baseUri.rawQuery != null || baseUri.rawFragment != null) return null
            val target = base + destination.routePath
            if (!HubScreenPage.isSameHubOrigin(target, base)) return null
            val encodedToken = URLEncoder.encode(access.bearerToken, StandardCharsets.UTF_8.name())
            return "$target#token=$encodedToken"
        }

        internal fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState {
            val root = runCatching { JsonCodec.parseToJsonElement(bodyText).jsonObject }.getOrNull()
                ?: return LocalHubProbeState(probing = false, detected = false, endpoint = endpoint, lastError = "invalid_json")
            val ok = (root["ok"] as? JsonPrimitive)?.booleanOrNull ?: true
            val hubId = (root["hub_id"] as? JsonPrimitive)?.contentOrNull
                ?: (root["id"] as? JsonPrimitive)?.contentOrNull
            val hubName = (root["hub_name"] as? JsonPrimitive)?.contentOrNull
            val version = (root["version"] as? JsonPrimitive)?.contentOrNull
            val tlsPort = (root["tls_port"] as? JsonPrimitive)?.intOrNull
            val fp = (root["fp"] as? JsonPrimitive)?.contentOrNull
            val detected = ok && (!hubId.isNullOrBlank() || !version.isNullOrBlank())
            return LocalHubProbeState(
                probing = false,
                detected = detected,
                endpoint = endpoint,
                hubId = hubId,
                hubName = hubName,
                version = version,
                tlsPort = tlsPort,
                fingerprint = fp,
                lastError = if (detected) null else "unhealthy",
            )
        }

        internal fun parseInboxItems(root: JsonObject): List<InboxItemSummary> {
            val array = (root["items"] as? JsonArray) ?: return emptyList()
            return array.mapNotNull { elem ->
                val obj = elem as? JsonObject ?: return@mapNotNull null
                val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
                    ?: return@mapNotNull null
                val title = (obj["title"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["subject"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["chat_name"] as? JsonPrimitive)?.contentOrNull
                    ?: id
                val preview = (obj["summary"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["preview"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["snippet"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["text"] as? JsonPrimitive)?.contentOrNull
                    ?: ""
                val source = (obj["source"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["channel"] as? JsonPrimitive)?.contentOrNull
                    ?: "inbox"
                val sender = (obj["sender"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["from"] as? JsonPrimitive)?.contentOrNull
                val updatedAt = (obj["updated_at"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["ts"] as? JsonPrimitive)?.contentOrNull
                val event = persona.core.contracts.inboxEventFields(obj)
                val doneAt = (obj["done_at"] as? JsonPrimitive)?.contentOrNull
                val done = (obj["done"] as? JsonPrimitive)?.booleanOrNull == true ||
                    persona.core.domain.inbox.isInboxItemDone(doneAt, event.now)
                val unread = (obj["unread"] as? JsonPrimitive)?.booleanOrNull ?: !done
                val manager = (obj["manager"] as? JsonPrimitive)?.contentOrNull
                val rawThreadState = ((obj["connector"] as? JsonObject)?.get("thread_state") as? JsonPrimitive)?.contentOrNull
                val threadState = persona.core.domain.inbox.terminalThreadState(rawThreadState)?.wire
                val primaryTask = persona.core.domain.inbox.primaryConfirmedTaskProgress(event.linkedTasks)
                InboxItemSummary(
                    id = id,
                    title = title.trim(),
                    preview = preview.trim().take(200),
                    source = source,
                    sender = sender,
                    updatedAt = updatedAt,
                    unread = unread,
                    done = done,
                    manager = manager,
                    now = event.now,
                    doneBy = event.doneBy,
                    threadState = threadState,
                    linkedStatusLine = primaryTask?.statusLine?.trim()?.takeIf(String::isNotEmpty),
                    linkedLeaderName = primaryTask?.leaderName?.trim()?.takeIf(String::isNotEmpty),
                    linkedProgressState = primaryTask?.progressState?.trim()?.takeIf(String::isNotEmpty),
                )
            }
        }

        internal fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> {
            val array = (root["directions"] as? JsonArray) ?: return emptyList()
            return array.mapNotNull { elem ->
                val obj = elem as? JsonObject ?: return@mapNotNull null
                val id = (obj["id"] as? JsonPrimitive)?.contentOrNull ?: ""
                val name = (obj["name"] as? JsonPrimitive)?.contentOrNull.orEmpty()
                val secretary = (obj["secretary"] as? JsonPrimitive)?.booleanOrNull == true
                val running = (obj["running"] as? JsonPrimitive)?.booleanOrNull == true
                val counts = obj["counts"] as? JsonObject
                val needsYou = (counts?.get("needs_you") as? JsonPrimitive)?.intOrNull ?: 0
                val working = (counts?.get("working") as? JsonPrimitive)?.intOrNull ?: 0
                val tasksCount = (obj["tasks"] as? JsonArray)?.size ?: 0
                DirectionSummary(
                    id = id,
                    name = name,
                    secretary = secretary,
                    running = running,
                    needsYouCount = needsYou,
                    workingCount = working,
                    totalTasks = tasksCount,
                )
            }
        }

        internal fun summarizeTokenUsage(days: List<UsageDay>, activeWindowsCount: Int = 0): TokenUsageSummary {
            val today = days.lastOrNull()
            val last7 = days.takeLast(7)
            val last30 = days.takeLast(30)
            return TokenUsageSummary(
                todayTokens = today?.total ?: 0L,
                last7DaysTokens = last7.sumOf { it.total },
                last30DaysTokens = last30.sumOf { it.total },
                todayRequests = today?.requests ?: 0,
                recentDays = last30,
                activeWindowsCount = activeWindowsCount,
            )
        }

        internal fun normalizeQuickAgentId(rawAgent: String): String = when (rawAgent.trim().lowercase()) {
            "antigravity", "agy", "antigravity-cli" -> "agy"
            "codex", "codex-cli" -> "codex"
            "claude", "claude-code", "" -> "claude"
            else -> rawAgent.trim().lowercase()
        }

        private val CANONICAL_PAIRING_ERROR_CODES = setOf(
            "invalid_input",
            "invalid_https_address",
            "invalid_hub_endpoint",
            "secure_storage_unavailable",
            "password_login_in_progress",
            "password_login_unavailable",
            "password_login_disabled",
            "password_login_invalid_code",
            "password_login_expired",
            "password_login_certificate",
            "password_login_protocol",
        )

        private val HTTP_STATUS_CODE_REGEX = Regex("(?i)^http[_\\s]+(\\d{3})$")

        private val RAW_TECHNICAL_ERROR_MARKERS = listOf(
            "exception",
            "java.",
            "javax.",
            "okhttp3.",
            "kotlin.",
            "econnrefused",
            "ehostunreach",
            "etimedout",
            "failed to connect",
            "unable to resolve host",
            "socket closed",
            "broken pipe",
            "connection reset",
            "unexpected end of stream",
            "cleartext",
            "trust anchor",
            "sslhandshake",
            "certpath",
            "chain validation",
            "pkix",
        )

        internal fun buildApprovalReceipt(
            interaction: Interaction,
            submitted: Resolution,
            outcome: ResolveOutcome,
        ): SpatialApprovalReceipt? {
            if (interaction.kind != "permission") return null
            val effective = if (outcome.already) outcome.resolution ?: submitted else submitted
            val allow = effective.allow ?: return null
            val kind = when {
                !allow -> SpatialApprovalReceipt.Kind.Denied
                effective.always == true -> SpatialApprovalReceipt.Kind.AlwaysAllowed
                else -> SpatialApprovalReceipt.Kind.Allowed
            }
            val edited = allow && !effective.editedText.isNullOrBlank()
            val senderKey = if (allow) effective.selectedSender?.trim()?.takeIf(String::isNotEmpty) else null
            val senderLabel = senderKey?.let { key ->
                interaction.senderOptions?.firstOrNull { it.key == key }?.label?.trim()?.takeIf(String::isNotEmpty) ?: key
            }
            val denyReason = if (!allow) effective.message?.trim()?.takeIf(String::isNotEmpty) else null
            return SpatialApprovalReceipt(
                sessionKey = interaction.sessionKey,
                interactionId = interaction.id,
                kind = kind,
                edited = edited,
                senderLabel = senderLabel,
                denyReason = denyReason,
            )
        }

        internal fun formatCoreText(text: CoreText, languageTag: String = ""): String {
            return when (text.key) {
                CoreText.Key.Verbatim -> {
                    text.args.firstOrNull()?.toString()?.trim()?.takeIf(String::isNotEmpty)
                        ?: "core_err_start_rejected"
                }
                CoreText.Key.Joined -> {
                    val separator = text.args.firstOrNull()?.let {
                        if (it is CoreText) formatCoreText(it, languageTag) else it.toString()
                    }.orEmpty()
                    text.args.drop(1)
                        .mapNotNull { part ->
                            when (part) {
                                is CoreText -> formatCoreText(part, languageTag)
                                else -> part.toString()
                            }.takeIf(String::isNotEmpty)
                        }
                        .joinToString(separator)
                }
                CoreText.Key.StartRejected -> "core_err_start_rejected"
                CoreText.Key.ApiNoGpu -> "core_err_api_no_gpu"
                CoreText.Key.ApiOverloaded -> "core_err_api_overloaded"
                CoreText.Key.ApiLogin -> "core_err_api_login"
                CoreText.Key.ApiRateLimited -> "core_err_api_rate_limited"
                CoreText.Key.ApiTimeout -> "core_err_api_timeout"
                CoreText.Key.ApiConnection -> "core_err_api_connection"
                CoreText.Key.ApiBadRequest -> "core_err_api_bad_request"
                CoreText.Key.ApiUnavailable -> "core_err_api_unavailable"
                CoreText.Key.ApiFailed -> "core_err_api_failed"
                CoreText.Key.RequestExpired -> "core_err_request_expired"
                else -> text.english()
            }
        }

        internal fun formatPairingFailure(error: Throwable, languageTag: String = ""): String {
            // The tunnel's own words are under Settings › Connection › SSH tunnel.
            if (generateSequence(error) { it.cause }.take(16).any { it is TunnelException }) return SSH_TUNNEL_FAILED
            val raw = error.message?.trim().orEmpty()
            val lower = raw.lowercase(Locale.ROOT)
            if (lower in CANONICAL_PAIRING_ERROR_CODES || lower.startsWith("password_login_")) {
                return lower
            }
            return formatUserFacingError(error, languageTag)
        }

        internal fun formatUserFacingError(error: Throwable, languageTag: String = ""): String {
            val effective = SpatialLocale.resolveEffectiveTag(languageTag, Locale.getDefault().toLanguageTag())
            val causes = generateSequence(error) { it.cause }.take(16).toList()
            causes.filterIsInstance<CoreTextFailure>().firstOrNull()?.let { coreFailure ->
                return formatCoreText(coreFailure.text, effective)
            }
            val failure = HubFailure.from(error)
            failure.userMessage?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
            if (OutboundSenderRules.isPermissionSenderError(failure.status, failure.code, failure.message)) {
                return "hub_err_sender_invalid"
            }
            if (OutboundSenderRules.isPermissionEditedTextError(failure.status, failure.code, failure.message)) {
                return "hub_err_edited_text_invalid"
            }
            val authOrTransportBoundary = failure.kind in setOf(
                HubError.PairingExpired, HubError.HubMismatch, HubError.CertificateMismatch,
                HubError.Incompatible, HubError.TlsRequired, HubError.LocalNetworkPermission,
                HubError.AccessRequired, HubError.AccessRejected,
            )
            if (!authOrTransportBoundary) {
                if (failure.delivered == "unknown" || failure.code == "assistant_in_doubt") {
                    return "hub_err_unknown"
                }
                if (failure.code == "node_unreachable") {
                    return "hub_err_computer_offline"
                }
                if (failure.code == "node_reconnecting") {
                    return "hub_err_computer_reconnecting"
                }
                val status = failure.status
                if (status != null && status !in 500..599 && failure.code in ServerWordedRefusalCodes && failure.delivered != "yes") {
                    failure.message.trim().takeIf { it.isNotEmpty() && !it.startsWith("HTTP ") }?.let { return it }
                }
            }

            val rawMessage = error.message?.trim().orEmpty()
            val httpStatus = HTTP_STATUS_CODE_REGEX.matchEntire(rawMessage)?.groupValues?.getOrNull(1)?.toIntOrNull()
            val effectiveKind = when {
                httpStatus == 401 || httpStatus == 403 -> HubError.PairingExpired
                httpStatus == 429 -> HubError.RateLimited
                httpStatus != null -> HubError.Server
                else -> failure.kind
            }
            val is5xx = (failure.status ?: httpStatus ?: 0) in 500..599
            if (effective == SpatialLocale.EN && effectiveKind == HubError.Server &&
                !is5xx && failure.code != "internal" && failure.delivered != "yes"
            ) {
                val candidate = failure.detail?.trim()?.takeIf(String::isNotEmpty)
                    ?: failure.message.trim().takeIf(String::isNotEmpty)
                if (candidate != null && isCleanHumanErrorMessage(candidate)) {
                    return candidate
                }
            }
            return canonicalHubErrorCode(effectiveKind)
        }

        private fun isCleanHumanErrorMessage(text: String): Boolean {
            if (text.length !in 2..200) return false
            if (HTTP_STATUS_CODE_REGEX.matches(text)) return false
            if (HubError.entries.any { it.name.equals(text, ignoreCase = true) }) return false
            if (text.all { it.isLowerCase() || it.isDigit() || it == '_' || it == '-' }) return false
            val lower = text.lowercase(Locale.ROOT)
            return RAW_TECHNICAL_ERROR_MARKERS.none { it in lower }
        }

        private fun canonicalHubErrorCode(kind: HubError): String = when (kind) {
            HubError.ConnectionRefused -> "hub_err_connection_refused"
            HubError.AddressNotFound -> "hub_err_address_not_found"
            HubError.Unreachable -> "hub_err_unreachable"
            HubError.Timeout -> "hub_err_timeout"
            HubError.CertificateMismatch -> "hub_err_certificate_mismatch"
            HubError.PairingExpired -> "hub_err_pairing_expired"
            HubError.HubMismatch -> "hub_err_hub_mismatch"
            HubError.TlsRequired -> "hub_err_tls_required"
            HubError.Incompatible -> "hub_err_incompatible"
            HubError.LocalNetworkPermission -> "hub_err_local_network_permission"
            HubError.NoNetwork -> "hub_err_no_network"
            HubError.RateLimited -> "hub_err_rate_limited"
            HubError.AccessRequired, HubError.AccessRejected -> "hub_err_access_rejected"
            HubError.Server -> "hub_err_server"
            HubError.Protocol -> "hub_err_protocol"
            HubError.Transport -> "hub_err_transport"
        }

        internal val ITEMS_AUTO_RETRY_DELAYS_MS = longArrayOf(2_000L, 5_000L, 10_000L)

        private val NON_RETRYABLE_ITEM_CODES = setOf(
            "assistant_offline",
            "agent_stopped",
            "conversation_deleted",
            "not_found",
            "not_loaded",
            "session_not_found",
            "forbidden",
            "unauthorized",
            "pairing_expired",
            "incompatible",
            "tls_required",
        )

        /** Classifies `/items` failures into `(ItemsErrorKind, retryable)` aligned with `HubChatRepository` (#22336). */
        internal fun classifySpatialItemsError(error: Throwable): Pair<ItemsErrorKind, Boolean> {
            val coded = hubCodedFailure(error)
            val failure = HubFailure.from(error)
            val status = coded?.status ?: failure.status
            val code = coded?.code ?: failure.code
            val isTimeout = failure.kind == HubError.Timeout || status == 408 || status == 504 ||
                code in setOf("timeout", "request_timeout", "gateway_timeout")
            if (isTimeout) return ItemsErrorKind.Timeout to true
            val nonRetryable = (code != null && code in NON_RETRYABLE_ITEM_CODES) ||
                (status != null && status in 400..499 && status != 408 && status != 429) ||
                failure.kind in setOf(
                    HubError.PairingExpired,
                    HubError.CertificateMismatch,
                    HubError.Incompatible,
                    HubError.HubMismatch,
                    HubError.TlsRequired,
                )
            if (nonRetryable) return ItemsErrorKind.Unavailable to false
            return ItemsErrorKind.Failed to true
        }
    }
}
