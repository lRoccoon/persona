import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI

// Settings › Assistant: what the assistant does on its own (routines, follow-ups it scheduled), what it remembers, and what it
// is told about the user (docs/assistant/assistant.md). Every page reads straight from the hub; nothing is cached on the phone.

// MARK: - Formatting

enum AssistantScheduleText {
    /// Short weekday names, Monday first.
    static var dayNames: [String] {
        [String(localized: "Mon [Assistant Proactive Views 51a75f]", comment: "Weekday, short: Monday"), String(localized: "Tue [Assistant Proactive Views 084b42]", comment: "Weekday, short: Tuesday"),
         String(localized: "Wed [Assistant Proactive Views a4c331]", comment: "Weekday, short: Wednesday"), String(localized: "Thu", comment: "Weekday, short: Thursday"),
         String(localized: "Fri [Assistant Proactive Views c9b87f]", comment: "Weekday, short: Friday"), String(localized: "Sat [Assistant Proactive Views de07b5]", comment: "Weekday, short: Saturday"),
         String(localized: "Sun [Assistant Proactive Views 85217f]", comment: "Weekday, short: Sunday")]
    }
    /// "Mon, Wed, Fri": the separator between weekday names.
    private static func dayList(_ days: Set<Int>) -> String {
        days.sorted().map { dayNames[$0 - 1] }.joined(separator: String(localized: "、", comment: "Separator between weekday names, e.g. Mon, Wed"))
    }
    static let workdays = [1, 2, 3, 4, 5]

    /// "Every Day" / "Weekdays" / "Weekends" / "Every Mon, Wed, Fri".
    static func repeats(_ days: [Int]) -> String {
        let d = Set(days)
        if d.isEmpty || d.count == 7 { return String(localized: "Every Day") }
        if d == Set(workdays) { return String(localized: "Weekdays") }
        if d == [6, 7] { return String(localized: "Weekends") }
        let list = dayList(d)
        return String(localized: "Every \(list)")
    }

    /// The rule in words: "Every weekday at 09:00" / "Every Day at 21:30" / "Every Fri at 17:00" /
    /// "Every 30 min" / "Once · Today 15:30" / "0 10 1 * * · At 10:00, on day 1 of the month".
    static func sentence(_ r: APIClient.ScheduledTask) -> String {
        switch r.repeats {
        case .interval: return every(r.everyMinutes)
        case .once: return r.at.map { String(localized: "Once · \(moment($0))") } ?? String(localized: "Once")
        case .cron: return cronRule(r)
        case .daily: break
        }
        let d = Set(r.weekdays)
        let days: String
        if d.isEmpty || d.count == 7 { days = String(localized: "Every Day") }
        else if d == Set(workdays) { days = String(localized: "Every weekday") }
        else if d == [6, 7] { days = String(localized: "Every weekend") }
        else { let list = dayList(d); days = String(localized: "Every \(list)") }
        let time = clock(r.time)
        return String(localized: "\(days) at \(time)", comment: "Repeat rule and 24-hour time of day, e.g. Every weekday at 09:00")
    }

    /// A cron task's rule: its expression, then the hub's words for it (first, so a one-line row always shows the
    /// expression); "Cron <expression>" when the hub has no words for it.
    static func cronRule(_ r: APIClient.ScheduledTask) -> String {
        let cron = r.cron
        guard let text = r.cronText else { return String(localized: "Cron \(cron)") }
        return String(localized: "\(cron) · \(text)")
    }

    /// A daily task's time the way `hm` writes a moment, 24-hour in every language: "09:00", "21:30", "00:15"
    /// (#7499). The next and last runs on the same row come from `hm`, so a 12-hour rule beside them read one moment two
    /// ways; the web says it the same way (`clockLabel`). Anything that is not a time of day stays as it came.
    static func clock(_ hhmm: String) -> String {
        let parts = hhmm.split(separator: ":", omittingEmptySubsequences: false).map { Int($0) }
        guard parts.count == 2, let h = parts[0], let m = parts[1], (0..<24).contains(h), (0..<60).contains(m) else { return hhmm }
        return String(format: "%02d:%02d", h, m)
    }

    /// The day part of a moment: "Today" / "Tomorrow" / "Yesterday" / "Wed" / "Nov 2".
    static func day(_ date: Date, now: Date = .now) -> String {
        let cal = Calendar.current
        if cal.isDateInToday(date) { return String(localized: "Today") }
        if cal.isDateInTomorrow(date) { return String(localized: "Tomorrow") }
        if cal.isDateInYesterday(date) { return String(localized: "Yesterday") }
        let days = cal.dateComponents([.day], from: cal.startOfDay(for: now), to: cal.startOfDay(for: date)).day ?? 0
        if abs(days) < 7 { let name = dayNames[(cal.component(.weekday, from: date) + 5) % 7]; return String(localized: "\(name) [Assistant Proactive Views 918479]") }
        return date.formatted(.dateTime.month().day())
    }

    /// "Every 30 min" / "Every 2 hr" / "Every 1 hr 30 min".
    static func every(_ minutes: Int) -> String {
        if minutes < 60 { return String(localized: "Every \(minutes) minutes") }
        let hours = minutes / 60, rest = minutes % 60
        return rest == 0 ? String(localized: "Every \(hours) hours") : String(localized: "Every \(hours) hr \(rest) min")
    }

    /// The intervals the editor offers.
    static let intervals = [5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 240, 360, 480, 720, 1440]

    /// Its title, or the first line of the prompt for a follow-up without one.
    static func title(_ r: APIClient.ScheduledTask) -> String {
        if !r.title.isEmpty { return r.title }
        return r.prompt.split(whereSeparator: \.isNewline).first.map(String.init) ?? r.prompt
    }

    /// The rule in words; a one-off says where it runs.
    static func rule(_ r: APIClient.ScheduledTask) -> String {
        r.repeats == .once ? (r.sessionID == nil ? String(localized: "Once · New chat") : String(localized: "Once · Continues the chat")) : sentence(r)
    }

    /// The mark for a task whose Push When Done is Only Its Alerts; nil when it pushes after every run.
    static func pushMark(_ r: APIClient.ScheduledTask) -> String? {
        r.pushesOnlyAsked ? String(localized: "Pushes only when it alerts you") : nil
    }

    /// The mark for a task that puts rows in the Inbox (#6430): beside the push mark, so the list shows which ones do; nil for Don't.
    static func inboxMark(_ r: APIClient.ScheduledTask) -> String? {
        switch r.inbox {
        case APIClient.ScheduledTask.inboxWorthy: String(localized: "Inbox: if worth a look")
        case APIClient.ScheduledTask.inboxEvery: String(localized: "Inbox: every time")
        default: nil
        }
    }

    /// The capsule row's rule line: the rule, then the push mark and the Inbox mark (on the line rather than as pills,
    /// which squeeze the title on a phone). The plain row puts the marks on lines of their own, since its rule line is one line.
    static func ruleLine(_ r: APIClient.ScheduledTask) -> String {
        let rule = rule(r)
        let pushed = r.pushesOnlyAsked ? String(localized: "\(rule) · Pushes only when it alerts you") : rule
        return [pushed, inboxMark(r)].compactMap { $0 }.joined(separator: " · ")
    }

    /// What it runs with when that isn't the default, in a few words: "claude-fast · Auto-Edit · Thinking Low"; `danger`
    /// for Allow Everything.
    static func runsWith(_ r: APIClient.ScheduledTask) -> (text: String, danger: Bool)? {
        let parts = [r.launcher, SessionModes.modeLabel(r.permissionMode), r.effort.map { let e = SessionModes.effortLabel($0) ?? $0; return String(localized: "Thinking \(e) [Session Modes e77236]") }]
            .compactMap { $0 }
        return parts.isEmpty ? nil : (parts.joined(separator: " · "), r.permissionMode == "bypassPermissions")
    }

    /// Resolved summary of a scheduled task's latest run, combining `run_states` with `last_phase` / `last_phase_at`.
    struct LastRunSummary: Equatable, Sendable {
        var at: Date
        var phase: ScheduledRunPhase
        var text: String
        var error: String?
        var chatTarget: APIClient.ScheduleRun.ChatTarget?
        var quiet: Bool = false
        var ownerSkipped: Bool = false

        var failed: Bool { phase.isDefiniteFailure }
    }

    /// The last run in a few words, nil when it never ran: "Last Today 09:00 · Completed", "Last Today 09:00 · Received", etc.
    static func lastRun(
        _ r: APIClient.ScheduledTask,
        latestRun: APIClient.ScheduleRun? = nil,
        fallbackMachine: String? = nil,
        now: Date = .now
    ) -> LastRunSummary? {
        if let run = latestRun, r.effectiveLastRunAt == nil || run.at >= r.effectiveLastRunAt! {
            let phase = run.resolvedPhase
            let word = AssistantRunText.statusWord(run)
            let when = moment(run.at, now: now)
            return LastRunSummary(
                at: run.at,
                phase: phase,
                text: String(localized: "Last \(when) · \(word)"),
                error: run.error,
                chatTarget: run.chatTarget(fallbackMachine: fallbackMachine),
                quiet: run.quiet == true,
                ownerSkipped: run.ownerSkipped == true
            )
        }
        guard let at = r.effectiveLastRunAt else { return nil }
        let phase = r.resolvedLastPhase
        let word = AssistantRunText.statusWord(phase)
        let when = moment(at, now: now)
        let execTarget: APIClient.ScheduleRun.ChatTarget? = {
            guard let sid = r.lastSessionID?.trimmingCharacters(in: .whitespacesAndNewlines), !sid.isEmpty else { return nil }
            let preferredMachine = sid == r.sessionID ? r.machineID : r.runMachineID
            let resolvedMachine = [preferredMachine, fallbackMachine]
                .compactMap { $0?.trimmingCharacters(in: .whitespacesAndNewlines) }
                .first { !$0.isEmpty }
            guard let resolvedMachine else { return nil }
            return APIClient.ScheduleRun.ChatTarget(key: SessionKey(machineID: resolvedMachine, sessionID: sid), isSource: false)
        }()
        let target = execTarget ?? (phase.isUnresolved ? r.originConversation.map { .init(key: $0, isSource: true) } : nil)
        return LastRunSummary(
            at: at,
            phase: phase,
            text: String(localized: "Last \(when) · \(word)"),
            error: r.lastError,
            chatTarget: target
        )
    }

