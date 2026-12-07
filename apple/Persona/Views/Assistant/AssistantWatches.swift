import Foundation
import PersonaWire

// Watching for You (#21594; the web's "Watching for you" on Scheduled Tasks, #22482): what Persona keeps an eye on for
// the owner (mail from someone, a word in a chat, a repository's updates, a feed), in the hub's plain words. The list
// reads `GET /api/v1/assistant/watches`; a switch pauses or resumes one (`POST …/{id}/pause` / `…/resume`), and a
// delete sends `DELETE …/{id}` after a confirmation. The hub words every label in the app's language, so the page never
// shows a rule's internals or an id; the app's own words stand in only for an answer that has none.

/// A watch's state as the hub says it. One this build doesn't know stays as the hub's word.
nonisolated enum AssistantWatchStatus: Hashable, Sendable {
    case active, paused, completed
    case other(String)

    init(_ raw: String) {
        switch raw {
        case "active": self = .active
        case "paused": self = .paused
        case "completed": self = .completed
        default: self = .other(raw)
        }
    }
}

/// One watch as the hub lists it. Every field may be missing; an odd one is left out without the rest.
nonisolated struct AssistantWatch: Decodable, Hashable, Identifiable, Sendable {
    var id: String
    var title: String
    /// `mail`, `lark`, `github`, `subscription`, … : only for the row's icon and the app's own words.
    var source: String
    /// The hub's words for where it watches, with what can be told about it ("Mail · Inbox").
    var sourceLabel: String
    var sourceDetail: String?
    var senders: [String]
    var keywords: [String]
    var mentions: [String]
    /// The hub's sentence for what it watches for ("Mail · Inbox · From Alice").
    var matchSummary: String
    /// `notify` or `wake`.
    var onMatch: String
    var onMatchLabel: String
    /// What the owner asked Persona to do with a match, in their words.
    var instruction: String?
    var oneShot: Bool
    var lifecycleLabel: String
    var status: AssistantWatchStatus
    var statusLabel: String
    var triggerCount: Int
    var lastTriggeredAt: Date?
    var space: String?
    var spaceLabel: String?

    enum CodingKeys: String, CodingKey {
        case id, title, source, senders, keywords, mentions, instruction, status, space
        case sourceLabel = "source_label", sourceDetail = "source_detail", matchSummary = "match_summary"
        case onMatch = "on_match", onMatchLabel = "on_match_label", oneShot = "one_shot", lifecycleLabel = "lifecycle_label"
        case statusLabel = "status_label", triggerCount = "trigger_count", lastTriggeredAt = "last_triggered_at"
        case spaceLabel = "space_label"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        func text(_ key: CodingKeys) -> String {
            ((try? c.decodeIfPresent(String.self, forKey: key)).flatMap { $0 } ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        }
        func optional(_ key: CodingKeys) -> String? {
            let value = text(key)
            return value.isEmpty ? nil : value
        }
        func words(_ key: CodingKeys) -> [String] {
            ((try? c.decodeIfPresent([String].self, forKey: key)).flatMap { $0 } ?? [])
                .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
        }
        id = text(.id)
        title = text(.title)
        source = text(.source)
        sourceLabel = text(.sourceLabel)
        sourceDetail = optional(.sourceDetail)
        senders = words(.senders)
        keywords = words(.keywords)
        mentions = words(.mentions)
        matchSummary = text(.matchSummary)
        onMatch = text(.onMatch)
        onMatchLabel = text(.onMatchLabel)
        instruction = optional(.instruction)
        oneShot = (try? c.decodeIfPresent(Bool.self, forKey: .oneShot)).flatMap { $0 } ?? false
        lifecycleLabel = text(.lifecycleLabel)
        status = AssistantWatchStatus(text(.status))
        statusLabel = text(.statusLabel)
        triggerCount = (try? c.decodeIfPresent(Int.self, forKey: .triggerCount)).flatMap { $0 } ?? 0
        lastTriggeredAt = (try? c.decodeIfPresent(Date.self, forKey: .lastTriggeredAt)).flatMap { $0 }.flatMap { $0.isMeaningful ? $0 : nil }
        space = optional(.space)
        spaceLabel = optional(.spaceLabel)
    }

    var isActive: Bool { status == .active }
}

/// How many watches the assistant has, by state, over every one it has (the hub's one definition, shared with the web).
nonisolated struct AssistantWatchCounts: Decodable, Hashable, Sendable {
    var active: Int
    var paused: Int
    var completed: Int
    var total: Int

    init(active: Int, paused: Int, completed: Int, total: Int) {
        self.active = active
        self.paused = paused
        self.completed = completed
        self.total = total
    }

    /// The counts of a whole list the page holds (after a change of its own, before the hub's next answer).
    init(of watches: [AssistantWatch]) {
        self.init(active: watches.count { $0.status == .active }, paused: watches.count { $0.status == .paused },
                  completed: watches.count { $0.status == .completed }, total: watches.count)
    }
}

nonisolated struct AssistantWatchList: Decodable, Sendable {
    var watches: [AssistantWatch]
    /// nil from an answer that had none.
    var counts: AssistantWatchCounts?

    enum CodingKeys: String, CodingKey { case watches, counts }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        // A watch without an id can't be paused or deleted, so it isn't listed.
        watches = ((try? c.decodeIfPresent([AssistantWatch].self, forKey: .watches)).flatMap { $0 } ?? []).filter { !$0.id.isEmpty }
        counts = (try? c.decodeIfPresent(AssistantWatchCounts.self, forKey: .counts)).flatMap { $0 }
    }
}

