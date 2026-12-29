import Foundation
import Observation
import PersonaKit
import PersonaWire
#if canImport(UIKit)
import UIKit
#endif

/// Task presentation for the hub-level group's assistant conversations (docs/assistant/unified-entry.md): todos come from
/// TodoStore's shared index; plans and each conversation's feed stay here. Feeds refresh when shown and on
/// reconnect, with assistant_feed and task_plan events keeping them current. A task's agents come from AppModel's
/// sessions and interactions, so a card follows them like the Agents page does.
@MainActor @Observable
final class TasksStore {
    static let shared = TasksStore(viewStore: .shared, navigation: .shared)

    /// UI navigation routing state for task sheets, pushed details, task board, and action-bar trays.
    @ObservationIgnored let navigation: TaskNavigationRouter

    var todos: [String: TodoItem] { todoStore.byID }
    var views: [String: TodoSummary] { todoStore.views }
    /// `TodoStore.supersededFailedStarts(now:)` for `todos`, worked out once per list (#40471); nil when the list holds an
    /// id twice, where a set worked out from `todos` could differ, and the caller works it out as before.
    func supersededFailedStarts(now: Date) -> Set<String>? {
        todoStore.listsEachTodoOnce ? todoStore.supersededFailedStarts(now: now) : nil
    }
    private(set) var plans: [String: TaskPlan] = [:]
    /// Conversation id -> its feed, oldest first.
    private(set) var feeds: [String: [FeedItem]] = [:]
    /// Conversation id → its live task cards (`task_cards` on the feed response), oldest first.
    private(set) var taskCards: [String: [FeedTaskCard]] = [:]
    /// Conversation id -> the exclusive wire `clear_floor_seq` reported by its feed responses (nil when none is active).
    private(set) var feedClearFloorSeqs: [String: Int] = [:]
    /// Conversation id → the task the next message goes straight to (Message “xx”), set by @ or Message.
    var routes: [String: String] = [:]
    /// Thin forwarding compatibility accessors backed by `TaskNavigationRouter`.
    var detailTask: String? {
        get { navigation.detailTask }
        set { navigation.detailTask = newValue }
    }
    var detailTaskAgent: SessionKey? { navigation.detailTaskAgent }
    var detailAgent: SessionKey? {
        get { navigation.detailAgent }
        set { navigation.detailAgent = newValue }
    }
    var fullAgent: SessionKey? {
        get { navigation.fullAgent }
        set { navigation.fullAgent = newValue }
    }
    var showBoard: Bool {
        get { navigation.showBoard }
        set { navigation.showBoard = newValue }
    }
    var trayRequest: TrayRequest? {
        get { navigation.trayRequest }
        set { navigation.trayRequest = newValue }
    }
    var openAfterBoard: String? {
        get { navigation.openAfterBoard }
        set { navigation.openAfterBoard = newValue }
    }
    var openAgentAfterBoard: SessionKey? {
        get { navigation.openAgentAfterBoard }
        set { navigation.openAgentAfterBoard = newValue }
    }
    /// Feed card IDs put off with Later, sent here, or refused as handled elsewhere (409 inbox_item_done).
    /// A new draft with the same Inbox reference has its own decision state. Private so a view can only ask by the card
    /// itself (`isLater`), never by its Inbox reference (#6002).
    private var laterMessages: Set<String> = []
    private(set) var sentMessages: Set<String> = []
    private(set) var filedMessages: Set<String> = []
    /// Decision rounds put off with Later, for this session only (`decisionKey`), and the ones Don't handle took out of
    /// Needs You, with their receipts, until the hub's list says so itself.
    private(set) var laterDecisions: Set<String> = []
    private(set) var dismissedDecisions: [String: String] = [:]
    /// Tasks whose decision is being dismissed or restored, and whose retry is out (their buttons take no second tap).
    private(set) var busyDecisions: Set<String> = []
    private(set) var busyRetries: Set<String> = []
    /// Quick results (QuickResult.callID) the user took back with Undo.
    private(set) var undone: Set<String> = []
    /// Plans being started or dismissed (their card shows it and takes no second tap).
    private(set) var busyPlans: Set<String> = []
    /// Open plans whose last Start attempt was refused as overlapping an existing to-do (`code: "plan_overlap"`).
    private(set) var planOverlaps: [String: PlanOverlapNotice] = [:]
    /// Send, dismissal and Undo share admission for the exact feed card.
    private(set) var busyMessages: Set<String> = []
    /// A bounded read stopped before its frozen recovery cursor completed; the next refresh resumes it.
    private(set) var feedRecoveryPending: Set<String> = []
    var error: String?

    private var earlierFeeds: [String: [FeedItem]] = [:]
    /// Authoritative feed `timeline_entries` display metadata per conversation, kept in session memory only.
    private(set) var feedTimelineEntries: [String: [TimelineEntryMeta]] = [:]
    /// Monotonic version per conversation bumped whenever `feedTimelineEntries` changes.
    private(set) var feedTimelineEntriesVersion: [String: Int] = [:]
    @ObservationIgnored private var earlierCursors: [String: String] = [:]
    @ObservationIgnored private var feedFloors: [String: Date] = [:]
    @ObservationIgnored private var awaitingFeedFloor: Set<String> = []
    @ObservationIgnored private var feedWindows: [String: UUID] = [:]
    @ObservationIgnored private var feedCursors: [String: String] = [:]
    @ObservationIgnored private var feedAPIs: [String: APIClient] = [:]
    @ObservationIgnored private var messageWrites: [String: UInt] = [:]
    @ObservationIgnored private var planWrites: [String: UInt] = [:]
    @ObservationIgnored private let showToast: (Toast) -> Void
    @ObservationIgnored private let sessionLookup: (@MainActor (SessionKey) -> Session?)?
    @ObservationIgnored private let openTodoHandler: (@MainActor (String) -> Void)?
    @ObservationIgnored private let openURLHandler: (@MainActor (URL) -> Void)?
    @ObservationIgnored private let todoStore: TodoStore
    /// `taskAgents()`'s last set and the list revision it was gathered from.
    @ObservationIgnored private var taskAgentsKept: (revision: UInt64, keys: Set<TaskAgents.Key>)?
    #if DEBUG
    /// How many times `taskAgents()` gathered its set rather than reusing it (tests).
    @ObservationIgnored private(set) var taskAgentsGathered = 0
    #endif
    @ObservationIgnored private let viewStore: AssistantViewsStore
    @ObservationIgnored private var generation: UInt = 0
    @ObservationIgnored private var loading: [String: Task<Void, Never>] = [:]
    /// Per-conversation fencing so `forget(conversation:group:)` drops stale pages even before the next load.
    @ObservationIgnored private var conversationGenerations: [String: UInt] = [:]
    /// Permanently forgotten conversations fail closed against late frames, pages and reconnects until `forget()`.
    @ObservationIgnored private var forgottenConversations: Set<String> = []
    @ObservationIgnored private var forgottenOrder: [String] = []
    /// Deletion guards scoped to one `(group, conversation)` reference. A session id can stay live on another group
    /// after one reference is deleted, so the global set is reserved for when no reference remains.
    @ObservationIgnored private var forgottenGroupConversations: Set<GroupConversationKey> = []
    @ObservationIgnored private var forgottenGroupOrder: [GroupConversationKey] = []
    private static let forgottenLimit = 4096
    /// Stable `(group, conversation)` tombstone key used for group-scoped deletion guards.
    private struct GroupConversationKey: Hashable {
        let group: String
        let conversation: String
    }
    /// Conversation id -> the group its cached feed belongs to (used to clean up a removed group).
    @ObservationIgnored private var feedGroups: [String: String] = [:]
    /// Conversation id -> cached card ids first observed through a live WebSocket push and not yet returned by an
    /// authoritative HTTP feed load. Per-card so a timeline rebuilt after eviction can tell loaded pre-clear rows
    /// from out-of-order live post-clear cards without downgrading an already-loaded row.
    @ObservationIgnored private var liveOnlyFeedCardIDs: [String: Set<String>] = [:]
    /// Conversation id → the day its Today card was asked for (once a day).
    @ObservationIgnored private var todayAsked: [String: String] = [:]

    init(todoStore: TodoStore = .shared, viewStore: AssistantViewsStore = AssistantViewsStore(),
         navigation: TaskNavigationRouter = TaskNavigationRouter(),
         toast: @escaping (Toast) -> Void = { AppModel.shared.toast = $0 },
         sessionLookup: (@MainActor (SessionKey) -> Session?)? = nil,
         openTodo: (@MainActor (String) -> Void)? = nil,
         openURL: (@MainActor (URL) -> Void)? = nil) {
        self.todoStore = todoStore
        self.viewStore = viewStore
        self.navigation = navigation
        self.showToast = toast
        self.sessionLookup = sessionLookup
        self.openTodoHandler = openTodo
        self.openURLHandler = openURL
    }

