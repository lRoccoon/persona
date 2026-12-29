import Foundation
import MarkdownUI
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AgentSharingTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private static let validToken = String(repeating: "a", count: 64)
    private static let validTokenB = String(repeating: "b", count: 64)
    private static let validHTTPSURL = "https://share.example.com/share/\(validToken)"
    private static let validHTTPSURLB = "https://share.example.com/share/\(validTokenB)"
    private static let validHTTPURL = "http://share.example.com:18081/share/\(validToken)"
    private static let defaultSiteJSON = #"{"origin":"https://hub.example.com","default_origin":"https://hub.example.com","source":"default","ready":true,"http":false,"can_edit":true}"#

    // MARK: - Fixture Parity & Redaction

    @Test func decodesAndEncodesFrozenSpecFixtures() throws {
        let fixtureURL = Self.repoRoot.appending(path: "spec/fixtures/agent-sharing.json")
        let data = try Data(contentsOf: fixtureURL)
        let root = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])

        func reencode(_ key: String) throws -> Data {
            let value = try #require(root[key])
            return try JSONSerialization.data(withJSONObject: value)
        }

        let catalog = try JSON.decoder.decode(AgentShareCatalog.self, from: try reencode("catalog"))
        #expect(catalog.canShare)
        #expect(catalog.reason == nil)
        #expect(catalog.canIncludeFuture)
        #expect(catalog.snapshotID == "synthetic-snapshot")
        #expect(catalog.snapshotVersion == "synthetic-snapshot-version")
        #expect(catalog.complete)
        #expect(catalog.totalMessages == 2)
        #expect(catalog.omittedMessages == 1)
        #expect(catalog.omissions == ["unknown_provenance"])
        #expect(catalog.messages.count == 2)
        #expect(catalog.nextCursor == nil)

        let denied = try JSON.decoder.decode(AgentShareCatalog.self, from: try reencode("denied_catalog"))
        #expect(!denied.canShare)
        #expect(denied.reason == "ownership_unbound")
        #expect(!denied.canIncludeFuture)
        #expect(denied.messages.isEmpty)

        let preview = try JSON.decoder.decode(AgentSharePreview.self, from: try reencode("preview"))
        #expect(preview.previewID == "synthetic-preview")
        #expect(preview.policyVersion == 1)
        #expect(preview.selectedCount == 2)
        #expect(preview.omittedCount == 1)
        #expect(preview.requiresInsecureTransportAck)
        #expect(preview.transportWarning?.contains("HTTP") == true)
        #expect(preview.nextCursor == nil)

        let share = try JSON.decoder.decode(AgentShareMetadata.self, from: try reencode("share"))
        #expect(share.shareID == "synthetic-share")
        #expect(share.revision == 1)
        #expect(share.contentVersion == 1)
        #expect(share.selection == AgentShareSelectionSummary(mode: .all, count: 2))
        #expect(share.status == .active)
        #expect(share.publicationStatus == .frozen)
        #expect(share.pauseReason == nil)
        #expect(share.openAt == nil)
        #expect(share.effectiveOpenAt == .start)
        #expect(share.publicURL == nil)

        let toolMessage = try JSON.decoder.decode(AgentSharePublicMessage.self, from: try reencode("tool_message"))
        #expect(toolMessage.execution == [
            .text("Synthetic intermediate narration"),
            .tool(toolID: "synthetic-public-tool", name: "command", arguments: "[REDACTED]", results: [AgentShareToolResult(text: "Synthetic tool result")]),
            .agent(toolID: "synthetic-public-agent", text: "Synthetic associated child result"),
        ])

        let revoked = try JSON.decoder.decode(AgentShareRevokeResponse.self, from: try reencode("revoked"))
        #expect(revoked.shareID == "synthetic-share")
        #expect(revoked.revision == 3)
        #expect(revoked.status == .revoked)

        // Selection encodes mutually exclusive JSON shapes without nil/empty fields.
        let allObj = try encodeObject(AgentShareSelection.all)
        #expect(allObj as? [String: String] == ["mode": "all"])

        let fromObj = try encodeObject(AgentShareSelection.from("m-1"))
        #expect(fromObj as? [String: String] == ["mode": "from", "from_message_id": "m-1"])

        let indObj = try encodeObject(AgentShareSelection.individual(["m-1", "m-2"]))
        #expect(indObj["mode"] as? String == "individual")
        #expect(indObj["message_ids"] as? [String] == ["m-1", "m-2"])
        #expect(indObj["from_message_id"] == nil)

        // Create, issue-link, and metadata responses never leak bearer URLs/tokens via description or debugDescription.
        let created = AgentShareCreateResponse(share: share, publicURL: Self.validHTTPSURL)
        #expect(!String(describing: created).contains(Self.validToken))
        #expect(!String(reflecting: created).contains(Self.validToken))
        #expect(!String(describing: created).contains("share.example.com"))

        var shareWithLink = share
        shareWithLink.publicURL = Self.validHTTPSURL
        #expect(!String(describing: shareWithLink).contains(Self.validToken))
        #expect(!String(reflecting: shareWithLink).contains(Self.validToken))
        #expect(!String(describing: shareWithLink).contains("share.example.com"))

        let issued = AgentShareIssueLinkResponse(share: shareWithLink, publicURL: Self.validHTTPSURL, preservedPrevious: true)
        #expect(!String(describing: issued).contains(Self.validToken))
        #expect(!String(reflecting: issued).contains(Self.validToken))
    }

    // MARK: - Optional Decoding Against Older Hub Payloads

    @Test func optionalDecodingWorksAgainstOlderHubPayloadsAndFallsBackCleanly() async throws {
        // Older hub catalog without claim_kind, first_message_at, last_message_at, recent_messages,
        // omission_counts, requires_insecure_transport_ack, or transport_warning.
        let oldCatalogJSON = """
        {
          "can_share": true,
          "reason": null,
          "can_include_future": true,
          "snapshot_id": "old-snap",
          "snapshot_version": "old-ver",
          "expires_at": "2026-12-06T12:15:00Z",
          "complete": true,
          "total_messages": 4,
          "omitted_messages": 0,
          "messages": [
            {"message_id": "m-1", "role": "user", "text": "Message 1", "selectable": true},
            {"message_id": "m-2", "role": "assistant", "text": "Message 2", "selectable": true},
            {"message_id": "m-3", "role": "user", "text": "Message 3", "selectable": true},
            {"message_id": "m-4", "role": "assistant", "text": "**Message 4** with `code`", "selectable": true}
          ],
          "next_cursor": null
        }
        """
        let oldCatalog = try JSON.decoder.decode(AgentShareCatalog.self, from: Data(oldCatalogJSON.utf8))
        #expect(oldCatalog.claimKind == nil)
        #expect(oldCatalog.firstMessageAt == nil)
        #expect(oldCatalog.lastMessageAt == nil)
        #expect(oldCatalog.recentMessages == nil)
        #expect(oldCatalog.omissionCounts.isEmpty)
        #expect(!oldCatalog.requiresInsecureTransportAck)
        #expect(oldCatalog.transportWarning == nil)

        // Older hub share metadata without open_at or public_url.
        let oldShareJSON = """
        {
          "share_id": "old-sh",
          "revision": 1,
          "content_version": 1,
          "selection": {"mode": "all", "count": 4},
          "include_future": false,
          "show_tools": false,
          "created_at": "2026-12-06T10:00:00Z",
          "updated_at": "2026-12-06T10:00:00Z",
          "expires_at": "2026-12-09T10:00:00Z",
          "status": "active",
          "publication_status": "frozen",
          "pause_reason": null
        }
        """
        let oldShare = try JSON.decoder.decode(AgentShareMetadata.self, from: Data(oldShareJSON.utf8))
        #expect(oldShare.openAt == nil)
        #expect(oldShare.effectiveOpenAt == .start)
        #expect(oldShare.publicURL == nil)

        // Unknown future open_at value degrades cleanly to nil / .start instead of failing decode.
        let futureOpenAtJSON = oldShareJSON.replacingOccurrences(of: "\"status\"", with: "\"open_at\":\"middle\",\"status\"")
        let futureShare = try JSON.decoder.decode(AgentShareMetadata.self, from: Data(futureOpenAtJSON.utf8))
        #expect(futureShare.openAt == nil)
        #expect(futureShare.effectiveOpenAt == .start)

        // Older hub detail response without transport warning fields.
        let oldDetailJSON = #"{"share":\#(oldShareJSON),"can_widen":true,"reason":null}"#
        let oldDetail = try JSON.decoder.decode(AgentShareDetailResponse.self, from: Data(oldDetailJSON.utf8))
        #expect(!oldDetail.requiresInsecureTransportAck)
        #expect(oldDetail.transportWarning == nil)

        // Model falls back to last 3 items of catalog.messages when recent_messages is absent.
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = oldCatalog
        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()
        #expect(model.catalogTimeRange == nil)
        #expect(model.recentMessageSummaries.map(\.id) == ["m-2", "m-3", "m-4"])
        #expect(model.recentMessageSummaries.last?.snippet == "Message 4 with code")
        #expect(model.errorCode == nil)

        // Newer hub catalog with first_message_at, last_message_at, recent_messages, omission_counts, transport fields.
        let newCatalogJSON = """
        {
          "can_share": true,
          "reason": null,
          "can_include_future": true,
          "snapshot_id": "new-snap",
          "snapshot_version": "new-ver",
          "expires_at": "2026-12-06T12:15:00Z",
          "complete": true,
          "total_messages": 220,
          "omitted_messages": 3,
          "omissions": ["unsupported_content"],
          "omission_counts": {"unsupported_content": 3},
          "first_message_at": "2026-12-05T09:00:00Z",
          "last_message_at": "2026-12-06T11:45:00Z",
          "recent_messages": [
            {"message_id": "m-218", "role": "user", "text": "Latest question", "selectable": true},
            {"message_id": "m-219", "role": "assistant", "text": "### Summary\\nAll checks passed.", "selectable": true},
            {"message_id": "m-220", "role": "user", "text": "Thanks!", "selectable": true}
          ],
          "requires_insecure_transport_ack": true,
          "transport_warning": "Plain HTTP site.",
          "messages": [
            {"message_id": "m-1", "role": "user", "text": "Oldest message", "selectable": true}
          ],
          "next_cursor": "cur-2"
        }
        """
        let newCatalog = try JSON.decoder.decode(AgentShareCatalog.self, from: Data(newCatalogJSON.utf8))
        #expect(newCatalog.omissionCounts["unsupported_content"] == 3)
        #expect(newCatalog.firstMessageAt == "2026-12-05T09:00:00Z")
        #expect(newCatalog.lastMessageAt == "2026-12-06T11:45:00Z")
        #expect(newCatalog.recentMessages?.count == 3)
        #expect(newCatalog.requiresInsecureTransportAck)
        #expect(newCatalog.transportWarning == "Plain HTTP site.")

        transport.catalogResponse = newCatalog
        await model.refreshCatalog()
        #expect(model.catalogTimeRange != nil)
        #expect(model.recentMessageSummaries.map(\.id) == ["m-218", "m-219", "m-220"])
        #expect(model.recentMessageSummaries[1].snippet == "Summary All checks passed.")
        #expect(model.requiresTransportAck)
        #expect(model.effectiveTransportWarning == "Plain HTTP site.")
    }

    // MARK: - Manager Resolution & Scope Fencing

    @Test func resolvesExplicitManagerAndFailsClosedOnConflictOrUnconfirmedRoster() {
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-sess", machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: true) == "m-sess")
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: "m-mach", rosterDefaultID: "assistant", rosterConfirmed: true) == "m-mach")
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-same", machineManager: "m-same", rosterDefaultID: "assistant", rosterConfirmed: true) == "m-same")
        #expect(AgentSharingScope.resolveManager(sessionManager: "m-a", machineManager: "m-b", rosterDefaultID: "assistant", rosterConfirmed: true) == nil)
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: true) == "assistant")
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: "assistant", rosterConfirmed: false) == nil)
        #expect(AgentSharingScope.resolveManager(sessionManager: nil, machineManager: nil, rosterDefaultID: nil, rosterConfirmed: true) == nil)

        let hubURL = URL(string: "https://hub.example.com")!
        let digest = AgentSharingScope.tokenHash("tok-1")
        let snapshot = AgentSharingScopeSnapshot(
            hubURL: hubURL, tokenDigest: digest, group: "", manager: "mgr-1",
            machineID: "m1", machineUID: "uid-1", machineHubID: "hub-1",
            sessionID: "s1", sourceInstanceID: "src-1"
        )
        #expect(AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: AgentSharingScope.tokenHash("tok-2"),
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-2", machineManager: "mgr-2", machineUID: "uid-1",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matches(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: "mgr-1", machineManager: "mgr-1", machineUID: "uid-2",
            machineHubID: "hub-1", sourceInstanceID: "src-1",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
    }

    @Test func publicURLValidationMatchesContract() {
        let path = "/share/\(Self.validToken)"
        #expect(AgentSharePublicURLValidator.isValid("https://hub.example.com:8443\(path)", insecureTransportAcknowledged: false))
        #expect(AgentSharePublicURLValidator.isValid(Self.validHTTPSURL, insecureTransportAcknowledged: false))
        for http in [Self.validHTTPURL, "http://hub.example.com\(path)"] {
            #expect(!AgentSharePublicURLValidator.isValid(http, insecureTransportAcknowledged: false))
            #expect(AgentSharePublicURLValidator.isValid(http, insecureTransportAcknowledged: true))
        }
        let rejected = [
            "https://hub.example.com/share/short",
            "https://hub.example.com\(path)/extra",
            "https://hub.example.com/share/%61\(Self.validToken.dropFirst())",
            "https://hub.example.com/app/..\(path)",
            "https://hub.example.com\(path)?",
            "https://hub.example.com\(path)?x=1",
            "https://hub.example.com\(path)#",
            "https://hub.example.com\(path)#fragment",
            "https://user:pass@hub.example.com\(path)",
            "https://hub.example.com:65536\(path)",
            "javascript://hub.example.com\(path)",
            path,
        ]
        for url in rejected {
            #expect(!AgentSharePublicURLValidator.isValid(url, insecureTransportAcknowledged: true))
        }
    }

    // MARK: - HTTP Client Routes, Headers, Bounds & Error Sanitization

    @Test(arguments: [AgentShareTargetKind.agent, .assistant])
    func sharingSiteUsesHubRoutesAndCanRestoreTheDefault(kind: AgentShareTargetKind) async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let path = "/api/v1/sharing/site"
        hub.on("GET", path) { request in
            #expect(request.headers[APIClient.managerHeader] == nil)
            #expect(request.headers["Cache-Control"] == "no-store")
            return Data(Self.defaultSiteJSON.utf8)
        }
        hub.on("PUT", path) { request in
            #expect(request.headers[APIClient.managerHeader] == nil)
            let body = try #require(request.body)
            let fields = try JSON.decoder.decode([String: String].self, from: body)
            #expect(fields.keys.sorted() == ["origin"])
            switch fields["origin"] {
            case "":
                return Data(Self.defaultSiteJSON.utf8)
            case "share.example.com/":
                return Data(#"{"origin":"https://share.example.com","default_origin":"https://hub.example.com","source":"settings","ready":true,"http":false,"can_edit":true}"#.utf8)
            default:
                throw APIError(status: 400, message: "Private address", fields: ["code": "site_private_address"])
            }
        }
        let client: any AgentSharingTransport = switch kind {
        case .agent:
            HTTPAgentSharingClient(api: hub.client, manager: "assistant-mgr", machineID: "computer", sessionID: "conversation", scopeValid: { true })
        case .assistant:
            HTTPAssistantSharingClient(api: hub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "conversation", scopeValid: { true })
        }

        let initial = try await client.site()
        #expect(initial.source == .hubDefault)
        #expect(initial.origin == initial.defaultOrigin)
        #expect(initial.ready && initial.canEdit && !initial.http)
        #expect(initial.privateNetwork == nil && initial.reason == nil)
        let custom = try await client.setSite(origin: "share.example.com/")
        #expect(custom.source == .settings)
        #expect(custom.origin == "https://share.example.com")
        #expect(custom.defaultOrigin == initial.defaultOrigin)
        #expect(try await client.setSite(origin: "") == initial)
        await #expect(throws: AgentShareError(code: "site_private_address", status: 400)) {
            _ = try await client.setSite(origin: "https://hub.local")
        }
    }

    @Test func firstShareLoadsAllThreeResourcesAndUsesTheHubAddress() async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let link = "https://hub.example.com/share/\(Self.validToken)"
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let catalog = makeCatalog(canIncludeFuture: true)
        let share = makeShare(publicURL: link)
        let listPath = "/api/v1/assistant-shares"
        let catalogPath = "/api/v1/assistant-shares/conversations/hub/conversation/share-catalog"
        let pathsAndReplies = [
            (listPath, Data(#"{"shares":[]}"#.utf8)),
            (catalogPath, try JSON.encoder.encode(catalog)),
            ("/api/v1/sharing/site", Data(Self.defaultSiteJSON.utf8)),
        ]
        let (starts, recordStart) = AsyncStream<String>.makeStream()
        let replies = pathsAndReplies.map { _ in AsyncStream<Void>.makeStream() }
        for ((path, data), reply) in zip(pathsAndReplies, replies) {
            hub.onAsync("GET", path) { _ in
                recordStart.yield(path)
                var release = reply.stream.makeAsyncIterator()
                _ = await release.next()
                return data
            }
        }
        hub.on("POST", listPath) { request in
            let fields = try JSON.decoder.decode([String: JSONValue].self, from: #require(request.body))
            #expect(fields["show_tools"] == .bool(false))
            #expect(fields["acknowledgement"] == nil)
            return try JSON.encoder.encode(AgentShareCreateResponse(share: share, publicURL: link))
        }

        let model = AgentSharingModel()
        let client = HTTPAssistantSharingClient(
            api: hub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "conversation", scopeValid: { true }
        )
        model.configure(transport: client, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
        let opening = Task { await model.list() }
        let deadline = Task {
            do { try await Task.sleep(for: .seconds(5)) } catch { return }
            recordStart.finish()
        }
        var started: Set<String> = []
        for await path in starts {
            started.insert(path)
            if started.count == replies.count { break }
        }
        deadline.cancel()
        #expect(started == Set(pathsAndReplies.map(\.0)), "All requests must start before any reply is released")
        #expect(model.busy && !model.canCreate)
        for reply in replies { reply.continuation.finish() }
        await opening.value

        #expect(model.site?.source == .hubDefault)
        #expect(model.catalog == catalog)
        #expect(model.missingPrerequisites.isEmpty && model.canCreate)
        #expect(!model.isPrivateNetwork)
        await model.beginCreate()
        #expect(hub.sent("GET", catalogPath).count == 1, "Use the catalog loaded on open")
        await model.save()
        #expect(model.errorCode == nil)
        #expect(model.publicURL == link && model.shares.first?.publicURL == link)
        #expect(hub.sent("POST", listPath).count == 1)
    }

    @Test func prerequisitesCombineDeviceSiteAndConversationAndDeduplicateFailures() async throws {
        let transport = MockSharingTransport()
        transport.listError = AgentShareError(code: "owner_enrollment_required", status: 403)
        transport.siteResponse = try JSON.decoder.decode(AgentSharingSite.self, from: Data(
            #"{"origin":"","source":"","ready":false,"http":false,"private_network":true,"can_edit":false,"reason":"private_network"}"#.utf8
        ))
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, messages: []
        )
        let model = AgentSharingModel()
        model.configure(transport: transport, openAtDefaults: isolatedDefaults())

        await model.list()
        #expect(model.site?.source == .unset)
        #expect(model.site?.defaultOrigin == nil && model.site?.reason == "private_network")
        #expect(model.site?.canEdit == false && model.isPrivateNetwork)
        #expect(model.missingPrerequisites.map(\.kind) == [.device, .site, .claim])
        #expect(!model.canCreate)

        transport.catalogError = transport.listError
        await model.list()
        #expect(model.missingPrerequisites.map(\.kind) == [.device, .site])

        transport.listError = nil
        transport.catalogError = AgentShareError(code: "machine_offline", status: 503)
        transport.listResponse = AgentShareListResponse(shares: [makeShare(publicURL: Self.validHTTPSURL)])
        await model.list()
        #expect(model.missingPrerequisites.map(\.kind) == [.site, .offline])
        #expect(model.shares.first?.publicURL == Self.validHTTPSURL)
    }

    @Test func missingSiteRouteKeepsExistingSharingAvailable() async {
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: false)
        let model = AgentSharingModel()
        model.configure(transport: transport, openAtDefaults: isolatedDefaults())

        await model.list()
        #expect(model.site == nil)
        #expect(model.errorCode == nil && model.canCreate)
        #expect(!model.isPrivateNetwork && model.missingPrerequisites.isEmpty)
    }

    @Test func siteUpdateUsesTheHubResponseAndGatesHTTPUntilAcknowledged() async throws {
        let transport = MockSharingTransport()
        let defaultSite = try JSON.decoder.decode(AgentSharingSite.self, from: Data(Self.defaultSiteJSON.utf8))
        transport.siteResponse = defaultSite
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport.previewResponse = makePreview(requiresInsecureTransport: false)
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.list()
        await model.beginCreate()
        await model.loadPreview()
        #expect(model.preview != nil && model.canSave)

        transport.siteResponse = AgentSharingSite(
            origin: "http://share.example.com", defaultOrigin: defaultSite.origin, source: .settings,
            ready: true, http: true, privateNetwork: nil, canEdit: true, reason: nil
        )
        await model.saveSite(origin: "http://share.example.com/")
        #expect(model.site == transport.siteResponse)
        #expect(model.preview == nil && model.requiresTransportAck && !model.canSave)
        model.setTransportAcknowledged(true)
        #expect(model.canSave)

        transport.siteUpdateError = AgentShareError(code: "site_private_address", status: 400)
        await model.saveSite(origin: "https://hub.local")
        #expect(model.siteError == .privateAddress)
        #expect(model.site == transport.siteResponse)

        transport.catalogResponse = makeCatalog(canIncludeFuture: true, requiresInsecureTransport: true)
        await model.list()
        transport.siteUpdateError = nil
        transport.siteResponse = defaultSite
        await model.saveSite(origin: "")
        await model.beginCreate()
        #expect(model.site == defaultSite && model.siteError == nil)
        #expect(!model.requiresTransportAck && !model.transportAcknowledged && model.canSave)
        #expect(transport.siteUpdates == ["http://share.example.com/", "https://hub.local", ""])
    }

    @Test func httpClientCallsExactShareRoutesWithExplicitManagerAndBounds() async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let valid = LockedFlag(true)
        let client = HTTPAgentSharingClient(
            api: hub.client,
            manager: "mgr-1",
            machineID: "mac/1",
            sessionID: "sess 1",
            scopeValid: { valid.value }
        )

        hub.on("GET", "/api/v1/agent-shares") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            #expect(req.headers["Cache-Control"] == "no-store")
            #expect(req.query["machine"] == "mac/1")
            #expect(req.query["session_id"] == "sess 1")
            return Data(#"{"shares":[]}"#.utf8)
        }
        let listed = try await client.list()
        #expect(listed.shares.isEmpty)

        let sessionPath = "/api/v1/sessions/mac%2F1/sess%201"
        hub.on("GET", "\(sessionPath)/share-catalog") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            #expect(req.query["limit"] == "25")
            #expect(req.query["snapshot_id"] == "snap-1")
            #expect(req.query["cursor"] == "cur-1")
            return Data(#"{"can_share":false,"reason":"ownership_unbound","can_include_future":false,"messages":[]}"#.utf8)
        }
        let cat = try await client.catalog(snapshotID: "snap-1", cursor: "cur-1")
        #expect(!cat.canShare)
        #expect(cat.reason == "ownership_unbound")

        hub.on("POST", "\(sessionPath)/share-preview") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            #expect(req.query["limit"] == "25")
            #expect(req.query["order"] == "desc")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["operation"] as? String == "create")
            #expect(body["expires_in_days"] as? Int == 3)
            #expect(body["open_at"] == nil, "share-preview must strip open_at")
            return Data(#"{"preview_id":"p1","expires_at":"2099-01-01T00:00:00Z","policy_version":1,"selected_count":1,"omitted_count":0,"messages":[],"next_cursor":"cur-older"}"#.utf8)
        }
        let preview = try await client.previewCreate(AgentShareCreatePolicy(
            snapshotID: "snap-1", snapshotVersion: "v1", selection: .all,
            includeFuture: false, showTools: false, openAt: .latest, expiresInDays: .threeDays
        ))
        #expect(preview.previewID == "p1")

        hub.on("GET", "\(sessionPath)/share-preview/p1") { req in
            #expect(req.query["cursor"] == "cur-older")
            #expect(req.query["limit"] == "25")
            #expect(req.query["order"] == "desc")
            return Data(#"{"preview_id":"p1","expires_at":"2099-01-01T00:00:00Z","policy_version":1,"selected_count":1,"omitted_count":0,"messages":[],"next_cursor":null}"#.utf8)
        }
        let page = try await client.previewPage(previewID: "p1", cursor: "cur-older")
        #expect(page.nextCursor == nil)

        // Create omits acknowledgement when nil and includes open_at.
        hub.on("POST", "/api/v1/agent-shares") { req in
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["acknowledgement"] == nil)
            #expect(body["open_at"] as? String == "latest")
            return Data("""
            {"share":{"share_id":"sh-1","revision":1,"content_version":1,"selection":{"mode":"all","count":1},"include_future":false,"show_tools":false,"open_at":"latest","created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:00:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"frozen","pause_reason":null,"public_url":"\(Self.validHTTPSURL)"},"public_url":"\(Self.validHTTPSURL)"}
            """.utf8)
        }
        let created = try await client.create(
            AgentShareCreatePolicy(
                snapshotID: "snap-1", snapshotVersion: "v1", selection: .all,
                includeFuture: false, showTools: false, openAt: .latest, expiresInDays: .threeDays
            ),
            acknowledgement: nil,
            clientRequestID: "req-1"
        )
        #expect(created.share.openAt == .latest)
        #expect(created.share.publicURL == Self.validHTTPSURL)

        // POST /api/v1/agent-shares/{share_id}/link issues copyable link for legacy share.
        hub.on("POST", "/api/v1/agent-shares/sh-legacy/link") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            return Data("""
            {"share":{"share_id":"sh-legacy","revision":1,"content_version":1,"selection":{"mode":"all","count":1},"include_future":false,"show_tools":false,"created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:00:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"frozen","pause_reason":null,"public_url":"\(Self.validHTTPSURLB)"},"public_url":"\(Self.validHTTPSURLB)","preserved_previous":true}
            """.utf8)
        }
        let issued = try await client.issueLink(shareID: "sh-legacy")
        #expect(issued.publicURL == Self.validHTTPSURLB)
        #expect(issued.preservedPrevious == true)

        // Older hub missing POST .../link maps to route_not_found so UI stays quiet without an error banner.
        hub.on("POST", "/api/v1/agent-shares/sh-old/link") { _ in
            throw APIError(status: 404, message: "Not Found", fields: ["code": "not_found"], rawBody: Data(#"{"code":"not_found","error":"Not Found","retryable":false}"#.utf8))
        }
        await #expect(throws: AgentShareError(code: "route_not_found", status: 404)) {
            _ = try await client.issueLink(shareID: "sh-old")
        }

        hub.on("DELETE", "/api/v1/agent-shares/sh-1") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["expected_revision"] as? Int == 2)
            return Data(#"{"share_id":"sh-1","revision":3,"status":"revoked"}"#.utf8)
        }
        let revoked = try await client.revoke(shareID: "sh-1", expectedRevision: 2)
        #expect(revoked.revision == 3)
        #expect(revoked.status == .revoked)

        // Structural error codes are preserved; arbitrary upstream error text is discarded.
        hub.on("GET", "/api/v1/agent-shares") { _ in
            throw APIError(status: 403, message: "secret internal detail", fields: ["code": "owner_enrollment_required"])
        }
        await #expect(throws: AgentShareError(code: "owner_enrollment_required", status: 403)) {
            _ = try await client.list()
        }

        // Oversized response (>512 KiB) fails closed with response_limit.
        hub.on("GET", "/api/v1/agent-shares") { _ in
            Data(repeating: 0x20, count: 512 * 1024 + 1)
        }
        await #expect(throws: AgentShareError(code: "response_limit", status: nil)) {
            _ = try await client.list()
        }

        // Scope change fails closed with scope_changed without contacting hub.
        valid.value = false
        await #expect(throws: AgentShareError(code: "scope_changed", status: nil)) {
            _ = try await client.list()
        }
    }

    // MARK: - One-Tap Create Without Preview/Ack & HTTP-Only Transport Warning

    @Test func oneTapCreateWorksWithoutPreviewOrAcknowledgementOnHTTPS() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: true, requiresInsecureTransport: false)
        let createdShare = makeShare(publicURL: Self.validHTTPSURL)
        transport.createResponse = AgentShareCreateResponse(share: createdShare, publicURL: Self.validHTTPSURL)
        transport.listResponse = AgentShareListResponse(shares: [createdShare])
        transport.detailResponse = AgentShareDetailResponse(share: createdShare, canWiden: true, reason: nil)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "m-1", role: "user", text: "First", execution: nil)],
            nextCursor: nil
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.beginCreate()
        #expect(model.stage == .create)
        #expect(model.selection == .all)
        #expect(!model.includeFuture)
        #expect(!model.showTools)
        #expect(model.openAt == .start)
        #expect(model.lifetime == .threeDays)
        #expect(model.selectedCount == 3)
        #expect(!model.requiresTransportAck)
        #expect(model.canSave, "HTTPS create must be immediately enabled with defaults without preview or checkbox")

        // Create immediately in one tap without calling loadPreview().
        await model.save()
        #expect(model.stage == .created)
        #expect(model.publicURL == Self.validHTTPSURL)
        #expect(model.target?.publicURL == Self.validHTTPSURL)
        #expect(model.shares.first?.publicURL == Self.validHTTPSURL)
        #expect(transport.createCalls.count == 1)
        #expect(transport.createCalls.first?.acknowledgement == nil)

        var copied: String?
        #expect(model.copyPublicURL { copied = $0 })
        #expect(copied == Self.validHTTPSURL)

        // Returning to list() and opening edit(shareID:) preserve active public URLs.
        await model.list()
        #expect(model.stage == .list)
        #expect(model.publicURL == Self.validHTTPSURL)
        #expect(model.shares.first?.publicURL == Self.validHTTPSURL)

        await model.edit(shareID: createdShare.shareID)
        #expect(model.stage == .edit)
        #expect(model.publicURL == Self.validHTTPSURL)
        #expect(model.target?.publicURL == Self.validHTTPSURL)

        // Disposing clears transient state.
        model.dispose()
        #expect(model.publicURL == nil)
        #expect(model.preview == nil)
        #expect(model.catalog == nil)
    }

    @Test func transportWarningAppearsOnlyOnHTTPAndGatesCreateAndWideningEditWithoutPreview() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(
            canIncludeFuture: true,
            requiresInsecureTransport: true,
            transportWarning: "HTTP origin warning from hub."
        )
        transport.createResponse = AgentShareCreateResponse(share: makeShare(), publicURL: Self.validHTTPURL)

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.beginCreate()
        #expect(model.requiresTransportAck)
        #expect(model.effectiveTransportWarning == "HTTP origin warning from hub.")
        #expect(!model.canSave, "HTTP origin requires insecure_transport acknowledgement before create")

        // Checking transport ack works directly from the form without needing loadPreview().
        model.setTransportAcknowledged(true)
        #expect(model.transportAcknowledged)
        #expect(model.canSave)

        // Changing policy resets transportAcknowledged so user re-confirms.
        model.setIncludeFuture(true)
        #expect(!model.transportAcknowledged)
        #expect(!model.canSave)

        model.setTransportAcknowledged(true)
        await model.save()
        #expect(model.stage == .created)
        #expect(model.publicURL == Self.validHTTPURL)
        #expect(transport.createCalls.count == 1)
        #expect(transport.createCalls.first?.acknowledgement == AgentShareAcknowledgement(insecureTransport: true))

        // On edit over HTTP: narrowing needs no transport ack; widening requires it from detail metadata.
        let share = makeShare(includeFuture: false, showTools: false, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPURL)
        transport.detailResponse = AgentShareDetailResponse(
            share: share,
            canWiden: true,
            reason: nil,
            requiresInsecureTransportAck: true,
            transportWarning: "HTTP edit warning."
        )
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "e-1", role: "user", text: "Hi", execution: nil)],
            nextCursor: nil
        )
        await model.edit(shareID: share.shareID)
        #expect(!model.requiresTransportAck, "no change yet -> not widening")

        // Narrowing (removing a message) does not require HTTP transport ack.
        model.toggleRemovedMessage("e-1")
        #expect(!model.isWidening)
        #expect(!model.requiresTransportAck)
        #expect(model.canSave)

        // Widening (showTools = true) requires HTTP transport ack directly from detail metadata.
        model.clearRemoved()
        model.setShowTools(true)
        #expect(model.isWidening)
        #expect(model.requiresTransportAck)
        #expect(model.effectiveTransportWarning == "HTTP edit warning.")
        #expect(!model.canSave)
        model.setTransportAcknowledged(true)
        #expect(model.canSave)
    }

    @Test func editFlowAllowsOfflineNarrowingAndWideningWithoutMandatoryPreview() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        let share = makeShare(includeFuture: true, showTools: true, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPSURL)
        transport.detailResponse = AgentShareDetailResponse(share: share, canWiden: false, reason: "authority_unavailable")
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [
                AgentSharePublicMessage(messageID: "e-1", role: "user", text: "Hi", execution: nil),
                AgentSharePublicMessage(messageID: "e-2", role: "assistant", text: "Hello", execution: nil),
            ],
            nextCursor: nil
        )
        transport.updateResponse = AgentShareUpdateResponse(share: makeShare(revision: 2, contentVersion: 2, includeFuture: false, showTools: false, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPSURL))

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.edit(shareID: share.shareID)
        #expect(model.stage == .edit)
        #expect(!model.canWiden)
        #expect(!model.isWidening)

        model.toggleRemovedMessage("e-1")
        model.setShowTools(false)
        model.setIncludeFuture(false)
        #expect(!model.isWidening)
        #expect(model.canSave)

        transport.messagesResponse = AgentShareMessagePage(revision: 2, contentVersion: 2, messages: [
            AgentSharePublicMessage(messageID: "e-2", role: "assistant", text: "Hello", execution: nil),
        ], nextCursor: nil)
        await model.save()
        #expect(transport.updateCalls.count == 1)
        #expect(transport.updateCalls.first?.policy.removeMessageIDs == ["e-1"])
        #expect(transport.updateCalls.first?.acknowledgement == nil)
        #expect(model.target?.publicURL == Self.validHTTPSURL)

        transport.revokeResponse = AgentShareRevokeResponse(shareID: share.shareID, revision: 3, status: .revoked)
        await model.revoke()
        #expect(model.target?.status == .revoked)
        #expect(model.target?.revision == 3)
        #expect(model.target?.publicURL == nil)
        #expect(model.publicURL == nil)
        #expect(model.sealed == nil)
    }

    @Test func failedCreateShowsLostErrorAndDoesNotAutoRetry() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: false)
        transport.createError = AgentShareError(code: "request_failed", status: 500)

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.beginCreate()
        await model.save()

        #expect(transport.createCalls.count == 1)
        #expect(model.stage == .create)
        #expect(model.publicURL == nil)
        #expect(model.errorCode == "lost")
        #expect(model.preview == nil)
    }

    // MARK: - Copyable Existing Links & Legacy Issue Link (#25558)

    @Test func issueLinkRecoversLegacyShareAndHandlesMissingEndpointQuietly() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()

        let activeShare = makeShare(shareID: "active-1", publicURL: Self.validHTTPSURL)
        let legacyShare = makeShare(shareID: "legacy-1", publicURL: nil)
        let revokedWithLeakyURL = makeShare(shareID: "revoked-1", status: .revoked, publicURL: Self.validHTTPSURL)
        transport.listResponse = AgentShareListResponse(shares: [activeShare, legacyShare, revokedWithLeakyURL])

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.list()
        #expect(model.shares.count == 3)
        #expect(model.shares[0].publicURL == Self.validHTTPSURL)
        #expect(model.shares[1].publicURL == nil)
        #expect(model.shares[2].publicURL == nil, "revoked shares must never expose public_url")

        // Copying an active link from the list records copiedShareID.
        var pasted: String?
        #expect(model.copyShareURL(Self.validHTTPSURL, shareID: "active-1") { pasted = $0 })
        #expect(pasted == Self.validHTTPSURL)
        #expect(model.copiedShareID == "active-1")

        // Issuing a copyable link for the legacy share updates both list and edit target.
        let updatedLegacy = makeShare(shareID: "legacy-1", publicURL: Self.validHTTPSURLB)
        transport.issueLinkResponse = AgentShareIssueLinkResponse(share: updatedLegacy, publicURL: Self.validHTTPSURLB, preservedPrevious: true)
        await model.issueLink(shareID: "legacy-1")
        #expect(transport.issueLinkCalls == ["legacy-1"])
        #expect(model.errorCode == nil)
        #expect(model.shares.first(where: { $0.shareID == "legacy-1" })?.publicURL == Self.validHTTPSURLB)
        #expect(model.issuedLinkIDs.contains("legacy-1"))

        // Missing optional /link endpoint on older hub degrades quietly without an error banner.
        transport.issueLinkError = AgentShareError(code: "route_not_found", status: 404)
        await model.issueLink(shareID: "legacy-1")
        #expect(model.errorCode == nil, "missing optional endpoint must not show an error banner")
        #expect(model.linkRecoveryUnavailable)

        // A hub can recover an existing link at its own public address.
        transport.issueLinkError = nil
        let hubLink = "https://hub.example.com/share/\(Self.validToken)"
        transport.issueLinkResponse = AgentShareIssueLinkResponse(
            share: makeShare(shareID: "legacy-1"),
            publicURL: hubLink,
            preservedPrevious: true
        )
        await model.issueLink(shareID: "legacy-1")
        #expect(model.shares.first(where: { $0.shareID == "legacy-1" })?.publicURL == hubLink)
        #expect(model.errorCode == nil)

        transport.issueLinkResponse = AgentShareIssueLinkResponse(
            share: makeShare(shareID: "legacy-1"),
            publicURL: "\(hubLink)?extra=1",
            preservedPrevious: true
        )
        await model.issueLink(shareID: "legacy-1")
        #expect(model.errorCode == "invalid_response")
    }

    // MARK: - Opening Position (`open_at`) Local Memory (#25568)

    @Test func openAtDefaultsToStartRemembersChoiceLocallyAndDoesNotClobberOnOldShareEdit() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let defaults = isolatedDefaults()

        let transport1 = MockSharingTransport()
        transport1.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport1.createResponse = AgentShareCreateResponse(share: makeShare(openAt: .latest, publicURL: Self.validHTTPSURL), publicURL: Self.validHTTPSURL)

        let model1 = AgentSharingModel()
        model1.configure(transport: transport1, now: { clock.now }, openAtDefaults: defaults)
        await model1.beginCreate()
        #expect(model1.openAt == .start)

        model1.setOpenAt(.latest)
        #expect(model1.openAt == .latest)
        #expect(defaults.string(forKey: AgentSharingModel.openAtStorageKey) == "latest")

        await model1.save()
        #expect(transport1.createCalls.first?.policy.openAt == .latest)
        model1.dispose()

        // New sheet instance remembers "latest" as default for new links.
        let transport2 = MockSharingTransport()
        transport2.catalogResponse = makeCatalog(canIncludeFuture: true)
        let oldShare = makeShare(shareID: "old-share", includeFuture: true, openAt: nil, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPSURL)
        transport2.detailResponse = AgentShareDetailResponse(share: oldShare, canWiden: false, reason: "authority_unavailable")
        transport2.messagesResponse = AgentShareMessagePage(revision: 1, contentVersion: 1, messages: [], nextCursor: nil)
        transport2.updateResponse = AgentShareUpdateResponse(share: makeShare(shareID: "old-share", revision: 2, contentVersion: 1, includeFuture: false, openAt: nil, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPSURL))

        let model2 = AgentSharingModel()
        model2.configure(transport: transport2, now: { clock.now }, openAtDefaults: defaults)
        await model2.beginCreate()
        #expect(model2.openAt == .latest)

        // Opening an older share without open_at shows .start without overwriting remembered "latest".
        await model2.edit(shareID: "old-share")
        #expect(model2.openAt == .start)
        #expect(defaults.string(forKey: AgentSharingModel.openAtStorageKey) == "latest")

        // Editing an unrelated field on that older share preserves remembered "latest" and omits open_at from PATCH.
        model2.setIncludeFuture(false)
        transport2.messagesResponse = AgentShareMessagePage(revision: 2, contentVersion: 1, messages: [], nextCursor: nil)
        await model2.save()
        #expect(transport2.updateCalls.last?.policy.openAt == nil)
        #expect(defaults.string(forKey: AgentSharingModel.openAtStorageKey) == "latest")

        // Explicitly changing open_at on edit is non-widening (allowed even when canWiden == false).
        model2.setOpenAt(.latest)
        #expect(!model2.isWidening)
        #expect(model2.canSave)
        transport2.updateResponse = AgentShareUpdateResponse(share: makeShare(shareID: "old-share", revision: 3, contentVersion: 1, includeFuture: false, openAt: .latest, expiresAt: "2026-12-10T12:00:00Z", publicURL: Self.validHTTPSURL))
        transport2.messagesResponse = AgentShareMessagePage(revision: 3, contentVersion: 1, messages: [], nextCursor: nil)
        await model2.save()
        #expect(transport2.updateCalls.last?.policy.openAt == .latest)
        #expect(transport2.updateCalls.last?.policy.expectedContentVersion == nil)
    }

    // MARK: - Safe Markdown Link Filtering & Sanitization

    @Test func markdownSafeLinkFilteringAndSanitization() throws {
        // Allowed http/https links.
        #expect(AgentSharingMarkdown.isSafeLink(try #require(URL(string: "https://example.com/docs"))))
        #expect(AgentSharingMarkdown.isSafeLink(try #require(URL(string: "http://example.com/path?a=1#frag"))))
        #expect(AgentSharingMarkdown.isSafeLink("https://example.com/wiki/Foo_(bar)"))

        // Disallowed schemes, credentials, and relative paths.
        for unsafe in [
            "javascript:alert(1)",
            "JAVASCRIPT:alert(1)",
            "data:text/html,<script>alert(1)</script>",
            "file:///etc/passwd",
            "persona://session/m1/s1",
            "mailto:user@example.com",
            "tel:+15551234567",
            "https://user:pass@example.com/secret",
            "/relative/path",
            "https://",
            "",
        ] {
            #expect(!AgentSharingMarkdown.isSafeLink(unsafe), "must reject unsafe URL \(unsafe)")
        }

        // Sanitizer preserves http/https links, strips unsafe links to plain labels, drops unsafe refs & images,
        // and leaves code spans and fenced code blocks untouched.
        let raw = """
        See [Docs](https://example.com/docs) and <https://example.com/auto>.
        Never [Click](javascript:alert(1)), [Open](persona://session/m/s), [Mail](mailto:a@example.com), or [Rel](/etc/passwd).
        Autolinks: <javascript:alert(1)> and <persona://open/file> and <user@example.com>.
        Image: ![Architecture](https://evil.example/track.png) and ![](https://evil.example/pixel.gif).
        Inline code: `[keep](javascript:alert(1))`

        [bad]: javascript:alert(1)
        [good]: https://example.com/ref

        ```swift
        let s = "[code](javascript:alert(1)) ![img](https://evil.example/a.png)"
        ```
        """
        let sanitized = AgentSharingMarkdown.sanitize(raw)
        #expect(sanitized.contains("[Docs](https://example.com/docs)"))
        #expect(sanitized.contains("<https://example.com/auto>"))
        #expect(!sanitized.contains("[Click](javascript:alert(1))"))
        #expect(sanitized.contains("Never Click, Open, Mail, or Rel."))
        #expect(!sanitized.contains("<javascript:alert(1)>"))
        #expect(!sanitized.contains("<persona://open/file>"))
        #expect(!sanitized.contains("<user@example.com>"))
        #expect(!sanitized.contains("![Architecture]"))
        #expect(sanitized.contains("Image: [Architecture] and ."))
        #expect(!sanitized.contains("[bad]: javascript:alert(1)"))
        #expect(sanitized.contains("[good]: https://example.com/ref"))
        #expect(sanitized.contains("`[keep](javascript:alert(1))`"))
        #expect(sanitized.contains("let s = \"[code](javascript:alert(1)) ![img](https://evil.example/a.png)\""))

        // Compact snippet strips block fences and markdown tokens for the one-screen summary.
        let snippet = AgentSharingMarkdown.compactSnippet("""
        ## Heading
        - **Bold** item with [a link](https://example.com) and `inline`
        ```bash
        echo hidden
        ```
        """)
        #expect(snippet == "Heading Bold item with a link and inline")

        // Compact excerpt strips block prefixes so line-1 headings don't turn line-2 paragraphs into headings,
        // while keeping inline formatting intact.
        let excerpt = AgentSharingMarkdown.compactExcerpt("### Caching Review\n\nEverything looks solid for `example.com` with **94%** hit ratio.")
        #expect(excerpt == "Caching Review Everything looks solid for `example.com` with **94%** hit ratio.")
        #expect(!excerpt.hasPrefix("#"))
    }

    // MARK: - Plain-Language Ownership Guidance Across en / zh-Hans / ja

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func plainLanguageOwnershipGuidanceIsDistinctAndActionableInAllLocales(_ localeID: String) throws {
        func text(_ resource: LocalizedStringResource) -> String {
            var localized = resource
            localized.locale = Locale(identifier: localeID)
            return String(localized: localized)
        }

        let unbound = try #require(AgentSharingGuidance.forCode("ownership_unbound"))
        let enroll = try #require(AgentSharingGuidance.forCode("owner_enrollment_required"))
        #expect(AgentSharingGuidance.forCode("not_owner") == nil)

        let unboundTitle = text(unbound.title)
        let unboundWhy = text(unbound.why)
        let unboundNext = text(unbound.nextStep)
        let enrollTitle = text(enroll.title)
        let enrollNext = text(enroll.nextStep)
        let notOwner = text(AgentSharingGuidance.errorResource(for: "not_owner"))
        let unboundFlat = text(AgentSharingGuidance.errorResource(for: "ownership_unbound"))
        let enrollFlat = text(AgentSharingGuidance.errorResource(for: "owner_enrollment_required"))

        #expect(unboundTitle != enrollTitle)
        #expect(unboundFlat != enrollFlat)
        #expect(unboundFlat != notOwner)
        #expect(enrollFlat != notOwner)

        switch localeID {
        case "en":
            #expect(unboundWhy.contains("more than one person"))
            #expect(unboundNext.contains("Server admin › Sharing"))
            #expect(enrollNext.contains("Server admin › Devices"))
            #expect(notOwner.contains("belongs to"))
            for rendered in [unboundTitle, unboundWhy, unboundNext, enrollTitle, enrollNext, notOwner, unboundFlat, enrollFlat] {
                #expect(!rendered.localizedCaseInsensitiveContains("enrolled"))
                #expect(!rendered.localizedCaseInsensitiveContains("verified owner"))
                #expect(!rendered.localizedCaseInsensitiveContains("primary hub"))
                #expect(!rendered.localizedCaseInsensitiveContains("trusted administrator"))
            }
        case "zh-Hans":
            #expect(unboundWhy.contains("多人"))
            #expect(unboundNext.contains("服务器管理 › 会话分享") || unboundNext.contains("会话分享"))
            #expect(enrollNext.contains("设备"))
            #expect(notOwner.contains("所属") || notOwner.contains("归属") || notOwner.contains("创建") || notOwner.contains("本人"))
        case "ja":
            #expect(unboundWhy.contains("複数"))
            #expect(unboundNext.contains("サーバー管理 › 会話共有") || unboundNext.contains("会話共有") || unboundNext.contains("共有"))
            #expect(enrollNext.contains("デバイス"))
            #expect(notOwner.contains("本人") || notOwner.contains("所有者") || notOwner.contains("持ち主"))
        default:
            Issue.record("Unexpected locale \(localeID)")
        }

        for code in ["source_unsupported", "source_incomplete", "source_limit", "authority_unavailable",
                     "manager_unsupported", "public_origin_unavailable", "revision_conflict", "preview_changed",
                     "snapshot_changed", "scope_changed", "creation_already_committed", "idempotency_conflict"] {
            let rendered = text(AgentSharingGuidance.errorResource(for: code))
            #expect(!rendered.isEmpty)
            #expect(!rendered.contains(code), "\(localeID): \(code) leaked raw code into '\(rendered)'")
        }
        let lostText = text(AgentSharingGuidance.errorResource(for: "lost"))
        #expect(!lostText.isEmpty && !lostText.contains("creation_uncertain"))
    }

    // MARK: - Agent Menu Entry Point

    @Test func shareMenuItemIsOfferedOnlyForAgentSessionsAndRespectsTopLimit() throws {
        let json = #"{"machine_id":"m","session_id":"s","title":"Example","cwd":"/work","status":"idle","state":"idle"}"#
        var agent = try JSON.decoder.decode(Session.self, from: Data(json.utf8))
        let facts = AgentActionFacts(session: agent, canShare: true)
        #expect(facts.items.contains { $0.id == .share })
        #expect(facts.layout.topLevelCount <= AgentActionLayout.topLimit)
        #expect(facts.layout.more.first?.id == .share)

        agent.assistant = true
        let assistantFacts = AgentActionFacts(session: agent, canShare: true)
        #expect(!assistantFacts.items.contains { $0.id == .share })
    }

    @Test func editWideningEnforcesThirtyDayCapAndPrependsOlderPreviewPages() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        let share = makeShare(includeFuture: false, showTools: false, expiresAt: "2026-12-09T12:00:00Z")
        transport.detailResponse = AgentShareDetailResponse(share: share, canWiden: true, reason: nil)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "e-1", role: "user", text: "Hello", execution: nil)],
            nextCursor: nil
        )
        // Newest-first (order=desc) preview: first page is newest batch, second page is older batch prepended above.
        let newestBatch = AgentSharePreview(
            previewID: "prev-widen", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "Newest", execution: nil)],
            nextCursor: "cur-older", requiresInsecureTransportAck: false, transportWarning: nil
        )
        let olderBatch = AgentSharePreview(
            previewID: "prev-widen", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "p-1", role: "user", text: "Older", execution: nil)],
            nextCursor: nil, requiresInsecureTransportAck: false, transportWarning: nil
        )
        transport.previewResponse = newestBatch
        transport.previewPageResponse = olderBatch

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.edit(shareID: share.shareID)
        model.setShowTools(true)
        #expect(model.isWidening)
        #expect(model.canSave, "HTTPS widening no longer forces preview before saving")

        // Extending past created_at + 30 days (2027-01-06 > 2027-01-05) yields nil policy.
        model.setExpiresAt("2027-01-06T12:00:00Z")
        #expect(model.currentPolicy == nil)
        #expect(!model.canRequestPreview)
        #expect(!model.canSave)

        // Valid extension within 30 days succeeds and allows optional newest-first preview.
        model.setExpiresAt("2026-12-20T12:00:00Z")
        #expect(model.canRequestPreview)
        #expect(model.canSave)

        await model.loadPreview()
        #expect(model.preview?.messages.map(\.messageID) == ["p-2"])
        #expect(model.preview?.nextCursor == "cur-older")

        await model.morePreview()
        #expect(model.preview?.messages.map(\.messageID) == ["p-1", "p-2"], "older page must prepend above newer page")
        #expect(model.preview?.nextCursor == nil)

        // Denied catalog surfaces ownership_unbound cleanly.
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, messages: []
        )
        await model.beginCreate()
        #expect(model.catalog?.canShare == false)
        #expect(model.catalog?.reason == "ownership_unbound")
        #expect(model.currentPolicy == nil)
        #expect(!model.canSave)
    }

    // MARK: - Simplified Multi-Member Candidate Ownership Claim

    @Test func decodesCanClaimAndOwnershipClaimResultDTOs() throws {
        let candidateJSON = #"{"can_share":false,"reason":"ownership_unbound","can_include_future":false,"can_claim":true,"claim_kind":"candidate","messages":[]}"#
        let candidateCatalog = try JSON.decoder.decode(AgentShareCatalog.self, from: Data(candidateJSON.utf8))
        #expect(!candidateCatalog.canShare)
        #expect(candidateCatalog.reason == "ownership_unbound")
        #expect(candidateCatalog.canClaim)
        #expect(candidateCatalog.claimKind == "candidate")

        let nonCandidateJSON = #"{"can_share":false,"reason":"ownership_unbound","can_include_future":false,"messages":[]}"#
        let nonCandidateCatalog = try JSON.decoder.decode(AgentShareCatalog.self, from: Data(nonCandidateJSON.utf8))
        #expect(!nonCandidateCatalog.canClaim)
        #expect(nonCandidateCatalog.claimKind == nil)

        let resultJSON = #"{"owner_subject":"sub-1","owner_revision":1,"incarnation":"inc-1","audit_id":"aud-1"}"#
        let result = try JSON.decoder.decode(AgentShareOwnershipClaimResult.self, from: Data(resultJSON.utf8))
        #expect(result.ownerSubject == "sub-1")
        #expect(result.ownerRevision == 1)
        #expect(result.incarnation == "inc-1")
        #expect(result.auditID == "aud-1")
    }

    @Test func httpClientPostsSimplifiedOwnershipClaimConfirmAndBlocksAssistantSessions() async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let valid = LockedFlag(true)
        let client = HTTPAgentSharingClient(
            api: hub.client,
            manager: "mgr-1",
            machineID: "mac/1",
            sessionID: "sess 1",
            scopeValid: { valid.value }
        )

        let sessionPath = "/api/v1/sessions/mac%2F1/sess%201"
        hub.on("POST", "\(sessionPath)/ownership-claim") { req in
            #expect(req.headers["X-Persona-Manager"] == "mgr-1")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["confirmed"] as? Bool == true)
            #expect(body["verification_id"] == nil)
            #expect(body["verification_version"] == nil)
            #expect(body["owner_subject"] == nil)
            return Data(#"{"owner_subject":"sub-1","owner_revision":1,"incarnation":"inc-1","audit_id":"aud-1"}"#.utf8)
        }
        let confirmed = try await client.claimConfirm()
        #expect(confirmed.ownerRevision == 1)
        #expect(confirmed.auditID == "aud-1")

        // Assistant conversations never hit ownership-claim endpoints.
        let assistantHub = FakeHub(url: "https://hub.example.com")
        let assistantRequests = LockedFlag(false)
        assistantHub.on("POST", "\(sessionPath)/ownership-claim") { _ in
            assistantRequests.value = true
            return Data()
        }
        let assistantClient = HTTPAgentSharingClient(
            api: assistantHub.client,
            manager: "mgr-1",
            machineID: "mac/1",
            sessionID: "sess 1",
            isAssistant: true,
            scopeValid: { true }
        )
        await #expect(throws: AgentShareError(code: "source_unsupported", status: nil)) {
            _ = try await assistantClient.claimConfirm()
        }
        #expect(!assistantRequests.value)
    }

    @Test(arguments: [AgentShareTargetKind.agent, AgentShareTargetKind.assistant])
    func sharedHTTPSharingClientsRouteAllEndpointsAndPayloadsConsistently(kind: AgentShareTargetKind) async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let scope = LockedFlag(true)
        let machineID = "mac/1"
        let sessionID = "sess 1"
        let convPath = kind == .agent
            ? "/api/v1/sessions/mac%2F1/sess%201"
            : "/api/v1/assistant-shares/conversations/mac%2F1/sess%201"
        let sharesBase = kind == .agent ? "/api/v1/agent-shares" : "/api/v1/assistant-shares"
        let share = makeShare(shareID: "sh/1", revision: 2)
        let catalog = makeCatalog(canIncludeFuture: true)
        let preview = makePreview(requiresInsecureTransport: false)

        hub.on("GET", "\(convPath)/share-catalog") { req in
            #expect(req.headers[APIClient.managerHeader] == "mgr-1")
            #expect(req.query["snapshot_id"] == "snap-1")
            #expect(req.query["cursor"] == "cur-1")
            #expect(req.query["limit"] == "25")
            return try JSON.encoder.encode(catalog)
        }
        hub.on("POST", "\(convPath)/share-preview") { req in
            #expect(req.query["limit"] == "25")
            #expect(req.query["order"] == "desc")
            let body = try JSON.decoder.decode([String: JSONValue].self, from: #require(req.body))
            let op = body["operation"]?.string
            #expect(op == "create" || op == "update")
            if op == "update" {
                #expect(body["share_id"] == .string("sh/1"))
                #expect(body["expected_revision"] == .number(2))
            }
            return try JSON.encoder.encode(preview)
        }
        hub.on("GET", "\(convPath)/share-preview/pv%2F1") { req in
            #expect(req.query["cursor"] == "p-cur")
            #expect(req.query["order"] == "desc")
            return try JSON.encoder.encode(preview)
        }
        hub.on("POST", sharesBase) { req in
            let body = try JSON.decoder.decode([String: JSONValue].self, from: #require(req.body))
            #expect(body["client_request_id"] == .string("req-1"))
            #expect(body["machine"] == .string(machineID))
            #expect(body["session_id"] == .string(sessionID))
            return try JSON.encoder.encode(AgentShareCreateResponse(share: share, publicURL: Self.validHTTPSURL))
        }
        hub.on("GET", sharesBase) { req in
            #expect(req.query["machine"] == machineID)
            #expect(req.query["session_id"] == sessionID)
            return try JSON.encoder.encode(AgentShareListResponse(shares: [share]))
        }
        hub.on("GET", "\(sharesBase)/sh%2F1") { _ in
            try JSON.encoder.encode(AgentShareDetailResponse(
                share: share, canWiden: true, reason: nil, requiresInsecureTransportAck: false, transportWarning: nil
            ))
        }
        hub.on("GET", "\(sharesBase)/sh%2F1/messages") { req in
            #expect(req.query["cursor"] == "m-cur")
            #expect(req.query["limit"] == "25")
            return try JSON.encoder.encode(AgentShareMessagePage(revision: 2, contentVersion: 1, messages: [], nextCursor: nil))
        }
        hub.on("PATCH", "\(sharesBase)/sh%2F1") { req in
            let body = try JSON.decoder.decode([String: JSONValue].self, from: #require(req.body))
            #expect(body["expected_revision"] == .number(2))
            #expect(body["show_tools"] == .bool(true))
            return try JSON.encoder.encode(AgentShareUpdateResponse(share: share))
        }
        hub.on("POST", "\(sharesBase)/sh%2F1/link") { req in
            #expect(req.body == Data("{}".utf8))
            return try JSON.encoder.encode(AgentShareIssueLinkResponse(share: share, publicURL: Self.validHTTPSURL, preservedPrevious: true))
        }
        hub.on("DELETE", "\(sharesBase)/sh%2F1") { req in
            let body = try JSON.decoder.decode([String: JSONValue].self, from: #require(req.body))
            #expect(body["expected_revision"] == .number(2))
            return try JSON.encoder.encode(AgentShareRevokeResponse(shareID: "sh/1", revision: 3, status: .revoked))
        }

        let client: any AgentSharingTransport = switch kind {
        case .agent:
            HTTPAgentSharingClient(api: hub.client, manager: "mgr-1", machineID: machineID, sessionID: sessionID, scopeValid: { scope.value })
        case .assistant:
            HTTPAssistantSharingClient(api: hub.client, manager: "mgr-1", machineID: machineID, sessionID: sessionID, scopeValid: { scope.value })
        }

        #expect(client.isScopeValid())
        scope.value = false
        #expect(!client.isScopeValid())
        scope.value = true

        let createPolicy = AgentShareCreatePolicy(
            snapshotID: "snap-1",
            snapshotVersion: "v1",
            selection: .all,
            includeFuture: false,
            showTools: true,
            openAt: .start,
            expiresInDays: .sevenDays
        )
        let updatePolicy = AgentShareUpdatePolicy(expectedRevision: 2, showTools: true)

        #expect(try await client.catalog(snapshotID: "snap-1", cursor: "cur-1") == catalog)
        #expect(try await client.previewCreate(createPolicy) == preview)
        #expect(try await client.previewUpdate(updatePolicy, shareID: "sh/1") == preview)
        #expect(try await client.previewPage(previewID: "pv/1", cursor: "p-cur") == preview)
        #expect(try await client.create(createPolicy, acknowledgement: nil, clientRequestID: "req-1").share == share)
        #expect(try await client.list().shares == [share])
        #expect(try await client.get(shareID: "sh/1").share == share)
        #expect(try await client.messages(shareID: "sh/1", cursor: "m-cur").revision == 2)
        #expect(try await client.update(shareID: "sh/1", policy: updatePolicy, acknowledgement: nil).share == share)
        #expect(try await client.issueLink(shareID: "sh/1").preservedPrevious == true)
        #expect(try await client.revoke(shareID: "sh/1", expectedRevision: 2).status == .revoked)

        if kind == .assistant {
            await #expect(throws: AgentShareError(code: "source_unsupported", status: nil)) {
                _ = try await client.claimConfirm()
            }
        }
    }

    @Test func candidateConfirmsOwnershipInOneButtonAndProceedsToCreateShare() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, claimKind: "candidate", messages: []
        )
        transport.claimConfirmResponse = AgentShareOwnershipClaimResult(
            ownerSubject: "sub-a", ownerRevision: 1, incarnation: "inc-1", auditID: "aud-1"
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())

        await model.beginCreate()
        #expect(model.stage == .create)
        #expect(model.ownershipExtensionSlot == .candidateClaim)
        #expect(model.isClaimingCandidate)
        #expect(model.canConfirmClaim)
        #expect(model.currentPolicy == nil)
        #expect(!model.canSave)

        // Single-tap confirm transitions directly into share creation.
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        await model.confirmClaim()

        #expect(transport.claimConfirmCount == 1)
        #expect(model.errorCode == nil)
        #expect(model.ownershipExtensionSlot == .none)
        #expect(!model.isClaimingCandidate)
        #expect(model.catalog?.canShare == true)
        #expect(model.canSave)
    }

    @Test func nonCandidateAndUnenrolledKeepAdminGuidanceWithoutClaiming() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: false, messages: []
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()

        #expect(model.ownershipExtensionSlot == .none)
        #expect(!model.isClaimingCandidate)
        #expect(!model.canConfirmClaim)
        #expect(AgentSharingGuidance.forCode(model.catalog?.reason)?.code == .ownershipUnbound)

        await model.confirmClaim()
        #expect(transport.claimConfirmCount == 0)

        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "owner_enrollment_required", canIncludeFuture: false, canClaim: true, messages: []
        )
        await model.refreshCatalog()
        #expect(model.ownershipExtensionSlot == .none)
        #expect(!model.isClaimingCandidate)
        #expect(AgentSharingGuidance.forCode(model.catalog?.reason)?.code == .ownerEnrollmentRequired)
        await model.confirmClaim()
        #expect(transport.claimConfirmCount == 0)
    }

    @Test func assistantConversationNeverEntersCandidateClaimFlow() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, messages: []
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()

        #expect(model.ownershipExtensionSlot == .none)
        #expect(!model.isClaimingCandidate)

        await model.confirmClaim()
        #expect(model.errorCode == "source_unsupported")
        #expect(transport.claimConfirmCount == 0)
    }

    @Test func claimErrorsSurfaceCleanlyAndSupportRecovery() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, claimKind: "candidate", messages: []
        )
        transport.claimConfirmResponse = AgentShareOwnershipClaimResult(
            ownerSubject: "sub-a", ownerRevision: 1, incarnation: "inc-1", auditID: "aud-1"
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()

        // 1. source_changed
        transport.claimConfirmError = AgentShareError(code: "source_changed", status: 409)
        await model.confirmClaim()
        #expect(model.errorCode == "source_changed")
        #expect(model.ownershipExtensionSlot == .candidateClaim)

        // 2. ownership_conflict -> refresh transitions to current owner state.
        transport.claimConfirmError = AgentShareError(code: "ownership_conflict", status: 409)
        await model.confirmClaim()
        #expect(model.errorCode == "ownership_conflict")

        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "not_owner", canIncludeFuture: false, canClaim: false, messages: []
        )
        await model.refreshCatalog()
        #expect(model.errorCode == nil)
        #expect(model.catalog?.reason == "not_owner")
        #expect(model.ownershipExtensionSlot == .none)

        // 3. member_hub
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, claimKind: "candidate", messages: []
        )
        await model.refreshCatalog()
        transport.claimConfirmError = AgentShareError(code: "member_hub", status: 409)
        await model.confirmClaim()
        #expect(model.errorCode == "member_hub")

        // 4. Recovery succeeds and loads shareable catalog.
        transport.claimConfirmError = nil
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        await model.confirmClaim()
        #expect(model.errorCode == nil)
        #expect(model.catalog?.canShare == true)
        #expect(model.ownershipExtensionSlot == .none)

        // 5. scope_changed during claim fails closed.
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "ownership_unbound", canIncludeFuture: false, canClaim: true, claimKind: "candidate", messages: []
        )
        await model.refreshCatalog()
        transport.scopeValid = false
        await model.confirmClaim()
        #expect(model.errorCode == "scope_changed")
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func mapsNewerFailureCodesClaimErrorsAndRecoverableCopyInAllLocales(_ localeID: String) {
        func localized(_ resource: LocalizedStringResource) -> String {
            var copy = resource
            copy.locale = Locale(identifier: localeID)
            return String(localized: copy)
        }
        func text(_ code: String) -> String {
            localized(AgentSharingGuidance.errorResource(for: code))
        }

        let unsupported = text("source_unsupported")
        let incomplete = text("source_incomplete")
        let outdated = text("node_outdated")
        let offline = text("machine_offline")
        let mesh = text("mesh_machine_unsupported")
        let sourceChanged = text("source_changed")
        let conflict = text("ownership_conflict")
        let memberHub = text("member_hub")
        let genericFailure = text("failure")
        let notFound = text("not_found")

        #expect(unsupported == incomplete)
        #expect(notFound == genericFailure, "not_found must not reveal session existence")
        #expect(Set([unsupported, outdated, offline, mesh, sourceChanged, conflict, memberHub, genericFailure]).count == 8)

        let createdHelp = localized("Copy this link now or anytime later until it expires or you stop sharing. [Agent Sharing]")
        let legacyGetLink = localized("Get copyable link [Agent Sharing]")
        let openAtStart = localized("Beginning [Agent Sharing]")
        let openAtLatest = localized("Latest message [Agent Sharing]")
        let unsupportedContentOmission = localized(AgentSharingGuidance.omissionResource(for: "unsupported_content"))

        switch localeID {
        case "en":
            #expect(unsupported == "This kind of conversation can't be shared.")
            #expect(outdated == "Sharing this conversation needs a newer version of Persona on that computer.")
            #expect(offline == "The computer this conversation is on is offline. You can still take messages off or stop sharing.")
            #expect(mesh == "Sharing isn't available yet for computers connected through another Persona server.")
            #expect(sourceChanged == "The conversation changed while claiming ownership. Try again.")
            #expect(conflict == "Someone else already shared this conversation as theirs. Check again to continue.")
            #expect(memberHub == "This Persona server is linked to another server. Open this conversation on that Persona server to share it.")
            #expect(createdHelp.contains("anytime later"))
            #expect(createdHelp.contains("stop sharing"))
            #expect(legacyGetLink == "Get copyable link")
            #expect(openAtStart == "Beginning")
            #expect(openAtLatest == "Latest message")
            #expect(unsupportedContentOmission.contains("Unsupported item types"))
        case "zh-Hans":
            #expect(unsupported == "这类会话不支持分享。")
            #expect(outdated == "分享这段对话需要那台电脑上安装更新版本的 Persona。")
            #expect(offline == "这段对话所在的电脑当前离线。你仍然可以移出消息或停止分享。")
            #expect(mesh == "通过其他 Persona 服务器连接的电脑暂不支持分享。")
            #expect(sourceChanged == "认领期间会话已发生变化，请重试。")
            #expect(conflict == "已有其他人将这段对话作为自己的对话分享。请重新检查后再继续。")
            #expect(memberHub == "这台 Persona 服务器已关联到另一台服务器，请到那台 Persona 服务器打开这段对话进行分享。")
            #expect(createdHelp.contains("之后随时"))
            #expect(createdHelp.contains("停止分享"))
            #expect(legacyGetLink == "获取可复制链接")
            #expect(openAtStart == "对话开头")
            #expect(openAtLatest == "最新消息")
            #expect(unsupportedContentOmission.contains("暂不支持的记录类型"))
        case "ja":
            #expect(unsupported == "この種類の会話は共有できません。")
            #expect(outdated == "この会話を共有するには、そのコンピュータ上のPersonaをアップデートする必要があります。")
            #expect(offline == "この会話があるコンピュータはオフラインです。メッセージの削除や共有の停止は引き続き行えます。")
            #expect(mesh == "別の Persona サーバー経由で接続されたコンピューターはまだ共有に対応していません。")
            #expect(sourceChanged == "帰属処理中に会話が変更されました。もう一度お試しください。")
            #expect(conflict == "他の人がすでにこの会話を自分の会話として共有しています。再確認して続行してください。")
            #expect(memberHub == "この Persona サーバーは別のサーバーに接続されています。共有するにはその Persona サーバーでこの会話を開いてください。")
            #expect(createdHelp.contains("今すぐでも後でも"))
            #expect(createdHelp.contains("共有を停止"))
            #expect(legacyGetLink == "コピー用リンクを取得")
            #expect(openAtStart == "会話の先頭")
            #expect(openAtLatest == "最新のメッセージから")
            #expect(unsupportedContentOmission.contains("未対応の記録形式"))
        default:
            Issue.record("Unexpected locale \(localeID)")
        }

        for code in ["source_unsupported", "source_incomplete", "node_outdated", "machine_offline",
                     "mesh_machine_unsupported", "source_changed", "ownership_conflict", "member_hub"] {
            #expect(!text(code).contains(code))
        }
    }

    @Test func createPreservesDeterministicPreCommitFailureCodes() async {
        let codes = [
            "source_unsupported", "source_incomplete", "source_limit",
            "node_outdated", "machine_offline", "mesh_machine_unsupported",
            "manager_unsupported", "insecure_transport_ack_required",
        ]
        for code in codes {
            let clock = FixedClock("2026-12-06T12:00:00Z")
            let transport = MockSharingTransport()
            transport.catalogResponse = makeCatalog(canIncludeFuture: false)
            transport.createError = AgentShareError(code: code, status: code == "machine_offline" ? 503 : 409)

            let model = AgentSharingModel()
            model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
            await model.beginCreate()
            await model.save()

            #expect(model.errorCode == code, "create() should preserve \(code) instead of turning it into lost")
            #expect(model.stage == .create)
            #expect(model.publicURL == nil)
        }
    }

    // MARK: - Assistant Conversation Sharing (#24835)

    @Test func assistantWorkDetailsDefaultOffAndCanBeRemovedFromAnExistingLink() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport.previewResponse = makePreview(requiresInsecureTransport: false)
        transport.detailResponse = AgentShareDetailResponse(
            share: makeShare(includeFuture: false, showTools: true),
            canWiden: false,
            reason: nil
        )
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1,
            contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "s-1", role: "user", text: "Hello", execution: nil)],
            nextCursor: nil
        )

        let model = AgentSharingModel()
        model.configure(transport: transport, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()
        #expect(!model.showTools)
        model.setShowTools(true)
        guard case .create(let createPolicy)? = model.currentPolicy else {
            Issue.record("Expected create policy")
            return
        }
        #expect(createPolicy.showTools)

        await model.edit(shareID: "share-1")
        #expect(model.showTools)
        #expect(model.currentPolicy == nil)
        model.setShowTools(false)
        guard case .update(let updatePolicy)? = model.currentPolicy else {
            Issue.record("Expected update policy")
            return
        }
        #expect(updatePolicy.showTools == false && !model.isWidening)
        let updated = makeShare(revision: 2, contentVersion: 2, showTools: false)
        transport.updateResponse = AgentShareUpdateResponse(share: updated)
        transport.messagesResponse = AgentShareMessagePage(revision: 2, contentVersion: 2, messages: [], nextCursor: nil)
        await model.save()
        #expect(transport.updateCalls.last?.policy.showTools == false)
        #expect(!model.showTools && model.target?.showTools == false)

        model.setShowTools(true)
        #expect(model.currentPolicy == nil, "Turning on work details needs widening permission")
    }

    @Test func assistantCreatePreservesAssistantFailureCodes() async {
        let codes = [
            "manager_owner_unbound", "empty_after_filter",
            "conversation_cleared", "conversation_archived", "hub_outdated",
        ]
        for code in codes {
            let clock = FixedClock("2026-12-06T12:00:00Z")
            let transport = MockSharingTransport()
            transport.catalogResponse = makeCatalog(canIncludeFuture: false)
            transport.createError = AgentShareError(code: code, status: code == "hub_outdated" ? 404 : 409)

            let model = AgentSharingModel()
            model.configure(transport: transport, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
            await model.beginCreate()
            await model.save()

            #expect(model.errorCode == code, "create() should preserve \(code) instead of turning it into lost")
            #expect(model.stage == .create)
            #expect(model.publicURL == nil)
        }
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func mapsAssistantFailureCodesGuidanceAndOmissionsInAllLocales(_ localeID: String) throws {
        func localized(_ resource: LocalizedStringResource) -> String {
            var copy = resource
            copy.locale = Locale(identifier: localeID)
            return String(localized: copy)
        }
        func errorText(_ code: String) -> String {
            localized(AgentSharingGuidance.errorResource(for: code))
        }
        func omissionText(_ code: String) -> String {
            localized(AgentSharingGuidance.omissionResource(for: code))
        }

        let unbound = try #require(AgentSharingGuidance.forCode("manager_owner_unbound"))
        let outdated = try #require(AgentSharingGuidance.forCode("hub_outdated"))
        #expect(localized(unbound.title) != localized(outdated.title))
        #expect(!localized(unbound.why).isEmpty && !localized(unbound.nextStep).isEmpty)
        #expect(!localized(outdated.why).isEmpty && !localized(outdated.nextStep).isEmpty)

        let emptyErr = errorText("empty_after_filter")
        let managerUnboundErr = errorText("manager_owner_unbound")
        let clearedErr = errorText("conversation_cleared")
        let archivedErr = errorText("conversation_archived")
        let hubOutdatedErr = errorText("hub_outdated")
        let unsupportedErr = errorText("source_unsupported")
        let genericFailure = errorText("failure")
        #expect(Set([emptyErr, managerUnboundErr, clearedErr, archivedErr, hubOutdatedErr, unsupportedErr, genericFailure]).count == 7)

        switch localeID {
        case "en":
            #expect(emptyErr.localizedCaseInsensitiveContains("nothing here can be shared"))
            #expect(managerUnboundErr.contains("Server admin › Sharing"))
            #expect(localized(unbound.nextStep).contains("Server admin › Sharing"))
            #expect(clearedErr.contains("/clear"))
            #expect(archivedErr.contains("archived"))
            #expect(unsupportedErr == "This kind of conversation can't be shared.")
            #expect(hubOutdatedErr.localizedCaseInsensitiveContains("Persona server") && hubOutdatedErr.localizedCaseInsensitiveContains("update"))
        case "zh-Hans":
            #expect(emptyErr.contains("可分享") || emptyErr.contains("分享"))
            #expect(managerUnboundErr.contains("分享") || managerUnboundErr.contains("服务器管理"))
            #expect(localized(unbound.nextStep).contains("分享") || localized(unbound.nextStep).contains("服务器管理"))
            #expect(clearedErr.contains("/clear"))
            #expect(archivedErr.contains("归档"))
            #expect(unsupportedErr == "这类会话不支持分享。")
            #expect(hubOutdatedErr.contains("Persona 服务器"))
            #expect(hubOutdatedErr.contains("更新"))
        case "ja":
            #expect(emptyErr.contains("共有"))
            #expect(managerUnboundErr.contains("共有") || managerUnboundErr.contains("サーバー管理"))
            #expect(localized(unbound.nextStep).contains("共有") || localized(unbound.nextStep).contains("サーバー管理"))
            #expect(clearedErr.contains("/clear"))
            #expect(archivedErr.contains("アーカイブ"))
            #expect(unsupportedErr == "この種類の会話は共有できません。")
            #expect(hubOutdatedErr.contains("Persona サーバー") && hubOutdatedErr.contains("更新"))
        default:
            Issue.record("Unexpected locale \(localeID)")
        }

        // All 15 agent + assistant omission categories (including unsupported_content) map to distinct localized copy.
        let otherText = omissionText("some_unknown_future_category")
        let allOmissions = [
            "unknown_provenance", "unfinished_turn", "unassociated_execution",
            "component_incomplete", "component_limit", "unsupported_content",
            "context_snapshot", "forwarded_content", "relayed_turn", "tool_output",
            "unattended_turn", "compaction_summary", "card_or_approval",
            "delegation_brief", "incomplete_or_unclosed",
        ]
        var seen: Set<String> = []
        for code in allOmissions {
            let value = omissionText(code)
            #expect(value != otherText, "omission \(code) should have dedicated copy in \(localeID)")
            #expect(!value.contains(code), "omission \(code) must not leak raw code")
            seen.insert(value)
        }
        #expect(seen.count == allOmissions.count)
    }

    @Test func assistantTopBarExposesShareConversationEntryAndChatViewKeepsAgentGuard() throws {
        let topBarSource = try String(
            contentsOf: Self.repoRoot.appending(path: "apple/Persona/Views/Assistant/AssistantTopBar.swift"),
            encoding: .utf8
        )
        #expect(topBarSource.contains("assistant-share"))
        #expect(topBarSource.contains("showsShareInMenu"))
        #expect(!topBarSource.contains("assistant-top-share"))
        #expect(!topBarSource.contains("showsShareShortcut"))
        #expect(topBarSource.contains("assistant-developer-menu"))
        #expect(topBarSource.contains("AgentSharingSheet("))
        #expect(topBarSource.contains("assistantKey:"))

        let chatViewSource = try String(
            contentsOf: Self.repoRoot.appending(path: "apple/Persona/Views/Chat/ChatView.swift"),
            encoding: .utf8
        )
        let chatModalSource = try String(
            contentsOf: Self.repoRoot.appending(path: "apple/Persona/Views/Chat/ChatModalPresenter.swift"),
            encoding: .utf8
        )
        let combinedChatSource = chatViewSource + "\n" + chatModalSource
        #expect(!combinedChatSource.contains("chat.share"))
        #expect(!combinedChatSource.contains("chat.compactShare"))
        #expect(chatViewSource.contains("agent-share"))
        #expect(chatViewSource.contains("case .share:"))
        #expect(chatModalSource.contains("if let s = session, !s.assistant"))
        #expect(chatModalSource.contains("AgentSharingSheet(session: s)"))

        let agentMenuSource = try String(
            contentsOf: Self.repoRoot.appending(path: "apple/Persona/Views/Chats/AgentActionMenu.swift"),
            encoding: .utf8
        )
        #expect(agentMenuSource.contains("agent-share"))
        #expect(agentMenuSource.contains("case .share:"))
    }

    @Test func decodesAssistantCatalogAndPreviewOmissionCountsAndWarnings() throws {
        let catalogJSON = """
        {
          "can_share": true,
          "reason": null,
          "can_include_future": true,
          "snapshot_id": "asst-snap-1",
          "snapshot_version": "asst-ver-1",
          "expires_at": "2026-12-06T12:15:00Z",
          "complete": true,
          "total_messages": 2,
          "omitted_messages": 5,
          "omissions": ["tool_output", "delegation_brief", "relayed_turn"],
          "omission_counts": {"tool_output": 3, "delegation_brief": 1, "relayed_turn": 1},
          "automated_summary_warning": true,
          "messages": [
            {"message_id": "m1", "role": "user", "text": "Owner typed message", "selectable": true},
            {"message_id": "m2", "role": "assistant", "text": "Final reply", "selectable": true}
          ],
          "next_cursor": null
        }
        """
        let catalog = try JSON.decoder.decode(AgentShareCatalog.self, from: Data(catalogJSON.utf8))
        #expect(catalog.canShare)
        #expect(catalog.omissions == ["tool_output", "delegation_brief", "relayed_turn"])
        #expect(catalog.omissionCounts == ["tool_output": 3, "delegation_brief": 1, "relayed_turn": 1])
        #expect(catalog.automatedSummaryWarning)

        let emptyPreviewJSON = """
        {
          "preview_id": "",
          "can_create": false,
          "reason": "empty_after_filter",
          "expires_at": "2026-12-06T12:15:00Z",
          "policy_version": 1,
          "selected_count": 0,
          "omitted_count": 3,
          "omissions": ["forwarded_content", "relayed_turn"],
          "omission_counts": {"forwarded_content": 2, "relayed_turn": 1},
          "automated_summary_warning": false,
          "messages": [],
          "next_cursor": null
        }
        """
        let emptyPreview = try JSON.decoder.decode(AgentSharePreview.self, from: Data(emptyPreviewJSON.utf8))
        #expect(emptyPreview.previewID.isEmpty)
        #expect(!emptyPreview.canCreate)
        #expect(emptyPreview.reason == "empty_after_filter")
        #expect(emptyPreview.selectedCount == 0)
        #expect(emptyPreview.omittedCount == 3)
        #expect(emptyPreview.omissions == ["forwarded_content", "relayed_turn"])
        #expect(emptyPreview.omissionCounts == ["forwarded_content": 2, "relayed_turn": 1])
        #expect(!emptyPreview.automatedSummaryWarning)

        let legacyAgentPreviewJSON = """
        {
          "preview_id": "pv-legacy",
          "expires_at": "2026-12-06T12:15:00Z",
          "policy_version": 1,
          "selected_count": 1,
          "omitted_count": 0,
          "messages": [{"message_id": "p1", "role": "assistant", "text": "Reply"}],
          "next_cursor": null
        }
        """
        let legacyPreview = try JSON.decoder.decode(AgentSharePreview.self, from: Data(legacyAgentPreviewJSON.utf8))
        #expect(legacyPreview.canCreate)
        #expect(legacyPreview.reason == nil)
        #expect(legacyPreview.omissions.isEmpty)
        #expect(legacyPreview.omissionCounts.isEmpty)
        #expect(!legacyPreview.automatedSummaryWarning)
    }

    @Test func httpAssistantClientSendsShowToolsAndMapsMissingRouteToHubOutdated() async throws {
        let hub = FakeHub(url: "https://hub.example.com")
        let client = HTTPAssistantSharingClient(
            api: hub.client,
            manager: "assistant-mgr",
            machineID: "hub/1",
            sessionID: "conv 1",
            scopeValid: { true }
        )

        let convPath = "/api/v1/assistant-shares/conversations/hub%2F1/conv%201"
        let seenPaths = LockedList<String>()

        hub.on("GET", "/api/v1/assistant-shares") { req in
            seenPaths.append("\(req.method) \(req.path)")
            #expect(req.headers["X-Persona-Manager"] == "assistant-mgr")
            #expect(req.headers["Cache-Control"] == "no-store")
            #expect(req.query["machine"] == "hub/1")
            #expect(req.query["session_id"] == "conv 1")
            return Data(#"{"shares":[]}"#.utf8)
        }
        hub.on("GET", "\(convPath)/share-catalog") { req in
            seenPaths.append("\(req.method) \(req.path)")
            #expect(req.query["limit"] == "25")
            return Data(#"{"can_share":true,"reason":null,"can_include_future":true,"snapshot_id":"s1","snapshot_version":"v1","expires_at":"2099-01-01T00:00:00Z","complete":true,"total_messages":2,"omitted_messages":2,"omissions":["tool_output"],"omission_counts":{"tool_output":2},"automated_summary_warning":true,"messages":[{"message_id":"m1","role":"user","text":"Hi","selectable":true}],"next_cursor":null}"#.utf8)
        }
        hub.on("POST", "\(convPath)/share-preview") { req in
            seenPaths.append("\(req.method) \(req.path)")
            #expect(req.query["limit"] == "25")
            #expect(req.query["order"] == "desc")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["show_tools"] as? Bool == true)
            #expect(body["open_at"] == nil, "assistant share-preview must omit open_at")
            return Data(#"{"preview_id":"pv-1","can_create":true,"reason":null,"expires_at":"2099-01-01T00:00:00Z","policy_version":1,"selected_count":1,"omitted_count":2,"omissions":["tool_output"],"omission_counts":{"tool_output":2},"automated_summary_warning":true,"messages":[{"message_id":"p2","role":"assistant","text":"Hello"}],"next_cursor":"cur-2"}"#.utf8)
        }
        hub.on("GET", "\(convPath)/share-preview/pv-1") { req in
            seenPaths.append("\(req.method) \(req.path)")
            #expect(req.query["cursor"] == "cur-2")
            #expect(req.query["limit"] == "25")
            #expect(req.query["order"] == "desc")
            return Data(#"{"preview_id":"pv-1","can_create":true,"reason":null,"expires_at":"2099-01-01T00:00:00Z","policy_version":1,"selected_count":1,"omitted_count":2,"omissions":["tool_output"],"omission_counts":{"tool_output":2},"automated_summary_warning":true,"messages":[{"message_id":"p1","role":"user","text":"Hi"}],"next_cursor":null}"#.utf8)
        }
        hub.on("POST", "/api/v1/assistant-shares") { req in
            seenPaths.append("\(req.method) \(req.path)")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["show_tools"] as? Bool == true)
            #expect(body["open_at"] as? String == "latest")
            #expect(body["acknowledgement"] == nil)
            #expect(body["machine"] as? String == "hub/1")
            #expect(body["session_id"] as? String == "conv 1")
            return Data("""
            {"share":{"share_id":"asst-sh-1","revision":1,"content_version":1,"selection":{"mode":"all","count":2},"include_future":false,"show_tools":false,"open_at":"latest","created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:00:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"frozen","pause_reason":null,"public_url":"\(Self.validHTTPSURL)"},"public_url":"\(Self.validHTTPSURL)"}
            """.utf8)
        }
        hub.on("GET", "/api/v1/assistant-shares/asst-sh-1") { req in
            seenPaths.append("\(req.method) \(req.path)")
            return Data(#"{"share":{"share_id":"asst-sh-1","revision":1,"content_version":1,"selection":{"mode":"all","count":2},"include_future":false,"show_tools":false,"created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:00:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"frozen","pause_reason":null},"can_widen":true,"reason":null}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant-shares/asst-sh-1/messages") { req in
            seenPaths.append("\(req.method) \(req.path)")
            return Data(#"{"revision":1,"content_version":1,"messages":[{"message_id":"p1","role":"user","text":"Hi"}],"next_cursor":null}"#.utf8)
        }
        hub.on("PATCH", "/api/v1/assistant-shares/asst-sh-1") { req in
            seenPaths.append("\(req.method) \(req.path)")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["show_tools"] as? Bool == true)
            #expect(body["open_at"] as? String == "latest")
            return Data(#"{"share":{"share_id":"asst-sh-1","revision":2,"content_version":2,"selection":{"mode":"all","count":1},"include_future":true,"show_tools":false,"open_at":"latest","created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:01:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"live","pause_reason":null}}"#.utf8)
        }
        hub.on("POST", "/api/v1/assistant-shares/asst-sh-1/link") { req in
            seenPaths.append("\(req.method) \(req.path)")
            return Data("""
            {"share":{"share_id":"asst-sh-1","revision":2,"content_version":2,"selection":{"mode":"all","count":1},"include_future":true,"show_tools":false,"created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T12:01:00Z","expires_at":"2026-12-09T12:00:00Z","status":"active","publication_status":"live","pause_reason":null,"public_url":"\(Self.validHTTPSURLB)"},"public_url":"\(Self.validHTTPSURLB)","preserved_previous":true}
            """.utf8)
        }
        hub.on("DELETE", "/api/v1/assistant-shares/asst-sh-1") { req in
            seenPaths.append("\(req.method) \(req.path)")
            let body = try #require(req.body.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] })
            #expect(body["expected_revision"] as? Int == 2)
            return Data(#"{"share_id":"asst-sh-1","revision":3,"status":"revoked"}"#.utf8)
        }

        _ = try await client.list()
        let cat = try await client.catalog(snapshotID: nil, cursor: nil)
        #expect(cat.omissionCounts["tool_output"] == 2)
        #expect(cat.automatedSummaryWarning)

        let forcedCreate = AgentShareCreatePolicy(
            snapshotID: "s1", snapshotVersion: "v1", selection: .all,
            includeFuture: false, showTools: true, openAt: .latest, expiresInDays: .threeDays
        )
        let pv1 = try await client.previewCreate(forcedCreate)
        #expect(pv1.nextCursor == "cur-2")
        let pv2 = try await client.previewPage(previewID: "pv-1", cursor: "cur-2")
        #expect(pv2.nextCursor == nil)

        let created = try await client.create(forcedCreate, acknowledgement: nil, clientRequestID: "req-1")
        #expect(created.share.shareID == "asst-sh-1")

        _ = try await client.get(shareID: "asst-sh-1")
        _ = try await client.messages(shareID: "asst-sh-1", cursor: nil)

        var forcedUpdate = AgentShareUpdatePolicy(expectedRevision: 1)
        forcedUpdate.includeFuture = true
        forcedUpdate.showTools = true
        forcedUpdate.openAt = .latest
        _ = try await client.previewUpdate(forcedUpdate, shareID: "asst-sh-1")
        _ = try await client.update(shareID: "asst-sh-1", policy: forcedUpdate, acknowledgement: nil)
        let issued = try await client.issueLink(shareID: "asst-sh-1")
        #expect(issued.publicURL == Self.validHTTPSURLB)
        let revoked = try await client.revoke(shareID: "asst-sh-1", expectedRevision: 2)
        #expect(revoked.status == .revoked)

        // Claim route fails closed without touching the network.
        await #expect(throws: AgentShareError(code: "source_unsupported", status: nil)) {
            _ = try await client.claimConfirm()
        }

        let paths = seenPaths.values
        #expect(paths.count == 11)
        #expect(paths.allSatisfy { !$0.contains("/agent-shares") && !$0.contains("/sessions/") })

        // Older hub returning 404/405/501 without a sharing code maps to hub_outdated.
        for status in [404, 405, 501] {
            let oldHub = FakeHub(url: "https://hub.example.com")
            oldHub.on("GET", "/api/v1/assistant-shares") { _ in
                throw APIError(status: status, message: "Not Found")
            }
            let oldClient = HTTPAssistantSharingClient(
                api: oldHub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "c1", scopeValid: { true }
            )
            await #expect(throws: AgentShareError(code: "hub_outdated", status: status)) {
                _ = try await oldClient.list()
            }
        }

        // Uniform 404 with code "not_found" (no retryable flag) stays "not_found".
        let otherOwnerHub = FakeHub(url: "https://hub.example.com")
        otherOwnerHub.on("GET", "/api/v1/assistant-shares") { _ in
            throw APIError(status: 404, message: "Not found", fields: ["code": "not_found"])
        }
        let otherOwnerClient = HTTPAssistantSharingClient(
            api: otherOwnerHub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "c1", scopeValid: { true }
        )
        await #expect(throws: AgentShareError(code: "not_found", status: 404)) {
            _ = try await otherOwnerClient.list()
        }

        // Older hub jsonRouteErrors 404 and 405 map to hub_outdated.
        let jsonRoute404Hub = FakeHub(url: "https://hub.example.com")
        jsonRoute404Hub.on("GET", "/api/v1/assistant-shares") { _ in
            throw APIError(
                status: 404,
                message: "Not Found",
                fields: ["code": "not_found"],
                rawBody: Data(#"{"code":"not_found","error":"Not Found","retryable":false}"#.utf8)
            )
        }
        jsonRoute404Hub.on("POST", "/api/v1/assistant-shares") { _ in
            throw APIError(status: 405, message: "Method Not Allowed", fields: ["code": "method_not_allowed"])
        }
        let jsonRoute404Client = HTTPAssistantSharingClient(
            api: jsonRoute404Hub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "c1", scopeValid: { true }
        )
        await #expect(throws: AgentShareError(code: "hub_outdated", status: 404)) {
            _ = try await jsonRoute404Client.list()
        }
        await #expect(throws: AgentShareError(code: "hub_outdated", status: 405)) {
            _ = try await jsonRoute404Client.create(forcedCreate, acknowledgement: nil, clientRequestID: "req-405")
        }

        // Health-space 409 source_unsupported stays source_unsupported.
        let healthHub = FakeHub(url: "https://hub.example.com")
        healthHub.on("POST", "/api/v1/assistant-shares/conversations/hub/health-1/share-preview") { _ in
            throw APIError(status: 409, message: "Unsupported", fields: ["code": "source_unsupported"])
        }
        let healthClient = HTTPAssistantSharingClient(
            api: healthHub.client, manager: "assistant-mgr", machineID: "hub", sessionID: "health-1", scopeValid: { true }
        )
        await #expect(throws: AgentShareError(code: "source_unsupported", status: 409)) {
            _ = try await healthClient.previewCreate(forcedCreate)
        }
    }

    @Test func assistantModelHandlesEmptyAfterFilterHealthRefusalEditNarrowAndRevoke() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()

        // 1. Catalog empty_after_filter refuses creation and reports hidden categories.
        transport.catalogResponse = AgentShareCatalog(
            canShare: false,
            reason: "empty_after_filter",
            canIncludeFuture: false,
            snapshotID: "empty-snap",
            snapshotVersion: "empty-ver",
            expiresAt: "2026-12-06T12:15:00Z",
            complete: true,
            totalMessages: 0,
            omittedMessages: 3,
            omissions: ["forwarded_content", "relayed_turn"],
            omissionCounts: ["forwarded_content": 2, "relayed_turn": 1],
            messages: []
        )
        let model = AgentSharingModel()
        model.configure(transport: transport, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.beginCreate()
        #expect(model.isCatalogEmptyAfterFilter)
        #expect(model.currentPolicy == nil)
        #expect(!model.canSave)

        // 2. Preview empty_after_filter refuses creation when loaded.
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport.previewResponse = AgentSharePreview(
            previewID: "",
            expiresAt: "2026-12-06T12:15:00Z",
            policyVersion: 1,
            canCreate: false,
            reason: "empty_after_filter",
            selectedCount: 0,
            omittedCount: 4,
            omissions: ["forwarded_content", "tool_output"],
            omissionCounts: ["forwarded_content": 2, "tool_output": 2],
            messages: []
        )
        await model.refreshCatalog()
        await model.loadPreview()
        #expect(model.isPreviewEmptyAfterFilter)
        #expect(!model.canSave)
        await model.save()
        #expect(transport.createCalls.isEmpty)

        // 3. Health-space source_unsupported catalog cannot create.
        transport.catalogResponse = AgentShareCatalog(
            canShare: false, reason: "source_unsupported", canIncludeFuture: false, messages: []
        )
        await model.refreshCatalog()
        #expect(!model.isCatalogEmptyAfterFilter)
        #expect(model.catalog?.reason == "source_unsupported")
        #expect(model.currentPolicy == nil)
        #expect(!model.canSave)

        // 4. Optional newest-first preview prepends older batch, preserves omissions & warning, then saves cleanly.
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)
        transport.previewResponse = AgentSharePreview(
            previewID: "asst-pv-1",
            expiresAt: "2026-12-06T12:15:00Z",
            policyVersion: 1,
            canCreate: true,
            reason: nil,
            selectedCount: 2,
            omittedCount: 3,
            omissions: ["tool_output", "delegation_brief"],
            omissionCounts: ["tool_output": 2, "delegation_brief": 1],
            automatedSummaryWarning: true,
            messages: [AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "Summary", execution: nil)],
            nextCursor: "cur-2"
        )
        transport.previewPageResponse = AgentSharePreview(
            previewID: "asst-pv-1",
            expiresAt: "2026-12-06T12:15:00Z",
            policyVersion: 1,
            canCreate: true,
            reason: nil,
            selectedCount: 2,
            omittedCount: 3,
            omissions: [],
            omissionCounts: [:],
            automatedSummaryWarning: false,
            messages: [AgentSharePublicMessage(messageID: "p-1", role: "user", text: "Owner note", execution: nil)],
            nextCursor: nil
        )
        let createdShare = makeShare(revision: 1, contentVersion: 1, includeFuture: false, showTools: false, publicURL: Self.validHTTPSURL)
        transport.createResponse = AgentShareCreateResponse(share: createdShare, publicURL: Self.validHTTPSURL)

        await model.refreshCatalog()
        await model.loadPreview()
        await model.morePreview()
        #expect(model.preview?.messages.map(\.messageID) == ["p-1", "p-2"])
        #expect(model.preview?.omissions == ["tool_output", "delegation_brief"])
        #expect(model.preview?.omissionCounts == ["tool_output": 2, "delegation_brief": 1])
        #expect(model.preview?.automatedSummaryWarning == true)
        #expect(model.canSave)

        await model.save()
        #expect(model.stage == .created)
        #expect(transport.createCalls.count == 1)
        #expect(transport.createCalls.first?.policy.showTools == false)

        // Edit: narrow by removing one sealed message.
        transport.detailResponse = AgentShareDetailResponse(share: createdShare, canWiden: true, reason: nil)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 1,
            contentVersion: 1,
            messages: [
                AgentSharePublicMessage(messageID: "p-1", role: "user", text: "Owner note", execution: nil),
                AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "Summary", execution: nil),
            ],
            nextCursor: nil
        )
        await model.edit(shareID: "share-1")
        model.toggleRemovedMessage("p-1")
        #expect(!model.isWidening)
        let narrowedShare = makeShare(revision: 2, contentVersion: 2, includeFuture: false, showTools: false, publicURL: Self.validHTTPSURL)
        transport.updateResponse = AgentShareUpdateResponse(share: narrowedShare)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 2,
            contentVersion: 2,
            messages: [AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "Summary", execution: nil)],
            nextCursor: nil
        )
        await model.save()
        #expect(transport.updateCalls.last?.policy.removeMessageIDs == ["p-1"])
        #expect(transport.updateCalls.last?.policy.showTools == nil)

        // Edit: enable include_future and extend expiry directly on HTTPS without forced preview.
        model.setIncludeFuture(true)
        model.setExpiresAt("2026-12-12T12:00:00Z")
        #expect(model.isWidening)
        #expect(model.canSave)
        let widenedShare = makeShare(revision: 3, contentVersion: 3, includeFuture: true, showTools: false, expiresAt: "2026-12-12T12:00:00Z", publicURL: Self.validHTTPSURL)
        transport.updateResponse = AgentShareUpdateResponse(share: widenedShare)
        transport.messagesResponse = AgentShareMessagePage(
            revision: 3,
            contentVersion: 3,
            messages: [AgentSharePublicMessage(messageID: "p-2", role: "assistant", text: "Summary", execution: nil)],
            nextCursor: nil
        )
        await model.save()
        #expect(transport.updateCalls.last?.policy.includeFuture == true)
        #expect(transport.updateCalls.last?.policy.showTools == nil)
        #expect(model.target?.publicationStatus == .live)

        // Revoke.
        transport.revokeResponse = AgentShareRevokeResponse(shareID: "share-1", revision: 4, status: .revoked)
        await model.revoke()
        #expect(model.target?.status == .revoked)
        #expect(model.target?.publicURL == nil)
    }

    @Test func resolvesAssistantManagerAndMatchesZeroMachineScope() {
        #expect(AgentSharingScope.resolveAssistantManager(
            sessionManager: "m-sess", itemManager: "m-item", shownManager: "m-shown", rosterDefaultID: "assistant", rosterConfirmed: true
        ) == "m-sess")
        #expect(AgentSharingScope.resolveAssistantManager(
            sessionManager: nil, itemManager: "m-item", shownManager: "m-shown", rosterDefaultID: "assistant", rosterConfirmed: true
        ) == "m-item")
        #expect(AgentSharingScope.resolveAssistantManager(
            sessionManager: nil, itemManager: nil, shownManager: "m-shown", rosterDefaultID: "assistant", rosterConfirmed: true
        ) == "m-shown")
        #expect(AgentSharingScope.resolveAssistantManager(
            sessionManager: nil, itemManager: nil, shownManager: nil, rosterDefaultID: "assistant", rosterConfirmed: true
        ) == "assistant")
        #expect(AgentSharingScope.resolveAssistantManager(
            sessionManager: nil, itemManager: nil, shownManager: nil, rosterDefaultID: "assistant", rosterConfirmed: false
        ) == nil)

        let hubURL = URL(string: "https://hub.example.com")!
        let digest = AgentSharingScope.tokenHash("tok-1")
        let snapshot = AgentSharingScopeSnapshot(
            targetKind: .assistant,
            hubURL: hubURL, tokenDigest: digest, group: "", manager: "assistant-mgr",
            machineID: "", machineUID: nil, machineHubID: nil,
            sessionID: "conv-1", sourceInstanceID: nil
        )
        #expect(AgentSharingScopeSnapshot.matchesAssistant(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: nil, itemManager: nil, shownManager: "assistant-mgr",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
        #expect(!AgentSharingScopeSnapshot.matchesAssistant(
            snapshot: snapshot, hubURL: hubURL, tokenDigest: digest,
            sessionManager: nil, itemManager: nil, shownManager: "other-assistant",
            rosterDefaultID: "assistant", rosterConfirmed: true
        ))
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func mapsAssistantPauseReasonsInAllLocales(_ localeID: String) {
        func localized(_ resource: LocalizedStringResource) -> String {
            var copy = resource
            copy.locale = Locale(identifier: localeID)
            return String(localized: copy)
        }
        let cleared = localized(AgentSharingGuidance.pauseReasonResource(for: "conversation_cleared"))
        let archived = localized(AgentSharingGuidance.pauseReasonResource(for: "conversation_archived"))
        let changed = localized(AgentSharingGuidance.pauseReasonResource(for: "source_changed"))
        let fallback = localized(AgentSharingGuidance.pauseReasonResource(for: nil))
        #expect(Set([cleared, archived, changed, fallback]).count == 4)
        #expect(cleared.contains("/clear"))
        switch localeID {
        case "en":
            #expect(archived.localizedCaseInsensitiveContains("archived"))
            #expect(changed.localizedCaseInsensitiveContains("edited"))
            #expect(!changed.localizedCaseInsensitiveContains("review a fresh preview"))
        case "zh-Hans":
            #expect(archived.contains("归档"))
            #expect(changed.contains("编辑"))
        case "ja":
            #expect(archived.contains("アーカイブ"))
            #expect(changed.contains("編集"))
        default:
            Issue.record("Unexpected locale \(localeID)")
        }
    }

    // MARK: - PR 2/2: Unified Open View, Lossless Markdown, Public Origin & Settings

    @Test func publicOriginNormalizesPublicAddressesAndRejectsPrivateHosts() {
        #expect(AgentSharingSiteOrigin.publicOrigin(from: "https://Persona.Example.com:443/chat") == "https://persona.example.com")
        #expect(AgentSharingSiteOrigin.publicOrigin(from: "https://persona.example.com:8443/api") == "https://persona.example.com:8443")
        #expect(AgentSharingSiteOrigin.publicOrigin(from: "http://hub.example.com:80/") == "http://hub.example.com")
        #expect(AgentSharingSiteOrigin.publicOrigin(from: "http://hub.example.com:8080") == "http://hub.example.com:8080")

        let privateIPv4s = [
            ["10", "0", "0", "12"],
            ["192", "168", "1", "50"],
            ["172", "16", "4", "2"],
            ["100", "64", "0", "1"],
        ].map { "https://\($0.joined(separator: "."))" }

        for privateURL in [
            "http://localhost:8080",
            "https://127.0.0.1",
            "https://[::1]:8443",
            "https://[fd00::1]",
            "https://hub.local",
            "https://hub.lan",
            "https://hub.internal",
            "https://hub.home.arpa",
            "https://user:pass@persona.example.com",
            "ftp://persona.example.com",
        ] + privateIPv4s {
            #expect(AgentSharingSiteOrigin.publicOrigin(from: privateURL) == nil, "should reject \(privateURL)")
        }
    }

    @Test func losslessMarkdownPreparePreservesUnderscoresTildesAndCodeBlocks() throws {
        let source = """
        Check `render_markdown` in ~/projects/persona_app.
        ```swift
        let path = "~/dir/render_markdown"
        ```
        | Key | Value |
        | --- | --- |
        | render_markdown | ~/ok |
        """
        let prepared = AgentSharingMarkdown.prepare(source)
        let html = MarkdownContent(prepared).renderHTML()
        #expect(html.contains("<code>render_markdown</code>"))
        #expect(html.contains("~/projects/persona_app"))
        #expect(prepared.contains("```swift\nlet path = \"~/dir/render_markdown\"\n```"))
        let tableStart = try #require(html.range(of: "<table>"))
        let table = html[tableStart.upperBound...]
        #expect(table.contains("render_markdown"))
        #expect(table.contains("~/ok"))
    }

    @Test func unifiedOpenViewShowsCreateFormOnFreshHubAndRevokesDirectlyFromList() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.siteResponse = AgentSharingSite(
            origin: "https://hub.example.com", defaultOrigin: "https://hub.example.com", source: .hubDefault,
            ready: true, http: false, privateNetwork: false, canEdit: true, reason: nil
        )
        transport.catalogResponse = makeCatalog(canIncludeFuture: true)

        let model = AgentSharingModel()
        model.configure(
            transport: transport,
            isAssistant: true,
            connectedHubURL: URL(string: "https://hub.example.com/api"),
            now: { clock.now },
            openAtDefaults: isolatedDefaults()
        )

        // Fresh hub with no active links opens directly to the inline create form.
        await model.list()
        #expect(model.hasOpened)
        #expect(model.showsCreateFormOnHome)
        #expect(model.canSubmit)
        #expect(model.saveBlocker == nil)

        // Persona conversations can enable Include work details (show_tools).
        model.setShowTools(true)
        let active = makeShare(shareID: "s-live", revision: 1, showTools: true, publicURL: Self.validHTTPSURL)
        transport.createResponse = AgentShareCreateResponse(share: active, publicURL: Self.validHTTPSURL)
        await model.submitWithImplicitHTTPAck()
        #expect(transport.createCalls.last?.policy.showTools == true)
        #expect(model.createdShareID == "s-live")

        // List with an active link hides inline create form until "+ New link" is tapped, and Stop sharing revokes directly.
        transport.listResponse = AgentShareListResponse(shares: [active])
        await model.list()
        #expect(!model.showsCreateFormOnHome)
        #expect(model.activeShares.count == 1)
        model.openNewLinkForm()
        #expect(model.showsCreateFormOnHome)
        model.cancelNewLinkForm()
        #expect(!model.showsCreateFormOnHome)

        transport.revokeResponse = AgentShareRevokeResponse(shareID: "s-live", revision: 2, status: .revoked)
        await model.revoke(active)
        #expect(model.activeShares.isEmpty)
        #expect(model.pastShares.count == 1)
        #expect(model.showsCreateFormOnHome)
    }

    @Test func submitWithImplicitHTTPAckConfirmsInsecureTransportWithoutSeparateCheckbox() async {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.siteResponse = AgentSharingSite(
            origin: "http://hub.example.com", defaultOrigin: "http://hub.example.com", source: .hubDefault,
            ready: true, http: true, privateNetwork: false, canEdit: true, reason: nil
        )
        transport.catalogResponse = makeCatalog(canIncludeFuture: false, requiresInsecureTransport: true, transportWarning: "Plain HTTP link")
        let created = makeShare(shareID: "s-http", publicURL: Self.validHTTPURL)
        transport.createResponse = AgentShareCreateResponse(share: created, publicURL: Self.validHTTPURL)

        let model = AgentSharingModel()
        model.configure(transport: transport, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.list()

        #expect(model.requiresTransportAck)
        #expect(!model.canSave)
        #expect(model.canSubmit)

        await model.submitWithImplicitHTTPAck()
        #expect(transport.createCalls.last?.acknowledgement == AgentShareAcknowledgement(insecureTransport: true))
        #expect(model.stage == .created)
    }

    @Test func sharingSiteSettingsModelHandlesPrivateNetworkOneClickAndRevertToHubAddress() async {
        let transport = MockSharingTransport()
        transport.siteResponse = AgentSharingSite(
            origin: "", defaultOrigin: nil, source: .unset, ready: false,
            http: false, privateNetwork: true, canEdit: true, reason: nil
        )
        let settings = SharingSiteSettingsModel()
        settings.configure(transport: transport, connectedHubURL: URL(string: "https://proxy.example.com:8443/app"))
        await settings.load()

        #expect(settings.suggestedPublicOrigin == "https://proxy.example.com:8443")
        #expect(!settings.isCustomOrigin)
        #expect(!settings.canRevertToHubAddress)

        // One-click "Use this address" saves the detected public origin.
        transport.siteResponse = AgentSharingSite(
            origin: "https://proxy.example.com:8443", defaultOrigin: "https://hub.example.com",
            source: .settings, ready: true, http: false, privateNetwork: false, canEdit: true, reason: nil
        )
        await settings.useSuggestedOrigin()
        #expect(transport.siteUpdates == ["https://proxy.example.com:8443"])
        #expect(settings.isCustomOrigin)
        #expect(settings.canRevertToHubAddress)
        #expect(settings.savedNotice == .saved)

        // One-click "Use hub address" sends an empty origin and clears the custom override.
        transport.siteResponse = AgentSharingSite(
            origin: "https://hub.example.com", defaultOrigin: "https://hub.example.com",
            source: .hubDefault, ready: true, http: false, privateNetwork: false, canEdit: true, reason: nil
        )
        await settings.useHubAddress()
        #expect(transport.siteUpdates.last == "")
        #expect(!settings.isCustomOrigin)
        #expect(settings.draftOrigin.isEmpty)
        #expect(settings.savedNotice == .reverted)
    }

    private func site(origin: String, source: AgentSharingSite.Source, canEdit: Bool = true) -> AgentSharingSite {
        AgentSharingSite(
            origin: origin, defaultOrigin: "https://hub.example.com", source: source,
            ready: !origin.isEmpty, http: false, privateNetwork: false, canEdit: canEdit, reason: nil
        )
    }

    @Test func sharingSiteSettingsMapsMissingRoutesAndOtherFailures() async {
        for code in ["route_not_found", "method_not_allowed", "not_implemented", "hub_outdated"] {
            let transport = MockSharingTransport()
            transport.siteLoadError = AgentShareError(code: code, status: 404)
            let settings = SharingSiteSettingsModel()
            settings.configure(transport: transport)
            await settings.load()
            #expect(settings.olderHub == true)
            #expect(settings.errorCode == nil)
            #expect(settings.site == nil)
            #expect(settings.loading == false)
        }

        let refused = MockSharingTransport()
        refused.siteLoadError = AgentShareError(code: "site_needs_admin", status: 403)
        let refusedModel = SharingSiteSettingsModel()
        refusedModel.configure(transport: refused)
        await refusedModel.load()
        #expect(refusedModel.olderHub == false)
        #expect(refusedModel.errorCode == "site_needs_admin")
        #expect(refusedModel.site == nil)
        #expect(refusedModel.loading == false)

        let broken = MockSharingTransport()
        broken.siteLoadError = URLError(.badServerResponse)
        let brokenModel = SharingSiteSettingsModel()
        brokenModel.configure(transport: broken)
        await brokenModel.load()
        #expect(brokenModel.olderHub == false)
        #expect(brokenModel.errorCode == "unavailable")
        #expect(brokenModel.site == nil)
        #expect(brokenModel.loading == false)
    }

    @Test func sharingSiteSettingsLoadSyncsDraftAndClearsNotices() async {
        let transport = MockSharingTransport()
        transport.siteResponse = site(origin: "https://custom.example.com", source: .settings)
        let settings = SharingSiteSettingsModel()
        settings.configure(transport: transport, connectedHubURL: URL(string: "https://proxy.example.com:8443/app"))
        await settings.load()
        #expect(settings.draftOrigin == "https://custom.example.com")
        #expect(settings.isCustomOrigin == true)
        #expect(settings.canSaveDraft == false)
        #expect(settings.canRevertToHubAddress == true)

        settings.draftOrigin = "  https://new.example.com  "
        #expect(settings.trimmedDraft == "https://new.example.com")
        #expect(settings.canSaveDraft == true)
        transport.siteResponse = site(origin: "https://new.example.com", source: .settings)
        await settings.saveDraft()
        #expect(transport.siteUpdates == ["https://new.example.com"])
        #expect(settings.draftOrigin == "https://new.example.com")
        #expect(settings.savedNotice == .saved)

        settings.draftOrigin = "   "
        #expect(settings.canSaveDraft == false)

        transport.siteResponse = site(origin: "https://hub.example.com", source: .hubDefault)
        await settings.useHubAddress()
        #expect(transport.siteUpdates.last == "")
        #expect(settings.draftOrigin.isEmpty)
        #expect(settings.isCustomOrigin == false)
        #expect(settings.canRevertToHubAddress == false)
        #expect(settings.savedNotice == .reverted)

        transport.siteLoadError = URLError(.badServerResponse)
        await settings.load()
        #expect(settings.errorCode == "unavailable")
        #expect(settings.savedNotice == nil)

        transport.siteLoadError = nil
        transport.siteResponse = site(origin: "", source: .unset)
        await settings.load()
        #expect(settings.errorCode == nil)
        #expect(settings.olderHub == false)
        #expect(settings.draftOrigin.isEmpty)
        #expect(settings.isCustomOrigin == false)
        #expect(settings.savedNotice == nil)
        #expect(settings.canSaveDraft == false)
        #expect(settings.canRevertToHubAddress == false)

        transport.siteResponse = site(origin: "https://locked.example.com", source: .settings, canEdit: false)
        await settings.load()
        #expect(settings.draftOrigin == "https://locked.example.com")
        settings.draftOrigin = "https://changed.example.com"
        #expect(settings.canSaveDraft == false)
        #expect(settings.canRevertToHubAddress == false)
    }

    @Test func sharingSiteSettingsSaveMapsErrorsAndKeepsState() async throws {
        let transport = MockSharingTransport()
        let original = site(origin: "https://custom.example.com", source: .settings)
        transport.siteResponse = original
        let settings = SharingSiteSettingsModel()
        settings.configure(transport: transport)
        await settings.load()
        settings.draftOrigin = "https://new.example.com"

        transport.siteUpdateError = AgentShareError(code: "site_private_address", status: 400)
        await settings.saveDraft()
        #expect(settings.errorCode == "site_private_address")
        #expect(settings.site == original)
        #expect(settings.draftOrigin == "https://new.example.com")
        #expect(settings.savedNotice == nil)
        #expect(settings.saving == false)
        #expect(transport.siteUpdates == ["https://new.example.com"])

        transport.siteUpdateError = URLError(.badServerResponse)
        await settings.save(origin: "https://other.example.com")
        #expect(settings.errorCode == "unavailable")
        #expect(settings.site == original)
        #expect(settings.draftOrigin == "https://new.example.com")
        #expect(settings.savedNotice == nil)
        #expect(settings.saving == false)
        #expect(transport.siteUpdates == ["https://new.example.com", "https://other.example.com"])

        transport.siteUpdateError = nil
        let updated = site(origin: "https://new.example.com", source: .settings)
        transport.siteResponse = updated
        await settings.saveDraft()
        #expect(settings.errorCode == nil)
        #expect(settings.site == updated)
        #expect(settings.draftOrigin == "https://new.example.com")
        #expect(settings.savedNotice == .saved)
        #expect(settings.saving == false)
    }

    @Test func sharingSiteSettingsLoadIgnoresReentrantCalls() async {
        let transport = MockSharingTransport()
        let gate = SharingSiteGate()
        transport.siteResponse = site(origin: "https://custom.example.com", source: .settings)
        transport.siteHold = { try await gate.pause() }
        let settings = SharingSiteSettingsModel()
        settings.configure(transport: transport)
        let pending = Task { await settings.load() }
        await gate.waitUntilEntered()
        #expect(settings.loading == true)
        #expect(settings.canSaveDraft == false)
        #expect(settings.canRevertToHubAddress == false)
        await settings.load()
        #expect(transport.siteCallCount == 1)
        #expect(settings.loading == true)
        await gate.release()
        await pending.value
        #expect(settings.loading == false)
        #expect(settings.site?.origin == "https://custom.example.com")
        #expect(settings.draftOrigin == "https://custom.example.com")
        #expect(transport.siteCallCount == 1)
    }

    @Test func sharingSiteSettingsSaveIgnoresReentrantCalls() async {
        let transport = MockSharingTransport()
        let gate = SharingSiteGate()
        transport.siteResponse = site(origin: "https://custom.example.com", source: .settings)
        let settings = SharingSiteSettingsModel()
        settings.configure(transport: transport, connectedHubURL: URL(string: "https://proxy.example.com:8443"))
        await settings.load()
        settings.draftOrigin = "https://new.example.com"
        transport.siteResponse = site(origin: "https://new.example.com", source: .settings)
        transport.siteUpdateHold = { try await gate.pause() }
        let pending = Task { await settings.saveDraft() }
        await gate.waitUntilEntered()
        #expect(settings.saving == true)
        #expect(settings.canSaveDraft == false)
        #expect(settings.canRevertToHubAddress == false)
        await settings.saveDraft()
        await settings.useSuggestedOrigin()
        await settings.save(origin: "https://other.example.com")
        await settings.useHubAddress()
        #expect(transport.siteUpdates == ["https://new.example.com"])
        #expect(settings.saving == true)
        await gate.release()
        await pending.value
        #expect(settings.saving == false)
        #expect(settings.site?.origin == "https://new.example.com")
        #expect(settings.draftOrigin == "https://new.example.com")
        #expect(settings.savedNotice == .saved)
        #expect(transport.siteUpdates == ["https://new.example.com"])
    }

    // MARK: - Speaker Labels (#27435)

    @Test func speakerLabelNamesTheAssistantOnlyInAnAssistantShare() {
        let user = String(localized: "User [Agent Sharing]")
        let agent = String(localized: "Assistant [Agent Sharing]")
        #expect(agent != PersonaBrandLockup.product)

        // An assistant-conversation share names the assistant with the share's frozen label…
        #expect(AgentSharingCopy.role("assistant", kind: .assistant, assistantName: "Nova") == "Nova")
        #expect(AgentSharingCopy.role("assistant", kind: .assistant, assistantName: "  Nova\n") == "Nova")
        // …and with Persona when the hub sent none (an older hub), never the generic Agent word.
        #expect(AgentSharingCopy.role("assistant", kind: .assistant, assistantName: nil) == "Persona")
        #expect(AgentSharingCopy.role("assistant", kind: .assistant, assistantName: " ") == "Persona")

        // An Agent session keeps the generic word, with or without a label.
        #expect(AgentSharingCopy.role("assistant", kind: .agent, assistantName: nil) == agent)
        #expect(AgentSharingCopy.role("assistant", kind: .agent, assistantName: "Claude Code") == agent)

        // The owner is the user word in both kinds.
        #expect(AgentSharingCopy.role("user", kind: .assistant, assistantName: "Nova") == user)
        #expect(AgentSharingCopy.role("user", kind: .assistant, assistantName: nil) == user)
        #expect(AgentSharingCopy.role("user", kind: .agent, assistantName: "Claude Code") == user)
    }

    @Test func catalogPreviewAndSealedMessagesCarryTheFrozenAssistantLabel() throws {
        let catalogJSON = #"{"can_share":true,"complete":true,"agent_label":"Nova","messages":[]}"#
        let previewJSON = #"{"expires_at":"2026-12-06T12:15:00Z","policy_version":1,"selected_count":1,"omitted_count":0,"agent_label":"Nova","messages":[]}"#
        let pageJSON = #"{"revision":1,"content_version":1,"agent_label":"Nova","messages":[]}"#
        #expect(try JSON.decoder.decode(AgentShareCatalog.self, from: Data(catalogJSON.utf8)).agentLabel == "Nova")
        #expect(try JSON.decoder.decode(AgentSharePreview.self, from: Data(previewJSON.utf8)).agentLabel == "Nova")
        #expect(try JSON.decoder.decode(AgentShareMessagePage.self, from: Data(pageJSON.utf8)).agentLabel == "Nova")

        // An older hub (and every Agent-session response) sends none.
        let strip = { (json: String) in Data(json.replacingOccurrences(of: #""agent_label":"Nova","#, with: "").utf8) }
        #expect(try JSON.decoder.decode(AgentShareCatalog.self, from: strip(catalogJSON)).agentLabel == nil)
        #expect(try JSON.decoder.decode(AgentSharePreview.self, from: strip(previewJSON)).agentLabel == nil)
        #expect(try JSON.decoder.decode(AgentShareMessagePage.self, from: strip(pageJSON)).agentLabel == nil)
    }

    /// The sheet names each message from the response it came from (catalog, preview, sealed messages), by its kind:
    /// an assistant share with a label, without one (Persona), and an Agent session with and without metadata (Agent).
    @Test(arguments: [
        (AgentShareTargetKind.assistant, "Nova" as String?, "Nova"),
        (AgentShareTargetKind.assistant, nil as String?, "Persona"),
        (AgentShareTargetKind.agent, "Claude Code" as String?, String(localized: "Assistant [Agent Sharing]")),
        (AgentShareTargetKind.agent, nil as String?, String(localized: "Assistant [Agent Sharing]")),
    ])
    func sheetNamesSpeakersByShareKind(kind: AgentShareTargetKind, label: String?, expected: String) async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.siteResponse = try JSON.decoder.decode(AgentSharingSite.self, from: Data(Self.defaultSiteJSON.utf8))
        transport.catalogResponse = AgentShareCatalog(
            canShare: true, snapshotID: "snap", snapshotVersion: "ver", expiresAt: "2026-12-06T12:15:00Z", complete: true,
            totalMessages: 2,
            recentMessages: [
                AgentSharePublicMessage(messageID: "m-1", role: "user", text: "Plan a trip", execution: nil),
                AgentSharePublicMessage(messageID: "m-2", role: "assistant", text: "Here is a plan", execution: nil),
            ],
            messages: [
                AgentShareCatalogMessage(messageID: "m-1", role: "user", text: "Plan a trip", selectable: true),
                AgentShareCatalogMessage(messageID: "m-2", role: "assistant", text: "Here is a plan", selectable: true),
            ],
            agentLabel: label
        )
        transport.previewResponse = AgentSharePreview(
            previewID: "pv", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1, selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "m-2", role: "assistant", text: "Here is a plan", execution: nil)],
            agentLabel: label
        )
        let model = AgentSharingModel()
        model.configure(transport: transport, isAssistant: kind == .assistant, now: { clock.now },
                        openAtDefaults: isolatedDefaults())
        await model.list()
        let catalog = try #require(model.catalog)
        #expect(model.targetKind == kind)
        #expect(model.speaker("assistant", label: catalog.agentLabel) == expected)
        #expect(model.speaker("user", label: catalog.agentLabel) == String(localized: "User [Agent Sharing]"))

        await model.loadPreview()
        let preview = try #require(model.preview)
        #expect(model.speaker("assistant", label: preview.agentLabel) == expected)

        let page = AgentShareMessagePage(
            revision: 1, contentVersion: 1,
            messages: [AgentSharePublicMessage(messageID: "m-2", role: "assistant", text: "Here is a plan", execution: nil)],
            agentLabel: label
        )
        #expect(model.speaker("assistant", label: page.agentLabel) == expected)
    }

    @Test func pagingKeepsTheFrozenAssistantLabelWhenALaterPageLeavesItOut() async throws {
        let clock = FixedClock("2026-12-06T12:00:00Z")
        let transport = MockSharingTransport()
        transport.siteResponse = try JSON.decoder.decode(AgentSharingSite.self, from: Data(Self.defaultSiteJSON.utf8))
        let firstCatalog = AgentShareCatalog(
            canShare: true, snapshotID: "snap", snapshotVersion: "ver", expiresAt: "2026-12-06T12:15:00Z", complete: true,
            totalMessages: 2,
            messages: [AgentShareCatalogMessage(messageID: "m-2", role: "assistant", text: "Newer", selectable: true)],
            nextCursor: "cur-2", agentLabel: "Nova"
        )
        transport.catalogResponse = firstCatalog
        transport.previewResponse = AgentSharePreview(
            previewID: "pv", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1, selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "m-2", role: "assistant", text: "Newer", execution: nil)],
            nextCursor: "cur-older", agentLabel: "Nova"
        )
        transport.previewPageResponse = AgentSharePreview(
            previewID: "pv", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1, selectedCount: 2, omittedCount: 0,
            messages: [AgentSharePublicMessage(messageID: "m-1", role: "user", text: "Older", execution: nil)]
        )
        let model = AgentSharingModel()
        model.configure(transport: transport, isAssistant: true, now: { clock.now }, openAtDefaults: isolatedDefaults())
        await model.list()
        #expect(model.catalog?.agentLabel == "Nova")

        var older = firstCatalog
        older.messages = [AgentShareCatalogMessage(messageID: "m-1", role: "user", text: "Older", selectable: true)]
        older.nextCursor = nil
        older.agentLabel = nil
        transport.catalogResponse = older
        await model.moreCatalog()
        #expect(model.catalog?.messages.map(\.messageID) == ["m-2", "m-1"])
        #expect(model.catalog?.agentLabel == "Nova")

        await model.loadPreview()
        await model.morePreview()
        #expect(model.preview?.messages.map(\.messageID) == ["m-1", "m-2"])
        #expect(model.preview?.agentLabel == "Nova")
        #expect(model.speaker("assistant", label: model.preview?.agentLabel) == "Nova")
    }

    // MARK: - Helpers

    private func isolatedDefaults() -> UserDefaults {
        let suite = "AgentSharingTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return defaults
    }

    private func encodeObject<T: Encodable>(_ value: T) throws -> [String: Any] {
        let data = try JSON.encoder.encode(value)
        return try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func makeCatalog(
        canIncludeFuture: Bool,
        requiresInsecureTransport: Bool = false,
        transportWarning: String? = nil
    ) -> AgentShareCatalog {
        AgentShareCatalog(
            canShare: true, reason: nil, canIncludeFuture: canIncludeFuture,
            snapshotID: "snap-1", snapshotVersion: "v1", expiresAt: "2026-12-06T12:15:00Z",
            complete: true, totalMessages: 3, omittedMessages: 0, omissions: [],
            requiresInsecureTransportAck: requiresInsecureTransport,
            transportWarning: transportWarning,
            messages: [
                AgentShareCatalogMessage(messageID: "m-1", role: "user", text: "First", selectable: true),
                AgentShareCatalogMessage(messageID: "m-2", role: "assistant", text: "Second", selectable: true),
                AgentShareCatalogMessage(messageID: "m-3", role: "user", text: "Third", selectable: true),
            ],
            nextCursor: nil
        )
    }

    private func makePreview(requiresInsecureTransport: Bool) -> AgentSharePreview {
        AgentSharePreview(
            previewID: "prev-1", expiresAt: "2026-12-06T12:15:00Z", policyVersion: 1,
            selectedCount: 2, omittedCount: 0,
            messages: [
                AgentSharePublicMessage(messageID: "p-1", role: "assistant", text: "Sanitized reply", execution: nil),
            ],
            nextCursor: nil,
            requiresInsecureTransportAck: requiresInsecureTransport,
            transportWarning: requiresInsecureTransport ? "HTTP warning" : nil
        )
    }

    private func makeShare(
        shareID: String = "share-1",
        revision: Int64 = 1,
        contentVersion: Int64 = 1,
        includeFuture: Bool = false,
        showTools: Bool = false,
        openAt: AgentShareOpenAt? = nil,
        expiresAt: String = "2026-12-09T12:00:00Z",
        status: AgentShareMetadata.Status = .active,
        publicURL: String? = nil
    ) -> AgentShareMetadata {
        AgentShareMetadata(
            shareID: shareID, revision: revision, contentVersion: contentVersion,
            selection: AgentShareSelectionSummary(mode: .all, count: 2),
            includeFuture: includeFuture, showTools: showTools, openAt: openAt,
            createdAt: "2026-12-06T12:00:00Z", updatedAt: "2026-12-06T12:00:00Z", expiresAt: expiresAt,
            status: status, publicationStatus: includeFuture ? .live : .frozen, pauseReason: nil,
            publicURL: publicURL
        )
    }
}

