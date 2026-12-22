package persona.core.domain.tasks

import java.time.ZoneId
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.parseTime
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxTier
import persona.core.domain.sort.AgentPreferences

/** Time-of-day greeting bucket matching `web/src/views/Home.tsx` (`greeting(now)`). */
enum class OverviewGreetingBucket { LateNight, Morning, Noon, Afternoon, Evening }

fun overviewGreetingBucket(hourOfDay: Int): OverviewGreetingBucket = when {
    hourOfDay < 5 -> OverviewGreetingBucket.LateNight
    hourOfDay < 11 -> OverviewGreetingBucket.Morning
    hourOfDay < 13 -> OverviewGreetingBucket.Noon
    hourOfDay < 18 -> OverviewGreetingBucket.Afternoon
    else -> OverviewGreetingBucket.Evening
}

/**
 * One open cross-direction to-do decision waiting on the owner in Overview's Needs You section
 * (`web/src/lib/home-needs-you.ts`, `web/src/views/OverviewNeedsYouDecisions.tsx`).
 */
data class OverviewDecisionItem(
    val todo: Todo,
    val directionName: String?,
    val detail: String,
    val askedAt: String?,
    val options: List<TodoDecisionOption>,
    val recommend: String?,
    val canQuickPick: Boolean,
    val waitingSinceMs: Long,
)

/** One item in Overview's Unread section: unread agent session, FYI/unread inbox item, or unseen just-finished to-do. */
sealed interface OverviewUnreadItem {
    val key: String
    val sortTimeMs: Long

    data class Agent(
        val session: Session,
        val machineName: String?,
        val unreadSides: Int,
        override val sortTimeMs: Long,
    ) : OverviewUnreadItem {
        override val key: String get() = "unread-agent:${session.key.path}"
    }

    data class Inbox(
        val item: InboxItem,
        val lark: Boolean,
        override val sortTimeMs: Long,
    ) : OverviewUnreadItem {
        override val key: String get() = "unread-inbox:${item.id}"
    }

    data class TodoFinished(
        val todo: Todo,
        override val sortTimeMs: Long,
    ) : OverviewUnreadItem {
        override val key: String get() = "unread-todo:${todo.id}"
    }
}

/** One item in Overview's Active section: a running agent session or an in-progress to-do. */
sealed interface OverviewActiveItem {
    val key: String
    val sortTimeMs: Long

    data class Agent(
        val session: Session,
        val machineName: String?,
        override val sortTimeMs: Long,
    ) : OverviewActiveItem {
        override val key: String get() = "active-agent:${session.key.path}"
    }

    data class TodoActive(
        val todo: Todo,
        val stepsDone: Int,
        val stepsTotal: Int,
        val agentKey: SessionKey?,
        val agentTitle: String?,
        val status: TriageStatus,
        override val sortTimeMs: Long,
    ) : OverviewActiveItem {
        override val key: String get() = "active-todo:${todo.id}"
    }
}

/** Pure inbox input for Overview aggregation (mirrors `NeedsYouMessage` without pulling UI classes into core:domain). */
data class OverviewInboxSource(
    val item: InboxItem,
    val lark: Boolean,
    val working: Boolean = false,
)

/** Aggregated real-time data snapshot for Android's global Overview Home. */
data class OverviewSnapshot(
    val decisions: List<OverviewDecisionItem> = emptyList(),
    val unread: List<OverviewUnreadItem> = emptyList(),
    val active: List<OverviewActiveItem> = emptyList(),
)

private fun epochMs(iso: String?): Long = parseTime(iso)?.toEpochMilli() ?: 0L

/**
 * Whether [todo]'s open decision requires opening its full detail review instead of quick-picking on Overview
 * (mirrors `requiresDetailReview` in `web/src/views/OverviewNeedsYouDecisions.tsx`).
 */
fun requiresDecisionDetailReview(todo: Todo): Boolean {
    val ask = todo.openAsk ?: return true
    val openRisk = todo.view?.asks?.any { it.risk == "open" } == true
    return openRisk || ask.hasFindingDrop ||
        ask.whyOwner == "irreversible" ||
        ask.whyOwner == "visible_to_others"
}