    /// An SF Symbol for a task, from its title.
    static func symbol(_ r: APIClient.ScheduledTask) -> String {
        let t = r.title // matched against the Chinese titles of the templates and of what Persona creates
        if t.contains("早") { return "sun.horizon" } // i18n-ignore
        if t.contains("晚") || t.contains("回顾") { return "moon.stars" } // i18n-ignore
        if t.contains("周报") || t.contains("报告") { return Theme.Icon.document } // i18n-ignore
        if t.contains("会") { return Theme.Icon.meeting } // i18n-ignore
        if t.contains("盘点") || t.contains("待办") { return "checklist" } // i18n-ignore
        if t.contains("巡检") || t.contains("检查") { return "binoculars" } // i18n-ignore
        return switch r.repeats {
        case .once: Theme.Icon.followOn
        case .interval: Theme.Icon.inProgress
        case .daily, .cron: "alarm"
        }
    }

    /// A future moment, roughly: "Soon" / "in 25 min" / "in 2 hr" / "in 3 days".
    static func until(_ date: Date, now: Date = .now) -> String {
        let s = date.timeIntervalSince(now)
        if s < 60 { return s < -60 ? String(localized: "Overdue") : String(localized: "Soon") }
        if s < 3600 { let minutes = Int(s / 60); return String(localized: "in \(minutes) minutes") }
        if s < 86400 {
            let h = Int(s / 3600), m = Int(s.truncatingRemainder(dividingBy: 3600) / 60)
            return h < 3 && m >= 10 ? String(localized: "in \(h) hr \(m) min") : String(localized: "in \(h) hours")
        }
        let days = Calendar.current.dateComponents([.day], from: Calendar.current.startOfDay(for: now),
                                                   to: Calendar.current.startOfDay(for: date)).day ?? 0
        let n = max(days, 1)
        return String(localized: "in \(n) days")
    }

    /// "17:05", always 24-hour: `.hour(.twoDigits(amPM: .omitted))` in a Chinese locale gives the 12-hour "05:05".
    static func hm(_ date: Date) -> String { hmFormatter.string(from: date) }
    private static let hmFormatter: DateFormatter = {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "HH:mm"
        return f
    }()

    /// "Today 15:30" / "Tomorrow 09:00" / "Wed 09:00" / "Nov 2 09:00".
    static func moment(_ date: Date, now: Date = .now) -> String {
        let cal = Calendar.current
        let time = hm(date)
        if cal.isDateInToday(date) { return String(localized: "Today \(time)") }
        if cal.isDateInTomorrow(date) { return String(localized: "Tomorrow \(time)") }
        let days = cal.dateComponents([.day], from: cal.startOfDay(for: now), to: cal.startOfDay(for: date)).day ?? 0
        if days > 1, days < 7 { let name = dayNames[(cal.component(.weekday, from: date) + 5) % 7]; return String(localized: "\(name) \(time) [Assistant Proactive Views a5627f]") }
        let day = date.formatted(.dateTime.month().day())
        return String(localized: "\(day) \(time)", comment: "Date and 24-hour time, e.g. Nov 2 09:00")
    }
}

// MARK: - Scheduled Tasks

/// Everything Persona does on its own, on one page: what runs next, what repeats (every day at a time, every N
/// minutes; the rule in words, next and last run, an on/off switch), the one-offs it scheduled from a conversation,
/// and the history of runs. Each opens the same editor: when, the prompt, and what it runs with.
struct AssistantRoutinesView: View {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    #endif
    @State private var page = AssistantRoutinesModel()
    @State private var editing: APIClient.ScheduledTask?
    @State private var creating: APIClient.ScheduledTask?
    @State private var selectedTag: String?

    private var isRegularWidth: Bool {
        #if os(iOS)
        horizontalSizeClass == .regular
        #else
        false
        #endif
    }

    private func matchesTag(_ t: APIClient.ScheduledTask) -> Bool {
        guard isRegularWidth, let selectedTag else { return true }
        return t.tags?.contains(selectedTag) == true
    }

    var body: some View {
        let repeating = page.repeating.filter(matchesTag)
        let oneOff = page.oneOff.filter(matchesTag)
        let lastRuns = page.lastRuns, upcoming = page.upcoming
        let tags = isRegularWidth ? page.allTags : []
        List {
            if isRegularWidth, !tags.isEmpty {
                Section {
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: Theme.Space.xs) {
                            BUIFilterChip(String(localized: "All"), isActive: selectedTag == nil) {
                                Haptics.tap()
                                selectedTag = nil
                            }
                            ForEach(tags, id: \.self) { tag in
                                BUIFilterChip("#" + tag, isActive: selectedTag == tag) {
                                    Haptics.tap()
                                    selectedTag = selectedTag == tag ? nil : tag
                                }
                            }
                        }
                        .padding(.vertical, Theme.Space.xxs)
                    }
                    .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page))
                    .listRowBackground(Color.clear)
                }
            }
            if !upcoming.isEmpty {
                Section {
                    ForEach(upcoming) { u in AssistantUpcomingRow(item: u) }
                } header: {
                    Text("Up Next")
                }
            }
            if !repeating.isEmpty {
                Section {
                    ForEach(repeating) { t in row(t) }
                } header: {
                    Text("Scheduled Tasks")
                }
            }
            if !oneOff.isEmpty {
                Section {
                    ForEach(oneOff) { t in row(t) }
                } header: {
                    Text("One-Time Follow-ups")
                }
            }
            // What Persona watches for the owner (#21594), next to what it does on a schedule, as on the web.
            Section {
                NavigationLink { AssistantWatchesView() } label: {
                    Label(String(localized: "Watching for You"), systemImage: Theme.Icon.watching).lineLimit(1)
                }
                .accessibilityIdentifier("routines-watches")
            } footer: {
                Text("See what Persona is watching for you in mail, chats and updates, and pause or turn it off.")
            }
            if !lastRuns.isEmpty {
                Section {
                    ForEach(lastRuns.prefix(3)) { r in AssistantRunRow(run: r) }
                    NavigationLink { AssistantRunsView() } label: { Text("All Runs").lineLimit(1) }
                } header: {
                    Text("Recent Runs")
                }
            }
        }
        .themedPage()
        .overlay {
            if !page.loaded {
                ProgressView()
            } else if let error = page.error, page.tasks.isEmpty {
                ContentUnavailableView("Couldn't Load Scheduled Tasks", systemImage: Theme.Icon.error, description: Text(error))
            } else if page.tasks.isEmpty {
                ContentUnavailableView("No Scheduled Tasks", systemImage: Theme.Icon.schedule,
                                       description: Text("Tap + at the top right, or say “give me a morning briefing at 9 every day” or “check in every 30 minutes” in a chat to have Persona do something on a schedule."))
            }
        }
        .pageTitle(String(localized: "Scheduled Tasks"))
        .pageToolbar {
            ToolbarItem(placement: .primaryAction) {
                Menu {
                    Section("Start from a Template") {
                        ForEach(AssistantRoutineTemplate.all) { t in
                            Button { creating = t.routine } label: { Label(t.routine.title, systemImage: t.symbol) }
                        }
                    }
                    Button { creating = AssistantRoutineTemplate.blank } label: { Label("Blank", systemImage: Theme.Icon.compose) }
                } label: {
                    ThemedIcon(Theme.Icon.add)
                }
                .accessibilityLabel("New Scheduled Task")
            }
        }
        .navigationDestination(item: $editing) { t in
            AssistantTaskEditor(task: t, save: page.save, delete: page.delete, apiProvider: { page.scopedAPI })
        }
        .sheet(item: $creating) { t in
            NavigationStack { AssistantTaskEditor(task: t, save: page.save, delete: page.delete, apiProvider: { page.scopedAPI }) }
        }
        .task { await load() }
        .refreshable { await page.load() }
        // Another assistant is current and the page is still up (in Settings; on the Persona page it closes): the task
        // being edited was the one before's, and the list is read for the one shown now.
        .onChange(of: model.assistantSwitches) {
            editing = nil
            creating = nil
            selectedTag = nil
            Task { await page.restart() }
        }
    }

    private func row(_ t: APIClient.ScheduledTask) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            AssistantTaskRow(task: t, latestRun: page.latestRun(for: t.id), open: { editing = t }) { on in
                var changed = t
                changed.enabled = on
                Haptics.tap()
                Task { _ = await page.save(changed) }
            }
            if isRegularWidth, t.skipNextAt != nil || !(t.tags ?? []).isEmpty {
                HStack(spacing: Theme.Space.xs) {
                    if t.skipNextAt != nil {
                        Chip(text: String(localized: "Skipping next run"), symbol: Theme.Icon.skipForward, look: .tint(Theme.caution), compact: true)
                    }
                    ForEach(t.tags ?? [], id: \.self) { tag in
                        Chip(text: "#" + tag, look: .neutral, compact: true)
                    }
                }
                .padding(.leading, StyleSpec.current.components == .beautiful ? Theme.Space.l : Theme.Size.wellM + Theme.Space.m)
            }
            chats(t)
        }
        .modifier(AssistantTaskRowLook())
        .swipeActions(edge: .trailing, allowsFullSwipe: t.repeats == .once) {
            Button(role: .destructive) { Task { await page.delete(t) } } label: { Label("Delete", systemImage: Theme.Icon.delete) }
        }
        .contextMenu {
            Button { Task { await page.run(t) } } label: { Label("Run Now", systemImage: Theme.Icon.run) }
            if isRegularWidth {
                if t.skipNextAt != nil && t.skipNextToken != nil {
                    Button { Task { await page.cancelSkipNext(t) } } label: {
                        Label("Restore Next Run", systemImage: Theme.Icon.undo)
                    }
                } else if t.canSkipNext == true {
                    Button { Task { await page.skipNext(t) } } label: {
                        Label("Skip Next Run", systemImage: Theme.Icon.skipForward)
                    }
                }
            }
            Button { editing = t } label: { Label("Edit [Message Menu 051836]", systemImage: Theme.Icon.compose) }
            Button(role: .destructive) { Task { await page.delete(t) } } label: { Label("Delete", systemImage: Theme.Icon.delete) }
        }
    }

    /// The conversations the task's runs went into, under its row (#2838): they are kept here, not in the sidebar's
    /// Recent. While an outcome is unresolved, also keeps an execution or explicitly labeled source chat openable.
    @ViewBuilder private func chats(_ t: APIClient.ScheduledTask) -> some View {
        let fallbackMachine = model.assistantConfig?.machineID ?? model.hubMachineID
        let chats = AssistantTaskChats.chats(of: t, runs: page.lastRuns, machineID: fallbackMachine)
        let unresolvedTarget: APIClient.ScheduleRun.ChatTarget? = {
            guard let last = AssistantScheduleText.lastRun(t, latestRun: page.latestRun(for: t.id), fallbackMachine: fallbackMachine),
                  last.phase.isUnresolved,
                  let target = last.chatTarget,
                  !chats.contains(where: { $0.key == target.key }) else { return nil }
            return target
        }()
        if !chats.isEmpty || unresolvedTarget != nil {
            FlowLayoutRow(spacing: Theme.Space.xs) {
                ForEach(Array(chats.enumerated()), id: \.element.key) { i, c in
                    let label = AssistantTaskChats.label(c, index: i)
                    Button {
                        Haptics.tap()
                        model.openAssistantConversation(model.inHub(c.key)) // a task's conversation is the hub-level group's
                    } label: {
                        Chip(text: label, symbol: Theme.Icon.conversation, look: .tint(Theme.accent))
                    }
                    .buttonStyle(.borderless)
                    .accessibilityLabel("Open the \(label) chat of “\(AssistantScheduleText.title(t))”")
                    .accessibilityIdentifier("task-chat-\(t.id)-\(i)")
                }
                if let unresolvedTarget {
                    let chipLabel = unresolvedTarget.isSource
                        ? String(localized: "Original chat [Schedule Phase]")
                        : String(localized: "Run chat [Schedule Phase]")
                    Button {
                        Haptics.tap()
                        model.openAssistantConversation(model.inHub(unresolvedTarget.key))
                    } label: {
                        Chip(text: chipLabel, symbol: Theme.Icon.conversation, look: .tint(Theme.accent))
                    }
                    .buttonStyle(.borderless)
                    .accessibilityLabel("Open the \(chipLabel) chat of “\(AssistantScheduleText.title(t))”")
                    .accessibilityIdentifier("task-chat-unresolved-\(t.id)")
                }
            }
            .stylePadding(
                beautiful: EdgeInsets(top: 0, leading: Theme.Space.l, bottom: Theme.Space.s, trailing: 0),
                plain: EdgeInsets(top: 0, leading: Theme.Size.wellM + Theme.Space.m, bottom: Theme.Space.xxs, trailing: 0)
            )
        }
    }

    private func load() async {
        await page.load()
        #if DEBUG
        switch UserDefaults.standard.string(forKey: "openAssistantPage") {
        case "routine" where editing == nil: editing = page.repeating.first
        case "intervalTask" where editing == nil: editing = page.repeating.first { $0.repeats == .interval }
        case "cronTask" where editing == nil: editing = page.repeating.first { $0.repeats == .cron }
        case "followup" where editing == nil: editing = page.oneOff.first
        case "newRoutine" where creating == nil: creating = AssistantRoutineTemplate.all.last?.routine
        default: break
        }
        #endif
    }
}

