import Foundation
import PersonaKit
import PersonaWire
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

/// A finished exchange: messages, the folded process, the answer.
/// One line of the chat. A turn renders as: its messages (queued ones gathered), a thin "Working 39s / Worked 5 min"
/// line that folds the work, then — when open — the agent's words, narration in gray and each stretch of tool calls
/// as "Used N tools"; finished turns are folded and keep just the answer. Lines are separate lazy rows on purpose.
/// One line of the chat. A turn reads as exchanges: each message, one quiet work line for what the agent did after
/// it ("Used 3 tools, thought once · 1 min 20 s ›", tap to see every step), then the agent's last words before the
/// next message. Running and finished turns look the same; the running exchange's work line ticks. Lines are
/// separate lazy rows on purpose (a running turn can have hundreds of steps).
struct ChatLine: Identifiable {
    private(set) var id: String
    let content: Content
    /// Computed after the final row ordering, not in a lazy view's appearance callbacks.
    var showsSource = true
    var compactSourceLabel: String?
    /// A scheduled task's or a follow-up's input in the main conversation while background rounds fold: its source
    /// block shows the one-line notice, never the prompt (`ChatLines.hidesPrompt`).
    var hidesPrompt = false
    var backgroundSummary: String?
    /// Full-fold category of a collapsed background round (`ChatLines.backgroundCategory`), used by the unified group.
    var backgroundCategory: BackgroundFoldCategory?
    /// Authoritative timeline class resolved from `timeline_entries`, used for `same_class` grouping without lossy category mapping.
    var timelineClass: TimelineEntryClass?
    /// The server background fold this child line was expanded from, so inner work folds stay in session memory.
    var backgroundFoldParentID: String?
    var supervisionActivity: SupervisionActivity?
    /// Friendly names computed by the model-change factory, never by a row's body.
    var modelNames: (from: String, to: String)?
    /// An upstream refusal's reason on a model-change divider whose switch the refusal's fallback names (#24333).
    var refusalReason: String?
    /// The folded upstream refusal record attached to a model-change divider so `markReplyModels` preserves fallback state.
    var refusalFallback: ModelRefusal?
    /// The answering model metadata rendered under a finished reply or finished work-only exchange (#26534).
    var replyModel: ReplyModel?
    var plan: ChatPlan?
    /// A dispatch attempt inside an open work line, drawn as a quiet role row instead of an ordinary tool row.
    var collaborationTrace: CollaborationCall?
    /// The first visible line of a photo-only or wake exchange (`ChatLines.flatLines`).
    var startsExchange = false
    /// What opened this line's exchange when no message did (`ChatLines.flatLines`); nil in one a message opened.
    var exchangeOpening: ExchangeOpening?
    /// Set on the exchange's process rows before arranging them for display.
    var processExchange: String?
    var liveReplyBefore = false
    /// A child revealed from a folded supervision/background round; still not a visible reply for model comparison.
    var inFoldedRound = false
    /// Adjacent records belong to the disclosure, not its WorkItems, clock or tool count.
    var processRecords: [ChatLine] = []
    /// The visible anchor to return to when this detail is no longer expanded.
    var processParentID: String?
    /// Only the additional detail rows draw a slice here. Tool rows already draw their own.
    var processSlice: WorkStepSlice?
    /// Owning text reply item id when this line is a companion HTML page of that reply (`ChatLines.flatLines`, #41874).
    var pageOwnerID: String?
    #if os(iOS)
    var questionRead: ChatQuestionReadTarget?
    /// Explicit first/last line ids when an answer spans multiple rows (e.g. text + pages or multiple pages, #41874).
    var questionReadSpan: ChatQuestionReadSpan?
    #endif

    /// A background wake, or the first step of work after a recap or a compaction, where a message would be.
    struct ExchangeOpening: Equatable {
        let itemID: String
        /// Its effective causal sequence, the place of the whole exchange in the transcript.
        let seq: Int
        let at: Date?
        let wake: Bool
    }

