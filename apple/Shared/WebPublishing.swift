import Foundation
import Network

/// Owner REST contract in server/internal/hub/artifacts_http.go.
nonisolated enum WebPublishing {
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

    struct Config: Decodable, Sendable {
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

    struct Limits: Decodable, Sendable {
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

    struct FileEntry: Decodable, Sendable {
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

    struct Warning: Decodable, Sendable {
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

    struct Artifact: Decodable, Identifiable, Sendable {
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
        let autoUpdateEnabled: Bool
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
            case autoUpdateEnabled = "auto_update_enabled"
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

    struct ArtifactList: Decodable, Sendable {
        let artifacts: [Artifact]
        let globallyPaused: Bool

        enum CodingKeys: String, CodingKey {
            case artifacts
            case globallyPaused = "globally_paused"
        }
    }

    struct Draft: Decodable, Identifiable, Sendable {
        enum Status: String, Decodable, Sendable {
            case pending, published, declined, withdrawn, expired, unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        enum Source: String, Decodable, Sendable {
            case ownerUpload = "owner_upload"
            case assistantTool = "assistant_tool"
            case unknown

            init(from decoder: Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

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
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
            }
        }

        let id: DraftID
        let sourceKind: Source
        let sourceConversation: String?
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

        enum CodingKeys: String, CodingKey {
            case status, title, summary, warnings, revision, files
            case id = "draft_id"
            case sourceKind = "source_kind"
            case sourceConversation = "source_conversation"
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

    struct DraftPreview: Decodable, Sendable {
        let draft: Draft
        // The Hub returns the capability token inside the URL. A settled draft can have an empty URL.
        private let previewURL: String

        enum CodingKeys: String, CodingKey {
            case draft
            case previewURL = "preview_url"
        }

        func validatedURL(config: Config, appURL: URL) -> URL? {
            guard draft.status == .pending else { return nil }
            return WebPublishing.validatedPreviewURL(previewURL, config: config, appURL: appURL)
        }
    }

    struct PreviewToken: Decodable, Sendable {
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

    struct Version: Decodable, Identifiable, Sendable {
        enum Kind: String, Decodable, Sendable {
            case owner, restore, unknown
            case assistantConfirmed = "assistant_confirmed"
            case assistantAuto = "assistant_auto"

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

    /// Checks the initial entry URL. Comparisons use the Hub's configured scheme, host, and effective port.
    static func validatedPreviewURL(_ rawURL: String, config: Config, appURL: URL) -> URL? {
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
        guard path.count == 4, path[0].isEmpty, path[1] == "p", !path[2].isEmpty, path[3].isEmpty,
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
