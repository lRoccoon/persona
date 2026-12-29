import PersonaKit
import PersonaWire
import SwiftUI

// The row above the assistant's composer on iPhone, iPad and Mac (#3393, docs/assistant/unified-entry.md "Needs you and In
// progress: each thing once"): two entries, Needs You and In Progress, each thing in exactly one of them, and Finished
// while the conversation has tasks that finished in the last 24 hours (#10922). The split is
// `AssistantEntries`, a port of the web's `assistantEntries` (web/src/lib/assistant-entries.ts, Android's
// AssistantEntries.kt, #3387) replaying the shared fixture spec/fixtures/entries/cases.json. Each entry opens a tray above
// the bar, one at a time; the entries are drawn as the old dock's capsules (`DockCapsule`), so the bar is as low. What
// Persona told you (silent and held notifications included) is the Inbox's History tab (#22964), not an entry here: the
// bar holds only what needs you or is under way.

/// One of the bar's entries, and the tray it opens. To Verify appears while there are `user_check` items to verify
/// (or its tray is open); Finished appears on the bar only while its tray is open (reachable from any open tray header);
/// Summary, last, while the conversation has a progress summary the hub pins (#25535, `SummaryCard`).
nonisolated enum ActionTray: String, CaseIterable, Identifiable, Sendable {
    case needsYou = "needs-you", running, verify, finished, summary

    var id: String { rawValue }
}

/// A card's request to open a tray over a conversation's composer (`TaskNavigationRouter.trayRequest`): the Today card's
/// "N tasks in progress" opens In Progress, the one way to the list of running work (the card audit's S16).
nonisolated struct TrayRequest: Equatable, Sendable {
    var conversation: String
    var tray: ActionTray
    /// A second request for the same tray is a new one.
    var id = UUID()
}