    indirect enum Content {
        /// One compact header for the entire quiet round; children are flattened only when it is opened. `source`: the
        /// input's source for a background round (docs/apple/ios.md "Background rounds"), nil for a supervision round.
        case supervision(id: String, lines: [ChatLine], live: Bool, source: MessageSource?)
        /// Unified compact summary for consecutive non-user background activity between real user exchanges.
        case backgroundGroup(id: String, members: [BackgroundFoldMember], live: Bool, summary: BackgroundFoldSummary)
        /// A server-side cross-turn background fold placeholder (`Item.fold.scope == "background"`).
        case backgroundFold(Item)
        /// Loading, failure or load-more row inside an expanded server background fold.
        case backgroundFoldStatus(id: String, fold: Item, notice: BackgroundFoldNotice)
        case supervisionInput(Item)
        case collaboration(CollaborationCall)
        case row(ChatRow)
        case work(id: String, items: [WorkItem], live: Bool, start: Date?, end: Date?)
        case userImages(id: String, items: [Item])
        /// Two or more "while you were away" recaps in a row, as one line (they open in one drawer, newest first).
        case recaps(id: String, items: [Item])
        case workStep(group: String, item: WorkItem, first: Bool)
        /// A running subagent's card under its folded work line (#5602, as the web): it stays in view while the line is
        /// shut, by the id it has as a step of the open line, so opening the line does not draw it again.
        case agentOut(group: String, call: ToolCall)
        /// Subagents launched one after another, their cards in one grid (`SubagentGrid`); `alone`: the running ones
        /// out of their folded work line.
        case agents(group: String, calls: [ToolCall], first: Bool, alone: Bool)
        /// Two or more tool calls in a row of an open work line, as one line of chips.
        case toolRun(id: String, calls: [ToolCall], open: Bool, first: Bool)
        /// The foot of an open work card: Collapse, and the files the work changed (`ChatLines.changedFiles`).
        case workEnd(group: String, count: Int, files: [ChangedFile])
        /// A model API error (`APIErrorInfo`), repeated `count` times in a row.
        case apiError(item: Item, info: APIErrorInfo, count: Int)
        /// What the hub added to an assistant conversation: a plan, a task, a receipt… (docs/assistant/unified-entry.md).
        case feed(FeedItem)
        /// A reminder or an event the assistant added on the phone, under its turn's work line (QuickResult).
        case quick(QuickResult)
        /// Where the phone is, or the places a search found, on a map under its turn's work line (PlaceMapResult, #5543).
        case placeMap(PlaceMapResult)
        /// The date over the first line of a day (the assistant's conversation).
        case day(Date)
        /// The images an exchange's work looked at, between it and the answer (`ViewedImages`, docs/protocol/protocol.md「Images viewed this turn」).
        case viewed(id: String, images: [ViewedImage])
        /// The files a completed Agent exchange changed, shown after its final answer (`TurnChanges`, #12016).
        case turnChanges(id: String, changes: TurnChangeSet)
        /// Declarative extension views emitted out-of-band by a turn's tool calls (`ToolViews`).
        case toolViews(id: String, views: [ExtensionView])
        /// A part of a long finished answer, a row of its own (#4970, `AnswerParts`): the first has the answer's id.
        case answerPart(item: Item, part: AnswerParts.Part, index: Int, count: Int)
        /// A permission mode change the hub recorded, at the end of the exchange it happened in (#10297,
        /// `ChatLines.mergeModeChanges`); `id` from its time and kind.
        case modeChange(id: String, change: APIClient.ModeChange)
        /// The reply models on either side of a visible exchange boundary (#5055, `ModelChanges.mark`).
        case modelChange(id: String, from: String, to: String)
        #if canImport(PersonaAgentSwitch)
        /// An engine-switch handoff divider rendered in place of the generic context chip (#23393).
        case engineSwitch(id: String, handoff: EngineHandoff, item: Item, sourceSessionID: String)
        /// Status or retry notice for an unavailable or failed earlier `engine_history` leg (#23393).
        case engineHistoryNotice(id: String, kind: EngineHistoryNoticeKind)
        #endif

        var id: String {
            switch self {
            case .supervision(let id, _, _, _): id
            case .backgroundGroup(let id, _, _, _): id
            case .backgroundFold(let item): item.id
            case .backgroundFoldStatus(let id, _, _): id
            case .supervisionInput(let item): item.id
            case .collaboration(let activity): "collaboration-" + activity.call.id
            case .row(let r): r.id
            case .work(let id, _, _, _, _): id
            case .workStep(let group, let item, _): group + "/" + item.id
            case .agentOut(let group, let call): group + "/" + WorkItem.step(.call(call)).id
            case .agents(let group, let calls, _, _): group + "/agents-" + (calls.first?.id ?? "")
            case .workEnd(let group, _, _): group + "-end"
            case .toolRun(let id, _, _, _): id
            case .userImages(let id, _): id
            case .recaps(let id, _): id
            case .apiError(let item, _, _): item.id
            case .feed(let f): "feed-" + f.id
            case .quick(let q): "quick-" + q.callID
            case .placeMap(let m): "map-" + m.callID
            case .day(let d): "day-\(Int(d.timeIntervalSince1970))"
            case .viewed(let id, _): id
            case .turnChanges(let id, _): id
            case .toolViews(let id, _): id
            case .answerPart(let item, _, let index, _): ChatLine.answerPartID(item.id, index: index)
            case .modeChange(let id, _): id
            case .modelChange(let id, _, _): id
            #if canImport(PersonaAgentSwitch)
            case .engineSwitch(let id, _, _, _): id
            case .engineHistoryNotice(let id, _): id
            #endif
            }
        }
    }

