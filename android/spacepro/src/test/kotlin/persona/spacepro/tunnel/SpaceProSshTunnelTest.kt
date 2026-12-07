package persona.spacepro.tunnel

import java.io.IOException
import java.net.InetAddress
import java.net.ServerSocket
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshRoute
import persona.core.contracts.api.TunnelException
import persona.core.contracts.api.TunnelKind
import persona.core.contracts.api.TunnelProblem
import persona.core.hub.PairedHub
import persona.core.hub.tunnel.HubTunnel
import persona.core.hub.tunnel.SshTimings
import persona.spacepro.state.SpatialAppController

class SpaceProSshTunnelTest {
    private class MemoryStorage(
        var seed: ByteArray? = null,
        var route: SshRoute? = null,
        private val unreadable: Boolean = false,
    ) : TunnelStorage {
        var seedWrites = 0
        override fun loadSeed(): ByteArray? = if (unreadable) throw UnreadableSeed() else seed?.copyOf()
        override fun saveSeed(seed: ByteArray): Boolean {
            seedWrites++
            this.seed = seed.copyOf()
            return true
        }
        override fun loadRoute(): SshRoute? = route
        override fun saveRoute(route: SshRoute?): Boolean {
            this.route = route
            return true
        }
    }

    private val confirmed = SshRoute("ssh.example.com", 2222, "persona", "192.0.2.5", 18660, hostKey = "SHA256:abc", hostKeyAlgorithm = "ED25519")
    private val link = "http://192.0.2.5:18660"

    private fun tunnel(storage: TunnelStorage, opened: MutableList<HubTunnel> = mutableListOf(), base: String = "http://127.0.0.1:40001") =
        SpaceProSshTunnel(SshTimings(connectMillis = 2_000, openMillis = 2_000)).apply {
            attach(storage)
            openTunnel = { tunnel -> opened += tunnel; base }
        }

    private fun paired(address: String, vararg candidates: String) =
        PairedHub("hub-a", "device-token", "device-1", address, "fp", listOf(address) + candidates)

    @Test fun theDeviceKeyIsMadeOnceAndKeptAcrossRestarts() = runBlocking {
        val storage = MemoryStorage()
        val first = tunnel(storage)
        first.loadKey()
        val key = first.form.value.deviceKey!!.publicKey
        assertTrue(key.startsWith("ssh-ed25519 "))
        assertTrue(key.endsWith(" persona-PICO-Space-Pro"))
        val second = tunnel(storage)
        second.loadKey()
        assertEquals(key, second.form.value.deviceKey!!.publicKey)
        assertEquals(1, storage.seedWrites)
    }

    @Test fun anUnreadableKeyIsReportedNeverReplaced() = runBlocking {
        val storage = MemoryStorage(unreadable = true)
        val tunnel = tunnel(storage)
        tunnel.loadKey()
        assertTrue(tunnel.form.value.keyUnavailable)
        assertNull(tunnel.form.value.deviceKey)
        assertEquals(0, storage.seedWrites)
    }

    @Test fun theAuthorizedKeysLineOnlyForwardsToTheTarget() = runBlocking {
        val tunnel = tunnel(MemoryStorage())
        tunnel.loadKey()
        tunnel.edit(targetHost = "192.0.2.5")
        val line = tunnel.form.value.authorizedKeysLine!!
        assertTrue(line, line.startsWith("restrict,port-forwarding,permitopen=\"192.0.2.5:18660\" ssh-ed25519 "))
    }

    @Test fun theFormTakesDefaultsAndKeepsAPinOnlyForTheSameServer() {
        val typed = SshTunnelForm(host = " jump ", user = "me").route!!
        assertEquals(22, typed.port)
        assertEquals(SshRoute.DEFAULT_TARGET_HOST to SshRoute.DEFAULT_TARGET_PORT, typed.targetHost to typed.targetPort)
        assertNull(SshTunnelForm(host = "jump", user = "me", port = "70000").route)
        assertNull(SshTunnelForm(host = "jump").route)

        val form = SshTunnelForm.of(confirmed)
        assertEquals("SHA256:abc", form.route!!.hostKey)
        assertNull(form.copy(host = "other.example.com").route!!.hostKey)
        assertNull(form.copy(port = "22").route!!.hostKey)
    }

    @Test fun onlyAConfirmedRouteIsUsed() {
        assertTrue(tunnel(MemoryStorage(route = confirmed.copy(hostKey = null))).tunnelsFor("hub-a", link).isEmpty())
        val tunnels = tunnel(MemoryStorage(route = confirmed)).tunnelsFor("hub-a", link)
        assertEquals(1, tunnels.size)
        assertEquals("hub-a" to TunnelKind.Ssh, tunnels[0].hubId to tunnels[0].kind)
        assertEquals(link, tunnels[0].hubAddress)
    }

