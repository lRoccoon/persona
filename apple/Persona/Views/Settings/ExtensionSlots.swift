import BeautifulUI
import Observation
import SwiftUI
import PersonaWire

// The UI slots (docs/extensions/extensions.md「UI slots」): where plugins put their declarative UI beyond their own settings.
//
// | placement        | iPhone / iPad                                             | Mac                                   |
// | ---------------- | --------------------------------------------------------- | ------------------------------------- |
// | nav_page         | the sidebar / the shell's drawer after the places to go, and | the sidebar, before Settings          |
// |                  | Settings home's Extensions section at the top             |                                       |
// | overview_card    | Settings home, above those entries                        | Settings › Extensions, above the list |
// | machine_section  | a machine's page, after its own sections                  | the same page                         |
//
// Only with a hub that says `plugin_ui_slots`; an older hub is never asked about them.

/// The plugins' main-navigation entries and overview cards of the hub, with their badges (`plugin_ui` events change
/// them in place).
@MainActor @Observable final class ExtensionSlots {
    static let shared = ExtensionSlots(app: .shared)

    private var listedPages: [ExtensionUIPlace] = []
    private var webPages: [String: WebBundleRoute] = [:]

    func webPage(owner: String, ui: String, group: String, manager: String?) -> WebBundleRoute? {
        guard let scope, scope.group == group, scope.manager == manager else { return nil }
        return webPages[owner + "/" + ui]
    }

    private var listedCards: [ExtensionUIPlace] = []
    private var cardModels: [String: ExtensionViewModel] = [:]
    private var loadedSource: Source?
    /// The source whose catalog was applied successfully. Distinguishes "still reading / read failed" from a
    /// successfully read empty catalog (#41753). Cleared whenever the active source changes; retained across a
    /// same-source refresh failure, which keeps the previously read catalog.
    private var catalogLoadedSource: Source?
    @ObservationIgnored private var reloadGeneration = 0
    @ObservationIgnored private let deps: ExtensionViewModel.Deps
    @ObservationIgnored private let currentSource: () -> Source

    convenience init(app: AppModel) {
        self.init(deps: .active(app: app), source: { ExtensionSlots.source(app) })
    }

    convenience init(deps: ExtensionViewModel.Deps, features: @escaping () -> Set<String>) {
        self.init(deps: deps, source: { Source(api: deps.api(), features: features()) })
    }

    init(deps: ExtensionViewModel.Deps, source: @escaping () -> Source) {
        self.deps = deps
        self.currentSource = source
    }

    var source: Source { currentSource() }
    var scope: Scope? {
        guard let loadedSource, loadedSource.slots == true, loadedSource == source else { return nil }
        return loadedSource.scope
    }

    /// The previously loaded catalog becomes invisible as soon as the active source changes.
    var pages: [ExtensionUIPlace] { scope == nil ? [] : listedPages }
    var cards: [ExtensionUIPlace] { scope == nil ? [] : listedCards }
    var extensionPages: [ExtensionUIPlace] { pages.filter { !DashboardsUI.owns($0.owner) } }
    var cardPages: [ExtensionViewModel] { cards.compactMap { cardModels[Self.key($0)] } }

    /// Asks the current Hub again. A failed refresh keeps the catalog already read for this source.
    func reload(for expected: Source? = nil) async {
        let requested = source
        guard !Task.isCancelled, expected == nil || expected == requested else { return }

        reloadGeneration += 1
        let generation = reloadGeneration
        if loadedSource != requested {
            webPages = [:]
            listedPages = []
            listedCards = []
            cardModels = [:]
            loadedSource = requested
            catalogLoadedSource = nil
        }
        guard requested.slots == true, let api = deps.api(), let scope = requested.scope else { return }
        let pinned = deps.pinned(to: api)
        guard let catalog = try? await api.manager(scope.manager).extensionCatalog(),
              generation == reloadGeneration, requested == source, !Task.isCancelled else { return }

        let all = catalog.map(\.place)
        var routes: [String: WebBundleRoute] = [:]
        if api.extensionsAPI && ExtensionSlotCatalog.supported {
            for item in catalog where item.bundle != nil && (item.place.placement == "nav_page" || item.place.isExtensionPage) {
                let place = item.place
                routes[place.scopedID] = WebBundleRoute(owner: place.owner, page: place.id, fallback: item.fallback)
            }
        }
        if webPages != routes { webPages = routes }
        let pages = all.filter { $0.placement == "nav_page" }
        if pages != listedPages { listedPages = pages }
        // Reserved manager cards are only drawn on the web Overview.
        let cards = all.filter { $0.placement == "overview_card" && !ReservedExtensionUI.reserved($0.owner) }
        if cards != listedCards { listedCards = cards }
        var models: [String: ExtensionViewModel] = [:]
        for card in cards {
            let key = Self.key(card)
            models[key] = cardModels[key] ?? ExtensionViewModel(
                plugin: card.owner, ui: card.id, context: .here(size: "compact"), deps: pinned, manager: scope.manager
            )
        }
        cardModels = models
        catalogLoadedSource = requested
    }

