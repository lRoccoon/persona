#if os(iOS)
import BeautifulUI
import SwiftUI

/// The Inbox's History tab (#22964; the Notifications page before): what Persona told you, from
/// `GET /api/v1/assistant/notifications`, newest first, under a heading for each day ("Today", "Dec 4"), one compact
/// two-line row each (#23228, the History redesign approved 2026-12-06): a soft tile whose color says the kind and
/// outcome, the title, the outcome word and summary under it, and, on today's rows only, how long ago (`WhenText`).
/// Silent and held notifications are listed even when push grading is off, with the plain-words reason each did not
/// ring. Among them, by time, the cards you answered and the to-do decisions you made (#23025, as the web lists them):
/// one still waiting is Needs you's, not History's. Tapping a row opens its details in a sheet, with the way to its conversation; its long-press shows the exact
/// time and opens it. Successes of one scheduled task in a row fold into one line that opens in place. History is a
/// record: it has no handled state, no filter by it and counts nothing (what needs you is in Needs you; a count of it
/// comes from the hub). `focus`: a record a link named, scrolled to and picked out once it is listed.
struct InboxHistoryList: View {
    var focus: String?
    @Environment(AppModel.self) private var model
    @Environment(\.openLink) private var openLink
    @Environment(\.pushInboxChat) private var pushChat
    /// The record landed on (a link's `focus`), picked out; once per record named.
    @State private var landed: String?
    /// The folded lines opened in place.
    @State private var opened: Set<String> = []
    /// The line whose details the sheet shows.
    @State private var shown: InboxHistoryItem?
    /// Where the sheet's Open goes once the sheet is down.
    @State private var opening: AssistantNotificationDestination?
    private var store: AssistantNotificationsStore { .shared }

