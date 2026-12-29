import OSLog
import PersonaModuleAPI
import SwiftUI
import PersonaWire

/// Sheet and alert presentation coordinator for `AgentsList`, isolated as a concrete `ViewModifier`
/// to keep modifier chains shallow without nested `AnyView` wrappers.
struct AgentsListSheetsCoordinator: ViewModifier {
    @Environment(AppModel.self) private var model
    let workspaceCatalog: WorkspaceCatalog
    @Binding var renamingSpace: SpaceGroup?
    @Binding var renamingSession: Session?
    @Binding var renamingWorktree: HostWorkspace?
    @Binding var deletingWorktree: WorktreeDeletionTarget?
    @Binding var closingSession: Session?
    @Binding var deletingSession: Session?
    @Binding var creatingChild: HostWorkspace?
    @Binding var createdWorktree: HostWorkspace?
    @Binding var startingWorktree: HostWorkspace?
    @Binding var startingProject: AgentProjectFolder?
    @Binding var linkingSession: Session?
    @Binding var linkingSpace: SpaceGroup?
    @Binding var answering: Interaction?
    let selectEmptyWorktree: (HostWorkspace) -> Void
    let openFromList: (SessionKey) -> Void

    func body(content: Content) -> some View {
        content
            .renameSpaceAlert($renamingSpace)
            .renameSessionAlert($renamingSession)
            .sheet(item: $renamingWorktree) { workspace in
                RenameWorktreeSheet(workspace: workspace) {
                    await workspaceCatalog.refresh(model.groupIDs) { model.api($0) }
                    await model.refresh()
                }
            }
            .modifier(DeleteWorktreePrompt(target: $deletingWorktree, catalog: workspaceCatalog))
            .confirmClose($closingSession)
            .confirmDeleteSession($deletingSession)
            .nodeActionPrompts()
            .sheet(item: $creatingChild, onDismiss: {
                guard let child = createdWorktree else { return }
                createdWorktree = nil
                selectEmptyWorktree(child)
                startingWorktree = child
            }) { workspace in
                NewWorktreeSheet(group: workspace.creationGroup, workspace: workspace) { made in
                    creatingChild = nil
                    createdWorktree = workspace.createdWorkspace(made)
                    Task { await workspaceCatalog.refresh(model.groupIDs) { model.api($0) } }
                }
            }
            .sheet(item: $startingWorktree) { workspace in
                NewChatView(preset: workspace.preset) { session in
                    startingWorktree = nil
                    openFromList(session.key)
                }
            }
            .sheet(item: $startingProject) { project in
                NewChatView(projectFolder: project) { session in
                    startingProject = nil
                    openFromList(session.key)
                }
            }
            .sheet(item: $linkingSession) { s in
                TodoLinkAgentSheet(session: s)
            }
            .sheet(item: $answering) { SessionlessCardSheet(interaction: $0) }
            .sheet(item: $linkingSpace) { group in
                if let space = group.todoSpace {
                    TodoLinkAgentSheet(space: TodoItem.Space(machineID: group.machineID, space: space))
                }
            }
    }
}

/// Query and filter observation coordinator for `AgentsList`, replacing nested type-erased stages
/// with a concrete `ViewModifier`.
struct AgentsListObservationCoordinator: ViewModifier {
    @Environment(AppModel.self) private var model
    let listQuery: SessionListQuery
    let selectedHub: String?
    let hubFilter: String
    let matching: Set<SessionKey>
    let noted: [SessionKey: AgentListOrder.Held]
    let quick: AgentFilter
    let grouping: DevGrouping
    let queryEmpty: Bool
    let searching: Bool
    let query: String
    let showHiddenAgentIntroduced: Bool
    let directorySearchChoice: UIPlacementVisibility?
    let directoryFiltersChoice: UIPlacementVisibility?
    let feed: AgentsFeed
    let highlights: AgentHighlightsStore
    @Binding var paginationArmed: Bool
    @Binding var kept: Set<SessionKey>
    @Binding var machineFilter: String
    @Binding var queryText: String
    @Binding var isSearching: Bool
    @Binding var directorySearchRequested: Bool
    @Binding var storedHighlightsSelected: Bool
    let chooseAll: () -> Void
    let releaseSeenRows: () -> Void

