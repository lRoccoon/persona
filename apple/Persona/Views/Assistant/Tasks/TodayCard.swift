import EventKit
import SwiftUI

// The top of the day in the main conversation (docs/assistant/unified-entry.md「Chat structure」): a line with the date, and the
// Today card in the digest look it shares with a routine's brief (the card audit's S16, `Digest.swift`): what needs you,
// what happened since last night, today (the work under way, the day's meetings, the phone's reminders due today) and the
// chats that @ the user. One row per thing, the whole row opening it; Prepare and Go Through keep their buttons, as they
// say something to Persona.

/// The Today card's sections, worked out from the hub's `today` (and the phone's reminders) without drawing them.
struct TodayDigest: Equatable {
    /// What a row does when it is tapped, or what its button does.
    enum Run: Hashable {
        /// The task's details.
        case open(String)
        /// The In Progress tray of the conversation (`TaskNavigationRouter.trayRequest`), the one way to the running work.
        case runningTray
        /// Says this to Persona (Prepare, Go Through): a button, not the row.
        case say(String)
        /// Scheduled Tasks, where the app has a way there.
        case routines
    }

    enum Kind: Equatable { case waiting, review, failed, done, working, meeting, reminder, atMe }

    struct Row: Equatable {
        var kind: Kind
        var id: String
        var title: String
        var detail: String?
        /// Its time in the state column (the hub's `at`); nil says none.
        var at: Date?
        var run: Run?
    }

    struct Section: Equatable {
        enum Name: String { case needs, past, today, messages }
        var name: Name
        var title: String
        /// What its line counts; nil for one that counts nothing.
        var count: Int?
        var rows: [Row]
        /// Rows past what it shows ("and 2 more").
        var more: Int
    }

    var sections: [Section]

    /// How many rows a section shows; the rest is "and N more" (as the brief's sections, which the hub cuts).
    static let sectionRows = 3

    /// `asks`: what each waiting task asks, by its id (nil or "" where it asks nothing the app knows); `routines`: the app
    /// has a way to Scheduled Tasks from the conversation.
    init(_ today: TodayBody, asks: [String: String] = [:], reminders: [TodayReminder] = [], routines: Bool = true) {
        var out: [Section] = []
        let waiting = (today.waiting ?? []).map { w in
            Row(kind: .waiting, id: w.id, title: w.title, detail: asks[w.id].flatMap { $0.isEmpty ? nil : $0 }, at: w.at, run: .open(w.id))
        }
        let review = (today.pendingReview ?? []).map { r in
            Row(kind: .review, id: r.id, title: r.title, detail: String(localized: "Waiting for your check [Today Card]"), at: r.at, run: .open(r.id))
        }
        let needs = waiting + review
        if !needs.isEmpty {
            out.append(Section(name: .needs, title: StateName.needsYou.text, count: needs.count,
                               rows: Array(needs.prefix(Self.sectionRows)), more: needs.count - Self.sectionRows))
        }
        let failures: [TodayBody.Failed] = today.failed ?? []
        let failed: [Row] = failures.map { failure in
            let detail = DigestFailed.line(failure)
            let run: Run? = if failure.kind == "task" {
                .open(failure.id)
            } else if failure.kind == "routine" && routines {
                .routines
            } else {
                nil
            }
            return Row(kind: .failed, id: failure.id, title: failure.title, detail: detail, at: failure.at, run: run)
        }
        let failedAll = max(today.failedTotal ?? 0, failed.count)
        let done = (today.done ?? []).map { d in Row(kind: .done, id: d.id, title: d.title, at: d.at, run: .open(d.id)) }
        let past = failed + done
        if !past.isEmpty || failedAll > 0 {
            let count = done.count + failedAll
            out.append(Section(name: .past, title: String(localized: "Since Last Night [Today Card]"), count: count,
                               rows: Array(past.prefix(Self.sectionRows)), more: count - min(past.count, Self.sectionRows)))
        }
        var day: [Row] = []
        if let working = today.working, working > 0 {
            day.append(Row(kind: .working, id: "working", title: String(localized: "\(working) tasks in progress [Today Card]"), run: .runningTray))
        }
        for (n, m) in (today.meetings ?? []).prefix(3).enumerated() {
            // a time later today: the clock, not the one time rule (that one is for the past)
            let time = m.start.formatted(.dateTime.hour(.defaultDigits(amPM: .omitted)).minute())
            day.append(Row(kind: .meeting, id: "meeting.\(n)", title: m.title, detail: time,
                           run: .say(String(localized: "Help me prepare for “\(m.title)” at \(time): docs to read, last time's conclusions, and decisions I need to make"))))
        }
        for (n, r) in reminders.prefix(3).enumerated() {
            let time = r.due.map { $0.formatted(.dateTime.hour(.defaultDigits(amPM: .omitted)).minute()) }
            day.append(Row(kind: .reminder, id: "reminder.\(n)", title: r.title,
                           detail: time.map { String(localized: "Reminder · \($0) [Today Card]") } ?? String(localized: "Reminder [Add Todo Intent 8f29b3]")))
        }
        if !day.isEmpty {
            out.append(Section(name: .today, title: String(localized: "Today [Today Card]"), rows: day, more: 0))
        }
        if let chats = today.atMe, !chats.isEmpty {
            let unread = today.unread ?? 0
            let title = unread > 0 ? String(localized: "Lark: @mentioned in \(chats.count) chats · \(unread) other unread")
                : String(localized: "Lark: @mentioned in \(chats.count) chats")
            let detail = chats.prefix(2).map { c in c.preview.map { String(localized: "\(c.name): \($0)") } ?? c.name }.joined(separator: "\n")
            out.append(Section(name: .messages, title: String(localized: "Messages [Today Card]"),
                               rows: [Row(kind: .atMe, id: "at-me", title: title, detail: detail,
                                          run: .say(String(localized: "Go through my Lark messages that @mention me: which need a reply from me, and draft the ones you can")))],
                               more: 0))
        }
        sections = out
    }
}