    /// Entering or leaving Demo Mode, or another hub: nothing of the other side may show.
    func forget() {
        generation &+= 1
        for task in loading.values { task.cancel() }
        loading = [:]
        viewStore.forget()
        plans = [:]
        feeds = [:]
        taskCards = [:]
        feedClearFloorSeqs = [:]
        ChatTimelineU7Store.shared.resetAll()
        routes = [:]
        navigation.reset()
        undone = []
        error = nil
        todayAsked = [:]
        busyPlans = []
        planOverlaps = [:]
        busyMessages = []
        laterMessages = []
        laterDecisions = []
        dismissedDecisions = [:]
        busyDecisions = []
        busyRetries = []
        sentMessages = []
        filedMessages = []
        feedAPIs = [:]
        feedCursors = [:]
        earlierFeeds = [:]
        feedTimelineEntries = [:]
        feedTimelineEntriesVersion = [:]
        earlierCursors = [:]
        awaitingFeedFloor = []
        feedFloors = [:]
        feedWindows = [:]
        feedRecoveryPending = []
        messageWrites = [:]
        planWrites = [:]
        conversationGenerations = [:]
        forgottenConversations = []
        forgottenOrder = []
        forgottenGroupConversations = []
        forgottenGroupOrder = []
        feedGroups = [:]
        liveOnlyFeedCardIDs = [:]
    }

    private func isForgotten(_ conversation: String, group: String = "") -> Bool {
        if forgottenConversations.contains(conversation) { return true }
        return forgottenGroupConversations.contains(
            GroupConversationKey(group: group, conversation: conversation)
        )
    }

    private func conversationTicket(_ conversation: String) -> UInt {
        conversationGenerations[conversation, default: 0]
    }

    private func rememberForgotten(_ conversation: String) {
        guard forgottenConversations.insert(conversation).inserted else { return }
        forgottenOrder.append(conversation)
        if forgottenOrder.count > Self.forgottenLimit {
            forgottenConversations.remove(forgottenOrder.removeFirst())
        }
        // The global guard supersedes every narrower group guard for the same conversation.
        let remaining = forgottenGroupOrder.filter { $0.conversation != conversation }
        if remaining.count != forgottenGroupOrder.count {
            forgottenGroupOrder = remaining
            forgottenGroupConversations = Set(remaining)
        }
    }

    private func rememberGroupForgotten(_ group: String, _ conversation: String) {
        let key = GroupConversationKey(group: group, conversation: conversation)
        guard forgottenGroupConversations.insert(key).inserted else { return }
        forgottenGroupOrder.append(key)
        if forgottenGroupOrder.count > Self.forgottenLimit {
            forgottenGroupConversations.remove(forgottenGroupOrder.removeFirst())
        }
    }

    /// Drops every cached entry for one conversation and fences its in-flight loads. The feed cache is keyed by
    /// session id, so callers decide whether the conversation remains live on another retained reference.
    private func clearConversationState(_ conversation: String, group: String) {
        conversationGenerations[conversation, default: 0] &+= 1
        loading[conversation]?.cancel()
        loading[conversation] = nil
        feeds[conversation] = nil
        taskCards[conversation] = nil
        feedClearFloorSeqs[conversation] = nil
        earlierFeeds[conversation] = nil
        feedTimelineEntries[conversation] = nil
        feedTimelineEntriesVersion[conversation, default: 0] &+= 1
        earlierCursors[conversation] = nil
        feedFloors[conversation] = nil
        awaitingFeedFloor.remove(conversation)
        feedWindows[conversation] = nil
        feedCursors[conversation] = nil
        feedAPIs[conversation] = nil
        feedRecoveryPending.remove(conversation)
        todayAsked[conversation] = nil
        feedGroups[conversation] = nil
        liveOnlyFeedCardIDs[conversation] = nil
        viewStore.forget(conversation: conversation, group: group)
    }

    /// Permanent user deletion for one reference: reject late frames and loads from its group. When the session id is
    /// still retained by another chat key or machine row, only that group's guard is installed and the shared timeline
    /// survives; otherwise the global guard and U7 tombstone apply until `forget()`.
    func forget(conversation: String, group: String) {
        forget(conversation: conversation, group: group, keepingTimeline: false)
    }

    func forget(conversation: String, group: String, keepingTimeline: Bool) {
        clearConversationState(conversation, group: group)
        if keepingTimeline {
            rememberGroupForgotten(group, conversation)
        } else {
            rememberForgotten(conversation)
            ChatTimelineU7Store.shared.forget(conversation)
        }
    }

    /// Group removal is cache invalidation, not user deletion: fence in-flight loads and drop state without installing
    /// a tombstone, so a reconnect, re-pair or session re-apply reopens the conversation normally.
    func invalidateForGroupRemoval(conversation: String, group: String) {
        clearConversationState(conversation, group: group)
        ChatTimelineU7Store.shared.resetTimeline(conversation)
    }

    /// Removes group-scoped deletion guards for groups that went away, matching `AppModel`'s reset of its
    /// deleted-conversation keys for the same removed groups.
    func forgetGroupTombstones(_ groups: Set<String>) {
        guard !groups.isEmpty else { return }
        let remaining = forgottenGroupOrder.filter { !groups.contains($0.group) }
        guard remaining.count != forgottenGroupOrder.count else { return }
        forgottenGroupOrder = remaining
        forgottenGroupConversations = Set(remaining)
    }

    /// Cached feed conversations belonging to one of the given groups, with the group each was loaded from.
    func feedConversations(inGroups groups: Set<String>) -> [(conversation: String, group: String)] {
        feedGroups.compactMap { conversation, group in
            guard groups.contains(group), !isForgotten(conversation, group: group) else { return nil }
            return (conversation, group)
        }
    }

    /// Full Screen in the detail sheet: delegated to `TaskNavigationRouter`.
    func expand(_ key: SessionKey) {
        navigation.expand(key)
    }

    /// A dispatch link opens only its task: delegated to `TaskNavigationRouter`.
    func openDispatchedTask(_ id: String, agent: SessionKey?, pushAgent: Bool) {
        navigation.openDispatchedTask(id, agent: agent, pushAgent: pushAgent)
    }

    /// The detail asked for as a value for a stack's path: delegated to `TaskNavigationRouter`.
    func takeDetail() -> TaskDetailRoute? {
        navigation.takeDetail()
    }

    // MARK: Loading

    func reloadTodos(api: APIClient? = nil) {
        todoStore.reload(api: api)
    }

    /// Pulls a conversation's feed (what came since the newest item it has, page after page: FeedPaging) and the todos.
    @discardableResult
    func load(_ conversation: String, refreshTodos: Bool = true, api injected: APIClient? = nil) -> Task<Void, Never>? {
        guard let api = injected ?? feedAPIs[conversation] ?? AppModel.shared.api else { return nil }
        let group = api.group
        guard !isForgotten(conversation, group: group) else { return nil }
        // Pin the owner while this conversation is shown; Undo must not follow a later manager selection.
        feedAPIs[conversation] = api.manager(api.managerID ?? api.shownManager)
        feedGroups[conversation] = group
        if let task = loading[conversation] { return task }
        // The list is the hub's, not the conversation's: read again only when it may be stale (#41256).
        if refreshTodos { todoStore.conversationOpened(api: injected) }
        let first = feeds[conversation]?.last?.at
        let planManager = Self.planOwner(for: api)
        var readingPlans = planWrites
        let window = feedWindows[conversation]
        let ticket = generation
        let conversationGeneration = conversationTicket(conversation)
        let task = Task {
            defer {
                if generation == ticket, feedWindows[conversation] == window,
                   conversationGenerations[conversation, default: 0] == conversationGeneration,
                   !isForgotten(conversation, group: group) {
                    loading[conversation] = nil
                }
            }
            guard !isForgotten(conversation, group: group),
                  conversationGenerations[conversation, default: 0] == conversationGeneration else { return }
            var since = first
            var cursor = feedCursors[conversation]
            var pager = CursorPager(maxPages: FeedPaging.maxPages, initialCursor: cursor)
            for _ in 0..<FeedPaging.maxPages {
                let writes = messageWrites
                let res: APIClient.FeedResponse
                do {
                    let wantTimelineMeta = AppModel.shared.historySupportsFoldClasses(for: group)
                    res = try await api.feed(conversation: conversation, since: since, cursor: cursor,
                                             timelineMeta: wantTimelineMeta)
                } catch let error as APIError where error.status == 400 && cursor != nil {
                    guard !Task.isCancelled, generation == ticket, feedWindows[conversation] == window,
                          conversationGenerations[conversation, default: 0] == conversationGeneration,
                          !isForgotten(conversation, group: group) else { return }
                    // A cursor from before a remote clear is invalid at the hub. Read a fresh window.
                    cursor = nil
                    since = nil
                    feedCursors[conversation] = nil
                    pager.reset()
                    continue
                } catch { return }
                guard !Task.isCancelled, generation == ticket, feedWindows[conversation] == window,
                      conversationGenerations[conversation, default: 0] == conversationGeneration,
                      !isForgotten(conversation, group: group) else { return }
                if let floor = res.clearFloorAt, floor != feedFloors[conversation] {
                    guard floor >= (feedFloors[conversation] ?? .distantPast) else { return }
                    ChatTimelineU7Store.shared.recordClearBoundary(
                        conversation, clearFloorSeq: res.clearFloorSeq, clearFloorAt: floor
                    )
                    resetFeedContents(conversation, group: group)
                    feedFloors[conversation] = floor
                    if since != nil || cursor != nil {
                        since = nil
                        cursor = nil
                        pager.reset()
                        continue
                    }
                }
                if awaitingFeedFloor.contains(conversation), res.clearFloorAt == nil { return }
                awaitingFeedFloor.remove(conversation)
                if let seq = res.clearFloorSeq { recordFeedClearFloorSeq(conversation, group: group, seq: seq) }
                // A legacy hub ignores cursor; restart its timestamp request rather than applying that unrelated page.
                if cursor != nil, res.nextCursor == nil {
                    cursor = nil
                    feedCursors[conversation] = nil
                    pager.reset()
                    continue
                }
                // The cards' snapshot comes whole with every page: what an event missed comes back here.
                receiveSnapshot(res, conversation: conversation, group: group)
                let items = res.items.filter {
                    $0.conversation == conversation && writes[$0.id] == messageWrites[$0.id]
                }
                for item in items { viewStore.receive(item, group: group) }
                mergePlans(res, conversation: conversation, group: group, manager: planManager,
                           writes: &readingPlans, beforeClear: false)
                recordTimelineEntries(res.timelineEntries, for: conversation, group: group)
                merge(items, into: conversation, group: group)
                if let next = res.nextCursor {
                    guard !next.isEmpty else {
                        feedCursors[conversation] = nil
                        feedRecoveryPending.remove(conversation)
                        return
                    }
                    feedRecoveryPending.insert(conversation)
                    guard next != cursor, pager.markVisited(next) else {
                        feedCursors[conversation] = nil
                        incompleteFeed()
                        return
                    }
                    cursor = next
                    feedCursors[conversation] = next
                    continue
                }
                guard let next = FeedPaging.next(after: res.items, since: since) else {
                    feedRecoveryPending.remove(conversation)
                    return
                }
                since = next
            }
            if cursor != nil { incompleteFeed() }
        }
        loading[conversation] = task
        return task
    }