/**
 * Selects open cross-direction to-do decisions waiting on the owner, longest waiting first
 * (mirrors `homeNeedsYouDecisions` in `web/src/lib/home-needs-you.ts`).
 */
fun overviewNeedsYouDecisions(
    todos: List<Todo>,
    directionNames: Map<String, String> = emptyMap(),
    conversationTitles: Map<String, String> = emptyMap(),
): List<OverviewDecisionItem> {
    fun waitingSince(todo: Todo): Long =
        epochMs(todo.openAsk?.askedAt?.takeIf { it.isNotBlank() }
            ?: todo.supervision?.latestReview?.at?.takeIf { it.isNotBlank() }
            ?: todo.updatedAt
            ?: todo.createdAt)

    return todos
        .asSequence()
        .filter { todo ->
            if (todo.isDone || todo.isCancelled || todo.decisionDismissed()) return@filter false
            val ask = todo.openAsk
            if (ask?.forBriefing == true) return@filter false
            val ok = todo.reviewState == "needs_user" || ask?.outcome == "decide" || ask?.outcome == "cannot"
            val view = todo.view
            if (view != null) {
                view.section == TodoListSection.NeedsYou &&
                    view.reason != TodoReason.AgentAsks &&
                    (ok || view.reason == TodoReason.OwnerDecides)
            } else {
                ok
            }
        }
        .map { todo ->
            val ask = todo.openAsk
            val review = todo.supervision?.latestReview
            val directionId = todo.supervision?.supervisor?.trim()?.takeIf { it.isNotEmpty() }
                ?: todo.origin?.trim()?.takeIf { it.isNotEmpty() }
            val directionName = directionId?.let { id ->
                directionNames[id]?.trim()?.takeIf { it.isNotEmpty() }
                    ?: conversationTitles[id]?.trim()?.takeIf { it.isNotEmpty() }
            }
            val detail = ask?.question?.trim()?.takeIf { it.isNotEmpty() }
                ?: ask?.verdict?.trim()?.takeIf { it.isNotEmpty() }
                ?: review?.note?.trim()?.takeIf { it.isNotEmpty() }
                ?: ""
            val options = ask?.options.orEmpty().filter { it.label.isNotBlank() }
            val canQuickPick = ask != null &&
                ask.askedAt.isNotBlank() &&
                options.isNotEmpty() &&
                !requiresDecisionDetailReview(todo)
            OverviewDecisionItem(
                todo = todo,
                directionName = directionName,
                detail = detail,
                askedAt = ask?.askedAt?.takeIf { it.isNotBlank() },
                options = options,
                recommend = ask?.recommend?.trim()?.takeIf { it.isNotEmpty() },
                canQuickPick = canQuickPick,
                waitingSinceMs = waitingSince(todo),
            )
        }
        .sortedWith(compareBy<OverviewDecisionItem>({ it.waitingSinceMs }, { it.todo.id }))
        .toList()
}

/**
 * Builds the global Overview aggregation across Needs You decisions, Unread signals, and Active work.
 * Caller supplies current-assistant-scoped [todos], [sessions], [inboxItems], and [pendingCards].
 */
