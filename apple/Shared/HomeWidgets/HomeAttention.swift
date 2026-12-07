import Foundation

nonisolated enum HomeAttentionScope: String, CaseIterable, Codable, Sendable {
    case all, work, personal
}

/// An offline projection of the app's snapshot for one widget timeline date.
nonisolated struct HomeAttention: Sendable {
    enum Row: Identifiable, Hashable, Sendable {
        case agent(HomeSnapshot.AgentRow)
        case inbox(HomeSnapshot.Message)
        case todo(HomeSnapshot.Todo)
        case event(HomeSnapshot.Event, source: HomeSnapshot.EventSource? = nil)

        var id: String {
            switch self {
            case .agent(let row): "agent/\(row.id)"
            case .inbox(let row): "inbox/\(row.id)"
            case .todo(let row): "todo/\(row.id)"
            case .event(let row, _): "event/\(row.start)/\(row.end)/\(row.allDay)/\(row.title)"
            }
        }

        var url: URL {
            switch self {
            case .agent(let row): HomeLink.session(row) ?? HomeLink.widget("agents")
            case .inbox(let row): HomeLink.inboxItem(row.id)
            case .todo(let row): HomeLink.todo(row.id)
            case .event(let row, .calendar): HomeLink.calendar(at: row.start)
            case .event: HomeLink.widget("today") // Hub meetings have no event identifier or link.
            }
        }
    }

    let l0: [Row]
    let l1: [Row]
    /// Includes known Needs You and overdue items beyond the snapshot's row limits.
    let l0Count: Int
    /// The calm rows available at this date. The snapshot cannot age out an unlisted finished item.
    var l1Count: Int { l1.count }
    let workingCount: Int
    let inboxNeedsYouCount: Int

    static func build(_ snapshot: HomeSnapshot, scope: HomeAttentionScope = .all, now: Date,
                      calendar: Calendar = .current) -> Self {
        let time = now.timeIntervalSince1970
        let agents = scope == .personal ? HomeSnapshot.Agents() : snapshot.agents
        let waiting = agents.rows.filter { $0.state == .needsYou }.sorted {
            ($0.since ?? .infinity, $0.id) < ($1.since ?? .infinity, $1.id)
        }
        let done = (agents.rows + (agents.moreDoneRows ?? [])).filter {
            guard $0.state == .done, let since = $0.since else { return false }
            return (time - 24 * 60 * 60...time).contains(since)
        }.sorted {
            if $0.since != $1.since { return ($0.since ?? -.infinity) > ($1.since ?? -.infinity) }
            return $0.id < $1.id
        }

        let inbox = scope == .work ? nil : snapshot.inbox
        let messages = (inbox?.actionItems ?? inbox?.latest ?? []).filter(\.needsYou).sorted(by: inboxOrder)
        let todos = scope == .work ? nil : snapshot.todos
        let todoRows = (todos?.items ?? []).map { item in
            var item = item
            item.overdue = item.overdue || (item.dueBy ?? item.due ?? .infinity) < time
            return item
        }.filter { item in
            guard !item.overdue, let due = item.dueBy ?? item.due else { return true }
            return calendar.isDate(Date(timeIntervalSince1970: due), inSameDayAs: now)
        }.sorted { ($0.dueBy ?? $0.due ?? .infinity, $0.id) < ($1.dueBy ?? $1.due ?? .infinity, $1.id) }
        let overdue = todoRows.filter(\.overdue)
        let events = scope == .work ? [] : calendarEvents(snapshot, now: now, calendar: calendar)
        let soon = time + 15 * 60
        let close = events.filter { $0.start <= soon && $0.end > time }
        let next = events.first { $0.start > soon && calendar.isDate(Date(timeIntervalSince1970: $0.start), inSameDayAs: now) }
        let source = snapshot.today?.source

        let l0 = messages.filter(\.urgent).map(Row.inbox) + waiting.map(Row.agent)
            + messages.filter { !$0.urgent }.map(Row.inbox) + overdue.map(Row.todo) + close.map { .event($0, source: source) }
        let l1 = done.map(Row.agent) + todoRows.filter { !$0.overdue }.map(Row.todo) + (next.map { [.event($0, source: source)] } ?? [])
        let inboxCount = max(inbox?.needsYou ?? 0, messages.count)
        let unlistedOverdue = max(0, (todos?.overdue ?? 0) - (todos?.items.count(where: \.overdue) ?? 0))
        return Self(l0: l0, l1: l1,
                    l0Count: l0.count + agents.more.needsYou + (inboxCount - messages.count) + unlistedOverdue,
                    workingCount: agents.rows.count { $0.state == .working } + agents.more.working,
                    inboxNeedsYouCount: inboxCount)
    }

    static func messageTarget(in snapshot: HomeSnapshot, selectedID: String?) -> HomeSnapshot.Conversation? {
        let conversations = snapshot.conversations ?? []
        return conversations.first { $0.id == selectedID } ?? conversations.first { $0.role == .main }
    }

    static func messageAction(in snapshot: HomeSnapshot, selectedID: String?) -> HomeQuickAction {
        let target = messageTarget(in: snapshot, selectedID: selectedID)
        // Main follows the app's current Main even if it has changed since this file was written.
        return .message(conversationID: target?.role == .main ? nil : target?.id)
    }

    private static func inboxOrder(_ a: HomeSnapshot.Message, _ b: HomeSnapshot.Message) -> Bool {
        if a.urgent != b.urgent { return a.urgent }
        if a.at != b.at { return a.at > b.at }
        return a.id < b.id
    }

    private static func calendarEvents(_ snapshot: HomeSnapshot, now: Date, calendar: Calendar) -> [HomeSnapshot.Event] {
        guard let today = snapshot.today else { return [] }
        let key = HomeDays.key(now, calendar: calendar)
        let soonKey = HomeDays.key(now.addingTimeInterval(15 * 60), calendar: calendar)
        let written = Date(timeIntervalSince1970: snapshot.at)
        let events = snapshot.at == 0 || calendar.isDate(written, inSameDayAs: now)
            ? today.events : today.days?.byDay[key]?.events ?? []
        let midnight = HomeDays.nextMidnight(after: now, calendar: calendar).timeIntervalSince1970
        let afterMidnight = key == soonKey ? [] : (today.days?.byDay[soonKey]?.events ?? []).filter { $0.start >= midnight }
        return Set(events + afterMidnight).sorted {
            ($0.start, $0.end, $0.title, $0.allDay ? 0 : 1) < ($1.start, $1.end, $1.title, $1.allDay ? 0 : 1)
        }
    }
}

