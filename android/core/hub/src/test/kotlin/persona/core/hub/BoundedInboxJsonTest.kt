package persona.core.hub

import java.io.ByteArrayInputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.*
import kotlinx.serialization.json.*
import okhttp3.*
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import okio.BufferedSource
import okio.Source
import okio.Timeout
import okio.buffer
import okio.source
import org.junit.Assert.*
import org.junit.Test

class BoundedInboxJsonTest {
    private fun oversized(body: ResponseBody) {
        try { body.use { BoundedInboxJson.read(it) {} }; fail("Oversized JSON accepted") }
        catch (error: HubFailure) { assertEquals("response_too_large", error.code); assertFalse(error.retryable) }
    }

    @Test fun largeValidBodyAndQuotedStructuralCharactersKeepTheirContent() {
        val text = "[{},:\\\"]".repeat(100_000)
        val wire = persona.core.contracts.JsonCodec.encodeToString(kotlinx.serialization.json.JsonObject.serializer(),
            kotlinx.serialization.json.buildJsonObject { put("text", kotlinx.serialization.json.JsonPrimitive(text)) })
        val actual = wire.toResponseBody().use { BoundedInboxJson.read(it) {} }
        assertEquals(text, actual["text"]!!.jsonPrimitive.content)
        assertTrue(BoundedInboxJson.read(" \n\t".toResponseBody()) {}.isEmpty())
    }

    @Test fun validLargeInboxListStaysWithinEntryBudget() {
        val wire = buildJsonObject {
            put("items", buildJsonArray {
                repeat(677) { index ->
                    add(buildJsonObject {
                        put("id", JsonPrimitive("item-$index"))
                        put("done", JsonPrimitive(index % 3 == 0))
                        put("kind", JsonPrimitive(if (index % 3 == 0) "fyi" else "actionable"))
                        repeat(90) { field -> put("field_$field", JsonPrimitive(field)) }
                    })
                }
            })
        }.toString()

        val items = BoundedInboxJson.read(wire.toResponseBody()) {}["items"]!!.jsonArray

        assertEquals(677, items.size)
        assertEquals("item-0", items.first().jsonObject["id"]!!.jsonPrimitive.content)
        assertEquals("item-676", items.last().jsonObject["id"]!!.jsonPrimitive.content)
    }

    @Test fun declaredOversizeIsRejectedBeforeReading() {
        val body = object : ResponseBody() {
            override fun contentType(): MediaType? = null
            override fun contentLength() = BoundedInboxJson.MaxBytes + 1
            override fun source(): BufferedSource = error("Must reject the length before reading")
        }
        try { BoundedInboxJson.read(body) {}; fail("Oversized body accepted") }
        catch (error: HubFailure) { assertEquals("response_too_large", error.code) }
    }

    @Test fun unknownLengthStopsBeforeBufferingTheWholeResponse() {
        var emitted = 0L
        val source = object : Source {
            override fun timeout() = Timeout.NONE
            override fun close() = Unit
            override fun read(sink: Buffer, byteCount: Long): Long {
                if (emitted == 0L) { sink.writeUtf8("{\"text\":\""); emitted += 9; return 9 }
                val count = minOf(byteCount, 8192).toInt()
                sink.write(ByteArray(count) { 'x'.code.toByte() }); emitted += count
                return count.toLong()
            }
        }.buffer()
        oversized(object : ResponseBody() {
            override fun contentType(): MediaType? = null
            override fun contentLength() = -1L
            override fun source() = source
        })
        assertTrue(emitted <= BoundedInboxJson.MaxBytes + 8192)
    }

    @Test fun denseAndDeepSmallResponsesCannotAmplifyIntoUnboundedTrees() {
        oversized(("{\"items\":[" + "{},".repeat(BoundedInboxJson.MaxStructureTokens) + "{}]}").toResponseBody())
        oversized(("{\"items\":" + "[".repeat(BoundedInboxJson.MaxDepth + 1) +
            "0" + "]".repeat(BoundedInboxJson.MaxDepth + 1) + "}").toResponseBody())
    }