    var body: some View {
        let days = store.days
        ScrollViewReader { reader in
            List {
                if let error = store.errorMessage, !days.isEmpty {
                    Section {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .accessibilityHidden(true)
                            Text(error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .fixedSize(horizontal: false, vertical: true)
                            Spacer(minLength: Theme.Space.xs)
                            Button(String(localized: "Retry")) {
                                Task { await store.load() }
                            }
                            .font(Theme.Font.labelStrong)
                            .lineLimit(1)
                            .buttonStyle(.borderless)
                        }
                    }
                }

                ForEach(days) { day in
                    Section {
                        ForEach(day.items) { item in
                            switch item {
                            case .record(let entry):
                                row(entry, timed: day.isToday)
                            case .runs(let runs):
                                InboxHistoryRunsRow(runs: runs, timed: day.isToday, opened: opened.contains(runs.id)) {
                                    withAnimation(Theme.Motion.standard) {
                                        if opened.contains(runs.id) { opened.remove(runs.id) } else { opened.insert(runs.id) }
                                    }
                                }
                                .id(runs.id)
                                if opened.contains(runs.id) {
                                    ForEach(runs.entries) { row($0, timed: day.isToday, folded: true) }
                                }
                            case .answer(let answer):
                                InboxHistoryAnswerRow(answer: answer, timed: day.isToday, show: { shown = item }, open: open)
                                    .listRowBackground(shown?.id == item.id ? Theme.accentTint : nil)
                                    .id(answer.id)
                            case .decision(let decision):
                                InboxHistoryDecisionRow(decision: decision, timed: day.isToday, show: { shown = item }, open: open)
                                    .listRowBackground(shown?.id == item.id ? Theme.accentTint : nil)
                                    .id(decision.id)
                            }
                        }
                    } header: {
                        Text(day.isToday ? String(localized: "Today") : WhenText.text(day.day))
                            .textCase(nil)
                            .accessibilityAddTraits(.isHeader)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .environment(\.defaultMinListRowHeight, Theme.Size.box60)
            .themedPage()
            .overlay { if days.isEmpty { emptyState } }
            // A link's record: once it is listed, its folded line opens, the list scrolls to it and it is picked out.
            .task(id: LandingKey(focus: focus, ids: focus == nil ? [] : store.entries.map(\.id))) {
                guard let target = Self.focused(store.entries, focus), landed != target else { return }
                if let runs = Self.runs(holding: target, in: store.items) { opened.insert(runs) }
                landed = target
                try? await Task.sleep(for: .milliseconds(50))
                withAnimation(Theme.Motion.standard) { reader.scrollTo(target, anchor: .center) }
            }
        }
        .sheet(item: $shown, onDismiss: {
            guard let destination = opening else { return }
            opening = nil
            open(destination)
        }) { item in
            InboxHistoryDetails(item: item) { destination in
                opening = destination
                shown = nil
            }
        }
        .refreshable { await store.load() }
        .task { await store.load() }
        // Held pushes are read again while push grading holds them back and this list is in sight.
        .tabActiveTask(id: store.lowDistractionEnabled) {
            await store.pollWhileLowDistraction()
        }
        .onChange(of: TasksStore.shared.todos.count) { _, _ in
            store.refreshDestinations()
        }
        // A card still waiting is Needs you's (one home per request, #23025); one that stopped waiting is read again.
        .onChange(of: model.interactions.count, initial: true) { _, _ in
            store.setPending(Set(model.aggregatePendingInteractions.map(\.id)))
        }
        // Midnight (or a new time zone): yesterday's lines leave Today.
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.significantTimeChangeNotification)) { _ in
            store.regroup()
        }
        .accessibilityIdentifier("inbox.history")
    }

    private func row(_ entry: AssistantNotificationEntry, timed: Bool, folded: Bool = false) -> some View {
        // Picked out: the record a link landed on, and the line whose details are open (as the web marks it).
        InboxHistoryRow(entry: entry, timed: timed, folded: folded, focused: entry.id == landed || shown?.id == entry.id,
                        show: { shown = .record(entry) }, open: open)
            .id(entry.id)
    }

    private func open(_ destination: AssistantNotificationDestination) {
        InboxHistoryOpen.open(destination, model: model, pushChat: pushChat, openLink: openLink)
    }

    /// What the landing waits on: the record named and the records listed.
    private struct LandingKey: Equatable {
        var focus: String?
        var ids: [String]
    }

    /// The entry `focus` names: its own id, or its record's id (a link from the hub, `/notifications/<id>`).
    static func focused(_ entries: [AssistantNotificationEntry], _ focus: String?) -> String? {
        guard let focus, !focus.isEmpty else { return nil }
        return entries.first(where: { $0.id == focus || $0.record?.id == focus })?.id
    }

    /// The folded line a record is in, if any.
    static func runs(holding id: String, in items: [InboxHistoryItem]) -> String? {
        for case .runs(let runs) in items where runs.entries.contains(where: { $0.id == id }) { return runs.id }
        return nil
    }

    @ViewBuilder private var emptyState: some View {
        if store.kind != .all, !store.items.isEmpty {
            // Lines there are, none of the kind picked.
            ContentUnavailableView {
                Label(String(localized: "Nothing of This Kind [History]"), systemImage: Theme.Icon.notification)
            } description: {
                Text("Nothing of this kind is in History yet. [History]")
            } actions: {
                Button(String(localized: "Show All [History]")) { store.show(.all) }
                    .lineLimit(1)
                    .themedButton()
            }
            .accessibilityIdentifier("notifications-kind-empty")
        } else {
            stateView
        }
    }

    @ViewBuilder private var stateView: some View {
        switch store.state {
        case .idle, .loading:
            ProgressView()
                .accessibilityIdentifier("notifications-loading")
        case .unsupported:
            ContentUnavailableView(
                String(localized: "Notifications Unavailable [Notifications]"),
                systemImage: Theme.Icon.notification,
                description: Text("Update the hub to view your in-app notifications list. [Notifications]")
            )
            .accessibilityIdentifier("notifications-unsupported")
        case .failed:
            ContentUnavailableView {
                Label(String(localized: "Couldn't Load Notifications [Notifications]"), systemImage: Theme.Icon.error)
            } description: {
                Text("Check the connection and try again. [Notifications]")
            } actions: {
                Button(String(localized: "Try Again")) {
                    Task { await store.load() }
                }
                .lineLimit(1)
                .themedButton()
            }
            .accessibilityIdentifier("notifications-error")
        case .ready:
            ContentUnavailableView(
                String(localized: "No Notifications Yet [Notifications]"),
                systemImage: Theme.Icon.notification,
                description: Text("Alerts and silent notifications from Persona will appear here. [Notifications]")
            )
        }
    }
}

/// History's "All ⌄" menu (the History redesign's P4): which kind of line it shows, named on the button.
struct InboxHistoryKindMenu: View {
    private var store: AssistantNotificationsStore { .shared }

