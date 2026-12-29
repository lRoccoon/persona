import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AssistantMigrationTests {
    private let scope = AssistantSettingsRequestScope(group: "", manager: "first")
    private let config = ServerConfig(url: URL(string: "https://example.invalid")!, token: "fixture")
    private let root = "/api/v1/assistant/migration-batches"

    private func item(_ id: String, kind: String = "conversation", status: String = "ready",
                      selected: Bool = false, required: Bool = false) -> String {
        #"{"id":"\#(id)","kind":"\#(kind)","status":"\#(status)","selected":\#(selected),"required":\#(required),"attempts":0,"retryable":false}"#
    }

    private func plan(optional: Bool = true, blocked: Bool = false) -> String {
        let main = item("main", selected: true, required: true)
        let other = item("optional", status: "busy", selected: optional)
        let blockedChat = item("blocked", status: "blocked")
        return """
        {"plan_digest":"\(optional ? "all" : "main")","snapshot_digest":"snapshot","source_machine_id":"old",
         "target":{"machine_id":"new","online":true,"launcher_state":"ready","mapping_state":"same"},
         "default_machine":\(item("default", kind: "default_machine")),"inbox_twin":\(item("twin", kind: "inbox_twin")),
         "conversations":[\(main),\(other),\(blockedChat)],"tasks":null,"spaces":null,"counts":null,
         "blockers":\(blocked ? #"["target_offline"]"# : "null"),"can_execute":true,"include_files":false,
         "include_other_conversations":true,"move_inbox_twin":true,"files_preserved_on_undo":true}
        """
    }

    private func batch(_ state: String, step: String? = nil) -> String {
        let steps = step.map { "[" + item("default", kind: "default_machine", status: $0) + "]" } ?? "null"
        return """
        {"id":"move","request_id":"key","state":"\(state)","plan_digest":"all","plan":\(plan()),"steps":\(steps),
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T08:00:01.123456789+08:00",
         "can_retry":\(state == "partial"),"can_undo":\(state == "completed"),"files_preserved":\(state == "undone")}
        """
    }

    private var machines: String {
        let computers = ["old", "new", "pending"].map { id in
            var machine = Machine(id: id, name: id, kind: "node", online: true)
            machine.manager = "first"
            if id == "pending" { machine.trust = "pending" }
            return machine
        }
        return String(decoding: try! JSONEncoder().encode(["machines": computers]), as: UTF8.self)
    }

    private actor Hub {
        var replies: [String]
        var requests: [LocalRequest] = []
        private var intercept: (@MainActor @Sendable () async -> Void)?

        init(_ replies: [String]) { self.replies = replies }

        func queue(_ reply: String, beforeReply: (@MainActor @Sendable () async -> Void)? = nil) {
            replies.append(reply)
            intercept = beforeReply
        }

        func send(_ request: LocalRequest) async throws -> Data {
            requests.append(request)
            guard !replies.isEmpty else { throw APIError(status: 501, message: "Unexpected request") }
            let next = replies.removeFirst()
            let hook = intercept
            intercept = nil
            await hook?()
            if let status = Int(next) { throw APIError(status: status, message: "Unavailable") }
            return Data(next.utf8)
        }
    }

    private struct Reference {
        var seed: UInt64
        var digest: String?
        var state: String?
        var recent: String?
        var requests = 0

        mutating func draw(_ limit: UInt64) -> Int {
            seed = seed &* 6364136223846793005 &+ 1
            return Int((seed >> 32) % limit)
        }

        mutating func receive(_ next: String) {
            digest = nil
            state = next
            recent = next
            requests += 1
        }

        @MainActor func check(_ wizard: AssistantMigrationModel, hub: Hub) async {
            #expect(wizard.plan?.planDigest == digest)
            #expect(wizard.batch?.state.rawValue == state)
            #expect(wizard.recent?.state.rawValue == recent)
            #expect((wizard.batch?.canRetry == true) == (state == "partial"))
            #expect((wizard.batch?.canUndo == true) == (state == "completed"))
            #expect(!wizard.busy && !wizard.unsupported)
            #expect(await hub.requests.count == requests)
        }
    }

    @Test(arguments: [UInt64(48620), 17, 101, 773])
    func seededMigrationHistory(seed: UInt64) async throws {
        var reference = Reference(seed: seed)
        let hub = Hub(["{}", machines])
        let wizard = model(hub)
        await wizard.run()
        reference.requests = 2
        await reference.check(wizard, hub: hub)
        var keys = Set<String>()
        for round in 0..<(2 + reference.draw(4)) {
            if round == 0 || reference.draw(2) == 0 {
                wizard.setup()
                reference.digest = nil
                wizard.includeOtherConversations = true
                wizard.includeFiles = reference.draw(2) == 1
                await reference.check(wizard, hub: hub)
                wizard.preview()
                reference.digest = "all"
            } else {
                wizard.toggle(try #require(wizard.plan?.conversations.first { $0.id == "optional" }))
                reference.digest = reference.digest == "all" ? "main" : "all"
            }
            let optional = reference.digest == "all"
            let preview = plan(optional: optional).replacingOccurrences(of: #""include_files":false"#,
                                                                       with: "\"include_files\":\(wizard.includeFiles)")
            await hub.queue("{\"plan\":\(preview)}")
            await wizard.run()
            reference.requests += 1
            await reference.check(wizard, hub: hub)
            var key: String?
            for _ in 0..<(2 + reference.draw(3)) {
                await hub.queue("503") {
                    let revision = wizard.revision
                    wizard.confirm()
                    await wizard.run()
                    #expect(wizard.busy && wizard.revision == revision)
                }
                wizard.confirm()
                await wizard.run()
                reference.requests += 1
                await reference.check(wizard, hub: hub)
                #expect(wizard.failed)
                let data = try #require(await hub.requests.last?.body)
                let body = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
                let sent = try #require(body["request_id"] as? String)
                if let key { #expect(sent == key) } else { #expect(keys.insert(sent).inserted) }
                key = sent
                #expect(body["plan_digest"] as? String == reference.digest)
                #expect(body["conversation_ids"] as? [String] == (optional ? ["main", "optional"] : ["main"]))
                #expect(body["include_files"] as? Bool == wizard.includeFiles)
            }
        }
        await hub.queue("{\"batch\":\(batch("executing"))}")
        wizard.confirm()
        await wizard.run()
        reference.receive("executing")
        await reference.check(wizard, hub: hub)
        for result in ["partial", "completed", "undone"] {
            for _ in 0..<reference.draw(3) {
                await hub.queue("{\"batch\":\(batch(try #require(reference.state)))}")
                reference.requests += 1
            }
            await hub.queue("{\"batch\":\(batch(result))}")
            await wizard.poll()
            reference.receive(result)
            await reference.check(wizard, hub: hub)
            wizard.setup()
            reference.state = nil
            await reference.check(wizard, hub: hub)
            wizard.restore()
            reference.state = reference.recent
            await reference.check(wizard, hub: hub)
            if result != "partial" { wizard.retry() }
            if result != "completed" { wizard.undo() }
            await wizard.run()
            await wizard.poll()
            await reference.check(wizard, hub: hub)
            if result == "undone" { break }
            let next = result == "partial" ? "executing" : "undoing"
            await hub.queue("{\"batch\":\(batch(next))}")
            if result == "partial" { wizard.retry() } else { wizard.undo() }
            await wizard.run()
            reference.receive(next)
            await reference.check(wizard, hub: hub)
        }
    }

    @Test(arguments: [UInt64(48620), 773])
    func delayedPollHistories(seed: UInt64) async throws {
        @MainActor final class Selection {
            var manager = "first"
            var polling: Task<Void, Never>?
        }
        var reference = Reference(seed: seed)
        var outcomes = ["completed", "partial", "failed", "undone", "undo_partial"]
        while !outcomes.isEmpty {
            let index = reference.draw(UInt64(outcomes.count))
            let result = outcomes.remove(at: index)
            let selection = Selection()
            let hub = Hub(["{\"batches\":[\(batch("completed")),\(batch("executing"))]}", machines])
            let api = APIClient(config: config, transport: { try await hub.send($0) }).manager(scope.manager)
            let wizard = AssistantMigrationModel(owner: .init(scope: scope, config: config), api: api, source: "old",
                interval: .zero, current: { selection.manager == "first" }, refresh: { nil })
            await wizard.run()
            reference.requests = 1
            reference.receive("executing")
            await reference.check(wizard, hub: hub)
            let stale = "{\"batch\":\(batch("undoing"))}"
            let fresh = "{\"batch\":\(batch(result))}"
            let switchManager = result == "completed" || result == "partial"
            await hub.queue(stale) {
                if switchManager {
                    selection.manager = "second"
                } else {
                    selection.polling?.cancel()
                    await hub.queue(fresh)
                    await Task { await wizard.poll() }.value
                }
            }
            selection.polling = Task { await wizard.poll() }
            await selection.polling?.value
            selection.polling = nil
            reference.requests += 1
            if !switchManager { reference.receive(result) }
            await reference.check(wizard, hub: hub)
            await wizard.poll()
            if reference.state != "partial" { wizard.retry() }
            if reference.state != "completed" { wizard.undo() }
            await wizard.run()
            await reference.check(wizard, hub: hub)
        }
    }

    private func model(_ hub: Hub, refresh: @escaping () async -> String? = { nil }) -> AssistantMigrationModel {
        let api = APIClient(config: config, transport: { try await hub.send($0) }).manager(scope.manager)
        return AssistantMigrationModel(owner: .init(scope: scope, config: config), api: api, source: "old",
                                       interval: .zero, current: { true }, refresh: refresh)
    }

    @Test func wireStatesDatesAndMissingLists() throws {
        for state in MigrationBatch.State.allCases {
            let data = Data("{\"batch\":\(batch(state.rawValue))}".utf8)
            let value = try #require(MigrationReply.decode(data).batch)
            #expect(value.state == state)
            #expect(state.active == (state == .executing || state == .undoing))
            #expect(abs(value.updatedAt.timeIntervalSince(value.createdAt) - 1.123) < 0.002)
            #expect(value.steps.isEmpty && value.plan.tasks.isEmpty && value.plan.files.isEmpty)
            #expect(value.plan.spaces.isEmpty && value.plan.counts.isEmpty)
            #expect(value.plan.blockers.isEmpty && value.plan.notices.isEmpty)
        }
        for status in MigrationItem.Status.allCases {
            let decoded = try JSONDecoder().decode(MigrationItem.self, from: Data(item("step", status: status.rawValue).utf8))
            #expect(decoded.status == status)
            #expect(decoded.selectable == (status == .ready || status == .busy))
            #expect(decoded.failure == [.failed, .inDoubt, .restoreFailed].contains(status))
        }
        let empty = plan(blocked: true).replacingOccurrences(of: #""conversations":"#, with: #""conversations":null,"ignored":"#)
        let reply = try MigrationReply.decode(Data("{\"plan\":\(empty)}".utf8))
        #expect(reply.plan?.conversations.isEmpty == true)
        #expect(reply.plan?.executable == false)
        #expect(reply.batches.isEmpty)
    }

    @Test(arguments: [404, 405, 501, 503]) func oldServer(_ status: Int) async {
        let wizard = model(Hub([String(status)]))
        await wizard.run()
        #expect(wizard.unsupported == (status != 503))
        #expect(wizard.failed == (status == 503))
    }

    @Test func hiddenUntilExplicitlyEnabled() throws {
        let region = try #require(SecondaryPlacementRegion.registrations(on: .iPhone).first {
            $0.id == AssistantMigrationPlacement.region.id
        })
        func shown(_ entries: [UIPlacementResolvedEntry]) -> Bool {
            AssistantMigrationPlacement.move.shows(in: UIPlacementProjection(
                resolved: .init(regionId: region.id, entries: entries), scope: .iPhone, region: region))
        }
        let entry = AssistantMigrationPlacement.move.id
        #expect(!AssistantMigrationPlacement.move.shows(in: nil))
        #expect(!shown([]))
        #expect(!shown([.init(id: entry, visibility: .pinned, source: .released)]))
        #expect(!shown([.init(id: entry, visibility: .hidden, source: .override)]))
        #expect(shown([.init(id: entry, visibility: .more, source: .override)]))
    }

    @Test(arguments: [AppleUIPlacementScope.iPhone, .iPad])
    func layoutEditorRoundTrip(device: AppleUIPlacementScope) async throws {
        struct Document: Encodable {
            let layout: UIPlacementLayout
            let recommendation: UIPlacementRecommendation
        }
        let action = AssistantMigrationPlacement.move
        let region = try #require(SecondaryPlacementRegion.registrations(on: device).first {
            $0.id == AssistantMigrationPlacement.region.id
        })
        let released = try #require(UIPlacementsReleasedGen.regions[region.id.rawValue]?[device.rawValue])
        #expect(released.entries == [UIPlacementReleasedEntry(id: action.rawValue, visibility: .hidden)])
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub", managerId: UIPlacementManagerID("layout"))
        let target = UIPlacementTarget(scope: UIPlacementScope(device.rawValue), regionId: region.id, id: action.id)
        let baseline = UIPlacementBucket(scope: target.scope, regionId: region.id, entries: [
            UIPlacementEntry(id: action.id, binding: UIPlacementBinding(hosts: ["web", "ios"]), visibility: .hidden)
        ])
        let recommendation = UIPlacementRecommendation(digest: "digest", baseline: [baseline])
        var layout = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("initial"), baseline: [baseline])
        let reader = UIPlacementReader(scope: device, region: region)
        var patches: [UIPlacementPatch] = []
        await reader.hello(UIPlacementHello(features: [UIPlacementHello.feature], owner: owner), write: { patch in
            patches.append(patch)
            layout.revision = UIPlacementRevision("saved-\(patches.count)")
            layout.overrides = patches.count == 1 ? [UIPlacementBucket(scope: target.scope, regionId: region.id,
                entries: [UIPlacementEntry(id: action.id, visibility: .pinned)])] : []
            return try JSON.encoder.encode(UIPlacementReceipt(layout: layout))
        }) { try JSON.encoder.encode(Document(layout: layout, recommendation: recommendation)) }?.value
        #expect(!action.shows(in: reader.projection))
        #expect(reader.editor(for: action.id, in: region.id).visibilities.contains(.pinned))
        await reader.edit(.setVisibility(.pinned), entry: action.id, in: region.id)
        #expect(patches.first?.operations == [.setVisibility(.init(target: target, visibility: .pinned))])
        #expect(action.shows(in: reader.projection))
        await reader.edit(.restoreDefault, entry: action.id, in: region.id)
        #expect(patches.count == 2)
        #expect(patches.last?.operations == [.clearOverride(.init(target: target, leaf: .visibility))])
        #expect(!action.shows(in: reader.projection))
        #expect(!reader.editor(for: action.id, in: region.id).hasOverride)
    }

    @Test func staleScopeCannotPublish() async {
        @MainActor final class Selection {
            var owner: AssistantMigrationModel.Owner
            init(_ owner: AssistantMigrationModel.Owner) { self.owner = owner }
        }
        let original = AssistantMigrationModel.Owner(scope: scope, config: config)
        let selection = Selection(original)
        let data = Data("{\"batches\":[\(batch("executing"))]}".utf8)
        let api = APIClient(config: config, transport: { _ in
            await MainActor.run { selection.owner = .init(scope: .init(group: "", manager: "second"), config: nil) }
            return data
        })
        let wizard = AssistantMigrationModel(owner: original, api: api, source: "old",
                                             current: { selection.owner == original }, refresh: { nil })
        await wizard.run()
        #expect(wizard.batch == nil && wizard.recent == nil && !wizard.failed)
        var changed = config
        changed.token = "replacement"
        #expect(original != .init(scope: scope, config: changed))
    }

    @Test func exactSelectionAndIdempotency() async throws {
        let hub = Hub([#"{"batches":null}"#, machines, "{\"plan\":\(plan())}", "503", "503",
                       "{\"plan\":\(plan(optional: false))}", "{\"batch\":\(batch("executing"))}"])
        let wizard = model(hub)
        await wizard.run()
        #expect(wizard.target == "new" && wizard.candidates.count == 1)
        wizard.includeOtherConversations = true
        wizard.preview()
        await wizard.run()
        let items = try #require(wizard.plan?.conversations)
        #expect(items.count == 3)
        wizard.toggle(items[0])
        wizard.toggle(items[2])
        #expect(!wizard.busy)
        for _ in 0..<2 {
            wizard.confirm()
            await wizard.run()
            #expect(wizard.failed)
        }
        wizard.toggle(items[1])
        await wizard.run()
        wizard.confirm()
        await wizard.run()
        let requests = await hub.requests
        #expect(requests.allSatisfy { $0.headers[APIClient.managerHeader] == "first" })
        let bodies = try requests.filter { $0.method == "POST" }.map { request in
            try #require(JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
        }
        try #require(bodies.count == 5)
        #expect(bodies[0]["conversation_ids"] == nil)
        #expect(bodies[1]["conversation_ids"] as? [String] == ["main", "optional"])
        #expect(bodies[1]["include_other_conversations"] as? Bool == true)
        #expect(bodies[1]["plan_digest"] as? String == "all")
        #expect(bodies[1]["request_id"] as? String == bodies[2]["request_id"] as? String)
        #expect(bodies[4]["request_id"] as? String != bodies[2]["request_id"] as? String)
        #expect(bodies[4]["conversation_ids"] as? [String] == ["main"])
        #expect(bodies[3]["include_other_conversations"] as? Bool == true)
        #expect(bodies[4]["include_other_conversations"] as? Bool == true)
        #expect(bodies[4]["plan_digest"] as? String == "main")
        #expect(wizard.batch?.state == .executing)
    }

    @Test func changeDefaultDoesNotStartMigrationOrReplayOnReappearance() async {
        let hub = Hub(["{}", machines])
        let api = APIClient(config: config, transport: { try await hub.send($0) }).manager(scope.manager)
        var writes: [String] = []
        let wizard = AssistantMigrationModel(owner: .init(scope: scope, config: config), api: api, source: "old",
                                             current: { true }, refresh: { nil }, changeDefault: { target in
            writes.append(target)
            return target
        })
        await wizard.run()
        #expect(writes.isEmpty)
        wizard.setDefaultOnly()
        await wizard.run()
        await wizard.run()
        #expect(writes == ["new"])
        #expect(wizard.source == "new" && wizard.defaultChanged && wizard.batch == nil)
    }

    @Test func cancellingAnActivePollStopsRequests() async {
        let hub = Hub(["{\"batches\":[\(batch("executing"))]}", machines])
        let api = APIClient(config: config, transport: { try await hub.send($0) }).manager(scope.manager)
        let wizard = AssistantMigrationModel(owner: .init(scope: scope, config: config), api: api, source: "old",
                                             current: { true }, refresh: { nil })
        await wizard.run()
        let polling = Task { await wizard.poll() }
        await Task.yield()
        polling.cancel()
        await polling.value
        let count = await hub.requests.count
        #expect(count == 2 && !wizard.failed)
    }

    @Test func recoverPollRetryAndUndo() async {
        let hub = Hub(["{\"batches\":[\(batch("executing"))]}", machines, "503", "{\"batch\":\(batch("partial"))}",
                       "{\"batch\":\(batch("completed", step: "succeeded"))}", "{\"batch\":\(batch("undoing"))}",
                       "{\"batch\":\(batch("undone", step: "undone"))}"])
        var refreshed = 0
        let wizard = model(hub) { refreshed += 1; return refreshed == 1 ? "new" : "old" }
        await wizard.run()
        #expect(wizard.batch?.state == .executing)
        await wizard.poll()
        #expect(wizard.batch?.canRetry == true && !wizard.failed)
        wizard.retry()
        await wizard.run()
        #expect(wizard.batch?.canUndo == true && wizard.source == "new")
        wizard.setup()
        wizard.restore()
        wizard.undo()
        await wizard.run()
        #expect(wizard.batch?.state == .undoing)
        await wizard.poll()
        #expect(wizard.batch?.state == .undone && wizard.batch?.filesPreserved == true)
        #expect(refreshed == 2 && wizard.source == "old")
        let requests = await hub.requests
        #expect(requests.map(\.path) == [root, "/api/v1/machines", root + "/move", root + "/move",
                                        root + "/move/retry", root + "/move/undo", root + "/move"])
    }
}