    @Test fun cancellationAndScopeChecksInterruptDecoding() {
        var checks = 0
        try {
            BoundedInboxJson.read(("{\"text\":\"" + "x".repeat(100_000) + "\"}").toResponseBody()) {
                if (++checks == 3) throw CancellationException("Pairing changed")
            }
            fail("Stale response accepted")
        } catch (_: CancellationException) { assertEquals(3, checks) }
    }

    @Test fun largeListsReadItemsAndDeltaMetadataAcrossChunkBoundaries() {
        val count = 2_400
        val preview = "x".repeat(1_700)
        val wire = buildString {
            append("""{"cursor":"cursor-next","items":[""")
            repeat(count) { index ->
                if (index > 0) append(',')
                append("""{"id":"item-$index","title":"$preview","chain":[""")
                repeat(44) { field ->
                    if (field > 0) append(',')
                    append(field)
                }
                append("]}")
            }
            append("""],"removed":[{"manager":"second","id":"before"}],"delta":true,"triage":{"pending":11}}""")
        }

        // The fixture is ASCII with no quoted structural characters, so these are the wire counts.
        assertTrue(wire.length > BoundedInboxJson.MaxBytes)
        assertTrue(wire.count { it == '{' || it == '[' || it == ',' } > BoundedInboxJson.MaxStructureTokens)
        val response = readList(wire)
        val items = response.getValue("items").jsonArray
        assertEquals(count, items.size)
        assertEquals("item-0", items.first().jsonObject.getValue("id").jsonPrimitive.content)
        assertEquals("item-2399", items.last().jsonObject.getValue("id").jsonPrimitive.content)
        assertEquals(preview, items.last().jsonObject.getValue("title").jsonPrimitive.content)
        assertEquals("before", response.getValue("removed").jsonArray.single().jsonObject.getValue("id").jsonPrimitive.content)
        assertEquals("cursor-next", response.getValue("cursor").jsonPrimitive.content)
        assertTrue(response.getValue("delta").jsonPrimitive.boolean)
        assertEquals(11, response.getValue("triage").jsonObject.getValue("pending").jsonPrimitive.int)
    }

    @Test fun listPreservesEscapedNamesAndStringsAndNullsFromOlderHubs() {
        val wire = """{"\u0069tems":[{"preview":"日本語 [},\"\\]","empty":null}],"removed":null,"extra":[null,-3.25e+6]}"""
        assertEquals(Json.parseToJsonElement(wire), readList(wire))
        assertEquals(JsonNull, readList("""{"items":null}""")["items"])
        assertTrue(readList(" \t\n").isEmpty())
    }

    @Test fun perItemByteDepthAndStructureLimitsStayIndependentOfListSize() {
        val dense = "0,".repeat(BoundedInboxJson.MaxStructureTokens)
        val open = "[".repeat(BoundedInboxJson.MaxDepth)
        val close = "]".repeat(BoundedInboxJson.MaxDepth)
        val text = "é".repeat(BoundedInboxJson.MaxBytes.toInt() / 2)
        listOf(
            """{"items":[{"preview":[$dense{}]}]}""",
            """{"items":[{"preview":${open}null$close}]}""",
            """{"items":[{"preview":"$text"}]}""",
        ).forEach { assertListOversize(it.toResponseBody()) }
    }

    @Test fun listKeepsAnAggregateLimitForMetadataForStructureAndForEntries() {
        val dense = "0,".repeat(BoundedInboxJson.MaxStructureTokens / 2)
        assertListOversize("""{"items":[],"one":[$dense{}],"two":[$dense{}]}""".toResponseBody())
        val row = "{\"chain\":[${"0,".repeat(499)}0]},"
        val manyRows = row.repeat(1_000)
        assertListOversize("""{"items":[$manyRows{}]}""".toResponseBody())
        val manyRemoved = "{}, ".repeat(BoundedInboxJson.MaxListEntries)
        assertListOversize("""{"items":[{}],"removed":[${manyRemoved}{}]}""".toResponseBody())
    }