    func body(content: Content) -> some View {
        queryObserved(queryTasks(content))
            .onChange(of: machineFilter) { _, _ in kept = []; releaseSeenRows() }
            .onChange(of: directorySearchChoice) { _, value in
                if value == .hidden { queryText = ""; isSearching = false; directorySearchRequested = false }
            }
            .onChange(of: directoryFiltersChoice) { _, value in
                if value == .hidden { chooseAll() }
            }
            .onChange(of: hubFilter) { _, _ in releaseSeenRows() }
            .onChange(of: model.agentsHighlightsEnabled) { was, now in
                if was && !now && model.assistantConfig != nil { storedHighlightsSelected = false }
            }
            .onChange(of: highlights.isUnsupported) { _, unsupported in
                if unsupported { storedHighlightsSelected = false }
            }
            .modifier(MachineFilterFollowsHub(hubFilter: hubFilter, machineFilter: $machineFilter))
    }

    private func queryTasks(_ content: Content) -> some View {
        content
            .task(id: listQuery) {
                paginationArmed = false
                if !query.isEmpty { try? await Task.sleep(for: .milliseconds(250)) }
                guard !Task.isCancelled else { return }
                await model.sessionLists.select(listQuery, hub: selectedHub, model: model)
            }
            .task(id: hubFilter) { await model.sessionLists.select(listQuery, hub: selectedHub, model: model) }
            .onChange(of: matching) { _, now in
                // Mark All as Seen lets its rows go while the hub acknowledges them one at a time (#22027).
                kept = AgentListProjection.keptAfterMatchingChange(kept, matching: now, batchSeenPending: model.batchSeenPending)
            }
            .onChange(of: showHiddenAgentIntroduced) { _, _ in if quick == .unread { kept = matching } }
            .onChange(of: model.hideAgentIntroducedUnreadGroups) { _, _ in if quick == .unread { kept = matching } }
    }

    private func queryObserved(_ content: some View) -> some View {
        content
            .onChange(of: noted, initial: true) { _, now in model.noteShownUnseen(now) }
            .onChange(of: queryEmpty, initial: true) { _, empty in feed.searching = !empty }
            .onChange(of: grouping, initial: true) { _, mode in feed.recent = mode == .recent }
            #if DEBUG && (os(iOS) || os(visionOS))
            .onChange(of: searching) { _, now in SearchTrace.shared.note("searching \(now)") }
            .onChange(of: query) { _, now in SearchTrace.shared.note("query '\(now)'") }
            #endif
    }
}

#if DEBUG || PERF_SIGNPOST
/// `probe.agents-list`: the rows as drawn (each follows its agent apart from the list), not the list's structure.
struct AgentsListProbe: View {
    let feed: AgentsFeed
    let sessions: [Session]
    let asks: [Interaction]
    let page: String?

    var body: some View {
        let drawn = feed.following ? sessions.map { feed.row($0).session } : sessions
        Color.clear.allowsHitTesting(false).screenProbe("agents-list", page: page, AgentsListShown(drawn, asks: asks))
    }
}

/// What the Agents list shows (`probe.agents-list`, docs/apple/ios-state.md「True」): each agent's state and last line, and
/// the questions it lists, to be checked against the hub's.
nonisolated struct AgentsListShown: Encodable, Equatable {
    var states: [String: String] = [:]
    var last: [String: String] = [:]
    var asks: [String] = []

    init() {}

    init(_ sessions: [Session], asks: [Interaction]) {
        for s in sessions {
            let k = s.machineID + "/" + s.sessionID
            states[k] = s.state.rawValue
            last[k] = s.lastText ?? ""
        }
        self.asks = asks.map(\.id).sorted()
    }
}
#endif

/// An explicit Agents-tab selection (`AppModel.agentsListReveal`), read in a view of its own: `ChatsView` only acts on it.
/// Read in the page's body, every choice of the Agents tab ran both tabs' pages again, the Persona conversation and each
/// of its messages with them (#10303).
struct AgentsRevealWatch: View {
    @Environment(AppModel.self) private var model
    let reveal: (Int) -> Void

