#if os(iOS) && canImport(PersonaNavigationSchedules)
import Foundation
import Observation
import PersonaNavigationSchedules
import PersonaWire

/// Canonical sidebar pages managed on iOS and synced through `/api/v1/navigation`.
/// Assistant and Agents stay primary destinations and Settings remains a fixed recovery entry outside this list.
enum SidebarNavigationCatalog {
    nonisolated struct PageItem: Identifiable, Equatable, Sendable {
        let id: NavigationPageID
        let title: String
        let subtitle: String?
        let symbol: String
        let defaultVisible: Bool
        let isExtension: Bool
    }

    nonisolated static let inbox = NavigationPageID(rawValue: "inbox")
    nonisolated static let messages = NavigationPageID(rawValue: "messages")
    nonisolated static let starred = NavigationPageID(rawValue: "starred")
    nonisolated static let todos = NavigationPageID(rawValue: "todos")
    /// To-dos' two pages once it has split (#24893, `TodosSplit`), the web's keys.
    nonisolated static let personalTodos = NavigationPageID(rawValue: "personal-todos")
    nonisolated static let tasks = NavigationPageID(rawValue: "tasks")
    nonisolated static let routines = NavigationPageID(rawValue: "routines")
    nonisolated static let knowledge = NavigationPageID(rawValue: "kb")
    nonisolated static let health = NavigationPageID(rawValue: "health")
    nonisolated static let machines = NavigationPageID(rawValue: "machines")

    nonisolated static func extensionID(owner: String, id: String) -> NavigationPageID {
        NavigationPageID(rawValue: "p:\(owner)/\(id)")
    }

    nonisolated static func extensionID(for place: ExtensionUIPlace) -> NavigationPageID {
        extensionID(owner: place.owner, id: place.id)
    }

    nonisolated static func hubVisibilityPage(for id: NavigationPageID) -> HubNavigationPage? {
        switch id {
        case inbox: .inbox
        case todos: .todos
        case routines: .routines
        default: nil
        }
    }

    nonisolated static func hiddenHubPages(in arrangement: NavigationArrangement) -> Set<HubNavigationPage> {
        var hidden: Set<HubNavigationPage> = []
        if arrangement.visibility(of: inbox) == .hidden { hidden.insert(.inbox) }
        if arrangement.visibility(of: todos) == .hidden { hidden.insert(.todos) }
        if arrangement.visibility(of: routines) == .hidden { hidden.insert(.routines) }
        return hidden
    }

    /// What a saved page key (the sidebar's order, a page pinned to the tab bar, `/api/v1/navigation`) names now among
    /// the pages there are (`availablePages`): the page itself while it is there; across To-dos' split (#24893) the page
    /// in its place — To-dos as Tasks, where its needs-you count went (`todoNavigationCount`; what a pinned To-dos was
    /// pinned for), one pin staying one pin; Tasks or Personal To-dos as To-dos once the Task Kernel is off; nil when no
    /// page there answers to it (its module off, its extension gone), for the caller to drop quietly. The web has no
    /// pinned pages and its sidebar keeps a missing page's place (`keepAbsent`), so this is the iPhone's rule for now.
    /// Read-time only: what is saved stays the key the user chose. Written back as the page it resolved to, a pinned
    /// To-dos saved as `tasks` would not come back as To-dos once the Task Kernel is off. Two saved keys may resolve to
    /// the same page (Tasks and Personal To-dos both as To-dos); the caller keeps the first.
    nonisolated static func resolve(_ saved: NavigationPageID, in available: [PageItem]) -> PageItem? {
        if let page = available.first(where: { $0.id == saved }) { return page }
        let stand: NavigationPageID? = switch saved {
        case todos: tasks
        case tasks, personalTodos: todos
        default: nil
        }
        return stand.flatMap { id in available.first { $0.id == id } }
    }

    /// The side of the To-dos place `id` opens on once To-dos has split (#24893); nil for any other page.
    nonisolated static func todosSurface(for id: NavigationPageID) -> TasksKernelSurface? {
        switch id {
        case personalTodos: .personal
        case tasks: .core
        default: nil
        }
    }

    /// Opens `id` when it is a side of the split To-dos place: that side, then `show` (the To-dos place). False for any
    /// other page, which its caller opens as it always has. The sidebar, More and the tab bar open them all here.
    @MainActor @discardableResult static func openTodosSide(_ id: NavigationPageID, show: () -> Void) -> Bool {
        guard let surface = todosSurface(for: id) else { return false }
        TodosSurfaceRequest.shared.open(surface, then: show)
        return true
    }