    private init(_ content: Content) {
        id = content.id
        self.content = content
    }

    private init(id: String, content: Content) {
        self.id = id
        self.content = content
    }

    /// `line` drawn as `row` under its own id: the list keeps its place (`ChatLines.hidingCloseout`).
    static func replacing(_ line: ChatLine, with row: ChatRow) -> Self {
        var replaced = Self(id: line.id, content: .row(row))
        replaced.replyModel = line.replyModel
        replaced.pageOwnerID = line.pageOwnerID
        #if os(iOS)
        replaced.questionRead = line.questionRead
        replaced.questionReadSpan = line.questionReadSpan
        #endif
        return replaced
    }

    static func supervision(id: String, lines: [ChatLine], live: Bool, source: MessageSource? = nil) -> Self {
        Self(.supervision(id: id, lines: lines, live: live, source: source))
    }
    static func backgroundGroup(id: String, members: [BackgroundFoldMember], live: Bool,
                                summary: BackgroundFoldSummary) -> Self {
        Self(.backgroundGroup(id: id, members: members, live: live, summary: summary))
    }
    static func backgroundFold(_ item: Item) -> Self { Self(.backgroundFold(item)) }
    static func backgroundFoldStatus(id: String, fold: Item, notice: BackgroundFoldNotice) -> Self {
        Self(.backgroundFoldStatus(id: id, fold: fold, notice: notice))
    }
    static func supervisionInput(_ item: Item) -> Self { Self(.supervisionInput(item)) }
    static func collaboration(_ call: ToolCall, handle: String) -> Self { Self(.collaboration(CollaborationCall(call, handle: handle))) }
    static func row(_ row: ChatRow) -> Self { Self(.row(row)) }
    static func work(id: String, items: [WorkItem], live: Bool, start: Date?, end: Date?) -> Self {
        Self(.work(id: id, items: items, live: live, start: start, end: end))
    }
    static func userImages(id: String, items: [Item]) -> Self { Self(.userImages(id: id, items: items)) }
    static func recaps(id: String, items: [Item]) -> Self { Self(.recaps(id: id, items: items)) }
    static func workStep(group: String, item: WorkItem, first: Bool, plan: ChatPlan? = nil) -> Self {
        var line = Self(.workStep(group: group, item: item, first: first))
        line.plan = plan
        return line
    }
    static func agentOut(group: String, call: ToolCall) -> Self { Self(.agentOut(group: group, call: call)) }
    static func agents(group: String, calls: [ToolCall], first: Bool, alone: Bool) -> Self {
        Self(.agents(group: group, calls: calls, first: first, alone: alone))
    }
    static func workEnd(group: String, count: Int, files: [ChangedFile] = []) -> Self {
        Self(.workEnd(group: group, count: count, files: files))
    }
    static func apiError(item: Item, info: APIErrorInfo, count: Int) -> Self { Self(.apiError(item: item, info: info, count: count)) }
    static func feed(_ item: FeedItem) -> Self { Self(.feed(item)) }
    static func quick(_ result: QuickResult) -> Self { Self(.quick(result)) }
    static func placeMap(_ result: PlaceMapResult) -> Self { Self(.placeMap(result)) }
    static func day(_ date: Date) -> Self { Self(.day(date)) }
    static func modeChange(id: String, _ change: APIClient.ModeChange) -> Self { Self(.modeChange(id: id, change: change)) }
    static func modelChange(id: String, from: String, to: String, reason: String? = nil,
                            refusalFallback: ModelRefusal? = nil) -> Self {
        var line = Self(.modelChange(id: id, from: from, to: to))
        line.modelNames = (replyModelName(from), replyModelName(to))
        line.refusalReason = reason
        line.refusalFallback = refusalFallback
        return line
    }
    #if canImport(PersonaAgentSwitch)
    static func engineSwitch(id: String, handoff: EngineHandoff, item: Item, sourceSessionID: String) -> Self {
        Self(id: id, content: .engineSwitch(id: id, handoff: handoff, item: item, sourceSessionID: sourceSessionID))
    }
    static func engineHistoryNotice(id: String, kind: EngineHistoryNoticeKind) -> Self {
        Self(id: id, content: .engineHistoryNotice(id: id, kind: kind))
    }
    #endif