    var body: some View {
        Color.clear
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            .onChange(of: model.agentsListReveal) { _, request in reveal(request) }
    }
}

/// The capsules (the BeautifulUI style): a plain list, every row on the page's edges (the grouped list's own top
/// padding left about 100 pt under the filter chips); otherwise the grouped list.
/// The Sidebar layout's bookkeeping on the Agents page (#6332): the Persona row is shaded while the page beside the
/// sidebar is the conversation itself, a place's while it is that place; the app's tab says which side is in front (a
/// relaunch goes back to an Agent's chat that was open, and the foot's Search starts on the Agents then, #4206).
struct UnifiedFront: ViewModifier {
    @Environment(AppModel.self) private var model
    let unified: UnifiedSidebar?
    let atRoot: Bool

    func body(content: Content) -> some View {
        if let unified {
            // The tab follows what is in front in the Sidebar layout; in the Separate layout's tabs the tab bar sets it.
            let follows = unified.part == .whole
            // What is shaded follows the page's root (`UnifiedSidebar.atRoot`, `shownPlace`, #8359).
            content
                .onChange(of: atRoot) { _, root in
                    if root, follows, model.selectedTab != .assistant { model.selectedTab = .assistant }
                }
                .onChange(of: model.visibleSession) { _, key in
                    // An Agent's chat in front (not one of Persona's): the tab is Agents'.
                    guard let key, model.session(key)?.assistant != true, !atRoot else { return }
                    if follows, model.selectedTab != .chats { model.selectedTab = .chats }
                }
        } else {
            content
        }
    }
}

/// The Agents' Needs You heading and rows in the Sidebar layout (#6332): whether any is on screen and which way they
/// went, for the foot's jump (`SidebarNeedsJump`). Nothing elsewhere.
struct NeedsAnchor: ViewModifier {
    let unified: UnifiedSidebar?

    func body(content: Content) -> some View {
        if let unified {
            content
                .onAppear { unified.needsAppeared() }
                .onDisappear { unified.needsGone() }
                .onGeometryChange(for: CGFloat.self) { $0.frame(in: .scrollView).minY } action: { unified.needsMoved($0) }
        } else {
            content
        }
    }
}

struct AgentsListStyle: ViewModifier {
    let capsules: Bool
    /// The shell's room over the list on a phone (`AgentsHeader.room`), not searching.
    var room = false
    /// A phone: the top is `AgentsHeader`'s.
    var ownsTop = false

    func body(content: Content) -> some View {
        if capsules { roomBar(content.listStyle(.plain)) } else { roomBar(content.listStyle(.insetGrouped)) }
    }

    /// The shell's bar is taller than the navigation bar under it: room over the list for the rest of it, as a bar of
    /// the list's own, so the list blurs under it as under the navigation bar. On the list itself (on a view around
    /// it, the blur did not come); a clear bar gets no blur either, so the page's own color, all but transparent.
    @ViewBuilder private func roomBar(_ list: some View) -> some View {
        list.safeAreaBarWhenSupported(edge: .top, spacing: 0) {
            if room { AgentsHeader.roomFill.frame(height: Theme.Shell.agentsRoom).allowsHitTesting(false).accessibilityHidden(true) }
        }
        // As under the system's drawer: a hard edge, there only once rows are under the bars (not the field folded
        // away under them, `AgentsHeader.rowsUnder`).
        .modifier(AgentsEdge(room: room, ownsTop: ownsTop))
    }
}

/// The list's edge under the bars on a phone (`AgentsListStyle.roomBar`).
struct AgentsEdge: ViewModifier {
    var room: Bool
    var ownsTop: Bool
    @Environment(AgentsHeader.self) private var header

    func body(content: Content) -> some View {
        if ownsTop {
            content
                #if os(iOS)
                .scrollEdgeEffectHardWhenSupported(room, for: .top)
                #endif
                .scrollEdgeEffectHiddenWhenSupported(!header.rowsUnder, for: .top)
        } else {
            content
        }
    }
}

