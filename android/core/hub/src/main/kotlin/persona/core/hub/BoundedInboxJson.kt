package persona.core.hub

import java.io.FilterInputStream
import java.io.InputStream
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromStream
import okhttp3.ResponseBody
import okio.Buffer
import persona.core.contracts.JsonCodec

/** Bound wire size and tree amplification before handing JSON to the decoder. */
internal object BoundedInboxJson {
    const val MaxBytes = 4L * 1024 * 1024
    const val MaxStructureTokens = 100_000
    const val MaxDepth = 128

    // The caller retains the decoded rows for delta merging. Allow much larger lists while still bounding their heap use.
    const val MaxListBytes = 16L * 1024 * 1024
    const val MaxListStructureTokens = 500_000
    const val MaxListEntries = 20_000

    private fun tooLarge(): Nothing = throw HubFailure(
        HubError.Protocol, message = "Inbox response exceeds the safe decoding limit",
        code = "response_too_large", retryable = false,
    )

    @OptIn(ExperimentalSerializationApi::class)
    fun read(body: ResponseBody?, checkActive: () -> Unit): JsonObject {
        checkActive()
        if (body == null) return JsonObject(emptyMap())
        if (body.contentLength() > MaxBytes) tooLarge()
        return LimitedStream(body.byteStream(), checkActive).buffered().use { input ->
            // Empty/whitespace responses historically mean an empty object (including 204).
            while (true) {
                input.mark(1)
                val first = input.read()
                if (first == -1) return@use JsonObject(emptyMap())
                if (first != 9 && first != 10 && first != 13 && first != 32) { input.reset(); break }
            }
            try { JsonCodec.decodeFromStream(JsonObject.serializer(), input) }
            catch (error: SerializationException) {
                // The streaming lexer wraps I/O failures; preserve our explicit size failure.
                throw generateSequence(error.cause) { it.cause }.filterIsInstance<HubFailure>().firstOrNull() ?: error
            }
        }
    }

    /** Decode only one row or metadata value at a time, and return the envelope only after verifying EOF. */
    fun readList(body: ResponseBody?, checkActive: () -> Unit): JsonObject =
        readRows(body, setOf("items", "removed"), checkActive)

    /** Bulk completion returns changed records in the same shape as the rows in an Inbox list. */
    fun readBulk(body: ResponseBody?, checkActive: () -> Unit): JsonObject =
        readRows(body, setOf("changed"), checkActive)

    private fun readRows(body: ResponseBody?, rowFields: Set<String>, checkActive: () -> Unit): JsonObject {
        checkActive()
        if (body == null) return JsonObject(emptyMap())
        if (body.contentLength() > MaxListBytes) tooLarge()
        return body.byteStream().use { ListReader(it, rowFields, checkActive).read() }
    }

    private class ValueBudget {
        private var bytes = 0
        private var tokens = 0

        fun chargeByte() { if (++bytes > MaxBytes) tooLarge() }
        fun chargeStructure() { if (++tokens > MaxStructureTokens) tooLarge() }
    }

