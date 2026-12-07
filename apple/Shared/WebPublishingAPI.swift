import Foundation
import PersonaWire

nonisolated extension APIClient {
    private static let artifactsPath = "/api/v1/artifacts"
    private static let artifactDraftsPath = "/api/v1/artifact-drafts"

    /// Use the APIClient for the owning group (AppModel.api(group) in the app). Capability discovery is per hub.
    /// A missing route on an older Hub returns nil. A configured Hub may report enabled: false in its response.
    func artifactConfig() async throws -> WebPublishing.Config? {
        do {
            return try await getDecodedOffMain(Self.artifactsPath + "/config", as: WebPublishing.Config.self)
        } catch let error as APIError where error.status == 404 || error.webPublishingConflict == .disabled {
            return nil
        }
    }

    func listArtifacts() async throws -> WebPublishing.ArtifactList {
        try await getDecodedOffMain(Self.artifactsPath)
    }

    func artifact(_ id: WebPublishing.ArtifactID) async throws -> WebPublishing.Artifact {
        try await getDecodedOffMain(Self.artifactPath(id), as: ArtifactResponse.self).artifact
    }

    func artifactLink(_ id: WebPublishing.ArtifactID) async throws -> String {
        try await get(Self.artifactPath(id) + "/link", as: ArtifactLinkResponse.self).url
    }

    func listArtifactDrafts() async throws -> [WebPublishing.Draft] {
        try await getDecodedOffMain(Self.artifactDraftsPath, as: ArtifactDraftsResponse.self).drafts
    }

    func artifactDraft(_ id: WebPublishing.DraftID) async throws -> WebPublishing.DraftPreview {
        try await getDecodedOffMain(Self.artifactDraftPath(id))
    }

    /// Uploads the local file directly from disk. The Hub reads HTML or ZIP bytes with metadata in the query.
    @concurrent func createArtifactDraft(file: URL, options: WebPublishing.UploadOptions) async throws -> WebPublishing.DraftPreview {
        guard file.isFileURL else { throw WebPublishing.RequestError.unsupportedBundle }
        let contentType: String
        switch file.pathExtension.lowercased() {
        case "html": contentType = "text/html"
        case "zip": contentType = "application/zip"
        default: throw WebPublishing.RequestError.unsupportedBundle
        }
        let data = try await uploadBytes(file: file, path: Self.artifactDraftsPath, query: options.query, contentType: contentType)
        return try JSON.decoder.decode(WebPublishing.DraftPreview.self, from: data)
    }

    /// Pass the draft whose preview the owner reviewed, so the ID, revision, and digest stay bound together.
    func publishArtifactDraft(_ reviewedDraft: WebPublishing.Draft, lifetime: WebPublishing.Lifetime? = nil,
                              autoUpdate: Bool) async throws -> WebPublishing.Artifact {
        try await publishArtifactDraft(id: reviewedDraft.id, expectedRevision: reviewedDraft.revision,
                                       contentSHA256: reviewedDraft.contentSHA256, lifetime: lifetime, autoUpdate: autoUpdate)
    }

    func publishArtifactDraft(id: WebPublishing.DraftID, expectedRevision: Int64, contentSHA256: String,
                              lifetime: WebPublishing.Lifetime? = nil, autoUpdate: Bool) async throws -> WebPublishing.Artifact {
        let payload = PublishArtifactRequest(expectedRevision: expectedRevision, contentSHA256: contentSHA256,
                                             expiresInDays: lifetime, autoUpdate: autoUpdate)
        return try await post(Self.artifactDraftPath(id) + "/publish", body: payload, as: ArtifactResponse.self).artifact
    }

    func declineArtifactDraft(_ draft: WebPublishing.Draft) async throws -> WebPublishing.Draft {
        try await declineArtifactDraft(id: draft.id, expectedRevision: draft.revision)
    }

    func declineArtifactDraft(id: WebPublishing.DraftID, expectedRevision: Int64) async throws -> WebPublishing.Draft {
        try await post(Self.artifactDraftPath(id) + "/decline", body: ArtifactRevisionRequest(expectedRevision: expectedRevision),
                       as: ArtifactDraftResponse.self).draft
    }

    func updateArtifact(_ id: WebPublishing.ArtifactID, patch: WebPublishing.ArtifactPatch) async throws -> WebPublishing.Artifact {
        let data = try await request("PATCH", Self.artifactPath(id), body: patch)
        return try JSON.decoder.decode(ArtifactResponse.self, from: data).artifact
    }

    func artifactVersions(_ id: WebPublishing.ArtifactID) async throws -> [WebPublishing.Version] {
        try await getDecodedOffMain(Self.artifactPath(id) + "/versions", as: ArtifactVersionsResponse.self).versions
    }

    func restoreArtifact(_ id: WebPublishing.ArtifactID, version: Int, expectedRevision: Int64) async throws -> WebPublishing.Artifact {
        try await post(Self.artifactPath(id) + "/restore", body: RestoreArtifactRequest(version: version, expectedRevision: expectedRevision),
                       as: ArtifactResponse.self).artifact
    }

    func revokeArtifact(_ id: WebPublishing.ArtifactID, expectedRevision: Int64) async throws -> WebPublishing.Artifact {
        // The Hub accepts the revision in the query. This also works through intermediaries that drop DELETE bodies.
        let data = try await request("DELETE", Self.artifactPath(id), query: ["expected_revision": String(expectedRevision)])
        return try JSON.decoder.decode(ArtifactResponse.self, from: data).artifact
    }

    func permanentDeleteArtifact(_ id: WebPublishing.ArtifactID, expectedRevision: Int64) async throws -> WebPublishing.PermanentDeleteResult {
        try await post(
            Self.artifactPath(id) + "/permanent-delete",
            body: ArtifactRevisionRequest(expectedRevision: expectedRevision),
            as: WebPublishing.PermanentDeleteResult.self
        )
    }

    func republishArtifact(_ id: WebPublishing.ArtifactID, expectedRevision: Int64,
                           lifetime: WebPublishing.Lifetime? = nil) async throws -> WebPublishing.Artifact {
        try await post(Self.artifactPath(id) + "/republish",
                       body: RepublishArtifactRequest(expectedRevision: expectedRevision, expiresInDays: lifetime),
                       as: ArtifactResponse.self).artifact
    }

    func artifactPreviewToken(_ id: WebPublishing.ArtifactID) async throws -> WebPublishing.PreviewToken {
        try await post(Self.artifactPath(id) + "/preview-token")
    }

    private static func artifactPath(_ id: WebPublishing.ArtifactID) -> String {
        artifactsPath + "/" + artifactPathSegment(id.rawValue)
    }

    private static func artifactDraftPath(_ id: WebPublishing.DraftID) -> String {
        artifactDraftsPath + "/" + artifactPathSegment(id.rawValue)
    }

    private static func artifactPathSegment(_ value: String) -> String {
        let allowed = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_~")
        return value.addingPercentEncoding(withAllowedCharacters: allowed) ?? value
    }
}

