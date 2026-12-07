package persona.core.hub

import java.io.File
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import okhttp3.mockwebserver.MockResponse
import okio.Buffer
import okio.BufferedSource
import okio.Source
import okio.Timeout
import okio.buffer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpTasksApiStreamingAndPaginationTest {
    private data class RecordedCall(
        val path: String,
        val method: String,
        val options: TasksRequestOptions,
    )

    private fun trackedApi(
        server: MockWebServer,
        features: Set<String> = emptySet(),
    ): Pair<HttpTasksApi, MutableList<RecordedCall>> {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        val recorded = mutableListOf<RecordedCall>()
        val api = HttpTasksApi({ path, method, body, options ->
            recorded += RecordedCall(path, method, options)
            val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
            val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                options.headers.forEach { (k, v) -> header(k, v) }
            }.build()
            http.newCall(req).execute()
        }, MutableStateFlow(features))
        return api to recorded
    }

    @Test
    fun defaultWindowStreamsFiftyClosedRowsAndAllOpenRowsWithWholeListProjections() = runBlocking {
        MockWebServer().use { server ->
            val (api, calls) = trackedApi(server)
            val open = (1..73).map { """{"id":"open-$it"}""" }
            val closed = (1..50).map { """{"id":"closed-$it","done_at":"2026-12-01T00:00:00Z"}""" }
            server.enqueue(MockResponse().setBody(
                """{"todos":[${(open + closed).joinToString()}],
                    "counts":{"open":73,"sections":{"done":132}},
                    "shared_blockers":[{"key":"waiting","kind":"issue","todo_ids":["open-1","open-2"],"count":2}],
                    "closed_next_cursor":"older","closed_has_more":true}""",
            ))

            val snapshot = api.todoList()
            assertEquals((1..73).map { "open-$it" }, snapshot.todos.filterNot { it.isDone }.map { it.id })
            assertEquals((1..50).map { "closed-$it" }, snapshot.todos.filter { it.isDone }.map { it.id })
            assertEquals(73, snapshot.counts?.open)
            assertEquals(132, snapshot.counts?.sections?.done)
            assertEquals(listOf("open-1", "open-2"), snapshot.sharedBlockers.single().todoIds.map { it.raw })
            assertEquals(listOf(TodoHistoryCursor(null, "older")), snapshot.closedCursors)
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)
            assertEquals(1, server.requestCount)
            assertFalse(calls.single().options.buffered)
        }
    }

    @Test
    fun managerContinuationsAreUsedOnlyOnDemandAndKeepOpaqueCursorsAndOwners() = runBlocking {
        MockWebServer().use { server ->
            val (api, calls) = trackedApi(server)
            val opaque = "older /+?&="
            server.enqueue(MockResponse().setBody(
                """{"todos":[{"id":"base","manager":"assistant"}],
                    "closed_next_cursor":"ignored-default","closed_has_more":true,
                    "closed_cursors":{"assistant":{"next_cursor":"assistant-older","has_more":true},
                        "m-work":{"next_cursor":"$opaque","has_more":true},
                        "m-exhausted":{"next_cursor":"do-not-use","has_more":false}}}""",
            ))
            val snapshot = api.todoList()
            assertEquals(
                listOf(TodoHistoryCursor("assistant", "assistant-older"), TodoHistoryCursor("m-work", opaque)),
                snapshot.closedCursors,
            )
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)
            assertEquals(1, server.requestCount)

            server.enqueue(MockResponse().setBody(
                """{"todos":[{"id":"old-open"},{"id":"history","done_at":"2026-11-01T00:00:00Z"}],
                    "next_cursor":"last-page","has_more":true}""",
            ))
            val start = snapshot.closedCursors.last()
            val page = api.todoHistory(start)
            assertEquals(listOf("old-open", "history"), page.todos.map { it.id })
            assertEquals(listOf("m-work", "m-work"), page.todos.map { it.manager })
            assertEquals("last-page", page.nextCursor)
            val first = server.takeRequest()
            assertEquals("/api/v1/todos", first.requestUrl?.encodedPath)
            assertEquals("50", first.requestUrl?.queryParameter("limit"))
            assertEquals(opaque, first.requestUrl?.queryParameter("cursor"))
            assertNull(first.requestUrl?.queryParameter("closed_limit"))
            assertEquals("m-work", first.getHeader("X-Persona-Manager"))
            assertNull(first.getHeader("If-None-Match"))

            server.enqueue(MockResponse().setBody("""{"todos":[],"next_cursor":"ignored","has_more":false}"""))
            val end = api.todoHistory(start.copy(cursor = requireNotNull(page.nextCursor)))
            assertTrue(end.todos.isEmpty())
            assertNull(end.nextCursor)
            assertEquals("/api/v1/todos?limit=50&cursor=last-page", server.takeRequest().path)
            assertTrue(calls.all { !it.options.buffered })
        }
    }

    @Test
    fun revisionAndEtag304ReuseTheFullBoundedSnapshot() = runBlocking {
        MockWebServer().use { server ->
            val (api, calls) = trackedApi(server, features = setOf("todo_revision"))
            val rev1 = """W/"tr1-hub-1""""
            val rev2 = """W/"tr1-hub-2""""
            val rev3 = """W/"tr1-hub-3""""
            val etag = """W/"t1-same""""
            server.enqueue(MockResponse()
                .addHeader("X-Persona-Todos-Revision", rev1)
                .addHeader("ETag", etag)
                .setBody(
                    """{"todos":[{"id":"base"}],"counts":{"open":1,"sections":{"done":70}},
                        "shared_blockers":[{"key":"wait","count":2}],
                        "closed_next_cursor":"history-1","closed_has_more":true}""",
                ))
            val snapshot = api.todoList()
            assertEquals(70, snapshot.counts?.sections?.done)
            assertEquals("wait", snapshot.sharedBlockers.single().key)
            assertEquals("history-1", snapshot.closedCursors.single().cursor)
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)

            server.enqueue(MockResponse().setResponseCode(304).addHeader("X-Persona-Todos-Revision", rev1))
            assertSame(snapshot, api.todoList())
            val unchanged = server.takeRequest()
            assertEquals("/api/v1/todos/revision", unchanged.path)
            assertEquals(rev1, unchanged.getHeader("If-None-Match"))
            assertEquals(2, server.requestCount)

            server.enqueue(MockResponse().addHeader("X-Persona-Todos-Revision", rev2))
            server.enqueue(MockResponse().setResponseCode(304).addHeader("X-Persona-Todos-Revision", rev2))
            assertSame(snapshot, api.todoList())
            assertEquals(rev1, server.takeRequest().getHeader("If-None-Match"))
            val conditional = server.takeRequest()
            assertEquals("/api/v1/todos?closed_limit=50", conditional.path)
            assertEquals(etag, conditional.getHeader("If-None-Match"))

            server.enqueue(MockResponse().setResponseCode(304).addHeader("X-Persona-Todos-Revision", rev2))
            assertSame(snapshot.todos, api.todos())
            val recheck = server.takeRequest()
            assertEquals("/api/v1/todos/revision", recheck.path)
            assertEquals(rev2, recheck.getHeader("If-None-Match"))

            server.enqueue(MockResponse().addHeader("X-Persona-Todos-Revision", rev3))
            server.enqueue(MockResponse()
                .addHeader("X-Persona-Todos-Revision", rev3)
                .setBody("""{"todos":[{"id":"new"}],"closed_next_cursor":"history-2","closed_has_more":true}"""))
            val updated = api.todoList()
            assertEquals(listOf("new"), updated.todos.map { it.id })
            assertEquals("history-2", updated.closedCursors.single().cursor)
            assertEquals(7, server.requestCount)
            assertTrue(calls.all { !it.options.buffered })
        }
    }

    @Test
    fun missingRevisionOnList304KeepsEtagButDoesNotRevalidateStaleRevision() = runBlocking {
        MockWebServer().use { server ->
            val (api, _) = trackedApi(server, features = setOf("todo_revision"))
            val etag = """W/"t1-partial""""
            server.enqueue(MockResponse()
                .addHeader("X-Persona-Todos-Revision", """W/"tr1-complete"""")
                .addHeader("ETag", etag)
                .setBody("""{"todos":[{"id":"kept"}]}"""))
            val snapshot = api.todoList()
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)

            server.enqueue(MockResponse().setResponseCode(409)
                .setBody("""{"error":"Revision unavailable","code":"todo_revision_unavailable"}"""))
            server.enqueue(MockResponse().setResponseCode(304))
            assertSame(snapshot, api.todoList())
            assertEquals("/api/v1/todos/revision", server.takeRequest().path)
            assertEquals(etag, server.takeRequest().getHeader("If-None-Match"))

            server.enqueue(MockResponse().setResponseCode(304))
            assertSame(snapshot, api.todoList())
            val conditional = server.takeRequest()
            assertEquals("/api/v1/todos?closed_limit=50", conditional.path)
            assertEquals(etag, conditional.getHeader("If-None-Match"))
            assertEquals(4, server.requestCount)
        }
    }

    @Test
    fun olderHubIgnoringClosedLimitKeepsCompleteHistoryAndEtag() = runBlocking {
        MockWebServer().use { server ->
            val (api, calls) = trackedApi(server)
            val etag = """W/"t1-legacy""""
            val closed = (1..70).joinToString { """{"id":"old-$it","done_at":"2026-12-01T00:00:00Z"}""" }
            server.enqueue(MockResponse().addHeader("ETag", etag).setBody("""{"todos":[$closed]}"""))
            val snapshot = api.todoList()
            assertEquals(70, snapshot.todos.size)
            assertTrue(snapshot.closedCursors.isEmpty())
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)

            server.enqueue(MockResponse().setResponseCode(304))
            assertSame(snapshot, api.todoList())
            val conditional = server.takeRequest()
            assertEquals("/api/v1/todos?closed_limit=50", conditional.path)
            assertEquals(etag, conditional.getHeader("If-None-Match"))
            assertTrue(calls.last().options.allowNotModified)
            assertTrue(calls.all { !it.options.buffered })
        }
    }

    @Test
    fun explicitlyRejectedClosedLimitFallsBackWithEtagScopedToLegacyRead() = runBlocking {
        MockWebServer().use { server ->
            val (api, _) = trackedApi(server)
            val etag = """W/"t1-legacy""""
            fun rejectClosedLimit() = MockResponse().setResponseCode(400)
                .setBody("""{"error":"Closed limit unsupported","code":"invalid_todo_closed_limit"}""")
            server.enqueue(rejectClosedLimit())
            server.enqueue(MockResponse().addHeader("ETag", etag).setBody(
                """{"todos":[{"id":"old","done_at":"2026-12-01T00:00:00Z"}],"counts":{"sections":{"done":1}}}""",
            ))
            val snapshot = api.todoList()
            assertEquals(listOf("old"), snapshot.todos.map { it.id })
            assertTrue(snapshot.closedCursors.isEmpty())
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)
            assertEquals("/api/v1/todos", server.takeRequest().path)

            server.enqueue(rejectClosedLimit())
            server.enqueue(MockResponse().setResponseCode(304))
            assertSame(snapshot, api.todoList())
            val bounded = server.takeRequest()
            assertEquals("/api/v1/todos?closed_limit=50", bounded.path)
            assertNull(bounded.getHeader("If-None-Match"))
            val legacy = server.takeRequest()
            assertEquals("/api/v1/todos", legacy.path)
            assertEquals(etag, legacy.getHeader("If-None-Match"))

            server.enqueue(MockResponse().setBody("""{"todos":[],"closed_next_cursor":"now-supported"}"""))
            assertEquals("now-supported", api.todoList().closedCursors.single().cursor)
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)
        }
    }

    @Test
    fun exactReadFindsOlderTodoOnItsManagerWithoutPaging() = runBlocking {
        MockWebServer().use { server ->
            val (api, _) = trackedApi(server)
            server.enqueue(MockResponse().setBody(
                """{"todos":[],"closed_cursors":{"m-history":{"next_cursor":"older","has_more":true}}}""",
            ))
            val _ = api.todoList()
            assertEquals("/api/v1/todos?closed_limit=50", server.takeRequest().path)

            server.enqueue(MockResponse().setResponseCode(404)
                .setBody("""{"error":"To-do not found","code":"todo_not_found"}"""))
            server.enqueue(MockResponse().setBody(
                """{"todo":{"id":"old-target","title":"Completed earlier","done_at":"2026-11-01T00:00:00Z"},"rounds":[]}""",
            ))
            val old = api.todo("old-target")
            assertEquals("Completed earlier", old?.title)
            assertEquals("m-history", old?.manager)
            assertTrue(old?.isDone == true)
            val defaultRead = server.takeRequest()
            assertEquals("/api/v1/todos/old-target", defaultRead.path)
            assertNull(defaultRead.getHeader("X-Persona-Manager"))
            val ownerRead = server.takeRequest()
            assertEquals(defaultRead.path, ownerRead.path)
            assertEquals("m-history", ownerRead.getHeader("X-Persona-Manager"))
        }
    }

    @Test
    fun feedReadsStreamWithoutBuffering() = runBlocking {
        MockWebServer().use { server ->
            val (api, calls) = trackedApi(server)
            server.enqueue(MockResponse().setBody("""{"items":[{"id":"f1","conversation":"c1","kind":"notice"}],"next_cursor":""}"""))
            val page = api.feedPages("c1").read(null, null)
            assertEquals(listOf("f1"), page.items.map { it.id })
            assertEquals("", page.nextCursor)
            assertEquals(1, calls.size)
            assertFalse(calls.single().options.buffered)
            assertNull(server.takeRequest().getHeader("If-None-Match"))
        }
    }

    @Test
    fun streams25MiBTodosPayloadInside64MiBHeapJvm() {
        val javaBin = File(System.getProperty("java.home"), "bin/java").absolutePath
        val classpath = System.getProperty("java.class.path")
        val process = ProcessBuilder(
            javaBin,
            "-Xmx64m",
            "-XX:+ExitOnOutOfMemoryError",
            "-cp",
            classpath,
            TodosLowHeapStreamRunner::class.java.name,
        ).redirectErrorStream(true).start()
        val output = process.inputStream.bufferedReader().readText()
        assertTrue("Low-heap child JVM timed out:\n$output", process.waitFor(60, TimeUnit.SECONDS))
        assertEquals("64 MiB low-heap streaming runner failed:\n$output", 0, process.exitValue())
        assertTrue("Expected >= 25 MiB rich todos + single oversized unknown-field todo:\n$output",
            output.contains("COUNT=1250") && output.contains("WIRE_OK=true") && output.contains("SINGLE_OVERSIZED_OK=true"))
        println(output.trim())
    }
}

