package persona.core.hub

import java.util.concurrent.LinkedBlockingQueue
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.*

class HttpMessageReactionsTest {
    @Test fun sessionRoutePreservesSegmentAndProofForBothMutations() = runBlocking {
        val requests = LinkedBlockingQueue<RecordedRequest>()
        LoopbackHub(api = { request ->
            requests.add(request)
            MockResponse().setBody(if (request.method == "GET")
                """{"history":"h","revision":3,"can_write":true,"items":[]}"""
            else """{"history":"h","revision":4,"base_revision":3,"changed":true,"replayed":false}""")
        }).use { hub ->
            OkHttpHubConnection(
                HubConnectionConfig(hub.hubId, null, "fixture-device", listOf(hub.endpoint("lan")), "test"),
                HubNetwork("loopback"),
            ).use { connection ->
                withTimeout(8000) { connection.currentHello.first { it != null } }
                val api = HttpMessageReactions(connection, SessionKey("m","s"), "work")
                assertTrue(api.read("a+b/=").canWrite)
                val read = requests.remove()
                assertEquals("/api/v1/sessions/m/s/reactions", read.requestUrl!!.encodedPath)
                assertEquals("work", read.requestUrl!!.queryParameter("manager"))
                assertEquals("a+b/=", read.requestUrl!!.queryParameter("cursor"))
                val change = ReactionChange("h", "segment:b:line3#0", "op", "heart", 3, "segment:b:" + "a".repeat(32))
                for (remove in listOf(false, true)) {
                    assertEquals(4L, api.write(change, remove).revision)
                    val write = requests.remove()
                    assertEquals(if (remove) "DELETE" else "PUT", write.method)
                    assertEquals(read.requestUrl!!.encodedPath, write.requestUrl!!.encodedPath)
                    val json = write.body.readUtf8()
                    assertTrue(json.contains("\"op_id\":\"op\""))
                    assertTrue(json.contains("\"expected_item_revision\":3"))
                    assertTrue(json.contains("\"source_fingerprint\""))
                    assertEquals(change, JsonCodec.decodeFromString<ReactionChange>(json))
                }
            }
        }
    }
}
