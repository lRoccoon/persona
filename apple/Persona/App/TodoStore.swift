import Foundation
import Observation
import PersonaWire
import UIKit

private nonisolated struct CoreDetailTarget: Sendable {
    var item: TodoItem
    var client: APIClient
    var version: CoreDetailVersion
}

/// The version a Core detail row was fetched at. `updatedAt` can stay frozen while a supervisor raises a decision, so
/// the waiting-state scalars that move with that transition are part of the key (#42750).
private nonisolated struct CoreDetailVersion: Hashable, Sendable {
    var updatedAt: Date?
    var phase: String?
    var askPending: Bool
    var needs: CoreTaskNeeds?
}

private nonisolated struct CoreDetailOutcome: Sendable {
    var item: TodoItem? = nil
    var permanentlyMissing = false
}

/// Hub-wide todo list management (docs/assistant/todos.md, issue #401):
/// The hub's todos, cached locally in StateCache, refreshed on {"type":"todos"} WS event and (re)connect.
/// Supports 404 gracefully (older hubs without todos support: hides entrance, no error).
@MainActor @Observable
final class TodoStore {
    static let shared = TodoStore(managers: .live, pushes: .live, openReads: .live, followsScene: true)
    /// The app's own store once made, told when the tab in front changes (`frontChanged`) without being made for it.
    private static weak var sceneStore: TodoStore?

    private(set) var todos: [TodoItem] = [] {
        didSet {
            todosRevision &+= 1
            byID = Self.index(todos)
            listsEachTodoOnce = byID.count == todos.count
            let q = QuietTasks(todos)
            if q != quiet { quiet = q } // read by the badges and the Mac's menu bar: told only when it changes
            let f = Self.taskFollowers(todos)
            if f != taskFollowers { taskFollowers = f } // read by Move To…: told only when it changes (P5)
        }
    }
    /// The Agents that follow their task (#11391, rule 1 of the placement): the active Agents of the open to-dos a
    /// conversation supervises (a direction's leader or the main conversation), as "machine/session". Move To… is not
    /// offered for them or the sub-agent sessions under them; the hub's 409 `direction_supervised_task` covers a lag.
    private(set) var taskFollowers: Set<String> = []
    private(set) var byID: [String: TodoItem] = [:]
    /// The quiet tasks and their agents (#1731), which stay off the island, notifications and badges.
    private(set) var quiet = QuietTasks()
    private(set) var loading = false
    /// false when GET /api/v1/todos returned 404 (old hub without todos)
    private(set) var isSupported = true
    private(set) var spacesSupported = false
    private(set) var changingSpaces = false
    var error: String?

    // MARK: The V1 list's data (#10465, docs/apple/ios.md "To-dos (V1, #10465)")

    /// Each row's view by to-do id, as the last read of the list had them; none from an older manager. Kept apart from
    /// `todos`: a change to a view alone (a run's latest line) redraws nothing that reads the facts, and tells the watch
    /// and the widgets nothing (`hubListChanged`).
    private(set) var views: [String: TodoSummary] = [:] {
        didSet { viewsRevision &+= 1 }
    }
    /// Bumped on every change of `todos` and of `views`: what `supersededFailedStarts(now:)` keeps its last result by.
    @ObservationIgnored private(set) var todosRevision: UInt64 = 0
    @ObservationIgnored private(set) var viewsRevision: UInt64 = 0
    @ObservationIgnored private var supersededMemo: SupersededMemo?
    #if DEBUG
    /// How many times `supersededFailedStarts(now:)` worked its set out rather than reusing it (tests).
    @ObservationIgnored private(set) var supersededWorkedOut = 0
    #endif
    /// The list's counts as the hub sent them; nil from a hub without them. Pages read `countsSource`.
    private(set) var counts: TodoCounts?
    /// The board's due buckets as the last read had them (#19376, the list's By Due Date): nil from a hub that sends
    /// none, and until the first read. Not kept across launches: the buckets move at midnight.
    private(set) var due: TodoBoardDue?
    /// The places (`GET /api/v1/todos/places`), read with the list while V1 is on and the hub lists `todo_places`.
    private(set) var places: TodoPlaces?
    /// When the hub last answered a read of the list (kept with the views): the list says it while the hub is out of reach.
    private(set) var readAt: Date?
    /// How many reads of the list have begun: a write the hub answered is let go once a read begun after it has landed
    /// (`TodoOutbox`).
    @ObservationIgnored private(set) var readsBegun = 0
    /// The `readAt` the views' cache entry was last written with.
    @ObservationIgnored private var readAtKept: Date?
    /// Whether the views are known: kept from the last run, or a read of the list ended (answered or failed). Until
    /// then the V1 list draws nothing rather than filing its rows by the app's rules first and by the views a moment
    /// later.
    private(set) var viewsRead = false
    /// Every To-dos number the pages show (docs/apple/ios.md "Filing and counts"), counted while V1 is on.
    let countsSource: TodoCountsSource

    @ObservationIgnored private let reads = CoalescedRefresh()
    /// How a push is answered (`pushed`): the app's store waits between them, asks the revision first, and waits for the
    /// pages while they are not in front; a test's own store reads at once unless it says otherwise.
    @ObservationIgnored private let pushes: Pushes
    @ObservationIgnored private let openReads: OpenReads
    /// The last read the hub answered (the list, or 304 for the tag sent): when, on which connection of the event socket,
    /// after which return to the front, from which hub and account. A conversation opening within `OpenReads.fresh` of it
    /// reads nothing (`conversationOpened`).
    @ObservationIgnored private var lastAnswered: (at: ContinuousClock.Instant, scope: OpenScope, hub: ServerConfig)?
    /// The last read failed: the next opening reads.
    @ObservationIgnored private var lastReadFailed = false
    /// The connection and return to the front the last opening read on: the first opening on a new one reads.
    @ObservationIgnored private var openedOn: OpenScope?
    /// When a notification, a widget or the lock screen last brought the person in (`openedFromOutside`).
    @ObservationIgnored private var outsideOpenAt: ContinuousClock.Instant?
    /// Counts the app's returns to the front (`cameToFront`).
    @ObservationIgnored private var frontReturns = 0
    /// A push came after the pushed reads' loop last looked: it reads once more.
    @ObservationIgnored private var pushDirty = false
    @ObservationIgnored private var pushAPI: APIClient?
    @ObservationIgnored private var pushLoop: (id: Int, task: Task<Void, Never>)?
    @ObservationIgnored private var pushLoops = 0
    /// The wait for the pages while they are not in front: cancelled when one comes back.
    @ObservationIgnored private var hiddenWait: Task<Void, Never>?
    /// When the last pushed read (of the list, or of its revision) ended, on `pushes.now`'s clock: a pushed read waits
    /// until `pushes.cooldown` after it. The owner's own reads (a write's confirmation, a pull, a page coming up) do not
    /// move it.
    @ObservationIgnored private var listReadEnded: ContinuousClock.Instant?
    /// When the owner last read the list themselves (`ownerRead`): within `pushes.cooldown` of it, pushed reads wait only
    /// `pushes.ownerFloor` after the last one, so the hub's echo of their write and an Agent starting on it show soon.
    @ObservationIgnored private var ownerReadAt: ContinuousClock.Instant?
    /// An owner read took over a push that waited for the cooldown (`ownerRead`) when `readsBegun` was this: the push stays
    /// owed until a read begun after it succeeds; if that read fails, the push is put back (`fetch`).
    @ObservationIgnored private var pushCoveredAfter: Int?
    /// The pushed read's wait for the cooldown to pass: cancelled by a push that cannot wait (`pushed(now:)`).
    @ObservationIgnored private var cooldownWait: Task<Void, Never>?
    /// A push that cannot wait came while the pushed reads' loop was waiting: the next read goes at once.
    @ObservationIgnored private var pushUrgent = false
    /// The hub-wide to-do revision the rows held are current at (#13804): from the list's own header, or a revision
    /// read made before the list read that landed. nil: not known, and the next push reads the list.
    @ObservationIgnored private(set) var revision: String?
    /// The to-do write high-water mark of the last list answer; 0 from an older hub.
    private(set) var syncedWriteSeq: UInt64 = 0
    /// Unknown ids for which an explicit full refetch completed: the legacy-hub grace path may call them gone.
    private(set) var legacyRefetchDone: Set<String> = []
    /// Changes on every confirmation, including a second read whose set membership did not change.
    private(set) var legacyRefetchVersion = 0
    @ObservationIgnored private var missingFirstSeen: [String: Date] = [:]
    @ObservationIgnored private var missingEnsures: [String: Task<Void, Never>] = [:]
    /// Core Task ids whose detail row was fetched for the waiting-state version (`coreDetailVersion`): a list refresh
    /// merges the new summary onto the rich row and skips the detail read while `updatedAt` and the waiting state stay put.
    @ObservationIgnored private var coreDetailVersions: [String: CoreDetailVersion] = [:]
    /// The current run cards used in the last Core view derivation. They are not persisted: AppModel restores and updates them.
    @ObservationIgnored private var runtimeInteractions: [Interaction] = []
    /// The revision a pushed read was told before it read the list, and how many reads had begun then: a read begun
    /// after that is at least as new, when its answer names none of its own.
    @ObservationIgnored private var revisionAsked: (tag: String, readsBefore: Int)?
    @ObservationIgnored private var mutationRevision = 0
    /// The last read whose answer was thrown away for a change made here while it was out, and the last read that landed
    /// (their `readsBegun` numbers): `pushedRead` reads its push again only when a read begun for it or after it was
    /// thrown away and no read begun after the push landed.
    @ObservationIgnored private var lastThrownByChange = 0
    @ObservationIgnored private var lastLanded = 0
    @ObservationIgnored private var activeReadRevision: Int?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var lastPushed: [String: TodoItem]
    @ObservationIgnored private let cacheWriter: (@MainActor ([TodoItem]) -> Void)?
    @ObservationIgnored private let hubListChanged: @MainActor () -> Void
    @ObservationIgnored private let managers: Managers
    /// Match the snapshot and Inbox cache cadence. The list still updates as soon as the hub answers.
    @ObservationIgnored private let saver = Throttle(gap: .seconds(60))
    @ObservationIgnored private let v1: V1
    /// The views' cache entry is rewritten as a run's line moves: at most once per `Timing.saveGap`, and at once when the
    /// scene leaves the front.
    @ObservationIgnored private let viewSaver: Throttle
    /// The moments the rows' views change by time alone (their `next_change_at`), soonest first, parsed once per
    /// change of the views while V1 is on (P4).
    @ObservationIgnored private var changes: [Date] = []
    @ObservationIgnored private var changeTimer: Task<Void, Never>?
    @ObservationIgnored private var timedFor: Date?
    /// The last moment the timer gave up on: its reads still said it (the hub's clock behind this one), so a push files it.
    @ObservationIgnored private var firedFor = Date.distantPast
    /// The moment the timer last read for, and how many times: a read that still says it is tried again later.
    @ObservationIgnored private var timerReads: (moment: Date, count: Int)?
    @ObservationIgnored private var lastTimerRead = Date.distantPast
    /// Ends the first V1 launch's wait for the views (`viewsRead`) when the first read is slow.
    @ObservationIgnored private var holdTimer: Task<Void, Never>?
    /// The hub listed `todo_places` in this run: its places are read on when a later hello leaves it out (a manager
    /// reconnecting, as `TodosV1` keeps the view), so the place the owner picked never widens under them; only a 404 or
    /// 405, or another hub, takes them away (plan S2-1).
    @ObservationIgnored private var placesListed = false
    /// The client the places route answered "not there" (404, 405): asked again only once the hello lists `todo_places`
    /// anew, or for another hub or assistant, not on every read of the list (a 304 included).
    @ObservationIgnored private var placesRefused: APIClient?
    /// Whether the last hello read listed `todo_places`: one that lists it again asks the route again.
    @ObservationIgnored private var placesFeature = false
    /// Counts again each `Timing.rulesTick` while a row is filed by the app's own rules, which read the clock.
    @ObservationIgnored private var rulesClock: Task<Void, Never>?
    /// The scene is in front: the timer runs only then (P9).
    @ObservationIgnored private var active = true
    @ObservationIgnored private var sceneObservers: [NSObjectProtocol] = []
    private static let stateName = "todo-items"
    static let viewStateName = "todo-view"