/**
 * Child-JVM entry point run under `-Xmx64m` to prove [HttpTasksApi.todos] and [persona.core.contracts.WireSerializer]
 * stream a 25+ MiB `/api/v1/todos` payload with rich nested [persona.core.contracts.Todo] fields AND skip a 25+ MiB
 * unknown subtree inside a single [persona.core.contracts.Todo] without materializing a whole-body DOM or blowing `HashMap`.
 */
object TodosLowHeapStreamRunner {
    private const val TARGET_COUNT = 1250
    private const val MIN_WIRE_BYTES = 25L * 1024 * 1024

    @JvmStatic
    fun main(args: Array<String>) {
        // Phase 1: 1,250 rich nested Todos (every major nested model populated + CJK text + server-only brief.log/view)
        // totaling > 25 MiB wire bytes, verifying real nested fields survive decoding (not empty-shell Todos).
        val logEntry = """{"at":"2026-11-26T00:00:00Z","actor":"supervisor","kind":"progress","summary":"检查进展与日志上下文记录验证结果"}"""
        val briefLog = (0 until 160).joinToString(",") { logEntry }
        val viewBlock = """{"phase":"working","section":"active","reason":"running","steps":{"done":3,"total":5},"detail":"等待验证结果确认"}"""
        var wireBytes = 0L

        val richBody = object : ResponseBody() {
            override fun contentType() = "application/json".toMediaType()
            override fun contentLength() = -1L
            override fun source(): BufferedSource {
                var index = -1
                var pending = ByteArray(0)
                var offset = 0
                return object : Source {
                    override fun timeout() = Timeout.NONE
                    override fun close() = Unit
                    override fun read(sink: Buffer, byteCount: Long): Long {
                        if (offset >= pending.size) {
                            val chunk = when {
                                index == -1 -> {
                                    index = 0
                                    """{"todos":["""
                                }
                                index < TARGET_COUNT -> {
                                    val i = index++
                                    val sep = if (i == 0) "" else ","
                                    """$sep{"id":"todo-$i","title":"任务 $i","notes":"详细说明与验收要点 $i","created_at":"2026-11-26T00:00:00Z","updated_at":"2026-11-26T01:00:00Z","origin":"main","plan_id":"plan-$i","stage":"review","stage_kind":"code","priority":"high","manager":"assistant","agents":[{"machine_id":"m1","session_id":"s-$i","title":"Worker $i","cwd":"/work/repo","agent":"codex"},{"machine_id":"m1","session_id":"s-$i-old","released_at":"2026-11-26T00:30:00Z"}],"spaces":[{"machine_id":"m1","space":"repo"}],"supervision":{"supervisor":"main","done_when":["tests green","privacy clean"],"expect_minutes":30,"state":"pending_review","round":2,"reviews":[{"at":"2026-11-26T00:50:00Z","verdict":"accepted","round":2,"checks":[{"criterion":"tests green","met":true,"evidence":"all pass"}]}]},"delivery":{"state":"pr","gate":"review","unblock":"user","at":"2026-11-26T00:55:00Z"},"check":{"verdict":"done","reason":"verified","at":"2026-11-26T00:56:00Z"},"ask":{"verdict":"needs_user","asked_at":"2026-11-26T00:57:00Z","question":"Merge now?","options":[{"label":"Yes","leads_to":"merge"},{"label":"Wait","leads_to":"hold"}]},"decision_review":{"review_at":"2026-11-26T00:50:00Z"},"pr_status":{"url":"https://example.com/pr/$i","state":"open","checks":"pass","checked_at":"2026-11-26T00:58:00Z"},"lineage":[{"todo_id":"prev-$i","title":"Prev $i","current":false},{"todo_id":"todo-$i","title":"任务 $i","current":true}],"brief":{"log":[$briefLog]},"view":$viewBlock}"""
                                }
                                index == TARGET_COUNT -> {
                                    index++
                                    """],"has_more":false}"""
                                }
                                else -> return -1L
                            }
                            pending = chunk.toByteArray()
                            offset = 0
                        }
                        val n = minOf(byteCount, (pending.size - offset).toLong()).toInt()
                        sink.write(pending, offset, n)
                        offset += n
                        wireBytes += n
                        return n.toLong()
                    }
                }.buffer()
            }
        }

        val api = HttpTasksApi({ path, method, _, options ->
            check(!options.buffered) { "Expected buffered=false for streaming todos read" }
            Response.Builder()
                .request(Request.Builder().url("https://example.com$path").method(method, null).build())
                .protocol(okhttp3.Protocol.HTTP_1_1)
                .code(200)
                .message("OK")
                .body(richBody)
                .build()
        })

        val todos = runBlocking { api.todos() }
        check(todos.size == TARGET_COUNT) { "Expected $TARGET_COUNT todos, got ${todos.size}" }
        val sample = todos.last()
        check(todos.first().id == "todo-0" && sample.id == "todo-${TARGET_COUNT - 1}")
        check(sample.agents.size == 2 && sample.spaces?.size == 1) { "Nested agents/spaces missing" }
        check(sample.supervision?.reviews?.singleOrNull()?.checks?.singleOrNull()?.met == true) { "Nested supervision missing" }
        check(sample.delivery?.state == "pr" && sample.check?.verdict == "done") { "Nested delivery/check missing" }
        check(sample.ask?.options?.size == 2 && sample.prStatus?.checks == "pass") { "Nested ask/pr_status missing" }
        check(sample.lineage?.size == 2) { "Nested lineage missing" }
        check(wireBytes >= MIN_WIRE_BYTES) { "Wire bytes $wireBytes below $MIN_WIRE_BYTES" }

        // Phase 2: One single Todo carrying a 25+ MiB unknown `brief.log` (~190,000 nested objects).
        // Proves WireSerializer.deserialize skips unknown fields in the lexer rather than building a HashMap DOM.
        var singleWireBytes = 0L
        val singleEntries = 210_000
        val singleBody = object : ResponseBody() {
            override fun contentType() = "application/json".toMediaType()
            override fun contentLength() = -1L
            override fun source(): BufferedSource {
                var emitted = -1
                var pending = ByteArray(0)
                var offset = 0
                return object : Source {
                    override fun timeout() = Timeout.NONE
                    override fun close() = Unit
                    override fun read(sink: Buffer, byteCount: Long): Long {
                        if (offset >= pending.size) {
                            val chunk = when {
                                emitted == -1 -> {
                                    emitted = 0
                                    """{"todos":[{"id":"giant-unknown","title":"Single oversized brief","brief":{"log":["""
                                }
                                emitted < singleEntries -> {
                                    val batchEnd = minOf(singleEntries, emitted + 64)
                                    val sb = StringBuilder(9_000)
                                    for (j in emitted until batchEnd) {
                                        if (j > 0) sb.append(',')
                                        sb.append(logEntry)
                                    }
                                    emitted = batchEnd
                                    sb.toString()
                                }
                                emitted == singleEntries -> {
                                    emitted++
                                    """]},"notes":"preserved after giant brief"}],"has_more":false}"""
                                }
                                else -> return -1L
                            }
                            pending = chunk.toByteArray()
                            offset = 0
                        }
                        val n = minOf(byteCount, (pending.size - offset).toLong()).toInt()
                        sink.write(pending, offset, n)
                        offset += n
                        singleWireBytes += n
                        return n.toLong()
                    }
                }.buffer()
            }
        }
        val singleApi = HttpTasksApi({ path, method, _, options ->
            check(!options.buffered) { "Expected buffered=false" }
            Response.Builder()
                .request(Request.Builder().url("https://example.com$path").method(method, null).build())
                .protocol(okhttp3.Protocol.HTTP_1_1)
                .code(200)
                .message("OK")
                .body(singleBody)
                .build()
        })
        val singleList = runBlocking { singleApi.todos() }
        check(singleList.size == 1 && singleList.single().id == "giant-unknown" && singleList.single().notes == "preserved after giant brief")
        check(singleWireBytes >= MIN_WIRE_BYTES) { "Single oversized wire bytes $singleWireBytes below $MIN_WIRE_BYTES" }

        val rt = Runtime.getRuntime()
        val usedMiB = (rt.totalMemory() - rt.freeMemory()) / (1024 * 1024)
        val maxMiB = rt.maxMemory() / (1024 * 1024)
        println(
            "COUNT=${todos.size} WIRE_BYTES=$wireBytes WIRE_OK=${wireBytes >= MIN_WIRE_BYTES} " +
                "SINGLE_WIRE_BYTES=$singleWireBytes SINGLE_OVERSIZED_OK=${singleWireBytes >= MIN_WIRE_BYTES} " +
                "USED_MIB=$usedMiB MAX_MIB=$maxMiB",
        )
    }
}
