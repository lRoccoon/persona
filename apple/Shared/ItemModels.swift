import Foundation
import PersonaWire

// Transcript item, fold, token usage, and media attachment wire models split from Models.swift.

/// A lazy picture's ref: its chat's `SessionKey.path` and its item id, "<machine>/<session>/<item id>", or
/// "<group>|<machine>/<session>/<item id>" for a chat on another group of hubs. The group says which hub has the bytes:
/// asked of the current group's hub, a chat on another group's pictures never came (#1555).
nonisolated enum ImageRef {
    static func make(_ key: SessionKey, item: String) -> String { key.path + "/" + item }

    /// The group whose hub has it, and the "<machine>/<session>/<item id>" that hub's `APIClient.image(ref:)` takes.
    static func split(_ ref: String) -> (group: String, ref: String) {
        guard let bar = ref.firstIndex(of: "|"), ref[..<bar].firstIndex(of: "/") == nil else { return ("", ref) }
        return (String(ref[..<bar]), String(ref[ref.index(after: bar)...]))
    }

    /// The chat it is from.
    static func session(_ ref: String) -> SessionKey? {
        let (group, rest) = split(ref)
        let parts = rest.split(separator: "/", maxSplits: 2).map(String.init)
        guard parts.count == 3 else { return nil }
        return SessionKey(group: group, machineID: parts[0], sessionID: parts[1])
    }
}

nonisolated struct ImagePayload: Codable, Hashable, Sendable {
    var mime: String
    /// Base64; empty when `lazy`: history pages leave the bytes out and each image is fetched when it is shown.
    var data: String
    var lazy: Bool? = nil
    var size: Int? = nil
    var width: Int? = nil
    var height: Int? = nil
    /// Where a lazy image lives: "<machine>/<session>/<item id>", "<group>|…" for another group of hubs (`ImageRef`,
    /// filled in by ChatStore).
    var ref: String? = nil

    init(mime: String, data: String) {
        self.mime = mime
        self.data = data
    }

    /// Tells images apart without comparing megabytes of base64.
    var identity: String { ref ?? (String(data.prefix(64)) + String(data.count)) }

    /// Width / height, when the hub told us (lazy images): lets a placeholder take the image's shape.
    var aspect: CGFloat? {
        guard let width, let height, width > 0, height > 0 else { return nil }
        return CGFloat(width) / CGFloat(height)
    }
}

nonisolated enum ItemKind: String, Codable, UnknownFallbackEnum {
    case text, thinking, toolUse = "tool_use", toolResult = "tool_result", notice, image, recap, fold
    /// Codex's duration row. Counted in the turn's usage, never drawn (#5426).
    case turnDuration = "turn_duration"
    /// An HTML page the reply shows (`ReplyPage`, #41217).
    case visualization
    case unknown

    /// Kinds of assistant item that count as an answer (text and HTML pages, #41874).
    /// Shared by turn building, folding, read marks, summaries, child results and actions so new answer kinds land once.
    static let answerKinds: Set<ItemKind> = [.text, .visualization]

    static func unknownFallback(_ rawValue: String) -> Self { .unknown }
}

