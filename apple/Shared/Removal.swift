import Foundation

nonisolated struct MachineRemoveResult: Equatable, Sendable {
    let restartRequired: Bool
}

nonisolated enum RemovalError: LocalizedError, Equatable {
    case machineUnavailable, conversationUnavailable, unconfirmed

    var errorDescription: String? {
        switch self {
        case .machineUnavailable: String(localized: "This computer can't be removed right now.")
        case .conversationUnavailable: String(localized: "This conversation can't be deleted right now.")
        case .unconfirmed: String(localized: "The hub didn't confirm the removal.")
        }
    }
}

nonisolated enum RemovalRules {
    static let machineFeature = "machine_remove"
    static let conversationFeature = "assistant_conversation_delete"

    static func machine(_ machine: Machine, features: Set<String>) -> Bool {
        features.contains(machineFeature) && machine.kind != "hub" && !machine.linkSwitchRunning
            && !machine.id.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// A local affordance for an assistant row. The manager also checks open tasks and authoritative activity.
    /// Pinned conversations and active direction leads are protected from accidental deletion (`conversation_protected`).
    static func conversation(
        _ row: Session,
        features: Set<String>,
        mainID: String?,
        backgroundSupervisor: String?,
        pinnedIDs: Set<String> = [],
        leaderIDs: Set<String> = []
    ) -> Bool {
        guard features.contains(conversationFeature), row.assistant, !row.unlisted, row.deleted != true,
              !row.machineID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
              !row.sessionID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
              row.sessionID != mainID, row.sessionID != backgroundSupervisor,
              !pinnedIDs.contains(row.sessionID), !leaderIDs.contains(row.sessionID) else { return false }
        return row.starting != true && row.listWaiting != true && row.pendingInteractions == 0
            && row.queued?.isEmpty != false && (row.queuedRelayed ?? 0) <= 0
            && row.compaction?.state != .running && !row.backgroundWorking && !row.backgroundWaiting
            && !row.status.isActive && row.state != .working && row.state != .needsYou
    }
}
