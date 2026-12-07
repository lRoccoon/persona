import SwiftUI
import PersonaWire
#if canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

/// The Tab Bar layout's More tab (#24480, docs/apple/ios.md "Tab Bar layout"): every page of the user's navigation, as the
/// web's More shows the pages it keeps out of its sidebar, in two columns of cards, each its name over its page's symbol
/// in its color. Its own stack: a page opened here is pushed here, with Back to the cards and the tab bar under it at
/// the page's root (`ShellState.moreDepth`), so the tab bar keeps showing More. Settings is at the top right and the
/// drawer's ≡ at the top left, as on the other tabs' roots.
struct MoreTab: View {
    @Environment(\.shell) private var shell
    @State private var path = NavigationPath()

    var body: some View {
        NavigationStack(path: $path) {
            MorePage(open: { path.append($0) })
                .toolbarVisibility(.hidden, for: .navigationBar)
                .modifier(ShellDestinations(path: $path, enabled: true))
        }
        .onChange(of: path.count, initial: true) { _, depth in shell?.moreDepth = depth }
        // Choosing More again, while a page it opened is in front, goes back to the cards (`ShellState.showMore`).
        .onChange(of: shell?.moreBackToRoot ?? 0) { _, _ in path = NavigationPath() }
        // A page routed here from outside the cards (Health, #24916), on the cards it was just put back to. On appear
        // too: it was asked for as this tab came up, before it existed.
        .onChange(of: shell?.moreRoute, initial: true) { _, _ in
            if let route = shell?.takeMoreRoute() { path.append(route) }
        }
    }
}