    var body: some View {
        Menu {
            Picker(String(localized: "Show [History]"), selection: Binding(get: { store.kind }, set: { store.show($0) })) {
                ForEach(InboxHistoryKind.allCases) { kind in
                    Text(kind.title).tag(kind)
                }
            }
        } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text(store.kind.title)
                ThemedIcon(Theme.Icon.expand)
                    .font(Theme.Font.captionStrong)
                    .accessibilityHidden(true)
            }
            .lineLimit(1)
        }
        .accessibilityLabel(String(localized: "Show [History]"))
        .accessibilityValue(store.kind.title)
        .accessibilityIdentifier("inbox.history.kind")
    }
}

extension InboxHistoryKind {
    var title: String {
        switch self {
        case .all: String(localized: "All [History]")
        case .notifications: String(localized: "Notifications [History]")
        case .decisions: String(localized: "Decisions [History]")
        case .cards: String(localized: "Cards [History]")
        case .scheduled: String(localized: "Scheduled Tasks [History]")
        }
    }
}

/// A History line's colors (the redesign's P2): a colored mark on a soft ground of its color; gray on the field.
extension InboxHistoryLook.Tone {
    var ink: Color {
        switch self {
        case .positive: Theme.positive
        case .working: StatusPalette.working.dot
        case .caution: Theme.caution
        case .danger: Theme.danger
        case .info: Theme.Hue.blue
        case .quiet: Color.secondary
        }
    }

    var ground: Color {
        self == .quiet ? Theme.Fill.chip : Theme.softTint(ink)
    }

    /// The outcome word's color: success green, failure red, working/caution in their readable inks, others gray.
    var word: Color {
        switch self {
        case .positive: Theme.positive
        case .working: StatusPalette.working.text
        case .caution: Theme.cautionText
        case .danger: Theme.danger
        case .info, .quiet: Color.secondary
        }
    }
}

extension InboxHistoryLook.Status {
    var text: String {
        switch self {
        case .done: String(localized: "Done [History]")
        case .received: String(localized: "Received [Schedule Phase]")
        case .running: String(localized: "Running [Schedule Phase]")
        case .unconfirmed: String(localized: "Result unconfirmed [Schedule Phase]")
        case .failed: String(localized: "Failed [History]")
        case .skipped: String(localized: "Skipped [History]")
        case .held: String(localized: "Held [History]")
        }
    }
}

/// Opens where a History line came from: a Persona conversation as Persona's, an Agent's on its page, a to-do, a link.
enum InboxHistoryOpen {
    static func label(for destination: AssistantNotificationDestination) -> String {
        switch destination {
        case .conversation, .session: String(localized: "Open Conversation [History]")
        case .sourceConversation: String(localized: "Open Original Chat [Schedule Phase]")
        case .todo: String(localized: "Open To-do [History]")
        case .url: String(localized: "Open Link [Notifications]")
        }
    }

    static func icon(for destination: AssistantNotificationDestination) -> String {
        switch destination {
        case .conversation, .sourceConversation, .session: Theme.Icon.conversation
        case .todo: Theme.Icon.todo
        case .url: Theme.Icon.open
        }
    }

    @MainActor
    static func open(_ destination: AssistantNotificationDestination, model: AppModel,
                     pushChat: ((InboxChatRoute) -> Void)?, openLink: ((URL) -> Void)?) {
        let defaultGroup = model.hub?.group ?? ""
        switch destination {
        case .conversation(let machineID, let sessionID):
            let key = SessionKey(group: defaultGroup, machineID: machineID, sessionID: sessionID)
            if model.session(key)?.assistant == false {
                model.openInPage(key, push: conversationAgentPush(pushChat))
            } else {
                model.openAssistantConversation(key)
            }
        case .sourceConversation(let machineID, let sessionID):
            let key = SessionKey(group: defaultGroup, machineID: machineID, sessionID: sessionID)
            model.openAssistantConversation(key)
        case .session(let group, let machineID, let sessionID):
            let key = SessionKey(group: group.isEmpty ? defaultGroup : group, machineID: machineID, sessionID: sessionID)
            model.openInPage(key, push: conversationAgentPush(pushChat))
        case .todo(let todoID):
            TaskNavigationRouter.shared.openTask(todoID)
        case .url(let url):
            openLink?(url)
        }
    }
}

