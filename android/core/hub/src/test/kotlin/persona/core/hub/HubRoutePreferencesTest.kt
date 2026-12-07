package persona.core.hub

import persona.core.contracts.Endpoint
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class HubRoutePreferencesTest {
    private val first = Endpoint("https://first.example.test")
    private val second = Endpoint("https://second.example.test")
    private val third = Endpoint("https://third.example.test")
    private val firstKey = endpointKey(first.url)
    private val secondKey = endpointKey(second.url)
    private val thirdKey = endpointKey(third.url)
    private val wifi = HubNetworkTransport.Wifi

    @Test fun verifiedPreferencesAreTransportScopedAndExpire() {
        var now = 0L
        val preferences = HubRoutePreferences { now }
        val candidates = listOf(first, second, third)
        preferences.observe(wifi, mapOf(firstKey to 130L, secondKey to 30L, thirdKey to 60L))
        preferences.prefer(wifi, secondKey)
        preferences.observe(HubNetworkTransport.Cellular, mapOf(thirdKey to 70L, firstKey to 40L))
        preferences.prefer(HubNetworkTransport.Cellular, firstKey)
        assertEquals(listOf(second, third, first), preferences.order(wifi, candidates))
        assertEquals(listOf(first, third, second), preferences.order(HubNetworkTransport.Cellular, candidates))
        assertEquals(candidates, preferences.order(HubNetworkTransport.Other, candidates))
        assertEquals(listOf(third, first), preferences.order(wifi, listOf(first, third)))
        now += 31 * 60_000
        assertEquals(candidates, preferences.order(wifi, candidates))
    }

    @Test fun oneSpikeSmallGainsAndAlternatingChallengersDoNotSwitch() {
        val preferences = HubRoutePreferences { 0L }
        val recheck = preferences.Recheck(wifi, firstKey)
        fun measure(active: Long, second: Long, third: Long) =
            recheck.challenger(mapOf(firstKey to active, secondKey to second, thirdKey to third))

        assertNull(measure(110, 92, 100))
        assertNull(measure(310, 45, 300))
        assertNull(measure(100, 90, 110))
        assertNull(measure(350, 300, 20))
        assertNull(measure(350, 20, 300))
        assertEquals(secondKey, measure(350, 20, 310))
    }

    @Test fun absoluteAndRelativeSavingsMustBothPass() {
        val preferences = HubRoutePreferences { 0L }
        val recheck = preferences.Recheck(wifi, firstKey)
        repeat(4) {
            assertNull(recheck.challenger(mapOf(firstKey to 120L, secondKey to 80L)))
            assertNull(recheck.challenger(mapOf(firstKey to 900L, secondKey to 750L)))
        }
    }

    @Test fun currentRouteFailureMustRepeatWithTheSameVerifiedAlternative() {
        val preferences = HubRoutePreferences { 0L }
        val recheck = preferences.Recheck(wifi, firstKey)
        assertNull(recheck.challenger(mapOf(secondKey to 90L)))
        assertNull(recheck.challenger(emptyMap()))
        assertNull(recheck.challenger(mapOf(secondKey to 90L)))
        assertNull(recheck.challenger(mapOf(thirdKey to 110L)))
        assertEquals(thirdKey, recheck.challenger(mapOf(thirdKey to 120L)))
    }
}