/// An HTML page a reply shows (docs/protocol/protocol.md "Pages in a reply (`visualizations`)", #41217): its file on the
/// session's computer, or the bare file name of an Orca chat's. The item never carries the page: its card reads it
/// (`APIClient.replyPage(ref:)`). A field of an unexpected type is left unread rather than dropping the item it came with.
nonisolated struct ReplyPage: Codable, Hashable, Sendable {
    var path: String
    var title: String?
    /// "wide", or nil for a page of the usual width.
    var mode: String?
    /// Where the page is read, as a lazy picture's (`ImagePayload.ref`; filled in by ChatStore).
    var ref: String?

    private enum CodingKeys: String, CodingKey { case path, title, mode, ref }

    init(path: String, title: String? = nil, mode: String? = nil, ref: String? = nil) {
        self.path = path
        self.title = title
        self.mode = mode
        self.ref = ref
    }

    init(from decoder: Decoder) {
        let c = try? decoder.container(keyedBy: CodingKeys.self)
        path = (try? c?.decode(String.self, forKey: .path)) ?? ""
        title = try? c?.decode(String.self, forKey: .title)
        mode = try? c?.decode(String.self, forKey: .mode)
        ref = try? c?.decode(String.self, forKey: .ref)
    }

    var wide: Bool { mode == "wide" }

    /// What the page is called: its title on one line, else its file's name; "" when it has neither.
    var name: String {
        let words = (title ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return words.isEmpty ? path.split(whereSeparator: { $0 == "/" || $0 == "\\" }).last.map(String.init) ?? "" : words
    }

    /// What the page is called on screen: its title or file name, else the localized "Page".
    var displayName: String {
        let label = name
        return label.isEmpty ? String(localized: "Page [Reply Page]") : label
    }

    /// Plain-text placeholder (`[Page: <name>]`) for copy, share, forward, quote and watch.
    var plainLabel: String { Self.label(name) }

    /// Plain-text placeholder for a page with `name` (empty falls back to the localized "Page").
    static func label(_ name: String) -> String {
        let shown = name.isEmpty ? String(localized: "Page [Reply Page]") : name
        return String(localized: "[Page: \(shown)]", comment: "Plain-text placeholder for an HTML page a reply shows; its title")
    }

    /// Every HTML page shown by `reply` (same role and sequence number), each on its own line (`[Page: <name>]`),
    /// matching Android `ReplyPageCard.kt` (`pageNames`).
    static func pageNames(for reply: Item, in items: [Item], format: (String) -> String = { Self.label($0) }) -> String {
        items.compactMap { item -> String? in
            guard item.kind == .visualization, item.role == reply.role, item.seq == reply.seq else { return nil }
            return format(item.pageDisplayName)
        }.joined(separator: "\n")
    }

    /// `words` of `reply` followed by its companion HTML pages after a blank line (Android `withPageNames`, #41602).
    /// Leaves replies without companion pages untouched, trims only trailing whitespace when appending pages (keeping
    /// leading indentation), and never duplicates a page-only item's own label.
    static func withPageNames(_ words: String, reply: Item?, in items: [Item],
                              format: (String) -> String = { Self.label($0) }) -> String {
        guard let reply else { return words }
        if reply.kind == .visualization {
            let trimmed = trimTrailingWhitespace(words)
            return trimmed.isEmpty ? format(reply.pageDisplayName) : trimmed
        }
        let pages = pageNames(for: reply, in: items, format: format)
        guard !pages.isEmpty else { return words }
        let body = trimTrailingWhitespace(words)
        return body.isEmpty ? pages : body + "\n\n" + pages
    }

    private static func trimTrailingWhitespace(_ text: String) -> String {
        var end = text.endIndex
        while end > text.startIndex {
            let prev = text.index(before: end)
            guard text[prev].isWhitespace else { break }
            end = prev
        }
        return String(text[..<end])
    }
}

/// One model's request on an item (`usage` / `fold.usage`, docs/protocol/protocol.md "Token usage on items").
/// An entry with an `id` is a subagent or workflow report and is counted once. Counts are tokens; prices are elsewhere.
nonisolated struct TokenUsage: Codable, Hashable, Sendable {
    var id: String?
    var model: String?
    var input: Int64
    var output: Int64
    var cacheRead: Int64
    var cacheWrite: Int64
    var cacheWrite1h: Int64
    var fast: Bool

    /// A report (a subagent or a workflow), counted once per model and speed.
    var report: Bool { !(id ?? "").isEmpty }

    enum CodingKeys: String, CodingKey {
        case id, model, fast
        case input = "in", output = "out"
        case cacheRead = "cache_read", cacheWrite = "cache_write", cacheWrite1h = "cache_write_1h"
    }

    init(id: String? = nil, model: String? = nil, input: Int64 = 0, output: Int64 = 0, cacheRead: Int64 = 0,
         cacheWrite: Int64 = 0, cacheWrite1h: Int64 = 0, fast: Bool = false) {
        self.id = id
        self.model = model
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.cacheWrite = cacheWrite
        self.cacheWrite1h = cacheWrite1h
        self.fast = fast
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id)
        model = try c.decodeIfPresent(String.self, forKey: .model)
        input = try c.decodeIfPresent(Int64.self, forKey: .input) ?? 0
        output = try c.decodeIfPresent(Int64.self, forKey: .output) ?? 0
        cacheRead = try c.decodeIfPresent(Int64.self, forKey: .cacheRead) ?? 0
        cacheWrite = try c.decodeIfPresent(Int64.self, forKey: .cacheWrite) ?? 0
        cacheWrite1h = try c.decodeIfPresent(Int64.self, forKey: .cacheWrite1h) ?? 0
        fast = try c.decodeIfPresent(Bool.self, forKey: .fast) ?? false
    }
}

