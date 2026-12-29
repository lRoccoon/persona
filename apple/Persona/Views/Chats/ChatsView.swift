import BeautifulUI
import OSLog
import PersonaModuleAPI
import SwiftUI
import PersonaWire

/// Rendered rows omit pinned Agents; worktree navigation and actions still address the complete direct inventory.
@MainActor enum WorkspaceNavigation {
    static func directSessions(_ workspace: HostWorkspace, inventory: [Session], catalog: [HostWorkspace]) -> [Session] {
        inventory.filter { !$0.assistant && workspace.contains($0, catalog: catalog) }
    }

    static func firstAgent(rendered: [Session], workspace: HostWorkspace?, inventory: [Session], catalog: [HostWorkspace],
                           ordered: ([Session]) -> [Session]) -> SessionKey? {
        let direct = rendered.isEmpty ? workspace.map { directSessions($0, inventory: inventory, catalog: catalog) } ?? [] : rendered
        return ordered(direct).first?.key
    }
}

/// Agents that share a space (a herdr workspace, or whatever groups agents in another host) on one machine.
nonisolated struct SpaceGroup: Identifiable, Sendable {
    var id: String // machineID/spaceID, "group|machineID/spaceID" for another group of hubs
    var machineID: String
    var spaceID: String
    /// By Project can use a workspace ID when the session has no terminal space ID.
    var workspaceGroupID: String? = nil
    /// The group of hubs its machine is in (docs/protocol/multi-hub.md); "" = the default group.
    var group: String = ""
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
    var name: String
    var projectFolder: AgentProjectFolder? = nil
    var index: Int
    var sessions: [Session] // in tab order
    /// By Project: the folder of agents in no space or workspace, gathered by it (`build`); nil for a space.
    var looseFolder: String? = nil
    /// The hub project key for whole-space todo links; nil outside a herdr workspace.
    var todoSpace: String? = nil
    var aggregate: SessionListCounts? = nil
    var bounded = false

    var headingLabel: String { [name, projectFolder?.qualifier].compactMap { $0 }.joined(separator: " · ") }
    /// Whether this group holds Agents running in the computer's home space (My terminals).
    var isHomeSpace: Bool { sessions.contains(where: \.isHomeSpace) }
    /// A terminal space its page lists (`SpaceView` finds agents by their space): not By Project's workspace or folder
    /// groups, nor the agents in no space.
    var opensAsSpace: Bool { workspaceGroupID == nil && looseFolder == nil && spaceID != "-" && !spaceID.isEmpty }
    /// The space the hub's space order names this group by (`SpaceOrder`, #19150): the rows' group attribute
    /// (`space_id`, else `workspace_id`); "" for the computer's agents in no space, By Project's folder groups too.
    var orderID: String { workspaceGroupID ?? (looseFolder == nil && spaceID != "-" ? spaceID : "") }

    static func withProjectFolders(_ groups: [Self], machines: [MachineRef: Machine]) -> [Self] {
        let sharedNames = Dictionary(grouping: groups, by: \.machineRef).mapValues { sameComputer in
            Dictionary(grouping: sameComputer) { $0.name.lowercased() }.filter { $0.value.count > 1 }
        }
        return groups.map { group in
            guard group.workspaceGroupID != nil || group.looseFolder != nil || (group.spaceID != "-" && !group.spaceID.isEmpty),
                  let folder = group.looseFolder ?? mainFolder(group.sessions) else { return group }
            let qualifier = sharedNames[group.machineRef]?[group.name.lowercased()] == nil ? nil
                : AgentProjectFolder.parentLabel(folder, home: machines[group.machineRef]?.home)
            var withFolder = group
            withFolder.projectFolder = AgentProjectFolder(machine: group.machineRef, cwd: folder, qualifier: qualifier)
            return withFolder
        }
    }

    var state: AgentState { sessions.map(\.countedState).min { $0.priority < $1.priority } ?? .idle }
    var updatedAt: Date { sessions.compactMap(\.updatedAt).max() ?? .distantPast }
    /// The same from the rows' times while the Agents list follows them (`AgentsFeed.time`): the list's structure
    /// does not change for time passing, so its agents' `updatedAt` may be older (docs/apple/ios-state.md「Step 3」).
    @MainActor func updatedAt(_ feed: AgentsFeed?) -> Date {
        sessions.compactMap { feed?.time($0.id) ?? $0.updatedAt }.max() ?? .distantPast
    }
    /// Where it sorts among spaces in the same state: its agents' `sortDate`, so a working agent's every line does not
    /// move the space (a busy hub pushes every two seconds: the spaces changed places under the finger, 2026-11-01).
    var sortDate: Date { sessions.map(\.sortDate).max() ?? .distantPast }
    /// Nothing going on: every agent quiet and none waiting on a /loop or background work.
    var isQuiet: Bool { sessions.allSatisfy { $0.isQuiet && !$0.isWaiting } }

    /// Its agents in a state as counted (`Session.countedState`: Waiting in the Background is not Working). A subtask that
    /// is a row only because its parent is not drawn is not counted, as on Android and the hub (`Session.isNestedSubtask`).
    func count(_ s: AgentState) -> Int {
        bounded ? aggregate?.state[s.rawValue] ?? 0 : sessions.filter { $0.countedState == s && !$0.isNestedSubtask }.count
    }
    /// Its agents that only wait in the background (#6045): counted apart, with a clock (`StateCounts`).
    var waitingInBackground: Int { sessions.filter { $0.waitsInBackground && !$0.isNestedSubtask }.count }

    /// The folder an agent works in: its workspace's, else its own; nil when it says neither.
    static func folder(_ s: Session) -> String? {
        let path = s.workspaceCWD.flatMap { $0.isEmpty ? nil : $0 } ?? s.cwd
        return path.isEmpty ? nil : path
    }

    /// The folder most of a space's agents work in (ties: the first by name).
    static func mainFolder(_ sessions: [Session]) -> String? {
        var counts: [String: Int] = [:]
        for row in sessions { if let path = folder(row) { counts[path, default: 0] += 1 } }
        return counts.min { left, right in left.value == right.value ? left.key < right.key : left.value > right.value }?.key
    }

    /// The directory most of a space's agents run in (ties: the first by name), by their own `cwd` as the shared core
    /// reads them (it has no `workspace_cwd`): what an agent in no space is matched to (`looseKey`).
    static func mainCwd(_ sessions: [Session]) -> String? {
        var counts: [String: Int] = [:]
        for row in sessions where !row.cwd.isEmpty { counts[row.cwd, default: 0] += 1 }
        return counts.min { left, right in left.value == right.value ? left.key < right.key : left.value > right.value }?.key
    }

    /// By Project (#19119): an agent in no space and no workspace (one outside any terminal) belongs to its directory's
    /// project. It joins the one space on its computer whose main directory that is; otherwise the agents of that
    /// directory are a group of their own, named after it. They were one group per computer, named after whichever came
    /// first: the same folder showed twice, and different folders under one name. The shared core groups the same way
    /// (native/app-core `space_groups`, spec/fixtures/sort `active_space_uses_rank_not_slots`).
    private static func looseKey(_ s: Session, spaces: [String: String]) -> (key: String, folder: String?) {
        guard !s.cwd.isEmpty else { return ("\(s.machineRef.path)/-", nil) }
        if let space = spaces["\(s.machineRef.path)\u{0}\(s.cwd)"] { return (space, nil) }
        return ("\(s.machineRef.path)/-/\(s.cwd)", s.cwd)
    }

    static func build(_ sessions: [Session], byProject: Bool = false) -> [SpaceGroup] {
        var groups: [String: SpaceGroup] = [:]
        var loose: [Session] = []
        for s in sessions where s.state.isLive {
            let spaceID = s.spaceID ?? "-"
            let workspace = byProject && (s.spaceID ?? "").isEmpty ? s.workspaceID.flatMap { $0.isEmpty ? nil : $0 } : nil
            if byProject && (s.spaceID ?? "").isEmpty && workspace == nil {
                loose.append(s)
                continue
            }
            add(s, key: "\(s.machineRef.path)/\(workspace ?? spaceID)", spaceID: spaceID, workspace: workspace, to: &groups)
        }
        if !loose.isEmpty {
            // A folder two spaces of one computer share is neither's: its agents stay a group of their own.
            var spaces: [String: String] = [:], shared: Set<String> = []
            for g in groups.values {
                guard let path = mainCwd(g.sessions) else { continue }
                let key = "\(g.machineRef.path)\u{0}\(path)"
                if spaces[key] != nil { shared.insert(key) } else { spaces[key] = g.id }
            }
            for key in shared { spaces[key] = nil }
            for s in loose {
                let (key, path) = looseKey(s, spaces: spaces)
                add(s, key: key, spaceID: "-", workspace: nil, to: &groups)
                if let path { groups[key]?.looseFolder = path }
            }
        }
        return groups.values.map { g -> (group: SpaceGroup, priority: Int, sortDate: Date) in
            var g = g
            // Tab order, as in herdr: an agent keeps its place whatever its state (the state shows on the row).
            // The agents of one tab together, in the order of their panes (#2320).
            g.sessions.sort(by: TabPanes.inTabOrder)
            return (group: g, priority: g.state.priority, sortDate: g.sortDate)
        }
        .sorted { a, b in
            if a.priority != b.priority { return a.priority < b.priority }
            return a.sortDate != b.sortDate ? a.sortDate > b.sortDate : a.group.id < b.group.id // one order on every render
        }
        .map(\.group)
    }

    private static func add(_ s: Session, key: String, spaceID: String, workspace: String?, to groups: inout [String: SpaceGroup]) {
        if groups[key] == nil {
            let todoSpace: String?
            if let id = s.spaceID, !id.isEmpty {
                todoSpace = s.spaceName.flatMap { $0.isEmpty ? nil : $0 } ?? id
            } else {
                todoSpace = nil
            }
            groups[key] = SpaceGroup(id: key, machineID: s.machineID, spaceID: spaceID, workspaceGroupID: workspace, group: s.group,
                                     name: s.displaySpaceName ?? s.folderName, index: s.spaceIndex ?? 0, sessions: [], todoSpace: todoSpace)
        }
        groups[key]!.sessions.append(s)
    }
}

extension DevGrouping {
    /// The groupings offered: 「按待办」 needs the hub's todos (an old hub answers 404 and has none), By Pinned the hub's
    /// direction tree (#4352).
    static func offered(supportsTodos: Bool, supportsDirections: Bool = false) -> [DevGrouping] {
        allCases.filter { (supportsTodos || $0 != .todo) && (supportsDirections || $0 != .direction) }
    }

    /// The grouping in use: a stored 「按待办」 falls back to 「按项目」 on a hub without todos; a stored By Pinned to By
    /// To-do (or By Project) on a hub without the direction tree, or before it is read.
    static func resolved(_ stored: DevGrouping, supportsTodos: Bool, supportsDirections: Bool = false) -> DevGrouping {
        if stored == .direction && !supportsDirections { return resolved(.todo, supportsTodos: supportsTodos) }
        return stored == .todo && !supportsTodos ? .space : stored
    }

    /// Whether the hub has the direction tree By Pinned is built from.
    @MainActor static var supportsDirections: Bool { AppModel.shared.directionTree != nil }

    /// `offered` and `resolved` for what the hub has now: its todos, its direction tree.
    @MainActor static var offeredNow: [DevGrouping] {
        offered(supportsTodos: TodoStore.shared.isSupported, supportsDirections: supportsDirections)
    }
    @MainActor static func resolvedNow(_ stored: DevGrouping) -> DevGrouping {
        resolved(stored, supportsTodos: TodoStore.shared.isSupported, supportsDirections: supportsDirections)
    }
}

/// How Develop groups its agents (the menu at the top left; remembered).
enum DevGrouping: String, CaseIterable, Identifiable {
    case repo, space, todo, state, machine, app, recent
    /// By Pinned direction (#4352): the hub's direction tree, direction → to-do → Agent → sub-Agent. Not the default.
    case direction
    /// What an app that never chose a grouping shows (#2108): machines → repositories → working trees, after Orca.
    static let standard = DevGrouping.repo
    var id: String { rawValue }
    var title: String {
        switch self {
        case .repo: String(localized: "By Repository")
        case .space: String(localized: "By Project")
        case .todo: String(localized: "By To-do")
        case .state: String(localized: "By Status [Chats View 5aa882]")
        case .machine: String(localized: "By Machine")
        case .app: String(localized: "By App")
        case .recent: String(localized: "Recently Used")
        case .direction: String(localized: "By Pinned")
        }
    }
    var symbol: String {
        switch self {
        case .repo: Theme.Icon.folder
        case .space: Theme.Icon.space
        case .todo: Theme.Icon.todo
        case .state: Theme.Icon.byState
        case .machine: Theme.Icon.machine
        case .app: Theme.Icon.byApp
        case .recent: Theme.Icon.recent
        case .direction: Theme.Icon.pin
        }
    }
}

/// How the Agents list orders its agents (the same menu): the state first (default), the latest update only, or the
/// fixed layout of computers, spaces, tabs and panes (#21953, the web's and Android's Fixed Order). Under By Status the
/// sections are the states, so only the rows' order inside them is the time either way. The hub keeps one choice every
/// device follows (`AgentsDisplayStore.sort`, #18750); this device's own (`dev.sort`) is for a hub that keeps none.
enum AgentSort: String, CaseIterable, Identifiable {
    case state, updated, structural
    var id: String { rawValue }
    var title: String {
        switch self {
        case .state: String(localized: "Priority [Agents Sort]")
        case .updated: String(localized: "Recently Updated")
        case .structural: String(localized: "Fixed Order")
        }
    }
    var symbol: String {
        switch self {
        case .state: Theme.Icon.byState
        case .updated: Theme.Icon.time
        case .structural: Theme.Icon.fixedOrder
        }
    }

    /// The hub's word for it (`sort` of `/api/v1/agents/display-settings`): Priority is the hub's `priority`.
    var hubWord: String {
        switch self {
        case .state: "priority"
        case .updated: "updated"
        case .structural: "structural"
        }
    }

    /// The order a hub's word names; nil for "" (nobody chose one) and a word this app does not know.
    init?(hubWord: String?) {
        guard let match = Self.allCases.first(where: { $0.hubWord == hubWord }) else { return nil }
        self = match
    }
}

/// The quick filters over the Agents list (the bar under the search field): one tap, stacked on the machine menu.
nonisolated enum AgentFilter: String, CaseIterable, Identifiable, Sendable {
    case all, needsYou, unread, working
    /// Working, but only waiting on background commands (#6045): its own chip, as on the web.
    case backgroundWaiting
    /// Where the agent was opened (#2526): a botmux session (Lark Group) or a herdr pane (Terminal).
    case feishu, terminal
    var id: String { rawValue }
    var title: String {
        switch self {
        case .all: String(localized: "All")
        case .needsYou: StateName.needsYou.text
        case .unread: StateName.unread.text
        case .working: StateName.working.text
        case .backgroundWaiting: String(localized: "Waiting in the background")
        case .feishu: SessionSource.feishu.label
        case .terminal: SessionSource.terminal.label
        }
    }
    var state: AgentState? {
        switch self {
        case .all, .feishu, .terminal, .backgroundWaiting: nil
        case .needsYou: .needsYou
        case .unread: .unread
        case .working: .working
        }
    }
    /// The chip's colors: the state's, or Waiting in the Background's lighter amber.
    @MainActor var tone: StatusTone? { self == .backgroundWaiting ? StatusPalette.backgroundWaiting : state?.tone }
    /// A mark in place of the chip's dot: Waiting in the Background's clock.
    var symbol: String? { self == .backgroundWaiting ? Theme.Icon.backgroundWaiting : nil }
    var source: SessionSource? {
        switch self {
        case .feishu: .feishu
        case .terminal: .terminal
        default: nil
        }
    }
    /// A muted agent that is working or finished unread is not counted or listed under Unread / Working (it sits under
    /// Muted); one that needs you still is, the same as the list's order (`AgentListOrder.rank`).
    func matches(_ s: Session, muted: Bool = false, hideAgentIntroducedUnread: Bool = false) -> Bool {
        if let source { return s.source == source }
        if self == .backgroundWaiting { return s.waitsInBackground && !muted }
        guard let state else { return true }
        if self == .unread && hideAgentIntroducedUnread && s.isAgentIntroduced { return false }
        // One that only waits in the background is not Working (#6045).
        return s.countedState == state && (state == .needsYou || !muted)
    }
}

/// Develop: every agent across machines, grouped by repository (default), space, todo, state or machine. The navigation
/// and the toolbar are here; the list is `AgentsList`, the view that follows the hub. A toolbar declared by the view the
/// hub's pushes redraw is handed to UIKit again on each of them, and the ⋯ menu open over the list jumped back to its
/// top (2026-10-31): nothing here reads the sessions.
struct ChatsView: View {
    @Environment(AppModel.self) private var model
    /// The shell (docs/apple/ios.md「New shell」): its ☰ and Assistant | Agents switch take the navigation bar.
    @Environment(\.shell) private var shell
    /// The Sidebar layout (#6332): this list is the sidebar's, the Persona sidebar's rows over it, and the page beside it
    /// starts at the Persona conversation (`UnifiedSidebarColumn`); nil in the Separate layout.
    @Environment(\.unifiedSidebar) private var unified
    @State private var path = NavigationPath()
    /// Which space page sits at which depth of `path` (only this view pushes them), so a chat opened from a space
    /// page goes back to it instead of stacking another copy.
    @State private var spaceAt: [Int: String] = [:]
    /// Opens a space's page from a chat on this page (`\.openSpace`): the same object for the page's life (#10303).
    @State private var spaceOpener = SpaceOpener()
    /// Opens a parent session focused on Session Overview's Subagents section from a row's rollup subtitle (P5).
    @State private var subagentsOpener = SubagentsOverviewOpener()
    @State private var query = ""
    @State private var searching = false
    /// What was searched for when a result was opened: closing the search empties the system field (our text stays,
    /// so nothing writes it back), and on coming back the list showed the results under an empty field (2026-10-31).
    /// The system's search only: beside the split (`AgentsHeader` on a phone keeps its text).
    @State private var searchedBeforePush: String?
    /// Regular width (the split, iPhone Duo open): the list is a sidebar column with the system's search.
    @Environment(\.horizontalSizeClass) private var widthClass
    /// The top on a phone: its own search field and layout (#2478).
    @State private var header = AgentsHeader()
    private var ownsTop: Bool { widthClass != .regular && unified == nil }
    #if os(iOS)
    /// The Separate layout's tab at regular width, the system's tab bar across the top: the split makes the tab bar's
    /// room once (`TabBarRoomOnce`, #8596). iOS only, as `TabBarRoomOnce` and the side bars are (#9310).
    private var tabSplit: Bool {
        widthClass == .regular && !splitSideBars && (unified?.part == .persona || unified?.part == .agents)
    }
    @Environment(\.splitSideBars) private var splitSideBars
    #endif
    /// This page opens the Agents' chats asked for from outside: all but the Persona tab's (the Separate layout's new
    /// look, #4206), whose column has no Agents; the Agents tab's takes them.
    private var takesAgents: Bool { unified?.part != .persona }
    /// Where the list column's shown state is kept (`SplitListMemory`): each tab's own as before, the Sidebar layout's.
    private var listKey: String {
        switch unified?.part {
        case nil, .agents: "agents.list"
        case .persona: "assistant.list"
        case .whole: "sidebar.list"
        }
    }
    /// Every page beside the one sidebar's column (#8359, docs/design/sidebar-navigation.md option 3): the Sidebar layout's,
    /// the Persona tab's and the Agents tab's (#8603). The list picks the page's root (`UnifiedSidebar.roots`), and the path
    /// holds only what is opened inside it. The Agents tab shows "Choose an Agent" while nothing is picked.
    private var rootsMode: Bool { unified != nil }
    /// Laid out for searching (`AgentsHeader.compact`).
    private var headerCompact: Bool { header.compact }
    /// Where the shell's bar is and how far it has faded for the rising field, read apart from this body (`AgentsTopBarPlace`).
    private var topBarPlace: AgentsTopBarPlace { AgentsTopBarPlace(header: header) }
    @State private var showNew = false
    /// New Session's sheet: RootView's on iOS, which outlives the tree a fold or an unfold builds again (#2836: the sheet
    /// closed with what was typed in it), this page's elsewhere.
    @Environment(\.newAgentShown) private var hostedNewSession
    private var newSession: Binding<Bool> { hostedNewSession ?? $showNew }
    @Environment(\.shownTree) private var shownTree
    @Environment(\.builtTree) private var builtTree
    @Environment(\.foldNavigation) private var foldNav
    @Environment(\.agentConsoleMode) private var agentConsoleMode
    /// This page's tree is not the one the window shows: one built before, on its way out after a fold or an unfold (or a
    /// new look), which lives on a moment (#2836). The chats asked for are the shown tree's page's to open, and what the
    /// app remembers is left alone: this page took the chat the new one opened again, and opened it where no one saw it.
    private var leaving: Bool {
        guard let builtTree, let shown = shownTree?.tree else { return false }
        return shown !== builtTree
    }
    #if os(iOS)
    @State private var personalEntry = PersonalAgentEntryModel()
    private var showsPersonalEntry: Bool { personalEntry.isAvailable(for: model.api) }
    private var personalCount: Int? { personalEntry.count(for: model.api) }
    private var listedBotChats: Set<SessionKey> { personalEntry.botChats(for: model.api) }
    #else
    private var showsPersonalEntry: Bool { true }
    private var personalCount: Int? { nil }
    private var listedBotChats: Set<SessionKey> { [] }
    #endif
    /// The ⋯ menu's actions, kept current by the list (not observed: see `AgentsListMenu`).
    @State private var menuActions = AgentsListMenu.Actions()
    @StoredValue("dev.machineFilter") private var machineFilter = ""

    /// The list has appeared once: pushes made before that are held back (`model.openChat`, #2061).
    @State private var rootShown = false
    /// Whether the stack is in the middle of a push or a pop: a chat opened from outside waits for it (#1941).
    @State private var stackStill = StackStillWatcher()
    /// The list under the stack has been shown once (#8467): from then on it stays in the tree.
    @State private var listBuilt = false
    /// A launch onto a chat (`-openSession`, a notification, the chat open last time) on a phone leaves the list out
    /// until it could be seen (`AgentsListPending`): the chat goes over it at once, and building the list's view types
    /// took ~150 ms of the launch's main thread before the chat started. A chat on its way or open over it, and the list
    /// not shown yet; dropped, the list comes in.
    private var listWaits: Bool {
        !listBuilt && (model.openChat != nil || model.openPersonalAgent != nil || !path.isEmpty)
    }

    /// An active search keeps the system navigation bar up over what is pushed (the chat showed it over its own
    /// header; closing the search once pushed is too late): opening something from the results closes the search
    /// first and pushes on the next turn of the run loop. The search's text and results stay for coming back.
    private var pushing: Binding<NavigationPath> {
        Binding(get: { path }, set: { new in
            guard new.count > path.count else { return path = new }
            if ownsTop, searching || header.floating {
                // The custom field holds no navigation bar up: close it and push in the same turn.
                header.closeSearchForPush(wasSearching: searching)
                searching = false
                return path = new
            }
            guard searching else { return path = new }
            searchedBeforePush = query
            searching = false
            DispatchQueue.main.async { path = new }
        })
    }