/// One task on Scheduled Tasks: its icon, title, the rule in words, next and last run, what it runs with when that isn't the
/// default, and an on/off switch. Tapping opens the editor.
struct AssistantTaskRow: View {
    var task: APIClient.ScheduledTask
    var latestRun: APIClient.ScheduleRun? = nil
    var open: () -> Void
    var toggle: (Bool) -> Void

    var body: some View {
        StyleAdaptiveView { capsule } plain: { plain }
    }

    /// The BeautifulUI style: its task capsule. Its mark (red when it runs with Allow Everything), the title over the rule in
    /// words, the next run, what it runs with and the last run under that, its switch; a tap opens the editor, as the
    /// plain row does.
    private var capsule: some View {
        let t = task
        let with = AssistantScheduleText.runsWith(t)
        let next = t.enabled ? (t.nextRun ?? t.at) : nil
        let notes = [t.enabled ? next.map { let m = AssistantScheduleText.moment($0); return String(localized: "Next \(m) [Session Panes 0881ca]") } : String(localized: "Off [Git Hub Thread Models 6744b4]"),
                     with?.text, AssistantScheduleText.lastRun(t, latestRun: latestRun)?.text,
                     t.createdBy == "assistant" && t.repeats != .once ? String(localized: "By Persona") : nil].compactMap { $0 }
        return TaskRow(TaskItem(id: t.id, title: AssistantScheduleText.title(t),
                                subtitle: AssistantScheduleText.ruleLine(t),
                                footnote: notes.joined(separator: " · "), status: .pending(step: 0)),
                       accessory: .disclosure, subtitleLines: 2,
                       action: {
                           Haptics.tap()
                           open()
                       }) {
            IconTile(AssistantScheduleText.symbol(t), tint: with?.danger == true ? Theme.danger : t.enabled ? Theme.accent : Theme.Hue.gray)
        } trailing: {
            Toggle(AssistantScheduleText.title(t), isOn: Binding(get: { t.enabled }, set: toggle))
                .labelsHidden()
                .accessibilityIdentifier("task-switch-\(t.id)")
        } detail: {
            EmptyView()
        }
        .opacity(t.enabled ? 1 : 0.75)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("task-\(t.id)")
    }

    @ViewBuilder private var plain: some View {
        let t = task
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(AssistantScheduleText.symbol(t))
                .font(Theme.Font.heading)
                .foregroundStyle(.white)
                .scaledFrame(width: Theme.Size.wellM, height: Theme.Size.wellM)
                .background((t.enabled ? Theme.accent : Color.secondary).gradient, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(AssistantScheduleText.title(t)).font(Theme.Font.heading).lineLimit(1)
                    if t.createdBy == "assistant" && t.repeats != .once {
                        Text("By Persona").font(Theme.Font.labelMedium).foregroundStyle(Theme.accent)
                            .padding(.horizontal, Theme.Space.sm).padding(.vertical, 1)
                            .background(Theme.accent.opacity(0.12), in: .capsule)
                            .lineLimit(1)
                            .fixedSize()
                    }
                }
                Text(AssistantScheduleText.rule(t))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Group {
                    if !t.enabled {
                        Text("Off [Git Hub Thread Models 6744b4]")
                    } else if let next = t.nextRun ?? t.at {
                        Text("Next \(AssistantScheduleText.moment(next)) · \(AssistantScheduleText.until(next))")
                    }
                }
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .monospacedDigit()
                .lineLimit(1)
                if let with = AssistantScheduleText.runsWith(t) {
                    Label(with.text, systemImage: with.danger ? Theme.Icon.allowEverything : Theme.Icon.effort)
                        .labelStyle(AssistantCompactLabel())
                        .font(Theme.Font.label)
                        .foregroundStyle(with.danger ? Theme.danger : Color.secondary)
                        .lineLimit(1)
                }
                if let mark = AssistantScheduleText.pushMark(t) {
                    Label(mark, systemImage: Theme.Icon.notifications)
                        .labelStyle(AssistantCompactLabel())
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                if let mark = AssistantScheduleText.inboxMark(t) {
                    Label(mark, systemImage: Theme.Icon.inbox)
                        .labelStyle(AssistantCompactLabel())
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                if let last = AssistantScheduleText.lastRun(t, latestRun: latestRun) {
                    let (symbol, tint) = AssistantRunText.symbol(last.phase)
                    Label {
                        Text(last.text)
                            .foregroundStyle(AssistantRunText.detailColor(last.phase))
                    } icon: {
                        ThemedIcon(symbol)
                            .foregroundStyle(tint)
                    }
                    .labelStyle(AssistantCompactLabel())
                    .font(Theme.Font.label)
                    .lineLimit(1)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
            .onTapGesture(perform: open)
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isButton)
            .accessibilityIdentifier("task-\(t.id)")
            Toggle(AssistantScheduleText.title(t), isOn: Binding(get: { t.enabled }, set: toggle))
                .labelsHidden()
                .accessibilityIdentifier("task-switch-\(t.id)")
        }
        .padding(.vertical, Theme.Space.xxs)
        .opacity(t.enabled ? 1 : 0.75)
    }
}

/// Starting points for the + menu.
struct AssistantRoutineTemplate: Identifiable {
    var routine: APIClient.ScheduledTask
    var symbol: String
    var id: String { routine.title }

    /// A blank recurring task: every weekday at 09:00, pushing only when it alerts (matching web `blankTask`).
    static let blank = APIClient.ScheduledTask(title: "", prompt: "", time: "09:00", weekdays: AssistantScheduleText.workdays,
                                               push: APIClient.ScheduledTask.pushAsked)

    static let all: [AssistantRoutineTemplate] = [
        .init(routine: .init(title: String(localized: "Meeting Prep"),
                             prompt: "看看今天飞书日历和 iPhone 日历里的会。对每个需要准备的会，用 schedule_followup 在会前 10 分钟" + // i18n-ignore: prompt for the assistant (docs/protocol/i18n.md: prompts stay Chinese)
                             "安排一次会前准备：相关文档、上次的会议纪要、还没定的事、我该说的要点。今天没有要准备的会就简单说一声。", // i18n-ignore
                             time: "08:45", weekdays: AssistantScheduleText.workdays, push: APIClient.ScheduledTask.pushAsked), symbol: Theme.Icon.meeting),
        .init(routine: .init(title: String(localized: "Weekly Report"),
                             prompt: "帮我起草这周的周报：从飞书日历、会议纪要、文档和消息里整理这周做了什么、进展和结果、" + // i18n-ignore
                             "遇到的问题、下周计划；各台电脑上的 Agent 这周完成的主要改动也算进去。先给我草稿，问我要不要改，不要直接发出去。", // i18n-ignore
                             time: "17:00", weekdays: [5], push: APIClient.ScheduledTask.pushAsked), symbol: Theme.Icon.document),
        .init(routine: .init(title: String(localized: "Agent Check-in"),
                             prompt: "看看各台电脑上的 Agent：哪些在等我、哪些卡住或报错了、哪些跑完了没人看。" + // i18n-ignore
                             "有要我处理的就列出来（一行一个，说清楚在哪台电脑、等什么）；都正常就回一句「都正常」。", // i18n-ignore
                             repeats: .interval, everyMinutes: 30, push: APIClient.ScheduledTask.pushAsked), symbol: "binoculars"),
        .init(routine: .init(title: String(localized: "End-of-Day Review"),
                             prompt: "下班前盘点：今天还有哪些消息没回、答应别人的事还没做、各台电脑上还在跑或在等我的 Agent，" + // i18n-ignore
                             "明天上午有哪些会要准备。按紧急程度列出来，最后问我哪些要设提醒。", // i18n-ignore
                             time: "18:30", weekdays: AssistantScheduleText.workdays, push: APIClient.ScheduledTask.pushAsked), symbol: Theme.Icon.todo),
    ]
}

/// Edits one task: when (once / every day / every N minutes), the prompt, what it runs with (launcher, permission
/// mode, effort) and which conversation runs go into. An existing one is saved when leaving the page (like iOS
/// Settings); a new one comes up as a sheet with Cancel / Add, so trying a template and backing out doesn't create
/// anything.
struct AssistantTaskEditor: View {
    /// Pure editor state for repeat/push default transitions and save preparation.
    struct EditorState {
        var draft: APIClient.ScheduledTask
        /// What the hub has; nil until a new task is first saved.
        var saved: APIClient.ScheduledTask?
        let creating: Bool
        var pushTouched = false