private final class LockedFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var raw: Bool
    init(_ value: Bool) { self.raw = value }
    var value: Bool {
        get { lock.withLock { raw } }
        set { lock.withLock { raw = newValue } }
    }
}

private final class LockedList<Element: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var raw: [Element] = []
    func append(_ element: Element) { lock.withLock { raw.append(element) } }
    var values: [Element] { lock.withLock { raw } }
}

private final class FixedClock: @unchecked Sendable {
    var now: Date
    init(_ iso: String) {
        self.now = try! Date.ISO8601FormatStyle().parse(iso)
    }
}


private struct SharingSiteUnexpectedReentry: Error {}

private actor SharingSiteGate {
    private var entered = false
    private var enteredContinuation: CheckedContinuation<Void, Never>?
    private var releaseContinuation: CheckedContinuation<Void, Never>?

    func pause() async throws {
        // Only the first mock request may pause; an unexpected second request fails fast instead of hanging the gate.
        guard !entered else { throw SharingSiteUnexpectedReentry() }
        entered = true
        enteredContinuation?.resume()
        enteredContinuation = nil
        await withCheckedContinuation { releaseContinuation = $0 }
    }

    func waitUntilEntered() async {
        if entered { return }
        await withCheckedContinuation { enteredContinuation = $0 }
    }

    func release() {
        releaseContinuation?.resume()
        releaseContinuation = nil
    }
}

