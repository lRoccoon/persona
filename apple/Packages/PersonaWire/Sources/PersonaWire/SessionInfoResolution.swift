/// The /info contract is stricter than the session list. Inspect wire values before
/// applying legacy defaults (especially a missing send flag or machine identity).
public nonisolated enum SessionInfoResolution: String, Sendable {
    case unlisted = "found_unlisted"
    case archived = "found_archived"
    case nonDetail = "non_detail"
    case notFound = "not_found"
    case deleted, error

    public static func matches(_ body: JSONValue, machine: String, session: String) -> Bool {
        guard case .object = body else { return false }
        if let id = body["session_id"], id != .string(session) { return false }
        switch body["machine_id"] {
        case nil, .null, .string(""): return true
        default: return body["machine_id"] == .string(machine)
        }
    }

    public static func detail(_ body: JSONValue, machine: String, session: String, lookup: Bool) -> Self {
        guard matches(body, machine: machine, session: session) else { return .nonDetail }
        if body["deleted"] == .bool(true) || body["status"] == .string("deleted") { return .deleted }
        guard body["session_id"] == .string(session) else { return .nonDetail }
        if body["archived"] == .bool(true) {
            return body["assistant"] == .bool(true) ? .nonDetail : .archived
        }
        guard lookup, body["machine_id"] == .string(machine), body["archived"] == .bool(false),
              body["status"] == .string("offline"), case .object(let caps) = body["capabilities"],
              caps["read"] == .bool(true), caps["send"] == .bool(false) else { return .nonDetail }
        for (name, value) in caps where name != "read" {
            switch value {
            case .bool(true): return .nonDetail
            case .array(let items) where !items.isEmpty: return .nonDetail
            case .object(let fields) where !fields.isEmpty: return .nonDetail
            default: continue
            }
        }
        return .unlisted
    }

    public static func failure(status: Int, body: JSONValue?) -> Self {
        if status == 405 || status == 501 { return .nonDetail }
        guard case .object(let fields) = body else { return .error }
        let code = fields["code"]
        if (status == 404 || status == 410) && code == .string("conversation_deleted") { return .deleted }
        guard status == 404 else { return .error }
        if code == .string("session_hidden") { return .nonDetail }
        guard code == nil || code == .string("not_found") else { return .error }
        if fields["reason"] == .string("no_transcript") || fields["confirmed_missing"] == .bool(false) {
            return .nonDetail
        }
        return .notFound
    }
}