    /// Badge events carry a manager stamp normalized by the receiving Hub's roster.
    func received(plugin: String, id: String, badge: ExtensionBadge?, group: String, manager: String?) {
        guard let scope, group == scope.group, manager == scope.manager,
              let i = listedPages.firstIndex(where: { $0.owner == plugin && $0.id == id }),
              listedPages[i].badge != badge else { return }
        listedPages[i].badge = badge
    }

    func model(for card: ExtensionUIPlace) -> ExtensionViewModel? {
        scope == nil ? nil : cardModels[Self.key(card)]
    }

    func route(for place: ExtensionUIPlace) -> ExtensionNavRoute? {
        scope.map { ExtensionNavRoute(place, scope: $0) }
    }

    /// The page a card opens (`opens`: the plugin's nav_page or plugin_page), with its title.
    func opened(by card: ExtensionUIPlace) -> (ui: String, title: String)? {
        guard let id = card.opens, !id.isEmpty else { return nil }
        let title = pages.first { $0.owner == card.owner && $0.id == id }?.title ?? card.title
        return (id, title)
    }

    /// What the entries' badges add up to on Settings (and its tab): their numbers summed; only words, a dot.
    var total: (count: Int, dot: Bool) {
        let badges = pages.compactMap(\.badge)
        let count = badges.compactMap { Int($0.text) }.filter { $0 > 0 }.reduce(0, +)
        return (count, count == 0 && badges.contains { Int($0.text) == nil })
    }

    func settingsTotal(_ model: AppModel) -> (count: Int, dot: Bool) {
        loadedSource == Self.source(model) ? total : (0, false)
    }

    static func key(_ p: ExtensionUIPlace) -> String { p.scopedID }

    nonisolated struct Scope: Hashable, Sendable {
        let hub: String
        let group: String
        let manager: String?
    }

    nonisolated struct Source: Hashable, Sendable {
        let scope: Scope?
        /// The default Manager this source's catalog belongs to. Only populated while `scope.manager == nil`
        /// (the default Manager is shown); nil when a specific assistant Manager is picked or the source is built
        /// from an `APIClient`. It lives here — not in `Scope` — because `Scope` is page/inbox identity and must stay
        /// stable when the roster first arrives or the default Manager changes (#41753).
        let defaultManagerID: String?
        /// Nil before hello, when opening an Inbox item may still try discovery.
        let slots: Bool?

        init(scope: Scope?, defaultManagerID: String? = nil, slots: Bool?) {
            self.scope = scope
            self.defaultManagerID = defaultManagerID
            self.slots = slots
        }

        init(scope: Scope?, features: Set<String>) {
            self.init(scope: scope, defaultManagerID: nil, features: features)
        }

        init(scope: Scope?, defaultManagerID: String? = nil, features: Set<String>) {
            self.init(scope: scope, defaultManagerID: defaultManagerID,
                      slots: features.isEmpty ? nil : features.hasExtensionFeature("ui_slots"))
        }

        init(api: APIClient?, features: Set<String>) {
            let scope = api.map { Scope(hub: $0.config.url.absoluteString, group: $0.group, manager: $0.managerID ?? $0.shownManager) }
            self.init(scope: scope, defaultManagerID: nil, features: features)
        }

        var inbox: Source {
            Source(scope: scope, defaultManagerID: defaultManagerID, slots: slots != false)
        }
    }

    /// A catalog that was successfully read and still belongs to the active source. `nil` while the current source
    /// is loading, after a source switch (until its reload succeeds), or after a failed first read. A failed refresh
    /// of the same source keeps returning the previously read catalog.
    struct LoadedCatalog: Equatable {
        let scope: Scope
        let defaultManagerID: String?
        let pages: [ExtensionUIPlace]
    }

    var loadedCatalog: LoadedCatalog? {
        guard let successSource = catalogLoadedSource,
              successSource == source,
              let scope = successSource.scope else { return nil }
        return LoadedCatalog(scope: scope,
                              defaultManagerID: successSource.defaultManagerID,
                              pages: listedPages)
    }