private nonisolated struct AssistantWatchBody: Decodable, Sendable {
    var watch: AssistantWatch
}

extension APIClient {
    /// The watches of the assistant this client names, every space and every state, active ones first.
    func assistantWatches() async throws -> AssistantWatchList {
        try await get("/api/v1/assistant/watches", as: AssistantWatchList.self)
    }

    /// Pauses watch `id`; returns it as the hub has it then. 409 `watch_already_completed`: a one-time watch that matched.
    func pauseAssistantWatch(_ id: String) async throws -> AssistantWatch {
        try await post("/api/v1/assistant/watches/\(Self.watchPart(id))/pause", as: AssistantWatchBody.self).watch
    }

    /// Resumes watch `id`, or watches a one-time one that matched again; returns it as the hub has it then.
    func resumeAssistantWatch(_ id: String) async throws -> AssistantWatch {
        try await post("/api/v1/assistant/watches/\(Self.watchPart(id))/resume", as: AssistantWatchBody.self).watch
    }

    func deleteAssistantWatch(_ id: String) async throws {
        try await delete("/api/v1/assistant/watches/\(Self.watchPart(id))")
    }

    /// An id as one path segment.
    private static func watchPart(_ id: String) -> String {
        id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/?#"))) ?? id
    }
}

/// An `assistant_watches` push as the app passes it on (`AppModel.assistantWatchesEvent`): which one, and whose watches.
nonisolated struct AssistantWatchesEvent: Equatable, Sendable {
    var revision = 0
    /// The assistant whose watches changed; nil: the default one.
    var manager: String?

    func next(manager: String?) -> AssistantWatchesEvent {
        AssistantWatchesEvent(revision: revision &+ 1, manager: manager?.isEmpty == false ? manager : nil)
    }
}

/// The words for a watch: the hub's labels, or the web's words (`assistant-watches`) where an answer has none.
enum AssistantWatchText {
    /// Where it watches, in the app's words.
    static func source(_ watch: AssistantWatch) -> String {
        if !watch.sourceLabel.isEmpty { return watch.sourceLabel }
        switch watch.source {
        case "mail": return String(localized: "Mail [Watching for You]")
        case "lark": return String(localized: "Lark [Watching for You]")
        case "github": return String(localized: "GitHub [Watching for You]")
        case "subscription": return String(localized: "Subscription [Watching for You]")
        default: return watch.source
        }
    }

    /// What it watches for: "Mail · Inbox · From Alice · Keywords: invoice".
    static func match(_ watch: AssistantWatch) -> String {
        if !watch.matchSummary.isEmpty { return watch.matchSummary }
        var parts = [source(watch)].filter { !$0.isEmpty }
        if !watch.senders.isEmpty {
            parts.append(String(localized: "From \(watch.senders.formatted(.list(type: .and))) [Watching for You]"))
        }
        if !watch.keywords.isEmpty {
            parts.append(String(localized: "Keywords: \(watch.keywords.formatted(.list(type: .and))) [Watching for You]"))
        }
        if !watch.mentions.isEmpty {
            let names = watch.mentions.map { $0.hasPrefix("@") ? $0 : "@" + $0 }.formatted(.list(type: .and))
            parts.append(String(localized: "Mentions \(names) [Watching for You]"))
        }
        if watch.senders.isEmpty && watch.keywords.isEmpty && watch.mentions.isEmpty {
            parts.append(String(localized: "Any new update [Watching for You]"))
        }
        return parts.joined(separator: " · ")
    }

