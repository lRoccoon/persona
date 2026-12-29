import BeautifulUI
import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// What a work line folds: tool calls, thoughts, system notices and the agent's words before its last ones.
nonisolated indirect enum WorkItem: Identifiable, Equatable, Sendable {
    case step(ToolStep)
    case text(Item)

    var isPlanResult: Bool {
        if case .step(.planResult) = self { return true }
        return false
    }

    var id: String {
        switch self {
        case .step(let s): s.id
        case .text(let i): "t-" + i.id
        }
    }
}

/// One step of an open work line, a line of the chat list itself. The steps read as one card under their header:
/// each draws its slice of it (`WorkCardSlice`), with a hairline between steps, instead of a tile per step.
struct WorkStepView: View, Equatable {
    nonisolated let item: WorkItem
    nonisolated let first: Bool
    nonisolated let plan: ChatPlan?
    @Environment(\.dynamicTypeSize) private var typeSize

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.item == rhs.item && lhs.first == rhs.first && lhs.plan == rhs.plan
    }

    @MainActor
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("WorkStepView")
        #endif
        Group {
            switch item {
            case .step(.call(let c)) where c.id.hasPrefix(ChildSessions.callPrefix):
                if let childKey = ChildSessionLines.childKey(of: c) {
                    ChildSessionCard(key: childKey)
                }
            case .step(.call(let c)) where SubagentCard.isAgent(c):
                SubagentCard(call: c)
            case .step(.call(let c)) where WorkflowCallCard.isWorkflow(c):
                // Its run's card (#3436): the card reads the run itself, this view is not drawn again by pushes.
                WorkflowCallCard(call: c)
            case .step(.call(let c)):
                ToolCallRow(call: c, autoExpand: false, grouped: true, headerID: plan == nil ? "chat.tool-call" : "chat.plan-card", plan: plan)
            case .step(.thought(let t)) where t.task != nil && t.wake != true:
                TaskNoteRow(item: t, grouped: true) // a Monitor event between two commands: one line like theirs
            case .step(.thought(let t)) where t.kind != .notice && StyleSpec.current.components == .beautiful:
                ThinkingRow(item: t, compact: true) // a row like the tools', with their insets
            case .step(.thought(let t)):
                Group { if t.kind == .notice { NoticeRow(item: t) } else { ThinkingRow(item: t, compact: !WorkCardSlice.timeline) } }
                    .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                    .padding(.trailing, WorkCardSlice.inset)
                    .padding(.vertical, WorkCardSlice.timeline ? Theme.Space.s : Theme.Space.m)
            case .step(.planResult):
                EmptyView()
            case .step(.folded(let f)):
                FoldedWorkRow(fold: f)
                    .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                    .padding(.trailing, WorkCardSlice.inset)
                    .padding(.vertical, WorkCardSlice.timeline ? Theme.Space.s : Theme.Space.m)
            case .text(let i):
                // The agent's words between its steps: on the timeline in the quieter type, so they read as part of
                // the process and not as its answer.
                AssistantText(item: i, quiet: WorkCardSlice.timeline)
                    .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                    .padding(.trailing, WorkCardSlice.inset)
                    .padding(.vertical, WorkCardSlice.timeline ? Theme.Space.s : Theme.Space.m)
            }
        }
        .workStepSlice(WorkStepSlice(first: first))
    }
}

/// The card slice around one step of an open work line: only the first step rounds the top, and each later step draws
/// the hairline in the gap above it. Ordinary steps and a role's dispatch trace row share it so the expanded card has no
/// surface gap between them.
nonisolated struct WorkStepSlice: Equatable, Sendable {
    var first: Bool
    var top: Bool { first }
    var bottom: Bool { false }
    var separator: Bool { !first }
}

extension View {
    /// Draws `slice`'s card edges with the same timeline/AppStyle decision as `WorkCardSlice`.
    func workStepSlice(_ slice: WorkStepSlice) -> some View {
        frame(maxWidth: .infinity, alignment: .leading)
            .background { WorkCardSlice(top: slice.top, bottom: slice.bottom) }
            .overlay(alignment: .top) { if slice.separator { WorkCardSlice.separator } }
    }
}