    /// Programmatic list opens close the custom field just like a NavigationLink. System search keeps its own closing.
    private var listPushPath: Binding<NavigationPath> { ownsTop ? pushing : $path }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ChatsView")
        #endif
        // Closing the search before a push from its results redraws the navigation with it, as when the list was
        // drawn here: drawn by the list alone, the chat came up under the system navigation bar again (SearchOpenTests).
        let _ = searching
        SplitNavigation(path: pushing, listKey: listKey,
                        destinations: AgentsDestinations(path: pushing, unifiedPath: unified == nil ? nil : pushing),
                        columnColor: unified == nil ? nil : UnifiedSidebar.columnColor,
                        rootsSwap: rootsMode, selection: rootsMode ? unified.map { AnyHashable($0.root) } : nil) {
            listColumn
        } empty: {
            if rootsMode, let unified, unified.part == .agents {
                // The Agents tab (#8603): the Agent picked in the list (or a space, a computer…) is the root, replaced
                // at once; nothing picked, "Choose an Agent".
                Group {
                    if let value = unified.root.value {
                        SidebarAgentsRootPage(value: value, path: pushing)
                            .id(value)
                            .sidebarRootPage(ownsBack: value.base is SessionKey)
                    } else {
                        SplitPlaceholder(symbol: Theme.Icon.agents, title: String(localized: "Choose an Agent"),
                                         message: String(localized: "Click an agent in the list on the left to open its chat here."))
                    }
                }
                #if DEBUG && os(iOS)
                // On the page itself: on the tab's outer background the tab's badge count took the probe's value.
                .background { if ScreenProbe.enabled { SidebarPageProbe(root: unified.root, path: path.count, name: "sidebar-page-agents") } }
                #endif
            } else if rootsMode {
                // The Sidebar layout (#6332) and the Persona tab's (#4206): the page beside the sidebar. `AssistantView`
                // (embedded) draws the root the sidebar picked, the conversation or another page (#8359).
                AssistantView()
            } else {
                SplitPlaceholder(symbol: Theme.Icon.agents, title: String(localized: "Choose an Agent"),
                                 message: String(localized: "Click an agent in the list on the left to open its chat here."))
            }
        }
        .environment(\.unifiedPath, unified == nil ? nil : pushing)
        #if os(iOS)
        // On a phone the sidebar is the drawer, the Persona conversation the page under everything it opens (#6332).
        .environment(\.splitDrawer, unified?.drawer)
        #endif
        .modifier(UnifiedFront(unified: unified, atRoot: rootsMode ? unified?.atRoot == true && path.isEmpty : path.isEmpty))
        #if DEBUG && os(iOS)
        .background { if rootsMode, ScreenProbe.enabled, let unified, unified.part != .agents { SidebarPageProbe(root: unified.root, path: path.count) } }
        #endif
        #if os(iOS)
        .tabActiveTask(id: model.api.map { PersonalAgentEntryModel.Connection($0) }) {
            await personalEntry.watch(model.api)
        }
        #endif
        // While searching the field rises into the bar the shell's floats over: the bar makes way (the field has its
        // own Cancel), as a system search takes the navigation bar, and comes back when the search closes (TestFlight 70:
        // the field was drawn under ☰, the switch and New Session). A result opened closes the search before the push
        // (`searchedBeforePush` set): the bar stays away rather than flash back for that moment.
        .overlay(alignment: .top) {
            ZStack {
                if let shell, path.isEmpty, ownsTop, !headerCompact {
                    // Fades with the field coming up into its row (`AgentsTopBarFade`), from the same animation. Gone
                    // once the field is up (`compact`: set when the rise ends, cleared before the way down): faded out,
                    // its controls were still in the accessibility tree over the field, ☰ found there and tappable.
                    AgentsTopBar(shell: shell, menuActions: menuActions) { newSession.wrappedValue = true }
                        .equatable()
                        .searchTraceMark("topbar")
                        .modifier(topBarPlace)
                        .allowsHitTesting(!searching)
                        .accessibilityHidden(searching)
                        .transition(.opacity)
                } else if let shell, path.isEmpty, !searching, searchedBeforePush == nil {
                    AgentsTopBar(shell: shell, menuActions: menuActions) { newSession.wrappedValue = true }
                        .equatable()
                        .transition(.opacity)
                }
            }
            .animation(Theme.Motion.state, value: ownsTop ? false : searching) // the bar only: not the list under it
        }
        .overlay {
            if ownsTop, path.isEmpty, SecondaryLayout<AgentDirectoryPlacement>(model.hub).choice(.search) != .hidden {
                AgentsSearchOverlay(header: header, shell: shell != nil, query: $query, begin: beginSearch,
                                    focused: riseSearch, cancel: endSearch)
            }
        }
        .animation(Theme.Motion.state, value: path.isEmpty)
        .environment(\.openSpace, spaceOpener.set { space in
            if spaceAt[path.count - 2] == space { path.removeLast() } else { pushSpace(space) }
        })
        .environment(\.openSubagentsOverview, subagentsOpener.set { key in
            #if os(iOS)
            AgentMenuRouting.shared.open(.subagents, at: key)
            #endif
            if searching { searching = false }
            openFromList(key)
        })
    }

    /// The list column: its own property, so Xcode 26.0 type-checks it apart from the split around it (#5333, #7173).
    /// Erased at its base (#6735): unoptimized, this getter reserves a stack slot for every modifier below, each holding
    /// the whole column (`MainPagesStackTests`).
    ///
    /// All of its modifiers in one chain are more than Xcode 26.0 type-checks as one expression (#9379, #7292: again after
    /// #7302 moved it here). So the chain is cut into four stages, each a function of the one before it that returns
    /// `some View`, and Swift types each apart. What a closure does is a method below the stages, not statements inside
    /// the chain, and the operator expressions that feed it are typed `let`s. The stages add the modifiers in the order the
    /// chain had, so the type built, its identity and what this getter reads are what they were. A stage that grows past a
    /// handful of modifiers is cut again.
    private var listColumn: some View {
        let column = AnyView(agentsColumn)
        let probed = listColumnProbes(column)
        let barred = listColumnBar(probed)
        let following = listColumnFollowing(barred)
        return listColumnOpening(following)
    }

    /// Stage 1 of `listColumn`: the header it hands the list, what it puts behind the list and the way back from a search.
    private func listColumnProbes(_ column: some View) -> some View {
        let clearsShellBar: Bool = shell != nil && !ownsTop && !searching
        return column
            .environment(header)
            // The shell's top bar floats over the navigation bar: beside the split this page's own bar makes room
            // for it (not the navigation container: a chat pushed on it must not move, nor the list on the way
            // back, #340). On a phone the room is the list's first row's (`AgentsHeader`).
            .background { ShellNavigationClearance(active: clearsShellBar) }
            .background { StackStillProbe(watcher: stackStill) }
            #if os(iOS)
            .background { if tabSplit { TabBarRoomOnce() } }
            #endif
            .onChange(of: path.isEmpty) { _, atList in backAtList(atList) }
    }

    /// Stage 2: the bar's items (on the Mac, buttons in the list column's own title row) and New Session's sheet.
    private func listColumnBar(_ column: some View) -> some View {
        withBarItems(column)
            .sheet(isPresented: $showNew) { NewChatView { session in newSessionStarted(session) } }
    }

    @ViewBuilder private func withBarItems(_ column: some View) -> some View {
        if columnHidesBar {
            column
        } else if #available(iOS 26.0, *) {
            column.pageToolbar { barItems }
        } else {
            column.pageToolbar { barItemsBeforeGlass }
        }
    }

    /// Stage 3: following the stack: the shell told where the page is, the path, the sidebar's pick and the Agents tab
    /// chosen again.
    private func listColumnFollowing(_ column: some View) -> some View {
        let workAtRoot: Bool = path.isEmpty && !searching
        let pickedRoot: SidebarPageRoot? = rootsMode ? unified?.root : nil
        return column
            // Searching is not the root either: the drawer would slide the page with the keyboard up and the field open.
            .onChange(of: workAtRoot, initial: true) { _, root in shell?.workAtRoot = root }
            .onChange(of: path) { _, p in stackPathChanged(to: p) }
            .onChange(of: pickedRoot) { _, root in sidebarRootPicked(root) }
            .background { AgentsRevealWatch { request in revealAgentsList(request) } }
    }

    /// Stage 4: taking what is asked for from outside, the list's first appearance and the assistant's switches.
    private func listColumnOpening(_ column: some View) -> some View {
        column
            .onChange(of: model.openChat, initial: true) { _, _ in openChatAsked() }
            .onChange(of: model.openPersonalAgent) { _, _ in openPersonalAgentAsked() }
            .onAppear { listAppeared() }
            .onChange(of: model.assistantSwitches) { assistantSwitched() }
    }

    /// The list column's bar items (`listColumnBar`): an empty middle while the shell's own bar floats over this one,
    /// else the page's own.
    @available(iOS 26.0, *)
    @ToolbarContentBuilder private var barItems: some ToolbarContent {
        if barFloatsOver {
            emptyMiddle.sharedBackgroundVisibility(.hidden)
        } else {
            pageItems
            #if os(iOS)
            // Where the system's Hide Sidebar was, in a glass circle of its own as that one: the column is slid
            // by a finger now (#4206).
            if showsHideList {
                ToolbarSpacer(.fixed, placement: .topBarTrailing)
                hideListItem
            }
            #endif
        }
    }

    /// `barItems` before iOS 26 (#6730): the bar has no glass behind its items to hide or to keep apart.
    @ToolbarContentBuilder private var barItemsBeforeGlass: some ToolbarContent {
        if barFloatsOver {
            emptyMiddle
        } else {
            pageItems
            #if os(iOS)
            if showsHideList { hideListItem }
            #endif
        }
    }

    /// The one sidebar's column hides its navigation bar (`agentsColumn`); its head and its Agents heading have the bar's
    /// buttons. Handed to the hidden bar all the same, UIKit was given them anew, their images looked up again, each time
    /// the column came back into the window: about a fifth of the main thread of every switch between the tabs of the
    /// open iPhone Duo or the iPad (#10303).
    private var columnHidesBar: Bool {
        #if os(iOS)
        unified != nil
        #else
        false
        #endif
    }

    /// The shell's own bar floats over this one (AgentsTopBar). Searching on a phone the field takes the bar's row: no
    /// title under it either.
    private var barFloatsOver: Bool { shell != nil || (ownsTop && header.up) }

    private var emptyMiddle: some ToolbarContent {
        ToolbarItem(placement: .principal) { Color.clear.frame(width: Theme.Size.hairline) }
    }

    @ToolbarContentBuilder private var pageItems: some ToolbarContent {
        // Not on the Mac (#907): the connection state is at the foot of the window's sections column (and
        // the page's while that is hidden), and holding the bar's middle this empty item pushed New Session
        // out of the list column, an empty stretch to its left over the conversation. Without it the
        // button sits at the list column's trailing edge, by the conversation, as Mail's compose does.
        ToolbarItem(placement: .principal) { ConnectionTitle() }
        // On the Mac the shell shows it, next to its sidebar button (MacShell).
        ToolbarItem(placement: .topBarLeading) { AgentsListMenu(actions: menuActions) }
        if showsPersonalEntry {
            ToolbarItem(placement: .topBarTrailing) {
                Button { openFromList(PersonalAgentsRoute()) } label: { Label("Bots", systemImage: Theme.Icon.personalAgents) }
                    .accessibilityIdentifier("agents.personal")
            }
        }
        if SecondaryLayout<AgentDirectoryPlacement>(model.hub).shows(.newAgent) {
            ToolbarItem(placement: .topBarTrailing) {
                Button { newSession.wrappedValue = true } label: { Label("New Session [Chats View 58e21b]", systemImage: Theme.Icon.compose) }
            }
        }
    }

    #if os(iOS)
    private var showsHideList: Bool { widthClass == .regular && unified == nil }
    private var hideListItem: some ToolbarContent { ToolbarItem(placement: .topBarTrailing) { SplitHideListButton() } }
    #endif

    /// `path` became empty, or not (`listColumnProbes`).
    private func backAtList(_ atList: Bool) {
        // Back at the list: the field shows what the results are for again (set it anew, the field is empty).
        guard atList, let q = searchedBeforePush else { return }
        searchedBeforePush = nil
        query = ""
        DispatchQueue.main.async { query = q }
    }

    /// New Session's sheet started an agent: the sheet closes and that agent's chat opens (`listColumnBar`).
    private func newSessionStarted(_ session: Session) {
        showNew = false
        openFromList(session.key)
    }

    /// The stack's path changed to `p` (`listColumnFollowing`).
    private func stackPathChanged(to p: NavigationPath) {
        #if os(iOS)
        // The Sidebar layout on a phone: what the drawer's list opened is in front, the drawer goes (#6332).
        if let unified, widthClass != .regular, !p.isEmpty { unified.drawer.close() }
        #endif
        spaceAt = spaceAt.filter { $0.key < p.count }
        // Back at the list: next launch starts here. Not the Persona tab's page (#4206): its path is Persona's.
        if p.isEmpty, !agentsRootInFront, !leaving, takesAgents { model.rememberAgentVisit(nil); model.chatSwitched = [:] }
    }

    /// The sidebar picked another root, or none (`listColumnFollowing`).
    private func sidebarRootPicked(_ root: SidebarPageRoot?) {
        guard let root else { return }
        #if os(iOS)
        // A phone's drawer: the page under it was replaced, the drawer goes (#6332).
        if let unified, widthClass != .regular, root.value != nil { unified.drawer.close() }
        if !leaving, unified?.part == .whole {
            foldNav?.recordSidebarAgent(root.value?.base as? SessionKey, tree: builtTree, shown: shownTree)
        }
        #endif
        // Back at the conversation or a place: no Agent's page in front, the next launch starts at the conversation.
        if path.isEmpty, !agentsRootInFront, !leaving, takesAgents { model.rememberAgentVisit(nil); model.chatSwitched = [:] }
    }

    /// An explicit Agents-tab selection asked for the list (`AppModel.agentsListReveal`, `listColumnFollowing`).
    private func revealAgentsList(_ request: Int) {
        // The Sidebar layout: Agents is a part of the sidebar, not a page: choosing it shows that part, and
        // the page beside it stays (#6332). The Persona tab's page leaves it to the Agents tab's (#4206), which
        // goes back to its list as the Separate layout's did.
        if unified?.part == .persona { return }
        if let unified, unified.part == .whole {
            #if os(iOS)
            if widthClass != .regular { unified.drawer.open() } // on a phone the sidebar is the drawer
            #endif
            unified.scrollToAgents?()
            return
        }
        let previousPath = path
        let previousRoot = unified?.root
        stackStill.whenStill {
            // A newer targeted open wins, even if the stable-stack opener already consumed it (with roots, an
            // Agent picked meanwhile changes the root, not the path).
            guard !leaving, model.agentsNavigationRevision == request, path == previousPath, unified?.root == previousRoot,
                  model.openChat == nil, model.openPersonalAgent == nil else { return }
            spaceAt = [:]
            if rootsMode, let unified { unified.forget(path: $path) } else if !path.isEmpty { path = NavigationPath() }
        }
    }

    /// `model.openChat` changed, or is there as the list comes in (`listColumnOpening`).
    private func openChatAsked() {
        // Not before the list is on screen: a push into a stack whose root has not appeared yet built the
        // chat three times (a TabView launch onto a chat, `-openSession` / a notification: items
        // read three times, `-openUploadDemo` uploading twice, #2061). The list's appearing opens it.
        if rootShown { takeOpenChat() }
    }

    /// `model.openPersonalAgent` changed (`listColumnOpening`).
    private func openPersonalAgentAsked() {
        if rootShown { takeOpenPersonalAgent() } // held back as `openChat` is (above)
    }

    /// The list column appeared (`listColumnOpening`).
    private func listAppeared() {
        if !rootShown {
            rootShown = true
            // Asked for before the list was there (above): a turn later, as the remembered chat below.
            if model.openChat != nil { DispatchQueue.main.async { takeOpenChat() } }
            if model.openPersonalAgent != nil { DispatchQueue.main.async { takeOpenPersonalAgent() } }
        }
        // A new tree (RootView swaps the shell and the tabs when the width class changes while the app is
        // active: iPhone Duo folded or opened; iOS's snapshots on the way to the background did it too
        // until #2836, 2026-11-04) starts at the list: open the chat that was open, as a launch does
        // (AppModel.init). Back at the list it is forgotten (rememberChat(nil) above). A turn later: the
        // split of the tree going away empties the paths as it goes, and a push made in the same update
        // did not show. The old tree's page, living on a moment, leaves it to this one (`leaving`).
        // Still the same chat a turn later: going back runs onAppear before onChange(path) forgets it (#1868).
        // Not over a personal agent's conversation asked for (#4519): that one is what the app came up for.
        if takesAgents, path.isEmpty, model.openChat == nil, model.openPersonalAgent == nil, model.selectedTab == .chats,
           (!rootsMode || unified?.root == .conversation),
           let v = model.agentVisit {
            let request = model.agentsNavigationRevision
            DispatchQueue.main.async {
                if path.isEmpty, model.openChat == nil, model.openPersonalAgent == nil,
                   model.selectedTab == .chats, (!rootsMode || unified?.root == .conversation),
                   model.agentsNavigationRevision == request,
                   model.agentVisit == v, !leaving {
                    model.openChat = SessionKey(path: v)
                }
            }
        }
        if model.debugShowNewChat { model.debugShowNewChat = false; newSession.wrappedValue = true }
        #if DEBUG
        // `-openMachinePage <machine id>` (with `-tab dev`): that machine's projects.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openMachinePage") { openFromList(MachineRoute(id: m)) }
        // `-openTerminalsPage all|<machine path>` (with `-tab dev`): Terminals (#4754), every computer's or one's.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openTerminalsPage") {
            openFromList(TerminalsRoute(machine: m == "all" ? nil : m))
        }
        // `-openMonitor all|<machine id>` (with `-tab dev`): Machines, or one machine's page.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openMonitor") {
            if m == "all" { openFromList(MachineListRoute(section: .computers)) } else { openFromList(MachineDetailRoute(id: m)) }
        }
        #endif
        if !machineFilter.isEmpty, !model.machines.isEmpty, model.machine(MachineRef(path: machineFilter)) == nil { machineFilter = "" }
    }

    /// Another assistant is current, and the list is its agents now: a computer picked in the menu that is
    /// not one of its own would leave the list empty, and what was pushed from the list (a chat, a space, a
    /// computer) is the assistant before's (`listColumnOpening`).
    private func assistantSwitched() {
        if !machineFilter.isEmpty, !model.scopedMachines(inFront: false).contains(where: { $0.ref.path == machineFilter }) { machineFilter = "" }
        // The Agents tab's root was the assistant before's too (the other pages forget theirs in `AssistantView`),
        // unless it is one of this assistant's: a chat asked for at launch is opened before the demo or the paired
        // assistant is set, and the first switch took it away again.
        if rootsMode, unified?.part == .agents, let unified {
            if !rootIsCurrentAssistants(unified.root) { unified.forget(path: $path, keepingAsked: true) }
        } else if !path.isEmpty { path = NavigationPath() }
    }

    /// The list column: the Agents list, or in the Sidebar layout the whole sidebar around it (#6332).
    @ViewBuilder private var agentsColumn: some View {
        #if os(iOS)
        if let unified {
            UnifiedSidebarColumn(state: unified) { rows in agentsList(rows: rows) }
                .toolbarVisibility(.hidden, for: .navigationBar)
        } else if ownsTop, listWaits {
            AgentsListPending { listBuilt = true }
        } else if let agentConsoleMode {
            VStack(spacing: 0) {
                AgentConsoleModePicker(mode: agentConsoleMode)
                agentsList(rows: nil).onAppear { listBuilt = true }
            }
        } else {
            agentsList(rows: nil).onAppear { listBuilt = true }
        }
        #else
        agentsList(rows: nil)
        #endif
    }

    private func agentsList(rows: AssistantSidebar?) -> AgentsList {
        #if os(iOS)
        let refreshPersonal: (() async -> Void)? = { [personalEntry, model] in
            if let api = model.api { await personalEntry.refresh(api) }
        }
        #else
        let refreshPersonal: (() async -> Void)? = nil
        #endif
        return AgentsList(path: listPushPath, spaceAt: $spaceAt, query: $query, searching: $searching,
                          searchedBeforePush: $searchedBeforePush, showNew: newSession, menuActions: menuActions, ownsTop: ownsTop,
                          showsPersonalEntry: showsPersonalEntry, personalCount: personalCount, listedBotChats: listedBotChats,
                          refreshPersonalEntry: refreshPersonal, beginSearch: beginSearch, sidebarRows: rows)
    }

    /// The chat asked for from outside the list (a notification, a launch onto it): open, and the request taken.
    /// Not while the stack is still moving (a back swipe under the finger or let go, a pop or push on its way): set then,
    /// the path and the stack fell apart, the stack left with a page of nothing over the list under the shell's bar,
    /// which shows at the root only (#1941, AgentsPushPopRaceTests). Once it is still, at once.
    private func takeOpenChat() {
        guard model.openChat != nil, takesAgents else { return }
        stackStill.whenStill { pushOpenChat() }
    }

    private func pushOpenChat() {
        guard let key = model.openChat, !leaving else { return }
        spaceAt = [:] // the chat is the first page now, no space page under anything (as `openFromList`)
        if rootsMode, let unified {
            unified.select(.page(AnyHashable(key)), path: $path)
            unified.askedFromOutside = .page(AnyHashable(key)) // what the app came up for: kept through an assistant switch
        } else {
            listPushPath.wrappedValue = NavigationPath([key])
        }
        #if DEBUG
        // `-openOverSpace YES` with `-openSession`: the chat on its space's page, a page under it (its ‹, #1337).
        if UserDefaults.standard.bool(forKey: "openOverSpace") {
            Task {
                try? await Task.sleep(for: .seconds(3)) // the session list may not be in yet
                guard let space = model.session(key)?.spaceKey else { return }
                var under = NavigationPath()
                under.append(SpaceRoute(id: space))
                under.append(key)
                path = under
                spaceAt = [0: space]
            }
        }
        #endif
        model.openChat = nil
    }

    /// A tap on the field in the list's row: the floating field takes its place and the keyboard, then comes up into
    /// the bar's row (`riseSearch`): the first keyboard of a launch takes a moment to load, and an animation started
    /// before it jumped by what that moment would have shown. Never stuck below if the keyboard does not come.
    private func beginSearch() {
        guard !searching, !header.floating else { return }
        header.measureListTop()
        #if DEBUG
        SearchTrace.shared.note("begin listTop=\(header.listTop) scrolled=\(header.scrolled)")
        #endif
        header.motion = 0
        header.rising = true
        let start = header.startSearch()
        DispatchQueue.main.asyncAfter(deadline: .now() + 1) { riseSearch(start) } // no keyboard came
    }

    /// The floating field has the keyboard: up into the bar's row.
    private func riseSearch(_ start: UUID?) {
        let listInFront = path.isEmpty && ownsTop && !leaving && model.selectedTabNow == .chats
        guard !searching, header.completeSearchStart(start, listInFront: listInFront) else { return }
        var still = Transaction()
        still.disablesAnimations = true
        withTransaction(still) { searching = true }
        // Laid out for searching once the list has slid up with it (`ListShift.arrived`).
        header.rising = true
        withAnimation(Theme.Motion.state) { header.up = true }
    }

    /// 「取消」: the whole list again, at once (results and list drawn together ghosted), from its top with the field out;
    /// the field goes back down into the row, the shell's bar fading back as it goes.
    private func endSearch() {
        var still = Transaction()
        still.disablesAnimations = true
        withTransaction(still) { query = "" }
        if header.cancelPendingSearch() { return }
        // Laid out at rest again, drawn where it is (shifted up by the difference), then down with the field.
        header.setCompact(false)
        // A turn later, once the whole list is in and laid out again.
        DispatchQueue.main.async {
            header.showField()
            header.measureListTop()
            #if DEBUG
            SearchTrace.shared.note("end listTop=\(header.listTop) scrolled=\(header.scrolled)")
            #endif
            withTransaction(still) { searching = false }
            withAnimation(Theme.Motion.state) { header.up = false } completion: { if !searching { header.floating = false } }
        }
    }

    /// A space page from a page already open (a chat's Space menu): on top of it.
    private func pushSpace(_ id: String) {
        path.append(SpaceRoute(id: id))
        spaceAt[path.count - 1] = id
    }

    /// Something opened from here (a new chat, a debug page): it replaces the detail column, or pushes onto the list.
    private func openFromList(_ value: some Hashable) {
        if rootsMode, let unified {
            // The page's root (#8359): replaced, not pushed. A space at the root is under index -1 (`openSpace`).
            spaceAt = (value as? SpaceRoute).map { [-1: $0.id] } ?? [:]
            unified.select(.page(AnyHashable(value)), path: $path)
            return
        }
        spaceAt = (value as? SpaceRoute).map { [0: $0.id] } ?? [:]
        path = NavigationPath([value])
    }

    /// The Sidebar layout's root is something the Agents list opened (an Agent's chat, a space…), not the conversation
    /// or a place (#8359).
    /// The Agents tab's root may stay with the assistant in front: nothing picked, an Agent's chat on one of its computers,
    /// or one not known yet (asked for at launch, before the session list is in): only a root known to be another
    /// assistant's goes.
    private func rootIsCurrentAssistants(_ root: SidebarPageRoot) -> Bool {
        guard let value = root.value else { return true }
        guard let key = value.base as? SessionKey else { return false }
        guard let session = model.session(key) else { return true }
        let machines = model.scopedMachines(inFront: false)
        return machines.isEmpty || machines.contains { $0.ref == session.machineRef }
    }

    private var agentsRootInFront: Bool {
        guard rootsMode, let root = unified?.root else { return false }
        return root.value != nil && root.place == nil
    }

    /// A personal agent's conversation asked for from outside (a Spotlight result, #4519): once the stack is still, as
    /// `takeOpenChat`.
    private func takeOpenPersonalAgent() {
        guard model.openPersonalAgent != nil, takesAgents else { return }
        stackStill.whenStill { pushOpenPersonalAgent() }
    }

    /// Over the personal agents list, as a tap there opens it: its ‹ goes back to that list. Through `pushing`, so an
    /// open search closes first. The chat the path held is forgotten: the path does not pass through empty on the way,
    /// and a rebuilt list or the next launch would bring that chat back over this conversation.
    private func pushOpenPersonalAgent() {
        guard let session = model.openPersonalAgent, !leaving else { return }
        model.rememberAgentVisit(nil)
        spaceAt = [:]
        if rootsMode, let unified {
            // The Bots page is the root (#8359), the conversation pushed on it: its ‹ goes back to that list.
            unified.select(.page(AnyHashable(PersonalAgentsRoute())), path: $path)
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { path = NavigationPath([session]) }
            model.openPersonalAgent = nil
            return
        }
        var under = NavigationPath()
        under.append(PersonalAgentsRoute())
        under.append(session)
        pushing.wrappedValue = under
        model.openPersonalAgent = nil
    }
}

