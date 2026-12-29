import CoreGraphics
import Foundation
import PersonaKit
import PersonaModuleAPI
import PersonaWire

/// The chat as a flat list of lines (`ChatLine`), from the store's blocks: every message of a turn opens its own
/// exchange — the message, one work line for what the agent did after it, the agent's last words. Open work lines get
/// their steps as lines. A plain function of the blocks and what is open, so `ChatView` memoizes it by
/// `ChatStore.version` (`ChatScratch.LinesKey`) and `ChatLinesTests` checks it without a view.
struct ChatLines {
    enum Placeholder: Equatable { case loading, empty, none }

    /// Feed cards and messages still arriving are content too, even before transcript history has loaded.
    static func placeholder(lines: [ChatLine], hasTranscript: Bool, hasPending: Bool,
                            hasLiveText: Bool, loadedOnce: Bool, historyNotFound: Bool = false) -> Placeholder {
        guard lines.isEmpty, !hasTranscript, !hasPending, !hasLiveText else { return .none }
        if historyNotFound { return .none } // the error row replaces the first-page loading state
        return loadedOnce ? .empty : .loading
    }

    /// Group only adjacent provenance rows after feed/date insertion. A reply, work line, genuine user input or
    /// date separator starts a new run even when the next relay has the same title.
    static func sourceRuns(_ lines: [ChatLine], compactBackgroundSources: Bool = false) -> [ChatLine] {
        var previous: String?
        return lines.map { original in
            var line = original
            let source: MessageSource?
            if case .row(.user(let item)) = line.content {
                source = MessageSource.of(item)
                if compactBackgroundSources, !line.inFoldedRound { line.compactSourceLabel = source?.compactLabel(item) }
            } else { source = nil }
            line.showsSource = source == nil || source?.identity != previous
            previous = source?.identity
            return line
        }
    }

    /// The lines without the raw closeout of the last reply (#3612): the card in the chat's
    /// header says it, so the reply does not say it again as text. Exactly that block goes (`Closeout.strip`), from
    /// the last exchange's last words only; a reply that was nothing but the block is not drawn at all. An earlier
    /// turn's block stays as it was written: the card is about the turn that just ended.
    /// What `hidingCloseout` adds to the id of the reply it draws without its block.
    static let closeoutShownSuffix = "#closeout-shown"

    static func hidingCloseout(_ lines: [ChatLine]) -> [ChatLine] {
        for index in lines.indices.reversed() {
            switch lines[index].content {
            case .row(.assistant(let item)):
                guard let text = item.text else { return lines }
                let stripped = Closeout.strip(text, complete: item.fullSize == nil)
                guard stripped != text else { return lines }
                var out = lines
                if stripped.isEmpty, item.fullSize == nil {
                    let removed = out.remove(at: index)
                    for i in out.indices where out[i].pageOwnerID == item.id {
                        out[i].pageOwnerID = nil
                    }
                    #if os(iOS)
                    if let receipt = removed.questionRead {
                        let remaining = out.indices.filter { out[$0].questionRead == receipt && out[$0].questionReadPart != nil }
                        if remaining.isEmpty {
                            for i in out.indices where out[i].questionRead == receipt {
                                out[i].questionRead = nil
                                out[i].questionReadSpan = nil
                            }
                        } else {
                            let span: ChatQuestionReadSpan? = remaining.count > 1
                                ? ChatQuestionReadSpan(firstID: out[remaining[0]].id, lastID: out[remaining[remaining.count - 1]].id)
                                : nil
                            for i in remaining { out[i].questionReadSpan = span }
                        }
                    }
                    #endif
                } else {
                    var shown = item
                    shown.text = stripped
                    // Its own id for what is worked out from the words: a message's Markdown is kept by its id
                    // (`RowMemo`, filled off the main thread as items arrive), which may already hold the reply with
                    // its block, and that was drawn in place of these words. The line keeps the reply's id, so the
                    // list keeps its place when the card comes or goes.
                    shown.id = item.id + Self.closeoutShownSuffix
                    var line = ChatLine.replacing(lines[index], with: .assistant(shown))
                    line.showsSource = lines[index].showsSource
                    out[index] = line
                }
                return out
            case .row(.user), .supervisionInput:
                return lines // a message after the last reply: that exchange has no closing words yet
            default:
                continue
            }
        }
        return lines
    }

    /// Work lines the user opened; `openAll` flips them all (DEBUG `-openAllWork`).
    var openWork: Set<String>
    var openAll = false
    /// Runs of tool calls the user opened; `openAllRuns` flips them all (DEBUG `-showRunsOpen`).
    var openRuns: Set<String> = []
    var openAllRuns = false
    /// Display-only: Original keeps every transcript record; decoding never mutates the store.
    var botmuxMode: BotmuxDisplayMode = .original
    var botmuxSession = false
    /// BeautifulUI folds two or more tool calls in a row into a line of chips.
    var chipRuns = false
    /// Whether a call can join a run: a call that went to the background stays on its own line.
    var foldsIntoRun: (ToolCall) -> Bool = { _ in true }
    var collaborationRoles = false

    /// Folded children placed into the exchanges that were going on when they started. Empty for every other chat.
    var childPlaces: [ChildSessions.Place] = []
    var childSessions: [SessionKey: Session] = [:]
    /// History has been read back to the start, so a child that started earlier can sit in the first exchange.
    var historyComplete = false
    /// Emit a compact Changed Files card after the final answer of each completed Agent exchange (#12016).
    /// Always false for Assistant conversations and subagent views.
    var includeTurnChanges = false
    /// Session working directory used to normalize relative edit paths and relativize displayed file paths.
    var turnChangesCwd: String? = nil
    var processLayout: MessageProcessLayout?

    /// The two read-only views of the main conversation. A completed silent round is removed before `unfold`, so an
    /// open work/supervision flag cannot put its tool rows back into the default timeline.
    enum Presentation {
        case timeline, backgroundActivity
    }

    /// A feed card written during one silent round. `end` is the next real input (exclusive), or nil while no later
    /// real input is loaded; the half-open interval keeps a card at the next input in that next exchange.
    struct ActivityInterval: Equatable {
        var start: Date
        /// Nil while no later real input is loaded: the interval remains open on the right.
        var end: Date?
        func contains(_ at: Date) -> Bool { start <= at && (end.map { at < $0 } ?? true) }
    }

    struct Projection {
        var timeline: [ChatLine]
        var activity: [ChatLine]
        var intervals: [ActivityInterval]

        /// Both pages must apply the same protection before splitting on time. A layout's choice
        /// of group is a later decision; a movable silent receipt still goes with its own round.
        func feed(_ cards: [FeedItem], for presentation: Presentation, evidence: FeedEvidence) -> [FeedItem] {
            guard !intervals.isEmpty, evidence.enabled else { return feed(cards, for: presentation) }
            let eligible = cards.filter { Self.movesToActivity($0) && evidence.allows($0) }
            let activity = feed(eligible, for: .backgroundActivity)
            guard presentation == .timeline else { return activity }
            guard !activity.isEmpty else { return cards }
            let moved = Set(activity.map(\.id))
            return cards.filter { !moved.contains($0.id) }
        }

        /// Task hand-offs, routed messages and answered cards produced by a silent round move with it. Plans,
        /// messages, notices and briefs remain ordinary user-facing content and never leave the default timeline.
        func feed(_ feed: [FeedItem], for presentation: Presentation) -> [FeedItem] {
            feed.filter { item in
                let hidden = Self.movesToActivity(item) && intervals.contains { $0.contains(item.at) }
                switch presentation {
                case .timeline: return !hidden
                case .backgroundActivity: return hidden
                }
            }
        }

        private static func movesToActivity(_ item: FeedItem) -> Bool {
            switch item.kind {
            case .task, .routed, .answered: true
            default: false
            }
        }
    }

    /// The lines of these blocks with the open work lines unfolded.
    func build(_ blocks: [ChatBlock], live: String?, streaming: Bool = false,
               presentation: Presentation = .timeline) -> [ChatLine] {
        let split = projection(blocks, live: live, streaming: streaming, presentation: presentation)
        switch presentation {
        case .timeline: return split.timeline
        case .backgroundActivity: return split.activity
        }
    }

    /// Split only after folded children have been inserted into their rounds, and before either side is unfolded.
    func projection(_ blocks: [ChatBlock], live: String?, streaming: Bool = false,
                    presentation: Presentation? = nil, activityPolicy: UIPlacementTimelinePolicy? = nil) -> Projection {
        var classifier = self
        if phoneActivity, presentation == .backgroundActivity { classifier.timelinePolicy = activityPolicy }
        let built = classifier.lines(blocks, live: live, streaming: streaming)
        let placed = childPlaces.isEmpty ? built : ChildSessionLines.insert(built, places: childPlaces, sessions: childSessions, complete: historyComplete)
        let showTimeline = presentation != .backgroundActivity
        let showActivity = presentation != .timeline
        func timelineRows(_ rows: [ChatLine]) -> [ChatLine] {
            guard showTimeline else { return [] }
            // Keep each report at its own time until the phone has interleaved the feed. Opening a report
            // must not turn its children into new inputs or move a receipt across the next exchange.
            if phoneProcess { return unfold(rows, streaming: streaming, deferReports: true) }
            let grouped = Self.groupBackgroundActivity(rows, enabled: foldBackground || timelinePolicy != nil,
                                                       open: openSupervision, openAll: openAllSupervision,
                                                       timelinePolicy: timelinePolicy, timelineEntries: timelineEntries)
            return unfold(grouped, streaming: streaming)
        }
        // Only Main needs a second projection and the receipt index used to find it.
        guard main else {
            return Projection(timeline: timelineRows(placed), activity: [], intervals: [])
        }
        let all = blocks.flatMap(Self.transcriptItems)
        let results = all.reduce(into: [String: Item]()) { out, item in
            if item.kind == .toolResult, let id = item.toolUseID { out[id] = item }
        }
        let attentionReply = latestReplyNeedsAttention && foldRoutineRelayReplies ? all.last(where: Supervision.isAnswerText)?.id : nil
        var timeline: [ChatLine] = []
        var activity: [ChatLine] = []
        var intervals: [ActivityInterval] = []
        for line in placed {
            guard main, case .supervision(_, let trace, let running, let source) = line.content else {
                timeline.append(line)
                continue
            }
            let quietRelay = foldRoutineRelayReplies && source?.kind == "conversation"
            // Reaction lines were admitted only after validating the complete raw round below.
            guard source?.kind == "reaction" || Supervision.completedSilent(trace.flatMap(Self.lineItems), results: results, live: running, showReply: { item in
                !quietRelay || item.id == attentionReply || APIErrorInfo.parse(item.text) != nil
            }, needsAttention: { item in
                item.id == attentionReply || APIErrorInfo.parse(item.text) != nil
            }, keepsFormalReply: !detachBackground) else {
                timeline.append(line)
                continue
            }
            activity.append(line)
            if let interval = Self.activityInterval(trace: trace, all: all) { intervals.append(interval) }
        }
        let activityGrouped = Self.groupBackgroundActivity(activity, enabled: foldBackground, open: openSupervision, openAll: openAllSupervision)
        return Projection(timeline: timelineRows(timeline), activity: showActivity ? unfold(activityGrouped) : [], intervals: intervals)
    }

    /// The half-open timestamp span of one silent round in the loaded transcript.
    private static func activityInterval(trace: [ChatLine], all: [Item]) -> ActivityInterval? {
        let evidence = trace.flatMap(Self.lineItems)
        guard let start = evidence.first(where: { $0.ts != nil })?.ts else { return nil }
        var end: Date?
        if let last = evidence.max(by: { ($0.seq, $0.part) < ($1.seq, $1.part) }),
           let next = all.first(where: { ($0.seq, $0.part) > (last.seq, last.part) && $0.isUserInput }) {
            end = next.ts
        }
        return ActivityInterval(start: start, end: end)
    }

    /// The lines of these blocks, before open work lines are unfolded. `streaming`: the running turn's next words are
    /// streaming in (drawn after the lines): the words before them are in its work line already, where they go once
    /// those are written. Out of it until then, they stayed under the new words as these streamed in, and then folded
    /// away: every sentence of a running turn moved the chat up two lines and down three (2026-11-04).
    /// Supervision folding is independent of the optional conversation layout, and only enabled for Persona chats.
    var foldSupervision = false
    /// Background rounds fold too (docs/apple/ios.md "Background rounds"): the main conversation and the leader
    /// conversations (`AssistantInfo.leaders`, #6595), with the hub's `main_background_folded` on. Needs `foldSupervision`.
    var foldBackground = false
    /// The main Assistant conversation: completed silent rounds have a separate Background activity projection.
    var main = false
    /// The main conversation explicitly opted into folding routine relay replies.
    var foldRoutineRelayReplies = false
    /// Main chat with background activity moved to Notifications (`main_background_to_notifications`): the hub keeps
    /// its own fold rule there, so formal replies of background rounds stay folded.
    var detachBackground = false
    var latestReplyNeedsAttention = false
    var openSupervision: Set<String> = []
    var openAllSupervision = false
    var active = false
    /// Compact iPhone Assistant chats hold back narration until the exchange settles.
    var minimalReplies = false
    /// Live pending approval/decision/plan ids: active cards stay expanded while settled approvals collapse.
    var activePending: BackgroundFoldPending? = nil
    /// Session-memory expansion state of server background folds, keyed by `fold.id`.
    var backgroundFoldStates: [String: BackgroundFoldLoadState] = [:]
    /// Active read-only timeline fold policy when contract §2.3 gates pass; nil preserves legacy background folding.
    var timelinePolicy: UIPlacementTimelinePolicy? = nil
    /// Authoritative server `timeline_entries` display metadata for the loaded conversation window.
    var timelineEntries: [TimelineEntryMeta] = []
    var phoneProcess = false
    /// The opt-in Main Chat and its read-only activity sheet share the split, not the reading layout.
    var phoneActivity = false

    /// The reading layout is installed only by the phone trial. An Assistant session visited in Agents is not that page.
    static func usesPhoneProcess(style: ChatStyle, reading: Bool, shellChat: Bool, backgroundActivity: Bool,
                                 viewingChild: Bool, inSpace: Bool, history: Bool) -> Bool {
        style == .assistant && reading && shellChat && !backgroundActivity && !viewingChild && !inSpace && !history
    }

    /// Whether a chat folds background rounds: an assistant chat that is the main conversation or one of the hub's
    /// leader conversations, with the switch on.
    static func foldsBackground(assistant: Bool, conversation: String, main: String?, on: Bool,
                                leaders: Set<String> = []) -> Bool {
        guard assistant, on, !conversation.isEmpty else { return false }
        if let main, !main.isEmpty, conversation == main { return true }
        return leaders.contains(conversation)
    }

    /// A question or a turn that stopped abnormally still needs the owner's attention with quiet relays on.
    static func needsReplyAttention(_ session: Session?) -> Bool {
        guard let session else { return false }
        return session.awaitsReply || session.turnError?.isEmpty == false || session.turnErrorKind?.isEmpty == false ||
            session.failureReason?.isEmpty == false || session.status == .blocked || session.wasInterrupted ||
            session.work?.phase == "blocked"
    }

