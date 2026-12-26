import Foundation

public enum MessageReactions {
    public static let feature = "message_reactions"
    public static let event = "assistant_message_reactions"

    public struct Row: Codable, Sendable, Equatable {
        public let actor, key, item_id: String
        public let source_fingerprint: String?
        public let revision: Int64
    }

    public struct Page: Decodable, Sendable {
        public let history: String
        public let revision: Int64
        public let can_write: Bool
        public let items: [Row]?
        public let next_cursor: String?
    }

    public struct Receipt: Decodable, Sendable {
        public let history: String
        public let revision, base_revision: Int64
        public let changed, replayed: Bool
        public let item: Row?
    }

    public struct Change: Encodable, Sendable {
        public let history, item_id, key, source_fingerprint, op_id: String
        public let expected_item_revision: Int64

        public init(history: String, item: String, key: String, fingerprint: String, expected: Int64) {
            self.history = history
            item_id = item
            self.key = key
            source_fingerprint = fingerprint
            expected_item_revision = expected
            op_id = UUID().uuidString
        }
    }

    public static func path(machine: String, session: String) throws -> String {
        func segment(_ raw: String) throws -> String {
            let safe = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
            guard !raw.isEmpty, raw != ".", raw != "..", let encoded = raw.addingPercentEncoding(withAllowedCharacters: safe)
            else { throw CocoaError(.coderInvalidValue) }
            return encoded
        }
        return try "/api/v1/sessions/\(segment(machine))/\(segment(session))/reactions"
    }

    /// Logical transcript items qualify both the positional ID and its proof with the same segment.
    public static func verified(item: String, fingerprint: String) -> Bool {
        var source = item[...], digest = fingerprint[...]
        if item.hasPrefix("segment:") {
            let parts = item.split(separator: ":", maxSplits: 2, omittingEmptySubsequences: false)
            guard parts.count == 3, !parts[1].isEmpty else { return false }
            source = parts[2]
            if !digest.isEmpty {
                let prefix = "segment:\(parts[1]):"
                guard digest.hasPrefix(prefix) else { return false }
                digest = digest.dropFirst(prefix.count)
                guard !digest.isEmpty else { return false }
            }
        }
        guard !source.isEmpty else { return false }
        let parts = source.dropFirst(4).split(separator: "#", omittingEmptySubsequences: false)
        let positional = source.hasPrefix("line") && parts.count == 2 &&
            parts.allSatisfy { !$0.isEmpty && $0.utf8.allSatisfy { (48...57).contains($0) } }
        if fingerprint.isEmpty { return !positional }
        return digest.utf8.count == 32 && digest.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    public static func matches(manager: String?, event: String?, defaultID: String?) -> Bool {
        func explicit(_ id: String?) -> String? { id == "" || id == defaultID ? nil : id }
        return explicit(manager) == explicit(event)
    }
}