/// Which entry each task, Agent, plan and message card goes to (#3387). A port of the web's `assistantEntries`; a change
/// to the rule changes all three platforms and the shared fixture.
nonisolated enum AssistantEntries {
    /// A task's status as the web's `todoStatus` reads it (first that holds wins).
    enum Status: String, Sendable {
        case done, needsYou = "needs_you", interrupted, usageLimit = "usage_limit", unread, working, waiting
        case followUp = "follow_up", notStarted = "not_started", failed

        /// Where it sorts (the web's `TODO_STATUS_RANK`): what the user must act on first.
        var rank: Double {
            switch self {
            case .needsYou: 0
            case .interrupted: 1
            case .usageLimit: 1.5
            case .failed: 3
            case .working: 4
            case .waiting: 4.5
            case .notStarted: 5
            case .unread: 6
            case .followUp: 7
            case .done: 8
            }
        }

        /// The app's task state for the row's mark and words.
        var taskState: TaskState {
            switch self {
            case .done: .done
            case .needsYou: .needsYou
            case .interrupted, .usageLimit, .followUp: .followup
            case .unread: .unread
            case .working: .working
            case .waiting: .waiting
            case .notStarted: .notStarted
            case .failed: .failed
            }
        }
    }

    enum Row: Equatable, Sendable, Identifiable {
        /// A task: its status and how many agents its row carries (they are never rows of their own).
        case task(id: String, status: Status, agents: Int)
        /// An Agent that belongs to no task (the main conversation's only).
        case agent(DockAgent)
        /// A plan waiting for Start, one row whatever its task count.
        case plan(id: String)
        /// A message card waiting for Send: its feed item, and the inbox item the reply goes to.
        case message(feedID: String, itemID: String)

        /// The fixture's row key.
        var id: String {
            switch self {
            case .task(let id, _, _): "task:" + id
            case .agent(let a): "agent:\(a.key.machineID)/\(a.key.sessionID)"
            case .plan(let id): "plan:" + id
            case .message(let feedID, _): "message:" + feedID
            }
        }
    }

    /// A task the conversation handed out that finished in the last 24 hours (Finished, #10922): `fresh` while the
    /// owner has not opened it since it finished (the To-dos page's Just Finished), so it is drawn as new; seeing it
    /// changes only that. `at`: when it finished (`TodoTriageLogic.finishedAt`).
    struct Finished: Equatable, Sendable, Identifiable {
        var row: Row
        var fresh: Bool
        var at: Date

        var id: String { row.id }
    }

    struct Result: Equatable, Sendable {
        var needsYou: [Row] = []
        /// Completed tasks accepted by their supervisor awaiting optional owner verification (`user_check`): shown in
        /// their own calm To Verify bucket instead of inflating urgent blue Needs You (#23511, parity with Web).
        var verify: [Row] = []
        var running: [Row] = []
        /// Open tasks with no progress for 48 hours and nothing running: folded under In Progress, not counted.
        var shelved: [Row] = []
        /// Handed-out tasks that finished in the last 24 hours (`TodoTriageLogic.justDone`, the To-dos page's Just
        /// Finished window), seen or not, newest finished first: the Finished entry (#10922). How a task ended is told
        /// here, not by a card in the chat (#8237). Not open work: its count is its rows. Until #10922 only the unseen
        /// ones were listed, as a group under In Progress that went as soon as one was opened.
        var finished: [Finished] = []
        /// To-do IDs with no Agent up whose dispatch is still in flight (#7552). Their status and open rank stay notStarted.
        var starting: Set<String> = []
        var placementWaits: [String: String] = [:]
    }

    /// A task's status, failed too when only its plan says the start failed (a hub from before #1077): the web's
    /// `entryStatus` over `todoStatus`.
    static func status(_ todo: TodoItem, lookup: TodosLogic.SessionLookup?, plans: [String: TaskPlan], view: TodoSummary? = nil) -> Status {
        let st = todoStatus(todo, lookup: lookup, view: view)
        guard st == .notStarted, todo.agents.isEmpty, let plan = todo.planID.flatMap({ plans[$0] }),
              let task = plan.tasks.first(where: { $0.todoID == todo.id }), !task.isCoveredOrSkipped,
              let error = task.error, !error.isEmpty else { return st }
        return .failed
    }

    /// Whether an Agent is being started for a to-do with none up yet (#7552): the web's `startInFlight`.
    static func startInFlight(_ todo: TodoItem, plans: [String: TaskPlan]) -> Bool {
        if todo.effectiveDoneAt != nil || todo.hasStartFailureDiagnostic || todo.failedToStart { return false }
        if todo.agents.isEmpty, let plan = todo.planID.flatMap({ plans[$0] }),
           let task = plan.tasks.first(where: { $0.todoID == todo.id }),
           task.isCoveredOrSkipped || !(task.error ?? "").isEmpty { return false }
        if todo.planID != nil { return true }
        return plans.values.contains { plan in
            plan.state != .dismissed && plan.tasks.contains { $0.todoID == todo.id && ($0.error ?? "").isEmpty && !$0.isCoveredOrSkipped }
        }
    }

    static func todoStatus(_ todo: TodoItem, lookup: TodosLogic.SessionLookup?, view: TodoSummary? = nil) -> Status {
        if todo.isSuperseded(view: view) { return .done }
        if todo.failedToStart(view: view, lookup: lookup) { return .failed }
        if todo.effectiveDoneAt(view: view, lookup: lookup) != nil { return .done }
        let active = todo.activeAgents
        if active.isEmpty {
            if !todo.isCancelled, let step = view?.activeStepTaskState {
                return step == .working ? .working : .waiting
            }
            return .notStarted
        }
        var interrupted = false, limit = false, unread = false, working = false, waiting = false
        for a in active {
            if let e = a.startError, !e.isEmpty { continue } // a failed start counts as stopped
            // Where each Agent stands is its five-phase view (`Session.agentView`): an error stops the task, a usage
            // limit says so, a finished turn nobody saw is unread.
            guard let s = lookup?(a.machineID, a.sessionID) else { continue }
            let view = s.agentView
            switch view.phase {
            case .needsYou: return .needsYou
            case .error:
                // A usage limit says so; an invalid turn stops the task; a replacement of several that will be woken
                // again only waits (a transient error).
                if case .usageLimit = view.reason { limit = true }
                else if TurnErrorReason.invalid(s) { interrupted = true }
                else if active.count > 1, s.waitsToBeWoken { waiting = true }
                else { interrupted = true }
            case .working:
                if s.waitsToBeWoken { waiting = true } else { working = true }
            case .done:
                if active.count > 1, s.waitsToBeWoken { waiting = true }
                else if view.isUnseen { unread = true }
                else if s.waitsToBeWoken { waiting = true }
            case .idle, .unknown:
                if s.waitsToBeWoken { waiting = true } else if s.starting == true { working = true }
            }
        }
        if interrupted, !working, !waiting, todo.supervision?.state != "parked" { return .interrupted }
        if limit { return .usageLimit }
        if unread { return .unread }
        if working { return .working }
        if waiting { return .waiting }
        return .followUp
    }

    /// A task's status when some of its Agents ask under another task (`own`: its status from its own Agents alone): it
    /// does not wait on the user for them, so a Needs You that only those bring is the task at work instead (the web's
    /// `withNeeds`).
    static func withNeeds(_ all: Status, own: Status) -> Status {
        all == .needsYou && own != .needsYou ? (own == .notStarted ? .working : own) : all
    }

    /// The open ask, as the web reads it (`openAsk`): one with a verdict and a time.
    static func openAsk(_ todo: TodoItem) -> TodoAsk? {
        guard let a = todo.ask, !(a.verdict ?? "").isEmpty, !a.askedAt.isEmpty else { return nil }
        return a
    }

    /// A decision held for the next briefing (`ask.for_briefing`): listed in To-dos and the briefing, not a conversation
    /// Needs You row (the web's `heldForBriefing`). The hub's view is authoritative once present: `owner_decides`
    /// means the hold ended (for example at the Can wait SLA).
    static func heldForBriefing(_ todo: TodoItem, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil, !todo.isCancelled, let a = openAsk(todo) else { return false }
        guard a.outcome == "decide", a.isForBriefing else { return false }
        return view?.reason != .ownerDecides
    }

    /// It waits for the user's review while nothing of it runs or asks (the web's `awaitsReview`): rank 2.
    static func rank(_ todo: TodoItem, _ status: Status) -> Double {
        // TaskState has no interrupted / usage-limit cases: keep the raw status's rest semantics instead of letting
        // their display-only follow-up mapping reclassify an active error as accepted or awaiting review (#5732).
        let resting = status == .followUp || status == .unread || status == .notStarted
        if resting || status == .usageLimit, todo.acceptedAtRest(status.taskState) { return 8 }
        if todo.waitsForOwner { return 0 }
        if resting, todo.deliveredAwaitingReview(status.taskState) { return 2 }
        return status.rank
    }

    /// Whether a Finished row is new. Seen clears that marker without filing a delivery that still awaits review (#5732).
    static func showsJustFinished(_ todo: TodoItem, _ triage: TodoTriage, now: Date) -> Bool {
        let completedAt: Date?
        switch triage.rule {
        case .closed: completedAt = todo.doneAt
        case .accepted: completedAt = todo.supervision?.latestReview?.at
        case .finishedUnseen: completedAt = TodoTriageLogic.finishedAt(todo, triage)
        default: completedAt = nil
        }
        guard let completedAt else { return false }
        return now.timeIntervalSince(completedAt) < 24 * 3600 && (todo.seenAt.map { $0 < completedAt } ?? true)
    }

    /// How long a task's review is its supervisor's alone (docs/assistant/unified-entry.md "Needs you and In progress"):
    /// past it the review is overdue and the task is the owner's, under Needs You. The web's `REVIEW_OVERDUE_MS`.
    static let reviewOverdueAfter: TimeInterval = 60 * 60

    /// The task waits for its supervisor's review, which is not the owner's to do yet (the web's `supervisorReviewing`):
    /// open, in `pending_review` for less than `reviewOverdueAfter`. False past that, and when the hub does not say since
    /// when (an older hub): the review is then the owner's, as it was. An open ask or an asking Agent is the owner's
    /// whatever this says. An owner hold its Agent reported that the supervisor has not read yet (#13191) is the
    /// supervisor's however old.
    static func supervisorReviewing(_ todo: TodoItem, now: Date) -> Bool {
        if todo.effectiveDoneAt == nil, todo.delivery?.heldForSupervisor == true { return true }
        guard todo.effectiveDoneAt == nil, todo.supervision?.state == "pending_review", let since = todo.supervision?.pendingSince else { return false }
        return now.timeIntervalSince(since) < reviewOverdueAfter
    }

    /// Whether an open `user_check` task carries an urgent owner decision or question rather than a calm verification.
    static func userCheckEscalates(_ todo: TodoItem) -> Bool {
        guard let ask = openAsk(todo) else { return false }
        let hasQuestions = !(ask.question ?? "").isEmpty || !(ask.options ?? []).isEmpty
        return hasQuestions || ask.outcome == "decide" || ask.outcome == "cannot"
    }

    /// Whether an open task awaits optional owner verification (`user_check`) with no urgent owner decision.
    static func isCalmUserCheck(_ todo: TodoItem) -> Bool {
        guard todo.effectiveDoneAt == nil, !userCheckEscalates(todo) else { return false }
        if todo.reviewState == .userCheck { return true }
        // Cold Core list or failed detail read: `pending_review` already files the row in the calm verify bucket
        // (`CoreTaskViewBuilder`), before supervision/ask load. Loaded supervision of another state keeps its own route.
        return todo.reviewState == nil && todo.corePhase == "pending_review"
    }

    /// The task waits for the user's decision or review (the web's `taskAwaitsDecision`): an open task's ask, or its
    /// supervisor's `needs_user` on an open task, or a `pending_review` that is the owner's: one waiting an hour or more,
    /// or one the hub gives no start for. A younger review is its supervisor's. Plain `user_check` tasks route to the
    /// calm `verify` bucket unless they carry an urgent owner decision (`userCheckEscalates`). A finished task never waits,
    /// whatever ask it still carries: the hub's To-dos triage files it with the finished ones, and its row here has
    /// nothing to answer (`TodoItem.openAsk` is nil once it is done), so it would keep the badge up for good (#12974).
    static func awaitsDecision(_ todo: TodoItem, now: Date, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil else { return false }
        if todo.reviewState == .userCheck { return userCheckEscalates(todo) }
        if openAsk(todo) != nil { return true }
        let state = todo.supervision?.state
        if state == "needs_user" || (state == "pending_review" && !supervisorReviewing(todo, now: now)) { return true }
        // #42750: the Core summary's waiting scalars (or its derived view) carry the decision before detail catches up.
        return coreAwaitsDecision(todo, view: view)
    }

    /// The narrow Core summary itself says the task waits on its owner, before the rich detail (`ask`, `supervision`)
    /// has arrived. The list can keep `updated_at` frozen while `phase`/`ask_pending`/`needs` advance on a supervisor
    /// review (#42750), and the derived Needs-You view carries the same placement once the list is merged.
    static func coreAwaitsDecision(_ todo: TodoItem, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil, !todo.isCancelled else { return false }
        if todo.corePhase == "needs_you" { return true }
        // `pending_review` is the calm verify/supervisor-review placement. The narrow `ask_pending` scalar can be set
        // before the authoritative ask/supervision detail arrives, so honour the phase before that scalar (#43128).
        // A derived Needs-You view (a live runtime card) still wins; the verify placement is not Needs You.
        if todo.corePhase == "pending_review" {
            return view?.section == .needsYou
        }
        if todo.askPending == true { return true }
        return view?.section == .needsYou
    }

    /// The main conversation names only a current owner question or acceptance, never a supervisor's pending review
    /// or a calm `user_check` verification (which lives in the calm `verify` bucket, #23511).
    /// Other conversations keep the legacy `awaitsDecision` rule above; Agents and To-dos are separate surfaces.
    static func directUserDecision(_ todo: TodoItem) -> Bool {
        guard todo.effectiveDoneAt == nil else { return false }
        if todo.reviewState == .userCheck { return userCheckEscalates(todo) }
        if let ask = openAsk(todo) {
            let hasQuestions = !(ask.question ?? "").isEmpty || !(ask.options ?? []).isEmpty
            if hasQuestions || ask.outcome == "decide" || (ask.outcome ?? "").isEmpty || !(ask.whyOwner ?? "").isEmpty { return true }
        }
        // #42750: a supervisor-raised decision is visible in the narrow Core summary before its ask detail lands.
        return todo.reviewState == .needsUser || coreAwaitsDecision(todo)
    }

    /// The task's row among the tasks in progress says its supervisor is reviewing it: nothing of it runs or asks, and
    /// the review is not the owner's (the web's `supervisorReview`).
    static func saysSupervisorReview(_ todo: TodoItem, status: Status, now: Date) -> Bool {
        let resting = status == .followUp || status == .unread || status == .notStarted
        return resting && !awaitsDecision(todo, now: now) && supervisorReviewing(todo, now: now)
    }

    /// The message card still waits for Send by the hub's fields alone: not sent, not filed (the web's `messageWaits`).
    static func messageWaits(_ item: FeedItem) -> Bool {
        item.kind == .message && item.ref != nil && item.sentAt == nil && item.filedAt == nil
    }

    /// Whether a task belongs in this conversation's tray: its origin, its current supervisor in any state (#28499),
    /// or its direction (`effectiveDirectionID` / `directionID`).
    static func belongsToConversation(_ todo: TodoItem, conversation: String, everyTodo: Bool = false) -> Bool {
        if everyTodo { return true }
        guard !conversation.isEmpty else { return false }
        return todo.origin == conversation
            || todo.supervision?.supervisor == conversation
            || todo.effectiveDirectionID == conversation
            || todo.directionID == conversation
    }

    /// Splits a conversation's things into the two entries (the web's `assistantEntries`). `main`: the main
    /// conversation's id (it watches every task and the Agents opened by hand); `messageWaits`: whether a message card
    /// still waits for Send (the app adds the inbox's word and Later); `decisionHidden`: a decision put off with Later or
    /// taken out with Don't handle (the web's `deferred` and `dismissal_id`); `restored`: tasks brought back from shelved;
    /// `going`: the agents going on (`AppModel.goingAgents`), else read from `sessions`, which then must be every session.
    /// `entries` with the agents going on worked out from `sessions` when none are given (`DockAgent.going`, main actor).
    @MainActor static func split(conversation: String, main: String?, group: String = "", todos: [TodoItem], sessions: [Session],
                                 interactions: [Interaction], plans: [String: TaskPlan], feed: [FeedItem], now: Date = .now,
                                 restored: [String: Date] = [:], going: [DockAgent]? = nil,
                                 views: [String: TodoSummary] = [:], superseded: Set<String>? = nil,
                                 messageWaits: (FeedItem) -> Bool = AssistantEntries.messageWaits,
                                 decisionHidden: (TodoItem) -> Bool = { _ in false }, directUserOnly: Bool = false,
                                 shown: AssistantLists.Shown? = nil) -> Result {
        let resolvedGoing = going ?? DockAgent.going(shown.map { s in sessions.filter { $0.group != group || s.owns($0.manager) } } ?? sessions)
        return entries(conversation: conversation, main: main, group: group, todos: todos, sessions: sessions, interactions: interactions,
                       plans: plans, feed: feed, now: now, restored: restored, going: resolvedGoing, views: views,
                       superseded: superseded, messageWaits: messageWaits, decisionHidden: decisionHidden, directUserOnly: directUserOnly,
                       shown: shown)
    }

    /// The bar's rows from values alone, off the main actor too (`AssistantActionBar.work`, #40471).
    static func entries(conversation: String, main: String?, group: String, todos: [TodoItem], sessions: [Session],
                        interactions: [Interaction], plans: [String: TaskPlan], feed: [FeedItem], now: Date,
                        restored: [String: Date], going: [DockAgent], views: [String: TodoSummary], superseded: Set<String>?,
                        messageWaits: (FeedItem) -> Bool, decisionHidden: (TodoItem) -> Bool, directUserOnly: Bool,
                        shown: AssistantLists.Shown? = nil) -> Result {
        // A function, not a closure value: Swift 6.2.4 (Xcode 26.3) rejects capturing a closure value in the `listed`
        // closure below ("sending 'pair' risks causing data races").
        func pair(_ m: String, _ s: String) -> String { m + "/" + s }
        let rawTodos = todos, rawSessions = sessions, rawInteractions = interactions, rawPlans = plans, rawGoing = going
        let todos: [TodoItem]
        let sessions: [Session]
        let interactions: [Interaction]
        let plans: [String: TaskPlan]
        let going: [DockAgent]
        if let shown {
            var rawSessionManager: [String: String] = [:]
            if rawInteractions.contains(where: { $0.group == group && ($0.manager ?? "").isEmpty }) {
                for s in rawSessions where s.group == group {
                    if let m = s.manager, !m.isEmpty { rawSessionManager[pair(s.machineID, s.sessionID)] = m }
                }
            }
            todos = rawTodos.filter { shown.owns($0.manager) }
            sessions = rawSessions.filter { $0.group != group || shown.owns($0.manager) }
            interactions = rawInteractions.filter { ix in
                guard ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? rawSessionManager[pair(ix.machineID, ix.sessionID)]
                return shown.owns(owner)
            }
            plans = rawPlans.filter { shown.owns($0.value.manager) }
            going = rawGoing.filter { $0.key.group != group || shown.owns($0.manager) }
        } else {
            todos = rawTodos
            sessions = rawSessions
            interactions = rawInteractions
            plans = rawPlans
            going = rawGoing
        }
        let lookup = TodosLogic.makeSessionLookup(sessions)
        let isMain = !(main ?? "").isEmpty && main == conversation
        let directAttention = directUserOnly && isMain
        var asksOf: [String: [Interaction]] = [:]
        for ix in interactions.sorted(by: { ($0.createdAt ?? .distantPast, $0.id) < ($1.createdAt ?? .distantPast, $1.id) }) {
            if directAttention && !Supervision.directUserRequest(ix) { continue }
            asksOf[pair(ix.machineID, ix.sessionID), default: []].append(ix)
        }

        // The conversation's tasks (the web's `taskCardSlots`): the main conversation's every to-do, another's the ones it
        // dispatched, plus those its plans and feed name. `at` is when its card came: its plan's, else the to-do's; `slot`
        // is the web's slot id, `plan:<plan>:<index>` for a plan's task (its place in the plan), else `task:<to-do>`.
        var at: [String: Date] = [:], slot: [String: String] = [:]
        for plan in plans.values.sorted(by: { $0.id < $1.id }) where plan.conversation == conversation {
            for (index, t) in plan.tasks.enumerated() {
                if let id = t.todoID, at[id] == nil { at[id] = plan.createdAt ?? .distantPast; slot[id] = "plan:\(plan.id):\(index)" }
            }
        }
        let byID = Dictionary(todos.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        for item in feed where [.task, .receipt, .review, .report].contains(item.kind) {
            if let id = item.ref, at[id] == nil { at[id] = byID[id]?.createdAt ?? item.at }
        }
        // #28499 / #40070: a task handed to this conversation for supervision or owned by this direction belongs to its
        // tray in every state; the origin keeps it too, as does the main conversation for every task.
        for todo in todos where belongsToConversation(todo, conversation: conversation, everyTodo: isMain) && at[todo.id] == nil {
            at[todo.id] = todo.createdAt ?? .distantPast
        }

        // One home per request (docs/design/DESIGN_SYSTEM.md 4.8, the web's #7490): an Agent several of these tasks list
        // asks under one of them, the task the hub ties its session to (`Session.todo`) when it lists it, else the first
        // that lists it in the web's slot order (oldest card first, then slot id: one plan's tasks in the plan's order).
        // The others neither repeat its cards nor wait on the user for them.
        var home: [String: String] = [:]
        let slotOrder = todos.compactMap { t in at[t.id].map { (todo: t, at: $0, slot: slot[t.id] ?? "task:" + t.id) } }
            .sorted { ($0.at, $0.slot) < ($1.at, $1.slot) }
        for (todo, _, _) in slotOrder where todo.effectiveDoneAt == nil {
            for a in todo.activeAgents {
                let k = pair(a.machineID, a.sessionID)
                if home[k] == nil || lookup(a.machineID, a.sessionID)?.todo?.id == todo.id { home[k] = todo.id }
            }
        }

        var placementWaits: [String: String] = [:]
        for plan in plans.values where plan.state == .started {
            for task in plan.tasks {
                guard let id = task.todoID, let todo = byID[id], todo.effectiveDoneAt == nil, todo.planID == nil || todo.planID == plan.id,
                      let reason = task.placementWait, !reason.isEmpty else { continue }
                placementWaits[id] = reason
            }
        }
        typealias Ranked = (row: Row, rank: Double, at: Date)
        /// The agents of the tasks listed as rows: folded into them, never rows of their own, whoever made the to-do.
        var folded = Set<String>()
        var asking: [(row: Row, first: Date?)] = []
        var deciding: [Ranked] = [], verifying: [Ranked] = [], open: [Ranked] = [], shelved: [Ranked] = [], finished: [Finished] = []
        var starting: Set<String> = []
        // failed starts whose work is covered by a related active or finished to-do: closed, as the To-dos page has them (#3713, #21809)
        let superseded = superseded ?? TodoTriageLogic.supersededFailedStarts(todos, now: now, views: views)
        let activeSubtasks = TodosLogic.activeSubtaskStatuses(in: todos, lookup: lookup, views: views)
        for todo in todos {
            guard let when = at[todo.id] else { continue }
            let isSuperseded = superseded.contains(todo.id) || todo.isSuperseded(view: views[todo.id])
            let active = (todo.effectiveDoneAt != nil || isSuperseded) ? [] : todo.activeAgents
            let own = active.filter { home[pair($0.machineID, $0.sessionID)] == todo.id }
            let all = isSuperseded ? .done : Self.status(todo, lookup: lookup, plans: plans, view: views[todo.id])
            // what the task waits on the user for is its own Agents' (an Agent another task holds asks there)
            var mine = todo
            mine.agents = own
            let liveStatus = isSuperseded ? .done : (own.count < active.count ? withNeeds(all, own: todoStatus(mine, lookup: lookup, view: views[todo.id])) : all)
            var status: Status = liveStatus == .notStarted && placementWaits[todo.id] != nil ? .waiting : liveStatus
            if status == .notStarted, !todo.isDone, !todo.isCancelled, !isSuperseded, let rolled = activeSubtasks[todo.id] {
                status = rolled == .working ? .working : .waiting
            }
            if !isSuperseded, status == .notStarted && Self.startInFlight(todo, plans: plans) { starting.insert(todo.id) }
            // a card the task's supervising conversation holds (delegating) is that conversation's until it passes it up
            let routed = own.flatMap { asksOf[pair($0.machineID, $0.sessionID)] ?? [] }
            let asks = routed.filter { $0.delegating != true }
            // a supervised task's failed start is its supervisor's to retry or remedy, and an Agent whose every card its
            // supervisor holds waits on that conversation, not on the user (the web's `assistantEntries`)
            let supervised = !(todo.supervision?.supervisor ?? "").isEmpty
            let held = supervised && !routed.isEmpty && asks.isEmpty
            let row = Row.task(id: todo.id, status: status, agents: active.count)
            let listed = { folded.formUnion(active.map { pair($0.machineID, $0.sessionID) }) }
            let triage = TodoTriageLogic.triage(todo, lookup: lookup, now: now, restoredAt: restored[todo.id],
                                                superseded: isSuperseded, view: views[todo.id])
            let bucket = TodoTriageLogic.bucket(todo, triage)
            // First keep the legacy slot. Direct-user filtering removes rows from Needs You only; it never moves an
            // excluded permission, retry, failed start or supervisor review into In Progress.
            let legacyDelivery = !isSuperseded && todo.effectiveDoneAt == nil && todo.delivery?.waitsForOwner == true
            let briefingHeld = heldForBriefing(todo, view: views[todo.id]) && asks.isEmpty && !legacyDelivery
            if briefingHeld, status != .working, status != .waiting { listed(); continue }
            let legacyWaits = briefingHeld ? false : status == .failed ? bucket == .open && !supervised
                : !isSuperseded && todo.effectiveDoneAt == nil && (status == .needsYou || status == .interrupted) && !held
            let legacyDecision = !briefingHeld && !isSuperseded && awaitsDecision(todo, now: now, view: views[todo.id])
            let userCheck = isCalmUserCheck(todo)
            let waits = !directAttention && legacyWaits
            let decision = briefingHeld ? false : directAttention ? (status != .failed && !isSuperseded && directUserDecision(todo)) : legacyDecision
            let deliveryApproval = (!directAttention || status != .failed) && legacyDelivery
            if !asks.isEmpty, !directAttention || status != .failed { asking.append((row, asks.map { $0.createdAt ?? .distantPast }.min())); listed() }
            else if legacyWaits || legacyDecision || legacyDelivery {
                if waits || decision || deliveryApproval {
                    // Delivery acceptance is its own gate. A dismissed direct decision leaves; a live direct question stays.
                    let hidden = directAttention ? decisionHidden(todo) : (status != .needsYou && decision && decisionHidden(todo))
                    if deliveryApproval || !hidden {
                        let needsStatus: Status = deliveryApproval && status != .interrupted ? .needsYou : status
                        deciding.append((.task(id: todo.id, status: needsStatus, agents: active.count), rank(todo, status), when))
                    }
                }
                listed()
            }
            // Completed tasks awaiting optional owner verification (`user_check`) sit in their own calm To Verify bucket (#23511).
            else if userCheck {
                if !decisionHidden(todo) {
                    verifying.append((row, rank(todo, status), when))
                }
                listed()
            }
            // its supervisor's review is under way (not the owner's yet): in progress, whatever the To-dos page files it under
            else if !isSuperseded, bucket == .open || supervisorReviewing(todo, now: now) || (!todo.isDone && !todo.isCancelled && activeSubtasks[todo.id] != nil) { open.append((row, rank(todo, status), when)); listed() }
            else if !isSuperseded, bucket == .shelved { shelved.append((row, rank(todo, status), when)); listed() }
            // finished work handed out by a conversation, for a day after it finished, seen or not (#10922); a failed start
            // that a related to-do covered is history, not news
            else if !isSuperseded, triage.section == .justDone || triage.section == .done, triage.rule != .superseded, status != .failed, !(todo.origin ?? "").isEmpty {
                let ended = TodoTriageLogic.finishedAt(todo, triage)
                if ended > .distantPast, now.timeIntervalSince(ended) < TodoTriageLogic.justDone {
                    finished.append(Finished(row: row, fresh: showsJustFinished(todo, triage, now: now), at: ended))
                }
            }
        }

        // Agents that belong to no task, the main conversation's only: asking ones wait on the user, working ones run. The
        // web's `dockAgents` leaves out the agents of conversations' tasks; an agent linked to a to-do made by hand is that
        // to-do's row here too (the main conversation lists every to-do), so it is left out as well: one thing, one row.
        let taskAgents = Set(todos.filter { !($0.origin ?? "").isEmpty && $0.doneAt == nil }.flatMap { t in
            t.activeAgents.map { SessionKey(group: group, machineID: $0.machineID, sessionID: $0.sessionID) }
        })
        let manual = Set(todos.filter { ($0.origin ?? "").isEmpty }.map(\.id))
        let dock = DockAgent.shown(going, conversation: conversation, main: main, group: group,
                                   taskAgents: taskAgents, manualTodos: manual)
        var running: [Row] = []
        for agent in dock where !folded.contains(pair(agent.key.machineID, agent.key.sessionID)) {
            if agent.isWaiting {
                let first = asksOf[pair(agent.key.machineID, agent.key.sessionID)]?.first?.createdAt
                if !directAttention || first != nil { asking.append((.agent(agent), first)) }
            } else {
                running.append(.agent(agent))
            }
        }

        // a plan waiting for Start is the owner's own decision: Main lists every open one but Health's (as the web's
        // assistant-entries), another conversation its own
        let waitingPlans = plans.values.filter { ($0.conversation == conversation || isMain && $0.space != "health") && $0.isPendingStart }
            .sorted { ($0.createdAt ?? .distantPast, $0.id) < ($1.createdAt ?? .distantPast, $1.id) }
            .map { Row.plan(id: $0.id) }
        let messages = feed.filter(messageWaits).compactMap { item in item.ref.map { Row.message(feedID: item.id, itemID: $0) } }
        // stable sorts, as the web's: equal rows keep the order they came in; no time is the earliest (`byTime`)
        func stable<T>(_ xs: [T], _ before: (T, T) -> Bool?) -> [T] {
            xs.enumerated().sorted { a, b in before(a.element, b.element) ?? (a.offset < b.offset) }.map(\.element)
        }
        let newest = { (a: Ranked, b: Ranked) -> Bool? in a.rank != b.rank ? a.rank < b.rank : (a.at != b.at ? a.at > b.at : nil) }
        let epoch = Date(timeIntervalSince1970: 0)
        let byAsk = stable(asking) { a, b in
            let x = a.first ?? epoch, y = b.first ?? epoch
            return x != y ? x < y : nil
        }.map(\.row)
        return Result(needsYou: byAsk + waitingPlans + stable(deciding, newest).map(\.row) + messages,
                      verify: stable(verifying, newest).map(\.row),
                      running: stable(open, newest).map(\.row) + running,
                      shelved: stable(shelved, newest).map(\.row),
                      // newest finished first; the same moment by id, so every client lists them in one order (the web's)
                      finished: finished.sorted { a, b in a.at != b.at ? a.at > b.at : a.row.id < b.row.id },
                      starting: starting, placementWaits: placementWaits)
    }
}

/// What the trays list: the split, and in front of Needs You the conversation's own cards (Persona asking, an
/// approval), which the screen adds as the web does.
nonisolated struct ActionTrayContent: Equatable, Sendable {
    /// A card the conversation itself shows, answered below the bar.
    struct Ask: Equatable, Sendable, Identifiable {
        var id: String
        var title: String
    }

    enum Row: Equatable, Sendable, Identifiable {
        case ask(Ask)
        case entry(AssistantEntries.Row)

        var id: String {
            switch self {
            case .ask(let a): "ask:" + a.id
            case .entry(let r): r.id
            }
        }
    }

    /// Needs You's rows from one supervising conversation (docs/apple/ios.md "Background rounds").
    struct NeedsYouGroup: Equatable, Sendable, Identifiable {
        /// The supervising conversation's id; "" for the conversation's own group.
        var id: String
        /// Its header; nil for the conversation's own group, which comes first.
        var title: String?
        var rows: [Row]
    }

    var needsYou: [Row] = []
    /// Calm To Verify (`user_check`) rows, separated from urgent Needs You (#23511).
    var verify: [Row] = []
    var verificationBatch: AcceptAllVerifications.Request?
    var running: [Row] = []
    /// The not-started to-dos whose dispatch is still in flight; computed with the split, not again in each row's body.
    var starting: Set<String> = []
    var placementWaits: [String: String] = [:]
    /// Folded under In Progress, not counted.
    var shelved: [AssistantEntries.Row] = []
    /// The Finished tray's rows, newest finished first (`AssistantEntries.Result.finished`).
    var finished: [AssistantEntries.Finished] = []
    /// Needs You's rows grouped by supervising conversation (`grouped`); empty when the tray is one list, as it always
    /// was. Grouping never changes the rows or the count.
    var needsYouGroups: [NeedsYouGroup] = []
    /// The progress summary the hub pins in this conversation (#25535): the Summary entry's card; nil without one.
    var summary: ExtensionAssistantView?
    /// In Progress rows folded into their parent's row (`foldRunning`): still counted.
    var runningFolded = 0
    /// Precomputed Role Pipeline dock items and counts, derived off the main thread in `ActionBarModel`.
    var pipeline: ActionBarPipelineSnapshot = .empty
    /// Whether the main conversation currently has any open Inbox wrap-up handoffs.
    var hasWrapUp = false

    init() {}

    init(_ entries: AssistantEntries.Result, asks: [Ask] = []) {
        needsYou = asks.map(Row.ask) + entries.needsYou.map(Row.entry)
        verify = entries.verify.map(Row.entry)
        running = entries.running.map(Row.entry)
        starting = entries.starting
        placementWaits = entries.placementWaits
        shelved = entries.shelved
        finished = entries.finished
    }

    func rows(_ tray: ActionTray) -> [Row] {
        switch tray {
        case .needsYou: needsYou
        case .verify: verify
        case .running: running
        case .finished: finished.map { .entry($0.row) }
        case .summary: []
        }
    }

    /// The number its entry shows: its rows (shelved ones are not counted). Finished's is its rows nobody has opened yet
    /// (fresh: the hub's `seen_at` before it finished), as the web's (#25668): finished work, never open work;
    /// Summary's the hub's `entry_count` (0, no number, from a hub without it).
    func count(_ tray: ActionTray) -> Int {
        switch tray {
        case .summary: SummaryCard.count(summary)
        case .running: running.count + runningFolded
        case .finished: finished.filter(\.fresh).count
        default: rows(tray).count
        }
    }

    /// The entries the bar shows: hide empty 0-count summary entries (`needsYou`, `running`, `verify`) unless their
    /// tray is currently open so the collapsed bar never wastes vertical/horizontal space on empty zero chips;
    /// `finished` appears only while its tray is open; `summary` appears when a summary card exists (or is open).
    func entries(open: ActionTray?, reading: Bool = false) -> [ActionTray] {
        ActionTray.allCases.filter {
            switch $0 {
            case .needsYou: !needsYou.isEmpty || open == .needsYou
            case .running:
                // In the phone trial this tray is also the way back to finished or shelved work.
                count(.running) > 0 || open == .running || (reading && (!finished.isEmpty || !shelved.isEmpty))
            case .verify: !verify.isEmpty || open == .verify
            case .finished: open == .finished
            case .summary: summary != nil || open == .summary
            }
        }
    }

    /// Whether the open tray header offers a one-tap link into the 24-hour Finished list (never the summary's).
    func offersFinishedLink(for tray: ActionTray) -> Bool {
        tray != .finished && tray != .summary && !finished.isEmpty
    }

    /// In Progress lists one row per group of related tasks (#25668, the web's since #25173): a subtask whose ancestor is
    /// also an In Progress row folds into that row, which opens onto it (`RowSteps`). Only the rows fold: the entry's
    /// count stays every In Progress task's (`runningFolded`), until the hub says how many groups there are (the web
    /// counts them itself; a count is the hub's to give). `parent`: a to-do's `part_of`. Needs You keeps each task's own row.
    mutating func foldRunning(parent: (String) -> String?) {
        let roots = Self.taskRoots(running.compactMap { if case .entry(.task(let id, _, _)) = $0 { id } else { nil } }, parent: parent)
        let before = running.count
        running = running.filter { row in
            guard case .entry(.task(let id, _, _)) = row else { return true }
            return roots[id, default: id] == id
        }
        runningFolded = before - running.count
    }

    /// Each task's highest ancestor among `ids`, through ancestors not among them (the web's `trayTaskRoots`): itself when
    /// none is. Members of a cycle stay their own; a tail reaching a cycle joins its first listed member.
    static func taskRoots(_ ids: [String], parent: (String) -> String?) -> [String: String] {
        var roots = Dictionary(ids.map { ($0, $0) }, uniquingKeysWith: { a, _ in a })
        guard roots.count > 1 else { return roots }
        func up(_ id: String) -> String? {
            let p = parent(id)?.trimmingCharacters(in: .whitespaces) ?? ""
            return p.isEmpty ? nil : p
        }
        for id in roots.keys {
            var path = [id]
            var root = id
            var next = up(id)
            while let p = next {
                if let cycle = path.firstIndex(of: p) {
                    root = cycle == 0 ? id : path[cycle...].first { roots[$0] != nil } ?? root
                    break
                }
                path.append(p)
                if roots[p] != nil { root = p }
                next = up(p)
            }
            roots[id] = root
        }
        return roots
    }

    /// Groups Needs You (`grouped`) when `enabled` (the main conversation folding background rounds); otherwise one list.
    mutating func groupNeedsYou(_ enabled: Bool, conversation: String, origin: (String) -> String?, title: (String) -> String?) {
        needsYouGroups = enabled ? Self.grouped(needsYou, conversation: conversation, origin: origin, title: title) : []
    }

    /// Needs You's rows by the conversation that supervises each task (its `origin`), the conversation's own group first
    /// and the others in the order their first row comes. Rows that are not tasks (asks, agents, plans, messages) and
    /// tasks without another origin are the conversation's own. Within a group rows keep their order. Empty with only
    /// one group: the tray then looks as it always did. `title` names another conversation; "Another conversation"
    /// when it has no name.
    static func grouped(_ rows: [Row], conversation: String, origin: (String) -> String?,
                        title: (String) -> String?) -> [NeedsYouGroup] {
        var order: [String] = [""]
        var byGroup: [String: [Row]] = [:]
        for row in rows {
            var group = ""
            if case .entry(.task(let id, _, _)) = row, let o = origin(id), !o.isEmpty, o != conversation { group = o }
            if byGroup[group] == nil, !group.isEmpty { order.append(group) }
            byGroup[group, default: []].append(row)
        }
        let ids = order.filter { byGroup[$0]?.isEmpty == false }
        guard ids.count > 1 else { return [] }
        return ids.map { id -> NeedsYouGroup in
            guard !id.isEmpty else { return NeedsYouGroup(id: id, title: nil, rows: byGroup[id] ?? []) }
            let name = title(id)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            return NeedsYouGroup(id: id, title: name.isEmpty ? String(localized: "Another conversation") : name, rows: byGroup[id] ?? [])
        }
    }
}

extension ActionTray {
    var title: String {
        switch self {
        case .needsYou: String(localized: "Needs You [Action Bar]")
        case .running: String(localized: "In Progress [Action Bar]")
        case .verify: String(localized: "To Verify [Action Bar]")
        case .finished: String(localized: "Finished [Action Bar]")
        case .summary: String(localized: "Summary [Action Bar]")
        }
    }

    var empty: String {
        switch self {
        case .needsYou: String(localized: "All Caught Up")
        case .running: String(localized: "Nothing in progress right now")
        case .verify: String(localized: "Nothing waiting for your verification [Action Bar]")
        case .finished: String(localized: "Nothing finished in the last 24 hours")
        case .summary: String(localized: "No summary yet. [Action Bar]")
        }
    }
}

/// The bar and the tray open over it.
struct AssistantActionBar: View {
    var conversation: String
    /// The conversation's own session: its cards (Persona asking, an approval) wait in Needs You.
    var key: SessionKey? = nil
    /// The manager this conversation was opened for before its session is listed (`ChatView.itemManager`).
    var itemManager: String? = nil
    /// The conversation's model operating a Mac (#1343): its pill after the entries.
    var computer: ComputerActivity? = nil
    /// The pager over the composer (#12831): its To Decide entry comes first, and one of it and a tray shows at a time.
    var dock: QuestionDockState? = nil
    /// The conversation's own cards the pager holds (with its tasks' questions, read here).
    var dockOwn: [DockCard] = []
    /// Optional inline Steer / Queue toggle merged into the same single horizontal chip row while the assistant works.
    var steerMode: Bool? = nil
    var onToggleSteer: (() -> Void)? = nil
    /// True while the composer is focused / keyboard is up: hides non-essential summary chips to preserve scroll room.
    var composerTyping: Bool = false

    /// Pure rule deciding whether non-essential summary chips (`Needs You`, `In Progress`, `To Verify`, `Wrap Up`,
    /// `Summary`, pipeline) show on the action bar: hidden while typing unless the user explicitly opened a tray.
    nonisolated static func showsSummaryChips(composerTyping: Bool, hasOpenTray: Bool) -> Bool {
        !composerTyping || hasOpenTray
    }
    @State private var open: ActionTray?
    /// The open tray's rows, measured: the tray is as tall as they are, up to its cap.
    @State private var listHeight: CGFloat = 0
    @State private var removing: TodoItem?
    @State private var acceptAllConfirmation: AcceptAllVerifications.Request?
    @State private var acceptingAll: AcceptAllVerifications.Request?
    /// Needs You's rows opened in place into their answerable card (`Row.id`), and the ones whose card was drawn once:
    /// a card stays in the tree (folded to nothing) after it closes, so a PlanCard's remember choice and a MessageCard's
    /// edit are still there when the row opens again.
    @State private var expanded: Set<String> = []
    @State private var drawn: Set<String> = []
    /// What the user picked on each plan row's card; the tray draws Start, Edit and Don't Start of the open one under its
    /// list (`PlanActions`), so a tall card never scrolls them away.
    @State private var planChoices: [String: PlanChoices] = [:]
    /// Bumped once a minute while the bar is in front, so the split reads the clock again: a supervisor's review turns
    /// the owner's at the hour while nothing else changes (`AssistantEntries.reviewOverdueAfter`; the web and Android
    /// tick the same way). An open tray redraws for it; the closed bar's model works it out again (`ActionBarModel.tick`).
    @State private var minute = 0
    /// Whether the main conversation's Inbox wrap-up tray is open in the shared tray slot (mutually exclusive with
    /// `open` and `dock`).
    @State private var wrapUpOpen = false
    /// Whether the role-pipeline dock card is open in the shared tray slot (mutually exclusive with `open`, `wrapUpOpen`, and `dock`).
    @State private var pipelineOpen = false
    @State private var pipelineSelectedID: String?
    private var store: TasksStore { .shared }

    @Environment(\.chatLayout) private var layout
    private var entryRow: AnyLayout { AnyLayout(HStackLayout(spacing: Theme.Space.s)) }

    var body: some View {
        // The minute's tick redraws an open tray (worked out at each draw); a closed bar's model works it out (`tick`).
        let _ = open != nil ? minute : 0
        // Closed, the bar draws what `ActionBarModel` worked out off the main thread (#40471); a tray that is open works it
        // out at each draw, so what the person opens and acts on is the latest.
        let model = AppModel.shared
        let shown = model.assistantShown(for: key, itemManager: itemManager)
        let barScope = ActionBarModel.Scope(conversation: conversation, group: key?.group ?? model.hub?.group ?? "",
                                            machine: key?.machineID, manager: shown?.manager)
        let barResetKey = "\(conversation)\u{0}\(shown?.manager ?? "")"
        let bar = ActionBarModel.model(for: barScope, key: key, itemManager: itemManager)
        let content = open == nil ? bar.current() : Self.content(conversation, key: key, itemManager: itemManager, includeVerificationBatch: open == .verify)
        let row = entryRow
        let samePageManager = shown == nil || shown?.manager == model.assistantShown?.manager
        let inMain = samePageManager && conversation == model.assistantMain?.sessionID && model.api != nil
        let pipeline = content.pipeline
        let pipelineItems = pipeline.items
        let pipelineActiveCount = pipeline.activeCount
        let pipelineNeedsCount = pipeline.needsCount
        let dockIDs = dock != nil ? QuestionDock.cards(own: dockOwn, conversation: conversation, shown: shown).map(\.id) : []
        let hasOpenTray = open != nil || (pipelineOpen && !pipelineItems.isEmpty) || (wrapUpOpen && inMain)
        let showsSummary = Self.showsSummaryChips(composerTyping: composerTyping, hasOpenTray: hasOpenTray)
        let entries = showsSummary ? content.entries(open: open, reading: layout.reading) : []
        let showsSteer = steerMode != nil && onToggleSteer != nil
        let footerModules = showsSummary
            ? Modules.registry.views(at: .chatFooter).filter { $0.shows(.init(activity: computer)) }
            : []
        let hasWrapUp = showsSummary && inMain && (wrapUpOpen || content.hasWrapUp)
        let showsDockChip = showsSummary && dock != nil && !dockIDs.isEmpty
        let showsPipelineChip = showsSummary && !pipelineItems.isEmpty
        let hasAnyChip = showsSteer || showsDockChip || showsPipelineChip || !entries.isEmpty || hasWrapUp || !footerModules.isEmpty
        VStack(alignment: .leading, spacing: hasOpenTray ? Theme.Space.s : Theme.Space.flush) {
            if let open {
                ActionTrayPanelView(
                    tray: open,
                    content: content,
                    conversation: conversation,
                    key: key,
                    dock: dock,
                    pipelineActiveCount: pipelineActiveCount,
                    pipelineNeedsCount: pipelineNeedsCount,
                    open: $open,
                    listHeight: $listHeight,
                    removing: $removing,
                    acceptAllConfirmation: $acceptAllConfirmation,
                    acceptingAll: acceptingAll,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if pipelineOpen, !pipelineItems.isEmpty {
                MainPipelineDockCard(
                    items: pipelineItems,
                    selectedID: pipelineSelectedID,
                    onSelect: { id in withAnimation(Theme.Motion.state) { pipelineSelectedID = id } },
                    onOpenTask: { id in
                        pipelineOpen = false
                        pipelineSelectedID = nil
                        TaskNavigationRouter.shared.openTask(id)
                    },
                    onSwapRole: { todo, role in await swapPipelineRole(todo: todo, role: role) },
                    onRecover: { todo, action in await recoverPipeline(todo: todo, action: action) },
                    onCancel: { todo in await cancelPipeline(todo: todo) },
                    onResume: { todo in await resumePipeline(todo: todo) },
                    onCollapse: { withAnimation(Theme.Motion.state) { pipelineOpen = false } }
                )
                .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if wrapUpOpen, inMain {
                WrapUpTray(conversation: conversation) { withAnimation(Theme.Motion.state) { wrapUpOpen = false } }
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if hasAnyChip {
                // Single merged horizontal scroll row: inline Steer/Queue toggle (when working) + non-zero summary chips.
                ScrollView(.horizontal, showsIndicators: false) {
                    row {
                        if let steerMode, let onToggleSteer {
                            inlineSteerChip(steerMode: steerMode, action: onToggleSteer)
                        }
                        if showsDockChip, let dock {
                            QuestionDockEntry(count: dockIDs.count, arrived: QuestionDockLogic.arrived(dockIDs, seen: dock.seen),
                                              open: dock.showing(dockIDs)) {
                                Haptics.tap()
                                withAnimation(Theme.Motion.state) {
                                    if dock.showing(dockIDs) {
                                        dock.fold(dockIDs)
                                    } else {
                                        open = nil
                                        wrapUpOpen = false
                                        pipelineOpen = false
                                        dock.show()
                                    }
                                }
                            }
                        }
                        if showsPipelineChip {
                            MainPipelineDockEntry(
                                items: pipelineItems,
                                expanded: pipelineOpen,
                                handoffFlash: bar.pipelineHandoffFlash
                            ) {
                                withAnimation(Theme.Motion.state) {
                                    open = nil
                                    wrapUpOpen = false
                                    pipelineOpen.toggle()
                                    if pipelineOpen, pipelineItems.count == 1 {
                                        pipelineSelectedID = pipelineItems[0].id
                                    }
                                }
                            }
                        }
                        ForEach(entries.filter { $0 != .summary }) { entry($0, count: content.count($0)) }
                        if hasWrapUp {
                            WrapUpEntry(conversation: conversation, open: wrapUpOpen) {
                                withAnimation(Theme.Motion.state) {
                                    open = nil
                                    pipelineOpen = false
                                    wrapUpOpen.toggle()
                                }
                            }
                        }
                        // The progress summary, last, so the row's places never move for it (#25535).
                        if entries.contains(.summary) { entry(.summary, count: content.count(.summary), new: SummaryCard.isNew(content.summary)) }
                        // A Mac the model operates (the screen-share module's pill), as the entries.
                        ForEach(footerModules) {
                            $0.view(.init(activity: computer)).background(Theme.pageBackground, in: .capsule)
                        }
                    }
                    .padding(.horizontal, Theme.Space.xs)
                }
                .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
                .padding(.top, composerTyping ? Theme.Space.xxs : Theme.Space.xs)
                .padding(.bottom, composerTyping ? Theme.Space.xs : Theme.Space.s)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        // The capsules and tray carry their own backgrounds when the chat scrolls behind them.
        .onAppear { bar.appeared() }
        .onDisappear { bar.disappeared() }
        .onChange(of: barScope) { old, new in
            ActionBarModel.existing(for: old)?.disappeared()
            ActionBarModel.model(for: new, key: key, itemManager: itemManager).appeared()
        }
        .onChange(of: barResetKey) {
            open = nil; wrapUpOpen = false; pipelineOpen = false; pipelineSelectedID = nil
            expanded = []; drawn = []; planChoices = [:]
            acceptAllConfirmation = nil
        }
        // One tray at a time: Needs You's, In Progress' or Finished's opening closes Wrap Up and the pipeline card.
        .onChange(of: open) { if open == nil { expanded = []; drawn = []; planChoices = [:] } else { wrapUpOpen = false; pipelineOpen = false } }
        // The owner opened the summary (its entry, or its line in the transcript): what it shows no longer needs their look,
        // on every device (#24076); sent only while the hub says it is new.
        .onChange(of: open) { _, tray in
            guard tray == .summary else { return }
            SummaryCard.opened(Self.summary(conversation, key: key), scope: Self.summaryScope(conversation, key: key))
        }
        // The pager steps aside while a tray is open (#12831).
        .onChange(of: open != nil || wrapUpOpen || pipelineOpen, initial: true) { _, tray in dock?.trayOpen = tray }
        .onChange(of: pipelineItems.isEmpty) { _, empty in if empty { pipelineOpen = false; pipelineSelectedID = nil } }
        // Keeps QuestionDockState synchronized for scroll-collapse and non-occlusion without making ChatView observe TasksStore (#22140).
        .onChange(of: dockIDs, initial: true) { _, ids in dock?.syncCards(ids, conversation: conversation) }
        .onChange(of: inMain) { _, inMain in if !inMain { wrapUpOpen = false } }
        // A card asked for a tray of this conversation (the Today card's "N tasks in progress").
        .onChange(of: TaskNavigationRouter.shared.trayRequest, initial: true) { _, _ in
            guard let tray = TaskNavigationRouter.shared.takeTrayRequest(for: conversation) else { return }
            withAnimation(Theme.Motion.state) { open = tray } // as its capsule's tap
        }
        #if DEBUG
        .onAppear {
            if let value = UserDefaults.standard.string(forKey: "showActionTray"), let tray = ActionTray(rawValue: value) {
                open = tray
            }
        }
        // -openNeedsRow <Row.id prefix, e.g. plan: or task:>: opens the tray's first row of that kind in place, once the
        // tasks and plans it lists have come in.
        .task {
            guard let prefix = UserDefaults.standard.string(forKey: "openNeedsRow") else { return }
            for _ in 0..<60 {
                if let first = Self.content(conversation, key: key, itemManager: itemManager).needsYou.map(\.id).first(where: { $0.hasPrefix(prefix) }) {
                    open = .needsYou
                    drawn.insert(first)
                    expanded.insert(first)
                    planChoices[first] = PlanChoices()
                    return
                }
                try? await Task.sleep(for: .milliseconds(500))
            }
        }
        #endif
        .confirmTaskRemoval($removing)
        .accessibleConfirmationDialog(
            Text("Accept \(acceptAllConfirmation?.items.count ?? 0) tasks?"),
            isPresented: Binding(get: { acceptAllConfirmation != nil }, set: { if !$0 { acceptAllConfirmation = nil } }),
            titleVisibility: .visible, hasCancel: true, requiresVisibleCancel: true, presenting: acceptAllConfirmation
        ) { request in
            Button("Accept All", role: .destructive) { Task { await acceptAll(request) } }
                .accessibilityIdentifier("action-tray.accept-all.confirm")
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("Questions, decisions, and approvals still need individual attention.")
        }
        .tabActiveTask(id: barScope) {
            // In front again (the tab, the app): what turned with the clock meanwhile is worked out now, not a minute on.
            ActionBarModel.model(for: barScope, key: key, itemManager: itemManager).tick()
            while !Task.isCancelled {
                do { try await Task.sleep(for: .seconds(60)) } catch { return }
                minute &+= 1
                ActionBarModel.model(for: barScope, key: key, itemManager: itemManager).tick()
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-bar")
        .onAppear { SDKOperations.barShown(1) } // whether a data landing came with the bar on screen (#40918)
        .onDisappear { SDKOperations.barShown(-1) }
    }

    /// What the bar lists and counts for `conversation`, worked out here at once: a tray that is open, the first draw, tests
    /// (`ActionBarModel` keeps it off the main thread otherwise). The inputs are read here (`inputs`), the work is
    /// `work`, the same both ways.
    static func content(_ conversation: String, key: SessionKey? = nil, itemManager: String? = nil, includeVerificationBatch: Bool = false) -> ActionTrayContent {
        let barInputs = inputs(conversation, key: key, itemManager: itemManager)
        var content = work(barInputs)
        let model = AppModel.shared
        if includeVerificationBatch, model.api != nil {
            content.verificationBatch = AcceptAllVerifications.request(conversation: conversation, main: barInputs.main,
                group: barInputs.group, rows: content.verify, todos: barInputs.todos,
                interactions: barInputs.interactions, shown: barInputs.shown)
        }
        return content
    }

    /// Everything `work` reads, read from the stores (#40471): values only, so the work can run anywhere. The stores'
    /// lookups the split used to call back into are answered here, as sets.
    static func inputs(_ conversation: String, key: SessionKey?, itemManager: String? = nil, now: Date = .now) -> ActionBarInputs {
        let store = TasksStore.shared
        let model = AppModel.shared
        let shown = model.assistantShown(for: key, itemManager: itemManager)
        let group = key?.group ?? model.hub?.group ?? ""
        let samePageManager = shown == nil || shown?.manager == model.assistantShown?.manager
        let main = samePageManager ? model.assistantMain?.sessionID : nil
        let isMain = !(main ?? "").isEmpty && conversation == main
        let todos: [String: TodoItem] = shown.map { s in store.todos.filter { s.owns($0.value.manager) } } ?? store.todos
        let allViews = TodoStore.shared.views
        let views: [String: TodoSummary] = shown != nil ? allViews.filter { todos[$0.key] != nil } : allViews
        let rolesEnabled = model.collaborationRolesEnabled
        let pipelineManager = model.collaborationRolesManager
        let taskCards = rolesEnabled ? (store.taskCards[conversation] ?? []) : []
        // Only the tasks' own agents, which is all a task's status reads, and the agents going on as the dock had them: the
        // bar must not follow every agent's push (AllSessionsReadersTests, #3446).
        var sessions: [String: [Session]] = [:]
        for todo in todos.values where todo.effectiveDoneAt(view: views[todo.id]) == nil || todo.failedToStart(view: views[todo.id]) || (rolesEnabled && todo.rolePipeline != nil && RolePipelineDockLogic.visibleInDock(todo)) {
            let linked = store.sessions(todo)
            sessions[todo.id] = shown.map { s in linked.filter { $0.group != group || s.owns($0.manager) } } ?? linked
        }
        let interactions: [Interaction]
        if let shown {
            interactions = model.aggregatePendingInteractions.filter { ix in
                guard ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? model.session(ix.sessionKey)?.manager
                return shown.owns(owner)
            }
        } else {
            interactions = model.aggregatePendingInteractions
        }
        let plans: [String: TaskPlan] = shown.map { s in store.plans.filter { s.owns($0.value.manager) } } ?? store.plans
        let going: [DockAgent] = shown.map { s in model.goingAgents.filter { $0.key.group != group || s.owns($0.manager) } } ?? model.goingAgents
        let feed = store.feed(conversation)
        // the hub's fields, the inbox's word on the item, and Later
        let waiting = Set(feed.filter { item in
            guard item.kind == .message, let id = item.ref, !store.isLater(item) else { return false }
            return store.messageState(item, itemID: id) == .open
        }.map(\.id))
        let asks = (key.map { model.interactions(for: $0) } ?? [])
            .filter { ix in
                guard ix.answerableHere && (!isMain || Supervision.directUserRequest(ix)) else { return false } // a held card is not the user's yet (#38758)
                guard let shown, ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? model.session(ix.sessionKey)?.manager
                return shown.owns(owner)
            }
            .sorted { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
        // The main conversation, while it folds background rounds, groups Needs You by supervising conversation.
        let grouped = isMain && model.mainBackgroundFolded
        var titles: [String: String] = [:]
        if grouped {
            for c in model.assistantConfig?.conversations ?? [] where titles[c.sessionID] == nil && c.title != "Claude Code" {
                titles[c.sessionID] = c.title
            }
            for (id, name) in model.directionNames { titles[id] = name }
        }
        let hiddenDecisions = Set(todos.values.filter { store.decisionHidden($0) }.map(\.id))
        let pipelineDeferred = rolesEnabled
            ? Set(todos.values.filter { $0.rolePipeline != nil }.filter { store.decisionHidden($0) }.map(\.id))
            : Set<String>()
        let hasWrapUp = isMain && model.api != nil ? HandoffWrapUp.hasItems(InboxStore.shared.scopedItems, sessionID: conversation) : false
        return ActionBarInputs(
            conversation: conversation, main: main, group: group, isMain: isMain, todos: todos,
            sessions: sessions, interactions: interactions, plans: plans, feed: feed, now: now,
            restored: TodoRestores.load(), going: going, views: views,
            superseded: shown == nil ? store.supersededFailedStarts(now: now) : nil,
            waitingMessages: waiting, hiddenDecisions: hiddenDecisions,
            asks: asks.map { .init(id: $0.id, title: $0.askLine(includeToolName: false) ?? $0.title) },
            groupsNeedsYou: grouped, titles: titles, summary: summary(conversation, key: key), shown: shown,
            rolesEnabled: rolesEnabled, pipelineManager: pipelineManager, taskCards: taskCards,
            pipelineDeferredDecisions: pipelineDeferred, hasWrapUp: hasWrapUp)
    }

    /// The bar's lists and counts from `inputs`: no store, no main actor.
    nonisolated static func work(_ inputs: ActionBarInputs) -> ActionTrayContent {
        let todos = inputs.todos.values.sorted { ($0.createdAt ?? .distantPast, $0.id) > ($1.createdAt ?? .distantPast, $1.id) }
        let entries = AssistantEntries.entries(
            conversation: inputs.conversation, main: inputs.main, group: inputs.group, todos: todos,
            sessions: todos.flatMap { inputs.sessions[$0.id] ?? [] },
            interactions: inputs.interactions, plans: inputs.plans, feed: inputs.feed, now: inputs.now, restored: inputs.restored,
            going: inputs.going, views: inputs.views, superseded: inputs.superseded,
            messageWaits: { inputs.waitingMessages.contains($0.id) }, decisionHidden: { inputs.hiddenDecisions.contains($0.id) },
            directUserOnly: inputs.isMain, shown: inputs.shown)
        var content = ActionTrayContent(entries, asks: inputs.asks)
        content.groupNeedsYou(inputs.groupsNeedsYou, conversation: inputs.conversation, origin: { inputs.todos[$0]?.origin },
                              title: { inputs.titles[$0] })
        content.summary = inputs.summary
        content.foldRunning { inputs.todos[$0]?.partOf }
        content.pipeline = pipelineSnapshot(inputs, todos: todos)
        content.hasWrapUp = inputs.hasWrapUp
        return content
    }

    /// Precomputes role-pipeline dock items, counts, linger candidates, and stage snapshots off the main actor.
    private nonisolated static func pipelineSnapshot(_ inputs: ActionBarInputs, todos: [TodoItem]) -> ActionBarPipelineSnapshot {
        guard inputs.rolesEnabled else { return .empty }
        let handedOut = RolePipelineDockLogic.conversationHandedOutIDs(
            conversation: inputs.conversation,
            cards: inputs.taskCards,
            feed: inputs.feed,
            plans: inputs.plans
        )
        let canWait = RolePipelineDockLogic.canWaitIDs(views: inputs.views)
        let statusOf: (TodoItem) -> AssistantEntries.Status? = { todo in
            let lookup = TodosLogic.makeSessionLookup(inputs.sessions[todo.id] ?? [])
            return AssistantEntries.status(todo, lookup: lookup, plans: inputs.plans, view: inputs.views[todo.id])
        }
        let deferredDecisions = inputs.pipelineDeferredDecisions.isEmpty ? inputs.hiddenDecisions : inputs.pipelineDeferredDecisions
        let items = RolePipelineDockLogic.visiblePipelines(
            todos: todos,
            conversation: inputs.conversation,
            isMain: inputs.isMain,
            manager: inputs.pipelineManager,
            lingerIDs: [],
            deferredDecisions: deferredDecisions,
            canWaitIDs: canWait,
            handedOut: handedOut,
            shown: inputs.shown,
            statusOf: statusOf
        )
        let activeCount = RolePipelineDockLogic.activeCount(
            todos: todos,
            conversation: inputs.conversation,
            isMain: inputs.isMain,
            manager: inputs.pipelineManager,
            handedOut: handedOut,
            shown: inputs.shown
        )
        let needsCount = items.filter { RolePipelineDockLogic.needsOwner($0) }.count

        var completedCandidates: [RolePipelineDockItem] = []
        var stageSnapshots: [ActionBarPipelineSnapshot.StageSnapshot] = []
        for todo in todos {
            guard let rp = todo.rolePipeline else { continue }
            guard RolePipelineDockLogic.belongsToConversation(
                todo,
                conversation: inputs.conversation,
                isMain: inputs.isMain,
                manager: inputs.pipelineManager,
                handedOut: handedOut,
                shown: inputs.shown
            ) else { continue }
            let state = RolePipelineDockLogic.effectiveState(rp)
            if RolePipelineDockLogic.isOpenEffectiveState(state), RolePipelineDockLogic.visibleInDock(todo) {
                let kind = RolePipelineDockLogic.currentStage(rp)?.kind ?? .unknown("")
                stageSnapshots.append(.init(id: todo.id, current: rp.current, kind: kind))
            } else if state == .completed, todo.cancelledAt == nil, todo.failedStartSuperseded != true {
                let stopped = RolePipelineDockLogic.stoppedState(summary: rp, taskStatus: statusOf(todo))
                completedCandidates.append(
                    RolePipelineDockItem(
                        todo: todo,
                        summary: rp,
                        stopped: stopped,
                        deferredDecision: deferredDecisions.contains(todo.id),
                        canWait: canWait.contains(todo.id)
                    )
                )
            }
        }
        return ActionBarPipelineSnapshot(
            items: items,
            activeCount: activeCount,
            needsCount: needsCount,
            completedCandidates: completedCandidates,
            stageSnapshots: stageSnapshots
        )
    }

    /// Where the conversation's live cards are kept (`AssistantViewsStore`): its own hub group's.
    static func summaryScope(_ conversation: String, key: SessionKey?) -> AssistantViewScope {
        AssistantViewScope(group: key?.group ?? AppModel.shared.hub?.group ?? "", conversation: conversation)
    }

    /// The conversation's progress summary (#25535), the card the hub pins.
    static func summary(_ conversation: String, key: SessionKey?) -> ExtensionAssistantView? {
        SummaryCard.card(AssistantViewsStore.shared.snapshots[summaryScope(conversation, key: key)] ?? [:])
    }

    /// Compact Steer / Queue toggle pill merged inline into `AssistantActionBar`'s horizontal scroll row.
    private func inlineSteerChip(steerMode: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xxs) {
                ThemedIcon(steerMode ? Theme.Icon.sendMail : Theme.Icon.time)
                Text(steerMode ? String(localized: "Steer") : String(localized: "Queue"))
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }
            .font(Theme.Font.labelStrong)
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.xs)
            .foregroundStyle(steerMode ? Color.white : Theme.accent)
            .background(steerMode ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Theme.accentTint), in: Capsule())
            .background(Theme.pageBackground, in: Capsule())
        }
        .buttonStyle(.plain)
        .fixedSize(horizontal: true, vertical: false)
        .accessibilityIdentifier("status-bar-steer-toggle")
    }

    /// `new`: Summary's card still needs the owner's look (`needs_look`, #24076): a purple ring inside the capsule and a
    /// dot after its number, nothing breathing; VoiceOver says New.
    private func entry(_ tray: ActionTray, count: Int, new: Bool = false) -> some View {
        let selected = open == tray
        // As the web's entries (#24551; #26826, the owner's 7a): the open one is the segmented control's raised segment,
        // each leads with its mark (faded while empty), and what waits on the owner or runs is in the ink. Needs You stands
        // out by its blue mark and its count, on the same fill as the rest (it was the only blue capsule, #16165).
        let quiet = count == 0
        let look: DockCapsule.Look = selected ? .selected : (!quiet && (tray == .needsYou || tray == .running) ? .active : .plain)
        return Button {
            Haptics.tap()
            withAnimation(Theme.Motion.state) {
                pipelineOpen = false
                open = selected ? nil : tray
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                ActionBarEntryMark(kind: Self.mark(tray), quiet: quiet)
                Text(tray.title)
                if let text = CountBadge.text(count) {
                    Text(text).monospacedDigit()
                        .font(tray == .needsYou ? Theme.Font.captionStrong : Theme.Font.captionMedium)
                        .foregroundStyle(tray == .needsYou ? AnyShapeStyle(AgentState.needsYou.tone.text) : AnyShapeStyle(.secondary))
                }
                if new, !selected {
                    Circle()
                        .fill(Theme.accent)
                        .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        .accessibilityHidden(true)
                }
            }
            .dockCapsule(look)
            .overlay {
                if new, !selected {
                    Capsule().strokeBorder(Theme.Hue.purple, lineWidth: Theme.Size.lineMedium)
                }
            }
            // On the page under its see-through fill: the chat fading out behind the row does not read through the
            // words (#3696); with nothing behind, the same pixels as before.
            .background(Theme.pageBackground, in: .capsule)
            .fixedSize()
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityValue(new ? String(localized: "New [Summary]") : "")
        .accessibilityIdentifier("action-bar.\(tray.rawValue)")
    }

    /// An entry's mark, the web's `TRAY_DOT`: Needs You blue, In Progress the Working mark, To Verify orange, Finished green
    /// and Summary purple.
    static func mark(_ tray: ActionTray) -> ActionBarEntryMark.Kind {
        switch tray {
        case .needsYou: .dot(StatusPalette.needsYou.dot)
        case .running: .working
        case .verify: .dot(Theme.caution)
        case .finished: .dot(Theme.positive)
        case .summary: .dot(Theme.Hue.purple)
        }
    }

    private func swapPipelineRole(todo: TodoItem, role: String) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.hotSwapRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                              role: role, expectedRevision: todo.rolePipeline?.revision,
                                              idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func recoverPipeline(todo: TodoItem, action: RolePipelineRecoveryKind) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.recoverRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                              action: action, expectedRevision: todo.rolePipeline?.revision,
                                              idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
            AppModel.shared.toast = Toast(String(localized: "Action sent"), style: .success)
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func cancelPipeline(todo: TodoItem) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.cancelRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                             expectedRevision: todo.rolePipeline?.revision,
                                             idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func resumePipeline(todo: TodoItem) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.resumeRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func showPipelineFailure(_ error: Error) async {
        let status = (error as? APIError)?.status ?? 0
        let outcome = RolePipelineDockLogic.recoveryFailure(status: status)
        if outcome.refresh { await TodoStore.shared.refresh() }
        AppModel.shared.toast = Toast(outcome.message, style: .error)
    }

    private func acceptAll(_ request: AcceptAllVerifications.Request) async {
        guard acceptingAll == nil else { return }
        let model = AppModel.shared
        guard let api = model.api else {
            model.toast = Toast(String(localized: "Not connected to a hub [Todo Store 04f822]"), style: .error)
            return
        }
        acceptingAll = request
        defer {
            acceptingAll = nil
            store.reloadTodos()
        }
        do {
            let reply = try await api.acceptVerifications(conversation: request.conversation, items: request.items)
            if reply.remaining == 0 {
                model.toast = Toast(String(localized: "\(reply.verified) verified"), style: .success)
            } else {
                model.toast = Toast(String(localized: "\(reply.verified) verified · \(reply.remaining) still to review"))
            }
        } catch let error as APIError where error.status == 404 {
            model.toast = Toast(String(localized: "Accept All needs a hub update. You can still accept tasks one by one."))
        } catch {
            model.toast = Toast(String(localized: "Couldn't accept tasks. Try again or accept them one by one."), style: .error)
        }
    }
}

// MARK: - Flat Action Tray Views (avoids deep nested SwiftUI mangled types in Debug builds)

/// Shared formatting and action helpers for the flat tray row views.
private enum ActionTrayFormatting {
    static func detail(_ todo: TodoItem, status: AssistantEntries.Status, agents: Int, starting: Bool, store: TasksStore) -> String {
        let review = todo.reviewState
        let resting = status == .followUp || status == .unread || status == .notStarted
        let label = status == .notStarted && !starting ? status.taskState.todoLabel : status.taskState.label
        var parts: [String]
        if status == .interrupted, TurnErrorReason.invalid(store.leadSession(todo)) {
            parts = [String(localized: "Invalid conversation")]
        }
        else if status == .interrupted { parts = [String(localized: "Interrupted [Chat Layout]")] }
        else if status == .usageLimit { parts = [String(localized: "Usage Limit")] }
        else if AssistantEntries.saysSupervisorReview(todo, status: status, now: .now) { parts = [ReviewBadge.supervisorReview] }
        else if resting, review == .pendingReview || review == .needsUser { parts = [todo.reviewBadge?.label ?? label] }
        else { parts = [label] }
        if status == .waiting, let waits = store.waitLine(todo) { parts.append(waits) }
        if agents > 1 { parts.append(String(localized: "\(agents) agents")) }
        return parts.joined(separator: " · ")
    }

    static func tint(_ status: AssistantEntries.Status, open: ActionTray?) -> Color? {
        switch status {
        case .failed, .interrupted: Theme.danger
        case .usageLimit: Theme.cautionText
        case .needsYou: AgentState.needsYou.tone.text
        default: open == .needsYou ? AgentState.needsYou.tone.text : nil
        }
    }

    static func subtitle(_ todo: TodoItem, status: AssistantEntries.Status, lead: Session?, activity: AssistantTrayActivity, starting: Bool, store: TasksStore) -> String? {
        func one(_ text: String?) -> String? {
            let t = Fmt.plain(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            return t.isEmpty ? nil : t
        }
        switch status {
        case .usageLimit:
            let reason = one(lead?.turnError)
            let when = lead?.usageLimitWhen()
            return [reason, when].compactMap { $0 }.joined(separator: " · ").nilIfEmpty
        case .interrupted:
            return one(TurnErrorReason.of(lead) ?? lead?.turnError)
        case .notStarted:
            return starting ? String(localized: "Starting the agent") : nil
        case .failed:
            // in plain words; the raw error is the task's details' (#8237)
            return store.startFailureRow(todo)
        case .needsYou:
            // what it asks; else, finished work held for the owner, what holds it (the web's gate line); else the generic word
            let interactions = store.interactions(todo)
            return TaskAsk.line(interactions) ?? (todo.delivery?.waitsForOwner == true ? one(todo.delivery?.gate) : nil)
                ?? TaskAsk.waitingLine(interactions)
        case .working, .waiting:
            return activity.isActive ? nil : one(TaskNow(lead: lead, working: status == .working)?.text)
        case .unread, .followUp:
            // stopped short of done: what the completion check said is missing (#3180), else the Agent's last words
            if let why = todo.stoppedReason(working: false) {
                return why.isEmpty ? String(localized: "Stopped, not done yet") : String(localized: "Stopped, not done yet · \(why)")
            }
            return one(lead?.lastText)
        case .done:
            return one(lead?.lastText)
        }
    }

    static func finishedLine(_ todo: TodoItem, conversation: String, store: TasksStore) -> String? {
        let receipt = store.feed(todo.origin ?? conversation).last { $0.kind == .receipt && $0.ref == todo.id && !$0.failed }?.summary
        for text in [todo.supervision?.latestReview?.note, todo.doneReason, receipt, store.leadSession(todo)?.lastText] {
            let t = Fmt.plain(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if !t.isEmpty { return t }
        }
        return nil
    }

    static func see(_ todo: TodoItem, store: TasksStore) {
        guard AppModel.shared.hubFeatures.contains(TodoSeen.feature) else { return }
        // the task's own Agents, as the row has them: the bar never reads every session (AllSessionsReadersTests)
        let t = TodoTriageLogic.triage(todo, lookup: TodosLogic.makeSessionLookup(store.sessions(todo)), now: .now)
        guard AssistantEntries.showsJustFinished(todo, t, now: .now) else { return }
        Task { try? await TodoStore.shared.setSeen(id: todo.id, true, after: t.last) }
    }
}

private enum ActionTrayMark {
    case ask
    case verifyDot
    case needsYou
    case task(inNeedsYou: Bool, status: AssistantEntries.Status, state: TaskState, activityActive: Bool, starting: Bool)
    case agent(isWaiting: Bool, activityActive: Bool, backgroundWaiting: Bool, state: AgentState)
    case plan
    case message(isMail: Bool)
    case finished(fresh: Bool)
    case shelved
}

private struct ActionTrayMarkView: View {
    let kind: ActionTrayMark

    var body: some View {
        switch kind {
        case .ask:
            ThemedIcon(Theme.Icon.askFirst).font(Theme.Font.labelStrong).foregroundStyle(AgentState.needsYou.tone.text)
        case .verifyDot:
            Circle()
                .fill(Theme.caution)
                .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                .accessibilityIdentifier("action-tray.verify-mark")
        case .needsYou:
            TaskMark(state: .needsYou)
        case .task(let inNeedsYou, let status, let state, let activityActive, let starting):
            if !inNeedsYou && (activityActive || status == .working) {
                WorkingIndicator().accessibilityIdentifier("action-tray.working-mark")
            } else if status == .waiting {
                ThemedIcon(Theme.Icon.backgroundWaiting).font(Theme.Font.labelStrong)
                    .foregroundStyle(StatusPalette.backgroundWaiting.dot)
                    .accessibilityIdentifier("action-tray.waiting-mark")
            } else if status == .usageLimit {
                ThemedIcon(Theme.Icon.backgroundWaiting).font(Theme.Font.labelStrong).foregroundStyle(Theme.caution)
                    .accessibilityIdentifier("action-tray.limit-mark")
            } else if status == .interrupted {
                ThemedIcon(Theme.Icon.infoFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
                    .accessibilityIdentifier("action-tray.interrupted-mark")
            } else if status == .notStarted, starting {
                StartingMark().accessibilityIdentifier("action-tray.starting-mark")
            } else if status == .notStarted {
                StatusDot(state: .offline, size: Theme.Size.dotL)
                    .accessibilityIdentifier("action-tray.not-started-mark")
            } else {
                TaskMark(state: state)
            }
        case .agent(let isWaiting, let activityActive, let backgroundWaiting, let state):
            if !isWaiting && (activityActive || !backgroundWaiting) {
                WorkingIndicator().accessibilityIdentifier("action-tray.working-mark")
            } else {
                StatusDot(state: state, size: Theme.Size.dotL, waiting: backgroundWaiting)
                    .accessibilityIdentifier(backgroundWaiting ? "action-tray.waiting-mark" : "action-tray.state-mark")
            }
        case .plan:
            ThemedIcon(Theme.Icon.taskPlan).font(Theme.Font.labelStrong).foregroundStyle(Theme.accent)
        case .message(let isMail):
            ThemedIcon(isMail ? Theme.Icon.mail : Theme.Icon.groupChat).font(Theme.Font.labelStrong).foregroundStyle(Theme.loop)
        case .finished(let fresh):
            if fresh {
                StatusDot(state: .unread, size: Theme.Size.dotL).accessibilityIdentifier("action-tray.new-mark")
            } else {
                TaskMark(state: .done)
            }
        case .shelved:
            ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
        }
    }
}

/// Non-generic wrapper around `TaskRowLine` so tray rows never leak nested mark generics into parent types.
private struct ActionTrayLineView: View {
    let title: String
    let detail: String
    var tint: Color? = nil
    var subtitle: String? = nil
    var subtitleTint: Color? = nil
    var subtitleLines: Int? = 1
    var trail: TaskRowTrail = .open
    var activity: AssistantTrayActivity = .init()
    let mark: ActionTrayMark

    var body: some View {
        TaskRowLine(
            title: title,
            detail: detail,
            tint: tint,
            subtitle: subtitle,
            subtitleTint: subtitleTint,
            subtitleLines: subtitleLines,
            trail: trail,
            activity: activity,
            mark: { ActionTrayMarkView(kind: mark) }
        )
    }
}

/// Non-generic fold/expand header view shared by all expandable tray rows (extracts existing `opening` header).
private struct ActionTrayOpeningHeader: View {
    let id: String
    let title: String
    let detail: String
    var tint: Color? = AgentState.needsYou.tone.text
    let subtitle: String?
    var subtitleTint: Color? = nil
    var subtitleLines: Int? = 1
    var keepsSubtitle: Bool = false
    let mark: ActionTrayMark
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let isOpen = expanded.contains(id)
        Button {
            Haptics.tap()
            if !isOpen {
                drawn.insert(id)
                if id.hasPrefix("plan:"), planChoices[id] == nil { planChoices[id] = PlanChoices() }
            }
            withAnimation(Theme.Motion.state) {
                if isOpen {
                    expanded.remove(id)
                    // a plan card is not kept: its choices are in `planChoices`, and a folded card would go on reading the stores
                    if id.hasPrefix("plan:") { drawn.remove(id) }
                } else {
                    // one plan at a time: its Start / Edit / Don't Start are the bar under the list, and there is one bar
                    if id.hasPrefix("plan:") {
                        for other in expanded where other.hasPrefix("plan:") { expanded.remove(other); drawn.remove(other) }
                    }
                    expanded.insert(id)
                }
            }
        } label: {
            ActionTrayLineView(
                title: title,
                detail: detail,
                tint: tint,
                subtitle: isOpen && !keepsSubtitle ? nil : subtitle,
                subtitleTint: subtitleTint,
                subtitleLines: subtitleLines,
                trail: isOpen ? .expanded : .folded,
                mark: mark
            )
        }
        .buttonStyle(.plain)
        .accessibilityValue(isOpen ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier(isOpen ? "action-tray.row.open" : "action-tray.row")
    }
}

/// Flat concrete view for Retry / Continue / Remove actions under a task tray row (#8237).
private struct ActionTrayActionsView: View {
    let todo: TodoItem
    let status: AssistantEntries.Status
    let lead: Session?
    @Binding var removing: TodoItem?

    private var store: TasksStore { .shared }

    var body: some View {
        let retry = status == .failed && store.state(todo) == .failed
        let invalid = TurnErrorReason.invalid(lead)
        let resume = !invalid && (status == .interrupted || status == .usageLimit && lead.map { !$0.usageLimitContinues } == true)
        if retry {
            HStack(spacing: Theme.Space.s) {
                Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    if let task = store.planTask(todo) { TaskShellQuestion(todo: todo, task: task) }
                    TaskRetryButtons(todo: todo, idPrefix: "action-tray", remove: { store.askRemove(todo, pending: $removing) })
                }
            }
            .font(Theme.Font.captionStrong)
            .padding(.horizontal, Theme.Space.m)
            .padding(.bottom, Theme.Space.s)
        } else if resume || status == .failed {
            let busy = store.busyRetries.contains(todo.id)
            HStack(spacing: Theme.Space.s) {
                // under the words: as wide as the row's mark and the gap after it
                Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                if resume {
                    Button { Task { await store.retry(todo) } } label: {
                        Text("Continue").lineLimit(1)
                            .opacity(busy ? 0 : 1).overlay { if busy { ProgressView().controlSize(.small) } }
                    }
                    .themedButton(prominent: true)
                    .disabled(busy)
                    .accessibilityIdentifier("action-tray.continue")
                }
                if status == .failed {
                    Button { store.askRemove(todo, pending: $removing) } label: {
                        Text("Remove [Task Sheets 6135d4]").lineLimit(1)
                    }
                    .themedButton()
                    .accessibilityIdentifier("action-tray.remove")
                }
            }
            .font(Theme.Font.captionStrong)
            .padding(.horizontal, Theme.Space.m)
            .padding(.bottom, Theme.Space.s)
        }
    }
}

private struct ActionTrayHeaderView: View {
    let title: String
    let tray: ActionTray
    let content: ActionTrayContent
    let conversation: String
    let pipelineActiveCount: Int
    let pipelineNeedsCount: Int
    @Binding var open: ActionTray?
    @Binding var acceptAllConfirmation: AcceptAllVerifications.Request?
    let acceptingAll: AcceptAllVerifications.Request?

    private var store: TasksStore { .shared }

    var body: some View {
        // The count uses the quiet ink that still reads at 4.5:1 (#25573).
        let heading = HStack(spacing: Theme.Space.xs) {
            (Text(title).foregroundStyle(.primary)
                + Text(CountBadge.text(content.count(tray)).map { " · \($0)" } ?? "").foregroundStyle(Theme.Reply.secondaryInk))
                .font(Theme.Font.sectionHeader).monospacedDigit().lineLimit(1)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("action-tray.title")
            if tray == .running, pipelineActiveCount > 0 {
                Text(pipelineNeedsCount > 0
                     ? String(localized: "\(pipelineActiveCount) pipelines · \(pipelineNeedsCount) need action")
                     : String(localized: "\(pipelineActiveCount) pipelines"))
                    .font(Theme.Font.label)
                    .foregroundStyle(pipelineNeedsCount > 0 ? Theme.cautionText : Theme.accent)
                    .monospacedDigit()
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.xs)
                    .padding(.vertical, Theme.Space.xxs)
                    .background(Theme.Fill.chip, in: .capsule)
                    .accessibilityIdentifier("action-tray.pipeline-pulse")
            }
        }
        let finished = finishedLink
        let board = Button {
            open = nil
            TaskNavigationRouter.shared.showBoard = true
        } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text("All Tasks [Action Tray]").lineLimit(1)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.caption)
            }
            .font(Theme.Font.captionMedium).foregroundStyle(.secondary).fixedSize()
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.board")
        let close = Button {
            withAnimation(Theme.Motion.state) { open = nil }
        } label: {
            ThemedIcon(Theme.Icon.close).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                .contentShape(.rect)
                .tapTargetOutset(.all)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Close")
        .accessibilityIdentifier("action-tray.close")

        let batch = acceptingAll?.conversation == conversation ? acceptingAll : content.verificationBatch
        if tray == .verify, let batch {
            let accept = acceptAllButton(batch)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) {
                    heading.fixedSize()
                    Spacer(minLength: Theme.Space.s)
                    finished
                    accept
                    board
                    close
                }
                VStack(alignment: .trailing, spacing: Theme.Space.flush) {
                    HStack(spacing: Theme.Space.s) {
                        heading
                        Spacer(minLength: Theme.Space.s)
                        finished
                        close
                    }
                    HStack(spacing: Theme.Space.s) {
                        accept
                        board
                    }
                }
            }
        } else {
            HStack(spacing: Theme.Space.s) {
                heading
                Spacer(minLength: Theme.Space.s)
                finished
                if tray != .summary { board }
                close
            }
        }
    }

    @ViewBuilder private var finishedLink: some View {
        if content.offersFinishedLink(for: tray) {
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.state) { open = .finished }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if content.finished.contains(where: \.fresh) {
                        StatusDot(state: .unread, size: Theme.Size.dot)
                    }
                    Text(ActionTray.finished.title)
                    if let text = CountBadge.text(content.count(.finished)) { Text(text).monospacedDigit() }
                }
                .dockCapsule()
                .fixedSize()
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("action-tray.finished-link")
        }
    }

    private func acceptAllButton(_ request: AcceptAllVerifications.Request) -> some View {
        Button {
            Haptics.tap()
            acceptAllConfirmation = request
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if acceptingAll != nil {
                    ProgressView().controlSize(.mini).tint(Theme.onSolid).accessibilityHidden(true)
                }
                Text("Accept All \(request.items.count)")
            }
            .dockCapsule(.selected)
            .fixedSize()
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(acceptingAll != nil)
        .accessibilityValue(acceptingAll == nil ? Text(verbatim: "") : Text("Working"))
        .accessibilityIdentifier("action-tray.accept-all")
    }
}

struct ActionTrayPanelView: View {
    let tray: ActionTray
    let content: ActionTrayContent
    let conversation: String
    let key: SessionKey?
    let dock: QuestionDockState?
    let pipelineActiveCount: Int
    let pipelineNeedsCount: Int
    @Binding var open: ActionTray?
    @Binding var listHeight: CGFloat
    @Binding var removing: TodoItem?
    @Binding var acceptAllConfirmation: AcceptAllVerifications.Request?
    let acceptingAll: AcceptAllVerifications.Request?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let rows = content.rows(tray)
        // Summary's tray is named by its card (#25535): "While you were away · 3".
        let title = tray == .summary ? content.summary?.view.title.flatMap { $0.isEmpty ? nil : $0 } ?? tray.title : tray.title
        let empty = tray == .summary ? content.summary == nil : rows.isEmpty && (tray != .running || content.shelved.isEmpty)
        let pinned = tray == .needsYou ? pinnedPlan(rows) : nil
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayHeaderView(
                title: title,
                tray: tray,
                content: content,
                conversation: conversation,
                pipelineActiveCount: pipelineActiveCount,
                pipelineNeedsCount: pipelineNeedsCount,
                open: $open,
                acceptAllConfirmation: $acceptAllConfirmation,
                acceptingAll: acceptingAll
            )
            .tapTargetHeight()
            .padding(.leading, Theme.Space.m)
            .padding(.trailing, Theme.Space.s)
            if empty {
                Text(tray.empty).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.bottom, Theme.Space.m)
                    .accessibilityIdentifier("action-tray.empty")
            } else {
                let cap = min(listHeight, tray == .summary ? Theme.Size.box380 : listCap(pinned: pinned != nil))
                ActionTrayListView(
                    tray: tray,
                    content: content,
                    rows: rows,
                    cap: cap,
                    conversation: conversation,
                    key: key,
                    dock: dock,
                    open: $open,
                    listHeight: $listHeight,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                .padding(.bottom, Theme.Space.xs)
                if let (plan, choices) = pinned {
                    Divider().padding(.horizontal, Theme.Space.m)
                    PlanActions(plan: plan, choices: choices)
                        .padding(.horizontal, Theme.Space.l)
                        .padding(.vertical, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.plan-actions")
                }
            }
        }
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-tray.\(tray.rawValue)")
    }

    private func listCap(pinned: Bool) -> CGFloat {
        expanded.isEmpty ? Theme.Size.box280 : Theme.Size.box380 + (pinned ? Theme.Size.box56 : 0)
    }

    private func pinnedPlan(_ rows: [ActionTrayContent.Row]) -> (TaskPlan, PlanChoices)? {
        for row in rows {
            guard case .entry(.plan(let id)) = row, expanded.contains("plan:" + id), let choices = planChoices["plan:" + id],
                  let plan = store.plans[id], plan.isPendingStart else { continue }
            return (plan, choices)
        }
        return nil
    }
}

private struct ActionTrayListView: View {
    let tray: ActionTray
    let content: ActionTrayContent
    let rows: [ActionTrayContent.Row]
    let cap: CGFloat
    let conversation: String
    let key: SessionKey?
    let dock: QuestionDockState?
    @Binding var open: ActionTray?
    @Binding var listHeight: CGFloat
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        // As tall as its rows; past the cap they scroll inside the tray, the bar stays where it is.
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    if tray == .needsYou, !content.needsYouGroups.isEmpty {
                        ForEach(content.needsYouGroups) { group in
                            if let title = group.title {
                                // The tray's own header style: a group reads as a section of the tray.
                                Text(title).font(Theme.Font.sectionHeader).foregroundStyle(.secondary).lineLimit(1)
                                    .padding(.horizontal, Theme.Space.m)
                                    .padding(.top, Theme.Space.s)
                                    .accessibilityAddTraits(.isHeader)
                                    .accessibilityIdentifier("action-tray.group")
                            }
                            ForEach(group.rows) { item in
                                ActionTrayRowView(
                                    row: item,
                                    starting: content.starting,
                                    placementWaits: content.placementWaits,
                                    conversation: conversation,
                                    dock: dock,
                                    open: $open,
                                    removing: $removing,
                                    expanded: $expanded,
                                    drawn: $drawn,
                                    planChoices: $planChoices
                                )
                            }
                        }
                    } else if tray == .finished {
                        ForEach(content.finished) { item in
                            ActionTrayFinishedRowView(item: item, conversation: conversation, open: $open, removing: $removing)
                        }
                    } else if tray == .summary, let card = content.summary {
                        ActionTraySummaryBodyView(card: card, conversation: conversation, key: key)
                    } else {
                        ForEach(rows) { item in
                            ActionTrayRowView(
                                row: item,
                                starting: content.starting,
                                placementWaits: content.placementWaits,
                                conversation: conversation,
                                dock: dock,
                                open: $open,
                                removing: $removing,
                                expanded: $expanded,
                                drawn: $drawn,
                                planChoices: $planChoices
                            )
                        }
                    }
                    if tray == .running, !content.shelved.isEmpty {
                        ActionTrayShelvedLineView(count: content.shelved.count, open: $open)
                    }
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { listHeight = $0 }
            }
            .scrollBounceBehavior(.basedOnSize)
            // A row that opened in place scrolls to the top of the tray: its card is taller than the tray.
            .onChange(of: expanded) { old, new in
                guard let id = new.subtracting(old).first else { return }
                withAnimation(Theme.Motion.state) { proxy.scrollTo(id, anchor: .top) }
            }
            .frame(height: cap)
            // a row the cap cuts fades out above the bar instead of being sliced
            .mask {
                let fade = listHeight > cap && cap > 0 ? min(1, Theme.Space.xxl / cap) : 0
                LinearGradient(stops: [.init(color: .black, location: 1 - fade), .init(color: .black.opacity(fade == 0 ? 1 : 0), location: 1)],
                               startPoint: .top, endPoint: .bottom)
            }
        }
    }
}

