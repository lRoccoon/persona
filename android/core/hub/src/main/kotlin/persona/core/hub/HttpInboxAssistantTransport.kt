package persona.core.hub

import persona.core.contracts.JsonCodec
import persona.core.contracts.MessagingOutboundRequest
import persona.core.contracts.SessionKey

import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.LarkMention
import persona.core.contracts.api.LarkThreadTransport
import persona.core.contracts.api.MailReplyTarget
import persona.core.contracts.api.MailReplyTargetChanged
import persona.core.contracts.api.ManagerRoster
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.serialization.json.*
import okhttp3.Call
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import java.util.concurrent.TimeUnit

private fun JsonObjectBuilder.putLarkMentions(mentions: List<LarkMention>) {
    if (mentions.isEmpty()) return
    putJsonArray("mentions") {
        mentions.forEach { mention ->
            require(mention.userId.isNotBlank() && mention.name.isNotBlank())
            addJsonObject { put("user_id", mention.userId); put("name", mention.name) }
        }
    }
}

class HttpInboxAssistantTransport private constructor(
    override val scope: String,
    private val request: suspend (String, String, RequestBody?, Boolean, Long?) -> Response,
    private val consume: suspend (String, String, RequestBody?, (Response) -> JsonObject) -> JsonObject,
    private val mediaOrigin: () -> HttpUrl,
    private val publicImages: PublicImageReader,
    private val isCurrent: () -> Boolean,
    override val replyImages: HubReplyImages? = null,
) : InboxAssistantTransport, LarkThreadTransport, LarkThreadReplyTransport {
    constructor(
        scope: String, connection: OkHttpHubConnection, publicImages: PublicImageReader = PublicImageReader.shared,
        isCurrent: () -> Boolean = { true },
    ) : this(
        scope, { path, method, body, buffered, readTimeoutSeconds ->
            connection.request(path, method, body, buffered = buffered, readTimeoutSeconds = readTimeoutSeconds)
        },
        { path, method, body, read -> connection.consumeStream(path, emptyMap(), method, body, read) },
        { connection.activeRoute().endpoint.baseUrl() }, publicImages, isCurrent, HubReplyImages(connection, isCurrent),
    )

    /** Fixed origins are only available to tests in this module. */
    internal constructor(
        scope: String, baseUrl: String, token: String, client: OkHttpClient,
        publicImages: PublicImageReader = PublicImageReader.shared, isCurrent: () -> Boolean = { true },
    ) : this(scope, FixedRequests(baseUrl.toHttpUrl(), token, client), publicImages, isCurrent)

    private constructor(
        scope: String, fixed: FixedRequests, publicImages: PublicImageReader, isCurrent: () -> Boolean,
    ) : this(scope, fixed::request, fixed::consume, { fixed.base }, publicImages, isCurrent)

    private fun url(vararg segments: String): HttpUrl = HttpUrl.Builder().scheme("https").host("example.com").apply {
        segments.forEach(::addPathSegment)
    }.build()

    private fun checkScope() { if (!isCurrent()) throw CancellationException("Pairing changed") }

    private suspend fun json(
        url: HttpUrl,
        body: JsonElement? = null,
        method: String = if (body == null) "GET" else "POST",
        readTimeoutSeconds: Long? = null,
        decode: ((ResponseBody?, () -> Unit) -> JsonObject)? = null,
    ): JsonObject {
        return withContext(Dispatchers.IO) {
            // Acquire before requesting: queued responses must not occupy the heap either.
            jsonDecodeGate.withPermit {
                val context = currentCoroutineContext()
                fun checkActive() {
                    context.ensureActive()
                    checkScope()
                }
                checkActive()
                val payload = body?.toString()?.toRequestBody(JsonMediaType)
                if (decode != null) consume(url.apiPath(), method, payload) { response ->
                    decode(response.body, ::checkActive).also { checkActive() }
                } else request(url.apiPath(), method, payload, false, readTimeoutSeconds).use { response ->
                    BoundedInboxJson.read(response.body, ::checkActive).also { checkActive() }
                }
            }
        }
    }

    // Connectors' items too (`sources=all`): each opens as its connector's thread (#2726); without it the hub lists
    // Feishu and mail only.
    override suspend fun inbox() = inboxList(null, InboxFolded.Omit)
    override suspend fun inbox(since: String) = inbox(since, InboxFolded.Omit)
    override suspend fun inbox(since: String, folded: InboxFolded) = inboxList(since, folded)

    private suspend fun inboxList(since: String?, folded: InboxFolded) = json(
        url("api", "v1", "inbox").newBuilder().apply {
            addQueryParameter("sources", "all")
            if (folded == InboxFolded.Omit) addQueryParameter("folded", "omit")
            if (since != null) addQueryParameter("since", since)
        }.build(),
        decode = BoundedInboxJson::readList,
    )
    // As the hub's listManagers (server/internal/hub/ownership_lists.go) picks whom the merged list asks.
    override suspend fun inboxManagers(): List<String> {
        val roster = JsonCodec.decodeFromJsonElement(ManagerRoster.serializer(), json(url("api", "v1", "managers")))
        return listOf(roster.defaultId) + roster.managers.filter { it.online && it.id != roster.defaultId }.map { it.id }.sorted()
    }
    override suspend fun item(itemId: String) = json(url("api", "v1", "inbox", itemId))
    override suspend fun doneHistory(manager: String?, before: String?, beforeId: String?, limit: Int) =
        json(url("api", "v1", "inbox", "done").newBuilder().addQueryParameter("sources", "all").addQueryParameter("limit", limit.toString())
            .apply { if (before != null) { addQueryParameter("before", before); beforeId?.let { addQueryParameter("before_id", it) } } }
            .build().pinned(manager), decode = BoundedInboxJson::readList)
    override suspend fun doneDays(manager: String?, tz: String) =
        json(url("api", "v1", "inbox", "done", "days").newBuilder().addQueryParameter("tz", tz).addQueryParameter("sources", "all")
            .build().pinned(manager))
    override suspend fun larkConversations(cursor: String?) = larkConversationsForAccount(null, cursor)
    override suspend fun larkConversationsForAccount(account: Int?, cursor: String?) = json(
        url("api", "v1", "lark", "conversations").newBuilder().apply {
            addQueryParameter("scope", "chats")
            account?.let { addQueryParameter("ol_account", it.toString()) }
            cursor?.let { addQueryParameter("cursor", it) }
        }.build(),
    )
    override suspend fun replyInThread(messageId: String, text: String, clientId: String): JsonObject =
        replyInThread(messageId, text, clientId, emptyList())
    override suspend fun replyInThread(messageId: String, text: String, clientId: String, mentions: List<LarkMention>): JsonObject {
        require(messageId.isNotBlank() && text.isNotBlank() && clientId.isNotBlank())
        return json(url("api", "v1", "lark", "messages", messageId, "replies"),
            buildJsonObject {
                put("text", text); put("thread", true); put("client_id", clientId)
                putLarkMentions(mentions)
            })
    }
    override suspend fun thread(messageId: String, before: String?) = json(
        url("api", "v1", "lark", "messages", messageId, "thread").newBuilder().apply {
            addQueryParameter("limit", "60")
            before?.let { addQueryParameter("before", it) }
        }.build(),
    )
    override suspend fun setDone(itemId: String, done: Boolean) = json(url("api", "v1", "inbox", itemId, "done"),
        buildJsonObject { put("done", done) })
    override suspend fun setDone(items: List<InboxDoneTarget>, done: Boolean) = json(url("api", "v1", "inbox", "done"),
        buildJsonObject {
            put("done", done)
            put("items", buildJsonArray {
                items.forEach { t -> add(buildJsonObject { put("id", t.id); t.version?.let { put("version", it) } }) }
            })
        }, decode = BoundedInboxJson::readBulk)
    override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): JsonObject = try {
        json(url("api", "v1", "inbox", "bulk"), buildJsonObject {
            put("action", action.wire)
            put("items", buildJsonArray {
                items.forEach { t -> add(buildJsonObject { put("id", t.id); t.version?.let { put("version", it) } }) }
            })
        }, decode = BoundedInboxJson::readBulk)
    } catch (e: HubFailure) {
        // A hub from before /inbox/bulk: the old way, "Dismiss" as "Done" (like the web and Apple).
        if (e.status != 404 && e.status != 405) throw e
        setDone(items, action != InboxBulkAction.Reopen)
    }
    override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject =
        reply(itemId, feedId, text, clientId, emptyList(), null)
    override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String, mentions: List<LarkMention>): JsonObject =
        reply(itemId, feedId, text, clientId, mentions, null)
    override suspend fun reply(
        itemId: String?,
        feedId: String?,
        text: String,
        clientId: String,
        mentions: List<LarkMention>,
        selectedSender: String?,
    ): JsonObject {
        require(clientId.isNotBlank() && text.isNotBlank())
        require((itemId == null) != (feedId == null))
        require(mentions.isEmpty() || feedId != null) { "Only direct Feishu sends carry mentions" }
        val target = if (itemId != null) url("api", "v1", "inbox", itemId, "reply")
            else url("api", "v1", "lark", "conversations", requireNotNull(feedId), "messages")
        return json(target, buildJsonObject {
            put("text", text); put("client_id", clientId)
            putLarkMentions(mentions)
            if (itemId != null && !selectedSender.isNullOrBlank()) {
                put("selected_sender", selectedSender)
            }
        })
    }
    override suspend fun inboxSenders(itemId: String, version: Long?): JsonObject {
        require(itemId.isNotBlank())
        return json(url("api", "v1", "inbox", itemId, "senders").newBuilder().apply {
            version?.let { addQueryParameter("version", it.toString()) }
        }.build())
    }
    override suspend fun messagingSenders(
        source: String,
        conversationId: String,
        account: String?,
        replyTo: String?,
        thread: Boolean,
    ): JsonObject {
        require(source.isNotBlank() && conversationId.isNotBlank())
        val trimmedAccount = account?.trim()?.takeIf { it.isNotEmpty() }
        val trimmedReplyTo = replyTo?.trim()?.takeIf { it.isNotEmpty() }
        return json(url("api", "v1", "messaging", source, "conversations", conversationId, "senders").newBuilder().apply {
            trimmedAccount?.let { addQueryParameter("account", it) }
            trimmedReplyTo?.let {
                addQueryParameter("reply_to", it)
                if (thread) addQueryParameter("thread", "1")
            }
        }.build())
    }
    override suspend fun sendMessagingOutbound(
        source: String,
        conversationId: String,
        request: MessagingOutboundRequest,
    ): JsonObject {
        require(source.isNotBlank() && conversationId.isNotBlank())
        require(request.selectedSender.isNotBlank() && request.text.isNotBlank() && request.clientId.isNotBlank())
        val trimmedAccount = request.account?.trim()?.takeIf { it.isNotEmpty() }
        val trimmedReplyTo = request.replyTo?.trim()?.takeIf { it.isNotEmpty() }
        val sanitizedMentions = buildList {
            val seenRefs = mutableSetOf<String>()
            val seenNames = mutableSetOf<String>()
            for (mention in request.mentions.orEmpty()) {
                val ref = mention.ref.trim()
                val name = mention.name.trim()
                if (ref.isEmpty() || ref.any(Char::isWhitespace) || name.isEmpty() || '@' in name) continue
                val dedupeRef = if (ref.equals("all", ignoreCase = true)) "all" else ref
                if (dedupeRef in seenRefs || name in seenNames) continue
                seenRefs.add(dedupeRef)
                seenNames.add(name)
                add(ref to name)
            }
        }
        return json(url("api", "v1", "messaging", source, "conversations", conversationId, "outbound"), buildJsonObject {
            put("selected_sender", request.selectedSender)
            put("text", request.text)
            put("client_id", request.clientId)
            trimmedAccount?.let { put("account", it) }
            if (trimmedReplyTo != null) {
                put("reply_to", trimmedReplyTo)
                if (request.thread == true) put("thread", true)
            }
            if (sanitizedMentions.isNotEmpty()) {
                putJsonArray("mentions") {
                    sanitizedMentions.forEach { (ref, name) ->
                        addJsonObject { put("ref", ref); put("name", name) }
                    }
                }
            }
        })
    }
    override suspend fun handOff(itemId: String, text: String, clientId: String): JsonObject {
        require(itemId.isNotBlank() && text.isNotBlank() && clientId.isNotBlank())
        return json(url("api", "v1", "inbox", itemId, "handoff"), buildJsonObject {
            put("text", text); put("client_id", clientId)
        })
    }
    override suspend fun recordAgentHandOff(itemId: String, session: SessionKey, title: String, clientId: String): JsonObject {
        require(itemId.isNotBlank() && session.machineId.isNotBlank() && session.sessionId.isNotBlank() && clientId.isNotBlank())
        return json(url("api", "v1", "inbox", itemId, "handoff"), buildJsonObject {
            put("session", buildJsonObject {
                put("machine_id", session.machineId)
                put("session_id", session.sessionId)
            })
            put("kind", "agent")
            title.takeIf { it.isNotBlank() }?.let { put("title", it) }
            put("client_id", clientId)
        })
    }
    override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String): JsonObject =
        suggestion(itemId, version, action, text, clientId, null)
    override suspend fun suggestion(
        itemId: String,
        version: Long,
        action: String,
        text: String?,
        clientId: String,
        selectedSender: String?,
    ): JsonObject {
        require(itemId.isNotBlank() && clientId.isNotBlank() && action in setOf("confirm", "reject", "instruct"))
        return try {
            json(url("api", "v1", "inbox", itemId, "suggestion"), buildJsonObject {
                put("version", version); put("action", action); text?.let { put("text", it) }; put("client_id", clientId)
                if (action == "confirm" && !selectedSender.isNullOrBlank()) {
                    put("selected_sender", selectedSender)
                }
            })
        } catch (e: HubFailure) {
            if (e.status != 409 || e.code != "suggestion_stale") throw e
            val item = e.body?.let { runCatching { (JsonCodec.parseToJsonElement(it) as? JsonObject)?.get("item") as? JsonObject }.getOrNull() }
            throw persona.core.contracts.api.InboxSuggestionStale(item)
        }
    }
    override suspend fun tree(kind: String, id: String): JsonObject {
        require(kind in setOf("inbox", "todo", "session") && id.isNotBlank())
        val parts = if (kind == "session") id.split('/').also { parts -> require(parts.all { it.isNotBlank() }) } else listOf(id)
        return json(url("api", "v1", "inbox", "tree", kind, *parts.toTypedArray()))
    }
    override suspend fun setParent(itemId: String, parent: persona.core.contracts.api.InboxParentRef?): JsonObject {
        require(itemId.isNotBlank())
        val body: JsonElement = parent?.let { ref ->
            require(ref.kind in setOf("inbox", "todo", "session") && ref.id.isNotBlank())
            buildJsonObject { put("kind", ref.kind); put("id", ref.id) }
        } ?: JsonNull
        return json(url("api", "v1", "inbox", itemId, "parent"), body, method = "PUT")
    }
    override suspend fun replyMail(itemId: String, text: String, clientId: String, target: MailReplyTarget): JsonObject {
        require(text.isNotBlank() && clientId.isNotBlank() && target.uid > 0 && target.version.isNotBlank())
        try {
            return json(url("api", "v1", "inbox", itemId, "reply"), buildJsonObject {
                put("text", text); put("client_id", clientId)
                put("expected_uid", target.uid); put("expected_version", target.version)
            })
        } catch (e: HubFailure) {
            if (e.status == 409 && e.code == "mail_reply_target_changed" && e.delivered == "none")
                throw MailReplyTargetChanged()
            throw e
        }
    }
    override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = json(
        url("api", "v1", "lark", "conversations", feedId, "messages").newBuilder().apply {
            around?.let { addQueryParameter("around", it.toString()) }
            before?.let { addQueryParameter("before", it) }
            after?.let { addQueryParameter("after", it) }
        }.build(),
    )
    override suspend fun topics(feedId: String, before: String?) = json(
        url("api", "v1", "lark", "conversations", feedId, "messages").newBuilder().apply {
            addQueryParameter("topic", "1")
            before?.let { addQueryParameter("before", it) }
        }.build(),
    )
    override suspend fun larkMessage(messageId: String): JsonObject {
        require(messageId.isNotBlank())
        return json(url("api", "v1", "lark", "messages", messageId))
    }
    override suspend fun assistant() = json(url("api", "v1", "assistant"))
    override suspend fun createConversation(main: Boolean) = json(url("api", "v1", "assistant", "conversations"),
        buildJsonObject { put("prompt", ""); put("main", main) },
        readTimeoutSeconds = CREATE_CONVERSATION_TIMEOUT_SECONDS)
    override suspend fun createConversation(main: Boolean, launcher: String) = json(url("api", "v1", "assistant", "conversations"),
        buildJsonObject { put("prompt", ""); put("main", main); put("launcher", launcher) },
        readTimeoutSeconds = CREATE_CONVERSATION_TIMEOUT_SECONDS)
    // A space's requests carry `?space=` on the URL too (as the web's do): with it the hub client names no manager, since
    // a space is the default manager's (isAssistantPath).
    override suspend fun assistantIn(space: String) =
        json(url("api", "v1", "assistant").newBuilder().addQueryParameter("space", space).build())
    override suspend fun createConversationIn(space: String) =
        json(url("api", "v1", "assistant", "conversations").newBuilder().addQueryParameter("space", space).build(),
            buildJsonObject { put("prompt", ""); put("space", space) },
            readTimeoutSeconds = CREATE_CONVERSATION_TIMEOUT_SECONDS)
    // `?manager=` names the manager for this request alone: the hub client sends no header over it (an empty one is
    // the default, dropped before it goes).
    override suspend fun assistantOf(manager: String?) = json(url("api", "v1", "assistant").pinned(manager))
    override suspend fun assistantLeadersOf(manager: String?) = json(url("api", "v1", "assistant", "leaders").pinned(manager))
    // The default manager's alone (docs/protocol/protocol.md): `?manager=` stays empty for it.
    override suspend fun directionsTreeOf(manager: String?) =
        json(url("api", "v1", "assistant", "directions", "tree").pinned(manager))
    override suspend fun createConversationOf(manager: String?, main: Boolean, launcher: String?) =
        createConversationOf(manager, main, launcher, null)
    override suspend fun createConversationOf(manager: String?, main: Boolean, launcher: String?, via: String?) =
        json(url("api", "v1", "assistant", "conversations").pinned(manager), buildJsonObject {
            put("prompt", ""); put("main", main); launcher?.let { put("launcher", it) }; via?.let { put("via", it) }
        }, readTimeoutSeconds = CREATE_CONVERSATION_TIMEOUT_SECONDS)
    override suspend fun createConversationOf(manager: String?, main: Boolean, pick: persona.core.contracts.ModelPick) =
        createConversationOf(manager, main, pick, null)
    override suspend fun createConversationOf(manager: String?, main: Boolean, pick: persona.core.contracts.ModelPick, serviceTier: String?) =
        json(url("api", "v1", "assistant", "conversations").pinned(manager), buildJsonObject {
            put("prompt", ""); put("main", main); put("launcher", pick.launcher)
            pick.model?.takeIf(String::isNotBlank)?.let { put("model", it) }
            pick.effort?.takeIf(String::isNotBlank)?.let { put("effort", it) }
            serviceTier?.takeIf(String::isNotBlank)?.let { put("service_tier", it) }
        }, readTimeoutSeconds = CREATE_CONVERSATION_TIMEOUT_SECONDS)
    private fun HttpUrl.pinned(manager: String?) = newBuilder().addQueryParameter(ManagerQuery, manager.orEmpty()).build()
    override suspend fun pins() = json(url("api", "v1", "pins"))
    override suspend fun mutes() = json(url("api", "v1", "mutes"))

    override suspend fun readDocument(url: String): JsonObject {
        val target = url.toHttpUrl()
        require(target.scheme in setOf("http", "https") && target.username.isEmpty() && target.password.isEmpty())
        return json(this.url("api", "v1", "lark", "raw", "documents", "read").newBuilder()
            .addQueryParameter("url", url).addQueryParameter("format", "json").build())
    }

    override suspend fun documentExtra(path: String, url: String): JsonObject {
        require(path in documentExtras) { "Unknown document detail" }
        val target = url.toHttpUrl()
        require(target.scheme in setOf("http", "https") && target.username.isEmpty() && target.password.isEmpty())
        return json(this.url("api", "v1", "lark", "raw", "documents", *path.split('/').toTypedArray()).newBuilder()
            .addQueryParameter("url", url).build())
    }

    private val documentExtras = setOf("reader/info", "header", "ai-summary")

    private fun documentUrl(url: String) {
        val target = url.toHttpUrl()
        require(target.scheme in setOf("http", "https") && target.username.isEmpty() && target.password.isEmpty())
    }

    override suspend fun documentComments(url: String): JsonObject {
        documentUrl(url)
        return json(this.url("api", "v1", "lark", "raw", "documents", "comments").newBuilder().addQueryParameter("url", url).build())
    }

    override suspend fun writeDocumentComment(thread: String?, body: JsonObject): JsonObject {
        documentUrl((body["url"] as? JsonPrimitive)?.contentOrNull.orEmpty())
        require(thread == null || thread.isNotBlank())
        val target = if (thread == null) url("api", "v1", "lark", "documents", "comments")
            else url("api", "v1", "lark", "documents", "comments", thread, "replies")
        return json(target, body)
    }

    override suspend fun resolveDocumentComment(thread: String, url: String, resolved: Boolean): JsonObject {
        documentUrl(url)
        require(thread.isNotBlank())
        return json(this.url("api", "v1", "lark", "documents", "comments", thread, "resolve"),
            buildJsonObject { put("url", url); put("resolved", resolved) })
    }

    override suspend fun larkMembers(feedId: String, query: String, limit: Int): JsonObject {
        require(feedId.isNotBlank() && limit in 1..200)
        return json(url("api", "v1", "lark", "conversations", feedId, "members").newBuilder()
            .addQueryParameter("q", query).addQueryParameter("limit", limit.toString()).build())
    }

    override suspend fun documentPeople(url: String, query: String): JsonObject {
        documentUrl(url)
        return json(this.url("api", "v1", "lark", "documents", "people").newBuilder()
            .addQueryParameter("url", url).addQueryParameter("q", query).build())
    }

    override suspend fun documentMedia(ref: String): ByteArray {
        val base = mediaOrigin()
        val path = base.hubResolve(ref)?.let(base::hubPath)
        require(path?.startsWith("/api/v1/lark/raw/documents/") == true) { "Invalid document media path" }
        return readMedia(ref, document = true)
    }

    override suspend fun momentsPost(postId: String): JsonObject {
        require(postId.isNotBlank())
        return json(url("api", "v1", "lark", "moments", "posts", postId))
    }

    override suspend fun momentsComments(postId: String): JsonObject {
        require(postId.isNotBlank())
        return json(url("api", "v1", "lark", "moments", "posts", postId, "comments"))
    }

    override suspend fun urlPreview(messageId: String, url: String): JsonObject {
        require(messageId.isNotBlank() && url.isNotBlank())
        return json(this.url("api", "v1", "lark", "messages", messageId, "url-preview").newBuilder()
            .addQueryParameter("url", url).build())
    }

    override suspend fun inboxMutes() = json(url("api", "v1", "inbox", "mutes"))
    override suspend fun muteInbox(itemId: String, tag: String): JsonObject {
        require(itemId.isNotBlank() && tag.isNotBlank())
        return json(url("api", "v1", "inbox", "mutes"), buildJsonObject { put("item_id", itemId); put("tag", tag) })
    }
    override suspend fun unmuteInbox(id: String) {
        require(id.isNotBlank())
        json(url("api", "v1", "inbox", "mutes", id), method = "DELETE")
    }

    override suspend fun inboxPolicies() = json(url("api", "v1", "inbox", "policies"))
    override suspend fun setInboxPolicy(itemId: String, tag: String, tier: String, twin: String): JsonObject {
        require(itemId.isNotBlank() && tag.isNotBlank())
        return json(url("api", "v1", "inbox", "policies"),
            buildJsonObject { put("item_id", itemId); put("tag", tag); put("tier", tier); put("twin", twin) })
    }
    override suspend fun updateInboxPolicy(id: String, tier: String, twin: String): JsonObject {
        require(id.isNotBlank())
        return json(url("api", "v1", "inbox", "policies", id), buildJsonObject { put("tier", tier); put("twin", twin) }, method = "PATCH")
    }
    override suspend fun removeInboxPolicy(id: String) {
        require(id.isNotBlank())
        json(url("api", "v1", "inbox", "policies", id), method = "DELETE")
    }

    override suspend fun larkChatPins(feedId: String, accountId: String?, cursor: String?) = json(
        url("api", "v1", "lark", "conversations", feedId, "pins").newBuilder().apply {
            addQueryParameter("limit", "50")
            accountId?.let { addQueryParameter("account_id", it) }
            cursor?.let { addQueryParameter("cursor", it) }
        }.build(),
    )
    override suspend fun larkPinTarget(feedId: String, messageId: String, accountId: String, topic: Boolean) = json(
        url("api", "v1", "lark", "conversations", feedId, "pin-messages", messageId).newBuilder()
            .addQueryParameter("account_id", accountId).addQueryParameter("topic", if (topic) "1" else "0").build(),
    )
    override suspend fun larkChangePin(feedId: String, messageId: String, pinId: String?, accountId: String): JsonObject {
        require(feedId.isNotBlank() && messageId.isNotBlank() && accountId.isNotBlank())
        return json(url("api", "v1", "lark", "conversations", feedId, "pins"), buildJsonObject {
            put("account_id", accountId); put("message_id", messageId)
            pinId?.let { put("pin_id", it) }
            put("remove", pinId != null)
        })
    }
    override suspend fun larkReadStates(feedId: String, messageIds: List<String>): JsonObject {
        require(feedId.isNotBlank() && messageIds.isNotEmpty())
        return json(url("api", "v1", "lark", "conversations", feedId, "read-states"),
            buildJsonObject { putJsonArray("message_ids") { messageIds.distinct().forEach { add(it) } } })
    }

    override suspend fun media(ref: String): ByteArray = readMedia(ref, document = false)

    /**
     * A picture on the hub (a path, or a full URL on its origin) goes through the pairing as [media]; a full https URL
     * elsewhere (a bot's avatar on Feishu's CDN) is read straight from there with [publicImages], without credentials.
     */
    override suspend fun avatar(ref: String): ByteArray {
        checkScope()
        val onHub = ref.startsWith("/") && !ref.startsWith("//") ||
            runCatching { mediaOrigin().hubResolve(ref) }.getOrNull() != null
        if (onHub || PublicImageReader.publicImageUrl(ref) == null) return media(ref)
        return publicImages.read(ref).also { checkScope() }
    }

    private suspend fun readMedia(ref: String, document: Boolean): ByteArray {
        checkScope()
        val base = mediaOrigin()
        // The hub's media paths are under the base's path prefix (a hub behind a reverse proxy at a sub-path).
        val media = requireNotNull(base.hubResolve(ref)) { "Invalid media origin" }
        val path = requireNotNull(base.hubPath(media)) { "Invalid media origin" }
        require(document && path.startsWith("/api/v1/lark/raw/documents/") ||
            path.startsWith("/api/v1/lark/media/") ||
            LarkMessageMediaPath.matches(path) ||
            AvatarPath.matches(path)) { "Invalid media path" }
        return request(path + (media.encodedQuery?.let { "?$it" } ?: ""), "GET", null, true, null).use { response ->
                checkScope()
                requireNotNull(response.body).bytes()
            }
    }

    private fun HttpUrl.apiPath() = encodedPath + (encodedQuery?.let { "?$it" } ?: "")

    companion object {
        /** Cold-starting an assistant conversation on a node can exceed the default 15 s HTTP read timeout. */
        internal const val CREATE_CONVERSATION_TIMEOUT_SECONDS = 45L

        private val JsonMediaType = "application/json".toMediaType()
        private val LarkMessageMediaPath = Regex("/api/v1/lark/messages/[^/]+/media/.+")
        private val AvatarPath = Regex("/api/v1/avatars/[^/]+/[^/]+")

        // Different repositories and pairing scopes can refresh at the same time.
        internal val jsonDecodeGate = Semaphore(1)

        private class FixedRequests(val base: HttpUrl, private val token: String, client: OkHttpClient) {
            // Never forward pairing credentials to redirected media or repeat ambiguous writes.
            private val http = client.newBuilder().followRedirects(false).followSslRedirects(false)
                .retryOnConnectionFailure(false).build()
            private val timeoutClients = java.util.concurrent.ConcurrentHashMap<Long, OkHttpClient>()

            private suspend fun call(path: String, method: String, body: RequestBody?, readTimeoutSeconds: Long?): Call {
                val target = base.hubUrl(path).withRequestManager()
                val caller = if (readTimeoutSeconds != null) timeoutClients.computeIfAbsent(readTimeoutSeconds) { seconds ->
                    http.newBuilder().readTimeout(seconds, TimeUnit.SECONDS).build()
                } else http
                return caller.newCall(Request.Builder().url(target).header("Authorization", "Bearer $token")
                    .method(method, body).build())
            }

            suspend fun request(path: String, method: String, body: RequestBody?, buffered: Boolean, timeout: Long?) =
                call(path, method, body, timeout).awaitResponse(buffered = buffered).also { response ->
                    if (!response.isSuccessful) throw response.use { HubFailure.from(it) }
                }

            suspend fun consume(path: String, method: String, body: RequestBody?, read: (Response) -> JsonObject) =
                call(path, method, body, null).awaitConsumedResponse { response ->
                    if (!response.isSuccessful) throw HubFailure.from(response, requireReadableBody = true)
                    read(response)
                }
        }
    }
}
