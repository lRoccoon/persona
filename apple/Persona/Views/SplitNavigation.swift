import OSLog
import SwiftUI

/// A list and the pages it opens (Agents, Inbox, Settings), laid out for the width there is (docs/apple/ios.md「iPhone Duo」).
///
/// Compact width — every iPhone, and iPhone Duo closed — is one stack with the list at its root, exactly as before.
/// Regular width — iPhone Duo open — keeps the list as a sidebar column and opens its pages in the detail column,
/// the way Mail shows a list and a message side by side; the split view also keeps its columns clear of the fold
/// when the device is partly folded. Both share `path`, so folding or unfolding keeps the page that was open.
///
/// In the split, the list opens a page as the detail column's first page, `path = NavigationPath([value])` (in the single
/// stack that is the same as appending); on iOS its column has `splitOpen` for that. A `NavigationLink(value:)` in the
/// list column shows its page by the split's own selection instead, outside `path`: `path` stays empty, and nothing that
/// page pushes opens (#12035).
struct SplitNavigation<Sidebar: View, Empty: View, Destinations: ViewModifier>: View {
    @Environment(\.horizontalSizeClass) private var widthClass
    /// Whether the list column shows (its button in the toolbar closes it).
    @State private var columns = SplitColumns.shown
    /// What the split hands the pages under it, the same objects for its life (#10303): `SplitShowList`.
    @State private var showList = SplitShowList()
    @State private var pusher = SplitPush()
    #if os(iOS)
    /// What the split hands its list column (`splitOpen`), the same object for its life, as `showList`.
    @State private var opener = SplitOpen()
    #endif
    @Binding var path: NavigationPath
    /// iOS: whether the list column is shown, remembered under this key (`SplitListMemory`), and slid by a finger
    /// (`SplitColumnControl`); nil: nothing kept, no slide.
    var listKey: String? = nil
    /// The pages the list opens (`navigationDestination`s), registered in both layouts.
    var destinations: Destinations
    /// The list column's own color, for the strip over it on the iPad (`SidebarTopFill`) and behind the phone's drawer;
    /// nil, the system sidebar's.
    var columnColor: Color? = nil
    /// The Sidebar layout's page (#8359): `empty` draws the root the sidebar picked, and the path holds only what is
    /// opened inside it. Its first page is the root itself (`firstPage`), and a pushed page always has Back.
    var rootsSwap = false
    /// The root the sidebar picked (`rootsSwap`): a new one, as a new path, slides a list laid over the page away.
    var selection: AnyHashable? = nil
    /// When true (Settings), keep the sidebar category list open on portrait overlay if `path` is empty instead of
    /// immediately collapsing to an empty detail placeholder.
    var keepSidebarOpenWhenEmpty = false
    #if os(iOS)
    /// The Sidebar layout on a phone's width (#6332): the list in this drawer, the pages one stack whose root is `empty`
    /// (`drawerLayout`); nil, the list at the stack's root as before. Set around this split only (`splitDrawer`): it is
    /// cleared for what is inside, so a split in a page or a sheet keeps its own layout.
    @Environment(\.splitDrawer) private var drawer
    /// Sidebar layout's shared state: powers the expanded collapsed leading icon rail (`DuoLeadingIconRail`) and lets
    /// `SplitNavigation` observe `unified.root` directly for overlay dismissal.
    @Environment(\.unifiedSidebar) private var unified
    #endif
    @ViewBuilder var sidebar: Sidebar
    /// The detail column before anything is open.
    @ViewBuilder var empty: Empty
    #if os(iOS)
    /// The list column lies over the page instead of beside it: where the page beside it would be narrower than
    /// `Theme.Size.splitPageMin` (the open iPhone Duo and an iPad mini, upright). Set from the split's width
    /// (`SplitListMemory`); nil before it is laid out.
    @State private var overlays: Bool?
    /// The list column as UIKit has it (`SplitColumnControl`): a finger moving it, the split's size as a turn lays it out.
    @State private var columnState = SplitColumnState()
    /// User-adjusted sidebar width persisted per `listKey` (nil = default `Theme.Size.sidebarPhone` / `Theme.Size.sidebar`).
    @State private var customSidebarWidth: CGFloat? = nil
    /// The system's bars down the side (the open iPhone Duo on its side) beside the Sidebar layout's column: nothing is
    /// above the columns there (`topPad`, #4853).
    @Environment(\.splitSideBars) private var sideBars
    /// Which horizontal edge carries the system's vertical side column on unfolded iPhone Duo landscape; nil elsewhere.
    @Environment(\.splitSideBarEdge) private var sideBarEdge
    /// Device-local opt-in preference (off by default) for moving New Chat / Search / Settings to `DuoTrailingActionRail`.
    @StoredValue(DuoTrailingActionRailPrefs.enabledKey) private var duoTrailingActionRailEnabled = DuoTrailingActionRailPrefs.enabledByDefault
    /// Each column's settled top safe-area padding under side bars, computed from `SplitColumnState.topPad` (quantized,
    /// echo-guarded, and latched across interactive navigation transitions so `_UINavigationParallaxTransition` never
    /// triggers a safe-area feedback loop, #12777).
    @State private var listPad: CGFloat = Theme.Space.l
    @State private var pagePad: CGFloat = Theme.Space.l
    /// Window bottom safe-area inset measured under side bars on unfolded iPhone Duo landscape, shared across both
    /// split columns so the left sidebar footer and right chat composer align on one crisp bottom baseline.
    @State private var windowSafeBottom: CGFloat = 0
    #else
    /// No system bars down the side off iOS (#9310): visionOS's split passes `SplitDetail` none, as the Mac's does.
    private var sideBars: Bool { false }
    #endif

    init(path: Binding<NavigationPath>, listKey: String? = nil, destinations: Destinations, columnColor: Color? = nil,
         rootsSwap: Bool = false, selection: AnyHashable? = nil, keepSidebarOpenWhenEmpty: Bool = false,
         @ViewBuilder sidebar: () -> Sidebar, @ViewBuilder empty: () -> Empty) {
        _path = path
        self.listKey = listKey
        self.destinations = destinations
        self.columnColor = columnColor
        self.rootsSwap = rootsSwap
        self.selection = selection
        self.keepSidebarOpenWhenEmpty = keepSidebarOpenWhenEmpty
        self.sidebar = sidebar()
        self.empty = empty()
        #if os(iOS)
        // A list closed last time starts closed (#2624). Closed only once it appeared, the split put it back out as it
        // first laid itself out, and the list came back on every launch.
        let startsClosed = keepSidebarOpenWhenEmpty && path.wrappedValue.isEmpty
            ? false
            : SplitListMemory.startsClosed(listKey)
        _columns = State(initialValue: startsClosed ? .detailOnly : SplitColumns.shown)
        _customSidebarWidth = State(initialValue: SplitListMemory.savedWidth(listKey))
        #endif
    }