/// A slice of an open work line's card (in the BeautifulUI style its card: the style's card color, a 1 pt ring). The steps are lines of their own in the lazy chat list (a turn can hold hundreds; one view holding them
/// all stalled the page), so each draws its part: rounded on top for the first, at the bottom for the Collapse foot,
/// reaching halfway into the list's gaps to meet its neighbours.
struct WorkCardSlice: View {
    var top: Bool
    var bottom: Bool
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(\.chatLayout) private var layout
    private var bridge: CGFloat { layout.workBridge }
    static let radius = Theme.Radius.card
    /// Side padding inside a card. The timeline's icon column uses `iconLeading` instead.
    static let inset: CGFloat = Theme.Space.m
    /// Where the timeline's icons start. Flush with the assistant reply bubble, which begins at the list's content
    /// margin. A card keeps `inset` inside its ring, so that style does not move.
    static var iconLeading: CGFloat { timeline ? Theme.Space.flush : inset }
    /// The card's text column, unchanged: inset + icon + 10. The hairline between card steps starts there.
    /// The separator only draws for cards, so it reads this directly instead of a text size.
    static let cardTextColumn: CGFloat = 46
    /// The icon's width at this text size, the same scale `scaledFrame` gives the step icons.
    static func iconWidth(_ typeSize: DynamicTypeSize) -> CGFloat { Theme.Size.icon * Theme.sizeScale(typeSize) }
    /// Where a tool row's words start. On the timeline that is the scaled icon plus the header's gap, so the title,
    /// the opened detail and Collapse share one edge. A card keeps `cardTextColumn`.
    static func textColumn(_ typeSize: DynamicTypeSize) -> CGFloat {
        timeline ? iconLeading + iconWidth(typeSize) + Theme.Space.m : cardTextColumn
    }
    /// The rail's x, through the middle of the tools' icons.
    static func railX(_ typeSize: DynamicTypeSize) -> CGFloat { iconLeading + iconWidth(typeSize) / 2 }

    static var timeline: Bool { StyleSpec.current.workList == .timeline }
    /// Where a step's own content starts: the card's inset, or (timeline) right of the rail, where the tools' words are.
    static func contentLeading(_ typeSize: DynamicTypeSize) -> CGFloat { timeline ? textColumn(typeSize) : inset }

    var body: some View {
        if Self.timeline { rail } else { card }
    }

    /// Liquid Glass: no card, a thin line down the left through the steps, reaching into the gaps to meet its neighbours;
    /// it starts at the first step and stops in the middle of the Collapse foot.
    private var rail: some View {
        GeometryReader { g in
            Rectangle()
                .fill(Color(uiColor: .separator))
                .frame(width: Theme.Size.lineMedium, height: bottom ? g.size.height / 2 + (top ? 0 : bridge) : g.size.height + (top ? 0 : bridge) + bridge)
                .offset(x: Self.railX(typeSize) - Theme.Size.lineMedium / 2, y: top ? Theme.Space.m : -bridge)
        }
        .allowsHitTesting(false)
    }

    private var card: some View {
        let r = Self.radius
        let fill = UnevenRoundedRectangle(topLeadingRadius: top ? r : 0, bottomLeadingRadius: bottom ? r : 0,
                                          bottomTrailingRadius: bottom ? r : 0, topTrailingRadius: top ? r : 0,
                                          style: .continuous).fill(Self.beautiful ? Theme.card : Theme.Fill.well)
        return StrokeShapeView(shape: WorkCardEdges(top: top, bottom: bottom, radius: r),
                        style: Theme.cardStroke, strokeStyle: StrokeStyle(lineWidth: Self.beautiful ? Theme.Size.line : 0.5),
                        isAntialiased: true, background: fill)
            .padding(.top, top ? 0 : -bridge)
            .padding(.bottom, bottom ? 0 : -bridge)
    }

    /// BeautifulUI's card (the style's card color, a 1 pt ring); Persona' own is the gray well with a hairline.
    private static var beautiful: Bool { StyleSpec.current.components == .beautiful }

    /// The hairline between two steps, in the gap above a row, from the words' column (none on the timeline: the rail
    /// joins the steps).
    @ViewBuilder static var separator: some View {
        if !timeline { StepSeparator() }
    }

    private struct StepSeparator: View {
        @Environment(\.chatLayout) private var layout

        var body: some View {
            Rectangle().fill(WorkCardSlice.beautiful ? Theme.cardStroke : Color(uiColor: .separator))
                .frame(height: WorkCardSlice.beautiful ? Theme.Size.line : Theme.Size.hairline)
                .padding(.leading, WorkCardSlice.cardTextColumn)
                .offset(y: -layout.workBridge)
                .allowsHitTesting(false)
        }
    }
}

