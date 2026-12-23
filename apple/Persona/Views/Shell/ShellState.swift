import SwiftUI

/// The ChatGPT-style shell on an iPhone (docs/apple/ios.md「New shell」): Assistant (the Persona assistant) and Agents (the Agents list)
/// under one top switch, the drawer on the left (Inbox, Scheduled Tasks, Knowledge, Machines, the conversations, Settings), Settings as a sheet.
///
/// The pages read this from the environment (`\.shell`): nil means a regular-width iPad / iPhone Duo,
/// Mac or Vision Pro, which keep their platform navigation.
///
/// Which page is in front has one answer, `page` (docs/apple/shell.md): the switch's segments, which page takes taps and is
/// read by VoiceOver, `tabIsActive` and the drawer all read it, and the strip's position follows it. It changes only
/// through `select` (the switch, a drag that settles) and `route` (anything that sets `AppModel.selectedTab`), both at
/// once, not when a view is next drawn: the shell's `onChange(of: selectedTab)` was skipped now and then, the strip
/// stayed on Assistant with the tab on Agents, and Agents became the menu of an empty list of options (2026-11-02).
@MainActor @Observable final class ShellState: TabRouter {
    /// The drawer is the shell's (it used to be the Persona tab's own): it slides both pages aside.
    let drawer = AssistantDrawer()
    /// Assistant and Agents side by side: a drag sideways moves from one to the other (`ShellPager`).
    let pager = ShellPager()
    /// The status row's link state and toasts (`ShellStatusRow`).
    let notices = ShellNotices()
    /// The page in front: 0 = Assistant, 1 = Agents, 2 = optional Messages.
    private(set) var page = 0
    /// Agents is built the first time it is selected or dragged in (TabView builds a tab when shown), then kept. Not
    /// before: hidden, its controls are still in the accessibility tree (its glass and list are UIKit).
    private(set) var agentsBuilt = false
    /// Assistant likewise. Built while the app opened on Agents, its conversation appeared there unseen: subscribed, shown,
    /// marked seen, and whatever hangs off `onAppear` ran a second time at launch (2026-11-02, `ShellLaunchTests`).
    private(set) var assistantBuilt = false
    private(set) var messagesBuilt = false
    var messagesAtRoot = true
    /// Backward-compatible aliases for existing tests.
    var feishuBuilt: Bool { messagesBuilt }
    var feishuAtRoot: Bool {
        get { messagesAtRoot }
        set { messagesAtRoot = newValue }
    }
    /// The Tab Bar layout (#24480, `NavigationLayout.tabs`): the places lie along the foot, a tap switches them and the
    /// strip pages between them in the bar's order (`slot(for:)`). Off, the shell is the Separate layout's strip as it was.
    var tabBar = false {
        didSet {
            guard tabBar != oldValue else { return }
            // The pins are places of the bar alone: the Separate layout has none to be in front.
            if !tabBar { pinShown = nil }
            // More is a place of the strip only in this layout (`moreSlot`): the strip holds one more slot here.
            pager.setPageCount(slotCount)
            // The strip is ordered by the layout: the page in front keeps its place as the order changes under it.
            pager.slide(to: restingSlot, animated: false)
        }
    }
    /// How many pages the strip holds (Assistant, Agents and optional Messages); More is not one of them.
    private(set) var placeCount = 2
    /// The slots the strip holds: the pages, then in the Tab Bar layout the pins and More.
    var slotCount: Int { placeCount + (tabBar ? pins.count + 1 : 0) }
    /// Where More rests on the strip, after the last page and the pins; nil in the Separate layout, which has no More
    /// place (the drawer can still show it over the strip).
    var moreSlot: Int? { tabBar ? placeCount + pins.count : nil }
    /// The slot the strip should rest on: More's or a pin's when one is in front, else the page in front (#25697).
    private var restingSlot: Int {
        if moreShown, let moreSlot { return moreSlot }
        if let pinShown, let slot = pinSlot(of: pinShown) { return slot }
        return slot(for: page)
    }

    /// The pages pinned to the bar that this phone shows (#24480's third batch, `TabPins`), by key and in order: in the
    /// Tab Bar layout each has a slot of its own between the last page and More, so the strip pages to them in the
    /// bar's order — Assistant · Agents · the pins · More.
    private(set) var pins: [String] = []
    /// The pin in front, by key; nil while a page or More is.
    var pinShown: String?
    /// How deep the pin in front's own stack is: 0 at its root.
    var pinDepth = 0
    /// Asks the pin in front to go back to its root; it watches the number (`PinnedPlace`).
    private(set) var pinBackToRoot = 0