    @Test fun pairingTriesTheLinkFirstAndTakesTheTunnelWhenNoAddressAnswered() = runBlocking {
        val opened = mutableListOf<HubTunnel>()
        val tunnel = tunnel(MemoryStorage(route = confirmed), opened)
        val asked = mutableListOf<List<String>>()
        var throughTunnel = 0
        val result = tunnel.pair(listOf(link, "https://192.0.2.5:18662"), loopbackLink = false, onTunnel = { throughTunnel++ }) { addresses, onStage ->
            asked += addresses
            onStage(PairingStage.Probe)
            if (addresses.first() == link) throw IOException("timeout")
            paired(addresses.first(), "https://192.0.2.5:18662", "http://198.51.100.9:18660")
        }
        assertEquals(listOf(listOf(link, "https://192.0.2.5:18662"), listOf("http://127.0.0.1:40001")), asked)
        assertEquals(1, throughTunnel)
        assertEquals(listOf(SpaceProSshTunnel.PAIRING_HUB_ID to link), opened.map { it.hubId to it.hubAddress })
        // Saved under the link's addresses and the hub's own, never the tunnel's loopback port.
        assertEquals(link, result.address)
        assertEquals(listOf(link, "https://192.0.2.5:18662", "http://198.51.100.9:18660"), result.candidates)
        assertEquals("device-token", result.token)
    }

    @Test fun aCodeThatReachedTheHubIsNotSentAgainThroughTheTunnel() = runBlocking {
        val opened = mutableListOf<HubTunnel>()
        val tunnel = tunnel(MemoryStorage(route = confirmed), opened)
        try {
            tunnel.pair(listOf(link), loopbackLink = false, onTunnel = {}) { _, onStage ->
                onStage(PairingStage.Probe)
                onStage(PairingStage.ExchangeCredentials)
                throw IOException("pairing code expired")
            }
            fail("pairing should fail")
        } catch (expected: IOException) {
            assertEquals("pairing code expired", expected.message)
        }
        assertTrue(opened.isEmpty())
    }

    @Test fun alwaysUseSshPairsThroughTheTunnelFirst() = runBlocking {
        val tunnel = tunnel(MemoryStorage(route = confirmed.copy(always = true)))
        val asked = mutableListOf<List<String>>()
        val result = tunnel.pair(listOf(link), loopbackLink = false, onTunnel = {}) { addresses, _ ->
            asked += addresses
            paired(addresses.first())
        }
        assertEquals(listOf(listOf("http://127.0.0.1:40001")), asked)
        assertEquals(link, result.address)
    }

    @Test fun withoutARouteOrForAnAdbLinkPairingStaysDirect() = runBlocking {
        for ((storage, loopback) in listOf(MemoryStorage() to false, MemoryStorage(route = confirmed.copy(always = true)) to true)) {
            val opened = mutableListOf<HubTunnel>()
            val tunnel = tunnel(storage, opened)
            try {
                tunnel.pair(listOf("http://127.0.0.1:18660"), loopbackLink = loopback, onTunnel = {}) { _, _ -> throw IOException("refused") }
                fail("pairing should fail")
            } catch (expected: IOException) {
                assertEquals("refused", expected.message)
            }
            assertTrue(opened.isEmpty())
        }
    }

    @Test fun aTunnelFailureEndsPairingAndPointsAtTheTunnelSection() = runBlocking {
        val tunnel = SpaceProSshTunnel().apply {
            attach(MemoryStorage(route = confirmed.copy(always = true)))
            openTunnel = { throw TunnelException(TunnelProblem.NotAuthorized) }
        }
        try {
            tunnel.pair(listOf(link), loopbackLink = false, onTunnel = {}) { _, _ -> fail("no address to pair at"); throw IllegalStateException() }
            fail("pairing should fail")
        } catch (failure: TunnelException) {
            assertEquals(TunnelProblem.NotAuthorized, failure.problem)
            assertEquals(SpatialAppController.SSH_TUNNEL_FAILED, SpatialAppController.formatPairingFailure(failure))
        }
    }

    @Test fun savingTheSwitchAndDeletingReachTheConnection() = runBlocking {
        val storage = MemoryStorage(route = confirmed)
        val tunnel = tunnel(storage)
        val changes = mutableListOf<SshRoute?>()
        tunnel.onRouteChanged = { changes += it }

        assertTrue(tunnel.setAlways(true))
        assertTrue(storage.route!!.always)
        assertEquals(listOf<SshRoute?>(confirmed.copy(always = true)), changes)
        assertTrue(tunnel.form.value.justSaved)
        tunnel.edit(user = "someone")
        assertFalse(tunnel.form.value.justSaved)

        assertTrue(tunnel.delete())
        assertNull(storage.route)
        assertNull(tunnel.form.value.saved)
        assertNull(changes.last())
        assertTrue(tunnel.tunnelsFor("hub-a", link).isEmpty())
    }

    @Test fun anUnreachableServerIsNotSaved() = runBlocking {
        val storage = MemoryStorage()
        val tunnel = tunnel(storage)
        tunnel.edit(host = "127.0.0.1", port = closedPort().toString(), user = "persona")
        assertFalse(tunnel.testAndSave())
        val form = tunnel.form.value
        assertTrue(form.problem.toString(), form.problem is TunnelProblem.SshUnreachable)
        assertFalse(form.testing)
        assertNull(storage.route)
    }

    private fun closedPort() = ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { it.localPort }
}