    /// What the V1 list needs besides the rows (#10465): whether V1 is on, the hub's to-do features, the sessions to
    /// file a row without a view, the views' own cache entry (written only while V1 is on), the client the
    /// `next_change_at` timer reads through (nil: the app's hub, as every automatic read), and how long things wait.
    struct V1 {
        var isOn: @MainActor () -> Bool
        var features: @MainActor () -> TodoFeatures
        /// The sessions of the given rows' Agents, each read through its own cell (`AppModel.session(_:)`), so the
        /// counts watch only theirs.
        var lookup: @MainActor ([TodoItem]) -> TodosLogic.SessionLookup?
        var loadCache: @MainActor () -> TodoViewCache?
        /// nil: take the entry away.
        var saveCache: (@MainActor (TodoViewCache?) -> Void)?
        /// The client the store's own reads go through (the timer's, V1 coming on); nil: the app's hub.
        var api: @MainActor () -> APIClient? = { nil }
        /// The time the rows are filed at: the app's own rules read it (tests move it).
        var now: @MainActor () -> Date = { Date() }
        /// The list's writes still on this device (`TodoOutbox.pending`): the rows and the numbers show them at once.
        var pending: @MainActor () -> [String: TodoCountsSource.Pending] = { [:] }
        /// The answers still on this device (`TodoOutbox.answering`): their asks count as answered at once.
        var answering: @MainActor () -> [String: Set<String>] = { [:] }
        /// The hub's current pending run cards, used to restore runtime asks absent from the narrow Core list/detail.
        var interactions: @MainActor () -> [Interaction] = { [] }
        /// The hub answered read `n` of the list (`readsBegun`), which has landed: the list's writes it shows are let go,
        /// those that could not reach it go again. Only while V1 is on: no write is made without it.
        var answered: @MainActor (_ read: Int) -> Void = { _ in }
        var timing = Timing()

        /// How long the store waits (tests make these short).
        struct Timing {
            /// How long after a row's `next_change_at` it is read again: the hub's clock may be a little behind this one.
            var slack: TimeInterval = 1
            /// A moment the timer's read still showed is read again after each of these, then left to the next push.
            var retries: [TimeInterval] = [5, 30]
            /// The timer never reads sooner than this after its last read, whatever moments the hub sends.
            var floor: TimeInterval = 5
            /// How long the first V1 launch without kept views waits for the first read before the rows are drawn by
            /// the app's own rules.
            var hold: TimeInterval = 1
            /// The views' cache entry: written this long after a quiet spell, then at most once per `saveGap`.
            var saveFirst: Duration = .seconds(2)
            var saveGap: Duration = .seconds(15)
            /// How often rows filed by the app's own rules are counted again, as today's list files them again.
            var rulesTick: TimeInterval = 60
        }

        static var live: V1 {
            .init(isOn: { TodosV1.shared.isOn }, features: { AppModel.shared.todoFeatures },
                  lookup: { rows in
                      let app = AppModel.shared
                      return TodosLogic.makeSessionLookup(TodosLogic.linkedSessions(of: rows, hubGroup: app.hub?.group ?? "",
                                                                                    session: { app.session($0) }))
                  },
                  loadCache: { StateCache.load(TodoStore.viewStateName, as: TodoViewCache.self) },
                  saveCache: { cache in
                      if let cache { StateCache.save(TodoStore.viewStateName, cache) } else { StateCache.remove(TodoStore.viewStateName) }
                  },
                  pending: { TodoOutbox.shared.pending },
                  answering: { TodoOutbox.shared.answering },
                  interactions: {
                      let app = AppModel.shared
                      let group = app.hub?.group ?? ""
                      return app.aggregatePendingInteractions.filter { $0.group == group }
                  },
                  answered: { TodoOutbox.shared.hubAnswered(read: $0) })
        }
    }

    /// How the store answers the hub's `todos` pushes and the assistant's task feed (`pushed`). On a busy hub every
    /// report of a running Agent pushes, and the whole list can be megabytes: read on each, the Persona page kept the
    /// radio and a core busy. The other reads (connecting, switching hubs, a write's confirmation, pulling to refresh)
    /// never wait for any of this.
    struct Pushes {
        /// How long after the last pushed read ends the next may begin. A push after that reads at once; the pushes
        /// before it are one read, made when it is over. A busy Agent's reports, each changing the list, read it at most
        /// once a `cooldown`. The owner's own reads neither start it nor wait for it, and within a `cooldown` after one
        /// pushed reads are only `ownerFloor` apart.
        var cooldown: Duration = .zero
        /// How far apart pushed reads are within a `cooldown` after the owner's own read.
        var ownerFloor: Duration = .zero
        /// While no page that shows to-dos is in front (`shown`), a push waits for one to come back, at most this long,
        /// so the counts and widgets still catch up. Zero: no wait.
        var hiddenWait: Duration = .zero
        /// Whether the hub's hello lists `todo_revision` (every manager answers `GET /api/v1/todos/revision`).
        var revisionListed: @MainActor () -> Bool = { false }
        /// Whether a page that shows to-dos (the Persona tab: its chat, To-dos and their details) is in front.
        var shown: @MainActor () -> Bool = { true }
        /// Asks whether the revision is still `known`; tests answer it themselves.
        var revision: @MainActor (APIClient, String) async throws -> TodoRevisionAnswer = { try await $0.todoRevision(known: $1) }
        /// Waits; tests wait on their own clock. Throws when cancelled.
        var sleep: @MainActor (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
        /// The time now, on the clock `sleep` waits on.
        var now: @MainActor () -> ContinuousClock.Instant = { .now }

        /// Every push reads the list (a test's own store, unless it says otherwise).
        static var immediate: Pushes { Pushes() }
        /// The app's.
        static var live: Pushes {
            .init(cooldown: .seconds(10), ownerFloor: .seconds(2), hiddenWait: .seconds(30),
                  revisionListed: { AppModel.shared.hub?.hello.features.contains(TodoStore.revisionFeature) == true },
                  shown: { AppModel.shared.selectedTabNow == .assistant })
        }
    }
    static let revisionFeature = "todo_revision"

    /// Whose a to-do is on a hub with several managers (docs/assistant/managers.md "Pages"): the list is the hub's merged
    /// one, each to-do stamped with its `manager`; the pages list the current assistant's, a new one is made for it, and
    /// a change to one goes to its own manager.
    struct Managers {
        /// The current assistant's scope; nil with one manager (nothing is filtered or named).
        var scope: @MainActor () -> AssistantScope?
        /// The manager a request about a thing stamped with one names (`AppModel.itemManager`): none for the default's.
        var naming: @MainActor (String?) -> String?
        /// Whether the hub answered its roster in this run (`AppModel.rosterAsked`): before it has, a new to-do names
        /// no manager (`AppModel.namedAssistant`).
        var known: @MainActor () -> Bool = { true }
        /// The app's, asked each time: the store is first made while `AppModel.shared` restores what it saved.
        static var live: Managers {
            .init(scope: { AppModel.shared.assistantScope }, naming: { AppModel.shared.itemManager($0) },
                  known: { AppModel.shared.rosterAsked })
        }
        /// As `model` has them (the app's; a test's own model).
        static func of(_ model: AppModel) -> Managers {
            .init(scope: { [weak model] in model?.assistantScope }, naming: { [weak model] in model?.itemManager($0) },
                  known: { [weak model] in model?.rosterAsked == true })
        }
        /// One manager: a store of a test's own, which goes by no app's roster.
        static var one: Managers { .init(scope: { nil }, naming: { _ in nil }) }
    }

    /// Whose a new to-do is: the current assistant's, or the assistant's whose thing (an agent, a project's computer)
    /// it is made for, by that thing's `manager` stamp.
    enum Owner {
        case current
        case of(String?)
    }

    /// The manager a new to-do of `owner` is made for and stamped with; nil with one manager, and before the roster is
    /// read.
    func manager(of owner: Owner) -> String? {
        guard managers.known(), let scope = managers.scope() else { return nil }
        switch owner {
        case .current: return scope.current
        case .of(let stamp): return scope.owner(stamp)
        }
    }

    /// The open to-dos a thing stamped `manager` (an agent, a project's computer) can be linked to: its own
    /// assistant's, whichever is current (docs/assistant/managers.md "Pages"). All of them with one manager.
    func openTodos(of manager: String?) -> [TodoItem] {
        guard let scope = managers.scope() else { return todos.filter { !$0.isDone } }
        let owner = scope.owner(manager)
        return todos.filter { !$0.isDone && scope.owner($0.manager) == owner }
    }

    /// Reads the list unless it is still the one tagged (`APIClient.todos(etag:)`); tests answer it themselves.
    typealias Read = @MainActor (APIClient, String?) async throws -> TodosPage
    private let read: Read
    /// The last list read, its views and counts, and its tag: when the hub says it did not change (304), they are
    /// applied again, as a full read of them would have been, without reading them (#9590).
    private var lastRead: (etag: String, page: TodosPage)?

    /// `followsScene`: the app's own store, whose `next_change_at` timer stops while the scene is not in front.
    init(cachedTodos: [TodoItem]? = nil,
         cacheWriter: (@MainActor ([TodoItem]) -> Void)? = { StateCache.saveIfChanged(TodoStore.stateName, $0) },
         hubListChanged: @escaping @MainActor () -> Void = {
        AppModel.shared.summariesChanged() // its questions name their tasks
    }, managers: Managers = .one, read: @escaping Read = { try await $0.todos(etag: $1) }, v1: V1 = .live,
         pushes: Pushes = .immediate, openReads: OpenReads = OpenReads(), followsScene: Bool = false) {
        self.read = read
        self.pushes = pushes
        self.openReads = openReads
        self.managers = managers
        self.v1 = v1
        viewSaver = Throttle(first: v1.timing.saveFirst, gap: v1.timing.saveGap)
        countsSource = TodoCountsSource(scope: managers.scope, lookup: v1.lookup, now: v1.now, pending: v1.pending,
                                        answering: v1.answering)
        let initial = cachedTodos ?? StateCache.load(Self.stateName, as: [TodoItem].self) ?? []
        let initialIndex = Self.index(initial)
        todos = initial
        byID = initialIndex
        listsEachTodoOnce = initialIndex.count == initial.count
        quiet = QuietTasks(initial)
        taskFollowers = Self.taskFollowers(initial) // as `todos`' didSet would, which a stored initial value skips
        lastPushed = initialIndex
        self.cacheWriter = cacheWriter
        self.hubListChanged = hubListChanged
        // The views kept with the rows they were read with. When none of them is for these rows (another hub's, or the
        // rows were forgotten and the views not yet), nothing of the entry is used.
        if v1.isOn(), let kept = v1.loadCache() {
            let mine = kept.views.filter { initialIndex[$0.key] != nil }
            if !mine.isEmpty || (kept.views.isEmpty && initial.isEmpty) {
                views = mine
                counts = kept.counts
                places = kept.places
                readAt = kept.readAt
                readAtKept = kept.readAt
                changes = Self.changeMoments(views)
                viewsRead = true
                // The numbers the last run showed, until this one counts (the current assistant is the app model's).
                countsSource.seed(kept.shownCounts, places: kept.shownPlaces)
            }
        }
        if followsScene {
            Self.sceneStore = self
            active = UIApplication.shared.applicationState == .active
            let center = NotificationCenter.default
            sceneObservers.append(center.addObserver(forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main) {
                @Sendable [weak self] _ in MainActor.assumeIsolated { self?.sceneActive(true) }
            })
            sceneObservers.append(center.addObserver(forName: UIApplication.willResignActiveNotification, object: nil, queue: .main) {
                @Sendable [weak self] _ in MainActor.assumeIsolated { self?.sceneActive(false) }
            })
        }
        boundHold()
        // Switching assistants counts again inside the source: the clock follows whatever moved `byRules`.
        countsSource.byRulesChanged = { [weak self] in self?.armRulesClock() }
        // Counted once the app is made: the current assistant is the app model's, which may be making this store now.
        Task { @MainActor [weak self] in self?.recount() }
    }

