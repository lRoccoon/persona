package persona.core.hub

import persona.core.contracts.Endpoint
import persona.core.contracts.Health
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.selects.onTimeout
import kotlinx.coroutines.selects.select as selectEvent
import kotlinx.coroutines.withTimeoutOrNull

private sealed interface PickAnswer {
    data class Reached(val candidate: HubRoute.Candidate) : PickAnswer
    data class Missed(val candidate: HubRoute.Candidate) : PickAnswer
    data object GraceOver : PickAnswer
}

data class HubRoute(val endpoint: Endpoint, val health: Health) {
    data class Candidate(
        val endpoint: Endpoint,
        val hub: String? = null,
        val center: Boolean = false,
    ) {
        constructor(url: String, hub: String? = null, center: Boolean = false) :
            this(Endpoint(url), hub, center)
    }

    companion object {
        /** How long a member that answered first waits for the center to answer too. */
        const val CENTER_GRACE_MILLIS = 1500L

        fun centerId(config: HubConnectionConfig, members: List<HubMember>): String? =
            config.centerHubId ?: if (config.center) config.hubId else members.firstOrNull { it.center }?.hubId

        /**
         * Asks every candidate at once and takes the center when it answers, else the quickest that answers:
         * a member that answers first is taken once every center probe failed, or once [graceMillis] went by
         * without the center answering. None answering: the first (the center when there is one).
         */
        suspend fun pick(
            candidates: List<Candidate>,
            graceMillis: Long = CENTER_GRACE_MILLIS,
            probe: suspend (Candidate) -> Boolean,
        ): Candidate? = coroutineScope {
            if (candidates.isEmpty()) return@coroutineScope null
            if (candidates.size == 1) return@coroutineScope candidates.first()

            val channel = Channel<PickAnswer>(Channel.UNLIMITED)
            var centersLeft = candidates.count { it.center }
            var member: Candidate? = null
            var graceJob: Job? = null

            val probeJobs = candidates.map { candidate ->
                launch {
                    val reached = try {
                        probe(candidate)
                    } catch (e: CancellationException) {
                        throw e
                    } catch (_: Exception) {
                        false
                    }
                    channel.send(if (reached) PickAnswer.Reached(candidate) else PickAnswer.Missed(candidate))
                }
            }

            try {
                var completedProbes = 0
                while (completedProbes < candidates.size) {
                    val answer = channel.receive()
                    if (answer is PickAnswer.GraceOver) {
                        if (member != null) return@coroutineScope member
                        continue
                    }
                    completedProbes++
                    when (answer) {
                        is PickAnswer.Reached -> {
                            if (answer.candidate.center || centersLeft == 0) {
                                return@coroutineScope answer.candidate
                            }
                            if (member == null) {
                                member = answer.candidate
                                graceJob = launch {
                                    delay(graceMillis)
                                    channel.send(PickAnswer.GraceOver)
                                }
                            }
                        }
                        is PickAnswer.Missed -> {
                            if (answer.candidate.center) {
                                centersLeft--
                            }
                            if (centersLeft == 0 && member != null) {
                                return@coroutineScope member
                            }
                        }
                        PickAnswer.GraceOver -> Unit
                    }
                }
                member ?: candidates.first()
            } finally {
                graceJob?.cancel()
                probeJobs.forEach { it.cancel() }
                channel.close()
            }
        }
    }
}

