import PersonaWire

/// The secondary-page controls implemented by the Apple hosts. Their identities and
/// recommended visibility mirror the Hub recommendation for each region and device.
public protocol SecondaryPlacementAction: RawRepresentable, CaseIterable, Sendable where RawValue == String {
    static var region: SecondaryPlacementRegion { get }
    var defaultVisibility: UIPlacementVisibility { get }
    var isHostedOnMac: Bool { get }
    var macDefaultVisibility: UIPlacementVisibility { get }
}

public extension SecondaryPlacementAction {
    var id: UIPlacementID { UIPlacementID(rawValue) }
    var isHostedOnMac: Bool { false }
    var macDefaultVisibility: UIPlacementVisibility { defaultVisibility }

    func defaultVisibility(on scope: AppleUIPlacementScope) -> UIPlacementVisibility {
        scope == .mac && isHostedOnMac ? macDefaultVisibility : defaultVisibility
    }

    /// The position the control occupies before adoption; equals `defaultVisibility` for controls
    /// that were already governed. Hidden-by-recommendation, visible-native entries override it.
    var nativeVisibility: UIPlacementVisibility { defaultVisibility }

    /// A secondary page follows its native layout until a person chooses a placement for this device.
    func visibility(in projection: UIPlacementProjection?, native: UIPlacementVisibility) -> UIPlacementVisibility {
        projection?.deviceVisibility(of: id) ?? native
    }
}

public enum SecondaryPlacementRegion: String, CaseIterable, Sendable {
    case sidebarConversations = "core/navigation.sidebar-conversations"
    case conversationMenu = "core/navigation.sidebar-conversation-menu"
    case inboxList = "core/inbox.list-toolbar"
    case inboxDetail = "core/inbox.detail-toolbar"
    case taskBoard = "core/tasks.board-toolbar"
    case taskList = "core/tasks.list-toolbar"
    case taskDetail = "core/tasks.detail-toolbar"
    case agentDirectory = "core/agents.directory-actions"
    case agentRow = "core/agents.row-menu"
    case agentWorktree = "core/agents.worktree-actions"
    case agentHistory = "core/agents.history-actions"
    case terminal = "core/terminal.history-and-pane-actions"
    case fileBrowser = "core/files.browser-toolbar"
    case fileWorkspace = "core/files.workspace-tabs"
    case filePreview = "core/files.preview-toolbar"
    case webPreview = "core/web-and-document-preview.toolbar"
    case assistantMigration = "core/settings.assistant-migration"

    public var id: UIPlacementRegionID { UIPlacementRegionID(rawValue) }

    public func actions(on scope: AppleUIPlacementScope) -> [any SecondaryPlacementAction] {
        let actions = allActions
        return scope == .mac ? actions.filter(\.isHostedOnMac) : actions
    }

    public static func registrations(on scope: AppleUIPlacementScope) -> [UIPlacementRegion] {
        allCases.compactMap { region in
            let entries = region.actions(on: scope)
            return entries.isEmpty ? nil : UIPlacementRegion(id: region.id, entries: Set(entries.map(\.id)))
        }
    }

    private var allActions: [any SecondaryPlacementAction] {
        switch self {
        case .sidebarConversations: SidebarConversationPlacement.allCases
        case .conversationMenu: ConversationMenuPlacement.allCases
        case .inboxList: InboxListPlacement.allCases
        case .inboxDetail: InboxDetailPlacement.allCases
        case .taskBoard: TaskBoardPlacement.allCases
        case .taskList: TaskListPlacement.allCases
        case .taskDetail: TaskDetailPlacement.allCases
        case .agentDirectory: AgentDirectoryPlacement.allCases
        case .agentRow: AgentRowPlacement.allCases
        case .agentWorktree: AgentWorktreePlacement.allCases
        case .agentHistory: AgentHistoryPlacement.allCases
        case .terminal: TerminalPlacement.allCases
        case .fileBrowser: FileBrowserPlacement.allCases
        case .fileWorkspace: FileWorkspacePlacement.allCases
        case .filePreview: FilePreviewPlacement.allCases
        case .webPreview: WebPreviewPlacement.allCases
        case .assistantMigration: AssistantMigrationPlacement.allCases
        }
    }
}

public enum AssistantMigrationPlacement: String, CaseIterable, SecondaryPlacementAction {
    case move = "core/assistant-migration"

    public static let region = SecondaryPlacementRegion.assistantMigration
    public var defaultVisibility: UIPlacementVisibility { .hidden }

    public func shows(in projection: UIPlacementProjection?) -> Bool {
        guard let item = projection?.entries.first(where: { $0.id == id }),
              item.source == .override || item.deviceVisibility != nil else { return false }
        return item.visibility == .pinned || item.visibility == .more
    }
}

public enum SidebarConversationPlacement: String, CaseIterable, SecondaryPlacementAction {
    case directionBadge = "core/navigation.conversation-row-direction-badge"

    public static let region = SecondaryPlacementRegion.sidebarConversations
    public var defaultVisibility: UIPlacementVisibility { .hidden }
    public var isHostedOnMac: Bool { true }

