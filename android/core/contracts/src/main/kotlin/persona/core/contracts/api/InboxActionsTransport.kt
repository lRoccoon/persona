package persona.core.contracts.api

/**
 * The `context` field of `GET /api/v1/inbox/{id}` and the optional `mail_body_truncated` beside it (#15995).
 * [mailBodyTruncated] stays the raw wire tri-state: `true` clipped, `false` whole, null absent or not a JSON boolean;
 * the data layer maps it once to the closed `StoredMailClipping` enum before any page sees it.
 */
data class InboxItemContext(
    val text: String,
    val mailBodyTruncated: Boolean? = null,
)

/** Additional inbox reads and explicit collection, bound to one pairing. */
interface InboxActionsTransport {
    suspend fun collectNow()
    suspend fun context(itemId: String): InboxItemContext

    /**
     * Asks the hub to draft a reply in the user's voice (`POST /api/v1/inbox/{id}/draft`). [instruction] may be
     * empty; the text comes back for the user to edit and is never sent by this call.
     */
    suspend fun draft(itemId: String, instruction: String): String =
        throw UnsupportedOperationException("Reply drafting unavailable")

    /** Confirms a suggested task link (`POST /api/v1/tasks/{taskId}/inbox-items/{inboxId}/confirm`). */
    suspend fun confirmInboxTaskLink(taskId: String, inboxId: String, manager: String? = null): Unit =
        throw UnsupportedOperationException("Task inbox governance unavailable")

    /** Removes or dismisses an inbox-to-task link (`DELETE /api/v1/tasks/{taskId}/inbox-items/{inboxId}`). */
    suspend fun unlinkInboxTaskLink(taskId: String, inboxId: String, manager: String? = null): Unit =
        throw UnsupportedOperationException("Task inbox governance unavailable")

    /** Rebinds an inbox-to-task link to [toTaskId] (`POST /api/v1/tasks/{taskId}/inbox-items/{inboxId}/rebind`). */
    suspend fun rebindInboxTaskLink(taskId: String, inboxId: String, toTaskId: String, manager: String? = null): Unit =
        throw UnsupportedOperationException("Task inbox governance unavailable")

    /** Stops following an entity binding (`DELETE /api/v1/assistant/external-source-bindings/{bindingId}`). */
    suspend fun deleteExternalBinding(bindingId: String, manager: String? = null): Unit =
        throw UnsupportedOperationException("External source bindings unavailable")

    /** Probes the authenticated token role via `GET /api/v1/auth/tokens` (e.g. `"full"`); null when unknown or restricted. */
    suspend fun viewerRole(): String? = null
}
