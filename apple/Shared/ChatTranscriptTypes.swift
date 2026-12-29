import Foundation
import Observation
import os
import PersonaWire

/// One tool invocation with its result, as shown in a chat.
nonisolated struct ToolCall: Identifiable, Hashable, Sendable {
    var use: Item
    var result: Item?
    var images: [ImagePayload] = []
    var results: [Item] = []
    var agentStatus: String?
    var toolViews: [ExtensionView] = []

    var id: String { use.id }
    var name: String { folded?.name ?? use.toolName ?? "tool" }
    var input: JSONValue { folded?.input ?? use.toolInput ?? .object([:]) }
    private var folded: (name: String, input: JSONValue)? {
        HubNaming.foldedPersonaTool(use.toolName, input: use.toolInput)
    }
    var isRunning: Bool {
        if let agentStatus { return !SubagentDelivery.isTerminal(agentStatus) }
        return result == nil
    }
    var isError: Bool { agentStatus == "failed" || agentStatus == "error" || (result?.isError ?? false) }
    /// What it came to, when the node said (`ToolOutcome`).
    var outcome: ToolOutcome? { result?.outcome }
    /// An error that is not the call being denied, refused or interrupted: what it ran failed. The red a row and its
    /// chip turn; `isError` still says the model got an error back.
    var failed: Bool { isError && !(outcome?.stopped ?? false) }
}

nonisolated extension ChatRow {
    /// The item of a user input row, including image-only messages.
    var userInput: Item? {
        switch self {
        case .user(let i): i
        case .image(let i) where i.role == "user" && i.toolUseID == nil: i
        default: nil
        }
    }

    var isUserInput: Bool { userInput != nil }

    /// The item of an assistant answer row (words or HTML page, matching `ItemKind.answerKinds`, #41874).
    var answerItem: Item? {
        switch self {
        case .assistant(let i), .page(let i): i
        default: nil
        }
    }

    var isAnswer: Bool { answerItem != nil }

    /// The transcript items the row was built from.
    var items: [Item] {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .page(let i), .recap(let i), .backgroundFold(let i): [i]
        case .tools(let steps): steps.flatMap { step in
            switch step {
            case .call(let call): [call.use] + [call.result].compactMap { $0 }
            case .thought(let i), .folded(let i), .planResult(let i): [i]
            }
        }
        }
    }
}

nonisolated enum ChatRow: Identifiable, Hashable, Sendable {
    case user(Item)
    case assistant(Item)
    case thinking(Item)
    case tools([ToolStep])
    case notice(Item)
    case image(Item)
    /// An HTML page the reply shows (`Item.visualization`, #41217): part of the answer, never of the work.
    case page(Item)
    case recap(Item)
    /// A server-side cross-turn background fold placeholder (`Item.fold.scope == "background"`): one compact row
    /// between exchanges, expanded on demand.
    case backgroundFold(Item)

    /// An answer or a notice that may be a model API error (`APIErrorInfo` decides).
    var errorCandidate: Item? {
        switch self {
        case .assistant(let i), .notice(let i): i
        default: nil
        }
    }

    var id: String {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .page(let i), .recap(let i), .backgroundFold(let i): i.id
        case .tools(let steps): "tools-" + (steps.first?.id ?? "")
        }
    }
}

nonisolated extension ChatRow {
    var firstTS: Date? {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .page(let i), .recap(let i): i.ts
        case .backgroundFold(let i): i.ts
        case .tools(let steps): steps.lazy.compactMap(\.firstTS).first
        }
    }
    var lastTS: Date? {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .page(let i), .recap(let i): i.ts
        case .backgroundFold(let i): i.fold?.until ?? i.ts
        case .tools(let steps): steps.reversed().lazy.compactMap(\.lastTS).first
        }
    }
}

