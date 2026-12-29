import Foundation
import Testing
@testable import PersonaKit

/// Where cards go when no message bounds them (`spec/fixtures/chat-timeline/time_placement.json`). The entries carry
/// the exchange starts the app derives from its rows, and the app's own tests replay the same cases from raw items.
struct ChatTimelineU7PlacementTests {
    private struct Fixture: Decodable {
        struct Row: Decodable {
            let id: String
            let seq: Int64
            let role: String
            let kind: String
            let wake: Bool?
            let atMs: Int64
            let text: String?
            let compact: [String: String]?
            let modelSwitch: String?
            let fold: Fold?
            let toolUseId: String?
            let drawn: Bool?

            struct Fold: Decodable { let scope: String }

            /// A call's result or picture, or a turn's end: it belongs to earlier work, wherever it lands.
            var late: Bool {
                wake != true && (["tool_result", "turn_duration"].contains(kind) || (kind == "image" && toolUseId != nil))
            }

            /// Whether the row is a compaction's, and whether that one ended the exchange by itself.
            var compaction: (notice: Bool, ended: Bool) {
                guard kind == "notice", wake != true else { return (false, false) }
                let words = text ?? ""
                if words == "压缩上下文" || words.hasPrefix("Compacted while idle") { return (true, true) } // i18n-ignore: hub text
                return (compact != nil || words == "已从压缩的上下文继续", ["manual", "idle"].contains(compact?["trigger"])) // i18n-ignore: hub text
            }
        }

        struct Card: Decodable {
            let id: String
            let causalSeq: Int64
            let causalEpoch: Int64
            let atMs: Int64
            let afterItemId: String?
        }

        struct Case: Decodable {
            let name: String
            let hasMore: Bool
            let error: Bool
            let items: [Row]
            let cards: [Card]
            let expectedOrder: [String]
        }

        let cases: [Case]
    }

    private static func cases() throws -> [Fixture.Case] {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<6 { root.deleteLastPathComponent() }
        let data = try Data(contentsOf: root.appendingPathComponent("spec/fixtures/chat-timeline/time_placement.json"))
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(Fixture.self, from: data).cases
    }

    private static func stamp(_ ms: Int64) -> U7.Timestamp { U7.Timestamp(atNs: ms * 1_000_000, atMs: ms) }

    private static func input(_ scenario: Fixture.Case) -> U7.LiveProjectInput {
        var entries: [U7.ProjectedEntry] = [], starts: [String: U7.Timestamp] = [:]
        var place: Int64 = 0
        var ended = !scenario.hasMore, working = false, started = scenario.hasMore
        for row in scenario.items {
            let user = row.role == "user" && !row.late, fold = row.fold?.scope == "background", compaction = row.compaction
            let closes = row.kind == "recap" || row.modelSwitch != nil || fold
            let work = !closes && !compaction.notice && !row.late
            let opens = user || row.wake == true || fold || (ended && work)
            if opens || place == 0 { place = row.seq }
            if opens || (!started && !row.late) { starts[row.id] = stamp(row.atMs) }
            if !row.late { started = true }
            if opens || work { (ended, working) = (false, true) }
            if closes || compaction.ended || (compaction.notice && !working) { (ended, working) = (true, false) }
            entries.append(U7.ProjectedEntry(
                id: row.id, role: user ? .user : .assistant, turn: 1, causalSeq: place,
                atNs: row.atMs * 1_000_000, atMs: row.atMs, anchors: [U7.Anchor(id: row.id, causalSeq: place)]
            ))
        }
        var input = U7.LiveProjectInput(
            entries: entries,
            cards: scenario.cards.map {
                U7.FeedCard(id: $0.id, kind: "task", causalSeq: $0.causalSeq, causalEpoch: $0.causalEpoch,
                            afterItemID: $0.afterItemId, atNs: $0.atMs * 1_000_000, atMs: $0.atMs)
            },
            transcriptItems: scenario.items.map {
                U7.Item(id: $0.id, role: $0.role == "user" ? .user : .assistant, turn: $0.seq,
                        atNs: $0.atMs * 1_000_000, atMs: $0.atMs)
            },
            settled: true, error: scenario.error, hasMore: scenario.hasMore
        )
        input.inputTimes = starts
        input.earliest = scenario.hasMore ? scenario.items.first.map { stamp($0.atMs) } : nil
        return input
    }

    @Test func replaysEverySharedPlacementCase() throws {
        let cases = try Self.cases()
        #expect(cases.count >= 26)
        for scenario in cases {
            let projection = U7.LiveTimeline(conversation: scenario.name).project(Self.input(scenario))
            let undrawn = Set(scenario.items.filter { $0.drawn == false }.map(\.id))
            #expect(projection.order.filter { !undrawn.contains($0) } == scenario.expectedOrder, "\(scenario.name)")
        }
    }

    /// A subagent's wake draws no notice, so on the phone its reply is the first row: older cards stay above it, and a
    /// receipt from its process still goes before it.
    @Test func aReplyCanOpenItsExchangeAndEndItsProcess() {
        func entry(_ id: String, _ role: U7.Role, _ seq: Int64) -> U7.ProjectedEntry {
            U7.ProjectedEntry(id: id, role: role, turn: 1, causalSeq: seq, atNs: seq * 100, atMs: nil,
                              anchors: [U7.Anchor(id: id, causalSeq: seq)])
        }
        func card(_ id: String, _ ns: Int64) -> U7.FeedCard {
            U7.FeedCard(id: id, kind: "card", causalSeq: ns, causalEpoch: 1, atNs: ns, atMs: nil)
        }
        var input = U7.LiveProjectInput(
            entries: [entry("u1", .user, 1), entry("a1", .assistant, 2), entry("a2", .assistant, 9)],
            cards: [card("task", 300), card("receipt", 850), card("later", 860)]
        )
        input.inputTimes = ["u1": U7.Timestamp(atNs: 100, atMs: nil), "a2": U7.Timestamp(atNs: 800, atMs: nil)]
        input.processEnds = ["a2": U7.Timestamp(atNs: 900, atMs: nil)]
        input.processRecords = ["receipt"]
        #expect(U7.LiveTimeline(conversation: "opens").project(input).order == ["u1", "a1", "task", "receipt", "a2", "later"])
    }

    /// A settled card is remembered while the window does not reach it, so it comes back in place without its anchor.
    @Test func aSettledCardWaitsWhileItsPageIsUnloaded() throws {
        let scenario = try #require(try Self.cases().first { $0.name == "a_failed_turn_does_not_pull_down_unloaded_cards" })
        let timeline = U7.LiveTimeline(conversation: "waits")
        var input = Self.input(scenario)
        (input.hasMore, input.earliest) = (false, nil)
        let complete = ["u8", "a8", "c1", "c9"]
        #expect(timeline.project(input).order == complete)
        input = Self.input(scenario)
        let partial = timeline.project(input)
        #expect(partial.order == scenario.expectedOrder)
        #expect(partial.held == ["c1"])
        #expect(timeline.settledFallbackIDs == ["c1", "c9"])
        (input.hasMore, input.earliest) = (false, nil)
        #expect(timeline.project(input).order == complete)
    }
}
