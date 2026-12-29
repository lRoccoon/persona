import PersonaWire
import SwiftUI

// A morning or evening routine's facts in its conversation (the `brief` item, #2320; docs/extensions/bots.md "Morning and
// evening briefings"): what waits for the user, the last hours, what is to be verified, the questions that can wait and
// what is in progress. The same sections, rows and totals as the web's card and the Lark card, in the digest look it
// shares with the Today card (the card audit's S16, `Digest.swift`); in compact width the done and failed rows fold into
// their totals behind a tap.

/// A routine's facts card.
struct BriefCard: View {
    var brief: BriefBody
    /// The hub group of the conversation it is in.
    var group: String = ""
    /// The conversation whose feed has it: what its buttons ask goes to that conversation's manager.
    var conversation: String = ""
    @Environment(\.horizontalSizeClass) private var widthClass
    /// Compact width: the done and failed rows show once this is on.
    @State private var pastOpen = false
    @Environment(\.chatPin) private var pin
    /// What the chat's pin knows the "Last N hours" line by (this view's, kept while it is drawn).
    @State private var pastKey = "brief-past-" + UUID().uuidString
    @Environment(\.pushInboxChat) private var pushChat

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            DigestHead(title: brief.title.isEmpty ? String(localized: "Briefing") : brief.title, at: brief.at)
                .padding(.bottom, Theme.Space.xs)
            waiting
            past
            DigestSection(title: String(localized: "To Verify"), count: "\(brief.accept.count)", empty: brief.accept.isEmpty,
                          identifier: "brief.accept") {
                ForEach(brief.accept, id: \.self) { row in
                    BriefAcceptRow(row: row, group: group).padding(.horizontal, Theme.Space.m)
                }
            }
            if !brief.later.isEmpty {
                DigestSection(title: String(localized: "Can Wait [Brief Card]"), count: "\(brief.laterTotal)", identifier: "brief.later") {
                    ForEach(brief.later, id: \.id) { row in
                        BriefLaterRow(row: row, group: group, conversation: conversation,
                                      chat: BriefBody.chat(for: row, waiting: false, group: group, pending: []))
                    }
                    DigestMore(n: brief.laterMore)
                }
            }
            if brief.progressTotal > 0 {
                DigestSection(title: String(localized: "In Progress [Brief Card]"), count: "\(brief.progressTotal)", identifier: "brief.progress") {
                    ForEach(brief.progress, id: \.id) { p in progressRow(p) }
                    DigestMore(n: brief.progressMore)
                }
            }
            if !brief.setup.isEmpty {
                BriefSetupSection(lines: brief.setup)
            }
        }
        .card(padding: Theme.Space.l)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("brief.card")
    }

    // MARK: Sections

    @ViewBuilder private var waiting: some View {
        if brief.waitingUnknown {
            DigestSection(title: StateName.needsYou.text, count: "?", identifier: "brief.waiting") {
                BriefNote(String(localized: "Cards waiting for you weren't read yet (Persona had just started). Look in Agents."))
                    .padding(.horizontal, Theme.Space.m)
            }
        } else {
            DigestSection(title: StateName.needsYou.text, count: "\(brief.waiting.count)", empty: brief.waiting.isEmpty,
                          identifier: "brief.waiting") {
                // Only a hub from before the rows' chat needs the pending cards looked through.
                let pending = brief.waiting.contains { $0.sessionID == nil } ? AppModel.shared.aggregatePendingInteractions : []
                ForEach(brief.waiting, id: \.id) { row in
                    let chat = BriefBody.chat(for: row, waiting: true, group: group, pending: pending)
                    DigestRow(mark: .dot(AgentState.needsYou.color), title: row.title, detail: briefMeta(row),
                              open: chat.map { key in { AppModel.shared.openInPage(key, push: conversationAgentPush(pushChat)) } },
                              identifier: "brief.waiting.\(row.id)")
                }
            }
        }
    }

    @ViewBuilder private var past: some View {
        let shown = brief.done.count + brief.failed.count
        let folds = widthClass == .compact && shown > 0
        let title = String(localized: "Last \(brief.hours) hours: \(brief.doneTotal) done · \(brief.failedTotal) not through")
        VStack(alignment: .leading, spacing: 0) {
            if folds {
                Button {
                    // In the chat the line stays where it is and the rows open under it (#3757).
                    toggleInPlace(pin, pastKey, animation: Theme.Motion.state, closing: pastOpen) { pastOpen.toggle() }
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        DigestSectionLine(title: title)
                        DisclosureChevron(open: pastOpen).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityValue(pastOpen ? String(localized: "Expanded") : String(localized: "Collapsed"))
                .accessibilityIdentifier("brief.past")
                .chatPinned(pastKey)
            } else {
                DigestSectionLine(title: title, empty: shown == 0)
            }
            if shown > 0, !folds || pastOpen {
                DigestRows {
                    ForEach(Array(brief.failed.enumerated()), id: \.offset) { n, f in
                        DigestRow(mark: .icon(Theme.Icon.errorFilled, Theme.danger), title: f.title, detail: DigestFailed.line(f),
                                  at: f.at, identifier: "brief.failed.\(n)")
                    }
                    ForEach(brief.done, id: \.id) { d in
                        DigestRow(mark: .icon(Theme.Icon.successFilled, Theme.positive), title: d.title, at: d.at,
                                  open: { TaskNavigationRouter.shared.openTask(d.id) }, identifier: "brief.done.\(d.id)")
                    }
                    DigestMore(n: brief.pastMore)
                }
            }
        }
        .padding(.top, Theme.Space.xs)
    }

    private func progressRow(_ p: BriefBody.Progress) -> some View {
        DigestRow(mark: .dot(AgentState.working.color), title: p.title, open: { TaskNavigationRouter.shared.openTask(p.id) },
                  identifier: "brief.progress.\(p.id)", below: {
            if let stage = TodoStage(hub: p.shownStage) {
                TodoStageBar(stage: stage).padding(.top, Theme.Space.xxs)
            } else if let stage = p.shownStage?.trimmingCharacters(in: .whitespacesAndNewlines), !stage.isEmpty {
                BriefNote(stage) // a stage this build doesn't know: the hub's word for it
            }
        }, action: { EmptyView() })
    }
}