private struct ActionTraySummaryBodyView: View {
    let card: ExtensionAssistantView
    let conversation: String
    let key: SessionKey?

    var body: some View {
        let scope = AssistantActionBar.summaryScope(conversation, key: key)
        let location = AssistantCardLocation(key: card.id, scope: scope)
        let status = SummaryCard.status(card.view)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if !status.isEmpty {
                Text(status).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).lineLimit(1)
                    .accessibilityIdentifier("action-tray.summary-status")
            }
            InteractiveAssistantViewCard(
                view: card.view,
                version: card.version,
                registered: AppModel.shared.features(scope.group).contains("assistant_views"),
                location: location,
                deps: .live(location)
            )
            .environment(\.assistantCardPinned, true)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-tray.summary-card")
    }
}

private struct ActionTrayShelvedLineView: View {
    let count: Int
    @Binding var open: ActionTray?

    var body: some View {
        Button {
            open = nil
            TaskNavigationRouter.shared.showBoard = true
        } label: {
            ActionTrayLineView(title: StateName.todoInactive, detail: "\(count)", trail: .none, mark: .shelved)
                .foregroundStyle(.secondary)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.shelved")
    }
}

private struct ActionTrayFinishedRowView: View {
    let item: AssistantEntries.Finished
    let conversation: String
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?