        init(task: APIClient.ScheduledTask) {
            draft = task
            saved = task.id.isEmpty ? nil : task
            creating = task.id.isEmpty
        }

        /// Switching to Once picks a time an hour from now; to Interval, half an hour.
        /// While creating a new task, switching between one-off and recurring updates the untouched push default.
        mutating func setRepeat(_ r: APIClient.ScheduledTask.Repeat, now: Date = .now, calendar: Calendar = .current) {
            draft.repeats = r
            if r == .once, (draft.at ?? .distantPast) < now {
                let hour = calendar.dateInterval(of: .hour, for: now.addingTimeInterval(3600))?.start ?? now
                draft.at = hour
            }
            if r == .interval, draft.everyMinutes < 5 { draft.everyMinutes = 30 }
            if r == .cron, draft.cron.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                draft.cron = "0 9 * * 1-5"
            }
            if creating && saved == nil && !pushTouched {
                let defaultPush = APIClient.ScheduledTask.defaultNewTaskPush(for: r)
                draft.push = defaultPush
                if defaultPush == APIClient.ScheduledTask.pushAsked { draft.sessionID = nil }
            }
        }

        /// Explicitly choosing Push When Done sticks across repeat switches; Only Its Alerts clears Continue in Original Chat.
        mutating func setPush(_ new: String) {
            pushTouched = true
            draft.push = new
            if new == APIClient.ScheduledTask.pushAsked { draft.sessionID = nil }
        }

        /// Normalizes the draft for POST or PUT; PUT includes `push` only when changed from `saved`.
        func taskForSave() -> APIClient.ScheduledTask {
            var t = draft
            t.title = t.title.trimmingCharacters(in: .whitespacesAndNewlines)
            if Set(t.weekdays).count == 7 { t.weekdays = [] }
            t.weekdays.sort()
            if t.repeats != .cron { t.cron = "" }
            t.includesPush = saved == nil || (t.push ?? "") != (saved?.push ?? "")
            return t
        }
    }

    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    #if os(iOS)
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    #endif
    @State private var editor: EditorState
    @State private var newTagDraft = ""
    @State private var running = false
    @State private var resetting = false
    @State private var confirmDelete = false
    @State private var confirmBypass = false
    @State private var deleted = false
    @State private var runs: [APIClient.ScheduleRun] = []
    /// The kind whose Remove under Starts Without Asking is on its way (#8045).
    @State private var ungranting: String?
    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @State private var cronEditor = CronScheduleEditorModel()
    #endif
    /// Presented as the "new task" sheet: nothing is saved unless Add (or Run Now) is tapped.
    private let creating: Bool
    /// The task as the sheet opened: Cancel asks first once it differs (Mac).
    private let opened: APIClient.ScheduledTask
    /// The conversation it came from, to switch back to after turning Continue in Original Chat off.
    private let conversation: String?
    var save: (APIClient.ScheduledTask) async -> APIClient.ScheduledTask?
    var delete: (APIClient.ScheduledTask) async -> Void
    private let apiProvider: () -> APIClient?

    init(task: APIClient.ScheduledTask, save: @escaping (APIClient.ScheduledTask) async -> APIClient.ScheduledTask?,
         delete: @escaping (APIClient.ScheduledTask) async -> Void,
         apiProvider: @escaping () -> APIClient? = { nil }) {
        _editor = State(initialValue: EditorState(task: task))
        creating = task.id.isEmpty
        opened = task
        conversation = task.sessionID
        self.save = save
        self.delete = delete
        self.apiProvider = apiProvider
    }

    private var draft: APIClient.ScheduledTask { editor.draft }
    private var saved: APIClient.ScheduledTask? { editor.saved }
    private var scopedAPI: APIClient? { apiProvider() ?? model.api }

    private var isValid: Bool {
        let titled = draft.repeats == .once || !draft.title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        let hasPrompt = !draft.prompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        let cronOK = cronEditor.canSave(isCronRepeat: draft.repeats == .cron, canAuthor: canAuthorCron, currentAPI: scopedAPI)
        return titled && hasPrompt && cronOK
        #else
        return titled && hasPrompt
        #endif
    }
    private var changed: Bool { saved.map { !Self.same($0, draft) } ?? true }
    /// Push When Done shows when the hub takes it (task_push), or an existing task already has it.
    static func showsPush(hubFeatures: Set<String>, task: APIClient.ScheduledTask) -> Bool {
        hubFeatures.contains(APIClient.ScheduledTask.pushFeature) || (!task.id.isEmpty && task.pushesOnlyAsked)
    }
    /// Cron repeat mode shows when the hub advertises `task_cron`, or when an existing task already uses Cron.
    static func offersCron(hubFeatures: Set<String>, task: APIClient.ScheduledTask) -> Bool {
        hubFeatures.contains(APIClient.ScheduledTask.cronFeature) || (task.repeats == .cron && !task.cron.isEmpty)
    }
    /// Interactive Cron authoring and `/api/v1/assistant/tasks/cron` previews require `task_cron` on the hub.
    static func canAuthorCron(hubFeatures: Set<String>) -> Bool {
        hubFeatures.contains(APIClient.ScheduledTask.cronFeature)
    }
    private var canAuthorCron: Bool { Self.canAuthorCron(hubFeatures: model.hubFeatures) }
    private var showsPush: Bool { Self.showsPush(hubFeatures: model.hubFeatures, task: opened) }
    /// When Done, Put It in the Inbox shows when the hub takes it (task_inbox), or the task already has a setting.
    private var showsInbox: Bool { model.hubFeatures.contains(APIClient.ScheduledTask.inboxFeature) || !(opened.inbox ?? "").isEmpty }
    private var machineID: String { model.assistantConfig?.machineID ?? model.hubMachineID }

    var body: some View {
        ScrollViewReader { proxy in form(proxy) }
    }

    private func form(_ proxy: ScrollViewProxy) -> some View {
        Form {
            Section {
                TextField(draft.repeats == .once ? String(localized: "Title (optional)") : String(localized: "Title, e.g. “Morning briefing”"), text: $editor.draft.title)
                Toggle("On [Assistant Proactive Views 8da97d]", isOn: $editor.draft.enabled)
            }
            whenSection
            Section {
                TextField(String(localized: "What should Persona do?"), text: $editor.draft.prompt, axis: .vertical)
                    .lineLimit(8...)
            } header: {
                Text("Prompt")
            } footer: {
                Text("Write it as you would in a chat: what to look at and how to report. It can use schedule_followup to set up one-time follow-ups, like 10 minutes before a meeting.")
            }
            runsWithSection
            #if os(iOS)
            if horizontalSizeClass == .regular {
                tagsSection
            }
            #endif
            if let grant = saved?.startGrant, !grant.kinds.isEmpty { startGrantSection(grant) }
            if showsPush { pushSection }
            if showsInbox { inboxSection }
            conversationSection
            runSection
            if !runs.isEmpty {
                Section {
                    ForEach(runs.prefix(5)) { r in AssistantRunRow(run: r, showTitle: false) }
                    if runs.count > 5, let id = saved?.id {
                        NavigationLink { AssistantRunsView(ref: id) } label: { Text("All \(runs.count) Runs").lineLimit(1) }
                    }
                } header: {
                    Text("History")
                }
            }
            if !creating {
                Section {
                    Button(role: .destructive) { confirmDelete = true } label: {
                        Label("Delete Scheduled Task [Assistant Proactive Views 1c8557]", systemImage: Theme.Icon.delete).lineLimit(1)
                    }
                }
            }
        }
        .themedPage()
        .navigationTitle(creating ? String(localized: "New Scheduled Task") : (draft.title.isEmpty ? String(localized: "Scheduled Tasks") : draft.title))
        .navigationBarTitleDisplayMode(.inline)
        .sheetCancel(unsaved: !Self.same(opened, draft), when: creating) { dismiss() }
        .toolbar {
            if creating {
                SheetConfirm(id: "schedule-add", disabled: !isValid || running) {
                    Task { if await persist(leaving: false) != nil { dismiss() } }
                }
            }
        }
        .accessibleConfirmationDialog("Delete “\(AssistantScheduleText.title(draft))”?", isPresented: $confirmDelete, titleVisibility: .visible) {
            Button("Delete", role: .destructive) {
                guard let s = saved else { return }
                deleted = true
                Task { await delete(s) }
                dismiss()
            }
        } message: {
            Text("It won't run again. Chats from earlier runs stay.")
        }
        .alert("Allow Everything?", isPresented: $confirmBypass) {
            Button("Allow Everything", role: .destructive) { editor.draft.permissionMode = "bypassPermissions" }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("When this task runs, it won't ask before running any command, changing any file or using any tool, and no one can stop it midway. Use it only for prompts you trust and whose mistakes you can live with.")
        }
        .onDisappear {
            #if os(iOS) && canImport(PersonaNavigationSchedules)
            cronEditor.cancel()
            #endif
            if !creating { Task { await persist(leaving: true) } }
        }
        .task(id: saved?.id) {
            guard let id = saved?.id, !id.isEmpty, let api = scopedAPI else { return }
            runs = (try? await api.scheduleRuns(ref: id)) ?? []
        }
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        .task(id: "\(draft.repeats.rawValue)|\(canAuthorCron)|\(model.assistantSwitches)") {
            guard draft.repeats == .cron else { return }
            cronEditor.configure(
                initialExpression: draft.cron,
                savedExpression: saved?.cron ?? "",
                isCreating: creating,
                canAuthor: canAuthorCron,
                api: scopedAPI
            )
        }
        #endif
        #if DEBUG
        .onAppear {
            if UserDefaults.standard.string(forKey: "openAssistantPage") == "bypassTask" { confirmBypass = true }
            if StartGrantSample.on, saved != nil, saved?.startGrant == nil {
                editor.saved?.startGrant = APIClient.StartGrant(keys: StartGrantSample.kinds)
                Task { try? await Task.sleep(for: .milliseconds(600)); proxy.scrollTo(Self.startGrantID, anchor: .center) }
            }
        }
        #endif
    }