/// A built-in catalog price, USD per million tokens (`POST /api/v1/launchers/catalog`). A missing kind has no price.
nonisolated struct ModelPrice: Codable, Hashable, Sendable {
    var input: Double?
    var output: Double?
    var cacheRead: Double?
    var cacheWrite: Double?
    var cacheWrite1h: Double?

    enum CodingKeys: String, CodingKey {
        case input, output
        case cacheRead = "cache_read", cacheWrite = "cache_write", cacheWrite1h = "cache_write_1h"
    }

    init(input: Double? = nil, output: Double? = nil, cacheRead: Double? = nil, cacheWrite: Double? = nil,
         cacheWrite1h: Double? = nil) {
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.cacheWrite = cacheWrite
        self.cacheWrite1h = cacheWrite1h
    }
}

/// What a fold stands for (`fold.scope`, docs/protocol/protocol.md): a run of work a page left out (`"work"`), or a
/// server-side cross-turn background summary (`"background"`, Phase 4A). A missing scope from an older hub reads as
/// `"work"`; an unknown value from a newer hub is kept verbatim and behaves like work.
nonisolated enum FoldScope: Hashable, Sendable {
    case work
    case background
    case unknown(String)

    init(rawValue: String?) {
        let trimmed = rawValue?.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "background": self = .background
        case "work", nil, "": self = .work
        case let other?: self = .unknown(other)
        }
    }

    var rawValue: String {
        switch self {
        case .work: "work"
        case .background: "background"
        case .unknown(let value): value
        }
    }
}

/// One category count of a server background fold (`fold.categories`: `[{kind, count}]`). Unknown kinds from a newer
/// hub are kept as strings and grouped under the notice category by the UI.
nonisolated struct FoldCategoryCount: Codable, Hashable, Sendable {
    var kind: String
    var count: Int

    init(kind: String, count: Int) {
        self.kind = kind
        self.count = count
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        kind = c.decodeLossy(String.self, forKey: .kind, default: "")
        count = c.decodeLossy(Int.self, forKey: .count, default: 0)
    }

    enum CodingKeys: String, CodingKey { case kind, count }
}