    private var store: TasksStore { .shared }

    var body: some View {
        if case .task(let id, _, _) = item.row, let todo = store.todos[id] {
            Button {
                open = nil
                TaskNavigationRouter.shared.detailTask = id
                if item.fresh { ActionTrayFormatting.see(todo, store: store) }
            } label: {
                ActionTrayLineView(
                    title: todo.title,
                    detail: item.fresh ? TodoSection.justDone.title : TaskState.done.label,
                    tint: item.fresh ? AgentState.unread.tone.text : nil,
                    subtitle: ActionTrayFormatting.finishedLine(todo, conversation: conversation, store: store),
                    trail: .open,
                    mark: .finished(fresh: item.fresh)
                )
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier(item.fresh ? "action-tray.finished-row.new" : "action-tray.finished-row")
            .contextMenu { TaskRemoveMenuItem(todo: todo, state: .done, pending: $removing) }
        }
    }
}

private struct ActionTrayRowView: View {
    let row: ActionTrayContent.Row
    let starting: Set<String>
    let placementWaits: [String: String]
    let conversation: String
    let dock: QuestionDockState?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        switch row {
        case .ask(let ask):
            ActionTrayAskRowView(ask: ask, dock: dock, open: $open)
        case .entry(let entry):
            ActionTrayEntryView(
                entry: entry,
                starting: starting,
                placementWaits: placementWaits,
                conversation: conversation,
                open: $open,
                removing: $removing,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
        }
    }
}

private struct ActionTrayAskRowView: View {
    let ask: ActionTrayContent.Ask
    let dock: QuestionDockState?
    @Binding var open: ActionTray?

