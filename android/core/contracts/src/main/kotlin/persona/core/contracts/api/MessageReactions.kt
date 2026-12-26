package persona.core.contracts.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

private val segmentPrefix = Regex("^segment:[^:]+:")

/** Only reactions require the positional proof to carry the same segment prefix as the item. */
val StarredSource.isVerifiedReactionSource: Boolean
    get() {
        val prefix = segmentPrefix.find(itemId)?.value.orEmpty()
        if (!itemId.removePrefix(prefix).isBarePositionalItemId()) return true
        val proof = sourceFingerprint ?: return false
        return proof.startsWith(prefix) && proof.removePrefix(prefix).isSourceDigest()
    }

@Serializable
data class MessageReaction(
    @SerialName("item_id") val itemId: String,
    val actor: String,
    val key: String,
    val revision: Long,
    @SerialName("source_fingerprint") val fingerprint: String = "",
)

@Serializable
data class ReactionPage(
    val history: String,
    val revision: Long,
    @SerialName("can_write") val canWrite: Boolean,
    val items: List<MessageReaction>,
    @SerialName("next_cursor") val nextCursor: String? = null,
)

@Serializable
data class ReactionChange(
    val history: String,
    @SerialName("item_id") val itemId: String,
    @SerialName("op_id") val opId: String,
    val key: String,
    @SerialName("expected_item_revision") val expectedItemRevision: Long,
    @SerialName("source_fingerprint") val fingerprint: String,
)

@Serializable
data class ReactionReceipt(
    val history: String,
    val revision: Long,
    @SerialName("base_revision") val baseRevision: Long,
    val changed: Boolean,
    val replayed: Boolean,
    val item: MessageReaction? = null,
)

interface MessageReactionsApi {
    suspend fun read(cursor: String?): ReactionPage
    suspend fun write(change: ReactionChange, remove: Boolean): ReactionReceipt
}

interface ReactionCache {
    suspend fun read(): ReactionPage?
    suspend fun replace(page: ReactionPage)
    suspend fun clear(history: String? = null)
}