    private static func index(_ list: [TodoItem]) -> [String: TodoItem] {
        var result: [String: TodoItem] = [:]
        for todo in list { result[todo.id] = todo }
        return result
    }

    private static func samePushedFacts(_ lhs: [String: TodoItem], _ rhs: [String: TodoItem]) -> Bool {
        guard lhs.count == rhs.count else { return false }
        for (id, left) in lhs {
            guard let right = rhs[id] else { return false }
            var left = left, rightValue = right
            left.usesLegacyTodoRoutes = false
            rightValue.usesLegacyTodoRoutes = false
            if left != rightValue { return false }
        }
        return true
    }

    /// `taskFollowers` of `list`: the hub's `openSupervisedTask` (not done, a supervisor named) and its active Agents.
    nonisolated static func taskFollowers(_ list: [TodoItem]) -> Set<String> {
        var out: Set<String> = []
        for todo in list where todo.effectiveDoneAt == nil && !(todo.supervision?.supervisor ?? "").isEmpty {
            for agent in todo.agents where agent.isActive { out.insert(agent.machineID + "/" + agent.sessionID) }
        }
        return out
    }

    /// The current assistant's scope for this store; nil with one manager.
    var scope: AssistantScope? { managers.scope() }

    /// The to-dos the pages list: the current assistant's, on a hub with several. `todos` stays whole: an agent's to-do
    /// and a quiet task are found whichever assistant's they are, and another assistant's opens from a link as itself.
    var scopedTodos: [TodoItem] {
        guard let scope = managers.scope() else { return todos }
        return todos.filter { scope.has($0.manager) }
    }
    var openTodos: [TodoItem] { scopedTodos.filter { !$0.isDone } }

    /// The to-dos belonging to `shown` (when provided) or the current assistant scope, preserving `byID` indexing.
    func scopedTodos(shown: AssistantLists.Shown?) -> [TodoItem] {
        let activeScope = shown == nil ? scope : nil
        return byID.values.filter { todo in
            if let shown { return shown.owns(todo.manager) }
            if let activeScope { return activeScope.has(todo.manager) }
            return true
        }
    }

    /// Calm superseded info when a failed start is covered by a related active or finished to-do, or marked superseded
    /// by the hub's view (#21809).
    func supersededInfo(for todo: TodoItem, now: Date = .now) -> TodoSupersededInfo? {
        let view = views[todo.id]
        let target: TodoSupersededTarget? = (todo.failedToStart(view: view) || todo.isSuperseded(view: view))
            ? TodoTriageLogic.supersededFailedStartTargets(todos, now: now, views: views)[todo.id]
            : nil
        return TodoTriageLogic.supersededSummary(
            view: view,
            superseded: todo.isSuperseded(view: view) || target != nil,
            target: target,
            titleOf: { self.byID[$0]?.title }
        )
    }
    /// The last `supersededFailedStarts(now:)`: the revisions it was worked out from, the moments it holds between, and
    /// the set.
    private struct SupersededMemo {
        let todos: UInt64, views: UInt64
        let from: Date, until: Date
        let ids: Set<String>
    }

    /// `TodoTriageLogic.supersededFailedStarts(todos, now:, views:)`, worked out once per list and views (#40471): the
    /// action bar, the widget snapshot, the badge and the to-do page ask for the same set. The clock only counts for a
    /// to-do put off until a date (`somedayUntil`), so a set holds from the last such date at or before the moment it was
    /// worked out until the next one after it. A set it reuses reads nothing a view observes: a caller that must follow the
    /// list reads `todos` / `byID` and `views` itself, as the action bar and the badge do; the widget snapshot is written on
    /// `hubListChanged`, and the to-do page asks from an action.
    func supersededFailedStarts(now: Date = .now) -> Set<String> {
        if let m = supersededMemo, m.todos == todosRevision, m.views == viewsRevision, m.from <= now, now < m.until {
            return m.ids
        }
        let ids = TodoTriageLogic.supersededFailedStarts(todos, now: now, views: views)
        #if DEBUG
        supersededWorkedOut += 1
        #endif
        let dates = todos.compactMap(\.somedayUntil)
        supersededMemo = SupersededMemo(todos: todosRevision, views: viewsRevision,
                                        from: dates.filter { $0 <= now }.max() ?? .distantPast,
                                        until: dates.filter { $0 > now }.min() ?? .distantFuture, ids: ids)
        return ids
    }

    /// Whether `byID` holds every to-do of `todos` (no id twice): a set worked out from one is the other's too. Kept with
    /// the list and not observed: reading it from a view's `body` does not make the view follow `todos` as well as `byID`.
    @ObservationIgnored private(set) var listsEachTodoOnce = true

    /// The To-dos badge (the drawer, the Mac's sidebar): the current assistant's open todos, quiet tasks left out (#1731,
    /// the main conversation tells about them). The list itself still has them.
    var badgeCount: Int {
        let scoped = scopedTodos
        let superseded = scoped.contains(where: \.failedToStart) ? supersededFailedStarts(now: .now) : Set<String>()
        return scoped.count { Self.countsForOwner($0, view: views[$0.id], superseded: superseded.contains($0.id)) }
    }

    /// Whether an open to-do counts in the badge: one the owner made (no `origin`), or one a conversation handed out that
    /// waits on the owner (a decision, a check only they can do, a delivery for them to accept). A handed-out task nothing
    /// works on is its supervisor's to pick up, not the owner's, so it is not counted, as the web's `ownerNeeds` leaves
    /// it out (docs/designs cards rule 2, #13702). Superseded failed starts are closed history and never count (#21809).
    static func countsForOwner(_ todo: TodoItem, view: TodoSummary? = nil, superseded: Bool = false) -> Bool {
        guard !todo.isDone, !todo.quiet, !superseded, view?.isSuperseded != true else { return false }
        if (todo.origin ?? "").isEmpty { return true }
        return todo.waitsForOwner || todo.reviewState == .userCheck || todo.delivery?.waitsForOwner == true
    }

    /// The manager a request about to-do `id` names: its own, as the list stamped it, whichever assistant is current
    /// (docs/protocol/protocol.md "Per-manager routing"); none for the default's, or one the list doesn't have.
    func named(_ id: String) -> String? { managers.naming(byID[id]?.manager) }

    /// Shared offline error returned when a task/to-do mutation has no connected hub client.
    nonisolated static func notConnectedError() -> APIError {
        APIError(status: 0, message: String(localized: "Not connected to a hub [Todo Store 04f822]"))
    }

    /// The client a change to to-do `id` goes through: the one given (tests) or the hub's, naming the to-do's manager.
    private func taskRouteFallbackDomain(_ api: APIClient) -> TodoDomain {
        api.taskWriteRoutes ? .task : .personal
    }

    func client(for id: String, api injected: APIClient? = nil) -> APIClient? {
        (injected ?? AppModel.shared.api)?.manager(named(id))
    }

    func requireClient(for id: String, api injected: APIClient? = nil) throws -> APIClient {
        guard let api = client(for: id, api: injected) else { throw Self.notConnectedError() }
        return api
    }

    /// A write reply can omit the manager stamp and classification carried by the list.
    private func stamped(_ answer: TodoItem, as manager: String?, routes: TaskRouteFeatures) -> TodoItem {
        var answer = answer
        answer.manager = answer.manager ?? manager
        if let previous = byID[answer.id] {
            // A Core Task write receipt is narrow scalars only; fold it onto the loaded row so its agents, supervision,
            // asks, delivery, origin, checks and existing views survive the write. A full legacy reply replaces as before.
            if answer.coreWriteReceipt, previous.domain == .task {
                answer = previous.mergingCoreWrite(answer, routes: routes)
                answer.manager = answer.manager ?? manager
                // The next list refresh re-reads the detail (asks, supervision, agents) rather than trusting the older
                // cached detail across a committed write.
                coreDetailVersions.removeValue(forKey: answer.id)
            }
            answer.keepListClassification(from: previous)
        }
        answer.applyTaskRouteFeatures(routes)
        return answer
    }

    func forget() {
        generation += 1
        lastRead = nil
        reads.reset()
        pushLoop?.task.cancel()
        pushLoop = nil
        hiddenWait?.cancel()
        hiddenWait = nil
        cooldownWait?.cancel()
        cooldownWait = nil
        listReadEnded = nil
        pushUrgent = false
        ownerReadAt = nil
        lastAnswered = nil
        lastThrownByChange = 0
        lastLanded = 0
        lastReadFailed = false
        openedOn = nil
        outsideOpenAt = nil
        pushCoveredAfter = nil
        pushDirty = false
        pushAPI = nil
        revision = nil
        revisionAsked = nil
        syncedWriteSeq = 0
        legacyRefetchDone = []
        legacyRefetchVersion = 0
        missingFirstSeen = [:]
        for task in missingEnsures.values { task.cancel() }
        missingEnsures = [:]
        coreDetailVersions = [:]
        activeReadRevision = nil
        loading = false
        changingSpaces = false
        todos = []
        error = nil
        isSupported = true
        spacesSupported = false
        persist([])
        flushCache() // the previous hub's rows must not survive a switch or sign-out
        views = [:]
        counts = nil
        due = nil
        places = nil
        placesListed = false
        placesRefused = nil
        placesFeature = false
        readAt = nil
        readAtKept = nil
        viewsRead = false
        changes = []
        firedFor = .distantPast
        timerReads = nil
        armTimer()
        if v1.isOn() { countsSource.reset() }
        armRulesClock()
        // Whether V1 is on or not (it may have been for the last hub), and now: a write of the last hub's views still
        // waiting is replaced, so it cannot land after this.
        if let save = v1.saveCache {
            viewSaver.run { save(nil) }
            viewSaver.flush()
        }
        boundHold()
    }