    #if os(iOS)
    private var tagsSection: some View {
        let tags = draft.tags ?? []
        return Section(String(localized: "Tags")) {
            if !tags.isEmpty {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: Theme.Space.xs) {
                        ForEach(tags, id: \.self) { tag in
                            Button {
                                var next = tags
                                next.removeAll { $0 == tag }
                                editor.draft.tags = next
                            } label: {
                                HStack(spacing: Theme.Space.xxs) {
                                    Text("#" + tag).font(Theme.Font.labelMedium)
                                    ThemedIcon(Theme.Icon.close).font(Theme.Font.label)
                                }
                                .foregroundStyle(.secondary)
                                .padding(.horizontal, Theme.Space.s)
                                .padding(.vertical, Theme.Space.xs)
                                .background(Theme.Fill.chip, in: Capsule())
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(String(localized: "Remove #\(tag)"))
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                }
            }
            HStack(spacing: Theme.Space.s) {
                TextField(String(localized: "Add tag…"), text: $newTagDraft)
                    .submitLabel(.done)
                    .onSubmit { appendTag() }
                if !newTagDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Button(String(localized: "Add")) { appendTag() }
                        .buttonStyle(.borderless)
                }
            }
        }
    }

    private func appendTag() {
        let cleaned = newTagDraft
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .trimmingCharacters(in: CharacterSet(charactersIn: "#"))
        guard !cleaned.isEmpty else { return }
        var current = editor.draft.tags ?? []
        if !current.contains(cleaned) {
            current.append(cleaned)
            editor.draft.tags = current
        }
        newTagDraft = ""
    }
    #endif