    private class ListReader(
        private val input: InputStream,
        private val rowFields: Set<String>,
        private val checkActive: () -> Unit,
    ) {
        private val chunk = ByteArray(8192)
        private val fragment = Buffer()
        private val closers = IntArray(MaxDepth)
        private var offset = 0
        private var available = 0
        private var bytes = 0L
        private var tokens = 0
        private var entries = 0
        private var next = -1

        fun read(): JsonObject {
            advance()
            whitespace()
            if (next == -1) return JsonObject(emptyMap())
            expect('{')
            val fields = linkedMapOf<String, JsonElement>()
            val metadata = ValueBudget()
            if (!take('}')) {
                do {
                    whitespace()
                    if (next != '"'.code) invalid()
                    chargeStructure(metadata)
                    val name = (readValue(metadata) as JsonPrimitive).content
                    if (name in fields) invalid()
                    expect(':')
                    fields[name] = if (name !in rowFields) readValue(metadata)
                    else if (take('[')) readEntries(allowIds = name == "changed")
                    else readValue(metadata).takeIf { it == JsonNull } ?: invalid()
                } while (take(','))
                expect('}')
            }
            whitespace()
            if (next != -1) invalid()
            checkActive()
            return JsonObject(fields)
        }

        private fun readEntries(allowIds: Boolean): JsonArray {
            val rows = ArrayList<JsonElement>()
            if (!take(']')) {
                do {
                    if (++entries > MaxListEntries) tooLarge()
                    chargeStructure()
                    val row = readValue(ValueBudget())
                    if (row !is JsonObject && !(allowIds && row is JsonPrimitive && row.isString)) invalid()
                    rows += row
                } while (take(','))
                expect(']')
            }
            return JsonArray(rows)
        }

        // The scanner locates the end of one JSON value and guards its allocation. JsonCodec handles its decoding.
        private fun readValue(budget: ValueBudget): JsonElement {
            whitespace()
            val literal = when (next) {
                '"'.code, '{'.code, '['.code -> false
                '-'.code, in '0'.code..'9'.code, 't'.code, 'f'.code, 'n'.code -> true
                else -> invalid()
            }
            var depth = 0
            var quoted = false
            var escaped = false
            do {
                if (next == -1) invalid()
                budget.chargeByte()
                fragment.writeByte(next)
                if (quoted) {
                    if (next < ' '.code) invalid()
                    when {
                        escaped -> escaped = false
                        next == '\\'.code -> escaped = true
                        next == '"'.code -> quoted = false
                    }
                } else {
                    when (next) {
                        '"'.code -> quoted = true
                        '{'.code, '['.code -> {
                            if (depth == MaxDepth) tooLarge()
                            closers[depth++] = if (next == '{'.code) '}'.code else ']'.code
                            chargeStructure(budget)
                        }
                        '}'.code, ']'.code -> if (depth == 0 || closers[--depth] != next) invalid()
                        ','.code -> chargeStructure(budget)
                    }
                }
                advance()
            } while (quoted || depth > 0 || (literal && literalContinues()))

            // Keep the codec's exception text (which can contain the input) out of transport failures.
            val raw = fragment.readUtf8()
            if (literal && raw != "null" && raw != "true" && raw != "false" && !number.matches(raw)) invalid()
            return try { JsonCodec.parseToJsonElement(raw) } catch (_: SerializationException) { invalid() }
        }

        private fun literalContinues() = next != -1 && !next.isWhitespace() &&
            next != ','.code && next != ']'.code && next != '}'.code

        private fun chargeStructure(budget: ValueBudget? = null) {
            if (++tokens > MaxListStructureTokens) tooLarge()
            budget?.chargeStructure()
        }

        private fun whitespace() { while (next.isWhitespace()) advance() }

        private fun take(char: Char): Boolean {
            whitespace()
            if (next != char.code) return false
            advance()
            return true
        }

        private fun expect(char: Char) { if (!take(char)) invalid() }

        private fun advance() {
            if (offset == available) {
                checkActive()
                // Cap the number of uncompressed bytes even if OkHttp had no declared Content-Length.
                val allowed = minOf(chunk.size.toLong(), MaxListBytes - bytes + 1).toInt()
                val read = input.read(chunk, 0, allowed)
                if (read == -1) { next = -1; return }
                bytes += read
                if (bytes > MaxListBytes) tooLarge()
                offset = 0
                available = read
            }
            next = chunk[offset++].toInt() and 255
        }
    }

    private val number = Regex("""-?(0|[1-9][0-9]*)(\.[0-9]+)?([Ee][+-]?[0-9]+)?""")
    private fun Int.isWhitespace() = this == 9 || this == 10 || this == 13 || this == 32
    private fun invalid(): Nothing = throw HubFailure(
        HubError.Protocol, message = "Invalid Inbox list response", code = "invalid_inbox_response", retryable = false,
    )

    private class LimitedStream(input: InputStream, private val checkActive: () -> Unit) : FilterInputStream(input) {
        private var bytes = 0L
        private var tokens = 0
        private var depth = 0
        private var quoted = false
        private var escaped = false

        override fun read(): Int {
            checkActive()
            return `in`.read().also { if (it != -1) inspect(it) }
        }

        override fun read(buffer: ByteArray, offset: Int, length: Int): Int {
            checkActive()
            // Read at most one byte beyond the budget, even for a chunked or compressed body.
            val allowed = minOf(length.toLong(), MaxBytes - bytes + 1).toInt()
            val count = `in`.read(buffer, offset, allowed)
            if (count > 0) for (index in offset until offset + count) inspect(buffer[index].toInt() and 255)
            return count
        }

        private fun inspect(value: Int) {
            if (++bytes > MaxBytes) tooLarge()
            if (quoted) {
                if (escaped) escaped = false
                else if (value == 92) escaped = true
                else if (value == 34) quoted = false
                return
            }
            when (value) {
                34 -> quoted = true
                123, 91 -> { if (++depth > MaxDepth) tooLarge(); if (++tokens > MaxStructureTokens) tooLarge() }
                125, 93 -> depth--
                // Commas and openings count each decoded entry once; a colon adds no entry.
                44 -> if (++tokens > MaxStructureTokens) tooLarge()
            }
        }
    }
}