/// A run of the agent's work a page left out (`Item.fold`; docs/protocol/protocol.md「Folded work」): its counts for the folded
/// work line, and its range for fetching it when the line is opened.
nonisolated struct Fold: Codable, Hashable, Sendable {
    var items: Int
    var tools: Int
    var thoughts: Int
    var until: Date?
    var throughSeq: Int
    var throughID: String
    /// `fold.scope`: `"work"` from older hubs when absent; `"background"` for a server background summary.
    var scope: String? = nil
    /// `fold.rounds`: the number of background rounds a server fold stands for (absent from older hubs).
    var rounds: Int? = nil
    /// `fold.categories`: per-category round counts of a server background fold (absent from older hubs).
    var categories: [FoldCategoryCount]? = nil
    /// The images the run's calls looked at (docs/protocol/protocol.md「Images viewed this turn」): its turn shows them before the answer
    /// while the run stays folded.
    var images: [FoldImage]? = nil
    /// The task lists the run's calls left (docs/protocol/protocol.md「Folded work」 `fold.tasks`), in order: the chat's plan
    /// while its TodoWrite is folded away (`ChatPlan.latest`, #5602).
    var tasks: [FoldTasks]? = nil
    /// The full plan as of the last result in the fold that changed it.
    var planSnapshot: PlanSnapshot? = nil
    /// The earlier start to fetch when an overlapping, shorter fold was replaced by this plan-bearing fold.
    var retainedFromSeq: Int? = nil
    /// The hub proved this supervision round is user-visible, even while its visibility tools are folded away.
    var supervisionUser: Bool? = nil
    /// The files the run's successful edits changed (docs/protocol/protocol.md「Folded work」 `fold.changes`):
    /// always a list from hubs that compute it (empty when the run edited nothing); nil from older hubs.
    var changes: [FoldChange]? = nil
    /// What the folded items used (#5426). Omitted when none of them carried usage, and from older nodes.
    var usage: [TokenUsage]? = nil
    /// Declarative UI views returned out-of-band by folded tool results (`Fold.toolViews`, UI version 12).
    var toolViews: [FoldToolView]? = nil
    /// Successful BotMux replies retained while their sending calls are folded away.
    var botmux: [BotmuxMessage]? = nil

    enum CodingKeys: String, CodingKey {
        case items, tools, thoughts, until, images, tasks, changes, usage, botmux, calls, scope, rounds, categories
        case toolViews = "tool_views"
        case planSnapshot = "plan_snapshot"
        case retainedFromSeq = "retained_from_seq"
        case supervisionUser = "supervision_user"
        case throughSeq = "through_seq", throughID = "through_id"
    }

    init(items: Int, tools: Int, thoughts: Int, until: Date? = nil, throughSeq: Int, throughID: String,
         images: [FoldImage]? = nil, tasks: [FoldTasks]? = nil, supervisionUser: Bool? = nil,
         changes: [FoldChange]? = nil, usage: [TokenUsage]? = nil, toolViews: [FoldToolView]? = nil,
         botmux: [BotmuxMessage]? = nil, planSnapshot: PlanSnapshot? = nil,
         scope: String? = nil, rounds: Int? = nil, categories: [FoldCategoryCount]? = nil) {
        self.items = items
        self.tools = tools
        self.thoughts = thoughts
        self.until = until
        self.throughSeq = throughSeq
        self.throughID = throughID
        self.scope = scope
        self.rounds = rounds
        self.categories = categories
        self.images = images
        self.tasks = tasks
        self.planSnapshot = planSnapshot
        self.supervisionUser = supervisionUser
        self.changes = changes
        self.usage = usage
        self.toolViews = toolViews
        self.botmux = botmux
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let calls = c.decodeLossy(Int.self, forKey: .calls, default: 0)
        items = c.decodeLossy(Int.self, forKey: .items, default: calls)
        tools = c.decodeLossy(Int.self, forKey: .tools, default: calls)
        thoughts = c.decodeLossy(Int.self, forKey: .thoughts, default: 0)
        until = c.decodeLossyIfPresent(Date.self, forKey: .until)
        throughSeq = c.decodeLossy(Int.self, forKey: .throughSeq, default: 0)
        throughID = c.decodeLossy(String.self, forKey: .throughID, default: "")
        scope = c.decodeLossyIfPresent(String.self, forKey: .scope)
        rounds = c.decodeLossyIfPresent(Int.self, forKey: .rounds)
        categories = c.decodeLossyIfPresent([FoldCategoryCount].self, forKey: .categories)?.filter { !$0.kind.isEmpty }
        images = c.decodeLossyIfPresent([FoldImage].self, forKey: .images)
        tasks = c.decodeLossyIfPresent([FoldTasks].self, forKey: .tasks)
        planSnapshot = try c.decodeIfPresent(PlanSnapshot.self, forKey: .planSnapshot)
        retainedFromSeq = try c.decodeIfPresent(Int.self, forKey: .retainedFromSeq)
        supervisionUser = c.decodeLossyIfPresent(Bool.self, forKey: .supervisionUser)
        changes = c.decodeLossyIfPresent([FoldChange].self, forKey: .changes)
        usage = c.decodeLossyIfPresent([TokenUsage].self, forKey: .usage)
        toolViews = c.decodeLossyIfPresent([FoldToolView].self, forKey: .toolViews)
        botmux = c.decodeLossyIfPresent([BotmuxMessage].self, forKey: .botmux)
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(items, forKey: .items)
        try c.encode(tools, forKey: .tools)
        try c.encode(thoughts, forKey: .thoughts)
        try c.encodeIfPresent(until, forKey: .until)
        try c.encode(throughSeq, forKey: .throughSeq)
        try c.encode(throughID, forKey: .throughID)
        try c.encodeIfPresent(scope, forKey: .scope)
        try c.encodeIfPresent(rounds, forKey: .rounds)
        try c.encodeIfPresent(categories, forKey: .categories)
        try c.encodeIfPresent(images, forKey: .images)
        try c.encodeIfPresent(tasks, forKey: .tasks)
        try c.encodeIfPresent(planSnapshot, forKey: .planSnapshot)
        try c.encodeIfPresent(retainedFromSeq, forKey: .retainedFromSeq)
        try c.encodeIfPresent(supervisionUser, forKey: .supervisionUser)
        try c.encodeIfPresent(changes, forKey: .changes)
        try c.encodeIfPresent(usage, forKey: .usage)
        try c.encodeIfPresent(toolViews, forKey: .toolViews)
        try c.encodeIfPresent(botmux, forKey: .botmux)
    }
}