    /// What happens on a match.
    static func onMatch(_ watch: AssistantWatch) -> String {
        if !watch.onMatchLabel.isEmpty { return watch.onMatchLabel }
        return watch.onMatch == "wake" ? String(localized: "Ask Persona to read and follow up [Watching for You]")
                                       : String(localized: "Notify me directly [Watching for You]")
    }

    /// Whether it stays on.
    static func lifecycle(_ watch: AssistantWatch) -> String {
        if !watch.lifecycleLabel.isEmpty { return watch.lifecycleLabel }
        return watch.oneShot ? String(localized: "Once [Watching for You]") : String(localized: "Always on until turned off [Watching for You]")
    }

    static func status(_ watch: AssistantWatch) -> String {
        if !watch.statusLabel.isEmpty { return watch.statusLabel }
        switch watch.status {
        case .paused: return String(localized: "Paused [Watching for You]")
        case .completed: return String(localized: "Triggered [Watching for You]")
        case .active, .other: return String(localized: "Watching [Watching for You status]")
        }
    }

    /// When it last matched, and how often: "Last matched 14:20 · 3 matches"; "Not matched yet".
    static func lastMatched(_ watch: AssistantWatch, now: Date = .now) -> String {
        guard let at = watch.lastTriggeredAt else { return String(localized: "Not matched yet [Watching for You]") }
        let when = String(localized: "Last matched \(WhenText.text(of: at, now: now)) [Watching for You]")
        guard watch.triggerCount > 1 else { return when }
        return when + " · " + String(localized: "\(watch.triggerCount) matches [Watching for You]")
    }

    /// "2 active · 1 paused"; nil when none is either.
    static func counts(_ counts: AssistantWatchCounts) -> String? {
        var parts: [String] = []
        if counts.active > 0 { parts.append(String(localized: "\(counts.active) active [Watching for You]")) }
        if counts.paused > 0 { parts.append(String(localized: "\(counts.paused) paused [Watching for You]")) }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// Every line a row shows under its title, in order.
    static func lines(_ watch: AssistantWatch, now: Date = .now) -> [String] {
        [match(watch), onMatch(watch) + " · " + lifecycle(watch), watch.instruction, status(watch) + " · " + lastMatched(watch, now: now),
         watch.spaceLabel].compactMap { $0 }
    }

    /// The row's mark: what it watches.
    static func symbol(_ watch: AssistantWatch) -> String {
        switch watch.source {
        case "mail": Theme.Icon.mail
        case "lark": Theme.Icon.messages
        case "github": Theme.Icon.pullRequest
        case "subscription": Theme.Icon.subscriptions
        default: Theme.Icon.watching
        }
    }

    static func deleteMessage(_ watch: AssistantWatch) -> String {
        String(localized: "Persona will stop watching “\(watch.title)” right away. You can ask Persona in chat to watch it again anytime.")
    }

    static func removed(_ watch: AssistantWatch) -> String { String(localized: "Removed “\(watch.title)”") }

    static var alreadyTriggered: String { String(localized: "This one-time watch has already triggered.") }
}

/// The page's state and its requests (MVVM, `AssistantDeps`), so tests run it against a `FakeHub`. It keeps the client of
/// the assistant it first read for: a pause or a delete after another assistant became current still goes to the one
/// shown, until `restart` moves the page to the new one.
@Observable @MainActor final class AssistantWatchesModel {
    typealias Deps = AssistantDeps

    enum Failure: Equatable {
        /// This device has no full access (403).
        case forbidden
        /// A hub from before the watches API (404 on the list).
        case unsupported
        case unavailable(String)
    }

    /// nil until the first read answers.
    private(set) var watches: [AssistantWatch]?
    /// The hub's counts, or the page's own after a change of its own.
    private(set) var counts: AssistantWatchCounts?
    /// Why there is no list; with one on screen a failed refresh says so in a toast instead.
    private(set) var failure: Failure?
    /// Watches with a pause or resume on its way: their switch waits, and a read meanwhile keeps what the page shows.
    private(set) var busy: Set<String> = []

    /// The state a pending change shows, by id: a read the hub answered before the change landed doesn't undo it.
    @ObservationIgnored private var pending: [String: AssistantWatch] = [:]
    /// Watches this page deleted (or is deleting): the hub never lists the same id again, so they stay out.
    @ObservationIgnored private var deleted: Set<String> = []
    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var client: APIClient?
    /// The latest read: an older one that answers after it doesn't land.
    @ObservationIgnored private var reads = 0

    init(deps: Deps = .live) { self.deps = deps }

    private var api: APIClient? {
        if client == nil { client = deps.api()?.currentAssistantSettings() }
        return client
    }

