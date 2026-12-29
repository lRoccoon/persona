import Foundation
import PersonaKit
import PersonaWire
import Testing
@testable import Persona

@MainActor
private final class DeferredGate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        isOpen = true
        let waiting = waiters
        waiters.removeAll()
        for waiter in waiting { waiter.resume() }
    }
}

/// Wave 5 PR 4 Apple live integration: wire/model/cache propagation of the optional U7 causal fields, live TasksStore
/// feed loading/pagination/reconnect, ChatLines causal merge holding cards ahead of user/assistant messages, deferred
/// rewind reconciliation on pagination and conversation switch, and clear floor mapping.
@MainActor
@Suite(.serialized)
struct ChatTimelineU7Tests {
    private func item(
        _ id: String, seq: Int, role: String, kind: ItemKind = .text, text: String? = nil, at: Date? = nil,
        causalSeq: Int? = nil, turnID: String? = nil
    ) -> Item {
        var item = Item(
            id: id, seq: seq, ts: at, role: role, kind: kind, text: text,
            toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil
        )
        item.causalSeq = causalSeq
        item.turnID = turnID
        return item
    }

    private func card(
        _ id: String, conversation: String = "c1", at: Date, kind: FeedItem.Kind = .notice,
        after: String? = nil, turnID: String? = nil, causalSeq: Int? = nil, causalEpoch: Int? = nil,
        ref: String? = nil, body: JSONValue? = nil
    ) -> FeedItem {
        FeedItem(
            id: id, conversation: conversation, at: at, kind: kind, ref: ref, body: body,
            afterItemID: after, turnID: turnID, causalSeq: causalSeq, causalEpoch: causalEpoch
        )
    }