nonisolated extension WebPublishing {
    struct UploadOptions: Sendable {
        var title: String
        var summary: String? = nil
        var networkLevel: NetworkLevel? = nil
        var allowDownloads: Bool? = nil
        var lifetime: Lifetime? = nil
        var targetArtifactID: ArtifactID? = nil

        fileprivate var query: [String: String] {
            get throws {
                var values = ["title": title]
                values["summary"] = summary
                values["network"] = try networkLevel?.wireValue
                values["allow_downloads"] = allowDownloads.map(String.init)
                values["expires_in_days"] = try lifetime.map { String(try $0.days) }
                values["target_artifact_id"] = targetArtifactID?.rawValue
                return values
            }
        }
    }

    struct ArtifactPatch: Encodable, Sendable {
        let expectedRevision: Int64
        var title: String? = nil
        var expiresInDays: Lifetime? = nil
        var autoUpdateEnabled: Bool? = nil
        var networkLevel: NetworkLevel? = nil
        var allowDownloads: Bool? = nil
        var expiryReminderMuted: Bool? = nil

        enum CodingKeys: String, CodingKey {
            case title
            case expectedRevision = "expected_revision"
            case expiresInDays = "expires_in_days"
            case autoUpdateEnabled = "auto_update_enabled"
            case networkLevel = "network_level"
            case allowDownloads = "allow_downloads"
            case expiryReminderMuted = "expiry_reminder_muted"
        }
    }

    enum Conflict: Equatable, Sendable {
        case draftChanged
        case revisionConflict
        case notRevoked
        case disabled
        case linkKeyUnavailable
    }
}

nonisolated extension APIError {
    /// Typed conflicts preserve the original APIError and the Hub's localized message.
    var webPublishingConflict: WebPublishing.Conflict? {
        guard status == 409 else { return nil }
        switch code {
        case "draft_changed": return .draftChanged
        case "revision_conflict": return .revisionConflict
        case "not_revoked": return .notRevoked
        case "disabled": return .disabled
        case "link_key_unavailable": return .linkKeyUnavailable
        default: return nil
        }
    }

    var isWebPublishingNotFound: Bool {
        status == 404 && code == "not_found"
    }
}

private nonisolated struct ArtifactResponse: Decodable, Sendable { let artifact: WebPublishing.Artifact }
private nonisolated struct ArtifactLinkResponse: Decodable, Sendable { let url: String }
private nonisolated struct ArtifactVersionsResponse: Decodable, Sendable { let versions: [WebPublishing.Version] }
private nonisolated struct ArtifactDraftResponse: Decodable, Sendable { let draft: WebPublishing.Draft }
private nonisolated struct ArtifactDraftsResponse: Decodable, Sendable { let drafts: [WebPublishing.Draft] }

private nonisolated struct PublishArtifactRequest: Encodable, Sendable {
    let expectedRevision: Int64
    let contentSHA256: String
    let expiresInDays: WebPublishing.Lifetime?
    let autoUpdate: Bool
    let confirmed = true

    enum CodingKeys: String, CodingKey {
        case confirmed
        case expectedRevision = "expected_revision"
        case contentSHA256 = "content_sha256"
        case expiresInDays = "expires_in_days"
        case autoUpdate = "auto_update"
    }
}

private nonisolated struct ArtifactRevisionRequest: Encodable, Sendable {
    let expectedRevision: Int64
    enum CodingKeys: String, CodingKey { case expectedRevision = "expected_revision" }
}

private nonisolated struct RestoreArtifactRequest: Encodable, Sendable {
    let version: Int
    let expectedRevision: Int64

    enum CodingKeys: String, CodingKey {
        case version
        case expectedRevision = "expected_revision"
    }
}

private nonisolated struct RepublishArtifactRequest: Encodable, Sendable {
    let expectedRevision: Int64
    let expiresInDays: WebPublishing.Lifetime?

    enum CodingKeys: String, CodingKey {
        case expectedRevision = "expected_revision"
        case expiresInDays = "expires_in_days"
    }
}