    var body: some View {
        // The card itself is right below the bar: the row closes the tray to show it.
        Button {
            withAnimation(Theme.Motion.state) {
                open = nil
                dock?.show(ask.id) // the pager, on that card (#12831)
            }
        } label: {
            ActionTrayLineView(
                title: ask.title,
                detail: StateName.needsYou.text,
                tint: AgentState.needsYou.tone.text,
                trail: .open,
                mark: .ask
            )
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.ask")
    }
}

private struct ActionTrayEntryView: View {
    let entry: AssistantEntries.Row
    let starting: Set<String>
    let placementWaits: [String: String]
    let conversation: String
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        switch entry {
        case .task(let id, let status, let agents):
            ActionTrayTaskEntryView(
                rowID: entry.id,
                todoID: id,
                status: status,
                agents: agents,
                starting: starting,
                placementWaits: placementWaits,
                open: $open,
                removing: $removing,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
        case .agent(let agent):
            ActionTrayAgentRowView(agent: agent, open: $open)
        case .plan(let id):
            ActionTrayPlanRowView(rowID: entry.id, planID: id, expanded: $expanded, drawn: $drawn, planChoices: $planChoices)
        case .message(let feedID, let itemID):
            ActionTrayMessageRowView(rowID: entry.id, feedID: feedID, itemID: itemID, conversation: conversation,
                                     expanded: $expanded, drawn: $drawn, planChoices: $planChoices)
        }
    }
}

private struct ActionTrayTaskEntryView: View {
    let rowID: String
    let todoID: String
    let status: AssistantEntries.Status
    let agents: Int
    let starting: Set<String>
    let placementWaits: [String: String]
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        if let todo = store.todos[todoID] {
            let state = status.taskState
            let isStarting = starting.contains(todoID)
            let activity = AssistantTrayActivity(sessions: store.sessions(todo))
            if AssistantEntries.isCalmUserCheck(todo) {
                ActionTrayCalmVerifyRowView(
                    rowID: rowID,
                    todo: todo,
                    open: $open,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else if let ask = todo.openAsk, todo.effectiveDoneAt == nil {
                ActionTrayTodoAskRowView(
                    rowID: rowID,
                    todo: todo,
                    ask: ask,
                    open: $open,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else if open == .needsYou {
                ActionTrayNeedsYouTaskRowView(
                    rowID: rowID,
                    todo: todo,
                    status: status,
                    state: state,
                    agents: agents,
                    isStarting: isStarting,
                    activity: activity,
                    placementWait: placementWaits[todoID],
                    open: $open,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else {
                ActionTrayInProgressTaskRowView(
                    rowID: rowID,
                    todo: todo,
                    status: status,
                    state: state,
                    agents: agents,
                    isStarting: isStarting,
                    activity: activity,
                    placementWait: placementWaits[todoID],
                    open: $open,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            }
        }
    }
}

private struct ActionTrayCalmVerifyRowView: View {
    let rowID: String
    let todo: TodoItem
    @Binding var open: ActionTray?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let ask = todo.openAsk
        let recheck = todo.supervision?.acceptanceRecheck
        let summary = recheck?.headline ?? ToVerifyPresentation.summary(todo: todo, ask: ask, row: ask?.row(for: todo)).text
        let rowDetail = recheck != nil ? TaskSupervision.AcceptanceRecheck.waitingBadge : String(localized: "To Verify")
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: rowDetail,
                tint: nil,
                subtitle: summary,
                mark: .verifyDot,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                ToVerifyCardView(todo: todo, ask: ask, group: AppModel.shared.hub?.group ?? "", open: {
                    open = nil
                    TaskNavigationRouter.shared.openTask(todo.id)
                }, showsTitle: false)
                .padding(.horizontal, Theme.Space.m)
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
    }
}

private struct ActionTrayTodoAskRowView: View {
    let rowID: String
    let todo: TodoItem
    let ask: TodoAsk
    @Binding var open: ActionTray?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let brief = ask.row(for: todo)
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: brief.isDecision ? String(localized: "Decision") : String(localized: "To Verify"),
                subtitle: ask.verdict,
                mark: .needsYou,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                TodoAskRow(todo: todo, ask: ask, group: AppModel.shared.hub?.group ?? "", deferrable: true, showsTitle: false,
                           openedChat: { open = nil })
                .padding(.horizontal, Theme.Space.m)
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
    }
}

private struct ActionTrayNeedsYouTaskRowView: View {
    let rowID: String
    let todo: TodoItem
    let status: AssistantEntries.Status
    let state: TaskState
    let agents: Int
    let isStarting: Bool
    let activity: AssistantTrayActivity
    let placementWait: String?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let lead = store.leadSession(todo)
        let computedSubtitle = ActionTrayFormatting.subtitle(todo, status: status, lead: lead, activity: activity, starting: isStarting, store: store)
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: activity.isActive && status == .waiting
                    ? StateName.working.text
                    : ActionTrayFormatting.detail(todo, status: status, agents: agents, starting: isStarting, store: store),
                tint: ActionTrayFormatting.tint(status, open: open),
                subtitle: placementWait ?? computedSubtitle,
                subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                keepsSubtitle: true,
                mark: .task(inNeedsYou: open == .needsYou, status: status, state: state, activityActive: activity.isActive, starting: isStarting),
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                VStack(alignment: .leading, spacing: 0) {
                    if let wait = store.waitLine(todo), status == .waiting, wait != computedSubtitle {
                        Text(wait).font(Theme.Font.caption).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(.leading, Theme.Space.m + Theme.Size.markM + Theme.Space.s)
                            .padding(.trailing, Theme.Space.m)
                            .padding(.bottom, Theme.Space.s)
                            .accessibilityIdentifier("action-tray.wait-line")
                    }
                    ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
                    if todo.delivery?.waitsForOwner == true, todo.effectiveDoneAt == nil, status != .interrupted {
                        HStack(spacing: Theme.Space.s) {
                            Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                            TrayMarkDone(todo: todo)
                        }
                        .font(Theme.Font.captionStrong)
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.bottom, Theme.Space.s)
                    }
                    TrayOpenTaskButton {
                        open = nil
                        TaskNavigationRouter.shared.openTask(todo.id)
                    }
                }
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
        .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
    }
}

private struct ActionTrayInProgressTaskRowView: View {
    let rowID: String
    let todo: TodoItem
    let status: AssistantEntries.Status
    let state: TaskState
    let agents: Int
    let isStarting: Bool
    let activity: AssistantTrayActivity
    let placementWait: String?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let lead = store.leadSession(todo)
        let children = AppModel.shared.assistantShown != nil
            ? store.todos.values.filter { AppModel.shared.sameManager($0.manager, todo.manager) }
            : Array(store.todos.values)
        let steps = RowSteps(todo: todo, lead: lead, children: children, state: { store.state($0) }, usageLimit: status == .usageLimit)
        let said = placementWait ?? ActionTrayFormatting.subtitle(todo, status: status, lead: lead, activity: activity, starting: isStarting, store: store)
        let doing = (status == .working || status == .waiting) && placementWait == nil
            ? steps.summary ?? (steps.opens ? nil : said) : said
        let detailWord = activity.isActive && status == .waiting
            ? StateName.working.text
            : ActionTrayFormatting.detail(todo, status: status, agents: agents, starting: isStarting, store: store)
        let mark = ActionTrayMark.task(inNeedsYou: open == .needsYou, status: status, state: state, activityActive: activity.isActive, starting: isStarting)
        if steps.opens {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: todo.title,
                    detail: detailWord,
                    tint: ActionTrayFormatting.tint(status, open: open),
                    subtitle: steps.line(doing),
                    subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                    subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                    keepsSubtitle: true,
                    mark: mark,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    VStack(alignment: .leading, spacing: 0) {
                        RolePipelineMiniRailIfPresent(todo: todo, status: status)
                        ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
                        RowStepsView(steps: steps, onOpenTask: {
                            open = nil
                            TaskNavigationRouter.shared.openTask(todo.id)
                        }, onOpenSubtask: { sub in
                            open = nil
                            TaskNavigationRouter.shared.openTask(sub)
                        })
                    }
                    .padding(.bottom, Theme.Space.xs)
                    .frame(height: isOpen ? nil : 0, alignment: .top)
                    .clipped()
                    .opacity(isOpen ? 1 : 0)
                    .allowsHitTesting(isOpen)
                    .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
            .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
        } else {
            VStack(alignment: .leading, spacing: 0) {
                Button {
                    open = nil
                    TaskNavigationRouter.shared.detailTask = todo.id
                } label: {
                    ActionTrayLineView(
                        title: todo.title,
                        detail: detailWord,
                        tint: ActionTrayFormatting.tint(status, open: open),
                        subtitle: steps.line(doing),
                        subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                        subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                        trail: .open,
                        activity: activity,
                        mark: mark
                    )
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("action-tray.task")
                .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
                RolePipelineMiniRailIfPresent(todo: todo, status: status)
                ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
            }
        }
    }
}

private struct ActionTrayAgentRowView: View {
    let agent: DockAgent
    @Binding var open: ActionTray?

    var body: some View {
        Button {
            open = nil
            TaskNavigationRouter.shared.detailAgent = agent.key
        } label: {
            ActionTrayLineView(
                title: agent.title,
                detail: agent.isWaiting ? StateName.needsYou.text : (agent.backgroundWaiting && !agent.activity.isActive ? StateName.taskWaiting.text : StateName.working.text),
                tint: agent.isWaiting ? AgentState.needsYou.tone.text : nil,
                trail: .open,
                activity: agent.activity,
                mark: .agent(isWaiting: agent.isWaiting, activityActive: agent.activity.isActive, backgroundWaiting: agent.backgroundWaiting, state: agent.state)
            )
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.agent")
    }
}

private struct ActionTrayPlanRowView: View {
    let rowID: String
    let planID: String
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        if let plan = TasksStore.shared.plans[planID], let first = plan.tasks.first {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: first.title,
                    detail: plan.tasks.count > 1 ? String(localized: "\(plan.tasks.count) tasks") : String(localized: "Plan"),
                    subtitle: [TaskPlace.machineName(first.machine), first.project].filter { !$0.isEmpty }.joined(separator: " · "),
                    mark: .plan,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    PlanCard(plan: plan, choices: planChoices[rowID], actionsPinned: planChoices[rowID] != nil)
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.bottom, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.plan")
                        .frame(height: isOpen ? nil : 0, alignment: .top)
                        .clipped()
                        .opacity(isOpen ? 1 : 0)
                        .allowsHitTesting(isOpen)
                        .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
        }
    }
}

private struct ActionTrayMessageRowView: View {
    let rowID: String
    let feedID: String
    let itemID: String
    let conversation: String
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        if let item = TasksStore.shared.feed(conversation).first(where: { $0.id == feedID }) {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: [item.sender, item.chat].compactMap { $0?.isEmpty == false ? $0 : nil }.joined(separator: " · "),
                    detail: String(localized: "Draft Reply"),
                    subtitle: (item.text ?? "").split(separator: "\n").first.map(String.init),
                    mark: .message(isMail: item.source == "mail"),
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    MessageCard(item: item, itemID: itemID)
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.bottom, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.message")
                        .frame(height: isOpen ? nil : 0, alignment: .top)
                        .clipped()
                        .opacity(isOpen ? 1 : 0)
                        .allowsHitTesting(isOpen)
                        .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
        }
    }
}

/// A task whose Agent is on its way up: a hollow circle with the caution dot in it.
private struct StartingMark: View {
    var body: some View {
        Circle().strokeBorder(.secondary, lineWidth: Theme.Size.lineMedium)
            .scaledFrame(width: Theme.Size.dotL, height: Theme.Size.dotL)
            .overlay { Circle().fill(Theme.caution).scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS) }
            .accessibilityLabel(String(localized: "Starting [Task Views d14c3a]"))
    }
}

private extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

extension AssistantTrayActivity {
    /// Workflow phase first, with other work on a separate line when activity is mixed.
    var subtitle: String { [workflowSubtitle, otherSubtitle].filter { !$0.isEmpty }.joined(separator: " · ") }