    /// Run Now plus the latest run's honest phase and direct execution/source chat link (no automatic resend on uncertain outcomes).
    @ViewBuilder private var runSection: some View {
        let last = saved.flatMap { AssistantScheduleText.lastRun($0, latestRun: runs.first, fallbackMachine: machineID) }
        let lastTarget: APIClient.ScheduleRun.ChatTarget? = last?.chatTarget.flatMap { target in
            (target.isSource || last?.phase.isUnresolved == true || target.key != saved?.ownConversation) ? target : nil
        }
        Section {
            Button { Task { await runNow() } } label: {
                HStack {
                    Label("Run Now", systemImage: Theme.Icon.run).lineLimit(1)
                    Spacer()
                    if running { ProgressView() }
                }
            }
            .disabled(running || !isValid)
            if let last, let target = lastTarget {
                let (symbol, tint) = AssistantRunText.symbol(last.phase)
                let title: String = if target.isSource {
                    String(localized: "Open Original Chat [Schedule Phase]")
                } else if last.phase.isUnresolved {
                    String(localized: "Open Run Chat [Schedule Phase]")
                } else {
                    String(localized: "View Last Result")
                }
                Button { open(target.key) } label: {
                    HStack(spacing: Theme.Space.m) {
                        ThemedIcon(symbol).font(Theme.Font.heading).foregroundStyle(tint)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(title).foregroundStyle(Color.primary).lineLimit(1)
                            Text("\(AssistantRunText.statusWord(last.phase, quiet: last.quiet, ownerSkipped: last.ownerSkipped)) · \(WhenText.text(of: last.at))")
                                .font(Theme.Font.caption)
                                .foregroundStyle(AssistantRunText.detailColor(last.phase))
                                .lineLimit(2)
                        }
                        Spacer(minLength: Theme.Space.xs)
                        ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(.tertiary)
                    }
                }
                .accessibilityIdentifier("task.lastRunChat")
            }
        } footer: {
            if let last, last.phase.isDefiniteFailure, let err = last.error, !err.isEmpty {
                Text("The last run didn't start: \(err)").foregroundStyle(Theme.danger)
            } else if let last, last.phase.isUncertain {
                Text("The last run's outcome hasn't been confirmed yet. Open its chat to check progress — Persona won't resend it automatically. [Schedule Phase]")
                    .foregroundStyle(Theme.cautionText)
            } else if let last, last.phase == .accepted || last.phase == .running {
                Text("The latest run is still in progress. Open its chat to follow along. [Schedule Phase]")
            } else {
                Text("Running now doesn't change its schedule. See the result in the chat when it's done.")
            }
        }
    }

    /// Starts without asking (#8045): the kinds of task this task's own runs start without the plan card, each with Remove.
    /// Not drawn while there are none: only ticking it on one of its runs' cards adds one.
    private static let startGrantID = "task.startGrant"

    private func startGrantSection(_ grant: APIClient.StartGrant) -> some View {
        Section {
            ForEach(grant.kinds, id: \.key) { kind in
                let place = [kind.machine.isEmpty ? nil : TaskPlace.machineName(kind.machine), kind.folder].compactMap { $0 }.joined(separator: " · ")
                HStack(spacing: Theme.Space.m) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(place).font(Theme.Font.body).lineLimit(2).truncationMode(.middle)
                        Text(kind.readonly ? String(localized: "Read-only [Start Grant]") : String(localized: "Can edit files"))
                            .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                    }
                    Spacer(minLength: Theme.Space.s)
                    if ungranting == kind.key {
                        ProgressView()
                    } else {
                        Button(role: .destructive) { Task { await removeGrant(kind.key) } } label: {
                            Text("Remove [Start Grant]").lineLimit(1).fixedSize(horizontal: true, vertical: false)
                        }
                        .buttonStyle(.borderless)
                        .disabled(ungranting != nil)
                        .accessibilityLabel(String(localized: "Remove \(place)"))
                    }
                }
            }
        } header: {
            Text("Starts without asking").id(Self.startGrantID)
        } footer: {
            Text("Tasks of these kinds that this scheduled task hands out start without your OK, unless that run read mail, Inbox or web pages. Changing its instructions or where it runs clears this list.")
        }
    }

    private func removeGrant(_ kind: String) async {
        guard let id = saved?.id, let api = model.api, ungranting == nil else { return }
        ungranting = kind
        defer { ungranting = nil }
        do {
            let t = try await api.revokeStartGrant(task: id, kind: kind)
            // only the grant: what is being edited stays as it is
            withAnimation(Theme.Motion.standard) { editor.saved?.startGrant = t.startGrant }
            Haptics.success()
        } catch {
            model.show(error)
        }
    }

    /// Where runs go (docs/assistant/assistant.md「Scheduled tasks」): the conversation it came from (Continue in Original Chat), else the task's own
    /// one, which the first run starts and the next ones continue; New Chat Next Time lets the next run start over.
    private var conversationSection: some View {
        Section {
            // A task that pushes only what it sends runs in its own conversation (the hub clears session_id too).
            if conversation != nil && !draft.pushesOnlyAsked {
                Toggle("Continue in Original Chat", isOn: Binding(get: { draft.sessionID != nil }, set: { editor.draft.sessionID = $0 ? conversation : nil }))
            }
            if draft.sessionID == nil {
                if let own = saved?.ownConversation {
                    Button { open(own) } label: {
                        HStack {
                            Label("Runs in the Same Chat", systemImage: Theme.Icon.conversation).lineLimit(1)
                            Spacer()
                            ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.caption).foregroundStyle(.tertiary)
                        }
                    }
                    .accessibilityIdentifier("task.ownConversation")
                    Button { Task { await startOver() } } label: {
                        HStack {
                            Label("New Chat Next Time", systemImage: Theme.Icon.newConversation).lineLimit(1)
                            Spacer()
                            if resetting { ProgressView() }
                        }
                    }
                    .disabled(resetting)
                    .accessibilityIdentifier("task.freshConversation")
                } else {
                    Label("Runs in the Same Chat", systemImage: Theme.Icon.conversation).lineLimit(1)
                        .accessibilityIdentifier("task.ownConversation")
                }
            }
        } header: {
            Text("Chat")
        } footer: {
            Text(draft.sessionID != nil ? String(localized: "Each run goes into the chat that scheduled it and continues with its context.")
                 : saved?.ownConversation != nil ? String(localized: "Each run goes into this task's own chat and can see earlier results. When it gets too long or you want a fresh start, tap “New Chat Next Time”; the old chat stays.")
                 : String(localized: "The first run starts a new chat; later runs continue in it and can see earlier results."))
        }
    }

    /// Push When Done (docs/assistant/assistant.md「Push after running」): every run's answer is pushed, or only what a run sends with notify_user.
    private var pushSection: some View {
        Section {
            SegmentedChoice(String(localized: "Push When Done"), [(value: "", label: String(localized: "Every Run")), (value: APIClient.ScheduledTask.pushAsked, label: String(localized: "Only Its Alerts"))],
                            selection: push)
                .accessibilityIdentifier("task-push")
        } header: {
            Text("Push When Done")
        } footer: {
            Text(draft.pushesOnlyAsked
                 ? String(localized: "Pushes only when a run decides you need to know and alerts you; otherwise it stays quiet. Errors and interruptions are pushed as usual. These tasks always run in their own chat, and messages you send in that chat aren't pushed when done either.")
                 : String(localized: "Pushes the answer to your phone after every run."))
        }
    }

    /// When Done, Put It in the Inbox (docs/assistant/assistant.md「Put it in the Inbox when done」): nothing, a row only when a run finds something
    /// worth a look, or a row after every run. Independent of Push When Done; Don't is sent as "" so a task switched back is saved as such.
    private var inboxSection: some View {
        Section {
            SegmentedChoice(String(localized: "When Done, Put It in the Inbox"),
                            [(value: "", label: String(localized: "Don’t")),
                             (value: APIClient.ScheduledTask.inboxWorthy, label: String(localized: "Worth a Look")),
                             (value: APIClient.ScheduledTask.inboxEvery, label: String(localized: "Every Time"))],
                            selection: Binding { draft.inbox ?? "" } set: { new in withAnimation(Theme.Motion.standard) { editor.draft.inbox = new } })
                .accessibilityIdentifier("task-inbox")
        } header: {
            Text("When Done, Put It in the Inbox")
        } footer: {
            Text(inboxHint)
        }
    }

    private var inboxHint: String {
        switch draft.inbox ?? "" {
        case APIClient.ScheduledTask.inboxEvery: String(localized: "Every run adds a row to your Inbox so you can follow up. Tapping it opens that chat.")
        case APIClient.ScheduledTask.inboxWorthy: String(localized: "A row is added to your Inbox only when a run finds something worth a look. Tapping it opens that chat.")
        default: String(localized: "Nothing is added to your Inbox.")
        }
    }

    /// Only Its Alerts leaves Continue in Original Chat: such a task runs in its own conversation. Once the user picks a
    /// push option on a new task, switching Repeat keeps their choice instead of flipping back to the repeat kind's default.
    private var push: Binding<String> {
        Binding { draft.push ?? "" } set: { new in
            withAnimation(Theme.Motion.standard) {
                editor.setPush(new)
            }
        }
    }

    private func startOver() async {
        guard let id = saved?.id, let api = model.api else { return }
        resetting = true
        defer { resetting = false }
        do {
            let t = try await api.freshTaskConversation(id)
            editor.saved?.runMachineID = t.runMachineID
            editor.saved?.runSessionID = t.runSessionID
            Haptics.success()
            model.toast = Toast(String(localized: "The next run will start a new chat"), style: .success)
        } catch {
            model.show(error)
        }
    }

    @ViewBuilder private var whenSection: some View {
        Section {
            SegmentedChoice(String(localized: "Repeat"), repeatOptions, selection: repeats)
                .listRowInsets(EdgeInsets(top: 10, leading: 16, bottom: 10, trailing: 16))
            switch draft.repeats {
            case .once:
                DatePicker("Time", selection: at, in: Date.now..., displayedComponents: [.date, .hourAndMinute])
            case .daily:
                DatePicker("Time", selection: time, displayedComponents: .hourAndMinute)
                AssistantWeekdayPicker(days: $editor.draft.weekdays)
                    .listRowInsets(EdgeInsets(top: 12, leading: 16, bottom: 12, trailing: 16))
            case .interval:
                Picker("Interval [Assistant Proactive Views 4f5df7]", selection: $editor.draft.everyMinutes) {
                    ForEach(intervals, id: \.self) { m in Text(AssistantScheduleText.every(m)).tag(m) }
                }
            case .cron:
                #if os(iOS) && canImport(PersonaNavigationSchedules)
                CronScheduleEditorView(
                    cron: $editor.draft.cron,
                    model: cronEditor,
                    canAuthor: canAuthorCron,
                    savedCronText: draft.cron == saved?.cron ? draft.cronText : nil,
                    apiProvider: { scopedAPI }
                )
                #else
                // Shown, not edited here: the web editor checks an expression as it is typed (docs/assistant/assistant.md "Scheduled tasks").
                LabeledContent("Cron Expression") {
                    Text(verbatim: draft.cron).font(Theme.Font.code).textSelection(.enabled)
                }
                if let text = draft.cronText {
                    Text(text).font(Theme.Font.secondary).foregroundStyle(.secondary)
                }
                #endif
            }
        } header: {
            Text("When")
        } footer: {
            if draft.enabled, let next = saved?.nextRun, saved.map({ Self.same($0, draft) }) == true {
                Text("Next run: \(AssistantScheduleText.moment(next)) (\(AssistantScheduleText.until(next)))")
            } else {
                switch draft.repeats {
                case .once: Text("Runs once at the set time, then leaves the list (it stays in the run history).")
                case .daily: Text("\(AssistantScheduleText.repeats(draft.weekdays)) at \(draft.time), in your phone's time zone.")
                case .interval: Text("Runs \(AssistantScheduleText.every(draft.everyMinutes)), counting from when it's saved.")
                case .cron:
                    if canAuthorCron {
                        Text("Runs when its Cron schedule matches, in your hub's time zone.")
                    } else {
                        Text("Runs when its cron expression matches, in your time zone. To change the expression, edit it in Persona on the web or ask Persona.")
                    }
                }
            }
        }
    }

    /// The model (launcher), permission mode and effort a run starts claude with; "" in a picker = the default.
    private var runsWithSection: some View {
        Section {
            ModelConfigurationLink(title: draft.id.isEmpty ? String(localized: "Default Task Model") : String(localized: "Task Model"),
                                   purposeID: draft.id.isEmpty ? "schedule" : "task.\(draft.id)")
            // A Menu around an inline picker: a menu-style Picker greys out a value that has an icon, and Allow Everything is red.
            LabeledContent {
                Menu {
                    Picker("Permission Mode", selection: mode) {
                        Label { Text("Default [Prompt Composer 844b8c]"); Text("As usual: asks before changing files or running commands") } icon: { ThemedIcon(Theme.Icon.askFirst) }.tag("")
                        ForEach(SessionModes.permissionModes.filter { $0.id != "default" }) { o in
                            Label { Text(o.title); Text(o.id == "bypassPermissions" ? String(localized: "Never asks; risky") : o.detail) } icon: { ThemedIcon(o.symbol) }
                                .tag(o.id)
                        }
                    }
                    .pickerStyle(.inline)
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(SessionModes.modeLabel(draft.permissionMode) ?? String(localized: "Default [Prompt Composer 844b8c]")).lineLimit(1)
                        ThemedIcon(Theme.Icon.choices).font(Theme.Font.labelStrong).imageScale(.small)
                    }
                    .foregroundStyle(draft.permissionMode == "bypassPermissions" ? Theme.danger : Theme.accent)
                }
                .accessibilityIdentifier("task-mode")
            } label: {
                Label("Permission Mode", systemImage: Theme.Icon.askFirst).lineLimit(1)
            }
        } header: {
            Text("How It Runs")
        } footer: {
            if draft.permissionMode == "bypassPermissions" {
                Label("Allow Everything: it won't ask before running commands or changing files.", systemImage: "exclamationmark.shield.fill")
                    .foregroundStyle(Theme.danger)
            } else {
                Text(String(localized: "Scheduled tasks run in the background. When one needs your approval you get a notification, and it waits until someone responds. To let it run commands without asking, choose “Auto” (it judges the risk itself).")
                     + (draft.sessionID != nil ? String(localized: " When it continues in the original chat, that chat switches to these settings too.", comment: "Appended right after the previous sentence") : ""))
            }
        }
    }

    /// The rules the editor offers; Cron appears when the hub supports `task_cron` or an existing task already uses Cron.
    private var repeatOptions: [(value: APIClient.ScheduledTask.Repeat, label: String)] {
        var options: [(value: APIClient.ScheduledTask.Repeat, label: String)] = [
            (.once, String(localized: "Once")), (.daily, String(localized: "Every Day")), (.interval, String(localized: "Interval [Assistant Proactive Views 100107]")),
        ]
        if Self.offersCron(hubFeatures: model.hubFeatures, task: opened) { options.append((.cron, String(localized: "Cron"))) }
        return options
    }

    private var intervals: [Int] {
        var list = AssistantScheduleText.intervals
        if !list.contains(draft.everyMinutes) { list.append(draft.everyMinutes); list.sort() }
        return list
    }

    /// Allow Everything asks first.
    private var mode: Binding<String> {
        Binding { draft.permissionMode ?? "" } set: { new in
            if new == "bypassPermissions" && draft.permissionMode != new {
                confirmBypass = true
            } else {
                editor.draft.permissionMode = new.isEmpty ? nil : new
            }
        }
    }

    /// Switching to Once picks a time an hour from now; to Interval, half an hour.
    private var repeats: Binding<APIClient.ScheduledTask.Repeat> {
        Binding { draft.repeats } set: { r in
            withAnimation(Theme.Motion.standard) {
                editor.setRepeat(r)
            }
            #if os(iOS) && canImport(PersonaNavigationSchedules)
            if r == .cron {
                cronEditor.configure(
                    initialExpression: editor.draft.cron,
                    savedExpression: saved?.cron ?? "",
                    isCreating: creating,
                    canAuthor: canAuthorCron,
                    api: scopedAPI
                )
            }
            #endif
        }
    }

    private var at: Binding<Date> {
        Binding { draft.at ?? .now.addingTimeInterval(3600) } set: { editor.draft.at = $0 }
    }

    /// The DatePicker edits "HH:MM" through a date today.
    private var time: Binding<Date> {
        Binding {
            let parts = draft.time.split(separator: ":").compactMap { Int($0) }
            return Calendar.current.date(bySettingHour: parts.first ?? 9, minute: parts.count > 1 ? parts[1] : 0, second: 0, of: .now) ?? .now
        } set: { d in
            let c = Calendar.current.dateComponents([.hour, .minute], from: d)
            editor.draft.time = String(format: "%02d:%02d", c.hour ?? 0, c.minute ?? 0)
        }
    }

    /// Ignores the hub-only fields (last / next run) and, outside its rule, the fields another rule uses.
    static func same(_ a: APIClient.ScheduledTask, _ b: APIClient.ScheduledTask) -> Bool {
        guard a.title == b.title, a.prompt == b.prompt, a.repeats == b.repeats, a.enabled == b.enabled, a.sessionID == b.sessionID,
              a.launcher == b.launcher, a.permissionMode == b.permissionMode, a.effort == b.effort,
              (a.push ?? "") == (b.push ?? ""), (a.inbox ?? "") == (b.inbox ?? ""),
              (a.tags ?? []) == (b.tags ?? []) else { return false }
        return switch a.repeats {
        case .once: a.at == b.at
        case .daily: a.time == b.time && Set(a.weekdays) == Set(b.weekdays)
        case .interval: a.everyMinutes == b.everyMinutes
        case .cron: a.cron == b.cron
        }
    }

    @discardableResult private func persist(leaving: Bool) async -> APIClient.ScheduledTask? {
        guard !deleted, changed else { return saved }
        guard isValid else {
            if leaving {
                let message: String
                if draft.repeats == .cron {
                    message = String(localized: "Check the Cron schedule before leaving; your changes weren't saved")
                } else if draft.repeats == .once {
                    message = String(localized: "A prompt is required; your changes weren't saved")
                } else {
                    message = String(localized: "A title and prompt are required; your changes weren't saved")
                }
                model.toast = Toast(message, style: .error)
            }
            return nil
        }
        let t = editor.taskForSave()
        guard let s = await save(t) else { return nil }
        editor.saved = s
        if !leaving { editor.draft.id = s.id }
        return s
    }

    private func runNow() async {
        guard let api = model.api else { return }
        running = true
        defer { running = false }
        guard let t = await persist(leaving: false) else { return }
        do {
            let key = try await api.runTask(t.id)
            Haptics.success()
            open(key)
        } catch {
            model.show(error)
        }
    }

    private func open(_ key: SessionKey) {
        if creating { dismiss() }
        model.openAssistantConversation(model.inHub(key)) // a task's conversation is the hub-level group's Persona
    }
}

