package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

class ArchivedAgentHubTest {
    private val http = OkHttpClient()

    private fun actions(
        server: MockWebServer,
        sessionsLookup: Boolean = true,
        agentSessionArchives: Boolean = true,
    ): HttpChatActions {
        val base = server.url("/")
        return HttpChatActions(
            slowRequest = null,
            request = { path, method, body ->
                http.newCall(Request.Builder().url(base.newBuilder().encodedPath(path.substringBefore('?')).encodedQuery(path.substringAfter('?', "").ifEmpty { null }).build())
                    .method(method, body).build()).execute()
            },
            sessionsLookup = { sessionsLookup },
            agentSessionArchives = { agentSessionArchives },
        )
    }

    private fun transport(
        server: MockWebServer,
        sessionsSearch: Boolean = true,
        agentSessionArchives: Boolean = true,
        hierarchy: Boolean = true,
        crossMachineHierarchy: Boolean = true,
    ): HubChatTransport {
        val base = server.url("/")
        return HubChatTransport(
            send = { path, method, body, headers ->
                val url = base.newBuilder()
                    .encodedPath(path.substringBefore('?'))
                    .encodedQuery(path.substringAfter('?', "").ifEmpty { null })
                    .build()
                val req = Request.Builder().url(url).method(method, body).apply {
                    headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute().also { response ->
                    if (!response.isSuccessful) throw response.use { HubFailure.from(it) }
                }
            },
            hierarchy = { hierarchy },
            crossMachineHierarchy = { crossMachineHierarchy },
            sessionsSearch = { sessionsSearch },
            agentSessionArchives = { agentSessionArchives },
        )
    }

    @Test fun exactLookupIncludesArchivedWhenRequestedAndDecodesArchiveSource() = runBlocking {
        MockWebServer().use { server ->
            val api = actions(server, sessionsLookup = true, agentSessionArchives = true)
            server.enqueue(
                MockResponse().setBody(
                    """{
                      "sessions":[{
                        "machine_id":"box-1",
                        "session_id":"arch-1",
                        "title":"Quarterly audit",
                        "archived":true,
                        "archive_changed_at":"2026-12-01T10:00:00Z",
                        "archive_source":{"kind":"task_retired","action":"task_retired","todo_id":"todo_9"}
                      }],
                      "total":1
                    }""".trimIndent(),
                ),
            )
            val row = api.completeRow(Session("box-1", "arch-1"), includeArchived = true)
            val request = server.takeRequest()
            assertEquals("/api/v1/sessions?summary=0&limit=1&machine_id=box-1&session_id=arch-1&include_archived=1", request.path)
            assertEquals(SessionKey("box-1", "arch-1"), row?.key)
            assertTrue(row?.isArchivedAgent == true)
            assertEquals("task_retired", row?.archiveSource?.kind)
            assertEquals("todo_9", row?.archiveSource?.todoId)
        }
    }

    @Test fun exactLookupFallsBackToSessionInfoOnOlderHubOrEmptyArchivedResponse() = runBlocking {
        MockWebServer().use { server ->
            // Case 1: Hub advertises sessions_lookup without agent_session_archives and returns empty page -> falls back to /info.
            val legacyApi = actions(server, sessionsLookup = true, agentSessionArchives = false)
            server.enqueue(MockResponse().setBody("""{"sessions":[],"total":0}"""))
            server.enqueue(
                MockResponse().setBody(
                    """{
                      "machine_id":"box-1",
                      "session_id":"arch-old",
                      "title":"Archived on older hub",
                      "archived":true,
                      "archive_source":{"kind":"user","client":"web","device":"Desk"}
                    }""".trimIndent(),
                ),
            )
            val hit = legacyApi.completeRow(Session("box-1", "arch-old"), includeArchived = true)
            val firstReq = server.takeRequest()
            assertEquals("/api/v1/sessions?summary=0&limit=1&machine_id=box-1&session_id=arch-old", firstReq.path)
            val fallbackReq = server.takeRequest()
            assertEquals("/api/v1/sessions/box-1/arch-old/info", fallbackReq.path)
            assertTrue(hit?.isArchivedAgent == true)
            assertEquals("user", hit?.archiveSource?.kind)

            // Case 2: Hub without sessions_lookup goes directly to /info and returns null on 404.
            val veryOldApi = actions(server, sessionsLookup = false, agentSessionArchives = false)
            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
            assertNull(veryOldApi.completeRow(Session("box-1", "missing-id"), includeArchived = true))
            assertEquals("/api/v1/sessions/box-1/missing-id/info", server.takeRequest().path)

            // Case 3: includeArchived = false never calls /info fallback.
            server.enqueue(MockResponse().setBody("""{"sessions":[],"total":0}"""))
            assertNull(legacyApi.completeRow(Session("box-1", "arch-old"), includeArchived = false))
            assertEquals(4, server.requestCount)
        }
    }

    @Test fun archivedInfoFallbackDegradesSafelyWhenSessionIdIsMissingOrPayloadIsLegacy() = runBlocking<Unit> {
        MockWebServer().use { server ->
            val api = actions(server, sessionsLookup = false, agentSessionArchives = false)

            // Non-archived legacy /info response omitting session_id must return null instead of throwing SerializationException.
            server.enqueue(MockResponse().setBody("""{"cwd":"/tmp/work","model":"claude-sonnet"}"""))
            assertNull(api.completeRow(Session("box-1", "live-legacy"), includeArchived = true))
            assertEquals("/api/v1/sessions/box-1/live-legacy/info", server.takeRequest().path)

            // An archive without a session id cannot prove it belongs to the requested conversation.
            server.enqueue(
                MockResponse().setBody(
                    """{
                      "archived":true,
                      "title":"Archived without session_id",
                      "archive_source":{"kind":"user","client":"web"}
                    }""".trimIndent(),
                ),
            )
            val recovered = api.completeRow(Session("box-1", "arch-no-id"), includeArchived = true)
            assertEquals("/api/v1/sessions/box-1/arch-no-id/info", server.takeRequest().path)
            assertNull(recovered)

            // Malformed or unexpected field types in /info degrade cleanly to null.
            server.enqueue(MockResponse().setBody("""{"archived":"not-a-boolean"}"""))
            assertNull(api.completeRow(Session("box-1", "bad-bool"), includeArchived = true))
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""not-json"""))
            assertNull(api.completeRow(Session("box-1", "bad-json"), includeArchived = true))
            server.takeRequest()
        }
    }

    @Test fun archivedListPassesMachineFilterAndDecodesArchiveSource() = runBlocking {
        MockWebServer().use { server ->
            val archives = HttpAgentArchives(
                baseUrl = server.url("/").toString(),
                token = "tok",
                client = http,
                available = { true },
            )
            server.enqueue(
                MockResponse().setBody(
                    """{
                      "sessions":[{
                        "machine_id":"box-1",
                        "session_id":"arch1234-full-uuid",
                        "title":"Release script",
                        "archived":true,
                        "archive_source":{"kind":"auto_closed"}
                      }]
                    }""".trimIndent(),
                ),
            )
            val rows = archives.list(machineId = "box-1")
            assertEquals("/api/v1/sessions/archived?machine_id=box-1", server.takeRequest().path)
            assertEquals(1, rows.size)
            assertEquals("arch1234-full-uuid", rows.single().sessionId)
            assertEquals("auto_closed", rows.single().archiveSource?.kind)
        }
    }

    @Test fun rankedAgentSearchSendsIncludeArchivedAndRejectsLegacyListEnvelope() = runBlocking {
        MockWebServer().use { server ->
            val api = transport(server, sessionsSearch = true, agentSessionArchives = true)
            server.enqueue(
                MockResponse().setBody(
                    """{
                      "sessions":[
                        {"machine_id":"box-1","session_id":"live-1","title":"Quarterly rollout","archived":false},
                        {"machine_id":"box-1","session_id":"arch-2","title":"Quarterly retro","archived":true,"archive_source":{"kind":"space_close","client":"android-app"}},
                        {"machine_id":"box-1","session_id":"conv-1","title":"Quarterly assistant","assistant":true}
                      ],
                      "search_hits":{
                        "box-1/live-1":{"score":120},
                        "box-1/arch-2":{"score":95}
                      },
                      "has_more":false,
                      "revision":"r1",
                      "total":2
                    }""".trimIndent(),
                ),
            )
            val hits = api.searchAgentSessions("quarterly", limit = 40, includeArchived = true)
            val req = server.takeRequest()
            assertEquals(
                "/api/v1/sessions?search=quarterly&summary=1&limit=40&roots=1&cross_machine_hierarchy=1&include_archived=1",
                req.path,
            )
            assertEquals(listOf("live-1", "arch-2"), hits?.map { it.sessionId })
            assertTrue(hits!![1].isArchivedAgent)
            assertEquals("space_close", hits[1].archiveSource?.kind)

            // Legacy envelope without search_hits must return null instead of treating list rows as search hits.
            server.enqueue(MockResponse().setBody("""{"sessions":[{"machine_id":"box-1","session_id":"live-1"}]}"""))
            assertNull(api.searchAgentSessions("quarterly", limit = 40, includeArchived = true))
            server.takeRequest()

            // includeArchived = false omits include_archived query parameter.
            server.enqueue(MockResponse().setBody("""{"sessions":[],"search_hits":{},"has_more":false,"revision":"r2","total":0}"""))
            val activeOnly = api.searchAgentSessions("quarterly", limit = 20, includeArchived = false)
            assertEquals(emptyList<Session>(), activeOnly)
            assertFalse(server.takeRequest().path.orEmpty().contains("include_archived"))
        }
    }
}