private final class MockSharingTransport: AgentSharingTransport, @unchecked Sendable {
    var scopeValid = true
    var listResponse = AgentShareListResponse(shares: [])
    var listError: AgentShareError?
    var catalogResponse: AgentShareCatalog?
    var catalogError: AgentShareError?
    var siteResponse: AgentSharingSite?
    var siteLoadError: Error?
    var siteUpdateError: Error?
    var siteCallCount = 0
    var siteHold: (@Sendable () async throws -> Void)?
    var siteUpdateHold: (@Sendable () async throws -> Void)?
    var claimConfirmResponse: AgentShareOwnershipClaimResult?
    var claimConfirmError: Error?
    var previewResponse: AgentSharePreview?
    var previewPageResponse: AgentSharePreview?
    var createResponse: AgentShareCreateResponse?
    var createError: Error?
    var detailResponse: AgentShareDetailResponse?
    var messagesResponse: AgentShareMessagePage?
    var updateResponse: AgentShareUpdateResponse?
    var issueLinkResponse: AgentShareIssueLinkResponse?
    var issueLinkError: Error?
    var revokeResponse: AgentShareRevokeResponse?

    struct CreateCall { let policy: AgentShareCreatePolicy; let acknowledgement: AgentShareAcknowledgement?; let requestID: String }
    struct UpdateCall { let shareID: String; let policy: AgentShareUpdatePolicy; let acknowledgement: AgentShareAcknowledgement? }

