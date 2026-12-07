import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
@Suite(.serialized)
struct WebPublishingUITests {
    @Test func confirmationCardParsesMetadataWarningsAndOriginGating() async throws {
        let interaction = makeWebPublishInteraction(
            previewURL: UIFixture.previewURL,
            targetArtifactID: "art_1",
            warnings: [
                .object([
                    "kind": .string("secret_suspected"),
                    "rule": .string("api-key"),
                    "file": .string("app.js"),
                    "line": .number(42),
                    "snippet": .string("sk-redacted"),
                ]),
            ],
            fallbackReason: "secret_warning"
        )
        #expect(interaction.isWebPublish)
        #expect(interaction.symbol == Theme.Icon.web)
        #expect(interaction.title == String(localized: "Update Published Page [Web Publishing]"))

        let payload = try #require(interaction.webPublishPayload)
        #expect(payload.draftID == WebPublishing.DraftID("draft_1"))
        #expect(payload.revision == 7)
        #expect(payload.contentSHA256 == "sha-v1")
        #expect(payload.title == "Trip itinerary")
        #expect(payload.summary == "Interactive guide")
        #expect(payload.fileCount == 3)
        #expect(payload.totalBytes == 2048)
        #expect(payload.networkLevel == .open)
        #expect(payload.allowDownloads)
        #expect(payload.allowAutoUpdateOptIn)
        #expect(payload.suggestedExpiryDays == .thirtyDays)
        #expect(payload.fallbackReason == .secretWarning)
        #expect(payload.warnings.count == 1)
        #expect(payload.warnings.first?.kind == .secretSuspected)

        let config = try decodeConfig()
        let validModel = WebPublishConfirmModel(
            payload: payload,
            config: config,
            deps: .init(api: { nil }, appURL: { UIFixture.appURL })
        )
        #expect(validModel.hasSecretWarnings)
        #expect(validModel.selectedLifetime == .thirtyDays)
        #expect(validModel.previewAvailability == .ready(URL(string: UIFixture.previewURL)!))

        // App-origin preview URL MUST be refused by UI gating.
        let unsafeInteraction = makeWebPublishInteraction(previewURL: "https://app.example.com/p/hijack/")
        let unsafePayload = try #require(unsafeInteraction.webPublishPayload)
        let unsafeModel = WebPublishConfirmModel(
            payload: unsafePayload,
            config: config,
            deps: .init(api: { nil }, appURL: { UIFixture.appURL })
        )
        #expect(unsafeModel.previewAvailability == .unsafeOrigin)

        // Disabled Hub config gates preview cleanly.
        let disabledConfig = try decodeConfig(enabled: false, origin: "")
        let disabledModel = WebPublishConfirmModel(
            payload: payload,
            config: disabledConfig,
            deps: .init(api: { nil }, appURL: { UIFixture.appURL })
        )
        #expect(disabledModel.previewAvailability == .disabled)

        // Empty preview URL reports unavailable rather than unsafe.
        let emptyInteraction = makeWebPublishInteraction(previewURL: "")
        let emptyPayload = try #require(emptyInteraction.webPublishPayload)
        let emptyModel = WebPublishConfirmModel(
            payload: emptyPayload,
            config: config,
            deps: .init(api: { nil }, appURL: { UIFixture.appURL })
        )
        #expect(emptyModel.previewAvailability == .unavailable)

        // Main-frame WKWebView navigation guard allows only the validated publishing origin.
        let allowed = URL(string: UIFixture.previewURL)!
        #expect(PublishingWebNavigationGuard.allowsMainFrameNavigation(to: URL(string: "https://pages.example.com/p/fixture/about.html"), allowedOriginOf: allowed))
        #expect(!PublishingWebNavigationGuard.allowsMainFrameNavigation(to: URL(string: "https://app.example.com/api/v1/artifacts"), allowedOriginOf: allowed))
        #expect(!PublishingWebNavigationGuard.allowsMainFrameNavigation(to: URL(string: "https://evil.example/"), allowedOriginOf: allowed))
        #expect(!PublishingWebNavigationGuard.allowsMainFrameNavigation(to: URL(string: "javascript:alert(1)"), allowedOriginOf: allowed))

        // Published live URLs validate /s/<token>/ strictly on publishing origin.
        #expect(WebPublishing.validatedPublishedURL("https://pages.example.com/s/live_token/", config: config, appURL: UIFixture.appURL) != nil)
        #expect(WebPublishing.validatedPublishedURL("https://app.example.com/s/live_token/", config: config, appURL: UIFixture.appURL) == nil)
        #expect(WebPublishing.validatedPublishedURL("https://pages.example.com/p/live_token/", config: config, appURL: UIFixture.appURL) == nil)
    }

