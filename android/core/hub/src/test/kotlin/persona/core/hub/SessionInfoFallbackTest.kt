package persona.core.hub

import java.io.File
import java.io.IOException
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.domain.sort.*

class SessionInfoFallbackTest {
    private val fixtures by lazy {
        val file = File(System.getProperty("persona.repo.root"), "spec/fixtures/session-info/cases.json")
        JsonCodec.parseToJsonElement(file.readText()).jsonObject.also {
            assertEquals(1, it.getValue("version").jsonPrimitive.int)
        }
    }

    private fun cases(group: String) = fixtures.getValue(group).jsonArray.map { it.jsonObject }.also { assertTrue(it.isNotEmpty()) }
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content
    private fun response(status: Int, body: String) = Response.Builder()
        .request(Request.Builder().url("https://hub.example.com/api/v1/sessions").build())
        .protocol(Protocol.HTTP_1_1).code(status).message("response").body(body.toResponseBody()).build()
    private fun InfoOutcome.wire() = name.replace(Regex("([a-z])([A-Z])"), "$1_$2").lowercase()

    @Test fun sharedDetailsCheckIdentityBeforeTombstonesAndRejectConflictingCapabilities() {
        for (case in cases("detail")) {
            val key = SessionKey(case.text("machine_id"), case.text("session_id"))
            val detail = decodeSessionDetail(case.getValue("body").toString(), key, case.getValue("lookup").jsonPrimitive.boolean)
            val name = case.text("name")
            assertEquals(name, case.text("expected"), detail.outcome.wire())
            val row = detail.row
            if (row == null) {
                assertFalse(name, case.text("expected").startsWith("found"))
                continue
            }
            assertEquals(name, key, row.key)
            assertEquals(name, detail.outcome == InfoOutcome.FoundArchived, row.isArchivedAgent)
            assertEquals(name, detail.outcome == InfoOutcome.FoundUnlisted, row.unlisted)
            if (!row.unlisted) continue
            assertTrue(name, row.canRead)
            assertFalse(name, row.canSend || row.canTerminal || row.canDelete || row.canClose || row.canRename ||
                row.canInterrupt || row.canApprove || row.canFork || row.stoppedClaudeModes || row.canEditQueue)
            assertEquals(name, false, row.capabilities?.model)
            assertEquals(name, false, row.capabilities?.modes)
            assertEquals(name, TerminalResume.Hidden, terminalResume(row, Machine("box-1", "Desk", engineHosts = emptyList())))
        }
    }

    @Test fun sharedErrorsDriveActualLookupAndPreserveOriginalFailure() = runBlocking {
        val session = Session("box-1", "abcd1234")
        for (case in cases("errors")) {
            val name = case.text("name")
            val status = case.getValue("status").jsonPrimitive.int
            val failure = response(status, case.text("body")).use { HubFailure.from(it) }
            val outcome = failure.infoOutcome(session.key)
            assertEquals(name, case.text("expected"), outcome.wire())
            if ("expected_code" in case) assertEquals(name, case.text("expected_code"), failure.code)
            val api = HttpChatActions(
                request = { path, _, _ ->
                    if (path.endsWith("/info")) throw failure
                    response(200, """{"sessions":[]}""")
                },
                sessionsLookup = { false },
            )
            val result = runCatching { api.lookupLink(session) }
            if (outcome == InfoOutcome.Error || outcome == InfoOutcome.Deleted) {
                assertSame(name, failure, result.exceptionOrNull())
            } else {
                assertNull(name, result.getOrThrow().row)
                assertEquals(name, outcome == InfoOutcome.NotFound, result.getOrThrow().confirmedMissing)
            }
        }
    }

    @Test fun listFailuresWithNoDisplayTextCannotReachPrefixMatching() = runBlocking {
        val target = Session("box-1", "abcd1234")
        for (body in listOf("""{"code":"conversation_deleted"}""", """{"code":""}""", """{"code":null}""", """{"code":"unsupported"}""",
            "", "{", """{"reason":"no_transcript"}""", """{"confirmed_missing":false}""", """{"code":"session_hidden"}""")) {
            var requests = 0
            val api = HttpChatActions(request = { _, _, _ ->
                requests++
                response(404, body)
            })
            val result = runCatching { api.lookupLink(target) }
            assertEquals(body, 1, requests)
            assertFalse(body, result.getOrNull()?.confirmedMissing == true)
            if (body.contains("conversation_deleted")) assertEquals("conversation_deleted", (result.exceptionOrNull() as HubFailure).code)
        }
    }

    @Test fun unsupportedInfoPagesOnlyByFullKey() = runBlocking {
        val session = Session("box-1", "abcd1234")
        for (status in listOf(405, 501)) {
            val paths = mutableListOf<String>()
            val api = HttpChatActions(
                request = { path, _, _ ->
                    paths += path
                    when (paths.size) {
                        1 -> response(status, "{}")
                        2 -> response(200, """{"sessions":[{"machine_id":"box-1","session_id":"abcd1234-old","archived":true},{"machine_id":"box-2","session_id":"abcd1234"}],"has_more":true,"next_cursor":"p2"}""")
                        3 -> response(200, """{"sessions":[{"machine_id":"box-1","session_id":"abcd1234"}]}""")
                        else -> error("Unexpected request")
                    }
                },
                sessionsLookup = { false },
            )
            val result = api.lookupLink(session)
            assertEquals(session.key, result.row?.key)
            assertFalse(result.confirmedMissing)
            assertTrue(paths.first().endsWith("/info"))
            assertTrue("cursor=p2" in paths.last())
        }
    }

    @Test fun unlistedHistoryNeverAuthorizesWritesOrDelivery() = runBlocking {
        val session = Session("box-1", "abcd1234")
        var probes = 0
        val api = HttpChatActions(request = { path, _, _ ->
            if (path.endsWith("/info")) {
                probes++
                response(200, cases("detail").first().getValue("body").toString())
            } else response(200, """{"sessions":[]}""")
        })
        assertNull(api.completeRow(session))
        assertEquals(0, probes)
        val history = api.lookupLink(session).row!!
        assertTrue(history.unlisted)
        assertTrue(api.execute(history, ChatAction.Delete) is ChatActionResult.Failed)
        assertTrue(api.execute(history, ChatAction.Close) is ChatActionResult.Failed)
        assertTrue(api.execute(history, ChatAction.Mute(true)) is ChatActionResult.Failed)
        assertEquals(1, probes)
    }

    @Test fun unreadableBodyOrWrongIdentityCannotAuthorizeAnotherChat() = runBlocking {
        val key = SessionKey("box-1", "abcd1234")
        for (body in listOf(null, "[]", """{"code":123}""", """{"machine_id":"other"}""")) {
            val failure = HubFailure(HubError.Server, status = 404, body = body, cause = IOException())
            assertEquals(InfoOutcome.Error, failure.infoOutcome(key))
        }
        for (case in cases("server").filter { it.text("expected_outcome") == "identity_mismatch" }) {
            val api = HttpChatActions(request = { _, _, _ -> response(200, case.getValue("raw_body").toString()) })
            val failure = runCatching { api.info(Session(key.machineId, key.sessionId)) }.exceptionOrNull()
            assertEquals(HubError.Protocol, (failure as HubFailure).kind)
            assertNull(failure.code)
        }
    }
}