// MARK: - Recommended setup

/// The week's recommended setup (#5085, #5804; docs/assistant/assistant.md "Recommended setup"): the hub's own counts
/// and words, drawn as they came. Open Settings is all a line does, and only where the app has its page: nothing is
/// turned on from here.
private struct BriefSetupSection: View {
    var lines: [BriefBody.Setup]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            DigestSectionLine(title: String(localized: "Recommended setup"))
            BriefNote(String(localized: "From Persona's own records of the last 7 days, unless a line names its own period. Nothing was changed: each of these stays as it is until you change it yourself."))
            ForEach(lines) { line in
                BriefSetupRow(line: line, open: action(line))
            }
        }
        .padding(.top, Theme.Space.xs)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("brief.setup")
    }

    /// Open Settings for a line whose mechanism is turned on at a page of this app; nil otherwise, and the line has
    /// no button.
    private func action(_ line: BriefBody.Setup) -> (() -> Void)? {
        guard let page = line.page else { return nil }
        return { BriefSetupPages.open(page) }
    }
}

/// One mechanism: the hub's whole line, and Open Settings when the app has its page.
private struct BriefSetupRow: View {
    var line: BriefBody.Setup
    var open: (() -> Void)?

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(line.text).font(Theme.Font.secondary)
            }
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            if let open {
                Button(action: open) { Text("Open Settings [Brief Setup]").lineLimit(1) }
                    .font(Theme.Font.captionStrong)
                    .themedButton()
                    .accessibilityIdentifier("brief.setup.open.\(line.id)")
            }
        }
        .padding(.vertical, Theme.Space.xs)
        // A container, so its Open Settings keeps its own identifier (`brief.setup.open.<id>`) under the row's.
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("brief.setup.\(line.id)")
    }
}

// MARK: - Parts

/// A line of small gray text: a note, a stage.
private struct BriefNote: View {
    var text: String
    init(_ text: String) { self.text = text }

    var body: some View {
        Text(text).font(Theme.Font.caption).foregroundStyle(.secondary)
    }
}

/// How long it waited, whether the bot nudged, who asked.
private func briefMeta(_ row: BriefBody.Row) -> String {
    let wait = Duration.seconds(max(row.waitedS, 60)).formatted(.units(allowed: [.days, .hours, .minutes], width: .narrow, maximumUnitCount: 2))
    var parts = [String(localized: "Waited \(wait)")]
    if row.nudged { parts.append(String(localized: "nudged")) }
    if let from = row.from?.trimmingCharacters(in: .whitespacesAndNewlines), !from.isEmpty { parts.append(from) }
    return parts.joined(separator: " · ")
}

