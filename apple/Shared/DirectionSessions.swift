import Foundation
import PersonaWire

// Filing a session under a direction and reading one direction (#11391, #11516; docs/protocol/protocol.md, the rows of
// `PUT /api/v1/assistant/sessions/{mid}/{sid}/direction` and `GET /api/v1/assistant/directions/{id}`), behind the hub's
// `direction_sessions`. The app draws what these answer; it decides no placement itself.

/// Where a write puts a session: under a direction (its leader conversation's id), on its own, or (`remove`) its entry
/// taken out of the book, which only an Undo of a first filing sends.
nonisolated enum DirectionTarget: Hashable, Sendable {
    case direction(String)
    case own
    case remove

    /// The hub's `previous` (or `direction`) as the answer gave it: a string as it is ("" on its own), `null` none.
    init(answer: String?) {
        switch answer {
        case nil: self = .remove
        case "": self = .own
        case let id?: self = .direction(id)
        }
    }

    /// The direction it is drawn under after the write: its id, "" for none.
    var drawnUnder: String {
        if case .direction(let id) = self { return id }
        return ""
    }
}

/// The write's body: `{"direction":"<id>"}`, `{"direction":""}`, or `{"direction":null}` with the key present. A body
/// without the key means "on its own" to the hub (#11458), so null is written out, never left out.
nonisolated struct DirectionFilingBody: Encodable, Sendable {
    var target: DirectionTarget

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        switch target {
        case .direction(let id): try c.encode(id, forKey: .direction)
        case .own: try c.encode("", forKey: .direction)
        case .remove: try c.encodeNil(forKey: .direction)
        }
    }

    private enum CodingKeys: String, CodingKey { case direction }
}

/// The write's answer: what the book holds for the session now and held before (`null`: no entry), and whether that
/// changed. Undo sends `previous` exactly.
nonisolated struct DirectionFilingAnswer: Decodable, Hashable, Sendable {
    var direction: String?
    var previous: String?
    var changed: Bool

    init(direction: String?, previous: String?, changed: Bool) {
        self.direction = direction
        self.previous = previous
        self.changed = changed
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        direction = try c.decodeIfPresent(String.self, forKey: .direction)
        previous = try c.decodeIfPresent(String.self, forKey: .previous)
        changed = try c.decodeIfPresent(Bool.self, forKey: .changed) ?? false
    }

    private enum CodingKeys: String, CodingKey { case direction, previous, changed }
}

/// `GET /api/v1/assistant/directions/{id}`: its name, whether it has ended, standing notes and raw RFC 3339 revision
/// timestamp (preserved verbatim as a string so millisecond precision survives CAS round-trips), the sessions placed
/// in it (quiet ones too) and whether those could be read.
nonisolated struct DirectionRead: Decodable, Hashable, Sendable {
    var id: String
    var name: String
    var endedAt: Date?
    var notes: String
    var notesAt: String?
    var sessions: [DirectionTree.FiledSession]
    /// What places sessions could not be read: `sessions` is empty rather than partial.
    var sessionsUnavailable: Bool

    init(id: String, name: String = "", endedAt: Date? = nil, notes: String = "", notesAt: String? = nil,
         sessions: [DirectionTree.FiledSession] = [], sessionsUnavailable: Bool = false) {
        self.id = id
        self.name = name
        self.endedAt = endedAt
        self.notes = notes
        self.notesAt = notesAt
        self.sessions = sessions
        self.sessionsUnavailable = sessionsUnavailable
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        name = (try? c.decodeIfPresent(String.self, forKey: .name)) ?? ""
        endedAt = try? c.decodeIfPresent(Date.self, forKey: .endedAt)
        notes = (try? c.decodeIfPresent(String.self, forKey: .notes)) ?? ""
        let rawNotesAt: String? = (try? c.decodeIfPresent(String.self, forKey: .notesAt)) ?? nil
        notesAt = rawNotesAt?.isEmpty == false ? rawNotesAt : nil
        sessions = (try? c.decodeIfPresent([DirectionTree.FiledSession].self, forKey: .sessions)) ?? []
        sessionsUnavailable = (try? c.decodeIfPresent(Bool.self, forKey: .sessionsUnavailable)) ?? false
    }

    private enum CodingKeys: String, CodingKey {
        case id, name, notes, sessions
        case endedAt = "ended_at", notesAt = "notes_at", sessionsUnavailable = "sessions_unavailable"
    }
}