    func load() async {
        guard let api else {
            failure = .unavailable(String(localized: "Not connected to the hub yet"))
            return
        }
        reads += 1
        let read = reads
        do {
            let list = try await api.assistantWatches()
            guard read == reads else { return }
            let shown = list.watches.filter { !deleted.contains($0.id) }.map { pending[$0.id] ?? $0 }
            watches = shown
            counts = pending.isEmpty && deleted.isEmpty ? list.counts ?? AssistantWatchCounts(of: shown) : AssistantWatchCounts(of: shown)
            failure = nil
        } catch {
            // The page leaving cancels the read: nothing to show.
            guard read == reads, !error.isCancellation else { return }
            switch (error as? APIError)?.status {
            case 403:
                watches = nil
                failure = .forbidden
            case 404:
                watches = nil
                failure = .unsupported
            default:
                let text = error.shown ?? String(localized: "Can't reach the hub")
                if watches != nil {
                    deps.toast(Toast(String(localized: "Didn't refresh: \(text)"), style: .error))
                } else {
                    failure = .unavailable(text)
                }
            }
        }
    }

    /// Another assistant is current while the page is up: it starts over on that one, with nothing of the one before.
    func restart() async {
        client = nil
        reads += 1
        watches = nil
        counts = nil
        failure = nil
        busy = []
        pending = [:]
        deleted = []
        await load()
    }

    /// An `assistant_watches` push: read again when it is about the assistant this page shows (`manager` nil: the default).
    func changed(manager: String?) async {
        guard let api else { return }
        let event = manager?.isEmpty == false ? manager : nil
        guard event == api.managerID else { return }
        await load()
    }

    /// The switch: on resumes (or watches a one-time one that matched again), off pauses. The row changes at once and
    /// goes back if the hub says no.
    func setWatching(_ watch: AssistantWatch, on: Bool) async {
        guard let api, !busy.contains(watch.id), let before = watches?.first(where: { $0.id == watch.id }),
              before.isActive != on else { return }
        var shown = before
        shown.status = on ? .active : .paused
        shown.statusLabel = ""
        busy.insert(watch.id)
        pending[watch.id] = shown
        replace(shown)
        let outcome: Result<AssistantWatch, Error>
        do {
            if on {
                outcome = .success(try await api.resumeAssistantWatch(watch.id))
            } else {
                outcome = .success(try await api.pauseAssistantWatch(watch.id))
            }
        } catch {
            outcome = .failure(error)
        }
        busy.remove(watch.id)
        pending[watch.id] = nil
        switch outcome {
        case .success(let saved):
            replace(saved.id == watch.id ? saved : shown)
        case .failure(let error):
            if error.isCancellation { return replace(before) }
            let refusal = error as? APIError
            if refusal?.status == 404 {
                // Gone on the hub already (deleted from another device): off the list.
                return remove(watch.id)
            }
            replace(before)
            deps.toast(Toast(refusal?.code == "watch_already_completed" ? AssistantWatchText.alreadyTriggered
                                                                         : error.shown ?? String(localized: "Can't reach the hub"), style: .error))
            // What the hub has now (a one-time watch that matched meanwhile).
            await load()
        }
    }

    /// Takes the watch off the list at once and has the hub delete it; a failure puts it back where it was. The caller has
    /// confirmed.
    func delete(_ watch: AssistantWatch) async {
        guard let api, let list = watches, let at = list.firstIndex(where: { $0.id == watch.id }) else { return }
        let before = list[at]
        deleted.insert(watch.id)
        remove(watch.id)
        do {
            try await api.deleteAssistantWatch(watch.id)
            deps.toast(Toast(AssistantWatchText.removed(before), style: .success))
        } catch let error as APIError where error.status == 404 {
            // Already gone: what the owner wanted.
        } catch {
            deleted.remove(watch.id)
            if var now = watches, !now.contains(where: { $0.id == watch.id }) {
                now.insert(before, at: min(at, now.count))
                watches = now
                counts = AssistantWatchCounts(of: now)
            }
            deps.toast(Toast(String(localized: "Couldn't delete “\(before.title)”. Persona is still watching it."), style: .error))
        }
    }

    private func replace(_ watch: AssistantWatch) {
        guard var list = watches, let i = list.firstIndex(where: { $0.id == watch.id }) else { return }
        list[i] = watch
        watches = list
        counts = AssistantWatchCounts(of: list)
    }

    private func remove(_ id: String) {
        guard var list = watches else { return }
        list.removeAll { $0.id == id }
        watches = list
        counts = AssistantWatchCounts(of: list)
    }
}