/// Open: the to-do or the Agent's chat.
private struct BriefOpenButton: View {
    var title: String
    /// A finger's height (44 pt) for the buttons of a row that has the decision's ones beside it.
    var tall = false
    var open: () -> Void

    var body: some View {
        Button(action: open) { Text("Open").lineLimit(1).tapTargetHeightIf(tall) }
            .font(Theme.Font.captionStrong)
            .themedButton()
            .accessibilityLabel(String(localized: "Open: \(title)"))
    }
}

/// A to-do to verify: its title, verdict, what changed and the recommendation, then Open and its button (Accept, Got It or
/// Take Recommendation), which turns into what happened. In the Needs You tray it also has Later and Don't handle, as the
/// hub declares them (`CardActions`; else for a decision, or a review that needs the owner). Where the buttons do not
/// fit in one row, the secondary ones wrap in their own row and the main one has the line below them to itself
/// (docs/design/task-cards.md §3.4); there is no menu to hide them in.
struct BriefAcceptRow: View {
    var row: BriefBody.Row
    var group: String
    var open: (() -> Void)? = nil
    /// The to-do the row is about, where Later and Don't handle belong on it (the Needs You tray); nil in a brief card and
    /// on the board, which have no such buttons.
    var decision: TodoItem? = nil
    /// The live to-do associated with this row (when known), used to project `acceptance_recheck`.
    var verification: TodoItem? = nil
    /// The ask's card as the hub declares it (`TodoAsk.card`).
    var card: PendingCard? = nil
    /// False where a line right above already says the title (a Needs You row opened in place).
    var showsTitle = true
    private var actions: BriefActions { .shared }

    private var liveTodo: TodoItem? {
        verification ?? decision ?? TasksStore.shared.todos[row.id]
    }

    private var acceptanceRecheck: TaskSupervision.AcceptanceRecheck? {
        liveTodo?.supervision?.acceptanceRecheck
    }

    private var isRecheckWaiting: Bool {
        acceptanceRecheck != nil ||
            actions.isAwaitingRecheck(accepting: row.id, askedAt: row.askedAt, group: group,
                                      supervisionUpdatedAt: liveTodo?.supervision?.updatedAt)
    }

    private var passInlineError: String? {
        actions.inlineError(accepting: row.id, askedAt: row.askedAt, group: group)
    }