/// The Agents list itself: what follows the hub's pushes (`ChatsView` holds the navigation and the toolbar).
struct AgentsList: View {
    @State var workspaceCatalog = WorkspaceCatalog()
    @State var openedWorkspace: String? = nil
    @State var creatingChild: HostWorkspace? = nil
    @State var createdWorktree: HostWorkspace? = nil
    @State var startingWorktree: HostWorkspace? = nil
    @State var startingProject: AgentProjectFolder? = nil
    @State var renamingWorktree: HostWorkspace? = nil
    /// The Orca worktree whose Delete Worktree… sheet is open (#17056).
    @State var deletingWorktree: WorktreeDeletionTarget? = nil
    /// iPhone Duo's bars down the side: the shell's bar is the side rail, and the list needs no room for it at its top.
    @Environment(\.shellRailEdge) var railEdge
    static let emptyMessage = String(localized: "Start an agent on any of your computers, then follow it live and take over from your phone.")
    /// No computer yet (a hub with machines_add): as the machines page says it (docs/assistant/onboarding.md 4.5「Rewriting empty states」).
    static let emptyNoComputerTitle = String(localized: "No computers yet")
    static let emptyNoComputerMessage = String(localized: "Add one and Persona can work on it for you.")
    @Environment(AppModel.self) var model
    @Environment(\.shell) var shell
    @Environment(\.agentConsole) var agentConsole
    /// The list's own column: regular beside the iPad's split; on a phone's split (iPhone Duo open) the sidebar column
    /// reads compact while the page is regular (#1971). `pushedOver` goes by `ownsTop` instead (#3680).
    @Environment(\.horizontalSizeClass) var widthClass
    @Binding var path: NavigationPath
    @Binding var spaceAt: [Int: String]
    @Binding var query: String
    @Binding var searching: Bool
    @Binding var searchedBeforePush: String?
    @Binding var showNew: Bool
    var menuActions: AgentsListMenu.Actions
    /// A phone: the page's own top (`AgentsHeader`), not the system's search.
    var ownsTop: Bool
    var showsPersonalEntry: Bool
    /// How many personal agent conversations there are, for their group's heading (nil while unknown).
    var personalCount: Int?
    /// Open Home Chats of bots that currently have a visible row in Bots (#42034).
    var listedBotChats: Set<SessionKey> = []
    var refreshPersonalEntry: (() async -> Void)? = nil
    var beginSearch: () -> Void
    /// The Sidebar layout (#6332): the Persona sidebar's rows (the pages, Persona's chats), held above the Agents, which
    /// get a heading of their own with the list's ⋯, Bots and New Session (`UnifiedSidebarColumn`).
    var sidebarRows: AssistantSidebar? = nil
    @Environment(\.unifiedSidebar) var unified
    /// The split it is in (the Sidebar layout on a phone: the drawer's, `SplitDetail.drawer`).
    @Environment(\.splitDetail) var split

    @State var searchClose = SearchCloseWatcher()
    @Environment(AgentsHeader.self) var header
    /// Laid out for searching (`AgentsHeader.compact`).
    var compactTop: Bool { ownsTop && header.compact }
    // What the list keeps is read by the keys and rules Forward To reads it by too (`AgentListSettings`, #28723); the
    // machine menu and Search In are read here as well, for the controls that show them.
    @StoredValue(AgentListSettings.machineKey) var machineFilter = ""
    /// What the search reads (#7443; the ⋯ menu's Search In), applied only while something is searched.
    @StoredValue(AgentSearchScope.key) var searchScope: AgentSearchScope = .all
    /// The group the list shows when narrowed: the current hub's (`HubFilter.shown`, #11657).
    var hubFilter: String { AgentListSettings.hubFilter(model) }
    /// The grouping in use (`DevGrouping.resolved`), by repository first (#2108).
    var grouping: DevGrouping { AgentListSettings.grouping(console: agentConsole) }
    /// The order in use: the hub's where it keeps one (#21953), else this device's (`AgentSort`).
    var sort: AgentSort { AgentListSettings.sort(model) }
    /// Compact List: one line per agent.
    @StoredValue("dev.compact") var compact = false
    /// How a row with the agent's latest words is drawn otherwise (#2530, Settings › Appearance › Layout).
    @StoredValue(AgentRowStyle.key) var rowStyle: AgentRowStyle = .standard
    /// Folded sections (spaces, machines, states), one id per line.
    @StoredValue("dev.folded") var foldedList = ""
    /// The notice that read rows now stay (`seenRowsNotice`, #12514) was closed, or the choice made in Settings.
    @StoredValue(SeenRows.noticedKey) var seenRowsNoticed = false
    /// Whether the user manually picked the experimental Highlights tab (#18803, #18885); never auto-enabled.
    @StoredValue(AgentHighlightsTab.storedSelectionKey) var storedHighlightsSelected = false
    @State var quick: AgentFilter = .all
    @State var directorySearchRequested = false

    var directoryLayout: SecondaryLayout<AgentDirectoryPlacement> { SecondaryLayout(model.hub) }
    var showsDirectorySearch: Bool {
        directoryLayout.shows(.search) || (directoryLayout.choice(.search) == .more && directorySearchRequested)
    }
    @State var highlights = AgentHighlightsStore()
    @State var highlightsFolded: [String: Bool] = [:]
    @State var highlightsFocusedExpanded = false
    @State var showHiddenDirectories = false
    @State var paginationArmed = false

    var highlightsOffered: Bool {
        model.agentsHighlightsEnabled && !highlights.isUnsupported && !agentConsole
    }

    var showingHighlights: Bool {
        AgentHighlightsTab.isShowing(enabled: model.agentsHighlightsEnabled,
                                     unsupported: highlights.isUnsupported,
                                     selected: storedHighlightsSelected,
                                     agentConsole: agentConsole)
    }

    var selectedHub: String? { AgentListSettings.selectedHub(model) }

    /// What this open list holds on top of what it keeps (`AgentListSettings.Live`).
    var live: AgentListSettings.Live {
        .init(console: agentConsole, quick: quick, query: query, scope: appliedScope, kept: kept, includeHidden: showHiddenDirectories,
              revealAgentIntroducedUnread: showHiddenAgentIntroduced,
              botsShown: showsPersonalEntry, listedBotChats: listedBotChats)
    }

    var listQuery: SessionListQuery { AgentListSettings.listQuery(model, live: live) }
    /// Under a quick filter, the agents it showed stay until it is chosen again: one opened from Unread is seen now
    /// but keeps its place, so the next one is still right below it.
    @State var kept = Set<SessionKey>()
    /// Per-visit inline toggle inside Unread to temporarily reveal hidden agent-introduced sessions.
    @State var showHiddenAgentIntroduced = false
    @State var expandedQuiet = Set<String>()
    @State var expandedIdle = Set<String>()
    /// The agents whose Subtasks are open (`CodexTasks`), and, searching, those whose found subtasks were folded.
    @State var expandedTasks = Set<SessionKey>()
    @State var foldedFound = Set<SessionKey>()
    @State var renamingSpace: SpaceGroup? = nil
    @State var renamingSession: Session? = nil
    @State var closingSession: Session? = nil
    @State var deletingSession: Session? = nil
    @State var linkingSession: Session? = nil
    @State var linkingSpace: SpaceGroup? = nil
    /// A card on no session, open in a sheet of its own (#4059): it has no chat to go to.
    @State var answering: Interaction? = nil
    /// The long-press menu's actions on a row (not observed: see `AgentRowMenu`).
    @State var rowActions = AgentMenuHandlers()
    /// Opens an unread folded side session in one tap (`\.openUnreadSide`): the same object for the list's life (#13524).
    @State var sideOpener = SideSessionOpener()
    @State var takeoverCoordinator = CodexTakeoverCoordinator()
    /// The agents, the questions and the machines the list shows (`AgentsFeed`): held still while it is scrolled or
    /// out of sight.
    @State var feed = AgentsFeed()
    #if DEBUG && os(iOS)
    @State var sortShadow = AgentSortShadowObserver()
    #endif

    /// The machines and agents the rows name, as the body last saw them (`Lookup`).
    @State var lookup = Lookup()
    /// Machines whose herdr does not run: a row with Start each (#1916).
    @State var herdr = HerdrWatch()

    /// A page pushed over the list. Whether it is out of sight for another reason (the shell's other page, another tab)
    /// is `AgentsCoverWatch`'s to read, not this body's (#5438). Goes by the page's layout (`ownsTop`), not this column's
    /// width class: the split's sidebar column reads compact on a phone (#1971), and on iPhone Duo open the list beside
    /// a chat opened in code (the one remembered at launch, a card, New Session, a worktree line) was held as out of
    /// sight: its last lines, order and new agents stopped coming in (#3680).
    var pushedOver: Bool {
        ownsTop && !path.isEmpty
    }

    var sessions: [Session] { feed.following ? feed.sessions : model.sessionLists.sessions }

    var machines: [Machine] { feed.following ? feed.machines : model.scopedMachines() }
    /// What the rows read (a machine's name, an agent's label), filled by each run of the body and not observed. SwiftUI
    /// tracks what each row of a `List` read when it was last drawn: a row that asked the model for its machine went on
    /// following the machines while the list was held, was drawn again by the next push, and the `List` measured its
    /// rows anew mid-glide (the content jumped by the difference from its estimate).
    final class Lookup {
        var machines: [MachineRef: Machine] = [:]
        var sessions: [SessionKey: Session] = [:]
        var scopes: [String: RuntimeSessionLists.Scope] = [:]
        var projection: AgentListProjection?
        /// The Needs You section's rows (`AgentsNeedsYou`), which its filter counts too: sessions, not cards.
        var needsYou: Int?

        func update(_ projection: AgentListProjection) {
            guard self.projection?.identity != projection.identity else { return }
            self.projection = projection
            machines = projection.machinesByRef
            sessions = projection.sessionsByKey
            scopes = projection.scopes
        }
    }

    func machine(_ ref: MachineRef) -> Machine? { lookup.machines[ref] }

    var showsHerdrNotices: Bool { query.isEmpty && model.connection.shown == .online && (!herdrStopped.isEmpty || !orcaStopped.isEmpty) }