    /// Where a pin rests on the strip; nil for one not on the bar, or in the Separate layout.
    func pinSlot(of key: String) -> Int? {
        guard tabBar, let index = pins.firstIndex(of: key) else { return nil }
        return placeCount + index
    }

    /// The pin resting in `slot`, if a pin rests there.
    func pin(atSlot slot: Int) -> String? {
        guard tabBar, slot >= placeCount, slot < placeCount + pins.count else { return nil }
        return pins[slot - placeCount]
    }

    /// The pins changed (pinned, unpinned, replaced, or a page came or went): the strip makes room, and what is in
    /// front stays in front. A pin taken off while it was in front hands the front back to the page under it.
    func setPins(_ keys: [String]) {
        guard keys != pins else { return }
        pins = keys
        if let pinShown, !keys.contains(pinShown) { self.pinShown = nil }
        pager.setPageCount(slotCount)
        pager.slide(to: restingSlot, animated: false)
    }

    /// The pin `key` in front, sliding to its slot. Chosen again while a page it opened is in front, it goes back to its
    /// root, as a tab bar does.
    func showPin(_ key: String) {
        guard let slot = pinSlot(of: key) else { return }
        if pinShown == key, pinDepth > 0 { pinBackToRoot += 1 }
        moreShown = false
        pinShown = key
        pager.slide(to: slot)
    }
    /// How deep the More tab's own stack is: 0 at its cards, where the tab bar shows (#24480).
    var moreDepth = 0
    /// The More tab is in front (the Tab Bar layout's last place): its cards, or a page opened from them.
    var moreShown = false
    /// What the drawer or the home page asked the Assistant page to show; `serial` makes the same request count twice.
    private(set) var request: (page: ShellPage, serial: Int)?
    /// Taken once by the Assistant stack, including when the drawer first brings that stack to the front.
    var sidebarDirectionAgent: SessionKey?
    /// What a space's own place asked the Assistant page to start (#24916); `serial` makes the same ask count twice.
    private(set) var spaceStart: (ask: SpaceStartAsk, serial: Int)?
    /// A conversation is spinning up on the Assistant page (`AssistantView.pending`). There is one at a time, so a
    /// space's place holds its composer while it runs, as that page holds its own (#24916).
    var starting = false
    /// Each page says whether it is at its root: the drawer's drag only opens there (pushed pages swipe back).
    var chatAtRoot = true {
        didSet {
            #if DEBUG
            if chatAtRoot != oldValue { ShellTrace.shared.note("chatRoot \(chatAtRoot)") }
            #endif
        }
    }
    var workAtRoot = true {
        didSet {
            #if DEBUG
            if workAtRoot != oldValue { ShellTrace.shared.note("workRoot \(workAtRoot)") }
            #endif
        }
    }
    @ObservationIgnored private weak var model: AppModel?
    /// The first route lands on its page without sliding there.
    @ObservationIgnored private var routed = false

    /// `page`: where the app opens (its tab), so the page that is not in front is not built at launch.
    init(page: Int = 0, pageCount: Int = 2) {
        let page = min(max(0, page), max(1, pageCount) - 1)
        self.page = page
        placeCount = max(1, pageCount)
        pager.setPageCount(slotCount)
        messagesBuilt = page == 2
        agentsBuilt = page == 1
        assistantBuilt = page == 0
        pager.slide(to: page, animated: false)
        pager.settled = { [weak self] slot in
            guard let self else { return }
            // The slots after the last page are the pins and More, which are not pages: a drag that settles on one
            // shows it instead of selecting a page (#25697, #24480's third batch).
            if slot == moreSlot {
                pinShown = nil
                moreShown = true
            } else if let pin = pin(atSlot: slot) {
                moreShown = false
                pinShown = pin
            } else {
                moreShown = false
                pinShown = nil
                select(self.page(atSlot: slot))
            }
        }
        pager.began = { [weak self] in
            guard let self else { return }
            agentsBuilt = true; assistantBuilt = true
            // The pages, not the slots: in the Tab Bar layout the last slot is More, which is not a page (#25697).
            if placeCount > 2 { messagesBuilt = true }
        }
    }

    /// The page in front, with the root of the page in front (pushed pages swipe back instead of opening the drawer).
    var atRoot: Bool { page == 2 ? messagesAtRoot : page == 1 ? workAtRoot : chatAtRoot }

    func setPageCount(_ count: Int) {
        placeCount = max(1, count)
        pager.setPageCount(slotCount)
        if page >= placeCount { select(0, animated: false) }
    }

    static func tab(for page: Int) -> AppTab {
        if page == 2 { return .messages }
        return page == 1 ? .chats : .assistant
    }
    static func index(for tab: AppTab) -> Int {
        if tab == .messages { return 2 }
        return tab == .chats ? 1 : 0
    }