    var body: some View {
        if actions.outcome(accepting: row, group: group) != .completed {
            let lines = ToVerifyPresentation.displayLines(verdict: row.verdict, detail: row.detail)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                if showsTitle { Text(row.title).font(Theme.Font.secondaryMedium) }
                if let verdict = lines.verdict { Text(verdict).font(Theme.Font.caption) }
                if let detail = lines.detail { Text(detail).font(Theme.Font.caption).foregroundStyle(.secondary) }
                TodoCardLinks(links: row.links, legacy: row.evidenceLink)
                if let liveTodo, let liveAsk = liveTodo.ask,
                   ToVerifyPresentation.matchesBriefRound(rowAskedAt: row.askedAt, liveAskedAt: liveAsk.askedAt),
                   liveAsk.visualEvidence?.hasAny == true {
                    DecisionVisualEvidenceView(todo: liveTodo, ask: liveAsk, group: group)
                }
                if let option = row.recommend, !option.isEmpty {
                    Text("Recommended: \(option)").font(Theme.Font.caption).foregroundStyle(.secondary)
                }
                Text(briefMeta(row)).font(Theme.Font.caption).foregroundStyle(.secondary)
                if row.forBriefing { BriefHeldMark(id: row.id) }
                if isRecheckWaiting {
                    AcceptanceRecheckBanner(recheck: acceptanceRecheck, todoID: row.id)
                        .padding(.top, Theme.Space.xs)
                } else if let errorMessage = passInlineError {
                    InlineAcceptanceErrorBanner(message: errorMessage, todoID: row.id) {
                        actions.clearInlineError(accepting: row.id, askedAt: row.askedAt, group: group)
                    }
                    .padding(.top, Theme.Space.xs)
                }
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Theme.Space.s) {
                        secondaryActions
                        primaryAction
                    }
                    .fixedSize(horizontal: true, vertical: false)
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        FlowLayoutRow(spacing: Theme.Space.s) { secondaryActions }
                        primaryAction.frame(maxWidth: .infinity)
                    }
                }
                // wide: the row sits at the trailing edge, as it did (ViewThatFits takes the chosen row's own width)
                .frame(maxWidth: .infinity, alignment: .trailing)
                .padding(.top, Theme.Space.xs)
                RuleSuggestionLine(suggestion: row.suggestion, card: .todo(row.id, round: row.askedAt ?? ""), group: group)
            }
            .padding(.vertical, Theme.Space.xs)
        }
    }

    /// Later and Don't handle, while the ask still waits on the owner: as the hub declares them, else for a decision or a
    /// review that needs the owner (the web's `TaskDecision`, not a plain verify row).
    private var deferrable: (todo: TodoItem, actions: CardActions.Decision)? {
        guard let decision else { return nil }
        let outcome = actions.outcome(accepting: row, group: group)
        guard outcome == nil || outcome == .busy else { return nil }
        let offered = row.isDecision || decision.supervision?.state == "needs_user"
        return (decision, CardActions.decision(card, todo: decision, tray: true, offeredBefore: offered, options: false))
    }

    @ViewBuilder private var secondaryActions: some View {
        BriefOpenButton(title: row.title, tall: true) {
            if let open { open() } else { TaskNavigationRouter.shared.openTask(row.id) }
        }
        let outcome = actions.outcome(accepting: row, group: group)
        if row.isDecision, outcome == nil || outcome == .busy {
            Button {
                Task { await actions.completeDirectly(row, group: group) }
            } label: {
                Text("Complete Directly").lineLimit(1).buttonLabelHeight()
            }
            .font(Theme.Font.captionStrong)
            .themedButton()
            .disabled(row.askedAt?.isEmpty != false || outcome == .busy)
            .accessibilityLabel(String(localized: "Complete directly: \(row.title)"))
            .accessibilityIdentifier("brief.complete.\(row.id)")
        }
        if let deferrable {
            let todo = deferrable.todo, aside = deferrable.actions
            let busy = TasksStore.shared.busyDecisions.contains(todo.id)
            // Later only puts the row aside on this device: usable whenever nothing else is under way.
            if aside.later != nil {
                Button {
                    withAnimation(Theme.Motion.state) { TasksStore.shared.laterDecision(todo) }
                } label: {
                    Text("Later [Task Views 9d2ca2]").lineLimit(1).buttonLabelHeight()
                }
                .font(Theme.Font.captionStrong)
                .themedButton()
                .disabled(busy)
                .accessibilityLabel(String(localized: "Later: \(row.title)"))
                .accessibilityIdentifier("decision.later.\(row.id)")
            }
            if let dismiss = aside.dismiss {
                Button {
                    Task { await TasksStore.shared.dismissDecision(todo) }
                } label: {
                    Text("Do not handle [Task Draft]").lineLimit(1).buttonLabelHeight()
                }
                .font(Theme.Font.captionStrong)
                .themedButton()
                .disabled(busy || dismiss.disabled)
                .accessibilityLabel(String(localized: "Don't handle: \(row.title)"))
                .accessibilityIdentifier("decision.dismiss.\(row.id)")
            }
        }
    }

    @ViewBuilder private var primaryAction: some View {
        if let take = row.take { button(take) }
    }

    @ViewBuilder private func button(_ take: BriefBody.Row.Take) -> some View {
        switch actions.outcome(accepting: row, group: group) {
        case .completed?: EmptyView()
        case .taken(let took)?: BriefOutcomeText(text: Self.taken(took), id: row.id)
        case .alreadyHandled?: BriefOutcomeText(text: String(localized: "Already handled"), id: row.id)
        case .hubTooOld?: BriefOutcomeText(text: String(localized: "The hub is too old for this button"), id: row.id)
        case .marked?, .busy?, nil:
            let busy = actions.outcome(accepting: row, group: group) == .busy
            Button {
                Task { await actions.accept(row, group: group, inlineError: true, supervisionUpdatedAt: liveTodo?.supervision?.updatedAt) }
            } label: {
                Text(Self.label(take)).lineLimit(1).opacity(busy ? 0 : 1).buttonLabelHeight().frame(maxWidth: .infinity)
                    .overlay { if busy { ProgressView().controlSize(.small) } }
            }
            .font(Theme.Font.captionStrong)
            .themedButton(prominent: true)
            .disabled(row.askedAt?.isEmpty != false || busy || isRecheckWaiting)
            .accessibilityLabel(take == .recommendation ? String(localized: "Take the recommendation for \(row.title)") : String(localized: "Accept: \(row.title)"))
            .accessibilityIdentifier("brief.accept.\(row.id)")
        }
    }

    private static func label(_ take: BriefBody.Row.Take) -> String {
        switch take {
        case .accept: String(localized: "Accept")
        case .gotIt: String(localized: "Got It")
        case .recommendation: String(localized: "Take Recommendation")
        }
    }

    private static func taken(_ take: BriefBody.Row.Take) -> String {
        switch take {
        case .accept: String(localized: "Accepted")
        case .gotIt: String(localized: "Noted")
        case .recommendation: String(localized: "Recommendation taken")
        }
    }
}