/// The foot of an open work card: in the BeautifulUI style the files this work changed as its diff chips (a tap opens
/// the file, like the diff's header), the first six and "+N files" for the rest; then Collapse N steps.
struct WorkEndView: View, Equatable {
    @Environment(\.openFile) private var openFile
    @Environment(\.chatPin) private var pin
    @Environment(\.dynamicTypeSize) private var typeSize
    nonisolated let count: Int
    nonisolated let files: [ChangedFile]
    /// What the chat's pin knows the chips by: "+N files" opens the rest under them, the chips staying where they are (#3757).
    nonisolated let pinKey: String
    var collapse: () -> Void
    @State private var all = false

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool { lhs.count == rhs.count && lhs.files == rhs.files }

    private static let shown = 6

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if !files.isEmpty {
                let list = all ? files : Array(files.prefix(Self.shown))
                FileDiffChips(list.map { FileDiff(file: ($0.path as NSString).lastPathComponent, additions: $0.adds, deletions: $0.dels) },
                              moreLabel: files.count > list.count ? String(localized: "+\(files.count - list.count) files") : nil,
                              onMore: { toggleInPlace(pin, pinKey, animation: Theme.Motion.standard) { all = true } },
                              onSelect: openFile.map { open in { diff in
                                  if let f = files.first(where: { ($0.path as NSString).lastPathComponent == diff.file }) { open(f.path) }
                              } })
                    .padding(.horizontal, WorkCardSlice.inset)
                    .padding(.top, Theme.Space.m)
                    .accessibilityIdentifier("work-files")
                    .chatPinned(pinKey)
            }
            Button(action: collapse) {
                HStack(spacing: Theme.Space.sm) {
                    ThemedIcon(Theme.Icon.collapse).font(Theme.Font.labelStrong)
                    Text("Collapse \(count) steps [Chat View 608bfc]").lineLimit(1).fixedSize()
                }
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .padding(.leading, WorkCardSlice.contentLeading(typeSize))
                .padding(.trailing, WorkCardSlice.inset)
                .padding(.vertical, Theme.Space.m)
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Collapse steps")
            .accessibilityIdentifier("work-fold-bottom")
        }
        .background { WorkCardSlice(top: false, bottom: true) }
        .overlay(alignment: .top) { WorkCardSlice.separator }
    }
}

/// The card's outline for one slice: the sides, and the rounded top or bottom where the card starts or ends.
private nonisolated struct WorkCardEdges: Shape {
    var top: Bool
    var bottom: Bool
    var radius: CGFloat

    func path(in rect: CGRect) -> Path {
        var p = Path()
        let r = min(radius, rect.height / 2, rect.width / 2)
        // Left side, bottom to top, then across the top and down the right side.
        p.move(to: CGPoint(x: rect.minX, y: bottom ? rect.maxY - r : rect.maxY))
        if top {
            p.addLine(to: CGPoint(x: rect.minX, y: rect.minY + r))
            p.addArc(tangent1End: CGPoint(x: rect.minX, y: rect.minY), tangent2End: CGPoint(x: rect.minX + r, y: rect.minY), radius: r)
            p.addLine(to: CGPoint(x: rect.maxX - r, y: rect.minY))
            p.addArc(tangent1End: CGPoint(x: rect.maxX, y: rect.minY), tangent2End: CGPoint(x: rect.maxX, y: rect.minY + r), radius: r)
        } else {
            p.addLine(to: CGPoint(x: rect.minX, y: rect.minY))
            p.move(to: CGPoint(x: rect.maxX, y: rect.minY))
        }
        p.addLine(to: CGPoint(x: rect.maxX, y: bottom ? rect.maxY - r : rect.maxY))
        if bottom {
            p.addArc(tangent1End: CGPoint(x: rect.maxX, y: rect.maxY), tangent2End: CGPoint(x: rect.maxX - r, y: rect.maxY), radius: r)
            p.addLine(to: CGPoint(x: rect.minX + r, y: rect.maxY))
            p.addArc(tangent1End: CGPoint(x: rect.minX, y: rect.maxY), tangent2End: CGPoint(x: rect.minX, y: rect.maxY - r), radius: r)
        }
        return p
    }
}