    public func shows(in projection: UIPlacementProjection?) -> Bool {
        visibility(in: projection, native: defaultVisibility) == .pinned
    }
}

/// Conversation row and chat menu actions that already shipped on iPhone and iPad. The catalog
/// recommendation starts hidden; until the owner adopts the item the native menu position is kept
/// (pre-adoption mount, #45619).
public enum ConversationMenuPlacement: String, CaseIterable, SecondaryPlacementAction {
    case markRead = "core/navigation.conversation-mark-read"
    case rename = "core/navigation.conversation-rename"
    case compact = "core/navigation.conversation-compact"
    case clear = "core/navigation.conversation-clear"
    case newMain = "core/navigation.conversation-new-main"
    case archive = "core/navigation.conversation-archive"
    case delete = "core/navigation.conversation-delete"

    public static let region = SecondaryPlacementRegion.conversationMenu
    public var defaultVisibility: UIPlacementVisibility { .hidden }

    /// The position these actions occupy in the native menu before the owner chooses a placement.
    public var fixedPosition: UIPlacementVisibility { .more }

    public var nativeVisibility: UIPlacementVisibility { fixedPosition }

    public func shows(in projection: UIPlacementProjection?) -> Bool {
        visibility(in: projection, native: nativeVisibility) != .hidden
    }

    /// Pure decision used by the sidebar row menu: the host's own availability/state conditions
    /// stay authoritative, and the placement only hides an action after those conditions pass.
    public func isShown(in projection: UIPlacementProjection?, available: Bool) -> Bool {
        available && shows(in: projection)
    }
}

public enum InboxListPlacement: String, CaseIterable, SecondaryPlacementAction {
    case filters = "core/inbox.filters"
    case search = "core/inbox.search"
    case folders = "core/inbox.folders"
    case sourceScopes = "core/inbox.source-scopes"
    case history = "core/inbox.history"
    case selectionActions = "core/inbox.selection-actions"

    public static let region = SecondaryPlacementRegion.inboxList
    public var defaultVisibility: UIPlacementVisibility { .pinned }
    public var isHostedOnMac: Bool { self == .history }
}

public enum InboxDetailPlacement: String, CaseIterable, SecondaryPlacementAction {
    case createTodo = "core/inbox.create-todo"
    case openSource = "core/inbox.open-source"
    case handOff = "core/inbox.hand-off"
    case detailStatus = "core/inbox.detail-status"
    case replyQuote = "core/inbox.reply-quote"

    public static let region = SecondaryPlacementRegion.inboxDetail
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .createTodo, .detailStatus, .replyQuote: .more
        case .openSource, .handOff: .pinned
        }
    }
}

public enum TaskBoardPlacement: String, CaseIterable, SecondaryPlacementAction {
    case find = "core/tasks.board-find"
    case openDetail = "core/tasks.open-detail"
    case create = "core/tasks.create"

    public static let region = SecondaryPlacementRegion.taskBoard
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .find, .openDetail: .pinned
        case .create: .hidden
        }
    }

    /// New Task ships in the board header; its released mount is pinned before adoption (#45619).
    public var fixedPosition: UIPlacementVisibility? { self == .create ? .pinned : nil }
    public var nativeVisibility: UIPlacementVisibility { fixedPosition ?? defaultVisibility }
}

public enum TaskListPlacement: String, CaseIterable, SecondaryPlacementAction {
    case complete = "core/tasks.list-complete"
    case delete = "core/tasks.list-delete"
    case open = "core/tasks.list-open"

    public static let region = SecondaryPlacementRegion.taskList
    public var defaultVisibility: UIPlacementVisibility { .hidden }

    public var fixedPosition: UIPlacementVisibility { .more }

    public var nativeVisibility: UIPlacementVisibility { fixedPosition }
}

public enum TaskDetailPlacement: String, CaseIterable, SecondaryPlacementAction {
    case quiet = "core/tasks.quiet"
    case delete = "core/tasks.delete"
    case handoff = "core/tasks.handoff"
    case edit = "core/tasks.edit"
    case rename = "core/tasks.rename"
    case linkAgent = "core/tasks.link-agent"
    case markSeen = "core/tasks.mark-seen"
    case addGate = "core/tasks.add-gate"

    public static let region = SecondaryPlacementRegion.taskDetail
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .quiet, .delete: .more
        case .handoff: .pinned
        case .edit, .rename, .linkAgent, .markSeen, .addGate: .hidden
        }
    }

    /// Native menu position before adoption (#45619).
    public var fixedPosition: UIPlacementVisibility? {
        switch self {
        case .edit, .rename, .linkAgent, .markSeen, .addGate: .more
        default: nil
        }
    }

    public var nativeVisibility: UIPlacementVisibility { fixedPosition ?? defaultVisibility }
}

public enum AgentDirectoryPlacement: String, CaseIterable, SecondaryPlacementAction {
    case search = "core/agents.directory-search"
    case filters = "core/agents.directory-filters"
    case grouping = "core/agents.directory-grouping"
    case sort = "core/agents.directory-sort"
    case style = "core/agents.directory-style"
    case newAgent = "core/agents.directory-new-agent"
    case shell = "core/agents.directory-shell"
    case newInGroup = "core/agents.directory-new-in-group"
    case groupActions = "core/agents.directory-group-actions"

