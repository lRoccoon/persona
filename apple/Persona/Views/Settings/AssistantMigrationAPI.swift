import Foundation
import PersonaWire

nonisolated struct MigrationRequest: Encodable, Sendable {
    var preview: Bool
    var requestId: String
    var planDigest: String
    var targetMachineId: String
    var includeFiles, includeOtherConversations, moveInboxTwin: Bool
    var conversationIds: [String]?

    enum CodingKeys: String, CodingKey {
        case preview, requestId = "request_id", planDigest = "plan_digest", targetMachineId = "target_machine_id"
        case includeFiles = "include_files", includeOtherConversations = "include_other_conversations"
        case moveInboxTwin = "move_inbox_twin", conversationIds = "conversation_ids"
    }

    init(target: String, files: Bool, others: Bool, twin: Bool) {
        preview = true
        requestId = UUID().uuidString
        planDigest = ""
        targetMachineId = target
        includeFiles = files
        includeOtherConversations = others
        moveInboxTwin = twin
    }

    init(confirm plan: MigrationPlan, requestId: String) {
        preview = false
        self.requestId = requestId
        planDigest = plan.planDigest
        targetMachineId = plan.target.machineId
        includeFiles = plan.includeFiles
        includeOtherConversations = plan.includeOtherConversations
        moveInboxTwin = plan.moveInboxTwin
        conversationIds = plan.selectedIds
    }
}

nonisolated enum AssistantMigrationAPI: Sendable {
    case recent, create(MigrationRequest), progress(String), retry(String, String), undo(String, String)

    enum Failure: Error { case unsupported, invalid }

    @concurrent func send(_ api: APIClient) async throws -> MigrationReply {
        let root = "/api/v1/assistant/migration-batches"
        let data: Data
        do {
            switch self {
            case .recent: data = try await api.request("GET", root)
            case .create(let request): data = try await api.request("POST", root, body: request)
            case .progress(let id): data = try await api.request("GET", root + "/" + HubPath.segment(id))
            case .retry(let id, let key):
                data = try await api.request("POST", root + "/" + HubPath.segment(id) + "/retry", body: ["request_id": key])
            case .undo(let id, let key):
                data = try await api.request("POST", root + "/" + HubPath.segment(id) + "/undo", body: ["request_id": key])
            }
        } catch let error as APIError where [404, 405, 501].contains(error.status) {
            throw Failure.unsupported
        }
        return try MigrationReply.decode(data)
    }
}
