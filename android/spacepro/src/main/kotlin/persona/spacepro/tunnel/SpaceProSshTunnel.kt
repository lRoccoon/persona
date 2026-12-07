package persona.spacepro.tunnel

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshDeviceKey
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.SshRoute
import persona.core.contracts.api.TunnelException
import persona.core.contracts.api.TunnelKind
import persona.core.contracts.api.TunnelProblem
import persona.core.contracts.api.TunnelState
import persona.core.hub.PairedHub
import persona.core.hub.endpointKey
import persona.core.hub.tunnel.HubTunnel
import persona.core.hub.tunnel.HubWays
import persona.core.hub.tunnel.SshIdentity
import persona.core.hub.tunnel.SshTimings

/** How the headset's SSH tunnel is doing, as Settings › Connection shows it. */
data class SshTunnelStatus(
    /** The tunnel to the paired hub (the pairing tunnel while none is paired); null while it is closed. */
    val state: TunnelState? = null,
    /** The live connection is up. */
    val online: Boolean = false,
    /** The live connection goes through the tunnel right now. */
    val routed: Boolean = false,
)

/**
 * Settings › Connection › SSH tunnel as typed, the phone's form (`feature/settings` `SshTunnelForm`): empty ports and an
 * empty target take the defaults.
 */
data class SshTunnelForm(
    val saved: SshRoute? = null,
    val host: String = "",
    val port: String = "",
    val user: String = "",
    val targetHost: String = "",
    val targetPort: String = "",
    val always: Boolean = false,
    val testing: Boolean = false,
    /** Why the last test failed; null when it worked or none ran. */
    val problem: TunnelProblem? = null,
    val saveFailed: Boolean = false,
    /** The last test or switch saved the route; cleared by the next edit. */
    val justSaved: Boolean = false,
    /** [TunnelProblem.HostKeyUnknown] or [TunnelProblem.HostKeyChanged]: the user confirms the server's key before it is saved. */
    val question: TunnelProblem? = null,
    val deviceKey: SshDeviceKey? = null,
    val keyUnavailable: Boolean = false,
    val status: SshTunnelStatus = SshTunnelStatus(),
) {
    /** Null while a field is missing or out of range. A pinned key carries over only while the server stays the same. */
    val route: SshRoute? get() {
        val port = portOrDefault(port, 22) ?: return null
        val targetPort = portOrDefault(targetPort, SshRoute.DEFAULT_TARGET_PORT) ?: return null
        if (host.isBlank() || user.isBlank()) return null
        val typed = SshRoute(host.trim(), port, user.trim(), targetHost.trim().ifEmpty { SshRoute.DEFAULT_TARGET_HOST }, targetPort, always = always)
        return typed.copy(hostKey = pinned?.hostKey, hostKeyAlgorithm = pinned?.hostKeyAlgorithm)
    }

    /** The saved route while the server typed is still its server: its confirmed key holds. */
    val pinned: SshRoute? get() = saved?.takeIf {
        !it.hostKey.isNullOrEmpty() && it.host.trim() == host.trim() && it.port == portOrDefault(port, 22)
    }

    val canTest: Boolean get() = route != null && !testing

    /** The authorized_keys line for the target as typed. */
    val authorizedKeysLine: String? get() = deviceKey?.authorizedKeysLine(
        targetHost.trim().ifEmpty { SshRoute.DEFAULT_TARGET_HOST },
        portOrDefault(targetPort, SshRoute.DEFAULT_TARGET_PORT) ?: SshRoute.DEFAULT_TARGET_PORT,
    )

    override fun toString(): String = "SshTunnelForm(saved=${saved?.label}, testing=$testing, problem=$problem, status=$status)"

    companion object {
        /** Defaults stay empty, shown as the fields' placeholders. */
        fun of(saved: SshRoute?) = SshTunnelForm(
            saved = saved,
            host = saved?.host.orEmpty(),
            port = saved?.port?.takeUnless { it == 22 }?.toString().orEmpty(),
            user = saved?.user.orEmpty(),
            targetHost = saved?.targetHost?.takeUnless { it == SshRoute.DEFAULT_TARGET_HOST }.orEmpty(),
            targetPort = saved?.targetPort?.takeUnless { it == SshRoute.DEFAULT_TARGET_PORT }?.toString().orEmpty(),
            always = saved?.always ?: false,
        )

        private fun portOrDefault(text: String, default: Int): Int? =
            if (text.isBlank()) default else text.trim().toIntOrNull()?.takeIf { it in 1..65535 }
    }
}

