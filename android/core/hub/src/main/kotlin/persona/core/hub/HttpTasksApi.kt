package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import kotlinx.serialization.DeserializationStrategy
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.decodeFromStream
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.LnModeResponse
import persona.core.contracts.PushIntercept
import persona.core.contracts.PushInterceptsResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import kotlinx.serialization.builtins.ListSerializer
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchRequest
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoDecisionResponse
import persona.core.contracts.TodoDecisionsResponse
import persona.core.contracts.TodoCausalTraceResponse
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.TodoItemRead
import persona.core.contracts.TodoImagesNotSavedException
import java.io.IOException
import persona.core.contracts.generated.TodoDecisionGroupsResponse
import persona.core.contracts.TodosPageResponse
import persona.core.contracts.generated.TodoBoardRead
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantViewAnswer
import persona.core.contracts.api.CreateRepositoryBindings
import persona.core.contracts.api.RepositoryCatalog
import persona.core.contracts.api.RepositoryLinkInput
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SessionChanges
import persona.core.contracts.api.SessionListExpired
import persona.core.contracts.api.SessionListPage
import persona.core.contracts.api.TaskRepositoryInput
import persona.core.contracts.api.TaskRepositorySet
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.ExtensionAssistantHTMLActionInput
import persona.core.contracts.generated.ExtensionAssistantHTMLOpenResult
import persona.core.contracts.generated.ExtensionViewAction
import persona.core.contracts.generated.ExtensionViewActionInput
import persona.core.contracts.generated.ExtensionViewChangedError

private const val START_ANSWER_READ_TIMEOUT_SECONDS = 30L
private const val TODO_REVISION_FEATURE = "todo_revision"
private const val TODO_REVISION_HEADER = "X-Persona-Todos-Revision"
private const val TODO_CLOSED_LIMIT = "50"
private const val MAX_TODO_IMAGE_DOWNLOAD_BYTES = 8L * 1024L * 1024L
private const val OP_ID_HEADER = "X-Persona-Op-Id"

/** The feature a feed read declares: the app clips the feed itself, so a read without since gets all of it (#23048). */
internal const val FeedFullFeature = "feed_full"

private val JsonMediaType = "application/json".toMediaType()

internal data class TasksRequestOptions(
    val headers: Map<String, String> = emptyMap(),
    val buffered: Boolean = true,
    val slow: Boolean = false,
    val allowNotModified: Boolean = false,
)