nonisolated extension Fold {
    /// What kind of fold this is; a missing scope from an older hub reads as work.
    var foldScope: FoldScope { FoldScope(rawValue: scope) }
    var isBackground: Bool { foldScope == .background }
    /// Rounds a server background fold represents, falling back to its category counts and then one.
    var roundCount: Int {
        if let rounds, rounds > 0 { return rounds }
        let sum = (categories ?? []).reduce(0) { $0 + max(0, $1.count) }
        return sum > 0 ? sum : 1
    }
}

/// One file a folded run's successful edits changed (`Fold.changes`, docs/protocol/protocol.md「Folded work」):
/// the lines added and removed summed over the run's edits of that path. `exact` is false when an edit's input was
/// clipped for good.
nonisolated struct FoldChange: Codable, Hashable, Sendable {
    var path: String
    var add: Int
    var del: Int
    var exact: Bool

    init(path: String, add: Int, del: Int, exact: Bool = true) {
        self.path = path
        self.add = add
        self.del = del
        self.exact = exact
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        path = try c.decode(String.self, forKey: .path)
        add = try c.decodeIfPresent(Int.self, forKey: .add) ?? 0
        del = try c.decodeIfPresent(Int.self, forKey: .del) ?? 0
        exact = try c.decodeIfPresent(Bool.self, forKey: .exact) ?? true
    }

    enum CodingKeys: String, CodingKey {
        case path, add, del, exact
    }
}

/// One declarative UI view returned out-of-band by a folded run's tool_result (`Fold.toolViews`, UI version 12).
nonisolated struct FoldToolView: Codable, Hashable, Sendable {
    var itemID: String?
    var toolUseID: String
    var tool: String
    var view: ExtensionView

    enum CodingKeys: String, CodingKey {
        case tool, view
        case itemID = "item_id", toolUseID = "tool_use_id"
    }
}

/// A task list a folded run's call left (`Fold.tasks`): a TodoWrite's whole list (`replace` "todo") or a task tool's.
nonisolated struct FoldTasks: Codable, Hashable, Sendable {
    nonisolated struct Entry: Codable, Hashable, Sendable {
        var id: String
        var subject: String?
        var description: String?
        /// pending, in_progress, completed, unknown or deleted.
        var status: String?
    }

    var replace: String?
    var entries: [Entry]
    /// The call's item.
    var sourceItemID: String

    enum CodingKeys: String, CodingKey {
        case replace, entries
        case sourceItemID = "source_item_id"
    }
}

/// An image a folded run's call looked at (`Fold.images`): one its result carried (`itemID`), or a picture file Read
/// opened whose result carried none (only `path`).
nonisolated struct FoldImage: Codable, Hashable, Sendable {
    var itemID: String?
    var toolUseID: String
    var tool: String
    /// read, screenshot, browser, mcp or tool.
    var source: String
    var path: String?
    /// The machine a screenshot's or a browser's call named (an id or a name).
    var machine: String?
    var mime: String?
    var size: Int?
    var width: Int?
    var height: Int?
    /// Where its bytes are, like `ImagePayload.ref` (`ImageRef`, filled in by ChatStore).
    var ref: String? = nil

    enum CodingKeys: String, CodingKey {
        case tool, source, path, machine, mime, size, width, height, ref
        case itemID = "item_id", toolUseID = "tool_use_id"
    }
}