    static func source(_ app: AppModel) -> Source {
        let manager = app.assistantManagerID
        let scope = app.hub.map {
            Scope(hub: $0.config.url.absoluteString, group: $0.group, manager: manager)
        }
        // Ownership is only meaningful while the default Manager itself is the active assistant; an explicit
        // assistant pick keeps its own catalog and must stay stable across default-Manager changes.
        let defaultManagerID = manager == nil ? app.managerRoster?.defaultID : nil
        return Source(scope: scope, defaultManagerID: defaultManagerID, features: app.hubFeatures)
    }

    /// An entry's icon: one of the few a plugin may ask for, anything else the plugin's.
    static func icon(_ name: String?) -> String { ExtensionUIStyle.icon(name) }
}

/// An extension's main-navigation page opened from the sidebar or the shell's drawer (#2961).
nonisolated struct ExtensionNavRoute: Hashable, Sendable, Identifiable {
    let owner: String
    let ui: String
    let title: String
    let scope: ExtensionSlots.Scope

    struct ID: Hashable, Sendable {
        let scope: ExtensionSlots.Scope
        let contribution: String
    }

    var id: ID { ID(scope: scope, contribution: owner + "/" + ui) }

    init(owner: String, ui: String, title: String, scope: ExtensionSlots.Scope) {
        self.owner = owner
        self.ui = ui
        self.title = title
        self.scope = scope
    }

    init(_ p: ExtensionUIPlace, scope: ExtensionSlots.Scope) {
        self.init(owner: p.owner, ui: p.id, title: p.title, scope: scope)
    }
}

/// The route retains the Hub and assistant that listed it.
struct ExtensionNavPage: View {
    @Environment(AppModel.self) private var app
    var route: ExtensionNavRoute

    var body: some View {
        let source = ExtensionSlots.source(app)
        if source.slots == true, route.scope == source.scope {
            ExtensionPageView(plugin: route.owner, ui: route.ui, title: route.title,
                              group: route.scope.group, manager: route.scope.manager)
                .id(route.id)
                .devScreen("extensions")
        }
    }
}

// MARK: Badges

/// A plugin's badge: a number as the count badges are drawn, a word as a chip; in its tone (neutral: the usual red of a
/// count, a quiet chip).
struct ExtensionBadgeView: View {
    var badge: ExtensionBadge

    var body: some View {
        if let n = Int(badge.text), n > 0 {
            CountBadge(count: n, look: .solid(badge.tone == nil || badge.tone == "neutral" ? Theme.countBadge : ExtensionUIStyle.tone(badge.tone)))
        } else {
            Chip(text: badge.text, look: ExtensionUIStyle.badge(badge))
                .lineLimit(1)
        }
    }
}

/// What the plugins' entries' badges add up to, on a way to Settings that is not its tab (the shell drawer's Settings button):
/// the sum as a count badge, only words a dot, nothing without badges.
struct ExtensionSettingsBadge: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let total = ExtensionSlots.shared.settingsTotal(model)
        if total.count > 0 {
            CountBadge(count: total.count, look: .neutral)
                .offset(x: Theme.Space.xs, y: -Theme.Space.xs)
        } else if total.dot {
            Circle().fill(Theme.countBadge).scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
        }
    }
}

// MARK: Entries and cards on Settings (iPhone, iPad)

/// Settings home's Extensions section, at the top: the plugins' cards, then their pages, one row each (icon, title, badge).
/// Nothing when no plugin puts anything there.
struct ExtensionSlotsSettingsSection: View {
    /// Where the cards' links open: the page's (`pluginLinks` on the page, not on a section of its list).
    @Binding var link: LinkTarget?
    var slots: ExtensionSlots = .shared

    var body: some View {
        if let scope = slots.scope {
            ExtensionCardsSection(link: $link, slots: slots).id(scope)
            let pages = slots.extensionPages
            if !pages.isEmpty {
                Section {
                    Group {
                        ForEach(pages, id: \.scopedID) { page in
                            let destination = SettingsPage.extensionSlot(ExtensionNavRoute(page, scope: scope))
                            NavigationLink(value: destination) {
                                ExtensionNavRow(place: page)
                            }
                            .settingsListRow(destination)
                            .accessibilityIdentifier("plugin-nav-\(page.owner)-\(page.id)")
                        }
                    }
                    .bareListRow()
                } header: {
                    SettingsHeading(String(localized: "Extensions"))
                }
            }
        }
    }
}

