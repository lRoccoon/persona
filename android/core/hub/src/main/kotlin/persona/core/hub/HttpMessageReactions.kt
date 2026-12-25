package persona.core.hub

import kotlinx.coroutines.withContext
import kotlinx.serialization.encodeToString
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.MessageReactionsApi
import persona.core.contracts.api.ReactionChange
import persona.core.contracts.api.ReactionPage
import persona.core.contracts.api.ReactionReceipt
import persona.core.contracts.api.RequestManager

class HttpMessageReactions(
    private val connection: OkHttpHubConnection,
    key: SessionKey,
    manager: String?,
) : MessageReactionsApi {
    private val owner = RequestManager(manager.orEmpty())
    private val endpoint = HttpUrl.Builder().scheme("https").host("example.com")
        .addPathSegments("api/v1/sessions").addPathSegment(key.machineId).addPathSegment(key.sessionId)
        .addPathSegment("reactions").build()

    override suspend fun read(cursor: String?): ReactionPage = withContext(owner) {
        val url = endpoint.newBuilder().apply { cursor?.let { addQueryParameter("cursor", it) } }.build()
        val path = url.encodedPath + url.encodedQuery?.let { "?$it" }.orEmpty()
        connection.request(path, "GET", null).use { JsonCodec.decodeFromString<ReactionPage>(it.body?.string().orEmpty()) }
    }

    override suspend fun write(change: ReactionChange, remove: Boolean): ReactionReceipt = withContext(owner) {
        val body = JsonCodec.encodeToString(change).toRequestBody("application/json".toMediaType())
        connection.request(endpoint.encodedPath, if (remove) "DELETE" else "PUT", body)
            .use { JsonCodec.decodeFromString<ReactionReceipt>(it.body?.string().orEmpty()) }
    }
}