    /// V1 came on (a hello listed the view, or the owner picked a hub whose last hello did) or went off (another hub's
    /// pages, without it): what only V1 reads is brought up to date from what the last read had, or let go.
    func v1Changed() {
        let on = v1.isOn()
        changes = on ? Self.changeMoments(views) : []
        armTimer()
        if on {
            recount()
            persistView()
            boundHold()
            automaticReload(api: v1.api()) // and the places, which only V1 reads
        } else {
            countsSource.reset()
            holdTimer?.cancel()
            armRulesClock()
        }
    }

    /// The owner's own read of the list (a page coming up, a write answered elsewhere, a hub switch): a new read, never one
    /// in flight from before, plus at most one dirty follow-up; it opens the owner's window (`ownerRead`).
    @discardableResult
    func reload(api: APIClient? = nil) -> Task<Void, Never> {
        ownerRead()
        return reads.invalidate { [self] in await fetch(api: api) }
    }

    /// A read the owner caused (a write's confirmation, a pull, a page coming up): within a cooldown after it, pushed reads
    /// are kept only `ownerFloor` apart instead of a cooldown, so the hub's echo of the owner's own write and an Agent
    /// starting on it show within about that, while a busy hub's pushes still read at most once per floor. A push already
    /// waiting for the cooldown is covered by this read, which starts after it: it reads nothing more, unless that read
    /// fails or its answer is thrown away (`coveredPushSettled`), and then it is read again.
    private func ownerRead() {
        ownerReadAt = pushes.now()
        if cooldownWait != nil {
            pushDirty = false
            pushUrgent = false
            pushCoveredAfter = readsBegun
            cooldownWait?.cancel()
        }
    }

    /// A read numbered `readNumber` ended: one begun after a takeover (`pushCoveredAfter`) settles the push it took over,
    /// read if it succeeded, put back to be read again if it failed.
    private func coveredPushSettled(by readNumber: Int, succeeded: Bool) {
        guard let after = pushCoveredAfter, readNumber > after else { return }
        pushCoveredAfter = nil
        if !succeeded { pushed() }
    }

    /// Whether a pushed read now is within the owner's window (`ownerRead`).
    private var ownerWindow: Bool {
        guard let at = ownerReadAt else { return false }
        return pushes.now() - at < pushes.cooldown
    }

    /// The list read again by the app itself, not the owner (a reconnect, a views' clock): no skipped cooldown after it.
    @discardableResult
    func reloadAutomatically(api: APIClient? = nil) -> Task<Void, Never> { automaticReload(api: api) }

    /// `refresh` for the app itself, not the owner (the due list's day boundary): no skipped cooldown after it.
    func refreshAutomatically(api: APIClient? = nil) async { await refreshRead(api: api, afterCurrent: false) }

    /// An automatic read that is not the owner's (the views' clock, a change of To-dos V1): no owner window.
    @discardableResult
    private func automaticReload(api: APIClient?) -> Task<Void, Never> {
        reads.invalidate { [self] in await fetch(api: api) }
    }

    /// When opening a Persona conversation reads the list again (`conversationOpened`, #41256): the list is the hub's, not
    /// the conversation's, and while the event socket is connected its pushes keep it current.
    struct OpenReads {
        /// How long after an answered read an opening reads nothing.
        var fresh: Duration = .seconds(30)
        /// How long after a notification, a widget or the lock screen brought the person in an opening still reads.
        var outside: Duration = .seconds(10)
        /// The hub-level event socket's connection while it is connected and not stalled (its generation); nil otherwise.
        var connection: @MainActor () -> Int? = { nil }

        /// The app's.
        static var live: OpenReads {
            .init(connection: {
                let model = AppModel.shared
                // A stalled socket (a ping unanswered) is not one: its pushes are not arriving, and the title says Connecting….
                guard let live = model.link(model.hub?.group ?? "")?.live, live.state == .connected, !live.stalled else { return nil }
                return live.generation
            })
        }
    }

    /// A connection of the event socket and a return to the front.
    struct OpenScope: Equatable {
        var connection: Int
        var front: Int
    }

    /// A Persona conversation came up (`TasksStore.load`). The list is read again, as a read of the app's own (it opens
    /// no owner window, so the pushes' cooldown stays), unless all of these hold: the event socket is connected; the last
    /// read was answered on this connection, after the last return to the front, by this hub and account, within
    /// `fresh`; an opening already read on this connection since that return; the last read did not fail; and no
    /// notification, widget or lock screen brought the person in just now (they come for what just appeared).
    func conversationOpened(api: APIClient? = nil) {
        let now = pushes.now()
        let outside = outsideOpenAt.map { now - $0 < openReads.outside } ?? false
        if !outside, !lastReadFailed, let connection = openReads.connection(),
           let hub = (api ?? AppModel.shared.api)?.config, let last = lastAnswered, now - last.at < openReads.fresh,
           last.hub == hub, last.scope == OpenScope(connection: connection, front: frontReturns),
           openedOn == last.scope {
            return
        }
        outsideOpenAt = nil
        openedOn = openReads.connection().map { OpenScope(connection: $0, front: frontReturns) }
        automaticReload(api: api)
    }

    /// A notification, a widget or the lock screen brought the person in: the next conversation opening reads the list.
    func openedFromOutside() { outsideOpenAt = pushes.now() }

    /// The app came back to the front: the first conversation opening after it reads the list.
    func cameToFront() { frontReturns += 1 }

    /// The hub pushed `todos`, or the assistant's feed brought a task, receipt, review or report (`TasksStore`): the
    /// list may have changed. Answered by `pushes`: a push more than `cooldown` after the last pushed read (of the list,
    /// or of its revision) ended reads at once; one sooner waits for the cooldown to pass (only `ownerFloor` within a
    /// cooldown of the owner's own read), and every push meanwhile is that one read (so the last state lands). While the hub lists `todo_revision` the cheap revision is asked first and
    /// an unchanged one reads nothing; while no page that shows to-dos is in front, a push then waits for one
    /// (`hiddenWait`), and a page coming back ends either wait. `now`: a push that cannot wait (a plan waiting for the
    /// owner's Start) reads without the cooldown or the hidden wait.
    func pushed(api: APIClient? = nil, now urgent: Bool = false) {
        if let api { pushAPI = api }
        pushDirty = true
        if urgent {
            pushUrgent = true
            cooldownWait?.cancel()
            hiddenWait?.cancel()
        }
        guard pushLoop == nil else { return }
        pushLoops += 1
        let id = pushLoops, requested = generation
        let task = Task<Void, Never> { [self] in
            defer { if pushLoop?.id == id { pushLoop = nil } }
            while pushDirty, generation == requested, !Task.isCancelled {
                // The cooldown first, then the pages: a page that went behind meanwhile holds the read, and one that comes
                // back ends either wait (`shownChanged`).
                if !pushUrgent, let ended = listReadEnded {
                    let left = (ownerWindow ? pushes.ownerFloor : pushes.cooldown) - (pushes.now() - ended)
                    if left > .zero {
                        let held = Task { [self] in _ = try? await pushes.sleep(left) }
                        cooldownWait = held
                        await held.value
                        if cooldownWait == held { cooldownWait = nil }
                        guard generation == requested, !Task.isCancelled else { return }
                        guard pushDirty else { break } // the owner's read covered it (`ownerRead`)
                    }
                }
                if !pushUrgent, !pushes.shown(), pushes.hiddenWait > .zero {
                    let held = Task { [self] in _ = try? await pushes.sleep(pushes.hiddenWait) }
                    hiddenWait = held
                    await held.value
                    if hiddenWait == held { hiddenWait = nil }
                    guard generation == requested, !Task.isCancelled else { return }
                }
                pushDirty = false
                pushUrgent = false
                await pushedRead(api: pushAPI, generation: requested)
                guard generation == requested, !Task.isCancelled else { return }
            }
        }
        pushLoop = (id, task)
    }

    /// Whether a pushed read is under way or waiting (tests).
    var pushing: Bool { pushLoop != nil }

    /// Waits until the reads for missing to-dos (`ensureTodo`) are done (tests).
    func missingSettled() async {
        while let ensure = missingEnsures.values.first { await ensure.value }
    }

    /// Waits until the pushed reads are done (tests).
    func pushesSettled() async {
        while let loop = pushLoop { await loop.task.value }
    }

    /// The tab in front changed (`AppModel.selectedTab`): a push waiting for the pages reads now if they are back.
    static func frontChanged() { sceneStore?.shownChanged() }

    func shownChanged() {
        guard pushes.shown() else { return }
        hiddenWait?.cancel()
        cooldownWait?.cancel() // the owner looks again: what waited is read now
    }

    /// One pushed read: the revision first while the hub has it and one is known (unchanged: nothing to read; a failure
    /// of any kind, an older manager's 409 included: the list), then the list as every automatic read does.
    private func pushedRead(api injected: APIClient?, generation requested: Int) async {
        // The revision asked and found unchanged counts as a read for the cooldown too.
        defer { if generation == requested { listReadEnded = pushes.now() } }
        if pushes.revisionListed(), let known = revision, let api = (injected ?? AppModel.shared.api)?.manager(nil) {
            let answer = try? await pushes.revision(api, known)
            guard generation == requested, !Task.isCancelled else { return }
            switch answer {
            case .unchanged?:
                // Core's revision covers only the Core snapshot. While Personal To-dos is on, its coarse pushes still
                // refresh the personal side, so do not skip the list read.
                if api.taskRouteFeatures.personalTodosRoute != .module { return }
            case .changed(let tag?)?: revisionAsked = (tag, readsBegun)
            default: break
            }
        }
        let begunBefore = readsBegun
        await automaticReload(api: injected).value // a push's read: no owner window
        // A read begun for this push or after it was thrown away for a change made here meanwhile (a rename, a tick), and
        // none begun after the push landed (a write's confirmation would bring what the push said): the push is still
        // unread, so it is read again at once. Openings used to cover it by reading the list each time (#41256).
        if generation == requested, lastThrownByChange > begunBefore, lastLanded <= begunBefore {
            pushDirty = true
            pushUrgent = true
        }
    }

    /// Manual refresh shares an eligible read; `afterCurrent` starts another read when an older one is in flight.
    func refresh(api: APIClient? = nil, afterCurrent: Bool = false) async {
        // Taking over a push that waits for the cooldown: a read of its own, not one in flight from before the push.
        let covering = cooldownWait != nil
        ownerRead()
        await refreshRead(api: api, afterCurrent: afterCurrent || covering)
    }

    /// `refresh` without opening the owner's window: the reads `ensureTodo` makes for a push that named a missing to-do.
    private func refreshRead(api: APIClient?, afterCurrent: Bool) async {
        let staleRead = afterCurrent || activeReadRevision.map { $0 != mutationRevision } ?? false
        await reads.refresh(afterCurrent: staleRead) { [self] in await fetch(api: api) }
    }

    /// How long since this unknown id was first asked for; zero when it has not been tracked.
    func missingElapsed(_ id: String) -> TimeInterval {
        missingFirstSeen[id].map { Date().timeIntervalSince($0) } ?? 0
    }