/// Time-sensitive boundaries for the Attention widget's timeline, without waking the app: meetings entering the
/// 15-minute urgent window or ending, to-dos becoming overdue, finished agents aging past 24 hours, and midnight.
nonisolated enum HomeAttentionTimeline {
    static let maxDates = 6

    static func dates(_ snapshot: HomeSnapshot, scope: HomeAttentionScope = .all, after now: Date,
                      calendar: Calendar = .current) -> [Date] {
        let time = now.timeIntervalSince1970
        let midnight = HomeDays.nextMidnight(after: now, calendar: calendar)
        var candidates: Set<Double> = [midnight.timeIntervalSince1970]

        if scope != .personal {
            for row in snapshot.agents.rows + (snapshot.agents.moreDoneRows ?? []) where row.state == .done {
                if let since = row.since {
                    let expires = since + 24 * 60 * 60
                    if expires > time { candidates.insert(expires) }
                }
            }
        }
        if scope != .work {
            for item in snapshot.todos?.items ?? [] where !item.overdue {
                if let due = item.dueBy ?? item.due, due > time { candidates.insert(due) }
            }
            if let today = snapshot.today {
                let key = HomeDays.key(now, calendar: calendar)
                let written = Date(timeIntervalSince1970: snapshot.at)
                let events = snapshot.at == 0 || calendar.isDate(written, inSameDayAs: now)
                    ? today.events : today.days?.byDay[key]?.events ?? []
                let tomorrowKey = HomeDays.key(midnight, calendar: calendar)
                let afterMidnight = (today.days?.byDay[tomorrowKey]?.events ?? []).filter { $0.start >= midnight.timeIntervalSince1970 }
                for event in events + afterMidnight {
                    let warn = event.start - 15 * 60
                    if warn > time { candidates.insert(warn) }
                    if event.end > time { candidates.insert(event.end) }
                }
            }
        }
        return candidates.filter { $0 > time }.sorted().prefix(maxDates).map { Date(timeIntervalSince1970: $0) }
    }
}