    /// The operation receipt or the transcript stream superseded the feed's previous window.
    func resetFeedAfterClear(
        _ conversation: String, group: String, at floor: Date?, clearFloorSeq: Int? = nil, api: APIClient?
    ) {
        guard !isForgotten(conversation, group: group) else { return }
        if let floor, let current = feedFloors[conversation], floor <= current { return }
        loading[conversation]?.cancel()
        loading[conversation] = nil
        feedWindows[conversation] = UUID()
        ChatTimelineU7Store.shared.recordClearBoundary(
            conversation, clearFloorSeq: clearFloorSeq, clearFloorAt: floor
        )
        resetFeedContents(conversation, group: group)
        if let floor {
            feedFloors[conversation] = floor
            awaitingFeedFloor.remove(conversation)
        } else {
            awaitingFeedFloor.insert(conversation)
        }
        load(conversation, refreshTodos: false, api: api)
    }

    private func resetFeedContents(_ conversation: String, group: String) {
        guard !isForgotten(conversation, group: group) else { return }
        feedGroups[conversation] = group
        feeds[conversation] = []
        liveOnlyFeedCardIDs[conversation] = nil
        taskCards[conversation] = nil
        feedClearFloorSeqs[conversation] = nil
        earlierFeeds[conversation] = nil
        feedTimelineEntries[conversation] = nil
        feedTimelineEntriesVersion[conversation, default: 0] &+= 1
        earlierCursors[conversation] = nil
        feedCursors[conversation] = nil
        feedRecoveryPending.remove(conversation)
        ChatTimelineU7Store.shared.resetFeedForClear(conversation)
        viewStore.forget(conversation: conversation, group: group)
    }

    private func recordFeedClearFloorSeq(_ conversation: String, group: String, seq: Int) {
        guard !isForgotten(conversation, group: group), seq >= 0 else { return }
        if let current = feedClearFloorSeqs[conversation], seq <= current { return }
        feedClearFloorSeqs[conversation] = seq
        ChatTimelineU7Store.shared.recordClearFloorSeq(conversation, seq)
    }

    /// The exclusive wire `clear_floor_seq` of the conversation's current feed generation; nil when none is active.
    func feedClearFloorSeq(for conversation: String) -> Int? {
        feedClearFloorSeqs[conversation]
    }

    /// Applies an authoritative branch rewind to the conversation's live U7 timeline and refreshes its feed snapshot
    /// (the hub pruned retracted cards and may return replacement rows).
    func resetFeedAfterRewind(
        _ conversation: String, group: String, items: [Item], toTurn: Int64, hasMore: Bool,
        api: APIClient?, evidence: U7.RewindEvidence? = nil
    ) {
        guard !isForgotten(conversation, group: group) else { return }
        feedGroups[conversation] = group
        ChatTimelineU7Store.shared.applyBranchRewind(
            conversation: conversation, items: items, cards: feeds[conversation] ?? [],
            toTurn: evidence?.toTurn ?? toTurn, hasMore: hasMore,
            liveCardIDs: liveOnlyFeedCardIDs[conversation] ?? [], evidence: evidence
        )
        loading[conversation]?.cancel()
        loading[conversation] = nil
        feedWindows[conversation] = UUID()
        feeds[conversation] = []
        liveOnlyFeedCardIDs[conversation] = nil
        earlierFeeds[conversation] = nil
        earlierCursors[conversation] = nil
        feedCursors[conversation] = nil
        feedRecoveryPending.remove(conversation)
        viewStore.forget(conversation: conversation, group: group)
        load(conversation, refreshTodos: false, api: api)
    }

    /// Reconciles one remote transcript rewind detected on the live timeline: prunes retired cards from the cached
    /// feed and reloads the authoritative post-rewind feed window.
    func reconcileFeedAfterRemoteRewind(_ conversation: String) {
        let group = feedGroups[conversation] ?? ""
        guard !isForgotten(conversation, group: group) else { return }
        func prune(_ list: [FeedItem]) -> [FeedItem] {
            list.filter { !ChatTimelineU7Store.shared.cardIsRetiredByActiveRewind(conversation, card: $0) }
        }
        if let list = feeds[conversation] {
            let kept = prune(list)
            if kept.count != list.count { feeds[conversation] = kept }
        }
        if let list = earlierFeeds[conversation] {
            let kept = prune(list)
            if kept.count != list.count { earlierFeeds[conversation] = kept }
        }
        guard feeds[conversation] != nil || feedGroups[conversation] != nil else { return }
        loading[conversation]?.cancel()
        loading[conversation] = nil
        feedWindows[conversation] = UUID()
        feeds[conversation] = []
        liveOnlyFeedCardIDs[conversation] = nil
        feedCursors[conversation] = nil
        feedRecoveryPending.remove(conversation)
        load(conversation, refreshTodos: false, api: feedAPIs[conversation])
    }

    func loadEarlierFeed(_ conversation: String, api: APIClient) async throws {
        let group = api.group
        guard !isForgotten(conversation, group: group) else { return }
        feedGroups[conversation] = group
        let window = feedWindows[conversation]
        let ticket = generation
        let conversationGeneration = conversationTicket(conversation)
        var cursor = earlierCursors[conversation]
        if cursor == "" { return }
        let planManager = Self.planOwner(for: api)
        var readingPlans = planWrites
        var pager = CursorPager(maxPages: FeedPaging.maxPages, initialCursor: cursor)
        while true {
            let wantTimelineMeta = AppModel.shared.historySupportsFoldClasses(for: group)
            let res = try await api.feed(conversation: conversation, cursor: cursor,
                                         beforeClear: true, timelineMeta: wantTimelineMeta)
            try Task.checkCancellation()
            guard generation == ticket, feedWindows[conversation] == window,
                  conversationGenerations[conversation, default: 0] == conversationGeneration,
                  !isForgotten(conversation, group: group) else { return }
            guard let floor = res.clearFloorAt, !awaitingFeedFloor.contains(conversation), floor == feedFloors[conversation] else {
                throw EarlierFeedError.windowChanged
            }
            receiveSnapshot(res, conversation: conversation, group: group)
            recordTimelineEntries(res.timelineEntries, for: conversation, group: group)
            let items = res.items.filter { $0.conversation == conversation }
            for item in items { viewStore.receive(item, group: api.group) }
            mergePlans(res, conversation: conversation, group: group, manager: planManager,
                       writes: &readingPlans, beforeClear: true)
            var combined = Dictionary((earlierFeeds[conversation] ?? []).map { ($0.id, $0) }, uniquingKeysWith: { _, latest in latest })
            for item in items { combined[item.id] = item }
            earlierFeeds[conversation] = combined.values.sorted { ($0.at, $0.id) < ($1.at, $1.id) }
            switch pager.advance(nextCursor: res.nextCursor) {
            case .finished:
                earlierCursors[conversation] = ""
                return
            case .next(let next):
                cursor = next
                earlierCursors[conversation] = next
            case .cycle, .pageLimitReached:
                throw EarlierFeedError.incomplete
            }
        }
    }

    nonisolated private enum EarlierFeedError: Error { case windowChanged, incomplete }

    /// Mirrors Web `upsertTaskCards`: newest update per card id, kept in card time order.
    nonisolated static func upsertTaskCards(_ previous: [FeedTaskCard], _ incoming: [FeedTaskCard]) -> [FeedTaskCard] {
        guard !incoming.isEmpty else { return previous }
        var byID = Dictionary(previous.map { ($0.id, $0) }, uniquingKeysWith: { _, latest in latest })
        for card in incoming {
            if let old = byID[card.id] {
                let oldAt = old.updatedAt ?? .distantPast
                let newAt = card.updatedAt ?? .distantPast
                guard newAt >= oldAt else { continue }
                var merged = card
                if merged.at == nil { merged.at = old.at }
                byID[card.id] = merged
            } else {
                byID[card.id] = card
            }
        }
        return byID.values.sorted { a, b in
            let atA = a.at ?? .distantPast
            let atB = b.at ?? .distantPast
            return atA != atB ? atA < atB : a.id < b.id
        }
    }