/// A decision that can wait (#4930, #5803): nothing was pushed for it, it comes with the next briefing. Only a to-do's
/// own row carries it (`TodoAsk.row`); a briefing's rows never do.
struct BriefHeldMark: View {
    var id: String

    var body: some View {
        Label {
            Text("Comes with your next briefing").lineLimit(1)
        } icon: {
            ThemedIcon(Theme.Icon.today)
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .accessibilityIdentifier("brief.held.\(id)")
    }
}

/// A question an Agent left for the briefing: what it asks and how long it waited. A row whose chat the app knows opens
/// it, and Handled is the row's end control (×, as the trays' and the web's); without one, Handled is its button. What
/// Handled came to takes the time column's place.
private struct BriefLaterRow: View {
    var row: BriefBody.Row
    var group: String
    var conversation: String = ""
    var chat: SessionKey?
    @Environment(\.pushInboxChat) private var pushChat
    private var actions: BriefActions { .shared }

    var body: some View {
        let outcome = actions.outcome(marking: row, group: group)
        let said = Self.said(outcome)
        let label = String(localized: "Mark as handled: \(row.title)")
        if let chat {
            DigestRow(mark: .icon(Theme.Icon.question, .secondary), title: row.title, detail: briefMeta(row), state: said,
                      open: { AppModel.shared.openInPage(chat, push: conversationAgentPush(pushChat)) },
                      remove: said == nil ? DigestRemove(label: label, busy: outcome == .busy, identifier: "brief.later.\(row.id)", run: mark) : nil,
                      identifier: "brief.later.row.\(row.id)")
        } else {
            DigestRow(mark: .icon(Theme.Icon.question, .secondary), title: row.title, detail: briefMeta(row),
                      identifier: "brief.later.row.\(row.id)") {
                if let said {
                    BriefOutcomeText(text: said, id: row.id)
                } else {
                    let busy = outcome == .busy
                    Button(action: mark) {
                        Text("Handled").lineLimit(1).opacity(busy ? 0 : 1)
                            .overlay { if busy { ProgressView().controlSize(.small) } }
                    }
                    .font(Theme.Font.captionStrong)
                    .themedButton()
                    .disabled(busy)
                    .accessibilityLabel(label)
                    .accessibilityIdentifier("brief.later.\(row.id)")
                }
            }
        }
    }

    private func mark() {
        Task { await actions.markHandled(row, group: group, conversation: conversation) }
    }

    /// What Handled came to; nil while it can still be pressed.
    private static func said(_ outcome: BriefActions.Outcome?) -> String? {
        switch outcome {
        case .marked?: String(localized: "Marked as handled")
        case .alreadyHandled?: String(localized: "Already handled")
        case .hubTooOld?: String(localized: "The hub is too old for this button")
        case .completed?, .taken?, .busy?, nil: nil
        }
    }
}

/// What a button came to, in its place.
private struct BriefOutcomeText: View {
    var text: String
    var id: String

    var body: some View {
        Text(text)
            .font(Theme.Font.captionMedium)
            .foregroundStyle(.secondary)
            .lineLimit(1)
            .accessibilityIdentifier("brief.outcome.\(id)")
    }
}

private extension View {
    @ViewBuilder func tapTargetHeightIf(_ tall: Bool) -> some View {
        if tall { buttonLabelHeight() } else { self }
    }
}

extension View {
    /// A label tall enough that the glass button around it (about 14 pt of its own padding) is a finger's height
    /// (also the decision row's Later and Don't handle, DecisionRow.swift).
    func buttonLabelHeight() -> some View {
        scaledFrame(minHeight: Theme.Size.tapTarget - 14).frame(minHeight: Theme.Size.tapTarget - 14)
    }
}
