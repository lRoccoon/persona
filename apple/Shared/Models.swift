import Foundation
import PersonaWire

// Wire types mirroring docs/protocol/protocol.md. Explicit CodingKeys everywhere: key strategies would also rewrite
// arbitrary JSON keys inside tool inputs and answer dictionaries.

/// A machine across groups of hubs (docs/protocol/multi-hub.md): its group and the id its hub gives it.
nonisolated struct MachineRef: Hashable, Sendable, Codable {
    var group: String
    var id: String

    init(group: String = "", id: String) {
        self.group = group
        self.id = id
    }

    /// The machine id, or "group|machine id" for another group: what pickers and filters remember.
    var path: String { group.isEmpty ? id : group + "|" + id }

    init(path: String) {
        if let bar = path.firstIndex(of: "|") {
            self.init(group: String(path[..<bar]), id: String(path[path.index(after: bar)...]))
        } else {
            self.init(id: path)
        }
    }
}

/// Nonisolated namespace for `Models.swift` wire structs that use property wrappers under
/// `-default-isolation MainActor` without tripping Swift's mutable-property isolation check.
nonisolated enum ModelsWireScope {}

/// A text key a newer hub added to a card: another type, or an empty string, reads as none and never drops the card.
nonisolated struct LenientText: Codable, Hashable, Sendable {
    var value: String?

    init(_ value: String?) { self.value = value }

    init(from decoder: Decoder) throws {
        value = (try? decoder.singleValueContainer().decode(String.self)).flatMap { $0.isEmpty ? nil : $0 }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        if let value { try c.encode(value) } else { try c.encodeNil() }
    }
}

/// A session across groups of hubs (docs/protocol/multi-hub.md): group, machine id, session id. The default group ("") has no
/// group in its JSON or its string forms, so everything keyed by its sessions stays byte for byte what it was.
nonisolated struct SessionKey: Hashable, Sendable, Codable {
    var machineID: String
    var sessionID: String
    /// nil for the default group.
    var hubGroup: String?

    init(group: String = "", machineID: String, sessionID: String) {
        self.machineID = machineID
        self.sessionID = sessionID
        hubGroup = group.isEmpty ? nil : group
    }

    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
    /// A terminal addressed by its pane (`pane:<id>`, docs/integrations/terminal.md section 19): a plain terminal of the
    /// Terminals page or Open Terminal Here, with no session row of its own.
    var isPane: Bool { sessionID.hasPrefix("pane:") }

    /// "machine/session", or "group|machine/session" for another group: what launch arguments, remembered chats and
    /// deep links write.
    var path: String { (hubGroup.map { $0 + "|" } ?? "") + machineID + "/" + sessionID }

    /// Reads `path` back (also the old "machine/session").
    init?(path: String) {
        var rest = Substring(path)
        var group = ""
        if let bar = rest.firstIndex(of: "|"), rest[..<bar].firstIndex(of: "/") == nil {
            group = String(rest[..<bar])
            rest = rest[rest.index(after: bar)...]
        }
        guard let slash = rest.firstIndex(of: "/") else { return nil }
        let machine = String(rest[..<slash]), session = String(rest[rest.index(after: slash)...])
        guard !machine.isEmpty, !session.isEmpty else { return nil }
        self.init(group: group, machineID: machine, sessionID: session)
    }
}

nonisolated struct ToolSpec: Codable, Sendable {
    var name: String
    var description: String
    var inputSchema: JSONValue

    enum CodingKeys: String, CodingKey { case name, description; case inputSchema = "input_schema" }
}

nonisolated struct ToolContent: Codable, Sendable {
    var type: String
    var text: String?
    var data: String?
    var mimeType: String?

    enum CodingKeys: String, CodingKey { case type, text, data; case mimeType = "mime_type" }

    static func text(_ s: String) -> ToolContent { ToolContent(type: "text", text: s) }
    static func image(_ data: Data, mime: String) -> ToolContent {
        ToolContent(type: "image", data: data.base64EncodedString(), mimeType: mime)
    }
}

nonisolated extension Int64 {
    /// "0 bytes", "30 bytes", 12 KB, 3.4 MB, 1.2 GB: every size the app shows goes through here, so an empty file reads like
    /// a small one (the default formatter says "Zero KB" for 0 but "30 bytes" for 30).
    var storageText: String {
        let f = ByteCountFormatter()
        f.countStyle = .file
        f.allowsNonnumericFormatting = false
        return f.string(fromByteCount: self)
    }
}