    private func receiveSnapshot(_ res: APIClient.FeedResponse, conversation: String, group: String) {
        if let cards = res.taskCards, !cards.isEmpty {
            taskCards[conversation] = Self.upsertTaskCards(taskCards[conversation] ?? [], cards)
        }
        viewStore.receive(res.views ?? [:], conversation: conversation, group: group)
        viewStore.receiveActions(res.viewActions ?? [:], conversation: conversation, group: group)
        viewStore.receiveBlocks(res.viewBlocks ?? [], conversation: conversation, group: group)
    }

    private func incompleteFeed() {
        let message = String(localized: "Task updates aren't fully loaded. Refresh to continue.")
        error = message
        showToast(Toast(message, style: .error))
    }

    /// The (re)connect: every conversation shown so far, again.
    @discardableResult
    func reconnected(api: APIClient? = nil) -> [Task<Void, Never>] {
        feeds.keys.filter { conversation in
            let group = feedGroups[conversation] ?? api?.group ?? ""
            return !isForgotten(conversation, group: group)
        }.compactMap { conversation in
            let group = feedGroups[conversation] ?? api?.group ?? ""
            return load(conversation, refreshTodos: false, api: feedAPIs[conversation] ?? api)
        }
    }

    func received(_ item: FeedItem, group: String = "", manager: String? = nil) {
        guard !isForgotten(item.conversation, group: group) else { return }
        feedGroups[item.conversation] = group
        // An authoritative push or write receipt wins over a snapshot already in flight, including a no-op Undo.
        if item.kind == .message { messageWrites[item.id, default: 0] &+= 1 }
        if !awaitingFeedFloor.contains(item.conversation) {
            let survivesFence = !item.hasCausalFields
                || ChatTimelineU7Store.shared.cardSurvivesClearFence(item.conversation, item)
            let afterFloor = item.at > (feedFloors[item.conversation] ?? .distantPast)
            if let index = earlierFeeds[item.conversation]?.firstIndex(where: { $0.id == item.id }) {
                earlierFeeds[item.conversation]?[index] = item
                viewStore.receive(item, group: group)
            } else if afterFloor || (survivesFence && (item.causalEpoch ?? 0) > 0 && (item.causalSeq ?? 0) > 0
                && ChatTimelineU7Store.shared.timeline(for: item.conversation).hasConfirmedFeedClearFence) {
                let retiredByRewind = ChatTimelineU7Store.shared.cardIsRetiredByActiveRewind(
                    item.conversation, card: item
                )
                if survivesFence && !retiredByRewind {
                    viewStore.receive(item, group: group)
                    merge([item], into: item.conversation, group: group, live: true)
                }
            }
        }
        // As a `todos` push: spaced, and only when the hub's revision moved (`TodoStore.pushed`). A plan waiting for the
        // owner's Start reads at once: its tasks' rows are what the owner is about to look at.
        if item.kind == .plan || item.kind == .task || item.kind == .receipt || item.kind == .review || item.kind == .report {
            todoStore.pushed(now: item.kind == .plan && item.plan?.isPendingStart == true)
        }
        if item.kind == .task, let id = item.ref, todoStore.byID[id] == nil {
            todoStore.ensureTodo(id, writeSeq: item.todoWriteSeq)
        }
        if item.kind == .plan, var plan = item.plan {
            if plan.manager == nil { plan.manager = manager }
            received(plan)
        }
    }

    private static func planOwner(for api: APIClient) -> String? {
        let roster = AppModel.shared.managerRosters[api.group]
        return api.managerID ?? api.shownManager ?? (roster?.isMulti == true ? roster?.defaultID : nil)
    }

    private func mergePlans(_ response: APIClient.FeedResponse, conversation: String, group: String,
                            manager: String?, writes: inout [String: UInt], beforeClear: Bool) {
        let model = AppModel.shared
        let defaultID = model.managerRosters[group]?.defaultID
        let owner = manager ?? defaultID
        let main = (owner == defaultID ? model.assistantByGroup[group]?.main : nil)
            ?? owner.flatMap { model.assistantByManager[AppModel.managerKey(group, $0)]?.main }
        let isMain = main.map { $0 == conversation } ?? (response.pendingPlanIDs != nil)
        func unchanged(_ id: String) -> Bool {
            writes[id] == planWrites[id] && !busyPlans.contains(id)
        }
        func recordWrite(_ id: String) {
            planWrites[id, default: 0] &+= 1
            writes[id] = planWrites[id]
        }
        for (id, var plan) in response.plans ?? [:] {
            guard id == plan.id, unchanged(id), !isForgotten(plan.conversation, group: group),
                  plan.conversation == conversation || (isMain && plan.isPendingStart && plan.space != "health") else { continue }
            if plan.manager == nil { plan.manager = manager }
            if let current = plans[id] {
                guard (current.manager ?? defaultID) == (plan.manager ?? defaultID), current != plan else { continue }
                if let updated = current.updatedAt, updated > (plan.updatedAt ?? .distantPast) { continue }
                if !current.isPendingStart && plan.isPendingStart && current.updatedAt == plan.updatedAt { continue }
            }
            plans[id] = plan
            recordWrite(id)
        }
        guard isMain, !beforeClear, response.nextCursor?.isEmpty != false,
              response.pendingCursor?.isEmpty != false, let ids = response.pendingPlanIDs else { return }
        let pending = Set(ids)
        for (id, plan) in plans where (plan.manager ?? defaultID) == owner && plan.isPendingStart && plan.space != "health"
            && !pending.contains(id) && unchanged(id) {
            plans[id] = nil
            planOverlaps[id] = nil
            recordWrite(id)
        }
    }

    func received(_ plan: TaskPlan) {
        planWrites[plan.id, default: 0] &+= 1
        if plans[plan.id] != plan { plans[plan.id] = plan }
        if !plan.isPendingStart { planOverlaps[plan.id] = nil }
        // A plan can name a to-do whose `todos` notification is still in the delayed/backoff path: fetch it now.
        for task in plan.tasks {
            if let id = task.todoID, todoStore.byID[id] == nil {
                todoStore.ensureTodo(id, writeSeq: task.todoWriteSeq)
            }
        }
    }

    /// A suggested rule was answered, or is no longer offered (#5802): the plans held here drop it. The hub sends no
    /// plan event for it and a feed read brings only what came since, so nothing else would take it off them.
    func ruleSuggestionSettled(_ id: TodoDecisionRuleSuggestionID) {
        for (key, plan) in plans where plan.suggestion?.id == id {
            planWrites[key, default: 0] &+= 1
            plans[key] = plan.withoutSuggestion
        }
    }

    private func merge(_ items: [FeedItem], into conversation: String, group: String = "", live: Bool = false) {
        guard !isForgotten(conversation, group: group) else { return }
        feedGroups[conversation] = group
        let accepted = items.filter {
            (!$0.hasCausalFields || ChatTimelineU7Store.shared.cardSurvivesClearFence(conversation, $0))
                && !ChatTimelineU7Store.shared.cardIsRetiredByActiveRewind(conversation, card: $0)
        }
        guard !accepted.isEmpty else {
            if feeds[conversation] == nil { feeds[conversation] = [] }
            return
        }
        var list = feeds[conversation] ?? []
        let existingIDs = Set(list.map(\.id))
        // Replace complete items, including receipt updates (#3834) and fields removed by draft Undo.
        var indexes = Dictionary(list.enumerated().map { ($0.element.id, $0.offset) }, uniquingKeysWith: { a, _ in a })
        var changed = false
        for item in accepted {
            if let index = indexes[item.id] {
                if list[index] != item { list[index] = item; changed = true }
            } else {
                indexes[item.id] = list.count
                list.append(item)
                changed = true
            }
        }
        if changed {
            list.sort { ($0.at, $0.id) < ($1.at, $1.id) }
            feeds[conversation] = list
        }
        // Track per-card provenance: only a genuinely new causal live card is live-only, while an authoritative load
        // confirms the cards it returned and returns them to loaded provenance.
        var liveOnly = liveOnlyFeedCardIDs[conversation] ?? []
        let confirmedLoaded: Set<String>
        if live {
            for item in accepted where !existingIDs.contains(item.id)
                && ((item.causalEpoch ?? 0) > 0 || (item.causalSeq ?? 0) > 0) {
                liveOnly.insert(item.id)
            }
            confirmedLoaded = []
        } else {
            confirmedLoaded = Set(accepted.map(\.id))
            liveOnly.subtract(confirmedLoaded)
        }
        liveOnlyFeedCardIDs[conversation] = liveOnly.isEmpty ? nil : liveOnly
        ChatTimelineU7Store.shared.recordFeed(
            conversation, cards: list, liveCardIDs: liveOnly, confirmedLoadedIDs: confirmedLoaded
        )
    }

    // MARK: What a conversation shows