/** The unified entry's routes on the active pairing (docs/protocol/protocol.md "Tasks and the chat feed"). */
class HttpTasksApi internal constructor(
    private val requestWithOptions: suspend (path: String, method: String, body: JsonElement?, options: TasksRequestOptions) -> Response,
    override val features: kotlinx.coroutines.flow.StateFlow<Set<String>>? = null,
) : TasksApi {
    internal constructor(
        request: suspend (path: String, method: String, body: JsonElement?) -> Response,
        features: kotlinx.coroutines.flow.StateFlow<Set<String>>? = null,
        slowRequest: (suspend (path: String, method: String, body: JsonElement?) -> Response)? = null,
    ) : this({ path, method, body, options ->
        (if (options.slow) slowRequest ?: request else request)(path, method, body)
    }, features)

    /** On [connection], whose hello's features say what its cards may do. */
    constructor(connection: OkHttpHubConnection) : this({ path, method, body, options ->
        connection.request(
            path = path,
            method = method,
            body = body?.toString()?.toRequestBody(JsonMediaType),
            headers = options.headers,
            buffered = options.buffered,
            readTimeoutSeconds = if (options.slow) START_ANSWER_READ_TIMEOUT_SECONDS else null,
            allowNotModified = options.allowNotModified,
        )
    }, connection.serverFeatures)

    private val todosFetchLock = Mutex()
    private var cachedTodoList: CachedTodoList? = null

    private data class CachedTodoList(
        val snapshot: TodoListSnapshot,
        val bounded: Boolean,
        val revision: String?,
        val etag: String?,
    )

    private suspend fun call(
        path: String,
        method: String = "GET",
        body: JsonElement? = null,
        slow: Boolean = false,
        headers: Map<String, String> = emptyMap(),
    ): JsonObject =
        requestWithOptions(path, method, body, TasksRequestOptions(headers = headers, slow = slow)).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            val text = it.body?.string().orEmpty()
            if (text.isBlank()) JsonObject(emptyMap()) else JsonCodec.parseToJsonElement(text).jsonObject
        }

    @OptIn(ExperimentalSerializationApi::class)
    private fun <T> decodeStream(response: Response, deserializer: DeserializationStrategy<T>, empty: () -> T): T {
        val body = response.body ?: return empty()
        return body.byteStream().buffered().use { input ->
            while (true) {
                input.mark(1)
                val first = input.read()
                if (first == -1) return@use empty()
                if (first != 9 && first != 10 && first != 13 && first != 32) {
                    input.reset()
                    break
                }
            }
            JsonCodec.decodeFromStream(deserializer, input)
        }
    }

    private sealed interface StreamGetResult<out T> {
        data class NotModified(val revision: String?, val etag: String?) : StreamGetResult<Nothing>
        data class Ok<T>(val value: T, val revision: String?, val etag: String?) : StreamGetResult<T>
    }

    /**
     * Stream a potentially large JSON response on [Dispatchers.IO] without buffering the full body or
     * materializing a whole-response `JsonObject` DOM, serialized behind the shared decode gate (#1446).
     * When [ifNoneMatch] is provided, 304 Not Modified short-circuits without decoding a body.
     */
    private suspend fun <T> streamGetConditional(
        path: String,
        deserializer: DeserializationStrategy<T>,
        ifNoneMatch: String? = null,
        extraHeaders: Map<String, String> = emptyMap(),
        empty: () -> T,
    ): StreamGetResult<T> = withContext(Dispatchers.IO) {
        HttpInboxAssistantTransport.jsonDecodeGate.withPermit {
            currentCoroutineContext().ensureActive()
            val headers = (if (ifNoneMatch != null) mapOf("If-None-Match" to ifNoneMatch) else emptyMap()) + extraHeaders
            val options = TasksRequestOptions(
                headers = headers,
                buffered = false,
                allowNotModified = ifNoneMatch != null,
            )
            requestWithOptions(path, "GET", null, options).use { response ->
                val revision = response.header(TODO_REVISION_HEADER)?.takeIf(String::isNotBlank)
                val etag = response.header("ETag")?.takeIf(String::isNotBlank)
                if (response.code == 304 && ifNoneMatch != null) {
                    return@withPermit StreamGetResult.NotModified(revision, etag)
                }
                if (!response.isSuccessful) throw HubFailure.from(response)
                StreamGetResult.Ok(decodeStream(response, deserializer, empty), revision, etag)
            }
        }
    }

    private suspend fun <T> streamGet(
        path: String,
        deserializer: DeserializationStrategy<T>,
        extraHeaders: Map<String, String> = emptyMap(),
        empty: () -> T,
    ): Pair<T, String?> = when (val result = streamGetConditional(path, deserializer, null, extraHeaders, empty)) {
        is StreamGetResult.Ok -> result.value to result.revision
        is StreamGetResult.NotModified -> error("Unexpected 304 without If-None-Match")
    }

    private suspend fun isTodoRevisionCurrent(revision: String): Boolean = withContext(Dispatchers.IO) {
        try {
            requestWithOptions(
                path("todos", "revision"),
                "GET",
                null,
                TasksRequestOptions(
                    headers = mapOf("If-None-Match" to revision),
                    buffered = false,
                    allowNotModified = true,
                ),
            ).use { it.code == 304 }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.kind == HubError.PairingExpired) throw failure
            false
        } catch (_: Exception) {
            false
        }
    }

    private fun path(vararg segments: String, query: Map<String, String> = emptyMap()): String {
        val url = HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1")
        segments.forEach { url.addPathSegment(it) }
        query.forEach { (k, v) -> url.addQueryParameter(k, v) }
        val built = url.build()
        return built.encodedPath + (built.encodedQuery?.let { "?$it" } ?: "")
    }

    override suspend fun lnMode(): LnModeResponse =
        JsonCodec.decodeFromJsonElement<LnModeResponse>(call(path("push", "ln-mode")))

    override suspend fun pushIntercepts(): PushInterceptsResponse {
        val rows = call(path("push", "intercepts"))["intercepts"]?.jsonArray?.mapNotNull {
            runCatching { JsonCodec.decodeFromJsonElement<PushIntercept>(it) }.getOrNull()
        }.orEmpty()
        return PushInterceptsResponse(rows)
    }

    override suspend fun taskAgent(key: persona.core.contracts.SessionKey): persona.core.contracts.Session? {
        if (features?.value?.contains("sessions_lookup") != true) return null
        val response = call(path("sessions", query = mapOf("summary" to "0", "limit" to "1",
            "machine_id" to key.machineId, "session_id" to key.sessionId)))
        return JsonCodec.decodeFromJsonElement<persona.core.contracts.SessionsResponse>(response)
            .sessions.firstOrNull { it.key == key }
    }

    /**
     * Summary rows of the unfiltered changes, only their identities kept, directory-hidden rows included as an exact
     * lookup finds them. No [since]: the counts answer's revision, which leaves no frozen page behind on the hub (a
     * one-row page of a longer list would).
     */
    override suspend fun sessionChanges(since: String?): SessionChanges? {
        if (features?.value?.contains("sessions_list") != true) return null
        if (since == null) {
            val counts = sessionList(mapOf("summary" to "1", "counts" to "1", "include_hidden" to "1"))
            return (counts["revision"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotEmpty() }
                ?.let { SessionChanges(it.content, emptySet()) }
        }
        val touched = mutableSetOf<SessionKey>()
        var cursor: String? = null
        while (true) {
            val query = mapOf("summary" to "1", "limit" to "200", "include_hidden" to "1", "since" to since) +
                (cursor?.let { mapOf("cursor" to it) } ?: emptyMap())
            val page = JsonCodec.decodeFromJsonElement<SessionListPage>(sessionList(query))
            if (page.revision.isEmpty()) return null
            page.sessions.mapTo(touched) { it.key }
            page.remove.forEach { encoded ->
                runCatching { JsonCodec.decodeFromString<List<String>>(encoded) }.getOrNull()
                    ?.takeIf { it.size == 2 }?.let { touched += SessionKey(it[0], it[1]) }
            }
            if (!page.hasMore) return SessionChanges(page.revision, touched)
            val next = requireNotNull(page.nextCursor) { "Missing session delta cursor" }
            require(next != cursor) { "Repeated session delta cursor" }
            cursor = next
        }
    }

    private suspend fun sessionList(query: Map<String, String>): JsonObject = try {
        call(path("sessions", query = query))
    } catch (failure: HubFailure) {
        if (failure.status == 409 && failure.code in setOf("cursor_expired", "revision_expired")) throw SessionListExpired()
        throw failure
    }

    private fun TodosPageResponse.snapshot(): TodoListSnapshot {
        val cursors = closedCursors?.mapNotNull { (manager, continuation) ->
            continuation.nextCursor.takeIf { continuation.hasMore && it.isNotBlank() }
                ?.let { TodoHistoryCursor(manager, it) }
        } ?: listOfNotNull(
            closedNextCursor?.takeIf { closedHasMore != false && it.isNotBlank() }
                ?.let { TodoHistoryCursor(null, it) },
        )
        return TodoListSnapshot(todos, counts, sharedBlockers.orEmpty(), cursors)
    }

    private suspend fun fetchTodosStreaming(cached: CachedTodoList?, supportsRevision: Boolean): CachedTodoList {
        suspend fun fetch(bounded: Boolean): CachedTodoList {
            val sameRead = cached?.takeIf { it.bounded == bounded }
            val query = if (bounded) mapOf("closed_limit" to TODO_CLOSED_LIMIT) else emptyMap()
            return when (val result = streamGetConditional(
                path("todos", query = query),
                TodosPageResponse.serializer(),
                ifNoneMatch = sameRead?.etag,
            ) { TodosPageResponse() }) {
                is StreamGetResult.NotModified -> {
                    val previous = requireNotNull(sameRead)
                    // An answer with no revision may be partial or have raced an update. Its ETag still applies.
                    previous.copy(
                        revision = result.revision.takeIf { supportsRevision },
                        etag = result.etag ?: previous.etag,
                    )
                }
                is StreamGetResult.Ok -> CachedTodoList(
                    snapshot = result.value.snapshot(),
                    bounded = bounded,
                    revision = result.revision.takeIf { supportsRevision },
                    etag = result.etag,
                )
            }
        }

        // Most older hubs ignore closed_limit and stream a complete list in the requested representation.
        // A hub that rejects the extra parameter can still serve its original unbounded route.
        return try {
            fetch(bounded = true)
        } catch (failure: HubFailure) {
            val unsupported = failure.status == 501 ||
                (failure.status == 400 && failure.code in setOf("invalid_todo_closed_limit", "todos_pagination_manager_required"))
            if (!unsupported) throw failure
            fetch(bounded = false)
        }
    }

    override suspend fun todos(): List<Todo> = todoList().todos

    // Suppress page-specific manager pins: the list and revision cover every manager.
    override suspend fun todoList(): TodoListSnapshot = withContext(RequestManager("")) {
        todosFetchLock.withLock {
            val supportsRevision = features?.value?.contains(TODO_REVISION_FEATURE) == true
            val cached = cachedTodoList
            val revision = cached?.revision
            if (cached != null && revision != null && supportsRevision && isTodoRevisionCurrent(revision)) {
                return@withLock cached.snapshot
            }
            val fetched = fetchTodosStreaming(cached, supportsRevision)
            if (fetched.snapshot !== cached?.snapshot) {
                // Each row's manager also routes its mutations and detail reads.
                fetched.snapshot.todos.forEach { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
            }
            cachedTodoList = fetched
            fetched.snapshot
        }
    }

    override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = withContext(RequestManager("")) {
        val (page, _) = streamGet(
            path("todos", query = mapOf("limit" to TODO_CLOSED_LIMIT, "cursor" to cursor.cursor)),
            TodosPageResponse.serializer(),
            extraHeaders = managerHeaders(cursor.manager),
        ) { TodosPageResponse() }
        val rows = page.todos.map { todo ->
            val row = if (todo.manager == null && cursor.manager != null) todo.copy(manager = cursor.manager) else todo
            AssistantManagerChoice.noteItem(listOf("todos", row.id), row.manager)
            row
        }
        val next = page.nextCursor.takeIf { page.hasMore == true && !it.isNullOrBlank() }
        TodoHistoryPage(rows, next)
    }

    override suspend fun todo(id: String): Todo? = withContext(RequestManager("")) {
        val pathSegments = listOf("todos", id)
        val knownManager = AssistantManagerChoice.itemManager(pathSegments)
        val defaultManager = AssistantManagerChoice.current.value.defaultId
        val firstManager = knownManager?.takeUnless { it == defaultManager }
        val managers = if (knownManager != null) {
            listOf(firstManager)
        } else {
            val olderOwners = todosFetchLock.withLock {
                cachedTodoList?.snapshot?.closedCursors.orEmpty().mapNotNull { it.manager }
            }
            listOf(null) + olderOwners.filterNot { it == defaultManager }.distinct()
        }
        var offline: HubFailure? = null
        for (manager in managers) {
            try {
                val (answer, _) = streamGet(
                    path("todos", id),
                    TodoItemRead.serializer(),
                    extraHeaders = managerHeaders(manager),
                ) { TodoItemRead() }
                val row = answer.todo?.takeIf { it.id == id } ?: return@withContext null
                val owner = row.manager ?: manager ?: knownManager
                if (owner != null) AssistantManagerChoice.noteItem(pathSegments, owner)
                return@withContext if (row.manager == owner) row else row.copy(manager = owner)
            } catch (failure: HubFailure) {
                when {
                    failure.status == 404 -> continue
                    failure.status == 503 && failure.code == "assistant_offline" -> offline = failure
                    else -> throw failure
                }
            }
        }
        // An unknown older to-do can be under a different manager than the default.
        // An unavailable candidate leaves the result unconfirmed.
        offline?.let { throw it }
        null
    }

    // A new to-do is the current assistant's (the client names it on `POST todos`), or the one the caller named for it
    // (a RequestManager: an agent's own assistant when it is linked at once; "" the default's).
    override suspend fun createTodo(title: String, notes: String, due: TodoDue?): Todo =
        createTodo(title, notes, due, repositoryBindings = null)

    override suspend fun createTodo(
        title: String,
        notes: String,
        due: TodoDue?,
        repositoryBindings: CreateRepositoryBindings?,
    ): Todo {
        val named = kotlinx.coroutines.currentCoroutineContext()[persona.core.contracts.api.RequestManager]
        val owner = if (named != null) named.id.ifEmpty { null } else AssistantManagerChoice.current.value.manager
        val made: Todo = JsonCodec.decodeFromJsonElement(call(path("todos"), "POST", buildJsonObject {
            put("title", title)
            put("notes", notes)
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
                null -> Unit
            }
            repositoryBindings?.let { put("repository_bindings", it.toJson()) }
        })["todo"] ?: error("no todo in the answer"))
        return (if (made.manager == null) made.copy(manager = owner) else made)
            .also { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
    }

    private fun managerHeaders(manager: String?): Map<String, String> {
        val clean = manager?.trim().orEmpty()
        return if (clean.isNotEmpty()) mapOf(ManagerHeader to clean) else emptyMap()
    }

    override suspend fun createTodoWithImages(
        title: String,
        notes: String,
        due: TodoDue?,
        images: List<TodoImageUpload>,
        operationId: String?,
    ): Todo {
        if (images.isEmpty()) return createTodo(title, notes, due)
        val named = kotlinx.coroutines.currentCoroutineContext()[persona.core.contracts.api.RequestManager]
        val owner = if (named != null) named.id.ifEmpty { null } else AssistantManagerChoice.current.value.manager
        val headers = buildMap {
            operationId?.trim()?.takeIf(String::isNotEmpty)?.let { put(OP_ID_HEADER, it) }
        }
        val response = call(path("todos"), "POST", buildJsonObject {
            put("title", title)
            put("notes", notes)
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
                null -> Unit
            }
            put("images", JsonCodec.encodeToJsonElement(ListSerializer(TodoImageUpload.serializer()), images))
        }, headers = headers)
        val state = (response["state"] as? JsonPrimitive)?.content
        if (state == "pending" || state == "unknown") {
            throw IllegalStateException("To-do create is unconfirmed")
        }
        val todoElement = response["todo"] ?: throw IllegalStateException("To-do create is unconfirmed")
        val made: Todo = JsonCodec.decodeFromJsonElement(todoElement)
        if (made.id.isBlank()) throw IllegalStateException("To-do create is unconfirmed")
        val persisted = made.images
        val matches = persisted.size == images.size && images.all { wanted ->
            persisted.any { saved -> saved.id == wanted.id && saved.mime == wanted.mime }
        }
        if (!matches) {
            val cleanupHeaders = managerHeaders(made.manager ?: owner)
            try {
                call(path("todos", made.id), "DELETE", headers = cleanupHeaders)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                throw TodoImagesNotSavedException(
                    cleanupFailed = true,
                    message = "The hub created a to-do without its images and couldn't remove it.",
                )
            }
            throw TodoImagesNotSavedException(
                cleanupFailed = false,
                message = "The hub didn't save the images.",
            )
        }
        return (if (made.manager == null) made.copy(manager = owner) else made)
            .also { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
    }

    override suspend fun todoImageBytes(todoId: String, imageId: String, manager: String?): ByteArray =
        withContext(Dispatchers.IO) {
            val options = TasksRequestOptions(headers = managerHeaders(manager), buffered = false)
            requestWithOptions(path("todos", todoId, "images", imageId), "GET", null, options).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                val body = response.body ?: throw IOException("Empty todo image response")
                if (body.contentLength() > MAX_TODO_IMAGE_DOWNLOAD_BYTES ||
                    body.source().request(MAX_TODO_IMAGE_DOWNLOAD_BYTES + 1)
                ) {
                    throw IOException("Todo image too large")
                }
                val bytes = body.source().buffer.readByteArray()
                if (bytes.isEmpty()) throw IOException("Empty todo image response")
                bytes
            }
        }

    override suspend fun todoCausalTrace(todoId: String, manager: String?): TodoCausalTraceResponse? = try {
        val decoded = JsonCodec.decodeFromJsonElement<TodoCausalTraceResponse>(
            call(path("todos", todoId, "trace"), headers = managerHeaders(manager)),
        )
        decoded.copy(
            todoId = decoded.todoId.ifBlank { todoId },
            count = if (decoded.count > 0 || decoded.events.isEmpty()) decoded.count else decoded.events.size,
        )
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        // Older hubs without `/trace` (plain 404) or hubs with `todos_v2` disabled (409) degrade gracefully.
        if (failure.status == 409 || (failure.status == 404 && failure.code != "todo_not_found")) null else throw failure
    }

    override suspend fun todoBoard(manager: String?): TodoBoardRead? = try {
        val headers = managerHeaders(manager)
        val options = TasksRequestOptions(headers = headers, buffered = false)
        withContext(Dispatchers.IO) {
            HttpInboxAssistantTransport.jsonDecodeGate.withPermit {
                currentCoroutineContext().ensureActive()
                requestWithOptions(
                    path("todos", query = mapOf("closed_limit" to TODO_CLOSED_LIMIT)),
                    "GET",
                    null,
                    options,
                ).use { response ->
                    if (!response.isSuccessful) throw HubFailure.from(response)
                    decodeStream(response, TodoBoardRead.serializer()) { TodoBoardRead() }
                }
            }
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        if (failure.status == 404 || failure.status == 409 || failure.status == 501) null else throw failure
    }

    override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            title?.let { put("title", it) }
            notes?.let { put("notes", it) }
            done?.let { put("done", it) }
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoSeen(id: String, seen: Boolean): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id, "seen"), if (seen) "PUT" else "DELETE",
            if (seen) JsonObject(emptyMap()) else null)["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoPlan(id: String, plan: persona.core.contracts.TodoPlan): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", todoPlanBody(plan))["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoDue(id: String, due: TodoDue): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
            }
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun clearTodoDue(id: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            put("due_at", JsonNull)
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoPriority(id: String, priority: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            put("priority", priority)
        })["todo"] ?: error("no todo in the answer")))

    /** One to-do's answer comes from its manager unstamped: it keeps the manager its list showed it under. */
    private fun stamped(todo: Todo): Todo =
        if (todo.manager != null) todo else todo.copy(manager = AssistantManagerChoice.itemHeader(listOf("todos", todo.id)))

    override suspend fun deleteTodo(id: String) {
        call(path("todos", id), "DELETE")
    }

    override suspend fun todoDecisions(todoId: String): List<TodoDecision> =
        JsonCodec.decodeFromJsonElement<TodoDecisionsResponse>(call(path("todos", todoId, "decisions", query = mapOf("all" to "1"))))
            .decisions.orEmpty()

    override suspend fun addTodoDecision(todoId: String, question: String, choice: String, reason: String, supersedesId: String): TodoDecision =
        JsonCodec.decodeFromJsonElement<TodoDecisionResponse>(call(path("todos", todoId, "decisions"), "POST", buildJsonObject {
            put("question", question.trim())
            put("choice", choice.trim())
            reason.trim().takeIf { it.isNotEmpty() }?.let { put("reason", it) }
            supersedesId.takeIf { it.isNotEmpty() }?.let { put("supersedes_id", it) }
        })).decision

    override suspend fun todoRepositories(todoId: String): TaskRepositorySet? = try {
        JsonCodec.decodeFromJsonElement(call(path("todos", todoId, "repositories")))
    } catch (failure: HubFailure) {
        if ((failure.status == 404 || failure.status == 405) && failure.code != "task_repositories_not_found") null
        else throw failure
    }

    override suspend fun setTodoRepositories(
        todoId: String,
        expectedRevision: Long,
        expectedCatalogRevision: Long,
        repositories: List<TaskRepositoryInput>,
    ): TaskRepositorySet = JsonCodec.decodeFromJsonElement(
        call(
            path("todos", todoId, "repositories"),
            "PUT",
            buildJsonObject {
                put("expected_revision", expectedRevision)
                put("expected_catalog_revision", expectedCatalogRevision)
                put("repositories", JsonArray(repositories.map(TaskRepositoryInput::toJson)))
            },
        ),
    )

    override suspend fun setTodoRepositoryLinks(
        todoId: String,
        repoId: String,
        expectedRevision: Long,
        links: List<RepositoryLinkInput>,
    ): TaskRepositorySet = JsonCodec.decodeFromJsonElement(
        call(
            path("todos", todoId, "repositories", repoId, "links"),
            "PUT",
            buildJsonObject {
                put("expected_revision", expectedRevision)
                put("links", JsonArray(links.map(RepositoryLinkInput::toJson)))
            },
        ),
    )

    override suspend fun assistantRepositories(): RepositoryCatalog? = try {
        JsonCodec.decodeFromJsonElement(call(path("assistant", "repositories")))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) null else throw failure
    }

    override suspend fun submitTodoDecisionsBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse {
        val body = JsonCodec.encodeToJsonElement(TodoDecisionBatchRequest.serializer(), TodoDecisionBatchRequest(items))
        return JsonCodec.decodeFromJsonElement<TodoDecisionBatchResponse>(
            call(path("todos", "decisions", "batch"), "POST", body),
        )
    }

    override suspend fun todoDecisionGroups(): TodoDecisionGroupsResponse? = try {
        JsonCodec.decodeFromJsonElement<TodoDecisionGroupsResponse>(call(path("todos", "decisions", "groups")))
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        // Older hubs (404) or hubs with todos_v2 disabled (409 todos_v2_disabled) fall back cleanly to flat queue.
        if (failure.status == 404 || failure.status == 409) null else throw failure
    }

    override suspend fun linkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        call(path("todos", todoId, "agents", machineId, sessionId), "PUT", JsonObject(emptyMap()))
    }

    override suspend fun unlinkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        call(path("todos", todoId, "agents", machineId, sessionId), "DELETE")
    }

    override suspend fun linkTodoSpace(todoId: String, machineId: String, space: String) {
        call(path("todos", todoId, "spaces", machineId, space), "PUT", JsonObject(emptyMap()))
    }

    override suspend fun unlinkTodoSpace(todoId: String, machineId: String, space: String) {
        call(path("todos", todoId, "spaces", machineId, space), "DELETE")
    }

    private val feedOwners = java.util.concurrent.ConcurrentHashMap<String, String>()
    private val conversationOwners = java.util.concurrent.ConcurrentHashMap<String, String>()

    override fun noteFeedOwner(item: FeedItem, manager: String?) {
        val owner = persona.core.contracts.pushManager(manager)
        feedOwners[item.id] = owner
        conversationOwners[item.conversation] = owner
    }

    private fun feedOwner(conversation: String): String = conversationOwners[conversation]
        ?: AssistantManagerChoice.itemManager(listOf("assistant", "conversations", conversation))
        ?: AssistantManagerChoice.current.value.defaultId

    override suspend fun feed(conversation: String, since: String?): FeedResponse =
        readFeed(conversation, since, null, feedOwner(conversation), paginated = false)

    override fun feedPages(conversation: String): persona.core.contracts.api.FeedPageReader {
        val owner = feedOwner(conversation)
        var snapshotLoaded = false
        return persona.core.contracts.api.FeedPageReader { since, cursor ->
            val skipSnapshot = cursor != null && snapshotLoaded
            readFeed(conversation, since, cursor, owner, paginated = true, skipSnapshot = skipSnapshot).also {
                if (cursor == null) snapshotLoaded = true
            }
        }
    }

    @OptIn(ExperimentalSerializationApi::class)
    private suspend fun readFeed(
        conversation: String,
        since: String?,
        cursor: String?,
        owner: String,
        paginated: Boolean,
        skipSnapshot: Boolean = false,
    ): FeedResponse {
        val query = buildMap {
            if (paginated) put(ManagerQuery, owner)
            if (cursor != null) {
                put("cursor", cursor)
                if (skipSnapshot) put("snapshot", "0")
            } else {
                if (paginated) put("paginate", "1")
                since?.let { put("since", it) }
            }
        }
        // This app clips the feed to its loaded history itself (AssistantLines.lines, earliest), so a read without since
        // gets all of it; a client that does not declare it gets the last day plus open cards (#23048).
        val (response, _) = streamGet(
            path("assistant", "conversations", conversation, "feed", query = query),
            FeedResponse.streamingSerializer(),
            mapOf("X-Persona-Features" to FeedFullFeature),
        ) { FeedResponse() }
        response.items.forEach { feedOwners.putIfAbsent(it.id, owner) }
        conversationOwners.putIfAbsent(conversation, owner)
        return response
    }

    override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = startPlan(id, remember, null)

    override suspend fun startPlan(id: String, remember: Boolean, tasks: List<PlanTask>?): TaskPlan =
        plan(call(path("task-plans", id, "start"), "POST", buildJsonObject {
            tasks?.let { put("tasks", JsonCodec.encodeToJsonElement(ListSerializer(PlanTask.serializer()), it)) }
            put("remember", remember)
        }))

    override suspend fun dismissPlan(id: String): TaskPlan = plan(call(path("task-plans", id, "dismiss"), "POST", JsonObject(emptyMap())))

    override suspend fun retryTask(todoId: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", todoId, "retry"), "POST", JsonObject(emptyMap()))["todo"]
            ?: error("no todo in the answer")))

    override suspend fun retryTaskOnLauncher(todoId: String, launcher: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", todoId, "retry"), "POST", buildJsonObject {
            put("launcher", launcher)
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun answerTaskStart(todoId: String, choice: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", todoId, "start", "answer"), "POST", buildJsonObject {
            put("choice", choice)
        }, slow = true)["todo"] ?: error("no todo in the answer")))

    override suspend fun acceptTask(todoId: String, askedAt: String) {
        call(path("todos", todoId, "accept"), "POST", buildJsonObject { put("asked_at", askedAt) })
    }

    override suspend fun answerTask(todoId: String, askedAt: String, answer: persona.core.contracts.api.AskAnswer) {
        call(path("todos", todoId, "accept"), "POST", buildJsonObject {
            put("asked_at", askedAt)
            when (answer) {
                is persona.core.contracts.api.AskAnswer.Option -> put("option", answer.label)
                is persona.core.contracts.api.AskAnswer.Response -> put("response", answer.code)
            }
        })
    }

    override suspend fun markLaterHandled(questionId: String) {
        call(path("later", questionId, "handled"), "POST", JsonObject(emptyMap()))
    }

    override suspend fun ruleAlways(suggestionId: String): persona.core.contracts.RuleSuggestionMade =
        JsonCodec.decodeFromJsonElement(call(path("assistant", "rule-suggestions", suggestionId, "always"), "POST", JsonObject(emptyMap())))

    override suspend fun ruleNotNow(suggestionId: String) {
        call(path("assistant", "rule-suggestions", suggestionId, "not-now"), "POST", JsonObject(emptyMap()))
    }

    override suspend fun removeTask(todoId: String) {
        call(path("todos", todoId), "DELETE")
    }

    override suspend fun route(conversation: String, todoId: String, text: String): FeedItem =
        item(call(path("assistant", "conversations", conversation, "route"), "POST",
            buildJsonObject { put("todo_id", todoId); put("text", text) }))

    override suspend fun today(conversation: String): FeedItem =
        item(call(path("assistant", "conversations", conversation, "today"), "POST", JsonObject(emptyMap())))

    override suspend fun mainConversation(): String? =
        (call(path("assistant"))["main"] as? kotlinx.serialization.json.JsonPrimitive)?.content?.takeIf(String::isNotBlank)

    override suspend fun inboxReply(itemId: String, text: String, card: String?) {
        call(path("inbox", itemId, "reply"), "POST", buildJsonObject { put("text", text); card?.let { put("card", it) } })
    }

    override suspend fun dismissMessage(cardId: String, draft: String): persona.core.contracts.api.MessageDraftDismissal {
        val owner = feedOwners[cardId] ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
        feedOwners[cardId] = owner
        val response = call(path("assistant", "feed", cardId, "dismiss", query = mapOf("manager" to owner)), "POST", buildJsonObject { put("draft", draft) })
        val token = (response["dismissal_id"] as? kotlinx.serialization.json.JsonPrimitive)?.content?.takeIf(String::isNotBlank)
            ?: error("no dismissal token in the answer")
        return persona.core.contracts.api.MessageDraftDismissal(item(response), token)
    }

    override suspend fun undoDismissMessage(cardId: String, dismissalId: String): FeedItem =
        item(call(path("assistant", "feed", cardId, "undo-dismiss", query = mapOf("manager" to
            (feedOwners[cardId] ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER))), "POST", buildJsonObject { put("dismissal_id", dismissalId) }))

    override suspend fun viewAction(conversation: String, key: String, input: ExtensionViewActionInput): AssistantViewAnswer =
        cardCall(path("assistant", "conversations", conversation, "views", key, "actions"),
            JsonCodec.encodeToJsonElement(ExtensionViewActionInput.serializer(), input))

    override suspend fun viewHtmlAction(conversation: String, key: String, input: ExtensionAssistantHTMLActionInput): AssistantViewAnswer =
        cardCall(path("assistant", "conversations", conversation, "views", key, "html-actions"),
            JsonCodec.encodeToJsonElement(ExtensionAssistantHTMLActionInput.serializer(), input))

    /**
     * A card's action: the recorded answer, an HTML page's checked link, or one of the two 409s with what their body
     * carries (the recorded answer; the card's current version and view, `ViewChangedError`).
     */
    private suspend fun cardCall(path: String, body: JsonElement): AssistantViewAnswer {
        val o = try { call(path, "POST", body) } catch (failure: HubFailure) {
            if (failure.status != 409) throw failure
            val error = failure.body?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
            return if (failure.code == "already_answered") AssistantViewAnswer.AlreadyAnswered(
                error?.get("action")?.let { runCatching { JsonCodec.decodeFromJsonElement(ExtensionViewAction.serializer(), it) }.getOrNull() })
            else {
                // view_changed, or an older hub's plain conflict for the same version check.
                val changed = error?.let { runCatching { JsonCodec.decodeFromJsonElement(ExtensionViewChangedError.serializer(), it) }.getOrNull() }
                AssistantViewAnswer.ViewChanged(changed?.version?.takeIf { it > 0 }, changed?.view)
            }
        }
        if (o["open"] != null) {
            val open = JsonCodec.decodeFromJsonElement(ExtensionAssistantHTMLOpenResult.serializer(), o)
            if (open.open.isEmpty() || open.version <= 0) error("no checked link in the answer")
            return AssistantViewAnswer.Open(open.open, open.version)
        }
        return AssistantViewAnswer.Recorded(JsonCodec.decodeFromJsonElement(ExtensionViewAction.serializer(),
            o["action"] ?: error("no action in the answer")))
    }

    private fun plan(o: JsonObject): TaskPlan = JsonCodec.decodeFromJsonElement(o["plan"] ?: error("no plan in the answer"))
    private fun item(o: JsonObject): FeedItem = JsonCodec.decodeFromJsonElement(o["item"] ?: error("no item in the answer"))
}

/** The PATCH body of a to-do's plan (#4636), as iOS `TodoPlanChange` encodes it: every field sent, null clears. */
internal fun todoPlanBody(plan: persona.core.contracts.TodoPlan) = buildJsonObject {
    when (val due = plan.due) {
        null -> put("due_at", JsonNull)
        is TodoDue.At -> put("due_at", due.at.toString())
        is TodoDue.Day -> put("due_date", due.day.toString())
    }
    put("remind_at", plan.remindAt?.toString()?.let(::JsonPrimitive) ?: JsonNull)
    put("priority", plan.priority)
}