    /// Beside the split (the Mac): the 「herdr 没在运行」 rows under the filter bar, not as the list's first section, which
    /// a grouped list pads above for a header (an empty band between the bar and the row; `docs/lessons/macos.md`).
    var herdrNoticesAbove: some View {
        VStack(spacing: 0) {
            ForEach(herdrStopped) { m in
                HerdrNoticeRow(machine: m, watch: herdr)
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.s)
                Divider().padding(.leading, Theme.Space.page)
            }
            ForEach(orcaStopped) { machine in
                OrcaNoticeRow(machine: machine)
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.s)
                Divider().padding(.leading, Theme.Space.page)
            }
        }
    }

    var orcaStopped: [Machine] {
        machines.filter { machine in
            OrcaNoticeRow.stopped(machine) && (machineFilter.isEmpty || machine.ref.path == machineFilter) &&
                (!model.isMultiHub || HubFilter.matches(hubFilter, machine.group))
        }
    }

    /// The machines with a 「herdr 没在运行」 row, under the machine menu and the group of hubs shown.
    var herdrStopped: [Machine] {
        machines.filter { m in
            herdr.stopped.contains(m.ref) && HerdrWatch.watched(m) && (machineFilter.isEmpty || m.ref.path == machineFilter) &&
                (!model.isMultiHub || HubFilter.matches(hubFilter, m.group))
        }
    }
    func session(_ key: SessionKey) -> Session? { lookup.sessions[key] }

    /// The scope the list applies. The Sidebar layout's field (chats and Agents) names no scope: Full Text there
    /// (`AgentsListMenu`).
    var appliedScope: AgentSearchScope {
        unified == nil ? searchScope.applied(query: query, searching: searching) : .all
    }

    /// Small value inputs, not a fingerprint of the inventory. Paging counts and preferences remain partitioned.
    func projectionSettings() -> AgentListProjection.Settings { AgentListSettings.projection(model, live: live) }

    func listProjection() -> AgentListProjection {
        let settings = projectionSettings()
        let partitions = AgentListProjectionCache.partitions(model)
        let follows = feed.following && feed.hasPartitions(partitions)
        let asks = ChildSessions.asks(model.aggregatePendingInteractions)
        let key = AgentListProjectionCache.Key(revision: feed.revision, partitions: partitions, settings: settings,
                                               workspaceRevision: workspaceCatalog.revision, asks: asks)
        return feed.projection.resolve(key, immediate: !follows || feed.immediateRevision == key.revision,
            input: { .init(sessions: follows ? feed.sessions : model.sessionLists.sessions,
                           machines: follows ? feed.machines : model.scopedMachines(), settings: settings,
                           workspaces: workspaceCatalog.workspaces, asks: asks) },
            valid: { key in
                key.revision >= feed.immediateRevision && AgentListProjectionCache.partitions(model) == key.partitions &&
                    projectionSettings() == key.settings && workspaceCatalog.revision == key.workspaceRevision &&
                    key.asks == asks
            },
            canPublish: { key in feed.mayPublish(key.revision) },
            willPublish: { feed.reader.willChange() })
    }

    @discardableResult
    func shadowSubmit(active: [SpaceGroup], quiet: [SpaceGroup]) -> Int {
        #if DEBUG && os(iOS)
        guard sortShadow.enabled else { return 0 }
        let snapshot = shadowPresentation(active + quiet)
        sortShadow.submit(feed: feed, settings: projectionSettings(), presentation: snapshot)
        return 0
        #else
        return 0
        #endif
    }

    #if DEBUG && os(iOS)
    func shadowPresentation(_ groups: [SpaceGroup]) -> AgentSortPresentation {
        guard sortShadow.enabled else { return .init() }
        var result = AgentSortPresentation(folded: folded, expandedIdle: expandedIdle,
                                           expandedQuiet: expandedQuiet, compact: compact)
        let settings = projectionSettings()
        for group in groups where group.bounded {
            result.bounded.insert(group.id)
            if let counts = model.sessionLists.aggregate(AgentListProjection.aggregateScope(group, settings: settings)) {
                result.aggregate[group.id] = counts
            }
        }
        return result
    }
    #endif

    func withAggregate(_ group: SpaceGroup) -> SpaceGroup {
        guard group.bounded, let scope = lookup.scopes[group.id] else { return group }
        var group = group
        group.aggregate = model.sessionLists.aggregate(scope)
        return group
    }

    /// The agents the machine menu and the search leave, as the current publication last derived them.
    var base: [Session] { listProjection().base }

    var folded: Set<String> { Set(foldedList.split(separator: "\n").map(String.init)) }

    /// Folded as shown: a search opens every folded section, so no match hides behind a fold (folded spaces showed
    /// only their header, and the agent searched for was not there to open; quiet spaces and idle rows already open).
    /// Sections that start folded: By Status's Seen is the long tail. For them the saved list holds "!<id>" once opened.
    static let foldedByDefault: Set<String> = ["state/idle"]
    /// Sections whose default depends on what they hold (Started Manually and Unassigned, `TodoAgentGroup.folded`): the
    /// saved list holds "<id>" or "!<id>" once the user chose, nothing until then (#1836, #6458).
    static let foldedByChoice: Set<String> = ["todo:none", "todo:manual"]

    /// Starts folded: `foldedByDefault`, and a working tree's「N 个子项」(#3075).
    static func foldsByDefault(_ id: String) -> Bool {
        foldedByDefault.contains(id) || id.hasSuffix(RepoTree.childFoldSuffix) || id.hasSuffix(RepoTree.agentsFoldSuffix)
    }

    func isFolded(_ id: String, otherwise fallback: Bool = false) -> Bool {
        guard query.isEmpty else { return false }
        if Self.foldedByChoice.contains(id) { return folded.contains(id) || (fallback && !folded.contains("!" + id)) }
        return Self.foldsByDefault(id) ? !folded.contains("!" + id) : folded.contains(id)
    }

    func setFolded(_ ids: Set<String>) { foldedList = ids.sorted().joined(separator: "\n") }

    /// `ids` folded (true) or open, on top of what is saved.
    func folding(_ ids: some Sequence<String>, _ fold: Bool, in f: Set<String>) -> Set<String> {
        var f = f
        for id in ids {
            if Self.foldedByChoice.contains(id) {
                f.remove(id)
                f.remove("!" + id)
                f.insert(fold ? id : "!" + id)
                continue
            }
            let key = Self.foldsByDefault(id) ? "!" + id : id
            let marks = Self.foldsByDefault(id) ? !fold : fold // a default-folded section marks being open
            if marks { f.insert(key) } else { f.remove(key) }
        }
        return f
    }

    /// `shown`: whether it is folded on screen when that is not `isFolded(id)` alone (Unassigned's own default), so a
    /// tap always flips what is seen.
    func toggleFold(_ id: String, shown: Bool? = nil) {
        Haptics.tap()
        feed.reader.keep(id)
        let f = folding([id], !(shown ?? isFolded(id)), in: folded)
        if shown ?? isFolded(id), let scope = lookup.scopes[id] { Task { await model.sessionLists.expand(scope) } }
        withAnimation(Theme.Motion.standard) { setFolded(f) }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentsList")
        #endif
        let projection = listProjection()
        let _ = lookup.update(projection)
        let base = projection.base
        let matching = projection.matching
        let filtered = projection.filtered
        let unpinned = projection.unpinned
        // Paging counts arrive per header: overlaid here (O(sections)), not a reason to derive the inventory again.
        let active = projection.active.map(withAggregate)
        let quiet = projection.quiet.map(withAggregate)
        let _ = shadowSubmit(active: active, quiet: quiet)
        let pinnedAgents = projection.pinnedAgents
        // One row per session that waits for the user, its cards under it (`AgentsNeedsYou`): the section, the Needs
        // You filter and the tab's badge count these rows.
        let cardSession = model.cardSessionResolver() // the same row for a card here as in the counts
        let waiting = AgentsNeedsYou.rows(
            cards: AgentsNeedsYou.cards(feed.following ? feed.interactions : model.scopedInteractions, session: { cardSession($0) ?? session($0) },
                                        machine: machineFilter, hub: model.isMultiHub ? hubFilter : nil,
                                        excluding: projection.omittedBotHomeKeys),
            waiting: AgentsNeedsYou.waiting(base)) // a folded child's card sits under its parent; a subtask the hub did not fold stays its own row
        let _ = (lookup.needsYou = waiting.count)
        let needsYou = quick == .all || quick == .needsYou ? waiting : []
        let interactions = needsYou.flatMap(\.cards)
        let unreadShown = projection.unread
        let byHost = projection.byHost
        let tree = projection.tree

        // What the ⋯ menu's actions act on, kept current without making the open menu a function of the list. Split by
        // machine, Collapse All still folds the spaces and repositories, not the machines: every one of them a line, the overview.
        let sectionsForMenu: [String] = {
            if grouping == .todo {
                return TodosLogic.buildTodoAgentGroups(sessions: unpinned, todos: TodoStore.shared.todos, isMuted: model.isMuted).map(\.key)
            }
            if grouping == .direction, let layout = directionLayout(unpinned.filter { $0.state.isLive }) { return layout.foldIDs }
            return projection.menuSections
        }()
        // The ⋯ menu's and the rows' actions are made in functions of their own (#25592): unoptimized, each closure made
        // here held a copy of this view on the stack, and the body's frame took the page past its budget.
        let _ = updateMenuActions(sections: sectionsForMenu)
        let _ = updateRowActions()

        #if os(iOS)
        let _ = bindAgentMenuActions()
        #endif

        // The list and the chain below are erased in a few places (#6735). Unoptimized, a function reserves a stack slot on
        // entry for every opaque intermediate of a modifier chain, each holding everything before it: ~45 modifiers
        // over the List made `observedAgentList` reserve 422 KB, and a Debug build on an iPhone (a 1 MB main-thread
        // stack, the simulator's is 8 MB) overflowed on every launch into Agents. An erased type is the same on every
        // update, so the list keeps its identity and state. `MainPagesStackTests` measures the page.
        observedAgentList(
            AnyView(agentList(base: base, filtered: filtered, unpinned: unpinned, pinnedAgents: pinnedAgents,
                              needsYou: needsYou, unreadShown: unreadShown,
                              agentIntroducedUnreadCount: projection.agentIntroducedUnreadCount,
                              hiddenAgentIntroducedUnreadCount: projection.hiddenAgentIntroducedUnreadCount,
                              active: active, quiet: quiet,
                              tree: tree, byHost: byHost, hasSearchResults: projection.hasSearchResults,
                              holdsSeen: !projection.heldSeen.isEmpty)),
            base: base, interactions: interactions, quiet: quiet, matching: matching, needsSeen: projection.needsSeen)
            .codexTakeoverDialogs(coordinator: takeoverCoordinator) { adopted in
                model.adopt(adopted)
                openFromList(adopted.key)
            }
    }

    @inline(never) func updateMenuActions(sections: [String]) {
        menuActions.update(sections: sections,
                           foldAll: {
                               if showingHighlights {
                                   var next = highlightsFolded
                                   for group in highlights.displayedGroups where group.kind != .needsYou {
                                       next[group.id] = true
                                           }
                                   highlightsFolded = next
                               } else {
                                   setFolded(folding($0, true, in: folded)); expandedQuiet = []
                                       }
                           },
                           unfoldAll: {
                               if showingHighlights {
                                   var next = highlightsFolded
                                   for group in highlights.displayedGroups where group.kind != .needsYou {
                                       next[group.id] = false
                                           }
                                   highlightsFolded = next
                               } else {
                                   setFolded(Set(Self.foldedByDefault.union(Self.foldedByChoice).map { "!" + $0 }))
                                       }
                           },
                           onMachines: { openFromList(MachineListRoute(section: .computers)) },
                           onHomeTerminal: { openFromList(HomeTerminalRoute()) },
                           onTerminals: { openFromList(TerminalsRoute()) },
                           onArchived: { openFromList(ArchivedAgentsRoute()) },
                           showingHidden: showHiddenDirectories,
                           toggleHidden: { showHiddenDirectories.toggle() },
                           onFind: { directorySearchRequested = true },
                           onNew: { showNew = true },
                           onFilter: { choose($0, base) })
    }

    @inline(never) func updateRowActions() {
        rowActions.update(rename: { renamingSession = $0 }, close: { closingSession = $0 }, linkTodo: { linkingSession = $0 },
                          delete: { deletingSession = $0 }, takeover: { session in
                              Task {
                                  if let adopted = await takeoverCoordinator.takeOver(session, model: model) {
                                      model.adopt(adopted)
                                      openFromList(adopted.key)
                                          }
                                      }
                          }, continueInNewSession: { session in
                              Task {
                                  if let adopted = await takeoverCoordinator.continueInNewSession(session, model: model) {
                                      model.adopt(adopted)
                                      openFromList(adopted.key)
                                          }
                                      }
                          })
    }

    #if os(iOS)
    func bindAgentMenuActions() {
        rowActions.navigate = { current, destination in
            switch destination {
            case .space:
                if let space = current.spaceKey { openFromList(SpaceRoute(id: space)) }
            default:
                AgentMenuRouting.shared.open(destination, at: current.key)
                openFromList(current.key)
            }
        }
        rowActions.openTodo = { session in
            if let id = session.todo?.id { openFromList(TodoDetailRoute(id: id)) }
        }
    }
    #endif

    // Opaque helper boundaries keep the same List/modifier tree while allowing
    // the minimum compiler to solve each expression independently.
    func agentList(base: [Session], filtered: [Session], unpinned: [Session], pinnedAgents: [Session],
                           needsYou: [AgentsNeedsYou.Row], unreadShown: [SessionKey], agentIntroducedUnreadCount: Int, hiddenAgentIntroducedUnreadCount: Int,
                           active: [SpaceGroup], quiet: [SpaceGroup],
                           tree: [RepoTree.Host], byHost: Bool, hasSearchResults: Bool, holdsSeen: Bool) -> some View {
        List {
            // The Sidebar layout (#6332): the pages and Persona's chats first, as the web sidebar has them over its Agents.
            if let sidebarRows {
                Section { sidebarRows }
                    .listSectionSeparator(.hidden)
                    // No sections' gap before the Agents heading: it stands as far below Persona's last row as Persona
                    // Chats below the pages', its own heading's room only (`SidebarHeadingBox`, #10551).
                    .listSectionSpacing(.custom(Theme.Space.flush))
            }
            // On a phone the filter bar is the list's first row: it scrolls with the list, so the search field can
            // fold away and come back on a pull (a bar pinned in the safe area stayed put under a folded search field,
            // leaving a blurred gap, TestFlight 35). Beside the split (regular width) it stays above the list; in the
            // Sidebar layout it is under the Agents' own heading, in the list.
            if widthClass != .regular || unified != nil {
                Section {
                    #if os(iOS)
                    if unified != nil { unifiedAgentsHeading }
                    #endif
                    if ownsTop {
                        // The room for the shell's bar and the search field above the filters (`AgentsHeader`).
                        AgentsHeaderRow(header: header, query: $query, begin: beginSearch, showsSearch: showsDirectorySearch) {
                            VStack(alignment: .leading, spacing: 0) {
                                filterBar(base)
                                machineFilterChip
                            }
                        }
                    } else {
                        // iPhone Duo open: the split's sidebar column reads compact, but the page is regular and its
                        // search is the system's drawer (`AgentsSystemSearch`): the filters alone, no second field (#1971).
                        VStack(alignment: .leading, spacing: 0) {
                            filterBar(base)
                            machineFilterChip
                        }
                    }
                }
                    .listRowBackground(Color.clear)
                    .listRowInsets(EdgeInsets())
                    .listRowSeparator(.hidden)
                    .id("agents.controls")
            }
            if !model.desktops.isEmpty && query.isEmpty {
                Section { DesktopPresenceRow() } // 「Mac 上的 Persona 已登录」, WeChat's line over its chats
            }
            if model.hubNotice != nil && query.isEmpty {
                Section { HubNoticeRow() } // the hub's version: an update out, under way, or too old (docs/operations/hub-update.md)
            }
            if (widthClass != .regular || unified != nil) && showsHerdrNotices {
                // "MacBook's herdr is not running" with Start (#1916); beside the split they are under the filter bar (`herdrNoticesAbove`).
                ForEach(herdrStopped) { m in
                    Section { HerdrNoticeRow(machine: m, watch: herdr) }
                }
                ForEach(orcaStopped) { m in
                    Section { OrcaNoticeRow(machine: m) }
                }
            }
            if showingHighlights {
                highlightsContent(base: base)
            } else {
                // By Status draws it after its Error section, in the phases' order (#19617); every other grouping first.
                if grouping != .state { needsYouSection(needsYou) }

                if quick == .unread && agentIntroducedUnreadCount > 0 { AgentIntroducedUnreadSection(count: agentIntroducedUnreadCount, hiddenCount: hiddenAgentIntroducedUnreadCount, showing: $showHiddenAgentIntroduced, selectedHub: selectedHub, compact: compact, floating: floating) }

                if quick == .unread && !unreadShown.isEmpty {
                    Section {
                        Button {
                            model.markSeen(unreadShown)
                            kept = []
                        } label: {
                            if compact {
                                HStack(spacing: CompactList.gap) {
                                    ThemedIcon(Theme.Icon.success).font(CompactList.metaStrong).scaledFrame(width: CompactList.mark)
                                    Text(StateName.markAllSeen()).font(CompactList.title).lineLimit(1)
                                    Spacer()
                                    Text(StateName.count(.unread, unreadShown.count)).font(CompactList.meta).foregroundStyle(.secondary).lineLimit(1)
                                }
                            } else if floating {
                                HStack {
                                    Label(StateName.markAllSeen(), systemImage: Theme.Icon.success).lineLimit(1)
                                    Spacer()
                                    Text(StateName.count(.unread, unreadShown.count)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                }
                                .card(padding: Theme.Space.m)
                            } else {
                                HStack {
                                    Label(StateName.markAllSeen(), systemImage: Theme.Icon.success).lineLimit(1)
                                    Spacer()
                                    Text(StateName.count(.unread, unreadShown.count)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                }
                            }
                        }
                        .listRowInsets(compact ? CompactList.rowInsets : floating ? Self.capsuleInsets : nil)
                        .listRowBackground(floating ? Color.clear : nil)
                        .listRowSeparator(floating ? .hidden : .automatic)
                    }
                }

                if !pinnedAgents.isEmpty {
                    let pinnedKeys = pinnedAgents.map(\.key)
                    let canReorderPinned = pinnedAgents.count > 1
                    listSection {
                        // No state word: the dot and the name's color already say it.
                        ForEach(pinnedAgents) { s in
                            slotRow(s, context: true, inStateSection: true,
                                    pinnedOrder: canReorderPinned ? pinnedKeys : nil)
                        }
                        .onMove { model.movePinnedAgent(in: pinnedKeys, from: $0, to: $1) }
                    } header: {
                        SectionHeader(title: String(localized: "section.pinned", defaultValue: "Pinned"), count: nil, tone: StatusPalette.idle)
                    }
                }

                #if os(iOS)
                // The shell's way to the personal agents (#140): a group of its own above the computers' (#16769), only
                // over the whole list (not a quick filter's or a search's results, which it is not one of).
                if shell != nil, showsPersonalEntry, quick == .all, query.isEmpty {
                    Section {
                        AgentsPersonalHeading(count: personalCount) { openFromList(PersonalAgentsRoute()) }
                            .modifier(ButtonRowInsets(edges: Self.hostHeadingInsets))
                            .listRowBackground(Color.clear)
                            .listRowSeparator(.hidden)
                    }
                    .listSectionSpacing(.custom(0))
                }
                #endif

                if grouping == .recent {
                    recentSection(unpinned)
                } else if grouping == .todo {
                    todoSections(unpinned.filter { $0.state.isLive })
                } else if grouping == .direction {
                    directionSections(unpinned.filter { $0.state.isLive })
                } else if grouping == .state {
                    stateSections(unpinned.filter { $0.state.isLive }, needsYou: needsYou)
                } else if grouping == .machine {
                    machineSections(unpinned.filter { $0.state.isLive })
                } else if grouping == .app {
                    appSections(unpinned) // offline ones too, as the apps' sidebars list them
                } else if grouping == .repo {
                    repoSections(tree, byHost: byHost)
                } else {
                    spaceSections(active: active, quiet: quiet, byHost: byHost)
                }

                if !model.sessionLists.errors.isEmpty {
                    Section {
                        ForEach(model.sessionLists.errors, id: \.group) { error in
                            // What failed, and why: with several hubs, the row names the hub whose list did not load.
                            Label(model.isMultiHub ? String(localized: "\(model.groupName(error.group)): \(error.message)") : error.message,
                                  systemImage: Theme.Icon.error).foregroundStyle(Theme.danger)
                        }
                    }
                }
                if model.sessionLists.hasMore {
                    Section {
                        Button { Task { await model.sessionLists.next() } } label: {
                            Label("Load More", systemImage: Theme.Icon.disclosure).lineLimit(1)
                        }
                        .themedButton()
                        .frame(maxWidth: .infinity)
                        .accessibilityIdentifier("agents.nextPage")
                        .task(id: paginationArmed) { if paginationArmed { await model.sessionLists.next() } }
                    }
                    .listRowBackground(Color.clear)
                }

                if !hasSearchResults, !query.isEmpty {
                    // Nothing matches the search: not Start Your First Session with its New Session, which read as if the agents were gone.
                    Section {
                        EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Results for “\(query)”"),
                                       message: String(localized: "You can search space, tab and session titles and content. Try another word."))
                    }
                    .listRowBackground(Color.clear)
                } else if !hasSearchResults, appliedScope.isSearch(query: query) {
                    // An open search under Errors with nothing typed and no Agent with an error: the same, not the first-run screen.
                    Section {
                        EmptyStateView(symbol: Theme.Icon.success, title: String(localized: "No Agents with Errors"),
                                       message: String(localized: "Agents that stop with an error show up here."),
                                       action: (String(localized: "Show All"), { searchScope = .all }))
                    }
                    .listRowBackground(Color.clear)
                } else if !hasSearchResults, machineFilter.isEmpty, machines.isEmpty, model.canAddComputer {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.machines, title: Self.emptyNoComputerTitle, message: Self.emptyNoComputerMessage,
                                       action: (String(localized: "Add Computer"), { model.openAddComputer() }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                } else if !hasSearchResults {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.agents,
                                       title: machineFilter.isEmpty ? String(localized: "Start Your First Session") : String(localized: "No Sessions on This Machine"),
                                       message: Self.emptyMessage,
                                       action: (String(localized: "New Session [Chats View 58e21b]"), { showNew = true }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                } else if filtered.isEmpty, let st = quick.state {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.success, title: String(localized: "No Sessions: \(st.label)"),
                                       message: machineFilter.isEmpty ? String(localized: "Agents on your computers show up here when something happens.")
                                                                      : String(localized: "Agents on this machine show up here when something happens."),
                                       action: (String(localized: "Show All"), { choose(.all, base) }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                }
            }
        }
        #if os(iOS)
        // The one sidebar's column (#18438): what runs on down to its foot (the Needs You jump, the usage, New Chat) fades
        // out into the column's color instead of stopping flush against it, where the jump read as laid over the rows.
        // Here under the notice below, which floats at the list's foot over it; the fog's room at the list's end lets
        // the last row scroll clear of it. Elsewhere the list's own margin, as before.
        .overlay(alignment: .bottom) { if unified != nil { ListEdgeFog(edge: .bottom, color: UnifiedSidebar.columnColor) } }
        .contentMargins(.bottom, unified != nil ? ListEdgeFog.height : nil, for: .scrollContent)
        // The changed default said once (#12514, PRINCIPLES 1), when a read row first stays, with the way to change it
        // back: floating at the list's foot, not in the list, so no row moves when it comes or goes. A section at the
        // list's top, put in while the chat was open over it, moved the rows ~570 pt on the way back.
        .floatingFooter(over: listPage, shown: holdsSeen && !seenRowsNoticed && model.seenRows == .stay && query.isEmpty) {
            seenRowsNotice
                .padding(.horizontal, Theme.Space.page)
                .padding(.bottom, Theme.Space.sm)
        }
        #endif
    }

    func styledAgentList<Content: View>(_ list: Content, base: [Session], interactions: [Interaction]) -> some View {
        list
        .modifier(AgentsListStyle(capsules: floating, room: ownsTop && shell != nil && railEdge == nil && !compactTop, ownsTop: ownsTop))
        // Between the two layouts, slid with the field (`AgentsHeader.compact`); the page's color behind it.
        .modifier(ListShift(progress: ownsTop && header.up ? 1 : 0, compact: ownsTop && header.compact,
                            shift: AgentsHeader.shift(shell: shell != nil)) { [header] in
            // Up: laid out for searching, where it is drawn already.
            if header.rising, searching { header.setCompact(true) }
        })
        // Keep the phone's first row close to the bar: the grouped list's default first-section margin otherwise. The
        // room between the search field and the filters is the row's own (`AgentsHeader.filtersMargin`). The split's
        // sidebar keeps its native content margins.
        .contentMargins(.top, widthClass == .regular ? nil : 0, for: .scrollContent)
        #if os(iOS)
        // Every row a finger taps is at least its height, in every grouping and display (#3753).
        .environment(\.defaultMinListRowHeight, Theme.Size.tapTarget)
        #else
        .environment(\.defaultMinListRowHeight, grouping == .repo ? Theme.Size.wellXS : compact ? 30 : 44)
        #endif
        .environment(\.compactList, compact)
        #if DEBUG || PERF_SIGNPOST
        .overlay { if ScreenProbe.enabled { AgentsListProbe(feed: feed, sessions: base, asks: interactions, page: shell == nil ? nil : "agents") } }
        #endif
        .listSectionSpacing(repoTree ? .custom(Theme.Space.m) : compact ? .compact : .default)
        .modifier(AgentsListPage(capsules: floating, workspaceSidebar: grouping == .repo && !repoTree,
                                 column: unified == nil ? nil : UnifiedSidebar.columnColor))
        // In the split's sidebar column (iPhone Duo open) the bar sits above the list; on a phone it is the list's
        // first row (above).
        .modifier(TopBar(abovePage: widthClass == .regular && unified == nil) {
            filterBar(base)
            if showsHerdrNotices { herdrNoticesAbove } // beside the split: over the list, not its first section
        })
        .navigationTitle("Agents")
        // No title over the list (the tab says it); the name stays for the back button. The principal item (ChatsView)
        // takes the title's place: empty while all is well, Connecting… and the like while the hub is out of reach
        // (toolbar(removing: .title) would hide that too).
        .navigationBarTitleDisplayMode(.inline)
        .modifier(AgentsTop(ownsTop: ownsTop, searchClose: searchClose,
                            retainsQuery: AgentsSearchVisibility.retained(query: query)))
        #if (DEBUG || PERF_SIGNPOST) && (os(iOS) || os(visionOS))
        .background { if ScreenProbe.enabled { AgentsScrollProbe(page: shell == nil ? nil : "agents") } }
        #endif
        // Beside the split and on the Mac: the system's search (a phone has its own, `AgentsHeader`). The filter bar is
        // not pinned in the safe area under a folding field: pinned, it stayed under the folded field (TestFlight 35,
        // ~120 pt of blurred list). On the list itself, before the alerts, as it always was.
        .modifier(AgentsSystemSearch(enabled: !ownsTop && unified == nil && showsDirectorySearch, query: $query, searching: $searching))
    }

    func observedAgentList<Content: View>(_ content: Content, base: [Session], interactions: [Interaction],
                                          quiet: [SpaceGroup], matching: Set<SessionKey>,
                                          needsSeen: [SessionKey: AgentListOrder.Held]) -> some View {
        // What this visit showed as Unread or Just finished: each keeps that place once seen, here or elsewhere (#12514);
        // noted again when rows that are read stay is chosen once more (the list's rows have not changed since).
        let noted: [SessionKey: AgentListOrder.Held] = model.seenRows == .stay ? needsSeen : [:]
        let decorated = styledAgentList(content, base: base, interactions: interactions)
            // A pull is a refresh: the rows read during the visit go where their state puts them (#12514).
            .refreshable {
                releaseSeenRows()
                if showingHighlights { await highlights.refresh(force: true) }
                if let refreshPersonalEntry { await refreshPersonalEntry() }
                await model.sessionLists.reload()
                await model.refresh()
            }
            // Both stop while the list is out of sight; `AgentsCoverWatch` reads that and carries them.
            .background {
                AgentsCoverWatch(pushedOver: pushedOver, herdr: herdr, herdrKey: HerdrWatch.key(machines),
                                 catalog: workspaceCatalog, catalogEnabled: grouping == .repo,
                                 covered: { [feed, highlights] covered in
                                     feed.hold.set(.outOfSight, covered)
                                     highlights.setHeld(covered)
                                 },
                                 chatShown: { openedWorkspace = nil })
                if showingHighlights {
                    AgentHighlightsWatcher(store: highlights)
                } else if model.agentsHighlightsEnabled {
                    AgentHighlightsScopeResetWatch(store: highlights)
                }
            }
            #if DEBUG
            // `-openQuietSpaces YES` (with `-tab dev`): every quiet space opened, for screenshots (`-dev.folded` folds spaces).
            .task(id: quiet.map(\.id)) { if UserDefaults.standard.bool(forKey: "openQuietSpaces") { expandedQuiet.formUnion(quiet.map(\.id)) } }
            #endif
            .modifier(AgentsListSheetsCoordinator(
                workspaceCatalog: workspaceCatalog,
                renamingSpace: $renamingSpace,
                renamingSession: $renamingSession,
                renamingWorktree: $renamingWorktree,
                deletingWorktree: $deletingWorktree,
                closingSession: $closingSession,
                deletingSession: $deletingSession,
                creatingChild: $creatingChild,
                createdWorktree: $createdWorktree,
                startingWorktree: $startingWorktree,
                startingProject: $startingProject,
                linkingSession: $linkingSession,
                linkingSpace: $linkingSpace,
                answering: $answering,
                selectEmptyWorktree: selectEmptyWorktree,
                openFromList: { openFromList($0) }
            ))
            .modifier(AgentsListObservationCoordinator(
                listQuery: listQuery,
                selectedHub: selectedHub,
                hubFilter: hubFilter,
                matching: matching,
                noted: noted,
                quick: quick,
                grouping: grouping,
                queryEmpty: query.isEmpty,
                searching: searching,
                query: query,
                showHiddenAgentIntroduced: showHiddenAgentIntroduced,
                directorySearchChoice: directoryLayout.choice(.search),
                directoryFiltersChoice: directoryLayout.choice(.filters),
                feed: feed,
                highlights: highlights,
                paginationArmed: $paginationArmed,
                kept: $kept,
                machineFilter: $machineFilter,
                queryText: $query,
                isSearching: $searching,
                directorySearchRequested: $directorySearchRequested,
                storedHighlightsSelected: $storedHighlightsSelected,
                chooseAll: { choose(.all, base) },
                releaseSeenRows: releaseSeenRows
            ))
            .onAppear {
                #if DEBUG && os(iOS)
                sortShadow.enable()
                #endif
                feed.follow(model)
                // The list rests with the field folded, a band down from its top: that is still the top (`atTop`); counted
                // as read down, a change at launch kept a row and threw the list ~350 pt down (SearchOpenTests).
                if ownsTop { Self.keepReader(feed.reader, top: Theme.Size.searchBand) { [weak header] in header?.listScrollView } }
                else { Self.keepReader(feed.reader) { [weak searchClose] in searchClose?.listScrollView } }
            }
            .onScrollPhaseChange { _, phase in
                #if (os(iOS) || os(visionOS)) && (DEBUG || PERF_SIGNPOST)
                PerfScroll.mark("Agents list \(phase)")
                #endif
                if phase != .idle { feed.reader.cancel(); paginationArmed = true }
                if ownsTop, phase == .idle { header.settle() }
                feed.hold.set(.scrolling, phase != .idle)
                if showingHighlights { highlights.setHeld(phase != .idle) }
            }
            // Another section in front (the page stays in the window behind it, `MacPageStack`).
            .background { PageFrontWatcher { front in feed.hold.set(.behind, !front) } }
        // The row being read, brought back when a change took it off screen (`ReaderAnchor.reveal`).
        return ScrollViewReader { proxy in
            decorated.onAppear {
                feed.reader.reveal = { id, at in proxy.scrollTo(id, anchor: UnitPoint(x: 0.5, y: at)) }
                // The Sidebar layout's jumps (#6332): to the Agents' Needs You section, and to the Agents' heading.
                unified?.scrollToNeeds = { withAnimation(Theme.Motion.layout) { proxy.scrollTo(UnifiedSidebar.needsAnchor, anchor: .top) } }
                unified?.scrollToAgents = { withAnimation(Theme.Motion.layout) { proxy.scrollTo(UnifiedSidebar.agentsAnchor, anchor: .top) } }
            }
        }
        .environment(feed) // a quiet space's line reads its agents' times from the rows (`SpaceGroup.updatedAt(_:)`)
        .environment(\.openUnreadSide, sideOpener.set { parent, side in openUnreadSide(parent: parent, side: side) })
    }

    @ViewBuilder func filterBar(_ base: [Session]) -> some View {
        if unified != nil, !ownsTop, directoryLayout.choice(.search) != nil, showsDirectorySearch {
            TextField("Search Agents", text: $query)
                .textFieldStyle(.roundedBorder)
                .padding(.horizontal, Theme.Space.page)
        }
        if directoryLayout.shows(.filters) {
            QuickFilterBar(selection: quick, counts: model.sessionLists.paged ? [:] : filterCounts,
                           countsUnknown: model.sessionLists.paged, pageAligned: ownsTop,
                           highlightsOffered: highlightsOffered, highlightsSelected: showingHighlights,
                           choose: { choose($0, self.base) }, chooseHighlights: { chooseHighlights() }).equatable()
                .searchTraceMark("filter")
        }
        AgentsListMenu(actions: menuActions, pinnedControls: true)
    }

    /// The states' counts, with Needs You counting the section's rows (`AgentsNeedsYou`): sessions, as the badge does.
    var filterCounts: [AgentFilter: Int] {
        var counts = lookup.projection?.filterCounts ?? [:]
        if let n = lookup.needsYou { counts[.needsYou] = n }
        return counts
    }

    /// The machine the list is narrowed to, in the shell: its menu sits behind the selected Agents switch and says
    /// nothing while closed, so a machine chosen once hid every other computer's agents with no trace (#1659). A tap
    /// shows every machine again.
    @ViewBuilder var machineFilterChip: some View {
        if shell != nil, !machineFilter.isEmpty, let chosen = model.machineChoices.first(where: { $0.id == machineFilter }) {
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.standard) { machineFilter = "" }
            } label: {
                Chip(text: String(localized: "Only \(chosen.name)"), symbol: Theme.Icon.clear, look: .tint(Theme.accent))
            }
            .buttonStyle(.plain)
            .padding(.horizontal, Theme.Space.page)
            .padding(.bottom, Theme.Space.sm)
            .accessibilityIdentifier("agents.machineFilter")
            .accessibilityLabel("Only \(chosen.name)")
            .accessibilityHint("Shows all machines")
        }
    }

    /// A quick filter chosen (again): it starts from what matches now, without the rows read during the visit (#12514).
    func choose(_ f: AgentFilter, _ base: [Session]) {
        Haptics.tap()
        storedHighlightsSelected = false
        quick = f
        if f != .unread { showHiddenAgentIntroduced = false }
        kept = Set(base.filter { f != .all && f.matches($0, muted: model.isMuted($0), hideAgentIntroducedUnread: f == .unread && !showHiddenAgentIntroduced && model.hidesAgentIntroducedUnread(for: $0)) }.map(\.key))
        releaseSeenRows()
    }

    /// Manually switches into the experimental Agents Highlights tab and remembers the choice (#18803, #18885).
    func chooseHighlights() {
        Haptics.tap()
        storedHighlightsSelected = true
        releaseSeenRows()
    }

    func exitHighlights() {
        Haptics.tap()
        storedHighlightsSelected = false
    }

    func resolveHighlightLive(_ key: SessionKey) -> Session? {
        lookup.sessions[key] ?? model.session(key)
    }

    /// Server-ranked three-tier Highlights view (`needs_you`, `focused`, `recent_quiet`, #18803, #18885).
    @ViewBuilder func highlightsContent(base: [Session]) -> some View {
        let hubGroup = model.hub?.group ?? ""
        let live: (SessionKey) -> Session? = { resolveHighlightLive($0) }
        let groups = AgentsHighlights.filterGroups(highlights.displayedGroups, query: query, hubGroup: hubGroup,
                                                   excluding: lookup.projection?.omittedBotHomeKeys ?? [], live: live)
        let now = highlights.renderedAt ?? highlights.data?.generatedAt ?? Date()
        let showOffline = (model.connection.shown != .online || highlights.error != nil) && highlights.data != nil

        if showOffline {
            Section {
                AgentHighlightsOfflineRow()
                    .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page))
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
        }

        if highlights.data == nil && (highlights.loading || highlights.error == nil) {
            Section {
                AgentHighlightsLoadingRow()
            }
            .listRowBackground(floating ? Color.clear : nil)
        } else if !highlights.loading && highlights.data == nil, let err = highlights.error {
            Section {
                AgentHighlightsErrorView(message: err, onRetry: { Task { await highlights.refresh(force: true) } }, onViewAll: exitHighlights)
            }
            .listRowBackground(Color.clear)
            .listRowSeparator(floating ? .hidden : .automatic)
        } else if highlights.data != nil, query.isEmpty, groups.isEmpty {
            if base.isEmpty && query.isEmpty {
                if machineFilter.isEmpty, machines.isEmpty, model.canAddComputer {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.machines, title: Self.emptyNoComputerTitle, message: Self.emptyNoComputerMessage,
                                       action: (String(localized: "Add Computer"), { model.openAddComputer() }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                } else {
                    Section {
                        EmptyStateView(symbol: Theme.Icon.agents,
                                       title: machineFilter.isEmpty ? String(localized: "Start Your First Session") : String(localized: "No Sessions on This Machine"),
                                       message: Self.emptyMessage,
                                       action: (String(localized: "New Session [Chats View 58e21b]"), { showNew = true }))
                    }
                    .listRowBackground(Color.clear)
                    .listRowSeparator(floating ? .hidden : .automatic)
                }
            } else {
                Section {
                    AgentHighlightsEmptyView(onViewAll: exitHighlights)
                }
                .listRowBackground(Color.clear)
                .listRowSeparator(floating ? .hidden : .automatic)
            }
        } else if !query.isEmpty && groups.isEmpty {
            Section {
                EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Results for “\(query)”"),
                               message: String(localized: "You can search space, tab and session titles and content. Try another word."))
            }
            .listRowBackground(Color.clear)
        } else {
            ForEach(groups) { group in
                highlightsGroupSection(group, hubGroup: hubGroup, now: now)
            }
        }
    }

    @ViewBuilder func highlightsGroupSection(_ group: AgentsHighlights.Group, hubGroup: String, now: Date) -> some View {
        let title = AgentsHighlights.groupTitle(group)
        let count = AgentsHighlights.headerCount(for: group, hubGroup: hubGroup, live: { resolveHighlightLive($0) })
        let searchingNow = !query.isEmpty
        let folded = AgentsHighlights.isFolded(group, overrides: highlightsFolded, searching: searchingNow)
        let preview = AgentsHighlights.visibleItems(in: group, expandedFocused: highlightsFocusedExpanded, searching: searchingNow)
        let canCap = group.kind == .focused && !searchingNow && group.items.count > AgentsHighlights.focusedPreviewLimit

        if group.kind == .needsYou {
            listSection {
                ForEach(group.items) { item in
                    highlightItemRow(item, hubGroup: hubGroup, inStateSection: true, now: now)
                }
            } header: {
                SectionHeader(title: title, count: count, tone: StatusPalette.needsYou)
                    .accessibilityIdentifier("agents.highlights.section.needs_you")
            }
        } else {
            let topPadding = floating ? Theme.Space.l : Theme.Space.s
            let bottomPadding = floating ? Theme.Space.xs : Theme.Space.s
            listSection(foldable: true) {
                if !folded {
                    ForEach(preview.items) { item in
                        highlightItemRow(item, hubGroup: hubGroup, inStateSection: false, now: now)
                    }
                    if canCap {
                        AgentHighlightsShowMoreRow(expanded: highlightsFocusedExpanded, hiddenCount: preview.hiddenCount,
                                                   total: preview.items.count + preview.hiddenCount,
                                                   compact: compact, floating: floating) {
                            withAnimation(Theme.Motion.standard) { highlightsFocusedExpanded.toggle() }
                        }
                        .listRowInsets(rowInsets(level: 0))
                        .listRowBackground(floating ? AgentRowBackground.clear : nil)
                        .listRowSeparator(floating ? .hidden : .automatic)
                    }
                }
            } header: {
                FoldButton(title: title, folded: folded, detail: String(localized: "\(count) [Chats View cb60bd]"),
                           topPadding: topPadding, bottomPadding: bottomPadding) {
                    Haptics.tap()
                    feed.reader.keep("highlights:" + group.id)
                    withAnimation(Theme.Motion.standard) { highlightsFolded[group.id] = !folded }
                } label: {
                    SectionHeader(title: title, count: count, tone: StatusPalette.idle)
                }
                .accessibilityIdentifier("agents.highlights.section." + group.kind.rawValue)
            }
            .listSectionSpacing(folded ? .custom(0) : .default)
        }
    }

    @ViewBuilder func highlightItemRow(_ item: AgentsHighlights.Item, hubGroup: String, inStateSection: Bool, now: Date) -> some View {
        let resolved = AgentsHighlights.resolveSession(for: item, hubGroup: hubGroup, live: { resolveHighlightLive($0) })
        let reason = AgentsHighlights.formatReason(item, now: now)
        slotRow(resolved, context: true, inStateSection: inStateSection,
                highlightReason: reason.isEmpty ? nil : reason,
                highlightPinned: item.pinned,
                hideTodoTag: item.reasonCode == .todo,
                forHighlights: true)
    }

    /// The list starts again (#12514): the rows read during the visit go where their state puts them, and the ones it
    /// shows unseen now are this visit's (the projection the body last published).
    func releaseSeenRows() {
        model.releaseAllSeen(keeping: lookup.projection?.needsSeen ?? [:])
    }

    #if os(iOS)
    /// Says once that a read row now stays where it was (#12514), with the way to the setting; closed for good with ✕.
    var seenRowsNotice: some View {
        NoticeBanner(text: SeenRows.notice, tone: .neutral, dismiss: {
            withAnimation(Theme.Motion.standard) { seenRowsNoticed = true }
        }) {
            Button {
                Haptics.tap()
                model.revealSeenRowsSetting = true
                model.settingsPath = NavigationPath([SettingsPage.appearance, SettingsPage.layout])
                model.showSettings()
            } label: {
                Text(String(localized: "Change in Settings"))
                    .tapTargetHeight()
                    .contentShape(.rect)
            }
            .accessibilityIdentifier("agents.seenNotice.settings")
        }
        .accessibilityIdentifier("agents.seenNotice")
    }

    /// The color behind the list (`AgentsListPage`), which what floats over its foot is washed back to.
    var listPage: Color {
        if unified != nil { return UnifiedSidebar.columnColor }
        return grouping == .repo && !repoTree ? Theme.WorkspaceSidebar.background : Theme.groupedPage
    }
    #endif

    /// One row of the Needs You section (`AgentsNeedsYou.Row`): a session's only card as it always was; several cards of
    /// one session under its name, each answering itself; a session waiting in its terminal, a row that opens it.
    @ViewBuilder func needsYouRow(_ row: AgentsNeedsYou.Row) -> some View {
        if row.cards.count == 1, let ix = row.cards.first {
            cardRow(ix)
        } else if let first = row.cards.first {
            if compact {
                agentNavigationLink(first.sessionKey) {
                    CompactInteractionRow(interaction: first, machine: machine(first.machineRef)?.title, more: row.cards.count - 1)
                }
                .listRowInsets(CompactList.rowInsets)
                .accessibilityIdentifier("agents.interaction")
            } else if floating {
                VStack(alignment: .leading, spacing: 0) { stackedCards(row.cards, dividers: true) }
                    .card()
                    .listRowInsets(Self.capsuleInsets)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            } else {
                VStack(alignment: .leading, spacing: 0) { stackedCards(row.cards, dividers: false) }
                    .alignmentGuide(.listRowSeparatorLeading) { _ in 0 } // rows of different shapes: one line
            }
        } else {
            waitingRow(row)
        }
    }

    /// One pending card as its own row.
    @ViewBuilder func cardRow(_ ix: Interaction) -> some View {
        let titleOverride = interactionSessionTitleOverride(for: ix)
        if compact && ix.isSessionless {
            Button { answering = ix } label: {
                CompactInteractionRow(interaction: ix, machine: machine(ix.machineRef)?.title)
                    .modifier(ButtonRowLabel(edges: CompactList.rowInsets))
            }
            .buttonStyle(.plain)
            .modifier(ButtonRowInsets(edges: CompactList.rowInsets))
            .accessibilityIdentifier("agents.interaction")
        } else if compact {
            // Compact List: one row like an agent's; the chat answers it.
            agentNavigationLink(ix.sessionKey) {
                CompactInteractionRow(interaction: ix, machine: machine(ix.machineRef)?.title, sessionTitleOverride: titleOverride)
            }
            .listRowInsets(CompactList.rowInsets)
            .accessibilityIdentifier("agents.interaction")
        } else if floating {
            // A card of its own on the page, as the agents' cards. The capsules: several groups of hubs,
            // the card says whose (one group: as it always was, no machine); State Cards: as the
            // grouped list's card says, the machine and the agent.
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: capsules && !model.isMultiHub ? nil : machine(ix.machineRef)?.title,
                                   agentLabel: capsules ? "Claude" : cardSession?.agentLabel ?? "Claude",
                                   inCell: false, sessionTitleOverride: titleOverride,
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .listRowInsets(Self.capsuleInsets)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
                .accessibilityIdentifier("agents.interaction")
        } else {
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: machine(ix.machineRef)?.title,
                                   agentLabel: cardSession?.agentLabel ?? "Claude", inCell: true,
                                   sessionTitleOverride: titleOverride,
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .alignmentGuide(.listRowSeparatorLeading) { _ in 0 } // rows of different shapes: one line
                .accessibilityIdentifier("agents.interaction")
        }
    }

    /// A session's cards, oldest first, in one cell: its place over the first only. Inside a card of its own a line
    /// parts them; in the list's cell only room does, so the list's lines keep marking where a session ends.
    @ViewBuilder func stackedCards(_ cards: [Interaction], dividers: Bool) -> some View {
        ForEach(Array(cards.enumerated()), id: \.element.uid) { i, ix in
            if i > 0 && dividers { Divider().padding(.vertical, Theme.Space.s) }
            let cardSession = session(ix.sessionKey)
            InteractionPreviewCard(interaction: ix, machine: capsules && !model.isMultiHub ? nil : machine(ix.machineRef)?.title,
                                   agentLabel: capsules ? "Claude" : cardSession?.agentLabel ?? "Claude",
                                   inCell: true, showsPlace: i == 0,
                                   sessionTitleOverride: interactionSessionTitleOverride(for: ix),
                                   blocked: ix.answerBlock(session: cardSession)) { openCard(ix) }
                .padding(.top, i > 0 && !dividers ? Theme.Space.m : 0)
                .accessibilityIdentifier("agents.interaction")
        }
    }

    func interactionSessionTitleOverride(for ix: Interaction) -> String? {
        guard !ix.isSessionless, let s = session(ix.sessionKey) else { return nil }
        return s.displayTabName(preferTab: model.prefersHerdrTabName(for: s))
    }

    /// A session that waits in its terminal, no card read: a row that opens it.
    @ViewBuilder func waitingRow(_ row: AgentsNeedsYou.Row) -> some View {
        let s = session(row.key)
        let place = s.flatMap { machine($0.machineRef)?.title }
        let preferTab = s.map { model.prefersHerdrTabName(for: $0) } ?? model.prefersHerdrTabName(for: row.key.group)
        if compact {
            agentNavigationLink(row.key) {
                CompactWaitingRow(session: s, machine: place, since: row.since, preferHerdrTabName: preferTab)
            }
            .listRowInsets(CompactList.rowInsets)
            .accessibilityIdentifier("agents.waiting")
        } else if floating {
            NeedsYouWaitingCard(session: s, machine: capsules && !model.isMultiHub ? nil : place, inCell: false, preferHerdrTabName: preferTab) { openFromList(row.key) }
                .listRowInsets(Self.capsuleInsets)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
                .accessibilityIdentifier("agents.waiting")
        } else {
            NeedsYouWaitingCard(session: s, machine: place, preferHerdrTabName: preferTab) { openFromList(row.key) }
                .alignmentGuide(.listRowSeparatorLeading) { _ in 0 }
                .accessibilityIdentifier("agents.waiting")
        }
    }

    /// A card's chat, where it is answered; a card on no session opens by itself (#4059).
    func openCard(_ ix: Interaction) {
        if ix.isSessionless { answering = ix } else { openFromList(ix.sessionKey) }
    }

    /// Something the list opens: in the split it replaces the detail column; in one stack the list is at the root, so
    /// this is the same as pushing it.
    func openFromList(_ value: some Hashable) {
        openedWorkspace = nil
        #if os(iOS)
        if let unified {
            // The page beside the one sidebar (#8359, #8603): its root replaced, not pushed. A space at the root is index -1 (`openSpace`).
            spaceAt = (value as? SpaceRoute).map { [-1: $0.id] } ?? [:]
            unified.select(.page(AnyHashable(value)), path: $path)
            return
        }
        #endif
        spaceAt = (value as? SpaceRoute).map { [0: $0.id] } ?? [:]
        path = NavigationPath([value])
    }

    func selectEmptyWorktree(_ workspace: HostWorkspace) {
        spaceAt = [:]
        #if os(iOS)
        if let unified { unified.select(.conversation, path: $path) } else { path = NavigationPath() }
        #else
        path = NavigationPath()
        #endif
        openedWorkspace = workspace.key
        model.rememberAgentVisit(nil)
    }

    func openWorktree(_ worktree: RepoTree.Worktree) {
        if let first = WorkspaceNavigation.firstAgent(rendered: worktree.sessions, workspace: worktree.workspace,
                                                      inventory: model.sessionsNow, catalog: workspaceCatalog.workspaces,
                                                      ordered: { ordered($0) }) { openFromList(first) }
        else if let workspace = worktree.workspace { selectEmptyWorktree(workspace) }
    }

    func openWorktree(_ workspace: HostWorkspace) {
        if let first = WorkspaceNavigation.firstAgent(rendered: [], workspace: workspace, inventory: model.sessionsNow,
                                                      catalog: workspaceCatalog.workspaces, ordered: { ordered($0) }) { openFromList(first) }
        else { selectEmptyWorktree(workspace) }
    }

    #if os(iOS)
    /// The Sidebar layout's Agents heading (#6332), as the web sidebar's: the name, then the list's ⋯ (grouping, sort,
    /// display, fold all), Bots and New Session, which the Agents page has in its bar.
    var unifiedAgentsHeading: some View {
        HStack(spacing: Theme.Space.xs) {
            // The name in the Persona rows' heading box (`SidebarHeadingBox`, #10551): the row is as tall as Pages' and
            // Persona Chats', its buttons sit in it, and it stands as far below the row before it.
            HStack(spacing: Theme.Space.xs) {
                Text("Agents").font(Theme.Font.captionStrong).foregroundStyle(.secondary).lineLimit(1)
                Spacer(minLength: Theme.Space.s)
            }
            .modifier(SidebarHeadingBox())
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
            .accessibilityIdentifier("sidebar-agents-heading")
            // In a view graph of its own: the list's updates replaced the open menu and scrolled it to its top (#10738).
            MenuIsland(content: SidebarAgentsListMenu(actions: menuActions))
            if showsPersonalEntry {
                Button { openFromList(PersonalAgentsRoute()) } label: {
                    ThemedIcon(Theme.Icon.personalAgents).font(Theme.Font.label).foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Bots")
                .accessibilityIdentifier("agents.personal")
            }
            if directoryLayout.shows(.newAgent) {
                Button { showNew = true } label: {
                    ThemedIcon(Theme.Icon.add).font(Theme.Font.label).foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("New Session [Chats View 58e21b]")
                .accessibilityIdentifier("sidebar-agents-new")
            }
        }
        // Where the Persona rows' headings start (their row's inset and their own), so the three headings line up.
        .padding(.leading, Theme.Space.s + Theme.Space.m)
        .padding(.trailing, Theme.Space.s)
        .padding(.top, SidebarHeadingBox.above)
        // The Separate layout's Agents tab has no Pages heading for the head to place its face by (`rowsLeading`): it
        // takes the Persona tab's line (`linedUpWith`, #8596). Before the Persona tab is laid out this heading gives an
        // estimate, its row's start plus the Persona rows' extra inset on an iPad. Without either the face sat
        // `Theme.Space.xl` in, 4 pt left of the Persona tab's (#8359).
        .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named(UnifiedSidebar.columnSpace)).minX } action: { x in
            guard sidebarRows == nil, let unified, x >= 0 else { return }
            unified.ui.placeRows(at: unified.linedUpWith?.ui.rowsLeading ?? x + Theme.Space.s)
        }
        .onChange(of: sidebarRows == nil ? unified?.linedUpWith?.ui.rowsLeading : nil, initial: true) { _, line in
            guard let line, let unified else { return }
            unified.ui.placeRows(at: line)
        }
        .id(UnifiedSidebar.agentsAnchor)
    }
    #endif

    /// `ReaderAnchor` on the list's own scroll view.
    /// `top`: how far down from the list's top it still counts as at the top.
    static func keepReader(_ reader: ReaderAnchor, top slack: CGFloat = 0, _ listView: @escaping () -> UIScrollView?) {
        reader.shown = {
            guard let list = listView(), list.window != nil else { return nil }
            let inset = list.adjustedContentInset
            let frame = list.convert(list.bounds, to: nil)
            let top = frame.minY + inset.top, bottom = frame.maxY - inset.bottom
            guard bottom > top else { return nil }
            return (top...bottom, list.contentOffset.y <= -inset.top + slack + 1)
        }
        reader.scroll = { dy in
            guard let list = listView() else { return }
            let inset = list.adjustedContentInset
            let lowest = -inset.top
            let highest = max(lowest, list.contentSize.height + inset.bottom - list.bounds.height)
            list.contentOffset.y = min(max(list.contentOffset.y + dy, lowest), highest)
        }
        reader.moving = {
            guard let list = listView() else { return false }
            return list.isTracking || list.isDragging || list.isDecelerating
        }
    }

    /// Opens a search result: the search closes first (open, it keeps the system navigation bar up over the chat), and
    /// the chat is pushed once it has folded away. The search's text and results stay for coming back.
    func openFromSearch(_ key: SessionKey) {
        if ownsTop {
            // The compact path binding closes the custom field before pushing (`AgentsHeader.closeSearchForPush`).
            // Nothing to wait for: our own field holds no navigation bar up. The text and results stay.
            path.append(key)
            return
        }
        searchedBeforePush = query
        searching = false
        searchClose.whenClosed { path.append(key) }
    }

    /// The row follows its own agent (`AgentsFeed.Row`): what only it shows changes it, not the list.
    @ViewBuilder func slotRowContent(_ s: Session, context: Bool, inStateSection: Bool, cardLast: Bool? = nil, showHost: Bool = false,
                                             pane: TabPanes.Role? = nil, open: Bool = false, highlightReason: String? = nil,
                                             highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false) -> some View {
        if feed.following {
            FeedRow(row: feed.row(s), reader: feed.reader) { live, time in
                slotRowDrawn(live, time: time, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                             highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
            }
        } else {
            slotRowDrawn(s, time: nil, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                         highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
        }
    }

    /// Opens an unread folded side session in its parent's chat in one tap (#13524).
    func openUnreadSide(parent: SessionKey, side: SessionKey) {
        model.sideLanding = SideLanding(parent: parent, side: side)
        if searching {
            openFromSearch(parent)
        } else {
            openFromList(parent)
        }
    }

    /// Reads the unread-side summary for a row kept Unread by folded sides (#13524). Rows with no unread side return
    /// nil immediately without touching `model.sides(of:)`, keeping observation narrow (P5).
    func unreadSideSummary(for s: Session) -> SideFold.UnreadSummary? {
        guard s.state == .unread, !s.assistant, (s.children?.sidesUnread ?? 0) > 0 else { return nil }
        if let summary = model.sides(of: s.key).unreadSummary { return summary }
        return SideFold.unreadSummary(parent: s, ownState: model.session(s.key)?.state, sides: nil)
    }

    @ViewBuilder func slotRowDrawn(_ s: Session, time: AgentTime?, context: Bool, inStateSection: Bool, cardLast: Bool?, showHost: Bool = false,
                                           pane: TabPanes.Role? = nil, open: Bool = false, highlightReason: String? = nil,
                                           highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false) -> some View {
        // herdr is where most agents run: only the others name their host, by its name ("Orca", never `orca`, #17056)
        let host = showHost ? s.hostKind.flatMap { $0 == "herdr" ? nil : MachineEngine.displayName($0) } : nil
        let sideUnread = unreadSideSummary(for: s)
        let preferTab = model.prefersHerdrTabName(for: s)
        let pendingTitle = model.pendingAgentTitle(s.key)
        if grouping == .repo && !repoTree && !forHighlights {
            // The Mac's and Apple Vision Pro's repository cards keep their rows. On iOS By Repository draws the same
            // rows as every other grouping (#3753).
            WorkspaceAgentRow(session: s, pendingTitle: pendingTitle, time: time, muted: model.isMuted(s), sideUnread: sideUnread, preferHerdrTabName: preferTab)
        } else if compact {
            CompactSlotRow(session: s, pendingTitle: pendingTitle, muted: model.isMuted(s), hideState: inStateSection, space: context ? (s.displaySpaceName ?? s.folderName) : nil, host: host, time: time, pane: pane, sideUnread: sideUnread, preferHerdrTabName: preferTab,
                           highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag)
                .equatable()
        } else {
            SlotRow(session: s, pendingTitle: pendingTitle, muted: model.isMuted(s), space: context ? (s.displaySpaceName ?? s.folderName) : nil,
                    machine: rowMachine(s, context: context, forHighlights: forHighlights), host: host,
                    hideState: inStateSection, surface: cardLast.map { .cardRow(last: $0) } ?? .capsule, time: time, pane: pane,
                    rowStyle: listRowStyle, dense: !ownsTop, sideUnread: sideUnread, preferHerdrTabName: preferTab,
                    highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag)
                .equatable()
        }
    }

    /// The machine a row with `context` names: not By Machine or for one machine picked. The row styles (#2530) name it
    /// only where the list mixes machines (one machine's agents say nothing new with it); BeautifulUI's capsules and the
    /// Mac's rows always did. The row's key takes it too: a row drawn before the list came to mix machines changes.
    func rowMachine(_ s: Session, context: Bool, forHighlights: Bool = false) -> String? {
        guard context else { return nil }
        if forHighlights {
            guard machineFilter.isEmpty else { return nil }
            if listRowStyle != nil, !AppStyle.current.usesBeautifulUI, machines.count <= 1 { return nil }
            return machine(s.machineRef)?.title
        }
        guard grouping != .machine, machineFilter.isEmpty else { return nil }
        if listRowStyle != nil, !AppStyle.current.usesBeautifulUI, lookup.projection?.byHost == false { return nil }
        return machine(s.machineRef)?.title
    }


    func rowInsets(level: Int) -> EdgeInsets? {
        if grouping == .repo && !repoTree { return WorkspaceList.rowInsets(level: level) }
        let level = repoTree ? 0 : level
        if compact { return CompactList.rowInsets(level: level) }
        if floating { return Self.capsuleInsets(level: level) }
        return nil
    }

    /// How far a row's content moves in under a working tree in the grouped list (its row keeps the list's insets, so
    /// its line starts where its text does).
    func nested(_ level: Int) -> CGFloat { grouping != .repo && !compact && !floating ? Theme.Space.l * CGFloat(level) : 0 }


    /// The rows' style (#2530), on iOS: the Mac and Apple Vision Pro keep their rows.
    var listRowStyle: AgentRowStyle? {
        #if os(iOS)
        rowStyle
        #else
        nil
        #endif
    }

    /// By Repository on iOS (#2531): a card per repository with its worktrees' lines, the agents in the display's rows
    /// (#3753); the Mac and Apple Vision Pro keep their sidebar cards.
    var repoTree: Bool {
        #if os(iOS)
        grouping == .repo
        #else
        false
        #endif
    }

    /// BeautifulUI's capsules: the agents as cards of their own on the page (no list card, line or system chevron), in
    /// that style's own components; not Compact List.
    var capsules: Bool { !compact && AppStyle.current.usesBeautifulUI }

    /// The rows float on the page, each its own card: the capsules, or the State Cards row style (#2530), which takes
    /// their list (plain, on the page's color, every row on the page's edges, a section's title its first row) and
    /// draws the rest in its own (`floatingCards`).
    var floating: Bool { capsules || (!compact && listRowStyle == .cards) }
    /// State Cards outside the BeautifulUI style: the floating list without BeautifulUI's components.
    var floatingCards: Bool { floating && !capsules }

    /// A folded space's header, a plain row, where an open section's header sits: 20 is the system's inset for an
    /// inset-grouped section header on iOS (matching it, not a design value).
    static let foldedHeaderInsets: EdgeInsets? = EdgeInsets(top: 0, leading: 20, bottom: 0, trailing: 20)

    #if os(iOS)
    static let hostHeadingInsets = EdgeInsets(top: Theme.Space.flush, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    #else
    static let hostHeadingInsets = EdgeInsets(top: Theme.Space.l, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    #endif

    /// How far the Sidebar layout's selected shade reaches past an Agent row's content, into the row's insets (#11032).
    static let selectedOutset = EdgeInsets(top: -Theme.Space.xs, leading: -Theme.Space.s,
                                                   bottom: -Theme.Space.xs, trailing: -Theme.Space.s)
    /// A capsule's room: the page's edges, a little air above and below.
    static let capsuleInsets = EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page)
    /// A capsule `level` levels in, under a working tree's row or a tab's starter: a level is as far in as a quiet space's
    /// opened card sets its agents.
    static func capsuleInsets(level: Int) -> EdgeInsets {
        EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page + Theme.Space.l * CGFloat(level), bottom: Theme.Space.xs, trailing: Theme.Space.page)
    }
    /// A tab's or a working tree's row among the capsules: a line of text on the page over its agents' capsules.
    static func tabCapsuleInsets(level: Int) -> EdgeInsets {
        EdgeInsets(top: Theme.Space.s, leading: Theme.Space.page + Theme.Space.l * CGFloat(level), bottom: Theme.Space.xxs, trailing: Theme.Space.page)
    }
    /// A section. The capsules are a plain list (every row sets its own edges, all on `Theme.Space.page`): its title is
    /// its first row on the page's edge (a plain list's headers stick to the top, and a grouped list pads its first
    /// section about 35 pt). Elsewhere the grouped list's header. When `foldable`, the header's button owns the vertical
    /// room so a tap near either edge hits it (#3753, #13575).
    @ViewBuilder func listSection<Content: View, Header: View>(foldable: Bool = false,
                                                                      @ViewBuilder content: () -> Content,
                                                                      @ViewBuilder header: () -> Header) -> some View {
        if floating {
            Section {
                header()
                    .font(Theme.Font.sectionHeader)
                    .foregroundStyle(.secondary)
                    .textCase(nil)
                    .listRowInsets(EdgeInsets(top: foldable ? Theme.Space.flush : Theme.Space.l, leading: Theme.Space.page,
                                              bottom: foldable ? Theme.Space.flush : Theme.Space.xs, trailing: Theme.Space.page))
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
                content()
            }
        } else {
            Section { content() } header: {
                if foldable {
                    header()
                        .modifier(ButtonRowInsets(edges: Self.foldedHeaderInsets))
                } else {
                    header()
                }
            }
        }
    }



    /// `context`: also name the space (and machine) — when the list is not grouped by space.
    /// `cardLast`: a row of a quiet space's card (`quietSpaceCard`), and whether it ends the card.
    /// `depth`: levels in, under a working tree's row (By Repository).
    /// `pane`, `branch`: an agent of a tab with several, and one hanging off its starter (a level further in).
    /// An agent's row, and its Subtasks under it (`CodexTasks`: a Codex chat's subagents, the agents a runtime's agent
    /// created), as the Codex App and Android show them: the list's rows and counts are the others'
    /// (`AgentListProjection.tasks`). In a quiet space's card the subtasks end the card, not the agent.
    @ViewBuilder func slotRow(_ s: Session, context: Bool = false, inStateSection: Bool = false, cardLast: Bool? = nil,
                                      showHost: Bool = false, depth: Int = 0, pane: TabPanes.Role? = nil, branch: Bool = false,
                                      highlightReason: String? = nil, highlightPinned: Bool = false, hideTodoTag: Bool = false,
                                      forHighlights: Bool = false, pinnedOrder: [SessionKey]? = nil) -> some View {
        let tasks = forHighlights ? [] : (lookup.projection?.tasks[s.key] ?? [])
        agentRow(s, context: context, inStateSection: inStateSection, cardLast: tasks.isEmpty ? cardLast : cardLast.map { _ in false },
                 showHost: showHost, depth: depth, pane: pane, branch: branch,
                 highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag,
                 forHighlights: forHighlights, pinnedOrder: pinnedOrder)
            .moveDisabled(pinnedOrder == nil)
        if !tasks.isEmpty {
            subtaskRows(s, tasks, depth: depth + (branch ? 1 : 0) + 1, cardLast: cardLast)
        }
    }

    /// The Subtasks row, then, opened, each subagent's row a level in, a subagent's own a level further. Searching, it
    /// opens on the subagents the search finds (and the ones they hang off) and lists only those; it still folds.
    @ViewBuilder func subtaskRows(_ parent: Session, _ all: [CodexTasks.Task], depth: Int, cardLast: Bool?) -> some View {
        let found = query.isEmpty ? [] : lookup.projection?.taskMatches[parent.key] ?? []
        let open = found.isEmpty ? expandedTasks.contains(parent.key) : !foldedFound.contains(parent.key)
        let rows = found.isEmpty ? all : found
        let foldLast = cardLast.map { $0 && !open }
        let edges = floating ? foldLast.map { EdgeInsets(top: 0, leading: Theme.Space.page, bottom: $0 ? Theme.Space.xs : 0, trailing: Theme.Space.page) }
            ?? rowInsets(level: depth) : rowInsets(level: depth)
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                if found.isEmpty {
                    if expandedTasks.remove(parent.key) == nil { expandedTasks.insert(parent.key) }
                } else if foldedFound.remove(parent.key) == nil {
                    foldedFound.insert(parent.key)
                }
            }
        } label: {
            CodexSubtasksRow(count: all.count, open: open,
                             style: foldLast.map { .card(last: $0) } ?? (repoTree ? .tree(level: depth) : compact ? .compact : .regular))
                .padding(.leading, nested(depth))
                // The row's room is the label's, a finger's height (#3753); By Repository's line is one already.
                .modifier(ButtonRowLabel(edges: edges, on: !repoTree))
        }
        .buttonStyle(.plain)
        .modifier(ButtonRowInsets(edges: edges))
        .listRowBackground(rowBackground(tree: repoTree, floating: floating))
        .listRowSeparator(floating || repoTree ? .hidden : .automatic)
        .accessibilityIdentifier("agents.subtasks")
        .moveDisabled(true)
        if open {
            ForEach(rows) { task in
                agentRow(task.session, cardLast: cardLast.map { $0 && task.id == rows.last?.id }, depth: depth + task.depth)
                    .moveDisabled(true)
            }
        }
    }

    func agentRow(_ s: Session, context: Bool = false, inStateSection: Bool = false, cardLast: Bool? = nil,
                          showHost: Bool = false, depth: Int = 0, pane: TabPanes.Role? = nil, branch: Bool = false,
                          highlightReason: String? = nil, highlightPinned: Bool = false, hideTodoTag: Bool = false,
                          forHighlights: Bool = false, pinnedOrder: [SessionKey]? = nil) -> some View {
        // Following the feed, the row's own `FeedRow` draws its last line and time: only the rest is the row's key.
        let shown = feed.following ? AgentsFeed.shape([s], searching: false).sessions[0] : s
        let open = treeSelected(s.key)
        let key = SlotRowKey(session: shown, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost,
                             depth: depth, pane: pane, branch: branch, searching: searching, query: searching ? query : "",
                             compact: compact, floating: floating, grouping: grouping.rawValue, allMachines: machineFilter.isEmpty,
                             machine: rowMachine(s, context: context, forHighlights: forHighlights), rowStyle: listRowStyle?.rawValue, dense: !ownsTop,
                             pinned: model.isPinned(s.key),
                             muted: model.isMuted(s), open: open, highlightReason: highlightReason,
                             highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights,
                             pinnedOrder: pinnedOrder)
        return KeyedRow(key: key) {
            slotRowBody(s, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, depth: depth,
                        pane: pane, branch: branch, open: open, highlightReason: highlightReason,
                        highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights,
                        pinnedOrder: pinnedOrder)
        }
        .onAppear { if paginationArmed { Task { await model.sessionLists.appeared(s) } } }
        // Not `.equatable()`: through an `EquatableView` the row's list traits (insets, separator, background) were
        // lost. SwiftUI compares a view with its own `==` when it has one.
    }

    /// A row's background in By Repository's cards (#2531): the card's, every row its own (the system's differed by a
    /// point in the iPad's sidebar between a card's header and its links, a step at its corners); washed for the one
    /// open beside the list. Where the rows float on the page (State Cards, the capsules), none of its own.
    func treeBackground(_ selected: Bool) -> AgentRowBackground? {
        AgentRowBackground.resolve(tree: true, selected: selected, floating: floating)
    }

    func rowBackground(tree: Bool, floating: Bool) -> AgentRowBackground? {
        AgentRowBackground.resolve(tree: tree, selected: false, floating: floating)
    }

    /// An agent row's background: the tree's (`treeBackground`), none of its own in By Repository's cards on the Mac and
    /// in the floating list, else the list's.
    func slotBackground(_ open: Bool) -> AgentRowBackground? {
        // The Sidebar layout's column shades its open Agent as its other rows (`SidebarSelectedShade`, `slotRowBody`).
        if repoTree { return treeBackground(open && unified == nil) }
        return grouping == .repo || floating ? .clear : nil
    }

    /// The agent open beside the list in By Repository's cards (#2531; the split's list, not a phone's, whose list is
    /// never beside a chat): its row is washed. The split's column is compact itself, so not its width class. In the
    /// Sidebar layout's column (the drawer on a phone too) the root's Agent in every grouping (#11032): the column's one
    /// selected row, as the main conversation's, a place's or a Persona chat's.
    var treeOpenSession: SessionKey? {
        guard openedWorkspace == nil else { return nil }
        if unified != nil { return shownAgent }
        return repoTree && !ownsTop ? shownAgent : nil
    }

    func treeSelected(_ key: SessionKey) -> Bool {
        treeOpenSession == key
    }

    /// The Agent whose row is shaded: the Sidebar layout's root while it is an Agent's chat, also with pages opened on it
    /// (#8359); elsewhere the chat on screen.
    var shownAgent: SessionKey? {
        if let unified { return unified.shownAgent }
        return model.visibleSession
    }

    /// `open`: the Mac's agent open beside the list; By Repository's cards on iOS, the one whose row is washed.
    func slotRowBody(_ s: Session, context: Bool, inStateSection: Bool, cardLast: Bool?, showHost: Bool, depth: Int,
                             pane: TabPanes.Role?, branch: Bool, open: Bool = false, highlightReason: String? = nil,
                             highlightPinned: Bool = false, hideTodoTag: Bool = false, forHighlights: Bool = false,
                             pinnedOrder: [SessionKey]? = nil) -> some View {
        let level = depth + (branch ? 1 : 0)
        return Group {
            if searching {
                // A search result is a button, not a link: a link pushed at once, the push was refused (the search has
                // to close first) and slid back, and the push made after it was lost (2026-10-31).
                Button { openFromSearch(s.key) } label: {
                    HStack(spacing: Theme.Space.s) {
                        slotRowContent(s, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                                       highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
                            .padding(.leading, nested(level))
                            .modifier(TreeIndent(level: repoTree && !forHighlights ? level : 0))
                        // Capsules draws its own chevron; List and Persona' own rows get the one a link would show. Where the
                        // row ends in its time (`rowMenus`), that is its end.
                        if !capsules && !Self.rowMenus { ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(.tertiary) }
                    }
                    .contentShape(.rect)
                    // Compact List's line is shorter than a finger: the button takes the row's room (#3753).
                    .modifier(ButtonRowLabel(edges: rowInsets(level: level), on: compact))
                }
                .buttonStyle(.plain)
            } else {
                regularSlotControl(s) {
                    slotRowContent(s, context: context, inStateSection: inStateSection, cardLast: cardLast, showHost: showHost, pane: pane, open: open,
                                   highlightReason: highlightReason, highlightPinned: highlightPinned, hideTodoTag: hideTodoTag, forHighlights: forHighlights)
                        .padding(.leading, nested(level))
                        // By Repository on iOS: a level in per level of the tree, as its worktrees' lines (#3753).
                        .modifier(TreeIndent(level: repoTree && !forHighlights ? level : 0))
                }
            }
        }
            #if os(iOS)
            // The Sidebar layout's one selected look (#11032): the shade under the main conversation's, a place's and a
            // Persona chat's row, to the row's edges in every grouping.
            .background { if open && unified != nil { SidebarSelectedShade().padding(Self.selectedOutset) } }
            #endif
            .accessibilityIdentifier(compact ? "agents.compactRow" : "agents.row")
            .accessibilityAddTraits(open ? .isSelected : [])
            // BeautifulUI's Capsules: each agent its own capsule on the page (no list card, line or system chevron); List and
            // Persona' own rows: the list's card.
            .navigationLinkIndicatorVisibility((grouping == .repo && !forHighlights) || floating || Self.rowMenus ? .hidden : .automatic)
            .listRowBackground(forHighlights ? (floating ? AgentRowBackground.clear : nil) : slotBackground(open))
            .listRowSeparator((grouping == .repo && !forHighlights) || floating || Self.rowMenus ? .hidden : .automatic)
            .modifier(ButtonRowInsets(edges: floating ? cardLast.map { EdgeInsets(top: 0, leading: Theme.Space.page, bottom: $0 ? Theme.Space.xs : 0, trailing: Theme.Space.page) }
                                          ?? rowInsets(level: level)
                                      : rowInsets(level: level), // a card's rows touch (the card is one surface); floating rows keep a little air between them
                                      on: searching && compact))
            .contextMenu {
                #if os(iOS)
                AgentActionMenuReader(session: s, pinnedOrder: pinnedOrder, handlers: rowActions) // not the row's to observe (#10231)
                #else
                AgentRowMenu(s, model: model, actions: rowActions, pinnedOrder: pinnedOrder).equatable()
                #endif
            }
    }

    /// iOS and visionOS: rows do not swipe (a sideways drag pages the shell, #1244) and end in their time, not the system's
    /// chevron; their actions are in the long-press menu (the ⋯ that held them too went, #2530).
    static var rowMenus: Bool {
        true
    }

    @ViewBuilder func regularSlotControl<Content: View>(_ s: Session, @ViewBuilder content: () -> Content) -> some View {
        agentNavigationLink(s.key, content: content)
    }

    /// A split sidebar's value link owns selection outside the bound detail path. Use the path on iOS so tab
    /// selection can clear every Agent detail, without rebuilding the list and losing its state.
    @ViewBuilder func agentNavigationLink<Content: View>(_ key: SessionKey, @ViewBuilder content: () -> Content) -> some View {
        #if os(iOS)
        // A split's sidebar can read compact: use the parent page's layout, not the column's width class.
        if !ownsTop {
            Button { openFromList(key) } label: { content() }
                .buttonStyle(.plain)
        } else {
            NavigationLink(value: key, label: content)
        }
        #else
        NavigationLink(value: key, label: content)
        #endif
    }
}

/// What an Agents row is drawn from apart from what its body watches (`slotRow`): the values it is handed and the
/// list's own state. When the list's structure changes (a new order, on about half of a busy hub's pushes) each row

nonisolated struct SlotRowKey: Equatable, Sendable {
    var session: Session
    var context: Bool
    var inStateSection: Bool
    var cardLast: Bool?
    var showHost: Bool
    var depth: Int
    var pane: TabPanes.Role?
    var branch: Bool
    var searching: Bool
    /// While searching: a result's tap keeps the text searched for.
    var query: String
    var compact: Bool
    var floating: Bool
    var grouping: String
    var allMachines: Bool
    var machine: String?
    /// The row style (#2530) and its density: a style picked with the list open draws its rows again.
    var rowStyle: String?
    var dense: Bool
    var pinned: Bool
    var muted: Bool
    /// The Mac: the row of the agent open beside the list.
    var open: Bool
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned: Bool = false
    var hideTodoTag: Bool = false
    var forHighlights: Bool = false
    var pinnedOrder: [SessionKey]? = nil
}



/// All / Needs You / Unread / Working under the search field, each with its count; one tap switches.
/// When the Labs `agents_highlights` toggle is on, Highlights sits at the leading position (#18803, #18885).
struct QuickFilterBar: View, Equatable {
    nonisolated let selection: AgentFilter
    nonisolated let counts: [AgentFilter: Int]
    /// The hub counts the whole transport collection, including assistants, not the exact visible Agents membership.
    nonisolated var countsUnknown = false
    nonisolated var pageAligned = false
    nonisolated var highlightsOffered = false
    nonisolated var highlightsSelected = false
    var choose: (AgentFilter) -> Void
    var chooseHighlights: () -> Void = {}

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.selection == b.selection && a.counts == b.counts && a.countsUnknown == b.countsUnknown &&
            a.pageAligned == b.pageAligned && a.highlightsOffered == b.highlightsOffered &&
            a.highlightsSelected == b.highlightsSelected
    }

    /// iOS uses the owner-requested scrolling capsule. Other platforms retain their existing controls.
    /// The strip clears vertical content margins so navigation chrome cannot inset its content below search.
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("QuickFilterBar")
        #endif
        #if os(iOS)
        Group {
            if pageAligned {
                capsule.modifier(AgentsFieldPlace())
            } else {
                capsule.padding(.horizontal, Theme.Space.page)
            }
        }
        .padding(.vertical, Theme.Space.sm)
        #else
        chipsBar
        #endif
    }

    #if os(iOS)
    private var capsuleItems: [CapsuleFilterItemData] {
        var items = availableFilters.map {
            CapsuleFilterItemData(id: $0.rawValue, title: $0.title, count: counts[$0], tone: $0.tone, symbol: $0.symbol)
        }
        if highlightsOffered {
            items.insert(CapsuleFilterItemData(id: AgentHighlightsTab.id, title: AgentHighlightsTab.title,
                                               count: nil, tone: nil, symbol: Theme.Icon.highlights), at: 0)
        }
        return items
    }

    private var capsule: some View {
        CapsuleFilterBar(items: capsuleItems,
                         selection: highlightsSelected ? AgentHighlightsTab.id : selection.rawValue,
                         choose: { id in
                             if id == AgentHighlightsTab.id {
                                 if !highlightsSelected { chooseHighlights() }
                             } else if let filter = AgentFilter(rawValue: id), highlightsSelected || filter != selection {
                                 choose(filter)
                             }
                         },
                         showsTrailing: !highlightsSelected) {
            // In a view graph of its own: the list's updates replaced the open menu and scrolled it to its top (#10738).
            MenuIsland(content: AgentsGroupingMenu(iconOnly: true))
        }
    }
    #endif


    private var chipsBar: some View {
        // Each candidate measured once (`MeasuredOnce`): the row's graph asks for its size again on every frame the page
        // slides, and `ViewThatFits` measured all of them, every chip's text, each time (#5438).
        ViewThatFits(in: .horizontal) {
            if AppStyle.current.usesBeautifulUI {
                MeasuredOnce { HStack(spacing: Theme.Space.xs) { chips } }
                MeasuredOnce { FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) { chips } }
            } else {
                MeasuredOnce { HStack(spacing: Theme.Space.s) { plainChips(padding: Theme.Space.m) } }
                MeasuredOnce { HStack(spacing: Theme.Space.sm) { plainChips(padding: Theme.Space.s) } }
                MeasuredOnce { FlowLayoutRow(spacing: Theme.Space.sm, lineSpacing: Theme.Space.s) { plainChips(padding: Theme.Space.s) } }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.sm)
    }

    /// All, and the states that have agents right now; the chosen one stays while it empties, so it can be left.
    var availableFilters: [AgentFilter] {
        AgentFilter.allCases.filter { countsUnknown || $0 == .all || (!highlightsSelected && $0 == selection) || (counts[$0] ?? 0) > 0 }
    }
    private var shown: [AgentFilter] { availableFilters }

    /// Persona' own chips: the state's dot, the name and the count on a tinted capsule.
    @ViewBuilder private func plainChips(padding: CGFloat) -> some View {
        if highlightsOffered {
            let on = highlightsSelected
            let tint = Theme.accent
            Button { if !on { chooseHighlights() } } label: {
                HStack(spacing: Theme.Space.sm) {
                    ThemedIcon(Theme.Icon.highlights).font(Theme.Font.label).foregroundStyle(on ? tint : Color.secondary)
                    Text(AgentHighlightsTab.title)
                }
                .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondaryMedium)
                .lineLimit(1)
                .fixedSize()
                .foregroundStyle(on ? tint : Color.primary)
                .padding(.horizontal, padding)
                .padding(.vertical, Theme.Space.s)
                .background(Capsule().fill(on ? tint.opacity(0.15) : Color.secondary.opacity(0.1)))
                .overlay(Capsule().strokeBorder(on ? tint.opacity(0.35) : .clear, lineWidth: 1))
                .contentShape(Capsule())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("agents.filter." + AgentHighlightsTab.id)
            .accessibilityLabel(AgentHighlightsTab.title)
            .accessibilityAddTraits(on ? .isSelected : [])
        }
        ForEach(shown) { f in
            let on = !highlightsSelected && f == selection
            let tone = f.tone
            let tint = tone?.text ?? Theme.accent
            Button { if !on { choose(f) } } label: {
                HStack(spacing: Theme.Space.sm) {
                    if let symbol = f.symbol, let tone {
                        ThemedIcon(symbol).font(Theme.Font.label).foregroundStyle(tone.dot)
                    } else if let tone {
                        Circle().fill(tone.dot).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    }
                    Text(f.title)
                    if let n = counts[f] {
                        Text("\(n)").monospacedDigit().foregroundStyle(on ? tint : Color.secondary)
                            .contentTransition(.numericText(value: Double(n)))
                    }
                }
                .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondaryMedium)
                .lineLimit(1)
                .fixedSize()
                .foregroundStyle(on ? tint : Color.primary)
                .padding(.horizontal, padding)
                .padding(.vertical, Theme.Space.s)
                .background(Capsule().fill(on ? tint.opacity(0.15) : Color.secondary.opacity(0.1)))
                .overlay(Capsule().strokeBorder(on ? tint.opacity(0.35) : .clear, lineWidth: 1))
                .contentShape(Capsule())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("agents.filter." + f.rawValue)
            .accessibilityLabel(counts[f].map { "\(f.title) \($0)" } ?? f.title)
            .accessibilityAddTraits(on ? .isSelected : [])
        }
    }

    /// BeautifulUI's filter chips: the state's dot, the name and the count; the chosen one is the raised capsule.
    @ViewBuilder private var chips: some View {
        if highlightsOffered {
            BUIFilterChip(AgentHighlightsTab.title, dot: nil, count: nil, isActive: highlightsSelected) {
                if !highlightsSelected { chooseHighlights() }
            }
            .accessibilityIdentifier("agents.filter." + AgentHighlightsTab.id)
            .accessibilityLabel(AgentHighlightsTab.title)
        }
        ForEach(shown) { f in
            let on = !highlightsSelected && f == selection
            BUIFilterChip(f.title, dot: f.tone?.dot, count: counts[f], isActive: on) { if !on { choose(f) } }
                .accessibilityIdentifier("agents.filter." + f.rawValue)
                .accessibilityLabel(counts[f].map { "\(f.title) \($0)" } ?? f.title)
        }
    }
}