    /// A plan/feed named a to-do the held list lacks: bypass the pushed reads' cooldown and read now, coalesced per id.
    /// Old hubs send no water mark, so a second explicit read after the grace window confirms the absence.
    /// An id already looked for and confirmed missing (`legacyRefetchDone`) is not read for again each time a push names
    /// it: the pushes' own reads bring it if it comes, unless the hub's water mark says the list held is older than it.
    func ensureTodo(_ id: String, writeSeq: UInt64? = nil, api: APIClient? = nil) {
        guard !id.isEmpty, byID[id] == nil, missingEnsures[id] == nil else { return }
        if legacyRefetchDone.contains(id) {
            guard let required = writeSeq, syncedWriteSeq > 0, syncedWriteSeq < required else { return }
        }
        if missingFirstSeen[id] == nil { missingFirstSeen[id] = Date() }
        missingEnsures[id] = Task { [self] in
            defer { missingEnsures[id] = nil }
            for attempt in 1...2 {
                let readBefore = readAt
                await refreshRead(api: api, afterCurrent: true)
                guard readAt != readBefore, !Task.isCancelled, byID[id] == nil else { return }
                // A request that began before this id was named may return an older water mark: take one fresh read.
                if let required = writeSeq, required > 0, syncedWriteSeq > 0, syncedWriteSeq < required, attempt == 1 {
                    continue
                }
                break
            }
            guard !Task.isCancelled, byID[id] == nil else { return }
            legacyRefetchDone.insert(id)
            legacyRefetchVersion &+= 1
            guard writeSeq == nil || syncedWriteSeq == 0 else { return }
            let waited = Date().timeIntervalSince(missingFirstSeen[id] ?? Date())
            if waited < DispatchedTasks.todoLegacyGrace {
                try? await Task.sleep(for: .seconds(DispatchedTasks.todoLegacyGrace - waited))
                guard !Task.isCancelled, byID[id] == nil else { return }
                let secondBefore = readAt
                await refreshRead(api: api, afterCurrent: true)
                if readAt != secondBefore, byID[id] == nil {
                    legacyRefetchDone.insert(id)
                    legacyRefetchVersion &+= 1
                }
            }
        }
    }

    private func confirmWrite(api: APIClient) async {
        ownerRead()
        mutationRevision += 1
        await reads.refresh(afterCurrent: true) { [self] in await fetch(api: api) }
    }

    /// The hub's merged list, every manager's: read with none named, also after a change that named one.
    private func fetch(api injected: APIClient? = nil) async {
        guard let api = (injected ?? AppModel.shared.api)?.manager(nil) else { return }
        let requestedGeneration = generation
        let requestedRevision = mutationRevision
        readsBegun += 1
        let readNumber = readsBegun
        // An answer thrown away (the owner changed something meanwhile, or the store moved on) did not read a push
        // this read took over: it goes again (`coveredPushSettled`).
        func discarded() {
            if generation == requestedGeneration { coveredPushSettled(by: readNumber, succeeded: false) }
            if generation == requestedGeneration, mutationRevision != requestedRevision {
                lastThrownByChange = max(lastThrownByChange, readNumber)
            }
        }
        activeReadRevision = requestedRevision
        loading = true
        defer {
            if generation == requestedGeneration {
                loading = false
                activeReadRevision = nil
            }
        }
        do {
            let answer = try await read(api, lastRead?.etag)
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            let page: TodosPage
            if answer.list != nil {
                page = answer
                lastRead = answer.etag.map { ($0, answer) }
            } else if let personal = answer.personalItems, let kept = lastRead?.page {
                // Core answered 304: reuse its snapshot and refresh only the Personal side (#34278).
                var merged = kept
                let core = (kept.list ?? []).filter { $0.isAgentTask }
                var seen = Set(core.map(\.id))
                merged.list = core + personal.filter { $0.scheduleOnly != true && seen.insert($0.id).inserted }
                merged.due = answer.due ?? kept.due
                merged.revision = answer.revision ?? kept.revision
                if let etag = answer.etag ?? kept.etag { lastRead = (etag, merged) }
                page = merged
            } else if let kept = lastRead?.page {
                page = kept
            } else {
                discarded()
                return // a 304 to a tag this store did not send
            }
            // The revision these rows are current at: the answer's own, else one asked before this read began; none
            // when neither (the next push reads the list).
            let asked = revisionAsked.flatMap { readNumber > $0.readsBefore ? $0.tag : nil }
            revision = answer.revision ?? page.revision ?? asked
            if let writeSeq = answer.writeSeq { syncedWriteSeq = writeSeq }
            if asked != nil { revisionAsked = nil }
            let list = page.list ?? []
            for row in list {
                missingFirstSeen.removeValue(forKey: row.id)
                legacyRefetchDone.remove(row.id)
            }
            let previousByID = byID
            let previousViews = views
            let interactions = v1.interactions()
            runtimeInteractions = interactions
            var routesByID: [String: TaskRouteFeatures] = [:]
            for row in list {
                routesByID[row.id] = api.manager(managers.naming(row.manager)).taskRouteFeatures
            }
            let landing = SDKOperations.beginLanding("read", "todos")
            let revisionsBefore = (todosRevision, viewsRevision)
            let prepared = Self.prepareCoreRows(list, previousByID: previousByID, previousViews: previousViews,
                                                pageViews: page.views, routesByID: routesByID,
                                                interactions: interactions)
            let rows = prepared.rows
            let mergedViews = prepared.views
            isSupported = true
            spacesSupported = TodosLogic.supportsSpaces(rows)
            let at = v1.now()
            readAt = at
            apply(rows, recounting: false)
            applyView(mergedViews, page.counts)
            if page.due != due { due = page.due }
            // When it was read is kept with the views, at least once a minute when nothing else changed: a relaunch while
            // offline says the time the hub last answered, not the last time a view changed.
            if readAtKept.map({ at.timeIntervalSince($0) >= 60 }) ?? true { persistView() }
            recount()
            SDKOperations.endLanding(landing, changed: Set([todosRevision != revisionsBefore.0 ? "todos" : nil,
                                                            viewsRevision != revisionsBefore.1 ? "views" : nil].compactMap { $0 }),
                                     rows: rows.count)
            error = nil
            viewsRead = true
            answered(api)
            lastLanded = max(lastLanded, readNumber)
            coveredPushSettled(by: readNumber, succeeded: true)
            // The Core list carries narrow summaries. Active and pending-review rows get their rich detail row on first
            // load or when `updatedAt` changes, fetched off the main actor with bounded concurrency and cached by version.
            let targets = coreDetailTargets(rows, api: api)
            if !targets.isEmpty {
                let outcomes = await Self.fetchCoreDetails(targets)
                if generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled {
                    var updated = todos
                    var updatedViews = mergedViews
                    var changed = false
                    for target in targets {
                        guard let outcome = outcomes[target.item.id] else { continue }
                        // Only a successful read or a definitive missing-row 404 completes this version. A transient
                        // network/5xx failure stays unmarked so the next refresh retries the same `updatedAt`.
                        if outcome.item != nil || outcome.permanentlyMissing {
                            coreDetailVersions[target.item.id] = target.version
                        }
                        guard let detail = outcome.item,
                              let idx = updated.firstIndex(where: { $0.id == target.item.id }),
                              Self.coreDetailVersion(updated[idx]) == target.version else { continue }
                        let merged = updated[idx].mergingCoreDetail(detail, routes: target.client.taskRouteFeatures)
                        updated[idx] = merged
                        let previousView = updatedViews[merged.id] ?? previousViews[merged.id]
                        updatedViews[merged.id] = CoreTaskViewBuilder.view(for: merged, previous: previousView,
                                                                           interactions: interactions)
                        changed = true
                    }
                    if changed {
                        apply(updated, recounting: false)
                        applyView(updatedViews, page.counts)
                        recount()
                    }
                }
            }
            let liveIDs = Set(rows.filter { $0.corePhase != nil }.map(\.id))
            coreDetailVersions = coreDetailVersions.filter { liveIDs.contains($0.key) }
            // Facts only: a view's change alone is no news for the watch and the widgets.
            // The route capability is request context, not a user-visible fact: learning it for an unchanged cached
            // row must not tell the watch and widgets that the to-do changed.
            if !Self.samePushedFacts(byID, lastPushed) {
                lastPushed = byID
                hubListChanged()
            }
            await readPlaces(api, listChanged: answer.list != nil, generation: requestedGeneration)
            if v1.isOn(), generation == requestedGeneration { v1.answered(readNumber) }
        } catch let apiErr where TodosLogic.isOldHub(apiErr) {
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            // Older hub without todos: hide entrance without error
            isSupported = false
            spacesSupported = false
            if due != nil { due = nil }
            error = nil
            viewsRead = true
            lastLanded = max(lastLanded, readNumber)
            coveredPushSettled(by: readNumber, succeeded: true)
        } catch {
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            if let shown = error.shown { self.error = shown }
            viewsRead = true
            lastReadFailed = true
            coveredPushSettled(by: readNumber, succeeded: false) // a push it took over is read again
        }
    }

    /// The hub answered a read (`conversationOpened`).
    private func answered(_ api: APIClient) {
        lastReadFailed = false
        lastAnswered = openReads.connection().map {
            (pushes.now(), OpenScope(connection: $0, front: frontReturns), api.config)
        }
    }

    private func apply(_ list: [TodoItem], recounting: Bool = true) {
        guard list != todos else { return }
        todos = list
        persist(list)
        if recounting { recount() }
    }

    /// The views and counts of a read, each set only when it changed. Kept while V1 is off too, so V1 coming on in this
    /// run has them; their moments are parsed, and they are written down, only while it is on.
    private func applyView(_ newViews: [String: TodoSummary], _ newCounts: TodoCounts?) {
        let viewsChanged = newViews != views, countsChanged = newCounts != counts
        if viewsChanged { views = newViews }
        if countsChanged { counts = newCounts }
        guard v1.isOn() else { return }
        if viewsChanged { changes = Self.changeMoments(newViews) }
        if viewsChanged || countsChanged { persistView() }
        armTimer()
    }

    /// AppModel's pending interactions changed. Rebuild only the derived Core views; no list request is needed, and a
    /// card that disappeared is removed immediately instead of surviving in the previous view's asks.
    func refreshRuntimeInteractions() {
        guard v1.isOn(), !todos.isEmpty else { return }
        let next = v1.interactions()
        guard next != runtimeInteractions else { return }
        runtimeInteractions = next
        var updated = views
        var changed = false
        for item in todos where item.corePhase != nil {
            let view = CoreTaskViewBuilder.view(for: item, previous: views[item.id], interactions: next)
            if updated[item.id] != view {
                updated[item.id] = view
                changed = true
            }
        }
        guard changed else { return }
        applyView(updated, counts)
        recount()
    }

    static func appInteractionsChanged() {
        sceneStore?.refreshRuntimeInteractions()
    }

    /// Merge a freshly read list with the rich rows already loaded and derive the Core Task views. A new Core summary
    /// updates its scalars while keeping the detail fields loaded earlier; a Core Task view is always rebuilt rather
    /// than cleared, and an unchanged row without a view of its own keeps the cached one.
    nonisolated static func prepareCoreRows(_ incoming: [TodoItem], previousByID: [String: TodoItem],
                                                    previousViews: [String: TodoSummary],
                                                    pageViews: [String: TodoSummary],
                                                    routesByID: [String: TaskRouteFeatures],
                                                    interactions: [Interaction]) -> (rows: [TodoItem], views: [String: TodoSummary]) {
        var rows: [TodoItem] = []
        rows.reserveCapacity(incoming.count)
        var advancedWaitingIDs = Set<String>()
        for var item in incoming {
            let routes = routesByID[item.id] ?? TaskRouteFeatures()
            item.applyTaskRouteFeatures(routes)
            if item.corePhase != nil, let previous = previousByID[item.id] {
                // The first Core read after an upgrade meets a legacy cache row (`corePhase == nil`). Merging it keeps
                // the metadata the narrow summary and detail do not carry; later reads keep their loaded rich fields.
                if TodoItem.coreWaitingStateAdvanced(previous: previous, summary: item) {
                    advancedWaitingIDs.insert(item.id)
                }
                rows.append(previous.mergingCoreSummary(item, routes: routes))
            } else {
                rows.append(item)
            }
        }
        var views: [String: TodoSummary] = [:]
        for item in rows where item.corePhase != nil {
            var view = CoreTaskViewBuilder.view(for: item, previous: previousViews[item.id] ?? pageViews[item.id],
                                                interactions: interactions,
                                                waitingRoundAdvanced: advancedWaitingIDs.contains(item.id))
            if let fresh = pageViews[item.id] { view.rank = fresh.rank }
            views[item.id] = view
        }
        for (id, view) in pageViews where views[id] == nil {
            views[id] = view
        }
        for item in rows where views[item.id] == nil {
            if let kept = previousViews[item.id], previousByID[item.id]?.updatedAt == item.updatedAt {
                views[item.id] = kept
            }
        }
        return (rows, views)
    }

