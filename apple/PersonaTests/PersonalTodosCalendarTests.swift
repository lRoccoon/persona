import Foundation
import PersonaWire
import PersonalTodos
import Testing
@testable import Persona

/// Personal To-dos' calendar (#24892): the module's calendar entries as the to-dos calendar's to-dos, what was saved
/// from the calendar drawn as saved until a read catches up, and a move as the module's edit.
@MainActor
struct PersonalTodosCalendarTests {
    private static func calendar(_ entries: String) throws -> PersonalTodoCalendar {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try decoder.decode(PersonalTodoCalendar.self, from: Data(#"{"time_zone":"UTC","entries":[\#(entries)]}"#.utf8))
    }

    private static let timed = #"{"id":"todo_1","title":"Dentist","day":"2026-12-08","due_at":"2026-12-08T09:30:00Z","all_day":false,"done":false,"reminding":true}"#
    private static let allDay = #"{"id":"todo_2","title":"Pay rent","day":"2026-12-09","all_day":true,"done":true,"reminding":false}"#
    private static let scheduled = #"{"id":"todo_3","title":"Ship the report","day":"2026-12-10","all_day":true,"done":false,"reminding":false,"schedule_only":true}"#

    @Test func entriesBecomeToDosDueOnTheirDayOrMoment() throws {
        let todos = PersonalCalendarItems.todos(try Self.calendar([Self.timed, Self.allDay].joined(separator: ",")))
        #expect(todos.map(\.id) == ["todo_1", "todo_2"])
        let dentist = try #require(todos.first)
        #expect(dentist.dueAt == ISO8601DateFormatter().date(from: "2026-12-08T09:30:00Z"))
        #expect(dentist.dueDate == nil)
        #expect(!dentist.isDone)
        #expect(dentist.remindAt != nil && dentist.remindedAt == nil)
        let rent = try #require(todos.last)
        #expect(rent.dueAt == nil)
        #expect(rent.dueDate == "2026-12-09")
        #expect(rent.isDone)
        #expect(rent.remindAt == nil)
    }

    @Test func savedHereIsDrawnAsSavedUntilAReadHasIt() throws {
        let read = try Self.calendar([Self.timed, Self.allDay].joined(separator: ","))
        var pending = PersonalCalendarItems.Pending()
        pending.done["todo_1"] = true
        pending.due["todo_2"] = .day("2026-12-11")
        let drawn = PersonalCalendarItems.todos(read, pending: pending)
        #expect(drawn[0].isDone)
        #expect(drawn[1].dueDate == "2026-12-11")

        // a read from before the saves keeps them; one that has them, or no longer lists the to-do, lets them go
        pending.settle(with: read)
        #expect(pending.done["todo_1"] == true && pending.due["todo_2"] == .day("2026-12-11"))
        let caughtUp = try Self.calendar(Self.timed.replacingOccurrences(of: #""done":false"#, with: #""done":true"#))
        pending.settle(with: caughtUp)
        #expect(pending.done.isEmpty)
        #expect(pending.due.isEmpty)
    }

    @Test func aScheduleOnlyItemIsKnown() throws {
        let read = try Self.calendar([Self.timed, Self.scheduled].joined(separator: ","))
        #expect(PersonalCalendarItems.isScheduleOnly("todo_3", in: read))
        #expect(!PersonalCalendarItems.isScheduleOnly("todo_1", in: read))
        #expect(!PersonalCalendarItems.isScheduleOnly("todo_3", in: nil))
    }

    @Test func aMoveSetsOneDueFieldAndClearsTheOther() throws {
        let at = try #require(ISO8601DateFormatter().date(from: "2026-12-08T09:30:00Z"))
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        func body(_ due: APIClient.TodoPlanChange.Due) throws -> [String: String?] {
            let data = try encoder.encode(PersonalTodoEdit(plan: PersonalCalendarItems.plan(due)))
            let object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
            return object.mapValues { $0 as? String }
        }
        let timed = try body(.at(at))
        #expect(timed.keys.sorted() == ["due_at", "due_date"])
        #expect(timed["due_at"]??.isEmpty == false)
        #expect(timed["due_date"] == .some(nil))
        let day = try body(.day("2026-12-09"))
        #expect(day["due_date"] == "2026-12-09")
        #expect(day["due_at"] == .some(nil))
    }
}