    /// Copies this line with a prefixed unique identity for an earlier `engine_history` section.
    func prefixed(by prefix: String) -> Self {
        var copy = self
        copy.id = prefix + id
        copy.plan = plan?.prefixed(by: prefix)
        #if os(iOS)
        copy.questionReadSpan = questionReadSpan.map {
            ChatQuestionReadSpan(firstID: prefix + $0.firstID, lastID: prefix + $0.lastID)
        }
        #endif
        return copy
    }
    static func viewed(id: String, images: [ViewedImage]) -> Self { Self(.viewed(id: id, images: images)) }
    static func turnChanges(id: String, changes: TurnChangeSet) -> Self { Self(.turnChanges(id: id, changes: changes)) }
    static func toolViews(id: String, views: [ExtensionView]) -> Self { Self(.toolViews(id: id, views: views)) }
    static func answerPart(item: Item, part: AnswerParts.Part, index: Int, count: Int) -> Self {
        Self(.answerPart(item: item, part: part, index: index, count: count))
    }
    static func answerPartID(_ id: String, index: Int) -> String {
        index == 0 ? id : id + "/part-\(index)"
    }
    static func toolRun(id: String, calls: [ToolCall], open: Bool, first: Bool) -> Self {
        Self(.toolRun(id: id, calls: calls, open: open, first: first))
    }

    func holds(_ id: String?) -> Bool {
        guard let id else { return false }
        switch content {
        case .supervision(_, let lines, _, _): return lines.contains { $0.holds(id) }
        case .backgroundGroup(_, let members, _, _):
            return members.contains { member in
                switch member {
                case .round(let line): return line.holds(id)
                case .serverFold(let item): return item.id == id
                case .feed: return false
                }
            }
        case .backgroundFold(let item): return item.id == id
        case .backgroundFoldStatus(let statusID, _, _): return statusID == id
        case .supervisionInput(let item): return item.id == id
        case .collaboration(let activity): return activity.call.id == id || activity.call.result?.id == id
        case .row(let r): return r.id == id
        case .answerPart(let item, _, _, _): return item.id == id
        case .recaps(_, let items): return items.contains { $0.id == id }
        default: return false
        }
    }

    var isInput: Bool {
        switch content {
        case .row(.user): true
        default: false
        }
    }
}