    /// Active and pending-review Core Tasks need their detail row (agents, supervision, asks, delivery, origin,
    /// checks); terminal rows do not.
    private nonisolated static func needsCoreDetail(_ item: TodoItem) -> Bool {
        guard let phase = item.corePhase else { return false }
        if phase == "done" || phase == "cancelled" { return false }
        if item.askPending == true { return true }
        if ["working", "waiting", "needs_you", "pending_review"].contains(phase) { return true }
        if item.failedToStart && !item.isCancelled { return true }
        return phase == "idle" && item.effectiveDoneAt == nil && !item.isCancelled
    }

    private nonisolated static let coreDetailConcurrency = 4

    /// The detail-cache version: the row's update time plus its waiting-state fingerprint. A supervision review or a
    /// later decision round advances `phase`/`ask_pending`/`needs.since` without bumping `updated_at`, and the detail
    /// must be fetched again for that transition (#42750). Unchanged waiting state keeps the deduplication.
    private nonisolated static func coreDetailVersion(_ item: TodoItem) -> CoreDetailVersion {
        CoreDetailVersion(updatedAt: item.updatedAt, phase: item.corePhase,
                          askPending: item.askPending ?? false, needs: item.coreNeeds)
    }

    private func coreDetailTargets(_ rows: [TodoItem], api: APIClient) -> [CoreDetailTarget] {
        rows.compactMap { item in
            guard Self.needsCoreDetail(item) else { return nil }
            let version = Self.coreDetailVersion(item)
            guard coreDetailVersions[item.id] != version else { return nil }
            let client = api.manager(managers.naming(item.manager))
            return CoreDetailTarget(item: item, client: client, version: version)
        }
    }

    /// Fetches detail rows with a sliding window of at most `coreDetailConcurrency` requests, running the network and
    /// decoding off the main actor.
    private nonisolated static func fetchCoreDetails(_ targets: [CoreDetailTarget]) async -> [String: CoreDetailOutcome] {
        guard !targets.isEmpty else { return [:] }
        let limit = max(1, min(coreDetailConcurrency, targets.count))
        return await withTaskGroup(of: (String, CoreDetailOutcome).self) { group in
            var next = 0
            var out: [String: CoreDetailOutcome] = [:]
            while next < limit {
                let target = targets[next]
                next += 1
                group.addTask { await fetchCoreDetail(target) }
            }
            while let (id, outcome) = await group.next() {
                out[id] = outcome
                if next < targets.count {
                    let target = targets[next]
                    next += 1
                    group.addTask { await fetchCoreDetail(target) }
                }
            }
            return out
        }
    }

    private nonisolated static func fetchCoreDetail(_ target: CoreDetailTarget) async -> (String, CoreDetailOutcome) {
        guard !Task.isCancelled else { return (target.item.id, CoreDetailOutcome()) }
        do {
            let viewed = try await target.client.todo(id: target.item.id, domain: .task)
            return (target.item.id, CoreDetailOutcome(item: viewed.todo))
        } catch let error as APIError where Self.isPermanentlyMissingCoreDetail(error) {
            return (target.item.id, CoreDetailOutcome(permanentlyMissing: true))
        } catch {
            return (target.item.id, CoreDetailOutcome())
        }
    }

    private nonisolated static func isPermanentlyMissingCoreDetail(_ error: APIError) -> Bool {
        guard error.status == 404, error.code != TodoNotThere.noManager else { return false }
        // A standard router's missing-route answer is not proof that the row is gone; `todo(id:)` has already tried
        // its legacy read fallback for that shape.
        return !TaskRouteFallback.isUnavailable(error)
    }

    /// The places, read with the list while V1 is on and the hub has listed them in this run: again only when the list
    /// changed (a 304 changes none of its numbers). A hub or manager without the route ("not there"), or a hub that has
    /// not listed them, has none (All only), and is not asked again until its hello lists them anew; any other failure
    /// keeps the last until the next read.
    private func readPlaces(_ api: APIClient, listChanged: Bool, generation requested: Int) async {
        guard v1.isOn() else { return }
        let listed = v1.features().places
        if listed, !placesFeature { placesRefused = nil }
        placesFeature = listed
        if listed { placesListed = true }
        guard placesListed else {
            guard places != nil else { return }
            places = nil
            persistView()
            recount()
            return
        }
        guard !api.sameSettingsScope(as: placesRefused), listChanged || places == nil else { return }
        // The task-workspace module route answers one manager's places; the legacy route is the hub's merged read.
        // Use the module route only when the roster is read and there is one manager to ask (#34278).
        let singleManager = managers.known() && managers.scope() == nil
        do {
            let read = try await api.todoPlaces(viaTaskWorkspaceModule: singleManager)
            guard generation == requested, !Task.isCancelled, read != places else { return }
            places = read
        } catch let error where TodoNotThere.matches(error) {
            guard generation == requested else { return }
            placesRefused = api
            guard places != nil else { return }
            places = nil
        } catch {
            return
        }
        persistView()
        recount()
    }

    /// Read when the write is made, so a burst of reads is written once, with the numbers they ended on.
    private func persistView() {
        guard v1.isOn(), let save = v1.saveCache else { return }
        readAtKept = readAt
        viewSaver.run { [weak self] in
            guard let self else { return }
            save(TodoViewCache(views: views, counts: counts, places: places, shownCounts: countsSource.counts,
                               shownPlaces: countsSource.places, readAt: readAt))
        }
    }

    /// The first V1 launch without kept views waits for the first read, so its rows are not filed twice, but no longer
    /// than `Timing.hold` (a hub that does not answer, or no connection yet): then the rows are drawn by the app's own
    /// rules, and filed again when the views come.
    private func boundHold() {
        holdTimer?.cancel()
        holdTimer = nil
        guard v1.isOn(), !viewsRead else { return }
        let requested = generation
        holdTimer = Task { [weak self, wait = v1.timing.hold] in
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled, let self, generation == requested else { return }
            viewsRead = true
        }
    }

    /// Whether the minute clock for rows filed by the app's own rules runs (tests read it).
    var rulesClockRuns: Bool { rulesClock != nil }

    /// Counts again while V1 is on (nothing reads the numbers before).
    private func recount() {
        guard v1.isOn() else { return }
        countsSource.update(.init(rows: todos, views: views, counts: counts, places: places, now: v1.now()))
        armRulesClock()
    }