class HubRouteSelector internal constructor(
    private val clockMillis: () -> Long,
    private val probe: suspend (Endpoint) -> Health,
) {
    constructor(http: HubHttpClient, clockMillis: () -> Long = { System.nanoTime() / 1_000_000 }) :
        this(clockMillis, { http.health(it) })

    internal data class Measurement(val endpoint: Endpoint, val elapsedMillis: Long, val result: Result<HubRoute>)

    /**
     * Starts pinned health probes in order, advancing after a failure or [staggerMillis] without an answer.
     * The first verified answer stops new probes. An overlapping probe can still win with a faster measured
     * RTT, within a bounded comparison window. Manual ordering keeps the first verified answer.
     * [probeTimeoutMillis] bounds each probe independently.
     */
    @OptIn(ExperimentalCoroutinesApi::class)
    suspend fun select(
        ordered: List<Endpoint>,
        probeTimeoutMillis: Long? = null,
        staggerMillis: Long = STEP_MILLIS,
        compareOverlappingRtt: Boolean = true,
        onProbeMeasured: (Endpoint, Long, Result<HubRoute>) -> Unit = { _, _, _ -> },
        onProbe: (Endpoint, Result<HubRoute>) -> Unit = { _, _ -> },
    ): HubRoute = coroutineScope {
        val candidates = ordered.distinctBy { endpointKey(it.url) }
        if (candidates.isEmpty()) throw HubFailure(HubError.Unreachable)

        val pending = candidates.iterator()
        val inFlight = mutableMapOf<Endpoint, Long>()
        val failures = mutableMapOf<Endpoint, HubFailure>()
        val results = Channel<Measurement>(Channel.UNLIMITED)
        val probes = mutableListOf<Job>()
        var lastStarted: Endpoint? = null
        var nextStart = 0L
        var winner: Measurement? = null
        var compareUntil = 0L

        fun startNext() {
            val endpoint = pending.next()
            val started = clockMillis()
            lastStarted = endpoint
            nextStart = started + staggerMillis
            inFlight[endpoint] = started
            probes += launch(start = CoroutineStart.UNDISPATCHED) {
                results.send(measure(endpoint, probeTimeoutMillis, started))
            }
        }

        try {
            while (inFlight.isNotEmpty() || winner == null && pending.hasNext()) {
                if (inFlight.isEmpty()) {
                    startNext()
                    continue
                }
                val best = winner
                val deadline = if (best == null) nextStart.takeIf { pending.hasNext() } else {
                    // Even the most recently started probe cannot beat the best RTT after this deadline.
                    minOf(compareUntil, inFlight.values.max() + best.elapsedMillis)
                }
                val measurement = selectEvent<Measurement?> {
                    results.onReceive { it }
                    if (deadline != null) onTimeout((deadline - clockMillis()).coerceAtLeast(0)) { null }
                }
                if (measurement == null) {
                    if (winner != null) break
                    startNext()
                    continue
                }
                val (endpoint, elapsed, result) = measurement
                inFlight.remove(endpoint)
                onProbeMeasured(endpoint, elapsed, result)
                onProbe(endpoint, result)
                val error = result.exceptionOrNull()
                if (error == null) {
                    if (!compareOverlappingRtt) return@coroutineScope result.getOrThrow()
                    if (best == null) compareUntil = clockMillis() + STEP_MILLIS
                    if (best == null || elapsed < best.elapsedMillis) winner = measurement
                } else {
                    failures[endpoint] = HubFailure.from(error)
                    if (endpoint == lastStarted) nextStart = clockMillis()
                }
            }
            winner?.result?.getOrThrow()
                ?: throw (worst(candidates.mapNotNull { endpoint -> failures[endpoint]?.let { endpoint to it } })
                    ?: HubFailure(HubError.Unreachable))
        } finally {
            probes.forEach { it.cancel() }
            results.cancel()
        }
    }

    /** Measures every candidate concurrently for comparable samples on the current network. */
    internal suspend fun measure(ordered: List<Endpoint>, probeTimeoutMillis: Long): List<Measurement> = coroutineScope {
        ordered.distinctBy { endpointKey(it.url) }.map { endpoint ->
            async { measure(endpoint, probeTimeoutMillis, clockMillis()) }
        }.awaitAll()
    }

    private suspend fun measure(endpoint: Endpoint, timeoutMillis: Long?, started: Long): Measurement {
        val result = try {
            val health = if (timeoutMillis == null) probe(endpoint)
                else withTimeoutOrNull(timeoutMillis) { probe(endpoint) } ?: throw HubFailure(HubError.Timeout)
            Result.success(HubRoute(endpoint, health))
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            Result.failure(HubFailure.from(error))
        }
        return Measurement(endpoint, (clockMillis() - started).coerceAtLeast(0), result)
    }

    companion object {
        /** Head start for each automatic candidate, also the maximum wait to compare overlapping probes. */
        const val STEP_MILLIS = 200L
        /** An explicitly ordered candidate gets the same head start as before. */
        internal const val MANUAL_STEP_MILLIS = 1000L

        /**
         * The failure that says the most about why no candidate passed: a pinned endpoint's mismatch, then another hub
         * answering, then Access, then a proxied address's certificate (#2622), else the first in probe order.
         *
         * A private address (LAN IPv4, ULA, link-local, `.local`) only names the hub on the network it was seen on. On
         * any other network, at work or on a hotspot, the same address can be a different device, and its certificate
         * or hub id says nothing about the hub. A mismatch there counts as that route being unreachable, retried like
         * any network error, unless only private addresses were tried: then nothing else could say more.
         */
        internal fun worst(failures: List<Pair<Endpoint, HubFailure>>): HubFailure? {
            if (failures.isEmpty()) return null
            val onlyPrivate = failures.all { (endpoint, _) -> endpoint.isPrivate() }
            val ranked = failures.map { (endpoint, failure) ->
                if (onlyPrivate || !endpoint.isPrivate() || failure.code == PROXY_CERTIFICATE ||
                    (failure.kind != HubError.CertificateMismatch && failure.kind != HubError.HubMismatch)) failure
                else HubFailure(HubError.Unreachable, code = PRIVATE_ADDRESS_MISMATCH, detail = endpoint.url, cause = failure)
            }
            return ranked.firstOrNull { it.kind == HubError.CertificateMismatch && it.code != PROXY_CERTIFICATE }
                ?: ranked.firstOrNull { it.kind == HubError.HubMismatch }
                ?: ranked.firstOrNull { it.kind == HubError.AccessRejected || it.kind == HubError.AccessRequired }
                ?: ranked.firstOrNull { it.code == PROXY_CERTIFICATE }
                ?: ranked.first()
        }

        private fun Endpoint.isPrivate() = kind == "lan" || endpointKind(url) == "lan"
    }
}

/** A private address answered with another certificate or hub: likely a different device on this network. */
const val PRIVATE_ADDRESS_MISMATCH = "private_address_mismatch"