    @Test func draftChanged409ReloadsLatestDraftAndRequiresReconfirmation() async throws {
        let hub = FakeHub()
        var publishAttempts = 0
        hub.on("POST", "/api/v1/artifact-drafts/draft_1/publish") { req in
            publishAttempts += 1
            if publishAttempts == 1 {
                throw APIError(status: 409, message: "Draft changed", fields: ["code": "draft_changed"])
            }
            let body = try JSON.decoder.decode([String: JSONValue].self, from: try #require(req.body))
            #expect(body["expected_revision"] == .number(8))
            #expect(body["content_sha256"] == .string("sha-v2"))
            #expect(body["confirmed"] == .bool(true))
            #expect(body["expires_in_days"] == .number(7))
            #expect(body["auto_update"] == .bool(false))
            return Data(UIFixture.artifactResponse().utf8)
        }
        hub.on("GET", "/api/v1/artifact-drafts/draft_1", json: UIFixture.reloadedDraftPreview)

        let interaction = makeWebPublishInteraction(previewURL: UIFixture.previewURL)
        let initialPayload = try #require(interaction.webPublishPayload)
        let config = try decodeConfig()
        let model = WebPublishConfirmModel(
            payload: initialPayload,
            config: config,
            deps: .init(api: { hub.client }, appURL: { UIFixture.appURL })
        )
        model.selectedLifetime = .sevenDays
        model.autoUpdate = true

        // First publish fails closed with 409 draft_changed -> reloads latest draft, clears autoUpdate (now disallowed), asks user to re-confirm.
        let firstResult = await model.publish()
        #expect(firstResult == nil)
        #expect(model.draftChangedNotice)
        #expect(model.phase == .pending)
        #expect(model.payload.revision == 8)
        #expect(model.payload.contentSHA256 == "sha-v2")
        #expect(model.payload.title == "Trip itinerary (updated)")
        #expect(!model.payload.allowAutoUpdateOptIn)
        #expect(!model.autoUpdate)

        // Second publish confirms with the reloaded revision & digest.
        let published = try #require(await model.publish())
        #expect(published.id == WebPublishing.ArtifactID("art_1"))
        #expect(!model.draftChangedNotice)
        #expect(model.phase == .published(published))
        #expect(model.validatedPublishedURL?.absoluteString == "https://pages.example.com/s/live_token/")
    }

    @Test func confirmationCardDeclineFlowSettlesDraft() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/artifact-drafts/draft_1/decline") { req in
            let body = try JSON.decoder.decode([String: JSONValue].self, from: try #require(req.body))
            #expect(body["expected_revision"] == .number(7))
            return Data(#"{"draft":\#(UIFixture.declinedDraftJSON)}"#.utf8)
        }
        let interaction = makeWebPublishInteraction(previewURL: UIFixture.previewURL)
        let payload = try #require(interaction.webPublishPayload)
        let model = WebPublishConfirmModel(
            payload: payload,
            config: try decodeConfig(),
            deps: .init(api: { hub.client }, appURL: { UIFixture.appURL })
        )

        #expect(await model.decline())
        #expect(model.phase == .declined)
        #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/decline").count == 1)
    }

    @Test func publishedPagesGatesOlderAndDisabledHubsGracefully() async {
        // Older Hub returning 404 on /api/v1/artifacts/config -> unsupported
        let legacyHub = FakeHub()
        legacyHub.on("GET", "/api/v1/artifacts/config") { _ in
            throw APIError(status: 404, message: "Not Found")
        }
        let legacyModel = PublishedPagesModel(deps: .init(
            api: { legacyHub.client },
            appURL: { UIFixture.appURL },
            group: { "legacy" },
            onConfigResolved: { _, _ in }
        ))
        await legacyModel.load()
        #expect(legacyModel.loadState == .unsupported)
        #expect(legacyModel.artifacts.isEmpty)

        // Configured Hub with enabled: false -> disabled
        let disabledHub = FakeHub()
        disabledHub.on("GET", "/api/v1/artifacts/config", json: UIFixture.configJSON(enabled: false, origin: ""))
        let disabledModel = PublishedPagesModel(deps: .init(
            api: { disabledHub.client },
            appURL: { UIFixture.appURL },
            group: { "disabled" },
            onConfigResolved: { _, _ in }
        ))
        await disabledModel.load()
        #expect(disabledModel.loadState == .disabled)
        #expect(disabledHub.sent("GET", "/api/v1/artifacts").isEmpty)
    }

    @Test func publishedPagesManagesLifecycleActionsAndOriginSafety() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/artifacts/config", json: UIFixture.configJSON(enabled: true, origin: "https://pages.example.com"))
        hub.on("GET", "/api/v1/artifacts", json: """
        {"artifacts":[\(UIFixture.activeArtifactJSON),\(UIFixture.revokedArtifactJSON)],"globally_paused":true}
        """)
        hub.on("GET", "/api/v1/artifact-drafts", json: #"{"drafts":[\#(UIFixture.pendingDraftJSON)]}"#)

        let model = PublishedPagesModel(deps: .init(
            api: { hub.client },
            appURL: { UIFixture.appURL },
            group: { "" },
            onConfigResolved: { _, _ in }
        ))
        await model.load()
        #expect(model.loadState == .ready)
        #expect(model.globallyPaused)
        #expect(model.artifacts.count == 2)
        #expect(model.pendingDrafts.count == 1)
        #expect(model.statusCounts == .init(all: 2, active: 1, expired: 0, revoked: 1))

        // Filtering by status & search query
        model.statusFilter = .revoked
        #expect(model.filteredArtifacts.map(\.id) == [.init("art_2")])
        model.statusFilter = .all
        model.searchQuery = "Travel"
        #expect(model.filteredArtifacts.map(\.id) == [.init("art_1")])
        model.searchQuery = ""

        let active = try #require(model.artifacts.first { $0.id == .init("art_1") })

        // Copy owner-decrypted link & handle 409 link_key_unavailable
        hub.on("GET", "/api/v1/artifacts/art_1/link", json: #"{"url":"https://pages.example.com/s/live_token/"}"#)
        #expect(await model.fetchOwnerLink(for: active.id) == "https://pages.example.com/s/live_token/")

        hub.on("GET", "/api/v1/artifacts/art_1/link") { _ in
            throw APIError(status: 409, message: "Key unavailable", fields: ["code": "link_key_unavailable"])
        }
        #expect(await model.fetchOwnerLink(for: active.id) == nil)
        #expect(model.errorByArtifact[active.id] == WebPublishingText.linkKeyUnavailableMessage)

        // Preview token validation: valid origin passes, App origin is refused
        hub.on("POST", "/api/v1/artifacts/art_1/preview-token", json: """
        {"preview_url":"\(UIFixture.previewURL)","expires_at":"2026-12-07T08:05:00Z"}
        """)
        let validPreview = await model.mintValidatedPreviewURL(for: active.id)
        #expect(validPreview == .success(URL(string: UIFixture.previewURL)!))

        hub.on("POST", "/api/v1/artifacts/art_1/preview-token", json: """
        {"preview_url":"https://app.example.com/p/bad/","expires_at":"2026-12-07T08:05:00Z"}
        """)
        let refusedPreview = await model.mintValidatedPreviewURL(for: active.id)
        #expect(refusedPreview == .failure(.unsafeOrigin))

        // Extend expiry and disable auto-update
        hub.on("PATCH", "/api/v1/artifacts/art_1", json: UIFixture.artifactResponse(revision: 11, autoUpdate: false))
        let extended = try #require(await model.extendExpiry(of: active, to: .longTerm))
        #expect(extended.revision == 11)
        let disabledAuto = try #require(await model.disableAutoUpdate(of: extended))
        #expect(!disabledAuto.autoUpdateEnabled)

        // Load versions and restore version 1
        hub.on("GET", "/api/v1/artifacts/art_1/versions", json: UIFixture.versionsJSON)
        hub.on("POST", "/api/v1/artifacts/art_1/restore", json: UIFixture.artifactResponse(revision: 12, version: 4, autoUpdate: false))
        await model.loadVersions(for: active.id)
        #expect(model.versionsByArtifact[active.id]?.count == 2)
        let restored = try #require(await model.restoreVersion(1, of: disabledAuto))
        #expect(restored.currentVersion == 4)

        // Revoke immediately
        hub.on("DELETE", "/api/v1/artifacts/art_1", json: #"{"artifact":\#(UIFixture.revokedArtifactJSON.replacingOccurrences(of: "art_2", with: "art_1"))}"#)
        let revoked = try #require(await model.revoke(restored))
        #expect(revoked.effectiveStatus == .revoked)

        // Republish revoked page with a new link
        hub.on("POST", "/api/v1/artifacts/art_1/republish", json: UIFixture.artifactResponse(revision: 13, url: "https://pages.example.com/s/brand_new/"))
        let republished = try #require(await model.republish(revoked, lifetime: .thirtyDays))
        #expect(republished.effectiveStatus == .active)
        #expect(model.republishedURLByArtifact[active.id] == "https://pages.example.com/s/brand_new/")

        // Upload local HTML bundle as new pending draft
        hub.on("POST", "/api/v1/artifact-drafts", json: UIFixture.reloadedDraftPreview)
        let fileURL = FileManager.default.temporaryDirectory.appendingPathComponent("\(UUID().uuidString).html")
        defer { try? FileManager.default.removeItem(at: fileURL) }
        try Data("<!doctype html><html><body>Hi</body></html>".utf8).write(to: fileURL)
        let uploaded = try await model.uploadDraft(file: fileURL, options: .init(title: "Uploaded page"))
        #expect(uploaded.draft.id == .init("draft_1"))
        #expect(model.pendingDrafts.contains { $0.id == .init("draft_1") })
    }

    @Test func availabilityGatesSettingsEntriesAndDropsStaleResponses() async throws {
        defer { WebPublishingAvailability.shared.reset() }

        let hub = FakeHub()
        hub.on("GET", "/api/v1/artifacts/config", json: UIFixture.configJSON(enabled: true, origin: "https://pages.example.com"))
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "web-pub-settings-" + UUID().uuidString))
        app.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        app.connectOnly(ServerConfig(url: hub.url, token: "synthetic"))

        let entry = try #require(SettingsCatalog.entries.first { $0.id == "published-pages" })
        // Hidden before capability discovery confirms enablement
        WebPublishingAvailability.shared.reset()
        #expect(!entry.shows(in: app))

        // Visible once Hub reports enabled: true
        await WebPublishingAvailability.shared.refresh(api: hub.client, group: "").value
        #expect(WebPublishingAvailability.shared.isEnabled)
        #expect(entry.shows(in: app))
        #expect(SettingsCatalog.rows(.advanced, in: .hub, app).contains { $0.id == "published-pages" })
        #if os(iOS)
        #expect(SettingsV2Registry.entries(in: .hub, for: app).contains { $0.id == "published-pages" })
        #endif

        // Hidden again when switching to an older Hub returning 404
        let olderHub = FakeHub()
        olderHub.on("GET", "/api/v1/artifacts/config") { _ in throw APIError(status: 404, message: "Not Found") }
        await WebPublishingAvailability.shared.refresh(api: olderHub.client, group: "older").value
        #expect(!WebPublishingAvailability.shared.isEnabled)
        #expect(!entry.shows(in: app))

        // Stale response from hub A cannot overwrite hub B's state
        let probe = WebPublishingAvailability()
        let gate = ReadGate()
        let slowHub = FakeHub()
        slowHub.onAsync("GET", "/api/v1/artifacts/config") { _ in await gate.hold() }
        let fastDisabledHub = FakeHub()
        fastDisabledHub.on("GET", "/api/v1/artifacts/config", json: UIFixture.configJSON(enabled: false, origin: ""))

        let slowTask = probe.refresh(api: slowHub.client, group: "hub-a")
        await gate.arrival()
        await probe.refresh(api: fastDisabledHub.client, group: "hub-b").value
        #expect(probe.state == .disabled)
        gate.release(Data(UIFixture.configJSON(enabled: true, origin: "https://pages.example.com").utf8))
        await slowTask.value
        #expect(probe.state == .disabled)
    }

    private func decodeConfig(enabled: Bool = true, origin: String = "https://pages.example.com") throws -> WebPublishing.Config {
        try JSON.decoder.decode(WebPublishing.Config.self, from: Data(UIFixture.configJSON(enabled: enabled, origin: origin).utf8))
    }

    private func makeWebPublishInteraction(
        previewURL: String,
        targetArtifactID: String? = nil,
        warnings: [JSONValue] = [],
        fallbackReason: String? = nil
    ) -> Interaction {
        var input: [String: JSONValue] = [
            "draft_id": .string("draft_1"),
            "revision": .number(7),
            "content_sha256": .string("sha-v1"),
            "preview_url": .string(previewURL),
            "title": .string("Trip itinerary"),
            "summary": .string("Interactive guide"),
            "network_level": .string("open"),
            "allow_downloads": .bool(true),
            "suggested_expiry_days": .number(30),
            "allow_auto_update_opt_in": .bool(true),
            "file_count": .number(3),
            "total_bytes": .number(2048),
            "warnings": .array(warnings),
        ]
        if let targetArtifactID { input["target_artifact_id"] = .string(targetArtifactID) }
        if let fallbackReason { input["fallback_reason"] = .string(fallbackReason) }
        return Interaction(
            id: "ix-web-pub",
            machineID: "hub",
            sessionID: "conv-1",
            kind: .question,
            toolName: WebPublishing.toolName,
            toolInput: .object(input)
        )
    }
}

private nonisolated enum UIFixture {
    static let appURL = URL(string: "https://app.example.com")!
    static let previewURL = "https://pages.example.com/p/fixture/"

    static func configJSON(enabled: Bool, origin: String) -> String {
        """
        {"enabled":\(enabled),"public_origin":"\(origin)","mode":"path","default_network":"standard",
        "default_allow_downloads":false,"default_expiry_days":7,"globally_paused":false,"limits":{
        "max_site_bytes":52428800,"max_file_bytes":10485760,"max_files_per_site":1000}}
        """
    }

    static let activeArtifactJSON = """
    {"artifact_id":"art_1","title":"Travel notes","summary":"Static site","status":"active","expired":false,
    "current_version":2,"revision":10,"network_level":"standard","allow_downloads":false,"entry_path":"index.html",
    "content_sha256":"sha-live","total_bytes":1024,"file_count":2,"auto_update_enabled":true,"can_toggle_auto_update":true,
    "view_count":15,"url":"https://pages.example.com/s/live_token/","expires_at":"2027-01-07T08:00:00Z",
    "created_at":"2026-12-06T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}
    """

    static let revokedArtifactJSON = """
    {"artifact_id":"art_2","title":"Old report","status":"revoked","expired":false,"current_version":1,"revision":3,
    "network_level":"offline","allow_downloads":false,"entry_path":"index.html","content_sha256":"sha-old",
    "total_bytes":512,"file_count":1,"auto_update_enabled":false,"can_toggle_auto_update":false,"view_count":0,
    "revoked_by_kind":"owner","revoked_at":"2026-12-07T08:00:00Z",
    "created_at":"2026-12-05T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}
    """

    static func artifactResponse(
        revision: Int64 = 10,
        version: Int = 2,
        autoUpdate: Bool = true,
        url: String = "https://pages.example.com/s/live_token/"
    ) -> String {
        """
        {"artifact":{"artifact_id":"art_1","title":"Travel notes","summary":"Static site","status":"active","expired":false,
        "current_version":\(version),"revision":\(revision),"network_level":"standard","allow_downloads":false,"entry_path":"index.html",
        "content_sha256":"sha-live","total_bytes":1024,"file_count":2,"auto_update_enabled":\(autoUpdate),"can_toggle_auto_update":true,
        "view_count":15,"url":"\(url)","expires_at":"2027-01-07T08:00:00Z",
        "created_at":"2026-12-06T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}}
        """
    }

    static let pendingDraftJSON = """
    {"draft_id":"draft_pending","source_kind":"assistant_tool","allow_auto_update_opt_in":true,"status":"pending",
    "title":"Pending demo","network_level":"standard","allow_downloads":false,"entry_path":"index.html",
    "content_sha256":"sha-pending","total_bytes":256,"file_count":1,"warnings":[],"suggested_expiry_days":7,
    "revision":1,"expires_at":"2026-12-14T08:00:00Z","created_at":"2026-12-07T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}
    """

    static let reloadedDraftPreview = """
    {"draft":{"draft_id":"draft_1","source_kind":"assistant_tool","allow_auto_update_opt_in":false,"status":"pending",
    "title":"Trip itinerary (updated)","summary":"Updated guide","network_level":"standard","allow_downloads":false,
    "entry_path":"index.html","content_sha256":"sha-v2","total_bytes":4096,"file_count":4,"warnings":[],
    "suggested_expiry_days":7,"revision":8,"expires_at":"2026-12-14T08:00:00Z",
    "created_at":"2026-12-07T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"},
    "preview_url":"https://pages.example.com/p/fixture_v2/"}
    """

    static let declinedDraftJSON = """
    {"draft_id":"draft_1","source_kind":"assistant_tool","allow_auto_update_opt_in":false,"status":"declined",
    "title":"Trip itinerary","network_level":"open","allow_downloads":true,"entry_path":"index.html",
    "content_sha256":"sha-v1","total_bytes":2048,"file_count":3,"warnings":[],"suggested_expiry_days":30,
    "revision":8,"expires_at":"2026-12-14T08:00:00Z","created_at":"2026-12-07T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}
    """

    static let versionsJSON = """
    {"versions":[
        {"version":2,"title":"Travel notes","network_level":"standard","allow_downloads":false,"content_sha256":"sha-2",
         "total_bytes":1024,"file_count":2,"by_kind":"assistant_auto","created_at":"2026-12-07T08:00:00Z"},
        {"version":1,"title":"Travel notes","network_level":"standard","allow_downloads":false,"content_sha256":"sha-1",
         "total_bytes":512,"file_count":1,"by_kind":"owner","note":"Initial release","created_at":"2026-12-06T08:00:00Z"}
    ]}
    """
}

@MainActor
private final class ReadGate {
    private var response: CheckedContinuation<Data, Never>?
    private var awaitingArrival: CheckedContinuation<Void, Never>?

    func hold() async -> Data {
        await withCheckedContinuation { continuation in
            response = continuation
            awaitingArrival?.resume()
            awaitingArrival = nil
        }
    }

    func arrival() async {
        if response == nil { await withCheckedContinuation { awaitingArrival = $0 } }
    }

    func release(_ data: Data) {
        response?.resume(returning: data)
        response = nil
    }
}