    /// The page in front is the first one: nothing under it to go back to. With roots (#8359) that is the root alone;
    /// otherwise the first page the list opened, beside it.
    private var firstPage: Bool { rootsSwap ? path.isEmpty : path.count <= 1 }

    var body: some View {
        layout.environment(\.splitPush, pusher.set { [path = $path] value in path.wrappedValue.append(value) })
        #if os(iOS)
            .environment(\.splitDrawer, nil)
            .environment(\.splitSideBars, false)
            .environment(\.splitSideBarEdge, nil)
            .environment(\.duoTrailingActionRailShown, false)
            // Set again on this split's own list column (`layout`); a split inside keeps its own.
            .environment(\.splitOpen, nil)
        #endif
    }

    @ViewBuilder private var layout: some View {
        if widthClass == .regular {
            #if os(iOS)
            let leadingRail = rootsSwap && columns == .detailOnly && unified != nil && unified?.part == .whole
            let trailingActionRailEdge = DuoTrailingActionRailLayout.edge(
                isEnabled: duoTrailingActionRailEnabled,
                isPhone: UIDevice.current.userInterfaceIdiom == .phone,
                isRegularWidth: true,
                sideBarEdge: sideBarEdge,
                rootsSwap: rootsSwap,
                sidebarPart: unified?.part
            )
            #endif
            HStack(spacing: Theme.Space.flush) {
                #if os(iOS)
                // Place `DuoLeadingIconRail` outside `NavigationSplitView` so UIKit's navigation bars, `.searchable`,
                // and segmented controls stay strictly inside `x >= 56 pt` and the rail icons have 0 pt Y-jitter
                // across all pages (P0-4).
                if leadingRail, let unified {
                    DuoLeadingIconRail(state: unified) {
                        setSidebarVisible(true)
                    }
                }
                #endif
                NavigationSplitView(columnVisibility: $columns) {
                    // No stack of its own: a value link in the sidebar column replaces the detail column's stack. A sidebar
                    // stack that refused its pushes (a path binding that always read empty) first slid the list away, then
                    // back: the sidebar folded and unfolded on every tap.
                    sidebar
                        #if os(iOS)
                        // The list opens its pages through `path` (#12035). Set on the list only, below where the
                        // destinations are registered: the pages they build take the environment from there, without it.
                        .environment(\.splitOpen, opener.set { [path = $path] value in
                            var opened = NavigationPath()
                            opened.append(value)
                            path.wrappedValue = opened
                        })
                        #endif
                        .modifier(destinations)
                        #if os(iOS)
                        // Roots (#8603): the column has its own fold button and each root its own sidebar button
                        // (`ListButtonItem`; an Agent's chat its header's, or under side bars its side column's first item);
                        // the system's toggle was not drawn again after a root's drill-down was popped. Under side bars (the
                        // Duo on its side) too (#11636): there it was missing after a pop as well, and on an Agent's chat,
                        // which removes the bar's title row the toggle is drawn in, always.
                        .toolbar(removing: rootsSwap ? .sidebarToggle : nil)
                        .safeAreaPadding(.top, sideBars ? listPad : 0)
                        .background { readsSafeTop { recordListSafeTop($0) } }
                        #endif
                        // Last, on the column's root: under the top margin's padding the column's width no longer reached
                        // the split (on the Duo on its side).
                        #if os(iOS)
                        .overlay {
                            #if DEBUG
                            if UserDefaults.standard.pref(.debugShowSidebarCollapseOverlay) {
                                SidebarCollapsePreviewOverlay()
                            }
                            #endif
                        }
                        .modifier(SidebarWidth(customWidth: customSidebarWidth))
                        #else
                        .modifier(SidebarWidth())
                        #endif
                } detail: {
                    #if os(iOS)
                    NavigationStack(path: $path) {
                        empty.modifier(destinations)
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .overlay(alignment: .leading) {
                        if listKey != nil, columns != .detailOnly, overlays != true {
                            SidebarDividerHandle()
                        }
                    }
                    .safeAreaPadding(.top, sideBars ? pagePad : 0)
                    .background { readsSafeTop { recordPageSafeTop($0) } }
                    .background { columnControl }
                    .modifier(SplitPageMin())
                    #else
                    NavigationStack(path: $path) {
                        empty.modifier(destinations)
                    }
                    #endif
                }
                .navigationSplitViewStyle(.balanced)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
            #if DEBUG
            // The perf UI tests' cue (`FrameProbe.toggleSidebar`): the Sidebar layout's column folded or brought back as
            // its buttons do it. Reads `$columns` dynamically so repeated toggles always see the live visibility.
            .onAppear {
                guard listKey == "sidebar.list" else { return }
                let binding = $columns
                let state = columnState
                let hasRail = rootsSwap && unified != nil && unified?.part == .whole
                FrameProbe.sidebarToggle = {
                    Self.applySidebarVisibility(
                        show: binding.wrappedValue == .detailOnly,
                        columns: binding,
                        columnState: state,
                        hasLeadingRail: hasRail
                    )
                }
            }
            #endif
            .modifier(SidebarTopFill(shown: columns != .detailOnly, color: columnColor))
            #if os(iOS)
            .modifier(SplitListMemory(columns: $columns, key: listKey, overlays: $overlays, state: columnState,
                                      keepOpenWhenEmpty: keepSidebarOpenWhenEmpty && path.isEmpty))
            #endif
            // On the whole split, not the detail stack: its pages are built from the destinations the sidebar
            // registered, in the sidebar's environment.
            .environment(\.splitDetail, SplitDetail(isFirstPage: firstPage, listHidden: columns == .detailOnly,
                                                     sideBars: sideBars, roots: rootsSwap))
            .environment(\.splitShowList, showList.set(show: {
                setSidebarVisible(true)
            }, hide: {
                setSidebarVisible(false)
            }, hideOverlay: hideOverlay))
            #if os(iOS)
            .environment(\.duoRegularWindow, true)
            .environment(\.leadingIconRailShown, leadingRail)
            .environment(\.duoTrailingActionRailShown, trailingActionRailEdge != nil)
            .environment(\.duoExpandedSafeBottom, DuoExpandedBottomLayout.isActive(
                isPhone: UIDevice.current.userInterfaceIdiom == .phone,
                isRegularWidth: true,
                sideBars: sideBars
            ) ? windowSafeBottom : nil)
            .overlay {
                if let edge = trailingActionRailEdge, let unified {
                    DuoTrailingActionRail(
                        edge: edge,
                        state: unified,
                        bottomClearance: DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: windowSafeBottom)
                    )
                }
            }
            .background { readsSafeBottom { if abs(windowSafeBottom - $0) >= 1 { windowSafeBottom = $0 } } }
            .background {
                if rootsSwap, let unified {
                    SplitKeyboardShortcuts(
                        unified: unified,
                        isSidebarHidden: columns == .detailOnly,
                        toggleSidebar: {
                            setSidebarVisible(columns == .detailOnly)
                        }
                    )
                }
            }
            // A pick that changes the page (an Agent, a place): a list laid over the page goes (#4852).
            .onChange(of: path) { hideOverlay() }
            // A new root the sidebar picked, with no path to change (#8359): observe `unified?.root` directly so
            // overlay dismissal never lags behind a drawer/sidebar pick.
            .onChange(of: rootsSwap ? unified?.root : nil) { hideOverlay() }
            .onChange(of: selection) { hideOverlay() }
            // On portrait overlay regular widths (unfolded Duo portrait 669 pt & iPad mini portrait 756 pt), default
            // to collapsed `DuoLeadingIconRail` (56 pt) so the page & `DuoMasterDetail` are immediately unobstructed.
            .onChange(of: overlays) { old, now in
                guard old == nil, now == true, rootsSwap else { return }
                var t = Transaction()
                t.disablesAnimations = true
                withTransaction(t) {
                    #if DEBUG
                    if UserDefaults.standard.pref(.debugOpenSidebar) {
                        columns = SplitColumns.shown
                        return
                    }
                    #endif
                    if columns != .detailOnly {
                        columns = .detailOnly
                    }
                }
            }
            .onChange(of: sideBars) { _, on in
                if !on {
                    columnState.topPad.reset()
                    if listPad != Theme.Space.l { listPad = Theme.Space.l }
                    if pagePad != Theme.Space.l { pagePad = Theme.Space.l }
                }
            }
            #endif
        } else {
            #if os(iOS)
            if let drawer {
                drawerLayout(drawer)
            } else {
                NavigationStack(path: $path) {
                    sidebar.modifier(destinations)
                }
            }
            #else
            NavigationStack(path: $path) {
                sidebar.modifier(destinations)
            }
            #endif
        }
    }

    /// Unified sidebar visibility toggle: uses `SplitColumnState.animateToggle` when paired with `DuoLeadingIconRail`
    /// so `NavigationSplitView` and the rail commit in a single layout pass under one smooth GPU spring.
    private func setSidebarVisible(_ show: Bool) {
        #if os(iOS)
        let hasLeadingRail = rootsSwap && unified != nil && unified?.part == .whole
        Self.applySidebarVisibility(
            show: show,
            columns: $columns,
            columnState: columnState,
            hasLeadingRail: hasLeadingRail
        )
        #else
        let target: NavigationSplitViewVisibility = show ? SplitColumns.shown : .detailOnly
        guard columns != target else { return }
        withAnimation(Theme.Motion.layout) { columns = target }
        #endif
    }

    #if os(iOS)
    private static func applySidebarVisibility(
        show: Bool,
        columns: Binding<NavigationSplitViewVisibility>,
        columnState: SplitColumnState,
        hasLeadingRail: Bool
    ) {
        let target: NavigationSplitViewVisibility = show ? SplitColumns.shown : .detailOnly
        guard columns.wrappedValue != target else { return }
        if SplitColumnState.shouldUseCoordinatedToggle(
            hasLeadingRail: hasLeadingRail,
            reduceMotion: UIAccessibility.isReduceMotionEnabled,
            hasSplit: columnState.split?.view.window != nil
        ) {
            columnState.animateToggle(toShow: show, railWidth: Theme.Shell.tabBarItemWidth) {
                columns.wrappedValue = target
            }
            return
        }
        withAnimation(Theme.Motion.layout) {
            columns.wrappedValue = target
        }
    }
    #endif

    /// A pick in a list laid over the page (the open Duo upright, an iPad mini upright) changed what the page shows: the list
    /// slides away, as the system's sidebar does on an iPad in portrait (#4852). Beside the page it stays; a filter or a
    /// grouping, which changes no page, leaves it too.
    private func hideOverlay() {
        #if os(iOS)
        guard overlays == true, columns != .detailOnly else { return }
        setSidebarVisible(false)
        #endif
    }

    #if os(iOS)
    /// Records the sidebar column's measured top safe area through the quantized, echo-guarded, transition-latched
    /// `SplitTopPadState` (#4853, #12777), publishing to `@State` only when the resulting padding changes.
    private func recordListSafeTop(_ raw: CGFloat) {
        let transitioning = columnState.detailTransitioning
        let now = ProcessInfo.processInfo.systemUptime
        if columnState.topPad.updateList(raw, transitioning: transitioning, now: now) {
            publishTopPads()
        } else if transitioning {
            columnState.whenDetailSettled { flushPendingTopPads() }
        }
    }

    /// Records the detail column's measured top safe area through `SplitTopPadState`, latching during interactive
    /// navigation transitions so `.safeAreaPadding(.top, ...)` never mutates mid-swipe (#12777).
    private func recordPageSafeTop(_ raw: CGFloat) {
        let transitioning = columnState.detailTransitioning
        let now = ProcessInfo.processInfo.systemUptime
        if columnState.topPad.updatePage(raw, transitioning: transitioning, now: now) {
            publishTopPads()
        } else if transitioning {
            columnState.whenDetailSettled { flushPendingTopPads() }
        }
    }

    private func flushPendingTopPads() {
        guard sideBars, !columnState.detailTransitioning else { return }
        if columnState.topPad.flushPending(now: ProcessInfo.processInfo.systemUptime) {
            publishTopPads()
        }
    }

    private func publishTopPads() {
        let nextList = columnState.topPad.listPad(sideBars: sideBars, minimum: Theme.Space.l)
        let nextPage = columnState.topPad.pagePad(sideBars: sideBars, minimum: Theme.Space.l)
        if abs(listPad - nextList) >= LayoutEchoGuard.tolerance { listPad = nextList }
        if abs(pagePad - nextPage) >= LayoutEchoGuard.tolerance { pagePad = nextPage }
    }

    /// A column's own top safe area, for `topPad`: read under side bars only, by a clear view behind the column, which comes
    /// and goes with them while the column's content stays as it is. Read on the column itself everywhere, the column was
    /// laid out once more as it went and as it came, its list's rows too: about 40 ms of main thread in an extra frame at
    /// each fold's end and show's start on the iPad (#4206).
    @ViewBuilder private func readsSafeTop(_ read: @escaping (CGFloat) -> Void) -> some View {
        if sideBars {
            Color.clear.onGeometryChange(for: CGFloat.self, of: { $0.safeAreaInsets.top.rounded() }, action: read)
        }
    }

    @ViewBuilder private func readsSafeBottom(_ read: @escaping (CGFloat) -> Void) -> some View {
        if sideBars && UIDevice.current.userInterfaceIdiom == .phone {
            Color.clear.onGeometryChange(for: CGFloat.self, of: { $0.safeAreaInsets.bottom.rounded() }, action: read)
        }
    }

    /// The list column's control from UIKit (`SplitColumnControl`): slid by a finger where the list's shown state is kept
    /// (`listKey`). In the detail column, which is there while the list is away.
    private var columnControl: some View {
        let hasRail = rootsSwap && unified != nil && unified?.part == .whole
        return SplitColumnControl(
            drags: listKey != nil,
            hasLeadingRail: hasRail,
            railWidth: Theme.Shell.tabBarItemWidth,
            state: columnState,
            onWidthChange: { width in
                var t = Transaction()
                t.disablesAnimations = true
                withTransaction(t) { customSidebarWidth = width }
                SplitListMemory.keepWidth(listKey, width: width)
            }
        ) { shown in
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { columns = shown ? SplitColumns.shown : .detailOnly }
            SplitListMemory.keep(listKey, shown: shown, state: columnState)
        }
    }

    /// The Sidebar layout on a phone (#6332): the list in the drawer that slides in from the left, the pages one stack
    /// whose root is `empty` (the Persona conversation). What the list opens is that stack's first page, as beside an
    /// iPad's column, with the drawer's button where its back would be (`SplitDetail.drawer`), and a drag to the right on
    /// it opens the drawer as on the conversation (`AssistantDrawerLayout.firstPages`). Behind the drawer, the column's
    /// color (the Agents list's own page color without one): its head and foot and the list are one surface, in dark mode too.
    private func drawerLayout(_ drawer: AssistantDrawer) -> some View {
        // With roots (#8359) the drawer's drag works at the root, and a pushed page's back swipe has the first page too.
        AssistantDrawerLayout(drawer: drawer, enabled: firstPage, backdrop: columnColor ?? Theme.groupedPage, firstPages: !rootsSwap, sidebar: { sidebar }, page:
            NavigationStack(path: $path) { empty.modifier(destinations) })
            .environment(\.splitDetail, SplitDetail(isFirstPage: firstPage, listHidden: true, drawer: true))
            .environment(\.splitShowList, showList.set(show: { drawer.open() }))
    }
    #endif
}

/// Keeps `SplitNavigation`'s under-side-bars top safe-area padding from oscillating during layout passes or
/// interactive back-swipe transitions (#12777, performance.md P7).
///
/// Three defenses work together:
/// 1. Sub-pixel quantization: raw `safeAreaInsets.top` values are clamped to `>= 0`, rounded to whole points, and
///    ignored when within `LayoutEchoGuard.tolerance` (0.5 pt) of the settled value.
/// 2. Transition latching: while the detail `UINavigationController` has an active `transitionCoordinator` (e.g. an
///    interactive pop under `_UINavigationParallaxTransition`), incoming measurements are buffered as pending and never
///    written back into `.safeAreaPadding(.top, ...)` until the transition completes.
/// 3. Echo guard: any rapid `A -> B -> A` bounce within `LayoutEchoGuard.window` (0.5 s) is refused so layout cannot
///    loop even outside a tracked UIKit transition.
nonisolated struct SplitTopPadState: Sendable {
    private(set) var listSafeTop: CGFloat = 0
    private(set) var pageSafeTop: CGFloat = 0
    private var listGuard: LayoutEchoGuard
    private var pageGuard: LayoutEchoGuard
    private(set) var pendingList: CGFloat?
    private(set) var pendingPage: CGFloat?

    init() {
        var list = LayoutEchoGuard()
        var page = LayoutEchoGuard()
        _ = list.accepts(0, now: -.infinity)
        _ = page.accepts(0, now: -.infinity)
        self.listGuard = list
        self.pageGuard = page
    }

    /// Top padding for a column whose own safe area top is `own`, keeping both columns aligned at `max(minimum, listSafeTop)`.
    static func pad(sideBars: Bool, listSafeTop: CGFloat, own: CGFloat, minimum: CGFloat) -> CGFloat {
        guard sideBars else { return 0 }
        return max(0, max(minimum, listSafeTop) - own)
    }

    func listPad(sideBars: Bool, minimum: CGFloat) -> CGFloat {
        Self.pad(sideBars: sideBars, listSafeTop: listSafeTop, own: listSafeTop, minimum: minimum)
    }

    func pagePad(sideBars: Bool, minimum: CGFloat) -> CGFloat {
        Self.pad(sideBars: sideBars, listSafeTop: listSafeTop, own: pageSafeTop, minimum: minimum)
    }

    private static func quantize(_ raw: CGFloat) -> CGFloat? {
        guard raw.isFinite else { return nil }
        return max(0, raw).rounded()
    }

    /// Records a sidebar column top safe-area measurement. Returns `true` only when `listSafeTop` changes.
    mutating func updateList(_ raw: CGFloat, transitioning: Bool, now: TimeInterval) -> Bool {
        guard let value = Self.quantize(raw) else { return false }
        if transitioning {
            pendingList = value
            return false
        }
        pendingList = nil
        guard abs(value - listSafeTop) >= LayoutEchoGuard.tolerance else { return false }
        guard listGuard.accepts(value, now: now) else { return false }
        listSafeTop = value
        return true
    }

    /// Records a detail column top safe-area measurement. Returns `true` only when `pageSafeTop` changes.
    mutating func updatePage(_ raw: CGFloat, transitioning: Bool, now: TimeInterval) -> Bool {
        guard let value = Self.quantize(raw) else { return false }
        if transitioning {
            pendingPage = value
            return false
        }
        pendingPage = nil
        guard abs(value - pageSafeTop) >= LayoutEchoGuard.tolerance else { return false }
        guard pageGuard.accepts(value, now: now) else { return false }
        pageSafeTop = value
        return true
    }

    /// Applies any buffered measurement captured during a transition once settled. Returns `true` if either value changed.
    mutating func flushPending(now: TimeInterval) -> Bool {
        var changed = false
        if let pending = pendingList {
            pendingList = nil
            if abs(pending - listSafeTop) >= LayoutEchoGuard.tolerance, listGuard.accepts(pending, now: now) {
                listSafeTop = pending
                changed = true
            }
        }
        if let pending = pendingPage {
            pendingPage = nil
            if abs(pending - pageSafeTop) >= LayoutEchoGuard.tolerance, pageGuard.accepts(pending, now: now) {
                pageSafeTop = pending
                changed = true
            }
        }
        return changed
    }

    /// Clears settled values and echo history (e.g. when leaving side bars).
    mutating func reset() {
        self = SplitTopPadState()
    }
}

/// What a split shows when its list is out: the list beside the page. On the Mac the list is the content column of a
/// three-column split whose sidebar column stays empty (`noSidebar`): macOS 26 draws the sidebar column as a glass card
/// floating off the window's edges, the window's backdrop showing round it (2026-11-02 user: like floating on a backdrop, with a gap).
/// The shell's sections column is the window's sidebar there.
enum SplitColumns {
    static let shown = NavigationSplitViewVisibility.all
    static let log = Logger(subsystem: "persona", category: "split")