    /// While a counted row is filed by the app's own rules (an older manager's, or a view this build cannot read), it
    /// is counted again each `Timing.rulesTick` the scene is in front: those rules read the clock, and no
    /// `next_change_at` says when.
    private func armRulesClock() {
        let due = v1.isOn() && active && countsSource.byRules
        guard due != (rulesClock != nil) else { return }
        rulesClock?.cancel()
        rulesClock = nil
        guard due else { return }
        rulesClock = Task { [weak self, tick = v1.timing.rulesTick] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(tick))
                guard !Task.isCancelled, let self else { return }
                countsSource.tick()
            }
        }
    }

    // MARK: Rows that change by time alone (docs/apple/ios.md "The data")

    /// The `next_change_at` moments of `views`, soonest first.
    private static func changeMoments(_ views: [String: TodoSummary]) -> [Date] {
        views.values.compactMap { $0.nextChangeAt.flatMap(JSON.parseDate) }.sorted()
    }

    /// One timer, to the earliest moment a row's view changes by time alone, then the list is read again (coalesced
    /// with any other read) through the app's hub: only while V1 is on and the scene is in front. A moment already
    /// passed (the scene was away) is read at once. A read that still says it (the hub's clock behind this one) is
    /// tried again after each of `Timing.retries`, then left to the next push; and the timer never reads sooner than
    /// `Timing.floor` after its last read.
    private func armTimer() {
        let due = v1.isOn() && active ? changes.first { $0 > firedFor } : nil
        guard due != timedFor else { return }
        changeTimer?.cancel()
        timedFor = due
        guard let due else {
            changeTimer = nil
            return
        }
        let timing = v1.timing
        let tries = timerReads?.moment == due ? timerReads?.count ?? 0 : 0
        var at = due.addingTimeInterval(timing.slack)
        if tries > 0, tries <= timing.retries.count { at = max(at, lastTimerRead.addingTimeInterval(timing.retries[tries - 1])) }
        at = max(at, lastTimerRead.addingTimeInterval(timing.floor))
        let wait = max(0, at.timeIntervalSinceNow)
        changeTimer = Task { [weak self] in
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled, let self else { return }
            lastTimerRead = Date()
            if tries >= timing.retries.count {
                firedFor = due
                timerReads = nil
            } else {
                timerReads = (due, tries + 1)
            }
            timedFor = nil
            changeTimer = nil
            automaticReload(api: v1.api())
        }
    }

    /// The scene came to the front or left it: the timer stops while it is away, and the views' cache is written now.
    func sceneActive(_ active: Bool) {
        guard active != self.active else { return }
        self.active = active
        if !active { viewSaver.flush() }
        armTimer()
        armRulesClock()
    }

    static func flushSharedCache() { sceneStore?.flushCache() }

    func flushCache() { saver.flush() }

    private func persist(_ list: [TodoItem]) {
        guard let cacheWriter else { return }
        saver.run { cacheWriter(list) }
    }

    func todo(id: String) -> TodoItem? {
        byID[id]
    }

    /// The id to-do `id`'s view lists for its decision asked at `round` (the accept route's `asked_at`), so an answer
    /// from the Needs You tray moves the numbers as one from its row does; "" when its view lists none.
    func askID(todo id: String, round: String) -> String {
        let moment = JSON.parseDate(round)
        return views[id]?.asks?.first { ask in
            guard let r = ask.round else { return false }
            return r == round || (moment != nil && JSON.parseDate(r) == moment)
        }?.id ?? ""
    }

    /// A new to-do is the current assistant's (or `owner`'s): its manager is named, and the answer stamped with it.
    func create(title: String, notes: String? = nil, due: APIClient.TodoPlanChange.Due? = nil, owner: Owner = .current,
                api injected: APIClient? = nil) async throws -> TodoItem {
        let made = manager(of: owner)
        guard let api = (injected ?? AppModel.shared.api)?.manager(managers.naming(made)) else { throw Self.notConnectedError() }
        let targetGeneration = generation
        let created = try await stamped(api.createTodo(title: title, notes: notes, due: due, domain: .personal), as: made,
                                        routes: api.taskRouteFeatures)
        guard generation == targetGeneration else { return created }
        replace(created)
        return created
    }

    /// `notice`: closing it says what its Agent still runs, as the hub answers (#25811, `StillRunningNotice`).
    func update(id: String, title: String? = nil, notes: String? = nil, done: Bool? = nil, api injected: APIClient? = nil,
                notice: Bool = true) async throws -> TodoItem {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let owner = byID[id]?.manager
        let domain = byID[id]?.domain ?? taskRouteFallbackDomain(api)
        let reply = try await api.updateTodoReply(id: id, title: title, notes: notes, done: done, domain: domain)
        let res = stamped(reply.todo, as: owner, routes: api.taskRouteFeatures)
        if notice, done == true, let work = reply.stillRunning {
            StillRunningNotice.show(work, title: res.title, todoID: id, passed: StillRunningContext.passing, group: AppModel.shared.hub?.group ?? "")
        }
        guard generation == targetGeneration else { return res }
        replace(res)
        return res
    }

    /// Changes a todo's due date, reminder or priority (#1683).
    @discardableResult
    func updatePlan(id: String, _ change: APIClient.TodoPlanChange, api injected: APIClient? = nil) async throws -> TodoItem {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let owner = byID[id]?.manager
        let domain = byID[id]?.domain ?? taskRouteFallbackDomain(api)
        let res = try await stamped(api.updateTodoPlan(id: id, change, domain: domain), as: owner,
                                    routes: api.taskRouteFeatures)
        guard generation == targetGeneration else { return res }
        replace(res)
        return res
    }

    private func optimisticPlanEdit(
        _ id: String,
        allowing predicate: (TodoItem) -> Bool = { _ in true },
        applyLocal: (inout TodoItem) -> Void,
        change: APIClient.TodoPlanChange,
        api: APIClient?
    ) -> Task<Bool, Never> {
        guard let before = todo(id: id), predicate(before) else { return Task { false } }
        let targetGeneration = generation
        // Optimistic, as toggleDone: a read already in flight cannot replace it.
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == id }) {
            applyLocal(&updated[idx])
            apply(updated)
        }
        return Task {
            guard generation == targetGeneration else { return false }
            do {
                try await updatePlan(id: id, change, api: api)
                return true
            } catch {
                putBack(before, generation: targetGeneration, error)
                return false
            }
        }
    }

    /// Moves a to-do to another due date (#2045: dragged on the calendar, or its "Change Due Date…"): drawn there at
    /// once, before the hub answers; a failed save puts it back and says why. The task ends with whether it was saved.
    @discardableResult
    func reschedule(_ id: String, to due: APIClient.TodoPlanChange.Due, api: APIClient? = nil) -> Task<Bool, Never> {
        optimisticPlanEdit(id, applyLocal: { $0 = TodoCalendar.moved($0, to: due) },
                           change: APIClient.TodoPlanChange(due: due), api: api)
    }

    /// Files to-do `id` under a knowledge-base project (its slug, "" for none; the To-dos list's menu, #10465): drawn there
    /// at once, as `reschedule` moves a due date; a failed save puts it back and says why. The task ends with whether it
    /// was saved. Projects belong to Core Tasks only: a Personal row refuses before touching the row or the hub.
    @discardableResult
    func refile(_ id: String, project: String, api: APIClient? = nil) -> Task<Bool, Never> {
        optimisticPlanEdit(id, allowing: \.allowsProjectEdit,
                           applyLocal: { $0.project = project.isEmpty ? nil : project },
                           change: APIClient.TodoPlanChange(project: project), api: api)
    }

    /// Surfaces a failed explicit to-do write (`toggleDone`, `reschedule`, `refile`, `delete`): `AppModel.show`
    /// silences timeouts under `isQuiet` (intended for retried background reads), so a timed-out write that rolled
    /// back instead shows an explicit error toast.
    static func reportWriteFailure(_ error: Error,
                                   show: @MainActor (Error) -> Void = { AppModel.shared.show($0) },
                                   toast: @MainActor (Toast) -> Void = { AppModel.shared.toast = $0 }) {
        if error.isTimeout {
            let message = if let api = error as? APIError, api.userMessage != nil {
                api.localizedDescription
            } else {
                (error as? APIError)?.businessMessage
                    ?? String(localized: "The request timed out. Try again later.")
            }
            toast(Toast(message, style: .error))
            Haptics.error()
            return
        }
        show(error)
    }

    /// Reverts a single optimistic row edit without disturbing concurrent changes to other rows.
    private func revert(_ before: TodoItem, generation targetGeneration: Int) -> Bool {
        guard generation == targetGeneration else { return false }
        mutationRevision += 1
        var back = todos
        if let idx = back.firstIndex(where: { $0.id == before.id }) {
            back[idx] = before
            apply(back)
        }
        return true
    }

    /// A change drawn before the hub answered failed: the to-do back as it was (only it, so what else changed meanwhile
    /// stays), and why, felt as well as shown (offline has its own haptic, in `notDone`).
    private func putBack(_ before: TodoItem, generation targetGeneration: Int, _ error: Error) {
        guard revert(before, generation: targetGeneration) else { return }
        Self.reportWriteFailure(error)
    }

    /// `api` is the client to write through (tests pass a fake hub's); the app uses the current hub connection.
    /// Closes an open to-do or reopens a closed one. `done` says which when the row knows better than `doneAt`: a failed
    /// start waiting on the owner reads open and is closed for good (#3713, `TodoTriageLogic.checksAsOpen`).
    @discardableResult
    func toggleDone(_ todo: TodoItem, done: Bool? = nil, api: APIClient? = nil,
                    onFailure: (@MainActor (Error) -> Void)? = nil) -> Task<Bool, Never> {
        let targetGeneration = generation
        let newDone = done ?? !todo.isDone
        let before = byID[todo.id] ?? todo
        // Optimistic update; a read already in flight cannot replace it.
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == todo.id }) {
            updated[idx].doneAt = newDone ? Date() : nil
            updated[idx].startError = nil // closed by the owner, or reopened: no longer failed (the hub does the same)
            apply(updated)
        }
        return Task {
            guard generation == targetGeneration else { return false }
            do {
                _ = try await update(id: todo.id, done: newDone, api: api)
                return generation == targetGeneration
            } catch {
                // Revert only this to-do on failure so concurrent updates to other to-dos during a long confirmation
                // wait stay intact.
                guard revert(before, generation: targetGeneration) else { return false }
                if let onFailure { onFailure(error) } else { Self.reportWriteFailure(error) }
                return false
            }
        }
    }

    /// Marks a to-do seen (Got It, or opening it: #5707, docs/assistant/todo-status-sop.md "Seen") or, with `seen` false,
    /// takes the mark off (Undo). The list moves it at once (principle 7); the hub's mark takes the place of the local
    /// one, and a failure puts back the mark it had and throws. `after`: the moment that put it in Just finished, so the
    /// mark shown before the hub answers is not earlier than it on a clock behind the hub's. Only the mark is taken from
    /// the answer: the list's own fields (its ask) are not in it.
    func setSeen(id: String, _ seen: Bool, after: Date = .distantPast, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let before = byID[id]?.seenAt
        markSeen(id, seen ? max(Date(), after) : nil)
        do {
            let res = try await api.setTodoSeen(id: id, seen: seen)
            guard generation == targetGeneration else { return }
            markSeen(id, res.seenAt)
        } catch {
            if generation == targetGeneration { markSeen(id, before) }
            throw error
        }
    }

    /// Sets to-do `id`'s seen mark in the list; a read already in flight cannot put the old one back.
    private func markSeen(_ id: String, _ at: Date?) {
        guard let idx = todos.firstIndex(where: { $0.id == id }) else { return }
        mutationRevision += 1
        var updated = todos
        updated[idx].seenAt = at
        apply(updated)
    }

    func delete(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let domain = byID[id]?.domain ?? taskRouteFallbackDomain(api)
        try await api.deleteTodo(id: id, domain: domain)
        guard generation == targetGeneration else { return }
        mutationRevision += 1
        var updated = todos
        updated.removeAll { $0.id == id }
        apply(updated)
    }

    private func validateSomedayDomain(id: String, on: Bool, domain: TodoDomain, api: APIClient) throws {
        let legacyRoutes = api.taskRouteFeatures.personalTodosRoute == .legacy
        if on {
            guard domain == .personal || legacyRoutes else { throw TodoDomainUnsupportedError(operation: "someday") }
        } else {
            guard domain == .personal || legacyRoutes || byID[id]?.hasActiveSomeday() == true else {
                throw TodoDomainUnsupportedError(operation: "someday")
            }
        }
    }

    /// Someday on to-do `id`, back on `until` (nil: on no set day); `clearSomeday` brings it back now (#10226,
    /// docs/assistant/todos.md "Restores and Someday"). Strict dual-domain Hubs allow new deferrals only on Personal
    /// rows; clearing an older Core deferral stays available through the legacy Someday route.
    func setSomeday(id: String, until: Date?, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let domain = byID[id]?.domain ?? .personal
        try validateSomedayDomain(id: id, on: true, domain: domain, api: api)
        try await confirmed(id, api: api) { try await $0.setSomeday(id: id, until: until, domain: domain) }
    }

    func clearSomeday(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let domain = byID[id]?.domain ?? .personal
        try validateSomedayDomain(id: id, on: false, domain: domain, api: api)
        try await confirmed(id, api: api) { try await $0.clearSomeday(id: id, domain: domain) }
    }

    /// Applies a write's returned to-do immediately, then confirms it with the same list read as other confirmed writes.
    func applyConfirmed(_ result: TodoItem, api: APIClient) async throws {
        try await confirmed(result.id, api: api) { _ in result }
    }

    /// Restore on an inactive to-do: the hub's, so every device sees it (the app's own rules keep theirs on the device,
    /// `TodoRestores`, for hubs without `todo_view`).
    func restore(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        try await confirmed(id, api: api) { try await $0.restore(id: id) }
    }

    /// A write whose answer is the to-do: it takes the row's place (keeping the list's stamp), and the list is read again
    /// for the view, which the answer does not carry.
    private func confirmed(_ id: String, api: APIClient, _ write: (APIClient) async throws -> TodoItem) async throws {
        let targetGeneration = generation
        let res = try await stamped(write(api), as: byID[id]?.manager, routes: api.taskRouteFeatures)
        guard generation == targetGeneration else { return }
        replace(res)
        await confirmWrite(api: api)
    }

    /// One of the list's writes held on the device (`TodoOutbox`), sent with its op id through the to-do's own assistant
    /// (`manager`, its stamp when the list no longer has it; a new one's, the assistant it is made for). Its answer takes
    /// the row's place, and the list is read again for the view. Answers the new to-do's id for a create.
    /// `answered`: told as the hub answers, before the row is put in its place, with the new to-do's id and how many reads
    /// had begun: the outbox keeps it on disk as answered (never sent again), and lets it go once a later read lands.
    func write(_ write: TodoOutbox.Write, todo id: String, manager stamp: String?, opID: UUID,
               answered: @MainActor (TodoOutbox.Answer) -> Void = { _ in }, api injected: APIClient? = nil) async throws -> TodoWritten {
        let owner = byID[id]?.manager ?? stamp
        guard let api = (injected ?? AppModel.shared.api)?.manager(managers.naming(owner)) else {
            throw Self.notConnectedError()
        }
        let targetGeneration = generation
        var created: String?
        var delivered: String?
        let rowDomain: TodoDomain = byID[id]?.domain ?? {
            switch write {
            case .create(_, _, _, _, let project):
                return project?.isEmpty == false ? .task : .personal
            default:
                return taskRouteFallbackDomain(api)
            }
        }()
        switch write {
        case .done(let done):
            let reply = try await api.setTodoDoneReply(id: id, done: done, opID: opID, domain: rowDomain)
            let res = stamped(reply.todo, as: owner, routes: api.taskRouteFeatures)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            replace(res)
            // closed while its Agent still runs something (#25811): say so, with View and Undo
            if done, let work = reply.stillRunning {
                StillRunningNotice.show(work, title: res.title, todoID: id, passed: false, group: AppModel.shared.hub?.group ?? "")
            }
        case .someday(let on):
            try validateSomedayDomain(id: id, on: on, domain: rowDomain, api: api)
            let res = try await stamped(on ? api.setSomeday(id: id, until: nil, opID: opID, domain: rowDomain)
                                           : api.clearSomeday(id: id, opID: opID, domain: rowDomain),
                                        as: owner, routes: api.taskRouteFeatures)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            replace(res)
        case .delete:
            do {
                try await api.deleteTodo(id: id, opID: opID, domain: rowDomain)
            } catch where TodoNotThere.deleted(error) {
                // Gone already (deleted on another device, or a repeat whose first answer was lost): what this one asked for.
            }
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            mutationRevision += 1
            apply(todos.filter { $0.id != id })
        case .create(let title, let notes, let dueAt, let dueDate, let project):
            let createDomain: TodoDomain = (project?.isEmpty == false) ? .task : .personal
            let res = try await stamped(api.createTodo(title: title, notes: notes, dueAt: dueAt, dueDate: dueDate, project: project,
                                                       opID: opID, domain: createDomain), as: stamp,
                                        routes: api.taskRouteFeatures)
            // Before its row is put in: the one recount that follows sees the hub's row and no longer the drawn one.
            answered(.init(created: res.id, read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(created: res.id) }
            created = res.id
            replace(res)
        case .answer(let a):
            delivered = try await answer(a, todo: id, opID: opID, api: api)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
        }
        await confirmWrite(api: api)
        return TodoWritten(created: created, delivered: delivered)
    }

    /// An answer to one of to-do `id`'s own asks (#10465; proposal 3.7): through the asks route while the hub lists
    /// `todo_asks`, else today's accept route (a decision, by its round) or retry route. A manager that reconnected at an
    /// older version answers the asks route 404 or 405 without the route's codes (`TodoAskRefusal.routeMissing`): today's
    /// routes then, which take no op id. A step's ask lifted onto its parent's row goes to the asks route on the parent,
    /// which names it, and to today's routes on the step itself. The view that shows it comes with the read after it.
    /// Returns the asks route's `delivered` (#25289): "pending" while the answer is recorded and on its way to the Agent,
    /// "none" when the supervisor has it instead; nil from today's routes, which say neither.
    @discardableResult
    private func answer(_ a: TodoOutbox.AskAnswer, todo id: String, opID: UUID, api: APIClient) async throws -> String? {
        if v1.features().asks, !a.ask.isEmpty {
            do {
                // What a closed task's Agent still runs comes back from the routes that close it (PATCH done, the
                // accept route), not from this one (#25811)
                return try await api.answerAsk(todo: id, ask: a.ask, a.body, opID: opID).delivered
            } catch where TodoAskRefusal.routeMissing(error) {}
        }
        let target = a.step ?? id
        if a.kind == OwnerAskKind.retry {
            _ = try await api.retryTodo(target)
            return nil
        }
        guard let round = a.round else {
            // No round to answer by (an ask from a newer manager the accept route cannot name): nothing went.
            throw APIError(status: 409, message: String(localized: "Already handled"), fields: ["code": TodoAskRefusal.stale])
        }
        let work = try await api.acceptTodo(target, askedAt: round, option: a.option, response: a.response,
                                            executionMode: a.executionMode, executionRevision: a.executionRevision)
        // it passed it while its Agent still runs something (#25811): the hub says so only then
        if let work {
            StillRunningNotice.show(work, title: byID[target]?.title ?? "", todoID: target, passed: true, group: AppModel.shared.hub?.group ?? "")
        }
        return nil
    }

    /// A fixed answer from the Needs You tray ("You Decide", …) to to-do `id`'s decision asked at `round`, which is not
    /// held: through the asks route with an op id of its own while the hub lists `todo_asks` and the view names the
    /// decision, else (or where the manager lacks the route) today's accept route.
    func respond(todo id: String, round: String, response: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let ask = askID(todo: id, round: round)
        if v1.features().asks, !ask.isEmpty {
            do {
                _ = try await api.answerAsk(todo: id, ask: ask, TodoAskAnswer(response: response), opID: UUID())
                return
            } catch where TodoAskRefusal.routeMissing(error) {}
        }
        try await api.acceptTodo(id, askedAt: round, response: response)
    }

    /// Where to-do `todo`'s decision asked at `round` takes an answer in the owner's own words (#24485): the decision
    /// its view lists, else its routed conversation, else (while the hub lists `todo_asks`) the round's own ask; nil:
    /// none, and Other… opens the to-do as before.
    func replyTarget(todo: TodoItem, round: String) -> DecisionReplies.Target? {
        DecisionReplies.target(viewAsk: askID(todo: todo.id, round: round), origin: todo.origin, round: round,
                               asks: v1.features().asks)
    }

    /// A decision answered in the owner's own words (#24485): through the asks route with `text`, or the routed
    /// conversation with its round, either with `opID`. True when it reached the Agent; false: recorded, and the
    /// to-do's supervisor passes it on (`delivered: none`).
    func answerInWords(todo id: String, round: String, _ target: DecisionReplies.Target, text: String, opID: UUID,
                       api injected: APIClient? = nil) async throws -> Bool {
        let api = try requireClient(for: id, api: injected)
        switch target {
        case .ask(let ask):
            return try await api.answerAsk(todo: id, ask: ask, TodoAskAnswer(text: text), opID: opID).delivered != "none"
        case .conversation(let conversation):
            _ = try await api.route(conversation: conversation, todoID: id, text: text, askedAt: round, opID: opID)
            return true
        }
    }

    /// `item` in its row's place, a new one first; a read already in flight cannot put the old one back.
    private func replace(_ item: TodoItem) {
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == item.id }) { updated[idx] = item } else { updated.insert(item, at: 0) }
        apply(updated)
    }

    private func setAgentLink(todoID: String, machineID: String, sessionID: String, linked: Bool, api injected: APIClient?) async throws {
        let api = try requireClient(for: todoID, api: injected)
        let targetGeneration = generation
        do {
            if linked {
                try await api.linkTodoAgent(todoID: todoID, machineID: machineID, sessionID: sessionID)
            } else {
                try await api.unlinkTodoAgent(todoID: todoID, machineID: machineID, sessionID: sessionID)
            }
        } catch {
            if generation == targetGeneration { await confirmWrite(api: api) }
            throw error
        }
        if generation == targetGeneration { await confirmWrite(api: api) }
    }

    func linkAgent(todoID: String, machineID: String, sessionID: String, api injected: APIClient? = nil) async throws {
        try await setAgentLink(todoID: todoID, machineID: machineID, sessionID: sessionID, linked: true, api: injected)
    }

    func unlinkAgent(todoID: String, machineID: String, sessionID: String, api injected: APIClient? = nil) async throws {
        try await setAgentLink(todoID: todoID, machineID: machineID, sessionID: sessionID, linked: false, api: injected)
    }

    /// Membership changes immediately; the hub then supplies the authoritative Agent attachments.
    @discardableResult
    func setSpace(todoID: String, space: TodoItem.Space, linked: Bool, api injected: APIClient? = nil) async throws -> Bool {
        guard !changingSpaces else { throw APIError(status: 409, message: String(localized: "Updating projects. Try again in a moment.")) }
        let api = try requireClient(for: todoID, api: injected)
        let targetGeneration = generation
        changingSpaces = true
        defer { if generation == targetGeneration { changingSpaces = false } }
        mutationRevision += 1
        let original = todos
        let via = "\(space.machineID)/\(space.space)"
        var optimistic = todos
        for index in optimistic.indices {
            guard linked || optimistic[index].id == todoID else { continue }
            optimistic[index].spaces?.removeAll { $0.machineID == space.machineID && $0.space == space.space }
            if !linked || optimistic[index].id != todoID {
                optimistic[index].agents.removeAll { $0.source == "space" && $0.via == via }
            }
            if linked && optimistic[index].id == todoID {
                optimistic[index].spaces = (optimistic[index].spaces ?? []) + [space]
            }
        }
        apply(optimistic)
        do {
            if linked {
                try await api.linkTodoSpace(todoID: todoID, machineID: space.machineID, space: space.space)
            } else {
                try await api.unlinkTodoSpace(todoID: todoID, machineID: space.machineID, space: space.space)
            }
            guard generation == targetGeneration else { return true }
            await confirmWrite(api: api)
            return true
        } catch {
            guard generation == targetGeneration else { throw error }
            mutationRevision += 1
            apply(original)
            if TodosLogic.isLegacySpacesRoute(error) {
                spacesSupported = false
                let upgrade = APIError(status: 404, message: String(localized: "This hub can't attach a whole group yet. Update the hub and try again."))
                self.error = upgrade.message
                throw upgrade
            }
            let message = error.shown
            self.error = message
            await confirmWrite(api: api)
            guard generation == targetGeneration else { throw error }
            self.error = message
            throw error
        }
    }

    func link(_ target: TodoLinkTarget, to todoID: String, api: APIClient? = nil) async throws {
        switch target {
        case .space(let project):
            try await setSpace(todoID: todoID, space: project, linked: true, api: api)
        case .agent(let machine, let session, _):
            try await linkAgent(todoID: todoID, machineID: machine, sessionID: session, api: api)
        }
    }

    func unlink(_ target: TodoLinkTarget, from todoID: String, api: APIClient? = nil) async throws {
        switch target {
        case .space(let project):
            try await setSpace(todoID: todoID, space: project, linked: false, api: api)
        case .agent(let machine, let session, _):
            try await unlinkAgent(todoID: todoID, machineID: machine, sessionID: session, api: api)
        }
    }

    /// Creation failure throws; a later link failure returns a message that preserves the created todo.
    func createAndLink(title: String, target: TodoLinkTarget, owner: Owner = .current, api: APIClient? = nil) async throws -> String? {
        if target.isSpace && changingSpaces {
            throw APIError(status: 409, message: String(localized: "Updating projects. Try again in a moment."))
        }
        let targetGeneration = generation
        let created = try await create(title: title, owner: owner, api: api)
        guard generation == targetGeneration else { return nil }
        do {
            try await link(target, to: created.id, api: api)
            return nil
        } catch {
            return TodosLogic.createdLinkFailure(error, isSpace: target.isSpace)
        }
    }
}

/// What the V1 list draws besides the rows, kept on disk beside them (`TodoStore.viewStateName`, written only while V1
/// is on): a launch draws the list filed as the hub filed it, with its numbers, before the first read.
nonisolated struct TodoViewCache: Codable, Equatable, Sendable {
    var views: [String: TodoSummary] = [:]
    var counts: TodoCounts?
    var places: TodoPlaces?
    /// The numbers and places the pages showed (`TodoCountsSource`, the current assistant's), drawn in the first frame.
    var shownCounts: TodoCounts?
    var shownPlaces: [TodoPlace]?
    /// When the hub last answered a read of the list (`TodoStore.readAt`).
    var readAt: Date?
}
