#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

enum SecondaryLayoutPage: String, CaseIterable, Identifiable {
    case conversation, inbox, tasks, agents, terminal, files, webPreview

    var id: Self { self }

    var title: LocalizedStringResource {
        switch self {
        case .conversation: "Conversation Menu"
        case .inbox: "Inbox"
        case .tasks: "Tasks"
        case .agents: "Agents"
        case .terminal: "Terminal"
        case .files: "Files"
        case .webPreview: "Web Preview"
        }
    }

    var regions: [SecondaryPlacementRegion] {
        switch self {
        case .conversation: [.conversationMenu]
        case .inbox: [.inboxList, .inboxDetail]
        case .tasks: [.taskList, .taskBoard, .taskDetail]
        case .agents: [.agentDirectory, .agentRow, .agentWorktree, .agentHistory]
        case .terminal: [.terminal]
        case .files: [.fileBrowser, .fileWorkspace, .filePreview]
        case .webPreview: [.webPreview]
        }
    }
}

struct SecondaryLayoutPageView: View {
    let page: SecondaryLayoutPage

    var body: some View {
        SettingsForm {
            Section {
                ForEach(page.regions, id: \.self) { region in
                    NavigationLink {
                        SecondaryLayoutRegionView(region: region)
                    } label: {
                        Text(region.title)
                    }
                    .accessibilityIdentifier("interface-layout-\(region.rawValue)")
                }
            } footer: {
                LayoutScopeNote()
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: page.title))
        .navigationBarTitleDisplayMode(.inline)
    }
}

enum DirectionBadgeSettingsState {
    static func unavailableReason(orthogonalPinsAvailable: Bool) -> String? {
        orthogonalPinsAvailable
            ? nil
            : String(localized: "Update the Persona server to mix directions into Pinned and Recent chats. Until then, directions stay in their own section and this badge is unavailable. [Direction Badge Settings]")
    }

    @MainActor
    static func showsBadge(reader: UIPlacementReader?, defaultVisibility: UIPlacementVisibility) -> Bool {
        let editor = reader?.editor(for: SidebarConversationPlacement.directionBadge.id,
                                    in: SidebarConversationPlacement.region.id)
        let visibility = editor?.hasOverride == true ? (editor?.visibility ?? defaultVisibility) : defaultVisibility
        return visibility == .pinned
    }
}

struct SecondaryLayoutRegionView: View {
    /// Actions whose native surface is regular width only; omitted from iPhone settings.
    private static let regularOnlyRowIDs: Set<String> = [
        "core/tasks.list-complete", "core/tasks.list-delete", "core/tasks.list-open",
        "core/tasks.rename", "core/tasks.link-agent",
    ]

    @Environment(AppModel.self) private var model
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.duoRegularWindow) private var duoRegularWindow
    let region: SecondaryPlacementRegion

    var body: some View {
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: region.id)
        let scope = HubLink.placementScope
        let orthogonalPinsAvailable = model.conversationPinsOrthogonal
        SettingsForm {
            Section("Visibility [Interface Layout]") {
                LayoutPlacementStatus(editor: editor, id: "interface-layout-status")
                ForEach(region.rows.filter { row in
                    ApplePlacementWindowGate.shows(
                        id: row.id.rawValue,
                        regularOnlyIDs: Self.regularOnlyRowIDs,
                        localHorizontalSizeClassRegular: horizontalSizeClass == .regular,
                        duoRegularWindow: duoRegularWindow)
                }, id: \.id) { row in
                    let isDirectionBadge = row.id == SidebarConversationPlacement.directionBadge.id
                    let prerequisiteReason = isDirectionBadge
                        ? DirectionBadgeSettingsState.unavailableReason(orthogonalPinsAvailable: orthogonalPinsAvailable)
                        : nil
                    let nativeVisibility = row.nativeVisibility
                    let nativePosition: UIPlacementVisibility? =
                        nativeVisibility == row.defaultVisibility(on: scope) ? nil : nativeVisibility
                    LayoutPlacementRow(title: String(localized: row.title), id: row.id, reader: reader,
                                       defaultVisibility: row.defaultVisibility(on: scope), region: region.id,
                                       showsDeviceChoice: region == .sidebarConversations, fixedPosition: region == .sidebarConversations,
                                       showsNativeDefault: region != .sidebarConversations,
                                       nativePosition: nativePosition,
                                       unavailableReason: prerequisiteReason,
                                       isCurrent: { model.hub?.uiPlacementEditor === reader })
                    if isDirectionBadge {
                        DirectionBadgeSettingsPreview(
                            showsBadge: DirectionBadgeSettingsState.showsBadge(
                                reader: reader,
                                defaultVisibility: row.defaultVisibility(on: scope)
                            ),
                            available: orthogonalPinsAvailable
                        )
                    }
                }
            }
            LayoutRegionActions(reader: reader, region: region.id, title: region.title,
                                disabled: region == .sidebarConversations && !orthogonalPinsAvailable)
        }
        .themedGroupedPage()
        .detailTitle(String(localized: region.title))
        .navigationBarTitleDisplayMode(.inline)
    }
}