/// Seven round day buttons (Mon … Sun) plus Every Day / Weekdays shortcuts; empty `days` means every day.
struct AssistantWeekdayPicker: View {
    @Binding var days: [Int]

    private var selected: Set<Int> { days.isEmpty ? Set(1...7) : Set(days) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(spacing: 0) {
                ForEach(1...7, id: \.self) { d in
                    let on = selected.contains(d)
                    Button { toggle(d) } label: {
                        Text(AssistantScheduleText.dayNames[d - 1])
                            .font(Theme.Font.secondaryStrong)
                            .foregroundStyle(on ? Color.white : Color.primary)
                            .scaledFrame(width: Theme.Size.wellXL, height: Theme.Size.wellXL)
                            .background(Circle().fill(on ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Color.secondary.opacity(0.14))))
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(String(localized: "\(AssistantScheduleText.dayNames[d - 1]) [Assistant Proactive Views 918479]"))
                    .accessibilityAddTraits(on ? .isSelected : [])
                    .frame(maxWidth: .infinity)
                }
            }
            HStack(spacing: Theme.Space.s) {
                shortcut(String(localized: "Every Day"), [])
                shortcut(String(localized: "Weekdays"), AssistantScheduleText.workdays)
                shortcut(String(localized: "Weekends"), [6, 7])
                Spacer(minLength: 0)
            }
        }
    }

    private func shortcut(_ title: String, _ value: [Int]) -> some View {
        let on = AssistantScheduleText.repeats(days) == AssistantScheduleText.repeats(value)
        return Button {
            Haptics.tap()
            withAnimation(Theme.Motion.standard) { days = value }
        } label: {
            Text(title)
                .font(Theme.Font.captionMedium)
                .lineLimit(1)
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.sm)
                .foregroundStyle(on ? Theme.accent : Color.secondary)
                .background(Capsule().fill(on ? Theme.accent.opacity(0.14) : Color.secondary.opacity(0.1)))
        }
        .buttonStyle(.plain)
    }

    private func toggle(_ d: Int) {
        var s = selected
        if s.contains(d) {
            guard s.count > 1 else { Haptics.error(); return } // no days would read as "every day"
            s.remove(d)
        } else {
            s.insert(d)
        }
        Haptics.tap()
        withAnimation(Theme.Motion.standard) { days = s.count == 7 ? [] : s.sorted() }
    }
}

/// Icon and text closer together than the default label.
struct AssistantCompactLabel: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: Theme.Space.xs) { configuration.icon; configuration.title }
    }
}

// MARK: - Memory

/// One memory from the hub. Raw notes from older hubs can still be read during a rolling upgrade.
struct AssistantMemoryEntry: Identifiable, Hashable {
    let file: APIClient.MemoryFile
    let title: String
    let description: String?
    let type: String?
    let body: String
    var id: String { file.name }

    nonisolated static let index = "MEMORY.md"
    static let categories = ["", "user", "feedback", "project", "reference"]

    init(_ file: APIClient.MemoryFile, title: String? = nil, hook: String? = nil) {
        self.file = file
        if let card = file.card {
            self.title = card.title
            description = card.description
            type = card.category
            body = card.body
            return
        }

        let raw = file.content.hasPrefix("\u{FEFF}") ? String(file.content.dropFirst()) : file.content
        let lines = raw.replacingOccurrences(of: "\r\n", with: "\n").components(separatedBy: "\n")
        var fields: [String: String] = [:]
        if lines.first?.trimmingCharacters(in: .whitespaces) == "---",
           let end = lines.dropFirst().firstIndex(where: {
               ($0.hasPrefix("---") || $0.hasPrefix("...")) && ["---", "..."].contains($0.trimmingCharacters(in: .whitespaces))
           }) {
            for line in lines[1..<end] {
                guard let colon = line.firstIndex(of: ":") else { continue }
                let key = line[..<colon].trimmingCharacters(in: .whitespaces)
                var value = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
                if value.count >= 2, let quote = value.first, quote == "\"" || quote == "'", value.last == quote {
                    value = String(value.dropFirst().dropLast())
                }
                if !value.isEmpty { fields[key] = value }
            }
            body = lines[(end + 1)...].joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
        } else {
            body = file.content.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        let stem = file.name.hasSuffix(".md") ? String(file.name.dropLast(3)) : file.name
        self.title = title ?? fields["title"] ?? fields["name"] ?? stem.replacingOccurrences(of: "[-_]+", with: " ", options: .regularExpression)
        description = fields["description"] ?? hook
        type = fields["type"]
    }

    static func list(_ files: [APIClient.MemoryFile]) -> [Self] {
        let indexText = files.first { $0.name == index }?.content ?? ""
        var titles: [String: (title: String, hook: String?)] = [:]
        for line in indexText.split(whereSeparator: \.isNewline) {
            guard let open = line.firstIndex(of: "["), let close = line[open...].firstIndex(of: "]"),
                  line[close...].hasPrefix("]("), let paren = line[close...].firstIndex(of: ")") else { continue }
            let title = line[line.index(after: open)..<close].trimmingCharacters(in: .whitespaces)
            let name = String(line[line.index(close, offsetBy: 2)..<paren])
            let hook = line[line.index(after: paren)...].drop { "—–-: ".contains($0) }.trimmingCharacters(in: .whitespaces)
            if !title.isEmpty { titles[name] = (title, hook.isEmpty ? nil : hook) }
        }
        return files.filter { $0.name != index }.sorted {
            let a = $0.updatedAt ?? .distantPast, b = $1.updatedAt ?? .distantPast
            return a == b ? $0.name < $1.name : a > b
        }.map { file in
            Self(file, title: titles[file.name]?.title, hook: titles[file.name]?.hook)
        }
    }

    static func categoryTitle(_ type: String) -> String {
        switch type {
        case "": String(localized: "Uncategorized")
        case "user": String(localized: "User", comment: "Memory kind")
        case "feedback": String(localized: "Feedback", comment: "Memory kind")
        case "project": String(localized: "Project", comment: "Memory kind")
        case "reference": String(localized: "Reference", comment: "Memory kind")
        default: String(localized: "Other")
        }
    }

    var typeColor: Color {
        switch type {
        case "user": Theme.Hue.purple
        case "feedback": Theme.Hue.orange
        case "project": Theme.Hue.green
        case "reference": Theme.Hue.blue
        default: .secondary
        }
    }
}

struct AssistantMemoryView: View {
    @Environment(AppModel.self) private var model
    @State private var page: AssistantMemoryModel
    @State private var dreaming = MemoryDreamingModel()
    @State private var dreamHistory = MemoryDreamHistoryModel()
    /// The health space's memory (Health › Health Memory, docs/assistant/health.md) instead of the assistant's.
    private var health: Bool { page.space == Session.healthSpace }
    private var showDreaming: Bool { !health && dreaming.value != nil }

    /// The current hub and assistant together: either one can move a still-open memory view to another settings scope.
    private nonisolated struct DreamingScope: Hashable, Sendable {
        var hub: String?
        var assistant: Int
    }

    init(space: String? = nil) { _page = State(initialValue: AssistantMemoryModel(space: space)) }
    @State private var pendingDelete: AssistantMemoryEntry?
    @State private var debugOpen: AssistantMemoryEntry?

    var body: some View {
        List {
            if showDreaming {
                Section {
                    Toggle(isOn: Binding(
                        get: { dreaming.value ?? false },
                        set: { on in Task {
                            await dreaming.set(on)
                            if !dreamHistory.unavailable { await dreamHistory.load() }
                        } }
                    )) {
                        Label("Consolidate Preferences Into Memory", systemImage: Theme.Icon.memory)
                    }
                    .disabled(dreaming.saving)
                    .accessibilityIdentifier("assistant-memory-dreaming")
                } footer: {
                    Text("Off by default. Persona reviews what you wrote in your main chat and how you edited messages before sending them. You can review and undo recent changes here.")
                }
            }
            if showDreaming {
                MemoryDreamHistorySection(history: dreamHistory, refreshMemory: page.load)
            }
            if !page.entries.isEmpty {
                Section {
                    ForEach(page.entries) { entry in
                        NavigationLink {
                            AssistantMemoryDetail(initial: entry, page: page)
                        } label: {
                            row(entry)
                        }
                        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
                            Button { pendingDelete = entry } label: { Label("Delete", systemImage: Theme.Icon.delete).lineLimit(1) }
                                .tint(Theme.danger)
                        }
                    }
                } footer: {
                    Text(health ? String(localized: "What's noted in health chats is read only by health chats; Persona's other chats can't see it. Fix anything wrong right here, or tell it in a health chat.")
                                : String(localized: "Review what Persona remembers here or correct it in a chat."))
                }
            } else if showDreaming {
                if !page.loaded {
                    Section {
                        HStack {
                            Spacer()
                            ProgressView()
                            Spacer()
                        }
                    }
                } else if let error = page.error {
                    Section {
                        ContentUnavailableView("Couldn't Load Memory", systemImage: Theme.Icon.error, description: Text(error))
                    }
                } else {
                    Section {
                        ContentUnavailableView("No Memories Yet", systemImage: Theme.Icon.memory,
                                               description: Text("Persona keeps your preferences and the corrections you've made here."))
                    }
                }
            }
        }
        .themedPage()
        .overlay {
            if !showDreaming {
                if !page.loaded {
                    ProgressView()
                } else if let error = page.error, page.entries.isEmpty {
                    ContentUnavailableView("Couldn't Load Memory", systemImage: Theme.Icon.error, description: Text(error))
                } else if page.entries.isEmpty {
                    ContentUnavailableView("No Memories Yet", systemImage: Theme.Icon.memory,
                                           description: Text(health ? String(localized: "Goals, allergies, medications and more noted in health chats appear here.")
                                                                    : String(localized: "Persona keeps your preferences and the corrections you've made here.")))
                }
            }
        }
        .pageTitle(health ? String(localized: "Health Memory") : String(localized: "Memory [Assistant Profile View 7a6335]"))
        .accessibleConfirmationDialog("Delete This Memory?", isPresented: Binding(get: { pendingDelete != nil }, set: { if !$0 { pendingDelete = nil } }),
                                      titleVisibility: .visible, presenting: pendingDelete) { entry in
            Button("Delete", role: .destructive) { Task { await page.delete(entry.id) } }
        } message: { entry in
            Text("\(health ? String(localized: "Health Chats") : "Persona") will no longer remember “\(entry.title)”.")
        }
        .navigationDestination(item: $debugOpen) { AssistantMemoryDetail(initial: $0, page: page) }
        .task { await load() }
        .refreshable {
            await load()
            if !health { await dreamHistory.load() }
        }
        .tabActiveTask(id: DreamingScope(hub: model.hub?.group, assistant: model.assistantSwitches)) {
            if !health { await dreamHistory.observe() }
        }
        .onChange(of: DreamingScope(hub: model.hub?.group, assistant: model.assistantSwitches)) {
            dreamHistory.reset()
            Task {
                if health {
                    await page.restart()
                } else {
                    async let memory: Void = page.restart()
                    async let dreamingState: Void = dreaming.restart()
                    _ = await (memory, dreamingState)
                }
            }
        }
    }