/// The Today card: the hub's `today` item, plus the phone's reminders due today when the app may read them.
struct TodayCard: View {
    var item: FeedItem
    var today: TodayBody
    @State private var reminders: [TodayReminder] = []
    private var store: TasksStore { .shared }

    init(item: FeedItem, body: TodayBody) {
        self.item = item
        today = body
    }

    var body: some View {
        let digest = TodayDigest(today, asks: asks, reminders: reminders, routines: TodayCard.showRoutines != nil)
        VStack(alignment: .leading, spacing: 0) {
            DigestHead(title: String(localized: "Today [Today Card Title]"), at: item.at)
                .padding(.bottom, Theme.Space.xs)
            if digest.sections.isEmpty {
                Text("Nothing needs you, and your calendar is clear.").font(Theme.Font.secondary).foregroundStyle(.secondary)
            }
            ForEach(digest.sections, id: \.name) { section in
                DigestSection(title: section.title, count: section.count.map { "\($0)" }, identifier: "today.\(section.name.rawValue)") {
                    ForEach(section.rows, id: \.id) { row($0) }
                    DigestMore(n: section.more)
                }
            }
        }
        .card(padding: Theme.Space.l)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("today.card")
        .task(id: item.id) { reminders = await TodayReminder.dueToday() }
    }

    /// What each waiting task asks, as the tray's rows say it (`TaskAsk`): read from the task's own cards.
    private var asks: [String: String] {
        var out: [String: String] = [:]
        for w in today.waiting ?? [] {
            guard let todo = store.todos[w.id], let line = TaskAsk.line(store.interactions(todo)) else { continue }
            out[w.id] = line
        }
        return out
    }

    @ViewBuilder private func row(_ row: TodayDigest.Row) -> some View {
        let id = "today.row.\(row.kind).\(row.id)"
        switch row.kind {
        case .meeting, .atMe:
            DigestRow(mark: mark(row.kind), title: row.title, detail: row.detail, detailLines: row.kind == .atMe ? 2 : 1, identifier: id) {
                if case .say(let text)? = row.run {
                    Button { say(text) } label: {
                        Text(row.kind == .meeting ? String(localized: "Prep") : String(localized: "Go Through [Today Card]")).lineLimit(1)
                    }
                    .font(Theme.Font.captionStrong)
                    .themedButton()
                    .accessibilityIdentifier(id + ".action")
                }
            }
        default:
            DigestRow(mark: mark(row.kind), title: row.title, detail: row.detail, at: row.at,
                      open: row.run.map { run in { perform(run) } }, identifier: id)
        }
    }

    private func mark(_ kind: TodayDigest.Kind) -> DigestMark {
        switch kind {
        case .waiting: .dot(AgentState.needsYou.color)
        case .review: .dot(Theme.caution)
        case .failed: .icon(Theme.Icon.errorFilled, Theme.danger)
        case .done: .icon(Theme.Icon.successFilled, Theme.positive)
        case .working: .dot(AgentState.working.color)
        case .meeting: .icon(Theme.Icon.time, Theme.accent)
        case .reminder: .icon(Theme.Icon.addedReminder, Theme.caution)
        case .atMe: .icon(Theme.Icon.mention, Theme.loop)
        }
    }