/// The capsules' plain list over the grouped page's color (the color the grouped list had); otherwise the style's page.
struct AgentsListPage: ViewModifier {
    let capsules: Bool
    var workspaceSidebar = false
    /// The Sidebar layout's column, beside the page or in the phone's drawer: its one color behind the list whatever the
    /// style (`UnifiedSidebar.columnColor`, #4206).
    var column: Color? = nil

    func body(content: Content) -> some View {
        if workspaceSidebar { content.listStyle(.plain).scrollContentBackground(.hidden).background(column ?? Theme.WorkspaceSidebar.background) }
        else if capsules { content.scrollContentBackground(.hidden).background(column ?? Theme.groupedPage) }
        else if let column { content.scrollContentBackground(.hidden).background(column) }
        else { content.themedPage() }
    }
}


/// Where the list's top comes from. A phone: `AgentsHeader`, which follows the list's scroll, starts it folded and
/// folds it again when the page comes back to the front. Beside the split: the system's search drawer, folded by
/// `SearchCloseWatcher`.
struct AgentsTop: ViewModifier {
    var ownsTop: Bool
    let searchClose: SearchCloseWatcher
    var retainsQuery: Bool
    @Environment(AgentsHeader.self) private var header

    func body(content: Content) -> some View {
        if ownsTop {
            content
                .background { AgentsHeaderProbe(header: header) }
                .onChange(of: retainsQuery, initial: true) { wasRetained, retained in
                    header.retainsQuery = retained
                    // A retained drag never settles. Clearing it must finish the ordinary empty-field settle even when
                    // the finger already lifted and no further scroll-phase callback is coming.
                    if wasRetained, !retained, !header.floating { DispatchQueue.main.async { header.settle() } }
                }
                .onAppear { header.foldOnce() } // the search field starts folded away; a pull shows it
                // Back in front (its tab picked again, the shell's Agents): folded again too (#740). Not on the way
                // back from a chat, which keeps the list as it was: that changes the view's appearance, not the tab.
                .background { PageFrontWatcher(initial: false) { [header] active in if active { header.refold() } } }
                .onScrollGeometryChange(for: CGFloat.self) { $0.contentOffset.y + $0.contentInsets.top } action: { [header] _, y in
                    header.scrolled = y
                    let under = y > (header.compact ? 0 : AgentsHeader.band) + 0.5
                    if header.rowsUnder != under { header.rowsUnder = under }
                }
                // Where UIKit draws the list (its top inset, the navigation bar's), whenever its vertical band changes.
                // Quantized vertical top + height only so horizontal shell/drawer slides never trigger `measureListTop()`.
                .onGeometryChange(for: CGPoint.self) {
                    CGPoint(x: $0.size.height.rounded(), y: $0.frame(in: .global).minY.rounded()) // perf-ok: quantized vertical top/height only; invariant to horizontal slides
                } action: { [header] _ in
                    DispatchQueue.main.async { header.measureListTop() }
                }
        } else {
            system(content)
        }
    }

    @ViewBuilder private func system(_ content: Content) -> some View {
        content
            .background { SearchCloseProbe(watcher: searchClose) }
            .onAppear { searchClose.foldOnce() } // the search field starts folded away; a pull shows it
            // From a view of its own: reading `tabIsActive` here drew the whole list again each time the page came to
            // the front or went behind (the Mac keeps it in the window behind other sections, #390).
            .background { PageFrontWatcher(initial: false) { [searchClose] active in if active { searchClose.refold() } } }
    }
}