    private func makeModel(folder: URL) throws -> AppModel {
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(
            stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) }, hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.forgetRestoredForTests()
        return model
    }

    private func sessionRow(
        machineID: String, sessionID: String, group: String = "", deleted: Bool = false
    ) throws -> Session {
        let rowJSON: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": deleted ? "Deleted chat" : "Chat",
            "assistant": true,
            "status": "idle",
            "state": "idle",
            "deleted": deleted,
            "archived": false,
        ]
        var row = try JSON.decoder.decode(
            Session.self, from: try JSONSerialization.data(withJSONObject: rowJSON)
        )
        row.group = group
        return row
    }

    // MARK: - Wire models, encoding and cache propagation

    @Test func wireModelsDecodeEncodeAndCacheCausalFields() throws {
        let feedJSON = #"""
        {"items":[
          {"id":"f1","conversation":"c1","at":"2027-01-15T10:00:01Z","kind":"notice",
           "turn_id":"turn-1","after_item_id":"u1#0","causal_seq":7,"causal_epoch":2,
           "body":{"text":"causal card"}},
          {"id":"legacy","conversation":"c1","at":"2027-01-15T10:00:02Z","kind":"notice",
           "body":{"text":"legacy card"}}
        ],"clear_floor_seq":41,"clear_floor_at":"2027-01-15T09:00:00Z"}
        """#
        let response = try JSON.decoder.decode(APIClient.FeedResponse.self, from: Data(feedJSON.utf8))
        #expect(response.clearFloorSeq == 41)
        #expect(response.clearFloorAt != nil)
        let causal = response.items[0]
        #expect(causal.turnID == "turn-1")
        #expect(causal.afterItemID == "u1#0")
        #expect(causal.causalSeq == 7)
        #expect(causal.causalEpoch == 2)
        #expect(causal.hasCausalFields)
        let legacy = response.items[1]
        #expect(legacy.turnID == nil && legacy.afterItemID == nil && legacy.causalSeq == nil && legacy.causalEpoch == nil)
        #expect(!legacy.hasCausalFields)

        // Encoding preserves the optional causal fields; an older hub's row round-trips without fabricating anchors.
        let encoded = try JSON.encoder.encode(causal)
        let decoded = try JSON.decoder.decode(FeedItem.self, from: encoded)
        #expect(decoded == causal)
        let legacyEncoded = try JSON.encoder.encode(legacy)
        let legacyDecoded = try JSON.decoder.decode(FeedItem.self, from: legacyEncoded)
        #expect(legacyDecoded == legacy)
        let legacyObject = try #require(
            JSONSerialization.jsonObject(with: legacyEncoded) as? [String: Any]
        )
        #expect(legacyObject["turn_id"] == nil)
        #expect(legacyObject["after_item_id"] == nil)
        #expect(legacyObject["causal_seq"] == nil)
        #expect(legacyObject["causal_epoch"] == nil)

        // A feed response from an older hub omits clear_floor_seq.
        let oldResponse = try JSON.decoder.decode(
            APIClient.FeedResponse.self, from: Data(#"{"items":[]}"#.utf8)
        )
        #expect(oldResponse.clearFloorSeq == nil)

        // Transcript items decode/encode the optional causal fields and derive only their documented effective sequence.
        let transcriptJSON = #"""
        {"items":[
          {"id":"u1#0","seq":1,"ts":"2027-01-15T10:00:00Z","role":"user","kind":"text","text":"hi",
           "causal_seq":6,"turn_id":"turn-1"},
          {"id":"a1#0","seq":2,"ts":"2027-01-15T10:00:01Z","role":"assistant","kind":"text","text":"hello"}
        ],"has_more":false,"clear_floor_seq":3}
        """#
        let itemsResponse = try JSON.decoder.decode(APIClient.ItemsResponse.self, from: Data(transcriptJSON.utf8))
        #expect(itemsResponse.clearFloorSeq == 3)
        let user = itemsResponse.items[0]
        #expect(user.causalSeq == 6)
        #expect(user.turnID == "turn-1")
        #expect(user.effectiveCausalSeq == 6)
        let assistant = itemsResponse.items[1]
        #expect(assistant.causalSeq == nil && assistant.turnID == nil)
        #expect(assistant.effectiveCausalSeq == 2, "legacy item falls back to its transcript seq, never epoch 0")
        let itemRoundTrip = try JSON.decoder.decode(Item.self, from: try JSON.encoder.encode(user))
        #expect(itemRoundTrip == user)
        #expect(itemRoundTrip.causalSeq == 6 && itemRoundTrip.turnID == "turn-1")

        // A live feed response frame (same decoder the WebSocket assistant_feed path uses) keeps both causal fields
        // and the clear floor.
        let framed = try JSON.decoder.decode(
            APIClient.FeedResponse.self,
            from: Data(#"{"items":[{"id":"f2","conversation":"c1","at":"2027-01-15T10:00:03Z","kind":"notice","turn_id":"t","after_item_id":"u1#0","causal_seq":8,"causal_epoch":3}],"clear_floor_seq":5}"#.utf8)
        )
        #expect(framed.items.first?.causalSeq == 8 && framed.items.first?.causalEpoch == 3)
        #expect(framed.items.first?.turnID == "t" && framed.items.first?.afterItemID == "u1#0")
        #expect(framed.clearFloorSeq == 5)

        // Local chat persistence keeps the optional causal fields and the clear floor across a disk round trip.
        let root = FileManager.default.temporaryDirectory.appending(path: "u7-cache-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let key = SessionKey(machineID: "m1", sessionID: "u7-cache")
        let cachedItems = [
            item("u1#0", seq: 1, role: "user", text: "hi", at: Date(timeIntervalSince1970: 1_800_000_000), causalSeq: 4, turnID: "turn-1"),
            item("a1#0", seq: 2, role: "assistant", text: "hello", at: Date(timeIntervalSince1970: 1_800_000_001), causalSeq: 4),
        ]
        ChatCache.save(key, items: cachedItems, hasMore: false, history: "h1", covered: 2, clearFloorSeq: 3, in: root)
        let loaded = try #require(ChatCache.load(key, in: root))
        #expect(loaded.clearFloorSeq == 3)
        #expect(loaded.items.count == 2)
        #expect(loaded.items[0].causalSeq == 4 && loaded.items[0].turnID == "turn-1")
        #expect(loaded.items[1].causalSeq == 4 && loaded.items[1].effectiveCausalSeq == 4)
    }

    // MARK: - TasksStore feed propagation across HTTP load, pagination, live frames and reconnect

    @Test func tasksStoreFeedCarriesCausalFieldsClearFloorAndTimelineState() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-feed-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let floorAt = "2027-01-15T08:00:00Z"
        var earlierRequests = 0
        hub.on("GET", feedPath) { request in
            let query = request.query
            if query["before_clear"] == "1" {
                earlierRequests += 1
                let json = #"""
                {"items":[
                  {"id":"c-old","conversation":"\#(conversation)","at":"2027-01-15T07:00:00Z","kind":"notice",
                   "turn_id":"turn-old","after_item_id":"u-old#0","causal_seq":2,"causal_epoch":1,
                   "body":{"text":"older"}}
                ],"clear_floor_seq":3,"clear_floor_at":"\#(floorAt)"}
                """#
                return Data(json.utf8)
            }
            let json = #"""
            {"items":[
              {"id":"c1","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice",
               "turn_id":"turn-1","after_item_id":"u1#0","causal_seq":7,"causal_epoch":2,
               "body":{"text":"causal card"}},
              {"id":"legacy","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice",
               "body":{"text":"legacy card"}}
            ],"clear_floor_seq":3,"clear_floor_at":"\#(floorAt)"}
            """#
            return Data(json.utf8)
        }

        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c1", "legacy"])
        let loadedCard = try #require(store.feeds[conversation]?.first { $0.id == "c1" })
        #expect(loadedCard.turnID == "turn-1")
        #expect(loadedCard.afterItemID == "u1#0")
        #expect(loadedCard.causalSeq == 7 && loadedCard.causalEpoch == 2)
        #expect(store.feeds[conversation]?.first { $0.id == "legacy" }?.hasCausalFields == false)
        #expect(store.feedClearFloorSeq(for: conversation) == 3)
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.hubCausal)
        #expect(timeline.inclusiveClearFloor == 4, "clear_floor = wire clear_floor_seq + 1")

        // Live WebSocket frame keeps its causal fields and advances the feed snapshot.
        let live = card(
            "c-live", conversation: conversation, at: t0.addingTimeInterval(3), after: "u2#0",
            turnID: "turn-2", causalSeq: 8, causalEpoch: 2, body: .object(["text": .string("live")])
        )
        store.received(live, group: "")
        let mergedLive = try #require(store.feeds[conversation]?.first { $0.id == "c-live" })
        #expect(mergedLive.causalSeq == 8 && mergedLive.afterItemID == "u2#0" && mergedLive.turnID == "turn-2")

        // Reconnect catch-up re-reads the same rows without losing causal fields or the clear floor.
        let reconnect = try #require(store.reconnected(api: hub.client).last)
        await reconnect.value
        #expect(store.feedClearFloorSeq(for: conversation) == 3)
        #expect(store.feeds[conversation]?.first { $0.id == "c1" }?.causalSeq == 7)
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).inclusiveClearFloor == 4)

        // Older-history pagination (before_clear=1) preserves causal fields in the earlier feed cache.
        do {
            try await store.loadEarlierFeed(conversation, api: hub.client)
        } catch {
            // The fake hub answers before_clear pages; a windowChanged refusal is a test failure.
            Issue.record("loadEarlierFeed threw \(error)")
        }
        #expect(earlierRequests >= 1)
        let older = try #require(store.feed(conversation, includeBeforeClear: true).first { $0.id == "c-old" })
        #expect(older.afterItemID == "u-old#0" && older.turnID == "turn-old" && older.causalSeq == 2)

        // Advancing the wire clear floor resets the superseded rewind/deferred/settled state (inclusive + 1).
        hub.on("GET", feedPath) { _ in
            Data(#"{"items":[],"clear_floor_seq":50,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let cleared = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await cleared.value
        #expect(store.feedClearFloorSeq(for: conversation) == 50)
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).inclusiveClearFloor == 51)
    }

    // MARK: - ChatLines causal merge: held cards never jump ahead and reconcile

    private func merged(
        _ items: [Item], feed: [FeedItem], timeline: U7.LiveTimeline,
        settled: Bool = true, error: Bool = false, hasMore: Bool = false,
        clearFloor: Int64? = nil, beforeClear: Bool = false, liveCardIDs: Set<String> = [],
        stateFeed: [FeedItem]? = nil, earliest: Date? = nil
    ) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let builder = ChatLines(openWork: [], foldSupervision: true, main: true)
        let lines = builder.build(blocks, live: nil)
        let projection = builder.projection(blocks, live: nil)
        // Mirror production ChatView: draw the feed through drawnFeed and the silent-round projection, while the
        // complete cached feed feeds the timeline's causal state.
        let drawnFeed = projection.feed(ChatLines.drawnFeed(feed), for: .timeline)
        let context = ChatLines.U7Context(
            items: items, timeline: timeline, settled: settled, error: error, hasMore: hasMore,
            clearFloor: clearFloor, beforeClear: beforeClear, liveCardIDs: liveCardIDs,
            stateFeed: stateFeed ?? drawnFeed
        )
        return ChatLines.mergeFeed(lines, drawnFeed, earliest: earliest, compactBackgroundSources: false, u7: context)
    }

    @Test func chatLinesHoldAnchoredCardUntilEchoAndNeverPlaceItAheadOfMessages() {
        let timeline = U7.LiveTimeline(conversation: "u7-merge-\(UUID().uuidString)")
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let u2 = item("u2#0", seq: 3, role: "user", text: "two", at: t0.addingTimeInterval(2), causalSeq: 2, turnID: "turn-2")
        let a2 = item("a2#0", seq: 4, role: "assistant", text: "second", at: t0.addingTimeInterval(3), causalSeq: 2)
        let u3 = item("u3#0", seq: 5, role: "user", text: "three", at: t0.addingTimeInterval(4), causalSeq: 3, turnID: "turn-3")
        let tokenCard = card(
            "f-turn2", conversation: "c", at: t0.addingTimeInterval(2.5), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 12, causalEpoch: 1,
            body: .object(["text": .string("card for turn two")])
        )
        // The hub emits the turn-2 card and the delayed user echo/transcript has not arrived yet.
        let beforeEcho = merged([u1, a1], feed: [tokenCard], timeline: timeline, settled: false)
        #expect(!beforeEcho.contains { $0.id == "feed-f-turn2" }, "held card must never render ahead of its user echo")

        // The user echo arrives with its assistant reply and next turn; the card resolves between turn 2 and turn 3.
        let afterEcho = merged([u1, a1, u2, a2, u3], feed: [tokenCard], timeline: timeline, settled: false)
        let ids = afterEcho.map(\.id)
        let cardIndex = ids.firstIndex(of: "feed-f-turn2")
        if let cardIndex {
            #expect(ids.firstIndex(of: "u2#0")! < cardIndex, "card never renders before its user echo")
            #expect(cardIndex < ids.firstIndex(of: "u3#0")!, "card stays before the next user turn")
            #expect(cardIndex > ids.firstIndex(of: "u2#0")!)
        }
        #expect(ids == ["u1#0", "a1#0", "u2#0", "a2#0", "feed-f-turn2", "u3#0"])
    }

    @Test func chatLinesKeepStampedAndLegacyCardsInTheirExchange() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let first = item("first#0", seq: 1, role: "user", text: "one", at: start, causalSeq: 1)
        let reply = item("reply#0", seq: 2, role: "assistant", text: "first", at: start.addingTimeInterval(1), causalSeq: 1)
        let next = item("next#0", seq: 3, role: "user", text: "two", at: start.addingTimeInterval(20), causalSeq: 2)
        let answer = item("answer#0", seq: 4, role: "assistant", text: "second", at: start.addingTimeInterval(25), causalSeq: 2)
        let last = item("last#0", seq: 5, role: "user", text: "three", at: start.addingTimeInterval(40), causalSeq: 3)
        let kinds: [FeedItem.Kind] = [.task, .plan, .routed, .view, .notice]
        let expected = [first.id, reply.id, "feed-task", "feed-plan", "feed-routed", "feed-view", "feed-notice"]
        for stamped in [true, false] {
            let timeline = U7.LiveTimeline(conversation: "c1")
            let feed = kinds.enumerated().map { index, kind in
                card(kind.rawValue, at: start.addingTimeInterval(Double(index + 2)), kind: kind,
                     turnID: stamped ? "one" : nil, causalSeq: stamped ? index + 1 : nil, causalEpoch: stamped ? 1 : nil)
            }
            func rows(_ items: [Item], settled: Bool) -> [String] {
                merged(items, feed: feed, timeline: timeline, settled: settled).map(\.id)
            }
            #expect(rows([first, reply], settled: false) == expected)
            #expect(rows([first, reply], settled: true) == expected)
            #expect(rows([first, reply, next], settled: false) == expected + [next.id])
            #expect(rows([first, reply, next, answer], settled: true) == expected + [next.id, answer.id])
            #expect(rows([first, reply, next, answer, last], settled: false) == expected + [next.id, answer.id, last.id])
            #expect(timeline.hubCausal == stamped)
            #expect(timeline.settledFallbackIDs.isEmpty)
        }
    }

    @Test func chronologicalWindowAndSkewRespectTheNextInput() {
        let timeline = U7.LiveTimeline(conversation: "c1")
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let older = item("older#0", seq: 1, role: "user", text: "old", at: start.addingTimeInterval(-14400), causalSeq: 1)
        let first = item("first#0", seq: 2, role: "user", text: "one", at: start, causalSeq: 2)
        let next = item("next#0", seq: 3, role: "user", text: "two", at: start.addingTimeInterval(10), causalSeq: 3)
        let feed = [
            card("late", at: start.addingTimeInterval(11), kind: .routed, causalSeq: 5, causalEpoch: 1),
            card("old", at: start.addingTimeInterval(-10800), kind: .task, causalSeq: 1, causalEpoch: 1),
            card("behind", at: start.addingTimeInterval(-10), after: first.id, causalSeq: 2, causalEpoch: 1),
            card("ahead", at: start.addingTimeInterval(15), after: first.id, causalSeq: 3, causalEpoch: 1),
            card("edge", at: start, after: "", causalSeq: 4, causalEpoch: 1),
            card("tie", at: start.addingTimeInterval(10), causalSeq: 6, causalEpoch: 1),
        ]
        let expected = [first.id, "feed-behind", "feed-edge", "feed-ahead", next.id, "feed-tie", "feed-late"]
        let partial = merged([first, next], feed: feed, timeline: timeline, settled: false, hasMore: true, earliest: start)
        #expect(partial.map(\.id) == expected)
        let full = merged([older, first, next], feed: feed, timeline: timeline)
        #expect(full.map(\.id) == [older.id, "feed-old"] + expected)
    }

    private struct PlacementFixture: Decodable {
        struct Card: Decodable {
            let id: String
            let causalSeq: Int
            let causalEpoch: Int
            let atMs: Double
            let afterItemId: String?

            enum CodingKeys: String, CodingKey {
                case id, causalSeq = "causal_seq", causalEpoch = "causal_epoch", atMs = "at_ms", afterItemId = "after_item_id"
            }
        }

        struct Case: Decodable {
            let name: String
            let hasMore: Bool
            let error: Bool
            let items: [JSONValue]
            let cards: [Card]
            let expectedOrder: [String]

            enum CodingKeys: String, CodingKey {
                case name, error, items, cards, hasMore = "has_more", expectedOrder = "expected_order"
            }

            /// The rows as the hub sends them. A message says its own id.
            func transcript(from start: Date) throws -> [Item] {
                try items.map { row in
                    let at = try #require(row["at_ms"]?.double)
                    var item = try JSON.decoder.decode(Item.self, from: JSONEncoder().encode(row))
                    item.ts = start.addingTimeInterval(at / 1000)
                    if item.text == nil { item.text = item.id }
                    return item
                }
            }

            /// Items that not every client gives a row of its own.
            var undrawn: Set<String> { Set(items.filter { $0["drawn"]?.bool == false }.compactMap { $0["id"]?.string }) }
        }

        let cases: [Case]

        static func load() throws -> PlacementFixture {
            let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            return try JSONDecoder().decode(PlacementFixture.self, from: Data(
                contentsOf: root.appendingPathComponent("spec/fixtures/chat-timeline/time_placement.json")
            ))
        }
    }

    /// The transcript items and cards the rows show, in order.
    private func shown(_ lines: [ChatLine]) -> [String] {
        lines.flatMap { line -> [String] in
            if case .feed(let card) = line.content { return [card.id] }
            return ChatLines.lineItems(line).map(\.id)
        }
    }

    /// The cases every client shares (`spec/fixtures/chat-timeline/README.md`), from raw items through the rows.
    @Test func timePlacementCasesReplayWithAndWithoutCausalFields() throws {
        let fixture = try PlacementFixture.load()
        #expect(fixture.cases.count >= 26)
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        for scenario in fixture.cases {
            let items = try scenario.transcript(from: start), undrawn = scenario.undrawn
            // Rows from before the hub stamped cards have no anchor either, and keep the same places.
            for stamped in scenario.cards.contains(where: { $0.afterItemId != nil }) ? [true] : [true, false] {
                let feed = scenario.cards.map { row in
                    card(row.id, at: start.addingTimeInterval(row.atMs / 1000), kind: .task, after: row.afterItemId,
                         causalSeq: stamped ? row.causalSeq : nil, causalEpoch: stamped ? row.causalEpoch : nil)
                }
                let rows = merged(items, feed: feed, timeline: U7.LiveTimeline(conversation: "c1"), error: scenario.error,
                                  hasMore: scenario.hasMore, earliest: scenario.hasMore ? items.first?.ts : nil)
                #expect(shown(rows).filter { !undrawn.contains($0) } == scenario.expectedOrder, "\(scenario.name), stamped: \(stamped)")
            }
        }
    }

    /// The main chat can hide finished supervision rounds. Their rows go before the cards are placed, and with them
    /// the only times after the cards.
    @Test func oldCardsStayAboveWakesWhenSupervisionRoundsAreHidden() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        var digest = item("digest#0", seq: 3, role: "user", text: "Synthetic digest", at: start.addingTimeInterval(80_000))
        digest.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        var wake = item("wake#0", seq: 5, role: "system", kind: .notice, text: "Check finished", at: start.addingTimeInterval(90_000))
        wake.wake = true
        // A subagent's report draws no notice: its reply is the first row of the exchange.
        var report = item("report#0", seq: 7, role: "user", kind: .toolResult, text: "Explore complete", at: start.addingTimeInterval(95_000))
        report.wake = true
        report.task = TaskNote(kind: "agent", status: "completed", title: "Explore")
        let items = [
            item("ask#0", seq: 1, role: "user", text: "Start", at: start),
            item("reply#0", seq: 2, role: "assistant", text: "Started", at: start.addingTimeInterval(5)),
            digest, item("quiet#0", seq: 4, role: "assistant", text: "Nothing new", at: start.addingTimeInterval(80_005)),
            wake, item("woken#0", seq: 6, role: "assistant", text: "It passed", at: start.addingTimeInterval(90_005)),
            report, item("explored#0", seq: 8, role: "assistant", text: "API Error: 500 Internal server error", at: start.addingTimeInterval(95_005)),
        ]
        let feed = [card("old", at: start.addingTimeInterval(10), kind: .task, causalSeq: 1, causalEpoch: 1),
                    card("anchored", at: start.addingTimeInterval(11), kind: .task, after: "ask#0", causalSeq: 2, causalEpoch: 1),
                    card("between", at: start.addingTimeInterval(92_000), kind: .task, causalSeq: 3, causalEpoch: 1)]
        let lines = ChatLines(openWork: [], foldSupervision: true, main: true)
            .build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
            .filter { !ChatLines.lineItems($0).contains { ["digest#0", "quiet#0"].contains($0.id) } }
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "c1"), settled: true)
        let rows = ChatLines.mergeFeed(lines, feed, u7: context).filter { if case .day = $0.content { false } else { true } }
        #expect(shown(rows) == ["ask#0", "reply#0", "old", "anchored", "wake#0", "woken#0", "between", "explored#0"])
    }

    /// A wake that reaches the owner's unanswered turn stays in its work row. The cards from before the wake go above the
    /// answer it brought, however the rows of that turn are shown, and no row moves for it.
    @Test func cardsFromBeforeAWakeStayAboveTheAnswerItBrought() throws {
        let scenario = try #require(try PlacementFixture.load().cases.first { $0.name == "a_wake_before_the_answer_starts_an_exchange" })
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let items = try scenario.transcript(from: start)
        let feed = scenario.cards.map {
            card($0.id, at: start.addingTimeInterval($0.atMs / 1000), kind: .task, after: $0.afterItemId, causalSeq: $0.causalSeq, causalEpoch: 1)
        }
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        #expect(blocks.count == 1)
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "c1"), settled: true)
        for builder in [ChatLines(openWork: []), ChatLines(openWork: ["w-u1"]), ChatLines(openWork: [], minimalReplies: true)] {
            let lines = builder.build(blocks, live: nil)
            let rows = ChatLines.mergeFeed(lines, feed, u7: context)
            #expect(rows.map(\.id).filter { !$0.hasPrefix("feed-") } == lines.map(\.id))
            let ids = rows.flatMap { line -> [String] in
                if case .feed(let card) = line.content { return [card.id] }
                if case .row(.assistant(let item)) = line.content { return [item.id] }
                return []
            }
            #expect(ids == ["c1", "c2", "c4", "a1", "c3"], "\(rows.map(\.id))")
        }
    }

    /// Opening a wake's work keeps its steps under it, below a card anchored to the message before the wake.
    @Test func openedStepsOfAWakeStayBelowTheEarlierAnchoredCard() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        var wake = item("wake#0", seq: 3, role: "system", kind: .notice, text: "Check finished", at: start.addingTimeInterval(100))
        wake.wake = true
        func tool(_ id: String, seq: Int, role: String, kind: ItemKind) -> Item {
            Item(id: id, seq: seq, ts: start.addingTimeInterval(100 + Double(seq)), role: role, kind: kind, text: "ok",
                 toolUseID: "call", toolName: "Bash", toolInput: nil, isError: nil, image: nil)
        }
        let items = [
            item("ask#0", seq: 1, role: "user", text: "Start", at: start),
            item("reply#0", seq: 2, role: "assistant", text: "Started", at: start.addingTimeInterval(5)),
            wake, tool("use#0", seq: 4, role: "assistant", kind: .toolUse), tool("result#0", seq: 5, role: "user", kind: .toolResult),
            item("woken#0", seq: 6, role: "assistant", text: "It passed", at: start.addingTimeInterval(120)),
        ]
        let feed = [card("anchored", at: start.addingTimeInterval(10), kind: .task, after: "ask#0", causalSeq: 2, causalEpoch: 1)]
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "c1"), settled: true)
        for open in [Set<String>(), ["w-wake#0"]] {
            let lines = ChatLines(openWork: open).build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
            #expect(lines.contains { if case .workStep = $0.content { true } else { false } } == !open.isEmpty)
            let ids = ChatLines.mergeFeed(lines, feed, u7: context).map(\.id)
            #expect(ids.filter { $0 != "feed-anchored" } == lines.map(\.id))
            #expect(ids.firstIndex(of: "feed-anchored") == 2, "\(ids)")
        }
    }

    /// A turn as each layout draws it, with cards placed around it.
    private func placed(_ builder: ChatLines, _ items: [Item], _ feed: [FeedItem]) -> (lines: [String], rows: [String]) {
        let lines = builder.build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "c1"), settled: true)
        let rows = ChatLines.mergeFeed(lines, feed, u7: context, processRecords: builder.phoneProcess ? [] : nil)
        return (lines.map(\.id), rows.map(\.id))
    }

    /// Placing cards moves no row: not the opened steps of a later turn, which have no time of their own, and not the
    /// work after the last words, which began after the answer it is drawn above.
    @Test(arguments: [false, true]) func cardsMoveNoRow(phone: Bool) {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        func step(_ id: String, seq: Int) -> Item {
            Item(id: id, seq: seq, ts: start.addingTimeInterval(Double(seq)), role: "assistant", kind: .toolUse, text: nil,
                 toolUseID: id, toolName: "Bash", toolInput: nil, isError: nil, image: nil)
        }
        func text(_ id: String, seq: Int, role: String = "assistant") -> Item {
            item(id, seq: seq, role: role, text: id, at: start.addingTimeInterval(Double(seq)))
        }
        let turns = [text("ask#0", seq: 1, role: "user"), text("reply#0", seq: 2), text("next#0", seq: 30, role: "user"),
                     step("use#0", seq: 31), text("answer#0", seq: 33), step("late#0", seq: 34)]
        let feed = [card("old", at: start.addingTimeInterval(20), kind: .task, causalSeq: 1, causalEpoch: 1),
                    card("first", at: start.addingTimeInterval(21), kind: .task, after: "ask#0", causalSeq: 2, causalEpoch: 1),
                    card("second", at: start.addingTimeInterval(40), kind: .task, after: "next#0", causalSeq: 3, causalEpoch: 1)]
        for builder in [ChatLines(openWork: [], phoneProcess: phone), ChatLines(openWork: ["w-next#0"], phoneProcess: phone),
                        ChatLines(openWork: [], minimalReplies: true, phoneProcess: phone)] {
            let (lines, rows) = placed(builder, turns, feed)
            #expect(rows.filter { !$0.hasPrefix("feed-") } == lines)
            #expect(Set(rows.prefix(4)) == ["ask#0", "reply#0", "feed-old", "feed-first"] && rows[4] == "next#0", "\(rows)")
            #expect(rows.last == "feed-second", "\(rows)")
        }
        // Without its message, the exchange opens with whichever of its rows is drawn first.
        let (lines, rows) = placed(ChatLines(openWork: [], phoneProcess: phone), [text("words#0", seq: 2), step("use#0", seq: 3)],
                                   [card("early", at: start.addingTimeInterval(1), kind: .task, causalSeq: 1, causalEpoch: 1)])
        #expect(rows == ["feed-early"] + lines)
    }

    /// Background activity folded into one line opens an exchange of its own, whichever way the layout wraps it.
    @Test(arguments: [false, true]) func anAnchoredCardStaysAboveFoldedBackgroundActivity(phone: Bool) {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        func at(_ seq: Int) -> Date { start.addingTimeInterval(Double(seq)) }
        var relayed = item("relayed#0", seq: 10, role: "user", text: "Synthetic supervisor message", at: at(10))
        relayed.source = .object(["kind": .string("conversation"), "conversation_id": .string("leader-a"), "title": .string("Release review")])
        var checking = item("checking#0", seq: 11, role: "assistant", text: "Checking synthetic evidence", at: at(11))
        checking.narration = true
        var fold = item("fold#0", seq: 20, role: "system", kind: .fold, at: at(20))
        fold.fold = Fold(items: 2, tools: 0, thoughts: 0, throughSeq: 25, throughID: "folded#0", scope: "background", rounds: 1)
        let items = [item("ask#0", seq: 1, role: "user", text: "Start", at: at(1)), item("reply#0", seq: 2, role: "assistant", text: "Started", at: at(2)),
                     relayed, checking, fold, item("next#0", seq: 30, role: "user", text: "Next", at: at(30))]
        let feed = [card("asked", at: at(26), kind: .task, after: "ask#0", causalSeq: 2, causalEpoch: 1),
                    card("relay", at: at(27), kind: .task, after: "relayed#0", causalSeq: 3, causalEpoch: 1)]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: phone)
        let (lines, rows) = placed(builder, items, feed)
        #expect(!lines.contains("relayed#0") && rows.filter { !$0.hasPrefix("feed-") } == lines, "\(rows)")
        #expect(Array(rows.prefix(3)) == ["ask#0", "reply#0", "feed-asked"], "\(rows)")
        #expect(rows.firstIndex(of: "feed-relay").map { $0 > 3 && $0 < rows.count - 1 } == true, "\(rows)")
    }

    /// The window opens inside an exchange whose message is on an earlier page: its first loaded step is no start.
    @Test func aCardStaysInTheExchangeTheWindowOpensIn() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let items = [item("reply#0", seq: 6, role: "assistant", text: "Done", at: start.addingTimeInterval(100)),
                     item("next#0", seq: 7, role: "user", text: "Next", at: start.addingTimeInterval(110))]
        let feed = [card("task", at: start.addingTimeInterval(95), kind: .task, causalSeq: 1, causalEpoch: 1)]
        let rows = merged(items, feed: feed, timeline: U7.LiveTimeline(conversation: "c1"), hasMore: true,
                          earliest: start.addingTimeInterval(90))
        #expect(shown(rows) == ["reply#0", "task", "next#0"])
    }

    @Test func phoneFoldsStampedReceiptsOnceBeforeReplyWithoutReinsertingHeldCards() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let user = item("user#0", seq: 1, role: "user", text: "question", at: start, causalSeq: 1)
        let reply = item("reply#0", seq: 2, role: "assistant", text: "reply", at: start.addingTimeInterval(5), causalSeq: 1)
        let items = [user, reply]
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let lines = builder.build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "c1"), hasMore: true)
        let feed = [
            card("receipt", at: start.addingTimeInterval(1), kind: .answered, causalSeq: 1, causalEpoch: 1,
                 body: .object(["answer": .string("Yes")])),
            card("held", at: start.addingTimeInterval(2), after: "unknown", causalSeq: 2, causalEpoch: 1),
            card("task", at: start.addingTimeInterval(3), kind: .task, causalSeq: 3, causalEpoch: 1),
        ]
        let rows = builder.assistantTimeline(lines, feed: feed, evidence: builder.feedEvidence([]), u7: context)
        #expect(rows.flatMap(\.processRecords).map(\.id) == ["feed-receipt"])
        #expect(rows.filter { !$0.id.hasPrefix("day-") }.map(\.id) == [user.id, "process-feed-receipt", reply.id, "feed-task"])
    }

    @Test func chatLinesHoldMissingAnchorsUntilSettledAndRevealOnError() {
        let timeline = U7.LiveTimeline(conversation: "u7-unanchored-\(UUID().uuidString)")
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let unresolved = card(
            "f-loose", conversation: "c", at: t0.addingTimeInterval(1.5), kind: .notice,
            after: "absent#0", causalSeq: 30, causalEpoch: 1, body: .object(["text": .string("loose")])
        )
        let held = merged([u1, a1], feed: [unresolved], timeline: timeline, settled: false)
        #expect(!held.contains { $0.id == "feed-f-loose" })
        let settled = merged([u1, a1], feed: [unresolved], timeline: timeline, settled: true)
        #expect(timeline.settledFallbackIDs == ["f-loose"])
        let ids = settled.map(\.id)
        #expect(ids.contains("feed-f-loose"))
        #expect(ids.firstIndex(of: "u1#0")! < ids.firstIndex(of: "feed-f-loose")!, "fallback never jumps before a user")
        // Error reveal with older history pending reveals missing-anchor cards after known user items.
        let missing = card(
            "f-missing", conversation: "c", at: t0.addingTimeInterval(2), kind: .notice,
            after: "u-missing#0", turnID: "turn-x", causalSeq: 31, causalEpoch: 1,
            body: .object(["text": .string("missing")])
        )
        let errorHeld = merged([u1, a1], feed: [missing], timeline: timeline, settled: true, error: false, hasMore: true)
        #expect(!errorHeld.contains { $0.id == "feed-f-missing" })
        let errorRevealed = merged([u1, a1], feed: [missing], timeline: timeline, settled: true, error: true, hasMore: true)
        let errorIDs = errorRevealed.map(\.id)
        #expect(errorIDs.contains("feed-f-missing"))
        #expect(errorIDs.firstIndex(of: "u1#0")! < errorIDs.firstIndex(of: "feed-f-missing")!)
    }

    @Test func deferredRewindCardsReconcileOnPaginationAndConversationSwitch() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let u2 = item("u2#0", seq: 2, role: "user", text: "two", at: t0.addingTimeInterval(10), causalSeq: 2, turnID: "turn-2")
        let u4 = item("u4#0", seq: 4, role: "user", text: "four", at: t0.addingTimeInterval(30), causalSeq: 4, turnID: "turn-4")
        let keep = card(
            "c-keep", conversation: "c", at: t0.addingTimeInterval(1), kind: .notice,
            after: "u1#0", turnID: "turn-1", causalSeq: 44, causalEpoch: 1,
            body: .object(["text": .string("keep")])
        )
        let tail = card(
            "c-tail", conversation: "c", at: t0.addingTimeInterval(31), kind: .notice,
            after: "u4#0", turnID: "turn-4", causalSeq: 1, causalEpoch: 1,
            body: .object(["text": .string("tail")])
        )
        let older = card(
            "c-older", conversation: "c", at: t0.addingTimeInterval(11), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 45, causalEpoch: 1,
            body: .object(["text": .string("older")])
        )
        let conversation = "u7-rewind-\(UUID().uuidString)"
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        defer { ChatTimelineU7Store.shared.reset(conversation) }

        let initial = merged([u1, u4], feed: [keep, tail], timeline: timeline, settled: true)
        let initialIDs = initial.map(\.id)
        #expect(initialIDs.contains("feed-c-keep"))
        #expect(initialIDs.contains("feed-c-tail"))

        // Authoritative branch rewind to turn 1: c-tail retires, c-older (anchor not loaded) defers.
        ChatTimelineU7Store.shared.applyBranchRewind(
            conversation: conversation, items: [u1, u4], cards: [keep, tail], toTurn: 1, hasMore: true
        )
        let afterRewind = merged([u1], feed: [keep, tail, older], timeline: timeline, settled: true, hasMore: true)
        let rewindIDs = afterRewind.map(\.id)
        #expect(rewindIDs.contains("feed-c-keep"))
        #expect(!rewindIDs.contains("feed-c-tail"))
        #expect(!rewindIDs.contains("feed-c-older"), "deferred card stays hidden until its anchor page loads")
        #expect(rewindIDs.firstIndex(of: "u1#0")! < rewindIDs.firstIndex(of: "feed-c-keep")!)

        // A stale feed page replay cannot resurrect the retired card.
        let stale = merged([u1], feed: [tail, keep, older], timeline: timeline, settled: true, hasMore: true)
        #expect(!stale.map(\.id).contains("feed-c-tail"))

        // Pagination prepends the older transcript page containing u2: c-older promotes and renders after u2.
        let prepended = merged([u1, u2], feed: [keep, tail, older], timeline: timeline, settled: true, hasMore: false)
        let prependedIDs = prepended.map(\.id)
        #expect(prependedIDs.contains("feed-c-older"))
        #expect(prependedIDs.firstIndex(of: "u2#0")! < prependedIDs.firstIndex(of: "feed-c-older")!)
        #expect(!prependedIDs.contains("feed-c-tail"))

        // Conversation switch reconciles deferred cards against the already-loaded cached transcript snapshot.
        let switchConversation = "u7-switch-\(UUID().uuidString)"
        let switchTimeline = ChatTimelineU7Store.shared.timeline(for: switchConversation)
        defer { ChatTimelineU7Store.shared.reset(switchConversation) }
        ChatTimelineU7Store.shared.applyBranchRewind(
            conversation: switchConversation, items: [u1], cards: [keep, older], toTurn: 1, hasMore: true
        )
        let deferred = merged([u1], feed: [keep, older], timeline: switchTimeline, settled: true, hasMore: true)
        #expect(!deferred.map(\.id).contains("feed-c-older"))
        // Remount/switch with the cached snapshot [u1, u2] reconciles without another transcript mutation.
        let switched = merged([u1, u2], feed: [keep, older], timeline: switchTimeline, settled: true, hasMore: false)
        let switchedIDs = switched.map(\.id)
        #expect(switchedIDs.contains("feed-c-older"))
        #expect(switchedIDs.firstIndex(of: "u2#0")! < switchedIDs.firstIndex(of: "feed-c-older")!)
    }

    @Test func chatLinesClearFloorWireMappingClipsOlderEntriesAndKeepsLegacyWeave() throws {
        let timeline = U7.LiveTimeline(conversation: "u7-floor-\(UUID().uuidString)")
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "old", at: t0, causalSeq: 1, turnID: "turn-1")
        let u2 = item("u2#0", seq: 2, role: "user", text: "kept", at: t0.addingTimeInterval(10), causalSeq: 2, turnID: "turn-2")
        let oldCard = card(
            "c1", conversation: "c", at: t0.addingTimeInterval(1), kind: .notice,
            after: "u1#0", turnID: "turn-1", causalSeq: 1, causalEpoch: 1,
            body: .object(["text": .string("old card")])
        )
        let keptCard = card(
            "c2", conversation: "c", at: t0.addingTimeInterval(11), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 2, causalEpoch: 2,
            body: .object(["text": .string("kept card")])
        )
        let legacy = card(
            "legacy", conversation: "c", at: t0.addingTimeInterval(5), kind: .notice,
            body: .object(["text": .string("legacy")])
        )
        // Wire clear_floor_seq 1 is exclusive: the inclusive contract floor is 2.
        timeline.recordClearFloorSeq(1)
        #expect(timeline.inclusiveClearFloor == U7.clearFloorInclusive(1))
        #expect(timeline.inclusiveClearFloor == 2)
        let lines = merged(
            [u1, u2], feed: [oldCard, keptCard, legacy], timeline: timeline,
            settled: true, clearFloor: 2
        )
        let ids = lines.map(\.id)
        #expect(!ids.contains("u1#0"))
        #expect(!ids.contains("feed-c1"))
        #expect(ids.contains("u2#0"))
        #expect(ids.contains("feed-c2"))
        // Legacy cards without causal fields keep the wall-clock weave instead of being fabricated as anchored.
        #expect(ids.contains("feed-legacy"))

        // Recording a newer wire clear floor advances the inclusive floor and keeps only the newer entries.
        timeline.recordClearFloorSeq(2)
        let clippedLines = merged(
            [u1, u2], feed: [oldCard, keptCard], timeline: timeline, settled: true, clearFloor: 3
        )
        #expect(!clippedLines.map(\.id).contains("u2#0"))
        #expect(!clippedLines.map(\.id).contains("feed-c2"))
    }

    // MARK: - Chat timeline store lifecycle retention

    @Test func chatTimelineStoreEvictsDroppedEvictedDeletedAndProtectedConversations() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-lifecycle-\(UUID().uuidString)")
        defer {
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        ChatTimelineU7Store.shared.resetAll()
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        func key(_ suffix: String) -> SessionKey {
            SessionKey(machineID: "u7-machine", sessionID: "u7-\(suffix)-\(UUID().uuidString)")
        }

        // Opening AppModel.keptChats idle conversations retains their timeline state up to the explicit limit.
        var idle: [SessionKey] = []
        for index in 0..<AppModel.keptChats {
            let k = key("idle-\(index)")
            _ = model.chat(k)
            _ = ChatTimelineU7Store.shared.timeline(for: k.sessionID)
            idle.append(k)
        }
        #expect(ChatTimelineU7Store.shared.retainedConversations.isSuperset(of: Set(idle.map(\.sessionID))))
        #expect(ChatTimelineU7Store.shared.retainedConversations.count <= AppModel.keptChats)

        // Opening one more idle chat evicts the oldest ChatStore and its timeline entry together.
        let extra = key("idle-extra")
        _ = model.chat(extra)
        _ = ChatTimelineU7Store.shared.timeline(for: extra.sessionID)
        #expect(model.existingChat(idle[0]) == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(idle[0].sessionID))
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(extra.sessionID))
        #expect(ChatTimelineU7Store.shared.retainedConversations.count <= AppModel.keptChats)

        // An explicit dropChat forgets the dropped conversation's timeline state.
        let dropped = key("drop")
        _ = model.chat(dropped)
        _ = ChatTimelineU7Store.shared.timeline(for: dropped.sessionID)
        model.dropChat(dropped)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(dropped.sessionID))

        // Dropping one of two retained chat keys sharing a session id keeps the timeline for the surviving key.
        let sharedSession = "u7-shared-\(UUID().uuidString)"
        let sharedA = SessionKey(machineID: "machine-a", sessionID: sharedSession)
        let sharedB = SessionKey(machineID: "machine-b", sessionID: sharedSession)
        _ = model.chat(sharedA)
        _ = model.chat(sharedB)
        _ = ChatTimelineU7Store.shared.timeline(for: sharedSession)
        model.dropChat(sharedA)
        #expect(model.existingChat(sharedB) != nil)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(sharedSession),
                "a retained chat key with the same session id keeps the timeline")
        model.dropChat(sharedB)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(sharedSession))

        // Deleting a conversation (landDeletedConversation -> dropChat) removes its timeline state.
        let deleted = key("deleted")
        _ = model.chat(deleted)
        _ = ChatTimelineU7Store.shared.timeline(for: deleted.sessionID)
        let rowJSON: [String: Any] = [
            "machine_id": "u7-machine",
            "session_id": deleted.sessionID,
            "title": "Deleted chat",
            "assistant": true,
            "status": "idle",
            "state": "idle",
            "deleted": true,
            "archived": false,
        ]
        let row = try JSON.decoder.decode(
            Session.self, from: try JSONSerialization.data(withJSONObject: rowJSON)
        )
        _ = model.keepingUndeletedConversations([row])
        #expect(model.isDeletedConversation(deleted))
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(deleted.sessionID))

        // The store's explicit bounded retention never evicts a visible/active conversation.
        let visible = key("visible")
        _ = model.chat(visible)
        let owner = UUID()
        model.show(visible, by: owner)
        defer { model.hide(by: owner) }
        _ = ChatTimelineU7Store.shared.timeline(for: visible.sessionID)
        for index in 0..<(AppModel.keptChats + 5) {
            let capKey = key("cap-\(index)")
            _ = ChatTimelineU7Store.shared.timeline(for: capKey.sessionID)
        }
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(visible.sessionID),
                "active/visible conversations are never evicted by retention")
        let unprotected = ChatTimelineU7Store.shared.retainedConversations.subtracting([visible.sessionID])
        #expect(unprotected.count <= AppModel.keptChats)
    }

    // MARK: - Disconnect, deletion guard and shared-session lifecycle

    @Test func unpairClearsTasksFeedAndChatTimelineState() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-unpair-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let model = try makeModel(folder: folder)
        let conversation = "u7-unpair-\(UUID().uuidString)"
        let at = Date(timeIntervalSince1970: 1_800_000_000)
        let early = card(
            "early", conversation: conversation, at: at,
            body: .object(["text": .string("early")])
        )
        TasksStore.shared.received(early, group: "")
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["early"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        model.unpair()

        #expect(TasksStore.shared.feeds[conversation] == nil)
        #expect(TasksStore.shared.feedClearFloorSeq(for: conversation) == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))
        // A full unpair forgets the deleted-conversation guard too, so a later pairing starts clean.
        let next = card(
            "next", conversation: conversation, at: at.addingTimeInterval(1),
            body: .object(["text": .string("next")])
        )
        TasksStore.shared.received(next, group: "")
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["next"])
    }

    @Test func deletedConversationStaysFailClosedAgainstLateFeedReconnectAndStaleLoad() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-delete-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let model = try makeModel(folder: folder)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)

        let conversation = "u7-delete-\(UUID().uuidString)"
        let deletedKey = SessionKey(machineID: "u7-machine", sessionID: conversation)
        _ = model.chat(deletedKey)
        TasksStore.shared.received(
            card("early", conversation: conversation, at: t0, body: .object(["text": .string("early")])),
            group: ""
        )
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["early"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        _ = model.keepingUndeletedConversations([
            try sessionRow(machineID: "u7-machine", sessionID: conversation, deleted: true)
        ])
        #expect(model.isDeletedConversation(deletedKey))
        #expect(TasksStore.shared.feeds[conversation] == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // Late live frame, reconnect, direct load and direct U7 mutations all stay fail-closed.
        let late = card(
            "late", conversation: conversation, at: t0.addingTimeInterval(5),
            body: .object(["text": .string("late")])
        )
        TasksStore.shared.received(late, group: "")
        #expect(TasksStore.shared.feeds[conversation] == nil)
        #expect(TasksStore.shared.reconnected().isEmpty)
        let directLoad = TasksStore.shared.load(
            conversation, refreshTodos: false, api: FakeHub().client
        )
        #expect(directLoad == nil)
        #expect(TasksStore.shared.feeds[conversation] == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        ChatTimelineU7Store.shared.recordClearFloorSeq(conversation, 9)
        ChatTimelineU7Store.shared.recordFeed(conversation, cards: [late])
        let deletedItem = item(
            "u1#0", seq: 1, role: "user", text: "late", at: t0, causalSeq: 1, turnID: "turn-1"
        )
        ChatTimelineU7Store.shared.syncTranscript(
            conversation, items: [deletedItem], beforeClear: false, hasMore: false
        )
        ChatTimelineU7Store.shared.applyBranchRewind(
            conversation: conversation, items: [deletedItem], cards: [late], toTurn: 1, hasMore: false
        )
        _ = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // A feed load in flight when deletion lands drops its stale page after the await.
        let staleConversation = "u7-delete-stale-\(UUID().uuidString)"
        let staleKey = SessionKey(machineID: "u7-machine", sessionID: staleConversation)
        _ = model.chat(staleKey)
        TasksStore.shared.received(
            card(
                "stale-early", conversation: staleConversation, at: t0,
                body: .object(["text": .string("early")])
            ),
            group: ""
        )
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(staleConversation))
        let hub = FakeHub()
        let feedPath = "/api/v1/assistant/conversations/\(staleConversation)/feed"
        let gate = DeferredGate()
        defer { gate.release() }
        hub.onAsync("GET", feedPath) { _ in
            await gate.wait()
            let json = #"""
            {"items":[{"id":"stale-late","conversation":"\#(staleConversation)","at":"2027-01-15T08:00:05Z",
              "kind":"notice","body":{"text":"stale"}}]}
            """#
            return Data(json.utf8)
        }
        let loading = try #require(
            TasksStore.shared.load(staleConversation, refreshTodos: false, api: hub.client)
        )
        while hub.sent("GET", feedPath).isEmpty { await Task.yield() }
        _ = model.keepingUndeletedConversations([
            try sessionRow(machineID: "u7-machine", sessionID: staleConversation, deleted: true)
        ])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(staleConversation))
        gate.release()
        await loading.value
        #expect(TasksStore.shared.feeds[staleConversation] == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(staleConversation))
    }

    @Test func groupRemovalClearsFeedsAndSharedSessionTimelineOnlyAfterLastReference() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-groups-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let model = try makeModel(folder: folder)
        let at = Date(timeIntervalSince1970: 1_800_000_000)

        // Two groups hold a retained chat key with the same session id: removing one keeps feed and timeline.
        let sharedChat = "u7-shared-chat-\(UUID().uuidString)"
        let first = SessionKey(group: "g1", machineID: "machine-a", sessionID: sharedChat)
        let second = SessionKey(group: "g2", machineID: "machine-b", sessionID: sharedChat)
        _ = model.chat(first)
        _ = model.chat(second)
        TasksStore.shared.received(
            card("shared-feed", conversation: sharedChat, at: at, body: .object(["text": .string("shared")])),
            group: "g1"
        )
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(sharedChat))
        #expect(TasksStore.shared.feeds[sharedChat]?.map(\.id) == ["shared-feed"])

        model.forgetGroups(["g1"])
        #expect(model.existingChat(first) == nil)
        #expect(model.existingChat(second) != nil)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(sharedChat))
        #expect(TasksStore.shared.feeds[sharedChat]?.map(\.id) == ["shared-feed"])

        model.forgetGroups(["g2"])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(sharedChat))
        #expect(TasksStore.shared.feeds[sharedChat] == nil)
        #expect(TasksStore.shared.feedClearFloorSeq(for: sharedChat) == nil)

        // Machine session rows sharing a session id across groups keep the timeline until the last group goes.
        let sharedRows = "u7-shared-rows-\(UUID().uuidString)"
        let refA = MachineRef(group: "g1", id: "machine-a")
        let refB = MachineRef(group: "g2", id: "machine-b")
        let rowA = try sessionRow(machineID: "machine-a", sessionID: sharedRows, group: "g1")
        let rowB = try sessionRow(machineID: "machine-b", sessionID: sharedRows, group: "g2")
        model.applySessions([refA: [rowA], refB: [rowB]])
        _ = ChatTimelineU7Store.shared.timeline(for: sharedRows)
        TasksStore.shared.received(
            card("rows-feed", conversation: sharedRows, at: at, body: .object(["text": .string("rows")])),
            group: "g1"
        )
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(sharedRows))

        model.forgetGroups(["g1"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(sharedRows))
        #expect(TasksStore.shared.feeds[sharedRows]?.map(\.id) == ["rows-feed"])

        model.forgetGroups(["g2"])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(sharedRows))
        #expect(TasksStore.shared.feeds[sharedRows] == nil)
    }

    @Test func deletedGroupReferenceDoesNotTombstoneSharedSessionOnRetainedGroup() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-r3-1-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let model = try makeModel(folder: folder)
        let at = Date(timeIntervalSince1970: 1_800_000_000)

        // g1/machine-a and g2/machine-b retain the same session id as session rows; only g1 has an open chat key.
        let shared = "u7-r3-shared-\(UUID().uuidString)"
        let keyA = SessionKey(group: "g1", machineID: "machine-a", sessionID: shared)
        let keyB = SessionKey(group: "g2", machineID: "machine-b", sessionID: shared)
        let refA = MachineRef(group: "g1", id: "machine-a")
        let refB = MachineRef(group: "g2", id: "machine-b")
        model.applySessions([
            refA: [try sessionRow(machineID: "machine-a", sessionID: shared, group: "g1")],
            refB: [try sessionRow(machineID: "machine-b", sessionID: shared, group: "g2")],
        ])
        _ = model.chat(keyA)
        TasksStore.shared.received(
            card("g1-before", conversation: shared, at: at, body: .object(["text": .string("g1")])),
            group: "g1"
        )
        #expect(TasksStore.shared.feeds[shared]?.map(\.id) == ["g1-before"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(shared))

        // Delete only the g1 reference through the production deletion path. The g2 row keeps the session alive.
        _ = model.keepingUndeletedConversations([
            try sessionRow(machineID: "machine-a", sessionID: shared, group: "g1", deleted: true)
        ])
        #expect(model.isDeletedConversation(keyA))
        #expect(!model.isDeletedConversation(keyB))

        // Late frames and loads originating from the deleted group are rejected by the group-scoped guard.
        TasksStore.shared.received(
            card("g1-late", conversation: shared, at: at.addingTimeInterval(5),
                 body: .object(["text": .string("late")])),
            group: "g1"
        )
        #expect(TasksStore.shared.feeds[shared] == nil)
        let g1Hub = FakeHub(url: "https://g1.invalid")
        var g1Client = g1Hub.client
        g1Client.group = "g1"
        #expect(TasksStore.shared.load(shared, refreshTodos: false, api: g1Client) == nil)

        // The retained g2 reference still receives live frames and HTTP loads into the shared feed and U7 timeline.
        TasksStore.shared.received(
            card("g2-live", conversation: shared, at: at.addingTimeInterval(2),
                 body: .object(["text": .string("g2 live")])),
            group: "g2"
        )
        #expect(TasksStore.shared.feeds[shared]?.map(\.id) == ["g2-live"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(shared))

        let g2Hub = FakeHub(url: "https://g2.invalid")
        var g2Client = g2Hub.client
        g2Client.group = "g2"
        let feedPath = "/api/v1/assistant/conversations/\(shared)/feed"
        g2Hub.on("GET", feedPath) { _ in
            Data(#"{"items":[{"id":"g2-page","conversation":"\#(shared)","at":"2027-01-15T08:00:01Z","kind":"notice","body":{"text":"g2 page"}}],"clear_floor_seq":5}"#.utf8)
        }
        let load = try #require(TasksStore.shared.load(shared, refreshTodos: false, api: g2Client))
        await load.value
        #expect(TasksStore.shared.feeds[shared]?.contains { $0.id == "g2-page" } == true)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(shared))
        #expect(ChatTimelineU7Store.shared.timeline(for: shared).inclusiveClearFloor == 6)

        // Reconnect catch-up for g2 is not blocked either.
        let reconnects = TasksStore.shared.reconnected(api: g2Client)
        #expect(!reconnects.isEmpty)
        for task in reconnects { await task.value }
        #expect(TasksStore.shared.feeds[shared]?.contains { $0.id == "g2-page" } == true)

        // A later g1 frame still cannot resurrect anything.
        TasksStore.shared.received(
            card("g1-late-2", conversation: shared, at: at.addingTimeInterval(9),
                 body: .object(["text": .string("late2")])),
            group: "g1"
        )
        #expect(!(TasksStore.shared.feeds[shared]?.contains { $0.id.hasPrefix("g1-late") } ?? false))

        // Deleting the last retained reference clears both stores and stays fail-closed for every group.
        _ = model.keepingUndeletedConversations([
            try sessionRow(machineID: "machine-b", sessionID: shared, group: "g2", deleted: true)
        ])
        #expect(model.isDeletedConversation(keyB))
        #expect(TasksStore.shared.feeds[shared] == nil)
        #expect(TasksStore.shared.feedClearFloorSeq(for: shared) == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(shared))

        TasksStore.shared.received(
            card("g2-after-delete", conversation: shared, at: at.addingTimeInterval(11),
                 body: .object(["text": .string("after")])),
            group: "g2"
        )
        #expect(TasksStore.shared.feeds[shared] == nil)
        #expect(TasksStore.shared.load(shared, refreshTodos: false, api: g2Client) == nil)
        #expect(TasksStore.shared.reconnected(api: g2Client).isEmpty)
    }

    @Test func groupRemovalAllowsReconnectReapplyAndReopenWithoutDeletionTombstone() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-r3-2-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let model = try makeModel(folder: folder)
        let at = Date(timeIntervalSince1970: 1_800_000_000)

        let conversation = "u7-r3-reconnect-\(UUID().uuidString)"
        let key = SessionKey(group: "g1", machineID: "machine-a", sessionID: conversation)
        let ref = MachineRef(group: "g1", id: "machine-a")
        model.applySessions([ref: [try sessionRow(machineID: "machine-a", sessionID: conversation, group: "g1")]])
        _ = model.chat(key)
        TasksStore.shared.received(
            card("before-removal", conversation: conversation, at: at,
                 body: .object(["text": .string("before")])),
            group: "g1"
        )
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["before-removal"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // Remove the non-current group through the production group-removal path, without unpair or hub change.
        model.forgetGroups(["g1"])
        #expect(model.existingChat(key) == nil)
        #expect(TasksStore.shared.feeds[conversation] == nil)
        #expect(TasksStore.shared.feedClearFloorSeq(for: conversation) == nil)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // The same machine/session returns via a fresh session list and the chat is reopened.
        model.applySessions([ref: [try sessionRow(machineID: "machine-a", sessionID: conversation, group: "g1")]])
        _ = model.chat(key)
        #expect(model.existingChat(key) != nil)

        // Live frames after re-apply are accepted (no permanent session tombstone).
        TasksStore.shared.received(
            card("after-reconnect", conversation: conversation, at: at.addingTimeInterval(2),
                 body: .object(["text": .string("after")])),
            group: "g1"
        )
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["after-reconnect"])
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        let hub = FakeHub(url: "https://g1-return.invalid")
        var client = hub.client
        client.group = "g1"
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        hub.on("GET", feedPath) { _ in
            Data(#"{"items":[{"id":"reload-page","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","body":{"text":"reload"}}],"clear_floor_seq":7}"#.utf8)
        }
        let load = try #require(TasksStore.shared.load(conversation, refreshTodos: false, api: client))
        await load.value
        #expect(TasksStore.shared.feeds[conversation]?.contains { $0.id == "reload-page" } == true)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).inclusiveClearFloor == 8)

        let reconnects = TasksStore.shared.reconnected(api: client)
        #expect(!reconnects.isEmpty)
        for task in reconnects { await task.value }
        #expect(TasksStore.shared.feeds[conversation]?.contains { $0.id == "reload-page" } == true)
    }

    // MARK: - U7 P1 follow-up scenarios

    private func waitUntil(_ condition: @MainActor () -> Bool, attempts: Int = 300) async {
        for _ in 0..<attempts {
            if condition() { return }
            try? await Task.sleep(for: .milliseconds(10))
        }
    }

    private func rewindModel(folder: URL, hub: FakeHub) throws -> AppModel {
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(
            stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        return model
    }

    private func rewindSessionRow(machineID: String, sessionID: String) throws -> Session {
        let rowJSON: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": "Chat",
            "assistant": true,
            "status": "idle",
            "state": "idle",
            "deleted": false,
            "archived": false,
            "capabilities": [
                "read": true, "send": true, "rewind": true, "rewind_code": false,
                "edit_in_place": true, "rewind_any_point": true,
            ],
        ]
        var row = try JSON.decoder.decode(Session.self, from: try JSONSerialization.data(withJSONObject: rowJSON))
        row.group = ""
        return row
    }

    @Test func tasksStoreKeepsReplayedHistoryBehindProvisionalClearFence() async throws {
        let hub = FakeHub()
        let store = TasksStore(todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}))
        let conversation = "u7-cold-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let path = "/api/v1/assistant/conversations/\(conversation)/feed"
        let floor = #""clear_floor_seq":100,"clear_floor_at":"2027-01-15T08:00:00Z""#
        hub.on("GET", path, json: #"{"items":[],\#(floor)}"#)
        let load = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await load.value
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(!timeline.hasConfirmedFeedClearFence)
        let replay = card("old", conversation: conversation, at: Date(timeIntervalSince1970: 1_700_000_000),
                          causalSeq: 11, causalEpoch: 2, body: .object(["text": .string("updated")]))
        store.received(replay)
        #expect(store.feed(conversation, includeBeforeClear: true).isEmpty)
        hub.on("GET", path, json: #"""
        {"items":[{"id":"old","conversation":"\#(conversation)","at":"2023-11-14T22:13:20Z","kind":"notice",
        "causal_seq":11,"causal_epoch":2,"body":{"text":"original"}}],\#(floor)}
        """#)
        try await store.loadEarlierFeed(conversation, api: hub.client)
        #expect(store.feed(conversation, includeBeforeClear: true).map(\.id) == ["old"])
        store.received(replay)
        #expect(store.feed(conversation, includeBeforeClear: true) == [replay])
        #expect(store.feed(conversation).isEmpty)
        for settled in [false, true] {
            #expect(merged([], feed: store.feed(conversation), timeline: timeline, settled: settled, clearFloor: 101).isEmpty)
        }
        let post = U7.FeedCard(id: "post", kind: "notice", causalSeq: 12, causalEpoch: 3)
        _ = timeline.syncFeed([post], live: false)
        #expect(timeline.hasConfirmedFeedClearFence && timeline.feedClearFence?.clearEpoch == 3)
        let historyUpdate = card("old", conversation: conversation, at: replay.at, causalSeq: 13, causalEpoch: 3)
        store.received(historyUpdate)
        #expect(store.feed(conversation).isEmpty)
        #expect(store.feed(conversation, includeBeforeClear: true) == [historyUpdate])
        store.received(card("skewed", conversation: conversation, at: replay.at, causalSeq: 14, causalEpoch: 3))
        #expect(store.feed(conversation).map(\.id) == ["skewed"])
    }

    @Test func tasksStoreAndTimelineRejectPreClearCausalReplayByClearFence() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-fence-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let floorAt = "2027-01-15T08:00:00Z"
        hub.on("GET", feedPath) { _ in
            Data(#"""
            {"items":[{"id":"post","conversation":"\#(conversation)","at":"2027-01-15T08:00:05Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":13,"causal_epoch":2,"body":{"text":"post"}}],"clear_floor_seq":100,"clear_floor_at":"\#(floorAt)"}
            """#.utf8)
        }
        let load = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await load.value
        #expect(store.feeds[conversation]?.map(\.id) == ["post"])
        #expect(store.feedClearFloorSeq(for: conversation) == 100)
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))

        let future = Date(timeIntervalSince1970: 1_900_000_000)
        let stale = card(
            "stale", conversation: conversation, at: future, kind: .notice,
            after: "missing#0", turnID: "turn-old", causalSeq: 50, causalEpoch: 1,
            body: .object(["text": .string("stale")])
        )
        store.received(stale, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "stale" } ?? false))
        let skewed = card("skewed", conversation: conversation, at: Date(timeIntervalSince1970: 1_700_000_000),
                          kind: .routed, causalSeq: 14, causalEpoch: 2)
        #expect(timeline.hasConfirmedFeedClearFence)
        store.received(skewed)
        store.received(card("legacy-old", conversation: conversation, at: skewed.at))
        store.received(card("replay", conversation: conversation, at: future, causalSeq: 11, causalEpoch: 1))
        for settled in [false, true] {
            let empty = merged([], feed: store.feed(conversation), timeline: timeline, settled: settled,
                               hasMore: true, clearFloor: 101)
            #expect(empty.map(\.id) == ["feed-skewed"])
        }
        let u2 = item(
            "u2#0", seq: 101, role: "user", text: "after",
            at: future.addingTimeInterval(-100), causalSeq: 101, turnID: "turn-2"
        )
        let lines = merged(
            [u2], feed: store.feed(conversation) + [stale], timeline: timeline,
            settled: true, hasMore: false, clearFloor: 101
        )
        let ids = lines.map(\.id)
        #expect(ids.contains("u2#0"))
        #expect(ids.contains("feed-post"))
        #expect(!ids.contains("feed-stale"))

        let legacyTimeline = U7.LiveTimeline(conversation: "u7-fence-legacy-\(UUID().uuidString)")
        let legacyCard = card(
            "legacy", conversation: "legacy", at: future, body: .object(["text": .string("legacy")])
        )
        let legacyLines = merged(
            [u2], feed: [legacyCard], timeline: legacyTimeline, settled: true, hasMore: false, clearFloor: 0
        )
        #expect(legacyLines.map(\.id).contains("feed-legacy"))
    }

    @Test func remoteTranscriptRewritePrunesTasksFeedAndRetiresCards() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let conversation = "u7-remote-\(UUID().uuidString)"
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let keepJSON = #"{"id":"c-keep","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-1","after_item_id":"u1#0","causal_seq":11,"causal_epoch":1,"body":{"text":"keep"}}"#
        let tailJSON = #"{"id":"c-tail","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":12,"causal_epoch":1,"body":{"text":"tail"}}"#
        let tail2JSON = #"{"id":"c-tail2","conversation":"\#(conversation)","at":"2027-01-15T08:00:03Z","kind":"notice","turn_id":"turn-2","after_item_id":"a2#0","causal_seq":13,"causal_epoch":1,"body":{"text":"tail2"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 1 {
                return Data(#"{"items":[\#(keepJSON)]}"#.utf8)
            }
            if phase == 2 {
                return Data(#"{"items":[\#(keepJSON),\#(tailJSON),\#(tail2JSON)]}"#.utf8)
            }
            return Data(#"{"items":[\#(keepJSON),\#(tailJSON),\#(tail2JSON)]}"#.utf8)
        }
        let initial = try #require(TasksStore.shared.load(conversation, refreshTodos: false, api: hub.client))
        await initial.value
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let u2 = item("u2#0", seq: 3, role: "user", text: "two", at: t0.addingTimeInterval(2), causalSeq: 2, turnID: "turn-2")
        let a2 = item("a2#0", seq: 4, role: "assistant", text: "second", at: t0.addingTimeInterval(3), causalSeq: 2)
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        let before = merged(
            [u1, a1, u2, a2], feed: TasksStore.shared.feed(conversation), timeline: timeline,
            settled: true, hasMore: false
        )
        #expect(before.map(\.id).contains("feed-c-keep"))
        #expect(before.map(\.id).contains("feed-c-tail"))
        #expect(before.map(\.id).contains("feed-c-tail2"))

        phase = 1
        let after = merged(
            [u1, a1], feed: TasksStore.shared.feed(conversation), timeline: timeline,
            settled: true, hasMore: false
        )
        #expect(!after.map(\.id).contains("feed-c-tail"))
        #expect(!after.map(\.id).contains("feed-c-tail2"))
        await waitUntil {
            TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"]
                && hub.sent("GET", feedPath).count >= 2
        }
        #expect(timeline.retiredCardIDs.contains("c-tail"))
        #expect(timeline.retiredCardIDs.contains("c-tail2"))
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"])

        phase = 2
        let reconnects = TasksStore.shared.reconnected(api: hub.client)
        for task in reconnects { await task.value }
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"])
    }

    @Test func midTurnRewindKeepsCardsAnchoredToSurvivingUserTurn() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-midturn-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let model = try rewindModel(folder: folder, hub: hub)
        let conversation = "u7-midturn-\(UUID().uuidString)"
        let row = try rewindSessionRow(machineID: "box", sessionID: conversation)
        model.applySessions([row.key.machineRef: [row]])
        let key = row.key
        let store = model.chat(key)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let u2 = item("u2#0", seq: 3, role: "user", text: "two", at: t0.addingTimeInterval(2), causalSeq: 2, turnID: "turn-2")
        let t2 = item("t2#0", seq: 4, role: "assistant", kind: .toolUse, text: "tool", at: t0.addingTimeInterval(3), causalSeq: 2, turnID: "turn-2")
        let u3 = item("u3#0", seq: 5, role: "user", text: "three", at: t0.addingTimeInterval(4), causalSeq: 3, turnID: "turn-3")
        _ = store.apply([u1, a1, u2, t2, u3], span: ItemSpan(history: "h1", from: nil, to: 5), backlog: true, hasMore: false)
        let keepUser = card(
            "c-keep", conversation: conversation, at: t0.addingTimeInterval(2.5), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 41, causalEpoch: 1,
            body: .object(["text": .string("keep")])
        )
        let retireTool = card(
            "c-tool", conversation: conversation, at: t0.addingTimeInterval(3.5), kind: .notice,
            after: "t2#0", turnID: "turn-2", causalSeq: 42, causalEpoch: 1,
            body: .object(["text": .string("tool")])
        )
        let retireLater = card(
            "c-later", conversation: conversation, at: t0.addingTimeInterval(4.5), kind: .notice,
            after: "u3#0", turnID: "turn-3", causalSeq: 43, causalEpoch: 1,
            body: .object(["text": .string("later")])
        )
        for entry in [keepUser, retireTool, retireLater] {
            TasksStore.shared.received(entry, group: "")
        }
        let rewindPath = "/api/v1/sessions/box/\(conversation)/rewind"
        hub.on("POST", rewindPath, json: #"{"restore":"conversation"}"#)
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let feedJSON = #"""
        {"items":[{"id":"c-keep","conversation":"\#(conversation)","at":"2027-01-15T08:00:03Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":41,"causal_epoch":1,"body":{"text":"keep"}}]}
        """#
        hub.on("GET", feedPath) { _ in Data(feedJSON.utf8) }
        let itemsPath = "/api/v1/sessions/box/\(conversation)/items"
        let itemsJSON = #"""
        {"items":[
          {"id":"u1#0","seq":1,"role":"user","kind":"text","text":"one","causal_seq":1,"turn_id":"turn-1"},
          {"id":"a1#0","seq":2,"role":"assistant","kind":"text","text":"first","causal_seq":1},
          {"id":"u2#0","seq":3,"role":"user","kind":"text","text":"two","causal_seq":2,"turn_id":"turn-2"}
        ],"has_more":false,"history":"h2","from_seq":1,"to_seq":3}
        """#
        hub.on("GET", itemsPath) { _ in Data(itemsJSON.utf8) }
        _ = try await model.rewind(key, to: .init(targetItemID: "t2#0"))
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.retiredCardIDs.contains("c-tool"))
        #expect(timeline.retiredCardIDs.contains("c-later"))
        #expect(!timeline.retiredCardIDs.contains("c-keep"))
        #expect(timeline.rewindContext?.toTurn == 2)
        await waitUntil {
            TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"]
                && hub.sent("GET", feedPath).count >= 1
        }
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"])
        let lines = merged(
            [u1, a1, u2], feed: TasksStore.shared.feed(conversation), timeline: timeline,
            settled: true, hasMore: false
        )
        let ids = lines.map(\.id)
        #expect(ids.contains("u2#0"))
        #expect(ids.contains("feed-c-keep"))
        #expect(ids.firstIndex(of: "u2#0")! < ids.firstIndex(of: "feed-c-keep")!)
        #expect(!ids.contains("feed-c-tool"))
        #expect(!ids.contains("feed-c-later"))
    }

    @Test func rewindToUnloadedOrAlreadyRemovedTargetStillReconcilesFeed() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-unloaded-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let model = try rewindModel(folder: folder, hub: hub)
        let conversation = "u7-unloaded-\(UUID().uuidString)"
        let row = try rewindSessionRow(machineID: "box", sessionID: conversation)
        model.applySessions([row.key.machineRef: [row]])
        let key = row.key
        let store = model.chat(key)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u3 = item("u3#0", seq: 5, role: "user", text: "three", at: t0, causalSeq: 3, turnID: "turn-3")
        let u4 = item("u4#0", seq: 6, role: "user", text: "four", at: t0.addingTimeInterval(1), causalSeq: 4, turnID: "turn-4")
        _ = store.apply([u3, u4], span: ItemSpan(history: "h1", from: nil, to: 6), backlog: true, hasMore: false)
        let late = card(
            "c-late", conversation: conversation, at: t0.addingTimeInterval(2), kind: .notice,
            after: "u3#0", turnID: "turn-3", causalSeq: 21, causalEpoch: 1,
            body: .object(["text": .string("late")])
        )
        let older = card(
            "c-older", conversation: conversation, at: t0.addingTimeInterval(2.5), kind: .notice,
            after: "u0#0", turnID: "turn-0", causalSeq: 20, causalEpoch: 1,
            body: .object(["text": .string("older")])
        )
        TasksStore.shared.received(late, group: "")
        TasksStore.shared.received(older, group: "")
        let rewindPath = "/api/v1/sessions/box/\(conversation)/rewind"
        hub.on("POST", rewindPath, json: #"{"restore":"conversation"}"#)
        let itemsPath = "/api/v1/sessions/box/\(conversation)/items"
        let itemsJSON = #"""
        {"items":[{"id":"u0#0","seq":1,"role":"user","kind":"text","text":"zero","causal_seq":1,"turn_id":"turn-0"}],"has_more":false,"history":"h2","from_seq":1,"to_seq":1}
        """#
        hub.on("GET", itemsPath) { _ in Data(itemsJSON.utf8) }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let feedJSON = #"""
        {"items":[{"id":"c-older","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-0","after_item_id":"u0#0","causal_seq":20,"causal_epoch":1,"body":{"text":"older"}}]}
        """#
        hub.on("GET", feedPath) { _ in Data(feedJSON.utf8) }
        _ = try await model.rewind(key, to: .init(targetItemID: "u1#0"))
        await waitUntil {
            hub.sent("GET", itemsPath).count >= 1
                && hub.sent("GET", feedPath).count >= 1
                && TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-older"]
        }
        #expect(hub.sent("GET", itemsPath).count >= 1, "authoritative transcript reload runs for an unloaded target")
        #expect(hub.sent("GET", feedPath).count >= 1, "authoritative feed reload runs for an unloaded target")
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-older"])
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.retiredCardIDs.contains("c-late"))
        #expect(!timeline.retiredCardIDs.contains("c-older"))
        #expect(timeline.rewindContext != nil)
        #expect(timeline.transcriptItems.map(\.id) == ["u0#0"])
        #expect(store.items.map(\.id) == ["u0#0"])
    }

    @Test func rewindToAlreadyRemovedTargetStillReconcilesFeed() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-removed-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let model = try rewindModel(folder: folder, hub: hub)
        let conversation = "u7-removed-\(UUID().uuidString)"
        let row = try rewindSessionRow(machineID: "box", sessionID: conversation)
        model.applySessions([row.key.machineRef: [row]])
        let key = row.key
        let store = model.chat(key)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let u2 = item("u2#0", seq: 3, role: "user", text: "two", at: t0.addingTimeInterval(2), causalSeq: 2, turnID: "turn-2")
        let a2 = item("a2#0", seq: 4, role: "assistant", text: "second", at: t0.addingTimeInterval(3), causalSeq: 2, turnID: "turn-2")
        let u3 = item("u3#0", seq: 5, role: "user", text: "three", at: t0.addingTimeInterval(4), causalSeq: 3, turnID: "turn-3")
        _ = store.apply([u1, a1, u2, a2, u3], span: ItemSpan(history: "h1", from: nil, to: 5), backlog: true, hasMore: false)
        let keepUser = card(
            "c-keep", conversation: conversation, at: t0.addingTimeInterval(2.5), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 31, causalEpoch: 1,
            body: .object(["text": .string("keep")])
        )
        let retireA2 = card(
            "c-a2", conversation: conversation, at: t0.addingTimeInterval(3.5), kind: .notice,
            after: "a2#0", turnID: "turn-2", causalSeq: 32, causalEpoch: 1,
            body: .object(["text": .string("a2")])
        )
        let retireU3 = card(
            "c-u3", conversation: conversation, at: t0.addingTimeInterval(4.5), kind: .notice,
            after: "u3#0", turnID: "turn-3", causalSeq: 33, causalEpoch: 1,
            body: .object(["text": .string("u3")])
        )
        for entry in [keepUser, retireA2, retireU3] {
            TasksStore.shared.received(entry, group: "")
        }
        ChatTimelineU7Store.shared.syncTranscript(
            conversation, items: [u1, a1, u2, a2, u3], beforeClear: false, hasMore: false
        )
        // The transcript push already removed the target before the local reconciliation runs.
        store.replace(
            with: [u1, a1, u2], hasMore: false, span: ItemSpan(history: "h2", from: 0, to: 3)
        )
        #expect(store.items.map(\.id) == ["u1#0", "a1#0", "u2#0"])
        let rewindPath = "/api/v1/sessions/box/\(conversation)/rewind"
        hub.on("POST", rewindPath, json: #"{"restore":"conversation"}"#)
        let itemsPath = "/api/v1/sessions/box/\(conversation)/items"
        let itemsJSON = #"""
        {"items":[
          {"id":"u1#0","seq":1,"role":"user","kind":"text","text":"one","causal_seq":1,"turn_id":"turn-1"},
          {"id":"a1#0","seq":2,"role":"assistant","kind":"text","text":"first","causal_seq":1},
          {"id":"u2#0","seq":3,"role":"user","kind":"text","text":"two","causal_seq":2,"turn_id":"turn-2"}
        ],"has_more":false,"history":"h2","from_seq":1,"to_seq":3}
        """#
        hub.on("GET", itemsPath) { _ in Data(itemsJSON.utf8) }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let feedJSON = #"""
        {"items":[{"id":"c-keep","conversation":"\#(conversation)","at":"2027-01-15T08:00:03Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":31,"causal_epoch":1,"body":{"text":"keep"}}]}
        """#
        hub.on("GET", feedPath) { _ in Data(feedJSON.utf8) }
        _ = try await model.rewind(key, to: .init(targetItemID: "a2#0"))
        await waitUntil {
            TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"]
                && hub.sent("GET", itemsPath).count >= 1
                && hub.sent("GET", feedPath).count >= 1
        }
        #expect(hub.sent("GET", itemsPath).count >= 1, "authoritative transcript reload runs for a removed target")
        #expect(hub.sent("GET", feedPath).count >= 1, "authoritative feed reload runs for a removed target")
        #expect(TasksStore.shared.feeds[conversation]?.map(\.id) == ["c-keep"])
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.retiredCardIDs.contains("c-a2"))
        #expect(timeline.retiredCardIDs.contains("c-u3"))
        #expect(!timeline.retiredCardIDs.contains("c-keep"))
        #expect(timeline.rewindContext != nil)
        let lines = merged(
            [u1, a1, u2], feed: TasksStore.shared.feed(conversation), timeline: timeline,
            settled: true, hasMore: false
        )
        let ids = lines.map(\.id)
        #expect(ids.contains("feed-c-keep"))
        #expect(!ids.contains("feed-c-a2"))
        #expect(!ids.contains("feed-c-u3"))
    }

    @Test func beforeClearEarlierHistoryPageCountsAsPendingAnchorHistory() async throws {
        #expect(ChatView.u7PendingHistory(storeHasMore: false, beforeClear: true, earlierBefore: 20))
        #expect(!ChatView.u7PendingHistory(storeHasMore: false, beforeClear: true, earlierBefore: nil))
        #expect(!ChatView.u7PendingHistory(storeHasMore: false, beforeClear: false, earlierBefore: 20))
        #expect(ChatView.u7PendingHistory(storeHasMore: true, beforeClear: false, earlierBefore: nil))

        let key = SessionKey(machineID: "m", sessionID: "u7-before-\(UUID().uuidString)")
        let store = ChatStore(key: key)
        #expect(store.adoptClearBoundary(ItemSpan(history: "new", clearFloorSeq: 41)))
        let page = try JSON.decoder.decode(
            APIClient.ItemsResponse.self,
            from: Data(#"{"items":[],"has_more":true,"history":"new","from_seq":10,"to_seq":41,"clear_floor_seq":41}"#.utf8)
        )
        store.appendEarlierHistory(page, requestedBefore: 42)
        #expect(store.showingEarlierHistory)
        #expect(store.earlierBefore == 11)
        #expect(ChatView.u7PendingHistory(
            storeHasMore: store.hasMore, beforeClear: store.showingEarlierHistory, earlierBefore: store.earlierBefore
        ))

        let timeline = U7.LiveTimeline(conversation: "u7-before-anchor-\(UUID().uuidString)")
        timeline.recordClearFloorSeq(41)
        let olderCard = card(
            "c-old", conversation: "c", at: Date(timeIntervalSince1970: 1_800_000_000), kind: .notice,
            after: "u-old#0", turnID: "turn-old", causalSeq: 2, causalEpoch: 1,
            body: .object(["text": .string("old")])
        )
        let u2 = item(
            "u2#0", seq: 42, role: "user", text: "after", at: Date(timeIntervalSince1970: 1_800_000_000),
            causalSeq: 42, turnID: "turn-2"
        )
        let pending = merged(
            [u2], feed: [olderCard], timeline: timeline, settled: true, hasMore: true,
            clearFloor: 0, beforeClear: true
        )
        #expect(!pending.map(\.id).contains("feed-c-old"), "missing anchor stays held while an earlier page is pending")
        let uOld = item(
            "u-old#0", seq: 1, role: "user", text: "before", at: Date(timeIntervalSince1970: 1_799_999_000)
        )
        let loaded = merged(
            [uOld, u2], feed: [olderCard], timeline: timeline, settled: true, hasMore: false,
            clearFloor: 0, beforeClear: true
        )
        let ids = loaded.map(\.id)
        #expect(ids.contains("u-old#0"))
        #expect(ids.contains("feed-c-old"))
        #expect(ids.firstIndex(of: "u-old#0")! < ids.firstIndex(of: "feed-c-old")!)
    }

    // MARK: - Clear-fence generation lag and out-of-order post-clear cards

    @Test func tasksStoreFreshLoadOfRewoundEpochThenClearDropsPreClearRowsAndReplays() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-fresh-rewound-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-rewind-e2","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":50,"causal_epoch":2,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-post-e3","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":51,"causal_epoch":3,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(preJSON)]}"#.utf8)
            }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-rewind-e2"])
        #expect(timeline.feedClearFence == nil)

        // A new /clear commits on the hub: the feed page carries the new clear floor and an epoch-3 post-clear row.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e3"])
        #expect(timeline.feedClearFence?.clearEpoch == 3)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 50)
        let preCard = card(
            "c-rewind-e2-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u2#0", turnID: "turn-2", causalSeq: 50, causalEpoch: 2,
            body: .object(["text": .string("pre replay")])
        )
        store.received(preCard, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-rewind-e2-replay" } ?? false))
        let postCard = try #require(store.feeds[conversation]?.first { $0.id == "c-post-e3" })
        #expect(timeline.cardSurvivesFeedClearFence(postCard.u7Card))
        #expect(!timeline.cardSurvivesFeedClearFence(preCard.u7Card))

        let t0 = Date(timeIntervalSince1970: 1_800_000_100)
        let u3 = item(
            "u3#0", seq: 102, role: "user", text: "after", at: t0, causalSeq: 102, turnID: "turn-3"
        )
        let lines = merged(
            [u3], feed: store.feed(conversation), timeline: timeline, settled: true, hasMore: false, clearFloor: 102
        )
        let ids = lines.map(\.id)
        #expect(ids.contains("u3#0"))
        #expect(ids.contains("feed-c-post-e3"))
    }

    @Test func tasksStoreOutOfOrderPostClearWebSocketCardBeforeClearBoundaryIsPreserved() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-out-of-order-clear-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-pre-e1","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-1","after_item_id":"u1#0","causal_seq":50,"causal_epoch":1,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-post-e2","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":51,"causal_epoch":2,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(preJSON)]}"#.utf8)
            }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-pre-e1"])
        #expect(timeline.feedClearFence == nil)

        // The hub pushes the post-clear card over the live WebSocket before the clear boundary signal arrives.
        let livePost = card(
            "c-post-e2", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u2#0", turnID: "turn-2", causalSeq: 51, causalEpoch: 2,
            body: .object(["text": .string("post")])
        )
        store.received(livePost, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-pre-e1", "c-post-e2"])

        // The clear boundary arrives with the next feed read; the live epoch-2 card survives and epoch-1 rows drop.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 50))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e2"])
        let preReplay = card(
            "c-pre-e1-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u1#0", turnID: "turn-1", causalSeq: 50, causalEpoch: 1,
            body: .object(["text": .string("pre replay")])
        )
        store.received(preReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-pre-e1-replay" } ?? false))
    }

    @Test func tasksStoreProvisionalMixedEpochSurvivorsThenSecondClearDropsPreClearRows() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-provisional-mixed-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let pre2JSON = #"{"id":"c-mixed-e2","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-2","after_item_id":"u2#0","causal_seq":50,"causal_epoch":2,"body":{"text":"e2"}}"#
        let pre3JSON = #"{"id":"c-mixed-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":51,"causal_epoch":3,"body":{"text":"e3"}}"#
        let post4JSON = #"{"id":"c-post-e4","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":52,"causal_epoch":4,"body":{"text":"e4"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(pre2JSON),\#(pre3JSON)],"clear_floor_seq":100,"clear_floor_at":"2027-01-15T08:00:00Z"}"#.utf8)
            }
            return Data(#"{"items":[\#(post4JSON)],"clear_floor_seq":200,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-mixed-e2", "c-mixed-e3"])

        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(timeline.feedClearFence?.clearEpoch == 4)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 51)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e4"])
        let preReplay = card(
            "c-mixed-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 51, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        store.received(preReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-mixed-e3-replay" } ?? false))
    }

    @Test func authoritativeLatestPageDoesNotMutateDroppedStoreAfterDeletion() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: "u7-authoritative-\(UUID().uuidString)")
        defer {
            TasksStore.shared.forget()
            ChatTimelineU7Store.shared.resetAll()
            try? FileManager.default.removeItem(at: folder)
        }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let model = try rewindModel(folder: folder, hub: hub)
        let conversation = "u7-authoritative-\(UUID().uuidString)"
        let row = try rewindSessionRow(machineID: "box", sessionID: conversation)
        model.applySessions([row.key.machineRef: [row]])
        let key = row.key
        let store = model.chat(key)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        _ = store.apply([u1], span: ItemSpan(history: "h1", from: nil, to: 1), backlog: true, hasMore: false)
        #expect(store.items.map(\.id) == ["u1#0"])

        let itemsPath = "/api/v1/sessions/box/\(conversation)/items"
        let gate = DeferredGate()
        defer { gate.release() }
        let itemsJSON = #"""
        {"items":[
          {"id":"u1#0","seq":1,"role":"user","kind":"text","text":"one","causal_seq":1,"turn_id":"turn-1"},
          {"id":"u2#0","seq":2,"role":"user","kind":"text","text":"late","causal_seq":2,"turn_id":"turn-2"}
        ],"has_more":false,"history":"h1","from_seq":1,"to_seq":2}
        """#
        hub.onAsync("GET", itemsPath) { _ in
            await gate.wait()
            return Data(itemsJSON.utf8)
        }
        let refresh = Task { await model.refreshBranchOverlay(key) }
        await waitUntil { hub.sent("GET", itemsPath).count >= 1 }
        #expect(hub.sent("GET", itemsPath).count >= 1)
        _ = model.keepingUndeletedConversations([
            try sessionRow(machineID: "box", sessionID: conversation, deleted: true)
        ])
        #expect(model.isDeletedConversation(key))
        #expect(model.existingChat(key) == nil)
        gate.release()
        await refresh.value
        #expect(store.items.map(\.id) == ["u1#0"])
        #expect(store.resets == 0)
        #expect(model.existingChat(key) == nil)
    }

    // MARK: - Per-card live provenance across evicted timeline projection and rewind

    @Test func tasksStoreEvictedTimelineProjectBeforeMergePreservesLiveOnlyPostClearCardAcrossClearAndReload() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-project-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-post-e4","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":51,"causal_epoch":4,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(preJSON)],"clear_floor_seq":100,"clear_floor_at":"2027-01-15T08:00:00Z"}"#.utf8)
            }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3"])
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).feedClearFence?.clearEpoch == 3)

        // The hub pushes the post-clear epoch-4 card over the live WebSocket before the clear boundary arrives.
        let livePost = card(
            "c-post-e4", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u4#0", turnID: "turn-4", causalSeq: 51, causalEpoch: 4,
            body: .object(["text": .string("post")])
        )
        store.received(livePost, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-post-e4"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-post-e4"])

        // The timeline is evicted while TasksStore keeps the cached feed and the per-card live-only provenance.
        ChatTimelineU7Store.shared.trimRetained(keeping: 0, protecting: [])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // Reopening the chat projects the cached feed BEFORE any TasksStore merge: the rebuilt timeline must receive
        // the per-card live provenance so the cached live-only epoch-4 card is not classified as loaded.
        let reopened = ChatTimelineU7Store.shared.timeline(for: conversation)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u3 = item("u3#0", seq: 50, role: "user", text: "three", at: t0.addingTimeInterval(1), causalSeq: 50, turnID: "turn-3")
        let u4 = item("u4#0", seq: 51, role: "user", text: "four", at: t0.addingTimeInterval(2), causalSeq: 51, turnID: "turn-4")
        let reopenedLines = merged(
            [u3, u4], feed: store.feed(conversation), timeline: reopened, settled: true, hasMore: false,
            liveCardIDs: store.liveOnlyCardIDs(for: conversation)
        )
        #expect(reopenedLines.map(\.id).contains("feed-c-cached-e3"))
        #expect(reopenedLines.map(\.id).contains("feed-c-post-e4"))
        #expect(reopened.liveOnlyCardIDs == ["c-post-e4"])
        #expect(reopened.feedClearFence == nil)

        // The clear boundary arrives with the next authoritative HTTP feed reload: the fence advances past the cached
        // loaded epoch-3 row to clearEpoch 4 (never 5) and the legitimate post-clear epoch-4 card survives.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(reopened.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e4"])
        let postCard = try #require(store.feeds[conversation]?.first { $0.id == "c-post-e4" })
        #expect(reopened.cardSurvivesFeedClearFence(postCard.u7Card))
        #expect(reopened.liveOnlyCardIDs.isEmpty)
        let delayedReplay = card(
            "c-cached-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        store.received(delayedReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-cached-e3-replay" } ?? false))
        #expect(!reopened.cardSurvivesFeedClearFence(delayedReplay.u7Card))
    }

    @Test func tasksStoreEvictedTimelineApplyBranchRewindPreservesLiveOnlyProvenance() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-rewind-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let preJSON = #"{"id":"c-cached-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-1","after_item_id":"u1#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-live-e4","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-1","after_item_id":"u1#0","causal_seq":51,"causal_epoch":4,"body":{"text":"post"}}"#
        let gate = DeferredGate()
        defer { gate.release() }
        var phase = 0
        hub.onAsync("GET", feedPath) { _ in
            if phase == 0 { return Data(#"{"items":[\#(preJSON)]}"#.utf8) }
            await gate.wait()
            return Data(#"{"items":[\#(preJSON),\#(postJSON)]}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3"])
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).liveOnlyCardIDs.isEmpty)

        // A live WebSocket push of the post-clear epoch-4 card marks it live-only in TasksStore.
        let livePost = card(
            "c-live-e4", conversation: conversation, at: t0.addingTimeInterval(2), kind: .notice,
            after: "u1#0", turnID: "turn-1", causalSeq: 51, causalEpoch: 4,
            body: .object(["text": .string("post")])
        )
        store.received(livePost, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-live-e4"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-live-e4"])

        // The timeline is evicted while TasksStore keeps the cached feed and the per-card live-only provenance.
        ChatTimelineU7Store.shared.trimRetained(keeping: 0, protecting: [])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // The authoritative branch rewind rebuilds the timeline from the cached feed before any merge and must pass
        // the retained per-card live-only provenance to the rebuilt timeline.
        phase = 1
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        store.resetFeedAfterRewind(
            conversation, group: "", items: [u1, a1], toTurn: 1, hasMore: false, api: hub.client
        )
        await waitUntil { hub.sent("GET", feedPath).count >= 2 }
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.liveOnlyCardIDs == ["c-live-e4"])
        #expect(!timeline.liveOnlyCardIDs.contains("c-cached-e3"))
        #expect(timeline.rewindContext != nil)
        #expect(timeline.retiredCardIDs.isEmpty)

        // The authoritative post-rewind feed reload confirms both rows and returns them to loaded provenance.
        gate.release()
        await waitUntil { store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-live-e4"] }
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-live-e4"])
        #expect(timeline.liveOnlyCardIDs.isEmpty)
    }

    @Test func tasksStoreEvictedTimelineFilteredPreClearStateRestoresFenceAcrossClearBoundary() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-filtered-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-receipt-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"receipt","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre receipt"}}"#
        let postJSON = #"{"id":"c-live-notice-e4","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":60,"causal_epoch":4,"body":{"text":"post notice"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(preJSON)],"clear_floor_seq":100,"clear_floor_at":"2027-01-15T08:00:00Z"}"#.utf8)
            }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-receipt-e3"])
        #expect(ChatTimelineU7Store.shared.timeline(for: conversation).feedClearFence?.clearEpoch == 3)

        // The hub pushes the post-clear epoch-4 notice over the live WebSocket before the clear boundary arrives.
        let liveNotice = card(
            "c-live-notice-e4", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u4#0", turnID: "turn-4", causalSeq: 60, causalEpoch: 4,
            body: .object(["text": .string("post notice")])
        )
        store.received(liveNotice, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-receipt-e3", "c-live-notice-e4"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-live-notice-e4"])
        // Production ChatView hides the receipt from the drawn feed while TasksStore keeps it in the cached feed.
        #expect(ChatLines.drawnFeed(store.feed(conversation)).map(\.id) == ["c-live-notice-e4"])

        // The timeline is evicted while TasksStore keeps the cached feed and the per-card live-only provenance.
        ChatTimelineU7Store.shared.trimRetained(keeping: 0, protecting: [])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // Reopening the chat projects the drawn feed before any merge; the complete cached feed restores causal state.
        let reopened = ChatTimelineU7Store.shared.timeline(for: conversation)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let u3 = item("u3#0", seq: 50, role: "user", text: "three", at: t0.addingTimeInterval(1), causalSeq: 50, turnID: "turn-3")
        let u4 = item("u4#0", seq: 51, role: "user", text: "four", at: t0.addingTimeInterval(2), causalSeq: 51, turnID: "turn-4")
        let reopenedLines = merged(
            [u3, u4], feed: store.feed(conversation), timeline: reopened, settled: true, hasMore: false,
            liveCardIDs: store.liveOnlyCardIDs(for: conversation), stateFeed: store.feed(conversation)
        )
        let reopenedIDs = reopenedLines.map(\.id)
        #expect(reopenedIDs.contains("feed-c-live-notice-e4"))
        #expect(!reopenedIDs.contains("feed-c-cached-receipt-e3"))
        #expect(reopened.liveOnlyCardIDs == ["c-live-notice-e4"])
        #expect(reopened.feedClearFence == nil)

        // The clear boundary arrives with the next authoritative HTTP feed reload: the hidden loaded epoch-3 receipt
        // restores clearEpoch 4 and clearBeforeSeq 50 (never (2, 0)), so the epoch-4 notice survives and the receipt drops.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(reopened.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-live-notice-e4"])
        let notice = try #require(store.feeds[conversation]?.first { $0.id == "c-live-notice-e4" })
        #expect(reopened.cardSurvivesFeedClearFence(notice.u7Card))
        // Post-clear transcript items sit at the new inclusive clear floor (wire 101 + 1).
        let u4Post = item(
            "u4#0", seq: 102, role: "user", text: "four", at: t0.addingTimeInterval(2), causalSeq: 102, turnID: "turn-4"
        )
        let postLines = merged(
            [u4Post], feed: store.feed(conversation), timeline: reopened, settled: true, hasMore: false,
            clearFloor: 102, liveCardIDs: store.liveOnlyCardIDs(for: conversation),
            stateFeed: store.feed(conversation)
        )
        #expect(postLines.map(\.id).contains("feed-c-live-notice-e4"))
        #expect(!postLines.map(\.id).contains("feed-c-cached-receipt-e3"))
        // A delayed epoch-3 replay is rejected both by the fence predicate and by store.received.
        let delayedReplay = card(
            "c-cached-receipt-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        #expect(!reopened.cardSurvivesFeedClearFence(delayedReplay.u7Card))
        store.received(delayedReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-cached-receipt-e3-replay" } ?? false))
    }

    private func silentRoundItems() -> [Item] {
        let epoch = Date(timeIntervalSince1970: 1_800_000_000)
        func make(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
            Item(id: "quiet-\(seq)#0", seq: seq, ts: epoch.addingTimeInterval(TimeInterval(seq * 10)),
                 role: role, kind: kind, text: text)
        }
        var input = make(1, role: "user", text: "Synthetic supervision input")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        var read = make(2, kind: .toolUse)
        read.toolName = "Bash"
        read.toolUseID = "call-read"
        var readResult = make(3, role: "user", kind: .toolResult, text: "Synthetic tool output")
        readResult.toolUseID = "call-read"
        var finish = make(4, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "call-finish"
        var finishResult = make(5, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        finishResult.toolUseID = "call-finish"
        var nextInput = make(7, role: "user", text: "A real next request")
        nextInput.clientMsgID = "real-next-request"
        return [input, read, readResult, finish, finishResult, make(6), nextInput, make(8)]
    }

    @Test func tasksStoreEvictedTimelineSilentRoundHiddenStateRestoresFenceWithoutRendering() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-silent-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-receipt-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"receipt","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre receipt"}}"#
        let postJSON = #"{"id":"c-live-task-e4","conversation":"\#(conversation)","at":"2027-01-15T08:00:30Z","kind":"task","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":60,"causal_epoch":4,"body":{"text":"post task"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 {
                return Data(#"{"items":[\#(preJSON)],"clear_floor_seq":100,"clear_floor_at":"2027-01-15T08:00:00Z"}"#.utf8)
            }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-receipt-e3"])

        // A live .task card lands inside the silent round's activity interval: drawnFeed keeps it, Projection.feed hides it.
        let liveTask = card(
            "c-live-task-e4", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_030),
            kind: .task, after: "u4#0", turnID: "turn-4", causalSeq: 60, causalEpoch: 4,
            body: .object(["text": .string("post task")])
        )
        store.received(liveTask, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-receipt-e3", "c-live-task-e4"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-live-task-e4"])
        #expect(ChatLines.drawnFeed(store.feed(conversation)).map(\.id) == ["c-live-task-e4"])
        let silentItems = silentRoundItems()
        let silentProjection = ChatLines(openWork: [], foldSupervision: true, main: true)
            .projection(ChatStore.rebuild(silentItems, settled: nil).blocks, live: nil)
        #expect(silentProjection.feed(ChatLines.drawnFeed(store.feed(conversation)), for: .timeline).isEmpty)

        // Eviction keeps only the cached feed and live-only provenance in TasksStore.
        ChatTimelineU7Store.shared.trimRetained(keeping: 0, protecting: [])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // Reopening projects an empty drawn feed; the hidden state rows restore the loaded epoch and high water.
        let reopened = ChatTimelineU7Store.shared.timeline(for: conversation)
        let reopenedLines = merged(
            silentItems, feed: store.feed(conversation), timeline: reopened, settled: true, hasMore: false,
            liveCardIDs: store.liveOnlyCardIDs(for: conversation), stateFeed: store.feed(conversation)
        )
        #expect(reopenedLines.contains { $0.holds("quiet-7#0") })
        #expect(!reopenedLines.map(\.id).contains("feed-c-live-task-e4"))
        #expect(!reopenedLines.map(\.id).contains("feed-c-cached-receipt-e3"))
        #expect(reopened.liveOnlyCardIDs == ["c-live-task-e4"])
        #expect(reopened.feedClearFence == nil)

        // The clear boundary arrives with the authoritative reload: the hidden loaded epoch-3 receipt restores (4, 50).
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(reopened.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-live-task-e4"])
        let reloadedLines = merged(
            silentItems, feed: store.feed(conversation), timeline: reopened, settled: true, hasMore: false,
            liveCardIDs: store.liveOnlyCardIDs(for: conversation), stateFeed: store.feed(conversation)
        )
        #expect(!reloadedLines.map(\.id).contains("feed-c-live-task-e4"))
        #expect(!reloadedLines.map(\.id).contains("feed-c-cached-receipt-e3"))
    }

    @Test func tasksStoreEvictedTimelineApplyBranchRewindDropsRetiredLiveOnlyProvenance() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-rewind-retire-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let keepJSON = #"{"id":"c-keep","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-1","after_item_id":"u1#0","causal_seq":50,"causal_epoch":1,"body":{"text":"keep"}}"#
        let gate = DeferredGate()
        defer { gate.release() }
        var phase = 0
        hub.onAsync("GET", feedPath) { _ in
            if phase == 0 { return Data(#"{"items":[\#(keepJSON)]}"#.utf8) }
            await gate.wait()
            return Data(#"{"items":[\#(keepJSON)]}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-keep"])

        // A live WebSocket push of a card anchored to the retracted tail turn marks it live-only in TasksStore.
        let liveRetire = card(
            "c-live-retire", conversation: conversation, at: t0.addingTimeInterval(2), kind: .notice,
            after: "u2#0", turnID: "turn-2", causalSeq: 52, causalEpoch: 1,
            body: .object(["text": .string("retire")])
        )
        store.received(liveRetire, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-keep", "c-live-retire"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-live-retire"])

        ChatTimelineU7Store.shared.trimRetained(keeping: 0, protecting: [])
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // The authoritative branch rewind retracts turn 2: the retired live-only card leaves the surviving live window.
        phase = 1
        let u1 = item("u1#0", seq: 1, role: "user", text: "one", at: t0, causalSeq: 1, turnID: "turn-1")
        let a1 = item("a1#0", seq: 2, role: "assistant", text: "first", at: t0.addingTimeInterval(1), causalSeq: 1)
        let u2 = item("u2#0", seq: 3, role: "user", text: "two", at: t0.addingTimeInterval(3), causalSeq: 2, turnID: "turn-2")
        store.resetFeedAfterRewind(
            conversation, group: "", items: [u1, a1, u2], toTurn: 1, hasMore: false, api: hub.client
        )
        await waitUntil { hub.sent("GET", feedPath).count >= 2 }
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(timeline.retiredCardIDs.contains("c-live-retire"))
        #expect(!timeline.retiredCardIDs.contains("c-keep"))
        #expect(!timeline.liveOnlyCardIDs.contains("c-live-retire"))
        #expect(timeline.liveOnlyCardIDs.isEmpty)
        gate.release()
    }

    @Test func tasksStoreLegacyLiveCardIsNotTrackedAsLiveOnlyProvenance() async throws {
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-legacy-live-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.resetAll()
        }
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        // A legacy live card without causal fields keeps the wall-clock path and never becomes live-only provenance.
        let legacy = card(
            "c-legacy", conversation: conversation, at: t0, kind: .notice,
            body: .object(["text": .string("legacy")])
        )
        store.received(legacy, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-legacy"])
        #expect(store.liveOnlyCardIDs(for: conversation).isEmpty)

        // A causal live card is tracked per card.
        let causalLive = card(
            "c-causal-live", conversation: conversation, at: t0.addingTimeInterval(1), kind: .notice,
            after: "u1#0", turnID: "turn-1", causalSeq: 10, causalEpoch: 1,
            body: .object(["text": .string("causal")])
        )
        store.received(causalLive, group: "")
        #expect(store.feeds[conversation]?.map(\.id) == ["c-legacy", "c-causal-live"])
        #expect(store.liveOnlyCardIDs(for: conversation) == ["c-causal-live"])
    }

    // MARK: - Per-card live provenance across timeline eviction

    @Test func tasksStoreEvictedTimelineNewLivePushWithCachedPreClearRowAdvancesFenceThenClearDropsReplays() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-new-live-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-post-e4","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":52,"causal_epoch":4,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 { return Data(#"{"items":[\#(preJSON)]}"#.utf8) }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3"])

        // Timeline eviction keeps TasksStore's cached epoch-3 row while the timeline is rebuilt from scratch.
        ChatTimelineU7Store.shared.resetTimeline(conversation)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // A new live card is pushed over the WebSocket alongside the cached epoch-3 row: only the new card is live.
        let newLive = card(
            "c-live-e3", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 51, causalEpoch: 3,
            body: .object(["text": .string("live")])
        )
        store.received(newLive, group: "")
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-live-e3"])
        #expect(timeline.feedClearFence == nil)

        // The new /clear commits: the fence moves past the cached epoch-3 rows the rebuilt timeline re-synced.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(timeline.feedClearFence?.clearEpoch == 4)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 51)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e4"])
        let delayedReplay = card(
            "c-cached-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        store.received(delayedReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-cached-e3-replay" } ?? false))
        #expect(!timeline.cardSurvivesFeedClearFence(delayedReplay.u7Card))
        let postCard = try #require(store.feeds[conversation]?.first { $0.id == "c-post-e4" })
        #expect(timeline.cardSurvivesFeedClearFence(postCard.u7Card))
    }

    @Test func tasksStoreEvictedTimelineInPlaceLiveUpdateOfCachedRowAdvancesFenceThenClearDropsReplays() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-in-place-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre one"}}"#
        let postJSON = #"{"id":"c-post-e4","conversation":"\#(conversation)","at":"2027-01-15T09:00:05Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":52,"causal_epoch":4,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 { return Data(#"{"items":[\#(preJSON)]}"#.utf8) }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3"])
        ChatTimelineU7Store.shared.resetTimeline(conversation)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // A WebSocket update replaces the cached epoch-3 row in place: an existing cached row never becomes live-only.
        let updated = card(
            "c-cached-e3", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre two")])
        )
        store.received(updated, group: "")
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(ChatTimelineU7Store.shared.retainedConversations.contains(conversation))
        #expect(store.feeds[conversation]?.count == 1)
        #expect(store.feeds[conversation]?.first?.body == updated.body)
        #expect(timeline.feedClearFence == nil)

        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(timeline.feedClearFence?.clearEpoch == 4)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 50)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e4"])
        let delayedReplay = card(
            "c-cached-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        store.received(delayedReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-cached-e3-replay" } ?? false))
        #expect(!timeline.cardSurvivesFeedClearFence(delayedReplay.u7Card))
    }

    @Test func tasksStoreEvictedTimelineOutOfOrderPostClearCardSurvivesClearAndDropsPreClearReplays() async throws {
        let hub = FakeHub()
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore)
        let conversation = "u7-evict-out-of-order-\(UUID().uuidString)"
        defer {
            store.forget()
            ChatTimelineU7Store.shared.reset(conversation)
        }
        let feedPath = "/api/v1/assistant/conversations/\(conversation)/feed"
        var phase = 0
        let preJSON = #"{"id":"c-cached-e3","conversation":"\#(conversation)","at":"2027-01-15T08:00:01Z","kind":"notice","turn_id":"turn-3","after_item_id":"u3#0","causal_seq":50,"causal_epoch":3,"body":{"text":"pre"}}"#
        let postJSON = #"{"id":"c-post-e4","conversation":"\#(conversation)","at":"2027-01-15T08:00:02Z","kind":"notice","turn_id":"turn-4","after_item_id":"u4#0","causal_seq":51,"causal_epoch":4,"body":{"text":"post"}}"#
        hub.on("GET", feedPath) { _ in
            if phase == 0 { return Data(#"{"items":[\#(preJSON)]}"#.utf8) }
            return Data(#"{"items":[\#(postJSON)],"clear_floor_seq":101,"clear_floor_at":"2027-01-15T09:00:00Z"}"#.utf8)
        }
        let first = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await first.value
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3"])
        ChatTimelineU7Store.shared.resetTimeline(conversation)
        #expect(!ChatTimelineU7Store.shared.retainedConversations.contains(conversation))

        // The hub pushes an out-of-order post-clear epoch-4 card over the live WebSocket before the clear boundary.
        let livePost = card(
            "c-post-e4", conversation: conversation, at: Date(timeIntervalSince1970: 1_800_000_002),
            kind: .notice, after: "u4#0", turnID: "turn-4", causalSeq: 51, causalEpoch: 4,
            body: .object(["text": .string("post")])
        )
        store.received(livePost, group: "")
        let timeline = ChatTimelineU7Store.shared.timeline(for: conversation)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-cached-e3", "c-post-e4"])
        #expect(timeline.feedClearFence == nil)

        // The clear boundary arrives with a later feed read: the live epoch-4 card is not a loaded pre-clear row, so
        // the fence stops at epoch 4 and keeps it, while epoch-3 rows and their delayed replays are dropped.
        phase = 1
        let second = try #require(store.load(conversation, refreshTodos: false, api: hub.client))
        await second.value
        #expect(timeline.feedClearFence?.clearEpoch == 4)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 50)
        #expect(store.feeds[conversation]?.map(\.id) == ["c-post-e4"])
        let postCard = try #require(store.feeds[conversation]?.first { $0.id == "c-post-e4" })
        #expect(timeline.cardSurvivesFeedClearFence(postCard.u7Card))
        let delayedReplay = card(
            "c-cached-e3-replay", conversation: conversation, at: Date(timeIntervalSince1970: 1_900_000_000),
            kind: .notice, after: "u3#0", turnID: "turn-3", causalSeq: 50, causalEpoch: 3,
            body: .object(["text": .string("pre replay")])
        )
        store.received(delayedReplay, group: "")
        #expect(!(store.feeds[conversation]?.contains { $0.id == "c-cached-e3-replay" } ?? false))
        #expect(!timeline.cardSurvivesFeedClearFence(delayedReplay.u7Card))
    }

}