    private(set) var createCalls: [CreateCall] = []
    private(set) var updateCalls: [UpdateCall] = []
    private(set) var issueLinkCalls: [String] = []
    private(set) var claimConfirmCount = 0
    private(set) var siteUpdates: [String] = []

    func isScopeValid() -> Bool { scopeValid }
    func site() async throws -> AgentSharingSite {
        siteCallCount += 1
        if let siteHold { try await siteHold() }
        if let siteLoadError { throw siteLoadError }
        guard let siteResponse else { throw AgentShareError(code: "not_found", status: 404) }
        return siteResponse
    }
    func setSite(origin: String) async throws -> AgentSharingSite {
        siteUpdates.append(origin)
        if let siteUpdateHold { try await siteUpdateHold() }
        if let siteUpdateError { throw siteUpdateError }
        guard let siteResponse else { throw AgentShareError(code: "not_found", status: 404) }
        return siteResponse
    }
    func catalog(snapshotID: String?, cursor: String?) async throws -> AgentShareCatalog {
        if let catalogError { throw catalogError }
        guard let catalogResponse else { throw AgentShareError(code: "failure") }
        return catalogResponse
    }
    func claimConfirm() async throws -> AgentShareOwnershipClaimResult {
        claimConfirmCount += 1
        if let claimConfirmError { throw claimConfirmError }
        guard let claimConfirmResponse else { throw AgentShareError(code: "failure") }
        return claimConfirmResponse
    }
    func previewCreate(_ policy: AgentShareCreatePolicy) async throws -> AgentSharePreview {
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func previewUpdate(_ policy: AgentShareUpdatePolicy, shareID: String) async throws -> AgentSharePreview {
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func previewPage(previewID: String, cursor: String) async throws -> AgentSharePreview {
        if let previewPageResponse { return previewPageResponse }
        guard let previewResponse else { throw AgentShareError(code: "failure") }
        return previewResponse
    }
    func create(_ policy: AgentShareCreatePolicy, acknowledgement: AgentShareAcknowledgement?, clientRequestID: String) async throws -> AgentShareCreateResponse {
        createCalls.append(CreateCall(policy: policy, acknowledgement: acknowledgement, requestID: clientRequestID))
        if let createError { throw createError }
        guard let createResponse else { throw AgentShareError(code: "failure") }
        return createResponse
    }
    func list() async throws -> AgentShareListResponse {
        if let listError { throw listError }
        return listResponse
    }
    func get(shareID: String) async throws -> AgentShareDetailResponse {
        guard let detailResponse else { throw AgentShareError(code: "not_found") }
        return detailResponse
    }
    func messages(shareID: String, cursor: String?) async throws -> AgentShareMessagePage {
        guard let messagesResponse else { throw AgentShareError(code: "not_found") }
        return messagesResponse
    }
    func update(shareID: String, policy: AgentShareUpdatePolicy, acknowledgement: AgentShareAcknowledgement?) async throws -> AgentShareUpdateResponse {
        updateCalls.append(UpdateCall(shareID: shareID, policy: policy, acknowledgement: acknowledgement))
        guard let updateResponse else { throw AgentShareError(code: "failure") }
        return updateResponse
    }
    func issueLink(shareID: String) async throws -> AgentShareIssueLinkResponse {
        issueLinkCalls.append(shareID)
        if let issueLinkError { throw issueLinkError }
        guard let issueLinkResponse else { throw AgentShareError(code: "failure") }
        return issueLinkResponse
    }
    func revoke(shareID: String, expectedRevision: Int64) async throws -> AgentShareRevokeResponse {
        guard let revokeResponse else { throw AgentShareError(code: "failure") }
        return revokeResponse
    }
}