/// What the Agents list does when it goes out of sight or comes back, read apart from the list (docs/apple/performance.md
/// P5): the shell's other page in front, another tab, a page pushed over it. `AgentsList`'s body read the app's tab, the
/// strip's `moving` and the chat on screen for this, each of which changes on a switch between Assistant and Agents, and so
/// ran three or four times per switch, over every row (#5438). The list holds its feed while covered, the herdr and
/// worktree polls stop, the chats not open are no longer warmed (#10582), and a chat coming on screen closes the
/// workspace opened beside the list.
struct AgentsCoverWatch: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Environment(\.unifiedSidebar) private var unified
    @Environment(\.splitDetail) private var split
    let pushedOver: Bool
    let herdr: HerdrWatch
    let herdrKey: [String]
    let catalog: WorkspaceCatalog
    let catalogEnabled: Bool
    let covered: (Bool) -> Void
    let chatShown: () -> Void
    /// This list's place among the Agents lists in sight (`RuntimeSessionLists.listInSight`, #9487).
    @State private var sightID = UUID()

    /// The shell's slide between the pages shows the list again.
    private var isCovered: Bool {
        // The Sidebar layout's list is the sidebar, in sight beside whatever it opened (#6332); on a phone, while the
        // drawer is out.
        #if os(iOS)
        if let unified { return split?.drawer == true && !unified.drawer.isOut }
        #else
        if unified != nil { return false }
        #endif
        if pushedOver { return true }
        if model.selectedTab != .chats && shell?.pager.moving != true { return true }
        return false
    }

    /// Whether the Agents' chats not open are warmed for a tap in this list (`AgentSync.warmWhileInSight`, #10582): in
    /// sight, and beside the page not folded away (the iPad's column, which `isCovered` leaves to the list's own polls).
    private func warms(covered: Bool) -> Bool {
        #if os(iOS)
        if split?.listHidden == true && split?.drawer != true { return false }
        #endif
        return !covered
    }

    var body: some View {
        let isCovered = isCovered
        let warms = warms(covered: isCovered)
        Color.clear
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            // Whether each machine's herdr runs, and the worktrees, while the list is in sight.
            .modifier(HerdrPolling(watch: herdr, key: herdrKey, covered: isCovered))
            .modifier(WorkspaceCatalogPolling(catalog: catalog, enabled: catalogEnabled, covered: isCovered))
            // The chats a tap here opens are kept current while the list is in sight, its tab in front, the app active.
            .tabActiveTask(id: warms) { if warms { await AgentSync.shared.warmWhileInSight() } }
            .onChange(of: isCovered, initial: true) { _, now in
                covered(now)
                // Out of sight, the hub's lists read for hints once a window; in sight, as they come.
                model.sessionLists.listInSight(sightID, !now)
            }
            .onDisappear { model.sessionLists.listInSight(sightID, false) }
            .onChange(of: model.visibleSession) { _, key in if key != nil { chatShown() } }
    }
}

/// The system's search beside the split and on the Mac (in the window's toolbar there); a phone has its own
/// (`AgentsHeader`). The search field folds away as the list scrolls and comes back on a pull (2026-11-01 user
/// request: the always-shown field crowded the top).
struct AgentsSystemSearch: ViewModifier {
    var enabled: Bool
    @Binding var query: String
    @Binding var searching: Bool
    #if os(iOS)
    /// What the search reads (#7443): another scope than Full Text is a token in the field, as on a phone
    /// (`AgentsSearchField`); deleting it searches Full Text again.
    @StoredValue(AgentSearchScope.key) private var scope: AgentSearchScope = .all
    private var tokens: Binding<[AgentSearchScope]> {
        Binding(get: { scope == .all ? [] : [scope] }, set: { scope = $0.last ?? .all })
    }
    #endif

    func body(content: Content) -> some View {
        if enabled {
            #if os(iOS)
            content.pageSearchable(text: $query, tokens: tokens, isPresented: $searching,
                                   placement: .navigationBarDrawer(displayMode: .automatic),
                                   prompt: AgentsSearchPrompt.text(scope)) { s in
                Label(s.title, systemImage: s.symbol)
            }
            #else
            content.pageSearchable(text: $query, isPresented: $searching, placement: .navigationBarDrawer(displayMode: .automatic),
                                   prompt: AgentsSearchPrompt.text)
            #endif
        } else {
            content
        }
    }
}

enum AgentsSearchPrompt {
    static var text: String { String(localized: "Search spaces, tabs, sessions, content") }

    /// The field's prompt under a scope (#7443): Full Text's names all it reads; another scope is the token before it.
    static func text(_ scope: AgentSearchScope) -> String { scope == .all ? text : String(localized: "Search") }

    /// What the field searches, spoken (the field at rest is one element: its token is not read on its own).
    static func spoken(_ scope: AgentSearchScope) -> String {
        scope == .all ? text : String(localized: "Search in: \(scope.title)")
    }
}