    #if os(iOS)
    /// The list column's default width here (`SidebarWidth`).
    @MainActor static var listWidth: CGFloat {
        UIDevice.current.userInterfaceIdiom == .pad ? Theme.Size.sidebar : Theme.Size.sidebarPhone
    }

    /// Minimum detail-column width beside the sidebar before switching to portrait overlay mode.
    @MainActor static var pageMinWidth: CGFloat {
        UIDevice.current.userInterfaceIdiom == .phone ? Theme.Size.splitPageMinPhone : Theme.Size.splitPageMin
    }

    /// In a split this wide the page beside the list column keeps its least width (`SplitPageMin`): the column lies beside
    /// it; else over it.
    @MainActor static func fitsBeside(width: CGFloat) -> Bool { width - listWidth >= pageMinWidth }
    #endif
}

/// The list column's width: uses the user's divider-dragged width when set, falling back to `Theme.Size.sidebarPhone`
/// on unfolded iPhone Duo and `Theme.Size.sidebar` on iPad.
struct SidebarWidth: ViewModifier {
    var customWidth: CGFloat? = nil

    func body(content: Content) -> some View {
        switch UIDevice.current.userInterfaceIdiom {
        case .mac:
            content.navigationSplitViewColumnWidth(min: Theme.Size.sidebarMin, ideal: Theme.Size.sidebar, max: Theme.Size.sidebarMax)
                .background(edge)
        case .pad:
            let w = customWidth ?? Theme.Size.sidebar
            content.navigationSplitViewColumnWidth(w).background(edge)
        case .phone:
            #if DEBUG
            let previewNarrow = UserDefaults.standard.pref(.debugShowSidebarCollapseOverlay)
            let w = previewNarrow ? (Theme.Split.phoneCollapseThreshold - Theme.Space.l) : (customWidth ?? Theme.Size.sidebarPhone)
            #else
            let w = customWidth ?? Theme.Size.sidebarPhone
            #endif
            content.navigationSplitViewColumnWidth(w)
        default: content
        }
    }