/// Result of `GET /api/v1/assistant/directions/{id}` or `PUT /api/v1/assistant/directions/{id}/notes` for standing notes.
/// Keeps `notes_at` as the raw RFC 3339 wire string so millisecond precision is preserved for CAS writes.
nonisolated struct DirectionNotesResult: Decodable, Hashable, Sendable {
    static let maxCharacters = 4000
    static let conflictCode = "notes_changed"

    var notes: String
    var notesAt: String?

    init(notes: String = "", notesAt: String? = nil) {
        self.notes = notes
        self.notesAt = notesAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        notes = (try? c.decodeIfPresent(String.self, forKey: .notes)) ?? ""
        let rawNotesAt: String? = (try? c.decodeIfPresent(String.self, forKey: .notesAt)) ?? nil
        notesAt = rawNotesAt?.isEmpty == false ? rawNotesAt : nil
    }

    private enum CodingKeys: String, CodingKey {
        case notes
        case notesAt = "notes_at"
    }
}

/// Payload sent to `PUT /api/v1/assistant/directions/{id}/notes`. Includes `notes_at` (as the raw RFC 3339 string or
/// explicit `null` when `includeExpectedRevision` is true) so concurrent edits return 409 `notes_changed` instead of
/// silently overwriting, without truncating fractional seconds.
nonisolated struct DirectionNotesWriteBody: Encodable, Sendable {
    var notes: String
    var notesAt: String?
    var includeExpectedRevision: Bool

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(notes, forKey: .notes)
        if includeExpectedRevision {
            if let notesAt, !notesAt.isEmpty {
                try c.encode(notesAt, forKey: .notesAt)
            } else {
                try c.encodeNil(forKey: .notesAt)
            }
        }
    }

    private enum CodingKeys: String, CodingKey {
        case notes
        case notesAt = "notes_at"
    }
}

/// Structured 409 `notes_changed` conflict returned by `PUT /api/v1/assistant/directions/{id}/notes`.
nonisolated struct DirectionNotesConflict: Error, Equatable, Sendable {
    var message: String
    var serverNotes: String
    var serverNotesAt: String?

    static func parse(from error: APIError) -> DirectionNotesConflict? {
        guard error.status == 409, error.code == DirectionNotesResult.conflictCode else { return nil }
        let decoded = error.rawBody.flatMap { try? JSON.decoder.decode(DirectionNotesResult.self, from: $0) }
        return DirectionNotesConflict(
            message: error.message,
            serverNotes: decoded?.notes ?? "",
            serverNotesAt: decoded?.notesAt
        )
    }
}

/// Knowledge-base project binding for an assistant conversation (`GET`/`PUT /api/v1/assistant/conversations/{id}/project`).
nonisolated struct ConversationProjectView: Decodable, Hashable, Sendable {
    nonisolated struct Suggestion: Decodable, Hashable, Sendable, Identifiable {
        var project: String
        var name: String
        var id: String { project }

        init(project: String, name: String) {
            self.project = project
            self.name = name
        }
    }

    var conversationID: String
    var project: String
    var name: String
    var suggestions: [Suggestion]

    init(conversationID: String = "", project: String = "", name: String = "", suggestions: [Suggestion] = []) {
        self.conversationID = conversationID
        self.project = project
        self.name = name
        self.suggestions = suggestions
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        conversationID = (try? c.decodeIfPresent(String.self, forKey: .conversationID)) ?? ""
        project = (try? c.decodeIfPresent(String.self, forKey: .project)) ?? ""
        name = (try? c.decodeIfPresent(String.self, forKey: .name)) ?? ""
        suggestions = (try? c.decodeIfPresent([Suggestion].self, forKey: .suggestions)) ?? []
    }

    private enum CodingKeys: String, CodingKey {
        case conversationID = "conversation_id"
        case project, name, suggestions
    }
}

nonisolated struct ConversationProjectWriteBody: Encodable, Sendable {
    var project: String
}

/// One conversation eligible for standing-notes editing in Settings (pinned chats + active direction leads, deduplicated).
nonisolated struct ConversationNotesEntry: Identifiable, Hashable, Sendable {
    var id: String
    var title: String
    var isPinned: Bool
    var isDirection: Bool
    var notes: String
    var notesAt: String?
}

