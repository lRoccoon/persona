package persona.core.hub

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.Call
import okhttp3.EventListener
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.InboxFolded
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer
import org.junit.Assert.*
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class InboxAssistantTransportTest {
    @Test fun inboxOmitsFoldedByDefaultAndKeepsCursorsWithTheirProjection() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            fun answer(body: String) = server.enqueue(MockResponse().setChunkedBody(body, 32))
            fun checkRequest(since: String?, folded: String?) {
                val request = server.takeRequest()
                assertEquals("GET", request.method)
                assertEquals("/api/v1/inbox", request.requestUrl?.encodedPath)
                assertEquals("all", request.requestUrl?.queryParameter("sources"))
                assertEquals(folded, request.requestUrl?.queryParameter("folded"))
                assertEquals(since, request.requestUrl?.queryParameter("since"))
            }

            answer("""{"items":[]}""")
            transport.inbox()
            checkRequest(since = null, folded = "omit")

            answer("""{"items":[{"id":"visible"}],"triage":{"waiting":7},"cursor":"omit+/="}""")
            val initial = transport.inbox("0")
            checkRequest(since = "0", folded = "omit")
            assertEquals("7", initial["triage"]?.jsonObject?.get("waiting")?.jsonPrimitive?.content)
            val omitCursor = initial.getValue("cursor").jsonPrimitive.content
            answer("""{"items":[],"removed":[{"id":"visible","manager":"work"}],"delta":true,"cursor":"omit-next"}""")
            val delta = transport.inbox(omitCursor)
            checkRequest(since = omitCursor, folded = "omit")
            assertEquals("visible", delta.getValue("removed").jsonArray.single().jsonObject.getValue("id").jsonPrimitive.content)

            answer("""{"items":[{"id":"folded","tier":"noise"}],"cursor":"include"}""")
            val expanded = transport.inbox("0", InboxFolded.Include)
            checkRequest(since = "0", folded = null)
            assertEquals("noise", expanded.getValue("items").jsonArray.single().jsonObject.getValue("tier").jsonPrimitive.content)

            answer("""{"items":[],"removed":[],"delta":true,"cursor":"include-next"}""")
            val includeCursor = expanded.getValue("cursor").jsonPrimitive.content
            transport.inbox(includeCursor, InboxFolded.Include)
            checkRequest(since = includeCursor, folded = null)
        }
    }

    @Test fun largeChunkedListYieldsACursorForTheNextIncrementalRead() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val count = 2_100
            val body = """{"items":[${rows(count, summarySize = 1_900)}],"cursor":"large-cursor"}"""
            assertTrue(body.length > 4 * 1024 * 1024) // The fixture is ASCII.
            assertTrue(body.count { it == '{' || it == '[' || it == ',' } > 100_000)
            server.enqueue(MockResponse().setChunkedBody(body, 8_192))
            val initial = transport.inbox("0")
            val items = initial.getValue("items").jsonArray
            assertEquals(count, items.size)
            assertEquals("item-${count - 1}", items.last().jsonObject.getValue("id").jsonPrimitive.content)
            assertEquals("omit", server.takeRequest().requestUrl?.queryParameter("folded"))

            server.enqueue(MockResponse().setBody("""{"items":[],"delta":true,"cursor":"next"}"""))
            val delta = transport.inbox(initial.getValue("cursor").jsonPrimitive.content)
            assertEquals("large-cursor", server.takeRequest().requestUrl?.queryParameter("since"))
            assertEquals("next", delta.getValue("cursor").jsonPrimitive.content)
        }
    }

    @Test fun bulkReadsLargeAcknowledgementsForBothCurrentAndLegacyRoutes() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val count = 1_000
            val body = """{"changed":[${rows(count, summarySize = 3_500)}],"unchanged":[],"skipped":[]}"""
            assertTrue(body.length > 4 * 1024 * 1024)
            assertTrue(body.count { it == '{' || it == '[' || it == ',' } > 100_000)
            val targets = List(count) { persona.core.contracts.api.InboxDoneTarget("item-$it", "version-$it") }

            server.enqueue(MockResponse().setBody(body))
            assertEquals(count, transport.bulk(targets, persona.core.contracts.api.InboxBulkAction.Dismiss)
                .getValue("changed").jsonArray.size)
            assertEquals("/api/v1/inbox/bulk", server.takeRequest().path)

            server.enqueue(MockResponse().setResponseCode(404))
            server.enqueue(MockResponse().setBody(body))
            assertEquals(count, transport.bulk(targets, persona.core.contracts.api.InboxBulkAction.Dismiss)
                .getValue("changed").jsonArray.size)
            assertEquals("/api/v1/inbox/bulk", server.takeRequest().path)
            assertEquals("/api/v1/inbox/done", server.takeRequest().path)

            server.enqueue(MockResponse().setBody("""{"changed":["item-0"]}"""))
            assertEquals("item-0", transport.setDone(targets.take(1), true)
                .getValue("changed").jsonArray.single().jsonPrimitive.content)
        }
    }

    @Test fun cancellingAfterHeadersCancelsTheActiveListCall() = runBlocking {
        MockWebServer().use { server ->
            val bodyStarted = CountDownLatch(1)
            val cancelled = CountDownLatch(1)
            val client = OkHttpClient.Builder().eventListener(object : EventListener() {
                override fun canceled(call: Call) { cancelled.countDown() }
            }).build()
            var checks = 0
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", client) {
                // Once before requesting and again in the decoder, after headers.
                if (++checks == 2) bodyStarted.countDown()
                true
            }
            server.enqueue(MockResponse().setBody("""{"items":[]}""").setBodyDelay(2, TimeUnit.SECONDS))
            val reading = async { transport.inbox("0") }
            withContext(Dispatchers.IO) { assertTrue(bodyStarted.await(5, TimeUnit.SECONDS)) }
            reading.cancelAndJoin()
            assertTrue(cancelled.await(1, TimeUnit.SECONDS))
        }
    }

    private fun rows(count: Int, summarySize: Int): String {
        val summary = "a".repeat(summarySize)
        val chain = List(27) { """{"text":"message","source":"mail","type":"received"}""" }.joinToString(",")
        return (0 until count).joinToString(",") {
            """{"id":"item-$it","source":"mail","summary":"$summary","chain":[$chain]}"""
        }
    }

    @Test fun itemReadsAnySourceByIdWithoutAListFilter() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val response = """{"id":"item/with#separator","source":"github","kind":"issue","title":"A connector item","connector":{"thread":"example/repo#1"}}"""
            server.enqueue(MockResponse().setBody(response))
            assertEquals(JsonCodec.parseToJsonElement(response).jsonObject, transport.item("item/with#separator"))
            val request = server.takeRequest()
            assertEquals("GET", request.method)
            assertEquals("/api/v1/inbox/item%2Fwith%23separator", request.path)
            assertNull(request.requestUrl?.queryParameter("sources"))

            server.enqueue(MockResponse().setBody("""{"id":"item"}"""))
            withContext(RequestManager("m-2")) { transport.item("item") }
            assertEquals("m-2", server.takeRequest().requestUrl?.queryParameter(ManagerQuery))
        }
    }

    /** #21189: whom the merged list asks, as the hub picks them: the default (online or not), then those online by id. */
    @Test fun inboxManagersAreTheDefaultThenTheOnlineOnesById() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"default":"work","managers":[
                {"id":"zeta","online":true},{"id":"work","online":false,"default":true},
                {"id":"assistant","online":true,"builtin":true},{"id":"gone","online":false}]}"""))
            assertEquals(listOf("work", "assistant", "zeta"), transport.inboxManagers())
            val request = server.takeRequest()
            assertEquals("GET", request.method)
            assertEquals("/api/v1/managers", request.path)
        }
    }

    @Test fun itemFailuresKeepTheirHttpStatus() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            for (status in listOf(404, 502)) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"unavailable"}"""))
                try { transport.item("item"); fail("The caller must handle HTTP $status") }
                catch (e: HubFailure) { assertEquals(status, e.status) }
                assertEquals("/api/v1/inbox/item", server.takeRequest().path)
            }
        }
    }

    @Test fun handOffPostsTheItemAndStableAttemptIdAndReturnsItsSession() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val response = """{"item":{"id":"item/with#separator"},"session":{"machine_id":"hub","session_id":"main"}}"""
            server.enqueue(MockResponse().setBody(response))
            assertEquals(JsonCodec.parseToJsonElement(response).jsonObject, transport.handOff("item/with#separator", "Please handle this", "attempt-id"))
            val request = server.takeRequest()
            assertEquals("POST", request.method)
            assertEquals("/api/v1/inbox/item%2Fwith%23separator/handoff", request.path)
            assertEquals("Bearer test-token", request.getHeader("Authorization"))
            assertEquals("""{"text":"Please handle this","client_id":"attempt-id"}""", request.body.readUtf8())
        }
    }

    @Test fun recordAgentHandOffPostsTheAcceptedSessionAndReturnsTheHubObject() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val response = """{"item":{"id":"item/with#separator","done":true},"session":{"machine_id":"machine-1","session_id":"session-1"}}"""
            server.enqueue(MockResponse().setBody(response))
            assertEquals(JsonCodec.parseToJsonElement(response).jsonObject,
                transport.recordAgentHandOff("item/with#separator", SessionKey("machine-1", "session-1"), "Fix the report", "operation-1"))
            val request = server.takeRequest()
            assertEquals("POST", request.method)
            assertEquals("/api/v1/inbox/item%2Fwith%23separator/handoff", request.path)
            assertEquals("""{"session":{"machine_id":"machine-1","session_id":"session-1"},"kind":"agent","title":"Fix the report","client_id":"operation-1"}""",
                request.body.readUtf8())
        }
    }

    @Test fun recordAgentHandOffOmitsABlankTitle() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("{}"))
            transport.recordAgentHandOff("item", SessionKey("machine-1", "session-1"), "", "operation-1")
            val request = server.takeRequest()
            assertEquals("POST", request.method)
            assertEquals("/api/v1/inbox/item/handoff", request.path)
            assertEquals("""{"session":{"machine_id":"machine-1","session_id":"session-1"},"kind":"agent","client_id":"operation-1"}""",
                request.body.readUtf8())
        }
    }

    @Test fun handOffPreservesUnsupportedAndUncertainFailuresForTheCaller() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            for (status in listOf(404, 405, 502)) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"unavailable"}"""))
                try { transport.handOff("item", "Please handle this", "attempt-id"); fail("The caller must handle HTTP $status") }
                catch (e: HubFailure) { assertEquals(status, e.status) }
                assertEquals("/api/v1/inbox/item/handoff", server.takeRequest().path)
            }
            assertEquals(3, server.requestCount)
        }
    }

    @Test fun conversationNamesUseTheCorrectAccountAndCursor() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("{}"))
            transport.larkConversationsForAccount(2, "next page")
            val request = server.takeRequest()
            assertEquals("GET", request.method)
            assertEquals("/api/v1/lark/conversations", request.requestUrl?.encodedPath)
            assertEquals("chats", request.requestUrl?.queryParameter("scope"))
            assertEquals("2", request.requestUrl?.queryParameter("ol_account"))
            assertEquals("next page", request.requestUrl?.queryParameter("cursor"))
            server.enqueue(MockResponse().setBody("{}"))
            transport.larkConversations()
            assertNull(server.takeRequest().requestUrl?.queryParameter("ol_account"))
        }
    }

    /** Done's counts per day (#3016) in the phone's zone with every source, per manager; a group's first page is the one before its end, no id. */
    @Test fun doneDaysAndAGroupsFirstPage() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"tz":"Asia/Shanghai","days":[{"day":"2026-11-10","count":120}]}"""))
            transport.doneDays("m-3fa21c", "Asia/Shanghai")
            val days = server.takeRequest().requestUrl!!
            assertEquals("/api/v1/inbox/done/days", days.encodedPath)
            assertEquals("Asia/Shanghai", days.queryParameter("tz"))
            assertEquals("all", days.queryParameter("sources"))
            assertEquals("m-3fa21c", days.queryParameter(ManagerQuery))
            server.enqueue(MockResponse().setBody("""{"items":[]}"""))
            transport.doneHistory(null, "2026-10-11T16:00:00Z", null)
            val page = server.takeRequest().requestUrl!!
            assertEquals("/api/v1/inbox/done", page.encodedPath)
            assertEquals("2026-10-11T16:00:00Z", page.queryParameter("before"))
            assertNull(page.queryParameter("before_id"))
        }
    }

    @Test fun bulkPostsTheActionAndAnOldHubGetsDoneTheOldWay() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val targets = listOf(persona.core.contracts.api.InboxDoneTarget("a", "va"), persona.core.contracts.api.InboxDoneTarget("b"))
            server.enqueue(MockResponse().setBody("{\"action\":\"dismiss\",\"changed\":[],\"ids\":[]}"))
            transport.bulk(targets, persona.core.contracts.api.InboxBulkAction.Dismiss)
            val bulk = server.takeRequest()
            assertEquals("/api/v1/inbox/bulk", bulk.path)
            assertEquals("""{"action":"dismiss","items":[{"id":"a","version":"va"},{"id":"b"}]}""", bulk.body.readUtf8())

            // A hub from before /inbox/bulk: "Done" and "Dismiss" go to /inbox/done, like the web and Apple.
            server.enqueue(MockResponse().setResponseCode(405).setBody("{\"error\":\"method not allowed\"}"))
            server.enqueue(MockResponse().setBody("{\"changed\":[]}"))
            transport.bulk(targets, persona.core.contracts.api.InboxBulkAction.Done)
            server.takeRequest()
            val old = server.takeRequest()
            assertEquals("/api/v1/inbox/done", old.path)
            assertEquals("""{"done":true,"items":[{"id":"a","version":"va"},{"id":"b"}]}""", old.body.readUtf8())
            server.enqueue(MockResponse().setResponseCode(405).setBody("{\"error\":\"method not allowed\"}"))
            server.enqueue(MockResponse().setBody("{\"changed\":[]}"))
            transport.bulk(targets, persona.core.contracts.api.InboxBulkAction.Dismiss)
            server.takeRequest()
            val dismissed = server.takeRequest()
            assertEquals("/api/v1/inbox/done", dismissed.path)
            assertEquals("""{"done":true,"items":[{"id":"a","version":"va"},{"id":"b"}]}""", dismissed.body.readUtf8())
            assertEquals(5, server.requestCount)
        }
    }

    @Test fun documentReadsUseTheReadonlyProxyAndMediaRemainsPairingBound() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient()) { current }
            server.enqueue(MockResponse().setBody("{\"title\":\"文档\"}"))
            transport.readDocument("https://example.com/docx/token?from=message")
            val read = server.takeRequest()
            assertEquals("GET", (read.method).zhAny())
            assertEquals("/api/v1/lark/raw/documents/read", (read.requestUrl?.encodedPath).zhAny())
            assertEquals("https://example.com/docx/token?from=message", (read.requestUrl?.queryParameter("url")).zhAny())
            assertEquals("json", (read.requestUrl?.queryParameter("format")).zhAny())
            assertEquals("Bearer test-token", (read.getHeader("Authorization")).zhAny())
            server.enqueue(MockResponse().setBody("image"))
            assertArrayEquals("image".toByteArray(), transport.documentMedia("/api/v1/lark/raw/documents/images/cover"))
            server.takeRequest()
            for (ref in listOf("https://example.com/api/v1/lark/raw/documents/images/cover", "/api/v1/lark/raw/contacts")) {
                try { transport.documentMedia(ref); fail("Invalid document media must be rejected") }
                catch (_: IllegalArgumentException) { }
            }
            current = false
            try { transport.readDocument("https://example.com/docx/token"); fail("Stale pairing must be rejected") }
            catch (_: kotlinx.coroutines.CancellationException) { }
            assertEquals(2, server.requestCount)
        }
    }

    @Test fun documentDetailsReadOnlyTheReadersThreeExtras() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            for ((path, wire) in listOf("reader/info" to "/api/v1/lark/raw/documents/reader/info", "header" to "/api/v1/lark/raw/documents/header",
                "ai-summary" to "/api/v1/lark/raw/documents/ai-summary")) {
                server.enqueue(MockResponse().setBody("{\"views\":3}"))
                assertEquals(3, transport.documentExtra(path, "https://example.com/docx/token")["views"]?.jsonPrimitive?.content?.toInt())
                val read = server.takeRequest()
                assertEquals(wire, read.requestUrl?.encodedPath)
                assertEquals("https://example.com/docx/token", read.requestUrl?.queryParameter("url"))
                assertEquals("Bearer test-token", read.getHeader("Authorization"))
            }
            for ((path, link) in listOf("comments" to "https://example.com/docx/token", "../contacts" to "https://example.com/docx/token",
                "header" to "https://user:pass@example.com/docx/token")) {
                try { transport.documentExtra(path, link); fail("$path for $link must be rejected") }
                catch (_: IllegalArgumentException) { }
            }
            assertEquals(3, server.requestCount)
        }
    }

    @Test fun documentCommentsReadAndWriteThePluginsRoutes() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val doc = "https://example.com/docx/token"
            server.enqueue(MockResponse().setBody("{\"threads\":[]}"))
            transport.documentComments(doc)
            server.takeRequest().let {
                assertEquals("GET", it.method)
                assertEquals("/api/v1/lark/raw/documents/comments", it.requestUrl?.encodedPath)
                assertEquals(doc, it.requestUrl?.queryParameter("url"))
            }
            val body = kotlinx.serialization.json.buildJsonObject { put("url", kotlinx.serialization.json.JsonPrimitive(doc)); put("content", kotlinx.serialization.json.JsonPrimitive("好")) }
            server.enqueue(MockResponse().setBody("{\"ok\":true}"))
            transport.writeDocumentComment(null, body)
            server.takeRequest().let {
                assertEquals("POST", it.method)
                assertEquals("/api/v1/lark/documents/comments", it.path)
                assertEquals(body.toString(), it.body.readUtf8())
            }
            server.enqueue(MockResponse().setBody("{\"ok\":true}"))
            transport.writeDocumentComment("th/1", body)
            assertEquals("/api/v1/lark/documents/comments/th%2F1/replies", server.takeRequest().path)
            server.enqueue(MockResponse().setBody("{\"ok\":true}"))
            transport.resolveDocumentComment("th1", doc, resolved = false)
            server.takeRequest().let {
                assertEquals("/api/v1/lark/documents/comments/th1/resolve", it.path)
                assertEquals("""{"url":"$doc","resolved":false}""", it.body.readUtf8())
            }
            server.enqueue(MockResponse().setBody("{\"members\":[]}"))
            transport.documentPeople(doc, "李")
            server.takeRequest().let {
                assertEquals("/api/v1/lark/documents/people", it.requestUrl?.encodedPath)
                assertEquals("李", it.requestUrl?.queryParameter("q"))
            }
            try { transport.documentComments("https://user:pass@example.com/docx/token"); fail("credentials in the link must be rejected") }
            catch (_: IllegalArgumentException) { }
            assertEquals(5, server.requestCount)
        }
    }

    @Test fun repliesPreserveClientIdAndMediaNeverForwardsCredentialsOffOrigin() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("{}"))
            transport.reply("item/with#separator", null, "回复", "reply-id")
            val reply = server.takeRequest()
            assertEquals("/api/v1/inbox/item%2Fwith%23separator/reply", (reply.path).zhAny())
            assertEquals("reply-id", (JsonCodec.parseToJsonElement(reply.body.readUtf8()).jsonObject["client_id"]?.jsonPrimitive?.content).zhAny())
            assertEquals("Bearer test-token", (reply.getHeader("Authorization")).zhAny())

            server.enqueue(MockResponse().setBody("image"))
            assertArrayEquals("image".toByteArray(), transport.media("/api/v1/lark/media/image?size=120"))
            val media = server.takeRequest()
            assertEquals("/api/v1/lark/media/image?size=120", (media.path).zhAny())
            assertEquals("Bearer test-token", (media.getHeader("Authorization")).zhAny())
            try {
                transport.media("https://example.com/api/v1/lark/media/image")
                fail("Foreign media origin must be rejected")
            } catch (_: IllegalArgumentException) { }
            server.enqueue(MockResponse().setResponseCode(302).setHeader("Location", "https://example.com/image"))
            try {
                transport.media("/api/v1/lark/media/redirect")
                fail("Media redirects must be rejected")
            } catch (_: HubFailure) { }
            server.takeRequest()
            assertEquals(3, server.requestCount)
        }
    }

    /** The health space (#4329): its chats are listed with `?space=health` and a new one is started in it, never as the main one. */
    @Test fun theHealthSpaceListsAndStartsItsChatsByName() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"machine_id":"mac","conversations":[]}"""))
            transport.assistantIn("health")
            val listed = server.takeRequest()
            assertEquals("GET", listed.method)
            assertEquals("/api/v1/assistant", listed.requestUrl?.encodedPath)
            assertEquals("health", listed.requestUrl?.queryParameter("space"))
            server.enqueue(MockResponse().setBody("""{"session":{"machine_id":"mac","session_id":"h","space":"health"}}"""))
            transport.createConversationIn("health")
            val started = server.takeRequest()
            assertEquals("POST", started.method)
            assertEquals("/api/v1/assistant/conversations", started.requestUrl?.encodedPath)
            assertEquals("health", started.requestUrl?.queryParameter("space"))
            val body = JsonCodec.parseToJsonElement(started.body.readUtf8()).jsonObject
            assertEquals("health", body["space"]?.jsonPrimitive?.content)
            assertNull("a space has no main chat", body["main"])
        }
    }

    @Test fun conversationProvenanceIsExplicitAndTypedCreationOmitsIt() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            for (via in listOf("share", "intent", "card")) {
                server.enqueue(MockResponse().setBody("""{"session":{"machine_id":"mac","session_id":"c"}}"""))
                transport.createConversationOf(null, true, null, via)
                val request = server.takeRequest()
                assertEquals("/api/v1/assistant/conversations", request.requestUrl?.encodedPath)
                assertEquals("""{"prompt":"","main":true,"via":"$via"}""", request.body.readUtf8())
            }
            server.enqueue(MockResponse().setBody("""{"session":{"machine_id":"mac","session_id":"c"}}"""))
            transport.createConversationOf(null, true, null, null)
            assertEquals("""{"prompt":"","main":true}""", server.takeRequest().body.readUtf8())
        }
    }

    @Test fun aConversationOnALauncherNamesItInThePost() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("{\"session\":{\"machine_id\":\"mac\",\"session_id\":\"c\"}}"))
            transport.createConversation(false, "cc_x")
            val launched = server.takeRequest()
            assertEquals("POST", launched.method)
            assertEquals("/api/v1/assistant/conversations", launched.path)
            assertEquals("""{"prompt":"","main":false,"launcher":"cc_x"}""", launched.body.readUtf8())
            server.enqueue(MockResponse().setBody("{\"session\":{\"machine_id\":\"mac\",\"session_id\":\"d\"}}"))
            val createdMain = transport.createConversation(true)
            assertEquals("d", createdMain["session"]?.jsonObject?.get("session_id")?.jsonPrimitive?.content)
            assertEquals("""{"prompt":"","main":true}""", server.takeRequest().body.readUtf8())
        }
    }

    @Test fun createConversationExtendsReadTimeoutBeyondBaseClient() = runBlocking {
        assertTrue(HttpInboxAssistantTransport.CREATE_CONVERSATION_TIMEOUT_SECONDS >= 45L)
        MockWebServer().use { server ->
            val shortClient = OkHttpClient.Builder().readTimeout(150, java.util.concurrent.TimeUnit.MILLISECONDS).build()
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", shortClient)
            server.enqueue(
                MockResponse()
                    .setHeadersDelay(350, java.util.concurrent.TimeUnit.MILLISECONDS)
                    .setBody("""{"session":{"machine_id":"mac","session_id":"main-slow"}}"""),
            )
            val created = transport.createConversationOf(null, true, persona.core.contracts.ModelPick("gemini", "gemini-2.5-flash"))
            assertEquals("main-slow", created["session"]?.jsonObject?.get("session_id")?.jsonPrimitive?.content)
            val post = server.takeRequest()
            assertEquals("POST", post.method)
            assertEquals("/api/v1/assistant/conversations", post.requestUrl?.encodedPath)
        }
    }

    @Test fun outboundSendersAndSelectedSenderWireContracts() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(
                MockResponse().setBody(
                    """{"options":[{"key":"bot:a","label":"Assistant Bot","identity":"bot","chat_scope":"direct"},{"key":"user:me","label":"My Account","identity":"user","disabled":true,"unavailable_reason":"Reconnect"}],"default_sender":"bot:a"}""",
                ),
            )
            val inboxSenders = JsonCodec.decodeFromJsonElement(
                persona.core.contracts.OutboundSendersResponse.serializer(),
                transport.inboxSenders("lark:chat/1#m"),
            )
            assertEquals("bot:a", inboxSenders.defaultSender)
            assertEquals(2, inboxSenders.options.size)
            assertEquals("/api/v1/inbox/lark:chat%2F1%23m/senders", server.takeRequest().path)

            server.enqueue(MockResponse().setBody("""{"options":[{"key":"bot:a","label":"Assistant Bot","identity":"bot"}],"default_sender":"bot:a"}"""))
            val msgSenders = JsonCodec.decodeFromJsonElement(
                persona.core.contracts.OutboundSendersResponse.serializer(),
                transport.messagingSenders("lark", "chat/1"),
            )
            assertEquals(1, msgSenders.options.size)
            assertEquals("/api/v1/messaging/lark/conversations/chat%2F1/senders", server.takeRequest().path)

            server.enqueue(MockResponse().setBody("{}"))
            transport.reply("lark:1", null, "Hello", "cid-1", mentions = emptyList(), selectedSender = "bot:a")
            val replyReq = server.takeRequest()
            assertEquals("/api/v1/inbox/lark:1/reply", replyReq.path)
            val replyBody = JsonCodec.parseToJsonElement(replyReq.body.readUtf8()).jsonObject
            assertEquals("bot:a", replyBody["selected_sender"]?.jsonPrimitive?.content)

            server.enqueue(MockResponse().setBody("{}"))
            transport.suggestion("lark:1", 2L, "confirm", text = "Confirmed", clientId = "cid-sug-1", selectedSender = "user:me")
            val confirmReq = server.takeRequest()
            assertEquals("/api/v1/inbox/lark:1/suggestion", confirmReq.path)
            val confirmBody = JsonCodec.parseToJsonElement(confirmReq.body.readUtf8()).jsonObject
            assertEquals("user:me", confirmBody["selected_sender"]?.jsonPrimitive?.content)

            server.enqueue(MockResponse().setBody("{}"))
            transport.suggestion("lark:1", 2L, "reject", text = null, clientId = "cid-sug-2", selectedSender = "user:me")
            val rejectReq = server.takeRequest()
            val rejectBody = JsonCodec.parseToJsonElement(rejectReq.body.readUtf8()).jsonObject
            assertNull("reject must never forward selected_sender", rejectBody["selected_sender"])

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            transport.sendMessagingOutbound(
                source = "lark",
                conversationId = "chat/1",
                request = persona.core.contracts.MessagingOutboundRequest(
                    selectedSender = "bot:a",
                    text = "Reply via bot",
                    clientId = "cid-2",
                    replyTo = "msg-9",
                    thread = true,
                ),
            )
            val outboundReq = server.takeRequest()
            assertEquals("/api/v1/messaging/lark/conversations/chat%2F1/outbound", outboundReq.path)
            val outboundBody = JsonCodec.parseToJsonElement(outboundReq.body.readUtf8()).jsonObject
            assertEquals("bot:a", outboundBody["selected_sender"]?.jsonPrimitive?.content)
            assertEquals("msg-9", outboundBody["reply_to"]?.jsonPrimitive?.content)
            assertEquals("true", outboundBody["thread"]?.jsonPrimitive?.content)
            assertEquals("cid-2", outboundBody["client_id"]?.jsonPrimitive?.content)
        }
    }

    @Test fun messagingOutboundOmitsThreadWhenReplyToBlankAndSanitizesDirtyMentions() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"options":[]}"""))
            transport.messagingSenders("lark", "chat/1", account = "  acct-1  ", replyTo = "   ", thread = true)
            val queryUrl = server.takeRequest().requestUrl!!
            assertEquals("acct-1", queryUrl.queryParameter("account"))
            assertNull("Blank replyTo must omit reply_to", queryUrl.queryParameter("reply_to"))
            assertNull("Blank replyTo must omit thread", queryUrl.queryParameter("thread"))

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            transport.sendMessagingOutbound(
                source = "lark",
                conversationId = "chat/1",
                request = persona.core.contracts.MessagingOutboundRequest(
                    selectedSender = "bot:a",
                    text = "Hello",
                    clientId = "cid-clean",
                    account = "  acct-1 ",
                    replyTo = "   ",
                    thread = true,
                    mentions = listOf(
                        persona.core.contracts.OutboundMention(ref = "  ", name = "BlankRef"),
                        persona.core.contracts.OutboundMention(ref = "bad ref", name = "SpaceRef"),
                        persona.core.contracts.OutboundMention(ref = "u0", name = "Bad@Name"),
                        persona.core.contracts.OutboundMention(ref = "u1", name = "Bob"),
                        persona.core.contracts.OutboundMention(ref = "u2", name = "Bob"),      // duplicate name: must not pollute u2
                        persona.core.contracts.OutboundMention(ref = "u2", name = "Charlie"),  // must survive!
                        persona.core.contracts.OutboundMention(ref = "ALL", name = "Everyone"),
                        persona.core.contracts.OutboundMention(ref = "all", name = "Everyone2"),
                    ),
                ),
            )
            val body = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertEquals("acct-1", body["account"]?.jsonPrimitive?.content)
            assertNull("Blank replyTo must omit reply_to", body["reply_to"])
            assertNull("Blank replyTo must omit thread even when thread=true", body["thread"])
            val mentions = body["mentions"] as kotlinx.serialization.json.JsonArray
            assertEquals(3, mentions.size)
            assertEquals("u1", mentions[0].jsonObject["ref"]?.jsonPrimitive?.content)
            assertEquals("Bob", mentions[0].jsonObject["name"]?.jsonPrimitive?.content)
            assertEquals("u2", mentions[1].jsonObject["ref"]?.jsonPrimitive?.content)
            assertEquals("Charlie", mentions[1].jsonObject["name"]?.jsonPrimitive?.content)
            assertEquals("ALL", mentions[2].jsonObject["ref"]?.jsonPrimitive?.content)
        }
    }

    @Test fun createConversationOfEmitsServiceTierOnlyWhenNonBlank() = runBlocking {
        MockWebServer().use { server ->
            val transport = HttpInboxAssistantTransport("scope", server.url("/").toString(), "test-token", OkHttpClient())
            val pick = persona.core.contracts.ModelPick("codex", "gpt-5.4", "high")

            server.enqueue(MockResponse().setBody("""{"session":{"machine_id":"box","session_id":"c-fast"}}"""))
            transport.createConversationOf("mgr-1", false, pick, "priority")
            val fastReq = server.takeRequest()
            assertEquals("/api/v1/assistant/conversations?manager=mgr-1", fastReq.path)
            val fastBody = JsonCodec.parseToJsonElement(fastReq.body.readUtf8()).jsonObject
            assertEquals("codex", fastBody["launcher"]?.jsonPrimitive?.content)
            assertEquals("gpt-5.4", fastBody["model"]?.jsonPrimitive?.content)
            assertEquals("high", fastBody["effort"]?.jsonPrimitive?.content)
            assertEquals("priority", fastBody["service_tier"]?.jsonPrimitive?.content)

            server.enqueue(MockResponse().setBody("""{"session":{"machine_id":"box","session_id":"c-std"}}"""))
            transport.createConversationOf(null, true, pick, "  ")
            val stdBody = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertFalse("service_tier" in stdBody)
        }
    }
}