/// One record: tile · title over the outcome and summary · time (today only). Tapping shows its details; the
/// long-press shows the exact time and opens it. A run inside an opened fold (`folded`) has no tile, its words under
/// the fold's.
private struct InboxHistoryRow: View {
    let entry: AssistantNotificationEntry
    let timed: Bool
    var folded = false
    /// The record a link named: picked out.
    var focused = false
    let show: () -> Void
    let open: (AssistantNotificationDestination) -> Void

    private var look: InboxHistoryLook { InboxHistoryRows.look(entry) }

    var body: some View {
        Button {
            Haptics.tap()
            show()
        } label: {
            InboxHistoryLine(icon: folded ? nil : look.icon, tone: look.tone, title: entry.historyTitle,
                             word: look.status?.text, rest: InboxHistoryRows.rest(entry, status: look.status),
                             date: entry.date, timed: timed)
        }
        .buttonStyle(.plain)
        .contextMenu {
            if let date = entry.date {
                Text(WhenText.exact(date))
            }
            if let destination = entry.destination {
                Button {
                    open(destination)
                } label: {
                    Label(InboxHistoryOpen.label(for: destination), systemImage: InboxHistoryOpen.icon(for: destination))
                }
                .accessibilityIdentifier("notifications.row.source.\(entry.id)")
            }
        }
        .listRowBackground(focused ? Theme.accentTint : nil)
        .accessibilityIdentifier("notifications.row.\(entry.id)")
    }
}

extension AssistantNotificationEntry {
    /// Its title in History: a record with none says it is a notification.
    var historyTitle: String { title.isEmpty ? String(localized: "Notification [Notifications]") : title }
}

/// The folded line: the task's successes in a row ("All 2 runs done"), at the newest one's time; tapping opens or
/// closes it in place, its runs listed under it.
private struct InboxHistoryRunsRow: View {
    let runs: InboxHistoryRuns
    let timed: Bool
    let opened: Bool
    let toggle: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            toggle()
        } label: {
            InboxHistoryLine(icon: Theme.Icon.schedule, tone: .positive, title: runs.title,
                             word: String(localized: "All \(runs.entries.count) runs done [History]"), rest: nil,
                             date: runs.date, timed: timed, fold: opened)
        }
        .buttonStyle(.plain)
        .accessibilityValue(opened ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier("notifications.runs.\(runs.key)")
    }
}

/// A History line's layout: soft tile · title over one line (the outcome word in its color, then the rest) · how long
/// ago, on today's lines only (an earlier day's heading says when). VoiceOver reads it as one element: the title, the
/// second line and the exact time (`InboxHistoryRows.spoken`). The time is `WhenText`'s only: a row never formats one.
struct InboxHistoryLine: View {
    /// Nil for a run inside an opened fold: no tile, its words where the fold's are.
    let icon: String?
    let tone: InboxHistoryLook.Tone
    let title: String
    let word: String?
    let rest: String?
    let date: Date?
    let timed: Bool
    /// A line that folds others under it (a task's runs): the shared chevron at its end, open or not (3.10.1, #23900).
    var fold: Bool? = nil

    private var detail: String? {
        let parts = [word, rest].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: InboxHistoryRows.dot)
    }

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            if let icon {
                InboxHistoryTile(icon: icon, tone: tone)
            } else {
                Color.clear
                    .scaledFrame(width: Theme.Size.wellS)
                    .accessibilityHidden(true)
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(title)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.primary)
                        .lineLimit(1)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    if timed, let date {
                        Text(WhenText.text(date))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .monospacedDigit()
                            .lineLimit(1)
                    }
                }
                if let second {
                    second
                        .font(Theme.Font.caption)
                        .lineLimit(1)
                }
            }
            if let fold {
                DisclosureChevron(open: fold)
                    .font(Theme.Font.labelHeavy)
                    .foregroundStyle(Theme.accent)
            }
        }
        .contentShape(.rect)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(InboxHistoryRows.spoken(title: title, detail: detail, date: date))
    }

    /// The outcome word in its color, then the rest in the line's gray.
    private var second: Text? {
        let lead = word.map { Text($0).foregroundStyle(tone.word) }
        let tail = rest.map { Text(lead == nil ? $0 : InboxHistoryRows.dot + $0).foregroundStyle(.secondary) }
        switch (lead, tail) {
        case let (lead?, tail?): return lead + tail
        case let (lead?, nil): return lead
        case let (nil, tail?): return tail
        case (nil, nil): return nil
        }
    }
}

