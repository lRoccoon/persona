import Foundation
import Observation
import PersonaWire
import TasksKernel

@MainActor
@Observable
public final class TaskWorkspaceStore {
    public enum Action: Sendable {
        case setDiscovery(TasksDiscovery)
        case setQuery(TaskWorkspaceBoardQuery)
        case refresh
        case reorganize(TaskWorkspaceReorganizeRequest)
        case reset
    }

    public var manager: TaskManagerID { client.manager }
    public private(set) var access: TaskModuleAccess
    public private(set) var query: TaskWorkspaceBoardQuery
    public private(set) var board: TaskLoadState<TodoBoardProjection> = .idle
    public private(set) var reorganization: TaskLoadState<TaskWorkspaceReorganizeResult> = .idle

    private let client: TaskWorkspaceClient
    private var pendingDirections: [TaskID: ConversationID] = [:]
    private var confirmedDirections: [TaskID: ConversationID] = [:]
    @ObservationIgnored private var boardRequest = UUID()
    @ObservationIgnored private var writeRequest = UUID()

    public init(
        client: TaskWorkspaceClient,
        discovery: TasksDiscovery = .init(),
        query: TaskWorkspaceBoardQuery = .init()
    ) {
        self.client = client
        self.access = discovery.taskWorkspace(for: client.manager)
        self.query = query
    }

    /// An empty ID clears the explicit direction. Nil uses the direction from the board.
    public func directionOverride(for id: TaskID) -> ConversationID? {
        pendingDirections[id] ?? confirmedDirections[id]
    }

    public func send(_ action: Action) async {
        switch action {
        case .setDiscovery(let discovery):
            access = discovery.taskWorkspace(for: manager)
            if access != .available { reset() }
        case .setQuery(let query):
            guard self.query != query else { return }
            self.query = query
            board = .idle
            await refresh()
        case .refresh: await refresh()
        case .reorganize(let input): await reorganize(input)
        case .reset: reset()
        }
    }

    private func refresh() async {
        guard access == .available else { return }
        let previous = board.value
        let request = UUID()
        boardRequest = request
        board = .loading(previous: previous)
        do {
            let projection = try await client.board(query: query)
            guard boardRequest == request else { return }
            board = .loaded(projection)
            confirmedDirections.removeAll()
        } catch {
            guard boardRequest == request else { return }
            board = resolved(error, previous: previous)
        }
    }

    private func reorganize(_ input: TaskWorkspaceReorganizeRequest) async {
        guard access == .available, !reorganization.isLoading else { return }
        let request = UUID()
        writeRequest = request
        reorganization = .loading(previous: nil)
        if let direction = input.directionID {
            for id in input.ids { pendingDirections[id] = direction }
        }
        do {
            let result = try await client.reorganize(input)
            guard writeRequest == request else { return }
            pendingDirections.removeAll()
            // Keep the manager's receipt visible while its full board is being refreshed.
            if input.directionID != nil {
                for task in result.updated { confirmedDirections[task.id] = task.directionID }
            }
            reorganization = .loaded(result)
            await refresh()
        } catch {
            guard writeRequest == request else { return }
            pendingDirections.removeAll()
            reorganization = resolved(error, previous: nil)
        }
    }

    private func reset() {
        boardRequest = UUID()
        writeRequest = UUID()
        board = .idle
        reorganization = .idle
        pendingDirections.removeAll()
        confirmedDirections.removeAll()
    }

    private func resolved<T: Sendable>(_ error: any Error, previous: T?) -> TaskLoadState<T> {
        Task.isCancelled || error is CancellationError
            ? previous.map(TaskLoadState.loaded) ?? .idle
            : .failed(error, previous: previous)
    }
}