    /// Where the column ends (`SidebarEdge`).
    private var edge: some View {
        GeometryReader { g in Color.clear.preference(key: SidebarEdge.self, value: g.frame(in: .global).maxX) }
    }
}

/// Where the list column ends, for `SidebarTopFill`.
struct SidebarEdge: PreferenceKey {
    static let defaultValue: CGFloat = 0
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) { value = max(value, nextValue()) }
}

/// iPad: the list column starts below the status bar (its background cannot reach above it), so the strip over it was
/// the window's white and the list looked cut off at the top (2026-10-31). The split fills that strip with the
/// column's color, as wide as the column is.
struct SidebarTopFill: ViewModifier {
    /// The column is open (closed, its last frame stays reported: the fill must go by this).
    var shown: Bool
    /// The column's own color where it has one (the Sidebar layout's, `UnifiedSidebar.columnColor`); nil, the system's.
    var color: Color? = nil
    @State private var edge: CGFloat = 0

    func body(content: Content) -> some View {
        if UIDevice.current.userInterfaceIdiom == .pad {
            content
                .onPreferenceChange(SidebarEdge.self) { edge = $0 }
                .background(alignment: .topLeading) {
                    (color ?? Theme.sidebarBackdrop)
                        .frame(width: shown ? max(edge, 0) : 0)
                        .animation(Theme.Motion.layout, value: shown)
                        .ignoresSafeArea()
                }
        } else {
            content
        }
    }
}