/// A History line's tile (the redesign's P2): its mark in the tone's color on a soft ground of it.
struct InboxHistoryTile: View {
    let icon: String
    let tone: InboxHistoryLook.Tone

    var body: some View {
        ThemedIcon(icon)
            .font(Theme.Font.secondaryStrong)
            .foregroundStyle(tone.ink)
            .scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
            .background(tone.ground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityHidden(true) // decoration: the row's words say what it is
    }
}

/// A History line's details, in a sheet (the redesign's P3): what it was and its outcome, when exactly and where it
/// came from, its whole text, and the way to where it came from.
private struct InboxHistoryDetails: View {
    let item: InboxHistoryItem
    let open: (AssistantNotificationDestination) -> Void
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    switch item {
                    case .record(let entry): InboxHistoryRecordDetails(entry: entry)
                    case .answer(let answer): InboxHistoryAnswerDetails(answer: answer)
                    case .decision(let decision): InboxHistoryDecisionDetails(decision: decision)
                    case .runs: EmptyView()
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.m)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .safeAreaInset(edge: .bottom) {
                if let destination {
                    Button {
                        open(destination)
                    } label: {
                        Label(InboxHistoryOpen.label(for: destination), systemImage: InboxHistoryOpen.icon(for: destination))
                            .lineLimit(1)
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.bottom, Theme.Space.s)
                    .accessibilityIdentifier("notifications.details.open")
                }
            }
            .toolbar { SheetClose { dismiss() } }
            .navigationBarTitleDisplayMode(.inline)
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        // A solid panel, as the Sources graph's details: on the half-height glass sheet the rows' tiles showed through
        // behind its words.
        .presentationBackground(Theme.card)
        .accessibilityIdentifier("notifications.details")
    }

    private var destination: AssistantNotificationDestination? {
        switch item {
        case .record(let entry): entry.destination
        case .answer(let answer): answer.destination
        case .decision(let decision): .todo(decision.todoID)
        case .runs: nil
        }
    }
}

/// A record's details: tile, title and outcome; when exactly and where from; its whole text (the summary, the lines a
/// held push folded) and why it did not ring.
private struct InboxHistoryRecordDetails: View {
    let entry: AssistantNotificationEntry