/// One agent: its state dot, the title and when, the latest line, then where it runs. Only Needs You is spelled out (in
/// its red, on the last line); the dot says every other state. The tab, the agent kind and the machine are plain
/// words there: a tinted tab chip, a colored state word and an outlined kind tag on one line said the state three times.
nonisolated struct SlotRow: View, Equatable {
    var session: Session
    var pendingTitle: String? = nil
    /// Muted (itself or its space): no state word, a bell-slash — it should not catch the eye.
    var muted = false
    /// Named when the list is grouped by state or machine (otherwise the section is the space).
    var space: String? = nil
    var machine: String? = nil
    /// The host it runs in (botmux…), named when the list mixes hosts (by todo, #1836).
    var host: String? = nil
    /// The section already says the state (grouped by state): no state word on the row.
    var hideState = false
    /// The state dot; off where something beside the row already shows the state in its color (SessionRow's avatar).
    var dot = true
    /// What the BeautifulUI style's row is drawn on.
    var surface: Surface = .none
    /// When it last moved, followed apart from the row (`AgentsFeed.Row.time`); nil: the session's own.
    var time: AgentTime? = nil
    /// Its place in a tab of several agents (#2320): named by its agent, the starter marked; the tab's row above says
    /// which tab, so the row does not.
    var pane: TabPanes.Role? = nil
    /// iOS and visionOS: a row ends in its time, no chevron (its actions are in its long-press menu, #1244, #2530).
    static var endsInTime: Bool {
        true
    }

    /// The Agents list's row style (#2530); nil: the row as it was (Knowledge, a machine's page).
    var rowStyle: AgentRowStyle? = nil
    /// In a regular-width sidebar (an open iPhone Duo, an iPad): style A's latest words take one line.
    var dense = false
    /// Unread folded side session(s) keeping this parent row Unread (#13524); nil leaves the row unchanged.
    var sideUnread: SideFold.UnreadSummary? = nil
    /// Hub setting `use_herdr_tab_name`: promotes the herdr tab name to main title and moves the CLI title to detail (#13899).
    var preferHerdrTabName = false
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned = false
    var hideTodoTag = false

    var primaryTab: String? { session.displayTabName(preferTab: preferHerdrTabName) }
    var rowTitle: String { pendingTitle ?? session.displayTitle(preferTab: preferHerdrTabName) }
    var titleDetail: String? { session.displayTitleDetail(preferTab: preferHerdrTabName) }

    enum Surface: Equatable {
        /// Bare: a List's row that has its own background and chevron.
        case none
        /// The Agents list's own capsule with its chevron.
        case capsule
        /// A row of a quiet space's card, set in a level under the card's title; `last` ends the card.
        case cardRow(last: Bool)
    }

    private func taskShape<L: View, T: View, D: View>() -> TaskRow<L, T, D>.Shape {
        switch surface {
        case .none: .plain
        case .capsule: .capsule
        case .cardRow(let last): .list(first: false, last: last)
        }
    }

    /// The tag under the time: where it was opened, for an agent (Persona's own conversations carry none).
    var rowSource: SessionSource? { session.assistant ? nil : session.source }

    /// The parent's own preview line, omitted when only folded side sessions are unread so the side line stands in its place (#13524).
    @MainActor var rowPreview: String? { sideUnread?.replacesPreview == true ? nil : session.listPreview(muted: muted) }

    private var indented: Bool { if case .cardRow = surface { true } else { false } }

    /// BeautifulUI's task row: the state's badge, the title over the latest line, where it runs under that; when, and
    /// Needs You as a pill, on the right.
    @MainActor
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SlotRow")
        #endif
        Group {
            if AppStyle.current.usesBeautifulUI {
                TaskRow(TaskItem(id: session.key.sessionID, title: rowTitle,
                                 subtitle: rowPreview, footnote: meta,
                                 status: .pending(step: 0)),
                        shape: taskShape(), isOpen: session.leadWorkflow != nil || sideUnread != nil || session.workingRowStalledSince != nil,
                        accessory: surface == .none || Self.endsInTime ? .none : .disclosure, titleLines: 2, subtitleLines: 1) {
                    // The badge's column is 24 pt: only the badge goes there (#3004); the source tag is under the time (#3043).
                    if dot { AgentStateBadge(state: session.state, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted)).padding(.leading, indented ? Theme.Space.l : 0) }
                } trailing: {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                            AgentTimeText(time: time, fallback: session.updatedAt, font: Theme.Font.label)
                            if session.isBot { SessionBotMark() }
                            sourceLabel
                            if session.agentView.phase == .needsYou && !muted && !hideState && !pendingCount { BUIPill(AgentViewWords.needsYou, tone: .custom(ink: StatusPalette.needsYou.text, fill: StatusPalette.needsYou.tint)) }
                            if showsReviewWord {
                                let tone = session.stateTone(muted: muted)
                                BUIPill(session.stateLabel(muted: muted), tone: .custom(ink: tone.text, fill: tone.tint))
                            }
                            if waitingWord {
                                let tone = StatusPalette.backgroundWaiting
                                BUIPill(session.stateLabel, tone: .custom(ink: tone.text, fill: tone.tint))
                            }
                            if highlightPinned {
                                ThemedIcon(Theme.Icon.pinned).font(Theme.Font.label).foregroundStyle(Theme.accent).accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                            }
                            if muted {
                                ThemedIcon(Theme.Icon.muted).font(Theme.Font.label).foregroundStyle(.secondary).accessibilityLabel("Notifications muted")
                            }
                        }
                    }
                } detail: {
                    if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                    if !session.runningWorkflows.isEmpty { WorkflowLine(runs: session.runningWorkflows) }
                    RunningChildrenCaption(session: session)
                    backgroundStallHint
                }
                // The badge's column holds the state alone (#3004): the agent's mark leads the title (#6390), with
                // ultracode's mark after it while that is on (#1307; the library's row has no slot after the title).
                .titleLeading(session.assistant ? nil : {
                    HStack(spacing: Theme.Space.xs) {
                        AgentMark(session)
                        if ultracodeMark { UltracodeMark().transition(.opacity) }
                    }
                    .animation(UltracodeMark.motion, value: ultracodeMark)
                })
                // Over the room left for it at the row's end (inside the row's inset), centered on the row's height.
            } else if let rowStyle {
                // The Agents list's chosen style (#2530): A avatar, B two lines, C state cards.
                styled(rowStyle, dense: dense)
            } else {
                HStack(alignment: .top, spacing: Theme.Space.m) {
                    // The agent's mark before its state (#6390): what runs there, then how it is doing.
                    if dot {
                        HStack(spacing: Theme.Space.s) {
                            if !session.assistant { AgentMark(session) }
                            StatusDot(state: session.state, size: 9, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
                        }
                        .padding(.top, Theme.Space.xs)
                    }
                    // The words on the left, the time with its source under it on the right (#3043): the title
                    // starts at the row's edge, and the tag takes no room from it nor pushes the preview down. At the
                    // accessibility text sizes the time goes under the words (`TimeBesideOrUnder`, #1658).
                    TimeBesideOrUnder {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            // Ultracode's mark right after the title's last word while it is on (#1307).
                            UltracodeMark.after(rowTitle, on: ultracodeMark)
                                .font(session.agentView.isUnseen ? Theme.Font.bodyHeavy : Theme.Font.bodyStrong)
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .animation(UltracodeMark.motion, value: ultracodeMark)
                            if let last = rowPreview {
                                Text(last).font(Theme.Font.secondary).lineHeight(.secondary).foregroundStyle(.secondary).lineLimit(2)
                            }
                            if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                            // A workflow running in the background (#2935): its name, phase and progress.
                            if !session.runningWorkflows.isEmpty { WorkflowLine(runs: session.runningWorkflows) }
                            RunningChildrenCaption(session: session)
                            backgroundStallHint
                            HStack(spacing: Theme.Space.xs) {
                                if session.isBot { SessionBotMark() }
                                if highlightPinned {
                                    ThemedIcon(Theme.Icon.pinned)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(Theme.accent)
                                        .accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                                }
                                metaText.lineLimit(1)
                                if !hideTodoTag, let todo = session.todo {
                                    ViewThatFits(in: .horizontal) {
                                        Chip(text: todo.title, symbol: Theme.Icon.todo, look: .outline)
                                        ThemedIcon(Theme.Icon.todo)
                                            .font(Theme.Font.caption)
                                            .foregroundStyle(.secondary)
                                            .help(todo.title)
                                    }
                                }
                                if muted {
                                    ThemedIcon(Theme.Icon.muted).font(Theme.Font.label).accessibilityLabel("Notifications muted")
                                }
                            }
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .padding(.top, 1)
                        }
                    } time: {
                        VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                                AgentTimeText(time: time, fallback: session.updatedAt, font: Theme.Font.label)
                            }
                            sourceLabel
                        }
                    }
                }
                .padding(.vertical, Theme.Space.xs)
            }
        }
        .opacity(muted ? 0.8 : 1) // quieter than live agents, never fainter than the idle spaces below
    }

    @MainActor @ViewBuilder var backgroundStallHint: some View {
        if let since = session.workingRowStalledSince {
            BackgroundStallLine(since: since, warning: false)
        }
    }

    /// Claude Code's ultracode is on (#1307): its mark beside the title; not on an offline row.
    var ultracodeMark: Bool { Ultracode.rowMark(session) }

    /// Where it was opened, at the start of the row's place line; not for the assistant's own conversation.
    @MainActor @ViewBuilder var sourceLabel: some View {
        if let source = rowSource { SourceLabel(source: source, link: session.externalLink) }
    }

    var pendingCount: Bool {
        false
    }

    /// Awaiting Reply spelled out (#5096), as Needs You is: a seen agent's gray dot does not say it waits on the user.
    /// Not for a muted one (it folds with the idle ones), nor where the section already says it.
    var showsReviewWord: Bool {
        !hideState && (session.awaitsYourReply(muted: muted) || session.showsJustFinished(muted: muted)
            || session.agentView.phase == .error) // an error says which: Model error, Interrupted, Usage limit…
    }
    /// Waiting in the Background spelled out (#6045): its clock alone is a small mark. Not where the section
    /// already says it waits.
    var waitingWord: Bool { session.waitsInBackground && !hideState }

    /// Persona' own row's line: "Needs You · Claude · app › tests · MacBook": the end gives way when the line is short.
    /// Something typed or quoted in its composer and not sent (#4578), as Telegram's and Signal's lists say.
    @MainActor var hasDraft: Bool { AppModel.shared.draftMarks.contains(session.key) }

    @MainActor private var metaText: Text {
        var parts: [Text] = []
        if session.agentView.phase == .needsYou && !muted && !hideState && !pendingCount {
            parts.append(Text(AgentViewWords.needsYou).fontWeight(.semibold).foregroundStyle(StatusPalette.needsYou.text))
        }
        if showsReviewWord {
            parts.append(Text(session.stateLabel(muted: muted)).fontWeight(.semibold).foregroundStyle(session.stateTone(muted: muted).text))
        }
        if waitingWord { parts.append(Text(session.stateLabel).fontWeight(.semibold).foregroundStyle(StatusPalette.backgroundWaiting.text)) }
        if hasDraft { parts.append(Text("Draft").fontWeight(.semibold).foregroundStyle(Theme.needsYou)) }
        if let highlightReason { parts.append(Text(highlightReason).fontWeight(.medium)) }
        if let titleDetail { parts.append(Text(titleDetail)) }
        parts.append(Text(pane?.name ?? session.sourceSubtitle ?? session.agentLabel))
        if pane?.launcher == true { parts.append(Text("Started It").fontWeight(.semibold)) }
        if let host { parts.append(Text(host)) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(Text(slot.map { space + " › " + $0 } ?? space))
        } else if let slot {
            parts.append(Text(slot))
        }
        if let machine { parts.append(Text(machine)) }
        return parts.dropFirst().reduce(parts[0]) { $0 + Text(" · ") + $1 }
    }

    /// Awaiting Reply and Waiting in the Background (`states`), and Draft, spelled out as the rows before did.
    @MainActor private func stateParts(states: Bool) -> [Text] {
        var parts: [Text] = []
        if states && showsReviewWord {
            parts.append(Text(session.stateLabel(muted: muted)).fontWeight(.semibold).foregroundStyle(session.stateTone(muted: muted).text))
        }
        if states && waitingWord { parts.append(Text(session.stateLabel).fontWeight(.semibold).foregroundStyle(StatusPalette.backgroundWaiting.text)) }
        if hasDraft { parts.append(Text("Draft").fontWeight(.semibold).foregroundStyle(Theme.needsYou)) }
        return parts
    }

    /// Style B's words before the latest line: Awaiting Reply, Waiting in the Background, Draft; nil for none.
    @MainActor var stateWords: Text? {
        let parts = stateParts(states: true)
        guard let first = parts.first else { return nil }
        return parts.dropFirst().reduce(first) { $0 + Text(" · ") + $1 }
    }

    /// Something for the place line to say (style A leaves the line out without it).
    @MainActor var hasPlaceLine: Bool {
        return session.isBot || rowSource != nil || highlightPinned || highlightReason != nil || !placeParts.isEmpty
            || !stateParts(states: true).isEmpty || (!hideTodoTag && session.todo != nil) || muted
    }

    /// The row styles' place line (#2530): Awaiting Reply, Waiting in the Background (`states`: unless the row says its
    /// state itself) and Draft spelled out, then the tab (a pane's name, a source's subtitle: not the agent's kind, which
    /// its mark shows), the host, space › tab, the machine. Needs You is the row's own pill or word. The end gives way
    /// when the line is short.
    @MainActor func placeText(states: Bool = true) -> Text {
        var parts = stateParts(states: states)
        if let highlightReason { parts.append(Text(highlightReason).fontWeight(.medium)) }
        if let titleDetail { parts.append(Text(titleDetail)) }
        if let name = pane?.name ?? session.sourceSubtitle {
            parts.append(Text(name))
            if pane?.launcher == true { parts.append(Text("Started It").fontWeight(.semibold)) }
        }
        if let host { parts.append(Text(host)) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(Text(slot.map { space + " › " + $0 } ?? space))
        } else if let slot {
            parts.append(Text(slot))
        }
        if let machine { parts.append(Text(machine)) }
        guard let first = parts.first else { return Text(verbatim: "") }
        return parts.dropFirst().reduce(first) { $0 + Text(" · ") + $1 }
    }

    /// The place line in words (style B's second line when there is nothing said yet).
    @MainActor var placeString: String { placeParts.joined(separator: " · ") }

    /// The tab, the host, space › tab and the machine, as the row styles name them.
    private var placeParts: [String] {
        var parts: [String] = []
        if let highlightReason { parts.append(highlightReason) }
        if let titleDetail { parts.append(titleDetail) }
        if let name = pane?.name ?? session.sourceSubtitle { parts.append(name) }
        if let host { parts.append(host) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(slot.map { space + " › " + $0 } ?? space)
        } else if let slot {
            parts.append(slot)
        }
        if let machine { parts.append(machine) }
        return parts
    }

    /// "Claude · app › tests · MacBook": the end gives way when the line is short.
    @MainActor var meta: String {
        var parts = hasDraft ? [String(localized: "Draft")] : []
        if let highlightReason { parts.append(highlightReason) }
        if let titleDetail { parts.append(titleDetail) }
        parts.append(pane?.name ?? session.sourceSubtitle ?? session.agentLabel)
        if pane?.launcher == true { parts.append(String(localized: "Started It")) }
        if let host { parts.append(host) }
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        if let space, !space.isEmpty {
            parts.append(slot.map { space + " › " + $0 } ?? space)
        } else if let slot {
            parts.append(slot)
        }
        if let machine { parts.append(machine) }
        if !hideTodoTag, let todo = session.todo { parts.append(String(localized: "To-do: \(todo.title)")) }
        return parts.joined(separator: " · ")
    }
}