    @Test fun listRejectsDeclaredAndStreamingBodiesBeyondTheTotalByteLimit() {
        assertListOversize(object : ResponseBody() {
            override fun contentType(): MediaType? = null
            override fun contentLength() = BoundedInboxJson.MaxListBytes + 1
            override fun source(): BufferedSource = error("Must reject the length before reading")
        })
        var emitted = 0L
        val chunk = ByteArray(8192) { ' '.code.toByte() }
        val source = object : Source {
            override fun timeout() = Timeout.NONE
            override fun close() = Unit
            override fun read(sink: Buffer, byteCount: Long): Long {
                val count = minOf(byteCount, chunk.size.toLong())
                sink.write(chunk, 0, count.toInt())
                emitted += count
                return count
            }
        }.buffer()
        assertListOversize(object : ResponseBody() {
            override fun contentType(): MediaType? = null
            override fun contentLength() = -1L
            override fun source() = source
        })
        assertTrue(emitted in (BoundedInboxJson.MaxListBytes + 1)..(BoundedInboxJson.MaxListBytes + chunk.size))
    }

    @Test fun malformedListEnvelopeOrTrailerDoesNotReturnPartialRowsOrCursor() {
        listOf(
            "{\"items\":[{}],\"cursor\":\"next\"",
            """{"items":[{}],"cursor":"next"} {}""",
            """{"items":[{},],"cursor":"next"}""",
            """{"items":[{"chain":[}]}],"cursor":"next"}""",
            """{"items":{},"cursor":"next"}""",
            """{"items":[null],"cursor":"next"}""",
            """{"items":[{}],"\u0069tems":null,"cursor":"next"}""",
            """{"items":[],"cursor":"before","cursor":"next"}""",
            """{"items":[],"delta": truefalse}""",
        ).forEach { wire ->
            val error = assertThrows(HubFailure::class.java) { readList(wire) }
            assertEquals(HubError.Protocol, error.kind)
            assertEquals("invalid_inbox_response", error.code)
            assertFalse(error.retryable)
        }
    }

    @Test fun listReadChecksCancellationWhileFillingALargeFragment() {
        var checks = 0
        val wire = """{"items":[{"text":"${"x".repeat(100_000)}"}]}"""
        assertThrows(CancellationException::class.java) {
            wire.toResponseBody().use { body ->
                BoundedInboxJson.readList(body) { if (++checks == 3) throw CancellationException("Pairing changed") }
            }
        }
        assertEquals(3, checks)
    }

    private fun readList(wire: String): JsonObject = wire.toResponseBody().use { BoundedInboxJson.readList(it) {} }

    private fun assertListOversize(body: ResponseBody) {
        val error = assertThrows(HubFailure::class.java) { BoundedInboxJson.readList(body) {} }
        assertEquals(HubError.Protocol, error.kind)
        assertEquals("response_too_large", error.code)
        assertFalse(error.retryable)
    }

    @Test fun differentTransportInstancesDoNotBufferWhileAnotherParsesAndQueuedWorkCancels() = runBlocking {
        val reading = CompletableDeferred<Unit>()
        val release = CountDownLatch(1)
        val calls = AtomicInteger()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            calls.incrementAndGet()
            val stream = object : ByteArrayInputStream("{\"items\":[]}".toByteArray()) {
                override fun read(bytes: ByteArray, offset: Int, length: Int): Int {
                    reading.complete(Unit)
                    check(release.await(5, TimeUnit.SECONDS)) { "Test did not release the reader" }
                    return super.read(bytes, offset, length)
                }
            }
            val source = stream.source().buffer()
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(object : ResponseBody() {
                    override fun contentType(): MediaType? = null
                    override fun contentLength() = -1L
                    override fun source() = source
                }).build()
        }.build()
        val first = HttpInboxAssistantTransport("one", "https://example.com/", "fixture", client)
        val second = HttpInboxAssistantTransport("two", "https://example.com/", "fixture", client)
        val job = async { first.inbox() }
        try {
            withTimeout(5_000) { reading.await() }
            val queued = async(start = CoroutineStart.UNDISPATCHED) { second.inbox() }
            queued.cancelAndJoin()
            assertEquals(1, calls.get())
        } finally { release.countDown() }
        assertNotNull(job.await()["items"])
        assertNotNull(second.inbox()["items"])
        assertEquals(2, calls.get())
    }
}