/// The quiet line under a message: what the agent did for it, as BeautifulUI's tool run header. Finished:
/// "⌄ 3 tool calls, 2 messages · 1 min 20 s"; running: a spinner and "Working 39s · 2 tool calls" (ticking, shimmering)
/// with the terminal at the end. Tap to list every step right here (tools, thoughts, notices, earlier replies); tap
/// the same line again to fold.
nonisolated struct WorkSummary: Equatable {
    let full: [String]
    let short: [String]
    let steps: Int

    init(_ items: [WorkItem], minimal: Bool = false) {
        var calls = 0, thoughts = 0, notices = 0, texts = 0
        for item in items {
            switch item {
            case .step(.call): calls += 1
            case .step(.planResult): break
            case .step(.folded(let f)): // work the page left out counts as what it stands for
                calls += f.fold?.tools ?? 0
                thoughts += f.fold?.thoughts ?? 0
            case .step(.thought(let thought)):
                if thought.kind == .notice {
                    if thought.wake == true { calls += 1 } else { notices += 1 }
                } else { thoughts += 1 }
            case .text: texts += 1
            }
        }
        steps = calls + thoughts + notices + texts
        if minimal {
            full = []
            short = []
            return
        }
        var full: [String] = []
        var short: [String] = []
        if StyleSpec.current.components == .beautiful {
            // BeautifulUI's header words: "5 tool calls, 2 messages".
            if calls > 0 { full.append(String(localized: "\(calls) tool calls")); short.append(String(localized: "\(calls) tool calls")) }
            if thoughts > 0 { full.append(String(localized: "\(thoughts) thoughts")) }
            if texts > 0 { full.append(String(localized: "\(texts) messages")) }
            if full.isEmpty && notices > 0 { full.append(String(localized: "\(notices) background notices")) }
            if short.isEmpty && notices > 0 { short.append(String(localized: "\(notices) background notices")) }
        } else {
            if calls > 0 { full.append(String(localized: "Tools \(calls)")); short.append(String(localized: "Tools \(calls)")) }
            if thoughts > 0 { full.append(String(localized: "Thinking \(thoughts)")) }
            if texts > 0 { full.append(String(localized: "Replies \(texts)")) }
            if full.isEmpty && notices > 0 { full.append(String(localized: "Background \(notices) [Chat View 999fb8]")) }
            if short.isEmpty && notices > 0 { short.append(String(localized: "Background \(notices) [Chat View 999fb8]")) }
        }
        self.full = full
        self.short = short
    }
}

