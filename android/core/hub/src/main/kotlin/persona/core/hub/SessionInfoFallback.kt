package persona.core.hub

import kotlinx.serialization.json.*
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey

/** The legacy info sheet may receive configuration without an id. Never apply another session's data. */
internal fun JsonObject.matchesSession(key: SessionKey): Boolean =
    (this["machine_id"] in listOf(null, JsonNull, JsonPrimitive(""), JsonPrimitive(key.machineId))) &&
        ("session_id" !in this || this["session_id"] == JsonPrimitive(key.sessionId))

internal fun JsonObject.isDeletedSession(): Boolean =
    this["deleted"] == JsonPrimitive(true) || this["status"] == JsonPrimitive("deleted")

private val readOnly = SessionCapabilities(
    read = true, modes = false, model = false, close = false, rename = false, rewind = false,
    rewindCode = false, editInPlace = false, queueEdit = false, queueSendNow = false,
)

private fun JsonObject.isReadOnly(): Boolean =
    get("read") == JsonPrimitive(true) && get("send") == JsonPrimitive(false) &&
        all { (key, value) ->
            key == "read" || value == JsonPrimitive(false) || value == JsonNull ||
                (value is JsonObject && value.isEmpty()) || (value is JsonArray && value.isEmpty())
        }

internal enum class InfoOutcome { FoundUnlisted, FoundArchived, NonDetail, Deleted, NotFound, Error }

internal data class InfoDetail(val outcome: InfoOutcome, val row: Session? = null)

internal fun decodeSessionDetail(body: String, key: SessionKey, lookup: Boolean): InfoDetail {
    val none = InfoDetail(InfoOutcome.NonDetail)
    try {
        val obj = JsonCodec.parseToJsonElement(body) as? JsonObject ?: return none
        if (!obj.matchesSession(key)) return none
        if (obj.isDeletedSession()) return InfoDetail(InfoOutcome.Deleted)
        if ("session_id" !in obj) return none
        if (obj["archived"] == JsonPrimitive(true)) {
            val row = JsonCodec.decodeFromJsonElement<Session>(obj)
            if (!row.isArchivedAgent) return none
            return InfoDetail(InfoOutcome.FoundArchived, row.copy(machineId = key.machineId))
        }
        if (!lookup || obj["machine_id"] != JsonPrimitive(key.machineId) ||
            obj["archived"] != JsonPrimitive(false) || obj["status"] != JsonPrimitive("offline") ||
            (obj["capabilities"] as? JsonObject)?.isReadOnly() != true) return none
        val row = JsonCodec.decodeFromJsonElement<Session>(obj)
        return InfoDetail(InfoOutcome.FoundUnlisted, row.copy(
            unlisted = true, capabilities = readOnly, canFork = false, pendingSwitch = null,
        ))
    } catch (_: IllegalArgumentException) {
        return none
    }
}

/** Only a readable object that explicitly or implicitly means not found authorizes a prefix search. */
internal fun HubFailure.infoOutcome(key: SessionKey): InfoOutcome {
    if (status == 405 || status == 501) return InfoOutcome.NonDetail
    if (status != 404 && status != 410) return InfoOutcome.Error
    val obj = body?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
        ?: return InfoOutcome.Error
    if (!obj.matchesSession(key)) return InfoOutcome.Error
    if (obj["code"] == JsonPrimitive("conversation_deleted")) return InfoOutcome.Deleted
    if (status != 404) return InfoOutcome.Error
    if (obj["code"] == JsonPrimitive("session_hidden")) return InfoOutcome.NonDetail
    if ("code" in obj && obj["code"] != JsonPrimitive("not_found")) return InfoOutcome.Error
    if (obj["reason"] == JsonPrimitive("no_transcript") || obj["confirmed_missing"] == JsonPrimitive(false))
        return InfoOutcome.NonDetail
    return InfoOutcome.NotFound
}