    /// Card ids of one conversation first observed through a live WebSocket push and not yet confirmed by an
    /// authoritative HTTP feed load; callers projecting the cached feed pass them as per-card live provenance.
    func liveOnlyCardIDs(for conversation: String) -> Set<String> {
        liveOnlyFeedCardIDs[conversation] ?? []
    }

    func feed(_ conversation: String, includeBeforeClear: Bool = false) -> [FeedItem] {
        let current = feeds[conversation] ?? []
        guard includeBeforeClear else { return current }
        return (earlierFeeds[conversation] ?? []) + current
    }

    func timelineEntries(for conversation: String) -> [TimelineEntryMeta] {
        feedTimelineEntries[conversation] ?? []
    }

    func timelineEntriesVersion(for conversation: String) -> Int {
        feedTimelineEntriesVersion[conversation] ?? 0
    }

    /// Re-fetches the conversation's feed with `timeline_meta=1` when a timeline policy activates after feed rows
    /// were already cached without display metadata.
    func refreshTimelineMeta(_ conversation: String, api injected: APIClient? = nil) {
        guard let api = injected ?? feedAPIs[conversation] ?? AppModel.shared.api,
              !isForgotten(conversation, group: api.group),
              AppModel.shared.historySupportsFoldClasses(for: api.group) else { return }
        let group = api.group
        let window = feedWindows[conversation]
        let ticket = generation
        let conversationGeneration = conversationTicket(conversation)
        Task {
            var pager = CursorPager(maxPages: FeedPaging.maxPages)
            var cursor: String?
            var collected: [TimelineEntryMeta] = []
            while true {
                guard let res = try? await api.feed(conversation: conversation, since: nil, cursor: cursor,
                                                    timelineMeta: true),
                      !Task.isCancelled, generation == ticket, feedWindows[conversation] == window,
                      conversationGenerations[conversation, default: 0] == conversationGeneration,
                      !isForgotten(conversation, group: group) else { return }
                if let entries = res.timelineEntries { collected.append(contentsOf: entries) }
                guard case .next(let next) = pager.advance(nextCursor: res.nextCursor) else { break }
                cursor = next
            }
            recordTimelineEntries(collected, for: conversation, group: group, replace: true)
        }
    }

    private func recordTimelineEntries(
        _ entries: [TimelineEntryMeta]?, for conversation: String, group: String = "", replace: Bool = false
    ) {
        guard !isForgotten(conversation, group: group) else { return }
        let incoming = entries ?? []
        if !replace && incoming.isEmpty { return }
        var byID: [TimelineEntryID: TimelineEntryMeta] = replace ? [:] : Dictionary(
            (feedTimelineEntries[conversation] ?? []).map { ($0.id, $0) },
            uniquingKeysWith: { _, newer in newer }
        )
        for entry in incoming { byID[entry.id] = entry }
        let sorted = byID.values.sorted { $0.id.rawValue < $1.id.rawValue }
        if sorted != (feedTimelineEntries[conversation] ?? []) {
            feedTimelineEntries[conversation] = sorted
            feedTimelineEntriesVersion[conversation, default: 0] &+= 1
        }
    }

    /// The tasks belonging to the conversation (by origin, current supervisor, or direction), newest first.
    func tasks(of conversation: String, shown: AssistantLists.Shown? = nil) -> [TodoItem] {
        todoStore.scopedTodos(shown: shown)
            .filter { AssistantEntries.belongsToConversation($0, conversation: conversation, everyTodo: false) }
            .sorted { ($0.createdAt ?? .distantPast) > ($1.createdAt ?? .distantPast) }
    }

    /// The agents going on that the conversation's action bar and board show besides its tasks (#1113): in the main
    /// conversation the ones no task stands for (opened by hand on the Agents page); in the others none.
    func agents(of conversation: String, shown: AssistantLists.Shown? = nil, model: AppModel = .shared) -> [DockAgent] {
        let effectiveShown = shown ?? model.assistantShown
        let samePageManager = shown == nil || model.assistantShown == nil || shown?.manager == model.assistantShown?.manager
        guard samePageManager, let main = model.assistantMain?.sessionID, conversation == main else { return [] }
        let group = model.hub?.group ?? ""
        let scopedTodos = todoStore.scopedTodos(shown: effectiveShown)
        let tasks = scopedTodos.filter { !($0.origin ?? "").isEmpty && $0.effectiveDoneAt == nil }
        let keys = Set(tasks.flatMap { t in
            t.activeAgents.map { SessionKey(group: group, machineID: $0.machineID, sessionID: $0.sessionID) }
        })
        let manual = scopedTodos.filter { ($0.origin ?? "").isEmpty }.map(\.id)
        let going = effectiveShown.map { s in model.goingAgents.filter { $0.key.group != group || s.owns($0.manager) } } ?? model.goingAgents
        return DockAgent.shown(going, conversation: conversation, main: main, group: group,
                               taskAgents: keys, manualTodos: Set(manual))
    }

    /// `task(of:) != nil` for many keys at once (the widget snapshot's rows, #40471): the active agents of the open tasks,
    /// gathered once per to-do list instead of a scan of every to-do for each key. A kept set reads nothing a view
    /// observes: its one caller, the widget snapshot, is written on `TodoStore.hubListChanged`, not by observation.
    func taskAgents() -> TaskAgents {
        let group = AppModel.shared.hub?.group ?? ""
        let revision = todoStore.todosRevision
        if let kept = taskAgentsKept, kept.revision == revision { return TaskAgents(group: group, keys: kept.keys) }
        var keys = Set<TaskAgents.Key>()
        for t in todos.values where t.origin != nil && t.effectiveDoneAt == nil {
            for a in t.activeAgents { keys.insert(.init(machine: a.machineID, session: a.sessionID)) }
        }
        #if DEBUG
        taskAgentsGathered += 1
        #endif
        taskAgentsKept = (revision, keys)
        return TaskAgents(group: group, keys: keys)
    }

    /// The task (a todo from an assistant conversation, not done) an agent works for.
    func task(of key: SessionKey) -> TodoItem? {
        guard key.group == (AppModel.shared.hub?.group ?? "") else { return nil }
        return todos.values.first { t in
            t.origin != nil && t.effectiveDoneAt == nil && t.activeAgents.contains { $0.machineID == key.machineID && $0.sessionID == key.sessionID }
        }
    }

    /// The task's agents as the app knows them now (the Agents page's sessions), with their last line and step: a card
    /// follows each new step of an agent that only runs tools (`AppModel.sessionWithLine(_:)`).
    func sessions(_ todo: TodoItem) -> [Session] {
        let group = AppModel.shared.hub?.group ?? ""
        let lookup = sessionLookup ?? { AppModel.shared.sessionWithLine($0) }
        return todo.activeAgents.compactMap { lookup(SessionKey(group: group, machineID: $0.machineID, sessionID: $0.sessionID)) }
    }

    /// Calm superseded info when a failed start is covered by a related active or finished to-do, or marked superseded
    /// by the hub's view (#21809).
    func supersededInfo(for todo: TodoItem, now: Date = .now) -> TodoSupersededInfo? {
        todoStore.supersededInfo(for: todo, now: now)
    }

    func state(_ todo: TodoItem) -> TaskState {
        if supersededInfo(for: todo) != nil { return .done }
        let state = TaskState(todo: todo, sessions: sessions(todo), view: todoStore.views[todo.id])
        // A hub from before #1077 leaves the todo open when the agent did not start; its plan still says why.
        if state == .notStarted, todo.agents.isEmpty, planError(todo) != nil { return .failed }
        if state == .notStarted, !todo.isDone, !todo.isCancelled, let rolled = activeSubtaskState(for: todo) {
            return rolled
        }
        return state
    }

    /// Rolled-up active state from the server's step view (`hasActiveStepView`) or open direct `part_of` subtasks.
    private func activeSubtaskState(for todo: TodoItem) -> TaskState? {
        var rolled = todoStore.views[todo.id]?.activeStepTaskState
        if rolled == .working { return .working }
        for child in todos.values {
            guard child.partOf == todo.id, child.id != todo.id,
                  !child.isDone, !child.isCancelled, !child.id.hasPrefix("todo_od_") else { continue }
            var childState = TaskState(todo: child, sessions: sessions(child))
            if childState == .notStarted, let viewState = todoStore.views[child.id]?.activeStepTaskState {
                childState = viewState
            }
            if childState == .working { return .working }
            if childState == .waiting || child.wait != nil { rolled = .waiting }
        }
        return rolled
    }

    /// Why the task's agent did not start: the todo's own word, else its plan's (nil while it may still start).
    func startFailure(_ todo: TodoItem) -> String? {
        if let e = todo.startError, !e.isEmpty { return e }
        return todo.agents.isEmpty ? planError(todo) : nil
    }

    /// Whether an Agent is actively being started for a to-do with no live session yet (mirrors Web's `beingStarted`
    /// and `AssistantEntries.startInFlight`, while preserving `#40210` follow-up start diagnostics).
    func isStarting(_ todo: TodoItem) -> Bool {
        let view = todoStore.views[todo.id]
        guard todo.effectiveDoneAt(view: view) == nil,
              !todo.isCancelled,
              sessions(todo).isEmpty,
              todo.wait == nil,
              todo.openAsk == nil,
              view?.isSuperseded != true,
              !todo.hasStartFailureDiagnostic,
              !todo.failedToStart(view: view),
              startFailure(todo) == nil else {
            return false
        }
        if let view {
            return view.reason == .starting
        }
        if todo.corePhase == "idle" { return false }
        if let review = todo.reviewState, review != .ongoing && review != .rework {
            return false
        }
        return AssistantEntries.startInFlight(todo, plans: plans)
    }