    /// Where a page lies on the strip. The strip is ordered the way the navigation reads, so a slide goes the way the
    /// bar or the switch it was asked from reads. Both layouts read Assistant, Agents, Messages now — the Separate
    /// layout's switch Assistant | Agents and the Tab Bar layout's bar Assistant · Agents · Messages · More (the
    /// owner's order, 2026-12-08, #25980) — so a page's slot is its number. Everything that slides, drags or measures
    /// the strip still asks here and works in slots (More has one of its own, `moreSlot`); `page`, `AppTab` and the
    /// routes stay as they are.
    ///
    /// The bar read Agents first from 2026-12-06 until then, and the two leftmost places traded slots in that layout:
    /// keeping the switch's order there brought Agents, the leftmost place on the bar, in from the right (beta 343).
    func slot(for page: Int) -> Int { page }

    /// The page resting in a slot of the strip (`slot(for:)` the other way round).
    func page(atSlot slot: Int) -> Int { slot }

    /// The More tab (#24480): its cards over the place in front. Choosing it again, while it is in front, takes its
    /// own stack back to the cards, as a tab bar does.
    func showMore() {
        pinShown = nil
        if moreShown, moreDepth > 0 { moreBackToRoot += 1 } else { moreShown = true }
        if let moreSlot { pager.slide(to: moreSlot) }
    }

    /// Away from More, back to the place the strip rests on.
    func leaveMore() {
        guard moreShown else { return }
        moreShown = false
        pager.slide(to: slot(for: page))
    }

    /// Away from More and out of the stack it had open: what a space's place does as it hands its first message over
    /// (#24916). The conversation comes up on the Assistant page, and More, chosen again, is back at its cards rather
    /// than on the page that was left.
    func leaveMoreToRoot() {
        if moreDepth > 0 { moreBackToRoot += 1 }
        leaveMore()
    }

    /// Asks the More tab to go back to its cards; it watches the number (`MoreTab`).
    private(set) var moreBackToRoot = 0

    /// A page waiting for More's own stack to open it (#24916): in the Tab Bar layout Health is a place there, so a
    /// route to it from outside the cards lands where a card would put it. Left here until the tab takes it, since
    /// the tab is built as More comes up — after this was set.
    private(set) var moreRoute: ShellRoute?

    /// Brings More up, at its cards, and opens `route` inside its stack.
    func openInMore(_ route: ShellRoute) {
        showMore()
        moreRoute = route
    }

    /// The waiting page, once: a route is opened by the tab that was up when it was asked for, and never again by the
    /// next one (More is built afresh every time it comes up).
    func takeMoreRoute() -> ShellRoute? {
        defer { moreRoute = nil }
        return moreRoute
    }

    func show(_ page: ShellPage) {
        request = (page, (request?.serial ?? 0) + 1)
    }

    /// A space's place (Health's, #24916) asks the Assistant page to start the conversation its composer was given.
    /// The start belongs there, not here: it draws the message coming, keeps the one start under way, and holds the
    /// first message that did not start (`AssistantView.start`, `FailedStart`). The place is left as the start goes.
    func startInSpace(_ ask: SpaceStartAsk) {
        spaceStart = (ask, (spaceStart?.serial ?? 0) + 1)
    }

    /// Takes the app's tab from now on: every `AppModel.selectedTab` lands here as it is set.
    func attach(to model: AppModel) {
        self.model = model
        model.tabRouter = self
        route(model.selectedTab, in: model)
        // The status row takes the link's state as it is set, like the tab (the toasts float, `ToastWindow`).
        model.connection.onShown = { [weak notices] in notices?.linkChanged($0) }
        notices.linkChanged(model.connection.shown)
    }

    func detach(from model: AppModel) {
        // Only while this shell is still the one on screen: a new one may have taken over already.
        guard model.tabRouter === self else { return }
        model.tabRouter = nil
        model.connection.onShown = nil
    }

    /// `p` in front (0 = Assistant, 1 = Agents): the switch, a drag that settled there, a route. The strip slides there and
    /// the app's tab says so. Taps that come while the strip still moves are not lost: the last one is where it ends.
    func select(_ p: Int, animated: Bool = true) {
        let p = min(max(0, p), placeCount - 1)
        // Choosing a place leaves More and the pins, which rest on slots of their own (#25697). Set before the slide,
        // which reads them.
        moreShown = false
        pinShown = nil
        if p == 2 { messagesBuilt = true } else if p == 1 { agentsBuilt = true } else { assistantBuilt = true }
        if page != p {
            page = p
            #if DEBUG
            ShellTrace.shared.note("select \(p)")
            #endif
        }
        pager.slide(to: slot(for: p), animated: animated && routed)
        routed = true
        let tab = Self.tab(for: p)
        if let model, model.selectedTab != tab { model.selectedTab = tab }
    }

