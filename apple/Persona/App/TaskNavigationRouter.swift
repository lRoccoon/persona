import Foundation
import Observation

/// Centralized UI navigation router for Assistant task sheets, pushed task/agent detail routes, task board transitions,
/// and conversation action-bar tray requests.
///
/// Extracted from `TasksStore` so UI navigation state changes never invalidate data/feed observers (P5), and views
/// consume one-shot route requests atomically without cross-store `.onChange` synchronization or manual double-clears.
@MainActor @Observable
final class TaskNavigationRouter {
    static let shared = TaskNavigationRouter()

    /// The task whose detail sheet or pushed detail page is open.
    /// Assigning an ordinary task clears any dispatch-specific Agent selection (`detailTaskAgent`).
    var detailTask: String? {
        didSet { detailTaskAgent = nil }
    }
    /// A dispatch's resolved Agent, carried into its task detail. Ordinary task opens clear this selection.
    private(set) var detailTaskAgent: SessionKey?
    /// The agent (not a task's, #1113) whose page the detail sheet shows instead.
    var detailAgent: SessionKey?
    /// The agent whose page the assistant page pushes full screen (the sheet's Full Screen): consumed via `takeFullAgent()`.
    var fullAgent: SessionKey?
    /// Whether the conversation's All Tasks board sheet is presented.
    var showBoard = false
    /// A tray a card asked to open over a conversation's composer (for example Today card's "N tasks in progress").
    var trayRequest: TrayRequest?
    /// A task or an agent picked on the board, promoted to detail once the board sheet finishes dismissing.
    var openAfterBoard: String?
    var openAgentAfterBoard: SessionKey?

    init() {}

    /// Whether either a task or standalone agent detail route is pending.
    var hasPendingDetail: Bool {
        detailTask != nil || detailAgent != nil
    }

    /// Opens a task's detail sheet / pushed detail page, clearing any stale dispatch Agent selection.
    func openTask(_ id: String) {
        detailTask = id
    }

    /// Opens a standalone Agent's detail sheet / pushed detail page.
    func openAgent(_ key: SessionKey) {
        detailAgent = key
    }

    /// Dismisses any active task or standalone Agent detail selection.
    func clearDetail() {
        detailTask = nil
        detailAgent = nil
    }

    /// Dismisses the task detail only if it currently displays `id`.
    func clearTaskIfShowing(_ id: String) {
        if detailTask == id { detailTask = nil }
    }

    /// Opens the conversation's All Tasks board sheet.
    func openBoard() {
        showBoard = true
    }

    /// Closes the conversation's All Tasks board sheet.
    func closeBoard() {
        showBoard = false
    }

    /// Defers opening a task until the board sheet finishes dismissing (one sheet at a time).
    func deferTaskAfterBoard(_ id: String) {
        openAgentAfterBoard = nil
        openAfterBoard = id
        showBoard = false
    }

    /// Defers opening a standalone Agent until the board sheet finishes dismissing (one sheet at a time).
    func deferAgentAfterBoard(_ key: SessionKey) {
        openAfterBoard = nil
        openAgentAfterBoard = key
        showBoard = false
    }

    /// Promotes any board-picked task or Agent into the active detail selection once the board dismisses.
    func promoteAfterBoardDismissal() {
        if let id = openAfterBoard {
            openAfterBoard = nil
            detailTask = id
        }
        if let key = openAgentAfterBoard {
            openAgentAfterBoard = nil
            detailAgent = key
        }
    }

    /// Requests an action-bar tray to open for `conversation`.
    func requestTray(_ tray: ActionTray, conversation: String) {
        trayRequest = TrayRequest(conversation: conversation, tray: tray)
    }

    /// Atomically consumes a pending tray request matching `conversation`; returns `nil` when none matches.
    func takeTrayRequest(for conversation: String) -> ActionTray? {
        guard let request = trayRequest, request.conversation == conversation else { return nil }
        trayRequest = nil
        return request.tray
    }

    /// Full Screen in the detail sheet: the sheet goes down and the agent's page is pushed onto the assistant page, the
    /// page an agent opened from the Agents tab is. Its back comes to the conversation, not to the sheet.
    func expand(_ key: SessionKey) {
        detailTask = nil
        detailAgent = nil
        fullAgent = key
    }

    /// Atomically consumes a pending full-screen agent push request.
    func takeFullAgent() -> SessionKey? {
        guard let key = fullAgent else { return nil }
        fullAgent = nil
        return key
    }

    /// A dispatch link opens only its task. On iPhone its Agent is pushed on the Assistant stack; elsewhere, or
    /// before an Agent is available, the task's own detail hosts the chat/starting state. Never open In Progress.
    func openDispatchedTask(_ id: String, agent: SessionKey?, pushAgent: Bool) {
        if pushAgent, let agent {
            expand(agent)
        } else {
            fullAgent = nil
            detailAgent = nil
            detailTask = id
            detailTaskAgent = agent
        }
    }

    /// The detail asked for (`detailTask` with its dispatch's Agent, or `detailAgent`) as a value for a stack's path, the
    /// request taken (#13156): the Sidebar layout's page pushes it on its path, so it stays with the root it was opened
    /// on (`SidebarPageRoots`) instead of being pushed by view over whatever the sidebar picks next. Nil when none is asked.
    func takeDetail() -> TaskDetailRoute? {
        let route: TaskDetailRoute
        if let id = detailTask {
            route = TaskDetailRoute(todo: id, taskAgent: detailTaskAgent)
        } else if let key = detailAgent {
            route = TaskDetailRoute(agent: key)
        } else {
            return nil
        }
        detailTask = nil
        detailAgent = nil
        return route
    }

    /// Clears every transient UI navigation route (hub switch, Demo Mode toggle, or sign-out).
    func reset() {
        detailTask = nil
        detailAgent = nil
        fullAgent = nil
        openAfterBoard = nil
        openAgentAfterBoard = nil
        trayRequest = nil
        showBoard = false
    }
}

/// A task's detail page (or an Agent's no task stands for) pushed by value (`TaskNavigationRouter.takeDetail`, #13156).
nonisolated struct TaskDetailRoute: Hashable, Sendable {
    var todo: String?
    var agent: SessionKey?
    /// A dispatch's resolved Agent, shown first on the task's page.
    var taskAgent: SessionKey?
}