/// One plugin page on the navigation: its icon in the plugins' tile, its title on one line, its badge.
struct ExtensionNavRow: View {
    var place: ExtensionUIPlace

    var body: some View {
        let symbol = ExtensionSlots.icon(place.icon)
        SettingsIconValueRow(place.title, symbol: symbol, tint: Theme.Hue.purple) {
            if let b = place.badge { ExtensionBadgeView(badge: b) }
        }
    }
}

/// The plugins' overview cards as sections of a settings list: the card's title (with a chevron when it opens a page),
/// its View drawn compact. Tapping a card that opens a page pushes that page on Settings.
struct ExtensionCardsSection: View {
    @Environment(AppModel.self) private var model
    /// Where the cards' links open: the page's. On a Mac the link panel lays the page out beside it, which a list's
    /// section cannot hold (the card came out as its title alone).
    @Binding var link: LinkTarget?
    var slots: ExtensionSlots = .shared

    var body: some View {
        ForEach(slots.cards, id: \.scopedID) { card in
            if let page = slots.model(for: card), let scope = slots.scope {
                Section {
                    ExtensionCard(card: card, model: page, link: $link) {
                        if let (ui, title) = slots.opened(by: card) {
                            let route = ExtensionNavRoute(owner: card.owner, ui: ui, title: title, scope: scope)
                            model.settingsPath.append(SettingsPage.extensionSlot(route))
                        }
                    }
                    .accessibilityIdentifier("plugin-card-\(card.owner)-\(card.id)")
                }
            }
        }
    }
}

/// One overview card: its title line, then the plugin's View, compact. While loading a line of progress, a failure
/// one line with Retry; a plugin that says it has nothing here draws nothing.
struct ExtensionCard: View {
    var card: ExtensionUIPlace
    var model: ExtensionViewModel
    @Binding var link: LinkTarget?
    var open: () -> Void

    private var opens: Bool { card.opens?.isEmpty == false }
    /// Interactive previews and table headers own their taps. The card's title still opens its page.
    private var hasInteractiveItems: Bool {
        model.view?.sections.contains { section in
            section.items.contains { item in
                switch item {
                case .graph, .scene, .map: true
                case .table(let table): table.sortable == true
                default: false
                }
            }
        } == true
    }

    var body: some View {
        if !model.unsupported {
            content
        }
    }

