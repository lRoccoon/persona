import Foundation
import PersonaWire

@propertyWrapper
nonisolated struct MigrationList<Element: Decodable & Sendable>: Decodable, Sendable {
    let wrappedValue: [Element]

    init(wrappedValue: [Element]) { self.wrappedValue = wrappedValue }
    init(from decoder: Decoder) throws { wrappedValue = try [Element](from: decoder) }
}

private extension KeyedDecodingContainer {
    nonisolated func decode<Element>(_ type: MigrationList<Element>.Type, forKey key: Key) throws -> MigrationList<Element> {
        try decodeIfPresent(type, forKey: key) ?? MigrationList(wrappedValue: [])
    }
}

nonisolated struct MigrationItem: Decodable, Sendable, Identifiable {
    enum Status: String, Decodable, Sendable, CaseIterable {
        case ready, busy, blocked, unsupported, unknown, skipped, pending, running, succeeded, failed, undone
        case inDoubt = "in_doubt", skippedExists = "skipped_exists", restoreFailed = "restore_failed"
    }

    let id, kind: String
    let title, path, reasonCode, batchId, operationId, error: String?
    let status: Status
    let selected, required, retryable: Bool
    let directory: Bool?
    let attempts: Int
    let bytes: Int64?

    var selectable: Bool {
        !required && (status == .ready || status == .busy)
    }
    var included: Bool { required || (selectable && selected) }
    var failure: Bool { [.failed, .restoreFailed, .inDoubt].contains(status) }
}

nonisolated struct MigrationPlan: Decodable, Sendable {
    struct Target: Decodable, Sendable {
        let machineId, launcherState, mappingState: String
        let online: Bool
        let launcherName, reasonCode: String?
    }

    struct Count: Decodable, Sendable, Identifiable {
        let kind: String
        let status: MigrationItem.Status
        let count: Int
        var id: String { kind + ":" + status.rawValue }
    }

    let planDigest, snapshotDigest, sourceMachineId: String
    let target: Target
    let defaultMachine, inboxTwin: MigrationItem
    @MigrationList var conversations: [MigrationItem]
    @MigrationList var tasks: [MigrationItem]
    @MigrationList var files: [MigrationItem]
    @MigrationList var spaces: [MigrationItem]
    @MigrationList var blockers: [String]
    @MigrationList var notices: [String]
    @MigrationList var counts: [Count]
    let canExecute, includeFiles, includeOtherConversations, moveInboxTwin, filesPreservedOnUndo: Bool

    var selectedIds: [String] { conversations.filter(\.included).map(\.id) }
    var executable: Bool { canExecute && blockers.isEmpty && !planDigest.isEmpty && target.online }
}

nonisolated struct MigrationBatch: Decodable, Sendable, Identifiable {
    enum State: String, Decodable, CaseIterable, Sendable {
        case executing, completed, partial, failed, undoing, undone, undoPartial = "undo_partial"
        var active: Bool { self == .executing || self == .undoing }
    }

    let id, requestId, planDigest: String
    let state: State
    let plan: MigrationPlan
    @MigrationList var steps: [MigrationItem]
    let createdAt, updatedAt: Date
    let completedAt, undoneAt: Date?
    let canRetry, canUndo, filesPreserved: Bool
}

nonisolated struct MigrationReply: Decodable, Sendable {
    let plan: MigrationPlan?
    let batch: MigrationBatch?
    let duplicate: Bool?
    @MigrationList var batches: [MigrationBatch]

    static func decode(_ data: Data) throws -> Self {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = JSON.strictDecoder.dateDecodingStrategy
        return try decoder.decode(Self.self, from: data)
    }
}
