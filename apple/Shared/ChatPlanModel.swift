import Foundation
import PersonaWire

/// A plan update in the work timeline opens the whole list. A pill above the composer
/// follows the newest plan while its row is out of view (#5602).
nonisolated struct ChatPlan: Equatable, Sendable {
    struct Todo: Equatable, Sendable {
        var content: String
        /// completed, in_progress or pending.
        var status: String
        var activeForm: String?
    }

    /// The item whose work row shows this plan, when that row is loaded.
    let callID: String
    let todos: [Todo]
    let done: Int
    let total: Int
    let step: Int?
    let current: String?

    var allDone: Bool { total > 0 && done == total }
    var isDisplayable: Bool { total >= 2 && !todos.isEmpty }

    private init(callID: String, todos: [Todo], done: Int, total: Int, step: Int?, current: String?) {
        self.callID = callID
        self.todos = todos
        self.done = done
        self.total = total
        self.step = step
        self.current = current
    }

    init(callID: String, todos: [Todo]) {
        let index = Self.currentIndex(todos.map(\.status))
        self.init(callID: callID, todos: todos, done: todos.count(where: { $0.status == "completed" }),
                  total: todos.count, step: index.map { $0 + 1 }, current: index.map { todos[$0].content })
    }

    init(callID: String, snapshot: PlanSnapshot) {
        let todos = snapshot.items.compactMap { item -> Todo? in
            let content = item.subject.isEmpty ? item.activeForm ?? "" : item.subject
            guard !content.isEmpty else { return nil }
            let status: String
            switch item.status {
            case .completed, .inProgress: status = item.status.rawValue
            case .pending, .unknown: status = "pending"
            }
            return Todo(content: content, status: status, activeForm: item.activeForm)
        }
        let index = snapshot.items.firstIndex { $0.status == .inProgress }
            ?? (snapshot.current == nil ? snapshot.items.firstIndex { $0.status != .completed } : nil)
        let next = index.map { snapshot.items[$0] }
        self.init(callID: callID, todos: todos, done: snapshot.done, total: snapshot.total,
                  step: index.map { $0 + 1 }, current: snapshot.current ?? next.map { $0.subject.isEmpty ? $0.activeForm ?? "" : $0.subject })
    }

    func prefixed(by prefix: String) -> Self {
        Self(callID: prefix + callID, todos: todos, done: done, total: total, step: step, current: current)
    }

    private static func currentIndex(_ statuses: [String]) -> Int? {
        statuses.firstIndex(of: "in_progress") ?? statuses.firstIndex(of: "pending")
    }

    static func todos(_ json: [JSONValue]) -> [Todo] {
        json.compactMap { t in
            let form = t["activeForm"]?.string
            guard let content = t["content"]?.string.flatMap({ $0.isEmpty ? nil : $0 }) ?? form, !content.isEmpty else { return nil }
            let s = t["status"]?.string
            return Todo(content: content, status: s == "completed" || s == "in_progress" ? s! : "pending", activeForm: form)
        }
    }

    enum Latest: Equatable, Sendable {
        case transcript(ChatPlan?)
        case session(String)

        func resolve(_ checklist: @autoclosure () -> SessionChecklist?) -> ChatPlan? {
            switch self {
            case .transcript(let plan): return plan
            case .session(let id):
                guard let checklist = checklist(), let done = checklist.done, let total = checklist.total,
                      total >= 2 else { return nil }
                let todos = (checklist.items ?? []).map { item in
                    let status = item.status == .done ? "completed" : item.status == .inProgress ? "in_progress" : "pending"
                    return Todo(content: item.text, status: status)
                }
                return ChatPlan(callID: id, todos: todos, done: done, total: total,
                                step: done < total ? done + 1 : nil, current: checklist.current)
            }
        }
    }

    static func latest(_ items: [Item], checklist: @autoclosure () -> SessionChecklist? = nil) -> ChatPlan? {
        newest(in: items).resolve(checklist())
    }

    /// An explicit snapshot decides even when it clears the plan. An unanswered TodoWrite still previews its input.
    static func newest(in items: [Item]) -> Latest {
        newestIfPresent(in: items[...]) ?? .transcript(nil)
    }

    /// Scans a self-contained slice (`ChatStore` tail or full transcript) for the newest plan update.
    /// Returns `nil` only when the slice contains no plan-related signal at all (so an incremental rebuild can keep the
    /// settled prefix's `Latest` without rescanning earlier turns).
    static func newestIfPresent(in items: ArraySlice<Item>) -> Latest? {
        var results: [String: Int] = [:]
        var legacy: (position: (Int, Int), pending: Bool, source: Latest)?
        func remember(_ position: (Int, Int), _ source: Latest, pending: Bool = false) {
            if legacy.map({ $0.position < position }) ?? true { legacy = (position, pending, source) }
        }
        func authoritative(_ snapshot: PlanSnapshot, at position: (Int, Int), callID: String) -> Latest {
            if let legacy, legacy.pending, position < legacy.position { return legacy.source }
            let plan = ChatPlan(callID: callID, snapshot: snapshot)
            return .transcript(plan.isDisplayable ? plan : nil)
        }
        for index in items.indices.reversed() {
            let item = items[index]
            if item.kind == .toolResult {
                if let snapshot = item.planSnapshot {
                    let use = item.toolUseID.flatMap { id in
                        items[items.startIndex..<index].last { $0.kind == .toolUse && $0.toolUseID == id }
                    }
                    return authoritative(snapshot, at: (item.seq, item.part), callID: use?.id ?? item.id)
                }
                if let id = item.toolUseID, results[id] == nil { results[id] = index }
            } else if let fold = item.fold {
                let position = (fold.throughSeq, Item.part(of: fold.throughID))
                if let snapshot = fold.planSnapshot { return authoritative(snapshot, at: position, callID: item.id) }
                for snap in (fold.tasks ?? []).reversed() {
                    if snap.replace != "todo" {
                        remember(position, .session(item.id))
                        break
                    }
                    let todos = snap.entries.compactMap { e -> Todo? in
                        guard let s = e.subject, !s.isEmpty, e.status != "deleted" else { return nil }
                        let status = e.status == "completed" || e.status == "in_progress" ? e.status! : "pending"
                        return Todo(content: s, status: status, activeForm: e.description)
                    }
                    if todos.count >= 2 {
                        remember(position, .transcript(ChatPlan(callID: snap.sourceItemID, todos: todos)))
                        break
                    }
                }
            } else if item.kind == .toolUse {
                let result = item.toolUseID.flatMap { results.removeValue(forKey: $0) }.map { items[$0] }
                let position = result.map { ($0.seq, $0.part) } ?? (item.seq, item.part)
                let name = HubNaming.baseToolName(item.toolName ?? "")
                if let result, ["TaskCreate", "TaskUpdate", "TaskList"].contains(name), !legacyResultFailed(result) {
                    remember(position, .session(item.id))
                }
                if name == "TodoWrite", let plan = legacyWrite(item, result: result) {
                    remember(position, .transcript(plan), pending: result == nil)
                }
            }
        }
        return legacy?.source
    }

    /// An older result can report failure without setting is_error.
    static func legacyResultFailed(_ result: Item) -> Bool {
        if result.isError == true { return true }
        guard let raw = result.text else { return false }
        let text = HubNaming.stripToolResultTimestampHeaders(raw).trimmingCharacters(in: .whitespacesAndNewlines)
        if text.hasPrefix("Task #"), text.hasSuffix(" not found") { return true }
        guard text.first == "{", let reply = try? JSON.decoder.decode(JSONValue.self, from: Data(text.utf8)) else { return false }
        return reply["success"]?.bool == false || (reply["error"].map { $0 != .null } ?? false)
    }

    /// A pre-snapshot TodoWrite can still supply a complete list.
    static func legacyWrite(_ use: Item, result: Item?) -> ChatPlan? {
        if let result, legacyResultFailed(result) { return nil }
        let todos = todos(use.toolInput?["todos"]?.array ?? [])
        return todos.count >= 2 ? ChatPlan(callID: use.id, todos: todos) : nil
    }
}