    public static let region = SecondaryPlacementRegion.agentDirectory
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .search: .hidden
        case .filters, .newAgent, .newInGroup: .pinned
        case .grouping, .sort, .style, .shell, .groupActions: .more
        }
    }
    public var isHostedOnMac: Bool { self == .search || self == .filters }
    public var macDefaultVisibility: UIPlacementVisibility { .pinned }
}

public enum AgentRowPlacement: String, CaseIterable, SecondaryPlacementAction {
    case seen = "core/agents.row-seen"
    case attach = "core/agents.row-attach"
    case pin = "core/agents.row-pin"
    case rename = "core/agents.row-rename"
    case mute = "core/agents.row-mute"
    case handOff = "core/agents.row-hand-off"
    case linkTodo = "core/agents.row-link-todo"
    case unlinkTodo = "core/agents.row-unlink-todo"
    case moveDirection = "core/agents.row-move-direction"
    case copyFolder = "core/agents.row-copy-folder"
    case copyResume = "core/agents.row-copy-resume"
    case close = "core/agents.row-close"
    case delete = "core/agents.row-delete"

    public static let region = SecondaryPlacementRegion.agentRow
    public var defaultVisibility: UIPlacementVisibility { .more }
}

public enum AgentWorktreePlacement: String, CaseIterable, SecondaryPlacementAction {
    case open = "core/agents.worktree-open"
    case newAgent = "core/agents.worktree-new-agent"
    case newChild = "core/agents.worktree-new-child"
    case rename = "core/agents.worktree-rename"
    case copyName = "core/agents.worktree-copy-name"
    case copyPath = "core/agents.worktree-copy-path"
    case parent = "core/agents.worktree-parent"
    case delete = "core/agents.worktree-delete"

    public static let region = SecondaryPlacementRegion.agentWorktree
    public var defaultVisibility: UIPlacementVisibility { .more }
}

public enum AgentHistoryPlacement: String, CaseIterable, SecondaryPlacementAction {
    case restore = "core/agents.history-restore"

    public static let region = SecondaryPlacementRegion.agentHistory
    public var defaultVisibility: UIPlacementVisibility { .pinned }
}

public enum TerminalPlacement: String, CaseIterable, SecondaryPlacementAction {
    case new = "core/terminal.new"
    case history = "core/terminal.history"
    case renameTab = "core/terminal.rename-tab"
    case closeTab = "core/terminal.close-tab"
    case shortcuts = "core/terminal.shortcuts"
    case wrap = "core/terminal.wrap"
    case settings = "core/terminal.settings"
    case reconnect = "core/terminal.reconnect"

    public static let region = SecondaryPlacementRegion.terminal
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .new, .history, .shortcuts, .wrap, .settings, .reconnect: .pinned
        case .renameTab, .closeTab: .more
        }
    }
}

public enum FileBrowserPlacement: String, CaseIterable, SecondaryPlacementAction {
    case hiddenFiles = "core/files.hidden-files"
    case newFolder = "core/files.new-folder"
    case newText = "core/files.new-text"
    case upload = "core/files.upload"
    case download = "core/files.download"
    case rename = "core/files.rename"
    case move = "core/files.move"
    case copyTo = "core/files.copy-to"
    case copyPath = "core/files.copy-path"
    case delete = "core/files.delete"

    public static let region = SecondaryPlacementRegion.fileBrowser
    public var defaultVisibility: UIPlacementVisibility { .more }
}

public enum FileWorkspacePlacement: String, CaseIterable, SecondaryPlacementAction {
    case workspaceBrowser = "core/files.workspace-browser"
    case workspaceGit = "core/files.workspace-git"
    case workspaceReview = "core/files.workspace-review"
    case gitHistory = "core/files.git-history"
    case diffScope = "core/files.diff-scope"
    case reviewCommit = "core/files.review-commit"

    public static let region = SecondaryPlacementRegion.fileWorkspace
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .workspaceBrowser, .workspaceGit: .more
        case .workspaceReview, .gitHistory, .diffScope, .reviewCommit: .pinned
        }
    }
}

public enum FilePreviewPlacement: String, CaseIterable, SecondaryPlacementAction {
    case viewMode = "core/files.view-mode"
    case edit = "core/files.edit"
    case previewReload = "core/files.preview-reload"
    case previewPort = "core/files.preview-port"
    case archiveEntryDownload = "core/files.archive-entry-download"
    case archiveFilter = "core/files.archive-filter"

    public static let region = SecondaryPlacementRegion.filePreview
    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .viewMode, .edit, .previewReload, .archiveEntryDownload: .more
        case .previewPort, .archiveFilter: .pinned
        }
    }
}

public enum WebPreviewPlacement: String, CaseIterable, SecondaryPlacementAction {
    case copyLink = "core/web-and-document-preview.copy-link"
    case openTab = "core/web-and-document-preview.open-tab"

    public static let region = SecondaryPlacementRegion.webPreview
    public var defaultVisibility: UIPlacementVisibility { .more }
}