/// Set on the detail column of a `SplitNavigation` in regular width; nil in a single stack.
struct SplitDetail: Equatable {
    /// The page is the first one the list opened: there is nothing to go back to (the list is beside it).
    var isFirstPage: Bool
    /// The list column is closed (iOS: its button in the list's toolbar closed it). A first page with its own header
    /// (an Agents chat) has no system button to bring it back: its back does (`splitShowList`).
    var listHidden = false
    /// The page is a window of its own (the Mac's chat window), not a split's detail column: the window's title bar has
    /// its title.
    var ownWindow = false
    /// The Sidebar layout on a phone (#6332): the list is the drawer's, and a first page has the drawer's button where a
    /// back would be.
    var drawer = false
    /// The system's bars run down the side (the open Duo on its side, #4853): their Show Sidebar brings the list back.
    var sideBars = false
    /// The list picks the page's root (#8359, `SplitNavigation(rootsSwap:)`): a root draws its own sidebar button.
    var roots = false
}

extension EnvironmentValues {
    @Entry var splitDetail: SplitDetail?
    /// Pushes a page by value onto the stack the view is in (an extension's `push`, docs/extensions/extensions.md「Page navigation」): its
    /// destination is registered with the list's.
    @Entry var splitPush: SplitPush?
    /// Opens the list column of the split the page is in again (iOS); nil in a single stack.
    @Entry var splitShowList: SplitShowList?
    #if os(iOS)
    /// Set on the list column of a split at regular width: opens a page as the detail column's first page, through the
    /// split's path (#12035). nil in a single stack, where the list is the stack's root and its `NavigationLink(value:)`
    /// pushes.
    @Entry var splitOpen: SplitOpen?
    /// The drawer the next `SplitNavigation` puts its list in at a phone's width (the Sidebar layout, #6332).
    @Entry var splitDrawer: AssistantDrawer?
    /// The system puts its bars down the side beside the next `SplitNavigation` (the Sidebar layout on the open iPhone Duo
    /// on its side): its columns take a top margin (#4853).
    @Entry var splitSideBars = false
    /// The specific horizontal edge where iOS draws vertical side bars on unfolded iPhone Duo landscape; nil elsewhere.
    @Entry var splitSideBarEdge: HorizontalEdge? = nil
    /// True when unfolded iPhone Duo landscape hosts New Chat, Search, and Settings in `DuoTrailingActionRail` inside
    /// the trailing system edge column, suppressing the left sidebar's bottom action footer.
    @Entry var duoTrailingActionRailShown = false
    /// Measured window bottom safe-area inset on unfolded iPhone Duo in landscape (`DuoExpandedBottomLayout.isActive`);
    /// `nil` on folded outer Duo, compact iPhones, unfolded Duo portrait, and iPads so those layouts stay untouched.
    @Entry var duoExpandedSafeBottom: CGFloat? = nil
    #endif
}

