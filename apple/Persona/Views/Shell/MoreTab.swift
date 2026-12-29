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
            MorePage(path: $path)
                .toolbarVisibility(.hidden, for: .navigationBar)
                .modifier(ShellDestinations(path: $path, enabled: true))
        }
        .onChange(of: path.count, initial: true) { _, depth in shell?.moreDepth = depth }
        // Choosing More again, while a page it opened is in front, goes back to the cards (`ShellState.showMore`).
        .onChange(of: shell?.moreBackToRoot ?? 0) { _, _ in path = NavigationPath() }
        // A page routed here from outside the cards (Health, #24916), on the cards it was just put back to. On appear
        // too: it was asked for as this tab came up, before it existed. Replace the path rather than appending so a
        // persistent More tab already holding Health does not stack a second copy (#39284).
        .onChange(of: shell?.moreRoute, initial: true) { _, _ in
            if let route = shell?.takeMoreRoute() { path = NavigationPath([route]) }
        }
    }
}

/// The cards (`MoreTab`): the pages in the user's order (`navigation`'s `pages.order`, `SidebarNavigationCatalog`), a page
/// the user put away on the web (`pages.hidden`) after the others under "Put Away", so none is lost on the phone.
/// Overview and Meetings, which the drawer lists apart, come first. The search field over the tab bar narrows them by name.
struct MorePage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Binding var path: NavigationPath
    @State private var query = ""
    @FocusState private var searching: Bool
    /// The card waiting for a pin while both are taken: the replace sheet asks which one it takes the place of.
    @State private var replacing: Card?
    @State private var reordering = false
    @State private var showingMessages = false

    @ViewBuilder var body: some View {
        #if os(iOS)
        if let phoneBar {
            PhoneMorePage(bar: phoneBar, open: { go($0.target, source: $0.id) },
                          controls: navigationButtons(phoneMore: true), zoom: zoom)
                .navigationDestination(for: CardRoute.self) { destination($0) }
                .sheet(isPresented: $showingMessages) {
                    MessagesView(close: { showingMessages = false }).environment(\.shell, nil)
                }
        } else { standardPage }
        #else
        standardPage
        #endif
    }
    #if os(iOS)
    @Environment(\.phoneBar) private var phoneBar
    @Environment(\.shellInboxAccounts) private var inboxAccounts
    @Environment(\.pushInboxChat) private var pushChat
    @Environment(\.feishuOpen) private var openFeishu
    @Environment(\.splitPush) private var splitPush
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Namespace private var zoom

    /// Only a tap in this grid has a source. Deep links and nested shell routes remain ShellRoute values
    /// handled by the original ShellDestinations on this same path, with the same accounts and callbacks.
    private nonisolated struct CardRoute: Hashable {
        let place: ShellRoute
        let source: String
    }

    @ViewBuilder private func destination(_ route: CardRoute) -> some View {
        if let inboxAccounts {
            let page = ShellDestinations.place(route.place, path: $path, accounts: inboxAccounts)
                .modifier(InboxDestinationEnvironment(chat: pushChat, openFeishu: openFeishu))
                .environment(\.splitPush, splitPush)
                .navigationBarBackButtonHidden(false)
                .toolbarVisibility(.visible, for: .navigationBar)
            if reduceMotion { page }
            else { page.navigationTransition(.zoom(sourceID: route.source, in: zoom)) }
        }
    }
    #endif

    @ViewBuilder private var standardPage: some View {
        let catalog = Self.cards(model: model)
        let pins = TabPins.shown(in: catalog.main + catalog.away)
        let pages = ShellTabBar.messagesPlacement(on: model) == .more
            ? catalog.main + [Self.messagesCard] : catalog.main
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        let nav = SidebarNavigationController.shared
        let cards = Self.visibleCards(
            main: pages,
            away: catalog.away,
            omitting: nav.snapshot.sidebarOmitted,
            enabling: nav.effectiveSidebarEnabled(features: model.hubFeatures),
            healthExtensionBacked: SidebarNavigationCatalog.hasHealthExtensionHomeSlot(in: ExtensionSlots.shared.pages),
            arrangement: nav.confirmedArrangement
        )
        #else
        let cards = (main: pages, away: catalog.away)
        #endif
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                grid(Self.matching(cards.main, query), pins: pins)
                let away = Self.matching(cards.away, query)
                if !away.isEmpty {
                    Text("shell.more.putAway", comment: "The More tab's last group: pages the user put away on the web's sidebar")
                        .font(Theme.Font.sectionHeader)
                        .foregroundStyle(.secondary)
                        .padding(.top, Theme.Space.s)
                    grid(away, pins: pins)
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
        .sheet(isPresented: $showingMessages) {
            MessagesView(close: { showingMessages = false }).environment(\.shell, nil)
        }
        // Both pins taken (#24480's third batch): which one the new page replaces. An alert with its own Cancel
        // (DESIGN_SYSTEM.md 7): a popover hid Cancel behind a tap outside. The rest of the list, pages this phone
        // cannot show included, stays as it was (`NavigationTabs.replacing`).
        .accessibleConfirmationDialog(
            Text(String(localized: "shell.pins.replace.title", defaultValue: "Replace a Pinned Page?",
                        comment: "Title of the sheet asking which of the two pages pinned to the tab bar a new pin replaces")),
            isPresented: Binding(get: { replacing != nil }, set: { if !$0 { replacing = nil } }),
            titleVisibility: .visible, hasCancel: true, requiresVisibleCancel: true, presenting: replacing
        ) { new in
            ForEach(pins) { old in
                Button(String(localized: "shell.pins.replace.one", defaultValue: "Replace \(old.title)",
                              comment: "In the replace sheet: put the new pin where this pinned page (its name) is")) {
                    TabPins.replace(old.id, with: new.id, model: model)
                    replacing = nil
                }
                .accessibilityIdentifier("pins-replace-" + old.id)
            }
            Button(String(localized: "Cancel"), role: .cancel) { replacing = nil }
        } message: { new in
            Text(String(localized: "shell.pins.replace.message", defaultValue: "The tab bar holds two pinned pages. \(new.title) takes the place of the one you choose.",
                        comment: "Under the replace sheet's title: the bar holds two pins; the new page (its name) takes the chosen one's place"))
        }
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        // Reorder: the pages' order is navigation's `pages.order`, the one the web's sidebar and these cards read, so it
        // is arranged where it always is (Settings › Sidebar Pages), which drags in an edit mode and writes it.
        .sheet(isPresented: $reordering) {
            NavigationStack {
                SidebarPagesSettingsView()
                    .toolbar { SheetClose(id: "more-reorder-done") { reordering = false } }
            }
        }
        #endif
    }

    private func history(phoneMore: Bool) -> some View {
        ShellCircleButton(symbol: Theme.Icon.sidebarMenu, label: String(localized: "Chat History [Shell Components 60636b]"),
                          id: "more-sidebar-button", history: phoneMore || shell?.phoneChats == true,
                          phoneMore: phoneMore) { shell?.drawer.open() }
    }

    private func navigationButtons(phoneMore: Bool) -> some View {
        let settings = ShellCircleButton(symbol: Theme.Icon.settings, label: String(localized: "Settings"), id: "more-settings",
                                         phoneMore: phoneMore) { model.shellSettings = true }
        return PhoneMoreControls(phoneMore: phoneMore, history: history(phoneMore: phoneMore), settings: settings)
    }

    private var topBar: some View {
        navigationButtons(phoneMore: false)
            .padding(.horizontal, Theme.Space.l)
            .padding(.top, Theme.Space.xxs)
            .shellTopBarScaled()
    }

    private var searchField: some View {
        SearchCapsuleField(
            prompt: String(localized: "shell.more.search", defaultValue: "Search", comment: "The More tab's search field: narrows the pages by name"),
            text: $query,
            focused: $searching,
            surface: .chrome(minHeight: Theme.Size.tapTarget),
            horizontalPadding: Theme.Space.l,
            font: Theme.Font.body,
            iconHiddenFromAccessibility: true,
            clearSymbol: Theme.Icon.close,
            clearTint: .secondary,
            clearLabel: String(localized: "Clear"),
            fieldID: "more-search"
        )
        .padding(.horizontal, Theme.Space.l)
        .padding(.bottom, Theme.Space.s)
    }

    @ViewBuilder
    static func searchInput(query: Binding<String>, focused: FocusState<Bool>.Binding,
                            phoneHint: Color? = nil, height: CGFloat = Theme.Size.tapTarget) -> some View {
        if let phoneHint {
            let centered = query.wrappedValue.isEmpty
            let prompt = Text("shell.more.search").foregroundColor(phoneHint)
            HStack(spacing: Theme.Space.flush) {
                TextField(String(localized: "shell.more.search", defaultValue: "Search", comment: "The More tab's search field: narrows the pages by name"),
                          text: query, prompt: prompt)
                    .focused(focused)
                    .multilineTextAlignment(centered ? .center : .leading)
                    .submitLabel(.search)
                    .accessibilityIdentifier("more-search")
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .padding(.leading, centered ? Theme.Space.flush : Theme.Space.xs + Theme.Size.tapTarget)
                    .frame(maxWidth: .infinity, minHeight: height)
                    .contentShape(.capsule)
                if !query.wrappedValue.isEmpty {
                    Button {
                        query.wrappedValue = ""
                        focused.wrappedValue = true
                    } label: {
                        ThemedIcon(Theme.Icon.clear).foregroundStyle(.secondary)
                            .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget).contentShape(.circle)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(String(localized: "Clear"))
                    .accessibilityIdentifier("more-search-clear")
                    .padding(.trailing, Theme.Space.xs)
                }
            }
            .font(Theme.Font.body)
        } else {
            SearchCapsuleField(
                prompt: String(localized: "shell.more.search", defaultValue: "Search", comment: "The More tab's search field: narrows the pages by name"),
                text: query,
                focused: focused,
                surface: .plain(adaptBeautifulUI: false),
                font: Theme.Font.body,
                iconHiddenFromAccessibility: true,
                clearSymbol: Theme.Icon.close,
                clearTint: .secondary,
                clearLabel: String(localized: "Clear"),
                fieldID: "more-search"
            )
        }
    }

    /// Two columns of cards in rows, each row as tall as its taller card and both cards offered that height, so the two
    /// end together (#38461): in a `LazyVGrid` each card kept its own height at the top of its row. Not lazy: a page
    /// has a few dozen cards at most.
    private func grid(_ list: [Card], pins: [Card]) -> some View {
        let pinned = Set(pins.map(\.id))
        return ExtensionColumnsLayout(most: 2) {
            ForEach(list) { card in
                MoreCard(card: card, pinned: pinned.contains(card.id), action: { go(card.target) },
                         pin: { if !TabPins.pin(card.id, model: model) { replacing = card } },
                         unpin: { TabPins.unpin(card.id, model: model) },
                         reorder: { reordering = true })
            }
        }
    }

    private func go(_ target: Card.Target, source: String? = nil) {
        searching = false
        func open(_ place: ShellRoute) {
            #if os(iOS)
            if let source, inboxAccounts != nil {
                path.append(CardRoute(place: place, source: source))
                return
            }
            #endif
            path.append(place)
        }
        switch target {
        case .shell(let place): shell?.pick(place.choice)
        case .space(let slug):
            shell?.select(0, animated: false)
            shell?.show(slug.map(ShellPage.space) ?? .newSpace)
        case .messages: showingMessages = true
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
            case shell(ShellTabBar.Item)
            case space(String?)
            /// A place of the shell, pushed inside More's own stack. Health is one since #24916, so there is no
            /// target of its own for it any more.
            case route(ShellRoute)
            case messages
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

    static var messagesCard: Card {
        Card(id: "messages", title: ShellTabBar.title(.messages), symbol: ShellTabBar.symbol(.messages),
             color: Theme.Hue.blue, target: .messages)
    }

    /// The cards, those put away apart. Static, because the tab bar's pins are these cards too (`TabPins`).
    static func cards(model: AppModel) -> (main: [Card], away: [Card]) {
        var main: [Card] = [
            Card(id: "home", title: String(localized: "Overview [Sidebar]", defaultValue: "Overview", comment: "Sidebar entry for the morning overview page"),
                 symbol: Theme.Icon.overview, color: Theme.Hue.amber, target: .route(.overview)),
        ]
        #if os(iOS)
        if RecordingModule.showsLibrary {
            main.append(Card(id: "recordings", title: MeetingWords.place, symbol: Theme.Icon.meeting, color: Theme.Hue.slate, target: .route(.recordings)))
        }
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
        let places = ExtensionSlots.shared.pages
        let byID = Dictionary(places.map { (SidebarNavigationCatalog.extensionID(for: $0), $0) }, uniquingKeysWith: { first, _ in first })
        let available = SidebarNavigationCatalog.availablePages(
            hasMessages: false, // a tab of its own while it is on
            hasStarred: StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: model),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: model),
            hasHealth: model.showsHealthDestination,
            extensionPages: places
        )
        for page in SidebarNavigationCatalog.orderedCatalog(available, using: nav.confirmedArrangement) {
            guard let card = card(page, place: byID[page.id], model: model) else { continue }
            if SidebarNavigationCatalog.visibility(of: page, in: nav.confirmedArrangement) == .hidden { away.append(card) } else { main.append(card) }
        }
        #endif
        return (main, away)
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    /// Apply v2 opt-in visibility (`sidebar_enabled`) and omissions (`sidebar_omitted`) to both grids after resolving
    /// pins from the complete catalog. All sidebar cards (built-in and extension `p:`) stay hidden unless explicitly
    /// enabled (and not omitted).
    static func visibleCards(
        main: [Card],
        away: [Card],
        omitting omitted: Set<NavigationPageID>,
        enabling enabled: Set<NavigationPageID> = [],
        healthExtensionBacked: Bool = false,
        arrangement: NavigationArrangement? = nil,
        placementRule: HealthExtensionPlacementRule = .production
    ) -> (main: [Card], away: [Card]) {
        func included(_ card: Card) -> Bool {
            SidebarNavigationCatalog.showsEntry(
                card.id, omitting: omitted, enabling: enabled,
                healthExtensionBacked: healthExtensionBacked, arrangement: arrangement,
                placementRule: placementRule
            )
        }
        return (main.filter(included), away.filter(included))
    }

    private static func card(_ page: SidebarNavigationCatalog.PageItem, place: ExtensionUIPlace?, model: AppModel) -> Card? {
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
            guard let place, let route = ExtensionSlots.shared.route(for: place) else { return nil }
            return Card(id: id, title: place.title, symbol: page.symbol, color: ExtensionUIStyle.color(place.iconColor) ?? Theme.Hue.gray,
                        target: .route(.extensionPage(route)))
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
/// at the top trailing one (`CountBadge`, needs-you while it waits on the user). As tall as its row (`MorePage.grid`);
/// neither its symbol nor its count changes its height, so with one-line names every card is one height (#38461).
struct MoreCard: View {
    enum Style {
        case standard
        #if os(iOS)
        case tile, tab(selected: Bool)
        #endif
    }
    let card: MorePage.Card
    var pinned = false
    let action: () -> Void
    var pin: () -> Void = {}
    var unpin: () -> Void = {}
    var reorder: () -> Void = {}
    var style = Style.standard
    #if os(iOS)
    @Environment(\.phoneBar) private var phoneBar
    #endif

    @ViewBuilder var body: some View {
        #if os(iOS)
        if case .standard = style { standard }
        else if let phoneBar {
            Group {
                if inBar {
                    button(style).accessibilityLabel(tabLabel(phoneBar))
                } else {
                    button(style).accessibilityLabel(card.title).accessibilityValue(spokenValue(phoneBar))
                }
            }
            .buttonStyle(.plain)
            .accessibilityAddTraits(selected ? .isSelected : [])
            .accessibilityIdentifier((inBar ? "phone-tab-" : "more-card-") + card.id)
            .background { PhoneBarAnchor(bar: phoneBar, id: card.id, inBar: inBar) }
        } else { standard }
        #else
        standard
        #endif
    }

    #if os(iOS)
    static func badge(for card: MorePage.Card) -> Int? { card.needs && card.count > 0 ? card.count : nil }

    private var inBar: Bool { if case .tab = style { true } else { false } }
    private var selected: Bool {
        if case .tab(let selected) = style { return selected && phoneBar?.editing != true }
        return false
    }
    // The system may reserve a tab's accessibility value for its selection. Keep the exact count
    // in the button's name, independent of the visual badge and its abbreviated number.
    private func tabLabel(_ bar: PhoneBarEditor) -> String {
        var parts = [card.title]
        let status = spokenStatus(bar)
        if !status.isEmpty { parts.append(status) }
        if bar.editing && bar.canMove(card) { parts.append(String(localized: "Edit")) }
        return parts.joined(separator: String(localized: ", ", comment: "List separator"))
    }

    private func spokenValue(_ bar: PhoneBarEditor) -> String {
        if bar.editing, bar.canMove(card) { return String(localized: "shell.pins.pin") }
        return spokenStatus(bar)
    }

    private func spokenStatus(_ bar: PhoneBarEditor) -> String {
        if card.id == "more", bar.waiting { return String(localized: "Waiting for You [Assistant Sidebar dd81ed]") }
        guard card.count > 0 else { return "" }
        if card.needs { return StateName.count(.needsYou, card.count) }
        return inBar ? card.count.formatted(.number.grouping(.never)) : String(card.count)
    }
    #endif

    private func button(_ appearance: Style) -> some View {
        Button {
            #if os(iOS)
            if let phoneBar, phoneBar.blocksActivation(of: card) { return }
            #endif
            Haptics.tap()
            action()
        } label: {
            switch appearance {
            case .standard:
                VStack(alignment: .leading, spacing: 0) {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                        Text(card.title)
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(Color.primary)
                            .lineLimit(2)
                            .multilineTextAlignment(.leading)
                        Spacer(minLength: 0)
                        if card.count > 0 {
                            // Its capsule hangs over the name's line, so the line is as tall as without it.
                            CountBadge(count: card.count, look: card.needs ? .needs : .neutral)
                                .padding(.vertical, -Theme.Space.xxs)
                        }
                    }
                    Spacer(minLength: Theme.Space.xl)
                    ThemedIcon(card.symbol)
                        .font(Theme.Font.title)
                        .foregroundStyle(card.color)
                        .scaledFrame(height: Theme.Size.wellS, alignment: .leading)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .padding(Theme.Space.l)
                .background(Theme.card, in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
                .contentShape(.rect(cornerRadius: Theme.Radius.panel, style: .continuous))
            #if os(iOS)
            case .tab:
                if let phoneBar {
                    PhoneTabFace(card: card, badge: phoneBar.editing ? nil : Self.badge(for: card), selected: selected)
                }
            case .tile:
                if let phoneBar {
                    PhoneTileFace(card: card, shuffling: phoneBar.editing && phoneBar.canMove(card) && phoneBar.lift?.card.id != card.id,
                                  badge: Self.badge(for: card))
                }
            #endif
            }
        }
    }

    private var standard: some View {
        button(.standard).buttonStyle(.plain)
        // Touch and hold (#24480's third batch): pin the page to the tab bar, or take it off, and arrange the pages.
        .contextMenu {
            if card.target != .messages {
                cardActions
            }
        }
        // A Button is already one element with the button trait.
        .accessibilityLabel(card.title)
        .accessibilityValue(card.count > 0 ? (card.needs ? StateName.count(.needsYou, card.count) : String(card.count)) : "")
        .accessibilityIdentifier("more-card-" + card.id)
    }

    @ViewBuilder private var cardActions: some View {
        if pinned {
            Self.unpinAction(unpin)
                .accessibilityIdentifier("more-unpin")
        } else {
            Self.pinAction(pin)
                .accessibilityIdentifier("more-pin")
        }
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        MoreReorder.menu(reorder)
            .accessibilityIdentifier("more-reorder")
        #endif
    }

    static func pinAction(_ pin: @escaping () -> Void) -> some View {
        Button(action: pin) {
            Label(String(localized: "shell.pins.pin", defaultValue: "Pin to Tab Bar",
                         comment: "Menu item: put this page on the tab bar, between Agents and More"),
                  systemImage: Theme.Icon.pin)
        }
    }

    /// The ordinary menu and the phone's quick action share the same operation. Editing
    /// changes the local order only; outside the editor, removing a shortcut commits immediately.
    static func unpinAction(returnToMore: Bool = false, _ unpin: @escaping () -> Void) -> some View {
        Button(action: unpin) {
            if returnToMore {
                Label("Return to More [Phone Chats]", systemImage: Theme.Icon.unpin)
            } else {
                Label(String(localized: "shell.pins.unpin", defaultValue: "Unpin from Tab Bar",
                             comment: "Menu item: take this page off the tab bar"), systemImage: Theme.Icon.unpin)
            }
        }
    }

    #if os(iOS)
    @ViewBuilder static func adjustmentActions(for card: MorePage.Card, in bar: PhoneBarEditor) -> some View {
        if let adjustment = PhoneBarEditor.Adjustment(bar: bar, card: card) {
            if adjustment.canStep(.left) { MoreReorder.step(.left, adjustment) }
            if adjustment.canStep(.right) { MoreReorder.step(.right, adjustment) }
            unpinAction(returnToMore: true) { adjustment.remove() }
        }
    }
    #endif

    enum MoreReorder: View {
        case menu(() -> Void)
        #if os(iOS)
        case inline(editing: Bool, setEditing: (Bool) -> Void)
        case step(Direction, PhoneBarEditor.Adjustment)

        nonisolated enum Direction {
            case left, right

            func offset(rtl: Bool) -> Int { (self == .left) != rtl ? -1 : 1 }
        }
        #endif

        var body: some View {
            Button(action: reorder) {
                switch self {
                case .menu:
                    Label(String(localized: "shell.pins.reorder", defaultValue: "Reorder",
                                 comment: "Menu item: arrange the order of the pages shown in More"), systemImage: Theme.Icon.upDown)
                #if os(iOS)
                case .step(.left, _):
                    Label("Move Left [Phone Chats]", systemImage: Theme.Icon.back)
                case .step(.right, _):
                    Label("Move Right [Phone Chats]", systemImage: Theme.Icon.forward)
                case .inline(let editing, _):
                    if editing {
                        Text("Done").font(Theme.Font.bodyStrong).padding(.horizontal, Theme.Space.m)
                            .frame(minWidth: Theme.PhoneChats.doneWidth, minHeight: Theme.PhoneChats.doneHeight)
                            .contentShape(.capsule)
                    } else {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.edit).accessibilityHidden(true)
                            Text("Edit Tab Bar [Phone Chats]").lineLimit(1)
                        }
                        .font(Theme.Font.captionMedium).foregroundStyle(.secondary)
                        .padding(.horizontal, Theme.Space.m).tapTargetHeight().contentShape(.rect)
                    }
                #endif
                }
            }
        }

        private func reorder() {
            switch self {
            case .menu(let open): open()
            #if os(iOS)
            case .inline(let editing, let setEditing): setEditing(!editing)
            case .step(let direction, let adjustment): adjustment.step(direction)
            #endif
            }
        }
    }
}

#if os(iOS)
// MARK: - Chats first: the More grid and transactional shortcut editing

extension PhoneBarEditor {
    @MainActor struct Adjustment {
        typealias Direction = MoreCard.MoreReorder.Direction
        private let bar: PhoneBarEditor
        private let card: Card
        private let generation: Int
        private let order: [String]
        private let rtl: Bool

        init?(bar: PhoneBarEditor, card: Card) {
            guard bar.editing, bar.lift == nil, bar.canMove(card),
                  bar.tabs.contains(where: { $0.id == card.id && $0.target == card.target }) else { return nil }
            self.bar = bar
            self.card = card
            generation = bar.generation
            order = bar.tabs.map(\.id)
            rtl = bar.rtl
        }

        private var current: Bool {
            bar.editing && bar.lift == nil && bar.generation == generation && bar.rtl == rtl
                && bar.canMove(card) && bar.tabs.map(\.id) == order
                && bar.tabs.contains { $0.id == card.id && $0.target == card.target }
        }

        func canStep(_ direction: Direction) -> Bool {
            current && bar.canStep(card, direction.offset(rtl: rtl))
        }

        func step(_ direction: Direction) {
            guard canStep(direction) else { return }
            bar.step(card, direction.offset(rtl: rtl))
        }

        func remove() {
            guard current else { return }
            bar.place(card, at: nil)
        }
    }
}

struct PhoneBarEditActions: View {
    var disabled: Bool
    @Binding var isPresented: Bool
    let done: MoreCard.MoreReorder

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Button(role: .cancel) { isPresented = false } label: {
                Text("Cancel").font(Theme.Font.body).foregroundStyle(.secondary)
                    .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.PhoneChats.doneHeight).contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("phone-bar-cancel")
            Spacer(minLength: Theme.Space.s)
            done
                .buttonStyle(.plain)
                .foregroundStyle(Color.white).background(Theme.accent, in: Capsule())
                .disabled(disabled).accessibilityIdentifier("phone-bar-done")
        }
        .lineLimit(1)
        .accessibilityElement(children: .contain)
    }
}

