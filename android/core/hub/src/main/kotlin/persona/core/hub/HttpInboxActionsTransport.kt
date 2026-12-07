package persona.core.hub

import persona.core.contracts.JsonCodec
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.RequestManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import java.util.concurrent.TimeUnit

/** Resolve the active route per call; credentials and scope must belong to that route. */
class HttpInboxActionsTransport(
    client: OkHttpClient,
    private val endpoint: () -> HttpUrl,
    private val token: String,
    private val isCurrent: () -> Boolean,
) : InboxActionsTransport {
    private val http = client.newBuilder().followRedirects(false).followSslRedirects(false)
        .retryOnConnectionFailure(false).build()
    // The hub answers a draft only once its model has written it. The wait is a configured ceiling, not a measurement.
    private val draftHttp = http.newBuilder().readTimeout(DRAFT_READ_TIMEOUT_SECONDS, TimeUnit.SECONDS).build()

    private fun url(vararg segments: String): HttpUrl {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        return endpoint().hubUrl("/api/v1/inbox").newBuilder()
            .apply { segments.forEach(::addPathSegment) }.build()
    }

    private fun apiUrl(basePath: String, vararg segments: String): HttpUrl {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        return endpoint().hubUrl(basePath).newBuilder()
            .apply { segments.forEach(::addPathSegment) }.build()
    }

    private fun requirePathSegment(value: String, name: String): String {
        val clean = value.trim()
        require(
            clean.isNotEmpty() &&
                clean != "." &&
                clean != ".." &&
                clean.none { ch -> ch.code <= 0x1F || ch.code == 0x7F },
        ) { "Invalid $name segment" }
        return clean
    }

    private suspend fun call(client: OkHttpClient, url: HttpUrl, body: String?): String {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val request = Request.Builder().url(url.withRequestManager()).header("Authorization", "Bearer $token").apply {
            if (body != null) post(body.toRequestBody(JSON_MEDIA_TYPE))
        }.build()
        return client.newCall(request).awaitResponse().use { response ->
            if (!isCurrent()) throw CancellationException("Pairing changed")
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
    }

    /**
     * Multi-manager request runner: always pins [RequestManager] to `""` so an ambient secondary manager choice or
     * outer coroutine [RequestManager] never leaks when [manager] is null/blank; non-blank [manager] sends an explicit
     * `X-Persona-Manager` header. HTTP 401 always surfaces [HubError.PairingExpired].
     */
    private suspend fun callExplicitManager(
        url: HttpUrl,
        method: String,
        body: RequestBody? = null,
        manager: String? = null,
    ): String = withContext(RequestManager("")) {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val cleanManager = manager?.trim().orEmpty()
        val request = Request.Builder()
            .url(url.withRequestManager())
            .header("Authorization", "Bearer $token")
            .apply {
                if (cleanManager.isNotEmpty()) header(ManagerHeader, cleanManager)
                method(method, body)
            }
            .build()
        http.newCall(request).awaitResponse().use { response ->
            if (!isCurrent()) throw CancellationException("Pairing changed")
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
    }

    override suspend fun collectNow() {
        val request = Request.Builder().url(url("refresh").withRequestManager())
            .header("Authorization", "Bearer $token")
            .post("{}".toRequestBody(JSON_MEDIA_TYPE))
            .build()
        // The next list sync owns the cursor. The collection response's list is unused.
        http.newCall(request).awaitConsumedResponse { response ->
            if (!isCurrent()) throw CancellationException("Pairing changed")
            if (!response.isSuccessful) throw HubFailure.from(response)
        }
    }

    override suspend fun context(itemId: String): InboxItemContext {
        val result = JsonCodec.parseToJsonElement(call(http, url(itemId), null)).jsonObject
        val item = result["item"]?.jsonObject ?: result
        val text = item["context"]?.jsonPrimitive?.contentOrNull.orEmpty()
        // `mail_body_truncated` stands beside `context` (#15995). Only a real JSON boolean decides: absent, a string
        // or a number stays null ("not known"), never false/"whole". A manager envelope nests the item under `item`,
        // so an envelope-level flag is accepted as a fallback.
        val truncated = item.wireBoolean("mail_body_truncated") ?: result.wireBoolean("mail_body_truncated")
        return InboxItemContext(text, truncated)
    }

    override suspend fun draft(itemId: String, instruction: String): String {
        require(itemId.isNotBlank())
        val url = url(itemId, "draft")
        val body = JsonCodec.encodeToString(kotlinx.serialization.json.JsonObject.serializer(),
            buildJsonObject { put("instruction", instruction) })
        val result = JsonCodec.parseToJsonElement(call(draftHttp, url, body)).jsonObject
        return result["text"]?.jsonPrimitive?.contentOrNull?.trim()?.takeIf { it.isNotEmpty() }
            ?: throw HubFailure(HubError.Protocol, "draft is empty")
    }

    override suspend fun confirmInboxTaskLink(taskId: String, inboxId: String, manager: String?) {
        val cleanTaskId = requirePathSegment(taskId, "taskId")
        val cleanInboxId = requirePathSegment(inboxId, "inboxId")
        val target = apiUrl("/api/v1/tasks", cleanTaskId, "inbox-items", cleanInboxId, "confirm")
        callExplicitManager(target, method = "POST", body = EMPTY_BODY, manager = manager)
    }

    override suspend fun unlinkInboxTaskLink(taskId: String, inboxId: String, manager: String?) {
        val cleanTaskId = requirePathSegment(taskId, "taskId")
        val cleanInboxId = requirePathSegment(inboxId, "inboxId")
        val target = apiUrl("/api/v1/tasks", cleanTaskId, "inbox-items", cleanInboxId)
        callExplicitManager(target, method = "DELETE", body = null, manager = manager)
    }

    override suspend fun rebindInboxTaskLink(taskId: String, inboxId: String, toTaskId: String, manager: String?) {
        val cleanTaskId = requirePathSegment(taskId, "taskId")
        val cleanInboxId = requirePathSegment(inboxId, "inboxId")
        val cleanToTaskId = requirePathSegment(toTaskId, "toTaskId")
        val target = apiUrl("/api/v1/tasks", cleanTaskId, "inbox-items", cleanInboxId, "rebind")
        val payload = JsonCodec.encodeToString(
            JsonObject.serializer(),
            buildJsonObject { put("to_task_id", cleanToTaskId) },
        ).toRequestBody(JSON_MEDIA_TYPE)
        callExplicitManager(target, method = "POST", body = payload, manager = manager)
    }

    override suspend fun deleteExternalBinding(bindingId: String, manager: String?) {
        val cleanBindingId = requirePathSegment(bindingId, "bindingId")
        val target = apiUrl("/api/v1/assistant/external-source-bindings", cleanBindingId)
        callExplicitManager(target, method = "DELETE", body = null, manager = manager)
    }

    override suspend fun viewerRole(): String? = try {
        val target = apiUrl("/api/v1/auth/tokens")
        val raw = callExplicitManager(target, method = "GET", body = null, manager = null)
        val body = JsonCodec.parseToJsonElement(raw) as? JsonObject ?: return null
        val tokens = body["tokens"] as? JsonArray ?: return null
        val current = (body["current"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
        if (current.isEmpty()) {
            "full"
        } else {
            tokens.firstNotNullOfOrNull { entry ->
                val obj = entry as? JsonObject ?: return@firstNotNullOfOrNull null
                if (obj["id"]?.jsonPrimitive?.contentOrNull == current) {
                    obj["role"]?.jsonPrimitive?.contentOrNull?.trim()?.takeIf { it.isNotEmpty() }
                } else null
            }
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        when {
            failure.status == 401 -> throw failure
            // Go hub (`server/internal/hub/http.go`): answer-only credentials return HTTP 403 with no `code`
            // (which HubFailure classifies as PairingExpired for general routes); readonly returns
            // `readonly_forbidden` / `readonly_sessions_disabled`; scoped returns a coded 403 such as `permission_denied`.
            // All three are valid restricted roles (non-"full") and must remain fail-closed without expiring pairing.
            failure.status == 403 -> when (failure.code) {
                "readonly_forbidden", "readonly_sessions_disabled" -> "readonly"
                null -> "answer"
                else -> "restricted"
            }
            failure.kind == HubError.PairingExpired -> throw failure
            else -> null
        }
    } catch (_: Exception) {
        null
    }

    companion object {
        /** Policy for one model completion on the hub; unmeasured. */
        const val DRAFT_READ_TIMEOUT_SECONDS = 120L
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
        private val EMPTY_BODY = "".toRequestBody(null)
    }
}

/** A real JSON boolean (`true`/`false` token) only; null when absent, a string, a number or another type. */
private fun JsonObject.wireBoolean(key: String): Boolean? {
    val primitive = this[key] as? JsonPrimitive ?: return null
    if (primitive.isString) return null
    return when (primitive.content) {
        "true" -> true
        "false" -> false
        else -> null
    }
}