    var workflowSubtitle: String {
        guard workflowCount > 0 else { return "" }
        return ([String(localized: "Background workflow")] + (workflows.first.map { [$0.phase ?? $0.title] } ?? []))
            .joined(separator: " · ")
    }

    var otherSubtitle: String {
        var parts: [String] = []
        if backgroundTasks > 0 { parts.append(String(localized: "\(backgroundTasks) background tasks running")) }
        if subagents > 0 { parts.append(String(localized: "\(subagents) subagents running")) }
        if parts.isEmpty, workflowCount == 0, reportedBackgroundWork { return String(localized: "Working (Background)") }
        return parts.joined(separator: " · ")
    }
}

/// A tray's activity subtitle: even a long phase cannot cut the workflow's done/started counts.
struct AssistantTrayActivityLine: View {
    var activity: AssistantTrayActivity

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if activity.workflowCount > 0 {
                HStack(spacing: Theme.Space.xs) {
                    Text(activity.workflowSubtitle).lineLimit(1).truncationMode(.tail)
                    if let counts = activity.workflows.first?.counts {
                        Text("· " + counts).monospacedDigit().lineLimit(1).fixedSize()
                            .layoutPriority(1)
                            .accessibilityIdentifier("action-tray.workflow-progress")
                    }
                    if activity.workflowCount > 1 {
                        Text(String(localized: " · and \(activity.workflowCount - 1) more")).lineLimit(1).fixedSize()
                    }
                }
            }
            if !activity.otherSubtitle.isEmpty {
                Text(activity.otherSubtitle).lineLimit(1)
            }
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("action-tray.activity")
    }
}