    private func planError(_ todo: TodoItem) -> String? {
        guard let task = planTask(todo), !task.isCoveredOrSkipped,
              let error = task.error, !error.isEmpty else { return nil }
        return error
    }

    /// The plan task behind this to-do, including one a plan took over without leaving `plan_id` on the to-do.
    func planTask(_ todo: TodoItem) -> PlanTask? { TaskStartRemedy.planTask(of: todo, in: plans) }

    func retryLauncher(_ todo: TodoItem, features: Set<String> = AppModel.shared.hubFeatures) -> String? {
        TaskStartRemedy.retryLauncher(planTask(todo), features: features)
    }

    /// Only a genuine initial failure owns a list or handoff headline. The raw diagnostic stays available to detail.
    private func startFailureHeadline(_ todo: TodoItem) -> String? {
        if todo.hasFollowUpStartDiagnostic(view: todoStore.views[todo.id]) { return nil }
        return startFailure(todo)
    }

    func startFailureRow(_ todo: TodoItem) -> String? {
        guard let failure = startFailureHeadline(todo) else { return nil }
        let task = planTask(todo)
        if let line = TaskStartRemedy.failureLine(code: task?.errorCode, args: task?.errorArgs) { return line }
        return StartFailureWords.rowLine(failure)
    }

    func startFailureCard(_ todo: TodoItem, canOpen: Bool) -> String? {
        guard let failure = startFailureHeadline(todo) else { return nil }
        let task = planTask(todo)
        if let line = TaskStartRemedy.failureLine(code: task?.errorCode, args: task?.errorArgs) {
            return String(localized: "Didn't start: \(line) [Tasks Store 38bbb7]")
        }
        return StartFailureWords.cardLine(failure, canOpen: canOpen)
    }

    /// The detail page leads with the coded short line; its raw hub error remains available under Details.
    func startFailureSummary(_ todo: TodoItem) -> String? {
        let task = planTask(todo)
        return TaskStartRemedy.failureLine(code: task?.errorCode, args: task?.errorArgs) ?? startFailure(todo)
    }

    /// A direct to-do link may arrive before its conversation's feed; read it so the coded remedy fields can appear.
    func loadStartRemedy(_ todo: TodoItem) async {
        guard planTask(todo) == nil, startFailure(todo) != nil, let origin = todo.origin, !origin.isEmpty else { return }
        await load(origin, refreshTodos: false)?.value
    }

    /// What a waiting task waits for (#3274): the first of its agents that waits to be woken, in its own words.
    func waitLine(_ todo: TodoItem) -> String? { sessions(todo).lazy.compactMap(\.waitLine).first }

    /// The task's agent to open first: the one that waits for the user, then the one working, then the latest.
    func leadSession(_ todo: TodoItem) -> Session? {
        sessions(todo).min { a, b in
            a.state.priority != b.state.priority ? a.state.priority < b.state.priority : (a.updatedAt ?? .distantPast) > (b.updatedAt ?? .distantPast)
        }
    }

    /// What the task's agents are asking the user, oldest first.
    func interactions(_ todo: TodoItem) -> [Interaction] {
        let keys = Set(sessions(todo).map(\.key))
        let model = AppModel.shared
        return model.aggregatePendingInteractions.filter { ix in
            guard keys.contains(ix.sessionKey) else { return false }
            let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? model.session(ix.sessionKey)?.manager
            return model.sameManager(owner, todo.manager)
        }
    }

    /// The main conversation's Today card, once a day: the hub makes it on the first ask and answers it after that.
    @discardableResult
    func loadToday(_ conversation: String, api injected: APIClient? = nil) -> Task<Void, Never>? {
        let day = Date.now.formatted(.iso8601.year().month().day())
        guard let api = injected ?? AppModel.shared.api, todayAsked[conversation] != day,
              !isForgotten(conversation, group: api.group) else { return nil }
        todayAsked[conversation] = day
        let group = api.group
        let ticket = generation
        return Task {
            guard generation == ticket, !isForgotten(conversation, group: group) else { return }
            let item = try? await api.today(conversation: conversation)
            guard generation == ticket, !isForgotten(conversation, group: group) else { return }
            if let item { received(item, group: group) } else { todayAsked[conversation] = nil }
        }
    }

    // MARK: Actions

    func feedAPI(for conversation: String) -> APIClient? {
        feedAPIs[conversation] ?? AppModel.shared.api
    }

    func inboxItem(for itemID: String, conversation: String) -> InboxItem? {
        cardItem(itemID, conversation: conversation)
    }

    /// Send and dismiss admit only one operation per displayed card, before their first suspension.
    func sendMessage(_ card: FeedItem, itemID: String, text: String, selectedSender: String? = nil, api injected: APIClient? = nil) async {
        guard messageState(card, itemID: itemID) == .open, !busyMessages.contains(card.id),
              let api = injected ?? feedAPIs[card.conversation] else { return }
        let ticket = beginMessage(card.id)
        defer { endMessage(card.id, generation: ticket) }
        // Keep the Inbox's optimistic filing, saved failed reply and item-wide Send lock on the existing path.
        if injected == nil, let item = cardItem(itemID, conversation: card.conversation) {
            let sent = await InboxStore.shared.send(item, text: text, card: card.id, selectedSender: selectedSender, api: api)
            guard generation == ticket else { return }
            if sent { sentMessages.insert(card.id) } else { InboxStore.shared.reload() }
            return
        }
        do {
            try await api.inboxReply(itemID, text: text, card: card.id, selectedSender: selectedSender)
            guard generation == ticket else { return }
            sentMessages.insert(card.id)
            Haptics.success()
            InboxStore.shared.reload()
        } catch let e as APIError where e.code == "inbox_item_done" {
            guard generation == ticket else { return }
            filedMessages.insert(card.id)
            InboxStore.shared.reload()
        } catch {
            guard generation == ticket else { return }
            if OutboundSenderError.isSenderInvalidationError(error) {
                OutboundSendersCache.shared.invalidateInbox(scope: api.outboundSenderScope, itemID: itemID)
            }
            let message = OutboundSenderError.localizedMessage(for: error) ?? error.localizedDescription
            showToast(Toast(String(localized: "Reply not sent: \(message)"), style: .error))
        }
    }

    @discardableResult
    func dismissMessage(_ card: FeedItem, api injected: APIClient? = nil) async -> Bool {
        guard card.kind == .message, let id = card.ref, messageState(card, itemID: id) == .open,
              !busyMessages.contains(card.id), let api = injected ?? feedAPIs[card.conversation] else { return false }
        let ticket = beginMessage(card.id)
        defer { endMessage(card.id, generation: ticket) }
        do {
            let result = try await api.dismissDraft(card.id, original: card.draft ?? "")
            guard generation == ticket else { return false }
            received(result.item, group: api.group)
            Haptics.success()
            showToast(Toast(String(localized: "Draft dismissed. Nothing was sent."), style: .success,
                            action: Toast.Action(title: String(localized: "Undo")) { [weak self] in
                                Task { await self?.undoDismissMessage(card, receipt: result.dismissalID, api: api, expectedGeneration: ticket) }
                            }, duration: Theme.Motion.draftUndo))
            return true
        } catch {
            guard generation == ticket else { return false }
            showToast(Toast(String(localized: "Couldn't dismiss draft: \(error.localizedDescription)"), style: .error))
            if let e = error as? APIError, e.status == 409 { load(card.conversation, refreshTodos: false, api: api) }
            return false
        }
    }

    @discardableResult
    func undoDismissMessage(_ card: FeedItem, receipt: String, api: APIClient, expectedGeneration: UInt? = nil) async -> Bool {
        guard !receipt.isEmpty, !busyMessages.contains(card.id),
              expectedGeneration == nil || generation == expectedGeneration else { return false }
        let ticket = beginMessage(card.id)
        defer { endMessage(card.id, generation: ticket) }
        do {
            let item = try await api.undoDraftDismissal(card.id, receipt: receipt)
            guard generation == ticket else { return false }
            received(item, group: api.group)
            laterMessages.remove(card.id)
            Haptics.tap()
            return true
        } catch {
            guard generation == ticket else { return false }
            showToast(Toast(String(localized: "Couldn't restore draft: \(error.localizedDescription)"), style: .error))
            if let e = error as? APIError, e.status == 409 { load(card.conversation, refreshTodos: false, api: api) }
            return false
        }
    }

    private func beginMessage(_ id: String) -> UInt {
        busyMessages.insert(id)
        messageWrites[id, default: 0] &+= 1
        return generation
    }

    private func endMessage(_ id: String, generation ticket: UInt) {
        guard generation == ticket else { return }
        messageWrites[id, default: 0] &+= 1
        busyMessages.remove(id)
    }

    func later(_ cardID: String) { laterMessages.insert(cardID) }
    /// Put off with Later, by the card's own id: Needs You and the chat's feed both ask this, so a card whose Inbox item
    /// (`ref`) differs from its id leaves both (#6002).
    func isLater(_ card: FeedItem) -> Bool { laterMessages.contains(card.id) }
    /// A card put off with Later, opened again (a hand-off card's one line, #5932).
    func unlater(_ cardID: String) { laterMessages.remove(cardID) }