/// Unified bottom-edge clearance contract for unfolded iPhone Duo in landscape (`sideBars == true`, regular width,
/// phone idiom). Aligns the left sidebar footer (`New Chat` + `Search | Settings`) and the right chat composer on one
/// baseline above the Home Indicator and display corners, preventing both excess composer whitespace and sidebar
/// bottom clipping. All other postures return `false` for `isActive` and remain unchanged.
nonisolated enum DuoExpandedBottomLayout {
    static func isActive(
        isPhone: Bool,
        isRegularWidth: Bool,
        sideBars: Bool,
        inDrawer: Bool = false
    ) -> Bool {
        isPhone && isRegularWidth && sideBars && !inDrawer
    }

    /// Distance from the physical screen bottom edge to the bottom of the right chat composer when resting (no docked
    /// software keyboard). Clears the Home Indicator and curved display corners while removing the stacked
    /// `safeAreaInsets.bottom + extra padding` void.
    static func restingBottomClearance(windowSafeBottom: CGFloat) -> CGFloat {
        windowSafeBottom > 0 ? Theme.Space.l + Theme.Space.xs : Theme.Space.l
    }

    /// Bottom padding for `ChatView.mainFooter` / `ShellHome.homeFooter`.
    /// When `duoLandscapeClearance` is non-nil (unfolded Duo landscape with no docked software keyboard, where container
    /// bottom safe area is ignored), applies that exact clearance from the screen bottom; otherwise preserves existing
    /// `Theme.Space.xs` (typing) / `Theme.Space.s` (idle).
    static func chatFooterBottomPadding(
        duoLandscapeClearance: CGFloat?,
        composerTyping: Bool
    ) -> CGFloat {
        if let duoLandscapeClearance { return duoLandscapeClearance }
        return composerTyping ? Theme.Space.xs : Theme.Space.s
    }

    /// Bottom padding for the left sidebar's `shellFooter`.
    /// On unfolded Duo landscape (`duoLandscapeSafeBottom != nil`), aligns the 44 pt sidebar capsules on the exact
    /// vertical midline of the ~48 pt single-line composer while keeping them cleanly clear of the screen bottom edge
    /// even if `NavigationSplitView`'s primary column reports zero bottom safe area.
    static func sidebarFooterBottomPadding(
        duoLandscapeSafeBottom: CGFloat?,
        isDuoRegularSidebar: Bool
    ) -> CGFloat {
        if let safeBottom = duoLandscapeSafeBottom {
            return restingBottomClearance(windowSafeBottom: safeBottom) + Theme.Space.xxs
        }
        return isDuoRegularSidebar ? Theme.Space.s : Theme.Space.m
    }

    /// Bottom padding for the left sidebar column when `DuoTrailingActionRail` hosts New Chat / Search / Settings on
    /// unfolded iPhone Duo landscape and the bottom `shellFooter` is omitted. Tightens the column cleanly to the shared
    /// resting bottom clearance so the Agents list reclaims the footer's vertical room without clipping at display corners.
    static func sidebarBottomPaddingWithoutFooter(duoLandscapeSafeBottom: CGFloat?) -> CGFloat {
        guard let safeBottom = duoLandscapeSafeBottom else { return Theme.Space.flush }
        return restingBottomClearance(windowSafeBottom: safeBottom)
    }

    /// Effective transcript overlap under a floating composer (`ChatView.underFooter`).
    /// When the chat pane ignores container bottom safe area on Duo landscape, `footerHeight` already includes the
    /// bottom clearance down to the physical bottom edge, so `paneSafeBottom` must not be added a second time.
    static func floatingUnderFooter(
        footerHeight: CGFloat,
        paneSafeBottom: CGFloat,
        ignoresContainerBottomSafeArea: Bool
    ) -> CGFloat {
        ignoresContainerBottomSafeArea ? footerHeight : footerHeight + paneSafeBottom
    }
}

/// Brings a `SplitNavigation`'s list column back, or (the Sidebar layout's Persona page, its sidebar button, #6332)
/// folds it away.
///
/// One for the split's life, its actions set again each time the split's body runs (`SplitNavigation`): made in the body,
/// a value of closures never compared equal to the last, and every page under the split that reads it ran again with the
/// split's body, and with each of them everything it hands closures down to (each message of the conversation). The
/// split's body runs as a tab's page leaves the window and comes back: three or four times on each switch between the
/// open iPhone Duo's tabs (#10303).
@MainActor final class SplitShowList {
    private(set) var show: () -> Void
    private(set) var hide: (() -> Void)?
    /// Slides the list away if it lies over the page (#4852), for a pick that leaves the page as it was (the conversation
    /// picked while it is already there); beside the page it stays.
    private(set) var hideOverlay: (() -> Void)?

    init(show: @escaping () -> Void = {}, hide: (() -> Void)? = nil, hideOverlay: (() -> Void)? = nil) {
        self.show = show
        self.hide = hide
        self.hideOverlay = hideOverlay
    }

    /// The split's current actions; the object handed down stays the same.
    func set(show: @escaping () -> Void, hide: (() -> Void)? = nil, hideOverlay: (() -> Void)? = nil) -> SplitShowList {
        self.show = show
        self.hide = hide
        self.hideOverlay = hideOverlay
        return self
    }
}

/// Appends a value to a `SplitNavigation`'s path. One for the split's life, as `SplitShowList`.
@MainActor final class SplitPush {
    private(set) var push: (any Hashable) -> Void

    init(push: @escaping (any Hashable) -> Void = { _ in }) {
        self.push = push
    }

    func set(_ push: @escaping (any Hashable) -> Void) -> SplitPush {
        self.push = push
        return self
    }
}

/// Opens a page from a split's list column as the detail column's first page (`splitOpen`). One for the split's life,
/// as `SplitShowList`.
@MainActor final class SplitOpen {
    private(set) var open: (any Hashable) -> Void

    init(open: @escaping (any Hashable) -> Void = { _ in }) {
        self.open = open
    }

    func set(_ open: @escaping (any Hashable) -> Void) -> SplitOpen {
        self.open = open
        return self
    }
}

extension View {
    /// A page the list opens: in the split's detail column its first page has no back button. `ownsBack`: the page
    /// shows or hides the system's back itself (an Agents chat); on iOS this leaves it alone, as an outer
    /// `navigationBarBackButtonHidden(false)` wins over the page's own `true` (iPhone Duo's side bars, 2026-11-04: the
    /// system's back beside the chat's own, two backs). On the Mac the title row draws no ‹ for it: the chat's header
    /// has its own, shown only with a page under the chat (#1337).
    func splitDetailPage(ownsBack: Bool = false) -> some View { modifier(SplitDetailPage(ownsBack: ownsBack)) }
}

private struct SplitDetailPage: ViewModifier {
    @Environment(\.splitDetail) private var split
    var ownsBack = false

