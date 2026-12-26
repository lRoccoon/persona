import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct MessageReactionTests {
    private typealias Wire = MessageReactions
    private let key = SessionKey(machineID: "machine", sessionID: "chat")

    private func scope(readOnly: Bool = false) -> ReactionScope {
        ReactionScope(key: key, manager: nil,
                      authority: ServerConfig(url: URL(string: "https://example.com")!, token: "fixture"), readOnly: readOnly)
    }

    @Test func contractAndSegmentProof() throws {
        let proof = String(repeating: "a", count: 32)
        #expect(try Wire.path(machine: "a/b", session: "c#d") == "/api/v1/sessions/a%2Fb/c%23d/reactions")
        #expect(Wire.verified(item: "line2#0", fingerprint: proof))
        #expect(Wire.verified(item: "segment:part:line2#0", fingerprint: "segment:part:" + proof))
        for bad in ["", proof, "segment:other:" + proof, "segment:part:" + proof + "a", "segment:part:z" + proof.dropLast()] {
            #expect(!Wire.verified(item: "segment:part:line2#0", fingerprint: String(bad)))
        }
        #expect(StarredSource(machine: "m", session: "s", item: "line2#0", conversation: .assistant, fingerprint: proof).isVerified)
        let change = Wire.Change(history: "h", item: "i", key: "yes", fingerprint: proof, expected: 8)
        let json = try JSONDecoder().decode(JSONValue.self, from: JSONEncoder().encode(change))
        #expect(json["expected_item_revision"]?.int == 8)
        #expect(json["op_id"]?.string == change.op_id)
        #expect(json["history"]?.string == "h")
        #expect(json["source_fingerprint"]?.string == proof)
        #expect(MessageFooterPlacement.react.nativeVisibility == .hidden)
        #expect(ReactionCatalog.quick.count == 7)
        #expect(Set(ReactionCatalog.quick + ReactionCatalog.more) == Set(ReactionCatalog.names.keys))
        #expect(ReactionCatalog.names.count == 15)
    }

    @Test func ownerRequestsIncludeTheManagerAndDeleteBody() async throws {
        let hub = FakeHub()
        let api = hub.client.manager("one")
        let path = try Wire.path(machine: "machine", session: "chat")
        hub.on("GET", path, json: #"{"history":"h","revision":0,"can_write":true,"items":null}"#)
        let page = try await api.messageReactions(path, cursor: "page")
        #expect(page.can_write)
        for method in ["PUT", "DELETE"] {
            let change = Wire.Change(history: "h", item: "i", key: "yes", fingerprint: "", expected: 1)
            hub.on(method, path) { request in
                #expect(request.headers[APIClient.managerHeader] == "one")
                let data = try #require(request.body)
                let body = try JSONDecoder().decode(JSONValue.self, from: data)
                #expect(body["op_id"]?.string == change.op_id)
                return Data(#"{"history":"h","base_revision":1,"revision":2,"changed":true,"replayed":false}"#.utf8)
            }
            _ = try await api.updateMessageReaction(path, change: change, remove: method == "DELETE")
        }
        #expect(hub.requests.first?.query["cursor"] == "page")
    }

    @Test func socketScope() throws {
        let data = Data(#"{"type":"assistant_message_reactions","machine_id":"machine","session_id":"chat","revision":8,"history":"h","manager":"one"}"#.utf8)
        let event = try #require(ServerEvent.decode(data))
        guard case .messageReactions(let session, let manager, let history, let revision) = event.stamped("other") else {
            Issue.record("Missing reaction event")
            return
        }
        #expect(session.group == "other")
        #expect(manager == "one")
        #expect(history == "h")
        #expect(revision == 8)
        #expect(Wire.matches(manager: "one", event: "", defaultID: "one"))
        #expect(!Wire.matches(manager: "two", event: nil, defaultID: "one"))
        #expect(!Wire.matches(manager: "two", event: "", defaultID: nil))
    }

    private func page(_ revision: Int, key: String = "ok", cursor: String = "", writable: Bool = true) throws -> Wire.Page {
        let data = #"{"history":"h","revision":\#(revision),"can_write":\#(writable),"items":[{"item_id":"i","key":"\#(key)","actor":"owner","revision":\#(revision)}],"next_cursor":"\#(cursor)"}"#
        return try JSONDecoder().decode(Wire.Page.self, from: Data(data.utf8))
    }

    private func receipt(_ revision: Int, key: String, item: String = "i") throws -> Wire.Receipt {
        let data = #"{"history":"h","revision":\#(revision),"base_revision":\#(revision - 1),"changed":true,"replayed":false,"item":{"item_id":"\#(item)","key":"\#(key)","actor":"owner","revision":\#(revision)}}"#
        return try JSONDecoder().decode(Wire.Receipt.self, from: Data(data.utf8))
    }

    @Test func staleCursorRestartsAndReadOnlyStillShowsMarks() async {
        var calls: [String?] = []
        let store = MessageReactionStore(scope: scope(readOnly: true), current: { true }, read: { cursor in
            calls.append(cursor)
            if calls.count == 1 { return try page(1, cursor: "next") }
            if cursor != nil { throw APIError(status: 409, message: "stale_snapshot") }
            return try page(2, key: "joy")
        }, write: { _, _ in Issue.record("Unexpected write"); throw CancellationError() })
        await store.refresh()
        #expect(calls == [nil, "next", nil])
        #expect(store.complete == 2)
        #expect(store.display("i", "").owner == "joy")
        #expect(!store.display("i", "").writable)
        store.choose(id: "i", fingerprint: "", key: "ok")
        #expect(!store.display("i", "").pending)
    }

    @Test func deniedAndTransientReadsHaveDifferentOutcomes() async {
        var status = 200
        let store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
            guard status < 400 else { throw APIError(status: status, message: "fixture") }
            return try page(1, writable: status == 200)
        }, write: { _, _ in throw CancellationError() })
        for code in [200, 503, 403, 201, 200] {
            status = code
            await store.refresh()
            #expect(store.display("i", "").writable == (code == 200 || code == 503))
        }
    }

    private func settle(_ store: MessageReactionStore) async throws {
        try await waitUntil { !store.display("i", "").pending }
    }

    @Test func gapAndLostResponseRetryOneOperation() async throws {
        var ops: [String] = []
        var reads = 0
        let store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
            reads += 1
            if reads > 1 { throw APIError(status: 503, message: "offline") }
            return try page(1)
        }, write: { change, remove in
            #expect(!remove)
            #expect(change.expected_item_revision == 1)
            ops.append(change.op_id)
            if ops.count == 1 { throw URLError(.timedOut) }
            return try receipt(4, key: change.key)
        })
        await store.refresh()
        store.choose(id: "i", fingerprint: "", key: "heart")
        try await settle(store)
        #expect(ops.count == 2 && Set(ops).count == 1)
        #expect(store.display("i", "").owner == "heart")
        #expect(store.display("i", "").writable)
        #expect(!store.failed && store.complete == 1)
    }

    @Test(arguments: [false, true])
    func transientWriteFailureDependsOnRefresh(confirmed: Bool) async throws {
        var reads = 0
        let store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
            reads += 1
            if reads == 1 { return try page(1) }
            guard confirmed else { throw APIError(status: 503, message: "offline") }
            return try page(2, key: "heart")
        }, write: { _, _ in throw APIError(status: 503, message: "unavailable") })
        await store.refresh()
        store.choose(id: "i", fingerprint: "", key: "heart")
        try await settle(store)
        #expect(reads == 2)
        #expect(store.display("i", "").owner == (confirmed ? "heart" : "ok"))
        #expect(store.failed == !confirmed)
    }

    @Test func failedRefreshPreservesNewerTap() async throws {
        var store: MessageReactionStore!
        var reads = 0
        store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
            reads += 1
            if reads == 1 { return try page(1) }
            store.choose(id: "i", fingerprint: "", key: "joy")
            throw URLError(.notConnectedToInternet)
        }, write: { change, _ in
            if change.key == "heart" { throw URLError(.timedOut) }
            return try receipt(2, key: change.key)
        })
        defer { store = nil }
        await store.refresh()
        store.choose(id: "i", fingerprint: "", key: "heart")
        try await settle(store)
        #expect(store.display("i", "").owner == "joy")
        #expect(!store.failed)
    }

    @Test func oldFailureCannotClearSameKeyRetap() async throws {
        var store: MessageReactionStore!
        var writes = 0
        store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in try page(1) }, write: { change, _ in
            writes += 1
            if writes == 1 {
                store.choose(id: "i", fingerprint: "", key: "joy")
                store.choose(id: "i", fingerprint: "", key: "heart")
                throw APIError(status: 409, message: "reaction_conflict")
            }
            return try receipt(2, key: change.key)
        })
        await store.refresh()
        store.choose(id: "i", fingerprint: "", key: "heart")
        try await settle(store)
        #expect(writes == 2)
        #expect(store.display("i", "").owner == "heart")
        #expect(!store.failed)
        store = nil
    }

    private func waitUntil(_ ready: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(5))
        while !ready(), ContinuousClock.now < deadline { await Task.yield() }
        try #require(ready())
    }

    @Test func conflictWaitsForSnapshotAfterInflightRead() async throws {
        for retap in [false, true] {
            var store: MessageReactionStore!
            var reads = 0
            var held: CheckedContinuation<Void, Never>?
            var revisions: [Int64] = []
            store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
                reads += 1
                if reads == 2 {
                    await withCheckedContinuation { held = $0 }
                    return try page(1)
                }
                return reads == 1 ? try page(1) : try page(2, key: "joy")
            }, write: { change, _ in
                revisions.append(change.expected_item_revision)
                if revisions.count == 1 {
                    if retap { store.choose(id: "i", fingerprint: "", key: "done") }
                    throw APIError(status: 409, message: "reaction_conflict")
                }
                return try receipt(3, key: change.key)
            })
            await store.refresh()
            let reconnect = Task { await store.refresh() }
            try await waitUntil { held != nil }
            store.invalidate(history: "h", revision: 1)
            store.choose(id: "i", fingerprint: "", key: "heart")
            try await waitUntil { !revisions.isEmpty }
            #expect(store.display("i", "").pending)
            #expect(!store.failed)
            held?.resume()
            _ = await reconnect.value
            try await settle(store)
            #expect(reads == 3)
            #expect(revisions == (retap ? [1, 2] : [1]))
            #expect(store.display("i", "").owner == (retap ? "done" : "joy"))
            #expect(!store.failed)
            store = nil
        }
    }

    @Test func reorderedReceiptsCompareOnlyAfterTheCompleteSnapshot() async throws {
        for overwritten in [false, true] {
            var first: CheckedContinuation<Void, Never>?
            var snapshot: CheckedContinuation<Void, Never>?
            var requests: [Wire.Change] = []
            var reads = 0
            let store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in
                reads += 1
                if reads == 1 { return try page(1) }
                if reads == 2 { await withCheckedContinuation { snapshot = $0 } }
                let row = overwritten ? #"{"item_id":"i","key":"done","actor":"owner","revision":4}"#
                                      : #"{"item_id":"i","key":"heart","actor":"owner","revision":2}"#
                let json = #"{"history":"h","revision":\#(overwritten ? 4 : 3),"can_write":true,"items":[\#(row),{"item_id":"j","key":"joy","actor":"owner","revision":3}]}"#
                return try JSONDecoder().decode(Wire.Page.self, from: Data(json.utf8))
            }, write: { change, _ in
                requests.append(change)
                if requests.count == 1 { await withCheckedContinuation { first = $0 } }
                if change.item_id == "j" { return try receipt(3, key: change.key, item: "j") }
                return try receipt(change.key == "heart" ? 2 : 4, key: change.key)
            })
            await store.refresh()
            store.choose(id: "i", fingerprint: "", key: "heart")
            try await waitUntil { first != nil }
            store.choose(id: "i", fingerprint: "", key: "yes")
            store.choose(id: "j", fingerprint: "", key: "joy")
            try await waitUntil { snapshot != nil }
            first?.resume()
            snapshot?.resume()
            try await settle(store)
            #expect(requests.map(\.item_id) == (overwritten ? ["i", "j"] : ["i", "j", "i"]))
            #expect(requests.last?.expected_item_revision == (overwritten ? 0 : 2))
            #expect(store.display("i", "").owner == (overwritten ? "done" : "yes"))
            #expect(store.display("j", "").owner == "joy")
            #expect(!store.failed)
        }
    }

    @Test func inactiveWriterReleasesPendingOnSuccessFailureAndRecovery() async throws {
        for stage in 0...2 {
            var active = true
            var reads = 0
            var writes = 0
            let store = MessageReactionStore(scope: scope(), current: { active }, read: { _ in
                reads += 1
                if stage == 2 && reads == 2 { active = false }
                return try page(1)
            }, write: { change, _ in
                writes += 1
                if writes == 1 {
                    if stage != 2 { active = false }
                    if stage != 0 { throw APIError(status: 409, message: "reaction_conflict") }
                }
                return try receipt(2, key: change.key)
            })
            await store.refresh()
            store.choose(id: "i", fingerprint: "", key: "heart")
            try await settle(store)
            active = true
            store.choose(id: "i", fingerprint: "", key: "joy")
            try await settle(store)
            #expect(writes == 2)
            #expect(store.display("i", "").owner == "joy")
            #expect(!store.failed)
        }
    }

    @Test func authenticatedRotationKeepsSessionAndUsesCurrentPins() async throws {
        let hub = FakeHub()
        let group = UUID().uuidString
        var config = scope().authority
        let initial = try #require(HubTLSPin(String(repeating: "A", count: 43)))
        config.spkiPin = initial
        let next = try #require(HubTLSPin("aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"))
        config.spkiPinNext = next
        let pins = PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group))
        let link = HubLink(group: group, config: config, pins: pins)
        link.transportForTests = hub.client.transport
        link.live.adoptRoute(config)
        var hello = HubHello()
        hello.features = [Wire.feature]
        link.received(hello)
        let path = try Wire.path(machine: "machine", session: "chat")
        hub.on("GET", path, json: #"{"history":"h","revision":1,"can_write":true,"items":[]}"#)
        let store = try #require(link.reactionSessions.open(scope(), hub: link))
        let api = link.api.pinReactionAuthority()
        await store.refresh()
        #expect(store.matches(nil) && store.matches("h"))
        #expect(!store.matches("another"))
        link.syncActivePins(from: config, to: next, next: nil)
        #expect(link.config.spkiPin == next && link.config.spkiPinNext == nil)
        #expect(link.reactionSessions.credential == link.config)
        #expect(link.surfaceCapabilitiesConfig == link.config)
        let route = try await api.requestRoute?()
        #expect(route == link.config)
        let rotated = ReactionScope(key: key, manager: nil, authority: link.config.reactionAuthority, readOnly: false)
        #expect(link.reactionSessions.open(rotated, hub: link) === store)
        #expect(hub.sent("GET", path).count == 1)
        #expect(store.display("i", "").writable)
        await store.refresh()
        #expect(hub.sent("GET", path).count == 2)
        config.token = "another"
        link.live.adoptRoute(config)
        #expect(!store.display("i", "").writable)
        await #expect(throws: CancellationError.self) { _ = try await api.requestRoute?() }
    }

    @Test func targetFiltersNonMessagesAndWithdrawsOnlyTheCurrentOwnerMark() async throws {
        var deletes = 0
        let store = MessageReactionStore(scope: scope(), current: { true }, read: { _ in try page(1) }, write: { change, remove in
            #expect(remove && change.key == "ok" && change.expected_item_revision == 1)
            deletes += 1
            let json = #"{"history":"h","base_revision":1,"revision":2,"changed":true,"replayed":false}"#
            return try JSONDecoder().decode(Wire.Receipt.self, from: Data(json.utf8))
        })
        await store.refresh()
        let item = Item(id: "i", seq: 1, role: "assistant", kind: .text, text: "Hello")
        var bar = MessageBarInfo(id: "i", text: "Hello", isUser: false, pending: false, starItem: item)
        let target = try #require(ReactionTarget(bar, store: store))
        bar.quiet = true
        #expect(ReactionTarget(bar, store: store) == nil)
        bar.quiet = false
        let mutations: [(inout Item) -> Void] = [
            { $0.from = "peer" }, { $0.isError = true }, { $0.modelRefusal = ModelRefusal(subtype: "refusal") },
            { $0.role = "user"; $0.injected = Injected(kind: "system", state: "wake", line: "Wake") },
        ]
        for change in mutations {
            var invalid = item
            change(&invalid)
            bar.starItem = invalid
            #expect(ReactionTarget(bar, store: store) == nil)
        }
        target.send("joy", onlyIfSelected: true)
        #expect(!target.display.pending)
        target.send("ok", onlyIfSelected: true)
        #expect(target.display.owner == nil)
        try await settle(store)
        #expect(deletes == 1)
        #expect(target.display.owner == nil)
    }

    @Test func readingStatusReservesOneRowEvenWithoutActions() {
        let statusHeight = MessageActionBar.selectRow
        for reading in [MessageLift.Reading.reading, .failed("Offline")] {
            for picker in [0, ReactionPicker.height(false), ReactionPicker.height(true)] {
                let cards = MessageLiftCards(pickerHeight: picker, rows: 0, stars: false, selects: false, reading: reading)
                let gap = picker > 0 ? Theme.Space.s : Theme.Space.flush
                #expect(cards.showsActions && cards.readingRow == reading)
                #expect(cards.minimumColumns == (picker > 0 ? 6 : 4))
                #expect(cards.spacing == gap)
                #expect(cards.height == picker + gap + statusHeight)
            }
        }
    }

    @Test func actionBarSeparatesOnlyAdjacentSections() {
        let row = MessageActionBar.selectRow
        let line = Theme.Size.hairline
        let cases: [(reading: Bool, stars: Bool, selects: Bool, height: CGFloat)] = [
            (false, false, false, 0),
            (true, false, false, row),
            (false, true, false, row),
            (false, false, true, row),
            (true, true, false, 2 * row + line),
            (true, false, true, 2 * row + line),
            (false, true, true, 2 * row + line),
            (true, true, true, 3 * row + 2 * line)
        ]
        for item in cases {
            for rows in 0...2 {
                let cards = MessageLiftCards(pickerHeight: 0, rows: rows, stars: item.stars, selects: item.selects,
                                             reading: item.reading ? .reading : nil)
                let columns = item.reading ? 4 : (item.stars || item.selects ? 3 : 1)
                #expect(cards.minimumColumns == columns)
                // All action rows form one section, with one divider if another section is present.
                let divider = rows > 0 && item.height > 0 ? line : 0
                let expected = CGFloat(rows) * MessageActionBar.height + item.height + divider
                #expect(cards.height == expected)
                #expect(cards.showsActions == (expected > 0))
            }
        }
    }

    @Test func wholeMessageRemovesStatusAndGapFromPickerOnlyLift() {
        let picker = ReactionPicker.height(false)
        let cards = MessageLiftCards(pickerHeight: picker, rows: 0, stars: false, selects: false, reading: .read("Full text"))
        #expect(cards.readingRow == nil && !cards.showsActions)
        #expect(cards.spacing == Theme.Space.flush && cards.height == picker)
    }

    @Test func pickerFitsCompactWidthAndReservesOnlyVisibleCards() {
        #expect(PinnedReactionPicker.width(compact: true) + 2 * Theme.Space.xs <= 320)
        #expect(PinnedReactionPicker.width(compact: false) == 8 * Theme.Size.tapTarget)
        for expanded in [false, true] {
            let picker = ReactionPicker.height(expanded)
            let only = MessageLiftCards(pickerHeight: picker, rows: 0, stars: false, selects: false)
            #expect(only.minimumColumns == 6)
            #expect(!only.showsActions && only.height == picker && only.spacing == 0)
            for (rows, stars, selects) in [(1, false, false), (0, true, false), (0, false, true)] {
                let both = MessageLiftCards(pickerHeight: picker, rows: rows, stars: stars, selects: selects)
                #expect(both.showsActions && both.spacing == Theme.Space.s)
                #expect(both.height == picker + Theme.Space.s + MessageActionBar.height(selects: selects, stars: stars, rows: rows))
            }
        }
    }
}