struct WorkLine: View, Equatable {
    /// The closures are the line's own (keyed by its id): a hub push re-evaluating the page leaves unchanged lines alone.
    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.isEmpty == b.isEmpty && a.counts == b.counts && a.live == b.live && a.accepting == b.accepting && a.start == b.start && a.end == b.end
            && a.open == b.open && (a.openTerminal == nil) == (b.openTerminal == nil) && a.agents == b.agents && a.doing == b.doing
            && a.compaction == b.compaction && a.retryLabel == b.retryLabel && a.minimal == b.minimal
            && a.hasRecords == b.hasRecords
    }

    private let hasRecords: Bool
    private let isEmpty: Bool
    private let counts: WorkSummary
    let live: Bool
    let accepting: Bool
    let start: Date?
    let end: Date?
    let open: Bool
    let minimal: Bool
    /// The subagents the running line waits on: what it says instead of its counts.
    let agents: AgentsWorking?
    /// Otherwise, while it runs, the step it names instead of its counts (#2987); drawn as `shown`, which follows it at
    /// most about twice a second.
    private let doing: WorkNow?
    private let retryLabel: String?
    /// Persona's plugin says the main loop is compacting: the running line says so for as long as the same push lasts.
    private let compaction: SessionLiveCompactionPresentation?
    @State private var shown: WorkNow?
    @State private var shownAt = Date.distantPast
    let openTerminal: (() -> Void)?
    let toggle: () -> Void

    init(items: [WorkItem], live: Bool, start: Date?, end: Date?, open: Bool, agents: AgentsWorking? = nil,
         compaction: SessionLiveCompactionPresentation? = nil, retryLabel: String? = nil,
         accepting: Bool = false, minimal: Bool = false, hasRecords: Bool = false,
         openTerminal: (() -> Void)?, toggle: @escaping () -> Void) {
        self.hasRecords = hasRecords
        isEmpty = items.isEmpty && !hasRecords
        let compact = minimal || (items.isEmpty && hasRecords && !live)
        counts = WorkSummary(items, minimal: compact)
        self.live = live
        self.accepting = accepting
        self.start = compact ? nil : start
        self.end = compact ? nil : end
        self.open = open
        self.minimal = compact
        self.agents = live && !compact ? agents : nil
        self.retryLabel = retryLabel
        self.compaction = live && !compact ? compaction : nil
        doing = live && !compact && self.agents == nil ? WorkNow.of(items) : nil
        _shown = State(initialValue: doing)
        self.openTerminal = openTerminal
        self.toggle = toggle
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("WorkLine")
        #endif
        Group { if minimal { compact } else if StyleSpec.current.components == .beautiful { beautiful } else { plain } }
            .task(id: doing) { await follow(doing) }
    }

    var compactSummary: String {
        if let retryLabel {
            retryLabel
        } else if live && counts.steps > 0 {
            String(localized: "Working · \(counts.steps) steps")
        } else if live {
            accepting ? String(localized: "Processing…") : String(localized: "Working…")
        } else if hasRecords && counts.steps == 0 {
            String(localized: "Work Steps")
        } else {
            String(localized: "Completed \(max(1, counts.steps)) steps")
        }
    }

    private var compact: some View {
        let summary = compactSummary
        return Group {
            if live && isEmpty {
                TypingIndicator(text: summary, compact: true)
                    .tapTargetHeight(alignment: .leading)
                    .accessibilityIdentifier("assistant-reply-progress")
            } else {
                Button(action: toggle) {
                    HStack(spacing: Theme.Space.sm) {
                        if live {
                            TypingIndicator(text: summary, compact: true)
                        } else {
                            Text(summary).lineLimit(1)
                        }
                        DisclosureChevron(open: open).font(Theme.Font.labelStrong)
                    }
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .frame(minWidth: Theme.Size.tapTarget, alignment: .leading)
                    .tapTargetHeight(alignment: .leading)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(isEmpty)
                .accessibilityLabel(open ? String(localized: "Collapse steps") : String(localized: "Expand steps"))
                .accessibilityValue(summary)
                .accessibilityIdentifier("work-head")
            }
        }
        .minimumScaleFactor(retryLabel == nil ? 1 : 0.5)
        // Borrow from the stack's spacing on both sides while preserving the full button frame.
        .padding(.vertical, -Theme.Space.sm)
    }

    /// Lets `next` through once half a second has passed since the last step shown (`WorkNow.hold`); a newer step in
    /// the meantime replaces this wait (`task(id:)`), so a run of quick calls shows the newest, not each name in turn.
    private func follow(_ next: WorkNow?) async {
        guard next != shown else { return }
        let wait = WorkNow.hold(next, shown: shown, shownAt: shownAt, now: .now)
        if wait > 0 {
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled else { return }
        }
        shown = next
        shownAt = .now
    }

    /// The step the line names now, when it names one (`doing` is already nil on a finished line and under subagents).
    private var step: WorkNow? { WorkNow.named(doing: doing, shown: shown) }

    /// BeautifulUI's tool run header: ⌄, the counts and the time; working, a spinner and a shimmer.
    private var beautiful: some View {
        HStack(spacing: Theme.Space.m) {
            Button(action: toggle) {
                ToolRunTitle(isOpen: open, isRunning: live) {
                    // Whole words, never cut: the full summary, or a shorter one when the row is narrow.
                    if live && !accepting {
                        VisibleTimelineView(interval: 1) { now in summary(now: now) }
                    } else {
                        summary(now: end ?? .now)
                    }
                }
                .opacity(isEmpty && !live ? 0.6 : 1)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .disabled(isEmpty)
            .accessibilityLabel(open ? String(localized: "Collapse steps") : String(localized: "Expand steps"))
            .accessibilityValue(label(now: end ?? .now, short: false))
            .accessibilityIdentifier("work-head")
            Spacer(minLength: 0)
            if let openTerminal {
                Button(action: openTerminal) { ThemedIcon(Theme.Icon.terminal).font(Theme.Font.caption).foregroundStyle(.secondary) }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Open terminal")
            }
        }
    }

    /// Persona' own: the counts and the time in secondary words, the chevron after them.
    private var plain: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(spacing: Theme.Space.m) {
                Button(action: toggle) {
                    HStack(spacing: Theme.Space.sm) {
                        // Working: the state's amber spinner, the words stay secondary (the dot says the state).
                        if live { ProgressView().controlSize(.mini).tint(Theme.busy) }
                        // Whole words, never cut: the full summary, or a shorter one when the row is narrow.
                        if live && !accepting {
                            VisibleTimelineView(interval: 1) { now in summary(now: now) }
                        } else {
                            summary(now: end ?? .now)
                        }
                        if !isEmpty {
                            DisclosureChevron(open: open)
                                .font(Theme.Font.labelStrong)
                        }
                    }
                    .font(Theme.Font.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(isEmpty)
                .accessibilityLabel(open ? String(localized: "Collapse steps") : String(localized: "Expand steps"))
                .accessibilityValue(label(now: end ?? .now, short: false))
                .accessibilityIdentifier("work-head")
                Spacer(minLength: 0)
                if let openTerminal {
                    Button(action: openTerminal) { ThemedIcon(Theme.Icon.terminal).font(Theme.Font.caption).foregroundStyle(.secondary) }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Open terminal")
                }
            }
        }
    }

    @ViewBuilder private func summary(now: Date) -> some View {
        if let retryLabel {
            Text(retryLabel).buttonLabelLine(minimumScale: 0.5)
        } else if let compaction {
            compactionSummary(compaction)
        } else if let step {
            stepSummary(step, now: now)
        } else {
            counted(now: now)
        }
    }

    /// The same words as the web for this push, with the elapsed time the node sent.
    private func compactionSummary(_ compaction: SessionLiveCompactionPresentation) -> some View {
        HStack(spacing: Theme.Space.flush) {
            Text(Self.compactionWords).truncationMode(.tail)
            let took = compaction.compactDuration
            if !took.isEmpty {
                Text(took).fixedSize()
            }
        }
        .lineLimit(1)
        .accessibilityElement(children: .combine)
    }

    /// One line: the step's words give way (a path or a command in the middle, a sentence at the end), "+2" and the
    /// time stay whole.
    @ViewBuilder private func stepSummary(_ step: WorkNow, now: Date) -> some View {
        let took = Self.duration(from: start, to: now)
        HStack(spacing: Theme.Space.flush) {
            Text(step.text).truncationMode(step.tail ? .tail : .middle)
            Text(step.trailer(took: took)).fixedSize()
        }
        .lineLimit(1)
        .accessibilityElement(children: .combine)
    }

    private func counted(now: Date) -> some View {
        FirstFitting { // ViewThatFits measured both at every width of a window resize (#1337)
            Text(label(now: now, short: false)).fixedSize()
            Text(label(now: now, short: true)).fixedSize()
        }
        .firstFittingText(label(now: now, short: false))
    }

    private func label(now: Date, short: Bool) -> String {
        if let retryLabel { return retryLabel }
        if accepting { return String(localized: "Processing…") }
        if let compaction {
            let took = compaction.compactDuration
            let words = Self.compactionWords
            return took.isEmpty ? words : "\(words) · \(took)"
        }
        // The step in full: the line may have cut it.
        if let step { return step.text + step.trailer(took: Self.duration(from: start, to: now)) }
        let parts = agents.map { [SubagentGridText.working(count: $0.count, doing: $0.doing, short: short)] } ?? (short ? counts.short : counts.full)
        let took = Self.duration(from: start, to: now)
        guard StyleSpec.current.components == .beautiful else {
            // Persona' own: "Tool 3 · Thinking 1 · 1 min 20 s", "Working 39s · Tool 2".
            var p = parts
            if live { p.insert(String(localized: "Working \(took)"), at: 0) } else if !took.isEmpty { p.append(took) }
            return p.isEmpty ? String(localized: "Done [Task Sheets f28461]") : p.joined(separator: " · ")
        }
        let what = parts.joined(separator: String(localized: ", ", comment: "List separator"))
        if live { return what.isEmpty ? String(localized: "Working \(took)") : String(localized: "Working \(took) · \(what)") }
        if what.isEmpty { return took.isEmpty ? String(localized: "Done [Task Sheets f28461]") : String(localized: "Done · \(took)") }
        return took.isEmpty ? what : what + " · " + took
    }

    static func duration(from start: Date?, to end: Date) -> String {
        guard let start else { return "" }
        return duration(seconds: max(0, Int(end.timeIntervalSince(start))))
    }

    static func duration(seconds s: Int) -> String {
        if s < 60 { return String(localized: "\(s) s") }
        if s < 3600 { return s % 60 == 0 ? String(localized: "\(s / 60) min [Chat View a38788]") : String(localized: "\(s / 60)m \(s % 60)s") }
        return String(localized: "\(s / 3600) hr \(s % 3600 / 60) min")
    }

    /// The web's running-status words verbatim, within each interface language.
    private static var compactionWords: String { String(localized: "Compacting context…") }
}

private extension SessionLiveCompactionPresentation {
    var compactDuration: String {
        guard let elapsedS else { return "" }
        return WorkLine.duration(seconds: max(0, elapsedS))
    }
}