    func body(content: Content) -> some View {
        // `ownsBack` is fixed for a page (no identity change as the path grows).
        Group {
            if ownsBack { content } else { content.navigationBarBackButtonHidden(split?.isFirstPage == true) }
        }
        #if os(iOS)
        // The Sidebar layout on a phone (#6332): a first page opens the drawer where its back would be.
        .modifier(DrawerButtonItem(shown: !ownsBack && split?.drawer == true && split?.isFirstPage == true))
        // A first page with its list folded beside or over it (#8603): the sidebar's button where a back would be.
        // Under side bars it is the side column's first item, where Back is on a sub-page (#11636).
        .modifier(ListButtonItem(shown: !ownsBack && split?.roots == true && split?.drawer != true
                                    && split?.isFirstPage == true && split?.listHidden == true))
        #endif
    }
}

/// The detail column before anything is open: a quiet hint.
struct SplitPlaceholder: View {
    @Environment(\.splitDetail) private var split
    @Environment(\.splitShowList) private var showList
    var symbol: String
    var title: String
    var message: String

    var body: some View {
        ContentUnavailableView {
            Label(title, systemImage: symbol)
        } description: {
            Text(message)
        } actions: {
            // The list closed with nothing open: this page hides its bar, where the system's button to open the list
            // would be, so it filled the screen with no way back to the list.
            if split?.listHidden == true, let showList {
                Button { showList.show() } label: { Text("Show List").lineLimit(1) }.themedButton()
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.pageBackground)
        .toolbarVisibility(.hidden, for: .navigationBar)
    }
}

/// Where a split's list lies, beside the page or over it, and whether it is shown, remembered under `key` (#2624, #4206;
/// iPad and iPhone Duo open).
///
/// - **Beside or over** follows the split's width alone (`SplitColumns.fitsBeside`, the rule the split itself lays the
///   columns by, `SplitPageMin`): beside where the page keeps its least width, over it elsewhere (the open Duo and an
///   iPad mini, upright). Turned to over, a list that was out goes away (as an iPad's sidebar does in portrait); turned
///   back, it comes back as it was left beside the page.
/// - **Remembered** only as a person leaves it beside the page: the column's own buttons and a finger's slide. Not over the
///   page (there its going away is a pick's or a tap on the page), not a turn's (beside by both SwiftUI's geometry and the
///   split's own size, `SplitColumnState`: as a turn lays the split out either can have the new size first; nor in a tab
///   not shown, whose size is not read until it shows), not a drag's moves (its end sets it), not in the background (the
///   system lays the app out in the other orientation for the app switcher's snapshots, and a write there ran the phone
///   out of the scene's 10 seconds, 0x8BADF00D). The split starts as the list was left. nil key: the posture only.
///
/// The list has one width (`SidebarWidth`); a width kept by the old handle (`<key>.width`) is no longer read. Not on the
/// Mac or Apple Vision Pro.
#if os(iOS)
struct SplitListMemory: ViewModifier {
    @Binding var columns: NavigationSplitViewVisibility
    let key: String?
    @StoredValue private var closed: Bool
    @Environment(\.scenePhase) private var scenePhase
    /// Where the list lies, set here for the split (nil before the split is laid out).
    var overlays: Binding<Bool?>?
    var state: SplitColumnState?
    /// Keep the list column open when entering portrait overlay with an empty detail path (e.g. Settings).
    var keepOpenWhenEmpty = false
    /// The posture as last measured, and as last acted on (in front only).
    @State private var measured: Bool?
    @State private var fits: Bool?

    init(columns: Binding<NavigationSplitViewVisibility>, key: String?, overlays: Binding<Bool?>? = nil,
         state: SplitColumnState? = nil, keepOpenWhenEmpty: Bool = false) {
        _columns = columns
        self.key = key
        _closed = StoredValue(.splitListClosed(listKey: key ?? "split.list"))
        self.overlays = overlays
        self.state = state
        self.keepOpenWhenEmpty = keepOpenWhenEmpty
    }

    /// Where a finger's slide left the list, kept as a person's choice beside the page once the finger is off (the split's
    /// columns already say so as a slide out begins, so their change shows nothing as it ends).
    @MainActor static func keep(_ key: String?, shown: Bool, state: SplitColumnState) {
        guard let key, !state.dragging, state.split?.view.window != nil, state.fitsBeside == true else { return }
        StoredValue(.splitListClosed(listKey: key)).wrappedValue = !shown
        keptClosed[key] = !shown
    }

    /// Whether the list kept under `key` was closed when last left; the split starts so. Read where the split's state
    /// starts, which runs with every body of its parent: from UserDefaults once per key, then from `keptClosed` (P2).
    static func startsClosed(_ key: String?) -> Bool {
        guard let key, UIDevice.current.userInterfaceIdiom == .pad || UIDevice.current.userInterfaceIdiom == .phone else { return false }
        if let kept = keptClosed[key] { return kept }
        let kept = UserDefaults.standard.pref(.splitListClosed(listKey: key))
        keptClosed[key] = kept
        return kept
    }

    /// Each list's closed as last kept, by key (`startsClosed`).
    private static var keptClosed: [String: Bool] = [:]
    /// Cached user-resized sidebar width by key (read once per key, written only when a drag settles — P2).
    private static var keptWidth: [String: CGFloat] = [:]

    static func savedWidth(_ key: String?) -> CGFloat? {
        guard let key, UIDevice.current.userInterfaceIdiom == .pad || UIDevice.current.userInterfaceIdiom == .phone else { return nil }
        if let cached = keptWidth[key] { return cached > 0 ? cached : nil }
        let stored = CGFloat(UserDefaults.standard.pref(.splitListWidth(listKey: key)))
        let model = SidebarDragResizeModel.current(containerWidth: 0)
        if stored >= model.minWidth, stored <= model.maxWidth {
            keptWidth[key] = stored
            return stored
        }
        keptWidth[key] = 0
        return nil
    }

    static func keepWidth(_ key: String?, width: CGFloat) {
        guard let key, width.isFinite, width > 0 else { return }
        let rounded = width.rounded()
        guard keptWidth[key] != rounded else { return }
        keptWidth[key] = rounded
        UserDefaults.standard.setPref(Double(rounded), for: .splitListWidth(listKey: key))
    }

    private var shown: Bool { columns != .detailOnly }

    func body(content: Content) -> some View {
        if UIDevice.current.userInterfaceIdiom == .pad || UIDevice.current.userInterfaceIdiom == .phone {
            content
                .onAppear { if key != nil, closed, shown, !keepOpenWhenEmpty { columns = .detailOnly } }
                .onGeometryChange(for: Bool.self) { SplitColumns.fitsBeside(width: $0.size.width) } action: { now in
                    measured = now
                    if scenePhase == .active { turned(now) }
                }
                // Back in front: as it is laid out now (a turn in the background was not acted on).
                .onChange(of: scenePhase) { _, phase in if phase == .active, let measured { turned(measured) } }
                .onChange(of: columns) { _, now in
                    // Beside the page by both SwiftUI's geometry and the split's own size: as a turn lays the split out
                    // either can be the first to have the new one, and a list the turn put away was kept as closed. On
                    // screen only: with Separate tabs the tab not shown is turned too, its size not read until it shows.
                    guard let key, scenePhase == .active, state?.dragging != true, state?.split?.view.window != nil,
                          fits == true, state?.fitsBeside != false else { return }
                    let nextClosed = now == .detailOnly
                    if closed != nextClosed { closed = nextClosed }
                    Self.keptClosed[key] = nextClosed
                }
        } else {
            content
        }
    }