    /// Resolves whether a page is shown in the sidebar list. Explicit hidden always wins over shown and defaults.
    nonisolated static func isVisible(_ page: PageItem, in arrangement: NavigationArrangement) -> Bool {
        switch arrangement.visibility(of: page.id) {
        case .hidden: false
        case .shown: true
        case .automatic: page.defaultVisible
        }
    }

    /// Orders available iOS pages according to the hub arrangement while placing newly available pages by default order.
    nonisolated static func orderedCatalog(_ available: [PageItem], using arrangement: NavigationArrangement) -> [PageItem] {
        let byID = Dictionary(uniqueKeysWithValues: available.map { ($0.id, $0) })
        return arrangement.orderedPages(available.map(\.id)).compactMap { byID[$0] }
    }

    /// Returns visible pages in confirmed sidebar order, honoring `hiddenFallback` before the first store load completes.
    nonisolated static func visiblePages(
        _ available: [PageItem],
        using arrangement: NavigationArrangement,
        hiddenFallback: Set<HubNavigationPage> = [],
        isLoaded: Bool = true
    ) -> [PageItem] {
        orderedCatalog(available, using: arrangement).filter { page in
            if !isLoaded, let legacy = hubVisibilityPage(for: page.id), hiddenFallback.contains(legacy) {
                return false
            }
            return isVisible(page, in: arrangement)
        }
    }

    /// Builds the editable iOS sidebar catalog in default order. Settings stays outside this list as a fixed recovery entry.
    @MainActor static func availablePages(
        hasMessages: Bool,
        hasStarred: Bool,
        hasTodos: Bool,
        todosSplit: Bool = false,
        hasHealth: Bool,
        extensionPages: [ExtensionUIPlace]
    ) -> [PageItem] {
        var items: [PageItem] = [
            PageItem(id: inbox, title: String(localized: "Inbox"), subtitle: nil, symbol: Theme.Icon.inbox, defaultVisible: true, isExtension: false),
        ]
        if hasMessages {
            items.append(PageItem(id: messages, title: String(localized: "Messages [Quote Views 4da199]"), subtitle: nil, symbol: Theme.Icon.messages, defaultVisible: true, isExtension: false))
        }
        if hasStarred {
            items.append(PageItem(id: starred, title: String(localized: "Starred"), subtitle: nil, symbol: Theme.Icon.starredMessage, defaultVisible: true, isExtension: false))
        }
        if hasTodos && todosSplit {
            // To-dos split (#24893): Personal To-dos and Tasks in its place, as on the web
            items.append(PageItem(id: personalTodos, title: String(localized: "Personal To-dos [Tasks Kernel]"), subtitle: nil, symbol: Theme.Icon.todo, defaultVisible: true, isExtension: false))
            items.append(PageItem(id: tasks, title: String(localized: "Tasks [Tasks Kernel]"), subtitle: nil, symbol: Theme.Icon.goal, defaultVisible: true, isExtension: false))
        } else if hasTodos {
            items.append(PageItem(id: todos, title: String(localized: "To-dos"), subtitle: nil, symbol: Theme.Icon.todo, defaultVisible: true, isExtension: false))
        }
        items.append(PageItem(id: routines, title: String(localized: "Scheduled Tasks"), subtitle: nil, symbol: Theme.Icon.schedule, defaultVisible: true, isExtension: false))
        items.append(PageItem(id: knowledge, title: String(localized: "Knowledge"), subtitle: nil, symbol: Theme.Icon.knowledge, defaultVisible: true, isExtension: false))
        if hasHealth {
            items.append(PageItem(id: health, title: String(localized: "Health"), subtitle: nil, symbol: Theme.Icon.health, defaultVisible: true, isExtension: false))
        }
        items.append(PageItem(id: machines, title: String(localized: "Resources"), subtitle: nil, symbol: Theme.Icon.machines, defaultVisible: true, isExtension: false))
        var seen = Set(items.map(\.id))
        for place in extensionPages {
            let pageID = extensionID(for: place)
            guard seen.insert(pageID).inserted else { continue }
            items.append(PageItem(
                id: pageID,
                title: place.title,
                subtitle: place.ownerName,
                symbol: ExtensionSlots.icon(place.icon),
                defaultVisible: true,
                isExtension: true
            ))
        }
        return items
    }
}