/// Where Claude Code compacted the context (`Item.compact`): from the transcript's compact_boundary line (`trigger`:
/// manual for /compact, auto otherwise; idle when the app saw the note of an idle compaction after it), and the notes
/// that came with it, shown when the divider is tapped.
nonisolated struct Compaction: Codable, Hashable, Sendable {
    var trigger: String?
    var preTokens: Int?
    /// The notices folded into the divider (the app's, never sent): 「上下文已压缩」「已从压缩的上下文继续」, the idle note.
    var notes: [String]?

    enum CodingKeys: String, CodingKey {
        case trigger, notes
        case preTokens = "pre_tokens"
    }

    /// Manual / Auto / While idle, for the divider; nil when the hub did not say.
    var source: String? {
        switch trigger {
        case "manual": String(localized: "Manual [Models 962f41]", comment: "How a compaction started")
        case "auto": String(localized: "Auto", comment: "How a compaction started")
        case "idle": String(localized: "While idle", comment: "How a compaction started")
        default: nil
        }
    }
}

/// A background task reporting back (`Item.task` on a notice): a command run in the background, a Monitor's event or
/// end, a subagent. The hub reads it from the notification (decoded); `TaskIndex` finds the call it came from.
nonisolated struct TaskNote: Codable, Hashable, Sendable {
    var kind: String // shell | monitor | agent | task
    var status: String?
    var title: String
    var taskID: String?
    var toolUseID: String?
    var exitCode: Int?
    var outputFile: String?
    /// A Monitor's event, a subagent's result, or the whole command when the title is its first line.
    var detail: String?

    enum CodingKeys: String, CodingKey {
        case kind, status, title, detail
        case taskID = "task_id", toolUseID = "tool_use_id", exitCode = "exit_code", outputFile = "output_file"
    }

    var failed: Bool { status == "failed" || (exitCode ?? 0) != 0 }
}

/// What a tool call came to (`outcome` on a tool_result, docs/protocol/protocol.md "Tool outcomes"), read by the node from
/// the runtime's own record so the app need not guess from the text. Only what the app draws is kept; every field is
/// optional, and a value of an unexpected type is left unread rather than dropping the item it came with.
nonisolated struct ToolOutcome: Codable, Hashable, Sendable {
    /// ok, failed, no_match, denied, blocked, interrupted, timed_out, background; or one a later node adds.
    var status: String?
    var exitCode: Int?
    /// The output's last lines, sent only when the page cut the result's text.
    var tail: String?

    enum CodingKeys: String, CodingKey { case status, tail; case exitCode = "exit_code" }

    init(status: String? = nil, exitCode: Int? = nil, tail: String? = nil) {
        self.status = status
        self.exitCode = exitCode
        self.tail = tail
    }

    init(from decoder: Decoder) {
        let c = try? decoder.container(keyedBy: CodingKeys.self)
        status = c?.decodeLossyIfPresent(String.self, forKey: .status)
        exitCode = c?.decodeLossyIfPresent(Int.self, forKey: .exitCode)
        tail = c?.decodeLossyIfPresent(String.self, forKey: .tail)
    }

    /// The call did not run, or was stopped partway: denied (by the user, a rule or a hook), blocked (refused before it
    /// ran), interrupted. Nothing it ran failed, so it is not drawn in red.
    var stopped: Bool { ["denied", "blocked", "interrupted"].contains(status) }
}

