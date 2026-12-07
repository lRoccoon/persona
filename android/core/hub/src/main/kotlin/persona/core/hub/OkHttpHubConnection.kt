package persona.core.hub

import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.coroutines.flow.first
import persona.core.contracts.*
import persona.core.contracts.api.*
import java.security.MessageDigest
import java.time.Instant
import java.util.Base64
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.*
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.*
import okhttp3.*
import okio.utf8Size
import kotlin.random.Random
import persona.core.hub.tunnel.HubTunnel
import persona.core.hub.tunnel.HubWay
import persona.core.hub.tunnel.HubWays

private const val MAX_FRAME_BYTES = 4 * 1024 * 1024
private const val MAX_BACKLOG_COST = 8 * 1024 * 1024L
private const val BACKPRESSURE_TIMEOUT_MS = 10_000L

data class HubNetwork(
    val id: String,
    val available: Boolean = true,
    val homeWifi: Boolean = false,
    val localNetworkPermissionGranted: Boolean = true,
    // Include global IPv6 hosts on the same local link when permission is required.
    val localHosts: Set<String> = emptySet(),
    val transport: HubNetworkTransport = HubNetworkTransport.Other,
)

data class HubConnectionConfig(
    val hubId: String?,
    val fingerprint: String?,
    val token: String,
    val endpoints: List<Endpoint>,
    val version: String,
    /** The pairing link's proxied origins, checked with system trust (#2622, [HubHttpClient.systemOrigins]). */
    val systemOrigins: Set<String> = emptySet(),
    val deviceId: String? = null,
    val build: JsonElement? = null,
    val os: JsonObject? = null,
    val requiredFeatures: Set<String> = emptySet(),
    val clientFeatures: Set<String> = emptySet(),
    val heartbeatPolicy: HeartbeatPolicy = HeartbeatPolicy(),
    /** How long a drop keeps showing Online and how fast a restarting hub is retried (#1574). */
    val reconnectPolicy: ReconnectPolicy = ReconnectPolicy(),
    /**
     * The other hubs of this hub's group, tried after this hub's own candidates in list order (docs/android/android.md "Multiple hubs").
     * Empty for a hub without a group: everything then behaves exactly as for a single paired hub.
     */
    val members: List<HubMember> = emptyList(),
    /** Whether this connection's own hub is the group's center. */
    val center: Boolean = false,
    /** The hub id of the group's center, if known. */
    val centerHubId: String? = null,
    /**
     * Ways through to this hub and the group's other hubs when their addresses do not answer (docs/operations/network.md
     * "Connecting to hub through SSH"), in the order tried. Opened through [OkHttpHubConnection]'s `ways`.
     */
    val tunnels: List<HubTunnel> = emptyList(),
)