/// A bar above a list in a stack (the split's sidebar column). Otherwise nothing: on a phone the bar is the list's
/// first row, so the folding search field leaves no gap above it.
/// `bar` is made only when it shows: on a phone it is not, and making it counted the agents again on every push.
struct TopBar<Bar: View>: ViewModifier {
    var abovePage: Bool
    @ViewBuilder var bar: () -> Bar

    func body(content: Content) -> some View {
        if abovePage {
            VStack(spacing: 0) {
                bar()
                content
            }
            .background(Theme.pageBackground)
        } else {
            content
        }
    }
}


/// Runs something once the system search has really closed. Closing it (`isPresented = false`) only starts the fold:
/// a push made while it still folds away is dropped by the navigation stack, which keeps the path it was given (the
/// chat in the path, the list on screen). A fixed wait from the tap was too short whenever the list took a while to
/// redraw for the closed search (SearchOpenTests, 2026-10-31).
@MainActor final class SearchCloseWatcher {
    fileprivate weak var view: UIView?

    func whenClosed(_ done: @escaping () -> Void) {
        let start = Date.now
        func check() {
            let busy = searchController.map { $0.isActive || $0.isBeingDismissed || $0.transitionCoordinator != nil } ?? false
            if !busy || Date.now.timeIntervalSince(start) > 2 {
                done()
            } else {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.03, execute: check)
            }
        }
        DispatchQueue.main.async(execute: check)
    }

    private var folded = false

    /// Starts the page with the search field folded away (2026-11-01 user request: it shows on a pull, like Mail).
    /// SwiftUI has no switch for that; the drawer (`.automatic`) folds once the list is scrolled by its height, so
    /// the list is moved down by the search bar's height once, while it still sits at its very top. Tried again
    /// for a moment until the list and the bar have been laid out; never again after (coming back from a chat
    /// keeps where the list was).
    func foldOnce() {
        guard !folded else { return }
        var tries = 0
        func attempt() {
            tries += 1
            guard !folded else { return }
            if let sc = searchController, !sc.isActive, let list = listScrollView,
               list.contentSize.height > 0, sc.searchBar.bounds.height > 0 {
                let bar = sc.searchBar.bounds.height
                // A list shorter than the screen cannot scroll, and the drawer only folds on a scroll (checked on a
                // device with three sessions: it sprang back open): give it just enough room at the end to scroll by
                // the bar's height; nothing when the list is long enough.
                let room = list.bounds.height - list.adjustedContentInset.top - list.adjustedContentInset.bottom
                let short = room + bar - list.contentSize.height
                if short > 0 { list.contentInset.bottom += short }
                let top = -list.adjustedContentInset.top
                if abs(list.contentOffset.y - top) < 1 {
                    // x kept as it is: the list's side margins live in its content offset.
                    list.setContentOffset(CGPoint(x: list.contentOffset.x, y: top + bar), animated: false)
                    settleInitialFold(list, search: sc, initialInset: -top, requestedOffset: top + bar, barHeight: bar)
                }
                folded = true
                return
            }
            if tries < 20 {
                DispatchQueue.main.asyncAfter(deadline: .now() + .milliseconds(50), execute: attempt)
            }
        }
        DispatchQueue.main.async(execute: attempt)
    }

    /// UIKit shrinks the navigation inset after the drawer folds, and can add that same delta to the offset we
    /// just set (-168 -> -116 -> -64 on iOS 27). That scrolls the first row under the navigation buttons. Once the
    /// inset settles, align the first row with its new top, only if UIKit made that exact extra adjustment and no
    /// user scroll or search has taken over. Other UIKit versions that keep the requested offset need no correction.
    private func settleInitialFold(_ list: UIScrollView, search: UISearchController, initialInset: CGFloat,
                                   requestedOffset: CGFloat, barHeight: CGFloat, attempts: Int = 20) {
        guard !search.isActive, !list.isTracking, !list.isDragging, !list.isDecelerating else { return }
        let inset = list.adjustedContentInset.top
        if initialInset - inset >= barHeight - 1 {
            let adjustedOffset = requestedOffset + initialInset - inset
            if abs(list.contentOffset.y - adjustedOffset) < 1 {
                list.setContentOffset(CGPoint(x: list.contentOffset.x, y: -inset), animated: false)
                return
            }
        }
        // Inset and offset changes can arrive on separate layout turns; keep the same bounded, exact-match check.
        if attempts > 0 {
            DispatchQueue.main.asyncAfter(deadline: .now() + .milliseconds(50)) {
                self.settleInitialFold(list, search: search, initialInset: initialInset,
                                       requestedOffset: requestedOffset, barHeight: barHeight, attempts: attempts - 1)
            }
        }
    }

    private weak var foundList: UIScrollView?

    /// The page came back to the front: it starts with the search folded away again, as on its first appearance, when
    /// the list still sits at its very top with the field out and not in use (#740). Scrolled down, or searching,
    /// nothing moves. A short list's added bottom room is counted in its inset already, so none is added twice.
    func refold() {
        folded = false
        foldOnce()
    }

    /// The list's scroll view: the largest collection view in the page the probe is in (List is one). Kept once found
    /// while it is in a window (`ReaderAnchor` asks on every push).
    var listScrollView: UIScrollView? {
        if let l = foundList, l.window != nil { return l }
        foundList = findListScrollView
        return foundList
    }

    private var findListScrollView: UIScrollView? {
        var r: UIResponder? = view
        while let next = r?.next {
            if let vc = next as? UIViewController {
                return Self.largestScrollView(in: vc.view)
            }
            r = next
        }
        return nil
    }

    private static func largestScrollView(in root: UIView?) -> UIScrollView? {
        guard let root else { return nil }
        var best: UIScrollView?
        var stack = [root]
        while let v = stack.popLast() {
            if let c = v as? UICollectionView, !c.isHidden,
               c.bounds.height > (best?.bounds.height ?? 0) { best = c }
            stack.append(contentsOf: v.subviews)
        }
        return best
    }

    /// The search controller SwiftUI put on the navigation item of the page the list is in.
    private var searchController: UISearchController? {
        var r: UIResponder? = view
        while let next = r?.next {
            if let vc = next as? UIViewController {
                var c: UIViewController? = vc
                while let v = c {
                    if let sc = v.navigationItem.searchController { return sc }
                    c = v.parent
                }
                return vc.navigationController?.topViewController?.navigationItem.searchController
            }
            r = next
        }
        return nil
    }
}