nonisolated struct Item: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var seq: Int
    var ts: Date?
    var role: String
    var kind: ItemKind
    var text: String?
    var toolUseID: String?
    var toolName: String?
    var toolInput: JSONValue?
    var isError: Bool?
    /// The hub cut `text` for the page (it ends in a 「…（已截断，点开看全文，共 N 字节）」 line): the whole is this many bytes,
    /// `APIClient.fullItem` fetches it.
    var fullSize: Int?
    var image: ImagePayload?
    /// User input typed while the agent worked and absorbed mid-turn.
    var queued: Bool?
    /// Sent by another Claude session (cross-session messaging), not typed by the user: its name.
    var from: String?
    /// A background task's notice that woke the idle agent: new work after a finished turn.
    var wake: Bool?
    /// kind == .fold: the work this item stands for.
    var fold: Fold?
    /// kind == .notice or .toolResult: a background task reporting back.
    var task: TaskNote?
    /// The id the app sent the message this item came from with (`PendingMessage.id`): on every item of it — its text,
    /// its images, a queued copy, or the notice it became (`/compact`). Nil from older hubs, or when the node could not
    /// tie it to one.
    var clientMsgID: String?
    /// Claude Code took this message back before answering it (Esc, or the app's Interrupt, before any reply): the model
    /// never had it and its words went back into Claude's input box. Set by the node on every item of the message (its
    /// words, its pictures); nil from older hubs and on anything else, which reads as not withdrawn (`isWithdrawn`). Kept
    /// in the store, never drawn as a sent message and never the start of a turn (docs/protocol/protocol.md "Withdrawn
    /// messages", #24231).
    var withdrawn: Bool? = nil
    /// kind == .notice: the context was compacted here (the hub's `compact`, or recognized by the app,
    /// `ChatStore.compactions`). Drawn as a divider across the chat (`CompactDivider`).
    var compact: Compaction?
    /// User text Persona typed in for the model (a task's notice, a scheduled run…; docs/protocol/protocol.md「Messages injected by Persona」):
    /// drawn as one line, not a bubble. Set by the hub; nil from older hubs, which `Injected.of` reads off the text.
    var injected: Injected? = nil
    /// Client-retained evidence of user-visible supervision. Survives overlap replacing a promoted work fold and is
    /// encoded in the chat cache, not a request to change the hub's visibility.
    var supervisionUser: Bool? = nil
    /// Additive display provenance; kept as JSON so future kinds and malformed optional fields remain readable.
    var source: JSONValue? = nil
    /// kind == .toolResult: what the call came to. Nil from older nodes.
    var outcome: ToolOutcome? = nil
    /// The full plan as of this tool result, when the call changed it.
    var planSnapshot: PlanSnapshot? = nil
    /// kind == .notice: an upstream refusal, drawn as a line of its own after the exchange (#4489, `RefusalNotice`).
    var modelRefusal: ModelRefusal? = nil
    /// kind == .notice: a model switch recorded in the transcript (#26534), drawn as "Switched to …" on the next reply
    /// instead of a user `/model` message bubble. Older hubs omit this field.
    var modelSwitch: String? = nil
    var turnModel: String? = nil
    /// Text belonging to the work summary, including when the node sends it unfolded.
    var narration: Bool? = nil
    /// A generated heartbeat acknowledgement from a DONT_NOTIFY envelope.
    var codexHeartbeatQuiet: Bool? = nil
    /// What the model requests this item stands for used (#5426). Older hubs omit it.
    var usage: [TokenUsage]? = nil
    /// Raw record identity for a text item with a positional ID, stable before clipping. Older nodes omit it.
    var sourceFingerprint: String? = nil
    var stored: JSONValue? = nil
    /// Computed from this page's raw pairings, never serialized.
    var ambiguousReactionPair = false
    /// The model that wrote this assistant item, including tool work after the last words. Older hubs omit it.
    var model: String? = nil
    /// The language an assistant reply is written in, "zh", "ja" or "en" (`text_lang`, #21695): set by the hub, nil when
    /// it can't tell and from older hubs. A reply already in the interface language gets no Translate button
    /// (`ReplyLanguage.offersTranslation`).
    var textLang: String? = nil
    /// kind == .toolResult: out-of-band declarative UI views (maps, routes, search pins) drawn in the chat, never shown to models.
    var toolViews: [ExtensionView]? = nil
    /// kind == .visualization: the HTML page the reply shows.
    var visualization: ReplyPage? = nil
    /// Display-only BotMux metadata; text remains the original transcript.
    var botmux: BotmuxMessage? = nil
    /// True when this item precedes the last compaction boundary (`before_compact`, #18238).
    var beforeCompact: Bool? = nil
    /// True when this item belongs to a retired engine/host segment (`retired_segment`, #18238).
    var retiredSegment: Bool? = nil
    /// Version switcher metadata attached by the server on messages replaced by in-place edit (`branch_group`, #18238).
    var branchGroup: BranchGroup? = nil
    /// Present on `GET .../items/{iid}/full` when the requested item lives in an archived branch (`branch_ref`, #18238).
    var branchRef: BranchRef? = nil
    /// Optional U7 transcript causal sequence (`causal_seq`): when present it replaces `seq` as the item's effective
    /// causal sequence for chat timeline ordering; nil from older hubs.
    var causalSeq: Int? = nil
    /// Optional U7 transcript turn identity (`turn_id`) used by branch-rewind turn retirement; nil from older hubs.
    var turnID: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, seq, ts, role, kind, text, image, queued, from, wake, fold, task, compact, injected, source, outcome, usage, model, botmux
        case visualization
        case withdrawn
        case modelRefusal = "model_refusal", modelSwitch = "model_switch", turnModel = "turn_model", narration, codexHeartbeatQuiet = "codex_heartbeat_quiet"
        case stored, sourceFingerprint = "source_fingerprint", textLang = "text_lang"
        case toolUseID = "tool_use_id", toolName = "tool_name", toolInput = "tool_input", isError = "is_error", fullSize = "full_size",
             clientMsgID = "client_msg_id", supervisionUser = "supervision_user"
        case toolViews = "tool_views"
        case planSnapshot = "plan_snapshot"
        case beforeCompact = "before_compact", retiredSegment = "retired_segment", branchGroup = "branch_group", branchRef = "branch_ref"
        case causalSeq = "causal_seq", turnID = "turn_id"
    }

    /// Effective U7 causal sequence of this transcript item: positive `causal_seq` when present, else positive `seq`, else 0.
    var effectiveCausalSeq: Int {
        if let causalSeq, causalSeq > 0 { return causalSeq }
        return seq > 0 ? seq : 0
    }

    /// Claude Code took the message back unanswered (`withdrawn`); absent reads as false.
    var isWithdrawn: Bool { withdrawn == true }

    /// A non-message `model_switch` transcript notice (#26534): rendered on the next reply instead of as a message.
    var isModelSwitch: Bool { role == "system" && kind == .notice && modelSwitch != nil }

    /// The text without the line the hub adds where it cut it (the app offers the whole text itself).
    var cutText: String {
        guard fullSize != nil, let text, let r = text.range(of: "\n…（已截断", options: .backwards) else { return text ?? "" } // i18n-ignore: matches the hub's text
        return String(text[..<r.lowerBound])
    }

    /// Whether this item is an assistant answer (`ItemKind.answerKinds`: text or HTML page, #41874).
    var isAnswer: Bool { role == "assistant" && ItemKind.answerKinds.contains(kind) }

    /// Whether this item carries answer content: non-blank assistant text, or an assistant HTML page.
    var hasAnswerContent: Bool {
        guard isAnswer else { return false }
        switch kind {
        case .text: return !(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .visualization: return true
        default: return false
        }
    }

    /// Display title of a visualization item (its title or file name, else the localized "Page").
    var pageDisplayName: String {
        visualization?.displayName ?? String(localized: "Page [Reply Page]")
    }

    /// Plain-text placeholder of a visualization item (`[Page: <name>]` in the interface language).
    var pageLabel: String {
        ReplyPage.label(visualization?.name ?? "")
    }

    /// Short plain summary of an answer item: trimmed words for text, display title for an HTML page.
    var answerSummaryText: String {
        switch kind {
        case .visualization: return pageDisplayName
        default: return (text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        }
    }

    /// Non-blank text written by the same reply (`role` and `seq`) when this item is an HTML page.
    func companionAnswerText(in items: [Item]) -> Item? {
        guard kind == .visualization else { return nil }
        return items.last { $0.kind == .text && $0.role == role && $0.seq == seq && $0.hasAnswerContent }
    }
}

/// Safe display metadata from the node. Unknown kinds remain decodable and fall back to the original transcript.
nonisolated struct BotmuxMessage: Codable, Hashable, Sendable {
    var kind: String
    var text: String
    var sender: String?
    var senderType: String?
    var quoted: Bool?
    var topicContext: Bool?
    var thread: Bool?
    var attachments: Int?
    var attachmentMeta: [Attachment]?
    var mentions: [String]?
    var source: String?
    var final: Bool?
    var voice: Bool?
    var truncated: Bool?

    var isInbound: Bool { kind == "message" || kind == "trigger" }

    enum CodingKeys: String, CodingKey {
        case kind, text, sender, quoted, thread, attachments, mentions, source, final, voice, truncated
        case senderType = "sender_type", topicContext = "topic_context", attachmentMeta = "attachment_meta"
    }

    nonisolated struct Attachment: Codable, Hashable, Sendable {
        var kind: String
        var name: String?
        var mimeType: String?

        enum CodingKeys: String, CodingKey {
            case kind, name
            case mimeType = "mime_type"
        }
    }
}