extension SecondaryPlacementRegion {
    var title: LocalizedStringResource {
        switch self {
        case .sidebarConversations: "Conversation Rows"
        case .conversationMenu: "Conversation Menu"
        case .inboxList: "List Controls"
        case .inboxDetail: "Item Actions"
        case .taskBoard: "Board Controls"
        case .taskList: "List Controls"
        case .taskDetail: "Task Actions"
        case .agentDirectory: "Agent Directory"
        case .agentRow: "Agent Row Menu"
        case .agentWorktree: "Worktree Actions"
        case .agentHistory: "History Actions"
        case .terminal: "Terminal Controls"
        case .fileBrowser: "File Browser"
        case .fileWorkspace: "Workspace Tabs"
        case .filePreview: "File Preview"
        case .webPreview: "Preview Controls"
        case .assistantMigration: "Assistant"
        }
    }

    var rows: [LayoutAction] {
        switch self {
        // The badge region has no settings page after #44883; keep its declaration for parity but no rows.
        case .sidebarConversations: []
        case .conversationMenu: ConversationMenuPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .inboxList: InboxListPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .inboxDetail: InboxDetailPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .taskBoard: TaskBoardPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .taskList: TaskListPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .taskDetail: TaskDetailPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .agentDirectory: AgentDirectoryPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .agentRow: AgentRowPlacement.allCases.filter { $0 != .moveDirection }.map { LayoutAction(action: $0, title: $0.title) }
        case .agentWorktree: AgentWorktreePlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .agentHistory: AgentHistoryPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .terminal: TerminalPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .fileBrowser: FileBrowserPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .fileWorkspace: FileWorkspacePlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .filePreview: FilePreviewPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .webPreview: WebPreviewPlacement.allCases.map { LayoutAction(action: $0, title: $0.title) }
        case .assistantMigration: [LayoutAction(action: AssistantMigrationPlacement.move, title: "Move to another computer")]
        }
    }
}

struct LayoutAction {
    let action: any SecondaryPlacementAction
    let title: LocalizedStringResource

    var id: UIPlacementID { action.id }
    func defaultVisibility(on scope: AppleUIPlacementScope) -> UIPlacementVisibility { action.defaultVisibility(on: scope) }
    var nativeVisibility: UIPlacementVisibility { action.nativeVisibility }
}

private extension InboxListPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .filters: "Inbox Filters"
        case .search: "Search Inbox"
        case .folders: "Folders"
        case .sourceScopes: "Inbox Sources"
        case .history: "History [Inbox]"
        case .selectionActions: "Select Items"
        }
    }
}

private extension InboxDetailPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .createTodo: "Add to To-Dos"
        case .openSource: "Open Source Item"
        case .handOff: "Hand to AI"
        case .detailStatus: "Item Status"
        case .replyQuote: "Quote in Reply"
        }
    }
}

private extension TaskBoardPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .find: "Find Tasks"
        case .openDetail: "Open Task Details"
        case .create: "New Task [Tasks Kernel]"
        }
    }
}

