package persona.core.hub

import persona.core.contracts.ErrorBody
import persona.core.contracts.JsonCodec
import java.io.IOException
import java.net.ConnectException
import java.net.NoRouteToHostException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.security.cert.CertificateException
import javax.net.ssl.SSLPeerUnverifiedException
import okhttp3.Response
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

enum class HubError {
    AddressNotFound, ConnectionRefused, Unreachable, Timeout, CertificateMismatch,
    PairingExpired, Incompatible, TlsRequired, HubMismatch, LocalNetworkPermission,
    NoNetwork, RateLimited, Server, Protocol, Transport,
    /** Cloudflare Access in front of the hub stopped the request: no service token set ([HubHttpClient.access]). */
    AccessRequired,
    /** Cloudflare Access refused the service token that was sent. */
    AccessRejected,
}

class HubFailure(
    val kind: HubError,
    override val message: String = kind.name,
    override val status: Int? = null,
    override val code: String? = null,
    val retryable: Boolean = true,
    override val delivered: String? = null,
    override val retryAfterSeconds: Long? = null,
    cause: Throwable? = null,
    /** The input the hub refused (`field` of its error body) and its reason (`message`), when it names one. */
    val field: String? = null,
    val detail: String? = null,
    /** The hub's whole error body (at most 64 KB), for a caller that reads more of it (a card's 409 carries the card). */
    val body: String? = null,
    /** The node's own words when the hub said [message] in the app's language instead (`detail` of its body, #5514). */
    val original: String? = null,
    val requestId: String? = null,
    /** Blocking terminal dialog title reported by the node or hub on a `dialog_open` refusal. */
    override val dialog: String? = null,
    /** Localized plain-language explanation written by the hub naming the computer, cause, and remedy. */
    val userMessage: String? = null,
    /** Target computer display name reported by the hub error body, when known. */
    val machineName: String? = null,
    override val todoId: String? = null,
    override val todoTitle: String? = null,
    override val todoUrl: String? = null,
    override val recorded: Boolean = false,
    /** Target Agent computer reported on a terminal refusal, when known. */
    override val machineId: String? = null,
    /** Target Agent session reported on a terminal refusal, when known. */
    override val sessionId: String? = null,
) : IOException(message, cause), persona.core.contracts.api.HubCodedFailure {
    override val rawBody: String? get() = body
    companion object {
        fun from(error: Throwable): HubFailure {
            if (error is HubFailure) return error
            val causes = generateSequence(error) { it.cause }.take(16).toList()
            causes.filterIsInstance<HubFailure>().firstOrNull()?.let { return it }
            val kind = when {
                causes.any(::isPinRejection) -> HubError.CertificateMismatch
                causes.any { it is UnknownHostException } -> HubError.AddressNotFound
                causes.any { it is NoRouteToHostException } -> HubError.Unreachable
                causes.any { it is ConnectException } -> HubError.ConnectionRefused
                causes.any { it is SocketTimeoutException } -> HubError.Timeout
                else -> HubError.Transport
            }
            return HubFailure(kind, retryable = kind != HubError.CertificateMismatch, cause = error)
        }

        /**
         * The hub's certificate was there and is not the paired one: [SpkiTrustManager] refused it (a
         * [CertificateException] under the handshake failure) or the hostname verifier did (another group member's pin,
         * [SSLPeerUnverifiedException]). A handshake cut short (EOF, a reset, a timeout — a restarting hub behind a port
         * proxy accepts the TCP connection and drops it) is a network error to retry, not a changed certificate (#1250).
         */
        private fun isPinRejection(error: Throwable) =
            error is SSLPeerUnverifiedException || error is CertificateException

        private const val MaxErrorBodyBytes = 64L * 1024

        /** The failure a refused [response] stands for; public for modules' own hub calls (`:module:*`, #13433). */
        fun from(response: Response, requireReadableBody: Boolean = false): HubFailure {
            val raw = if (requireReadableBody) {
                val error = response.peekBody(MaxErrorBodyBytes + 1)
                if (error.contentLength() > MaxErrorBodyBytes)
                    throw HubFailure(HubError.Protocol, status = response.code)
                error.string()
            } else runCatching {
                response.peekBody(MaxErrorBodyBytes + 1).use { if (it.contentLength() <= MaxErrorBodyBytes) it.string() else null }
            }.getOrNull()
            val body = raw?.let { runCatching { JsonCodec.decodeFromString<ErrorBody>(it) }.getOrNull() }
            // A structured refusal may omit display text. Keep its code before classifying the status.
            val wireCode = body?.code ?: raw?.let {
                val obj = runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull()
                (obj?.get("code") as? JsonPrimitive)?.takeIf { code -> code.isString }?.content
            }
            val path = response.request.url.encodedPath
            val knowledge = path == "/api/v1/kb" || path.startsWith("/api/v1/kb/") || path == "/api/v1/kb-search" ||
                path == "/api/v1/recordings" || path.startsWith("/api/v1/recordings/")
            // Pre-code hubs returned this exact internal refusal. No substring matching or unrelated routes.
            val code = if (knowledge && response.code == 503 && body?.code == "internal" && body.detail == "the knowledge base is off")
                "kb_disabled" else wireCode
            val kind = when {
                code == "tls_required" -> HubError.TlsRequired
                // A coded 403 refuses this request (a read-only device, a grant, `declined`, an expired install preview's
                // `this_machine_only`, a credential not usable from this source); only 401 says the credential is gone
                // (#4692). A 403 without a code (an old hub) still ends the pairing.
                response.code == 403 && code != null -> HubError.Server
                response.code == 401 || response.code == 403 -> HubError.PairingExpired
                code == "incompatible" || code == persona.core.contracts.api.HubCompat.CodeAppTooOld ||
                    code == persona.core.contracts.api.HubCompat.CodeHubTooOld -> HubError.Incompatible
                response.code == 429 -> HubError.RateLimited
                else -> HubError.Server
            }
            val terminal = kind in setOf(HubError.PairingExpired, HubError.Incompatible, HubError.TlsRequired) ||
                code in setOf("kb_disabled", "kb_read_only")
            return HubFailure(
                kind, body?.error ?: "HTTP ${response.code}", response.code, code,
                retryable = !terminal && (body?.retryable ?: (response.code >= 500 || response.code in setOf(408, 429))),
                delivered = body?.delivered,
                recorded = body?.recorded == true,
                retryAfterSeconds = response.header("Retry-After")?.toLongOrNull()?.coerceAtLeast(0),
                field = body?.field, detail = body?.message, body = raw, original = body?.detail,
                requestId = response.header("X-Request-Id"),
                dialog = body?.dialog?.trim()?.takeIf { it.isNotEmpty() },
                machineId = body?.machineId?.trim()?.takeIf { it.isNotEmpty() },
                sessionId = body?.sessionId?.trim()?.takeIf { it.isNotEmpty() },
                userMessage = body?.userMessage?.trim()?.takeIf { it.isNotEmpty() },
                machineName = body?.machineName?.trim()?.takeIf { it.isNotEmpty() },
                todoId = body?.todoId?.trim()?.takeIf { it.isNotEmpty() },
                todoTitle = body?.todoTitle?.trim()?.takeIf { it.isNotEmpty() },
                todoUrl = body?.todoUrl?.trim()?.takeIf { it.isNotEmpty() },
            )
        }
    }
}