/// Main-actor controller owning one `NavigationStore` per selected hub/link binding.
/// Rebuilds the store whenever pairing, credential or link changes and publishes snapshots only from the current store.
@MainActor @Observable final class SidebarNavigationController {
    nonisolated struct Snapshot: Equatable, Sendable {
        var confirmedArrangement: NavigationArrangement
        var arrangement: NavigationArrangement
        var access: NavigationViewState.Access
        var hasDraft: Bool
        var isRefreshing: Bool
        var isSaving: Bool
        var refreshFailure: NavigationFailure?
        var saveFailure: NavigationFailure?

        static let empty = Snapshot(
            confirmedArrangement: NavigationArrangement(),
            arrangement: NavigationArrangement(),
            access: .unloaded,
            hasDraft: false,
            isRefreshing: false,
            isSaving: false,
            refreshFailure: nil,
            saveFailure: nil
        )

        init(
            confirmedArrangement: NavigationArrangement,
            arrangement: NavigationArrangement,
            access: NavigationViewState.Access,
            hasDraft: Bool,
            isRefreshing: Bool,
            isSaving: Bool,
            refreshFailure: NavigationFailure?,
            saveFailure: NavigationFailure?
        ) {
            self.confirmedArrangement = confirmedArrangement
            self.arrangement = arrangement
            self.access = access
            self.hasDraft = hasDraft
            self.isRefreshing = isRefreshing
            self.isSaving = isSaving
            self.refreshFailure = refreshFailure
            self.saveFailure = saveFailure
        }

        init(_ state: NavigationViewState) {
            self.confirmedArrangement = state.confirmedArrangement
            self.arrangement = state.arrangement
            self.access = state.access
            self.hasDraft = state.hasDraft
            self.isRefreshing = state.isRefreshing
            self.isSaving = state.isSaving
            self.refreshFailure = state.refreshFailure
            self.saveFailure = state.saveFailure
        }
    }

    nonisolated struct BindingKey: Equatable, Sendable {
        let group: String
        let linkID: ObjectIdentifier?
        let config: ServerConfig
        let hasFullAccess: Bool
    }

    static let shared = SidebarNavigationController()

    private(set) var snapshot: Snapshot = .empty
    private(set) var hasFullAccess = false
    private(set) var isBound = false

    @ObservationIgnored private var store: NavigationStore?
    @ObservationIgnored private var binding: BindingKey?
    @ObservationIgnored private var generation: UInt64 = 0
    @ObservationIgnored private var pendingEdits: Task<Void, Never>?
    @ObservationIgnored private var activeRefresh: Task<Void, Never>?
    @ObservationIgnored var onConfirmedChange: ((NavigationArrangement, String, ObjectIdentifier?) -> Void)?

    /// Trivial initializer (P3): no network, IO or timers on creation.
    init() {}

    var confirmedArrangement: NavigationArrangement { snapshot.confirmedArrangement }
    var draftArrangement: NavigationArrangement { snapshot.arrangement }
    var isLoaded: Bool { snapshot.access != .unloaded }
    /// Edit controls require both a writable hub route and a full-access device role.
    var canEdit: Bool { isBound && hasFullAccess && snapshot.access == .editable }

    /// Scoped `APIClient` transport adapter mapping `APIError.status` so `NavigationClient` distinguishes 404/405 fallback from failures.
    nonisolated static func makeClient(api: APIClient) -> NavigationClient {
        let scoped = api.showing(nil)
        return NavigationClient { request in
            do {
                let data: Data
                if let body = request.body {
                    data = try await scoped.request(request.method.rawValue, request.path, body: body, timeout: 10)
                } else {
                    data = try await scoped.request(request.method.rawValue, request.path, timeout: 10)
                }
                return NavigationClient.Response(status: 200, body: data)
            } catch let error as APIError {
                if error.status > 0 {
                    return NavigationClient.Response(status: error.status)
                }
                throw error
            }
        }
    }

    /// Binds to the selected hub and link, replacing the underlying `NavigationStore` on any pairing, credential, role or link change.
    func bind(group: String?, linkID: ObjectIdentifier?, api: APIClient?, hasFullAccess: Bool = true) {
        guard let group, let api, !api.config.isDemo else {
            resetBinding()
            return
        }
        let next = BindingKey(group: group, linkID: linkID, config: api.config, hasFullAccess: hasFullAccess)
        guard next != binding else { return }
        generation &+= 1
        pendingEdits?.cancel()
        pendingEdits = nil
        activeRefresh?.cancel()
        activeRefresh = nil
        binding = next
        isBound = true
        self.hasFullAccess = hasFullAccess
        store = NavigationStore(client: Self.makeClient(api: api))
        snapshot = .empty
    }

    func bind(hub: HubLink?, hasFullAccess: Bool = true) {
        guard let hub, !hub.isDemo else {
            resetBinding()
            return
        }
        bind(group: hub.group, linkID: ObjectIdentifier(hub), api: hub.api.showing(nil), hasFullAccess: hasFullAccess)
    }

