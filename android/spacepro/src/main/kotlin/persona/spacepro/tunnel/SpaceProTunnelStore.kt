package persona.spacepro.tunnel

import android.content.Context
import java.util.Base64
import kotlinx.serialization.json.Json
import persona.core.contracts.api.SshRoute
import persona.spacepro.state.SecureHubStore

/** Where Space Pro keeps its SSH key and route; [SpaceProTunnelStore] on the headset, a map in tests. */
internal interface TunnelStorage {
    /** The device key's seed; null when none was made yet. Throws when one exists but cannot be read. */
    fun loadSeed(): ByteArray?

    fun saveSeed(seed: ByteArray): Boolean

    /** The saved route; null when there is none or it cannot be read. */
    fun loadRoute(): SshRoute?

    /** Null removes it. */
    fun saveRoute(route: SshRoute?): Boolean
}

/** The device key exists but cannot be decrypted: it is reported, never silently replaced. */
internal class UnreadableSeed : Exception("The SSH key cannot be read")

/**
 * Space Pro's SSH key and route (docs/operations/network.md "Connecting to hub through SSH"), encrypted with the same
 * Android Keystore key as the hub token ([SecureHubStore]) in their own preferences, so unpairing a hub keeps both:
 * the route is how this headset reaches its hub, and the key is what the SSH server knows it by. The app does not
 * allow backups, and a Keystore key never leaves the device.
 */
internal class SpaceProTunnelStore(context: Context) : TunnelStorage {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    override fun loadSeed(): ByteArray? {
        val encrypted = prefs.getString(KEY_SEED, null) ?: return null
        val seed = SecureHubStore.decryptToken(encrypted)?.let { runCatching { Base64.getDecoder().decode(it) }.getOrNull() }
        if (seed == null || seed.size != SEED_BYTES) throw UnreadableSeed()
        return seed
    }

    override fun saveSeed(seed: ByteArray): Boolean {
        val encrypted = SecureHubStore.encryptToken(Base64.getEncoder().encodeToString(seed)) ?: return false
        return prefs.edit().putString(KEY_SEED, encrypted).commit()
    }

    override fun loadRoute(): SshRoute? {
        val encrypted = prefs.getString(KEY_ROUTE, null) ?: return null
        val json = SecureHubStore.decryptToken(encrypted) ?: return null
        return runCatching { JSON.decodeFromString(SshRoute.serializer(), json) }.getOrNull()
    }

    override fun saveRoute(route: SshRoute?): Boolean {
        if (route == null) return prefs.edit().remove(KEY_ROUTE).commit()
        val encrypted = SecureHubStore.encryptToken(JSON.encodeToString(SshRoute.serializer(), route)) ?: return false
        return prefs.edit().putString(KEY_ROUTE, encrypted).commit()
    }

    private companion object {
        const val PREFS_NAME = "persona_spacepro_tunnel"
        const val KEY_SEED = "ssh_seed_enc"
        const val KEY_ROUTE = "ssh_route_enc"
        const val SEED_BYTES = 32
        val JSON = Json { ignoreUnknownKeys = true }
    }
}