/// A row's 「3 分钟前」, kept current every 30 s: the one view a step of a working agent draws again (`AgentTime`).
struct AgentTimeText: View {
    let time: AgentTime?
    let fallback: Date?
    let font: Font

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentTimeText")
        #endif
        let at = time?.updatedAt ?? fallback
        // No time: nothing, not an empty line the source label under it would sit below (#3043).
        if let at, at.isMeaningful {
            VisibleTimelineView(interval: 30) { now in
                Text(WhenText.text(of: at, now: now)).font(font).foregroundStyle(.secondary).lineLimit(1)
            }
            .fixedSize()
        }
    }
}

/// Compact List: one line per agent — state dot, title and where (the tab, or space › tab when the section is not the space),
/// when on the right (alone there, so the times line up). `CompactList`'s scale.
nonisolated struct CompactSlotRow: View, Equatable {
    var session: Session
    var pendingTitle: String? = nil
    var muted = false
    /// As SlotRow's: the section already says the state (By Status).
    var hideState = false
    var space: String? = nil
    /// As SlotRow's `host`.
    var host: String? = nil
    var time: AgentTime? = nil
    /// As SlotRow's `pane`.
    var pane: TabPanes.Role? = nil
    /// Unread folded side session(s) keeping this parent row Unread (#13524); nil leaves the row unchanged.
    var sideUnread: SideFold.UnreadSummary? = nil
    /// Hub setting `use_herdr_tab_name`: promotes the herdr tab name to main title and moves the CLI title to detail (#13899).
    var preferHerdrTabName = false
    /// Optional server-ranked Highlights reason, pin indicator, and duplicate-tag guard (#18803, #18885).
    var highlightReason: String? = nil
    var highlightPinned = false
    var hideTodoTag = false

    var rowTitle: String { pendingTitle ?? session.displayTitle(preferTab: preferHerdrTabName) }

    @MainActor
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("CompactSlotRow")
        #endif
        let stalledSince = session.workingRowStalledSince
        Group {
            if sideUnread != nil || stalledSince != nil {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    mainLine
                    if let sideUnread { SideUnreadLine(parent: session.key, summary: sideUnread) }
                    if let stalledSince { BackgroundStallLine(since: stalledSince, warning: false) }
                }
            } else {
                mainLine
            }
        }
        .opacity(muted ? 0.8 : 1)
    }

    @MainActor
    private var mainLine: some View {
        HStack(spacing: CompactList.gap) {
            // The agent's mark before its state (#6390).
            if !session.assistant { AgentMark(session) }
            Group {
                if AppStyle.current.usesBeautifulUI {
                    AgentStateBadge(state: session.state, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted)).scaleEffect(0.8)
                } else {
                    StatusDot(state: session.state, size: Theme.Size.dot, waiting: session.waitsInBackground, justFinished: session.showsJustFinished(muted: muted))
                }
            }
            .scaledFrame(width: CompactList.mark)
            HStack(alignment: .firstTextBaseline, spacing: CompactList.gap) {
                Text(rowTitle)
                    .font(session.agentView.isUnseen ? CompactList.titleUnread : CompactList.title)
                    .lineLimit(1)
                    .layoutPriority(1)
                if session.isBot { SessionBotMark() }
                // Claude Code's ultracode on (#1307): its mark right after the title, never cut.
                if Ultracode.rowMark(session) { UltracodeMark(font: CompactList.meta).fixedSize().transition(.opacity) }
                // The starter mark stays whole: the line's other words give way to the title.
                if pane?.launcher == true { Text("Started It").font(CompactList.metaStrong).foregroundStyle(.secondary).lineLimit(1).fixedSize() }
                if highlightPinned {
                    ThemedIcon(Theme.Icon.pinned)
                        .font(CompactList.meta)
                        .foregroundStyle(Theme.accent)
                        .accessibilityLabel(String(localized: "Pinned [Personal Agent List View fb47db]"))
                }
                if let place, !place.isEmpty {
                    // Tail: "photo-sy…" still says where; the head cut to "…to-sync › #1".
                    Text(place).font(CompactList.meta).foregroundStyle(.secondary).lineLimit(1)
                }
                if !hideTodoTag, let todo = session.todo {
                    ViewThatFits(in: .horizontal) {
                        Text(todo.title).font(CompactList.meta).foregroundStyle(Theme.accent).lineLimit(1)
                        ThemedIcon(Theme.Icon.todo).font(CompactList.meta).foregroundStyle(Theme.accent).help(todo.title)
                    }
                }
            }
            .animation(UltracodeMark.motion, value: Ultracode.rowMark(session))
            Spacer(minLength: Theme.Space.xs)
            // Awaiting Reply in words (#5096): the dot is a seen agent's gray.
            if !hideState && (session.awaitsYourReply(muted: muted) || session.showsJustFinished(muted: muted)) {
                Text(session.stateLabel(muted: muted)).font(CompactList.metaStrong).foregroundStyle(session.stateTone(muted: muted).text).lineLimit(1).fixedSize()
            }
            if muted { ThemedIcon(Theme.Icon.muted).font(CompactList.meta).foregroundStyle(.secondary).accessibilityLabel("Notifications muted") }
            AgentTimeText(time: time, fallback: session.updatedAt, font: CompactList.meta.monospacedDigit())
        }
    }

    private var pendingCount: Bool {
        false
    }

    @MainActor var place: String? {
        let primaryTab = session.displayTabName(preferTab: preferHerdrTabName)
        let titleDetail = session.displayTitleDetail(preferTab: preferHerdrTabName)
        let slot = (pane == nil && primaryTab == nil) ? session.slotLabel : nil
        let location = space.flatMap { $0.isEmpty ? nil : $0 }.map { name in slot.map { name + " › " + $0 } ?? name } ?? slot
        // The starter mark stands in for its agent's name (one line has no room for both; the web's phone strip does so).
        let name = pane.map { $0.launcher ? nil : $0.name } ?? session.sourceSubtitle
        let parts = [highlightReason, titleDetail, name, host, location].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }
}