/// A step inside a run of tool activity: a call, a thought between calls, or a run of them the page left out
/// (`Item.fold`, fetched when the work line is opened).
nonisolated enum ToolStep: Identifiable, Hashable, Sendable {
    case call(ToolCall)
    case thought(Item)
    case folded(Item)
    /// A plan result whose tool call is outside the loaded work. It has no visible tool row.
    case planResult(Item)

    var id: String {
        switch self {
        case .call(let c): c.id
        case .thought(let i), .folded(let i), .planResult(let i): i.id
        }
    }
    var firstTS: Date? {
        switch self {
        case .call(let c): c.use.ts
        case .thought(let i), .folded(let i), .planResult(let i): i.ts
        }
    }
    var lastTS: Date? {
        switch self {
        case .call(let c): c.result?.ts ?? c.use.ts
        case .thought(let i), .planResult(let i): i.ts
        case .folded(let i): i.fold?.until ?? i.ts
        }
    }
    /// Tool calls and thoughts in it (a fold counts what it stands for).
    var tools: Int {
        switch self {
        case .call: 1
        case .thought, .planResult: 0
        case .folded(let i): i.fold?.tools ?? 0
        }
    }
    var thoughts: Int {
        switch self {
        case .call, .planResult: 0
        case .thought: 1
        case .folded(let i): i.fold?.thoughts ?? 0
        }
    }
}

/// One exchange: what the user said (including messages queued while the agent worked), everything the agent did,
/// and its final answer. Finished turns render as messages → one folded "process" row → the answer.
nonisolated struct Turn: Identifiable, Hashable, Sendable {
    var id: String
    var users: [ChatRow] = []
    var process: [ChatRow] = []
    var answer: ChatRow?
    var trailing: [ChatRow] = [] // notices that belong to the turn (e.g. "interrupted")
    /// The background task that woke the idle agent for this exchange (its notice, or a subagent's report): the row it
    /// opens with. Empty when a message opened it.
    var wakes: [Item] = []
    /// Automated inputs this turn took in while the owner's request was unanswered (#38608): they open no round.
    var continued: Set<String> = []
    /// Everything the agent did in arrival order, answer included.
    var steps: [ChatRow] = []
    /// Messages and steps in arrival order (how the running turn is shown: input sent mid-turn stays where it was sent).
    var ordered: [ChatRow] = []

    /// From the first message to the last thing the agent did ("Worked 5 min 12 s").
    var startedAt: Date? { (users + steps).lazy.compactMap(\.firstTS).first }
    var endedAt: Date? { (steps + trailing).reversed().lazy.compactMap(\.lastTS).first }

    var toolCount: Int {
        process.reduce(0) { n, r in
            if case .tools(let steps) = r { return n + steps.reduce(0) { $0 + $1.tools } }
            return n
        }
    }
    var thoughtCount: Int {
        process.reduce(0) { n, r in
            switch r {
            case .thinking: return n + 1
            case .tools(let steps): return n + steps.reduce(0) { $0 + $1.thoughts }
            default: return n
            }
        }
    }
    var interimCount: Int { process.filter { if case .assistant = $0 { true } else { false } }.count }
}

nonisolated enum SubagentDelivery {
    static func isTerminal(_ status: String?) -> Bool {
        switch status {
        case "completed", "failed", "error", "killed", "stopped": true
        default: false
        }
    }

    static func isReceipt(_ item: Item) -> Bool {
        if let task = item.task, task.kind == "agent" {
            guard task.status == "running" || task.status == "waiting", task.detail == nil else { return false }
        }
        let text = item.text ?? ""
        return text.hasPrefix("Async agent launched successfully") || text.contains("moved to the background (ID:")
    }

    static func isWake(_ row: ChatRow) -> Bool {
        guard case .notice(let item) = row else { return false }
        return item.kind == .toolResult && item.task?.kind == "agent" && item.wake == true
    }
}