private extension TaskDetailPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .quiet: "Mute Notifications [Tasks Kernel]"
        case .delete: "Delete Task [Tasks Kernel]"
        case .handoff: "Hand to Agent [To-do Page Button]"
        case .edit: "Edit [Tasks Kernel]"
        case .rename: "Rename Title…"
        case .linkAgent: "Link Existing Agent…"
        case .markSeen: "Mark Seen [Tasks Kernel]"
        case .addGate: "Add Blocker [Task Blockers]"
        }
    }
}

private extension TaskListPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .complete: "Complete"
        case .delete: "Delete"
        case .open: "Open Task [Tasks Kernel]"
        }
    }
}

private extension AgentDirectoryPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .search: "Search Agents"
        case .filters: "Agent Filters"
        case .grouping: "Group By [Agents Menus 399ee6]"
        case .sort: "Sort"
        case .style: "Display"
        case .newAgent: "New Agent"
        case .shell: "Open Shell"
        case .newInGroup: "New Agent in Group"
        case .groupActions: "Group Actions"
        }
    }
}

private extension ConversationMenuPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .markRead: "Mark as Read"
        case .rename: "Rename…"
        case .compact: "Compact context"
        case .clear: "Clear context"
        case .newMain: "New Main Chat…"
        case .archive: "Archive"
        case .delete: "Delete"
        }
    }
}

private extension AgentRowPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .seen: "Mark Read or Unread"
        case .attach: "Attach Live"
        case .pin: "Pin or Unpin"
        case .rename: "Rename Agent"
        case .mute: "Mute or Unmute"
        case .handOff: "Hand to Persona"
        case .linkTodo: "Link to To-Do"
        case .unlinkTodo: "Unlink To-Do"
        case .moveDirection: "Move to Direction"
        case .copyFolder: "Copy Folder Path"
        case .copyResume: "Copy Resume Command"
        case .close: "Close Agent"
        case .delete: "Delete Agent"
        }
    }
}

private extension AgentWorktreePlacement {
    var title: LocalizedStringResource {
        switch self {
        case .open: "Open Worktree"
        case .newAgent: "New Agent in Worktree"
        case .newChild: "New Child Worktree"
        case .rename: "Rename Worktree"
        case .copyName: "Copy Worktree Name"
        case .copyPath: "Copy Path"
        case .parent: "Open Parent Worktree"
        case .delete: "Delete Worktree"
        }
    }
}

private extension AgentHistoryPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .restore: "Restore Agent"
        }
    }
}

private extension TerminalPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .new: "New Terminal"
        case .history: "Terminal History"
        case .renameTab: "Rename Tab"
        case .closeTab: "Close Tab"
        case .shortcuts: "Keyboard Shortcuts"
        case .wrap: "Wrap Lines"
        case .settings: "Terminal Settings"
        case .reconnect: "Reconnect"
        }
    }
}

private extension FileBrowserPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .hiddenFiles: "Show Hidden Files"
        case .newFolder: "New Folder"
        case .newText: "New Text File"
        case .upload: "Upload"
        case .download: "Download"
        case .rename: "Rename [Chats View 0d0cba]"
        case .move: "Move"
        case .copyTo: "Copy To…"
        case .copyPath: "Copy File Path"
        case .delete: "Move to Trash"
        }
    }
}

private extension FileWorkspacePlacement {
    var title: LocalizedStringResource {
        switch self {
        case .workspaceBrowser: "Browse Files"
        case .workspaceGit: "Git Changes"
        case .workspaceReview: "Review Changes"
        case .gitHistory: "Git History"
        case .diffScope: "Diff Scope"
        case .reviewCommit: "Select Commit"
        }
    }
}

private extension FilePreviewPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .viewMode: "View Mode"
        case .edit: "Edit"
        case .previewReload: "Reload Preview"
        case .previewPort: "Preview Port"
        case .archiveEntryDownload: "Download Archive Entry"
        case .archiveFilter: "Filter Archive"
        }
    }
}

private extension WebPreviewPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .copyLink: "Copy Link"
        case .openTab: "Open in Browser"
        }
    }
}
#endif
