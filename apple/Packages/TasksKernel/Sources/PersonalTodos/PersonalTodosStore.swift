import Foundation
import Observation
import PersonaWire
import TasksKernel

@MainActor
@Observable
public final class PersonalTodosStore {
    public enum Action: Sendable {
        case refresh
        case openDetail(PersonalTodoID)
        case closeDetail
        case reset
    }

    public let manager: TaskManagerID
    public private(set) var list: TaskLoadState<[PersonalTodoItem]> = .idle
    /// The active items by when they are due, from the read that gave `list` (nil from a module without it, #24893).
    public private(set) var due: TodoBoardDue?
    public private(set) var selectedItem: PersonalTodoID?
    public private(set) var detail: TaskLoadState<PersonalTodoItem> = .idle
    /// When what `list` shows was read, for a copy kept from an earlier visit as for a read of this one.
    public private(set) var readAt: Date?
    /// The list was read in this visit: until then it is empty or a kept copy.
    public private(set) var isRead = false

    /// Told each answer the list was read from, for the host to keep.
    @ObservationIgnored public var onRead: ((Data) -> Void)?
    /// Asked for a read while there is nobody to ask: the host asks for the module again, which ends in `connect` or
    /// `disconnect`.
    @ObservationIgnored public var onAsk: (() async -> Void)?
    @ObservationIgnored private var client: PersonalTodosClient?
    /// The item open now was opened with nobody to ask: it is read as soon as there is somebody.
    @ObservationIgnored private var detailWaits = false
    @ObservationIgnored private var listRequest = UUID()
    @ObservationIgnored private var detailRequest = UUID()

    public init(client: PersonalTodosClient) {
        manager = client.manager
        self.client = client
    }

    /// A list shown from a kept copy before the hub was asked anything. It reads and opens nothing until `connect`.
    public init(manager: TaskManagerID, kept: PersonalTodoPage, readAt: Date) {
        self.manager = manager
        list = .loaded(kept.items)
        due = kept.due
        self.readAt = readAt
    }

    /// The hub said the module is there.
    public func connect(_ client: PersonalTodosClient) {
        guard client.manager == manager else { return }
        self.client = client
        guard detailWaits, let id = selectedItem else { return }
        Task { await openDetail(id) } // its own task: the page that opened it may be the one under it by now
    }

    /// The module cannot be asked for now: what is shown stays, `error` says why it is not newer.
    public func disconnect(_ error: any Error) {
        client = nil
        listRequest = UUID()
        isRead = false
        list = .failed(error, previous: list.value)
        if detailWaits { detail = .failed(error, previous: detail.value) }
    }

    public func send(_ action: Action) async {
        switch action {
        case .refresh: await refresh()
        case .openDetail(let id): await openDetail(id)
        case .closeDetail: clearDetail()
        case .reset:
            listRequest = UUID()
            list = .idle
            due = nil
            readAt = nil
            isRead = false
            clearDetail()
        }
    }

    private func refresh() async {
        guard let client else {
            await onAsk?()
            return
        }
        let previous = list.value
        let request = UUID()
        listRequest = request
        list = .loading(previous: previous)
        do {
            let (page, answer) = try await client.read()
            guard listRequest == request else { return }
            list = .loaded(page.items)
            due = page.due
            readAt = .now
            isRead = true
            onRead?(answer)
        } catch {
            guard listRequest == request else { return }
            list = resolved(error, previous: previous)
        }
    }

    private func openDetail(_ id: PersonalTodoID) async {
        let previous = id == selectedItem ? detail.value : nil
        let request = UUID()
        detailRequest = request
        selectedItem = id
        detailWaits = client == nil
        guard let client else { // the row's own copy until `connect`
            detail = .loading(previous: previous ?? list.value?.first { $0.id == id })
            await onAsk?()
            return
        }
        detail = .loading(previous: previous)
        do {
            let item = try await client.detail(id)
            guard detailRequest == request else { return }
            detail = .loaded(item)
        } catch {
            guard detailRequest == request else { return }
            detail = resolved(error, previous: previous)
        }
    }

    private func clearDetail() {
        detailRequest = UUID()
        detailWaits = false
        selectedItem = nil
        detail = .idle
    }

    private func resolved<T: Sendable>(_ error: any Error, previous: T?) -> TaskLoadState<T> {
        Task.isCancelled || error is CancellationError
            ? previous.map(TaskLoadState.loaded) ?? .idle
            : .failed(error, previous: previous)
    }
}