    // MARK: Decisions (Later / Don't handle on a decision row)

    /// One round of one task's decision, as the web keys it (`decisionLaterKey`): a new round is a new question, so
    /// Later and Don't handle do not follow the task to it. Nil without a round to name. All timestamp sources use the
    /// same round-trip token, so a snapshot gaining latestReview does not rename the same round. Invalid old strings
    /// remain usable as-is; API requests still send the hub's original `review_at` string.
    nonisolated static func decisionKey(_ todo: TodoItem) -> String? {
        func canonical(_ raw: String) -> String {
            JSON.parseDate(raw).map { String($0.timeIntervalSince1970) } ?? raw
        }
        let round: String
        if let at = todo.supervision?.latestReview?.at {
            round = String(at.timeIntervalSince1970)
        } else if let raw = todo.decisionReview?.reviewAt, !raw.isEmpty {
            round = canonical(raw)
        } else if let raw = todo.ask?.askedAt, !raw.isEmpty {
            round = canonical(raw)
        } else {
            return nil
        }
        return "decision:\(todo.manager ?? ""):\(todo.id):\(round)"
    }

    /// Later puts the round off until the app starts again; nothing is written. Always possible: a to-do with no round
    /// to name is put off by an empty one, as the web keys it.
    func laterDecision(_ todo: TodoItem) {
        laterDecisions.insert(Self.laterKey(todo))
        Haptics.tap()
    }

    /// `decisionKey`, or the web's key for a to-do with no round (`decisionLaterKey`, an empty round).
    nonisolated static func laterKey(_ todo: TodoItem) -> String {
        decisionKey(todo) ?? "decision:\(todo.manager ?? ""):\(todo.id):"
    }

    /// Whether Needs You leaves this decision out: put off, or dismissed (here, or elsewhere: the hub's `dismissal_id`).
    func decisionHidden(_ todo: TodoItem) -> Bool {
        let key = Self.laterKey(todo)
        return laterDecisions.contains(key) || dismissedDecisions[key] != nil || todo.decisionDismissed ||
            todo.activeDecisionLater != nil
    }

    private func runDecisionAction(
        todoID: String,
        reloadAPI: APIClient?,
        failureToast: (Error) -> String,
        _ work: (UInt) async throws -> Void
    ) async -> Bool {
        guard !busyDecisions.contains(todoID) else { return false }
        busyDecisions.insert(todoID)
        let ticket = generation
        defer { if generation == ticket { busyDecisions.remove(todoID) } }
        do {
            try await work(ticket)
            return generation == ticket
        } catch {
            guard generation == ticket else { return false }
            showToast(Toast(failureToast(error), style: .error))
            if let e = error as? APIError, e.status == 409 { reloadTodos(api: reloadAPI) }
            return false
        }
    }

    /// Don't handle: the hub keeps the round dismissed and the task open (`POST /todos/{id}/decision-dismiss`); a toast
    /// offers Undo for a few seconds. 409: the round moved on, so the list is read again.
    @discardableResult
    func dismissDecision(_ todo: TodoItem, api injected: APIClient? = nil) async -> Bool {
        if let ask = todo.ask, ask.keptAnswer != nil { return await handBlockedAnswer(todo, ask: ask, api: injected) }
        guard let round = todo.decisionReview?.reviewAt, let key = Self.decisionKey(todo),
              let api = todoStore.client(for: todo.id, api: injected) else { return false }
        return await runDecisionAction(todoID: todo.id, reloadAPI: injected,
                                       failureToast: { String(localized: "Couldn't dismiss: \($0.localizedDescription)") }) { ticket in
            let result = try await api.dismissDecision(todo.id, reviewAt: round)
            guard generation == ticket else { return }
            let receipt = result.dismissalID ?? ""
            dismissedDecisions[key] = receipt
            laterDecisions.remove(key)
            reloadTodos(api: injected)
            Haptics.success()
            showToast(Toast(String(localized: "Decision dismissed. The task stays open."), style: .success,
                            action: receipt.isEmpty ? nil : Toast.Action(title: String(localized: "Undo")) { [weak self] in
                                Task { await self?.undoDecisionDismissal(todo, receipt: receipt, api: api, expectedGeneration: ticket) }
                            }, duration: Theme.Motion.draftUndo))
        }
    }

    /// Don't handle on a blocked round (#25490): the asks route's decline hands its kept answer to the to-do's supervisor
    /// to pass on (#25534), and the round leaves the asks. Not a dismissal: nothing to undo.
    private func handBlockedAnswer(_ todo: TodoItem, ask: TodoAsk, api injected: APIClient?) async -> Bool {
        guard let api = todoStore.client(for: todo.id, api: injected) else { return false }
        let listed = todoStore.askID(todo: todo.id, round: ask.askedAt)
        return await runDecisionAction(todoID: todo.id, reloadAPI: injected,
                                       failureToast: { String(localized: "Couldn't dismiss: \($0.localizedDescription)") }) { ticket in
            _ = try await api.answerAsk(todo: todo.id, ask: listed.isEmpty ? "todo:decision@\(ask.askedAt)" : listed,
                                        TodoAskAnswer(outcome: "decline"), opID: UUID())
            guard generation == ticket else { return }
            reloadTodos(api: injected)
            Haptics.success()
            showToast(Toast(String(localized: "Recorded. It couldn't reach the Agent, so the supervisor will pass it on [To-dos Answers]"),
                            style: .success))
        }
    }

    @discardableResult
    func undoDecisionDismissal(_ todo: TodoItem, receipt: String, api: APIClient, expectedGeneration: UInt? = nil) async -> Bool {
        guard let round = todo.decisionReview?.reviewAt, let key = Self.decisionKey(todo), !receipt.isEmpty,
              expectedGeneration == nil || generation == expectedGeneration else { return false }
        return await runDecisionAction(todoID: todo.id, reloadAPI: nil,
                                       failureToast: { String(localized: "Couldn't restore: \($0.localizedDescription)") }) { ticket in
            try await api.undoDecisionDismissal(todo.id, reviewAt: round, receipt: receipt)
            guard generation == ticket else { return }
            dismissedDecisions[key] = nil
            laterDecisions.remove(key)
            reloadTodos()
            Haptics.tap()
        }
    }

    /// Retry on a task whose agent did not start, Continue on one a model error cut off: `POST /todos/{id}/retry`.
    /// An alternative launcher is sent only to a hub that advertises it; both variants share one busy ticket.
    @discardableResult
    func retry(_ todo: TodoItem, launcher: String? = nil, features: Set<String> = AppModel.shared.hubFeatures,
               api injected: APIClient? = nil) async -> Bool {
        guard !busyRetries.contains(todo.id), let api = todoStore.client(for: todo.id, api: injected) else { return false }
        if launcher != nil, !features.contains(TaskStartRemedy.retryLauncherFeature) {
            showToast(Toast(String(localized: "This hub can't start it on another launcher yet. Update Persona on the hub, or Retry."), style: .error))
            return false
        }
        busyRetries.insert(todo.id)
        let ticket = generation
        defer { if generation == ticket { busyRetries.remove(todo.id) } }
        do {
            let result = try await api.retryTodo(todo.id, launcher: launcher)
            guard generation == ticket else { return false }
            try await todoStore.applyConfirmed(result, api: api)
            guard generation == ticket else { return false }
            Haptics.success()
            return true
        } catch let apiError as APIError where apiError.code == TodoAskRefusal.executionPermissionChanged {
            guard generation == ticket else { return false }
            showToast(Toast(String(localized: "Retry paused because the confirmed permissions can’t be verified. Review the launch settings before retrying."), style: .info))
            reloadTodos(api: injected)
            return false
        } catch {
            guard generation == ticket else { return false }
            showToast(Toast(String(localized: "Couldn't start it again: \(error.localizedDescription)"), style: .error))
            if let e = error as? APIError, e.status == 409 { reloadTodos(api: injected) }
            return false
        }
    }

    /// Answers the task's startup question. The hub restarts the task itself, so no chat message is resent here.
    func answerStart(_ todo: TodoItem, choice: String, features: Set<String> = AppModel.shared.hubFeatures,
                     api injected: APIClient? = nil) async throws {
        guard features.contains(TaskStartRemedy.answerFeature) else {
            throw APIError(status: 0, message: String(localized: "This hub can't answer this startup question yet."))
        }
        let api = try todoStore.requireClient(for: todo.id, api: injected)
        let ticket = generation
        do {
            let result = try await api.answerTaskStart(todo.id, choice: choice)
            guard generation == ticket else { return }
            if let result { try await todoStore.applyConfirmed(result, api: api) } else { reloadTodos(api: injected) }
            guard generation == ticket else { return }
            Haptics.success()
        } catch {
            guard generation == ticket else { return }
            throw error
        }
    }

    enum MessageState { case open, sent, filed, dismissed }

    func messageCard(_ card: FeedItem) -> FeedItem {
        feeds[card.conversation]?.first { $0.id == card.id } ?? card
    }