/// The cards (`MoreTab`): the pages in the user's order (`navigation`'s `pages.order`, `SidebarNavigationCatalog`), a page
/// the user put away on the web (`pages.hidden`) after the others under "Put Away", so none is lost on the phone.
/// Overview and Meetings, which the drawer lists apart, come first. The search field over the tab bar narrows them by name.
struct MorePage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    let open: (ShellRoute) -> Void
    @State private var query = ""
    @FocusState private var searching: Bool

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                grid(Self.matching(cards.main, query))
                let away = Self.matching(cards.away, query)
                if !away.isEmpty {
                    Text("shell.more.putAway", comment: "The More tab's last group: pages the user put away on the web's sidebar")
                        .font(Theme.Font.sectionHeader)
                        .foregroundStyle(.secondary)
                        .padding(.top, Theme.Space.s)
                    grid(away)
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.l)
        }
        .scrollDismissesKeyboard(.interactively)
        .safeAreaInset(edge: .top, spacing: Theme.Space.m) { topBar }
        .safeAreaInset(edge: .bottom, spacing: Theme.Space.s) { searchField }
        .background(Theme.pageBackground)
        // on the ScrollView alone: on the whole page every child inherited it, and `element("more-page")` matched a
        // button of the top bar
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("more-page")
    }

    private var topBar: some View {
        HStack(alignment: .top) {
            ShellCircleButton(symbol: Theme.Icon.sidebarMenu, label: String(localized: "Chat History [Shell Components 60636b]"),
                              id: "more-sidebar-button") { shell?.drawer.open() }
            Spacer(minLength: Theme.Space.s)
            ShellCircleButton(symbol: Theme.Icon.settings, label: String(localized: "Settings"), id: "more-settings") {
                model.shellSettings = true
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.xxs)
        .shellTopBarScaled()
    }

    private var searchField: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.search).foregroundStyle(.secondary)
            TextField(String(localized: "shell.more.search", defaultValue: "Search", comment: "The More tab's search field: narrows the pages by name"),
                      text: $query)
                .focused($searching)
                .submitLabel(.search)
                .accessibilityIdentifier("more-search")
            if !query.isEmpty {
                Button {
                    query = ""
                } label: {
                    ThemedIcon(Theme.Icon.close).foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Clear"))
            }
        }
        .font(Theme.Font.body)
        .padding(.horizontal, Theme.Space.l)
        .frame(minHeight: Theme.Size.tapTarget)
        .chromeSurface(in: Capsule())
        .padding(.horizontal, Theme.Space.l)
        .padding(.bottom, Theme.Space.s)
    }

    private func grid(_ list: [Card]) -> some View {
        let columns = Array(repeating: GridItem(.flexible(), spacing: Theme.Space.m, alignment: .top), count: 2)
        return LazyVGrid(columns: columns, spacing: Theme.Space.m) {
            ForEach(list) { card in
                MoreCard(card: card) { go(card.target) }
            }
        }
    }

    private func go(_ target: Card.Target) {
        searching = false
        switch target {
        case .route(let r): open(r)
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        case .todos(let page): SidebarNavigationCatalog.openTodosSide(page) { open(.todos) }
        #endif
        }
    }

    /// One card: what it opens, its name, symbol, color (the web's sidebar icon colors, docs/design/DESIGN_SYSTEM.md
    /// "Sidebar icon colors"), and a count (`needs`: something waits on the user, drawn as needs-you).
    struct Card: Identifiable, Equatable {
        enum Target: Equatable {
            /// A place of the shell, pushed inside More's own stack. Health is one since #24916, so there is no
            /// target of its own for it any more.
            case route(ShellRoute)
            #if os(iOS) && canImport(PersonaNavigationSchedules)
            /// A side of the To-dos place, once To-dos has split (#24893): its page key, opened by the catalog.
            case todos(NavigationPageID)
            #endif
        }
        let id: String
        let title: String
        let symbol: String
        let color: Color
        var count = 0
        var needs = false
        let target: Target
    }

    /// The cards, those put away apart.
    private var cards: (main: [Card], away: [Card]) {
        var main: [Card] = [
            Card(id: "home", title: String(localized: "Overview [Sidebar]", defaultValue: "Overview", comment: "Sidebar entry for the morning overview page"),
                 symbol: Theme.Icon.overview, color: Theme.Hue.amber, target: .route(.overview)),
        ]
        #if os(iOS)
        main.append(Card(id: "recordings", title: MeetingWords.place, symbol: Theme.Icon.meeting, color: Theme.Hue.slate, target: .route(.recordings)))
        #endif
        if WebPublishingAvailability.shared.isEnabled {
            main.append(Card(id: "published-pages", title: String(localized: "Published Pages [Web Publishing]"),
                             symbol: Theme.Icon.web, color: Theme.Hue.blue, target: .route(.publishedPages)))
        }
        if model.supportsHomeTerminal {
            main.append(Card(id: "terminal", title: String(localized: "Terminal"), symbol: Theme.Icon.terminal,
                             color: Theme.Hue.slate, target: .route(.terminal)))
        }
        var away: [Card] = []
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        let nav = SidebarNavigationController.shared
        let places = ExtensionSlots.shared.available ? ExtensionSlots.shared.pages : []
        let byID = Dictionary(uniqueKeysWithValues: places.map { (SidebarNavigationCatalog.extensionID(for: $0), $0) })
        let available = SidebarNavigationCatalog.availablePages(
            hasMessages: false, // a tab of its own while it is on
            hasStarred: StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: model),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: model),
            hasHealth: Modules.registry.shellPage(id: SidebarRoute.healthPage) != nil,
            extensionPages: places
        )
        for page in SidebarNavigationCatalog.orderedCatalog(available, using: nav.confirmedArrangement) {
            guard let card = card(page, place: byID[page.id]) else { continue }
            if nav.confirmedArrangement.visibility(of: page.id) == .hidden { away.append(card) } else { main.append(card) }
        }
        #endif
        return (main, away)
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    private func card(_ page: SidebarNavigationCatalog.PageItem, place: ExtensionUIPlace?) -> Card? {
        let id = page.id.rawValue
        switch page.id {
        case SidebarNavigationCatalog.inbox:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.orange,
                        count: InboxStore.shared.unreadCount, needs: true, target: .route(.inbox))
        case SidebarNavigationCatalog.todos:
            // To-dos blue; when the catalog splits it (#24480's C batch, todos-merge-1206's K3) Personal To-dos is teal
            // and Tasks pink, as the web's sidebar icon colors have them.
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.blue,
                        count: model.todoNavigationCount ?? 0, needs: true, target: .route(.todos))
        #if os(iOS)
        // To-dos split (#24893): Personal To-dos teal, Tasks pink with what needs the user, as the web's icon colors
        case SidebarNavigationCatalog.personalTodos:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.teal, target: .todos(page.id))
        case SidebarNavigationCatalog.tasks:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.pink,
                        count: model.todoNavigationCount ?? 0, needs: true, target: .todos(page.id))
        #endif
        case SidebarNavigationCatalog.starred:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.yellow,
                        count: StarredStore.shared.count ?? 0, target: .route(.starred))
        case SidebarNavigationCatalog.routines:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.purple, target: .route(.routines))
        case SidebarNavigationCatalog.knowledge:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.indigo, target: .route(.knowledge))
        case SidebarNavigationCatalog.health:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.pink, target: .route(.health))
        case SidebarNavigationCatalog.machines:
            return Card(id: id, title: page.title, symbol: page.symbol, color: Theme.Hue.teal, target: .route(.machines))
        default:
            guard let place else { return nil }
            return Card(id: id, title: place.title, symbol: page.symbol, color: ExtensionUIStyle.color(place.iconColor) ?? Theme.Hue.gray,
                        target: .route(.extensionPage(ExtensionNavRoute(place))))
        }
    }
    #endif

    /// The cards whose name has every word of the query (case and width folded), all of them for an empty query.
    nonisolated static func matching(_ cards: [Card], _ query: String) -> [Card] {
        let words = query.split(whereSeparator: \.isWhitespace).map(String.init)
        guard !words.isEmpty else { return cards }
        return cards.filter { card in
            words.allSatisfy { card.title.range(of: $0, options: [.caseInsensitive, .widthInsensitive, .diacriticInsensitive]) != nil }
        }
    }
}

/// A card of More: the page's name at the top leading corner, its symbol in its color at the bottom leading one, its count
/// at the top trailing one (`CountBadge`, needs-you while it waits on the user).
private struct MoreCard: View {
    let card: MorePage.Card
    let action: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xl) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                    Text(card.title)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Color.primary)
                        .lineLimit(2)
                        .multilineTextAlignment(.leading)
                    Spacer(minLength: 0)
                    if card.count > 0 { CountBadge(count: card.count, look: card.needs ? .needs : .neutral) }
                }
                ThemedIcon(card.symbol)
                    .font(Theme.Font.title)
                    .foregroundStyle(card.color)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Theme.Space.l)
            .background(Theme.card, in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
            .contentShape(.rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        }
        .buttonStyle(.plain)
        // A Button is already one element with the button trait: `accessibilityElement(children: .ignore)` over it adds a
        // second element at the same frame (the card held a button inside a button), and a tap then lands on neither.
        .accessibilityLabel(card.title)
        .accessibilityValue(card.count > 0 ? (card.needs ? StateName.count(.needsYou, card.count) : String(card.count)) : "")
        .accessibilityIdentifier("more-card-" + card.id)
    }
}