/// The pages the Agents list opens, in either layout (`SplitNavigation`).
private struct AgentsDestinations: ViewModifier {
    @Binding var path: NavigationPath
    /// The Sidebar layout (#6332): the Persona page's places (Inbox, To-dos, Machines, extension pages) open on the same
    /// path, registered here with the Agents' own; nil elsewhere. `path` stays present in both layouts for task lineage.
    var unifiedPath: Binding<NavigationPath>? = nil

    func body(content: Content) -> some View {
        #if os(iOS)
        if let unifiedPath {
            agents(content).modifier(ShellDestinations(path: unifiedPath, enabled: true, agentRoutes: false))
        } else {
            agents(content)
        }
        #else
        agents(content)
        #endif
    }

    private func agents(_ content: Content) -> some View {
        content.modifier(AgentRouteDestinations(
            path: $path,
            style: .splitDetail,
            includesAgentsCatalog: true
        ))
    }
}


/// The Agents page's top bar in the shell (docs/apple/ios.md「New shell」): the same face and switch as Assistant's, in the same places,
/// over the navigation bar (kept for its search field), New Session on the right; tapping the selected Agents opens the list's
/// options (Group By, Display, Machines…).
struct AgentsTopBar: View, Equatable {
    @Environment(AppModel.self) private var model
    /// iPhone Duo's bars down the side: the bar is the side rail there (`ShellSideRail`).
    @Environment(\.shellRailEdge) private var railEdge
    let shell: ShellState
    var menuActions: AgentsListMenu.Actions
    var newSession: () -> Void // sets the page's state: the same each time