/// More owns the search and the transaction. Editing dismisses the keyboard and restores the whole grid, so
/// even an empty result set can receive an item dragged up from the bar.
struct PhoneMorePage<Controls: View>: View {
    @Bindable var bar: PhoneBarEditor
    var open: (MorePage.Card) -> Void
    let controls: Controls
    let zoom: Namespace.ID
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.colorScheme) private var scheme
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(\.colorSchemeContrast) private var contrast
    @FocusState private var searching: Bool
    @State private var bookmark = PhoneGridBookmark()

    private var searchActive: Bool {
        get { searching || !bar.query.isEmpty }
        nonmutating set {
            searching = newValue
            if !newValue { bar.query = "" }
        }
    }
    private var browsing: Bool { !searchActive && !bar.editing && (model.shellSettings || !KeyboardState.shared.isUp) }

    private var scrollableCards: some View {
        let filtered = !bar.query.isEmpty
        return PhoneMoreScroll(bookmark: bookmark, filtered: filtered, browsing: browsing) {
            VStack(alignment: .leading, spacing: Theme.PhoneChats.cardGap) {
                grid(bar.main)
                if !bar.away.isEmpty {
                    Text("shell.more.putAway").font(Theme.Font.sectionHeader).foregroundStyle(.secondary)
                        .accessibilityAddTraits(.isHeader)
                    grid(bar.away)
                }
                if bar.main.isEmpty && bar.away.isEmpty && !bar.query.isEmpty {
                    Text("No Results for “\(bar.query)”").font(Theme.Font.body).foregroundStyle(.secondary)
                        .padding(.top, Theme.Space.xl)
                }
                if !filtered {
                    // Moving Edit to the header must not shorten the unfiltered grid at its bottom.
                    if searching || bar.editing { Color.clear.tapTargetHeight().accessibilityHidden(true) }
                    else { editButton.frame(maxWidth: .infinity) }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, Theme.PhoneChats.inset)
            .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.editing ? bar.tabs.map(\.id) : [])
        }
        .id(filtered)
        .transition(.identity)
        .scrollDismissesKeyboard(.interactively)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("more-page")
    }

    // Compare the keyboard-safe bottom and the strip in the same coordinate space. During
    // handoff only the scrollable grid must reserve their overlap; sizing the whole page to
    // the strip first would charge the field for both the keyboard and the missing strip.
    private func gridInset(in region: GeometryProxy) -> CGFloat {
        let strip = bar.strip
        let page = region.frame(in: .named(PhoneBarEditor.space))
        guard !model.shellSettings, strip.minY > 0, abs(page.width - strip.width) < Theme.Size.line else { return 0 }
        let bottom = page.maxY - region.safeAreaInsets.bottom
        return min(strip.height, max(0, bottom - strip.minY))
    }

    var body: some View {
        GeometryReader { region in
            ZStack {
                scrollableCards.safeAreaPadding(.bottom, gridInset(in: region))
            }
            // The field stays outside both the grid inset and the replaceable results identity.
            .safeAreaInset(edge: .top, spacing: Theme.PhoneChats.headerGap) { header }
            .safeAreaInset(edge: .bottom, spacing: Theme.Space.m) { footer }
        }
        .onChange(of: browsing ? bar.tabs.map(\.id) : nil, initial: true) { _, tabs in bookmark.show(tabs) }
        .onChange(of: searching) { _, active in bar.searchFocused = active }
        .onDisappear { bar.searchFocused = false }
        .background { PhoneBarAnchor(bar: bar, id: "", inBar: false) }
        .background(Theme.PhoneChats.canvas(scheme).ignoresSafeArea(.container))
        .accessibilityAction(.escape) { if bar.editing { editing.wrappedValue = false } else { searchActive = false } }
        .accessibleConfirmationDialog(Text(bar.adjusting?.title ?? ""),
            isPresented: Binding(get: { bar.adjusting != nil }, set: { if !$0 { bar.adjusting = nil } }),
            titleVisibility: .visible, hasCancel: true, presenting: bar.adjusting) { card in
            MoreCard.adjustmentActions(for: card, in: bar)
            Button("Cancel", role: .cancel) { bar.adjusting = nil }
        }
    }

    private var editing: Binding<Bool> {
        Binding(get: { bar.editing }, set: { active in
            if active {
                searching = false
                bar.edit()
            } else { bar.cancel() }
        })
    }

    private var reorder: MoreCard.MoreReorder {
        let generation = bar.generation
        return .inline(editing: bar.editing) { start in
            guard generation == bar.generation, start != bar.editing, bar.lift == nil else { return }
            if start { editing.wrappedValue = true }
            else { bar.confirm(in: model) }
        }
    }

    private var editButton: some View {
        reorder
            .buttonStyle(.plain)
            .accessibilityIdentifier("phone-bar-edit")
    }

    private var header: some View {
        ZStack {
            if bar.editing {
                PhoneBarEditActions(disabled: bar.lift != nil, isPresented: editing, done: reorder)
                    .accessibilityHint(bar.full ? "" : String(localized: "Tap a card to add it. Tap a shortcut to move or remove it. [Phone Chats]"))
            } else {
                controls
                if searchActive { editButton.padding(.horizontal, Theme.Size.tapTarget) }
            }
        }
        .lineLimit(1)
        .padding(.horizontal, Theme.Space.l)
        .dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)
        .background { PhoneMoreEdge(top: true); PhoneBarAnchor(bar: bar, role: .header) }
    }

    private var footer: some View {
        ZStack {
            if bar.editing {
                Color.clear.frame(height: Theme.PhoneChats.fieldHeight(typeSize))
                    .accessibilityHidden(true)
                if bar.full && bar.lift == nil {
                    Text("The bar is full. Tap a shortcut to move or remove it. [Phone Chats]")
                        .font(Theme.Font.caption).foregroundStyle(.secondary).multilineTextAlignment(.center)
                        .padding(.horizontal, Theme.PhoneChats.inset)
                }
            } else {
                // The empty-query hint belongs to the fixed controls, not above the first unfiltered card.
                VStack(spacing: Theme.Space.s) {
                    if searching && bar.query.isEmpty {
                        HStack(spacing: Theme.Space.s) {
                            Text("Search In [Full Search]")
                            Text("More").font(Theme.Font.secondaryMedium)
                        }
                        .font(Theme.Font.secondary).foregroundStyle(.secondary)
                    }
                    search
                }
            }
        }
        .padding(.bottom, searching && KeyboardState.shared.isUp ? Theme.Space.m : Theme.Space.s)
        .background { PhoneMoreEdge(top: false); PhoneBarAnchor(bar: bar, role: .footer) }
        .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.editing)
        .animation(reduceMotion ? nil : Theme.Motion.keyboard, value: searching)
    }

    private var search: some View {
        let height = Theme.PhoneChats.fieldHeight(typeSize)
        let hint = contrast == .increased ? Color.primary : (scheme == .light ? Theme.PhoneChats.searchInk : Color.secondary)
        return HStack(spacing: Theme.Space.s) {
            MorePage.searchInput(query: $bar.query, focused: $searching, phoneHint: hint, height: height)
                .overlay(alignment: .leading) {
                    ThemedIcon(Theme.Icon.search, fitted: true).foregroundStyle(Theme.PhoneChats.ink(scheme))
                        .frame(width: Theme.PhoneChats.searchIcon, height: Theme.PhoneChats.searchIcon)
                        .frame(width: Theme.Size.tapTarget)
                        .padding(.leading, Theme.Space.xs)
                        .allowsHitTesting(false).accessibilityHidden(true)
                }
                .modifier(ComposerSurface(phoneCorner: height / 2))
            if searchActive {
                Button(role: .cancel) { searchActive = false } label: {
                    ChromeCircleLabel(
                        symbol: Theme.Icon.close,
                        style: .glass,
                        metrics: .fixed(diameter: height, font: Theme.Font.heading)
                    )
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Close"))
                .accessibilityIdentifier("more-search-close")
            }
        }
        .font(Theme.Font.body)
        .padding(.horizontal, Theme.PhoneChats.inset)
    }

    private func grid(_ cards: [MorePage.Card]) -> some View {
        ExtensionColumnsLayout(most: 2, minimum: Theme.Size.box120 * Theme.sizeScale(typeSize), spacing: Theme.PhoneChats.cardGap) {
            ForEach(cards) { card in
                MoreCard(card: card, action: {
                    if bar.editing { bar.choose(card) }
                    else { searching = false; open(card) }
                }, style: .tile)
                .matchedTransitionSource(id: card.id, in: zoom) { source in
                    source.clipShape(.rect(cornerRadius: Theme.PhoneChats.cardRadius, style: .continuous))
                }
                .background { PhoneTileShadow() }
                .disabled(bar.editing && (bar.full || !bar.canMove(card)))
                .opacity(bar.lift?.card.id == card.id ? 0 : 1)
                .accessibilityHidden(bar.lift?.card.id == card.id)
                .transition(.identity)
                .accessibilityActions {
                    if !bar.editing && bar.canMove(card) {
                        reorder
                        if !bar.full { MoreCard.pinAction { editing.wrappedValue = true; bar.choose(card) } }
                    }
                }
            }
        }
    }
}
#endif
