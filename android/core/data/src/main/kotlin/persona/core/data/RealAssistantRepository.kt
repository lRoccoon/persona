package persona.core.data

import persona.core.contracts.CoreText
import persona.core.contracts.CoreText.Key
import persona.core.contracts.Direction
import persona.core.contracts.DirectionAgent
import persona.core.contracts.DirectionCounts
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTaskState
import persona.core.contracts.DirectionTree
import persona.core.contracts.DirectionsEvent
import persona.core.contracts.ExternalDirection
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.mergeUndeliveredMessages
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.*
import persona.core.domain.models.keepingDetails
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.*
import java.util.logging.Level
import java.util.logging.Logger

class RealAssistantRepository(
    private val connection: InboxAssistantConnection,
    private val sessions: SessionsRepository,
    private val scope: CoroutineScope,
    private val snapshots: ListSnapshotStore? = null,
    private val preferences: HubPreferences? = null,
    /** The hub's pushes: `{"type":"directions"}` (#4352) and a new hello read the direction tree again. */
    events: Flow<ServerEvent> = emptyFlow(),
) : AssistantConversations {
    private var base = AssistantSnapshot()
    private val current = MutableStateFlow(AssistantSnapshot())
    override val assistant = current.asStateFlow()

    private fun publish(snapshot: AssistantSnapshot = base) {
        base = snapshot
        current.value = snapshot.withOptimisticUndelivered(sessions.optimisticUndelivered.value)
    }
    private val currentPins = MutableStateFlow<Set<SessionKey>>(emptySet())
    override val pinned = currentPins.asStateFlow()
    private val lock = Mutex()
    private val creationLock = Mutex()
    private var restoredScope: String? = null
    private val cached = mutableMapOf<String, AssistantSnapshot>()
    private var refreshVersion = 0L
    private val mutationVersions = mutableMapOf<String, Long>()
    private val appliedVersions = mutableMapOf<String, Long>()
    private val activeRefreshes = mutableMapOf<Long, ActiveRefresh>()
    private var archiveIntentVersion = 0L
    private val pendingArchives = mutableMapOf<String, MutableMap<SessionKey, PendingArchive>>()
    private val detailRefreshes = Channel<Unit>(Channel.CONFLATED)

    private data class ActiveRefresh(
        val key: String,
        val done: CompletableDeferred<Unit>,
    )

    private data class PendingArchive(
        val archived: Boolean,
        val token: Long,
        var priorSession: Session? = null,
        val hadPriorEntry: Boolean = false,
        var committed: Boolean = false,
        var assistantConverged: Boolean = false,
        var sessionsConverged: Boolean = false,
        var timeout: Job? = null,
    )

    private data class Request(
        val transport: InboxAssistantTransport,
        val choice: AssistantManagerChoice.Choice,
    ) {
        val manager get() = choice.manager
        val owner get() = choice.shown
        // Preserve the builtin assistant's existing disk snapshot; all other owners have explicit identities.
        val key get() = "${transport.scope}:assistant" + if (owner == ManagerRoster.ASSISTANT_MANAGER) "" else "@$owner"
    }

    private fun request(): Request = Request(
        requireNotNull(connection.current.value) { CoreText.of(Key.PairHubFirst).shown },
        AssistantManagerChoice.current.value,
    )

    private fun selected(request: Request): Boolean = connection.current.value === request.transport &&
        AssistantManagerChoice.current.value == request.choice

    private fun decode(data: JsonObject, request: Request): AssistantSnapshot {
        val main = data.string("main")
        val conversations = data.array("conversations").map { JsonCodec.decodeFromJsonElement<Session>(it) }
            .filterNot { it.deleted }
        (conversations.map { it.sessionId } + main).filter { it.isNotEmpty() }
            .forEach { noteConversation(it, request) }
        return AssistantSnapshot(
            mainSessionOf(data),
            conversations, request.manager, request.owner,
            leaders = directionLeaderCacheOf(data) ?: leadersOf(data),
            directionNames = directionNameCacheOf(data),
            externalDirections = directionExternalCacheOf(data),
            backgroundSupervisor = backgroundSupervisorOf(data),
            recentTaskChats = (data["recent_task_chats"] as? JsonPrimitive)?.booleanOrNull,
            conversationOrder = (data["conversation_order"] as? JsonArray)
                ?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull },
            conversationTagFilters = data["conversation_tag_filters"]?.let {
                JsonCodec.decodeFromJsonElement<ConversationTagFilters>(it)
            } ?: ConversationTagFilters.Unsupported,
            integrationsV2 = data.strictBooleanOrNull("integrations_v2"),
            todosV2 = data.strictBooleanOrNull("todos_v2"),
            timelineHighlights = data.strictBooleanOrNull("timeline_highlights"),
            agentsHighlights = data.strictBooleanOrNull("agents_highlights"),
            visualAnswersDensity = (data["visual_answers_density"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull,
            intelligentUiV1 = data.strictBooleanOrNull("intelligent_ui_v1"),
        )
    }

    /**
     * The direction tree (#4352), the one place the app reads and parses it: the drawer's 常驻 rows, To-dos and Agents
     * all draw this. The hub answers it for the default manager alone; null where it cannot be read (an older hub answers
     * 404), which changes nothing.
     */
    private suspend fun directionTree(request: Request): DirectionTree? {
        if (request.manager != null) return null
        return try {
            directionTreeOf(request.transport.directionsTreeOf(request.manager))
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            null
        }
    }

    /**
     * What the drawer shows: the tree's ids in the hub's order, names and the tree itself where it answers. A hub without
     * the tree (an older one answers 404) keeps [held] and takes the leaders answer's names, which have no counts.
     */
    private suspend fun directionsOf(request: Request, held: LeaderInfo): LeaderInfo {
        directionTree(request)?.let {
            return LeaderInfo(it.ids, it.names, it, it.leaders.mapNotNull { d ->
                d.external?.let { external -> d.id to external }
            }.toMap())
        }
        val leaders = try {
            request.transport.assistantLeadersOf(request.owner)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            return held
        }
        val names = directionNamesOf(leaders)
        // Null ids select the fresh assistant answer's leader order in refresh; held ids are only for a failed read.
        return LeaderInfo(null, names.ifEmpty { held.names }, held.tree, directionExternalOf(leaders))
    }

    private fun noteConversation(id: String, request: Request) {
        AssistantManagerChoice.noteItem(listOf("assistant", "conversations", id), request.choice.shown, request.choice.hubId)
    }

    private suspend fun restore(request: Request) {
        if (!selected(request) || restoredScope == request.key) return
        // The selected page changes before disk or network work, so old conversations cannot stay actionable.
        restoredScope = request.key
        publish(cached[request.key]?.copy(manager = request.manager) ?: AssistantSnapshot(manager = request.manager, managerId = request.owner))
        currentPins.value = preferences?.preferences?.value?.pins?.sessions?.mapNotNull(::sessionPath)?.toSet().orEmpty()
        if (request.key !in cached) {
            try {
                val data = snapshots.restore<JsonObject>(request.key)
                if (data != null && selected(request)) {
                    val snapshot = applyPendingArchives(request.key, decode(data, request))
                    cached[request.key] = snapshot
                    publish(snapshot)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Throwable) {
                Logger.getLogger(RealAssistantRepository::class.java.name).log(
                    Level.WARNING, "Assistant snapshot restore failed; dropping corrupt cache", failure,
                )
                quietly { snapshots?.delete(request.key) }
            }
        }
    }

    init {
        if (preferences != null) scope.launch {
            preferences.preferences.collect { state ->
                currentPins.value = state.pins.sessions.mapNotNull(::sessionPath).toSet()
            }
        }
        // The direction tree changed (a direction made, ended or renamed, a to-do or an Agent: `directions`, #4352): the
        // drawer, To-dos and Agents follow at once, whichever device did it, by reading the tree again; also on a new
        // hello (the socket came back without the transport changing, so no refresh ran).
        scope.launch {
            for (ignored in detailRefreshes) {
                delay(DETAIL_REFRESH_DEBOUNCE_MILLIS)
                detailRefreshes.tryReceive()
                val req = lock.withLock {
                    val transport = connection.current.value ?: return@withLock null
                    val choice = AssistantManagerChoice.current.value
                    val candidate = Request(transport, choice)
                    if (restoredScope != candidate.key || current.value.managerId != candidate.owner) null else candidate
                } ?: continue
                try {
                    refresh(req)
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    Logger.getLogger(RealAssistantRepository::class.java.name).log(
                        Level.WARNING, "Assistant detail refresh failed; the list stands", e,
                    )
                }
            }
        }
        scope.launch {
            events.collect { event ->
                when (event) {
                    DirectionsEvent, is Hello -> {
                        try {
                            applyDirections()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            Logger.getLogger(RealAssistantRepository::class.java.name).log(
                                Level.WARNING, "Directions update failed", e,
                            )
                        }
                        if (event is Hello) detailRefreshes.trySend(Unit)
                    }
                    is SessionRowEvent -> applyCompleteRow(event.session)
                    is SessionsListEvent -> {
                        val needsRefresh = lock.withLock {
                            current.value.conversations.any(::hasTransientDetail)
                        }
                        if (needsRefresh) detailRefreshes.trySend(Unit)
                    }
                    else -> Unit
                }
            }
        }
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            sessions.optimisticUndelivered.collect { optimistic ->
                lock.withLock {
                    current.value = base.withOptimisticUndelivered(optimistic)
                }
            }
        }
        scope.launch {
            var refreshJob: Job? = null
            combine(connection.current, AssistantManagerChoice.current) { transport, choice ->
                transport?.let { Request(it, choice) }
            }.collect { request ->
                refreshJob?.cancel()
                if (request == null) lock.withLock {
                    restoredScope = null
                    clearAllPendingArchives()
                    publish(AssistantSnapshot())
                    currentPins.value = emptySet()
                } else {
                    lock.withLock { restore(request) }
                    refreshJob = launch {
                        // Refresh errors leave the selected manager's cached page available offline.
                        try {
                            refresh(request)
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            Logger.getLogger(RealAssistantRepository::class.java.name).log(
                                Level.WARNING, "Assistant refresh failed; retaining cached conversations", e,
                            )
                        }
                    }
                }
            }
        }
        scope.launch {
            sessions.sessions.collect { updates ->
                val reread = lock.withLock {
                    val transport = connection.current.value ?: return@withLock null
                    val choice = AssistantManagerChoice.current.value
                    val request = Request(transport, choice)
                    if (restoredScope != request.key || base.managerId != request.owner) return@withLock null
                    // A space's chat (health or a domain space, docs/assistant/health.md): never on the assistant's own list.
                    val owned = updates.filter { choice.owns(it.manager) && !it.isSpace }
                    val deletedKeys = owned.filter { it.deleted }.mapTo(HashSet()) { it.key }
                    val activeOwned = owned.filterNot { it.deleted }
                    val byKey = activeOwned.associateBy { it.key }
                    val fences = pendingArchives[request.key]
                    deletedKeys.forEach { fences?.remove(it) }
                    updateSessionsArchiveConvergence(fences, byKey)
                    val before = base
                    val pendingOptimistic = sessions.optimisticUndelivered.value
                    // A summary row (paged lists) leaves the launcher, the permission mode, the compaction and the
                    // other chat details out: they stay as the conversation had them (#5055); its model_pick is its own.
                    var staleTransientDetail = false
                    val appended = activeOwned.mapNotNull { candidate ->
                        if (candidate.assistant != true) return@mapNotNull null
                        val fence = fences?.get(candidate.key)
                        when {
                            fence?.archived == true -> null
                            fence?.archived == false && candidate.archived -> candidate.copy(archived = false)
                            else -> candidate
                        }
                    }
                    val next = before.copy(conversations = (before.conversations
                        .filterNot { it.deleted || it.key in deletedKeys }
                        .map { prior ->
                        val incoming = byKey[prior.key]
                        val rawMerged = incoming?.keepingDetails(prior) ?: prior
                        val fence = fences?.get(prior.key)
                        val merged = if (fence != null && rawMerged.archived != fence.archived) {
                            rawMerged.copy(archived = fence.archived)
                        } else rawMerged
                        if (incoming != null) {
                            val hadTransient = hasTransientDetail(prior) || hasQueuedDetail(prior) || !pendingOptimistic[prior.key].isNullOrEmpty()
                            if (incoming.waiting != null && hadTransient && rawMerged != prior) {
                                staleTransientDetail = true
                            }
                        }
                        merged
                    } + appended).distinctBy { it.key })
                    pruneConvergedArchives(request.key)
                    publish(next)
                    cached[request.key] = base
                    if (staleTransientDetail) detailRefreshes.trySend(Unit)
                    request.takeIf { mayBeNewBackgroundSupervisor(before, owned) }
                }
                // The hub makes the background supervisor on first use (#4927), long after the page was read: which
                // conversation it is comes from `GET /api/v1/assistant` alone, so a new one that may be it is asked about.
                if (reread != null) launch {
                    try {
                        refresh(reread)
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        Logger.getLogger(RealAssistantRepository::class.java.name).log(
                            Level.WARNING, "Assistant refresh for a new conversation failed; the list stands", e,
                        )
                    }
                }
            }
        }
    }

    /**
     * `directions` (#4352): no payload, so the tree is read again. It is the default manager's alone, and not while
     * another manager's page is shown. An id no conversation on the page has (a direction made elsewhere, or one this
     * list has not met) needs the conversations too, so the page refreshes.
     */
    private fun hasQueuedDetail(session: Session): Boolean =
        !session.queued.isNullOrEmpty() || (session.queuedRelayed ?: 0) > 0

    private fun hasTransientDetail(session: Session): Boolean =
        session.compaction?.running == true || !session.undelivered.isNullOrEmpty() ||
            (session.status == "working" && hasQueuedDetail(session))

    private suspend fun applyCompleteRow(row: Session) {
        if (row.waiting != null || row.isSpace) return
        sessions.reconcileUndelivered(listOf(row), sessions.optimisticUndeliveredVersion())
        lock.withLock {
            val transport = connection.current.value ?: return
            val choice = AssistantManagerChoice.current.value
            val request = Request(transport, choice)
            if (restoredScope != request.key || base.managerId != request.owner) return
            if (!choice.owns(row.manager)) return
            val fence = pendingArchives[request.key]?.get(row.key)
            if (fence != null) {
                fence.sessionsConverged = row.archived == fence.archived
            }
            val before = base
            val index = before.conversations.indexOfFirst { it.key == row.key }
            if (row.deleted) {
                pendingArchives[request.key]?.remove(row.key)
                pruneConvergedArchives(request.key)
                if (index < 0) return
                val next = before.copy(conversations = before.conversations.filterNot { it.key == row.key })
                cached[request.key] = next
                publish(next)
                return
            }
            if (index < 0 && (row.assistant != true || fence?.archived == true)) {
                pruneConvergedArchives(request.key)
                return
            }
            val effectiveRow = if (fence != null && row.archived != fence.archived) {
                row.copy(archived = fence.archived)
            } else row
            val updated = if (index >= 0) {
                before.conversations.mapIndexed { i, existing -> if (i == index) effectiveRow else existing }
            } else {
                (before.conversations + effectiveRow).distinctBy { it.key }
            }
            pruneConvergedArchives(request.key)
            if (updated == before.conversations) return
            val next = before.copy(conversations = updated)
            cached[request.key] = next
            publish(next)
        }
    }

    private suspend fun applyDirections() {
        val request = lock.withLock {
            val transport = connection.current.value ?: return
            val choice = AssistantManagerChoice.current.value
            val request = Request(transport, choice)
            if (request.manager != null) return
            if (restoredScope != request.key || current.value.managerId != request.owner) return
            request
        }
        val tree = directionTree(request) ?: return
        val missing = lock.withLock {
            if (!selected(request)) return
            val snapshot = base
            val main = snapshot.mainSession?.sessionId
            val ids = tree.ids.filter { it.isNotEmpty() && it != main }
            val known = snapshot.conversations.mapTo(HashSet()) { it.sessionId }
            val next = snapshot.copy(leaders = ids, directionNames = tree.names, directionTree = tree,
                externalDirections = tree.leaders.mapNotNull { d -> d.external?.let { d.id to it } }.toMap())
            cached[request.key] = next
            publish(next)
            ids.any { it !in known && tree.direction(it)?.external == null }
        }
        if (missing) refresh(request)
    }

    override suspend fun refresh() = refresh(request())

    override suspend fun updateRecentTaskChats(value: Boolean?) {
        recentTaskChatsUpdater()(value)
    }

    override suspend fun recentTaskChatsUpdater(): suspend (Boolean?) -> Unit {
        val request = request()
        return { value ->
            lock.withLock {
                val selected = selected(request)
                val snapshot = if (selected) base else cached[request.key] ?: return@withLock
                val version = ++refreshVersion
                mutationVersions[request.key] = version
                appliedVersions[request.key] = version
                val updated = snapshot.copy(recentTaskChats = value)
                cached[request.key] = updated
                if (selected) publish(updated)
            }
        }
    }

    override suspend fun updateConversationOrder(value: List<String>?) {
        conversationOrderUpdater()(value)
    }

    override suspend fun conversationOrderUpdater(): suspend (List<String>?) -> Unit {
        val request = request()
        return { value ->
            lock.withLock {
                val selected = selected(request)
                val snapshot = if (selected) base else cached[request.key] ?: return@withLock
                val version = ++refreshVersion
                mutationVersions[request.key] = version
                appliedVersions[request.key] = version
                val updated = snapshot.copy(conversationOrder = value)
                cached[request.key] = updated
                if (selected) publish(updated)
            }
        }
    }

    override suspend fun updateConversationTagFilters(value: ConversationTagFilters) {
        conversationTagFiltersUpdater()(value)
    }

    override suspend fun conversationTagFiltersUpdater(): suspend (ConversationTagFilters) -> Unit {
        val request = request()
        return { value ->
            lock.withLock {
                val selected = selected(request)
                val snapshot = if (selected) base else cached[request.key] ?: return@withLock
                val version = ++refreshVersion
                mutationVersions[request.key] = version
                appliedVersions[request.key] = version
                val updated = snapshot.copy(conversationTagFilters = value)
                cached[request.key] = updated
                if (selected) publish(updated)
            }
        }
    }

    override suspend fun applyAssistantConfig(owner: String, config: AssistantConfig) {
        val targetOwner = config.manager?.takeIf(String::isNotBlank)
            ?: owner.ifBlank { ManagerRoster.ASSISTANT_MANAGER }
        val transport = connection.current.value ?: return
        val key = "${transport.scope}:assistant" + if (targetOwner == ManagerRoster.ASSISTANT_MANAGER) "" else "@$targetOwner"
        lock.withLock {
            val currentChoice = AssistantManagerChoice.current.value
            val isSelected = connection.current.value === transport && currentChoice.shown == targetOwner
            val snapshot = if (isSelected) base else cached[key] ?: return@withLock
            val updated = snapshot.copy(
                integrationsV2 = config.integrationsV2,
                todosV2 = config.todosV2,
                timelineHighlights = config.timelineHighlights,
                agentsHighlights = config.agentsHighlights,
                visualAnswersDensity = config.visualAnswersDensity ?: snapshot.visualAnswersDensity,
                intelligentUiV1 = config.intelligentUiV1 ?: snapshot.intelligentUiV1,
            )
            cached[key] = updated
            val version = ++refreshVersion
            mutationVersions[key] = version
            appliedVersions[key] = version
            if (isSelected) {
                publish(updated)
            }
        }
    }

    override suspend fun beginConversationArchive(session: SessionKey, archived: Boolean): suspend (Boolean) -> Unit {
        val transport = connection.current.value ?: return {}
        val request = Request(transport, AssistantManagerChoice.current.value)
        val token = lock.withLock {
            val scopeMap = pendingArchives.getOrPut(request.key) { mutableMapOf() }
            val previous = scopeMap.remove(session)
            previous?.timeout?.cancel()
            val currentSnap = if (selected(request)) base else cached[request.key]
            val existing = currentSnap?.conversations?.firstOrNull { it.key == session }
            val hadPrior = if (previous != null && !previous.committed) previous.hadPriorEntry else existing != null
            val prior = if (previous != null && !previous.committed) previous.priorSession else existing
            val nextToken = ++archiveIntentVersion
            val entry = PendingArchive(
                archived = archived,
                token = nextToken,
                priorSession = prior,
                hadPriorEntry = hadPrior,
            )
            entry.timeout = launchArchiveTimeout(request.key, session, nextToken, UNCOMMITTED_ARCHIVE_TIMEOUT_MILLIS)
            scopeMap[session] = entry
            if (currentSnap != null) {
                val fenced = applyPendingArchives(request.key, currentSnap)
                if (fenced != currentSnap) {
                    cached[request.key] = fenced
                    if (selected(request)) publish(fenced)
                }
            }
            nextToken
        }
        return { succeeded ->
            lock.withLock {
                val scopeMap = pendingArchives[request.key] ?: return@withLock
                val entry = scopeMap[session] ?: return@withLock
                if (entry.token != token) return@withLock
                if (!succeeded) {
                    entry.timeout?.cancel()
                    scopeMap.remove(session)
                    if (scopeMap.isEmpty()) pendingArchives.remove(request.key)
                    val currentSnap = if (selected(request)) base else cached[request.key]
                    if (currentSnap != null) {
                        val restored = applyPendingArchives(request.key, rollbackArchiveEntry(currentSnap, session, entry))
                        cached[request.key] = restored
                        if (selected(request)) publish(restored)
                    }
                } else {
                    entry.committed = true
                    entry.timeout?.cancel()
                    entry.timeout = launchArchiveTimeout(request.key, session, token, PENDING_ARCHIVE_TIMEOUT_MILLIS)
                    pruneConvergedArchives(request.key)
                }
            }
        }
    }

    private fun launchArchiveTimeout(scopeKey: String, session: SessionKey, token: Long, timeoutMillis: Long): Job = scope.launch {
        delay(timeoutMillis)
        lock.withLock {
            val scopeMap = pendingArchives[scopeKey] ?: return@withLock
            if (scopeMap[session]?.token == token) {
                scopeMap.remove(session)
                if (scopeMap.isEmpty()) pendingArchives.remove(scopeKey)
            }
        }
    }

    private fun clearAllPendingArchives() {
        pendingArchives.values.forEach { scopeMap ->
            scopeMap.values.forEach { it.timeout?.cancel() }
        }
        pendingArchives.clear()
    }

    private fun updateAssistantArchiveConvergence(scopeKey: String, rawConversations: List<Session>) {
        val scopeMap = pendingArchives[scopeKey] ?: return
        scopeMap.forEach { (key, entry) ->
            if (!entry.archived && entry.priorSession == null) {
                entry.priorSession = rawConversations.firstOrNull { it.key == key }
            }
            entry.assistantConverged = if (entry.archived) {
                rawConversations.none { it.key == key && !it.archived }
            } else {
                rawConversations.any { it.key == key && !it.archived }
            }
        }
    }

    private fun updateSessionsArchiveConvergence(fences: Map<SessionKey, PendingArchive>?, byKey: Map<SessionKey, Session>) {
        if (fences.isNullOrEmpty()) return
        fences.forEach { (key, entry) ->
            val incoming = byKey[key]
            if (entry.archived) {
                when {
                    incoming != null && incoming.archived -> entry.sessionsConverged = true
                    incoming == null && entry.committed -> entry.sessionsConverged = true
                    incoming != null && !incoming.archived -> entry.sessionsConverged = false
                }
            } else {
                when {
                    incoming != null && !incoming.archived -> entry.sessionsConverged = true
                    incoming != null && incoming.archived -> entry.sessionsConverged = false
                }
            }
        }
    }

    private fun pruneConvergedArchives(scopeKey: String) {
        val scopeMap = pendingArchives[scopeKey] ?: return
        val iterator = scopeMap.entries.iterator()
        while (iterator.hasNext()) {
            val (_, entry) = iterator.next()
            if (entry.committed && entry.assistantConverged && entry.sessionsConverged) {
                entry.timeout?.cancel()
                iterator.remove()
            }
        }
        if (scopeMap.isEmpty()) pendingArchives.remove(scopeKey)
    }

    private fun applyPendingArchives(scopeKey: String, snapshot: AssistantSnapshot): AssistantSnapshot {
        val scopeMap = pendingArchives[scopeKey]
        if (scopeMap.isNullOrEmpty()) return snapshot
        var updated = snapshot.conversations.map { session ->
            val fence = scopeMap[session.key]
            if (fence != null && session.archived != fence.archived) session.copy(archived = fence.archived) else session
        }
        val missingUnarchived = scopeMap.mapNotNull { (key, fence) ->
            val prior = fence.priorSession
            if (!fence.archived && updated.none { it.key == key } && prior != null) {
                prior.copy(archived = false)
            } else null
        }
        if (missingUnarchived.isNotEmpty()) {
            updated = (missingUnarchived + updated).distinctBy { it.key }
        }
        return if (updated == snapshot.conversations) snapshot else snapshot.copy(conversations = updated)
    }

    private fun rollbackArchiveEntry(snapshot: AssistantSnapshot, session: SessionKey, entry: PendingArchive): AssistantSnapshot {
        val prior = entry.priorSession
        val updated = if (entry.hadPriorEntry && prior != null) {
            val index = snapshot.conversations.indexOfFirst { it.key == session }
            if (index >= 0) {
                snapshot.conversations.mapIndexed { i, item ->
                    if (i == index) item.copy(archived = prior.archived) else item
                }
            } else {
                (listOf(prior) + snapshot.conversations).distinctBy { it.key }
            }
        } else {
            snapshot.conversations.filterNot { it.key == session }
        }
        return if (updated == snapshot.conversations) snapshot else snapshot.copy(conversations = updated)
    }

    private suspend fun refresh(request: Request) {
        val done = CompletableDeferred<Unit>()
        val version = lock.withLock {
            if (!selected(request)) return
            restore(request)
            val next = ++refreshVersion
            activeRefreshes[next] = ActiveRefresh(request.key, done)
            next
        }
        try {
            val optimisticBefore = sessions.optimisticUndeliveredVersion()
            // Network calls never hold the page/cache mutex: a slow manager cannot block switching away.
            val data = request.transport.assistantOf(request.owner)
            // The tree is read on every refresh and after a reconnect: a direction's open tasks change without the
            // leaders changing, and the tree is also where the order and names come from (#4352).
            val fresh = decode(data, request)
            val held = current.value.takeIf { it.managerId == request.owner }
            val info = directionsOf(request, held?.let {
                LeaderInfo(it.leaders, it.directionNames, it.directionTree, it.externalDirections)
            } ?: LeaderInfo.EMPTY)
            val pins = if (preferences != null) preferences.preferences.value.pins.sessions.mapNotNull(::sessionPath).toSet()
                else request.transport.pins().array("sessions").mapNotNull { (it as? JsonPrimitive)?.contentOrNull?.let(::sessionPath) }.toSet()
            sessions.reconcileUndelivered(fresh.conversations, optimisticBefore)
            while (true) {
                val waitFor = lock.withLock {
                    activeRefreshes.remove(version)?.done?.complete(Unit)
                    val mutatedAt = mutationVersions[request.key] ?: 0L
                    val appliedAt = appliedVersions[request.key] ?: 0L
                    if (!selected(request)) return
                    if (mutatedAt > version || appliedAt > version) {
                        val floor = maxOf(version, mutatedAt, appliedAt)
                        val newer = activeRefreshes.entries
                            .filter { it.key > floor && it.value.key == request.key }
                            .maxByOrNull { it.key }?.value?.done
                        if (newer == null) return
                        newer
                    } else {
                        val newer = activeRefreshes.entries
                            .filter { it.key > version && it.value.key == request.key }
                            .maxByOrNull { it.key }?.value?.done
                        if (newer != null) {
                            newer
                        } else {
                            updateAssistantArchiveConvergence(request.key, fresh.conversations)
                            val rawSnapshot = fresh.copy(
                                leaders = info.ids ?: fresh.leaders,
                                directionNames = info.names,
                                directionTree = info.tree,
                                externalDirections = info.external,
                            )
                            val snapshot = applyPendingArchives(request.key, rawSnapshot)
                            pruneConvergedArchives(request.key)
                            appliedVersions[request.key] = maxOf(appliedAt, version)
                            cached[request.key] = snapshot
                            publish(snapshot)
                            currentPins.value = pins
                            snapshots.save(request.key, withDirectionCache(data, snapshot, snapshot.conversations != fresh.conversations))
                            return
                        }
                    }
                }
                waitFor.await()
            }
        } finally {
            lock.withLock {
                activeRefreshes.remove(version)?.done?.complete(Unit)
            }
        }
    }

    override suspend fun startConversation(): SessionKey = start(null, null)

    override suspend fun startConversation(launcher: String): SessionKey = start(persona.core.contracts.ModelPick(launcher), null)

    override suspend fun startConversation(pick: persona.core.contracts.ModelPick): SessionKey = start(pick, null)

    override suspend fun startConversation(pick: persona.core.contracts.ModelPick, serviceTier: String?): SessionKey =
        start(pick, serviceTier?.takeIf(String::isNotBlank))

    override suspend fun mainConversationOrNull(manager: String): SessionKey? {
        val held = current.value
        if (held.managerId == manager) return held.mainSession
        val captured = request()
        val named = captured.copy(choice = captured.choice.copy(
            manager = manager.takeUnless { it == captured.choice.defaultId },
        ))
        val config = named.transport.assistantOf(named.manager)
        check(connection.current.value === named.transport) { CoreText.of(Key.ConnectionSwitched).shown }
        return mainSessionOf(config)?.also { noteConversation(it.sessionId, named) }
    }

    override suspend fun mainConversationOf(manager: String): SessionKey {
        val captured = request()
        val request = captured.copy(choice = captured.choice.copy(
            manager = manager.takeUnless { it == captured.choice.defaultId },
        ))
        return creationLock.withLock {
            val config = request.transport.assistantOf(manager)
            check(connection.current.value === request.transport) { CoreText.of(Key.ConnectionSwitched).shown }
            mainSessionOf(config)?.let { main ->
                noteConversation(main.sessionId, request)
                return@withLock main
            }
            create(request, true, null, config)
        }
    }

    override suspend fun spaceConversations(space: String): List<Session> {
        val transport = requireNotNull(connection.current.value) { CoreText.of(Key.PairHubFirst).shown }
        val data = transport.assistantIn(space)
        check(connection.current.value === transport) { CoreText.of(Key.ConnectionSwitched).shown }
        return spaceConversationsOf(data, space)
    }

    override suspend fun startConversationIn(space: String): SessionKey {
        val transport = requireNotNull(connection.current.value) { CoreText.of(Key.PairHubFirst).shown }
        val result = transport.createConversationIn(space)
        val session = JsonCodec.decodeFromJsonElement<Session>(result.getValue("session"))
        check(connection.current.value === transport) { CoreText.of(Key.ConnectionSwitched).shown }
        return session.key
    }

    private suspend fun start(pick: persona.core.contracts.ModelPick?, serviceTier: String? = null): SessionKey {
        // Capture identity before waiting behind another creation.
        val request = request()
        return creationLock.withLock {
            val config = request.transport.assistantOf(request.owner)
            check(connection.current.value === request.transport) { CoreText.of(Key.ConnectionSwitched).shown }
            create(request, config.string("main").isEmpty(), pick, config, serviceTier)
        }
    }

    private suspend fun create(
        request: Request,
        isMain: Boolean,
        pick: persona.core.contracts.ModelPick?,
        config: JsonObject,
        serviceTier: String? = null,
    ): SessionKey {
        // A model, effort, or start service_tier goes with the launcher pick; a launcher alone as before.
        val cleanTier = serviceTier?.takeIf(String::isNotBlank)
        val result = if (pick != null && (pick.model != null || pick.effort != null || cleanTier != null)) {
            request.transport.createConversationOf(request.owner, isMain, pick, cleanTier)
        } else {
            request.transport.createConversationOf(request.owner, isMain, pick?.launcher)
        }
        val session = JsonCodec.decodeFromJsonElement<Session>(result.getValue("session"))
        check(connection.current.value === request.transport) { CoreText.of(Key.ConnectionSwitched).shown }
        noteConversation(session.sessionId, request)
        lock.withLock {
            val previous = cached[request.key]?.copy(manager = request.manager) ?: decode(config, request)
            val snapshot = applyPendingArchives(request.key, previous.copy(
                mainSession = if (isMain) session.key else previous.mainSession,
                conversations = (listOf(session) + previous.conversations).distinctBy { it.key },
            ))
            cached[request.key] = snapshot
            val version = ++refreshVersion
            mutationVersions[request.key] = version
            appliedVersions[request.key] = version
            if (selected(request)) {
                publish(snapshot)
            }
            snapshots.save(request.key, withDirectionCache(buildJsonObject {
                put("machine_id", snapshot.mainSession?.machineId ?: session.machineId)
                put("main", snapshot.mainSession?.sessionId.orEmpty())
                put("conversations", JsonArray(snapshot.conversations.map { JsonCodec.encodeToJsonElement(it) }))
                snapshot.backgroundSupervisor?.let { put("background_supervisor", it) }
                snapshot.integrationsV2?.let { put("integrations_v2", it) }
                snapshot.todosV2?.let { put("todos_v2", it) }
                snapshot.timelineHighlights?.let { put("timeline_highlights", it) }
                snapshot.agentsHighlights?.let { put("agents_highlights", it) }
            }, snapshot))
        }
        return session.key
    }

    companion object {
        private const val DETAIL_REFRESH_DEBOUNCE_MILLIS = 250L
        internal const val PENDING_ARCHIVE_TIMEOUT_MILLIS = 15_000L
        private const val UNCOMMITTED_ARCHIVE_TIMEOUT_MILLIS = 60_000L
    }
}

private fun AssistantSnapshot.withOptimisticUndelivered(
    optimistic: Map<SessionKey, List<HeldAgentMessage>>,
): AssistantSnapshot {
    if (optimistic.isEmpty() || conversations.isEmpty()) return this
    var changed = false
    val updated = conversations.map { conversation ->
        val pending = optimistic[conversation.key]
        if (pending.isNullOrEmpty()) conversation
        else {
            val merged = mergeUndeliveredMessages(conversation.undelivered, pending)
            if (merged == conversation.undelivered) conversation
            else {
                changed = true
                conversation.copy(undelivered = merged)
            }
        }
    }
    return if (changed) copy(conversations = updated) else this
}

/**
 * The main conversation of `GET /api/v1/assistant`: `main` on the computer Main is routed to (`main_machine_id`, set when
 * Main runs on a computer other than the default one), else on the default computer (`machine_id`; also what a hub
 * without `main_machine_id` sends). The web and iOS clients read it the same way (#19434).
 */
internal fun mainSessionOf(data: JsonObject): SessionKey? {
    val machine = data.string("main_machine_id").ifEmpty { data.string("machine_id") }
    val main = data.string("main")
    return if (machine.isNotEmpty() && main.isNotEmpty()) SessionKey(machine, main) else null
}

/**
 * A space's chats from `GET /api/v1/assistant?space=` (docs/assistant/health.md): each named for [space] and its machine
 * even where the hub leaves them out (the list's `machine_id`, as iOS does).
 */
internal fun spaceConversationsOf(data: JsonObject, space: String): List<Session> {
    val machine = data.string("machine_id")
    return data.array("conversations").map { JsonCodec.decodeFromJsonElement<Session>(it) }
        .filterNot { it.deleted }
        .map {
        it.copy(space = it.space ?: space, machineId = it.machineId.ifEmpty { machine })
    }
}

/** `assistant.leaders`: the leader conversations' ids in the hub's order, never the main one. */
internal fun leadersOf(data: JsonObject): List<String> {
    val main = data.string("main")
    return data.array("leaders").mapNotNull { (it as? JsonPrimitive)?.contentOrNull?.takeIf { id -> id.isNotEmpty() && id != main } }
}

/**
 * `background_supervisor` of `GET /api/v1/assistant` (#4927): the built-in background supervisor's conversation id, null
 * until the hub has made it and from a hub without it. Never the main conversation's.
 */
internal fun backgroundSupervisorOf(data: JsonObject): String? =
    data.string("background_supervisor").takeIf { it.isNotEmpty() && it != data.string("main") }

/**
 * Whether [updates] bring a conversation that may be the hub's background supervisor and that [before] does not name as
 * it: an assistant conversation the hub opened itself with no task behind it (`origin: "task"`, no `origin_ref`,
 * docs/assistant/unified-entry.md "Background supervisor"), either new to the list or just retitled. The hub starts the
 * conversation first, then records it as the background supervisor, then titles it, so the retitling is the update
 * after which `GET /api/v1/assistant` is sure to name it.
 */
internal fun mayBeNewBackgroundSupervisor(before: AssistantSnapshot, updates: List<Session>): Boolean {
    val listed = before.conversations.associateBy { it.key }
    return updates.any {
        it.assistant == true && it.sessionId != before.backgroundSupervisor &&
            it.origin == "task" && it.originRef.isNullOrBlank() &&
            listed[it.key].let { known -> known == null || known.title != it.title }
    }
}

private const val DIRECTION_CACHE = "_persona_direction_cache"

/** The drawer's direction metadata inside the existing assistant snapshot; absent from older cache files and wire answers. */
private fun withDirectionCache(
    data: JsonObject,
    snapshot: AssistantSnapshot,
    rewriteConversations: Boolean = false,
): JsonObject = buildJsonObject {
    data.forEach { (key, value) ->
        if (!rewriteConversations || key != "conversations") put(key, value)
    }
    if (rewriteConversations) {
        put("conversations", JsonArray(snapshot.conversations.map { JsonCodec.encodeToJsonElement(it) }))
    }
    put(DIRECTION_CACHE, buildJsonObject {
        put("order", JsonArray(snapshot.leaders.map(::JsonPrimitive)))
        put("names", buildJsonObject { snapshot.directionNames.forEach { (id, name) -> put(id, name) } })
        put("external", JsonArray(snapshot.externalDirections.map { (id, external) -> buildJsonObject {
            put("id", id)
            put("machine_id", external.machineId)
            put("session_id", external.sessionId)
        } }))
    })
}

internal fun directionLeaderCacheOf(data: JsonObject): List<String>? =
    data.obj(DIRECTION_CACHE)?.array("order")?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
        ?.filter { it.isNotEmpty() }

internal fun directionNameCacheOf(data: JsonObject): Map<String, String> =
    data.obj(DIRECTION_CACHE)?.obj("names")?.mapNotNull { (id, name) ->
        (name as? JsonPrimitive)?.contentOrNull?.let { id to it }
    }?.toMap().orEmpty()

internal fun directionExternalCacheOf(data: JsonObject): Map<String, ExternalDirection> =
    data.obj(DIRECTION_CACHE)?.array("external")?.mapNotNull { item ->
        (item as? JsonObject)?.let { external ->
            external.string("id").takeIf { it.isNotEmpty() }?.let { id ->
                id to ExternalDirection(external.string("machine_id"), external.string("session_id"))
            }
        }
    }?.toMap().orEmpty()

/** `GET /api/v1/assistant/leaders`'s names by leader conversation id: current directions with a name only. */
internal fun directionNamesOf(data: JsonObject): Map<String, String> = data.array("leaders").mapNotNull { it as? JsonObject }
    .filter { (it["ended"] as? JsonPrimitive)?.booleanOrNull != true }
    .mapNotNull { l -> l.string("id").takeIf { it.isNotEmpty() }?.let { id -> l.string("name").trim().takeIf { it.isNotEmpty() }?.let { id to it } } }
    .toMap()

/** The leaders fallback's explicit outside directions. Blank names and incomplete targets remain visible. */
internal fun directionExternalOf(data: JsonObject): Map<String, ExternalDirection> =
    data.array("leaders").mapNotNull { it as? JsonObject }
        .filter { (it["ended"] as? JsonPrimitive)?.booleanOrNull != true && it.flag("external") }
        .mapNotNull { leader -> leader.string("id").takeIf { it.isNotEmpty() }?.let { id ->
            id to ExternalDirection(leader.string("machine_id"), leader.string("session_id"))
        } }
        .toMap()

/**
 * `GET /api/v1/assistant/directions/tree` (#4352) as the app keeps it; null without `directions` (an older hub's empty
 * answer). Directions, tasks and agents without an id are left out, except the secretary group: its id is the main
 * conversation's, which is empty on a hub that has none yet, and it must still carry its tasks.
 */
internal fun directionTreeOf(data: JsonObject): DirectionTree? {
    val directions = data["directions"] as? JsonArray ?: return null
    return DirectionTree(directions.mapNotNull { (it as? JsonObject)?.let(::directionOf) })
}

private fun directionOf(data: JsonObject): Direction? {
    val secretary = data.flag("secretary")
    val id = data.string("id")
    if (id.isEmpty() && !secretary) return null
    val counts = data.obj("counts")
    fun count(key: String) = counts?.number(key)?.toInt()?.coerceAtLeast(0) ?: 0
    return Direction(id, data.string("name").trim(), secretary,
        DirectionCounts(count("working"), count("needs_you"), count("stuck"), count("review"), count("planned")),
        data.array("tasks").mapNotNull { task ->
            (task as? JsonObject)?.let { t ->
                t.string("id").takeIf { it.isNotEmpty() }?.let { taskId ->
                    DirectionTask(taskId, t.string("title"), DirectionTaskState.of(t.string("state")),
                        t.array("agents").mapNotNull { (it as? JsonObject)?.let(::directionAgentOf) })
                }
            }
        },
        // #6626: the hub's; a hub without it (it always sends it, false too) spins on a working task, as before
        running = (data["running"] as? JsonPrimitive)?.booleanOrNull ?: (count("working") > 0),
        external = if (!secretary && data.flag("external"))
            ExternalDirection(data.string("machine_id"), data.string("session_id")) else null)
}

private fun directionAgentOf(data: JsonObject): DirectionAgent? {
    val machine = data.string("machine_id")
    val session = data.string("session_id")
    if (machine.isEmpty() || session.isEmpty()) return null
    return DirectionAgent(machine, session, data.string("title"), data.string("agent"), data.string("state"),
        data.array("children").mapNotNull { (it as? JsonObject)?.let(::directionAgentOf) })
}

/**
 * The directions to show: their ids in the hub's order (null: not read, keep the ones we have), their names and the tree
 * they came from (`GET /api/v1/assistant/directions/tree`, or the leaders answer's names alone, which have no tree).
 */
private data class LeaderInfo(
    val ids: List<String>? = null, val names: Map<String, String> = emptyMap(),
    val tree: DirectionTree? = null, val external: Map<String, ExternalDirection> = emptyMap(),
) {
    companion object { val EMPTY = LeaderInfo() }
}

internal fun JsonObject.string(key: String): String = (this[key] as? JsonPrimitive)?.contentOrNull.orEmpty()
internal fun JsonObject.optional(key: String): String? = string(key).takeIf { it.isNotEmpty() }
internal fun JsonObject.array(key: String): JsonArray = this[key] as? JsonArray ?: JsonArray(emptyList())
internal fun JsonObject.obj(key: String): JsonObject? = this[key] as? JsonObject
internal fun JsonObject.flag(key: String): Boolean = (this[key] as? JsonPrimitive)?.booleanOrNull == true
internal fun JsonObject.strictBooleanOrNull(key: String): Boolean? =
    (this[key] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull
internal fun JsonObject.number(key: String): Long? = (this[key] as? JsonPrimitive)?.longOrNull

private fun sessionPath(path: String): SessionKey? = path.split('/', limit = 2).let {
    if (it.size == 2) SessionKey(it[0], it[1]) else null
}