/// Runs something once the navigation stack the probe is in has stopped moving: no push or pop on its way, no back
/// swipe under the finger or still settling after it was let go. A path set meanwhile was taken by SwiftUI and lost by
/// the stack (#1941). Still now: at once (a launch, a notification tapped on the list), so nothing waits a turn.
@MainActor final class StackStillWatcher {
    fileprivate weak var view: UIView?
    private static let log = Logger(subsystem: "persona", category: "stack")

    func whenStill(_ done: @escaping () -> Void) {
        let start = Date.now
        func check() {
            if navigation?.transitionCoordinator == nil || Date.now.timeIntervalSince(start) > 2 {
                let waited = Int(Date.now.timeIntervalSince(start) * 1000)
                if waited > 0 { Self.log.notice("an open waited \(waited) ms for the stack (found: \(self.navigation != nil))") }
                done()
            } else {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.03, execute: check)
            }
        }
        check()
    }

    /// The stack the list is the root of: the navigation controller of the first view controller up from the probe.
    private var navigation: UINavigationController? {
        var r: UIResponder? = view
        while let next = r?.next {
            if let vc = next as? UIViewController { return vc.navigationController }
            r = next
        }
        return nil
    }
}

/// The Agents list's place while a launch opens a chat over it (#8467): nothing drawn. The list comes in as soon as it
/// could be seen: the root back in the window (a back swipe starting, ‹ tapped: before the pop's first frame), or the
/// path empty with no chat on its way (`ChatsView.listWaits`).
struct AgentsListPending: View {
    let build: () -> Void

    var body: some View {
        Color.clear.background { WindowEntryProbe(entered: build) }
    }
}

/// Calls `entered` when its view goes into a window again after its first time: a stack's root page is taken out of
/// the window under what is pushed over it and put back as a pop or a back swipe starts.
struct WindowEntryProbe: UIViewRepresentable {
    let entered: () -> Void

