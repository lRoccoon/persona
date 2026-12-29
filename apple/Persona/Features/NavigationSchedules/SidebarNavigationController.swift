#if os(iOS) && canImport(PersonaNavigationSchedules)
import Foundation
import Observation
import PersonaNavigationSchedules
import PersonaWire

/// Canonical sidebar pages managed on iOS and synced through `/api/v1/navigation`.
/// Assistant and Agents stay primary destinations. All sidebar pages — built-in pages (including `settings`) and
/// extension pages (`p:*`) — default to hidden until explicitly opted in via `sidebar_enabled`
/// (`navigation_sidebar_visibility_v2`), while Settings remains reachable via the footer/top-bar/switcher recovery entries.
enum SidebarNavigationCatalog {
    nonisolated struct PageItem: Identifiable, Equatable, Sendable {
        let id: NavigationPageID
        let title: String
        let subtitle: String?
        let symbol: String
        let defaultVisible: Bool
        let isExtension: Bool
        let supportsArrangement: Bool

        init(
            id: NavigationPageID,
            title: String,
            subtitle: String?,
            symbol: String,
            defaultVisible: Bool,
            isExtension: Bool,
            supportsArrangement: Bool = true
        ) {
            self.id = id
            self.title = title
            self.subtitle = subtitle
            self.symbol = symbol
            self.defaultVisible = defaultVisible
            self.isExtension = isExtension
            self.supportsArrangement = supportsArrangement
        }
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
    nonisolated static let healthExtensionHome = extensionID(owner: HealthExtensionRoute.extensionID, id: HealthExtensionRoute.homeUIID)
    nonisolated static let machines = NavigationPageID(rawValue: "machines")
    nonisolated static let settings = NavigationPageID(rawValue: "settings")

    /// Primary shell destinations (not optional built-in pages) that remain visible unless explicitly omitted.
    private nonisolated static let primaryEntries: Set<String> = ["assistant", "persona", "agents"]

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
        case healthExtensionHome: health
        case health: healthExtensionHome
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

    /// True when the hub offers the official Health extension's nav page slot.
    nonisolated static func hasHealthExtensionHomeSlot(in extensionPages: [ExtensionUIPlace]) -> Bool {
        extensionPages.contains(where: HealthPlaceRouteResolver.isHealthExtensionHomeSlot)
    }

    /// True when the merged `health` catalog entry is backed by the official Health extension rather than legacy
    /// read-only Health history.
    nonisolated static func hasHealthExtensionBackedPage(in available: [PageItem]) -> Bool {
        available.contains { isHealthExtensionBacked($0) }
    }

    nonisolated static func isHealthExtensionBacked(_ page: PageItem) -> Bool {
        page.id == health && page.isExtension
    }

    /// Storage key for visibility choices on `page`: the official Health extension's own `p:health/home` key when
    /// installed, matching Web's extension-keyed placement.
    nonisolated static func arrangementKey(for page: PageItem) -> NavigationPageID {
        isHealthExtensionBacked(page) ? healthExtensionHome : page.id
    }

    /// Effective placement visibility for a page. For the merged Health entry backed by the official extension,
    /// mirror Web's legacy projection: an explicit `p:health/home` placement wins over legacy `health` placement.
    nonisolated static func visibility(of page: PageItem, in arrangement: NavigationArrangement) -> NavigationArrangement.Visibility {
        if isHealthExtensionBacked(page) {
            return healthExtensionVisibility(in: arrangement)
        }
        return arrangement.visibility(of: page.id)
    }

    nonisolated static func healthExtensionVisibility(in arrangement: NavigationArrangement) -> NavigationArrangement.Visibility {
        if pageList(arrangement.hidden, contains: healthExtensionHome) { return .hidden }
        if pageList(arrangement.shown, contains: healthExtensionHome) { return .shown }
        return arrangement.visibility(of: health)
    }

    nonisolated static func pageList(_ ids: [NavigationPageID], contains page: NavigationPageID) -> Bool {
        ids.contains { id in
            if id == page { return true }
            return NavigationSidebarVisibility.canonicalPageID(id) == page
        }
    }

    private nonisolated static func omittedContains(_ omitted: Set<NavigationPageID>, _ page: NavigationPageID) -> Bool {
        omitted.contains(page) || omitted.contains { id in
            NavigationSidebarVisibility.canonicalPageID(id) == page
        }
    }

    private nonisolated static func enabledContains(_ enabled: Set<NavigationPageID>, _ page: NavigationPageID) -> Bool {
        enabled.contains(page) || enabled.contains { id in
            NavigationSidebarVisibility.canonicalPageID(id) == page
        }
    }

    /// Under `navigation_sidebar_visibility_v2`, matches Web's `projectLegacyHealthEnabled`: an explicit opt-in
    /// under either `p:health/home` or the legacy built-in `health` key keeps the merged Health entry visible until
    /// disabled (and disabling clears both keys via `HealthExtensionVisibilityPolicy`).
    nonisolated static func isHealthExtensionEnabled(_ enabled: Set<NavigationPageID>) -> Bool {
        enabledContains(enabled, healthExtensionHome) || enabledContains(enabled, health)
    }

    /// Web's `projectLegacyHealthOmitted` only lets an explicit `p:health/home` placement override legacy `health`
    /// omission. Legacy `health` shown/hidden placement is inherited by `healthExtensionVisibility` when no explicit
    /// extension placement exists, and never overrides an omission. The rule is injectable so a mutant can run the
    /// real catalog decision path with the old precedence instead of a test-only copy of it.
    nonisolated static func hasExplicitHealthPlacement(
        in arrangement: NavigationArrangement,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> Bool {
        placementRule.hasExplicitPlacement(arrangement)
    }

    /// Web's `projectLegacyHealthOmitted`: omitting legacy `health` hides the extension-backed entry unless an
    /// explicit `p:health/home` placement exists; `p:health/home` omission always hides it.
    nonisolated static func isHealthExtensionOmitted(
        _ omitted: Set<NavigationPageID>,
        arrangement: NavigationArrangement?,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> Bool {
        if omittedContains(omitted, healthExtensionHome) { return true }
        guard omittedContains(omitted, health) else { return false }
        guard let arrangement else { return true }
        return !placementRule.hasExplicitPlacement(arrangement)
    }

    /// Resolves whether a page is shown in the sidebar list once opted in via `sidebar_enabled`.
    /// Opt-in is gated separately by `showsEntry(..., enabling:)` so `isVisible` only checks whether
    /// an opted-in page is explicitly sent to More (`pages.hidden`).
    nonisolated static func isVisible(_ page: PageItem, in arrangement: NavigationArrangement) -> Bool {
        switch visibility(of: page, in: arrangement) {
        case .hidden: false
        case .shown, .automatic: true
        }
    }

    /// Orders available iOS pages according to the hub arrangement while placing newly available pages by default order.
    nonisolated static func orderedCatalog(_ available: [PageItem], using arrangement: NavigationArrangement) -> [PageItem] {
        let byID = Dictionary(uniqueKeysWithValues: available.map { ($0.id, $0) })
        return arrangement.orderedPages(available.map(\.id)).compactMap { byID[$0] }
    }

    /// Splits pages into currently visible (draggable) rows and hidden/opt-in rows.
    /// All sidebar pages — built-in (including `settings` and fixed places) and extension (`p:`) — start in `hidden`
    /// until listed in `enabled` (and not `omitted`).
    struct EditorPages {
        var pages: [PageItem] = []
        var hidden: [PageItem] = []

        init() {}

        /// `places`: what this hub offers of the fixed places; one it does not offer is not listed, so it cannot be
        /// shown again from here while the hub cannot serve it (its omission stays saved as it is).
        init(_ available: [PageItem], arrangement: NavigationArrangement, omitted: Set<NavigationPageID>,
             enabled: Set<NavigationPageID> = [],
             places: SidebarPlaceAvailability = .allOffered) {
            var seen = Set<NavigationPageID>()
            let healthExtensionBacked = SidebarNavigationCatalog.hasHealthExtensionBackedPage(in: available)
            for page in SidebarNavigationCatalog.orderedCatalog(available, using: arrangement) {
                seen.insert(page.id)
                let shown = SidebarNavigationCatalog.showsEntry(
                    page.id.rawValue, omitting: omitted, enabling: enabled,
                    healthExtensionBacked: healthExtensionBacked, arrangement: arrangement
                )
                if shown { pages.append(page) } else { hidden.append(page) }
            }
            // Fixed optional built-in pages (including `settings`) and primary shortcuts omitted elsewhere.
            let fixedBuiltIn: [(String, String, String)] = [
                ("home", String(localized: "Overview [Sidebar]"), Theme.Icon.overview),
                ("recordings", MeetingWords.place, Theme.Icon.meeting),
                ("published", String(localized: "Published Pages [Web Publishing]"), Theme.Icon.web),
                ("terminal", String(localized: "Terminal"), Theme.Icon.terminal),
                ("settings", String(localized: "Settings"), Theme.Icon.settings),
            ]
            for (raw, title, symbol) in fixedBuiltIn where places.offers(raw) {
                let id = NavigationPageID(rawValue: raw)
                guard seen.insert(id).inserted else { continue }
                let item = PageItem(
                    id: id,
                    title: title,
                    subtitle: nil,
                    symbol: symbol,
                    defaultVisible: false,
                    isExtension: false,
                    supportsArrangement: false
                )
                if SidebarNavigationCatalog.showsEntry(raw, omitting: omitted, enabling: enabled) {
                    pages.append(item)
                } else {
                    hidden.append(item)
                }
            }
            for id in omitted.sorted(by: { $0.rawValue < $1.rawValue }) where places.offers(id.rawValue) {
                guard seen.insert(id).inserted else { continue }
                let title: String
                let symbol: String
                switch id.rawValue {
                case "assistant", "persona": (title, symbol) = (String(localized: "Assistant"), Theme.Icon.persona)
                case "agents": (title, symbol) = (String(localized: "Agents"), Theme.Icon.agents)
                case "published-pages": (title, symbol) = (String(localized: "Published Pages [Web Publishing]"), Theme.Icon.web)
                default: continue
                }
                hidden.append(PageItem(
                    id: id,
                    title: title,
                    subtitle: nil,
                    symbol: symbol,
                    defaultVisible: false,
                    isExtension: false,
                    supportsArrangement: false
                ))
            }
        }
    }

    /// Evaluates whether a page is omitted by `sidebar_omitted` alone (with local route aliases).
    /// Used by `visiblePages` together with `showsEntry(_:omitting:enabling:)` so v2 opt-in and v1 omission compose cleanly.
    nonisolated static func showsEntry(
        _ key: String,
        omitting omitted: Set<NavigationPageID>,
        healthExtensionBacked: Bool = false,
        arrangement: NavigationArrangement? = nil,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> Bool {
        guard let canonical = NavigationSidebarVisibility.canonicalPageID(key) else { return false }
        if canonical == health && healthExtensionBacked {
            return !isHealthExtensionOmitted(
                omitted, arrangement: arrangement, placementRule: placementRule
            )
        }
        return !pageAliases(for: canonical).contains(where: { omittedContains(omitted, $0) })
    }

    /// Evaluates sidebar / More visibility for a page key under the v2 default-hidden contract:
    /// - Primary shell destinations (`assistant`/`persona`, `agents`) remain shown unless explicitly omitted.
    /// - The merged `health` entry requires `p:health/home ∈ enabled` (and not omitted) when the official Health
    ///   extension is installed.
    /// - All other sidebar pages — built-in (including `settings`, `home`, `inbox`, `todos`, etc.) and extension (`p:`) —
    ///   are shown only when `key ∈ enabled` AND `key ∉ omitted` (accepting local route aliases such as
    ///   `published-pages` <-> `published`).
    nonisolated static func showsEntry(
        _ key: String,
        omitting omitted: Set<NavigationPageID>,
        enabling enabled: Set<NavigationPageID>,
        healthExtensionBacked: Bool = false,
        arrangement: NavigationArrangement? = nil,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> Bool {
        guard let canonical = NavigationSidebarVisibility.canonicalPageID(key) else { return false }
        if canonical == health && healthExtensionBacked {
            guard !isHealthExtensionOmitted(
                omitted, arrangement: arrangement, placementRule: placementRule
            ) else { return false }
            return isHealthExtensionEnabled(enabled)
        }
        let aliases = pageAliases(for: canonical)
        if aliases.contains(where: { omittedContains(omitted, $0) }) { return false }
        if primaryEntries.contains(canonical.rawValue) { return true }
        return aliases.contains(where: { enabledContains(enabled, $0) })
    }

    private nonisolated static func pageAliases(for canonical: NavigationPageID) -> [NavigationPageID] {
        switch canonical.rawValue {
        case "published-pages": [canonical, NavigationPageID(rawValue: "published")]
        case "published": [canonical, NavigationPageID(rawValue: "published-pages")]
        case "assistant": [canonical, NavigationPageID(rawValue: "persona")]
        case "persona": [canonical, NavigationPageID(rawValue: "assistant")]
        default: [canonical]
        }
    }

    /// Returns visible pages in confirmed sidebar order, honoring `sidebar_enabled` (default-hidden built-ins and
    /// extension pages), `sidebar_omitted`, and `hiddenFallback` before the first store load completes.
    nonisolated static func visiblePages(
        _ available: [PageItem],
        using arrangement: NavigationArrangement,
        sidebarOmitted rawSidebarOmitted: Set<NavigationPageID> = [],
        sidebarEnabled rawSidebarEnabled: Set<NavigationPageID> = [],
        hiddenFallback: Set<HubNavigationPage> = [],
        isLoaded: Bool = true,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> [PageItem] {
        let healthExtensionBacked = hasHealthExtensionBackedPage(in: available)
        var sidebarOmitted = rawSidebarOmitted
        if healthExtensionBacked {
            if isHealthExtensionOmitted(
                rawSidebarOmitted, arrangement: arrangement, placementRule: placementRule
            ) {
                sidebarOmitted.insert(health)
            } else {
                sidebarOmitted = sidebarOmitted.filter { NavigationSidebarVisibility.canonicalPageID($0) != health }
            }
        }
        return orderedCatalog(available, using: arrangement).filter { page in
            guard showsEntry(page.id.rawValue, omitting: sidebarOmitted) else { return false }
            if !isLoaded, let legacy = hubVisibilityPage(for: page.id), hiddenFallback.contains(legacy) {
                return false
            }
            return isVisible(page, in: arrangement)
        }.filter { page in
            showsEntry(
                page.id.rawValue,
                omitting: rawSidebarOmitted,
                enabling: rawSidebarEnabled,
                healthExtensionBacked: healthExtensionBacked,
                arrangement: arrangement,
                placementRule: placementRule
            )
        }
    }

    /// Builds the editable iOS sidebar catalog in default order. All sidebar pages — built-in and extension (`p:`) —
    /// default to hidden (`defaultVisible: false`) until explicitly opted in via `sidebar_enabled`.
    @MainActor static func availablePages(
        hasMessages: Bool,
        hasStarred: Bool,
        hasTodos: Bool,
        todosSplit: Bool,
        hasPersonalTodos: Bool,
        hasHealth: Bool,
        extensionPages: [ExtensionUIPlace]
    ) -> [PageItem] {
        var items: [PageItem] = [
            PageItem(id: inbox, title: String(localized: "Inbox"), subtitle: nil, symbol: Theme.Icon.inbox, defaultVisible: false, isExtension: false),
        ]
        if hasMessages {
            items.append(PageItem(id: messages, title: String(localized: "Messages [Quote Views 4da199]"), subtitle: nil, symbol: Theme.Icon.messages, defaultVisible: false, isExtension: false))
        }
        if hasStarred {
            items.append(PageItem(id: starred, title: String(localized: "Starred"), subtitle: nil, symbol: Theme.Icon.starredMessage, defaultVisible: false, isExtension: false))
        }
        if todosSplit {
            if hasPersonalTodos {
                items.append(PageItem(id: personalTodos, title: String(localized: "Personal To-dos [Tasks Kernel]"), subtitle: nil, symbol: Theme.Icon.todo, defaultVisible: false, isExtension: false))
            }
            items.append(PageItem(id: tasks, title: String(localized: "Tasks [Tasks Kernel]"), subtitle: nil, symbol: Theme.Icon.goal, defaultVisible: false, isExtension: false))
        } else if hasTodos {
            items.append(PageItem(id: todos, title: String(localized: "To-dos"), subtitle: nil, symbol: Theme.Icon.todo, defaultVisible: false, isExtension: false))
        }
        items.append(PageItem(id: routines, title: String(localized: "Scheduled Tasks"), subtitle: nil, symbol: Theme.Icon.schedule, defaultVisible: false, isExtension: false))
        items.append(PageItem(id: knowledge, title: String(localized: "Knowledge"), subtitle: nil, symbol: Theme.Icon.knowledge, defaultVisible: false, isExtension: false))
        if hasHealth {
            let healthExtensionInstalled = hasHealthExtensionHomeSlot(in: extensionPages)
            items.append(PageItem(
                id: health, title: String(localized: "Health"), subtitle: nil, symbol: Theme.Icon.health,
                defaultVisible: false, isExtension: healthExtensionInstalled
            ))
        }
        items.append(PageItem(id: machines, title: String(localized: "Resources"), subtitle: nil, symbol: Theme.Icon.machines, defaultVisible: false, isExtension: false))
        var seen = Set(items.map(\.id))
        for place in extensionPages {
            if hasHealth && HealthPlaceRouteResolver.isHealthExtensionHomeSlot(place) {
                continue
            }
            let pageID = extensionID(for: place)
            guard seen.insert(pageID).inserted else { continue }
            items.append(PageItem(
                id: pageID,
                title: place.title,
                subtitle: place.ownerName,
                symbol: ExtensionSlots.icon(place.icon),
                defaultVisible: false,
                isExtension: true
            ))
        }
        return items
    }
}

/// Injectable placement rule for the merged Health entry. The production default mirrors Web
/// `projectLegacyHealthOmitted`: only the extension's own `p:health/home` shown/hidden placement is explicit,
/// while legacy `health` placement is inherited and never overrides an omission. Tests inject a mutated rule so a
/// precedence mutant runs the real catalog decision path instead of a test-only reimplementation of it.
nonisolated struct HealthExtensionPlacementRule: Sendable {
    let hasExplicitPlacement: @Sendable (NavigationArrangement) -> Bool

    nonisolated init(hasExplicitPlacement: @escaping @Sendable (NavigationArrangement) -> Bool) {
        self.hasExplicitPlacement = hasExplicitPlacement
    }

    static let production = HealthExtensionPlacementRule { arrangement in
        SidebarNavigationCatalog.pageList(
            arrangement.shown, contains: SidebarNavigationCatalog.healthExtensionHome
        ) || SidebarNavigationCatalog.pageList(
            arrangement.hidden, contains: SidebarNavigationCatalog.healthExtensionHome
        )
    }
}

/// Pure multi-step write plan for the merged Health entry when the official Health extension is installed.
/// Web keys the extension entry as `p:health/home`, so iOS mirrors its writes:
/// - On v2 hubs (`canUpdateV2 == true`):
///   - Show (`visible: true`): `enable_page p:health/home`, then `restore_page p:health/home` if omitted, then
///     `restore_page health` if legacy `health` is omitted (when v1 omission writes are supported).
///   - Hide (`visible: false`): `disable_page p:health/home`, then `disable_page health` if legacy `health` is enabled, then `omit_page p:health/home` when v1 omission writes are supported so N-1 clients also hide Health.
/// - On v1-only hubs (`canUpdateV2 == false`):
///   - Show (`visible: true`): `restore_page p:health/home` / `restore_page health` if omitted, paired with local opt-in.
///   - Hide (`visible: false`): `omit_page p:health/home`, paired with clearing local opt-in for `p:health/home` & `health`.
/// Every follow-up write re-checks the generation fence immediately before it is sent, with no `await` in between.
nonisolated enum HealthExtensionVisibilityPolicy {
    enum Step: Equatable, Hashable, Sendable {
        case enableHealthHome
        case disableHealthHome
        case restoreHealthHome
        case restoreLegacyHealth
        case omitHealthHome
        case disableLegacyHealth

        var update: NavigationClient.SidebarUpdate? {
            switch self {
            case .enableHealthHome:
                NavigationClient.SidebarUpdate(.enable, page: SidebarNavigationCatalog.healthExtensionHome)
            case .disableHealthHome:
                NavigationClient.SidebarUpdate(.disable, page: SidebarNavigationCatalog.healthExtensionHome)
            case .restoreHealthHome:
                NavigationClient.SidebarUpdate(.restore, page: SidebarNavigationCatalog.healthExtensionHome)
            case .restoreLegacyHealth:
                NavigationClient.SidebarUpdate(.restore, page: SidebarNavigationCatalog.health)
            case .omitHealthHome:
                NavigationClient.SidebarUpdate(.omit, page: SidebarNavigationCatalog.healthExtensionHome)
            case .disableLegacyHealth:
                NavigationClient.SidebarUpdate(.disable, page: SidebarNavigationCatalog.health)
            }
        }
    }

    static func firstStep(
        visible: Bool,
        omitted: Set<NavigationPageID> = [],
        canUpdateV1: Bool = true,
        canUpdateV2: Bool
    ) -> Step? {
        if canUpdateV2 {
            return visible ? .enableHealthHome : .disableHealthHome
        }
        guard canUpdateV1 else { return nil }
        if visible {
            if omitted.contains(SidebarNavigationCatalog.healthExtensionHome) {
                return .restoreHealthHome
            }
            if omitted.contains(SidebarNavigationCatalog.health) {
                return .restoreLegacyHealth
            }
            return nil
        }
        return .omitHealthHome
    }

    /// The next follow-up cleanup still needed after a prior write succeeded, given the hub state it left.
    static func followUpStep(
        visible: Bool,
        omitted: Set<NavigationPageID>,
        enabled: Set<NavigationPageID>,
        canUpdateV1: Bool = true,
        canUpdateV2: Bool
    ) -> Step? {
        if visible {
            guard canUpdateV1 else { return nil }
            if omitted.contains(SidebarNavigationCatalog.healthExtensionHome) {
                return .restoreHealthHome
            }
            return omitted.contains(SidebarNavigationCatalog.health) ? .restoreLegacyHealth : nil
        }
        if canUpdateV2 && enabled.contains(SidebarNavigationCatalog.health) {
            return .disableLegacyHealth
        }
        if canUpdateV1 && !omitted.contains(SidebarNavigationCatalog.healthExtensionHome) {
            return .omitHealthHome
        }
        return nil
    }

    /// Generation fence re-checked immediately before each follow-up write.
    static func allowsFollowUp(captured: UInt64, current: UInt64) -> Bool {
        captured == current
    }
}

/// Which of the sidebar's fixed places (the rows outside `SidebarNavigationCatalog.availablePages`) this hub offers,
/// whatever the user chose to show: the sidebar's rows and Edit Pages' hidden list read this one answer. The user's own
/// choice is `SidebarNavigationCatalog.showsEntry`; a place shows when both allow it.
nonisolated struct SidebarPlaceAvailability: Equatable, Sendable {
    /// Meetings (`recordings`): while its library shows (`RecordingModule.showsLibrary`: the current hub grants recording,
    /// or there are meetings to read), and while a recording runs, so the way back to it, where it is stopped and saved,
    /// never goes away under it, even when the hub's connection drops during a first recording.
    let meetings: Bool

    init(showsLibrary: Bool, recordingRuns: Bool) {
        meetings = showsLibrary || recordingRuns
    }

    /// Every fixed place offered.
    static let allOffered = SidebarPlaceAvailability(showsLibrary: true, recordingRuns: false)

    /// What the hub the app follows offers now. Observed through the module registry, the recordings library and
    /// the recorder, so a sidebar that reads it draws again when one of them changes the answer.
    @MainActor static var current: SidebarPlaceAvailability {
        SidebarPlaceAvailability(showsLibrary: RecordingModule.showsLibrary, recordingRuns: RecordingCapture.shared.state != .idle)
    }

    /// Whether the fixed place with this key (a sidebar route name or a navigation page key) is offered. A key this does
    /// not decide (Starred, Terminal and the rest, which have their own capability checks) is offered.
    func offers(_ key: String) -> Bool {
        switch key {
        case "recordings": meetings
        default: true
        }
    }
}

/// Main-actor controller owning one `NavigationStore` per selected hub/link binding.
/// Rebuilds the store whenever pairing, credential or link changes and publishes snapshots only from the current store.
@MainActor @Observable final class SidebarNavigationController {
    nonisolated struct Snapshot: Equatable, Sendable {
        var sidebarOmitted: Set<NavigationPageID> = []
        var sidebarEnabled: Set<NavigationPageID> = []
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
            sidebarOmitted: Set<NavigationPageID> = [],
            sidebarEnabled: Set<NavigationPageID> = [],
            confirmedArrangement: NavigationArrangement,
            arrangement: NavigationArrangement,
            access: NavigationViewState.Access,
            hasDraft: Bool,
            isRefreshing: Bool,
            isSaving: Bool,
            refreshFailure: NavigationFailure?,
            saveFailure: NavigationFailure?
        ) {
            self.sidebarOmitted = sidebarOmitted
            self.sidebarEnabled = sidebarEnabled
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
            self.sidebarOmitted = state.sidebarOmitted
            self.sidebarEnabled = state.sidebarEnabled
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
    private(set) var isDemoMode = false
    private(set) var updatingEntry: NavigationPageID?
    private(set) var sidebarFailure: NavigationFailure?
    /// Local opt-in sidebar page keys used when the bound hub lacks `navigation_sidebar_visibility_v2` or in Demo Mode.
    private(set) var localEnabledPages: Set<NavigationPageID> = []
    /// Latched once `navigation_sidebar_visibility_v2` is observed or restored from the persisted cache for this hub
    /// binding, so cold offline launches and reconnects keep showing the hub's cached `sidebar_enabled` until a live
    /// `hello` proves the hub lacks v2.
    private(set) var negotiatedV2 = false

    @ObservationIgnored private var store: NavigationStore?
    @ObservationIgnored private var binding: BindingKey?
    @ObservationIgnored private var generation: UInt64 = 0
    @ObservationIgnored private var pendingEdits: Task<Void, Never>?
    @ObservationIgnored private var activeRefresh: Task<Void, Never>?
    /// Distinguishes "no `hello` has arrived yet on this binding" from a live `hello` that explicitly omitted v2.
    @ObservationIgnored private var receivedLiveHello = false
    @ObservationIgnored var onConfirmedChange: ((NavigationArrangement, String, ObjectIdentifier?) -> Void)?

    /// Trivial initializer (P3): no network, IO or timers on creation.
    init() {}

    var confirmedArrangement: NavigationArrangement { snapshot.confirmedArrangement }
    var draftArrangement: NavigationArrangement { snapshot.arrangement }
    var isLoaded: Bool { snapshot.access != .unloaded }
    /// Edit controls require both a writable hub route and a full-access device role.
    var canEdit: Bool { isBound && hasFullAccess && snapshot.access == .editable }

    /// Whether the current binding uses hub-synced `sidebar_enabled` (`navigation_sidebar_visibility_v2`).
    func usesSyncedSidebarEnabled(features: Set<String>) -> Bool {
        if isDemoMode { return false }
        if features.contains(NavigationSidebarVisibility.v2Feature) {
            return true
        }
        return negotiatedV2
    }

    /// Effective `sidebar_enabled` set for rendering the sidebar / More and Settings editor:
    /// hub-synced when `navigation_sidebar_visibility_v2` is advertised (or cached/negotiated on this binding),
    /// otherwise device-local fallback cached in `StateCache` (including Demo Mode).
    func effectiveSidebarEnabled(features: Set<String>) -> Set<NavigationPageID> {
        usesSyncedSidebarEnabled(features: features) ? snapshot.sidebarEnabled : localEnabledPages
    }

    /// Whether the user can toggle sidebar visibility locally (v1/legacy hub fallback or Demo Mode).
    func canToggleLocalSidebarVisibility(features: Set<String>) -> Bool {
        if isDemoMode { return true }
        return isBound && hasFullAccess && !usesSyncedSidebarEnabled(features: features)
    }

    /// Records `hello.features` for the current hub binding.
    /// A non-empty `hello` with `navigation_sidebar_visibility_v2` latches synced mode; an authoritative live `hello`
    /// without v2 clears a previously cached v2 assumption so older hubs fall back cleanly to local opt-in state.
    func noteHubFeatures(_ features: Set<String>, authoritative: Bool = false) {
        if features.contains(NavigationSidebarVisibility.v2Feature) {
            receivedLiveHello = true
            negotiatedV2 = true
            if let group = binding?.group {
                persistSyncedCache(group: group, enabled: snapshot.sidebarEnabled, omitted: snapshot.sidebarOmitted, negotiatedV2: true)
            }
        } else if authoritative {
            receivedLiveHello = true
            negotiatedV2 = false
        }
    }

    nonisolated static func localEnabledCacheKey(group: String) -> String {
        group.isEmpty ? "sidebar-enabled-local" : "sidebar-enabled-local-\(group)"
    }

    nonisolated static func syncedCacheKey(group: String) -> String {
        group.isEmpty ? "sidebar-visibility-cache" : "sidebar-visibility-cache-\(group)"
    }

    private nonisolated struct CachedSidebarVisibility: Codable, Sendable {
        let sidebarEnabled: [String]
        let sidebarOmitted: [String]
        let negotiatedV2: Bool?

        init(sidebarEnabled: [String], sidebarOmitted: [String], negotiatedV2: Bool = false) {
            self.sidebarEnabled = sidebarEnabled
            self.sidebarOmitted = sidebarOmitted
            self.negotiatedV2 = negotiatedV2
        }
    }

    private func persistSyncedCache(
        group: String,
        enabled: Set<NavigationPageID>,
        omitted: Set<NavigationPageID>,
        negotiatedV2: Bool
    ) {
        let cached = CachedSidebarVisibility(
            sidebarEnabled: enabled.map(\.rawValue).sorted(),
            sidebarOmitted: omitted.map(\.rawValue).sorted(),
            negotiatedV2: negotiatedV2
        )
        StateCache.saveIfChanged(Self.syncedCacheKey(group: group), cached)
    }

    /// Scoped `APIClient` transport adapter mapping `APIError.status` so `NavigationClient` distinguishes 404/405 fallback from failures.
    nonisolated static func makeClient(api: APIClient) -> NavigationClient {
        let scoped = api.showing(nil)
        return NavigationClient { request in
            do {
                let data: Data
                if let body = request.body {
                    data = try await scoped.request(request.method.rawValue, request.path, body: body, timeout: 10)
                } else if let edit = request.sidebar {
                    data = try await scoped.request(request.method.rawValue, request.path, body: edit, timeout: 10)
                } else if let visibility = request.sidebarVisibility {
                    data = try await scoped.request(request.method.rawValue, request.path, body: visibility, timeout: 10)
                } else if let tabs = request.tabs {
                    data = try await scoped.request(request.method.rawValue, request.path, body: tabs, timeout: 10)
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
    /// Demo hubs enter `isDemoMode` with device-local in-memory opt-in toggling so users can still enable/hide any built-in page.
    func bind(group: String?, linkID: ObjectIdentifier?, api: APIClient?, hasFullAccess: Bool = true) {
        if let api, api.config.isDemo {
            enterDemoMode()
            return
        }
        guard let group, let api else {
            resetBinding()
            return
        }
        let next = BindingKey(group: group, linkID: linkID, config: api.config, hasFullAccess: hasFullAccess)
        guard next != binding else { return }
        generation &+= 1
        let gen = generation
        pendingEdits?.cancel()
        pendingEdits = nil
        activeRefresh?.cancel()
        activeRefresh = nil
        binding = next
        isBound = true
        isDemoMode = false
        self.hasFullAccess = hasFullAccess
        negotiatedV2 = false
        receivedLiveHello = false
        let client = Self.makeClient(api: api)
        store = NavigationStore(client: client)
        tabsClient = client
        updatingEntry = nil
        sidebarFailure = nil
        localEnabledPages = []
        snapshot = .empty
        // Load cached sidebar visibility off the main actor (P1/P2) so cold/offline launch renders cached opt-ins immediately.
        let localKey = Self.localEnabledCacheKey(group: group)
        let syncedKey = Self.syncedCacheKey(group: group)
        Task.detached(priority: .utility) {
            let localKeys = StateCache.load(localKey, as: [String].self) ?? []
            let cached = StateCache.load(syncedKey, as: CachedSidebarVisibility.self)
            let localSet = Set(NavigationSidebarVisibility.normalizeKeys(localKeys))
            let cachedEnabled = cached.map { Set(NavigationSidebarVisibility.normalizeKeys($0.sidebarEnabled)) }
            let cachedOmitted = cached.map { Set(NavigationSidebarVisibility.normalizeKeys($0.sidebarOmitted)) }
            let cachedWasV2 = cached.map { $0.negotiatedV2 == true || !$0.sidebarEnabled.isEmpty } ?? false
            await MainActor.run { [weak self] in
                guard let self, self.generation == gen else { return }
                if self.localEnabledPages.isEmpty && !localSet.isEmpty {
                    self.localEnabledPages = localSet
                }
                if !self.receivedLiveHello && cachedWasV2 {
                    self.negotiatedV2 = true
                }
                if self.snapshot.access == .unloaded {
                    if let cachedEnabled, !cachedEnabled.isEmpty, self.snapshot.sidebarEnabled.isEmpty {
                        self.snapshot.sidebarEnabled = cachedEnabled
                    }
                    if let cachedOmitted, !cachedOmitted.isEmpty, self.snapshot.sidebarOmitted.isEmpty {
                        self.snapshot.sidebarOmitted = cachedOmitted
                    }
                }
            }
        }
    }

    func bind(hub: HubLink?, hasFullAccess: Bool = true) {
        guard let hub else {
            resetBinding()
            return
        }
        if hub.isDemo {
            enterDemoMode()
            return
        }
        bind(group: hub.group, linkID: ObjectIdentifier(hub), api: hub.api.showing(nil), hasFullAccess: hasFullAccess)
    }

    private func enterDemoMode() {
        if isDemoMode && binding == nil && !isBound { return }
        generation &+= 1
        pendingEdits?.cancel()
        pendingEdits = nil
        activeRefresh?.cancel()
        activeRefresh = nil
        binding = nil
        store = nil
        tabsClient = nil
        isBound = false
        isDemoMode = true
        hasFullAccess = false
        negotiatedV2 = false
        receivedLiveHello = false
        updatingEntry = nil
        sidebarFailure = nil
        localEnabledPages = []
        snapshot = .empty
    }

    private func resetBinding() {
        guard binding != nil || isBound || isDemoMode || snapshot != .empty || !localEnabledPages.isEmpty else { return }
        generation &+= 1
        pendingEdits?.cancel()
        pendingEdits = nil
        activeRefresh?.cancel()
        activeRefresh = nil
        binding = nil
        store = nil
        tabsClient = nil
        isBound = false
        isDemoMode = false
        hasFullAccess = false
        negotiatedV2 = false
        receivedLiveHello = false
        updatingEntry = nil
        sidebarFailure = nil
        localEnabledPages = []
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

    func canUpdateSidebar(features: Set<String>) -> Bool {
        isBound && hasFullAccess
            && (features.contains(NavigationSidebarVisibility.v1Feature) || features.contains(NavigationSidebarVisibility.v2Feature))
            && (snapshot.access == .editable || snapshot.access == .visibilityOnly)
    }

    func canUpdateSidebarEnabled(features: Set<String>) -> Bool {
        isBound && hasFullAccess
            && features.contains(NavigationSidebarVisibility.v2Feature)
            && (snapshot.access == .editable || snapshot.access == .visibilityOnly)
    }

    @discardableResult
    func updateSidebar(_ op: NavigationClient.SidebarUpdate.Operation, page: NavigationPageID,
                       features: Set<String>) -> Task<Void, Never>? {
        let needsV2 = op == .enable || op == .disable
        let allowed = needsV2 ? canUpdateSidebarEnabled(features: features) : canUpdateSidebar(features: features)
        guard allowed, updatingEntry == nil, !snapshot.isSaving,
              let edit = NavigationClient.SidebarUpdate(op, page: page), let store, let binding else { return nil }
        let gen = generation
        let previous = pendingEdits
        updatingEntry = edit.page
        sidebarFailure = nil
        let restoreIfOmitted = features.contains(NavigationSidebarVisibility.v1Feature)
        return Task {
            await previous?.value
            guard self.generation == gen else { return }
            let before = self.snapshot.confirmedArrangement
            let failure = await store.updateSidebar(edit, restoreIfOmitted: restoreIfOmitted)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.updatingEntry = nil
            self.sidebarFailure = failure
            self.publish(latest, previousConfirmed: before, binding: binding)
        }
    }

    /// Toggles a page's visibility in the sidebar / More list:
    /// - All sidebar pages (built-in including `settings`, and extension `p:*`) use `enable_page` / `disable_page` on
    ///   v2 hubs (automatically clearing `sidebar_omitted` via `restore_page` when enabling), or device-local
    ///   `StateCache` fallback on older hubs / Demo Mode (preserving v1 hub `restore_page` / extension `omit_page`).
    /// - The merged `health` entry mirrors Web's `p:health/home` key when `extensionPages` contains the official
    ///   Health extension's nav page slot, and clears legacy `health` omission/enabling too.
    @discardableResult
    func setPageVisible(
        _ page: NavigationPageID,
        visible: Bool,
        features: Set<String>,
        extensionPages: [ExtensionUIPlace] = []
    ) -> Task<Void, Never>? {
        guard let canonical = NavigationSidebarVisibility.canonicalPageID(page) else { return nil }
        if canonical == SidebarNavigationCatalog.health,
           SidebarNavigationCatalog.hasHealthExtensionHomeSlot(in: extensionPages) {
            return setHealthExtensionVisible(visible, features: features)
        }
        if canUpdateSidebarEnabled(features: features) {
            return updateSidebar(visible ? .enable : .disable, page: canonical, features: features)
        }
        guard canToggleLocalSidebarVisibility(features: features) else { return nil }
        // Local fallback when the hub predates navigation_sidebar_visibility_v2 (or Demo Mode).
        if canUpdateSidebar(features: features) {
            if visible, snapshot.sidebarOmitted.contains(canonical) {
                return updateLocalPageWithSidebarPatch(
                    .restore, page: canonical, localVisible: true, features: features
                )
            }
            if !visible, NavigationSidebarVisibility.isExtensionPage(canonical) {
                return updateLocalPageWithSidebarPatch(
                    .omit, page: canonical, localVisible: false, features: features
                )
            }
        }
        updateLocalEnabledPage(canonical, visible: visible)
        return nil
    }

    @discardableResult
    private func updateLocalPageWithSidebarPatch(
        _ op: NavigationClient.SidebarUpdate.Operation,
        page: NavigationPageID,
        localVisible: Bool,
        features: Set<String>
    ) -> Task<Void, Never>? {
        guard canUpdateSidebar(features: features), updatingEntry == nil, !snapshot.isSaving,
              let edit = NavigationClient.SidebarUpdate(op, page: page), let store, let binding else { return nil }
        let gen = generation
        let previous = pendingEdits
        updatingEntry = edit.page
        sidebarFailure = nil
        return Task {
            await previous?.value
            guard self.generation == gen else { return }
            let before = self.snapshot.confirmedArrangement
            let failure = await store.updateSidebar(edit, restoreIfOmitted: false)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            if failure == nil {
                self.updateLocalEnabledPage(edit.page, visible: localVisible)
            }
            self.updatingEntry = nil
            self.sidebarFailure = failure
            self.publish(latest, previousConfirmed: before, binding: binding)
        }
    }

    private func persistLocalEnabledPages() {
        guard let group = binding?.group else { return }
        StateCache.saveIfChanged(Self.localEnabledCacheKey(group: group), localEnabledPages.map(\.rawValue).sorted())
    }

    /// Device-local opt-in fallback used when the hub predates `navigation_sidebar_visibility_v2`. Also cleared when
    /// the installed Health extension is hidden, so uninstalling it later cannot resurrect a stale local opt-in.
    private func updateLocalEnabledPage(_ canonical: NavigationPageID, visible: Bool) {
        if visible { localEnabledPages.insert(canonical) } else { localEnabledPages.remove(canonical) }
        persistLocalEnabledPages()
    }

    @discardableResult
    private func setHealthExtensionVisible(_ visible: Bool, features: Set<String>) -> Task<Void, Never>? {
        let canUpdateV2 = canUpdateSidebarEnabled(features: features)
        let canUpdateV1 = canUpdateSidebar(features: features)
        if !canUpdateV2 && !canUpdateV1 {
            guard canToggleLocalSidebarVisibility(features: features) else { return nil }
            if visible {
                updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: true)
            } else {
                updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: false)
                updateLocalEnabledPage(SidebarNavigationCatalog.health, visible: false)
            }
            return nil
        }
        let initialStep = HealthExtensionVisibilityPolicy.firstStep(
            visible: visible, omitted: snapshot.sidebarOmitted,
            canUpdateV1: canUpdateV1, canUpdateV2: canUpdateV2
        )
        if initialStep == nil {
            guard canToggleLocalSidebarVisibility(features: features) else { return nil }
            if visible {
                updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: true)
            } else {
                updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: false)
                updateLocalEnabledPage(SidebarNavigationCatalog.health, visible: false)
            }
            return nil
        }
        guard updatingEntry == nil, !snapshot.isSaving,
              let store, let binding else { return nil }
        let gen = generation
        let previous = pendingEdits
        updatingEntry = SidebarNavigationCatalog.health
        sidebarFailure = nil
        return Task {
            await previous?.value
            guard self.generation == gen else { return }
            let before = self.snapshot.confirmedArrangement
            var failure: NavigationFailure?
            var attempted: Set<HealthExtensionVisibilityPolicy.Step> = []
            let initialState = await store.state
            guard HealthExtensionVisibilityPolicy.allowsFollowUp(
                captured: gen, current: self.generation
            ) else { return }
            if let first = HealthExtensionVisibilityPolicy.firstStep(
                visible: visible, omitted: initialState.sidebarOmitted,
                canUpdateV1: canUpdateV1, canUpdateV2: canUpdateV2
            ), let update = first.update {
                attempted.insert(first)
                // Always pass restoreIfOmitted: false so every follow-up write passes through the generation fence.
                failure = await store.updateSidebar(update, restoreIfOmitted: false)
            }
            if failure == nil {
                var state = await store.state
                guard HealthExtensionVisibilityPolicy.allowsFollowUp(
                    captured: gen, current: self.generation
                ) else { return }
                if visible {
                    if !canUpdateV2 {
                        self.updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: true)
                    }
                } else {
                    // Clear any v1 local opt-in even when the hub lacks v2, so uninstalling the extension
                    // or downgrading later cannot bring Health back.
                    self.updateLocalEnabledPage(SidebarNavigationCatalog.healthExtensionHome, visible: false)
                    self.updateLocalEnabledPage(SidebarNavigationCatalog.health, visible: false)
                }
                while let followUp = HealthExtensionVisibilityPolicy.followUpStep(
                    visible: visible, omitted: state.sidebarOmitted,
                    enabled: state.sidebarEnabled, canUpdateV1: canUpdateV1, canUpdateV2: canUpdateV2
                ), !attempted.contains(followUp), let update = followUp.update {
                    attempted.insert(followUp)
                    // The generation fence above ran with no `await` between it and this write.
                    failure = await store.updateSidebar(update, restoreIfOmitted: false)
                    guard failure == nil else { break }
                    state = await store.state
                    guard HealthExtensionVisibilityPolicy.allowsFollowUp(
                        captured: gen, current: self.generation
                    ) else { return }
                }
            }
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.updatingEntry = nil
            self.sidebarFailure = failure
            self.publish(latest, previousConfirmed: before, binding: binding)
        }
    }

    /// Resets sidebar visibility back to defaults (`sidebar_enabled: []`, `sidebar_omitted: []`), hiding all sidebar
    /// pages (built-in including `settings`, and extension pages). Never touches `pages`.
    @discardableResult
    func resetSidebarVisibility(features: Set<String>) -> Task<Void, Never>? {
        guard updatingEntry == nil, !snapshot.isSaving else { return nil }
        if !canUpdateSidebarEnabled(features: features) {
            localEnabledPages = []
            persistLocalEnabledPages()
            if !snapshot.sidebarOmitted.isEmpty, canUpdateSidebar(features: features), let store, let binding {
                let gen = generation
                let previous = pendingEdits
                updatingEntry = SidebarNavigationCatalog.settings
                sidebarFailure = nil
                return Task {
                    await previous?.value
                    guard self.generation == gen else { return }
                    let before = self.snapshot.confirmedArrangement
                    let failure = await store.updateSidebarVisibility(.init(sidebarOmitted: []))
                    let latest = Snapshot(await store.state)
                    guard self.generation == gen else { return }
                    self.updatingEntry = nil
                    self.sidebarFailure = failure
                    self.publish(latest, previousConfirmed: before, binding: binding)
                }
            }
            return nil
        }
        guard let store, let binding else { return nil }
        let gen = generation
        let previous = pendingEdits
        updatingEntry = SidebarNavigationCatalog.settings
        sidebarFailure = nil
        return Task {
            await previous?.value
            guard self.generation == gen else { return }
            let before = self.snapshot.confirmedArrangement
            let failure = await store.updateSidebarVisibility(.resetDefaults)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.updatingEntry = nil
            self.sidebarFailure = failure
            self.publish(latest, previousConfirmed: before, binding: binding)
        }
    }

    @discardableResult
    func save() -> Task<Void, Never>? {
        guard canEdit, updatingEntry == nil, snapshot.hasDraft, !snapshot.isSaving, let store, let currentBinding = binding else { return nil }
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
        // Only a hub that keeps the pins sends them in a frame.
        if event.invalidatesTabs { refreshTabs(hubKeepsTabs: true) }
        let gen = generation
        return Task {
            let before = self.snapshot.confirmedArrangement
            await store.receive(event)
            let latest = Snapshot(await store.state)
            guard self.generation == gen else { return }
            self.publish(latest, previousConfirmed: before, binding: currentBinding)
        }
    }

    // MARK: Pinned pages (#24480's third batch, navigation's `tabs`, #24479)

    /// The pages pinned to the tab bar, in order: the hub's where it keeps them (`navigation_tabs` in `hello.features`),
    /// this device's own where it does not. The whole list, pages this app cannot show included: a device skips those
    /// (`NavigationTabs.shown`) and writes them back where they were, so a newer version's page is never lost here.
    private(set) var tabs = NavigationTabs.none
    @ObservationIgnored private var tabsClient: NavigationClient?
    /// The device's own copy is read once, when the app first binds (`loadOwnTabs`), never while this is created (P3).
    @ObservationIgnored private var ownLoaded = false
    /// Counts the writes: an answer, or a read, that a later write has overtaken is not adopted.
    @ObservationIgnored private var tabsWrites = 0

    /// The device's own copy (`UserDefaults`): all there is while the hub keeps no pins, and what goes up once it does.
    nonisolated static let ownTabsKey = "shell.tabs.pins"
    static var ownTabs: NavigationTabs {
        NavigationTabs((UserDefaults.standard.stringArray(forKey: ownTabsKey) ?? []).map(NavigationPageID.init(rawValue:)))
    }

    private func keepOwn(_ tabs: NavigationTabs) {
        UserDefaults.standard.set(tabs.pages.map(\.rawValue), forKey: Self.ownTabsKey)
    }

    /// The pins this device kept, before the hub has said anything: the bar shows them from the first frame.
    func loadOwnTabs() {
        guard !ownLoaded else { return }
        ownLoaded = true
        let own = Self.ownTabs
        if tabs != own { tabs = own }
    }

    private func adoptTabs(_ kept: NavigationTabs) {
        if tabs != kept { tabs = kept }
        keepOwn(kept)
    }

    /// Reads the pins where the hub keeps them, and adopts them: the hub's list is the one from then on. Only when the
    /// hub answers that it has never stored any (no `tabs` at all, not `[]`) does this device put its own up, once; then
    /// the hub's answer is adopted as well. Two phones that both kept pins of their own can each be the one that put
    /// them up, but neither writes over pins the hub already keeps.
    @discardableResult
    func refreshTabs(hubKeepsTabs: Bool) -> Task<Void, Never>? {
        loadOwnTabs()
        guard hubKeepsTabs, let client = tabsClient else { return nil }
        let gen = generation
        let writes = tabsWrites
        return Task {
            guard let read = try? await client.readTabs(), self.generation == gen, self.tabsWrites == writes else { return }
            switch read {
            case .stored(let kept):
                self.adoptTabs(kept)
            case .notStored:
                let own = Self.ownTabs
                guard !own.pages.isEmpty else { return }
                self.tabsWrites += 1
                let mine = self.tabsWrites
                guard let wrote = try? await client.writeTabs(own), self.generation == gen, self.tabsWrites == mine,
                      case .stored(let kept) = wrote
                else { return }
                self.adoptTabs(kept)
            case .unavailable:
                break
            }
        }
    }

    /// Pins, unpins or replaces: shown at once, kept on the device, and written to the hub where it keeps them. A write
    /// that fails puts the pins back as they were, so the bar never shows what the hub did not take.
    @discardableResult
    func setTabs(_ next: NavigationTabs, hubKeepsTabs: Bool) -> Task<Void, Never>? {
        loadOwnTabs()
        let before = tabs
        tabsWrites += 1
        let mine = tabsWrites
        adoptTabs(next)
        guard hubKeepsTabs, let client = tabsClient else { return nil }
        let gen = generation
        return Task {
            let answer = try? await client.writeTabs(next)
            guard self.generation == gen, self.tabsWrites == mine else { return }
            switch answer {
            case .stored(let kept): self.adoptTabs(kept)
            case .unavailable: break // a manager that keeps no pins: this device's own stay
            case .notStored, nil: self.adoptTabs(before)
            }
        }
    }

    private func publish(_ latest: Snapshot, previousConfirmed: NavigationArrangement, binding: BindingKey) {
        if snapshot != latest { snapshot = latest }
        if latest.access == .editable || latest.access == .visibilityOnly {
            if !latest.sidebarEnabled.isEmpty && !receivedLiveHello {
                negotiatedV2 = true
            }
            persistSyncedCache(
                group: binding.group,
                enabled: latest.sidebarEnabled,
                omitted: latest.sidebarOmitted,
                negotiatedV2: negotiatedV2
            )
        }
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
