import Foundation
import Network
import PersonaWire

/// Owner REST contract in server/internal/hub/artifacts_http.go.
nonisolated enum WebPublishing {
    /// Assistant drafting tool name carried on confirmation interactions (`assistantwire.ArtifactToolName`).
    static let toolName = "web_publish"

    struct ArtifactID: Decodable, Hashable, Sendable {
        let rawValue: String

        init(_ rawValue: String) { self.rawValue = rawValue }
        init(from decoder: Decoder) throws { self.init(try decoder.singleValueContainer().decode(String.self)) }
    }

    struct DraftID: Decodable, Hashable, Sendable {
        let rawValue: String

        init(_ rawValue: String) { self.rawValue = rawValue }
        init(from decoder: Decoder) throws { self.init(try decoder.singleValueContainer().decode(String.self)) }
    }

    enum RequestError: Error {
        case unsupportedBundle
        case unknownLifetime
        case unknownNetworkLevel
    }

    enum Lifetime: Int, Codable, Sendable {
        case oneDay = 1
        case sevenDays = 7
        case thirtyDays = 30
        case longTerm = 0
        case unknown = -1

        static let presets: [Self] = [.oneDay, .sevenDays, .thirtyDays, .longTerm]

        init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(Int.self)) ?? .unknown
        }

        var days: Int {
            get throws {
                guard self != .unknown else { throw RequestError.unknownLifetime }
                return rawValue
            }
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(days)
        }
    }

    enum NetworkLevel: String, Codable, Sendable {
        case offline, standard, open, unknown

        init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }

        var wireValue: String {
            get throws {
                guard self != .unknown else { throw RequestError.unknownNetworkLevel }
                return rawValue
            }
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(wireValue)
        }
    }

    enum Mode: String, Decodable, Sendable {
        case path, unknown

        init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    enum SourceKind: String, Decodable, Sendable {
        case ownerUpload = "owner_upload"
        case assistantTool = "assistant_tool"
        case agentSession = "agent_session"
        case unknown

        init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    /// Provenance metadata describing where a draft or published page originated.
    struct Origin: Equatable, Sendable {
        let sourceKind: SourceKind?
        let machineID: String?
        let machineName: String?
        let sessionID: String?
        let sessionTitle: String?
        let todoID: String?
        let todoTitle: String?

        var isAgentSession: Bool {
            sourceKind == .agentSession
        }

        var trimmedSessionTitle: String? {
            Self.trimmed(sessionTitle)
        }

        var trimmedMachineName: String? {
            Self.trimmed(machineName)
        }

        var trimmedTodoTitle: String? {
            Self.trimmed(todoTitle)
        }

        var trimmedTodoID: String? {
            Self.trimmed(todoID)
        }

        /// Returns the owning Agent `SessionKey` when this origin is an Agent session with both machine and session IDs.
        func agentSessionKey(group: String = "") -> SessionKey? {
            guard isAgentSession,
                  let machineID = Self.trimmed(machineID),
                  let sessionID = Self.trimmed(sessionID)
            else { return nil }
            return SessionKey(group: group, machineID: machineID, sessionID: sessionID)
        }

        private static func trimmed(_ value: String?) -> String? {
            guard let raw = value?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
            return raw
        }
    }

    struct Config: Decodable, Equatable, Sendable {
        let enabled: Bool
        let publicOrigin: String
        let mode: Mode
        let defaultNetwork: NetworkLevel
        let defaultAllowDownloads: Bool
        let defaultExpiryDays: Lifetime
        let globallyPaused: Bool
        let limits: Limits

        enum CodingKeys: String, CodingKey {
            case enabled, mode, limits
            case publicOrigin = "public_origin"
            case defaultNetwork = "default_network"
            case defaultAllowDownloads = "default_allow_downloads"
            case defaultExpiryDays = "default_expiry_days"
            case globallyPaused = "globally_paused"
        }
    }

    struct Limits: Decodable, Equatable, Sendable {
        let maxSiteBytes: Int64?
        let maxFileBytes: Int64?
        let maxFilesPerSite: Int?
        let maxTotalHubBytes: Int64?
        let maxActivePerOwner: Int?
        let maxPendingDraftsPerOwner: Int?
        let maxVersionsPerSite: Int?
        let rateLimitIPPerMin: Int?
        let rateLimitTokenPerMin: Int?

        enum CodingKeys: String, CodingKey {
            case maxSiteBytes = "max_site_bytes"
            case maxFileBytes = "max_file_bytes"
            case maxFilesPerSite = "max_files_per_site"
            case maxTotalHubBytes = "max_total_hub_bytes"
            case maxActivePerOwner = "max_active_per_owner"
            case maxPendingDraftsPerOwner = "max_pending_drafts_per_owner"
            case maxVersionsPerSite = "max_versions_per_site"
            case rateLimitIPPerMin = "rate_limit_ip_per_min"
            case rateLimitTokenPerMin = "rate_limit_token_per_min"
        }
    }

    struct FileEntry: Decodable, Equatable, Sendable {
        let path: String
        let sha256: String
        let sizeBytes: Int64
        let contentType: String

        enum CodingKeys: String, CodingKey {
            case path, sha256
            case sizeBytes = "size_bytes"
            case contentType = "content_type"
        }
    }

    struct Warning: Decodable, Equatable, Sendable {
        enum Kind: String, Decodable, Sendable {
            case secretSuspected = "secret_suspected"
            case absoluteAssetPath = "absolute_asset_path"
            case unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        let kind: Kind
        let rule: String?
        let file: String?
        let line: Int?
        let snippet: String?
        let message: String?
    }

    struct Artifact: Decodable, Equatable, Identifiable, Sendable {
        enum EffectiveStatus: String, CaseIterable, Sendable, Equatable {
            case active, expired, revoked
        }

        enum Status: String, Decodable, Sendable {
            case active, revoked, unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        enum RevokedBy: String, Decodable, Sendable {
            case owner, admin, unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        let id: ArtifactID
        let title: String
        let summary: String?
        let status: Status
        let expired: Bool
        let currentVersion: Int
        let revision: Int64
        let networkLevel: NetworkLevel
        let allowDownloads: Bool
        let entryPath: String
        let contentSHA256: String
        let totalBytes: Int64
        let fileCount: Int
        let sourceKind: SourceKind?
        let sourceMachineID: String?
        let sourceMachineName: String?
        let sourceSessionID: String?
        let sourceSessionTitle: String?
        let sourceTodoID: String?
        let sourceTodoTitle: String?
        let autoUpdateEnabled: Bool
        let autoUpdateSourceKind: SourceKind?
        let autoUpdateMachineID: String?
        let autoUpdateConversation: String?
        let canToggleAutoUpdate: Bool
        let expiresAt: Date?
        let expiryReminderMuted: Bool?
        let viewCount: Int64
        let lastViewedAt: Date?
        let revokedAt: Date?
        let revokedByKind: RevokedBy?
        let revokedReason: String?
        let url: String?
        let linkUnavailable: Bool?
        let files: [FileEntry]?
        let createdAt: Date
        let updatedAt: Date

        var origin: Origin {
            Origin(
                sourceKind: sourceKind,
                machineID: sourceMachineID,
                machineName: sourceMachineName,
                sessionID: sourceSessionID,
                sessionTitle: sourceSessionTitle,
                todoID: sourceTodoID,
                todoTitle: sourceTodoTitle
            )
        }

        var effectiveStatus: EffectiveStatus {
            if status == .revoked { return .revoked }
            if expired { return .expired }
            return .active
        }

        /// Permanent deletion is allowed only after the page has already been taken down (`status == .revoked`).
        /// Live pages and expired-but-unrevoked pages do not expose permanent deletion.
        var canPermanentDelete: Bool {
            status == .revoked
        }

        func validatedURL(config: Config, appURL: URL) -> URL? {
            guard let url else { return nil }
            return WebPublishing.validatedPublishedURL(url, config: config, appURL: appURL)
        }

        enum CodingKeys: String, CodingKey {
            case title, summary, status, expired, revision, url, files
            case id = "artifact_id"
            case currentVersion = "current_version"
            case networkLevel = "network_level"
            case allowDownloads = "allow_downloads"
            case entryPath = "entry_path"
            case contentSHA256 = "content_sha256"
            case totalBytes = "total_bytes"
            case fileCount = "file_count"
            case sourceKind = "source_kind"
            case sourceMachineID = "source_machine_id"
            case sourceMachineName = "source_machine_name"
            case sourceSessionID = "source_session_id"
            case sourceSessionTitle = "source_session_title"
            case sourceTodoID = "source_todo_id"
            case sourceTodoTitle = "source_todo_title"
            case autoUpdateEnabled = "auto_update_enabled"
            case autoUpdateSourceKind = "auto_update_source_kind"
            case autoUpdateMachineID = "auto_update_machine_id"
            case autoUpdateConversation = "auto_update_conversation"
            case canToggleAutoUpdate = "can_toggle_auto_update"
            case expiresAt = "expires_at"
            case expiryReminderMuted = "expiry_reminder_muted"
            case viewCount = "view_count"
            case lastViewedAt = "last_viewed_at"
            case revokedAt = "revoked_at"
            case revokedByKind = "revoked_by_kind"
            case revokedReason = "revoked_reason"
            case linkUnavailable = "link_unavailable"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
        }
    }

    struct ArtifactList: Decodable, Equatable, Sendable {
        let artifacts: [Artifact]
        let globallyPaused: Bool

        enum CodingKeys: String, CodingKey {
            case artifacts
            case globallyPaused = "globally_paused"
        }
    }

    struct PermanentDeleteResult: Decodable, Equatable, Sendable {
        let artifactID: ArtifactID
        let deleted: Bool
        let auditID: String

        enum CodingKeys: String, CodingKey {
            case deleted
            case artifactID = "artifact_id"
            case auditID = "audit_id"
        }
    }

    struct Draft: Decodable, Equatable, Identifiable, Sendable {
        enum Status: String, Decodable, Sendable {
            case pending, published, declined, withdrawn, expired, unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        typealias Source = SourceKind

        enum FallbackReason: String, Decodable, Sendable {
            case globallyPaused = "globally_paused"
            case unattendedCaller = "unattended_caller"
            case artifactInactive = "artifact_inactive"
            case autoUpdateDisabled = "auto_update_disabled"
            case conversationChanged = "conversation_changed"
            case networkEscalated = "network_escalated"
            case downloadsEscalated = "downloads_escalated"
            case secretWarning = "secret_warning"
            case autoUpdateBlocked = "auto_update_blocked"
            case unknown

            init(from decoder: Decoder) throws {
                self = Self.parse(try decoder.singleValueContainer().decode(String.self))
            }

            static func parse(_ raw: String) -> Self {
                if let exact = Self(rawValue: raw) { return exact }
                switch raw {
                case "auto_update_off": return .autoUpdateDisabled
                case "network_widened": return .networkEscalated
                case "downloads_enabled": return .downloadsEscalated
                case "secret_suspected": return .secretWarning
                default: return .unknown
                }
            }
        }

        let id: DraftID
        let sourceKind: SourceKind
        let sourceConversation: String?
        let sourceMachineID: String?
        let sourceMachineName: String?
        let sourceSessionID: String?
        let sourceSessionTitle: String?
        let sourceTodoID: String?
        let sourceTodoTitle: String?
        let allowAutoUpdateOptIn: Bool
        let targetArtifactID: ArtifactID?
        let status: Status
        let title: String
        let summary: String?
        let networkLevel: NetworkLevel
        let allowDownloads: Bool
        let entryPath: String
        let contentSHA256: String
        let totalBytes: Int64
        let fileCount: Int
        let warnings: [Warning]
        let suggestedExpiryDays: Lifetime
        let fallbackReason: FallbackReason?
        let revision: Int64
        let publishedArtifactID: ArtifactID?
        let publishedVersion: Int?
        let interactionID: String?
        let files: [FileEntry]?
        let expiresAt: Date
        let createdAt: Date
        let updatedAt: Date

        var origin: Origin {
            Origin(
                sourceKind: sourceKind,
                machineID: sourceMachineID,
                machineName: sourceMachineName,
                sessionID: sourceSessionID,
                sessionTitle: sourceSessionTitle,
                todoID: sourceTodoID,
                todoTitle: sourceTodoTitle
            )
        }

        enum CodingKeys: String, CodingKey {
            case status, title, summary, warnings, revision, files
            case id = "draft_id"
            case sourceKind = "source_kind"
            case sourceConversation = "source_conversation"
            case sourceMachineID = "source_machine_id"
            case sourceMachineName = "source_machine_name"
            case sourceSessionID = "source_session_id"
            case sourceSessionTitle = "source_session_title"
            case sourceTodoID = "source_todo_id"
            case sourceTodoTitle = "source_todo_title"
            case allowAutoUpdateOptIn = "allow_auto_update_opt_in"
            case targetArtifactID = "target_artifact_id"
            case networkLevel = "network_level"
            case allowDownloads = "allow_downloads"
            case entryPath = "entry_path"
            case contentSHA256 = "content_sha256"
            case totalBytes = "total_bytes"
            case fileCount = "file_count"
            case suggestedExpiryDays = "suggested_expiry_days"
            case fallbackReason = "fallback_reason"
            case publishedArtifactID = "published_artifact_id"
            case publishedVersion = "published_version"
            case interactionID = "interaction_id"
            case expiresAt = "expires_at"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
        }
    }

    struct DraftPreview: Decodable, Equatable, Identifiable, Sendable {
        var id: DraftID { draft.id }
        let draft: Draft
        // The Hub returns the capability token inside the URL. A settled draft can have an empty URL.
        private let previewURL: String

        enum CodingKeys: String, CodingKey {
            case draft
            case previewURL = "preview_url"
        }

        var hasRawPreviewURL: Bool {
            !previewURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }

        var confirmCardPayload: ConfirmCardPayload {
            ConfirmCardPayload(draft: draft, previewURL: previewURL)
        }

        func validatedURL(config: Config, appURL: URL) -> URL? {
            guard draft.status == .pending else { return nil }
            return WebPublishing.validatedPreviewURL(previewURL, config: config, appURL: appURL)
        }
    }

    /// Confirmation metadata carried in `Interaction.toolInput` (`assistantwire.ArtifactConfirmCardPayload`)
    /// or constructed from a reloaded `DraftPreview`. The raw preview URL stays encapsulated so callers
    /// can only obtain a validated publishing-origin URL.
    struct ConfirmCardPayload: Equatable, Sendable {
        let draftID: DraftID
        let revision: Int64
        let contentSHA256: String
        private let rawPreviewURL: String
        let title: String
        let summary: String?
        let targetArtifactID: ArtifactID?
        let networkLevel: NetworkLevel
        let allowDownloads: Bool
        let suggestedExpiryDays: Lifetime
        let allowAutoUpdateOptIn: Bool
        let fileCount: Int
        let totalBytes: Int64
        let fallbackReason: Draft.FallbackReason?
        let warnings: [Warning]
        let sourceKind: SourceKind?
        let sourceMachineID: String?
        let sourceMachineName: String?
        let sourceSessionID: String?
        let sourceSessionTitle: String?
        let sourceTodoID: String?
        let sourceTodoTitle: String?

        var origin: Origin {
            Origin(
                sourceKind: sourceKind,
                machineID: sourceMachineID,
                machineName: sourceMachineName,
                sessionID: sourceSessionID,
                sessionTitle: sourceSessionTitle,
                todoID: sourceTodoID,
                todoTitle: sourceTodoTitle
            )
        }

        var hasRawPreviewURL: Bool {
            !rawPreviewURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }

        var normalizedLifetime: Lifetime {
            Lifetime.presets.contains(suggestedExpiryDays) ? suggestedExpiryDays : .sevenDays
        }

        func validatedPreviewURL(config: Config, appURL: URL) -> URL? {
            WebPublishing.validatedPreviewURL(rawPreviewURL, config: config, appURL: appURL)
        }

        fileprivate init(draft: Draft, previewURL: String) {
            self.draftID = draft.id
            self.revision = draft.revision
            self.contentSHA256 = draft.contentSHA256
            self.rawPreviewURL = previewURL
            self.title = draft.title
            self.summary = draft.summary
            self.targetArtifactID = draft.targetArtifactID
            self.networkLevel = draft.networkLevel
            self.allowDownloads = draft.allowDownloads
            self.suggestedExpiryDays = draft.suggestedExpiryDays
            self.allowAutoUpdateOptIn = draft.allowAutoUpdateOptIn
            self.fileCount = draft.fileCount
            self.totalBytes = draft.totalBytes
            self.fallbackReason = draft.fallbackReason
            self.warnings = draft.warnings
            self.sourceKind = draft.sourceKind
            self.sourceMachineID = draft.sourceMachineID
            self.sourceMachineName = draft.sourceMachineName
            self.sourceSessionID = draft.sourceSessionID
            self.sourceSessionTitle = draft.sourceSessionTitle
            self.sourceTodoID = draft.sourceTodoID
            self.sourceTodoTitle = draft.sourceTodoTitle
        }

        init?(toolInput: JSONValue?) {
            func rawString(_ value: JSONValue?) -> String? {
                if case .string(let text) = value { return text }
                return nil
            }
            func nonEmptyString(_ value: JSONValue?) -> String? {
                guard let text = rawString(value)?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else {
                    return nil
                }
                return text
            }
            guard case .object(let obj) = toolInput,
                  let draftID = rawString(obj["draft_id"]), !draftID.isEmpty,
                  let revisionDouble = obj["revision"]?.double, revisionDouble.isFinite,
                  let revision = Int64(exactly: revisionDouble.rounded(.towardZero)), revision > 0,
                  let contentSHA256 = rawString(obj["content_sha256"]), !contentSHA256.isEmpty,
                  let title = rawString(obj["title"])
            else { return nil }

            let rawPreview = rawString(obj["preview_url"]) ?? ""
            let summaryText = rawString(obj["summary"])
            let summary = summaryText.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 }
            let targetID = rawString(obj["target_artifact_id"]).flatMap { $0.isEmpty ? nil : ArtifactID($0) }
            let network = rawString(obj["network_level"]).flatMap(NetworkLevel.init(rawValue:)) ?? .standard
            let suggested: Lifetime
            if let days = obj["suggested_expiry_days"]?.int, let parsed = Lifetime(rawValue: days), Lifetime.presets.contains(parsed) {
                suggested = parsed
            } else {
                suggested = .sevenDays
            }
            let fileCount = max(obj["file_count"]?.int ?? 1, 0)
            let totalBytes: Int64
            if let bytesDouble = obj["total_bytes"]?.double, bytesDouble.isFinite,
               let parsedBytes = Int64(exactly: bytesDouble.rounded(.towardZero)), parsedBytes >= 0 {
                totalBytes = parsedBytes
            } else {
                totalBytes = 0
            }
            let fallback = rawString(obj["fallback_reason"]).flatMap { $0.isEmpty ? nil : Draft.FallbackReason.parse($0) }
            let warnings: [Warning] = (obj["warnings"]?.array ?? []).compactMap { entry in
                guard case .object(let w) = entry, let rawKind = rawString(w["kind"]) else { return nil }
                return Warning(
                    kind: Warning.Kind(rawValue: rawKind) ?? .unknown,
                    rule: rawString(w["rule"]),
                    file: rawString(w["file"]),
                    line: w["line"]?.int,
                    snippet: rawString(w["snippet"]),
                    message: rawString(w["message"])
                )
            }
            let sourceKind = nonEmptyString(obj["source_kind"]).map { SourceKind(rawValue: $0) ?? .unknown }

            self.draftID = DraftID(draftID)
            self.revision = revision
            self.contentSHA256 = contentSHA256
            self.rawPreviewURL = rawPreview
            self.title = title
            self.summary = summary
            self.targetArtifactID = targetID
            self.networkLevel = network
            self.allowDownloads = obj["allow_downloads"]?.bool == true
            self.suggestedExpiryDays = suggested
            self.allowAutoUpdateOptIn = obj["allow_auto_update_opt_in"]?.bool == true
            self.fileCount = fileCount
            self.totalBytes = totalBytes
            self.fallbackReason = fallback
            self.warnings = warnings
            self.sourceKind = sourceKind
            self.sourceMachineID = nonEmptyString(obj["source_machine_id"])
            self.sourceMachineName = nonEmptyString(obj["source_machine_name"])
            self.sourceSessionID = nonEmptyString(obj["source_session_id"])
            self.sourceSessionTitle = nonEmptyString(obj["source_session_title"])
            self.sourceTodoID = nonEmptyString(obj["source_todo_id"])
            self.sourceTodoTitle = nonEmptyString(obj["source_todo_title"])
        }
    }

    struct PreviewToken: Decodable, Equatable, Sendable {
        private let previewURL: String
        let expiresAt: Date

        enum CodingKeys: String, CodingKey {
            case previewURL = "preview_url"
            case expiresAt = "expires_at"
        }

        func validatedURL(config: Config, appURL: URL) -> URL? {
            WebPublishing.validatedPreviewURL(previewURL, config: config, appURL: appURL)
        }
    }

    struct Version: Decodable, Equatable, Identifiable, Sendable {
        enum Kind: String, Decodable, Sendable {
            case owner, restore, unknown
            case assistantConfirmed = "assistant_confirmed"
            case assistantAuto = "assistant_auto"
            case agentConfirmed = "agent_confirmed"
            case agentAuto = "agent_auto"

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        var id: Int { version }
        let version: Int
        let title: String
        let networkLevel: NetworkLevel
        let allowDownloads: Bool
        let contentSHA256: String
        let totalBytes: Int64
        let fileCount: Int
        let byKind: Kind
        let byActor: String?
        let note: String?
        let createdAt: Date

        enum CodingKeys: String, CodingKey {
            case version, title, note
            case networkLevel = "network_level"
            case allowDownloads = "allow_downloads"
            case contentSHA256 = "content_sha256"
            case totalBytes = "total_bytes"
            case fileCount = "file_count"
            case byKind = "by_kind"
            case byActor = "by_actor"
            case createdAt = "created_at"
        }
    }

    /// Checks the initial preview entry URL (`/p/<token>/`). Comparisons use the Hub's configured scheme, host, and effective port.
    static func validatedPreviewURL(_ rawURL: String, config: Config, appURL: URL) -> URL? {
        validatedOriginURL(rawURL, pathPrefix: "p", config: config, appURL: appURL)
    }

    /// Checks a live published site URL (`/s/<token>/`) against the Hub's configured publishing origin, rejecting the App origin.
    static func validatedPublishedURL(_ rawURL: String, config: Config, appURL: URL) -> URL? {
        validatedOriginURL(rawURL, pathPrefix: "s", config: config, appURL: appURL)
    }

    private static func validatedOriginURL(_ rawURL: String, pathPrefix: Substring, config: Config, appURL: URL) -> URL? {
        guard config.enabled,
              let origin = URL(string: config.publicOrigin, encodingInvalidCharacters: false),
              let originParts = URLComponents(url: origin, resolvingAgainstBaseURL: false),
              originParts.percentEncodedPath.isEmpty || originParts.percentEncodedPath == "/",
              let publishing = PreviewOrigin(origin, parts: originParts),
              let appHost = appURL.host(percentEncoded: false)?.lowercased(),
              publishing.host.trimmingCharacters(in: CharacterSet(charactersIn: ".")) !=
                  appHost.trimmingCharacters(in: CharacterSet(charactersIn: ".")),
              let url = URL(string: rawURL, encodingInvalidCharacters: false),
              let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let preview = PreviewOrigin(url, parts: parts), preview == publishing else { return nil }

        let path = parts.percentEncodedPath.split(separator: "/", omittingEmptySubsequences: false)
        let tokenCharacters = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-")
        guard path.count == 4, path[0].isEmpty, path[1] == pathPrefix, !path[2].isEmpty, path[3].isEmpty,
              path[2].unicodeScalars.allSatisfy(tokenCharacters.contains) else { return nil }
        return url
    }

    private struct PreviewOrigin: Equatable {
        let scheme: String
        let host: String
        let port: Int

        init?(_ url: URL, parts: URLComponents) {
            guard let scheme = parts.scheme?.lowercased(), scheme == "https" || scheme == "http",
                  let host = url.host(percentEncoded: true)?.lowercased(), !host.isEmpty, !host.contains("%"),
                  parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil
            else { return nil }
            let port = parts.port ?? (scheme == "https" ? 443 : 80)
            guard (1...65535).contains(port) else { return nil }
            if scheme == "http" {
                let name = host.trimmingCharacters(in: CharacterSet(charactersIn: "."))
                let ipv6 = IPv6Address(name)
                guard name == "localhost" || name.hasSuffix(".localhost") ||
                        IPv4Address(name)?.isLoopback == true || ipv6?.isLoopback == true || ipv6?.asIPv4?.isLoopback == true
                else { return nil }
            }
            self.scheme = scheme
            self.host = host
            self.port = port
        }
    }
}
