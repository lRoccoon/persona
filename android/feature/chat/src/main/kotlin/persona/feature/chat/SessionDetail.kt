package persona.feature.chat

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue

import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Session
import persona.core.contracts.SessionInfo
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.mergeUndeliveredMessages

/** A history seed is display-only and must never cross a conversation or enter the live metadata cache. */
internal fun readOnlySessionMetadata(key: SessionKey, historyReadOnly: Boolean, seed: Session?): Session? =
    seed?.takeIf { historyReadOnly && it.key == key }

/**
 * A row summary updates live state, never erases detail already loaded by an open chat. [complete] is the session's
 * complete row read for this summary (`sessions_lookup`): authoritative for detail fields omitted by the summary
 * (queued messages paired with `queued_relayed`, ports, efforts, service tiers, modes, background/subagents/workflows,
 * pending launcher switch, undelivered queue and compaction, #5055); without one read, what the chat held stays paired.
 */
internal fun sessionWithDetail(row: Session, previous: Session?, info: SessionInfo?, complete: Session? = null): Session {
    if (row.waiting == null) return row
    val held = previous?.takeIf { it.key == row.key && !it.unlisted }
    val read = complete?.takeIf { it.key == row.key && !it.unlisted && it.waiting == null }
    val queuedSource = when {
        row.queued != null -> row
        read != null -> read
        else -> held
    }
    val suggestionSource = when {
        row.suggestion != null -> row
        read != null -> read
        else -> held
    }
    return row.copy(
        awaitingFirstMessage = row.awaitingFirstMessage || (read?.awaitingFirstMessage ?: held?.awaitingFirstMessage) == true,
        pendingSwitch = if (read != null) read.pendingSwitch else held?.pendingSwitch,
        launcher = row.launcher ?: read?.launcher ?: info?.launcher ?: held?.launcher,
        permissionMode = row.permissionMode ?: read?.permissionMode ?: info?.permissionMode ?: held?.permissionMode,
        bypassAvailable = when {
            row.permissionMode != null -> row.bypassAvailable
            read != null -> read.bypassAvailable
            else -> held?.bypassAvailable ?: row.bypassAvailable
        },
        effort = row.effort ?: read?.effort ?: info?.effort ?: held?.effort,
        model = row.model ?: read?.model ?: info?.model ?: held?.model,
        requestedModel = row.requestedModel ?: read?.requestedModel ?: held?.requestedModel,
        efforts = row.efforts.ifEmpty { if (read != null) read.efforts else held?.efforts.orEmpty() },
        serviceTier = row.serviceTier ?: if (read != null) read.serviceTier else held?.serviceTier,
        serviceTiers = row.serviceTiers.ifEmpty { if (read != null) read.serviceTiers else held?.serviceTiers.orEmpty() },
        ultracode = row.ultracode ?: if (read != null) read.ultracode else held?.ultracode,
        ultracodeNote = row.ultracodeNote ?: if (read != null) read.ultracodeNote else held?.ultracodeNote,
        ultracodePending = if (read != null) read.ultracodePending else held?.ultracodePending ?: row.ultracodePending,
        ultracodeLostAt = row.ultracodeLostAt ?: if (read != null) read.ultracodeLostAt else held?.ultracodeLostAt,
        ports = row.ports ?: if (read != null) read.ports else held?.ports,
        queued = queuedSource?.queued,
        queuedRelayed = queuedSource?.queuedRelayed,
        withdrawnQueuedIds = row.withdrawnQueuedIds ?: if (read != null) read.withdrawnQueuedIds else held?.withdrawnQueuedIds,
        background = row.background ?: if (read != null) read.background else held?.background,
        backgroundEnded = row.backgroundEnded ?: if (read != null) read.backgroundEnded else held?.backgroundEnded,
        subagents = row.subagents ?: if (read != null) read.subagents else held?.subagents,
        workflows = row.workflows ?: if (read != null) read.workflows else held?.workflows,
        suggestion = suggestionSource?.suggestion,
        suggestionRisky = suggestionSource?.suggestionRisky == true,
        codexRoute = row.codexRoute ?: if (read != null) read.codexRoute else held?.codexRoute,
        codexRouteNote = row.codexRouteNote ?: if (read != null) read.codexRouteNote else held?.codexRouteNote,
        runtime = row.runtime ?: if (read != null) read.runtime else held?.runtime,
        runtimeFallback = row.runtimeFallback ?: if (read != null) read.runtimeFallback else held?.runtimeFallback,
        modelFallback = row.modelFallback ?: if (read != null) read.modelFallback else held?.modelFallback,
        modelRestore = row.modelRestore ?: if (read != null) read.modelRestore else held?.modelRestore,
        asks = row.asks ?: if (read != null) read.asks else held?.asks,
        undelivered = row.undelivered ?: if (read != null) read.undelivered else held?.undelivered,
        compaction = row.compaction ?: if (read != null) read.compaction else held?.compaction,
        archiveSource = row.archiveSource ?: read?.archiveSource ?: info?.archiveSource ?: held?.archiveSource,
        archiveChangedAt = row.archiveChangedAt ?: read?.archiveChangedAt ?: info?.archiveChangedAt ?: held?.archiveChangedAt,
        readOnlyReason = row.readOnlyReason ?: read?.readOnlyReason ?: info?.readOnlyReason ?: held?.readOnlyReason,
    )
}

/** A whole row can confirm an absent switch even when both its content and transcript revision are unchanged. */
internal class SessionDetailObservations(private val key: SessionKey) {
    var completeRow by mutableStateOf<Session?>(null)
        private set
    var switch by mutableStateOf<SwitchObservation?>(null)
        private set
    private var request = 0L

    private fun acceptSwitch(row: Session) {
        switch = SwitchObservation(row, (switch?.version ?: 0L) + 1L)
    }

    fun pushed(row: Session, trackSwitch: Boolean = true) {
        if (row.key != key || row.waiting != null || row.unlisted) return
        // A push arriving after an HTTP read started takes precedence over that read.
        request++
        completeRow = row
        if (trackSwitch) acceptSwitch(row)
    }

    suspend fun read(row: Session, actions: ChatActions, trackSwitch: Boolean, sessions: SessionsRepository? = null) {
        val ticket = ++request
        val optimisticBefore = sessions?.optimisticUndeliveredVersion(row.machineId) ?: 0L
        val complete = actions.completeRow(row, includeArchived = true) ?: return
        if (request != ticket || complete.key != key || complete.waiting != null) return
        // Page-only history has no delivery queue or switch authority. Keep any newer listed observation.
        if (complete.unlisted) {
            if (completeRow == null || completeRow?.unlisted == true) completeRow = complete
            return
        }
        completeRow = complete
        if (trackSwitch) acceptSwitch(complete)
        sessions?.reconcileUndelivered(listOf(complete), optimisticBefore)
    }
}

internal data class SwitchObservation(val row: Session, val version: Long) {
    fun over(session: Session): Session =
        if (row.key == session.key && row.pendingSwitch != session.pendingSwitch) session.copy(pendingSwitch = row.pendingSwitch) else session
}

/** Overlays optimistic HTTP 202 undelivered messages onto a live session without mutating cached history. */
internal fun Session.withOptimisticUndelivered(optimistic: List<HeldAgentMessage>): Session {
    if (optimistic.isEmpty()) return this
    val merged = mergeUndeliveredMessages(undelivered, optimistic)
    return if (merged == undelivered) this else copy(undelivered = merged)
}