    private var content: some View {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if opens && hasInteractiveItems {
                    Button(action: open) { title }
                        .buttonStyle(.plain)
                        .tapTargetOutset(.vertical)
                } else {
                    title
                }
                if let v = model.view {
                    ExtensionViewStack(view: v, model: model, cards: false, link: $link)
                        .environment(\.pluginUICompact, true)
                        .buttonStyle(.borderless)
                } else if let e = model.error {
                    HStack(spacing: Theme.Space.s) {
                        Label(e, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger).lineLimit(2)
                        Spacer(minLength: Theme.Space.s)
                        Button { Task { await model.load() } } label: { Text("Retry [Components b8784c]").lineLimit(1) }
                            .buttonStyle(.borderless)
                    }
                } else {
                    HStack(spacing: Theme.Space.s) {
                        ProgressView().controlSize(.small)
                        Text("Loading… [File Viewer 86b6d0]").font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
            }
            .padding(.vertical, Theme.Space.xs)
            .contentShape(.rect)
            .modifier(ExtensionCardOpenGesture(enabled: opens && !hasInteractiveItems, action: open))
            .accessibilityElement(children: .contain)
            .accessibilityAddTraits(opens && !hasInteractiveItems ? .isButton : [])
            .task { if model.view == nil { await model.load() } }
            .pluginRefresh(model)
    }

    private var title: some View {
        HStack(spacing: Theme.Space.s) {
            Text(model.view?.title ?? card.title).font(Theme.Font.labelStrong).lineLimit(1)
            Spacer(minLength: Theme.Space.s)
            if opens {
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
        }
        .contentShape(.rect)
    }
}

/// Installs a card's page-opening gesture only where the whole card opens. A graph card instead has a title button and
/// a full-screen preview button; even a disabled parent gesture would compete with those nested controls in a list.
private struct ExtensionCardOpenGesture: ViewModifier {
    var enabled: Bool
    var action: () -> Void

    @ViewBuilder func body(content: Content) -> some View {
        if enabled {
            content.onTapGesture(perform: action)
        } else {
            content
        }
    }
}

// MARK: A machine's page

/// What plugins draw on a machine's page (placement machine_section), for that machine: its hub group's API, the
/// machine's id as context. The page owns it and loads it (so an empty list adds nothing to the page, not even spacing).
@MainActor @Observable final class ExtensionMachineModel {
    private(set) var places: [ExtensionUIPlace] = []
    private(set) var models: [String: ExtensionViewModel] = [:]

    /// Asks the hub what plugins draw for `ref`; `redraw` (pull to refresh) draws the ones already there again.
    func load(_ ref: MachineRef, app: AppModel, redraw: Bool) async {
        guard app.features(ref.group).hasExtensionFeature("ui_slots"), let api = app.api(ref.group) else {
            places = []
            return
        }
        guard let list = try? await api.pluginUI(placement: "machine_section", machine: ref.id) else { return }
        let shown = list.filter { $0.placement.isEmpty || $0.placement == "machine_section" }
        let deps = ExtensionViewModel.Deps(api: { [weak app] in app?.api(ref.group) })
        var next: [String: ExtensionViewModel] = [:]
        for p in shown {
            next[ExtensionSlots.key(p)] = models[ExtensionSlots.key(p)]
                ?? ExtensionViewModel(plugin: p.owner, ui: p.id, context: ExtensionUIContext.here(machine: ref.id), deps: deps)
        }
        let kept = Set(models.keys)
        models = next
        if shown != places { places = shown }
        guard redraw else { return }
        let again = next.filter { kept.contains($0.key) }.map(\.value)
        await withTaskGroup(of: Void.self) { group in
            for m in again { group.addTask { await m.load() } }
        }
    }
}

/// The plugins' sections on a machine's page, after its own: each a heading (the contribution's title) and its View's
/// sections as the page's other cards. A plugin that says it has nothing for this machine draws nothing.
struct ExtensionMachineSections: View {
    var page: ExtensionMachineModel
    /// Where links open: the machine page's.
    @Binding var link: LinkTarget?

    var body: some View {
        ForEach(page.places, id: \.scopedID) { place in
            if let m = page.models[ExtensionSlots.key(place)], !m.unsupported {
                ExtensionMachineSection(place: place, model: m, link: $link)
            }
        }
    }
}

private struct ExtensionMachineSection: View {
    var place: ExtensionUIPlace
    var model: ExtensionViewModel
    @Binding var link: LinkTarget?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            Text(model.view?.title ?? place.title).font(Theme.Font.heading).lineLimit(1)
                .padding(.horizontal, Theme.Space.xs)
            if let v = model.view {
                ExtensionViewStack(view: v, model: model, link: $link)
                    .environment(\.pluginUICompact, true)
            } else if let e = model.error {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Label(e, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger)
                    Button { Task { await model.load() } } label: { Text("Retry [Components b8784c]").lineLimit(1) }
                        .accessibilityIdentifier("plugin-ui-retry")
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .card()
            } else {
                HStack(spacing: Theme.Space.s) {
                    ProgressView().controlSize(.small)
                    Text("Loading… [File Viewer 86b6d0]").font(Theme.Font.label).foregroundStyle(.secondary)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .card()
            }
        }
        .accessibilityIdentifier("plugin-machine-\(place.owner)-\(place.id)")
        .task { if model.view == nil { await model.load() } }
        .pluginRefresh(model)
    }
}

// MARK: Refresh

nonisolated private struct ExtensionRefreshKey: Hashable, Sendable {
    var due: Date?
    var active: Bool
    var invalidation: Int
    var completion: Int
}

/// Draws an extension's View again when its `refresh_after` is up or `ui.invalidate` came for it, only while it is on
/// screen with the app in front; coming back after the time has passed, or after an invalidate, draws it at once.
private struct ExtensionRefresh: ViewModifier {
    var model: ExtensionViewModel
    @Environment(\.scenePhase) private var phase

    func body(content: Content) -> some View {
        content.tabActiveTask(id: ExtensionRefreshKey(due: model.refreshDue, active: phase == .active,
                                                      invalidation: model.invalidationVersion,
                                                      completion: model.stale ? model.completedOperations : 0)) {
            guard phase == .active else { return }
            if model.stale {
                await model.refresh()
                return
            }
            guard let due = model.refreshDue else { return }
            let wait = due.timeIntervalSinceNow
            if wait > 0 { try? await Task.sleep(for: .seconds(wait)) }
            guard !Task.isCancelled else { return }
            await model.refresh()
        }
    }
}

extension View {
    /// Draws `model`'s View again after its `refresh_after` while on screen (docs/extensions/extensions.md「UI slots」, refreshing).
    func pluginRefresh(_ model: ExtensionViewModel) -> some View { modifier(ExtensionRefresh(model: model)) }
}
