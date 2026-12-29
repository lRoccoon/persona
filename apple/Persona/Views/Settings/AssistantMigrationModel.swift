import Foundation
import Observation

@MainActor @Observable
final class AssistantMigrationModel {
    struct Owner: Equatable {
        let scope: AssistantSettingsRequestScope
        let config: ServerConfig?

        init(scope: AssistantSettingsRequestScope, config: ServerConfig?) {
            self.scope = scope
            self.config = config
        }

        init(_ app: AppModel) {
            scope = AssistantSettingsRequestScope(app)
            config = app.hub?.config
        }
    }

    let owner: Owner
    private let api: APIClient
    private let current: () -> Bool
    private let refresh: () async -> String?
    private let changeDefault: (String) async throws -> String
    private let interval: Duration
    private var requestId = UUID().uuidString
    private var retryId = UUID().uuidString
    private var undoId = UUID().uuidString
    private var touchedDefault = false
    private(set) var source: String
    private(set) var machines: [Machine] = []
    private(set) var plan: MigrationPlan?
    private(set) var batch: MigrationBatch?
    private(set) var recent: MigrationBatch?
    private(set) var unsupported = false
    private(set) var failed = false
    private(set) var busy = false
    private enum Operation {
        case migration(AssistantMigrationAPI)
        case defaultOnly(String)
    }
    private var pending: Operation? = .migration(.recent)
    private(set) var defaultChanged = false
    private(set) var revision = 0
    var target = ""
    var includeFiles = false
    var includeOtherConversations = false
    var moveInboxTwin = true

    init(owner: Owner, api: APIClient, source: String, interval: Duration = .seconds(1),
         current: @escaping () -> Bool, refresh: @escaping () async -> String?,
         changeDefault: @escaping (String) async throws -> String = { _ in throw AssistantMigrationAPI.Failure.invalid }) {
        self.owner = owner
        self.api = api
        self.source = source
        self.interval = interval
        self.current = current
        self.refresh = refresh
        self.changeDefault = changeDefault
    }

    convenience init?(app: AppModel, owner: Owner) {
        guard let api = owner.scope.api(app) else { return nil }
        self.init(owner: owner, api: api, source: app.assistantConfig?.machineID ?? app.hubMachineID,
                  current: { Owner(app) == owner }, refresh: {
            let sequence = app.beginAssistantSettingsRead()
            guard let state = try? await api.assistant(), !Task.isCancelled, Owner(app) == owner,
                  app.assistantSettingsReadSaved(state, sequence: sequence) else { return nil }
            return state.machineID
        }, changeDefault: { target in
            let sequence = app.beginAssistantSettingsRead()
            let state = try await api.setAssistant(machine: target)
            guard !Task.isCancelled, Owner(app) == owner,
                  app.assistantSettingsReadSaved(state, sequence: sequence) else { throw CancellationError() }
            return state.machineID
        })
    }

    var candidates: [Machine] { machines.filter { $0.id != source } }

    private func chooseTarget() {
        let choices = candidates
        target = choices.first(where: \.online)?.id ?? choices.first?.id ?? ""
    }

    func setup() {
        guard !busy, batch?.state.active != true else { return }
        if batch != nil { chooseTarget() }
        batch = nil
        plan = nil
        failed = false
    }

    func restore() {
        guard !busy, let recent else { return }
        batch = recent
        failed = false
    }

    private func enqueue(_ action: Operation) {
        guard !busy, !unsupported, current() else { return }
        pending = action
        busy = true
        failed = false
        defaultChanged = false
        revision += 1
    }

    func reload() { enqueue(.migration(.recent)) }

    var canChangeDefault: Bool {
        batch == nil && plan == nil && candidates.contains { $0.id == target && $0.online }
    }

    func setDefaultOnly() {
        guard canChangeDefault else { return }
        enqueue(.defaultOnly(target))
    }

    func preview() {
        guard !target.isEmpty, candidates.contains(where: { $0.id == target }) else { return }
        let request = MigrationRequest(target: target, files: includeFiles, others: includeOtherConversations, twin: moveInboxTwin)
        enqueue(.migration(.create(request)))
    }

    func toggle(_ item: MigrationItem) {
        guard let plan, item.selectable else { return }
        let selection = plan.conversations.filter { $0.id == item.id ? !$0.selected : $0.included }
        var request = MigrationRequest(target: plan.target.machineId, files: plan.includeFiles,
                                       others: plan.includeOtherConversations, twin: plan.moveInboxTwin)
        request.conversationIds = selection.map(\.id)
        enqueue(.migration(.create(request)))
    }

    func confirm() {
        guard let plan, plan.executable else { return }
        enqueue(.migration(.create(MigrationRequest(confirm: plan, requestId: requestId))))
    }

    func retry() {
        guard let batch, batch.canRetry, !batch.state.active else { return }
        enqueue(.migration(.retry(batch.id, retryId)))
    }

    func undo() {
        guard let batch, batch.canUndo, !batch.state.active else { return }
        enqueue(.migration(.undo(batch.id, undoId)))
    }

    private var valid: Bool { !Task.isCancelled && current() }

    func run() async {
        guard valid, let action = pending else { return }
        pending = nil
        busy = true
        defer { busy = false }
        do {
            switch action {
            case .migration(let operation): try await execute(operation)
            case .defaultOnly(let target):
                let updated = try await changeDefault(target)
                guard valid else { return }
                source = updated
                defaultChanged = true
                chooseTarget()
            }
        } catch { handle(error) }
    }

    private func execute(_ operation: AssistantMigrationAPI) async throws {
        let reply = try await operation.send(api)
        guard valid else { return }
        switch operation {
        case .recent:
            recent = reply.batches.first(where: { $0.state.active }) ?? reply.batches.first
            if let recent { await apply(recent) }
            guard valid else { return }
            let all = try await api.machines()
            guard valid else { return }
            machines = owner.scope.machines(all).filter { !$0.isPending && !$0.id.isEmpty }
            chooseTarget()
        case .create(let request) where request.preview:
            guard let next = reply.plan, next.target.machineId == request.targetMachineId else {
                throw AssistantMigrationAPI.Failure.invalid
            }
            plan = next
            includeOtherConversations = next.includeOtherConversations
            requestId = request.requestId
        default:
            guard let next = reply.batch, batch == nil || batch?.id == next.id else {
                throw AssistantMigrationAPI.Failure.invalid
            }
            retryId = UUID().uuidString
            undoId = UUID().uuidString
            await apply(next)
        }
    }

    func poll() async {
        while valid, !unsupported, let active = batch, active.state.active {
            do {
                try await Task.sleep(for: interval)
                guard valid else { return }
                let reply = try await AssistantMigrationAPI.progress(active.id).send(api)
                guard valid, batch?.id == active.id else { return }
                guard let next = reply.batch, next.id == active.id else { throw AssistantMigrationAPI.Failure.invalid }
                failed = false
                await apply(next)
            } catch { handle(error) }
        }
    }

    private func handle(_ error: Error) {
        guard valid else { return }
        if case AssistantMigrationAPI.Failure.unsupported = error { unsupported = true }
        else { failed = true }
    }

    private func apply(_ next: MigrationBatch) async {
        plan = nil
        recent = next
        batch = next
        if next.steps.contains(where: { $0.kind == "default_machine" && [.succeeded, .undone].contains($0.status) }) {
            touchedDefault = true
        }
        if !next.state.active, touchedDefault {
            touchedDefault = false
            if let updated = await refresh(), valid { source = updated }
        }
    }
}