/// Background tasks and the calls that started them: a notice names its call by tool_use_id, or only by the task id
/// the call's result announced ("running in background with ID: …", "Monitor started (task …"). Built with the
/// rows; a call outside the loaded items is simply not found.
nonisolated struct TaskIndex: Equatable, Sendable {
    /// A call's notices, oldest first, by the call's tool_use_id.
    var notes: [String: [TaskNote]] = [:]
    var reports: [String: [Item]] = [:]
    var agentStatuses: [String: String] = [:]
    /// The call a notice came from (notice item id → tool_use_id).
    var calls: [String: String] = [:]
    /// Calls whose result says they went to the background (they may not have reported back yet).
    var started: Set<String> = []
    /// What each of those calls was: its description, and when it started.
    var descriptions: [String: String] = [:]
    var startedAt: [String: Date] = [:]
    /// Every call in the lines, and those whose result is in (`Subagent.running(in:)`).
    var asked: Set<String> = []
    var answered: Set<String> = []

    /// A subagent's id only after "agentId:", as the node reads it: Claude Code 2.1.319's receipt opens with "including the
    /// agentId below", and "below" taken for the id left its notice without its card (#6381).
    nonisolated(unsafe) private static let launched = /(?:(?:running in background with ID|Monitor started \(task|moved to the background \(ID):?|agentId:)\s*([A-Za-z0-9_-]+)/

    static func build(_ items: [Item]) -> TaskIndex {
        var x = TaskIndex()
        var byTask: [String: String] = [:]
        var uses: [String: Item] = [:]
        for it in items {
            switch it.kind {
            case .toolUse:
                if let id = it.toolUseID { uses[id] = it; x.asked.insert(id) }
            case .toolResult:
                if let id = it.toolUseID { x.answered.insert(id) }
                if let id = it.toolUseID, let note = it.task, note.kind == "agent" {
                    x.agentStatuses[id] = note.status ?? ""
                    x.notes[id, default: []].append(note)
                    x.calls[it.id] = id
                    if !SubagentDelivery.isReceipt(it), !(it.text ?? "").isEmpty {
                        x.reports[id, default: []].append(it)
                    }
                    if let task = note.taskID { byTask[task] = id }
                }
                if it.task?.kind == "agent", !SubagentDelivery.isReceipt(it) { continue }
                guard let id = it.toolUseID, let text = it.text, text.contains("background") || text.contains("Monitor started") || text.contains("agentId"),
                      let m = text.firstMatch(of: launched) else { continue }
                // A subagent that ran to its end says its agentId under its report too (to go on with SendMessage):
                // only its launch receipt means it went to the background (#5602: every finished one read as such).
                if let use = uses[id], use.toolName == "Agent" || use.toolName == "Task",
                   !text.contains("Async agent launched"), !text.contains("moved to the background"), use.toolInput?["run_in_background"]?.bool != true {
                    continue
                }
                byTask[String(m.1)] = id
                x.started.insert(id)
                if let use = uses[id] {
                    x.descriptions[id] = use.toolInput?["description"]?.string
                    x.startedAt[id] = use.ts
                }
            case .notice:
                guard let n = it.task, let call = n.toolUseID ?? n.taskID.flatMap({ byTask[$0] }) else { continue }
                x.notes[call, default: []].append(n)
                x.calls[it.id] = call
                if n.kind == "agent", n.status != "event", x.agentStatuses[call] != nil {
                    x.agentStatuses[call] = n.status ?? ""
                }
                if n.kind == "agent", n.status != "event", n.detail?.isEmpty == false {
                    var report = it
                    report.kind = .toolResult
                    report.role = "user"
                    report.toolUseID = call
                    report.text = n.detail
                    report.fullSize = nil
                    report.isError = n.failed || n.status == "error"
                    x.reports[call, default: []].append(report)
                }
                if x.descriptions[call] == nil, let use = uses[call] {
                    x.descriptions[call] = use.toolInput?["description"]?.string
                    x.startedAt[call] = use.ts
                }
            default: break
            }
        }
        return x
    }
}

/// Rows grouped for display: turns, plus standalone rows (recaps, compaction notices) between them.
nonisolated enum ChatBlock: Identifiable, Hashable, Sendable {
    case turn(Turn)
    case row(ChatRow)

    var id: String {
        switch self {
        case .turn(let t): "turn-" + t.id
        case .row(let r): r.id
        }
    }

    /// An input Persona or another conversation wrote, or a wake, rather than the owner's own words (the hub's
    /// `isAutomatedRoundInput`). An owner quote, a subscription or a user-level supervision counts as the owner's.
    static func isAutomatedInput(_ item: Item) -> Bool {
        if item.wake == true { return true }
        guard item.role == "user", item.kind == .text else { return false }
        if MessageSource.hasOwnerRequestContext(item.text ?? "") { return false }
        let injected = Injected.of(item)
        if injected?.level == "user" { return false }
        let source = MessageSource.of(item)
        if source?.ownerVisible == true { return false }
        if injected != nil { return true }
        return source.map { MessageSource.automatedKinds.contains($0.kind) } ?? false
    }

    /// Inputs and wakes written after the runtime recorded that the turn was over. The record itself is never a row.
    static func inputsAfterTurnEnd(_ items: [Item]) -> Set<String> {
        var out: Set<String> = []
        var ended = false
        for item in items {
            if item.kind == .turnDuration {
                ended = true
            } else if ended, item.isUserInput || item.wake == true {
                out.insert(item.id)
                ended = false
            }
        }
        return out
    }

    /// Whether the automated input opening `rest` arrived while the owner's turn (`own`, since the owner's input) was
    /// still working: tools called, no closing record and no final answer yet (#38608). The turn then goes on and the
    /// answer that follows is the owner's. A stretch that closes quietly and writes nothing after it stands alone.
    private static func continuesOwnerTurn(_ own: ArraySlice<ChatRow>, trailing: [ChatRow], rest: ArraySlice<ChatRow>) -> Bool {
        guard trailing.isEmpty, let opening = rest.first else { return false }
        var items: [Item] = []
        for row in own {
            if case .notice(let item) = row, item.compact != nil { return false }
            items += row.items
        }
        guard items.contains(where: { $0.kind == .toolUse || $0.kind == .fold }),
              Supervision.lastFormalReply(items) == nil else { return false }
        let entry = opening.userInput?.entry
        let stretch = [opening] + rest.dropFirst().prefix { row in
            if case .backgroundFold = row { return false }
            if case .notice(let item) = row { return item.wake != true }
            guard let input = row.userInput, input.entry != entry else { return true }
            return input.queued == true && isAutomatedInput(input)
        }
        let after = stretch.flatMap(\.items)
        let results = after.reduce(into: [String: Item]()) { out, item in
            if item.kind == .toolResult, let id = item.toolUseID { out[id] = item }
        }
        guard let closed = Supervision.quietClose(after, results: results) else { return true }
        guard let reply = Supervision.lastFormalReply(after) else { return false }
        return (reply.seq, reply.part) > (closed.seq, closed.part)
    }

    /// Whether an adjacent pair belongs to one transcript input record. The server and Android use this before
    /// client IDs or entry prefixes can join multipart text and image rows.
    private static func sameTurnInputRecord(_ previous: Item, _ candidate: Item) -> Bool {
        guard isTurnInput(previous), isTurnInput(candidate) else { return false }
        let previousPrefix = turnInputPrefix(previous)
        let candidatePrefix = turnInputPrefix(candidate)
        if previous.seq > 0 && candidate.seq > 0 {
            guard previous.seq == candidate.seq else { return false }
            return previousPrefix.isEmpty || candidatePrefix.isEmpty || previousPrefix == candidatePrefix
        }
        return previous.seq == 0 && candidate.seq == 0 &&
            !previousPrefix.isEmpty && previousPrefix == candidatePrefix && previous.id != candidate.id
    }

    private static func turnInputPrefix(_ item: Item) -> String {
        let id = item.id
        guard let separator = id.lastIndex(of: "#"), separator > id.startIndex else { return "" }
        return String(id[..<separator])
    }

    private static func isTurnInput(_ item: Item) -> Bool {
        item.role == "user" && item.queued != true && item.toolUseID == nil &&
            (item.kind == .text || item.kind == .image)
    }

    /// Multipart compatibility after record boundaries match. A tagged send can only be continued by a plain image;
    /// a later text send starts a separate message even when its entry prefix is shared.
    private static func sameTurnInputGroupMember(
        groupClientID: String,
        groupSource: MessageSource?,
        groupRelayID: String,
        groupHasNonImage: Bool,
        candidate: Item,
    ) -> Bool {
        let candidateClientID = candidate.clientMsgID ?? ""
        let candidateSource = MessageSource.of(candidate)
        let candidateRelayID = MessageSource.relayID(candidate)

        switch true {
        case !groupClientID.isEmpty && !candidateClientID.isEmpty:
            guard groupClientID == candidateClientID else { return false }
        case !groupClientID.isEmpty && candidateClientID.isEmpty:
            guard candidate.kind == .image, candidateSource == nil, candidateRelayID.isEmpty else { return false }
        case groupClientID.isEmpty && !candidateClientID.isEmpty:
            guard !groupHasNonImage, groupSource == nil, groupRelayID.isEmpty else { return false }
        default:
            break
        }

        if !groupRelayID.isEmpty && !candidateRelayID.isEmpty {
            guard groupRelayID == candidateRelayID else { return false }
        } else if groupClientID.isEmpty && candidateClientID.isEmpty {
            if !groupRelayID.isEmpty, candidate.kind != .image { return false }
            if !candidateRelayID.isEmpty, groupHasNonImage { return false }
        }

        // Two present sources must agree: matching provenance continues the record, a different source starts a new
        // message. This precedes the client-id and image-only fallbacks, matching the server and Android ordering.
        if let groupSource, let candidateSource { return groupSource == candidateSource }
        if !groupClientID.isEmpty || !candidateClientID.isEmpty { return true }
        if let groupSource { return candidate.kind == .image }
        if let candidateSource { return !groupHasNonImage }
        return true
    }

    /// `ended`: the inputs written after a turn's closing record (`inputsAfterTurnEnd`).
    static func build(_ rows: [ChatRow], ended: Set<String> = []) -> [ChatBlock] {
        var blocks: [ChatBlock] = []
        var current: Turn?
        // Where the owner's latest input opened in `current.ordered`; nil when the exchange is not the owner's.
        var ownerStart: Int?
        // Server-compatible multipart identity for the owner input currently opening the turn.
        var ownerGroupStarted = false
        var ownerGroupClientID = ""
        var ownerGroupSource: MessageSource?
        var ownerGroupRelayID = ""
        var ownerGroupHasNonImage = false
        // A Persona-written input's image/text blocks share one transcript entry even when an image carries no source.
        var automatedEntry: String?

        func resetOwnerGroup() {
            ownerGroupStarted = false
            ownerGroupClientID = ""
            ownerGroupSource = nil
            ownerGroupRelayID = ""
            ownerGroupHasNonImage = false
            automatedEntry = nil
        }

        func startOwnerGroup(_ item: Item) {
            ownerGroupStarted = true
            ownerGroupClientID = item.clientMsgID ?? ""
            ownerGroupSource = MessageSource.of(item)
            ownerGroupRelayID = MessageSource.relayID(item)
            ownerGroupHasNonImage = item.kind != .image
        }

        func updateOwnerGroup(_ item: Item) {
            if ownerGroupClientID.isEmpty, let clientID = item.clientMsgID, !clientID.isEmpty {
                ownerGroupClientID = clientID
            }
            if ownerGroupSource == nil { ownerGroupSource = MessageSource.of(item) }
            if ownerGroupRelayID.isEmpty { ownerGroupRelayID = MessageSource.relayID(item) }
            if item.kind != .image { ownerGroupHasNonImage = true }
        }

        func close() {
            ownerStart = nil
            resetOwnerGroup()
            guard var t = current else { return }
            // The answer is the last thing the assistant said; everything before it is process.
            // Prefer the last text reply when a reply has companion pages, falling back to a page-only answer (#41874).
            // (Steps after the final words, rare trailing tool calls, stay in the process.)
            t.steps = t.process
            if let i = t.process.lastIndex(where: { if case .assistant = $0 { true } else { false } })
                ?? t.process.lastIndex(where: \.isAnswer) {
                t.answer = t.process.remove(at: i)
            }
            blocks.append(.turn(t))
            current = nil
        }

        var messageEntry: String?
        // Persists across recap/continuation blocks until the next actual input, not merely until `close`.
        var supervisionRound = false
        for (n, row) in rows.enumerated() {
            if let item = row.userInput {
                let sameEntry = current?.ordered.last?.isUserInput == true && item.entry == messageEntry
                let supervision = Injected.of(item)?.isSupervision == true
                let automated = isAutomatedInput(item)
                let sameAutomatedEntry = sameEntry && (automated || automatedEntry == item.entry)
                let ownerRecord = !automated && item.queued != true && !sameAutomatedEntry
                let previousUserInput = current?.ordered.last?.userInput
                let previousIsOwnerRecord = previousUserInput.map {
                    !isAutomatedInput($0) && $0.queued != true
                } ?? false
                let sameOwnerGroup = ownerRecord && ownerGroupStarted && previousIsOwnerRecord &&
                    (previousUserInput.map { previous in
                        sameTurnInputRecord(previous, item) &&
                            sameTurnInputGroupMember(
                                groupClientID: ownerGroupClientID,
                                groupSource: ownerGroupSource,
                                groupRelayID: ownerGroupRelayID,
                                groupHasNonImage: ownerGroupHasNonImage,
                                candidate: item,
                            )
                    } ?? false)
                if automated, !sameEntry, !ended.contains(item.id), let turn = current, let start = ownerStart,
                   continuesOwnerTurn(turn.ordered[start...], trailing: turn.trailing, rest: rows[n...]) {
                    current!.users.append(row)
                    current!.ordered.append(row)
                    current!.continued.insert(item.id)
                    messageEntry = item.entry
                    automatedEntry = item.entry
                    continue
                }
                if current != nil,
                   sameAutomatedEntry || sameOwnerGroup ||
                   (item.queued == true && !supervision && !supervisionRound) {
                    if !sameOwnerGroup, !sameEntry, !automated { ownerStart = current!.ordered.count }
                    current!.users.append(row)
                    current!.ordered.append(row)
                    if ownerRecord {
                        updateOwnerGroup(item)
                    } else if item.queued == true && !automated {
                        resetOwnerGroup()
                    } else if sameAutomatedEntry {
                        automatedEntry = item.entry
                    }
                } else {
                    close()
                    current = Turn(id: row.id, users: [row], ordered: [row])
                    ownerStart = automated ? nil : 0
                    if ownerRecord { startOwnerGroup(item) } else { resetOwnerGroup() }
                    if automated { automatedEntry = item.entry }
                }
                if !sameEntry { supervisionRound = supervision }
                messageEntry = item.entry
                continue
            }
            switch row {
            case .recap:
                close()
                blocks.append(.row(row))
            case .backgroundFold:
                close()
                blocks.append(.row(row))
            case .notice(let item):
                // A model switch (#26534) closes the prior exchange so it never folds into the previous turn's work;
                // it draws nothing of its own and marks the next reply (`ModelChanges.markReplyModels`).
                if item.isModelSwitch {
                    close()
                    blocks.append(.row(row))
                } else if item.modelRefusal != nil {
                    // An upstream refusal (#4489): a line of its own after the exchange, never folded into the work row.
                    if current == nil { current = Turn(id: row.id) }
                    current!.trailing.append(row)
                } else if item.wake == true {
                    // A background task woke the idle agent: the turn before it was over, and the last words of that
                    // turn stay its answer. The work it woke is an exchange of its own that opens with the notice,
                    // where a message would be (#9140: kept in the exchange before it, each woken turn's last words
                    // took the answer's place and the real answer folded into the work). After a recap it follows
                    // the recap. A wake inside the owner's still unanswered turn stays in it (#38608).
                    if !ended.contains(item.id), let turn = current, let start = ownerStart,
                       continuesOwnerTurn(turn.ordered[start...], trailing: turn.trailing, rest: rows[n...]) {
                        current!.process.append(row)
                        current!.ordered.append(row)
                        current!.wakes.append(item)
                    } else {
                        close()
                        current = Turn(id: row.id, process: [row], wakes: [item], ordered: [row])
                    }
                } else if current == nil {
                    // e.g. a background command finishing after a recap: part of the (next) work, never its own line.
                    current = Turn(id: row.id)
                    current!.process.append(row)
                    current!.ordered.append(row)
                } else if item.task == nil, (item.text ?? "").contains("中断") { // i18n-ignore: matches the hub's notice
                    current!.trailing.append(row)
                } else {
                    current!.process.append(row)
                    current!.ordered.append(row)
                }
            default:
                if current == nil { current = Turn(id: row.id) }
                current!.process.append(row)
                current!.ordered.append(row)
            }
        }
        close()
        return blocks
    }
}

/// One lazily loaded range of a server-side background fold (`fold.scope == "background"`), kept in session memory
/// by `fold.id` and never written to the persistent chat cache.
nonisolated struct ExpandedBackgroundFold: Equatable, Sendable {
    var items: [Item]
    var more: Bool
    var nextFrom: Int?
}

nonisolated enum BackgroundFoldLoadState: Equatable, Sendable {
    case loading
    case failed(String)
    case loaded(ExpandedBackgroundFold)
}

/// Where a batch of items sits in the transcript (the hub's `history` / `from_seq` / `to_seq` / `committed_to_seq`; nil from older hubs).
nonisolated struct ItemSpan: Sendable, Equatable {
    /// The version of the transcript file; another one means it was replaced and its seqs started over.
    var history: String?
    /// The seq the batch continues from (catch-up, live pushes, after_seq pages); nil for pages from the end.
    var from: Int?
    /// The last line the batch accounts for: lines without items count, so it is often past its last item.
    var to: Int?
    /// Stable persisted watermark when a live synthetic projection inflated `to` past durable history; nil means `to` is committed.
    var committedToSeq: Int? = nil
    var clearFloorSeq: Int? = nil
}

nonisolated extension Item {
    /// The transcript entry, shared by all of one input's text and image blocks.
    var entry: String { String(id.prefix { $0 != "#" }) }

    var isUserInput: Bool { role == "user" && (kind == .text || (kind == .image && toolUseID == nil)) }

    /// The block within its transcript line (ids end in "#<n>").
    var part: Int { Self.part(of: id) }

    static func part(of id: String) -> Int {
        guard let hash = id.lastIndex(of: "#") else { return 0 }
        return Int(id[id.index(after: hash)...]) ?? 0
    }

    /// Work a fold may stand for: tool calls, their results and images, thoughts, narration text, work folds. A
    /// server background fold (`scope == "background"`) is a cross-turn summary, never work of one turn.
    var isWork: Bool {
        switch kind {
        case .thinking, .toolUse, .toolResult: true
        case .fold: fold?.isBackground != true
        // Only a fold's range distinguishes narration from a final assistant answer.
        case .text: role == "assistant"
        case .image: toolUseID != nil
        default: false
        }
    }

    var foldStartSeq: Int { fold?.retainedFromSeq ?? seq }
    var foldRequestID: String { "\(foldStartSeq)/\(fold?.throughID ?? "")" }

    /// This fold's range holds `other` (by line, then block).
    func folds(_ other: Item) -> Bool {
        guard let f = fold else { return false }
        return (other.seq, other.part) >= (seq, part) && (other.seq, other.part) <= (f.throughSeq, Self.part(of: f.throughID))
    }
}

nonisolated extension Fold {
    var endPosition: (Int, Int) { (throughSeq, Item.part(of: throughID)) }
}

/// Transcript items and live state of one session, shared by every view showing it.
/// Pre-derived latest computer tool invocation from `ChatStore`'s async `blocks` pipeline so view bodies never scan
/// `store.items` (P4/P5, #48751).
nonisolated struct ChatComputerCall: Hashable, Sendable {
    var toolName: String
    var toolInput: JSONValue
    var toolUseID: String
    var running: Bool
    /// Deterministic timestamp from the transcript (`result.ts ?? use.ts`); `nil` when neither carries a timestamp so
    /// equality stays stable across rebuilds.
    var at: Date?

    static func isCuaTool(_ name: String) -> Bool {
        let lower = name.lowercased()
        return lower.hasPrefix("mcp__cua") || lower.contains("cua-driver") || lower.contains("cua_driver")
    }

    static func isComputerTool(_ name: String) -> Bool {
        let base = HubNaming.baseToolName(name)
        return base == "computer_run" || base == "computer_state" || isCuaTool(name)
    }

    static func latest(in items: [Item], window: Int = 300) -> ChatComputerCall? {
        var resultAt: [String: Date] = [:]
        for item in items.suffix(window).reversed() {
            if item.kind == .toolResult, let id = item.toolUseID {
                resultAt[id] = item.ts ?? .distantPast
            }
            guard item.kind == .toolUse, let name = item.toolName, isComputerTool(name), let id = item.toolUseID else { continue }
            let done = resultAt[id]
            return ChatComputerCall(
                toolName: name,
                toolInput: item.toolInput ?? .object([:]),
                toolUseID: id,
                running: done == nil,
                at: done ?? item.ts
            )
        }
        return nil
    }
}

/// Derived read-only transcript metadata published alongside `blocks` in `ChatStore`'s async rebuild pipeline.
nonisolated struct ChatStoreDerived: Equatable, Sendable {
    var latestComputerCall: ChatComputerCall? = nil
    var workflowFoldIndex: WorkflowFoldIndex = .empty
    var latestPlanSource: ChatPlan.Latest = .transcript(nil)

    static let empty = ChatStoreDerived()

    static func build(_ items: [Item]) -> ChatStoreDerived {
        ChatStoreDerived(
            latestComputerCall: ChatComputerCall.latest(in: items),
            workflowFoldIndex: WorkflowFoldIndex.build(items),
            latestPlanSource: ChatPlan.newest(in: items)
        )
    }
}