/** Call onReady to restore subscriptions and reconcile pending interactions after hello. */
class OkHttpHubConnection(
    private val config: HubConnectionConfig,
    initialNetwork: HubNetwork,
    val http: HubHttpClient = HubHttpClient(config.hubId, config.fingerprint, config.version,
        pins = config.members.mapNotNullTo(LinkedHashSet()) { it.fingerprint }, systemOrigins = config.systemOrigins),
    dispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val onReady: suspend (OkHttpHubConnection) -> Unit = {},
    // Android callers should inject SystemClock.elapsedRealtime, which includes deep sleep.
    private val clockMillis: () -> Long = { System.nanoTime() / 1_000_000 },
    private val webSocketFactory: WebSocket.Factory = http.client,
    /** How often a running socket checks for a better verified route; shorter only in tests. */
    private val recheckMillis: Long = RECHECK_MILLIS,
    /**
     * A hub of the group refused its credential (401): it is no longer tried by this connection. [ownToken] is false
     * when the hub only rejected the borrowed group credential. Not called for a connection without [HubConnectionConfig.members].
     */
    private val onMemberRevoked: (hubId: String, ownToken: Boolean) -> Unit = { _, _ -> },
    /** Runs the tunnels of [HubConnectionConfig.tunnels]; without it they are not used. */
    private val ways: HubWays? = null,
    /** How often a socket that went through a tunnel because no address answered asks the addresses again. */
    private val tunnelRecheckMillis: Long = HubWay.RECHECK_MILLIS,
    /**
     * A paired hub's Cloudflare Access service token, by hub id (docs/operations/network.md "Behind Cloudflare Access").
     * Asked per request; null for the mesh's hubs, which are not paired here.
     */
    private val access: (hubId: String) -> HubAccess? = { null },
    /** GroupRuntime defers the first dial until its data and reconciliation collectors are installed. */
    private val connectOnCreation: Boolean = true,
) : HubConnection, ConnectionDiagnosticsSource, AutoCloseable {
    private val scope = CoroutineScope(SupervisorJob() + dispatcher)
    private val lock = Any()
    private val dialLock = Mutex()
    private val sharingGeneration = AtomicLong()
    private val selector = HubRouteSelector(clockMillis) { endpoint -> probe(endpoint) }
    private val freshSelector = HubRouteSelector(clockMillis) { endpoint -> probe(endpoint, fresh = true) }
    private val routePreferences = HubRoutePreferences(clockMillis)
    @Volatile private var members: List<HubMember> = config.members
    @Volatile private var centerHubId: String? = config.centerHubId
        ?: if (config.center) config.hubId else config.members.firstOrNull { it.center }?.hubId
    val centerId: String? get() = centerHubId ?: if (config.center) config.hubId else members.firstOrNull { it.center }?.hubId
    /** Hubs that refused their credential, with the member as it was then; a changed member is tried again. */
    private val excluded = HashMap<String, HubMember>()
    @Volatile private var homeExcluded = false
    @Volatile private var tunnels: List<HubTunnel> = config.tunnels
    /** By the key of a tunnel's loopback address: the tunnel and the hub that answers through it. */
    private val tunnelRoutes = java.util.concurrent.ConcurrentHashMap<String, Pair<HubTunnel, Owner>>()
    private val _memberEndpoints = MutableStateFlow<Map<String, List<Endpoint>>>(emptyMap())
    /** Candidates the other hubs of the group sent in their hello / endpoints events while connected through them. */
    val memberEndpoints = _memberEndpoints.asStateFlow()
    /** Every address this hub and the group's other hubs go by: the pairing's, the lists they sent, the members'. */
    fun knownAddresses(): List<String> =
        (config.endpoints + endpoints.value + members.flatMap { it.endpoints } + memberEndpoints.value.values.flatten()).map { it.url }.distinct()
    /** The hub a selected route belongs to; kept after the route is cleared, so a failure is charged to it. */
    @Volatile private var routeOwner: Pair<HubRoute, Owner>? = null
    @Volatile private var attemptOwner: Owner? = null
    private val _state = MutableStateFlow(ConnectionState.Connecting)
    override val state = _state.asStateFlow()
    private val _currentHello = MutableStateFlow<SocketHello?>(null)
    override val currentHello = _currentHello.asStateFlow()
    private val _serverFeatures = MutableStateFlow<Set<String>>(emptySet())
    val serverFeatures = _serverFeatures.asStateFlow()
    private val _imageLimits = MutableStateFlow(ImageLimitsTable.Standard)
    val imageLimits = _imageLimits.asStateFlow()
    /** A pairing-owned consumer for phone calls, before typed event decoding. */
    @Volatile var phoneMessageHandler: ((JsonObject) -> Boolean)? = null
    private val _events = MutableSharedFlow<ServerEvent>()
    override val events = _events.asSharedFlow()
    /** Sockets opened so far; each one's events are queued with its number. */
    private val socketCount = AtomicLong()
    /** The latest socket that started over: events of earlier sockets still queued are dropped. */
    private val startedOver = AtomicLong()
    /**
     * Events on their way to [events], in the order they came, each with the socket it came on. The socket's loop
     * only queues them: a subscriber that takes long over one (a reload over the network, a lock) must not hold up the
     * loop, or a drop, the end of the catch-up and the heartbeat go unhandled and the connection never reconnects nor
     * comes back Online (#3627). A socket that starts over (not resumed) drops what earlier sockets still had queued:
     * what reacts to coming back Online refetches it, and an old event delivered after that refetch would undo it (a
     * question answered meanwhile shown again). The one event already being handed over is not taken back: the
     * subscribers that are keeping up took it at once, before any refetch, and only the slow one gets it late.
     * (Cancelling an emit that waits on a slow subscriber is not an option: it breaks the flow, the collector fails.)
     */
    private val inputBudget = BacklogBudget()
    private val deliveryBudget = BacklogBudget()
    private val boundaryBudget = BacklogBudget()
    private val lastOverloadedSocket = AtomicLong()
    private var lastDrain: CompletableDeferred<Unit>? = null
    private sealed interface Outgoing
    private data class Drained(val done: CompletableDeferred<Unit>) : Outgoing
    private data class Delivery(val socket: Long, val event: ServerEvent, val cost: Long, val budget: BacklogBudget) : Outgoing
    private val outgoing = Channel<Outgoing>(Channel.UNLIMITED).also { queue ->
        scope.launch {
            for (work in queue) when (work) {
                is Drained -> work.done.complete(Unit)
                is Delivery -> try {
                    if (work.socket >= startedOver.get() || work.event is NotifyEvent) _events.emit(work.event)
                } finally { work.budget.release(work.cost) }
            }
        }
    }
    private val _endpoints = MutableStateFlow(config.endpoints)
    /** The saved pairing candidates and the hub's latest advertised list. Manual candidates are separate. */
    val endpoints = _endpoints.asStateFlow()
    private val _advertised = MutableStateFlow<Set<String>>(emptySet())
    /** Keys of the list the hub sent most recently: tells the hub's candidates from the pairing's. */
    val advertised = _advertised.asStateFlow()
    private val _overrides = MutableStateFlow(EndpointOverrides())
    /** Route choices made on this phone; a list from the hub never changes them. */
    val overrides = _overrides.asStateFlow()
    private val _route = MutableStateFlow<HubRoute?>(null)
    val route = _route.asStateFlow()
    private val _tunnel = MutableStateFlow<HubTunnel?>(null)
    /** The tunnel [route] goes through; null while it goes straight to a hub, or there is none. */
    val tunnel = _tunnel.asStateFlow()
    private val _failure = MutableStateFlow<HubFailure?>(null)
    val failure = _failure.asStateFlow()
    private val _heartbeat = MutableStateFlow(Heartbeat(20, 15))
    val heartbeat = _heartbeat.asStateFlow()
    private val _weakNetwork = MutableStateFlow(false)
    val weakNetwork = _weakNetwork.asStateFlow()
    private val _diagnostics = MutableStateFlow(ConnectionDiagnostics())
    override val diagnostics = _diagnostics.asStateFlow()
    private val _networkAvailable = MutableStateFlow(initialNetwork.available)
    val networkAvailable = _networkAvailable.asStateFlow()
    /** The credential for the hub the current route reaches: its own token, else the group credential. */
    val token: String get() = ownerOf(_route.value).token

    @Volatile private var network = initialNetwork
    @Volatile private var foreground = true
    @Volatile private var socket: WebSocket? = null
    private var socketDrop: (() -> Unit)? = null
    @Volatile private var mailbox: Channel<Signal>? = null
    /** Completed by [onWake] to cut a retry backoff short: the user is looking at hub content right now. */
    @Volatile private var retryWait: CompletableDeferred<Unit>? = null
    @Volatile private var closed = false
    @Volatile private var revoked = false
    private var runner: Job? = null
    private var pendingState: Job? = null
    private var stateTarget: ConnectionState? = null
    private var stateDeadline = 0L
    /** When the published Online started being held back from a change (clock millis); null while nothing is held. */
    private var heldSince: Long? = null
    private val pingIds = AtomicLong()
    private val timeoutClients = ConcurrentHashMap<Long, OkHttpClient>()
    private val policy = config.reconnectPolicy
    @Volatile override var lastHello: Hello? = null
        private set
    private val countsViewsLock = Any()
    private val latestCountsByManager = LinkedHashMap<String, persona.core.contracts.generated.CountsView>()
    override val latestCountsViews: Map<String, persona.core.contracts.generated.CountsView>
        get() = synchronized(countsViewsLock) { latestCountsByManager.toMap() }
    @Volatile override var resumed = false
        private set
    /**
     * The hub's broadcast stream this client can resume (#1574) and the last broadcast of it seen; kept across
     * sockets. The stream is only resumable once a socket that started over reached its first sync.
     */
    @Volatile private var eventStream: String? = null
    private val lastEventSeq = AtomicLong(0)
    /** When the hub last said it is restarting (clock millis): quick retries and the longer grace until the window ends. */
    @Volatile private var restartSince: Long? = null
    @Volatile private var restartAttempts = 0

    /** Where the next socket resumes from: the stream and its last broadcast seen. */
    internal val resumePoint: Pair<String, Long>? get() = eventStream?.let { it to lastEventSeq.get() }

    init {
        http.access = ::accessFor
        updateDiagnostics { it }
        if (connectOnCreation) reconnect()
    }

    /**
     * The service token a request to [url] carries: that of the paired hub one of whose HTTPS candidates has its origin,
     * this hub's first. Never for another origin, so a group's other hubs, the mesh's and any other URL get none.
     */
    private fun accessFor(url: HttpUrl): HubAccess? {
        fun List<Endpoint>.serve() = any { runCatching { it.baseUrl() }.getOrNull()?.sameOrigin(url) == true }
        if (!url.isHttps) return null
        config.hubId?.let { home -> if ((config.endpoints + candidates()).serve()) return access(home) }
        return members.firstOrNull { it.token != null && memberCandidates(it).serve() }?.let { access(it.hubId) }
    }

    override suspend fun readDiagnostics(): ConnectionDiagnostics {
        val deviceId = config.deviceId ?: return diagnostics.value
        if (route.value == null) return diagnostics.value
        val path = HttpUrl.Builder().scheme("https").host("example.com")
            .addPathSegments("api/v1/devices").addPathSegment(deviceId).addPathSegment("sessions")
            .build().encodedPath
        val rows = try {
            request(path).use { response ->
                JsonCodec.parseToJsonElement(response.body!!.string()).jsonObject["sessions"] as? JsonArray
            }
        } catch (error: HubFailure) {
            if (error.status == 404) return diagnostics.value
            throw error
        }
        val sessions = rows.orEmpty().map { row ->
            val value = row.jsonObject
            fun text(key: String) = value[key]?.jsonPrimitive?.contentOrNull
            DeviceConnectionSession(text("connected_at").orEmpty(), text("disconnected_at"), text("reason"))
        }
        updateDiagnostics { it.copy(sessions = sessions) }
        return diagnostics.value
    }

    private fun updateDiagnostics(change: (ConnectionDiagnostics) -> ConnectionDiagnostics) {
        _diagnostics.update { previous ->
            val value = change(previous)
            value.copy(unmeasuredFields = buildMap {
                val unmeasured = CoreText.of(Key.NotMeasured)
                if (value.currentPath == null) put("currentPath", unmeasured)
                if (value.fingerprint == null) put("fingerprint", unmeasured)
                if (value.heartbeatSeconds == null) put("heartbeatSeconds", unmeasured)
                if (value.foregroundHeartbeatSeconds == null) put("foregroundHeartbeatSeconds", unmeasured)
                if (value.backgroundHeartbeatSeconds == null) put("backgroundHeartbeatSeconds", unmeasured)
                if (value.pongTimeoutSeconds == null) put("pongTimeoutSeconds", unmeasured)
                if (value.lastReceivedAt == null) put("lastReceivedAt", unmeasured)
                if (value.lastDisconnectReason == null) put("lastDisconnectReason", unmeasured)
            })
        }
    }

    private fun publishRoute(selected: HubRoute) {
        _route.value = selected
        updateDiagnostics { it.copy(currentPath = "${selected.endpoint.kind} · ${selected.endpoint.url}") }
    }

    private fun clearRoute() {
        if (_currentHello.value != null) _currentHello.value = null
        _route.value = null
        _tunnel.value = null
        updateDiagnostics { it.copy(currentPath = null, fingerprint = null, heartbeatSeconds = null, pongTimeoutSeconds = null) }
    }

    /**
     * Races the enabled candidates; diagnostics start over for this attempt. With tunnels, the way is picked
     * step by step as [HubWay.next] says.
     */
    private suspend fun selectRoute(
        directRoutes: DirectRoutes, attemptNetwork: HubNetwork, preferred: String?,
    ): HubRoute {
        val candidates = directRoutes.candidates
        syncPins()
        tunnelRoutes.clear()
        updateDiagnostics { it.copy(candidates = candidates.map { endpoint ->
            ConnectionCandidate(endpoint.url, endpoint.kind, CoreText.of(Key.NotMeasured))
        }) }
        val tunnels = usableTunnels()
        val ways = ways
        if (tunnels.isEmpty() || ways == null) return selectDirect(directRoutes, attemptNetwork, preferred)
        val options = tunnels.map { HubWay.Option(it.always, ways.recent(it)) }
        var seen = HubWay.Seen()
        val through = HashMap<Int, HubRoute>()
        var direct: Result<HubRoute>? = null
        while (true) {
            when (val step = HubWay.next(options, seen)) {
                is HubWay.Step.Open -> {
                    val route = openTunnel(ways, tunnels[step.index])
                    if (route != null) through[step.index] = route
                    seen = seen.copy(opened = seen.opened + (step.index to (route != null)))
                }
                is HubWay.Step.AskDirect -> {
                    // A tunnel used last time starts while the addresses are asked, so one that does not answer costs no wait on top.
                    val (answer, warmed) = coroutineScope {
                        val warming = if (step.warming.isEmpty()) null else async {
                            val tried = LinkedHashMap<Int, HubRoute?>()
                            for (index in step.warming) {
                                tried[index] = openTunnel(ways, tunnels[index])
                                if (tried[index] != null) break
                            }
                            tried
                        }
                        val answer = try { Result.success(selectDirect(directRoutes, attemptNetwork, preferred)) }
                            catch (cancelled: CancellationException) { throw cancelled }
                            catch (error: Exception) { Result.failure(error) }
                        if (answer.isSuccess) warming?.cancel()
                        answer to if (answer.isSuccess) emptyMap() else warming?.await().orEmpty()
                    }
                    direct = answer
                    warmed.forEach { (index, route) -> if (route != null) through[index] = route }
                    seen = seen.copy(direct = answer.isSuccess, opened = seen.opened + warmed.mapValues { it.value != null })
                }
                HubWay.Step.Direct -> {
                    closeTunnels()
                    return direct!!.getOrThrow()
                }
                is HubWay.Step.Through -> {
                    closeTunnels(except = tunnels[step.index], forget = false)
                    return through.getValue(step.index)
                }
                HubWay.Step.None -> {
                    closeTunnels(forget = false)
                    throw direct?.exceptionOrNull() ?: HubFailure(HubError.Unreachable)
                }
            }
        }
    }

    private suspend fun selectDirect(
        routes: DirectRoutes, attemptNetwork: HubNetwork, preferred: String?,
    ): HubRoute {
        if (!routes.automaticRace) {
            return probeRoutes(routes.candidates, customOrder = routes.customOrder)
        }
        val transport = attemptNetwork.transport
        val (usual, deferred) = synchronized(lock) {
            routePreferences.order(transport, routes.candidates)
                .sortedBy { preferred != null && endpointKey(it.url) != preferred }
                .partition { !routePreferences.isDeferred(transport, endpointKey(it.url)) }
        }
        val samples = mutableMapOf<String, Long>()
        val failures = mutableMapOf<Endpoint, HubFailure>()
        suspend fun race(candidates: List<Endpoint>): HubRoute? = try {
            freshSelector.select(candidates, onProbeMeasured = { endpoint, elapsed, result ->
                recordProbe(endpoint, elapsed, result)
                val error = result.exceptionOrNull()
                if (error == null) samples[endpointKey(endpoint.url)] = elapsed
                else failures[endpoint] = HubFailure.from(error)
            })
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: HubFailure) { null }

        val selected = race(usual) ?: race(deferred) ?: throw (
            HubRouteSelector.worst(routes.candidates.mapNotNull { endpoint -> failures[endpoint]?.let { endpoint to it } })
                ?: HubFailure(HubError.Unreachable)
            )
        val attempt = currentCoroutineContext()
        synchronized(lock) {
            attempt.ensureActive()
            if (network === attemptNetwork && directRoutes() == routes) routePreferences.observe(transport, samples)
        }
        return selected
    }

    private data class DirectRoutes(
        val candidates: List<Endpoint>,
        val customOrder: Boolean,
        val identities: List<Pair<String?, String?>>,
    ) {
        val automaticRace: Boolean get() = !customOrder && candidates.size > 1
    }

    private fun directRoutes(): DirectRoutes {
        val overrides = _overrides.value
        val routes = routes(overrides)
        val customMembers = members.filter { it.overrides.order != null }.mapTo(HashSet()) { it.hubId }
        val customOrder = routes.any { (_, owner) ->
            if (owner.home) overrides.order != null else owner.hubId in customMembers
        }
        return DirectRoutes(routes.map { it.first }, customOrder, routes.map { (_, owner) -> owner.hubId to owner.fingerprint })
    }

    /** The tunnel up and the hub answering its health check through it; null when either fails. */
    private suspend fun openTunnel(ways: HubWays, tunnel: HubTunnel): HubRoute? {
        val owner = ownerForHub(tunnel.hubId) ?: return null
        val base = try { ways.open(tunnel) }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (_: Exception) { return null }
        val endpoint = Endpoint(base, kind = tunnel.endpointKind)
        tunnelRoutes[endpointKey(base)] = tunnel to owner
        updateDiagnostics { snapshot -> snapshot.copy(candidates = snapshot.candidates.filter { it.url != base } +
            ConnectionCandidate(base, tunnel.endpointKind, CoreText.of(Key.NotMeasured))) }
        return try { probeRoutes(listOf(endpoint), TUNNEL_PROBE_MILLIS) }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (_: Exception) { null }
    }

    /** The tunnels of hubs this connection still tries (a hub that refused its credential is out). */
    private fun usableTunnels(): List<HubTunnel> = tunnels.filter { ownerForHub(it.hubId) != null }

    /** Closes this connection's tunnels but [except]; [forget] as [HubWays.close] says. */
    private fun closeTunnels(except: HubTunnel? = null, forget: Boolean = true) {
        val ways = ways ?: return
        tunnels.filter { except == null || it.hubId != except.hubId || it.kind != except.kind }
            .forEach { ways.close(it.hubId, it.kind, forget) }
    }

    /** The tunnel the route goes through; null for a route straight to a hub. */
    private fun tunnelOf(route: HubRoute?): HubTunnel? = route?.let { tunnelRoutes[endpointKey(it.endpoint.url)]?.first }

    private suspend fun probeRoutes(
        candidates: List<Endpoint>,
        probeTimeoutMillis: Long? = null,
        customOrder: Boolean = false,
    ): HubRoute = selector.select(
        candidates, probeTimeoutMillis,
        staggerMillis = if (customOrder) HubRouteSelector.MANUAL_STEP_MILLIS else HubRouteSelector.STEP_MILLIS,
        compareOverlappingRtt = !customOrder,
        onProbeMeasured = ::recordProbe,
    )

    private fun recordProbe(endpoint: Endpoint, elapsed: Long, result: Result<HubRoute>) {
        updateDiagnostics { snapshot -> snapshot.copy(candidates = snapshot.candidates.map { candidate ->
            if (candidate.url != endpoint.url) candidate else candidate.copy(
                result = endpointResultLabel(result.exceptionOrNull()?.let { HubFailure.from(it).kind }),
                checkedAt = Instant.now().toString(), probeDurationMillis = elapsed,
                sampleCount = 1, measurementNote = CoreText.of(Key.SingleProbe),
            )
        }) }
    }

    private data class RoutePromotion(
        val route: HubRoute,
        val network: HubNetwork,
        val routes: DirectRoutes,
        val socketNumber: Long,
        val preferred: String?,
    )

    override fun reconnect() {
        restartConnection()
    }

    private fun restartConnection(promotion: RoutePromotion? = null): Boolean {
        val toCancel: WebSocket?
        synchronized(lock) {
            if (closed || revoked) return false
            if (promotion != null) {
                if (_route.value !== promotion.route || network !== promotion.network ||
                    !foreground || _currentHello.value?.generation != promotion.socketNumber ||
                    directRoutes() != promotion.routes) return false
            }
            runner?.cancel()
            toCancel = socket
            socket = null
            clearRoute()
            runner = scope.launch {
                dialLock.withLock { connectLoop(promotion?.takeIf { it.preferred != null }) }
            }
        }
        toCancel?.cancel()
        return true
    }

    fun updateNetwork(value: HubNetwork) {
        synchronized(lock) {
            if (network == value) return
            network = value
            _networkAvailable.value = value.available
        }
        // A tunnel's connection was made on the network before: it is made again on this one.
        closeTunnels(forget = false)
        http.evictConnections()
        reconnect()
    }

    /**
     * The tunnels changed (Settings › Hubs): the way is picked again when it may change, so a fallback saved while the
     * hub answers straight does not drop the socket.
     */
    fun updateTunnels(value: List<HubTunnel>) {
        val previous = synchronized(lock) { tunnels.also { tunnels = value.toList() } }
        if (previous == value) return
        val ways = ways
        if (ways != null) previous.filter { old -> value.none { it.sameWay(old) } }.forEach { ways.close(it.hubId, it.kind) }
        val through = _tunnel.value
        val newAlways = value.any { tunnel -> tunnel.always && previous.none { it.sameWay(tunnel) && it.always } }
        if (_route.value == null || newAlways || through != null && value.none { it == through }) reconnect()
    }

    fun updateEndpoints(value: List<Endpoint>) {
        if (value == _endpoints.value) return
        _endpoints.value = value.toList()
        reconnect()
    }

    private fun setAdvertisedEndpoints(value: List<Endpoint>): Boolean {
        val merged = (value + config.endpoints).distinctBy { endpointKey(it.url) }
        val changed = _endpoints.value != merged
        _endpoints.value = merged
        _advertised.value = value.mapTo(HashSet()) { endpointKey(it.url) }
        return changed
    }

    /** Manual candidates first, then the pairing's or the hub's, deduplicated by key; disabled ones included. */
    fun candidates(overrides: EndpointOverrides = _overrides.value): List<Endpoint> =
        mergeEndpoints(overrides.manual, _endpoints.value, http.localAddressPolicy)

    /** This hub's candidates, then each other hub's of the group (disabled ones included), deduplicated by key. Center first. */
    fun allCandidates(): List<Endpoint> {
        val center = centerId
        val homeIsCenter = (center != null && config.hubId != null && config.hubId == center) || (center == null && config.center)
        val own = candidates().map { it to homeIsCenter }
        val group = members.flatMap { member ->
            val memberIsCenter = (center != null && member.hubId == center) || (center == null && member.center)
            memberCandidates(member).map { it to memberIsCenter }
        }
        val all = (own + group).distinctBy { endpointKey(it.first.url) }
        return (all.filter { it.second } + all.filter { !it.second }).map { it.first }
    }

    /** Candidates with their hub and center markings (docs/protocol/multi-hub.md "Connections and routing"), center first. */
    fun routeCandidates(overrides: EndpointOverrides = _overrides.value): List<HubRoute.Candidate> =
        routes(overrides).map { (endpoint, owner) ->
            HubRoute.Candidate(endpoint, hub = owner.hubId, center = owner.center)
        }

    /** Whether the current route is on a hub other than the group's center. */
    fun onMember(): Boolean {
        val current = _route.value ?: return false
        val centerEndpoints = routes().filter { it.second.center }.map { endpointKey(it.first.url) }.toSet()
        if (centerEndpoints.isEmpty()) return false
        tunnelRoutes[endpointKey(current.endpoint.url)]?.let { return !it.second.center }
        return endpointKey(current.endpoint.url) !in centerEndpoints
    }

    /**
     * Replaces the other hubs of the group. A hub that refused its credential stays out unless it comes back changed.
     * Starts over only when the route in use belongs to a hub no longer listed, or there is no route.
     */
    fun updateMembers(value: List<HubMember>, centerHubId: String? = null) {
        val reconnect = synchronized(lock) {
            if (value != members || (centerHubId != null && centerHubId != this.centerHubId)) sharingGeneration.incrementAndGet()
            if (centerHubId != null) this.centerHubId = centerHubId
            else {
                val newCenter = value.firstOrNull { it.center }?.hubId
                if (newCenter != null && this.centerHubId == null) this.centerHubId = newCenter
            }
            if (value == members) return
            members = value.toList()
            excluded.entries.removeAll { (hubId, member) -> value.none { it.hubId == hubId } || value.first { it.hubId == hubId } != member }
            http.updatePins(value.mapNotNullTo(LinkedHashSet()) { it.fingerprint })
            syncPins()
            val owner = routeOwner?.takeIf { it.first === _route.value }?.second
            _route.value == null || (owner != null && !owner.home && value.none { it.hubId == owner.hubId })
        }
        if (reconnect) reconnect()
    }

    /**
     * Applies new route choices. Without a route, or when the one in use is no longer an enabled candidate, the
     * connection starts over. A new order is only stored: the connection follows it at the next reconnect or periodic
     * recheck in [runSocket], so dragging an address never drops a working connection (user decision, 2026-11-02).
     */
    fun updateOverrides(value: EndpointOverrides) {
        val restart = synchronized(lock) {
            val previous = _overrides.getAndUpdate { value }
            if (previous == value) return
            val active = _route.value?.endpoint?.url?.let(::endpointKey)
            // Through a tunnel the addresses are asked again every so often anyway.
            if (active != null && tunnelRoutes.containsKey(active)) return
            active == null || active !in usableEndpoints(value).map { endpointKey(it.url) }
        }
        if (restart) reconnect()
    }

    fun setForeground(value: Boolean) {
        if (foreground == value) return
        foreground = value
        mailbox?.trySend(Signal.Foreground)
    }

    /** Validate the live connection when the Android service is woken after sleeping. */
    fun onWake() {
        val box = mailbox
        if (box != null) box.trySend(Signal.Wake) else retryWait?.complete(Unit)
    }

    override fun send(message: JsonObject): Boolean = socket?.send(message.toString()) ?: false

    /** Sharing keeps the authenticated owner opaque and fences center, credential and socket generations. */
    internal fun captureSharingFence(): HubSharingFence = synchronized(lock) {
        val selected = activeRoute()
        val owner = routeOwner?.takeIf { it.first === selected }?.second ?: throw HubFailure(HubError.NoNetwork)
        val center = centerId
        val generation = sharingGeneration.get()
        val hello = lastHello ?: throw HubFailure(HubError.NoNetwork)
        fun currentCredential(): Boolean {
            val live = if (owner.home) homeOwner() else members.firstOrNull { it.hubId == owner.hubId }?.let { memberOwner(it) }
            return live != null && live.token == owner.token && live.fingerprint == owner.fingerprint &&
                live.ownToken == owner.ownToken && live.center == owner.center
        }
        if (!currentCredential()) throw persona.core.contracts.api.AgentShareFailure("authority_changed")
        HubSharingFence(selected) {
            synchronized(lock) {
                if (closed || revoked || _route.value !== selected || routeOwner?.second != owner || !currentCredential() ||
                    centerId != center || sharingGeneration.get() != generation || lastHello !== hello) throw persona.core.contracts.api.AgentShareFailure("authority_changed")
            }
        }
    }

    /** The selected origin has already passed health identity validation. Caller owns the response. */
    suspend fun request(
        path: String, method: String = "GET", body: RequestBody? = null,
        headers: Map<String, String> = emptyMap(), buffered: Boolean = true,
        expectedRoute: HubRoute? = null,
        /** Longer than the client's 15 s, for answers the hub waits on a machine for (a CLI starting). */
        readTimeoutSeconds: Long? = null,
        sharingFence: HubSharingFence? = null,
        allowNotModified: Boolean = false,
    ): Response {
        val (call, owner) = prepareRequest(path, method, body, headers, expectedRoute, readTimeoutSeconds, sharingFence)
        return checkedResponse(call.awaitResponse(buffered), owner, sharingFence, allowNotModified)
    }

    /** The call owns its body through validation and consumption, including cancellation after its headers. */
    internal suspend fun <T> consumeStream(path: String, headers: Map<String, String>, consume: (Response) -> T): T =
        consumeStream(path, headers, "GET", null, consume)

    internal suspend fun <T> consumeStream(
        path: String,
        headers: Map<String, String>,
        method: String,
        body: RequestBody?,
        consume: (Response) -> T,
    ): T {
        val (call, owner) = prepareRequest(path, method, body, headers, null, null, null)
        return try {
            call.awaitConsumedResponse { response ->
                // A 403 whose body cannot be read may still be a coded denial. On a streaming call an incomplete
                // error response is a transport failure, never proof of an expired credential.
                if (!response.isSuccessful) throw HubFailure.from(response, requireReadableBody = true)
                consume(response)
            }
        } catch (failure: HubFailure) {
            // The live owner records the result only after the callback has consumed and closed the response.
            currentCoroutineContext().ensureActive()
            if (!call.isCanceled()) recordRequestFailure(failure, owner)
            throw failure
        }
    }

    private suspend fun prepareRequest(
        path: String, method: String, body: RequestBody?, headers: Map<String, String>,
        expectedRoute: HubRoute?, readTimeoutSeconds: Long?, sharingFence: HubSharingFence?,
    ): Pair<Call, Owner> {
        sharingFence?.requireCurrent()
        val selected = awaitRoute()
        if (expectedRoute != null && selected !== expectedRoute) throw HubFailure(HubError.NoNetwork)
        val owner = synchronized(lock) {
            if (activeRoute() !== selected) throw HubFailure(HubError.NoNetwork)
            routeOwner?.takeIf { it.first === selected }?.second ?: throw HubFailure(HubError.NoNetwork)
        }
        require(path.startsWith("/api/") && !path.contains('#')) { "Expected an API path" }
        val base = selected.endpoint.baseUrl()
        val url = base.hubUrl(path).withRequestManager()
        if (sharingFence != null) {
            sharingFence.requireCurrent()
            val manager = headers.entries.singleOrNull { it.key.equals(ManagerHeader, true) }?.value
            val selectors = url.queryParameterValues(ManagerQuery)
            if (manager.isNullOrBlank() || selectors.any { it != manager } || selectors.size > 1)
                throw persona.core.contracts.api.AgentShareFailure("manager_selector_conflict", 400)
        }
        require(base.hubPath(url)?.startsWith("/api/") == true) { "Expected an API path" }
        val request = Request.Builder().url(url).apply {
            headers.forEach { (name, value) -> header(name, value) }
        }.header("Authorization", "Bearer ${owner.token}").method(method, compatibleRequestBody(path, body)).build()
        return clientForReadTimeout(readTimeoutSeconds).newCall(request) to owner
    }

    internal fun clientForReadTimeout(readTimeoutSeconds: Long?): OkHttpClient =
        if (readTimeoutSeconds == null) http.client
        else timeoutClients.computeIfAbsent(readTimeoutSeconds) { seconds ->
            http.client.newBuilder().readTimeout(seconds, java.util.concurrent.TimeUnit.SECONDS).build()
        }

    private fun checkedResponse(
        response: Response, owner: Owner, sharingFence: HubSharingFence?, allowNotModified: Boolean = false,
    ): Response {
        try { sharingFence?.requireCurrent() } catch (error: Exception) { response.close(); throw error }
        if (!response.isSuccessful && !(allowNotModified && response.code == 304)) {
            val error = response.use { if (sharingFence != null) sharingFailure(it) else HubFailure.from(it) }
            recordRequestFailure(error, owner)
            throw error
        }
        return response
    }

    private fun recordRequestFailure(error: HubFailure, owner: Owner) {
        // recordFailure owns revocation: it cancels the socket, clears the route and diagnostics. In a group only
        // the hub that refused is dropped, and the connection moves on to the others.
        if (error.kind == HubError.PairingExpired && recordFailure(error, owner)) reconnect()
    }

    /** Requests made while the first route is still being chosen (right after pairing, after a network change) wait for it. */
    private suspend fun awaitRoute(): HubRoute {
        if (_route.value == null && !revoked && !closed) withTimeoutOrNull(10_000) { _route.first { it != null } }
        return activeRoute()
    }

    internal fun activeRoute(): HubRoute = synchronized(lock) {
        if (revoked) throw _failure.value ?: HubFailure(HubError.PairingExpired, retryable = false)
        if (closed) throw HubFailure(HubError.NoNetwork, retryable = false)
        _route.value ?: throw HubFailure(HubError.NoNetwork)
    }

    private suspend fun connectLoop(promotion: RoutePromotion? = null) {
        var backoff = 1L
        var pendingPromotion = promotion
        while (currentCoroutineContext().isActive && !closed && !revoked) {
            val attemptNetwork = network
            if (!attemptNetwork.available) {
                publishState(ConnectionState.WaitingForNetwork)
                return
            }
            publishState(ConnectionState.Connecting)
            updateDiagnostics { it.copy(nextRetryAt = null) }
            var openingDirectRoute: HubRoute? = null
            val routes = directRoutes()
            val promoting = pendingPromotion?.takeIf { it.network === attemptNetwork && it.routes == routes }
            pendingPromotion = null
            try {
                if (routes.candidates.isEmpty() && usableTunnels().isEmpty() && permissionMissing()) {
                    throw HubFailure(HubError.LocalNetworkPermission, retryable = false)
                }
                attemptOwner = null
                val selected = selectRoute(routes, attemptNetwork, promoting?.preferred)
                val context = currentCoroutineContext()
                val selectedKey = endpointKey(selected.endpoint.url)
                val published = synchronized(lock) {
                    context.ensureActive()
                    if (network !== attemptNetwork) return
                    val tunnel = tunnelOf(selected)
                    if (tunnel == null && routes != directRoutes()) return@synchronized false
                    val owner = ownerFor(selected.endpoint)
                    routeOwner = selected to owner
                    attemptOwner = owner
                    _tunnel.value = tunnel
                    // A candidate discovered by racing must verify hello before API requests can use it.
                    if (routes.automaticRace && tunnel == null) openingDirectRoute = selected
                    else publishRoute(selected)
                    true
                }
                if (!published) continue
                runSocket(selected, attemptNetwork) {
                    synchronized(lock) {
                        if (_route.value === selected && network === attemptNetwork &&
                            _tunnel.value == null && !directRoutes().customOrder) {
                            routePreferences.confirm(attemptNetwork.transport, selectedKey)
                        }
                    }
                    openingDirectRoute = null
                    backoff = 1L
                    updateDiagnostics { it.copy(lastAttemptFailure = null) }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val context = currentCoroutineContext()
                var failure = HubFailure.from(error)
                if (failure.kind == HubError.Timeout && permissionMissing()) {
                    failure = HubFailure(HubError.LocalNetworkPermission, retryable = false, cause = failure)
                }
                val failedRoute = openingDirectRoute
                val recovered = synchronized(lock) {
                    context.ensureActive()
                    if (network !== attemptNetwork) return
                    clearRoute()
                    failedRoute != null && routes == directRoutes() &&
                        deferFailedDirectRoute(routes, attemptNetwork.transport, failedRoute, failure, promoting?.route)
                }
                if (failure.kind == HubError.Timeout) http.evictConnections()
                if (recovered) continue
                // A hub of the group refusing its credential is dropped; the next round tries the others at once.
                if (recordFailure(failure)) { backoff = 1L; continue }
                if (!failure.retryable || revoked) return
                // A restarting hub is back within seconds: retry soon and steadily, and do not count it toward the backoff.
                if (policy.restarting(restartSince, clockMillis())) {
                    waitToRetry(policy.restartDelay(restartAttempts++))
                    continue
                }
                val retryMillis = failure.retryAfterSeconds?.let { it.coerceAtMost(86400) * 1000 }
                    ?: (backoff * 1000 * Random.nextDouble(0.8, 1.0)).toLong()
                backoff = if (waitToRetry(retryMillis)) 1L else (backoff * 2).coerceAtMost(20)
            }
        }
    }

    private fun deferFailedDirectRoute(
        routes: DirectRoutes, transport: HubNetworkTransport, failed: HubRoute, failure: HubFailure, previous: HubRoute?,
    ): Boolean {
        val key = endpointKey(failed.endpoint.url)
        if (routePreferences.isDeferred(transport, key)) return false
        // A proxy can refuse a WebSocket upgrade even while another ingress accepts the same credential.
        // For a hub with no other ingress, keep the existing per-hub revocation behavior.
        val candidates = if (failure.kind == HubError.PairingExpired) {
            routes.candidates.zip(routes.identities).filter { (_, identity) -> identity.first == attemptOwner?.hubId }
                .map { it.first }
        } else routes.candidates
        if (candidates.none {
                val candidate = endpointKey(it.url)
                candidate != key && !routePreferences.isDeferred(transport, candidate)
            }) return false
        routePreferences.defer(transport, key)
        previous?.let { routePreferences.prefer(transport, endpointKey(it.endpoint.url)) }
        return true
    }

    /** Waits [millis] before the next attempt, saying when it is (the connection details' "Retrying in N s"). */
    private suspend fun waitToRetry(millis: Long): Boolean {
        updateDiagnostics { it.copy(nextRetryAt = Instant.now().plusMillis(millis).toString()) }
        val wait = CompletableDeferred<Unit>()
        retryWait = wait
        try { withTimeoutOrNull(millis) { wait.await() } }
        finally {
            if (retryWait === wait) retryWait = null
            updateDiagnostics { it.copy(nextRetryAt = null) }
        }
        return wait.isCompleted
    }

    private suspend fun runSocket(selected: HubRoute, attemptNetwork: HubNetwork, ready: () -> Unit): Unit = coroutineScope {
        // One attempt's mutable state. It groups the locals the runSocket lambda owned so the signal dispatch and
        // the large Text/Hello handling live in separate methods instead of growing this coroutine's lambda past
        // ART's 10,000 code-unit compile limit (#24344). Every field is the same local the original lambda owned.
        val state = SocketRunState(
            scope = this,
            messages = Channel(Channel.UNLIMITED, onUndeliveredElement = { (it as? Signal.Text)?.finish() }),
            admission = Any(),
            draining = AtomicBoolean(),
            previousDrain = lastDrain?.takeUnless { it.isCompleted },
            inputFull = AtomicBoolean(),
            canReplayOverflow = AtomicBoolean(),
            oversizedQueued = AtomicBoolean(),
            readerLifetime = Job(),
            activity = Channel(Channel.CONFLATED),
            lastReceived = AtomicLong(clockMillis()),
            dropRecorded = AtomicBoolean(),
            owner = ownerOf(selected),
            resumeFrom = resumePoint,
            socketNumber = socketCount.incrementAndGet(),
            attemptNetwork = attemptNetwork,
            pendingPing = AtomicReference(null),
        )
        resumed = false
        _heartbeat.value = Heartbeat(20, 15)
        _currentHello.value = null
        val ws = webSocketFactory.newWebSocket(
            authorized(socketUrl(selected.endpoint.baseUrl(), state.resumeFrom), state.owner).build(),
            object : WebSocketListener() {
                override fun onOpen(webSocket: WebSocket, response: Response) {
                    persona.core.contracts.DevProbe.socket("connected")
                    receivedSocket(state)
                    val fingerprint = response.handshake?.peerCertificates?.firstOrNull()?.publicKey?.encoded?.let {
                        Base64.getUrlEncoder().withoutPadding().encodeToString(MessageDigest.getInstance("SHA-256").digest(it))
                    // A successful TLS upgrade has already passed SpkiTrustManager.
                    } ?: http.seenPin(selected.endpoint.baseUrl()).takeIf { members.isNotEmpty() }
                        ?: state.owner.fingerprint?.takeIf { selected.endpoint.baseUrl().isHttps }
                    updateDiagnostics { it.copy(fingerprint = fingerprint) }
                    state.messages.trySend(Signal.Open)
                }
                override fun onMessage(webSocket: WebSocket, text: String) {
                    val boundary = synchronized(state.admission) {
                        if (state.inputFull.get() || !state.readerLifetime.isActive) return
                        receivedSocket(state)
                        if (text.length > MAX_FRAME_BYTES || text.utf8Size() > MAX_FRAME_BYTES) {
                            if (state.oversizedQueued.compareAndSet(false, true)) state.messages.trySend(Signal.Oversized)
                            return
                        }
                        val cost = (text.length * 2L).coerceAtLeast(16 * 1024L)
                        val budget = inputBudget.takeIf { it.reserve(cost) }
                        if (budget == null && state.canReplayOverflow.get() && cost <= MAX_BACKLOG_COST / 2) {
                            state.inputFull.set(true)
                            lastOverloadedSocket.accumulateAndGet(state.socketNumber, ::maxOf)
                            state.messages.trySend(Signal.Failed(HubFailure(HubError.Transport)))
                            return
                        }
                        val consumed = if (budget == null) CompletableDeferred<Unit>() else null
                        val frame = Signal.Text(text, cost, budget, consumed)
                        if (state.messages.trySend(frame).isFailure) frame.finish()
                        consumed
                    }
                    persona.core.contracts.DevProbe.frame {
                        val type = runCatching {
                            JsonCodec.parseToJsonElement(text).jsonObject["type"]?.jsonPrimitive?.contentOrNull ?: "unknown"
                        }.getOrDefault("unknown")
                        frame(type, text.toByteArray(Charsets.UTF_8).size.toLong())
                    }
                    if (boundary != null) {
                        try {
                            val consumed = runBlocking(state.readerLifetime) {
                                withTimeoutOrNull(BACKPRESSURE_TIMEOUT_MS) { boundary.await() }
                            }
                            if (consumed == null) retireSocket(state, webSocket)
                        } catch (_: CancellationException) { return }
                    }
                }
                override fun onMessage(webSocket: WebSocket, bytes: okio.ByteString) {
                    persona.core.contracts.DevProbe.frame("binary", bytes.size.toLong())
                    receivedSocket(state)
                }
                override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                    recordSocketDrop(state)
                    synchronized(lock) {
                        state.ended = true
                        if (socket === webSocket) _currentHello.value = null
                    }
                    // 1001 "going away": the hub is stopping (a deploy) and the next one takes over within seconds.
                    if (code == 1001) markRestart()
                    webSocket.close(code, null)
                    state.messages.trySend(Signal.Failed(HubFailure(HubError.Transport, "WebSocket closed ($code): $reason")))
                }
                override fun onClosed(webSocket: WebSocket, code: Int, reason: String) { recordSocketDrop(state) }
                override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                    recordSocketDrop(state)
                    synchronized(lock) {
                        state.ended = true
                        if (socket === webSocket) _currentHello.value = null
                    }
                    val error = response?.use { HubFailure.from(it) } ?: HubFailure.from(t)
                    state.messages.trySend(Signal.Failed(error))
                }
            },
        )
        val installed = synchronized(lock) {
            if (!isActive || network !== attemptNetwork || closed || revoked) false else {
                state.ws = ws
                socketDrop = { recordSocketDrop(state) }
                socket = ws
                mailbox = state.messages
                true
            }
        }
        if (!installed) {
            recordSocketDrop(state)
            state.readerLifetime.cancel()
            ws.cancel()
            state.messages.cancel()
            state.activity.close()
            return@coroutineScope
        }
        _weakNetwork.value = false
        val languageWatch = launch { persona.core.contracts.ClientLanguage.changes.drop(1).collect { state.messages.trySend(Signal.Language) } }
        val inactivity = launch {
            while (isActive) {
                val remaining = remainingLifetimeSocket(state)
                if (remaining <= 0) {
                    heartbeatTimedOutSocket(state, ws)
                    break
                }
                withTimeoutOrNull(remaining) { state.activity.receive() }
            }
        }
        val helloDeadline = launch {
            delay(15_000)
            if (!state.receivedHello) state.messages.send(Signal.Failed(HubFailure(HubError.Timeout)))
        }
        state.helloDeadline = helloDeadline
        val recheck = launch { recheckRoutes(state, selected, attemptNetwork) }
        try {
            dispatchSocketSignals(state, ready)
        } finally {
            languageWatch.cancel()
            inactivity.cancel()
            helloDeadline.cancel()
            recheck.cancel()
            state.syncing?.cancel()
            state.pingJob?.cancel()
            // OkHttp's failure callback is asynchronous and the outer close also shuts down its dispatcher. Record
            // this terminal socket locally before cancellation; the listener's later callback shares the same guard.
            recordSocketDrop(state)
            state.readerLifetime.cancel()
            ws.cancel()
            state.messages.cancel()
            if (state.draining.get() && state.queuedDelivery) {
                val drained = CompletableDeferred<Unit>()
                lastDrain = drained
                outgoing.trySend(Drained(drained))
            }
            state.activity.close()
            synchronized(lock) { if (socket === ws) { socket = null; _currentHello.value = null } }
            if (mailbox === state.messages) mailbox = null
        }
    }

    private suspend fun recheckRoutes(state: SocketRunState, selected: HubRoute, attemptNetwork: HubNetwork) {
        val selectedKey = endpointKey(selected.endpoint.url)
        val tunnel = tunnelOf(selected)
        if (tunnel?.always == true) return
        val transport = attemptNetwork.transport
        val rttRecheck = routePreferences.Recheck(transport, selectedKey)
        while (currentCoroutineContext().isActive) {
            delay(if (tunnel != null) tunnelRecheckMillis else recheckMillis)
            if (network !== attemptNetwork) return
            if (!foreground || _currentHello.value?.generation != state.socketNumber) {
                rttRecheck.reset()
                continue
            }
            val routes = directRoutes()
            val candidates = routes.candidates
            val position = candidates.indexOfFirst { endpointKey(it.url) == selectedKey }
            val preferred = when {
                tunnel != null -> {
                    // A fallback tunnel gives way once a direct address answers.
                    if (candidates.isEmpty()) continue
                    firstVerified(candidates, DIRECT_PROBE_MILLIS, routes.customOrder) ?: continue
                    null
                }
                position < 0 -> {
                    state.messages.send(Signal.Failed(HubFailure(HubError.Transport)))
                    return
                }
                routes.customOrder -> {
                    rttRecheck.reset()
                    if (position == 0) continue
                    firstVerified(candidates.take(position), HubRouteSelector.MANUAL_STEP_MILLIS, customOrder = true)
                        ?: continue
                    null
                }
                candidates.size == 1 -> {
                    rttRecheck.reset()
                    continue
                }
                else -> {
                    val samples = measureRoutes(listOf(candidates[position]) + candidates.filterIndexed { index, _ -> index != position })
                    val candidate = synchronized(lock) {
                        if (_route.value !== selected || network !== attemptNetwork || !foreground ||
                            _currentHello.value?.generation != state.socketNumber || directRoutes() != routes) {
                            rttRecheck.reset()
                            null
                        } else rttRecheck.challenger(samples)
                    }
                    candidate ?: continue
                }
            }
            if (restartConnection(RoutePromotion(selected, attemptNetwork, routes, state.socketNumber, preferred))) return
        }
    }

    private suspend fun firstVerified(candidates: List<Endpoint>, timeout: Long, customOrder: Boolean): HubRoute? =
        try { probeRoutes(candidates, timeout, customOrder) }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) { null }

    private suspend fun measureRoutes(candidates: List<Endpoint>): Map<String, Long> = buildMap {
        freshSelector.measure(candidates, DIRECT_PROBE_MILLIS).forEach { sample ->
            recordProbe(sample.endpoint, sample.elapsedMillis, sample.result)
            if (sample.result.isSuccess) put(endpointKey(sample.endpoint.url), sample.elapsedMillis)
        }
    }

    /** The signal collection loop: every [Signal] branch except the large Text decoding lives here. */
    private suspend fun dispatchSocketSignals(state: SocketRunState, ready: () -> Unit) {
        for (signal in state.messages) when (signal) {
            Signal.Open -> {
                publishState(ConnectionState.Updating)
            }
            Signal.Foreground -> {
                // Before the inactivity job wakes and measures the background silence against 45 s.
                val quiet = foreground && checkAliveAfterBackgroundSocket(state)
                state.activity.trySend(Unit)
                if ("client_hello" in state.features) state.ws!!.send(clientHello(state.features).toString())
                state.pingJob?.cancelAndJoin()
                state.pingJob = null
                state.pendingPing.set(null)
                if (foreground) probeSocket(state, state.ws!!, reconnectOnTimeout = quiet)
                else probeSocket(state, state.ws!!, immediate = false)
            }
            Signal.Language -> if ("client_hello" in state.features) state.ws!!.send(clientHello(state.features).toString())
            Signal.Wake -> {
                checkAliveAfterBackgroundSocket(state)
                state.pingJob?.cancelAndJoin()
                state.pingJob = null
                state.pendingPing.set(null)
                if ("app_ping" in state.features) probeSocket(state, state.ws!!, reconnectOnTimeout = true)
                else if (state.receivedHello) throw HubFailure(HubError.Transport)
            }
            Signal.Synced -> {
                if (state.draining.get()) continue
                state.synchronizedData = true
                ready()
                restartSince = null
                state.freshStream?.let { eventStream = it; state.freshStream = null }
                if (!_weakNetwork.value) onlineIfLiveSocket(state, state.ws!!)
                val previous = lastOverloadedSocket.get()
                if (previous in 1L until state.socketNumber) {
                    refreshVisibleSnapshotsSocket(state)
                    lastOverloadedSocket.compareAndSet(previous, 0)
                }
            }
            is Signal.ProbeResult -> {
                if (state.draining.get()) continue
                _weakNetwork.value = !signal.timely
                if (signal.timely && state.synchronizedData) {
                    onlineIfLiveSocket(state, state.ws!!)
                } else if (!signal.timely) {
                    _failure.value = HubFailure(HubError.Timeout)
                    // A slow answer on a live socket, not a drop: shown as soon as it always was.
                    publishState(ConnectionState.Connecting, policy.otherStateDelayMillis)
                }
            }
            is Signal.Failed -> throw signal.error
            Signal.Oversized -> {
                if (!state.receivedHello) throw HubFailure(HubError.Protocol, code = SocketSnapshot.HelloTooLarge, retryable = false)
                recoverUnavailableFrameSocket(state)
                state.oversizedQueued.set(false)
            }
            is Signal.Text -> try {
                handleSocketText(state, signal)
            } finally {
                signal.finish()
            }
        }
    }

    /** Decodes one text frame and applies its event; the per-frame budget is released by the caller's finally. */
    private suspend fun handleSocketText(state: SocketRunState, signal: Signal.Text) {
        val previousSeq = lastEventSeq.get()
        val raw = runCatching { JsonCodec.parseToJsonElement(signal.value) as? JsonObject }.getOrNull()
        val type = (raw?.get("type") as? JsonPrimitive)?.contentOrNull
        // Every broadcast carries its number (the hello's is where the stream stood, handled with it).
        if (type != "hello") (raw?.get("event_seq") as? JsonPrimitive)?.longOrNull?.let { seq ->
            lastEventSeq.accumulateAndGet(seq, ::maxOf)
        }
        if (type == "hub_restarting") {
            markRestart()
            return
        }
        if (raw != null && phoneMessageHandler?.invoke(raw) == true) return
        // Decoded from the tree parsed above: frames (a backlog of items is large) are read from text once.
        val event = raw?.let(ServerEvent::decode) ?: return
        when (event) {
            is Hello -> applySocketHello(state, raw, event)
            is ClientHelloAck -> if ("client_hello" in state.features && "heartbeat" in state.features &&
                event.heartbeat.interval > 0 && event.heartbeat.pongTimeout > 0) {
                _heartbeat.value = event.heartbeat
                state.activity.trySend(Unit)
                updateDiagnostics { it.copy(
                    heartbeatSeconds = event.heartbeat.interval, pongTimeoutSeconds = event.heartbeat.pongTimeout,
                    foregroundHeartbeatSeconds = if (foreground) event.heartbeat.interval else it.foregroundHeartbeatSeconds,
                    backgroundHeartbeatSeconds = if (!foreground) event.heartbeat.interval else it.backgroundHeartbeatSeconds,
                ) }
                state.pingJob?.cancelAndJoin()
                state.pingJob = null
                state.pendingPing.set(null)
                probeSocket(state, state.ws!!, immediate = foreground)
            }
            is EndpointsEvent -> {
                if (!state.owner.home) {
                    // Another hub's list: it never replaces this hub's own candidates or settings.
                    val hubId = state.owner.hubId!!
                    if (_memberEndpoints.value[hubId] != event.endpoints) {
                        _memberEndpoints.update { it + (hubId to event.endpoints) }
                        throw HubFailure(HubError.Transport)
                    }
                    return
                }
                deliverSocketEvent(state, signal, previousSeq, event)
                if (setAdvertisedEndpoints(event.endpoints)) throw HubFailure(HubError.Transport)
                return
            }
            is MessageSendStateEvent -> if (!state.receivedHello ||
                _currentHello.value?.takeIf { it.generation == state.socketNumber }?.hello?.messageSendState != 1) return
            is CountsEvent -> if (event.view != null && event.manager.isNotBlank()) {
                val incoming = event.view!!
                synchronized(countsViewsLock) {
                    val previous = latestCountsByManager[event.manager]
                    if (previous == null || previous.epoch != incoming.epoch || incoming.rev > previous.rev) {
                        latestCountsByManager[event.manager] = incoming
                    }
                }
            }
            is Pong -> state.pendingPing.get()?.takeIf { it.first == event.id }?.second?.complete(Unit)
            is ErrorEvent -> when (event.code) {
                SocketSnapshot.HelloTooLarge -> throw HubFailure(HubError.Protocol, code = event.code, retryable = false)
                SocketSnapshot.FrameUnavailable -> recoverUnavailableFrameSocket(state)
            }
            else -> Unit
        }
        deliverSocketEvent(state, signal, previousSeq,
            if (event is MessageSendStateEvent) event.copy(socketGeneration = state.socketNumber) else event)
    }

    /** Applies a hello: identity/feature checks, resume/replay state, advertised endpoints and the sync job. */
    private suspend fun applySocketHello(state: SocketRunState, raw: JsonObject, event: Hello) {
        val ws = state.ws ?: return
        if (state.owner.hubId != null && event.hubId != state.owner.hubId) {
            throw HubFailure(HubError.HubMismatch, retryable = false)
        }
        lastHello = event
        event.mesh?.hubs?.firstOrNull { it.center == true }?.hubId?.let { learnedCenter ->
            centerHubId = learnedCenter
        }
        state.features = event.features.toSet()
        _serverFeatures.value = state.features
        if (CountsViewFeature !in state.features) synchronized(countsViewsLock) { latestCountsByManager.clear() }
        _imageLimits.value = event.imageLimits ?: ImageLimitsTable.Standard
        if (!state.features.containsAll(config.requiredFeatures)) {
            throw HubFailure(HubError.Incompatible, retryable = false)
        }
        state.receivedHello = true
        synchronized(lock) {
            if (socket === ws && state.scope.isActive && network === state.attemptNetwork &&
                !closed && !revoked && !state.ended) {
                if (_route.value == null) routeOwner?.first?.let(::publishRoute)
                _currentHello.value = SocketHello(state.socketNumber, event)
            }
        }
        state.helloDeadline?.cancel()
        resumed = event.resumed == true && state.resumeFrom != null && event.eventStream == state.resumeFrom.first
        val waitToStartOver = !resumed && state.previousDrain?.isCompleted == false
        state.replayThrough = event.eventSeq?.takeIf { resumed && it > lastEventSeq.get() }
        if (!resumed) {
            // Starting over: what the gap missed is refetched, so the stream counts from here. It is
            // not resumable until that is done; a drop before then starts over again.
            if (!waitToStartOver) startedOver.set(state.socketNumber)
            eventStream = null
            lastEventSeq.set(event.eventSeq ?: 0)
            state.freshStream = event.eventStream
            surfaceHeldDrop()
        }
        // Resumed: the missed broadcasts follow and raise lastEventSeq themselves; jumping to
        // hello.event_seq now would skip them if this socket dropped during the replay.
        if (event.endpoints.isNotEmpty()) {
            if (state.owner.home) {
                setAdvertisedEndpoints(event.endpoints)
            } else _memberEndpoints.update { it + (state.owner.hubId!! to event.endpoints) }
        }
        if ("client_hello" in state.features) {
            state.notifyReplay = ws.send(clientHello(state.features).toString()) &&
                "ws_notify_replay_v1" in state.features && (raw["notify_replay"] as? JsonPrimitive)?.booleanOrNull == true
            state.canReplayOverflow.set(state.notifyReplay && state.replayThrough == null)
        }
        if (foreground) probeSocket(state, ws)
        else probeSocket(state, ws, immediate = false)
        if (state.syncing == null && !state.draining.get()) state.syncing = state.scope.launch {
            try {
                state.previousDrain?.await()
                if (waitToStartOver) startedOver.accumulateAndGet(state.socketNumber, ::maxOf)
                withTimeoutOrNull(8000) { onReady(this@OkHttpHubConnection) }
                state.messages.send(Signal.Synced)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) { state.messages.send(Signal.Failed(HubFailure.from(error))) }
        }
    }

    /** Queues one decoded event for the outgoing subscriber channel, choosing/awaiting its backlog budget. */
    private suspend fun deliverSocketEvent(
        state: SocketRunState,
        signal: Signal.Text,
        previousSeq: Long,
        event: ServerEvent,
    ) {
        val budget = if (deliveryBudget.reserve(signal.cost)) deliveryBudget else {
            if (!state.draining.get() && state.canReplayOverflow.get() && event !is Hello && signal.cost <= MAX_BACKLOG_COST / 2) {
                lastOverloadedSocket.accumulateAndGet(state.socketNumber, ::maxOf)
                lastEventSeq.set(previousSeq)
                throw HubFailure(HubError.Transport)
            }
            if (!state.draining.get() && deliveryBudget.reserveWithinDeadline(signal.cost)) deliveryBudget
            else {
                retireSocket(state, state.ws!!)
                signal.transferBudget() ?: boundaryBudget.also { it.awaitReserve(signal.cost) }
            }
        }
        enqueueSocket(state, event, signal.cost, budget)
        if (state.replayThrough?.let { lastEventSeq.get() >= it } == true) {
            state.replayThrough = null
            state.canReplayOverflow.set(state.notifyReplay)
        }
    }

    private fun receivedSocket(state: SocketRunState) {
        state.lastReceived.set(clockMillis())
        state.activity.trySend(Unit)
        updateDiagnostics { it.copy(lastReceivedAt = Instant.now().toString()) }
    }

    private fun recordSocketDrop(state: SocketRunState) {
        if (state.dropRecorded.compareAndSet(false, true)) persona.core.contracts.DevProbe.socket("dropped")
    }

    /**
     * Backpressure or an overloaded mailbox retires this socket: mark it draining, fail the loop with a timeout and
     * cancel the reader lifetime so the in-flight frame admission stops waiting.
     */
    private fun retireSocket(state: SocketRunState, webSocket: WebSocket) {
        synchronized(state.admission) {
            if (!state.readerLifetime.isActive || !state.draining.compareAndSet(false, true)) return
            state.inputFull.set(true)
            lastOverloadedSocket.accumulateAndGet(state.socketNumber, ::maxOf)
            state.messages.trySend(Signal.Failed(HubFailure(HubError.Timeout)))
            synchronized(lock) {
                state.ended = true
                if (socket === webSocket && !closed && !revoked) {
                    _currentHello.value = null
                    _failure.value = HubFailure(HubError.Timeout)
                    setState(ConnectionState.Connecting)
                }
            }
            webSocket.cancel()
            state.readerLifetime.cancel()
        }
    }

    private fun heartbeatTimedOutSocket(state: SocketRunState, ws: WebSocket) {
        if (inputBudget.hasPending) retireSocket(state, ws)
        else state.messages.trySend(Signal.Failed(HubFailure(HubError.Timeout)))
    }

    /** Application-level ping/pong probe loop; OkHttp has no control-ping callback, so app pings prove liveness. */
    private fun probeSocket(
        state: SocketRunState,
        ws: WebSocket,
        reconnectOnTimeout: Boolean = false,
        immediate: Boolean = true,
    ) {
        if (state.pingJob?.isActive == true || "app_ping" !in state.features) return
        state.pingJob = state.scope.launch {
            // OkHttp does not expose control ping callbacks. An application pong makes
            // background liveness observable without relying on hidden socket state.
            if (!immediate) delay(_heartbeat.value.interval * 1000L)
            do {
                val id = pingIds.incrementAndGet().toString()
                val pong = CompletableDeferred<Unit>()
                state.pendingPing.set(id to pong)
                if (!ws.send(buildJsonObject { put("type", "ping"); put("id", id) }.toString())) {
                    state.messages.send(Signal.Failed(HubFailure(HubError.Transport)))
                    return@launch
                }
                val start = clockMillis()
                val timeout = if (foreground) 5000L else _heartbeat.value.pongTimeout * 1000L
                val timely = withTimeoutOrNull(timeout) { pong.await(); true } == true && clockMillis() - start <= timeout
                state.pendingPing.set(null)
                state.messages.send(Signal.ProbeResult(timely))
                if (!timely && reconnectOnTimeout) {
                    heartbeatTimedOutSocket(state, ws)
                    return@launch
                }
                val interval = _heartbeat.value.interval * 1000L
                delay((interval - (clockMillis() - start)).coerceAtLeast(0))
            } while (isActive)
        }
    }

    private fun remainingLifetimeSocket(state: SocketRunState, front: Boolean = foreground): Long {
        // Legacy hubs only send control frames, which OkHttp consumes internally.
        // Keep their background behavior until application probes are supported.
        if (!front && "app_ping" !in state.features) return Long.MAX_VALUE
        val limit = if (front) 45_000L else
            (_heartbeat.value.interval.toLong() + _heartbeat.value.pongTimeout) * 1000L
        return limit - (clockMillis() - state.lastReceived.get())
    }

    private fun checkAliveSocket(state: SocketRunState) {
        if (remainingLifetimeSocket(state) <= 0) throw HubFailure(HubError.Timeout)
    }

    /**
     * On return to the front or a wake, silence within the background limit is normal (#4695): only that limit
     * fails here. Past the foreground one the clock starts over and returns true, so an unanswered ping decides.
     */
    private fun checkAliveAfterBackgroundSocket(state: SocketRunState): Boolean {
        if ("app_ping" !in state.features) { checkAliveSocket(state); return false }
        if (remainingLifetimeSocket(state, front = false) <= 0) throw HubFailure(HubError.Timeout)
        if (remainingLifetimeSocket(state) > 0) return false
        state.lastReceived.set(clockMillis())
        return true
    }

    private fun enqueueSocket(state: SocketRunState, event: ServerEvent, cost: Long, budget: BacklogBudget) {
        outgoing.trySend(Delivery(state.socketNumber, event, cost, budget)).getOrThrow()
        state.queuedDelivery = true
    }

    private suspend fun refreshVisibleSnapshotsSocket(state: SocketRunState) {
        if (state.draining.get()) return
        val cost = 16 * 1024L
        if (!deliveryBudget.reserveWithinDeadline(cost)) {
            retireSocket(state, state.ws ?: return)
            return
        }
        enqueueSocket(state, ErrorEvent(code = SocketSnapshot.RefreshVisible), cost, deliveryBudget)
    }

    private suspend fun recoverUnavailableFrameSocket(state: SocketRunState) {
        _failure.value = HubFailure(HubError.Protocol, code = SocketSnapshot.FrameUnavailable)
        eventStream = null
        state.freshStream = null
        refreshVisibleSnapshotsSocket(state)
    }

    private fun onlineIfLiveSocket(state: SocketRunState, ws: WebSocket) = synchronized(lock) {
        if (socket === ws && !state.draining.get()) {
            _failure.value = null
            publishState(ConnectionState.Online)
        }
    }

    /**
     * The per-attempt mutable state of one [runSocket]. These were locals of the big coroutine lambda; holding them
     * here lets the signal loop and the Text/Hello handling be separate member methods, each under ART's method
     * size limit (#24344), without changing any concurrency or ordering.
     */
    private class SocketRunState(
        val scope: CoroutineScope,
        val messages: Channel<Signal>,
        val admission: Any,
        val draining: AtomicBoolean,
        val previousDrain: CompletableDeferred<Unit>?,
        val inputFull: AtomicBoolean,
        val canReplayOverflow: AtomicBoolean,
        val oversizedQueued: AtomicBoolean,
        val readerLifetime: CompletableJob,
        val activity: Channel<Unit>,
        val lastReceived: AtomicLong,
        val dropRecorded: AtomicBoolean,
        val owner: Owner,
        val resumeFrom: Pair<String, Long>?,
        val socketNumber: Long,
        val attemptNetwork: HubNetwork,
        val pendingPing: AtomicReference<Pair<String, CompletableDeferred<Unit>>?>,
    ) {
        var queuedDelivery = false
        /** Under [OkHttpHubConnection.lock]: a queued hello must not revive proof after an OkHttp failure callback. */
        var ended = false
        var ws: WebSocket? = null
        var features: Set<String> = emptySet()
        var receivedHello = false
        var synchronizedData = false
        /** A stream this socket started over in: resumable once the data is in sync. */
        var freshStream: String? = null
        var replayThrough: Long? = null
        var notifyReplay = false
        var pingJob: Job? = null
        var syncing: Job? = null
        var helloDeadline: Job? = null
    }

    private fun clientHello(features: Set<String>) = buildJsonObject {
        put("type", "client_hello")
        put("platform", "android")
        put("version", config.version)
        put("client_protocol", HubCompat.ClientProtocol)
        put("min_hub_protocol", HubCompat.MinHubProtocol)
        config.deviceId?.let { put("device_id", it) }
        config.build?.let { put("build", it) }
        config.os?.let { put("os", it) }
        // The language the app shows (docs/protocol/i18n.md "Protocol"): this socket's notices, and the user's language.
        put("locale", persona.core.contracts.ClientLanguage.tag)
        putJsonArray("features") {
            (setOf("endpoints", "ws_notify", "app_ping", "elicitation", "approval_mirrors", persona.core.contracts.api.AgentMessageHoldFeature,
                persona.core.contracts.generated.ExtensionHubCapability.TOOL_VIEWS, ProtocolCompatibility.CAPABILITY, CountsViewFeature) + config.clientFeatures).forEach { add(it) }
            if ("ws_notify_replay_v1" in features) add("ws_notify_replay_v1")
        }
        if ("heartbeat" in features) {
            putJsonObject("heartbeat") {
                put("interval", config.heartbeatPolicy.interval(foreground, network.transport))
                put("pong_timeout", config.heartbeatPolicy.pongTimeoutSeconds)
            }
        }
    }

    /** The socket's URL; with the stream and last broadcast seen, so the hub replays what was missed (#1574). */
    internal fun socketUrl(base: HttpUrl, resumeFrom: Pair<String, Long>?): HttpUrl =
        base.hubUrl("/api/v1/ws").newBuilder().apply {
            addQueryParameter("features", "sessions_list,sessions_hierarchy,extension_ui_stream_v1,approval_mirrors,${ProtocolCompatibility.CAPABILITY},${persona.core.contracts.generated.ExtensionHubCapability.TOOL_VIEWS},$CountsViewFeature,${SocketSnapshot.Feature}")
            resumeFrom?.let { (stream, seq) ->
                addQueryParameter("event_stream", stream)
                addQueryParameter("event_seq", seq.toString())
            }
        }.build()

    /** The hub is restarting: retry quickly and keep showing Online for the restart's grace window. */
    private fun markRestart() = synchronized(lock) {
        val now = clockMillis()
        if (!policy.restarting(restartSince, now)) {
            restartSince = now
            restartAttempts = 0
        }
    }

    private fun authorized(url: HttpUrl, owner: Owner) = Request.Builder().url(url).header("Authorization", "Bearer ${owner.token}")

    private fun permissionMissing() = network.homeWifi && !network.localNetworkPermissionGranted

    /**
     * The enabled candidates in the order settings lists them, minus what local-network permission
     * rules out; then each other hub's of the group the same way, by its own route choices.
     */
    private fun usableEndpoints(overrides: EndpointOverrides = _overrides.value) = routes(overrides).map { it.first }

    private fun routes(overrides: EndpointOverrides = _overrides.value): List<Pair<Endpoint, Owner>> {
        val center = centerId
        val home = homeOwner()
        val own = if (homeExcluded) emptyList() else usable(candidates(overrides), overrides).map { it to home }
        val group = members.filter { synchronized(lock) { it.hubId !in excluded } }.flatMap { member ->
            usable(memberCandidates(member), member.overrides).map { it to memberOwner(member, center) }
        }
        val all = (own + group).distinctBy { endpointKey(it.first.url) }
        return all.filter { it.second.center } + all.filter { !it.second.center }
    }

    private fun usable(candidates: List<Endpoint>, overrides: EndpointOverrides) =
        arrangeEndpoints(candidates, overrides).filter { endpoint ->
            if (endpointKey(endpoint.url) in overrides.disabled) false
            else if (!permissionMissing()) true else {
                val host = runCatching { endpoint.baseUrl().host }.getOrNull()
                val literal = host?.let(::literalAddress)
                endpoint.kind != "lan" && host !in network.localHosts &&
                    (literal == null || literal.isLoopbackAddress || !http.localAddressPolicy.allows(literal))
            }
        }

    private fun memberCandidates(member: HubMember): List<Endpoint> {
        val advertised = _memberEndpoints.value[member.hubId].orEmpty()
        val base = if (member.token != null || advertised.isEmpty()) advertised + member.endpoints else advertised
        return mergeEndpoints(member.overrides.manual, base, http.localAddressPolicy)
    }

    /** Who answers at [endpoint], with which credential: this hub unless the group lists it under another hub. */
    private fun ownerFor(endpoint: Endpoint): Owner = tunnelRoutes[endpointKey(endpoint.url)]?.second
        ?: routes().firstOrNull { endpointKey(it.first.url) == endpointKey(endpoint.url) }?.second ?: homeOwner()

    /** The hub [hubId] as this connection tries it; null when it is not one of its hubs or refused its credential. */
    private fun ownerForHub(hubId: String): Owner? {
        if (hubId == config.hubId) return homeOwner().takeUnless { homeExcluded }
        val member = members.firstOrNull { it.hubId == hubId } ?: return null
        if (synchronized(lock) { hubId in excluded }) return null
        return memberOwner(member)
    }

    /**
     * Tells the client which hub's pin every TLS candidate must present (the client of a group trusts them all). All
     * candidates of every hub, disabled ones too, so a settings test is held to the same pin as the connection.
     */
    private fun syncPins() {
        if (members.isEmpty()) return http.expectPins(emptyMap())
        val pins = LinkedHashMap<HttpUrl, String>()
        fun add(endpoints: List<Endpoint>, pin: String?) = endpoints.forEach { endpoint ->
            val url = runCatching { endpoint.baseUrl() }.getOrNull() ?: return@forEach
            if (pin != null && url !in pins) pins[url] = pin
        }
        add(candidates(), config.fingerprint)
        members.forEach { add(memberCandidates(it), it.fingerprint) }
        http.expectPins(pins)
    }

    private fun memberOwner(member: HubMember, center: String? = centerId): Owner {
        val memberIsCenter = (center != null && member.hubId == center) || (center == null && member.center)
        return Owner(member.hubId, member.fingerprint, member.token ?: config.token, member.token != null, home = false, center = memberIsCenter)
    }

    private fun ownerOf(route: HubRoute?): Owner = routeOwner?.takeIf { route != null && it.first === route }?.second ?: homeOwner()

    private fun homeOwner(): Owner {
        val center = centerId
        val homeIsCenter = (center != null && config.hubId != null && config.hubId == center) || (center == null && config.center)
        return Owner(config.hubId, config.fingerprint, config.token, ownToken = true, home = true, center = homeIsCenter)
    }

    /** Pinned health probes; without other hubs exactly the single-hub probe. */
    private suspend fun probe(endpoint: Endpoint, fresh: Boolean = false): Health {
        // A replacement tunnel can listen on the same loopback address: never probe it through the old listener's connection.
        val isolatedPool = fresh || endpoint.kind == "ssh" || endpoint.kind == "proxy"
        if (members.isEmpty()) return http.health(endpoint, fresh = isolatedPool)
        val owner = ownerFor(endpoint)
        // HTTPS without a pin is only checked against the system CAs when the group's own pairing had no fingerprint.
        if (endpoint.baseUrl().isHttps && owner.fingerprint == null && !http.systemTrusted) {
            throw HubFailure(HubError.CertificateMismatch, retryable = false)
        }
        return http.health(endpoint, fresh = isolatedPool, expectedHubId = owner.hubId, expectedPin = owner.fingerprint)
    }

    /** The hub behind a route: id, pin, the credential to send and whether it is that hub's own. */
    private class Owner(val hubId: String?, val fingerprint: String?, val token: String, val ownToken: Boolean, val home: Boolean, val center: Boolean = false)

    /** Route legacy HTTP authentication failures through the same terminal state as live requests. */
    fun revoke() {
        if (recordFailure(HubFailure(HubError.PairingExpired, retryable = false), ownerOf(_route.value).takeIf { _route.value != null })) reconnect()
    }

    /**
     * Records [error]. Returns true when it was a group hub refusing its credential and only that hub was dropped
     * (the caller starts over with the others); false otherwise, including when the whole pairing is now revoked.
     * [refusedBy] is the hub the refused request went to; by default the one the connection last ran on.
     */
    private fun recordFailure(error: HubFailure, refusedBy: Owner? = null): Boolean {
        if (error.kind != HubError.PairingExpired || members.isEmpty()) {
            recordTerminal(error)
            return false
        }
        val owner: Owner
        val remaining: Boolean
        var toCancel: WebSocket? = null
        synchronized(lock) {
            if (revoked || closed) return false
            owner = refusedBy ?: attemptOwner ?: homeOwner()
            if (owner.home) homeExcluded = true
            else members.firstOrNull { it.hubId == owner.hubId }?.let { excluded[it.hubId] = it }
            remaining = routes().isNotEmpty() || usableTunnels().isNotEmpty()
            if (remaining) {
                _failure.value = error
                updateDiagnostics { it.copy(lastDisconnectReason = error.message, lastAttemptFailure = endpointResultLabel(error.kind)) }
                toCancel = socket
                socket = null
                clearRoute()
                publishState(if (network.available) ConnectionState.Connecting else ConnectionState.WaitingForNetwork)
            }
        }
        toCancel?.cancel()
        if (!remaining) recordTerminal(error)
        notifyRevoked(owner)
        return remaining
    }

    private fun notifyRevoked(owner: Owner) = onMemberRevoked(owner.hubId.orEmpty(), owner.ownToken)

    private fun recordTerminal(error: HubFailure) {
        var toCancel: WebSocket? = null
        synchronized(lock) {
            if (revoked) return
            _failure.value = error
            updateDiagnostics { it.copy(lastDisconnectReason = error.message, lastAttemptFailure = endpointResultLabel(error.kind)) }
            // A socket that went silent was already gone for a long while: say so at once, unless the hub is restarting.
            if (error.kind == HubError.Timeout && !policy.restarting(restartSince, clockMillis())) setState(ConnectionState.Connecting)
            when (error.kind) {
                HubError.PairingExpired -> {
                    revoked = true
                    runner?.cancel()
                    toCancel = socket
                    socket = null
                    clearRoute()
                    publishState(ConnectionState.Revoked)
                }
                HubError.CertificateMismatch, HubError.HubMismatch -> publishState(ConnectionState.CertificateMismatch)
                HubError.LocalNetworkPermission -> publishState(ConnectionState.NeedsLocalNetworkPermission)
                else -> publishState(if (network.available) ConnectionState.Connecting else ConnectionState.WaitingForNetwork)
            }
        }
        toCancel?.cancel()
    }

    /**
     * Publishes [value]. A change away from Online is held back (#1574) — Connecting / Updating for the drop's grace
     * (longer while the hub restarts), anything else for [ReconnectPolicy.otherStateDelayMillis] — counted from when
     * Online was first held, so a reconnect that keeps changing between Connecting and Updating does not extend it.
     * [graceMillis] overrides the hold. Online and Revoked are published at once.
     */
    private fun publishState(value: ConnectionState, graceMillis: Long? = null) = synchronized(lock) {
        if (revoked && value != ConnectionState.Revoked) return@synchronized
        if (value == ConnectionState.Revoked || value == ConnectionState.Online ||
            _state.value != ConnectionState.Online && pendingState == null) {
            setState(value)
            return@synchronized
        }
        val now = clockMillis()
        val since = heldSince ?: now.also { heldSince = it }
        val connecting = value == ConnectionState.Connecting || value == ConnectionState.Updating
        val deadline = since + (graceMillis ?: policy.graceMillis(connecting, policy.restarting(restartSince, now)))
        if (pendingState != null && stateTarget == value && stateDeadline == deadline) return@synchronized
        pendingState?.cancel()
        stateTarget = value
        stateDeadline = deadline
        lateinit var job: Job
        job = scope.launch(start = CoroutineStart.LAZY) {
            delay((deadline - clockMillis()).coerceAtLeast(0))
            synchronized(lock) { if (pendingState === job) setState(value) }
        }
        pendingState = job
        job.start()
    }

    /** Publishes [value] now, dropping any held change. Callers hold [lock]. */
    private fun setState(value: ConnectionState) {
        pendingState?.cancel()
        pendingState = null
        stateTarget = null
        heldSince = null
        _state.value = value
    }

    /**
     * A socket that did not resume the event stream after a drop the user would have seen before the grace window
     * existed: show Updating now, so what reacts to coming back Online refetches what the gap missed, as it always did.
     */
    private fun surfaceHeldDrop() = synchronized(lock) {
        val since = heldSince ?: return@synchronized
        if (pendingState != null && !revoked && policy.surfaceFreshStart(clockMillis() - since)) setState(ConnectionState.Updating)
    }

    /**
     * Whether the connection is actively connecting, catching up, or holding Online in a reconnect grace on an
     * available system network (#1574). False when explicitly offline, revoked, closed, or in a non-retryable error.
     */
    fun canWaitToSend(): Boolean = synchronized(lock) {
        if (closed || revoked || !network.available) return@synchronized false
        if (_failure.value?.retryable == false) return@synchronized false
        val current = _state.value
        val target = stateTarget
        current in ConnectingOrOnlineStates && (pendingState == null || target in ConnectingOrOnlineStates)
    }

    /** Remaining milliseconds of the #1574 Online drop/restart grace window, or 0 when not holding Online. */
    fun reconnectGraceRemainingMillis(): Long = synchronized(lock) {
        if (!canWaitToSend() || _state.value != ConnectionState.Online) return@synchronized 0L
        val now = clockMillis()
        if (pendingState != null) {
            if (stateTarget != ConnectionState.Connecting && stateTarget != ConnectionState.Updating) return@synchronized 0L
            return@synchronized (stateDeadline - now).coerceAtLeast(0L)
        }
        policy.graceMillis(connecting = true, restarting = policy.restarting(restartSince, now))
    }

    /**
     * How long (in milliseconds) a message aged [messageAgeMillis] keeps showing Sending while waiting for the route
     * and catch-up to finish: the longer of the connection's #1574 Online drop/restart grace (8 s, or 30 s for a
     * planned hub restart) and the message's own short connect grace ([ReconnectPolicy.sendConnectGraceMillis], 5 s)
     * while actively connecting on an available network. Zero as soon as the system network is unavailable.
     */
    fun sendGraceRemainingMillis(messageAgeMillis: Long): Long = synchronized(lock) {
        if (!canWaitToSend()) return@synchronized 0L
        val reconnectGrace = reconnectGraceRemainingMillis()
        val connectGrace = (policy.sendConnectGraceMillis - messageAgeMillis.coerceAtLeast(0L)).coerceAtLeast(0L)
        maxOf(reconnectGrace, connectGrace)
    }

    override fun close() {
        val toCancel: WebSocket?
        synchronized(lock) {
            if (closed) return
            closed = true
            _networkAvailable.value = false
            // Record this socket's terminal event before its callback dispatcher is stopped. Otherwise the first drop
            // can be delivered after a later diagnostics sink is installed, attributing an old socket to a new owner.
            socketDrop?.invoke()
            socketDrop = null
            runner?.cancel()
            toCancel = socket
            socket = null
            clearRoute()
            scope.cancel()
        }
        toCancel?.cancel()
        http.close()
        closeTunnels(forget = false)
    }

    companion object {
        /** How often a direct connection checks for a better verified route. */
        const val RECHECK_MILLIS = 300_000L
        /** How long the hub has to answer its health check through a tunnel that just came up. */
        const val TUNNEL_PROBE_MILLIS = 10_000L
        /** How long an address has to answer while the socket goes through a tunnel. */
        const val DIRECT_PROBE_MILLIS = 3_000L
        private val ConnectingOrOnlineStates = setOf(
            ConnectionState.Online, ConnectionState.Connecting, ConnectionState.Updating,
        )
    }

    private class BacklogBudget {
        private val used = MutableStateFlow(0L)
        val hasPending: Boolean get() = used.value > 0
        fun reserve(cost: Long): Boolean {
            while (true) {
                val before = used.value
                if (cost > MAX_BACKLOG_COST - before) return false
                if (used.compareAndSet(before, before + cost)) return true
            }
        }
        suspend fun awaitReserve(cost: Long) {
            check(cost <= MAX_BACKLOG_COST)
            while (!reserve(cost)) used.first { it <= MAX_BACKLOG_COST - cost }
        }
        suspend fun reserveWithinDeadline(cost: Long): Boolean {
            var acquired = false
            try {
                withTimeoutOrNull(BACKPRESSURE_TIMEOUT_MS) { awaitReserve(cost); acquired = true }
                return acquired
            } catch (cancelled: CancellationException) {
                if (acquired) release(cost)
                throw cancelled
            }
        }
        fun release(cost: Long) { used.update { it - cost } }
    }

    private sealed interface Signal {
        data object Open : Signal
        data object Oversized : Signal
        data object Foreground : Signal
        data object Wake : Signal
        /** Settings › Language or the phone's language changed: say hello again with the new locale. */
        data object Language : Signal
        data object Synced : Signal
        data class ProbeResult(val timely: Boolean) : Signal
        class Text(val value: String, val cost: Long, private var budget: BacklogBudget?, private val consumed: CompletableDeferred<Unit>?) : Signal {
            fun transferBudget() = budget.also { budget = null }
            fun finish() {
                transferBudget()?.release(cost)
                consumed?.complete(Unit)
            }
        }
        data class Failed(val error: HubFailure) : Signal
    }
}