    private func resetBinding() {
        guard binding != nil || isBound || snapshot != .empty else { return }
        generation &+= 1
        pendingEdits?.cancel()
        pendingEdits = nil
        activeRefresh?.cancel()
        activeRefresh = nil
        binding = nil
        store = nil
        isBound = false
        hasFullAccess = false
        snapshot = .empty
    }

    @discardableResult
    func refresh() -> Task<Void, Never>? {
        guard let store, let currentBinding = binding else { return nil }
        let gen = generation
        if !snapshot.isSaving {
            snapshot.isRefreshing = true
            snapshot.refreshFailure = nil
        }
        let task = Task {
            let before = self.snapshot.confirmedArrangement
            await store.refresh()
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.publish(latest, previousConfirmed: before, binding: currentBinding)
        }
        activeRefresh = task
        return task
    }

    @discardableResult
    func apply(_ edit: NavigationEdit) -> Task<Void, Never>? {
        guard canEdit, let store else { return nil }
        let gen = generation
        // Publish local feedback immediately before awaiting the store actor.
        snapshot.arrangement = snapshot.arrangement.applying(edit)
        snapshot.hasDraft = true
        let previous = pendingEdits
        let task = Task {
            await previous?.value
            guard self.generation == gen else { return }
            await store.apply(edit)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            if self.snapshot != latest { self.snapshot = latest }
        }
        pendingEdits = task
        return task
    }

    @discardableResult
    func save() -> Task<Void, Never>? {
        guard canEdit, snapshot.hasDraft, !snapshot.isSaving, let store, let currentBinding = binding else { return nil }
        let gen = generation
        let previousEdits = pendingEdits
        // Publish saving feedback immediately.
        snapshot.isSaving = true
        snapshot.saveFailure = nil
        return Task {
            await previousEdits?.value
            guard self.generation == gen else { return }
            let before = self.snapshot.confirmedArrangement
            await store.save()
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.publish(latest, previousConfirmed: before, binding: currentBinding)
        }
    }

    @discardableResult
    func discardDraft() -> Task<Void, Never>? {
        guard !snapshot.isSaving, let store else { return nil }
        let gen = generation
        let previousEdits = pendingEdits
        snapshot.arrangement = snapshot.confirmedArrangement
        snapshot.hasDraft = false
        snapshot.saveFailure = nil
        return Task {
            await previousEdits?.value
            guard self.generation == gen else { return }
            await store.discardDraft()
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            if self.snapshot != latest { self.snapshot = latest }
        }
    }

    /// Feeds a live WebSocket `navigation` frame only when it came from the currently bound hub link.
    @discardableResult
    func receiveWebSocketFrame(_ data: Data, group: String, linkID: ObjectIdentifier?) -> Task<Void, Never>? {
        guard let store, let currentBinding = binding,
              currentBinding.group == group, currentBinding.linkID == linkID,
              let event = try? JSONDecoder().decode(NavigationEvent.self, from: data)
        else { return nil }
        let gen = generation
        return Task {
            let before = self.snapshot.confirmedArrangement
            await store.receive(event)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.publish(latest, previousConfirmed: before, binding: currentBinding)
        }
    }

    private func publish(_ latest: Snapshot, previousConfirmed: NavigationArrangement, binding: BindingKey) {
        if snapshot != latest { snapshot = latest }
        if latest.confirmedArrangement != previousConfirmed {
            onConfirmedChange?(latest.confirmedArrangement, binding.group, binding.linkID)
        }
    }
}

/// Localized plain-language messages for sidebar navigation sync states and failures.
enum SidebarNavigationText {
    static func visibilityTitle(_ visibility: NavigationArrangement.Visibility) -> String {
        switch visibility {
        case .automatic: String(localized: "Default [Sidebar Visibility]", defaultValue: "Default", comment: "Sidebar page visibility: follow default")
        case .shown: String(localized: "Shown [Sidebar Visibility]", defaultValue: "Shown", comment: "Sidebar page visibility: explicitly shown")
        case .hidden: String(localized: "Hidden [Sidebar Visibility]", defaultValue: "Hidden", comment: "Sidebar page visibility: explicitly hidden")
        }
    }

    static func failureMessage(_ failure: NavigationFailure) -> String {
        switch failure {
        case .transport:
            String(localized: "Couldn't reach the hub. Check your connection and try again.")
        case .httpStatus(403):
            String(localized: "Only a device with full access can change sidebar arrangement.")
        case .httpStatus(let status):
            String(localized: "The hub returned an error (HTTP \(status)). Try again.")
        case .invalidResponse:
            String(localized: "The hub sent an unexpected navigation response.")
        case .cancelled:
            String(localized: "The request was cancelled.")
        }
    }
}
#endif