    /// More and pinned tabs sit in front without changing `AppModel.selectedTab`; same-tab routes still need to leave them (#39284).
    var isCoveringTab: Bool { moreShown || pinShown != nil }

    /// Routes that are not one of the primary strip pages land on Assistant (the inbox) or in the sheet (Settings),
    /// and the tab goes back to the page in front.
    func route(_ t: AppTab, in model: AppModel) {
        #if DEBUG
        ShellTrace.shared.note("route \(t)")
        #endif
        switch t {
        case .assistant: select(0)
        case .chats: select(1)
        case .messages: select(placeCount > 2 ? 2 : 0)
        case .mail:
            show(.inbox)
            select(0)
        case .settings:
            model.shellSettings = true
            select(page)
        }
    }
}

/// Pages the Assistant page pushes for the shell.
nonisolated enum ShellPage: Hashable, Sendable {
    case newConversation, overview, profile, inbox, todos, routines, knowledge, machines, terminal, health
    #if os(iOS)
    case starred
    #endif
    /// Recordings (meeting recordings started from the drawer, a Control, Siri…; docs/apple/recording.md): this device's.
    case recordings
    /// Published Pages (Web Publishing, docs/server/web-publishing.md): gated by /api/v1/artifacts/config.
    case publishedPages
    /// An extension's main-navigation page (nav_page) from the drawer.
    case extensionPage(ExtensionNavRoute)
    /// The Sidebar layout (#6332): the conversation itself, nothing over it (its row picked, or a route to Persona), and
    /// Messages (the Lark chats, the Separate layout's third page or tab) beside the sidebar.
    case conversation, messages
    /// A domain space (#13500): its latest conversation, else its home; and the new space form.
    case space(String), newSpace
}

/// A first message a space's own place handed over for the Assistant page to start (#24916, `ShellState.startInSpace`).
/// The picks travel with it: the place's composer wrote them into this window's `AssistantStarterPicks`, and they are
/// read once, here, so a pick changed while the start runs does not change the conversation being started.
nonisolated struct SpaceStartAsk: Equatable, Sendable {
    var text: String
    var images: [ImagePayload]
    /// The space it starts in (`Session.healthSpace`); never nil, since Persona's own page starts its own.
    var space: String
    /// A failed first message being sent again (`FailedStart.Message.op`), so the start takes its op id and its choice.
    var resending: FailedStart.Message? = nil
}

/// What the Assistant page pushes by value for the shell (the inbox and the machines push values of their own on top).
/// Every place the sidebar opens is one, so what it pushes by value is part of the path it keeps (`ShellPlaces`).
nonisolated enum ShellRoute: Hashable, Sendable {
    case overview, inbox, todos, machines, terminal, profile, routines, knowledge, recordings, publishedPages
    /// Health's home (#24916): a place of its own, so its card opens inside More and keeps the tab bar as the others
    /// do. Its composer hands the Assistant page the first message (`SpaceStartAsk`); the Sidebar layout keeps opening
    /// it as `SidebarRoute.health`, on the page beside its column.
    case health
    #if os(iOS)
    case starred
    #endif
    case extensionPage(ExtensionNavRoute)
}

extension EnvironmentValues {
    @Entry var shell: ShellState?
    /// The Assistant page is inside the shell strip, where a leftward drag pages to Agents.
    @Entry var inHorizontalShellPager = false
    /// The switch's pill follows the strip's position (only in `ShellMovingBar`).
    @Entry var shellPillFollowsStrip = false
}

#if DEBUG
/// What happened to the shell lately (switch taps, routes, slides, settles), for UI tests that chase a lost tap: the
/// probe's label.
///
/// `note` writes without reading (#1204): it is called from bodies too (RootView's builds a `ShellView`, whose throwaway
/// `ShellState` slides its pager), and the stored property's accessors would make that body depend on the trace it
/// just wrote and draw itself again, for ever. Only the probe, which reads `events`, follows it.
@MainActor @Observable final class ShellTrace {
    static let shared = ShellTrace()
    var events: [String] {
        access(keyPath: \.events)
        return recent
    }
    @ObservationIgnored private var recent: [String] = []
    @ObservationIgnored private var serial = 0
    /// Each event says when, in seconds since the trace began: a test that waited too long tells what took the time.
    @ObservationIgnored private let start = Date()

    func note(_ s: String) {
        serial += 1
        withMutation(keyPath: \.events) {
            recent.append("\(serial) @\(String(format: "%.2f", Date().timeIntervalSince(start))) \(s)")
            if recent.count > 24 { recent.removeFirst(recent.count - 24) }
        }
    }
}
#endif