    /// The input's source when it starts a background round. A `followup` is one only as a scheduled follow-up (the hub
    /// titles those): Persona continuing the user's own work after a usage limit reset (`limit_continue`) or waking the
    /// chat for what it waits on (`wake`) carries the same source, and folding it would hide the answer to the user.
    static func backgroundSource(_ item: Item) -> MessageSource? {
        if let text = item.text, MessageSource.hasOwnerRequestContext(text) { return nil }
        let injected = Injected.of(item)
        if injected?.kind == "task_notice", injected?.state != "done" { return nil }
        if let source = MessageSource.of(item) {
            guard !source.ownerVisible, MessageSource.automatedKinds.contains(source.kind) else { return nil }
            if source.kind == "followup" {
                let state = injected?.state
                if state == "limit_continue" || state == "limit_fallback" || state == "wake" { return nil }
                // An untitled, unmarked follow-up may be the owner's own reminder: fail closed.
                if (source.title ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, injected == nil { return nil }
            }
            return source
        }
        // Injected extension info events and done task notices have no structured source: fold them under neutral labels.
        guard let injected, !injected.isSupervision else { return nil }
        switch injected.kind {
        case "extension_event" where injected.state == "info":
            return MessageSource(kind: "extension", title: injected.title)
        case "task_notice" where injected.state == "done":
            return MessageSource(kind: "notice", title: nil)
        default:
            return nil
        }
    }

    /// A scheduled task's or a follow-up's input: its prompt is never shown while background rounds fold, only its line.
    static func hidesPrompt(_ item: Item) -> Bool {
        if MessageSource.of(item)?.kind == "reaction" { return true }
        guard let kind = backgroundSource(item)?.kind else { return false }
        return kind == "followup" || kind == "patrol"
    }

    static func hidesLiveSupervision(_ lines: [ChatLine], open: Set<String>, openAll: Bool = false) -> Bool {
        // A cleared stream can remain pending until its transcript item arrives, even after the turn stops.
        // Only the newest transcript owner matters; task/feed/day decorations do not begin another round.
        for line in lines.reversed() {
            if line.processParentID != nil { continue }
            switch line.content {
            case .feed, .quick, .day: continue
            case .work(_, let items, false, _, _) where items.isEmpty && !line.processRecords.isEmpty: continue
            case .supervision(let id, _, _, _): return open.contains(id) == openAll
            default: return false
            }
        }
        return false
    }

    /// A round can cross recaps and compactions. Only the next actual input ends it.
    func lines(_ blocks: [ChatBlock], live liveID: String?, streaming: Bool = false) -> [ChatLine] {
        guard foldSupervision else { return flatLines(blocks, live: liveID, streaming: streaming) }
        // Ordinary chats have no background-fold setting. The phone trial admits only conversation
        // relays on this path; they still need the same completed-round evidence as a leader's relay.
        let phoneRelays = phoneProcess && !main && !foldBackground && timelinePolicy == nil
        let protect = phoneProcess || phoneActivity
        let locks = protect ? PhoneTranscriptLocks(timelineEntries, relaysOnly: phoneRelays) : nil
        let all = blocks.flatMap(Self.transcriptItems)
        let lastAnswerID = latestReplyNeedsAttention ? all.last(where: Supervision.isAnswerText)?.id : nil
        let attentionReply = latestReplyNeedsAttention && foldRoutineRelayReplies ? lastAnswerID : nil
        let results = all.reduce(into: [String: Item]()) { out, item in
            if item.kind == .toolResult, let id = item.toolUseID { out[id] = item }
        }
        var out: [ChatLine] = []
        var round: [ChatLine]? = nil
        var evidence: [Item] = []
        var running = false
        // A background round's source and its input's transcript entry; nil for a supervision round.
        var source: MessageSource? = nil
        var entry: String? = nil
        func flush() {
            defer {
                round = nil
                evidence = []
                running = false
                source = nil
                entry = nil
            }
            guard let trace = round, let first = trace.first else { return }
            let quietRelay = foldRoutineRelayReplies && source?.kind == "conversation"
            let showsReply: (Item) -> Bool = { item in
                !quietRelay || item.id == attentionReply || APIErrorInfo.parse(item.text) != nil
            }
            let needsAttention: (Item) -> Bool = { item in
                item.id == attentionReply || APIErrorInfo.parse(item.text) != nil
            }
            let keepsFormalReply = !(main && detachBackground)
            let supervisionVisible = Supervision.visible(evidence, results: results, live: running, showReply: showsReply,
                                                         needsAttention: needsAttention, replyFallback: !(main && source == nil),
                                                         keepsFormalReply: keepsFormalReply)
            let policy = (foldBackground || protect || timelinePolicy != nil)
                ? BackgroundFoldPolicy.evaluate(evidence, results: results, source: source, pending: activePending)
                : BackgroundFoldPolicy.Evaluation(failVisible: false, forceFold: false, category: nil)
            let attentionHere = lastAnswerID != nil && evidence.contains { $0.id == lastAnswerID }
            let visible: Bool
            var resolvedCategory: BackgroundFoldCategory? = source?.kind == "reaction" ? .notice : policy.category
            var resolvedTimelineClass: TimelineEntryClass?
            if locks?.overlaps(evidence) == true {
                // A previously loaded protection survives turning off layout overrides. Keep the
                // round on the timeline before Main can move a silent report to Background activity.
                visible = true
            } else if source?.kind == "reaction" {
                visible = running || attentionHere || !SilentReaction.completed(evidence, results: results, pending: activePending)
            } else if let timelinePolicy {
                if running || policy.failVisible || attentionHere
                    || (keepsFormalReply && Supervision.hasVisibleFormalReply(evidence, results: results)) {
                    // Running/incomplete turns, active pending cards, failures, owner content and formal replies
                    // always remain independently visible outside any background group.
                    visible = true
                } else if let meta = Self.matchingTimelineMeta(for: evidence, in: timelineEntries) {
                    switch timelinePolicy.assess(meta) {
                    case .inside(let classId):
                        visible = false
                        resolvedTimelineClass = classId
                        resolvedCategory = BackgroundFoldCategory(timelineClass: classId) ?? policy.category ?? .supervision
                    case .outside:
                        visible = true
                    }
                } else {
                    // Fail closed when no authoritative timeline_entries metadata certifies this round (e.g., partial
                    // fragments or disk-cached pages without metadata): keep the round independently visible.
                    visible = true
                }
            } else if foldBackground || (phoneRelays && source?.kind == "conversation") {
                if running || policy.failVisible || attentionHere {
                    // Running live tail, active cards, owner signals and terminal errors stay expanded (fail-visible).
                    visible = true
                } else {
                    // A formal reply is for the owner whoever started the round, so its end never takes it away
                    // (#38608). Rounds without one fold (#36137); unknown provenance (nil) stays visible.
                    visible = policy.category == nil
                        || keepsFormalReply && Supervision.hasVisibleFormalReply(evidence, results: results)
                }
            } else {
                visible = supervisionVisible || (protect && !running && (policy.failVisible || attentionHere))
            }
            if visible {
                out += trace
            } else {
                let foldedTrace = timelinePolicy != nil ? trace.map(Self.hidingPrompt) : trace
                var line = ChatLine.supervision(id: "sv-" + first.id, lines: foldedTrace, live: running, source: source)
                line.backgroundCategory = resolvedCategory ?? .supervision
                line.timelineClass = resolvedTimelineClass
                if !running { line.backgroundSummary = Self.backgroundSummary(evidence, results: results, source: source) }
                if collaborationRoles, source == nil, let input = trace.lazy.compactMap(\.supervisionActivity).first {
                    let stopped = evidence.last(where: { $0.role == "assistant" || isTurnInterrupt($0) }).map {
                        isTurnInterrupt($0) || APIErrorInfo.parse($0.text) != nil
                    } ?? false
                    line.supervisionActivity = SupervisionActivity(
                        round: input, status: running ? .processing : stopped ? .stopped : .handled,
                        modelName: Fmt.model(evidence.last(where: { $0.model != nil })?.model).map(replyModelName),
                        summary: line.backgroundSummary
                    )
                }
                out.append(line)
            }
        }
        for (index, block) in blocks.enumerated() {
            let items = Self.transcriptItems(block)
            var lines = flatLines([block], live: liveID, streaming: streaming, following: blocks.dropFirst(index + 1).first)
            if foldBackground && timelinePolicy == nil { lines = lines.map(Self.hidingPrompt) }
            if case .row(let row) = block, case .backgroundFold = row {
                flush()
                out += lines
                continue
            }
            var isLive = false
            if case .turn(let turn) = block { isLive = turn.id == liveID }
            if case .turn(let turn) = block, turn.ordered.contains(where: \.isUserInput) {
                flush()
                if let wake = items.first(where: { MessageSource.of($0)?.kind == "reaction" }) {
                    // Inputs absorbed by the owner's unanswered turn stay in that turn, including its final reply.
                    if items.first?.id != wake.id || turn.continued.contains(wake.id) || wake.queued == true {
                        out += lines
                        continue
                    }
                    source = MessageSource.of(wake)
                    round = []
                    lines = lines.map(Self.hidingPrompt)
                } else if items.contains(where: {
                    !turn.continued.contains($0.id) &&
                        (Injected.of($0)?.isSupervision == true || (collaborationRoles && MessageSource.of($0)?.isCollaborationRole == true))
                }) {
                    round = []
                } else if foldBackground || timelinePolicy != nil || phoneRelays {
                    // A turn can hold several inputs (a message queued while it ran joins it): each input decides
                    // where its own lines go, so a queued message of the user's never joins a background round.
                    for line in lines {
                        if let input = Self.inputStart(line) {
                            if source != nil, input.entry != entry { flush() }
                            if round == nil, let item = input.item, !turn.continued.contains(item.id),
                               let s = Self.backgroundSource(item), !phoneRelays || s.kind == "conversation" {
                                round = []
                                source = s
                                entry = item.entry
                            }
                        }
                        if round != nil {
                            round!.append(line)
                            evidence += Self.lineItems(line)
                        } else {
                            out.append(line)
                        }
                    }
                    if round != nil, isLive { running = true }
                    continue
                }
            }
            if round != nil {
                round! += lines
                evidence += items
                if isLive { running = true }
            } else { out += lines }
        }
        // The run can resume after a recap before its first transcript item arrives.
        if round != nil, active { running = true }
        flush()
        return Self.foldRecaps(Self.foldAPIErrors(out))
    }

    /// A short outcome for a closed round, generated once with the projection instead of by the row view.
    static func backgroundSummary(_ items: [Item], results: [String: Item], source: MessageSource?) -> String? {
        func prose(_ raw: String?) -> String? {
            guard let raw, !raw.isEmpty else { return nil }
            let words = Fmt.plain(MarkdownTableText.plain(HubNaming.stripContextBlocks(raw, replacement: " ")))
                .split(whereSeparator: \.isWhitespace).joined(separator: " ")
            guard !words.isEmpty else { return nil }
            return words.count > 96 ? String(words.prefix(95)) + "…" : words
        }

        var review: String?
        for use in items.reversed() where use.kind == .toolUse {
            guard let call = Supervision.call(use.toolName, input: use.toolInput) else { continue }
            let result = use.toolUseID.flatMap { results[$0] }
            guard result?.isError != true else { continue }
            let receipt = Supervision.receipt(result)
            switch call.name {
            case "supervision_finish":
                if let summary = prose(receipt?["summary"]?.string) ?? prose(call.input?["summary"]?.string) {
                    return summary
                }
            case "task_review":
                if review == nil, result != nil, let verdict = call.input?["verdict"]?.string,
                   let title = prose(receipt?["task_title"]?.string ?? receipt?["title"]?.string ?? call.input?["task_title"]?.string) {
                    let round = receipt?["round"]?.int ?? call.input?["round"]?.int
                    let label = verdict == "rework" && (round ?? 0) < 1
                        ? String(localized: "Changes requested")
                        : ReviewText.verdict(verdict, round: round)
                    review = label + " · " + title
                }
            default: break
            }
        }
        if let review { return review }
        for item in items.reversed() {
            guard let injected = Injected.of(item), !injected.isSupervision else { continue }
            for candidate in [injected.line, injected.title] {
                if let summary = prose(candidate), summary != source?.name { return summary }
            }
        }
        let reply = Supervision.backgroundReply(items).map { $0.companionAnswerText(in: items) ?? $0 }
        return prose(reply?.answerSummaryText)
    }

    /// Where a line starts an input: its transcript entry, and the input itself when the line is its text. A message's
    /// photos come before its text; only the text tells a background input.
    static func inputStart(_ line: ChatLine) -> (entry: String?, item: Item?)? {
        switch line.content {
        case .row(.user(let item)): return (item.entry, item)
        case .userImages(_, let items): return (items.first?.entry, nil)
        default: return nil
        }
    }

    /// The transcript items a line was built from (what decides whether its round is shown).
    static func lineItems(_ line: ChatLine) -> [Item] {
        switch line.content {
        case .row(let row): return transcriptItems(row)
        case .userImages(_, let items), .recaps(_, let items): return items
        case .apiError(let item, _, _): return [item]
        case .collaboration(let activity): return transcriptItems(.tools([.call(activity.call)]))
        case .work(_, let items, _, _, _):
            return items.flatMap { work -> [Item] in
                switch work {
                case .step(let step): return transcriptItems(ChatRow.tools([step]))
                case .text(let item): return [item]
                }
            }
        case .backgroundGroup(_, let members, _, _):
            return members.flatMap { member -> [Item] in
                switch member {
                case .round(let line): return lineItems(line)
                case .serverFold(let item): return [item]
                case .feed: return []
                }
            }
        case .backgroundFold(let item): return [item]
        default: return []
        }
    }

    /// Existing child and call locators know how to search a supervision record. Give them the record even
    /// when its work header is closed, without inserting anything into the visible transcript.
    static func navigationLines(_ lines: [ChatLine]) -> [ChatLine] {
        guard lines.contains(where: { !$0.processRecords.isEmpty }) else { return lines }
        var targets: [ChatLine] = []
        for line in lines {
            targets.append(line)
            targets += line.processRecords
        }
        return targets
    }

    static func processOwner(of recordID: String, in lines: [ChatLine]) -> String? {
        lines.first { $0.processRecords.contains { $0.id == recordID } }?.id
    }

    /// A quote can name an answer inside a closed report, or the feed row itself.
    static func processRecord(holding message: String, in lines: [ChatLine]) -> ChatLine? {
        for line in lines {
            for record in line.processRecords {
                if record.id == message || record.holds(message) { return record }
                switch record.content {
                case .feed(let item) where item.id == message: return record
                case .supervision(_, let trace, _, _) where trace.contains(where: { child in
                    guard case .work(_, let items, _, _, _) = child.content else { return false }
                    return items.contains { if case .text(let text) = $0 { text.id == message } else { false } }
                }): return record
                default: break
                }
            }
        }
        return nil
    }

    /// A saved detail lands on its collapsed disclosure. A newly loaded page may have supplied an earlier
    /// receipt (or real work) and replaced a record-only header without losing its original first member.
    static func readingAnchor(_ saved: String, in lines: [ChatLine]) -> String? {
        if lines.contains(where: { $0.id == saved }) { return saved }
        let member = saved.hasPrefix("process-") ? String(saved.dropFirst("process-".count)) : saved
        return processOwner(of: member, in: lines)
    }

    /// Whether `id` (a tool_use_id) appears anywhere in `lines`, including inside folded work, supervision rounds
    /// and background groups.
    static func hasCallTarget(_ id: String, in lines: [ChatLine]) -> Bool {
        for line in lines {
            if !line.processRecords.isEmpty, hasCallTarget(id, in: line.processRecords) { return true }
            switch line.content {
            case .work(_, let items, _, _, _):
                for case .step(.call(let c)) in items where c.use.toolUseID == id { return true }
            case .row(.tools(let steps)):
                for case .call(let c) in steps where c.use.toolUseID == id { return true }
            case .agentOut(_, let c):
                if c.use.toolUseID == id { return true }
            case .collaboration(let activity):
                if activity.call.use.toolUseID == id { return true }
            case .agents(_, let calls, _, _):
                if calls.contains(where: { $0.use.toolUseID == id }) { return true }
            case .supervision(_, let inner, _, _):
                if hasCallTarget(id, in: inner) { return true }
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .round(let round) = member, hasCallTarget(id, in: [round]) { return true }
                }
            default:
                break
            }
        }
        return false
    }

    /// The line with its scheduled prompt hidden (`hidesPrompt`).
    static func hidingPrompt(_ line: ChatLine) -> ChatLine {
        guard case .row(.user(let item)) = line.content, hidesPrompt(item) else { return line }
        var out = line
        out.hidesPrompt = true
        return out
    }

    static func transcriptItems(_ block: ChatBlock) -> [Item] {
        switch block {
        case .row(let row): return transcriptItems(row)
        case .turn(let turn): return (turn.ordered + turn.trailing).flatMap(transcriptItems)
        }
    }

    static func transcriptItems(_ row: ChatRow) -> [Item] { row.items }