/**
 * The headset's SSH tunnel (docs/operations/network.md "Connecting to hub through SSH"; docs/android/pico-space-pro.md
 * "Connecting through an SSH tunnel"): one route for the hub this headset pairs with, used for pairing as well as the
 * live connection, and the device key the SSH server knows the headset by. The tunnels themselves are the phone's
 * ([HubWays]); the live connection picks its way with them ([HubTunnel.of]).
 */
internal class SpaceProSshTunnel(
    sshTimings: SshTimings = SshTimings(),
) : AutoCloseable {
    @Volatile private var storage: TunnelStorage? = null
    @Volatile private var identity: SshIdentity? = null
    private val identityLock = Mutex()
    val ways = HubWays(identity = ::loadIdentity, sshTimings = sshTimings)

    private val _form = MutableStateFlow(SshTunnelForm())
    val form: StateFlow<SshTunnelForm> = _form.asStateFlow()

    private data class Shown(val hubId: String? = null, val online: Boolean = false, val routed: Boolean = false)
    private val shown = MutableStateFlow(Shown())

    /** The form with the tunnel's status, collected while Settings shows it. */
    val view: Flow<SshTunnelForm> = combine(_form, ways.states, shown) { form, states, hub ->
        form.copy(status = SshTunnelStatus(states[(hub.hubId ?: PAIRING_HUB_ID) to TunnelKind.Ssh], hub.online, hub.routed))
    }

    /** The saved route changed (saved, switched, removed): the live connection takes it. */
    @Volatile var onRouteChanged: (SshRoute?) -> Unit = {}

    /** Brings a tunnel up as the hub's loopback base URL; tests stand in for the SSH server. */
    internal var openTunnel: suspend (HubTunnel) -> String = { ways.open(it) }

    /** Reads the saved route; until then there is none. */
    fun attach(storage: TunnelStorage) {
        if (this.storage != null) return
        this.storage = storage
        val saved = runCatching { storage.loadRoute() }.getOrNull()
        _form.update { SshTunnelForm.of(saved).copy(deviceKey = it.deviceKey, keyUnavailable = it.keyUnavailable) }
    }

    /** The route the connection may use: saved, with a confirmed server key. */
    fun saved(): SshRoute? = _form.value.saved?.takeIf { it.usable }

    /** The hub's tunnels for its connection's config. */
    fun tunnelsFor(hubId: String, hubAddress: String): List<HubTunnel> = HubTunnel.of(hubId, hubAddress, saved(), null)

    /** The hub Settings shows the tunnel of (null: the pairing tunnel), and how its connection is doing. */
    fun show(hubId: String?, online: Boolean = false, routed: Boolean = false) {
        shown.value = Shown(hubId, online, routed)
    }

    /**
     * Pairs at the link's [addresses], or through the tunnel when a route is saved and none of them answered (first,
     * with Always use SSH): a headset away from the hub's network has no other way to pair. A code that reached the hub
     * is never sent again through the tunnel; it is used up. A loopback link ([loopbackLink], `adb reverse`) never
     * takes the tunnel. [redeem] pairs at the addresses it is given and reports each stage; [onTunnel] says pairing
     * goes through the tunnel now.
     */
    suspend fun pair(
        addresses: List<String>,
        loopbackLink: Boolean,
        onTunnel: () -> Unit,
        redeem: suspend (addresses: List<String>, onStage: (PairingStage) -> Unit) -> PairedHub,
    ): PairedHub {
        val route = saved()?.takeUnless { loopbackLink }
        if (route == null || !route.always) {
            var reachedHub = false
            try {
                return redeem(addresses) { stage -> if (stage != PairingStage.Probe) reachedHub = true }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Exception) {
                if (route == null || reachedHub) throw failure
            }
        }
        onTunnel()
        var paired = false
        try {
            val base = openTunnel(HubTunnel(PAIRING_HUB_ID, addresses.first(), ssh = route))
            val result = redeem(listOf(base)) {}
            paired = true
            return restoreAddresses(result, base, addresses)
        } finally {
            // The hub's own tunnel takes over under its id; a failure stays on show in Settings › Connection.
            ways.close(PAIRING_HUB_ID, TunnelKind.Ssh, forget = paired)
        }
    }

    /** Makes the device key the first time; shown as the authorized_keys line. */
    suspend fun loadKey() {
        try {
            val key = loadIdentity().deviceKey
            _form.update { it.copy(deviceKey = key, keyUnavailable = false) }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) { _form.update { it.copy(keyUnavailable = true) } }
    }

    fun edit(host: String? = null, port: String? = null, user: String? = null, targetHost: String? = null, targetPort: String? = null) =
        _form.update {
            it.copy(host = host ?: it.host, port = port ?: it.port, user = user ?: it.user,
                targetHost = targetHost ?: it.targetHost, targetPort = targetPort ?: it.targetPort, problem = null, saveFailed = false,
                justSaved = false)
        }

    /** With nothing else changed on a saved tunnel the switch is saved at once; otherwise with the next test. */
    suspend fun setAlways(on: Boolean): Boolean {
        _form.update { it.copy(always = on, problem = null, saveFailed = false, justSaved = false) }
        val now = _form.value
        val saved = now.saved?.takeIf { it.usable } ?: return false
        val switched = saved.copy(always = on)
        if (now.testing || now.route != switched) return false
        return save(switched)
    }

    /**
     * Signs in and opens the hub's address once, then saves the route with the key the server showed. A key not pinned
     * yet, or another one, is asked about first ([SshTunnelForm.question]); [trust] is the key the user confirmed.
     */
    suspend fun testAndSave(trust: SshHostKey? = null): Boolean {
        val now = _form.value
        val typed = now.route ?: return false
        if (now.testing) return false
        val route = trust?.let { typed.copy(hostKey = it.fingerprint, hostKeyAlgorithm = it.algorithm) } ?: typed
        _form.update { it.copy(testing = true, problem = null, saveFailed = false, justSaved = false, question = null) }
        try {
            val seen = try { ways.verifySsh(route) }
            catch (failure: TunnelException) {
                val problem = failure.problem
                if (problem is TunnelProblem.HostKeyUnknown || problem is TunnelProblem.HostKeyChanged) _form.update { it.copy(question = problem) }
                else _form.update { it.copy(problem = problem) }
                return false
            }
            return save(route.copy(hostKey = seen.fingerprint, hostKeyAlgorithm = seen.algorithm))
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) {
            _form.update { it.copy(saveFailed = true) }
            return false
        } finally { _form.update { it.copy(testing = false) } }
    }

    fun dismissQuestion() = _form.update { it.copy(question = null) }

    suspend fun delete(): Boolean = save(null)

    private suspend fun save(route: SshRoute?): Boolean {
        val store = storage
        val stored = store != null && withContext(Dispatchers.IO) { runCatching { store.saveRoute(route) }.getOrDefault(false) }
        if (!stored) {
            _form.update { it.copy(saveFailed = true) }
            return false
        }
        _form.update {
            if (route == null) SshTunnelForm(deviceKey = it.deviceKey, keyUnavailable = it.keyUnavailable)
            else it.copy(saved = route, justSaved = true)
        }
        // New settings: a failure that waited for the user is dialled again.
        ways.unblock(PAIRING_HUB_ID, TunnelKind.Ssh)
        shown.value.hubId?.let { ways.unblock(it, TunnelKind.Ssh) }
        onRouteChanged(route)
        return true
    }

    private suspend fun loadIdentity(): SshIdentity = identity ?: identityLock.withLock {
        identity ?: withContext(Dispatchers.IO) {
            val store = storage ?: throw TunnelException(TunnelProblem.KeyUnavailable)
            val seed = try { store.loadSeed() } catch (failure: Exception) { throw TunnelException(TunnelProblem.KeyUnavailable, failure) }
                ?: SshIdentity.generateSeed().also { if (!store.saveSeed(it)) throw TunnelException(TunnelProblem.KeyUnavailable) }
            SshIdentity(seed, SshIdentity.comment(DEVICE_NAME)).also { identity = it }
        }
    }

    override fun close() = ways.close()

    companion object {
        /** The id a tunnel opened for pairing runs under until the hub's own is known. */
        const val PAIRING_HUB_ID = "pairing"
        const val DEVICE_NAME = "PICO Space Pro"

        /**
         * [paired] came back through the pairing tunnel at [tunnelBase]: the hub is saved under the link's addresses
         * ([linkAddresses]) and the ones it listed, never the tunnel's loopback port, which the next tunnel may not get.
         */
        fun restoreAddresses(paired: PairedHub, tunnelBase: String, linkAddresses: List<String>): PairedHub {
            val tunnel = endpointKey(tunnelBase)
            val kept = (linkAddresses + paired.candidates).filter { it.isNotBlank() && endpointKey(it) != tunnel }
                .distinctBy(::endpointKey)
            val address = kept.firstOrNull() ?: return paired
            return paired.copy(address = address, candidates = kept)
        }
    }
}