    private func perform(_ run: TodayDigest.Run) {
        switch run {
        case .open(let id): TaskNavigationRouter.shared.openTask(id)
        case .runningTray: TaskNavigationRouter.shared.requestTray(.running, conversation: item.conversation)
        case .say(let text): say(text)
        case .routines: Self.showRoutines?()
        }
    }

    /// Written by the card from what the app read (a calendar event's title): marked, so it never counts as the user's own
    /// words for a secret hand-off's Always rule.
    private func say(_ text: String) {
        if let key = AppModel.shared.assistantMain { AppModel.shared.sendNow(key, text: text, via: .card) }
    }

    /// Scheduled Tasks from the conversation: the iPhone's shell or the iPad's sidebar pushes it on the Persona page. The
    /// Mac and the old tabs have no way there (nil).
    static var showRoutines: (() -> Void)? {
        #if os(iOS)
        if AppModel.shared.hiddenNavigationPages.contains(.routines) { return nil }
        #endif
        let router = AppModel.shared.tabRouter
        if let shell = router as? ShellState { return { shell.show(.routines) } }
        #if os(iOS)
        if let pad = router as? PadRouter { return { pad.show(.routines) } }
        #endif
        return nil
    }
}

/// A reminder due today on this iPhone, read only when the app already may (it never asks for access here).
struct TodayReminder: Hashable {
    var title: String
    var due: Date?

    static func dueToday() async -> [TodayReminder] {
        guard EKEventStore.authorizationStatus(for: .reminder) == .fullAccess else { return [] }
        let store = EKEventStore()
        let cal = Calendar.current
        let start = cal.startOfDay(for: .now)
        guard let end = cal.date(byAdding: .day, value: 1, to: start) else { return [] }
        let predicate = store.predicateForIncompleteReminders(withDueDateStarting: start, ending: end, calendars: nil)
        let found: [TodayReminder] = await withCheckedContinuation { (done: CheckedContinuation<[TodayReminder], Never>) in
            store.fetchReminders(matching: predicate) { @Sendable list in
                done.resume(returning: (list ?? []).map { r in
                    TodayReminder(title: r.title ?? "", due: r.dueDateComponents.flatMap { cal.date(from: $0) })
                })
            }
        }
        return found.sorted { ($0.due ?? .distantFuture) < ($1.due ?? .distantFuture) }
    }
}

/// Today · Mon, Nov 3: the line over the first thing of each day in the assistant's conversation.
struct DayLine: View {
    var date: Date

    var body: some View {
        Text(Self.label(date))
            .font(Theme.Font.caption)
            .foregroundStyle(.tertiary)
            .frame(maxWidth: .infinity)
            .padding(.vertical, Theme.Space.xs)
            .accessibilityAddTraits(.isHeader)
    }

    static func label(_ date: Date, now: Date = .now) -> String {
        let cal = Calendar.current
        let day = date.formatted(.dateTime.month().day().weekday(.abbreviated))
        if cal.isDate(date, inSameDayAs: now) { return String(localized: "Today · \(day)") }
        if let y = cal.date(byAdding: .day, value: -1, to: now), cal.isDate(date, inSameDayAs: y) { return String(localized: "Yesterday · \(day)") }
        if !cal.isDate(date, equalTo: now, toGranularity: .year) {
            return date.formatted(.dateTime.year().month().day().weekday(.abbreviated))
        }
        return day
    }
}

extension ChatLines {
    /// The lines with a day line over the first line of each day (lines with no time of their own keep their place).
    static func daySections(_ lines: [ChatLine], calendar: Calendar = .current) -> [ChatLine] {
        var out: [ChatLine] = []
        var lastDay: Date?
        for line in lines {
            if let t = time(line) {
                let day = calendar.startOfDay(for: t)
                if day != lastDay {
                    out.append(.day(day))
                    lastDay = day
                }
            }
            out.append(line)
        }
        return out
    }

    /// When a line happened, for the day lines.
    static func time(_ line: ChatLine) -> Date? {
        switch line.content {
        case .row(let r): r.firstTS
        case .work(_, _, _, let start, _): start
        case .userImages(_, let items), .recaps(_, let items): items.first?.ts
        case .apiError(let item, _, _): item.ts
        case .feed(let f): f.at
        default: nil
        }
    }
}