    private func flatLines(_ blocks: [ChatBlock], live liveID: String?, streaming: Bool = false,
                           following: ChatBlock? = nil) -> [ChatLine] {
        var out: [ChatLine] = []
        for (blockIndex, block) in blocks.enumerated() {
            switch block {
            case .row(let r):
                if case .backgroundFold(let item) = r {
                    out.append(.backgroundFold(item))
                    continue
                }
                if botmuxSession, botmuxMode == .decoded, case .assistant(let item) = r,
                   BotmuxDisplay.hidesSentinel(item.text, role: item.role, mode: botmuxMode) { continue }
                if !SubagentDelivery.isWake(r) { out.append(inputActivity(r, live: false)) }
            case .turn(var t):
                // Work a background task woke the agent for opens with that notice, where a message would be (a
                // subagent's report that woke it is drawn under its call, so that one opens with the work).
                var woke: Item?
                let blockStart = out.count
                if let first = t.ordered.first, case .notice(let n) = first, n.wake == true {
                    if !SubagentDelivery.isWake(first) { out.append(.row(first)) }
                    t.ordered.removeFirst()
                    woke = n
                }
                let wokeAt = woke?.ts
                var segments = Self.segments(t.ordered)
                // Woken and at work with nothing of it here yet: its work line.
                if segments.isEmpty, woke != nil, t.id == liveID { segments = [(nil, [])] }
                for (k, original) in segments.enumerated() {
                    var seg = original
                    let replies = botmuxMode == .decoded ? BotmuxPresentation.replies(seg.rows) : []
                    if botmuxMode == .decoded, botmuxSession || seg.user?.userInput?.botmux != nil || !replies.isEmpty {
                        seg.rows.removeAll { row in
                            guard case .assistant(let item) = row else { return false }
                            return BotmuxDisplay.hidesSentinel(item.text, role: item.role, mode: botmuxMode)
                        }
                    }
                    let firstLine = out.count
                    let live = t.id == liveID && k == segments.count - 1
                    // The work a wake opened is known by the wake: its line keeps its id from before its first step.
                    let opening = k == 0 && seg.user == nil ? woke?.id : nil
                    // Photos sent with the message (Claude inlines a pasted image path as an image block) sit above
                    // its text, as they did while it was being sent — not in the agent's work.
                    let photos = Self.photos(seg.rows)
                    #if os(iOS)
                    let inputLine = firstLine + (seg.user != nil && !photos.isEmpty ? 1 : 0)
                    #endif
                    if !photos.isEmpty {
                        var line = ChatLine.userImages(id: "img-" + photos[0].id, items: photos)
                        // A photo with no text is an input of its own; photos beside text stay before its divider.
                        line.startsExchange = seg.user == nil
                        out.append(line)
                    }
                    if let u = seg.user {
                        out.append(inputActivity(u, live: live, replies: seg.rows,
                                                 trailing: k == segments.count - 1 ? t.trailing : [],
                                                 following: blocks.dropFirst(blockIndex + 1).first ?? following))
                    }
                    let processStart = out.count
                    let anchor = seg.user?.id ?? opening ?? seg.rows.first?.id ?? t.id
                    let needsAttention = latestReplyNeedsAttention && k == segments.count - 1
                        && blockIndex == blocks.count - 1 && following == nil
                    let holdsNarration = minimalReplies && live && !needsAttention
                    let lastAnswer = live && (streaming || holdsNarration) ? nil : seg.rows.lastIndex(where: \.isAnswer)
                    // Prefer the text row immediately preceding any trailing pages as `last` (so words+page keeps words
                    // as `tail`, while a page-only answer leaves `last == nil` and uses `finalAnswerRows`, #41874).
                    let last: Int?
                    if let answerIndex = lastAnswer {
                        if case .assistant = seg.rows[answerIndex] {
                            last = answerIndex
                        } else {
                            var cursor = answerIndex
                            while cursor > 0, case .page = seg.rows[cursor - 1] { cursor -= 1 }
                            if cursor > 0, case .assistant = seg.rows[cursor - 1] {
                                last = cursor - 1
                            } else {
                                last = nil
                            }
                        }
                    } else {
                        last = nil
                    }
                    var tail = last
                    // An interrupted minimal reply keeps its narration in the trace too.
                    if let index = last, (minimalReplies && !needsAttention) || isOpen("w-" + anchor, live: live) {
                        let later = seg.rows.dropFirst(index + 1)
                        if later.contains(where: isWorkAfterNarration),
                           live || (k == segments.count - 1 && Self.interrupted(
                               seg.rows, trailing: t.trailing, following: blocks.dropFirst(blockIndex + 1).first ?? following)) {
                            tail = nil
                        }
                    }
                    // The contiguous answer rows at the end of the segment (final text + trailing pages, or trailing
                    // page-only answer). Earlier pages before tool work stay outside this range.
                    let finalAnswerRows: ClosedRange<Int>?
                    if let answerIndex = lastAnswer {
                        if let tail {
                            var start = tail
                            if case .assistant(let tailItem) = seg.rows[tail] {
                                while start > 0, case .page(let p) = seg.rows[start - 1],
                                      p.role == tailItem.role, p.seq == tailItem.seq {
                                    start -= 1
                                }
                            }
                            finalAnswerRows = start...answerIndex
                        } else if last == nil {
                            var start = answerIndex
                            while start > 0, case .page = seg.rows[start - 1] { start -= 1 }
                            finalAnswerRows = start...answerIndex
                        } else {
                            finalAnswerRows = nil
                        }
                    } else {
                        finalAnswerRows = nil
                    }
                    // Only an idle compaction with no later work belongs after the answer. A running turn's
                    // latest narration is not its final answer, and tools can follow it before compaction.
                    let idleCompaction = !live && lastAnswer.map { index in
                        seg.rows.dropFirst(index + 1).allSatisfy { row in
                            if case .notice(let item) = row { return item.compact != nil }
                            return false
                        }
                    } == true
                    let after = Set(seg.rows.indices.filter { n in
                        guard idleCompaction, let l = lastAnswer, n > l, case .notice(let i) = seg.rows[n] else { return false }
                        return i.compact != nil
                    })
                    let work = seg.rows.enumerated().filter { $0.offset != tail && !after.contains($0.offset) }.map(\.element)
                    // An HTML page a reply shows is part of the answer, never folded into the work (super rule 2): one shown
                    // on the way stands before the last words, one of the last words after them, as on Android.
                    let pages = seg.rows.indices.filter { if case .page = seg.rows[$0] { true } else { false } }
                    let words = last ?? seg.rows.endIndex
                    let allItems = Self.workItems(work)
                    let activity = activityLines(allItems)
                    let items = activity.work
                    let workIndex = out.count + (activity.workOffset ?? 0)
                    var workBelowReply: ChatLine?
                    out += activity.collaboration
                    if !live, !items.isEmpty, items.allSatisfy(Self.isCompaction) {
                        // Only compactions (/compact): dividers across the chat, no work line to open.
                        let dividers = work.filter { if case .notice(let i) = $0 { i.compact != nil } else { false } }.map { ChatLine.row($0) }
                        out.insert(contentsOf: dividers, at: workIndex)
                    } else if items.contains(where: { !$0.isPlanResult }) || live || (!activity.collaboration.isEmpty && !childPlaces.isEmpty) {
                        // The answer and an interrupt end the exchange too; an idle compaction after it does not.
                        let ending = seg.rows.indices.filter { !after.contains($0) }.map { seg.rows[$0] }
                            + (k == segments.count - 1 ? t.trailing : [])
                        let line = ChatLine.work(id: "w-" + anchor, items: items, live: live,
                                                 start: seg.user?.firstTS ?? (k == 0 ? wokeAt : nil) ?? seg.rows.first?.firstTS ?? t.startedAt,
                                                 end: Self.workEnd(ending) ?? seg.rows.last?.lastTS)
                        let hasFinalAnswer = tail != nil || (finalAnswerRows != nil && idleCompaction)
                        if minimalReplies, !live, !needsAttention, hasFinalAnswer,
                           APIErrorInfo.parse(tail.flatMap { seg.rows[$0].errorCandidate?.text }) == nil {
                            workBelowReply = line
                        } else {
                            out.insert(line, at: workIndex)
                        }
                    }
                    // Between the work and the answer: what the work looked at and out-of-band tool UI views. Its id
                    // stays as items arrive so the row updates in place while the turn runs.
                    out += Self.viewed("vi-" + anchor, allItems)
                    out += Self.toolViews("tv-" + anchor, allItems)
                    let tailItem = tail.flatMap { seg.rows[$0].answerItem }
                    #if os(iOS)
                    var answerLineIndices: [Int] = []
                    #endif
                    func appendPage(at rowIndex: Int) {
                        var line = ChatLine.row(seg.rows[rowIndex])
                        if let tailItem, case .page(let page) = seg.rows[rowIndex],
                           page.role == tailItem.role, page.seq == tailItem.seq {
                            line.pageOwnerID = tailItem.id
                        }
                        let outIndex = out.count
                        out.append(line)
                        #if os(iOS)
                        if let finalAnswerRows, finalAnswerRows.contains(rowIndex) {
                            answerLineIndices.append(outIndex)
                        }
                        #endif
                    }
                    for rowIndex in pages where rowIndex < words { appendPage(at: rowIndex) }
                    if let tail {
                        let outIndex = out.count
                        out.append(.row(seg.rows[tail]))
                        #if os(iOS)
                        if let finalAnswerRows, finalAnswerRows.contains(tail) {
                            answerLineIndices.append(outIndex)
                        }
                        #endif
                    }
                    for rowIndex in pages where rowIndex > words { appendPage(at: rowIndex) }
                    #if os(iOS)
                    if idleCompaction, let finalAnswerRows, !answerLineIndices.isEmpty,
                       let input = seg.user?.userInput ?? photos.first {
                        let answeredAt = seg.rows[finalAnswerRows].reversed().compactMap { $0.answerItem?.ts }.first
                        if let receipt = ChatQuestionReadTarget(inputID: input.id, answeredAt: answeredAt) {
                            out[inputLine].questionRead = receipt
                            let span: ChatQuestionReadSpan? = answerLineIndices.count > 1
                                ? ChatQuestionReadSpan(firstID: out[answerLineIndices[0]].id,
                                                       lastID: out[answerLineIndices[answerLineIndices.count - 1]].id)
                                : nil
                            for outIndex in answerLineIndices {
                                out[outIndex].questionRead = receipt
                                out[outIndex].questionReadSpan = span
                            }
                        }
                    }
                    #endif
                    if let finalAnswer = tail ?? (idleCompaction ? lastAnswer : nil),
                       includeTurnChanges, processLayout?.shows(.turnChanges) != false, !live, idleCompaction,
                       seg.user != nil || seg.rows.first?.userInput != nil,
                       !(k == segments.count - 1 && !t.trailing.isEmpty),
                       let answer = seg.rows[finalAnswer].answerItem,
                       APIErrorInfo.parse(tail.flatMap { seg.rows[$0].errorCandidate?.text }) == nil,
                       let changes = TurnChanges.of(items, cwd: turnChangesCwd) {
                        let id = "tc-" + (seg.user?.id ?? seg.rows.first?.userInput?.id ?? answer.id)
                        out.append(.turnChanges(id: id, changes: changes))
                    }
                    if let workBelowReply { out.append(workBelowReply) }
                    if processLayout != nil || (phoneProcess && workBelowReply != nil) {
                        for index in processStart..<out.count { out[index].processExchange = anchor }
                    }
                    // Match the web: the model's final words precede the messages actually sent to Lark.
                    out += replies.filter { !BotmuxDisplay.hidesSentinel($0.text, role: $0.role, mode: botmuxMode) }
                        .map { .row(.assistant($0)) }
                    out += after.sorted().map { .row(seg.rows[$0]) }
                    if opening != nil, out.count > firstLine {
                        // A wake opens where a message would be, whether its notice is drawn or only its work/reply is.
                        out[firstLine].startsExchange = true
                    }
                }
                out += t.trailing.map { .row($0) }
                Self.markExchanges(t, woke: woke, in: &out, from: blockStart)
            }
        }
        return Self.foldRecaps(Self.foldAPIErrors(out))
    }

    /// Where a finished work line's time stops (#5119): the latest thing its exchange recorded, the answer included,
    /// and parallel calls at whichever finished last (web `work-groups.ts` counts the same span). The running line
    /// counts to now, so ending at the last tool step took the wait for the answer off the time as the answer came in
    /// (8m 17s, then 8m 12s); Claude Code writes its own end of the turn within a fraction of a second of the answer.
    static func workEnd(_ rows: [ChatRow]) -> Date? {
        rows.compactMap { row in
            if case .tools(let steps) = row { return steps.compactMap(\.lastTS).max() }
            return row.lastTS
        }.max()
    }