    private func row(_ entry: AssistantMemoryEntry) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(entry.title).font(Theme.Font.heading).lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                AssistantMemoryTag(title: AssistantMemoryEntry.categoryTitle(entry.type ?? ""), color: entry.typeColor)
            }
            if let detail = entry.description {
                Text(detail).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(2)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    private func load() async {
        if health {
            await page.load()
        } else {
            async let memory: Void = page.load()
            async let dreamingState: Void = dreaming.load()
            _ = await (memory, dreamingState)
        }
        #if DEBUG
        if ["memoryFile", "memoryEdit"].contains(UserDefaults.standard.string(forKey: "openAssistantPage")), debugOpen == nil {
            debugOpen = page.entries.first
        }
        #endif
    }
}

struct AssistantMemoryTag: View {
    var title: String
    var color: Color

    var body: some View {
        ThemedHueTag(title: title, color: color)
    }
}

struct AssistantMemoryDetail: View {
    @Environment(\.dismiss) private var dismiss
    let initial: AssistantMemoryEntry
    let page: AssistantMemoryModel
    @State private var editingEntry: AssistantMemoryEntry?
    @State private var confirmingDelete = false
    @State private var deleting = false

    private var entry: AssistantMemoryEntry { page.entries.first { $0.id == initial.id } ?? initial }
    private var health: Bool { page.space == Session.healthSpace }

    var body: some View {
        let entry = entry
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                VStack(alignment: .leading, spacing: Theme.Space.sm) {
                    HStack(spacing: Theme.Space.s) {
                        AssistantMemoryTag(title: AssistantMemoryEntry.categoryTitle(entry.type ?? ""), color: entry.typeColor)
                        if let at = entry.file.updatedAt {
                            Text("Updated \(WhenText.text(of: at))").font(Theme.Font.label).foregroundStyle(.secondary)
                        }
                    }
                    if let description = entry.description {
                        Text(description).font(Theme.Font.secondary).foregroundStyle(.secondary)
                    }
                    Text(entry.body.isEmpty ? String(localized: "(Empty)") : entry.body)
                        .font(Theme.Font.body)
                        .textSelection(.enabled)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Theme.Space.l)
                .surface(in: .rect(cornerRadius: Theme.Radius.card))
                if entry.file.card?.revision == nil {
                    Text("Editing isn't available for this memory.").font(Theme.Font.secondary).foregroundStyle(.secondary)
                }
                Button(role: .destructive) { confirmingDelete = true } label: {
                    Label("Delete", systemImage: Theme.Icon.delete).lineLimit(1)
                        .tapTargetHeight()
                }
                .disabled(deleting)
                .accessibilityIdentifier("memory.delete")
            }
            .padding(Theme.Space.xl)
        }
        .themedPage()
        .pageTitle(entry.title)
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            if entry.file.card?.revision != nil {
                ToolbarItem(placement: .primaryAction) { Button("Edit [Message Menu 051836]") { editingEntry = entry }.disabled(deleting) }
            }
        }
        .accessibleConfirmationDialog("Delete This Memory?", isPresented: $confirmingDelete, titleVisibility: .visible) {
            Button("Delete", role: .destructive) { Task { await delete() } }
        } message: {
            Text("\(health ? String(localized: "Health Chats") : "Persona") will no longer remember “\(entry.title)”.")
        }
        .sheet(item: $editingEntry, onDismiss: { Task { await page.load() } }) { entry in
            if let revision = entry.file.card?.revision {
                AssistantMemoryEditor(entry: entry, revision: revision) { edit in await page.edit(entry, edit) }
            }
        }
        #if DEBUG
        .onAppear {
            if UserDefaults.standard.string(forKey: "openAssistantPage") == "memoryEdit", entry.file.card?.revision != nil { editingEntry = entry }
        }
        #endif
    }

    private func delete() async {
        guard !deleting else { return }
        deleting = true
        if await page.delete(entry.id) { dismiss() }
        deleting = false
    }
}

struct AssistantMemoryEditor: View {
    @Environment(\.dismiss) private var dismiss
    let entry: AssistantMemoryEntry
    let revision: String
    let save: (APIClient.MemoryEdit) async -> Bool
    @State private var title: String
    @State private var category: String
    @State private var text: String
    @State private var saving = false

    init(entry: AssistantMemoryEntry, revision: String, save: @escaping (APIClient.MemoryEdit) async -> Bool) {
        self.entry = entry
        self.revision = revision
        self.save = save
        _title = State(initialValue: entry.title)
        _category = State(initialValue: entry.type ?? "")
        _text = State(initialValue: entry.body)
    }

    var body: some View {
        let cleanTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let edit = APIClient.MemoryEdit(revision: revision, title: cleanTitle == entry.title ? nil : cleanTitle,
                                        category: category == (entry.type ?? "") ? nil : category,
                                        body: text == entry.body ? nil : text)
        let changed = edit.title != nil || edit.category != nil || edit.body != nil
        let categories = AssistantMemoryEntry.categories
        let originalCategory = entry.type ?? ""
        NavigationStack {
            Form {
                Section {
                    TextField("Title", text: $title)
                    Picker("Category", selection: $category) {
                        if !categories.contains(originalCategory) {
                            Text(AssistantMemoryEntry.categoryTitle(originalCategory)).tag(originalCategory)
                        }
                        ForEach(categories, id: \.self) { Text(AssistantMemoryEntry.categoryTitle($0)).tag($0) }
                    }
                }
                .disabled(entry.file.card?.editMetadata != true)
                Section("Content") {
                    TextEditor(text: $text)
                        .font(Theme.Font.body)
                        .scaledFrame(minHeight: Theme.Size.box120)
                        .accessibilityLabel(Text("Content"))
                }
            }
            .disabled(saving)
            .themedPage()
            .navigationTitle(String(localized: "Edit Memory"))
            .navigationBarTitleDisplayMode(.inline)
            .sheetCancel(unsaved: changed) { if !saving { dismiss() } }
            .toolbar {
                SheetConfirm(id: "memory-file-save", name: String(localized: "Save"), disabled: !changed || cleanTitle.isEmpty, busy: saving) {
                    Task {
                        guard !saving else { return }
                        saving = true
                        if await save(edit) { dismiss() }
                        saving = false
                    }
                }
            }
        }
        .interactiveDismissDisabled(saving)
    }
}

// MARK: - About Me

/// What the assistant is told about the user; saved when leaving the page (or with Save).
struct AssistantNotesView: View {
    @Environment(AppModel.self) private var model
    @State private var text = ""
    @State private var original: String?
    @State private var notesAPI: APIClient?
    @State private var saving = false
    @FocusState private var focused: Bool

    private var changed: Bool { original != nil && text != original }

    var body: some View {
        Form {
            Section {
                TextEditor(text: $text)
                    .font(Theme.Font.body)
                    .scaledFrame(minHeight: Theme.Size.box380)
                    .focused($focused)
                    .listRowInsets(EdgeInsets(top: 8, leading: 12, bottom: 8, trailing: 12))
            } footer: {
                Text("This is added to the end of Persona's instructions and applies to new chats. You might note where your code lives, which skills you use, which machines or folders to leave alone, and how you like to get updates.")
            }
            SettingsConversationNotesSection()
        }
        .themedPage()
        .pageTitle(String(localized: "About Me"))
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .confirmationAction) {
                Button { Task { await save() } } label: { if saving { ProgressView() } else { Text("Save") } }
                    .disabled(!changed || saving)
            }
        }
        .task {
            guard original == nil, let api = model.api?.currentAssistantSettings() else { return }
            if model.assistantConfig == nil { await model.refreshAssistant() }
            guard !Task.isCancelled, api.sameSettingsScope(as: model.api) else { return }
            text = model.assistantConfig?.notes ?? ""
            original = text
            notesAPI = api
        }
        .onDisappear { if changed { Task { await save() } } }
    }

    private func save() async {
        guard let api = notesAPI, api.sameSettingsScope(as: model.api), changed, !saving else { return }
        saving = true
        defer { saving = false }
        let value = text
        do {
            #if os(iOS)
            let saved = try await api.setAssistant(notes: value)
            await AssistantAboutMeRevision.record(saved.notes ?? value, group: api.group, assistant: api.managerID)
            #else
            _ = try await api.setAssistant(notes: value)
            #endif
            guard api.sameSettingsScope(as: model.api) else { return }
            original = value
            focused = false
            await model.refreshAssistant()
            Haptics.success()
            model.toast = Toast(String(localized: "Saved; applies to new chats"), style: .success)
        } catch {
            if api.sameSettingsScope(as: model.api) { model.show(error) }
        }
    }
}

/// A task on Scheduled Tasks' list: in the BeautifulUI style its capsule stands on the page (no list background or line);
/// otherwise the list's row.
private struct AssistantTaskRowLook: ViewModifier {
    func body(content: Content) -> some View {
        content.floatingCardListRow()
    }
}
