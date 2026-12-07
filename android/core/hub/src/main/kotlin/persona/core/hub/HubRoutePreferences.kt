package persona.core.hub

import persona.core.contracts.Endpoint

/** In-memory routing hints for one hub connection. Every dial still verifies the endpoint. */
internal class HubRoutePreferences(private val clockMillis: () -> Long) {
    private data class Sample(val rtt: Double, val at: Long)
    private class History {
        val samples = LinkedHashMap<String, Sample>()
        var preferred: String? = null
        val deferred = LinkedHashMap<String, Long>()
    }

    private val histories = HubNetworkTransport.entries.associateWith { History() }

    fun order(transport: HubNetworkTransport, candidates: List<Endpoint>): List<Endpoint> {
        val history = history(transport)
        return candidates.sortedWith(
            compareBy<Endpoint> { endpointKey(it.url) != history.preferred }
                .thenBy { history.samples[endpointKey(it.url)]?.rtt ?: Double.POSITIVE_INFINITY }
        )
    }

    fun observe(transport: HubNetworkTransport, samples: Map<String, Long>) {
        val history = history(transport)
        val now = clockMillis()
        for ((key, elapsed) in samples) {
            val previous = history.samples.remove(key)
            val rtt = previous?.let { (it.rtt + elapsed) / 2 } ?: elapsed.toDouble()
            history.samples[key] = Sample(rtt, now)
        }
        while (history.samples.size > MAX_ROUTES) history.samples.remove(history.samples.keys.first())
    }

    fun prefer(transport: HubNetworkTransport, key: String) {
        histories.getValue(transport).preferred = key
    }

    fun confirm(transport: HubNetworkTransport, key: String) {
        histories.getValue(transport).deferred.remove(key)
        prefer(transport, key)
    }

    /** A route that failed after health but before finishing an automatic dial temporarily yields to others. */
    fun defer(transport: HubNetworkTransport, key: String) {
        val history = history(transport)
        history.deferred.remove(key)
        history.deferred[key] = clockMillis()
        while (history.deferred.size > MAX_ROUTES) history.deferred.remove(history.deferred.keys.first())
        if (history.preferred == key) history.preferred = null
    }

    fun isDeferred(transport: HubNetworkTransport, key: String): Boolean = key in history(transport).deferred

    private fun history(transport: HubNetworkTransport): History = histories.getValue(transport).apply {
        val now = clockMillis()
        samples.values.removeAll { now - it.at >= HISTORY_MILLIS }
        deferred.values.removeAll { now - it >= HANDOFF_COOLDOWN_MILLIS }
        if (preferred !in samples) preferred = null
    }

    /** A separate streak per live socket. Only successful probes from this round can challenge it. */
    inner class Recheck(private val transport: HubNetworkTransport, private val active: String) {
        private var previousChallenger: String? = null

        fun challenger(samples: Map<String, Long>): String? {
            observe(transport, samples)
            val history = history(transport)
            val current = samples[active]
            val average = history.samples[active]?.rtt
            val next = samples.keys.asSequence().filter { key ->
                key != active && key !in history.deferred && (current == null || (
                    materiallyFaster(samples.getValue(key).toDouble(), current.toDouble()) &&
                        average != null && history.samples[key]?.let { materiallyFaster(it.rtt, average) } == true
                    ))
            }.minByOrNull { history.samples[it]?.rtt ?: Double.POSITIVE_INFINITY }
            val confirmed = next != null && next == previousChallenger
            previousChallenger = next
            return next.takeIf { confirmed }
        }

        fun reset() { previousChallenger = null }
    }

    private companion object {
        const val MAX_ROUTES = 32
        const val HISTORY_MILLIS = 30 * 60_000L
        const val HANDOFF_COOLDOWN_MILLIS = 15 * 60_000L
        const val MIN_GAIN_MILLIS = 50.0
        const val MIN_GAIN_FRACTION = 0.25

        fun materiallyFaster(alternative: Double, active: Double): Boolean {
            val gain = active - alternative
            return gain >= MIN_GAIN_MILLIS && gain >= active * MIN_GAIN_FRACTION
        }
    }
}