    /// The bar holds the list's options menu: built again with the page (a new `newSession` each time), an open menu
    /// went back to its top (see `ShellSwitch`).
    nonisolated static func == (a: Self, b: Self) -> Bool { a.shell === b.shell && a.menuActions === b.menuActions }

    @ViewBuilder private var newButton: some View {
        if SecondaryLayout<AgentDirectoryPlacement>(model.hub).shows(.newAgent) {
            ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Session [Chats View 58e21b]"), id: "agents-new", action: newSession)
        }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentsTopBar")
        #endif
        @Bindable var model = model
        if let railEdge {
            ShellSideRail(edge: railEdge) {
                ShellPersonaButton(id: "work-sidebar-button") { shell.drawer.open() }
                newButton
            } switcher: {
                ShellSwitch(tab: $model.selectedTab, axis: .vertical) { EmptyView() } workMenu: {
                    AgentsListMenu(actions: menuActions, inline: true)
                }
            }
            .shellTopBarScaled()
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agents-top-bar")
            .modifier(ShellBarAtRest(page: 1)) // ShellMovingBar stands in while the strip slides
        } else if shell.tabBar {
            // The Tab Bar layout (#24480): no switch, the places are along the foot. ⋯ and New Session stay.
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ShellPersonaButton(id: "work-sidebar-button") { shell.drawer.open() }
                Spacer(minLength: 0)
                Menu { AgentsListMenu(actions: menuActions, inline: true) } label: {
                    ShellCircleLabel(symbol: Theme.Icon.more)
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "agents.options", defaultValue: "Display", comment: "The Agents list's options on the tab bar layout: grouping, what it shows, the computers"))
                .accessibilityIdentifier("agents-options")
                newButton
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.top, Theme.Space.xxs)
            .shellTopBarScaled()
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agents-top-bar")
            .modifier(ShellBarAtRest(page: 1))
        } else {
            row($model.selectedTab)
        }
    }

    private func row(_ tab: Binding<AppTab>) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            ShellPersonaButton(id: "work-sidebar-button") { shell.drawer.open() }
            Spacer(minLength: 0)
            newButton
        }
        .overlay(alignment: .top) {
            ShellSwitch(tab: tab) { EmptyView() } workMenu: {
                AgentsListMenu(actions: menuActions, inline: true)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.xxs)
        .shellTopBarScaled()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agents-top-bar") // ShellSearchTests: nothing of it over the search field
        .modifier(ShellBarAtRest(page: 1)) // ShellMovingBar stands in while the strip slides
    }
}

// MARK: Governed interactive controls shared by BySpace / ByRepo / ByState extensions

extension AgentsList {
    func agentsFoldTrigger<Label: View>(id: String, @ViewBuilder label: () -> Label) -> some View {
        Button { toggleFold(id) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsSectionFold<Label: View, Accessory: View>(
        title: String,
        foldID: String,
        folded: Bool,
        detail: String,
        identifier: String? = nil,
        topPadding: CGFloat = Theme.Space.flush,
        bottomPadding: CGFloat = Theme.Space.flush,
        shown: Bool? = nil,
        @ViewBuilder label: () -> Label,
        @ViewBuilder accessory: () -> Accessory
    ) -> some View {
        FoldButton(title: title, folded: folded, detail: detail, identifier: identifier,
                   topPadding: topPadding, bottomPadding: bottomPadding,
                   action: { if let shown { toggleFold(foldID, shown: shown) } else { toggleFold(foldID) } },
                   label: label, accessory: accessory)
    }

    func agentsSectionFold<Label: View>(
        title: String,
        foldID: String,
        folded: Bool,
        detail: String,
        topPadding: CGFloat = Theme.Space.flush,
        bottomPadding: CGFloat = Theme.Space.flush,
        shown: Bool? = nil,
        @ViewBuilder label: () -> Label
    ) -> some View {
        FoldButton(title: title, folded: folded, detail: detail,
                   topPadding: topPadding, bottomPadding: bottomPadding) {
            if let shown { toggleFold(foldID, shown: shown) } else { toggleFold(foldID) }
        } label: {
            label()
        }
    }

    func agentsBadgeCount(_ count: Int, tone: StatusTone) -> some View {
        CountBadge(count: count, look: .tone(tone))
    }

    #if os(iOS)
    func agentsWorktreeCatalogControl<Label: View, MenuContent: View>(
        _ w: RepoTree.Worktree,
        @ViewBuilder label: () -> Label,
        @ViewBuilder actions: () -> MenuContent
    ) -> some View {
        WorkspaceSidebarControl(open: { openWorktree(w) }, label: label, actions: actions)
    }
    #endif

    func agentsWorktreeOpen<Label: View>(_ w: RepoTree.Worktree, @ViewBuilder label: () -> Label) -> some View {
        Button { openWorktree(w) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsWorktreeToggle<Label: View>(_ w: RepoTree.Worktree, @ViewBuilder label: () -> Label) -> some View {
        Button { toggleWorktree(w) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsTodoSpaceItem(group: SpaceGroup) -> some View {
        TodoSpaceMenuItem(group: group) { todoID in openFromList(TodoDetailRoute(id: todoID)) }
    }

    func agentsOpenTodoTrigger<Label: View>(id: String, @ViewBuilder label: () -> Label) -> some View {
        Button { openFromList(TodoDetailRoute(id: id)) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsOpenSessionTrigger<Label: View>(key: SessionKey, @ViewBuilder label: () -> Label) -> some View {
        Button { openFromList(key) } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsQuietToggle<Label: View>(id: String, open: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button {
            withAnimation(Theme.Motion.standard) {
                if open { expandedQuiet.remove(id) } else { expandedQuiet.insert(id) }
            }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsShowAllTrigger<Label: View>(key: String, open: Bool, @ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                if open { _ = expandedIdle.remove(key) } else { _ = expandedIdle.insert(key) }
            }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsExpandIdleTrigger<Label: View>(key: String, @ViewBuilder label: () -> Label) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) { _ = expandedIdle.insert(key) }
        } label: { label() }
            .buttonStyle(.plain)
    }

    func agentsCollapseIdleTrigger<Label: View>(key: String, @ViewBuilder label: () -> Label) -> some View {
        Button {
            withAnimation(Theme.Motion.standard) { _ = expandedIdle.remove(key) }
        } label: { label() }
    }

    func agentsMarkSeenMenuItem(_ rows: [Session]) -> some View {
        Button { model.markSeen(rows.map(\.key)) } label: {
            Label(StateName.markAllSeen(), systemImage: Theme.Icon.success)
        }
    }

    /// A section's Clear Seen (N) (#12514): the rows read during this visit and kept there leave it, as a pull to refresh
    /// lets every one of them go; under a quick filter they leave the list, as its Mark All as Seen's do.
    func clearSeenButton(_ keys: [SessionKey]) -> some View {
        Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) {
                model.releaseSeen(keys)
                kept.subtract(keys)
            }
        } label: {
            Text(SeenRows.clearTitle(keys.count))
                .font(Theme.Font.secondary)
                .foregroundStyle(Theme.accent)
                .textCase(nil)
                .lineLimit(1)
                .fixedSize()
                .tapTargetHeight(alignment: .bottom)
                .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .accessibilityHint(SeenRows.clearHint)
        .accessibilityIdentifier("agents.clearSeen")
    }

    @ViewBuilder func agentsSpaceHeaderActions(_ g: SpaceGroup) -> some View {
        if SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group)).shows(.newInGroup),
           let folder = availableProjectFolder(g) {
            Button {
                startingProject = folder
            } label: {
                ThemedIcon(Theme.Icon.add).font(Theme.Font.label).foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("agents.project.new")
            .accessibilityLabel("New Agent in \(g.headingLabel)")
        }
        let groupLayout = SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group))
        if g.workspaceGroupID == nil, groupLayout.choice(.groupActions) != .hidden {
            Menu {
                if groupLayout.choice(.newInGroup) == .more { newInGroupAction(g) }
                spaceMenu(g)
            } label: {
                headerMenuLabel
            }
            // Compact List: as quiet as the counts beside it (a Menu's label takes the accent otherwise).
            .tint(compact ? Color.secondary : nil)
            .labelOnlyMenu()
            .accessibilityLabel("More actions for \(g.name) [Chats View 661d12]")
        }
    }

    /// The long press on a space's header or on its Idle Spaces row (#19119): New Agent there, then the ⋯'s items. It
    /// had only New Agent, and only while that could start, so most idle rows took a long press without a menu.
    @ViewBuilder func spaceLongPressMenu(_ g: SpaceGroup) -> some View {
        let layout = SecondaryLayout<AgentDirectoryPlacement>(model.link(g.group))
        if layout.choice(.newInGroup) != .hidden { newInGroupAction(g) }
        if layout.choice(.groupActions) == .more, g.workspaceGroupID == nil {
            Menu("Group Actions") { spaceMenu(g) }
        } else if layout.choice(.groupActions) != .hidden {
            spaceMenu(g)
        }
    }

    @ViewBuilder func newInGroupAction(_ g: SpaceGroup) -> some View {
        if let folder = availableProjectFolder(g) {
            Button {
                startingProject = folder
            } label: {
                Label("New Agent in \(g.headingLabel)", systemImage: Theme.Icon.add)
            }
        }
    }
}

extension View {
    /// The rename prompt for a space (a herdr workspace, a Tern session): one name.
    func renameSpaceAlert(_ group: Binding<SpaceGroup?>) -> some View { modifier(RenameSpaceAlert(group: group)) }
    /// The rename prompt for an agent: its herdr or Tern tab and its Claude session name.
    func renameSessionAlert(_ session: Binding<Session?>) -> some View { modifier(RenameSessionAlert(session: session)) }
}

private struct RenameSpaceAlert: ViewModifier {
    @Environment(AppModel.self) private var model
    @Binding var group: SpaceGroup?
    @State private var name = ""

    func body(content: Content) -> some View {
        content
            .alert("Rename Space", isPresented: Binding(get: { group != nil }, set: { if !$0 { group = nil } })) {
                TextField(String(localized: "Space name"), text: $name)
                Button("Cancel", role: .cancel) {}
                Button("Save") {
                    if let g = group { Task { await model.renameSpace(g, to: name) } }
                }
            } message: {
                if let note = SpaceRenameForm.note(group) { Text(note) }
            }
            .onChange(of: group?.id) { _, _ in name = group?.name ?? "" }
    }
}

private struct RenameSessionAlert: ViewModifier {
    @Environment(AppModel.self) private var model
    @Binding var session: Session?
    @State private var tab = ""
    @State private var title = ""

    private var unified: Bool {
        guard let session else { return false }
        return SessionRenameForm.isUnified(session, preferHerdrTabName: model.prefersHerdrTabName(for: session))
    }

    func body(content: Content) -> some View {
        content
            .alert("Rename [Chats View 0d0cba]", isPresented: Binding(get: { session != nil }, set: { if !$0 { session = nil } })) {
                if unified {
                    TextField(SessionRenameForm.unifiedField, text: $tab)
                } else {
                    if let session, SessionRenameForm.showsTab(session) { TextField(SessionRenameForm.tabField(session), text: $tab) }
                    TextField(String(localized: "Session name"), text: $title)
                }
                Button("Cancel", role: .cancel) {}
                Button("Save") {
                    guard let s = session else { return }
                    let body = SessionRenameForm.body(s, tab: tab, title: title, unified: unified)
                    guard body.tabName != nil || body.title != nil else { return }
                    Task { await model.renameSession(s.key, tab: body.tabName, title: body.title) }
                }
            } message: {
                if let session {
                    if unified {
                        Text(SessionRenameForm.unifiedNote(session))
                    } else if SessionRenameForm.showsTab(session) {
                        Text(SessionRenameForm.tabNote(session))
                    }
                }
            }
            .onChange(of: session?.id) { _, _ in
                tab = session?.slotName ?? ""
                title = session?.title ?? ""
            }
    }
}

/// A section header that folds its section: the header itself plus a chevron, spoken as "name, expanded / collapsed, …".
/// A finger's height whatever the header draws (#3753). Optional vertical padding stays inside the plain button's label so
/// the hit area covers the full height of the header cell (#13575).
struct FoldButton<Content: View, Accessory: View>: View {
    var title: String
    var folded: Bool
    var detail: String
    var identifier: String? = nil
    var topPadding: CGFloat = Theme.Space.flush
    var bottomPadding: CGFloat = Theme.Space.flush
    var action: () -> Void
    @ViewBuilder var label: Content
    @ViewBuilder var accessory: Accessory

    var body: some View {
        if Accessory.self == EmptyView.self {
            Button(action: action) {
                HStack(spacing: Theme.Space.sm) {
                    label
                    Spacer(minLength: 4)
                    FoldChevron(folded: folded)
                }
                .modifier(TouchHeight(alignment: .bottom))
                #if os(iOS)
                .padding(.top, topPadding)
                .padding(.bottom, bottomPadding)
                #endif
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .modifier(FoldSpoken(title: title, folded: folded, detail: detail))
        } else {
            HStack(spacing: Theme.Space.sm) {
                Button(action: action) {
                    label
                        .modifier(TouchHeight(alignment: .bottom))
                        #if os(iOS)
                        .padding(.top, topPadding)
                        .padding(.bottom, bottomPadding)
                        #endif
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .modifier(FoldSpoken(title: title, folded: folded, detail: detail, identifier: identifier))
                accessory
                    #if os(iOS)
                    .padding(.top, topPadding)
                    .padding(.bottom, bottomPadding)
                    #endif
                Button(action: action) {
                    FoldChevron(folded: folded)
                        .tapTargetFrame(alignment: .bottomTrailing)
                        #if os(iOS)
                        .padding(.top, topPadding)
                        .padding(.bottom, bottomPadding)
                        #endif
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityHidden(true)
            }
        }
    }
}

extension FoldButton where Accessory == EmptyView {
    init(title: String, folded: Bool, detail: String, topPadding: CGFloat = Theme.Space.flush,
         bottomPadding: CGFloat = Theme.Space.flush, action: @escaping () -> Void, @ViewBuilder label: () -> Content) {
        self.init(title: title, folded: folded, detail: detail, identifier: nil, topPadding: topPadding,
                  bottomPadding: bottomPadding, action: action, label: label, accessory: { EmptyView() })
    }
}

/// How a fold button is spoken: "name, expanded / collapsed, …", one button.
private struct FoldSpoken: ViewModifier {
    var title: String
    var folded: Bool
    var detail: String
    var identifier: String? = nil

    func body(content: Content) -> some View {
        let spoken = content
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, folded ? String(localized: "Collapsed [Readiness Card ee6046]") : String(localized: "Expanded"), detail].filter { !$0.isEmpty }
                .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
            .accessibilityAddTraits(.isButton)
        if let identifier { spoken.accessibilityIdentifier(identifier) } else { spoken }
    }
}

struct SectionHeader: View {
    var title: String
    var count: Int?
    var tone: StatusTone
    var symbol: String? = nil
    @Environment(\.compactList) private var compact

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            if let symbol { ThemedIcon(symbol).foregroundStyle(tone.dot).accessibilityHidden(true) }
            if compact {
                Text(title).font(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
            } else {
                Text(title)
            }
            if let count { CountBadge(count: count, look: .tone(tone)) }
        }
    }
}

/// Where an agent was opened (#2526): Lark Group (botmux; a tap opens its Feishu topic) or In a Tab (a terminal engine's
/// pane), each on its own tint, or Desktop App (an Orca chat, #17056) as a neutral chip. A small chip under the row's
/// time, so the title keeps its whole line (#3043).
struct SourceLabel: View {
    var source: SessionSource
    var link: URL?
    @Environment(\.openURL) private var openURL

    private var look: Chip.Look {
        switch source {
        case .feishu: .tint(Theme.sourceFeishu)
        case .terminal: .tint(Theme.sourceTerminal)
        case .desktop: .neutral
        }
    }

    var body: some View {
        let chip = Chip(text: source.label, look: look, compact: true)
        if source == .feishu, let link {
            Button { openURL(link) } label: { chip }
                .buttonStyle(.plain)
                .accessibilityLabel("Lark group. Opens this topic in Lark.")
                .accessibilityIdentifier("agents.row.source")
        } else {
            chip.accessibilityIdentifier("agents.row.source")
        }
    }
}

/// Pin / mute a space: the ⋯ on its header in Develop, the menu of its page, the long press on a folded row.
struct SpaceMenuItems: View {
    @Environment(AppModel.self) private var model
    var group: SpaceGroup
    var rename: (() -> Void)? = nil
    var open: (() -> Void)? = nil
    var linkTodo: (() -> Void)? = nil

    var body: some View {
        if let open {
            Button(action: open) { Label("Open Space", systemImage: Theme.Icon.openSpace) }
        }
        let unread = group.sessions.filter { $0.needsSeen(muted: model.isMuted($0)) }.map(\.key)
        if !unread.isEmpty {
            Button { model.markSeen(group.sessions.map(\.key)) } label: {
                Label(StateName.markAllSeen(unread.count), systemImage: Theme.Icon.success)
            }
        }
        if let rename, group.spaceID != "-", !group.isHomeSpace {
            Button(action: rename) { Label("Rename Space", systemImage: Theme.Icon.edit) }
        }
        if let linkTodo {
            SpaceTodoMenu(group: group, link: linkTodo)
        }
        Button { model.togglePin(group) } label: {
            Label(model.isPinned(group) ? String(localized: "Unpin Space") : String(localized: "Pin Space"), systemImage: model.isPinned(group) ? Theme.Icon.unpin : Theme.Icon.pin)
        }
        Button { model.toggleMute(group) } label: {
            Label(model.isMuted(group) ? String(localized: "Unmute Space") : String(localized: "Mute Space"), systemImage: model.isMuted(group) ? Theme.Icon.unmute : Theme.Icon.mute)
        }
    }
}

/// Agents' Needs your input: every card but the assistant's, on the machine and hub picked. A card on no session (`personad
/// ask` outside herdr) or on one not listed yet is here too, as the tab's badge counts it (#4059).
enum AgentsNeedsYou {
    static func cards(_ all: [Interaction], session: (SessionKey) -> Session?, machine: String = "", hub: String? = nil,
                      excluding: Set<SessionKey> = []) -> [Interaction] {
        let matched = all.filter { ix in
            session(ix.sessionKey)?.assistant != true && session(ix.sessionKey)?.hiddenByDirectory != true && (machine.isEmpty || ix.machineRef.path == machine)
                && (hub.map { HubFilter.matches($0, ix.group) } ?? true)
        }
        return BotHomeChats.visibleCards(matched, excluding: excluding)
    }
}