    /// Claude Code writes a recap each time an idle session is looked at again: several in a row (nothing else
    /// between) are one line, like the background tasks' reports (2026-10-31: three While You Were Away lines stacked up).
    /// The line keeps the first recap's id, so it stays put as more arrive.
    static func foldRecaps(_ lines: [ChatLine]) -> [ChatLine] {
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count)
        var run: [Item] = []
        func flush() {
            if run.count == 1 { out.append(.row(.recap(run[0]))) }
            if run.count > 1 { out.append(.recaps(id: "rc-" + run[0].id, items: run)) }
            run = []
        }
        for line in lines {
            if case .row(.recap(let i)) = line.content { run.append(i); continue }
            flush()
            out.append(line)
        }
        flush()
        return out
    }

    /// The newest recap shown open, in full, as the chat's last line (#1360): in the flow with the agent's words, so it
    /// scrolls with them and never covers them. Only while it is the last line and not closed (`pending`); the earlier
    /// recaps folded into the same line stay a one-line chip above it.
    struct OpenRecap: Equatable {
        /// The line drawn open (the folded line's id, or the single recap's).
        let line: String
        /// The recaps before it in the same line, oldest first; empty for a single recap.
        let earlier: [Item]
        let newest: Item
    }

    static func openRecap(_ lines: [ChatLine], pending: Item?) -> OpenRecap? {
        guard let pending, let last = lastOfChat(lines) else { return nil }
        switch last.content {
        case .row(.recap(let i)) where i.id == pending.id:
            return OpenRecap(line: last.id, earlier: [], newest: i)
        case .recaps(_, let items) where items.last?.id == pending.id:
            return OpenRecap(line: last.id, earlier: Array(items.dropLast()), newest: pending)
        default:
            return nil
        }
    }

    /// Claude Code's "API Error: …" answers and the hub's API error notices become error cards; the same error
    /// again right after, with nothing but a retry ("Continue") between, folds into the first with a count.
    static func foldAPIErrors(_ lines: [ChatLine]) -> [ChatLine] {
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count)
        #if os(iOS)
        var receiptInput: Int?
        var clearedReceipts: Set<ChatQuestionReadTarget> = []
        #endif
        for original in lines {
            #if os(iOS)
            var line = original
            if let receipt = line.questionRead, clearedReceipts.contains(receipt) {
                line.questionRead = nil
                line.questionReadSpan = nil
            }
            #else
            let line = original
            #endif
            guard case .row(let r) = line.content, let item = r.errorCandidate, let info = APIErrorInfo.parse(item.text) else {
                #if os(iOS)
                if line.questionRead != nil, line.questionReadPart == nil { receiptInput = out.count }
                #endif
                out.append(line)
                continue
            }
            #if os(iOS)
            // A model error replaces the answer. Its input is no longer an eligible jump target.
            if let receipt = line.questionRead {
                clearedReceipts.insert(receipt)
                if let receiptInput, out.indices.contains(receiptInput), out[receiptInput].questionRead == receipt {
                    out[receiptInput].questionRead = nil
                }
            }
            #endif
            if let last = out.lastIndex(where: { if case .apiError = $0.content { true } else { false } }),
               case .apiError(let first, let prev, let n) = out[last].content, prev.signature == info.signature,
               out[(last + 1)...].allSatisfy(isRetry) {
                out.removeSubrange((last + 1)...)
                let opening = out[last].exchangeOpening
                out[last] = .apiError(item: first, info: info, count: n + 1)
                out[last].exchangeOpening = opening
                continue
            }
            var error = ChatLine.apiError(item: item, info: info, count: 1)
            error.exchangeOpening = line.exchangeOpening
            out.append(error)
        }
        return out
    }

    private func inputActivity(_ row: ChatRow, live: Bool, replies: [ChatRow] = [], trailing: [ChatRow] = [],
                               following: ChatBlock? = nil) -> ChatLine {
        var line = ChatLine.row(row)
        guard collaborationRoles, case .user(let item) = row,
              let source = MessageSource.of(item), source.isCollaborationRole else { return line }
        let stopped = !live && (Self.interrupted(replies, trailing: trailing, following: following)
            || APIErrorInfo.parse(replies.last(where: { $0.errorCandidate != nil })?.errorCandidate?.text) != nil)
        let model = replies.reversed().lazy.flatMap(Self.transcriptItems).first { $0.model != nil }?.model
        line.supervisionActivity = SupervisionActivity(item: item, status: live ? .processing : stopped ? .stopped : .handled,
                                                       modelName: Fmt.model(model).map(replyModelName), sourceConversation: source.conversationID)
        return line
    }

    static func isRetry(_ line: ChatLine) -> Bool {
        guard case .row(.user(let i)) = line.content else { return false }
        let t = (i.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return ["继续", "重试", "再试一次", "continue", "retry", "go on", "続けて", "続行", "再試行", "もう一度"].contains(t) // i18n-ignore
    }

    /// Open work lines get their steps as lines of their own and a Collapse line after the last.
    func unfold(_ lines: [ChatLine], streaming: Bool = false, deferReports: Bool = false) -> [ChatLine] {
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count)
        var index = lines.startIndex
        while index < lines.endIndex {
            let line = lines[index]
            index += 1
            if let processLayout, let exchange = line.processExchange {
                let start = index - 1
                while index < lines.endIndex, lines[index].processExchange == exchange { index += 1 }
                out += processRows(lines[start..<index], layout: processLayout, streaming: streaming)
                continue
            }
            if case .row(.thinking) = line.content, processLayout?.shows(.thinking) == false { continue }
            if deferReports {
                switch line.content {
                case .supervision, .backgroundFold:
                    out.append(line)
                    continue
                default: break
                }
            }
            if case .supervision(let id, let trace, _, let source) = line.content {
                out.append(line)
                if openSupervision.contains(id) != defaultSupervisionOpen {
                    out += expandedRound(trace, source: source, activity: line.supervisionActivity, streaming: streaming)
                }
            } else if case .backgroundGroup(let id, let members, _, _) = line.content {
                out.append(line)
                if openSupervision.contains(id) != defaultSupervisionOpen {
                    for member in members {
                        switch member {
                        case .round(let round):
                            if case .supervision(_, let trace, _, let source) = round.content {
                                out += expandedRound(trace, source: source, activity: round.supervisionActivity, streaming: streaming)
                            } else {
                                var child = round
                                child.inFoldedRound = true
                                out.append(child)
                            }
                        case .serverFold(let item):
                            out += backgroundFoldChildren(item, streaming: streaming)
                        case .feed(let item):
                            var child = ChatLine.feed(item)
                            child.inFoldedRound = true
                            out.append(child)
                        }
                    }
                }
            } else if case .backgroundFold(let item) = line.content {
                out.append(line)
                if openSupervision.contains(line.id) != defaultSupervisionOpen {
                    out += backgroundFoldChildren(item, streaming: streaming)
                }
            } else {
                appendUnfolded(line, to: &out)
            }
        }
        return out
    }

    /// A page of background history bypasses `lines`, so reapply its prompt boundary before showing details.
    private func reportDetail(_ line: ChatLine) -> ChatLine {
        guard phoneProcess, case .row(.user(let item)) = line.content else { return line }
        var detail = Self.hidingPrompt(line)
        if MessageSource.of(item)?.kind == "scheduled_task" { detail.hidesPrompt = true }
        if detail.hidesPrompt { detail.compactSourceLabel = nil }
        return detail
    }

    /// Expands one quiet or background round's trace when its header is open; a supervision round shows its raw input,
    /// a background round its source block (`hidesPrompt`).
    private func expandedRound(_ trace: [ChatLine], source: MessageSource?, activity: SupervisionActivity?,
                               streaming: Bool) -> [ChatLine] {
        let raw = trace.compactMap { child -> ChatLine? in
            if let input = activity, child.id == input.item.id { return nil }
            let detail = reportDetail(child)
            if source == nil, !(phoneProcess && detail.hidesPrompt), case .row(.user(let item)) = detail.content {
                return .supervisionInput(item)
            }
            return detail
        }
        return unfold(raw, streaming: streaming).map { child in
            var child = child
            child.inFoldedRound = true
            return child
        }
    }

    /// Lazily loaded children of one server-side background fold: loading/error/load-more rows, or its expanded items
    /// rendered with existing chat rows (work lines stay collapsed by default, inner work folds expand in session memory).
    private func backgroundFoldChildren(_ fold: Item, streaming: Bool) -> [ChatLine] {
        guard fold.fold?.isBackground == true else { return [] }
        switch backgroundFoldStates[fold.id] {
        case .some(.loaded(let loaded)):
            var children: [ChatLine] = []
            if !loaded.items.isEmpty {
                let blocks = ChatBlock.build(ChatStore.buildRows(loaded.items))
                var builder = self
                builder.foldSupervision = false
                builder.foldBackground = false
                builder.timelinePolicy = nil
                builder.timelineEntries = []
                builder.main = false
                builder.childPlaces = []
                builder.childSessions = [:]
                builder.historyComplete = true
                let flat = Self.foldRecaps(Self.foldAPIErrors(builder.flatLines(blocks, live: nil, streaming: false)))
                children += builder.unfold(flat, streaming: false).map { child in
                    var child = reportDetail(child)
                    child.inFoldedRound = true
                    child.backgroundFoldParentID = fold.id
                    return child
                }
            }
            if loaded.more, let next = loaded.nextFrom {
                var more = ChatLine.backgroundFoldStatus(id: fold.id + "-more", fold: fold, notice: .more(nextFrom: next))
                more.inFoldedRound = true
                more.backgroundFoldParentID = fold.id
                children.append(more)
            }
            return children
        case .some(.failed(let message)):
            var row = ChatLine.backgroundFoldStatus(id: fold.id + "-failed", fold: fold, notice: .failed(message))
            row.inFoldedRound = true
            row.backgroundFoldParentID = fold.id
            return [row]
        case .some(.loading), .none:
            var row = ChatLine.backgroundFoldStatus(id: fold.id + "-loading", fold: fold, notice: .loading)
            row.inFoldedRound = true
            row.backgroundFoldParentID = fold.id
            return [row]
        }
    }

    private var defaultSupervisionOpen: Bool {
        openAllSupervision || (!phoneProcess && timelinePolicy?.initialDisclosure == .expanded)
    }

    /// A layout can choose where a movable record goes; it cannot grant permission to move it.
    /// Read only the current projection's evidence so an update of the same ID can clear a lock.
    private static func movable(_ entry: TimelineEntryMeta) -> Bool {
        !entry.id.rawValue.isEmpty && entry.eligibility == .movable && entry.lockReason == nil
            && UIPlacementTimelinePolicy.isConfigurable(entry.classId)
    }

    /// Display locks can outlive the layout that requested them. Keep one sorted prefix maximum
    /// per locked span, not one value per sequence number. A round or server fold may straddle a lock.
    private struct PhoneTranscriptLocks {
        private var spans: [(start: Int64, through: Int64)] = []

        init(_ entries: [TimelineEntryMeta], relaysOnly: Bool = false) {
            for entry in entries where entry.anchor.sourceKind == .transcript {
                let anchor = entry.anchor
                guard let start = anchor.seq ?? anchor.throughSeq else { continue }
                let end = anchor.throughSeq ?? start
                if !ChatLines.movable(entry) || anchor.seq == nil || start <= 0 || start > end
                    || (relaysOnly && entry.classId != .conversationRelay) {
                    spans.append((min(start, end), max(start, end)))
                }
            }
            spans.sort { $0.start < $1.start }
            for i in spans.indices.dropFirst() {
                spans[i].through = max(spans[i - 1].through, spans[i].through)
            }
        }

        func overlaps(_ items: [Item]) -> Bool {
            guard !spans.isEmpty, let first = items.first else { return false }
            var low = first.seq, high = first.seq
            for item in items {
                low = min(low, item.seq)
                high = max(high, item.seq, item.fold?.throughSeq ?? item.seq)
            }
            var left = 0, right = spans.count
            while left < right {
                let mid = (left + right) / 2
                if spans[mid].start <= Int64(high) { left = mid + 1 } else { right = mid }
            }
            return left > 0 && spans[left - 1].through >= Int64(low)
        }
    }

    /// Finds the authoritative transcript `TimelineEntryMeta` overlapping a candidate round's sequence span.
    private static func matchingTimelineMeta(for evidence: [Item],
                                             in entries: [TimelineEntryMeta]) -> TimelineEntryMeta? {
        guard !entries.isEmpty, let minSeq = evidence.map(\.seq).min(),
              let maxSeq = evidence.map({ max($0.seq, $0.fold?.throughSeq ?? $0.seq) }).max() else { return nil }
        let low = Int64(minSeq)
        let high = Int64(maxSeq)
        // Prefer any locked_outside/protected/unknown record overlapping the span so fail-visible always wins.
        var matchedMovable: TimelineEntryMeta?
        for entry in entries where entry.anchor.sourceKind == .transcript {
            let start = entry.anchor.seq ?? entry.anchor.throughSeq
            let end = entry.anchor.throughSeq ?? entry.anchor.seq
            guard let start, let end, start <= high && end >= low else { continue }
            if entry.eligibility != .movable || entry.lockReason != nil
                || entry.classId == .protected || entry.classId == .unknownValue {
                return entry
            }
            if matchedMovable == nil { matchedMovable = entry }
        }
        return matchedMovable
    }

    /// Finds the authoritative feed `TimelineEntryMeta` matching `item.id`. Fails closed on locked/protected/unknown.
    private static func matchingFeedTimelineMeta(for item: FeedItem,
                                                 in entries: [TimelineEntryMeta]) -> TimelineEntryMeta? {
        guard !entries.isEmpty else { return nil }
        var matchedMovable: TimelineEntryMeta?
        for entry in entries where entry.anchor.sourceKind == .feed && entry.anchor.itemId?.rawValue == item.id {
            if entry.eligibility != .movable || entry.lockReason != nil
                || entry.classId == .protected || entry.classId == .unknownValue {
                return entry
            }
            if matchedMovable == nil { matchedMovable = entry }
        }
        return matchedMovable
    }

    /// Coalesces consecutive non-user background activity between real user exchanges (and at the end) into one compact
    /// summary row with total count and category breakdown. Server background folds always group; client background
    /// rounds and automated inbox/routed feed receipts group when default background folding is on. Expanded group
    /// children (`inFoldedRound`) are carried along untouched.
    static func groupBackgroundActivity(_ lines: [ChatLine], enabled: Bool, open: Set<String> = [],
                                        openAll: Bool = false,
                                        timelinePolicy: UIPlacementTimelinePolicy? = nil,
                                        timelineEntries: [TimelineEntryMeta] = [],
                                        feedEvidence: FeedEvidence? = nil) -> [ChatLine] {
        let defaultOpen = openAll || timelinePolicy?.initialDisclosure == .expanded
        func isAutomatedFeed(_ item: FeedItem) -> Bool {
            item.sentByPersona && !item.relayedAnswer
        }
        func feedCategory(_ item: FeedItem) -> BackgroundFoldCategory {
            item.inboxForwardStatus != nil || (item.text ?? "").hasPrefix("Inbox auto-forward (")
                ? .autoForward : .autoRouted
        }
        func lineTimelineClass(_ line: ChatLine) -> TimelineEntryClass? {
            switch line.content {
            case .supervision:
                return line.timelineClass ?? line.backgroundCategory?.timelineClass
            case .backgroundFold(let item):
                if let policy = timelinePolicy,
                   let meta = matchingTimelineMeta(for: [item], in: timelineEntries) {
                    return policy.assess(meta).classId
                }
                let categories = (item.fold?.categories ?? []).filter { $0.count > 0 }
                if categories.count == 1, let only = categories.first {
                    return BackgroundFoldCategory(kind: only.kind).timelineClass
                }
                return nil
            case .feed(let item):
                if let policy = timelinePolicy {
                    return matchingFeedTimelineMeta(for: item, in: timelineEntries)
                        .flatMap { policy.assess($0).classId }
                }
                return feedCategory(item).timelineClass
            case .backgroundGroup(_, let members, _, _):
                var shared: TimelineEntryClass?
                for member in members {
                    let memberClass: TimelineEntryClass?
                    switch member {
                    case .round(let r):
                        memberClass = r.timelineClass ?? r.backgroundCategory?.timelineClass
                    case .feed(let item):
                        if let policy = timelinePolicy {
                            memberClass = matchingFeedTimelineMeta(for: item, in: timelineEntries)
                                .flatMap { policy.assess($0).classId }
                        } else {
                            memberClass = feedCategory(item).timelineClass
                        }
                    case .serverFold(let item):
                        if let policy = timelinePolicy,
                           let meta = matchingTimelineMeta(for: [item], in: timelineEntries) {
                            memberClass = policy.assess(meta).classId
                        } else {
                            let categories = (item.fold?.categories ?? []).filter { $0.count > 0 }
                            memberClass = categories.count == 1
                                ? BackgroundFoldCategory(kind: categories[0].kind).timelineClass : nil
                        }
                    }
                    guard let memberClass else { return nil }
                    if let existing = shared {
                        if existing != memberClass { return nil }
                    } else {
                        shared = memberClass
                    }
                }
                return shared
            default:
                return nil
            }
        }
        func isGroupable(_ line: ChatLine) -> Bool {
            guard !line.inFoldedRound else { return false }
            switch line.content {
            case .backgroundGroup: return true
            case .backgroundFold: return true
            case .supervision: return enabled && line.backgroundCategory != nil
            case .feed(let item):
                guard enabled && isAutomatedFeed(item) else { return false }
                if let feedEvidence { return feedEvidence.allows(item, policy: timelinePolicy) }
                if let timelinePolicy {
                    guard let meta = matchingFeedTimelineMeta(for: item, in: timelineEntries),
                          case .inside = timelinePolicy.assess(meta) else { return false }
                    return true
                }
                return true
            default: return false
            }
        }
        func canJoin(_ candidate: ChatLine, run: [ChatLine]) -> Bool {
            guard let first = run.first else { return true }
            guard let grouping = timelinePolicy?.grouping else { return true }
            switch grouping {
            case .adjacent: return true
            case .sameClass:
                guard let a = lineTimelineClass(first), let b = lineTimelineClass(candidate) else { return false }
                return a == b
            case .single, .unknown: return false
            }
        }
        func members(of lines: [ChatLine]) -> [BackgroundFoldMember] {
            var out: [BackgroundFoldMember] = []
            for line in lines {
                switch line.content {
                case .backgroundGroup(_, let existing, _, _):
                    // Merge the existing group's members, keeping feed entries already inside.
                    out += existing
                case .supervision:
                    out.append(.round(line))
                case .backgroundFold(let item):
                    out.append(.serverFold(item))
                case .feed(let item):
                    out.append(.feed(item))
                default:
                    break
                }
            }
            return out
        }
        func isLive(_ member: BackgroundFoldMember) -> Bool {
            if case .round(let line) = member, case .supervision(_, _, let live, _) = line.content { return live }
            return false
        }
        var out: [ChatLine] = []
        var index = 0
        while index < lines.count {
            let line = lines[index]
            if case .backgroundGroup(let id, _, _, _) = line.content,
               open.contains(id) != defaultOpen {
                // An open group's children follow it in the list; leave that unit intact.
                out.append(line)
                index += 1
                while index < lines.count, lines[index].inFoldedRound {
                    out.append(lines[index])
                    index += 1
                }
                continue
            }
            guard isGroupable(line) else {
                out.append(line)
                index += 1
                continue
            }
            var run: [ChatLine] = []
            while index < lines.count, isGroupable(lines[index]), canJoin(lines[index], run: run) {
                run.append(lines[index])
                index += 1
            }
            let only = run.count == 1 ? run[0] : nil
            if let only, case .feed = only.content {
                // A lone automated feed receipt keeps its existing line.
                out.append(only)
                continue
            }
            if let only, case .backgroundGroup = only.content {
                out.append(only)
                continue
            }
            let merged = members(of: run)
            let resolvedLive = merged.contains(where: isLive)
            let summary = BackgroundFoldSummary.make(members: merged, live: resolvedLive)
            func isOpen(_ id: String) -> Bool { open.contains(id) != defaultOpen }
            // Keep an existing group's id when a feed receipt beside it joins it, so the open state stays on the
            // same header and pass 1 expands the same id on every render.
            let existingIDs = run.compactMap { line -> String? in
                guard case .backgroundGroup(let id, _, _, _) = line.content else { return nil }
                return id
            }
            let id: String
            if let reopened = existingIDs.first(where: isOpen) {
                id = reopened
            } else if let existing = existingIDs.first {
                id = existing
            } else if let first = merged.first {
                switch first {
                case .round(let member): id = member.id
                case .serverFold(let item): id = item.id
                case .feed(let item): id = "feed-" + item.id
                }
            } else {
                id = line.id
            }
            out.append(.backgroundGroup(id: id, members: merged, live: resolvedLive, summary: summary))
            if isOpen(id) {
                // Existing members' children already follow their group in `lines`; only feed receipts folded in by
                // this pass still need a row, so an expanded group never hides them.
                for member in run {
                    if case .feed(let item) = member.content {
                        var child = ChatLine.feed(item)
                        child.inFoldedRound = true
                        out.append(child)
                    }
                }
            }
        }
        return out
    }

    func appendUnfolded(_ line: ChatLine, to out: inout [ChatLine]) {
        // A role-only exchange can still anchor a child session. If no child was placed, it has no work row.
        if collaborationRoles, case .work(_, let items, false, _, _) = line.content, items.isEmpty { return }
        out.append(line)
        if case .work(let id, let items, let live, _, _) = line.content, isOpen(id, live: live), !items.isEmpty {
            // The BeautifulUI style folds runs of tool calls into a line of chips; the others list every step.
            let plan = ChatPlan.card(in: items)
            let items = items.filter { !$0.isPlanResult }
            guard !items.isEmpty else { return }
            let stepsAt = out.count
            out += Self.gridAgents(chipRuns ? runLines(group: id, items: items, plan: plan)
                : items.enumerated().map { index, item in
                    .workStep(group: id, item: item, first: index == 0, plan: plan?.callID == item.id ? plan : nil)
                })
            if collaborationRoles {
                // A dispatch attempt stays with the execution trace, as a quiet role row the Web draws inside the fold.
                for index in stepsAt..<out.count {
                    guard case .workStep(_, .step(.call(let call)), _) = out[index].content,
                          let handle = CollaborationCall.handle(call) else { continue }
                    out[index].collaborationTrace = CollaborationCall(call, handle: handle)
                }
            }
            out.append(.workEnd(group: id, count: items.reduce(0) { n, item in
                if case .step(.folded(let f)) = item { n + (f.fold.map { $0.tools + $0.thoughts } ?? 1) } else { n + 1 }
            }, files: chipRuns ? Self.changedFiles(items) : [])) // the BeautifulUI style shows them
        }
    }

    /// Running and completed work lines both stay folded until the user opens them.
    func isOpen(_ work: String, live: Bool) -> Bool {
        openWork.contains(work) != openAll
    }

    /// An open work line's subagents launched one after another share one line, their cards in a grid under "Running
    /// 3 agents" (#5602, as the web); one alone stays a step of its own.
    static func gridAgents(_ steps: [ChatLine]) -> [ChatLine] {
        var out: [ChatLine] = []
        var run: [(group: String, call: ToolCall, first: Bool, line: ChatLine)] = []
        func flush() {
            if run.count > 1 {
                out.append(.agents(group: run[0].group, calls: run.map(\.call), first: run[0].first, alone: false))
            } else {
                out += run.map(\.line)
            }
            run = []
        }
        for line in steps {
            if case .workStep(let group, .step(.call(let c)), let first) = line.content, SubagentCard.isAgent(c) {
                run.append((group, c, first, line))
                continue
            }
            flush()
            out.append(line)
        }
        flush()
        return out
    }

    /// The files a work line's edits and writes changed, in the order first touched, with the lines added and removed
    /// (the counts its diffs show, `ToolDiffMemo`). Failed edits changed nothing and are left out.
    static func changedFiles(_ items: [WorkItem]) -> [ChangedFile] {
        var out: [ChangedFile] = []
        for item in items {
            guard case .step(.call(let c)) = item, !c.isError,
                  ["Edit", "MultiEdit", "Write", "NotebookEdit"].contains(ToolPresentation.baseName(c.name)),
                  let path = c.input["file_path"]?.string ?? c.input["notebook_path"]?.string, !path.isEmpty else { continue }
            let d = ToolRunSummary.diff(c)
            if let n = out.firstIndex(where: { $0.path == path }) {
                out[n].adds += d.adds
                out[n].dels += d.dels
            } else {
                out.append(ChangedFile(path: path, adds: d.adds, dels: d.dels))
            }
        }
        return out
    }

    /// An open work line's steps: two or more tool calls in a row fold into one line of chips (`ToolRunRow`); opened,
    /// their rows follow it, one lazy line per call as before. Thoughts, notices and words stay lines of their own, and
    /// so does a call that went to the background: its row says how the task went (Background · Done).
    func runLines(group: String, items: [WorkItem], plan: ChatPlan?) -> [ChatLine] {
        var out: [ChatLine] = []
        for piece in runs(items, planCallID: plan?.callID) {
            switch piece {
            case .item(let n):
                let item = items[n]
                out.append(.workStep(group: group, item: item, first: n == 0, plan: plan?.callID == item.id ? plan : nil))
            case .run(let calls, let start, let key):
                guard calls.count > 1 else {
                    out.append(.workStep(group: group, item: .step(.call(calls[0])), first: start == 0))
                    continue
                }
                let id = group + "/run-" + key
                let open = isRunOpen(id)
                out.append(.toolRun(id: id, calls: calls, open: open, first: start == 0))
                if open { out += calls.map { .workStep(group: group, item: .step(.call($0)), first: false) } }
            }
        }
        return out
    }

    /// A work line's steps cut into runs of calls that fold together and the steps between them.
    private enum RunPiece { case item(Int), run([ToolCall], start: Int, key: String) }

    /// Each run's key is its first call's id, except the first run of a stretch of calls, which takes the stretch's
    /// first call: a call that goes to the background leaves its run (its row says how the task went), and when it was
    /// the first one the run went on under a new id and an opened run closed (#5602). Now it keeps the id it had.
    private func runs(_ items: [WorkItem], planCallID: String?) -> [RunPiece] {
        var out: [RunPiece] = []
        var run: [ToolCall] = []
        var runStart = 0
        var stretch: String? // the first call of the calls in a row so far, until a run takes it
        var inStretch = false
        func flush() {
            guard let first = run.first else { return }
            if run.count > 1 {
                out.append(.run(run, start: runStart, key: stretch ?? first.id))
                stretch = nil
            } else {
                out.append(.run(run, start: runStart, key: first.id))
            }
            run = []
        }
        for (n, item) in items.enumerated() where !item.isPlanResult {
            guard case .step(.call(let c)) = item else {
                flush()
                stretch = nil
                inStretch = false
                out.append(.item(n))
                continue
            }
            if !inStretch { stretch = c.id }
            inStretch = true
            // Keep subagent cards and tappable plan rows out of grouped tool runs.
            if foldsIntoRun(c), !SubagentCard.isAgent(c), c.id != planCallID,
               !(collaborationRoles && CollaborationCall.handle(c) != nil),
               ToolPresentation.baseName(c.name) != "TodoWrite" {
                if run.isEmpty { runStart = n }
                run.append(c)
                continue
            }
            flush()
            out.append(.item(n))
        }
        flush()
        return out
    }

    func isRunOpen(_ id: String) -> Bool { openRuns.contains(id) != openAllRuns }

    /// The run line (`runLines`) a call is folded into, if it is.
    func runID(holding call: String, group: String, items: [WorkItem]) -> String? {
        for case .run(let calls, _, let key) in runs(items, planCallID: ChatPlan.card(in: items)?.callID) where calls.count > 1 && calls.contains(where: { $0.id == call }) {
            return group + "/run-" + key
        }
        return nil
    }

    static func viewed(_ id: String, _ work: [WorkItem]) -> [ChatLine] {
        let images = ViewedImages.of(work)
        return images.isEmpty ? [] : [.viewed(id: id, images: images)]
    }

    static func toolViews(_ id: String, _ work: [WorkItem]) -> [ChatLine] {
        let views = ToolViews.of(work)
        return views.isEmpty ? [] : [.toolViews(id: id, views: views)]
    }

    static func photos(_ rows: [ChatRow]) -> [Item] {
        rows.compactMap { r -> Item? in
            if case .image(let i) = r, i.role == "user", i.toolUseID == nil, i.image != nil { return i }
            return nil
        }
    }

    /// A compaction (`Item.compact`), as a work line holds it.
    static func isCompaction(_ w: WorkItem) -> Bool {
        if case .step(.thought(let i)) = w, i.compact != nil { return true }
        return false
    }

    private func isWorkAfterNarration(_ row: ChatRow) -> Bool {
        switch row {
        case .tools(let steps):
            return steps.contains { step in
                if case .planResult = step { return false }
                guard collaborationRoles, case .call(let call) = step else { return true }
                return CollaborationCall.handle(call) == nil
            }
        case .thinking(let item): return !(item.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .notice(let item): return item.compact == nil && !SubagentDelivery.isWake(row) && !Self.isEnglishInterrupt(row)
        default: return false
        }
    }

    /// Preserve one work disclosure per exchange and the order of the role rows around its first ordinary step.
    private func activityLines(_ items: [WorkItem]) -> (work: [WorkItem], collaboration: [ChatLine], workOffset: Int?) {
        guard collaborationRoles else { return (items, [], nil) }
        var work: [WorkItem] = []
        var collaboration: [ChatLine] = []
        var workOffset: Int?
        for item in items {
            // Only a successful spawn stands for its launched child. Plans, Agent starts and failed spawns stay in the
            // work summary, where the expanded trace draws them as quiet role rows (the Web's `isStandaloneCollaboration`).
            if case .step(.call(let call)) = item, CollaborationCall.isStandalone(call),
               let handle = CollaborationCall.handle(call) {
                collaboration.append(.collaboration(call, handle: handle))
            } else {
                if workOffset == nil { workOffset = collaboration.count }
                work.append(item)
            }
        }
        return (work, collaboration, workOffset)
    }

    /// ChatStore leaves the hub's localized English interruption in the exchange's ordered rows; the CJK notices
    /// arrive as trailing rows. Both forms are the transcript's interrupt notice (`isTurnInterrupt`).
    private static func isEnglishInterrupt(_ row: ChatRow) -> Bool {
        if case .notice(let item) = row { return item.modelRefusal == nil && isTurnInterrupt(item) }
        return false
    }

    private static func interrupted(_ rows: [ChatRow], trailing: [ChatRow], following: ChatBlock?) -> Bool {
        let notice = trailing.last { row in
            if case .notice(let item) = row { return item.modelRefusal == nil && isTurnInterrupt(item) }
            return false
        }
        let stop = [notice, rows.last(where: isEnglishInterrupt)].compactMap { row -> Int? in
            if case .notice(let item)? = row { return item.seq }
            return nil
        }.max()
        guard let stop else { return false }
        let nextRow: ChatRow?
        switch following {
        case .row(let row): nextRow = row
        case .turn(let turn): nextRow = turn.ordered.first ?? turn.trailing.first
        case nil: nextRow = nil
        }
        let nextSequence = nextRow.flatMap { transcriptItems($0).first?.seq }
        func followsStop(_ item: Item) -> Bool { item.seq >= stop }
        func resultFollowsStop(_ item: Item) -> Bool {
            // A result can be attached to this call even when it arrived in a later exchange.
            followsStop(item) && (nextSequence.map { item.seq < $0 } ?? true)
        }
        return !rows.contains { row in
            guard case .tools(let steps) = row else {
                return !isEnglishInterrupt(row) && transcriptItems(row).contains(where: followsStop)
            }
            return steps.contains { step in
                switch step {
                case .call(let call):
                    return followsStop(call.use) || call.result.map(resultFollowsStop) == true
                        || call.results.contains(where: resultFollowsStop)
                case .thought(let item), .folded(let item), .planResult(let item): return followsStop(item)
                }
            }
        }
    }

    /// What a work line folds from these rows: tools, thoughts, notices and the agent's words.
    static func workItems(_ rows: [ChatRow]) -> [WorkItem] {
        var items: [WorkItem] = []
        for r in rows {
            switch r {
            case .thinking(let i):
                if !(i.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { items.append(.step(.thought(i))) }
            case .tools(let steps): items += steps.map { .step($0) }
            case .notice(let i):
                if !SubagentDelivery.isWake(r) { items.append(.step(.thought(i))) }
            case .assistant(let i): items.append(.text(i))
            default: break
            }
        }
        return items
    }

    /// A turn cut at each message: (message, what came after it until the next one).
    static func segments(_ ordered: [ChatRow]) -> [(user: ChatRow?, rows: [ChatRow])] {
        var out: [(user: ChatRow?, rows: [ChatRow])] = []
        var user: ChatRow?
        var rows: [ChatRow] = []
        var started = false
        for r in ordered {
            if case .user = r {
                if started { out.append((user, rows)) }
                user = r
                rows = []
            } else {
                rows.append(r)
            }
            started = true
        }
        if started { out.append((user, rows)) }
        return out
    }
}

/// A file a work line changed: its path and the lines added and removed.
nonisolated struct ChangedFile: Hashable, Sendable {
    var path: String
    var adds: Int
    var dels: Int
}

extension ChatLines {
    // MARK: The assistant's feed

    /// The normal cards read their state from the stores. The phone trace also uses the kind, provenance,
    /// timestamp and contents of a receipt. A push can replace those in place without changing the id.
    enum FeedKey: Equatable {
        case cards([String])
        case phone([FeedItem], process: Bool, activity: Bool)
    }

    static func feedKey(_ feed: [FeedItem], phoneProcess: Bool = false, phoneActivity: Bool = false) -> FeedKey {
        phoneProcess || phoneActivity ? .phone(feed, process: phoneProcess, activity: phoneActivity) : .cards(feed.map(\.id))
    }

    /// U7 causal fields of the drawn feed for the cached lines key: an anchor, turn, sequence, epoch or timestamp change
    /// rebuilds the lines even when the feed ids stay the same.
    static func causalFeedKey(_ feed: [FeedItem]) -> [String] {
        feed.map { item in
            let seq = item.causalSeq.map(String.init) ?? ""
            let epoch = item.causalEpoch.map(String.init) ?? ""
            return "\(item.id)|\(item.afterItemID ?? "")|\(item.turnID ?? "")|\(seq)|\(epoch)|\(item.at.timeIntervalSince1970)"
        }
    }

    /// Live U7 ordering inputs for `mergeFeed`: the loaded transcript items, the conversation's live timeline state and
    /// the current settled, error, has-more, inclusive clear-floor and before-clear flags.
    struct U7Context {
        var items: [Item] = []
        var timeline: U7.LiveTimeline? = nil
        var settled = false
        var error = false
        var hasMore = false
        var clearFloor: Int64? = nil
        var beforeClear = false
        var transcriptAuthoritative = true
        /// Per-card live WebSocket provenance of the cached feed, so a rebuilt timeline keeps live-only post-clear
        /// cards distinct from loaded pre-clear rows.
        var liveCardIDs: Set<String> = []
        /// Complete cached feed of the conversation (including cards hidden from the drawn feed, such as receipts or
        /// silent-round activity) used to rebuild the timeline's causal state; nil falls back to the drawn feed.
        var stateFeed: [FeedItem]? = nil
    }

    /// The feed items an assistant conversation draws (#8237, docs/assistant/unified-entry.md "Receipts"): a task's card
    /// comes once, when it is handed out, and updates in place; how it goes on (a receipt for each stretch of work, its
    /// Agent's reports, its reviews) is its row in Needs You / In Progress, never another card. The hub keeps writing
    /// them all: the tray reads them, and a hub-side reader (the "Today" card) still does.
    static func drawnFeed(_ feed: [FeedItem]) -> [FeedItem] {
        feed.filter { $0.kind != .receipt && $0.kind != .report && $0.kind != .review }
    }

    /// When the oldest loaded transcript item happened (mirrors Web `loadedFrom` in `web/src/lib/feed.ts`); nil when
    /// no loaded item carries a meaningful timestamp.
    static func loadedFrom<S: Sequence>(_ items: S) -> Date? where S.Element == Item {
        items.lazy.compactMap(\.ts).first(where: \.isMeaningful)
    }

    struct FeedWindow: Equatable {
        var holdUnanchored: Bool
        var earliest: Date?
    }

    /// Whether to hold unanchored assistant feed cards and what timestamp cutoff clips historical cards.
    /// Mirrors Web `holdUnanchoredFeed` (`web/src/views/shell/chat/ChatView.tsx`) and `loadedFrom` (`web/src/lib/feed.ts`),
    /// and evaluates against the generation-matched transcript blocks snapshot on iOS: while the initial authoritative
    /// read is in flight (including disk-cache previews, unanchored incremental pushes, and in-flight async rebuilds),
    /// feed cards stay withheld so `TodayCard` does not briefly flash and disappear before the anchored transcript
    /// lands. Once `loadedOnce && anchored` is true—or once an unanchored read has settled into an offline/failed or
    /// degraded-fallback state (`settledUnanchored`)—available feed cards render against the safe window.
    static func feedWindow(
        assistant: Bool,
        viewingBranchHistory: Bool,
        loadedOnce: Bool,
        hasMore: Bool,
        reloadingHistory: Bool,
        earliestTimestamp: Date?,
        anchored: Bool = true,
        settledUnanchored: Bool = false
    ) -> FeedWindow {
        guard assistant, !viewingBranchHistory else {
            return FeedWindow(holdUnanchored: false, earliest: nil)
        }
        guard (loadedOnce && anchored) || settledUnanchored else {
            return FeedWindow(holdUnanchored: true, earliest: nil)
        }
        guard hasMore || reloadingHistory else {
            return FeedWindow(holdUnanchored: false, earliest: nil)
        }
        guard let anchor = earliestTimestamp else {
            return FeedWindow(holdUnanchored: !settledUnanchored, earliest: nil)
        }
        return FeedWindow(holdUnanchored: false, earliest: hasMore ? anchor : nil)
    }

    static func feedWindow<S: Collection>(
        assistant: Bool,
        viewingBranchHistory: Bool,
        loadedOnce: Bool,
        hasMore: Bool,
        reloadingHistory: Bool,
        items: S,
        anchored: Bool = true,
        settledUnanchored: Bool = false
    ) -> FeedWindow where S.Element == Item {
        feedWindow(
            assistant: assistant,
            viewingBranchHistory: viewingBranchHistory,
            loadedOnce: loadedOnce,
            hasMore: hasMore,
            reloadingHistory: reloadingHistory,
            earliestTimestamp: loadedFrom(items),
            anchored: anchored,
            settledUnanchored: settledUnanchored
        )
    }

    /// Finish the same transcript projection for live updates and reloaded history. A phone disclosure is
    /// assembled only after the silent-activity split and before opening any of its reports.
    func assistantTimeline(_ lines: [ChatLine], feed: [FeedItem], earliest: Date? = nil,
                           compactBackgroundSources: Bool = false, evidence: FeedEvidence,
                           streaming: Bool = false, u7: U7Context? = nil) -> [ChatLine] {
        guard phoneProcess else {
            let merged = Self.mergeFeed(lines, feed, earliest: earliest, compactBackgroundSources: compactBackgroundSources, u7: u7)
            let dated = Self.daySections(Self.quickResults(merged))
            guard foldBackground || timelinePolicy != nil else { return dated }
            return Self.groupBackgroundActivity(dated, enabled: true, open: openSupervision, openAll: openAllSupervision,
                                                timelinePolicy: timelinePolicy, timelineEntries: timelineEntries + evidence.entries,
                                                feedEvidence: phoneActivity ? evidence : nil)
        }
        let records = Set(feed.lazy.filter { item in
            (item.kind == .answered || item.relayedAnswer || item.sentByPersona)
                && evidence.allows(item, policy: timelinePolicy)
        }.map(\.id))
        let merged = Self.mergeFeed(lines, feed, earliest: earliest, compactBackgroundSources: compactBackgroundSources,
                                    u7: u7, processRecords: records)
        let quick = Self.quickResults(merged)
        if records.isEmpty, !quick.contains(where: { line in
            switch line.content {
            case .supervision, .backgroundGroup, .backgroundFold: true
            default: false
            }
        }) { return Self.daySections(quick) }
        return phoneWork(quick, records: records, streaming: streaming)
    }

    /// Feed reads request metadata by capability, even when no layout has been adopted. An absent
    /// record on a legacy feed is not the same as an invalid or conflicting record for this item.
    func feedEvidence(_ entries: [TimelineEntryMeta]) -> FeedEvidence {
        FeedEvidence(entries, enabled: phoneProcess || phoneActivity, pending: activePending)
    }

    struct FeedEvidence {
        let entries: [TimelineEntryMeta]
        fileprivate let enabled: Bool
        private let pending: BackgroundFoldPending?
        private var byItem: [String: TimelineEntryMeta] = [:]
        private var conflicts: Set<String> = []

        fileprivate init(_ entries: [TimelineEntryMeta], enabled: Bool, pending: BackgroundFoldPending?) {
            self.entries = entries
            self.enabled = enabled
            self.pending = pending
            guard enabled else { return }
            var anchors: [TimelineEntryID: String] = [:]
            for entry in entries {
                let id = entry.anchor.itemId?.rawValue ?? ""
                if let previous = anchors.updateValue(id, forKey: entry.id), previous != id {
                    conflicts.insert(previous)
                    conflicts.insert(id)
                }
                if let previous = byItem.updateValue(entry, forKey: id), previous != entry {
                    conflicts.insert(id)
                }
            }
        }

        func allows(_ item: FeedItem, policy: UIPlacementTimelinePolicy? = nil) -> Bool {
            guard enabled else { return true }
            guard !item.id.isEmpty, !conflicts.contains(item.id), !item.failed, !item.turnInterrupted,
                  !item.interrupted, item.receiptError?.isEmpty != false, item.pendingCard == nil else { return false }
            if let entry = byItem[item.id] {
                guard entry.anchor.sourceKind == .feed, ChatLines.movable(entry) else { return false }
                switch (item.kind, entry.classId) {
                case (.routed, .settledDispatch), (.routed, .inboxAutoForward), (.task, .settledDispatch),
                     (.answered, .answeredReceipt): break
                default: return false
                }
                if let policy, !policy.assess(entry).isInside { return false }
            } else if !entries.isEmpty || policy != nil {
                return false
            }
            if let status = item.inboxForwardStatus, !["forwarded", "queued", "resumed"].contains(status) { return false }
            if item.kind == .answered, item.answer?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != false,
               !item.answeredItems.contains(where: { !$0.answer.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }) { return false }
            let body = item.body
            if let id = body?["interaction_id"]?.string, pending?.interactionIDs.contains(id) == true { return false }
            if let id = body?["tool_use_id"]?.string, pending?.toolUseIDs.contains(id) == true { return false }
            if let id = body?["plan_id"]?.string, pending?.planIDs.contains(id) == true { return false }
            if let state = body?["state"], !["done", "completed", "accepted", "answered", "auto_done", "cancelled"].contains(state.string ?? "") { return false }
            if item.sentByPersona && body?["relay"]?.string == "answer" { return false }
            if body?["owner_reference"] != nil { return false }
            return !["still_running", "needs_user", "owner_action", "owner_quoted", "owner_subscribed", "owner_referenced"]
                .contains { body?[$0]?.bool == true }
        }
    }

    /// A real work header and its lazy rows are a unit, regardless of disclosure state. Only an uninterrupted
    /// stretch of settled records can join it. In particular, a second work id belongs to another exchange.
    private func phoneWork(_ lines: [ChatLine], records: Set<String>, streaming: Bool) -> [ChatLine] {
        var out: [ChatLine] = []
        var work: [ChatLine] = []
        var reports: [ChatLine] = []
        var afterAnswer = false
        var day: Date?
        let calendar = Calendar.current
        lazy var historyLocks = PhoneTranscriptLocks(timelineEntries)
        func flush() {
            defer { work = []; reports = []; afterAnswer = false }
            guard let first = reports.first else { out += work; return }
            let anchor = reports.first { openWork.contains("process-" + $0.id) } ?? first
            var head = work.first ?? ChatLine.work(id: "process-" + anchor.id, items: [], live: false, start: nil, end: nil)
            head.processRecords = reports
            out.append(head)
            guard isOpen(head.id, live: false) else { return }
            out += processDetails(head, work: work.dropFirst(), streaming: streaming)
        }
        for (index, line) in lines.enumerated() {
            if line.startsExchange || line.liveReplyBefore { flush() }
            let at: Date?
            switch line.content {
            case .supervision, .backgroundFold, .backgroundGroup: at = Self.inputTime(line)
            case .work where afterAnswer: at = nil // the answer already supplied this exchange's day
            default: at = Self.time(line)
            }
            if let at {
                let current = calendar.startOfDay(for: at)
                if day != current {
                    flush()
                    out.append(.day(current))
                    day = current
                }
            }
            switch line.content {
            case .row(let row) where row.isAnswer:
                // In the minimal layout the work was explicitly moved below its answer. Only that same
                // exchange's pre-answer receipts move with it; later receipts start a separate interval.
                if let exchange = line.processExchange,
                   let next = lines.dropFirst(index + 1).first(where: { candidate in
                       if case .row(let part) = candidate.content, part.isAnswer, candidate.processExchange == exchange { return false }
                       return true
                   }), case .work(let id, _, _, _, _) = next.content, id == "w-" + exchange,
                   work.isEmpty, reports.allSatisfy({ if case .feed = $0.content { true } else { false } }) {
                    afterAnswer = true
                } else {
                    flush()
                }
                out.append(line)
            case .work:
                if !work.isEmpty { flush() }
                work.append(line)
            case .workStep(let id, _, _) where id == work.first?.id,
                 .workEnd(let id, _, _) where id == work.first?.id,
                 .agents(let id, _, _, false) where id == work.first?.id:
                work.append(line)
            case .toolRun where !work.isEmpty:
                work.append(line)
            case .feed(let item) where records.contains(item.id):
                if afterAnswer { flush() }
                reports.append(line)
            case .supervision(_, _, false, _) where line.backgroundCategory != nil,
                 .backgroundGroup(_, _, false, _):
                if afterAnswer { flush() }
                reports.append(line)
            case .backgroundFold(let item):
                let protected = item.isError == true || item.supervisionUser == true || item.fold?.supervisionUser == true
                let outside = timelinePolicy.map { policy in
                    policy.assess(Self.matchingTimelineMeta(for: [item], in: timelineEntries)).classId == nil
                } ?? historyLocks.overlaps([item])
                if afterAnswer || protected || outside { flush() }
                if protected || outside {
                    out += unfold([line], streaming: streaming)
                } else {
                    reports.append(line)
                }
            case .supervision, .backgroundGroup:
                flush()
                out += unfold([line], streaming: streaming)
            default:
                flush()
                out.append(line)
            }
        }
        flush()
        return out
    }

    /// Insert a receipt by the start of the next step, not the end of the previous parallel call. Keep transcript
    /// order on ties or when clocks are missing. The original rows still own their task links and nested disclosures.
    private func processDetails(_ head: ChatLine, work: ArraySlice<ChatLine>, streaming: Bool) -> [ChatLine] {
        var out: [ChatLine] = []
        var pending = head.processRecords[...]
        var footer = ChatLine.workEnd(group: head.id, count: 0, files: [])
        func insertRecords(before time: Date? = nil) {
            while let record = pending.first {
                if let time, (Self.time(record) ?? Self.inputTime(record) ?? .distantFuture) >= time { break }
                pending = pending.dropFirst()
                var row = record
                row.processSlice = WorkStepSlice(first: out.isEmpty)
                row.inFoldedRound = true
                out += unfold([row], streaming: streaming)
            }
        }
        for line in work {
            switch line.content {
            case .workEnd:
                footer = line
                continue
            case .workStep(_, let item, _):
                let time: Date?
                switch item {
                case .step(let step): time = step.firstTS
                case .text(let words): time = words.ts
                }
                if let time { insertRecords(before: time) }
            case .toolRun(_, let calls, let open, _), .agents(_, let calls, _, let open):
                if let time = calls.first?.use.ts { insertRecords(before: time) }
                // A run isn't contiguous if a receipt landed between its calls. Already opened runs have
                // individual rows immediately below; a closed run or grid needs those real calls here instead.
                if let next = pending.first, let at = Self.time(next) ?? Self.inputTime(next),
                   let last = calls.last?.use.ts, at < last {
                    if !open {
                        for call in calls {
                            if let time = call.use.ts { insertRecords(before: time) }
                            out.append(.workStep(group: head.id, item: .step(.call(call)), first: out.isEmpty))
                        }
                    }
                    continue
                }
            default: break
            }
            out.append(line)
        }
        insertRecords()
        out.append(footer)
        for index in out.indices { out[index].processParentID = head.id }
        return out
    }

    /// The lines with what the hub added to an assistant conversation (docs/assistant/unified-entry.md) among them: an item
    /// goes at the end of the exchange it happened in — before the first message sent after it — so a plan card or a
    /// receipt follows the answer of its turn instead of splitting it; what came after the last message goes last.
    /// `earliest`: while older transcript pages are still unloaded (`hasMore`), the time of the oldest loaded item
    /// (`loadedFrom`); older historical feed cards wait for the page that covers them instead of piling up above the
    /// newest window. An exchange also starts where no message does (`exchangeStarts`): at every wake, also one the
    /// owner's unanswered turn took in, and at the first work after a recap, a model switch or a compaction that ended the
    /// work above it (by hand or while idle). An automatic compaction in the middle of work and the record of a turn's
    /// end start none. Without those times, everything older went below the newest reply.
    static func mergeFeed(_ lines: [ChatLine], _ feed: [FeedItem], earliest: Date? = nil,
                          compactBackgroundSources: Bool = false, u7: U7Context? = nil,
                          processRecords: Set<String>? = nil) -> [ChatLine] {
        let complete = earliest == nil && u7?.hasMore != true
        // nil is the standard timeline. The phone may have an open work disclosure even with no receipts.
        func legacy() -> [ChatLine] {
            let window = feed.filter { item in
                if let earliest, item.at < earliest { return false }
                guard let u7, !u7.beforeClear, let timeline = u7.timeline else { return true }
                return timeline.cardSurvivesFeedClearFence(item.u7Card)
            }
            let shown = compactBackgroundSources ? withoutDuplicateInboxForwards(window, in: lines) : window
            return weaveLegacyFeedCards(lines, shown, processRecords: processRecords ?? [], complete: complete)
        }
        guard let u7, let timeline = u7.timeline else { return legacy() }
        let shown = compactBackgroundSources ? withoutDuplicateInboxForwards(feed, in: lines) : feed
        // Disclosure children have no sequence of their own. Keep them with the header that owns their anchors;
        // otherwise sorting or clipping an open trace can move its steps into a different exchange.
        var details: [String: [ChatLine]] = [:]
        let phone = processRecords != nil
        let roots = phone ? phoneCausalRoots(lines, details: &details) : lines
        let lineEntries = causalLineEntries(roots, rawItems: u7.items)
        // Rebuild causal state from the complete cached feed when provided, while rendering only the drawn subset.
        let stateCards = u7.stateFeed?.map(\.u7Card)
        var input = U7.LiveProjectInput(
            entries: lineEntries.map(\.entry),
            cards: shown.map(\.u7Card),
            transcriptItems: u7.items.u7Items(),
            settled: u7.settled,
            error: u7.error,
            hasMore: u7.hasMore,
            clearFloorOverride: u7.clearFloor,
            beforeClear: u7.beforeClear,
            earlierHistoryPending: u7.hasMore,
            transcriptAuthoritative: u7.transcriptAuthoritative,
            liveCardIDs: u7.liveCardIDs,
            stateCards: stateCards
        )
        input.earliest = U7.Timestamp(date: earliest)
        input.processRecords = processRecords ?? []
        if shown.contains(where: { U7.nonEmpty($0.afterItemID) == nil }) {
            var times: [String: U7.Timestamp] = [:]
            for (line, start) in zip(roots, exchangeStarts(roots, complete: complete)) {
                if let start { times[line.id] = U7.Timestamp(date: start) }
                if !input.processRecords.isEmpty {
                    switch line.content {
                    case .row(.assistant), .row(.page), .row(.notice), .apiError:
                        input.processEnds[line.id] = U7.Timestamp(date: time(line))
                    default: break
                    }
                }
            }
            input.inputTimes = times
        }
        let projection = timeline.project(input)
        guard projection.causalActive else { return legacy() }
        let feedByID = Dictionary(shown.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
        let lineByID = Dictionary(lineEntries.map { ($0.entry.id, $0.line) }, uniquingKeysWith: { first, _ in first })
        var out: [ChatLine] = []
        out.reserveCapacity(projection.order.count)
        for id in projection.order {
            if let line = lineByID[id] {
                out.append(line)
                if let children = details[id] { out += children }
            } else if let item = feedByID[id] {
                out.append(.feed(item))
            }
        }
        return out
    }

    private static func phoneCausalRoots(_ lines: [ChatLine], details: inout [String: [ChatLine]]) -> [ChatLine] {
        var roots: [ChatLine] = []
        for line in lines {
            if let head = roots.last, case .work(let group, _, _, _, _) = head.content {
                switch line.content {
                case .workStep(let id, _, _) where id == group,
                     .workEnd(let id, _, _) where id == group,
                     .agents(let id, _, _, false) where id == group,
                     .toolRun(let id, _, _, _) where id.hasPrefix(group + "/run-"):
                    details[group, default: []].append(line)
                    continue
                default: break
                }
            }
            roots.append(line)
        }
        return roots
    }

    /// Maps each rendered chat line to its U7 effective causal sequence and covered transcript item anchors: a line
    /// containing a user input opens the next 1-based turn; each transcript item uses its positive effective causal
    /// sequence (`causal_seq` else `seq`), falling back to the turn when it has none; the line takes the minimum.
    /// An exchange no message opened has the place of what opened it. With the place of the message before it, a card
    /// anchored to that message went below every later wake. A line without items, such as an opened step, has the place
    /// of the line above it. The lines of one place keep their order: a step has no time, and work above an answer can
    /// have begun after it.
    private static func causalLineEntries(
        _ lines: [ChatLine], rawItems: [Item]
    ) -> [(line: ChatLine, entry: U7.ProjectedEntry)] {
        let rawByID = Dictionary(rawItems.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
        let coordinates = rawItems.u7CausalSequences()
        var out: [(line: ChatLine, entry: U7.ProjectedEntry)] = []
        out.reserveCapacity(lines.count)
        var turn: Int64 = 0
        var opened: Int64?
        for (index, line) in lines.enumerated() {
            let items = coveredItems(line)
            let hasUser = items.contains { $0.role == "user" && $0.isUserInput }
            if hasUser { turn += 1 }
            if let opening = opening(line), opening.seq > 0 {
                opened = Int64(opening.seq)
            } else if hasUser {
                opened = nil
            }
            let place = opened ?? (turn > 0 ? turn : 1)
            var anchors: [U7.Anchor] = []
            anchors.reserveCapacity(items.count)
            var effective: Int64 = Int64.max
            for item in items {
                let raw = rawByID[item.id] ?? item
                let explicit = Int64(raw.causalSeq ?? 0)
                let mapped = explicit > 0 ? explicit
                    : opened ?? coordinates[item.id].map(Int64.init) ?? Int64(raw.effectiveCausalSeq)
                let seq = mapped > 0 ? mapped : place
                anchors.append(U7.Anchor(id: item.id, causalSeq: seq))
                if seq < effective { effective = seq }
            }
            let causalSeq = effective != Int64.max ? effective : out.last?.entry.causalSeq ?? place
            out.append((line, U7.ProjectedEntry(
                id: line.id, role: hasUser ? .user : .assistant,
                turn: turn > 0 ? turn : 1, causalSeq: causalSeq,
                atNs: Int64(index + 1), anchors: anchors
            )))
        }
        return out
    }

    /// Weave only the legacy window, in its existing order, without reordering the projected transcript.
    private static func weaveLegacyFeedCards(_ lines: [ChatLine], _ shown: [FeedItem],
                                              processRecords: Set<String>, complete: Bool) -> [ChatLine] {
        guard !shown.isEmpty else { return lines }
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + shown.count)
        var next = 0
        for (line, start) in zip(lines, exchangeStarts(lines, complete: complete)) {
            if let start {
                while next < shown.count, shown[next].at < start {
                    out.append(.feed(shown[next]))
                    next += 1
                }
            }
            if !processRecords.isEmpty, let at = time(line) {
                // A real reply ends the time slot even when there were no tools. A hand-off or other card
                // is not work: keep its order if a receipt follows it, otherwise keep its usual end slot.
                switch line.content {
                case .row(.assistant), .row(.page), .row(.notice), .apiError:
                    var through = next
                    var cursor = next
                    while cursor < shown.count, shown[cursor].at < at {
                        if processRecords.contains(shown[cursor].id) { through = cursor + 1 }
                        cursor += 1
                    }
                    while next < through {
                        out.append(.feed(shown[next]))
                        next += 1
                    }
                default: break
                }
            }
            out.append(line)
        }
        while next < shown.count {
            out.append(.feed(shown[next]))
            next += 1
        }
        return out
    }

    /// User input items a line holds, including those inside an unexpanded or expanded background group.
    private static func userItems(in line: ChatLine) -> [Item] {
        switch line.content {
        case .row(.user(let item)): return [item]
        case .supervision(_, let trace, _, _): return trace.flatMap(userItems)
        case .backgroundGroup(_, let members, _, _):
            return members.flatMap { member -> [Item] in
                if case .round(let line) = member { return userItems(in: line) }
                return []
            }
        default: return []
        }
    }

    private static func withoutDuplicateInboxForwards(_ feed: [FeedItem], in lines: [ChatLine]) -> [FeedItem] {
        let receipts = Dictionary(grouping: feed.filter { $0.inboxForwardStatus == "fallback" }, by: \.ref)
        guard !receipts.isEmpty else { return feed }
        var duplicates = Set<String>()
        for line in lines where !line.inFoldedRound {
            for item in userItems(in: line) {
                guard let fallback = MessageSource.of(item)?.inboxForwardFallback(item),
                      let id = fallback.inboxItemID, let candidates = receipts[fallback.taskID] else { continue }
                duplicates.formUnion(candidates.lazy.filter { $0.inboxForwardItemID == id }.map(\.id))
            }
        }
        return duplicates.isEmpty ? feed : feed.filter { !duplicates.contains($0.id) }
    }

    /// The hidden rounds and their feed cards in transcript order. A quiet header has no top-level user input for
    /// `mergeFeed` to place against, so Background activity compares the round's own first timestamp instead.
    static func mergeActivityFeed(_ lines: [ChatLine], _ feed: [FeedItem], earliest: Date? = nil) -> [ChatLine] {
        let shown = earliest.map { cutoff in feed.filter { $0.at >= cutoff } } ?? feed
        guard !shown.isEmpty else { return lines }
        func start(_ line: ChatLine) -> Date? {
            switch line.content {
            case .supervision(_, let trace, _, _): return trace.flatMap(Self.lineItems).compactMap(\.ts).min()
            case .backgroundGroup(_, let members, _, _):
                return members.compactMap { member -> Date? in
                    switch member {
                    case .round(let line): return start(line)
                    case .serverFold(let item): return item.ts ?? item.fold?.until
                    case .feed(let item): return item.at
                    }
                }.min()
            case .backgroundFold(let item): return item.ts ?? item.fold?.until
            case .feed(let item): return item.at
            default: return nil
            }
        }
        var out: [ChatLine] = []
        var next = 0
        for line in lines {
            if let at = start(line) {
                while next < shown.count, shown[next].at < at {
                    out.append(.feed(shown[next]))
                    next += 1
                }
            }
            out.append(line)
        }
        while next < shown.count {
            out.append(.feed(shown[next]))
            next += 1
        }
        return out
    }

    /// The permission mode changes the hub recorded (#10297), each at the end of the exchange it happened in, as the
    /// assistant's feed items go (`mergeFeed`): before the first message sent after it, the newest after the last line,
    /// never between a work line and its answer. A change from before `earliest` (the first loaded item, while older
    /// history is still to load) waits for its page instead of piling up at the top; a chat with no lines yet gets none. Ids come from each change's time,
    /// kind and mode, numbered within the same moment, so a list that grows or loses its oldest entry keeps the others'.
    static func mergeModeChanges(_ lines: [ChatLine], _ changes: [APIClient.ModeChange], earliest: Date? = nil) -> [ChatLine] {
        let known: Set<String> = ["set", "restart_done", "restart_failed", "restart_dropped"]
        let shown = changes.filter { c in known.contains(c.kind) && (earliest.map { c.at >= $0 } ?? true) }
            .enumerated().sorted { a, b in a.element.at != b.element.at ? a.element.at < b.element.at : a.offset < b.offset }.map(\.element)
        // nothing to place them by yet: an empty chat keeps its placeholder
        guard !shown.isEmpty, !lines.isEmpty else { return lines }
        var seen: [String: Int] = [:]
        let keyed: [ChatLine] = shown.map { c in
            let base = "mode-\(Int(c.at.timeIntervalSince1970 * 1000))-\(c.kind)-\(c.to ?? "")"
            let n = seen[base, default: 0]
            seen[base] = n + 1
            return .modeChange(id: n == 0 ? base : "\(base)-\(n)", c)
        }
        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + keyed.count)
        var next = 0
        for line in lines {
            if let at = inputTime(line) {
                while next < keyed.count, shown[next].at < at {
                    out.append(keyed[next])
                    next += 1
                }
            }
            out.append(line)
        }
        out.append(contentsOf: keyed[next...])
        return out
    }

    /// The chat's last line that is not a mode change (`mergeModeChanges`): what Retry and the error cards ask about.
    static func lastOfChat(_ lines: [ChatLine]) -> ChatLine? {
        lines.last { if case .modeChange = $0.content { false } else { true } }
    }

    /// Where messages that failed to send go (#6023): one written before a message sent after it goes right before the
    /// first such message (or the day, or the feed card, that came after it), at the end of the exchange it was written
    /// in, as a feed item does (`mergeFeed`). The chat then reads in the order things were written instead of keeping it
    /// under everything sent since. One with nothing after it, one without a time (an outbox from before `createdAt`),
    /// and every message still on its way stay at the end, in the order they were written. `before`: by the id of the
    /// line each goes before, in the order they were written. `writtenAt`: when this phone wrote the messages it sent
    /// (`ChatStore.writtenAt`); a line typed elsewhere goes by the computer's time, two minutes' slack for its clock, so
    /// a near tie leaves the failed message below.
    static func placeFailed(_ lines: [ChatLine], _ pending: [PendingMessage], writtenAt: [String: Date] = [:])
        -> (before: [String: [PendingMessage]], rest: [PendingMessage]) {
        let ordered = pending.enumerated().sorted { a, b in
            let x = a.element.createdAt ?? .distantPast, y = b.element.createdAt ?? .distantPast
            return x != y ? x < y : a.offset < b.offset
        }.map(\.element)
        guard ordered.contains(where: { $0.state == .failed }) else { return ([:], ordered) }
        let after = lines.compactMap { line in placeTime(line, writtenAt).map { (id: line.id, at: $0) } }
        var before: [String: [PendingMessage]] = [:]
        var rest: [PendingMessage] = []
        for msg in ordered {
            guard msg.state == .failed, let at = msg.createdAt, let next = after.first(where: { $0.at > at }) else {
                rest.append(msg)
                continue
            }
            before[next.id, default: []].append(msg)
        }
        return (before, rest)
    }

    /// The unsent messages while the chat is frozen (`ChatView.Frozen`: the user reads history), each where it was drawn
    /// when the freeze began, so nothing moves under the reader: a failed one before the line it sat before then (`at`,
    /// by `frozenKey`: `failedLines` of `placeFailed`), the others at the newest end, in the order they were written. One
    /// whose line is not drawn now, or that failed during the freeze, waits at the end until the freeze lifts. Every one
    /// went to the end before (#1243): an old failed message showed up under the newest ones while the list was pulled,
    /// and went back on release.
    static func placeFrozen(_ lines: [ChatLine], _ pending: [PendingMessage], at: [String: String])
        -> (before: [String: [PendingMessage]], rest: [PendingMessage]) {
        let ordered = pending.enumerated().sorted { a, b in
            let x = a.element.createdAt ?? .distantPast, y = b.element.createdAt ?? .distantPast
            return x != y ? x < y : a.offset < b.offset
        }.map(\.element)
        guard !at.isEmpty else { return ([:], ordered) }
        let drawn = Set(at.values).intersection(lines.map(\.id))
        var before: [String: [PendingMessage]] = [:]
        var rest: [PendingMessage] = []
        for msg in ordered {
            if let line = at[frozenKey(msg)], drawn.contains(line) {
                before[line, default: []].append(msg)
            } else {
                rest.append(msg)
            }
        }
        return (before, rest)
    }

    /// `placeFailed`'s `before` as `placeFrozen` takes it: the line each failed message goes before, by `frozenKey`.
    static func failedLines(_ before: [String: [PendingMessage]]) -> [String: String] {
        before.reduce(into: [:]) { out, entry in
            for msg in entry.value { out[frozenKey(msg)] = entry.key }
        }
    }

    /// What keeps an unsent message the same one through a freeze: when it was written and its words. Its id does not:
    /// a resend gives it a new one (`AppModel.retry`), and a message resent from where it sat must stay there.
    static func frozenKey(_ msg: PendingMessage) -> String {
        "\(msg.createdAt?.timeIntervalSince1970 ?? 0)|\(msg.text)"
    }

    /// Where server-kept `Session.undelivered` messages belong in the timeline (#38509): terminal failures
    /// (`state == "failed"`, including `reason == "receipt_expired"`) with a meaningful timestamp `at` sit right before
    /// the first later line (using `placeTime`, matching `placeFailed`), sorted by `(at, inputIndex)` so equal
    /// timestamps keep server order. Active `waiting` entries, missing or unparseable timestamps (`!at.isMeaningful`),
    /// and failures with no later line stay anchored at the newest end in `rest`, preserving their input order.
    static func placeUndelivered(
        _ lines: [ChatLine],
        _ kept: [UndeliveredMessage],
        writtenAt: [String: Date] = [:]
    ) -> (before: [String: [UndeliveredMessage]], rest: [UndeliveredMessage]) {
        guard kept.contains(where: { $0.gaveUp && $0.at.isMeaningful }) else { return ([:], kept) }
        let after = lines.compactMap { line in placeTime(line, writtenAt).map { (id: line.id, at: $0) } }
        guard !after.isEmpty else { return ([:], kept) }
        let terminal = kept.enumerated().compactMap { index, msg -> (index: Int, at: Date, msg: UndeliveredMessage)? in
            guard msg.gaveUp, msg.at.isMeaningful else { return nil }
            return (index, msg.at, msg)
        }.sorted { a, b in
            a.at != b.at ? a.at < b.at : a.index < b.index
        }
        var before: [String: [UndeliveredMessage]] = [:]
        var placedIndexes = Set<Int>()
        for entry in terminal {
            guard let next = after.first(where: { $0.at > entry.at }) else { continue }
            before[next.id, default: []].append(entry.msg)
            placedIndexes.insert(entry.index)
        }
        let rest = kept.enumerated().compactMap { placedIndexes.contains($0.offset) ? nil : $0.element }
        return (before, rest)
    }

    /// Server-kept undelivered messages while the chat is frozen (`ChatView.Frozen`), keeping each previously placed
    /// failed message before its frozen anchor line (`at`, by `frozenKey`) and leaving all others at the newest end.
    static func placeFrozenUndelivered(
        _ lines: [ChatLine],
        _ kept: [UndeliveredMessage],
        at: [String: String]
    ) -> (before: [String: [UndeliveredMessage]], rest: [UndeliveredMessage]) {
        guard !at.isEmpty else { return ([:], kept) }
        let drawn = Set(at.values).intersection(lines.map(\.id))
        guard !drawn.isEmpty else { return ([:], kept) }
        var before: [String: [UndeliveredMessage]] = [:]
        var placedIndexes = Set<Int>()
        let pinned = kept.enumerated().compactMap { index, msg -> (index: Int, at: Date, line: String, msg: UndeliveredMessage)? in
            guard let line = at[frozenKey(msg)], drawn.contains(line) else { return nil }
            return (index, msg.at.isMeaningful ? msg.at : .distantPast, line, msg)
        }.sorted { a, b in
            a.at != b.at ? a.at < b.at : a.index < b.index
        }
        for entry in pinned {
            before[entry.line, default: []].append(entry.msg)
            placedIndexes.insert(entry.index)
        }
        let rest = kept.enumerated().compactMap { placedIndexes.contains($0.offset) ? nil : $0.element }
        return (before, rest)
    }

    /// `placeUndelivered`'s `before` as `placeFrozenUndelivered` takes it: the line each failed kept message goes before.
    static func failedUndeliveredLines(_ before: [String: [UndeliveredMessage]]) -> [String: String] {
        before.reduce(into: [:]) { out, entry in
            for msg in entry.value { out[frozenKey(msg)] = entry.key }
        }
    }

    /// Stable identity of a server-kept undelivered message through a freeze (retried entries keep the same hub `id`).
    static func frozenKey(_ msg: UndeliveredMessage) -> String {
        "undelivered-" + msg.id
    }

    /// When a line was written, for `placeFailed` and `placeUndelivered`: a top-level message the user sent (this
    /// phone's time for one sent from it), a day's header, a feed card, or a mode change; nil for folded-round
    /// children, non-meaningful sentinel timestamps (Go zero / epoch / pre-2000), and every other line so failed
    /// bubbles never split a folded block or anchor on sentinel dates.
    private static func placeTime(_ line: ChatLine, _ writtenAt: [String: Date]) -> Date? {
        guard !line.inFoldedRound else { return nil }
        func sent(_ i: Item) -> Date? {
            if let id = i.clientMsgID?.uppercased(), let at = writtenAt[id] { return at.isMeaningful ? at : nil }
            guard let ts = i.ts, ts.isMeaningful else { return nil }
            return ts.addingTimeInterval(-120)
        }
        switch line.content {
        case .row(.user(let i)): return sent(i)
        case .row(.image(let i)) where i.role == "user": return sent(i)
        case .userImages(_, let items): return items.lazy.compactMap(sent).first
        case .day(let d): return d.isMeaningful ? d : nil
        case .feed(let f): return f.at.isMeaningful ? f.at : nil
        case .modeChange(_, let c): return c.at.isMeaningful ? c.at : nil
        default: return nil
        }
    }

    /// When a line the user sent was sent, or when a folded round began (its input: a folded round has no top-level
    /// input, and without its time the older feed cards around it went below it, #24154); nil for every other line.
    private static func inputTime(_ line: ChatLine) -> Date? {
        switch line.content {
        case .row(.user(let i)): i.ts
        case .row(.image(let i)) where i.role == "user": i.ts
        case .userImages(_, let items): items.first?.ts
        case .supervision(_, let trace, _, _): trace.flatMap(Self.lineItems).compactMap(\.ts).min()
        case .backgroundGroup(_, let members, _, _):
            members.compactMap { member -> Date? in
                switch member {
                case .round(let line):
                    if case .supervision(_, let trace, _, _) = line.content {
                        return trace.flatMap(Self.lineItems).compactMap(\.ts).min()
                    }
                    return nil
                case .serverFold(let item): return item.ts ?? item.fold?.until
                case .feed(let item): return item.at
                }
            }.min()
        case .backgroundFold(let item): item.ts ?? item.fold?.until
        default: nil
        }
    }

    /// The line's transcript items. A closed round draws none of its own, and its inputs must still resolve feed anchors.
    private static func coveredItems(_ line: ChatLine) -> [Item] {
        switch line.content {
        case .supervision(_, let trace, _, _): return trace.flatMap(coveredItems)
        case .backgroundGroup(_, let members, _, _):
            return members.flatMap { member -> [Item] in
                if case .round(let round) = member { return coveredItems(round) }
                if case .serverFold(let item) = member { return [item] }
                return []
            }
        default: return lineItems(line)
        }
    }

    /// What opened the line's exchange when no message did. A round's lines keep the place of the round, open or folded.
    /// Folded background activity opens one of its own with the first thing it holds.
    private static func opening(_ line: ChatLine) -> ChatLine.ExchangeOpening? {
        if line.inFoldedRound { return nil }
        switch line.content {
        case .backgroundFold, .backgroundGroup:
            return coveredItems(line).first.map {
                .init(itemID: $0.id, seq: $0.effectiveCausalSeq, at: inputTime(line), wake: true)
            }
        default: return line.exchangeOpening
        }
    }

    /// When the exchange each line opens began; nil for a line inside one. The first line of the `complete` transcript
    /// opens one whatever it is. While earlier pages can still load, work without its message at the window's edge
    /// began on one of them, so its first loaded step is no start.
    private static func exchangeStarts(_ lines: [ChatLine], complete: Bool) -> [Date?] {
        var current: ChatLine.ExchangeOpening?
        var started = false
        return lines.map { line in
            let input = inputTime(line), first = !started
            if input != nil || time(line) != nil { started = true }
            if let input {
                current = nil
                return input
            }
            if let opening = opening(line), opening != current {
                current = opening
                return !first || complete || opening.wake ? opening.at : nil
            }
            return first && complete ? time(line) : nil
        }
    }

    // MARK: Flipped LazyVStack row assembly & visibility invariants

    /// Merges local failed `pending` and server failed `undelivered` messages sharing one anchor line into chronological
    /// order (oldest first). Equal timestamps order server `undelivered` before local `pending` (matching the bottom
    /// anchor convention where `kept` precedes `placed.rest` chronologically) while preserving each list's internal
    /// deterministic order.
    private static func mergedBeforeRows(
        pending: [PendingMessage],
        undelivered: [UndeliveredMessage]
    ) -> [ChatStackRow] {
        if undelivered.isEmpty { return pending.map(ChatStackRow.pending) }
        if pending.isEmpty { return undelivered.map(ChatStackRow.undelivered) }
        var out: [ChatStackRow] = []
        out.reserveCapacity(pending.count + undelivered.count)
        var pi = 0
        var ui = 0
        while pi < pending.count && ui < undelivered.count {
            let pAt = pending[pi].createdAt ?? .distantPast
            let uAt = undelivered[ui].at.isMeaningful ? undelivered[ui].at : .distantPast
            if uAt <= pAt {
                out.append(.undelivered(undelivered[ui]))
                ui += 1
            } else {
                out.append(.pending(pending[pi]))
                pi += 1
            }
        }
        while ui < undelivered.count {
            out.append(.undelivered(undelivered[ui]))
            ui += 1
        }
        while pi < pending.count {
            out.append(.pending(pending[pi]))
            pi += 1
        }
        return out
    }

    /// Flattens newest-first `placed.rest`, `undelivered.rest`, and `lines` (with any failed local pending and terminal
    /// undelivered messages placed visually above their anchor line in chronological order) into one direct row sequence
    /// for the flipped `LazyVStack`.
    static func stackRows(
        lines: [ChatLine],
        placed: (before: [String: [PendingMessage]], rest: [PendingMessage]),
        undelivered: (before: [String: [UndeliveredMessage]], rest: [UndeliveredMessage]),
        leading: [ChatStackRow] = [],
        liveBefore: String? = nil
    ) -> [ChatStackRow] {
        let inlineLive = liveBefore != nil && leading.first?.id == "live"
        var out = inlineLive ? Array(leading.dropFirst()) : leading
        let placedPendingCount = placed.before.values.reduce(0) { $0 + $1.count }
        let placedUndeliveredCount = undelivered.before.values.reduce(0) { $0 + $1.count }
        out.reserveCapacity(leading.count + placed.rest.count + undelivered.rest.count + lines.count + placedPendingCount + placedUndeliveredCount)
        let orphanPending: [PendingMessage]
        let orphanUndelivered: [UndeliveredMessage]
        if placedPendingCount > 0 || placedUndeliveredCount > 0 {
            let drawnIDs = Set(lines.map(\.id))
            orphanPending = placed.before.filter { !drawnIDs.contains($0.key) }.values.flatMap { $0 }
                .sorted { a, b in
                    let x = a.createdAt ?? .distantPast, y = b.createdAt ?? .distantPast
                    return x != y ? x < y : a.id.uuidString < b.id.uuidString
                }
            orphanUndelivered = undelivered.before.filter { !drawnIDs.contains($0.key) }.values.flatMap { $0 }
                .sorted { a, b in
                    let x = a.at.isMeaningful ? a.at : .distantPast, y = b.at.isMeaningful ? b.at : .distantPast
                    return x != y ? x < y : a.id < b.id
                }
        } else {
            orphanPending = []
            orphanUndelivered = []
        }
        for msg in (placed.rest + orphanPending).reversed() {
            out.append(.pending(msg))
        }
        for m in (undelivered.rest + orphanUndelivered).reversed() {
            out.append(.undelivered(m))
        }
        for line in lines.reversed() {
            out.append(.line(line))
            let failedPending = placed.before[line.id] ?? []
            let failedUndelivered = undelivered.before[line.id] ?? []
            if !failedPending.isEmpty || !failedUndelivered.isEmpty {
                for row in mergedBeforeRows(pending: failedPending, undelivered: failedUndelivered).reversed() {
                    out.append(row)
                }
            }
            if inlineLive, line.id == liveBefore { out.append(.live) }
        }
        return out
    }

    /// Flattens newest-first `placed.rest`, `kept` undelivered messages (placing terminal failures in the timeline),
    /// and `lines` into one direct row sequence for the flipped `LazyVStack`.
    static func stackRows(
        lines: [ChatLine],
        placed: (before: [String: [PendingMessage]], rest: [PendingMessage]),
        kept: [UndeliveredMessage],
        writtenAt: [String: Date] = [:],
        leading: [ChatStackRow] = [],
        liveBefore: String? = nil
    ) -> [ChatStackRow] {
        stackRows(
            lines: lines,
            placed: placed,
            undelivered: placeUndelivered(lines, kept, writtenAt: writtenAt),
            leading: leading,
            liveBefore: liveBefore
        )
    }

    /// Whether `newestLineID` sits directly after the end sentinel with nothing drawn before it in `rows` or ahead of
    /// `stackRows` (so `isStartMisplaced` still catches blank gaps below `newestLine` when historical failed pending or
    /// undelivered bubbles sit earlier in the timeline).
    static func isNewestAlone(
        in rows: [ChatStackRow],
        newestLineID: String?,
        nothingBeforeStackRows: Bool
    ) -> Bool {
        guard nothingBeforeStackRows, let newestLineID else { return false }
        return rows.first?.id == newestLineID
    }

    /// The ID of the pending or undelivered row that sits immediately before the newest transcript line in `rows`
    /// (newest-first order), or nil when no unsent row precedes the newest line.
    static func rowBeforeNewestID(in rows: [ChatStackRow], newestLineID: String?) -> String? {
        guard let newestLineID,
              let newestIndex = rows.firstIndex(where: { $0.id == newestLineID }),
              newestIndex > 0 else { return nil }
        let previous = rows[newestIndex - 1]
        switch previous {
        case .pending, .undelivered: return previous.id
        case .live, .retry, .sendFeedback, .startingTurn, .line: return nil
        }
    }

    /// Returns the first expected-visible row ID that sits strictly between two drawn rows in `rows`
    /// (newest-first stack order) yet is absent from `drawn`.
    ///
    /// In a vertical stack, the rows intersecting the viewport (`threshold: 0.01`) must form a contiguous
    /// span of visible rows. A missing interior row means `LazyVStack` skipped, evicted, or misplaced it out
    /// of the visible span while drawing rows on both sides of it.
    static func missingVisibleRowID(
        in rows: [ChatStackRow],
        drawn: Set<String>,
        assistantStyle: Bool
    ) -> String? {
        guard drawn.count >= 2 else { return nil }
        var firstDrawn: Int?
        var lastDrawn: Int?
        for (index, row) in rows.enumerated() where row.expectsVisibleBox(assistantStyle: assistantStyle) {
            if drawn.contains(row.id) {
                if firstDrawn == nil { firstDrawn = index }
                lastDrawn = index
            }
        }
        guard let first = firstDrawn, let last = lastDrawn, last > first + 1 else { return nil }
        for index in (first + 1)..<last {
            let row = rows[index]
            if row.expectsVisibleBox(assistantStyle: assistantStyle), !drawn.contains(row.id) {
                return row.id
            }
        }
        return nil
    }

    /// Returns the first expected-visible row ID immediately older than `anchorID` when `anchorID` is drawn
    /// and the visible viewport extends past `anchorMaxY + spacing + requiredPeek`, yet zero older visible rows
    /// are reported in `drawn`. `knownNextHeight` guards against `threshold: 0.01` not firing yet when only a
    /// tiny strip (< 1–2%) of a multi-screen reply peeks onto screen.
    static func blankRowAboveAnchorID(
        in rows: [ChatStackRow],
        drawn: Set<String>,
        anchorID: String,
        anchorMaxY: CGFloat,
        visibleMaxY: CGFloat,
        spacing: CGFloat,
        margin: CGFloat = 48,
        knownNextHeight: CGFloat? = nil,
        assistantStyle: Bool
    ) -> String? {
        let requiredPeek = max(margin, (knownNextHeight ?? 0) * 0.02 + 16)
        guard drawn.contains(anchorID), visibleMaxY > anchorMaxY + spacing + requiredPeek,
              let anchorIndex = rows.firstIndex(where: { $0.id == anchorID }),
              anchorIndex + 1 < rows.count else { return nil }
        var firstExpectedOlder: String?
        for row in rows[(anchorIndex + 1)...] where row.expectsVisibleBox(assistantStyle: assistantStyle) {
            if firstExpectedOlder == nil { firstExpectedOlder = row.id }
            if drawn.contains(row.id) { return nil }
        }
        return firstExpectedOlder
    }

    /// Whether the flipped lazy stack placed its newest end inconsistently (by estimate or eviction):
    /// - the end sentinel moved off the stack's top (`startY`),
    /// - `newestLine` overlaps the sentinel (or sits past it when nothing is drawn in between),
    /// - when a pending/undelivered row sits directly before `newestLine`, `newestLine` overlaps it, leaves a blank
    ///   gap past it, or that leading row itself sits off `startY + spacing` when nothing is above it, or
    /// - a drawn `newestLine` expected to have visible height collapsed to <= 1 pt.
    static func isStartMisplaced(
        startY: CGFloat,
        newestLine: ChatRowSpan?,
        newestLineID: String?,
        beforeNewest: ChatRowSpan?,
        beforeNewestID: String?,
        beforeNewestIsFirst: Bool,
        newestAlone: Bool,
        newestDrawn: Bool,
        newestExpectedVisible: Bool,
        spacing: CGFloat,
        slack: CGFloat
    ) -> Bool {
        if abs(startY) > slack { return true }
        if let beforeNewestID, let before = beforeNewest, before.id == beforeNewestID {
            if beforeNewestIsFirst {
                let leadAfter = before.minY - startY - spacing
                if abs(leadAfter) > slack { return true }
            }
            if let newestLineID, let newest = newestLine, newest.id == newestLineID {
                let gapAfterBefore = newest.minY - before.maxY - spacing
                if abs(gapAfterBefore) > slack { return true }
            }
        }
        guard let newestLineID, let newest = newestLine, newest.id == newestLineID else { return false }
        if newestDrawn, newestExpectedVisible, newest.height <= 1 { return true }
        let after = newest.minY - startY - spacing
        return after < -slack || (after > slack && newestAlone)
    }

    /// Minimum distance from the newest end above which `rebuildListPreservingPosition` restores by row anchor
    /// instead of direct pixel offset.
    nonisolated static let directOffsetRestoreFloor: CGFloat = ChatListRebuildRestore.directOffsetRestoreFloor

    /// Selects a visible non-newest row in the current viewport (falling back to drawn non-newest rows) to anchor
    /// position restoration if direct pixel restoration cannot reach `savedGap` on a freshly rebuilt list.
    nonisolated static func visibleReadingAnchorID(
        stackRowIDs: [String],
        visibleLines: [String],
        drawnLines: [String],
        newestID: String
    ) -> String? {
        func pick(from candidates: [String]) -> String? {
            let set = Set(candidates)
            guard !set.isEmpty else { return nil }
            let ordered = stackRowIDs.filter { set.contains($0) && $0 != newestID }
            if !ordered.isEmpty {
                return ordered[ordered.count / 2]
            }
            return candidates.first { $0 != newestID }
        }
        return pick(from: visibleLines) ?? pick(from: drawnLines)
    }

    /// Selects the row ID to re-anchor on if `rebuildListPreservingPosition` restores via `position.scrollTo(id:anchor:)`.
    /// When the user is already scrolled far away from the newest end, anchoring on `newestID` yanks the list back
    /// toward the newest row; prefer the middle row currently visible in the viewport (`visibleLines`), then
    /// `drawnLines` (ordered newest-first by `stackRowIDs`), falling back to `newestID` when near the newest end or
    /// when no other row is visible/drawn.
    nonisolated static func misplacedStartAnchorID(
        savedGap: CGFloat,
        viewportHeight: CGFloat,
        stackRowIDs: [String],
        visibleLines: [String],
        drawnLines: [String],
        newestID: String
    ) -> String {
        guard savedGap > max(viewportHeight, directOffsetRestoreFloor) else { return newestID }
        return visibleReadingAnchorID(
            stackRowIDs: stackRowIDs,
            visibleLines: visibleLines,
            drawnLines: drawnLines,
            newestID: newestID
        ) ?? newestID
    }
}

/// One direct row of the flipped chat `LazyVStack`, newest first (`ChatView.chatRows`).
/// Keeping pending, undelivered, and transcript rows in a single flat `ForEach` keyed by the same `String`
/// scroll-target IDs avoids sibling-`ForEach` index shifts, nested empty `ForEach` containers, and UUID-vs-String
/// identity mismatches under `.scrollTargetLayout()`.
enum ChatStackRow: Identifiable {
    case live
    case retry(String)
    case sendFeedback(ChatSendFeedback.Phase)
    case startingTurn
    case pending(PendingMessage)
    case undelivered(UndeliveredMessage)
    case line(ChatLine)

    /// A hidden or not-yet-loaded work row cannot carry the live retry.
    static func standaloneRetry(_ label: String, lines: [ChatLine]) -> Self? {
        for line in lines.reversed() {
            if case .work(_, _, true, _, _) = line.content { return nil }
        }
        return .retry(label)
    }

    var id: String {
        switch self {
        case .live: "live"
        case .retry: "live-retry"
        case .sendFeedback: "send-feedback"
        case .startingTurn: "starting-turn"
        case .pending(let msg): msg.id.uuidString
        case .undelivered(let m): "undelivered-" + m.id
        case .line(let line): line.id
        }
    }

    /// Whether this row is guaranteed to lay out a non-empty visible box in the transcript stack.
    /// Rows that can legitimately resolve to `EmptyView` return `false` so missing-row detection never
    /// false-positives.
    func expectsVisibleBox(assistantStyle: Bool) -> Bool {
        switch self {
        case .live, .retry, .sendFeedback, .startingTurn:
            return false
        case .pending, .undelivered:
            return true
        case .line(let line):
            switch line.content {
            case .row(.assistant(let item)):
                return assistantStyle || !(item.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            case .answerPart:
                return true
            case .row(.user(let item)):
                return !line.hidesPrompt && !(item.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            case .row(.recap), .row(.page):
                return true
            case .row(.image(let item)):
                return item.image != nil
            case .work, .workStep, .workEnd, .agentOut, .agents, .toolRun, .collaboration,
                 .day, .modeChange, .apiError, .recaps, .quick, .placeMap,
                 .supervision, .backgroundGroup, .backgroundFold, .backgroundFoldStatus,
                 .supervisionInput, .viewed, .turnChanges:
                return true
            case .toolViews(_, let views):
                return views.contains(where: ToolViews.hasDrawableContent)
            case .modelChange:
                return line.modelNames != nil
            #if canImport(PersonaAgentSwitch)
            case .engineSwitch, .engineHistoryNotice:
                return true
            #endif
            case .userImages(_, let items):
                return items.contains { $0.image != nil }
            case .row(.thinking), .row(.tools), .row(.notice), .row(.backgroundFold), .feed:
                return false
            }
        }
    }
}

/// How often the flipped stack was built again for each state of the list (#38608). Rows whose measured height keeps
/// changing (tables, answer parts) can stay misplaced however often they are built, which rebuilt the whole list every
/// second without end: after `limit` builds of one state it is left alone until the rows or the width change.
nonisolated struct ListMendBudget {
    nonisolated struct State: Equatable {
        var conversation: SessionKey
        var width: Int
        var rows: [String]
    }

    static let limit = 2
    /// States kept, the latest used last: a list flipping between a few states still runs out.
    static let remembered = 8
    private var spent: [(state: State, count: Int)] = []

    /// Takes one build for `state`; false when it has none left.
    mutating func spend(_ state: State) -> Bool {
        var entry = spent.firstIndex { $0.state == state }.map { spent.remove(at: $0) } ?? (state: state, count: 0)
        let allowed = entry.count < Self.limit
        if allowed { entry.count += 1 }
        spent.append(entry)
        if spent.count > Self.remembered { spent.removeFirst() }
        return allowed
    }
}

/// Content-space vertical span (`ChatPin.space`) reported by a single chat row.
nonisolated struct ChatRowSpan: Equatable, Sendable {
    var id: String
    var minY: CGFloat
    var maxY: CGFloat
    var height: CGFloat { maxY - minY }
}
