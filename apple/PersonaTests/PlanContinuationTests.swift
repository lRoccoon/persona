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
        #expect(DispatchHandoffCard.earlierState(nil, closed: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("idle"), closed: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("unread"), closed: false) == .done)
        #expect(DispatchHandoffCard.earlierState(try session("working"), closed: false) == .working)
        #expect(DispatchHandoffCard.earlierState(try session("needs_you"), closed: false) == .needsYou)
        #expect(DispatchHandoffCard.earlierState(try session("working"), closed: true) == .done)
    }
}