    final class Probe: UIView {
        var entered: () -> Void = {}
        private var entries = 0
        override func didMoveToWindow() {
            super.didMoveToWindow()
            guard window != nil else { return }
            entries += 1
            if entries > 1 { entered() }
        }
    }

    func makeUIView(context: Context) -> Probe {
        let v = Probe()
        v.isUserInteractionEnabled = false
        v.entered = entered
        return v
    }

    func updateUIView(_ uiView: Probe, context: Context) { uiView.entered = entered }
}

/// Where `StackStillWatcher` finds the stack from.
struct StackStillProbe: UIViewRepresentable {
    let watcher: StackStillWatcher

    func makeUIView(context: Context) -> UIView {
        let v = UIView()
        v.isUserInteractionEnabled = false
        watcher.view = v
        return v
    }

    func updateUIView(_ uiView: UIView, context: Context) { watcher.view = uiView }
}

/// Where `SearchCloseWatcher` finds the page's search controller from.
struct SearchCloseProbe: UIViewRepresentable {
    let watcher: SearchCloseWatcher

    func makeUIView(context: Context) -> UIView {
        let v = UIView()
        v.isUserInteractionEnabled = false
        watcher.view = v
        return v
    }

    func updateUIView(_ uiView: UIView, context: Context) { watcher.view = uiView }
}


#if os(iOS)
/// The Separate layout's tabs at regular width (#8596): the system's tab bar floats across the top, and the split already
/// makes its room in its columns (64 pt on an iPad). The tab's own top safe area held that room a second time for a tab
/// first shown after a switch, until UIKit let it go: it did for the Persona tab within a moment, never for the Agents
/// tab, whose column head sat 64 pt lower. This takes the part of the tab's top safe area beyond the window root's own
/// (the status bar's, and the room the return-to-call bar takes there, #9290) back off the tab's hosting controller, so
/// the room is made once, by the split, on both tabs; where UIKit let it go already there is nothing to take off.
struct TabBarRoomOnce: UIViewRepresentable {
    func makeUIView(context: Context) -> Reader {
        let v = Reader()
        v.isUserInteractionEnabled = false
        return v
    }

    func updateUIView(_ v: Reader, context: Context) { v.apply() }

    static func dismantleUIView(_ v: Reader, coordinator: ()) { v.release() }

    final class Reader: UIView {
        /// The tab's hosting controller this took room off, to give it back when the split goes.
        private weak var tab: UIViewController?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            apply()
        }

        override func safeAreaInsetsDidChange() {
            super.safeAreaInsetsDidChange()
            apply()
        }

        override func layoutSubviews() {
            super.layoutSubviews()
            apply()
        }

        func apply() {
            guard let window, let split = sequence(first: self as UIResponder, next: { $0.next })
                .compactMap({ $0 as? UISplitViewController }).first,
                  let tab = split.parent, tab.parent is UITabBarController else { return }
            self.tab = tab
            // The top the tab's controller is given before this one's own change, against the window root's top: the
            // window's own, and the call bar's room the root adds (`CallBarRoom`), which every page keeps.
            let given = tab.view.safeAreaInsets.top - tab.additionalSafeAreaInsets.top
            let rootTop = window.safeAreaInsets.top + (window.rootViewController?.additionalSafeAreaInsets.top ?? 0)
            let extra = TabBarExtraRoom.extra(given: given, rootTop: rootTop)
            if abs(tab.additionalSafeAreaInsets.top + extra) > 0.5 { tab.additionalSafeAreaInsets.top = -extra }
        }

        func release() {
            if let tab, tab.additionalSafeAreaInsets.top != 0 { tab.additionalSafeAreaInsets.top = 0 }
        }
    }
}

/// The tab bar's second room (`TabBarRoomOnce`): what a tab's controller is given at the top beyond the window root's
/// top (the status bar, and the return-to-call bar's room the root adds: never taken back, #9290).
nonisolated enum TabBarExtraRoom {
    static func extra(given: CGFloat, rootTop: CGFloat) -> CGFloat { max(0, given - rootTop) }
}
#endif
