import Foundation
import Testing
@testable import Persona
import PersonaWire

/// A to-do several plans ran one after another (#11854): each plan's line keeps the Agents it started, and one that started
/// none leaves the task to the later plan's card. Replays spec/fixtures/plan-continuation/cases.json.
struct PlanContinuationTests {
    private static let repo = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    private struct Fixture: Decodable {
        struct Card: Decodable, Equatable {
            var todo: String?
            var agent: String?
            var superseded: Bool?
            var state: String?
        }
        struct Case: Decodable {
            var name: String
            var plans: [TaskPlan]
            var todos: [TodoItem]
            var expected: [String: [Card]]
        }
        var conversation: String
        var cases: [Case]
    }

    private static func fixture() throws -> Fixture {
        try JSON.decoder.decode(Fixture.self, from: Data(contentsOf: repo.appending(path: "spec/fixtures/plan-continuation/cases.json")))
    }

    private func cards(_ plan: TaskPlan, plans: [TaskPlan], todos: [TodoItem]) throws -> [Fixture.Card] {
        let line = FeedItem(id: "line-" + plan.id, conversation: plan.conversation, at: try #require(plan.createdAt), kind: .plan,
                            ref: plan.id, body: nil)
        let byID = Dictionary(uniqueKeysWithValues: todos.map { ($0.id, $0) })
        let entries = try #require(DispatchedTasks.entries(
            for: line, plans: Dictionary(uniqueKeysWithValues: plans.map { ($0.id, $0) }), titleOf: { byID[$0]?.title },
            fallback: "Task", madeBy: { id in todos.filter { $0.planID == id }.map(\.id) }
        ))
        return entries.flatMap { entry in
            DispatchedTasks.cards(of: entry, todo: entry.todoID.flatMap { byID[$0] }).map { card in
                let todo = card.todoID.flatMap { byID[$0] }
                if let session = card.sessionID {
                    return Fixture.Card(todo: card.todoID, agent: session, superseded: card.successor != nil)
                }
                let state: String = if todo == nil, card.todoID != nil {
                    "missing"
                } else {
                    switch DispatchHandoffCard.resolveUnstartedMeta(entry: card, todo: todo, superseded: nil, startFailureCard: nil,
                                                                    fallbackFailure: card.error, sync: .init(loaded: true)) {
                    case .starting: "starting"
                    case .closedEarly: "closed"
                    case .failed: "failed"
                    default: "other"
                    }
                }
                return Fixture.Card(todo: card.todoID, agent: nil, state: state)
            }
        }
    }

    @Test func sharedCases() throws {
        let fixture = try Self.fixture()
        #expect(!fixture.cases.isEmpty)
        for tc in fixture.cases {
            for plan in tc.plans where plan.conversation == fixture.conversation {
                #expect(try cards(plan, plans: tc.plans, todos: tc.todos) == tc.expected[plan.id], "\(tc.name): \(plan.id)")
            }
        }
    }

    /// A plan's own `task` lines stay the plan's once a later plan, here in another conversation, took its to-do.
    @Test func aTaskLineOfAnEarlierPlanDrawsNoSecondCard() throws {
        let tc = try #require(try Self.fixture().cases.first { $0.name == "carried-on-in-another-conversation" })
        let plans = Dictionary(uniqueKeysWithValues: tc.plans.map { ($0.id, $0) })
        func line(_ ref: String) -> FeedItem {
            FeedItem(id: "line-" + ref, conversation: "main", at: .now, kind: .task, ref: ref, body: nil)
        }
        #expect(DispatchedTasks.entries(for: line("todo_t"), plans: plans, titleOf: { _ in nil }, fallback: "Task") == [])
        #expect(DispatchedTasks.entries(for: line("todo_other"), plans: plans, titleOf: { _ in nil }, fallback: "Task")?.count == 1)
    }

    /// The ids a cleared link is found by come from the hub only: an edited Start never sends them back.
    @Test func theKeptIdsAreNotSentBack() throws {
        let raw = #"{"title":"t","prompt":"p","machine":"m","cwd":"/p","continues":"a","reuse_todo":"a","reserved_todo_id":"a"}"#
        let task = try JSON.decoder.decode(PlanTask.self, from: Data(raw.utf8))
        #expect([task.continues, task.reuseTodo, task.reservedTodoID] == ["a", "a", "a"])
        let sent = try JSON.decoder.decode([String: JSONValue].self, from: JSONEncoder().encode(task))
        #expect(sent["continues"] == nil && sent["reuse_todo"] == nil && sent["reserved_todo_id"] == nil)
    }

    /// An earlier plan's card says how its own Agent is. The to-do's question or a cut-off turn is the later plan's to say.
    @Test func anEarlierPlansCardReportsOnlyItsOwnAgent() throws {
        func session(_ state: String) throws -> Session {
            try JSON.decoder.decode(Session.self, from: Data("""
            {"machine_id":"m","session_id":"s","title":"s","cwd":"/p","updated_at":"2026-11-10T09:00:00Z",
             "state":"\(state)","status":"idle","turn_error":"boom"}
            """.utf8))
        }
        #expect(DispatchHandoffCard.earlierState(nil, over: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("idle"), over: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("unread"), over: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("working"), over: false) == .working)
        #expect(DispatchHandoffCard.earlierState(try session("needs_you"), over: false) == .needsYou)
        // let go of, or the task closed: what the Agent does since is another task's
        #expect(DispatchHandoffCard.earlierState(try session("working"), over: true) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("needs_you"), over: true) == .done)
    }

    /// From launch to cancelled and off the list, for a to-do another conversation took over: this feed never gets that
    /// plan, and the card is starting only before its to-do is named.
    @Test func aPlanTakenOverFromAnotherConversationIsNeverStartingAgain() throws {
        let mark: UInt64 = 1_794_297_660_000
        func plan(_ fields: String) throws -> TaskPlan {
            try JSON.decoder.decode(TaskPlan.self, from: Data(#"""
            {"id":"a","conversation":"main","state":"started","created_at":"2026-11-10T08:00:00Z","tasks":[
             {"title":"t","prompt":"p","machine":"m","cwd":"/p","reserved_todo_id":"t"\#(fields)}]}
            """#.utf8))
        }
        func todo(_ agents: String, _ fields: String = "") throws -> TodoItem {
            try JSON.decoder.decode(TodoItem.self, from: Data(#"""
            {"id":"t","title":"t","origin":"main","plan_id":"a","created_at":"2026-11-10T08:00:00Z","agents":[\#(agents)]\#(fields)}
            """#.utf8))
        }
        func drawn(_ plan: TaskPlan, _ todo: TodoItem?) throws -> DispatchedTasks.Entry {
            let line = FeedItem(id: "line", conversation: "main", at: try #require(plan.createdAt), kind: .plan, ref: "a", body: nil)
            let entries = try #require(DispatchedTasks.entries(for: line, plans: ["a": plan], titleOf: { $0 == todo?.id ? todo?.title : nil },
                                                               fallback: "Task"))
            let cards = entries.flatMap { DispatchedTasks.cards(of: $0, todo: $0.todoID == todo?.id ? todo : nil) }
            #expect(cards.count == 1)
            return try #require(cards.first)
        }
        func unstarted(_ entry: DispatchedTasks.Entry, synced: UInt64) -> DispatchHandoffCard.Meta {
            DispatchHandoffCard.resolveUnstartedMeta(entry: entry, todo: nil, superseded: nil, startFailureCard: nil, fallbackFailure: nil,
                                                     sync: .init(loaded: true, syncedWriteSeq: synced))
        }
        let ran = #"{"machine_id":"m","session_id":"first","linked_at":"2026-11-10T08:01:00Z""#
        let next = #"{"machine_id":"m","session_id":"third","linked_at":"2026-11-10T12:01:00Z""#
        let letGo = ran + #","released_at":"2026-11-10T12:00:00Z"}"#

        // launching: started, its to-do not made yet, so no mark
        let launching = try drawn(plan(""), nil)
        #expect(launching.todoID == nil && unstarted(launching, synced: mark) == .starting)
        // running: the to-do's own state
        let running = try drawn(plan(#","todo_id":"t","todo_write_seq":\#(mark)"#), todo(ran + "}"))
        #expect(running.sessionID == "first" && running.successor == nil)
        // taken over, then cancelled there: only its own Agent, let go of
        let taken = try plan(#","todo_write_seq":\#(mark)"#)
        for held in [try todo(next + "}," + letGo),
                     try todo(next + #","released_at":"2026-11-10T13:00:00Z"},"# + letGo,
                              #","done_at":"2026-11-10T13:00:00Z","cancelled_at":"2026-11-10T13:00:00Z""#)] {
            let card = try drawn(taken, held)
            #expect(card.sessionID == "first" && card.successor == .unseen && card.releasedAt != nil)
        }
        // it started no Agent: the task's newest one, with the to-do's state
        let bare = try drawn(taken, todo(next + "}"))
        #expect(bare.sessionID == "third" && bare.successor == nil)
        // reopened after enough later tasks closed: the list no longer has the row
        let gone = try drawn(taken, nil)
        #expect(gone.todoID == "t" && unstarted(gone, synced: mark) == .gone)
    }
}
