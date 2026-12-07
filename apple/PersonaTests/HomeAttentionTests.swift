import Foundation
import SwiftUI
import Testing
import WidgetKit
@testable import Persona

struct HomeAttentionTests {
    private let now = Date(timeIntervalSince1970: 1_800_014_400)
    private var time: Double { now.timeIntervalSince1970 }
    private var calendar: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0)!
        return calendar
    }

    @Test func decodesVersionOneWithOrWithoutConversations() throws {
        let old = #"{"version":1,"at":0,"paired":true,"look":{"name":""},"agents":{"rows":[],"more":{"needsYou":0,"working":0,"done":0},"assistantAnswering":false},"machines":[]}"#
        let decoder = JSONDecoder()
        let before = try decoder.decode(HomeSnapshot.self, from: Data(old.utf8))
        #expect(before.version == 1 && HomeSnapshot.version == 1)
        #expect(before.conversations == nil)

        let new = old.dropLast() + #", "conversations":[{"id":"m1","title":"Persona","role":0,"updatedAt":42}]}"#
        let after = try decoder.decode(HomeSnapshot.self, from: Data(new.utf8))
        let choices = [HomeSnapshot.Conversation(id: "m1", title: "Persona", role: .main, updatedAt: 42)]
        #expect(after.version == 1 && after.conversations == choices)
        #expect(try decoder.decode(HomeSnapshot.self, from: JSONEncoder().encode(after)) == after)
    }

    @Test func conversationChoicesReserveMainAndDirectionsBeforeRecents() {
        typealias Conversation = HomeSnapshot.Conversation
        let recent = (0..<30).map { Conversation(id: "c\($0)", title: "Chat", role: .recent, updatedAt: Double($0)) }
        let main = Conversation(id: "main", title: "Persona", role: .main, updatedAt: 0)
        let a = Conversation(id: "a", title: "Planning", role: .direction, updatedAt: 1)
        let b = Conversation(id: "b", title: "Work", role: .direction, updatedAt: 1)
        let ordered = Conversation.pickerOrder(recent + [b, a, main])
        #expect(ordered.count == Conversation.cap)
        #expect(Array(ordered.prefix(4)) == [main, a, b, recent[29]])
        #expect(ordered.last == recent[9])
    }

    @Test func messageTargetResolvesSelectionAndFallsBackToMain() {
        let main = HomeSnapshot.Conversation(id: "m1", title: "Persona", role: .main, updatedAt: 3)
        let side = HomeSnapshot.Conversation(id: "c1", title: "Travel", role: .direction, updatedAt: 4)
        let snapshot = HomeSnapshot(conversations: [main, side])
        #expect(HomeAttention.messageTarget(in: snapshot, selectedID: side.id) == side)
        #expect(HomeAttention.messageTarget(in: snapshot, selectedID: "removed") == main)
        #expect(HomeAttention.messageTarget(in: snapshot, selectedID: nil) == main)
        #expect(HomeAttention.messageAction(in: snapshot, selectedID: side.id) == .message(conversationID: side.id))
        #expect(HomeAttention.messageAction(in: snapshot, selectedID: "removed") == .message(conversationID: nil))
        #expect(HomeAttention.messageAction(in: HomeSnapshot(), selectedID: side.id) == .message(conversationID: nil))
    }

    @Test func quickActionURLsRoundTrip() {
        let id = "direction / one?+&=#旅行"
        for action in [HomeQuickAction.message(conversationID: id), .message(conversationID: nil), .newConversation, .inbox] {
            #expect(HomeQuickAction(url: action.url) == action)
        }
        #expect(HomeQuickAction.newConversation.url.absoluteString == "persona://open/persona/new?compose=1")
        #expect(HomeQuickAction.inbox.url.absoluteString == "persona://widget/inbox")
        #expect(HomeQuickAction(url: URL(string: "persona://open/persona/new")!) == nil)
        #expect(HomeQuickAction(url: URL(string: "https://open/persona?compose=1")!) == nil)
        #expect(HomeQuickAction(url: URL(string: "persona://open:8080/persona?compose=1")!) == nil)
    }

    @Test func attentionRanksUrgentRowsAndKeepsWorkingQuiet() {
        let old = agent("old", .needsYou, -100)
        let ask = agent("ask", .needsYou, -1, kind: .assistant)
        let a = message("a", -80, urgent: true)
        let b = message("b", -80, urgent: true)
        let plain = message("plain", -1)
        let overdue = HomeSnapshot.Todo(id: "late", title: "Late", due: time - 1)
        var snapshot = HomeSnapshot(agents: .init(rows: [ask, agent("working", .working, -22), old], more: .init(needsYou: 1, working: 4)),
                                    todos: .init(items: [overdue]))
        snapshot.inbox = .init(needsYou: 4, latest: [message("read", 0, needsYou: false)], actionItems: [plain, b, a])

        let attention = HomeAttention.build(snapshot, now: now, calendar: calendar)
        #expect(attention.l0.map(\.id) == ["inbox/a", "inbox/b", "agent/m/old", "agent/m/ask", "inbox/plain", "todo/late"])
        #expect(attention.l0Count == 8)
        #expect(attention.l1.isEmpty)
        #expect(attention.workingCount == 5)
        #expect(attention.inboxNeedsYouCount == 4)
        #expect(attention.l0.first?.url == HomeLink.inboxItem(a.id))
        #expect(attention.l0.last?.url == HomeLink.todo(overdue.id))
    }

    @Test func doneWindowAndCalendarBoundaries() {
        let cutoff = agent("cutoff", .done, -86_400)
        let newest = agent("newest", .done, -1)
        let later = event("Later", 901, 1800)
        let ongoing = event("In progress", -60, 1)
        let atBoundary = event("At threshold", 900, 1200)
        let due = HomeSnapshot.Todo(id: "due", title: "Due now", due: time, tick: .failed)
        let ticking = HomeSnapshot.Todo(id: "ticking", title: "Due today", dueBy: time + 1000, tick: .ticking)
        let snapshot = HomeSnapshot(
            agents: .init(rows: [agent("stale", .done, -86_401), cutoff, agent("future", .done, 1), agent("running", .working, -2)],
                          moreDoneRows: [newest]),
            today: .init(events: [later, event("Ended now", -600, 0), event("Even later", 1900, 2000), atBoundary, ongoing]),
            todos: .init(items: [ticking, due, .init(id: "tomorrow", title: "Tomorrow", due: time + 86_400)]))

        let attention = HomeAttention.build(snapshot, now: now, calendar: calendar)
        #expect(attention.l0 == [.event(ongoing), .event(atBoundary)])
        #expect(attention.l1 == [.agent(newest), .agent(cutoff), .todo(due), .todo(ticking), .event(later)])
        #expect(attention.l0Count == 2 && attention.l1Count == 5 && attention.workingCount == 1)
        #expect(attention.l0.first?.url == HomeLink.widget("today"))
    }

    @Test func phoneCalendarRowsOpenCalendarAtTheEventTime() throws {
        let meeting = event("Review", 120, 3600)
        let snapshot = HomeSnapshot(today: .init(events: [meeting], source: .calendar))
        let row = try #require(HomeAttention.build(snapshot, now: now, calendar: calendar).l0.first)
        let start = Date(timeIntervalSince1970: meeting.start).timeIntervalSinceReferenceDate
        #expect(row.url.absoluteString == "calshow:\(start)")
    }

    @Test func scopesUseIndependentListsAndCounts() {
        let waiting = agent("waiting", .needsYou, -40)
        let done = agent("done", .done, -20, kind: .assistant)
        let inbox = message("message", -1)
        let meeting = event("Meeting", 60, 120)
        let todo = HomeSnapshot.Todo(id: "todo", title: "Follow up", due: time + 600)
        let snapshot = HomeSnapshot(agents: .init(rows: [waiting, done, agent("working", .working, -1)]),
                                    today: .init(events: [meeting]), todos: .init(items: [todo]),
                                    inbox: .init(needsYou: 1, latest: [inbox]))
        let all = HomeAttention.build(snapshot, now: now, calendar: calendar)
        let work = HomeAttention.build(snapshot, scope: .work, now: now, calendar: calendar)
        let personal = HomeAttention.build(snapshot, scope: .personal, now: now, calendar: calendar)
        #expect(all.l0 == [.agent(waiting), .inbox(inbox), .event(meeting)])
        #expect(all.l1 == [.agent(done), .todo(todo)])
        #expect(work.l0 == [.agent(waiting)] && work.l1 == [.agent(done)])
        #expect(work.l0Count == 1 && work.l1Count == 1 && work.workingCount == 1 && work.inboxNeedsYouCount == 0)
        #expect(personal.l0 == [.inbox(inbox), .event(meeting)] && personal.l1 == [.todo(todo)])
        #expect(personal.l0Count == 2 && personal.l1Count == 1 && personal.workingCount == 0 && personal.inboxNeedsYouCount == 1)

        let quiet = HomeAttention.build(HomeSnapshot(agents: .init(rows: [agent("working", .working, 0)])), now: now)
        #expect(quiet.l0.isEmpty && quiet.l1.isEmpty && quiet.workingCount == 1)
    }

    @Test func anEventCanBecomeUrgentAcrossMidnight() {
        let midnight = HomeDays.nextMidnight(after: now, calendar: calendar)
        let late = midnight.addingTimeInterval(-300)
        let event = HomeSnapshot.Event(title: "After midnight", start: midnight.timeIntervalSince1970 + 300,
                                       end: midnight.timeIntervalSince1970 + 1800)
        let tomorrow = HomeDays.key(midnight, calendar: calendar)
        let days = HomeSnapshot.Days(from: HomeDays.key(late, calendar: calendar), to: tomorrow,
                                     byDay: [tomorrow: .init(count: 1, events: [event])])
        let snapshot = HomeSnapshot(at: late.timeIntervalSince1970, today: .init(days: days))
        #expect(HomeAttention.build(snapshot, now: late, calendar: calendar).l0 == [.event(event)])
        #expect(HomeAttention.build(snapshot, now: midnight, calendar: calendar).l0 == [.event(event)])
    }

    @Test @MainActor func attentionKindMetadataFamiliesAndPrivacy() {
        #expect(HomeKind.attention.widgetKind == "persona.home.attention")
        #expect(HomeKind.agents.widgetKind == "persona.home.agents")
        #expect(HomeKind.allCases.first == .attention)
        #expect(HomeKind.attention.families == [
            .systemSmall, .systemMedium, .systemLarge,
            .accessoryCircular, .accessoryRectangular, .accessoryInline,
        ])
        #expect(HomeKind.attention.isPrivate)
        #expect(HomeKind.attention.summary != LocalizedStringKey(""))
    }

    @Test @MainActor func attentionMoodRelevanceAndWidgetLinks() {
        let busy = HomeSamples.busy(now: HomeSamples.now)
        let busyContext = HomeContext(snapshot: busy, date: HomeSamples.now)
        #expect(busyContext.mood(.attention) == .needsYou)
        #expect(HomeRelevance.score(.attention, busyContext) == 100)
        #expect(HomeLink.url(.attention, busyContext, family: .systemSmall) == busyContext.attention.l0.first?.url)
        #expect(HomeLink.url(.attention, busyContext, family: .accessoryRectangular) == busyContext.attention.l0.first?.url)
        #expect(HomeLink.url(.attention, busyContext, family: .systemMedium) == HomeQuickAction.message(conversationID: nil).url)

        let calm = HomeSamples.calm(now: HomeSamples.now)
        let calmContext = HomeContext(snapshot: calm, date: HomeSamples.now)
        #expect(calmContext.attention.l0Count == 0 && calmContext.attention.l1Count > 0)
        #expect(calmContext.mood(.attention) == .done)
        #expect(HomeRelevance.score(.attention, calmContext) == 10)
        #expect(HomeLink.url(.attention, calmContext, family: .systemSmall) == calmContext.attention.l1.first?.url)

        let quiet = HomeSamples.quiet(now: HomeSamples.now)
        let quietContext = HomeContext(snapshot: quiet, date: HomeSamples.now, messageTargetID: "travel")
        #expect(quietContext.attention.l0Count == 0 && quietContext.attention.l1.isEmpty && quietContext.attention.workingCount > 0)
        #expect(quietContext.mood(.attention) == .idle)
        #expect(HomeRelevance.score(.attention, quietContext) == 10)
        #expect(HomeLink.url(.attention, quietContext, family: .systemSmall) == HomeQuickAction.message(conversationID: "travel").url)
        #expect(HomeLink.url(.attention, quietContext, family: .systemLarge) == HomeQuickAction.message(conversationID: "travel").url)

        let staleContext = HomeContext(snapshot: HomeSamples.stale(), date: HomeSamples.now)
        #expect(staleContext.mood(.attention) == .offline && HomeRelevance.score(.attention, staleContext) == 0)
        let unpairedContext = HomeContext(snapshot: HomeSamples.unpaired, date: HomeSamples.now)
        #expect(unpairedContext.mood(.attention) == .offline && HomeRelevance.score(.attention, unpairedContext) == 0)
        #expect(HomeLink.url(.attention, unpairedContext, family: .systemSmall) == HomeLink.widget("attention"))
    }

    @Test @MainActor func editWidgetConversationChoicesAndEntryMapping() {
        let busy = HomeSamples.busy(now: HomeSamples.now)
        #expect(HomeChoices.conversations(busy).map(\.id) == ["travel", "weekly"])
        #expect(HomeChoices.conversations(busy).map(\.name) == ["Kyoto Trip", "Weekly Review"])
        #expect(HomeChoices.conversations(nil).isEmpty && HomeChoices.conversations(HomeSnapshot()).isEmpty)

        var entry = HomeEntry(date: HomeSamples.now, snapshot: busy)
        HomeChoices.applyAttention(scope: .work, messageTargetID: "travel", to: &entry)
        #expect(entry.attentionScope == .work && entry.messageTargetID == "travel")
        #expect(entry.context.attentionMessageTarget?.id == "travel")
        #expect(entry.context.attentionMessageAction == .message(conversationID: "travel"))
        #expect(entry.context.attention.inboxNeedsYouCount == 0)

        HomeChoices.applyAttention(scope: .personal, messageTargetID: "", to: &entry)
        #expect(entry.attentionScope == .personal && entry.messageTargetID == nil)
        #expect(entry.context.attentionMessageTarget?.role == .main)
        #expect(entry.context.attentionMessageAction == .message(conversationID: nil))

        HomeChoices.applyAttention(scope: .all, messageTargetID: "removed", to: &entry)
        #expect(entry.context.attentionMessageTarget?.role == .main)
        #expect(entry.context.attentionMessageAction == .message(conversationID: nil))

        // Scope narrows mood and Smart Stack relevance to only what the widget shows.
        var workOnly = HomeSnapshot(at: HomeSamples.now.timeIntervalSince1970, paired: true)
        workOnly.agents.rows = [.init(id: "m/a", title: "Review", state: .needsYou)]
        let personalView = HomeContext(snapshot: workOnly, date: HomeSamples.now, attentionScope: .personal)
        let workView = HomeContext(snapshot: workOnly, date: HomeSamples.now, attentionScope: .work)
        #expect(personalView.mood(.attention) == .idle && HomeRelevance.score(.attention, personalView) == 10)
        #expect(workView.mood(.attention) == .needsYou && HomeRelevance.score(.attention, workView) == 100)
    }

    @Test func timelineSchedulesBoundariesAndRespectsScope() {
        let done = agent("done", .done, -86_000) // expires in 400s
        let todo = HomeSnapshot.Todo(id: "t1", title: "Call", due: time + 600)
        let meeting = event("Sync", 1800, 3600) // warns in 900s, ends in 3600s
        let snapshot = HomeSnapshot(at: time, paired: true, agents: .init(rows: [done]),
                                    today: .init(events: [meeting]), todos: .init(items: [todo]))
        let midnight = HomeDays.nextMidnight(after: now, calendar: calendar)

        let all = HomeAttentionTimeline.dates(snapshot, scope: .all, after: now, calendar: calendar)
        #expect(all == [
            Date(timeIntervalSince1970: time + 400),
            Date(timeIntervalSince1970: time + 600),
            Date(timeIntervalSince1970: time + 900),
            Date(timeIntervalSince1970: time + 3600),
            midnight,
        ])
        let work = HomeAttentionTimeline.dates(snapshot, scope: .work, after: now, calendar: calendar)
        #expect(work == [Date(timeIntervalSince1970: time + 400), midnight])
        let personal = HomeAttentionTimeline.dates(snapshot, scope: .personal, after: now, calendar: calendar)
        #expect(personal == [
            Date(timeIntervalSince1970: time + 600),
            Date(timeIntervalSince1970: time + 900),
            Date(timeIntervalSince1970: time + 3600),
            midnight,
        ])
    }

    @Test @MainActor func galleryAndSamplesCoverAttentionStates() {
        let busy = HomeSamples.busy(now: HomeSamples.now)
        let calm = HomeSamples.calm(now: HomeSamples.now)
        let quiet = HomeSamples.quiet(now: HomeSamples.now)
        #expect(HomeAttention.build(busy, now: HomeSamples.now).l0Count > 0)
        #expect(HomeAttention.build(calm, now: HomeSamples.now).l0Count == 0)
        #expect(HomeAttention.build(calm, now: HomeSamples.now).l1Count > 0)
        let quietAttention = HomeAttention.build(quiet, now: HomeSamples.now)
        #expect(quietAttention.l0Count == 0 && quietAttention.l1.isEmpty && quietAttention.workingCount > 0)

        let entry = HomeEntry(date: HomeSamples.now, snapshot: busy)
        for family in HomeKind.attention.families {
            _ = HomeWidgetView(kind: .attention, entry: entry, size: family)
        }
        for page in ["default", "calm", "quiet", "mono", "lock", "scoped"] {
            _ = HomeAttentionGallery(page: page, entry: entry)
        }
    }

    private func agent(_ id: String, _ state: HomeSnapshot.AgentState, _ offset: Double,
                       kind: HomeSnapshot.AgentKind = .coding) -> HomeSnapshot.AgentRow {
        .init(id: "m/\(id)", title: id, state: state, kind: kind, since: time + offset)
    }

    private func message(_ id: String, _ offset: Double, urgent: Bool = false, needsYou: Bool = true) -> HomeSnapshot.Message {
        .init(id: id, sender: "Sender", summary: id, at: time + offset, urgent: urgent, needsYou: needsYou)
    }

    private func event(_ title: String, _ start: Double, _ end: Double) -> HomeSnapshot.Event {
        .init(title: title, start: time + start, end: time + end)
    }
}