    var body: some View {
        let look = InboxHistoryRows.look(entry)
        InboxHistoryDetailsHeader(icon: look.icon, tone: look.tone, title: entry.historyTitle, word: look.status?.text)
        InboxHistoryFacts(facts: [
            (String(localized: "When [History]"), entry.date.map { WhenText.exact($0) }),
            (String(localized: "From [History]"), entry.sourceLabel),
        ])
        if let summary = entry.summary {
            Text(summary)
                .font(Theme.Font.body)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        ForEach(Array(entry.extraLines.enumerated()), id: \.offset) { _, line in
            Text(line)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        if let reason = entry.heldReason {
            Label {
                Text(reason.localizedResource)
            } icon: {
                ThemedIcon(Theme.Icon.muted)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
        }
    }
}

/// A card's outcome in words, its color and where it was answered (#23025).
extension InboxHistoryAnswer {
    var icon: String { isQuestion ? Theme.Icon.question : Theme.Icon.permissions }

    var statusText: String {
        switch outcome {
        case .answered: String(localized: "Answered [History]")
        case .answeredByAssistant: String(localized: "Assistant answered [History]")
        case .allowed: String(localized: "Allowed [History]")
        case .declined: String(localized: "Declined [History]")
        case .resolved: String(localized: "Resolved [History]")
        case .expired: String(localized: "Expired [History]")
        case .cancelled: String(localized: "Cancelled [History]")
        case .dismissed: String(localized: "Dismissed [History]")
        }
    }

    var viaText: String? {
        switch via {
        case .device(let name): String(localized: "On \(name) [History]")
        case .extensionNamed(let name): String(localized: "By the extension \(name) [History]")
        case .channel(let channel): String(localized: "In \(channel) [History]")
        case .lark: String(localized: "In Lark [History]")
        case nil: nil
        }
    }

    /// A card answered or allowed is a success; one declined, put away or that ran out is quiet, not a failure.
    var tone: InboxHistoryLook.Tone {
        switch outcome {
        case .answered, .answeredByAssistant, .allowed: .positive
        case .declined, .resolved, .expired, .cancelled, .dismissed: .quiet
        }
    }

    /// The second line after the outcome word: the answer, where it was answered.
    var rest: String? {
        let parts = [answer, viaText].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: InboxHistoryRows.dot)
    }
}

/// A decision's outcome in words and its color (#23025).
extension InboxHistoryDecision {
    var statusText: String {
        switch outcome {
        case .accepted: String(localized: "Accepted [History]")
        case .rework: String(localized: "Sent for rework [History]")
        case .done: String(localized: "Done [History]")
        case .cancelled: String(localized: "Cancelled [History]")
        case .dismissed: String(localized: "Dismissed [History]")
        case .ongoing: String(localized: "In progress [History]")
        case .resolved: String(localized: "Resolved [History]")
        }
    }

    var tone: InboxHistoryLook.Tone {
        switch outcome {
        case .accepted, .done: .positive
        case .ongoing, .rework: .info
        case .cancelled, .dismissed, .resolved: .quiet
        }
    }
}

/// A card answered (#23025): tile · what it asked over how it ended, the answer and where · time (today only).
/// Tapping shows its details; the long-press shows the exact time and opens its conversation.
private struct InboxHistoryAnswerRow: View {
    let answer: InboxHistoryAnswer
    let timed: Bool
    let show: () -> Void
    let open: (AssistantNotificationDestination) -> Void

    var body: some View {
        Button {
            Haptics.tap()
            show()
        } label: {
            InboxHistoryLine(icon: answer.icon, tone: answer.tone, title: answer.title, word: answer.statusText,
                             rest: answer.rest, date: answer.date, timed: timed)
        }
        .buttonStyle(.plain)
        .contextMenu {
            if let date = answer.date { Text(WhenText.exact(date)) }
            if let destination = answer.destination {
                Button { open(destination) } label: {
                    Label(InboxHistoryOpen.label(for: destination), systemImage: InboxHistoryOpen.icon(for: destination))
                }
            }
        }
        .accessibilityIdentifier("notifications.answer.\(answer.interactionID)")
    }
}

/// A decision made (#23025): tile · the to-do over how it went and why it was asked · time (today only). Tapping shows
/// its details; the long-press shows the exact time and opens the to-do.
private struct InboxHistoryDecisionRow: View {
    let decision: InboxHistoryDecision
    let timed: Bool
    let show: () -> Void
    let open: (AssistantNotificationDestination) -> Void

    var body: some View {
        let destination = AssistantNotificationDestination.todo(decision.todoID)
        Button {
            Haptics.tap()
            show()
        } label: {
            InboxHistoryLine(icon: Theme.Icon.decision, tone: decision.tone, title: decision.title,
                             word: decision.statusText, rest: decision.summary, date: decision.date, timed: timed)
        }
        .buttonStyle(.plain)
        .contextMenu {
            if let date = decision.date { Text(WhenText.exact(date)) }
            Button { open(destination) } label: {
                Label(InboxHistoryOpen.label(for: destination), systemImage: InboxHistoryOpen.icon(for: destination))
            }
        }
        .accessibilityIdentifier("notifications.decision.\(decision.todoID)")
    }
}

/// A card's details (#23025): what it asked and how it ended; when exactly and where it was answered; each question
/// with its answer; a permission's call as made under Original, folded, to copy.
private struct InboxHistoryAnswerDetails: View {
    @Environment(AppModel.self) private var model
    let answer: InboxHistoryAnswer
    /// Open at first, as the mockup draws it: the details are where a permission's call is read.
    @State private var rawOpen = true

    var body: some View {
        InboxHistoryDetailsHeader(icon: answer.icon, tone: answer.tone, title: answer.title, word: answer.statusText)
        InboxHistoryFacts(facts: [
            (String(localized: "When [History]"), answer.date.map { WhenText.exact($0) }),
            (String(localized: "Where [History]"), answer.viaText),
            (String(localized: "From [History]"), from),
            (String(localized: "Outcome"), answer.isQuestion ? nil : answer.statusText),
        ])
        ForEach(Array(answer.pairs.enumerated()), id: \.offset) { _, pair in
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(pair.question)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Label {
                    Text(pair.answer)
                        .font(Theme.Font.bodyStrong)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                } icon: {
                    ThemedIcon(Theme.Icon.success)
                        .foregroundStyle(Theme.positive)
                }
            }
            .accessibilityElement(children: .combine)
        }
        if answer.pairs.isEmpty, let words = answer.answer {
            Text(words)
                .font(Theme.Font.body)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
        if let raw = answer.raw {
            // The shared fold's Original (3.10.1), open at first here: a record's details are opened to read this one
            // record, and its plain fields above are the first layer.
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                DisclosureButton(kind: .raw, open: rawOpen, identifier: "notifications.details.raw") {
                    Haptics.tap()
                    withAnimation(Theme.Motion.state) { rawOpen.toggle() }
                }
                if rawOpen {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        Text(raw)
                            .font(Theme.Font.code)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Button {
                            Haptics.tap()
                            UIPasteboard.general.string = raw
                        } label: {
                            ThemedIcon(Theme.Icon.copy)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .topTrailing)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(String(localized: "Copy"))
                    }
                    .padding(Theme.Space.sm)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .transition(.opacity)
                }
            }
        }
    }
}