    private func cardItem(_ itemID: String, conversation: String) -> InboxItem? {
        let owner = AppModel.shared.itemManager(feedAPIs[conversation]?.managerID)
        return InboxStore.shared.items.first {
            $0.id == itemID && AppModel.shared.itemManager($0.manager) == owner
        }
    }

    func messageState(_ card: FeedItem, itemID: String) -> MessageState {
        Self.messageState(messageCard(card), inbox: cardItem(itemID, conversation: card.conversation),
                          sentHere: sentMessages.contains(card.id), refused: filedMessages.contains(card.id))
    }

    /// A dismissal belongs to this card even while its Inbox reference is still open; a future card is independent.
    nonisolated static func messageState(_ card: FeedItem, inbox item: InboxItem?, sentHere: Bool, refused: Bool) -> MessageState {
        if sentHere || card.sentAt != nil { return .sent }
        if card.dismissedAt != nil { return .dismissed }
        if let item { return item.isDone ? .filed : .open }
        return card.filedAt != nil || refused ? .filed : .open
    }

    /// Undo on a quick result: the reminder or event comes off the phone.
    func undo(_ result: QuickResult) async {
        do {
            switch result.kind {
            case .reminder: _ = try RemindersTool.remove(id: result.itemID)
            case .event: _ = try CalendarTool.remove(id: result.itemID)
            }
            undone.insert(result.callID)
            Haptics.success()
        } catch {
            AppModel.shared.toast = Toast(String(localized: "Couldn't undo: \(error.localizedDescription)"), style: .error)
        }
    }

    /// The hub's client for a plan's own routes: they name no conversation, so the plan's conversation's manager is
    /// named (`AppModel.feedManager`), whichever assistant is current.
    private func client(for plan: TaskPlan) -> APIClient? {
        let model = AppModel.shared
        return model.api?.manager(model.feedManager(of: plan.conversation, group: model.hub?.group ?? ""))
    }

    enum PlanStartResult: Equatable, Sendable {
        case started, overlap, permissionChanged, failed
    }

    func previewPlanPermissions(_ plan: TaskPlan, edits: [PlanTask]? = nil,
                                api injected: APIClient? = nil) async throws -> PlanPermissionReview {
        guard let api = injected ?? client(for: plan) else {
            throw TodoStore.notConnectedError()
        }
        return try await api.previewPlanPermissions(plan.id, edits: edits)
    }

    @discardableResult
    func start(_ plan: TaskPlan, edits: [PlanTask]? = nil, remember: Bool = false, scheduleGrant: Bool = false,
               permissions: [TaskPermissionPreview]? = nil, startReadyOnly: Bool = false, confirmUnverified: [Int] = [],
               api injected: APIClient? = nil) async -> PlanStartResult {
        guard let api = injected ?? client(for: plan), !busyPlans.contains(plan.id) else { return .failed }
        let ticket = generation
        planOverlaps[plan.id] = nil
        planWrites[plan.id, default: 0] &+= 1
        busyPlans.insert(plan.id)
        defer { if generation == ticket { busyPlans.remove(plan.id) } }
        do {
            var started = try await api.startPlan(plan.id, edits: edits, remember: remember, scheduleGrant: scheduleGrant,
                                                  permissions: permissions, startReadyOnly: startReadyOnly,
                                                  confirmUnverified: confirmUnverified)
            guard generation == ticket else { return .failed }
            if started.manager == nil { started.manager = plan.manager ?? Self.planOwner(for: api) }
            received(started)
            reloadTodos(api: injected)
            Haptics.success()
            return .started
        } catch let apiError as APIError where apiError.code == "permission_preview_changed" {
            guard generation == ticket else { return .failed }
            return .permissionChanged
        } catch let apiError as APIError where apiError.code == "plan_overlap" {
            guard generation == ticket else { return .failed }
            let notice = PlanOverlapNotice(error: apiError) ?? PlanOverlapNotice(message: apiError.message)
            planOverlaps[plan.id] = notice
            self.error = notice.message
            let action = notice.hasTarget ? Toast.Action(title: String(localized: "Open Task")) { [weak self] in
                self?.openPlanOverlap(notice)
            } : nil
            showToast(Toast(notice.message, style: .error, action: action))
            return .overlap
        } catch {
            guard generation == ticket else { return .failed }
            self.error = error.localizedDescription
            showToast(Toast(String(localized: "Didn't start: \(error.localizedDescription) [Tasks Store 38bbb7]"), style: .error))
            return .failed
        }
    }

    /// Opens the existing to-do referenced by a `plan_overlap` refusal, preferring native navigation by `todo_id` (or
    /// a parsed `/todos/<id>` URL) before falling back to opening a safe `http(s)` URL.
    func openPlanOverlap(_ notice: PlanOverlapNotice) {
        if let id = notice.todoID {
            if let openTodoHandler {
                openTodoHandler(id)
            } else {
                openExistingTodo(id)
            }
            return
        }
        if let url = notice.todoURL {
            if let openURLHandler {
                openURLHandler(url)
            } else if let opened = AppModel.shared.openOwnLink(url) {
                if case .sheet(let page) = opened { AppModel.shared.linkSheet = page }
            } else {
                #if os(iOS) || os(visionOS)
                UIApplication.shared.open(url)
                #endif
            }
        }
    }

    /// Opens the covering to-do referenced by a superseded failed start or covered plan task, reusing the same
    /// native-first routing as `openPlanOverlap` (#21809).
    func openCoveringTodo(id: String?, url: URL? = nil) {
        openPlanOverlap(PlanOverlapNotice(message: "", todoID: id, todoURL: url))
    }

    private func openExistingTodo(_ id: String) {
        if todos[id] == nil { reloadTodos() }
        let model = AppModel.shared
        if model.selectedTabNow == .assistant, let todo = todos[id],
           leadSession(todo) != nil || startFailure(todo) != nil {
            navigation.openTask(id)
        } else {
            model.linkSheet = .todo(id)
        }
    }

    /// Remove on a task that does not run: the todo goes (its agents and their chats stay on the Agents page), and with
    /// it the task's card, pill and line.
    func remove(_ todo: TodoItem) async {
        guard let api = AppModel.shared.api else { return }
        let ticket = generation
        do {
            try await todoStore.delete(id: todo.id, api: api)
            guard generation == ticket else { return }
            for (conversation, id) in routes where id == todo.id { routes[conversation] = nil }
            navigation.clearTaskIfShowing(todo.id)
            Haptics.success()
        } catch {
            guard generation == ticket else { return }
            showToast(Toast(String(localized: "Couldn't remove: \(error.localizedDescription) [Tasks Store ab04c7]"), style: .error))
        }
    }

    func dismiss(_ plan: TaskPlan) async {
        guard let api = client(for: plan), !busyPlans.contains(plan.id) else { return }
        let ticket = generation
        planWrites[plan.id, default: 0] &+= 1
        busyPlans.insert(plan.id)
        defer { if generation == ticket { busyPlans.remove(plan.id) } }
        do {
            var dismissed = try await api.dismissPlan(plan.id)
            guard generation == ticket else { return }
            if dismissed.manager == nil { dismissed.manager = plan.manager ?? Self.planOwner(for: api) }
            received(dismissed)
        } catch {
            guard generation == ticket else { return }
            showToast(Toast(error.localizedDescription, style: .error))
        }
    }

    /// Sends text straight to the task the conversation is routed to; false when there was none (send it as usual).
    func sendRouted(_ conversation: String, text: String) -> Bool {
        guard let todoID = routes[conversation], let api = AppModel.shared.api else { return false }
        routes[conversation] = nil
        let ticket = generation
        Task {
            guard generation == ticket else { return }
            do {
                let item = try await api.route(conversation: conversation, todoID: todoID, text: text)
                guard generation == ticket else { return }
                received(item, group: api.group)
            } catch {
                guard generation == ticket else { return }
                AppModel.shared.toast = Toast(String(localized: "Couldn't deliver: \(error.localizedDescription)"), style: .error)
            }
        }
        return true
    }
}

/// How a conversation's feed is read (#4642): the hub answers at most `pageSize` items after `since`, oldest first
/// (tasks.go `feedPage`), so a feed longer than that comes in pages, each after the newest of the one before, as the
/// web's `loadFeed` (#2171 / #2272) and the watch's cards read it. Without this a cold start showed only the oldest
/// 500, and the first push after it moved `since` past the rest for good.
nonisolated enum FeedPaging {
    static let pageSize = 500
    /// A bound on one load: a hub that kept answering full pages does not keep it going forever.
    static let maxPages = 40

    /// Where the next page starts after `page`, the answer to a request after `since`; nil when this was the last:
    /// a page that is not full, or one whose newest item is no later than `since` (it would come back the same).
    static func next(after page: [FeedItem], since: Date?) -> Date? {
        guard page.count >= pageSize, let newest = page.map(\.at).max() else { return nil }
        if let since, newest <= since { return nil }
        return newest
    }
}

/// The agents some open task works with (`TasksStore.taskAgents()`), on the hub group it was gathered for.
nonisolated struct TaskAgents: Sendable {
    struct Key: Hashable, Sendable {
        let machine: String
        let session: String
    }

    let group: String
    let keys: Set<Key>

    /// Whether `key` is one of them: `TasksStore.task(of:) != nil`.
    func contains(_ key: SessionKey) -> Bool {
        key.group == group && keys.contains(Key(machine: key.machineID, session: key.sessionID))
    }
}