fun buildOverviewSnapshot(
    todos: List<Todo>,
    sessions: List<Session>,
    inboxItems: List<OverviewInboxSource>,
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    mutes: AgentPreferences = AgentPreferences(),
    machineNames: Map<String, String> = emptyMap(),
    directionNames: Map<String, String> = emptyMap(),
    conversationTitles: Map<String, String> = emptyMap(),
    nowMs: Long = System.currentTimeMillis(),
    zone: ZoneId = ZoneId.systemDefault(),
): OverviewSnapshot {
    val byKey = sessions.associateBy { it.key }
    val lookup: (SessionKey) -> Session? = byKey::get

    val decisions = overviewNeedsYouDecisions(
        todos = todos,
        directionNames = directionNames,
        conversationTitles = conversationTitles,
    )

    fun isVisibleUnmutedAgent(session: Session): Boolean {
        if (session.assistant || session.hiddenByDirectory || session.quiet) return false
        val spaceKey = session.spaceName?.takeIf { it.isNotBlank() }?.let { "${session.machineId}/$it" }
        return !mutes.mutes(session.key.path, spaceKey)
    }

    val unreadAgents = sessions
        .asSequence()
        .filter { session ->
            isVisibleUnmutedAgent(session) &&
                (session.agentState == AgentState.Unread || (session.children?.sidesUnread ?: 0) > 0)
        }
        .map { session ->
            val at = maxOf(epochMs(session.updatedAt), epochMs(session.stateSince))
            OverviewUnreadItem.Agent(
                session = session,
                machineName = machineNames[session.machineId],
                unreadSides = session.children?.sidesUnread ?: 0,
                sortTimeMs = at,
            )
        }
        .toList()

    val unreadInbox = inboxItems
        .asSequence()
        .filter { src ->
            !src.item.isDone &&
                !src.working &&
                !src.item.needsYou &&
                src.item.section == InboxTier.Fyi.wire
        }
        .distinctBy { it.item.id }
        .map { src ->
            OverviewUnreadItem.Inbox(
                item = src.item,
                lark = src.lark,
                sortTimeMs = epochMs(src.item.updatedAt),
            )
        }
        .toList()

    val unreadTodos = todos
        .asSequence()
        .filter { !it.quiet && !it.isCancelled }
        .mapNotNull { todo ->
            val triage = todo.triage(lookup, nowMs, zone = zone, pendingCards = pendingCards)
            if (todo.showsJustFinished(triage, nowMs)) {
                OverviewUnreadItem.TodoFinished(
                    todo = todo,
                    sortTimeMs = todo.finishedAt(triage),
                )
            } else {
                null
            }
        }
        .toList()

    val unread = (unreadAgents + unreadTodos + unreadInbox)
        .sortedWith(compareByDescending<OverviewUnreadItem> { it.sortTimeMs }.thenBy { it.key })

    val activeAgents = sessions
        .asSequence()
        .filter { session -> isVisibleUnmutedAgent(session) && session.agentState == AgentState.Working }
        .map { session ->
            OverviewActiveItem.Agent(
                session = session,
                machineName = machineNames[session.machineId],
                sortTimeMs = maxOf(epochMs(session.updatedAt), epochMs(session.stateSince)),
            )
        }
        .toList()

    val activeTodos = todos
        .asSequence()
        .filter { !it.isDone && !it.isCancelled && !it.quiet }
        .mapNotNull { todo ->
            val triage = todo.triage(lookup, nowMs, zone = zone, pendingCards = pendingCards)
            val status = todo.triageStatus(lookup, nowMs, pendingCards)
            if (triage.section == TriageSection.Working || status == TriageStatus.Working) {
                val leadSession = todo.activeAgents
                    .mapNotNull { lookup(it.key) }
                    .maxWithOrNull(
                        compareBy<Session>({ it.agentState == AgentState.Working }, { maxOf(epochMs(it.updatedAt), epochMs(it.stateSince)) }),
                    )
                val steps = todo.view?.steps
                OverviewActiveItem.TodoActive(
                    todo = todo,
                    stepsDone = steps?.done ?: 0,
                    stepsTotal = steps?.total ?: 0,
                    agentKey = leadSession?.key ?: todo.activeAgents.firstOrNull()?.key,
                    agentTitle = leadSession?.title?.takeIf { it.isNotBlank() },
                    status = status,
                    sortTimeMs = triage.last,
                )
            } else {
                null
            }
        }
        .toList()

    val active = (activeTodos + activeAgents)
        .sortedWith(compareByDescending<OverviewActiveItem> { it.sortTimeMs }.thenBy { it.key })

    return OverviewSnapshot(
        decisions = decisions,
        unread = unread,
        active = active,
    )
}