nonisolated enum ConversationNotesLogic {
    /// Whether an assistant conversation may edit standing notes and knowledge-base project binding:
    /// any active, non-deleted, non-archived, non-main, non-background-supervisor, non-built-in conversation,
    /// plus active non-health space supervisors (`isSpaceSupervisor == true`).
    static func isEligible(
        sessionID: String,
        assistant: Bool,
        deleted: Bool = false,
        archived: Bool = false,
        unlisted: Bool = false,
        space: String? = nil,
        origin: String? = nil,
        isSpaceSupervisor: Bool = false,
        mainID: String?,
        backgroundSupervisor: String?
    ) -> Bool {
        let trimmed = sessionID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard assistant, !deleted, !archived, !unlisted, !trimmed.isEmpty,
              trimmed != mainID, trimmed != backgroundSupervisor else { return false }
        if let space {
            let cleanSpace = space.trimmingCharacters(in: .whitespacesAndNewlines)
            if !cleanSpace.isEmpty {
                guard isSpaceSupervisor, cleanSpace != Session.healthSpace else { return false }
            }
        }
        if let origin, ["aside", "inbox", "reporter", "task"].contains(origin) { return false }
        return true
    }

    static func isEligible(
        _ row: Session,
        mainID: String?,
        backgroundSupervisor: String?,
        isSpaceSupervisor: Bool = false
    ) -> Bool {
        isEligible(
            sessionID: row.sessionID,
            assistant: row.assistant,
            deleted: row.deleted == true,
            archived: row.archived == true,
            unlisted: row.unlisted,
            space: row.assistantSpace,
            origin: row.origin,
            isSpaceSupervisor: isSpaceSupervisor,
            mainID: mainID,
            backgroundSupervisor: backgroundSupervisor
        )
    }

    /// Builds the deduplicated list of conversations for Settings standing notes:
    /// pinned conversations first (in pin order), followed by remaining active conversation-backed direction leads
    /// (in leader order), excluding main, background supervisor, and outside directions with no Persona chat.
    static func settingsEntries(
        pinnedIDs: [String],
        leaderIDs: [String],
        leaders: [APIClient.LeaderInfo],
        conversations: [Session],
        directionNames: [String: String],
        mainID: String?,
        backgroundSupervisor: String?
    ) -> [ConversationNotesEntry] {
        let leaderInfoByID = Dictionary(leaders.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        let conversationByID = Dictionary(conversations.map { ($0.sessionID, $0) }, uniquingKeysWith: { first, _ in first })
        let pinnedSet = Set(pinnedIDs)
        let leaderSet = Set(leaderIDs)

        var seen = Set<String>()
        var out: [ConversationNotesEntry] = []

        func appendIfEligible(_ id: String) {
            let trimmed = id.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty, trimmed != mainID, trimmed != backgroundSupervisor,
                  seen.insert(trimmed).inserted else { return }
            let info = leaderInfoByID[trimmed]
            if info?.external == true { return }
            if let chat = conversationByID[trimmed], chat.unlisted || chat.deleted == true || chat.archived == true { return }
            let resolvedTitle: String = {
                if let name = directionNames[trimmed]?.trimmingCharacters(in: .whitespacesAndNewlines), !name.isEmpty {
                    return name
                }
                if let name = info?.name?.trimmingCharacters(in: .whitespacesAndNewlines), !name.isEmpty {
                    return name
                }
                if let raw = conversationByID[trimmed]?.title.trimmingCharacters(in: .whitespacesAndNewlines),
                   !raw.isEmpty, raw != "Claude Code" {
                    return raw
                }
                return trimmed
            }()
            out.append(ConversationNotesEntry(
                id: trimmed,
                title: resolvedTitle,
                isPinned: pinnedSet.contains(trimmed),
                isDirection: leaderSet.contains(trimmed),
                notes: info?.notes ?? "",
                notesAt: info?.notesAt
            ))
        }

        for id in pinnedIDs { appendIfEligible(id) }
        for id in leaderIDs { appendIfEligible(id) }
        for info in leaders where info.ended != true && info.external != true { appendIfEligible(info.id) }
        return out
    }
}

nonisolated enum DirectionRoutes {
    /// The hub lists it while the default manager can file sessions and answer one direction (docs/protocol/protocol.md).
    static let feature = "direction_sessions"
    /// The codes these routes answer 404 with: a 404 that carries one is a refusal, not a missing route.
    static let notFoundCodes: Set<String> = ["session_not_found", "machine_not_found", "direction_not_found"]

    /// The routes are not there: an older manager that reconnected meanwhile answers 404 or 405 without one of their
    /// codes (as for `todo_asks`, docs/protocol/protocol.md). The entries hide until the next hello.
    static func missing(_ error: Error) -> Bool {
        guard let e = error as? APIError, e.status == 404 || e.status == 405 else { return false }
        return !notFoundCodes.contains(e.code ?? "")
    }
}

extension APIClient {
    /// Files session `key` under a direction, on its own, or takes its entry out (`PUT …/sessions/{mid}/{sid}/direction`).
    /// Sent once: the route takes no operation receipt, and sending the same move again would answer `changed: false`.
    func fileSession(_ key: SessionKey, to target: DirectionTarget) async throws -> DirectionFilingAnswer {
        let path = "/api/v1/assistant/sessions/\(Self.directionPathSegment(key.machineID))/\(Self.directionPathSegment(key.sessionID))/direction"
        let data = try await request("PUT", path, body: DirectionFilingBody(target: target))
        return try JSON.decoder.decode(DirectionFilingAnswer.self, from: data)
    }

    /// One direction in a single read (`GET /api/v1/assistant/directions/{id}`).
    func direction(_ id: String) async throws -> DirectionRead {
        try await getDecodedOffMain("/api/v1/assistant/directions/\(Self.directionPathSegment(id))", as: DirectionRead.self)
    }

    /// Reads standing notes for any active non-main conversation or direction via `GET /api/v1/assistant/directions/{id}`.
    /// Older hubs (or conversations without a direction record yet) return 404, which degrades cleanly to empty notes.
    func directionNotes(_ id: String) async throws -> DirectionNotesResult {
        do {
            let read = try await direction(id)
            return DirectionNotesResult(notes: read.notes, notesAt: read.notesAt)
        } catch let error as APIError where error.status == 404 {
            return DirectionNotesResult(notes: "", notesAt: nil)
        }
    }

    /// Saves standing notes for any active non-main conversation or direction (`PUT /api/v1/assistant/directions/{id}/notes`).
    /// Surfaces 409 `notes_changed` as `DirectionNotesConflict` so the editor can offer reload or overwrite without losing edits.
    func saveDirectionNotes(
        _ id: String,
        notes: String,
        expectedAt: String? = nil,
        includeExpectedRevision: Bool = true
    ) async throws -> DirectionNotesResult {
        let path = "/api/v1/assistant/directions/\(Self.directionPathSegment(id))/notes"
        do {
            let data = try await request(
                "PUT",
                path,
                body: DirectionNotesWriteBody(
                    notes: notes,
                    notesAt: expectedAt,
                    includeExpectedRevision: includeExpectedRevision
                )
            )
            return try JSON.decoder.decode(DirectionNotesResult.self, from: data)
        } catch let error as APIError {
            if let conflict = DirectionNotesConflict.parse(from: error) {
                throw conflict
            }
            throw error
        }
    }

    /// Reads a conversation's knowledge-base project binding (`GET /api/v1/assistant/conversations/{id}/project`).
    /// Returns `nil` when talking to an older hub that answers 404.
    func conversationProject(_ id: String) async throws -> ConversationProjectView? {
        do {
            return try await getDecodedOffMain(
                "/api/v1/assistant/conversations/\(Self.directionPathSegment(id))/project",
                as: ConversationProjectView.self
            )
        } catch let error as APIError where error.status == 404 {
            return nil
        }
    }

    /// Binds an assistant conversation to a knowledge-base project slug (or `""` to unbind) via
    /// `PUT /api/v1/assistant/conversations/{id}/project`.
    func saveConversationProject(_ id: String, project: String) async throws -> ConversationProjectView {
        let path = "/api/v1/assistant/conversations/\(Self.directionPathSegment(id))/project"
        let data = try await request("PUT", path, body: ConversationProjectWriteBody(project: project))
        return try JSON.decoder.decode(ConversationProjectView.self, from: data)
    }

    /// One path segment: a session id may hold characters a path cannot carry as they are.
    nonisolated static func directionPathSegment(_ s: String) -> String {
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/?#")
        return s.addingPercentEncoding(withAllowedCharacters: allowed) ?? s
    }
}