    private func turned(_ now: Bool) {
        let was = fits
        fits = now
        if let overlays, overlays.wrappedValue != !now { overlays.wrappedValue = !now }
        guard was != now else { return }
        if !now {
            // Over the page: a list that was out goes away (a launch upright too); it comes from its button.
            // Settings keeps its category directory open until the user picks a category (`keepOpenWhenEmpty`).
            #if DEBUG
            if UserDefaults.standard.pref(.debugOpenSidebar) { return }
            #endif
            if shown, !keepOpenWhenEmpty { columns = .detailOnly }
        } else if was == false {
            // Back beside the page: as it was left there.
            let kept: NavigationSplitViewVisibility = key != nil && closed ? .detailOnly : SplitColumns.shown
            if columns != kept { columns = kept }
        }
    }
}

/// A split's page is never narrower than `Theme.Size.splitPageMin` beside the list column: where the column would leave it
/// less, the split lays the column over the page (#4206). Said to SwiftUI, which sets the split's least page width
/// itself: set on the split from UIKit, SwiftUI set it back on every update.
struct SplitPageMin: ViewModifier {
    func body(content: Content) -> some View {
        let minWidth = SplitColumns.pageMinWidth
        content.navigationSplitViewColumnWidth(min: minWidth, ideal: minWidth)
    }
}

/// Subtle vertical pill handle positioned along the leading edge of the detail column beside the sidebar divider,
/// signaling drag-to-resize and drag-past-threshold collapse (Moshi-style interaction).
/// Hit-testing stays disabled here because `SplitColumnControl`'s UIPanGestureRecognizer owns the generous divider grab
/// band (`Theme.Split.handleHitWidth`) without stealing taps from list rows or chat content.
private struct SidebarDividerHandle: View {
    var body: some View {
        Capsule(style: .continuous)
            .fill(Color.primary.opacity(0.28))
            .frame(width: Theme.Split.handleWidth, height: Theme.Split.handleHeight)
            .padding(.leading, Theme.Space.xs)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            .accessibilityIdentifier("sidebar-divider-handle")
    }
}

#if DEBUG
/// Deterministic DEBUG preview of the drag-past-collapse-threshold dark scrim + centered white `×` state
/// (`-showSidebarCollapseOverlay YES`) for visual verification in simulator screenshots.
private struct SidebarCollapsePreviewOverlay: View {
    var body: some View {
        ZStack {
            Color.black.opacity(Theme.Split.collapseScrim)
                .ignoresSafeArea()
            ThemedIcon(Theme.Icon.close)
                .font(Theme.Font.display)
                .fontWeight(.light)
                .foregroundStyle(.white)
        }
        .allowsHitTesting(false)
        .accessibilityIdentifier("sidebar-collapse-preview-overlay")
    }
}
#endif

/// Persistent regular-width hardware keyboard shortcuts (`⌘K`, `⌘N`, `⌘⌥B`) hosted on the outer `SplitNavigation` shell
/// so they remain active even while the sidebar is collapsed to `DuoLeadingIconRail` (P0-9 #2). Isolated view so
/// `SplitNavigation` never observes `AppModel` directly (P5).
private struct SplitKeyboardShortcuts: View {
    @Environment(AppModel.self) private var model
    @Environment(\.padRouter) private var router
    let unified: UnifiedSidebar
    let isSidebarHidden: Bool
    let toggleSidebar: () -> Void

    var body: some View {
        Group {
            Button("") {
                let inAgent: Bool = switch unified.part {
                case .whole: unified.shownAgent != nil || unified.directionAgent != nil
                case .agents: true
                case .persona: model.selectedTab == .chats
                }
                unified.ui.searchScope = inAgent ? .agents : .chats
                unified.ui.fullSearch = true
            }
            .keyboardShortcut("k", modifiers: .command)
            Button("") {
                if unified.part == .agents, model.selectedTab != .assistant { model.selectedTab = .assistant }
                router?.show(.newConversation)
            }
            .keyboardShortcut("n", modifiers: .command)
            Button("") {
                toggleSidebar()
            }
            .keyboardShortcut("b", modifiers: [.command, .option])
        }
        .frame(width: Theme.Space.flush, height: Theme.Space.flush)
        .opacity(0)
        .accessibilityHidden(true)
    }
}
#endif

#if os(iOS)
/// The drawer's button at the leading edge of a first page's bar in the Sidebar layout on a phone (#6332): the persona's
/// face as on the conversation (`ShellPersonaButton`, the inbox's mark), with how many Agents need the user. Only where
/// it shows; everywhere else the page is left exactly as it was.
/// A root's button that brings its folded list back (#8603): the page was picked in the list, so where a back would be
/// it has the sidebar's button, as the main conversation has. Not the system's toggle (removed on the roots' column):
/// UIKit drew that on a root at first but not again after a page pushed on the root was popped (the open Duo upright,
/// Inbox → an Agent's chat → Back), which left the root with no way back to the sidebar.
struct ListButtonItem: ViewModifier {
    var shown: Bool
    @Environment(\.splitShowList) private var showList
    @Environment(\.leadingIconRailShown) private var leadingRail

    func body(content: Content) -> some View {
        if shown && !leadingRail {
            content
                .toolbar {
                    ToolbarItem(placement: .topBarLeading) {
                        Button { showList?.show() } label: {
                            Label(String(localized: "Show Sidebar"), systemImage: Theme.Icon.sidebar).labelStyle(.iconOnly)
                        }
                        .accessibilityIdentifier("sidebar-show-button")
                    }
                }
        } else {
            content
        }
    }
}

struct DrawerButtonItem: ViewModifier {
    var shown: Bool
    @Environment(\.splitShowList) private var showList

    func body(content: Content) -> some View {
        if !shown {
            content
        } else if #available(iOS 26.0, *) {
            content.toolbar { item.sharedBackgroundVisibility(.hidden) }
        } else {
            // iOS 18 (#6730): no glass behind the item to hide.
            content.toolbar { item }
        }
    }

    private var item: some ToolbarContent {
        ToolbarItem(placement: .topBarLeading) {
            ShellPersonaButton(id: "sidebar-drawer-button") { showList?.show() }
                .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
        }
    }
}
#endif