extension InboxHistoryAnswerDetails {
    /// Where the card came from, as the web's History names it: the main chat as Main Chat, else its session's title
    /// (the app's, then the one the hub recorded), else its computer's name; nothing when none is known.
    fileprivate var from: String? {
        guard case .conversation(let machineID, let sessionID)? = answer.destination else { return nil }
        let key = SessionKey(group: model.hub?.group ?? "", machineID: machineID, sessionID: sessionID)
        if key == model.assistantMain { return String(localized: "Main Chat") }
        let untitled: Set<String> = ["", "assistant", "Claude Code"]
        for title in [model.session(key)?.title, answer.sessionTitle] {
            if let t = title?.trimmingCharacters(in: .whitespacesAndNewlines), !untitled.contains(t) { return t }
        }
        let machine = model.machines.first { $0.id == machineID }?.name.trimmingCharacters(in: .whitespacesAndNewlines)
        return machine?.isEmpty == false ? machine : nil
    }
}

/// A decision's details (#23025): the to-do and how it went; when exactly; the note it was asked with.
private struct InboxHistoryDecisionDetails: View {
    let decision: InboxHistoryDecision

    var body: some View {
        InboxHistoryDetailsHeader(icon: Theme.Icon.decision, tone: decision.tone, title: decision.title,
                                  word: decision.statusText)
        InboxHistoryFacts(facts: [(String(localized: "When [History]"), decision.date.map { WhenText.exact($0) })])
        if let note = decision.summary {
            Text(note)
                .font(Theme.Font.body)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
    }
}

/// The top of a line's details: its tile, its whole title and its outcome word in a chip.
struct InboxHistoryDetailsHeader: View {
    let icon: String
    let tone: InboxHistoryLook.Tone
    let title: String
    let word: String?

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.m) {
            InboxHistoryTile(icon: icon, tone: tone)
                .alignmentGuide(.firstTextBaseline) { $0[VerticalAlignment.center] }
            Text(title)
                .font(Theme.Font.heading)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityAddTraits(.isHeader)
            if let word {
                Chip(text: word, look: tone == .positive || tone == .danger ? .tint(tone.word) : .neutral)
            }
        }
    }
}

/// The details' facts: a word on the left (When, From), its value beside it. A fact with no value is left out.
struct InboxHistoryFacts: View {
    let facts: [(String, String?)]

    var body: some View {
        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: Theme.Space.l, verticalSpacing: Theme.Space.s) {
            ForEach(facts.compactMap { k, v in v.map { (k, $0) } }, id: \.0) { name, value in
                GridRow {
                    Text(name)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                    Text(value)
                        .font(Theme.Font.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
                .accessibilityElement(children: .combine)
            }
        }
    }
}

#endif
