import Foundation
import os
import PersonaWire

/// On-disk copy of each conversation's last exchanges (Caches/chats), so opening or switching to a chat never
/// shows a blank page while the hub catches up.
nonisolated enum ChatCache {
    private struct Entry: Codable, Sendable {
        var items: [Item]
        var hasMore: Bool
        var history: String?
        var covered: Int?
        var clearFloorSeq: Int?
    }
    private static let maxBytes = 6 << 20
    /// The caches folder holding the copies. v2: items carry `wake`; older copies would keep the merged turns until
    /// they scrolled out. v3: notices carry `task` (a page's copy of an item never replaces the cached one: old
    /// notices stayed centered blocks). v4: Codex unknown events are retained and external sources have distinct identities.
    /// v5: several groups of hubs (docs/protocol/multi-hub.md): the default group's copies at the top, another group's in
    /// `group-<id>/`. v6: a Feishu /agent request's first message is rewritten by the hub (its instructions in a
    /// <persona-context> block, #876), so v5's copies would keep showing the old text: they are dropped, not moved
    /// (`dropOlder`). v7: items carry `client_msg_id`, the message sent from the phone they came from (#968).
    /// v8: folds carry the images their work looked at (`Fold.images`); v7's folds had none, and their turns no strip.
    /// v9: user lines Persona typed in for the model carry `injected` (docs/protocol/protocol.md「Messages injected by Persona」, #2358).
    /// v10: a background workflow's end notice is kind `workflow` (#3731) and the hub gives it in the App's language
    /// (#5511); v9's copies would keep its Chinese text for English and Japanese users. v11: folds carry the task
    /// lists their calls left (`Fold.tasks`), the chat's plan while its TodoWrite is folded (#5602).
    /// v12: relayed and automated assistant input retains additive source metadata.
    /// v13: cached tails count user questions, not automatic supervision; discard the old shallow tails.
    /// v14: injected supervision levels and folded promotion are retained, including client evidence on replaced folds.
    /// v16: tool results carry `outcome` (docs/protocol/protocol.md "Tool outcomes", #4303); older copies have none, and
    /// their denied or interrupted calls would stay red.
    /// v17: refusal notices carry `model_refusal` and their text is the refusal's words (#4489); an older hub made it the
    /// record's whole line, which v16's copies would keep showing.
    /// v18: Codex commentary is assistant text rather than thinking; older cached items would keep hiding mid-turn answers.
    /// v19: Paseo's input to an agent is another session's message, a subagent's task note or a notice (#8220); v18's
    /// copies would keep the raw <paseo-system> envelopes as the user's bubbles.
    /// v20: Codex sleeps, subagent activity and subagent waits are tool calls, not notices (#10436); v19's copies would
    /// keep the notice under the call's id.
    /// v21: pages retain silent finish receipts, and narration stays distinguishable from a final reply.
    /// v22: replies retain the model that wrote each assistant item; older copies could not mark model changes.
    /// v23: Codex image generation completions are Read items; older copies keep their notices without the image strip.
    /// v24: tool_result and fold items carry out-of-band tool_views (interactive maps, etc.); older copies omit them.
    /// v25: folds retain `changes` for completed Agent turn Changed Files cards (#12016); older copies lacked `changes`.
    /// v26: tool results and folds retain the plan snapshots that came with them.
    /// Bump it whenever the item structure or the text the hub gives an item changes.
    // v27 omits private extension cards from the transcript. Discard pre-filter disk copies.
    // v28: folds carry optional scope/rounds/categories for server background placeholders (Phase 4A).
    // v29: the HTML pages a reply shows are items of their own kind (#41217); older copies kept them as unknown ones.
    static let folder = "chats-v29"

    /// Once per launch, before the first copy is read or written (a static let runs once, on whichever thread asks first).
    private static let dropOlder: Void = {
        guard let base = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return }
        // Off the caller's thread (often the main actor): the current folder is never among them, so nothing waits for it.
        Task.detached(priority: .utility) { removeOlderFolders(in: base) }
    }()

    /// Removes every older version's folder in `base`, not only the one right before: a phone that skipped versions
    /// between installs kept each skipped one's copies, read by nothing (#8340).
    static func removeOlderFolders(in base: URL) {
        let names = (try? FileManager.default.contentsOfDirectory(atPath: base.path)) ?? []
        for name in names where name != folder && isFolder(name) {
            try? FileManager.default.removeItem(at: base.appending(path: name))
        }
    }

    /// Whether a caches folder is one of ChatCache's, this version or an older one ("chats", "chats-v<N>"): what
    /// Settings › Storage counts under 「Agent 对话」.
    static func isFolder(_ name: String) -> Bool {
        guard name != "chats" else { return true }
        guard name.hasPrefix("chats-v") else { return false }
        let version = name.dropFirst("chats-v".count)
        return !version.isEmpty && version.allSatisfy { $0.isASCII && $0.isNumber }
    }

    /// The default group's copies where they always were; another group's in a folder of its own (docs/protocol/multi-hub.md:
    /// the same machine and session ids can be in two groups).
    /// Threshold above which `save` also maintains a compact `.tail.json` slice for instant first-frame restore.
    static let tailThresholdBytes = 256 * 1024
    /// Minimum recent items kept in `.tail.json` (expanded backward to whole `seq` lines so a line is never cut).
    static let tailItemLimit = 30

    private static func url(_ key: SessionKey, in root: URL?) -> URL? {
        guard let dir = directory(key.group, in: root) else { return nil }
        let safe = "\(key.machineID)_\(key.sessionID)".map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" }
        return dir.appending(path: String(safe) + ".json")
    }

    static func tailURL(_ key: SessionKey, in root: URL? = nil) -> URL? {
        guard let dir = directory(key.group, in: root) else { return nil }
        let safe = "\(key.machineID)_\(key.sessionID)".map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" }
        return dir.appending(path: String(safe) + ".tail.json")
    }

    /// The last `limit` items aligned to whole `seq` boundaries (never splitting a multi-part transcript line).
    static func tailSlice(_ items: [Item], limit: Int = tailItemLimit) -> [Item] {
        guard items.count > limit, limit > 0 else { return items }
        var start = items.count - limit
        while start > 0 && items[start].seq == items[start - 1].seq { start -= 1 }
        return start > 0 ? Array(items[start...]) : items
    }

    private static func directory(_ group: String, in root: URL?) -> URL? {
        // An isolated model owns its cache too; late saves must never target another model's disk.
        if root == nil { _ = dropOlder }
        guard let base = root ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return nil }
        let dir = base.appending(path: folder)
        guard !group.isEmpty else { return dir }
        let safe = group.map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" }
        return dir.appending(path: "group-" + String(safe))
    }

    /// A group that is gone: its copies go too (the default group's: the files at the top, not the other groups' folders).
    static func removeGroup(_ group: String, in root: URL? = nil) {
        ChatPrewarmCache.shared.invalidateGroup(group, in: root)
        guard let dir = directory(group, in: root) else { return }
        guard group.isEmpty else { try? FileManager.default.removeItem(at: dir); return }
        let files = (try? FileManager.default.contentsOfDirectory(at: dir, includingPropertiesForKeys: nil)) ?? []
        for f in files where f.pathExtension == "json" { try? FileManager.default.removeItem(at: f) }
    }

    private struct CacheLocation: Hashable, Sendable {
        let key: SessionKey
        let root: URL?
    }

    struct Snapshot: Equatable, Sendable {
        var items: [Item]
        var hasMore: Bool
        var history: String?
        var covered: Int?
        var clearFloorSeq: Int? = nil
    }

    private struct DuplicateUserKey: Hashable, Sendable {
        let seq: Int
        let part: Int
        let clientMsgID: String
    }

    /// What of a chat may be cached: its committed part only. While a live synthetic projection inflates `covered`
    /// past persisted history (`committedToSeq`), the items past the watermark are left out and the cursor stays at
    /// it, so a restart reads that tail again instead of restoring a projection the persisted lines have since
    /// replaced.
    static func committedSnapshot(
        items: [Item], hasMore: Bool, history: String?, covered: Int?,
        committedToSeq: Int?, clearFloorSeq: Int? = nil
    ) -> Snapshot {
        let maxEnd = items.lazy.map { max($0.seq, $0.fold?.throughSeq ?? $0.seq) }.max() ?? 0
        let upper = max(covered ?? 0, maxEnd)
        guard let committed = committedToSeq, committed >= 0, committed < upper else {
            return Snapshot(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        }
        // Any fold spanning across `safeCovered` (including a plan-bearing fold whose `retainedFromSeq` sits below the
        // watermark while `seq` or `throughSeq` exceeds it) carries uncommitted steps; drop it and pull the safe cursor
        // back before its start until no remaining fold straddles the boundary.
        let floor = clearFloorSeq ?? 0
        var safeCovered = committed
        while true {
            var nextCovered = safeCovered
            for item in items {
                let itemStart = min(item.seq, item.foldStartSeq)
                let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
                if itemStart <= safeCovered && itemEnd > safeCovered {
                    nextCovered = min(nextCovered, max(floor, itemStart - 1))
                }
            }
            if nextCovered == safeCovered { break }
            safeCovered = nextCovered
        }
        let kept = items.filter { item in
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            return itemStart <= safeCovered && itemEnd <= safeCovered
        }
        return Snapshot(
            items: kept,
            hasMore: hasMore,
            history: history,
            covered: safeCovered,
            clearFloorSeq: clearFloorSeq
        )
    }

    /// Repairs a cache an older build wrote with a stale synthetic projection beside the persisted copy of the same
    /// user message: two user items at one seq and block with the same non-empty `client_msg_id` but different ids.
    /// Which copy is current cannot be told offline, so the cache is cut before the first such seq and the cursor
    /// moved back to it: the catch-up read after restore brings that tail back from the hub. Messages with different
    /// client ids, other blocks of a line and anything else are kept.
    static func withoutDuplicateUserProjections(
        items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int? = nil
    ) -> Snapshot? {
        var seen: [DuplicateUserKey: String] = [:]
        var cut: Int?
        for item in items {
            guard item.role == "user", let clientID = item.clientMsgID, !clientID.isEmpty else { continue }
            let key = DuplicateUserKey(seq: item.seq, part: item.part, clientMsgID: clientID)
            if let first = seen[key] {
                if first != item.id {
                    cut = cut.map { min($0, item.seq) } ?? item.seq
                }
            } else {
                seen[key] = item.id
            }
        }
        guard let at = cut else {
            return Snapshot(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        }
        let kept = items.filter { $0.seq < at }
        if kept.isEmpty {
            guard let floor = clearFloorSeq else { return nil }
            let floorCovered = min(covered ?? floor, max(floor, at - 1))
            return Snapshot(items: [], hasMore: hasMore, history: history, covered: floorCovered, clearFloorSeq: floor)
        }
        let currentCovered = covered ?? (items.last?.seq ?? 0)
        let nextCovered = min(currentCovered, max(0, at - 1))
        return Snapshot(items: kept, hasMore: hasMore, history: history, covered: nextCovered, clearFloorSeq: clearFloorSeq)
    }

    private static func committedEntry(_ entry: Entry, committedToSeq: Int?) -> Entry {
        let snap = committedSnapshot(
            items: entry.items, hasMore: entry.hasMore, history: entry.history,
            covered: entry.covered, committedToSeq: committedToSeq, clearFloorSeq: entry.clearFloorSeq
        )
        return Entry(items: snap.items, hasMore: snap.hasMore, history: snap.history,
                     covered: snap.covered, clearFloorSeq: snap.clearFloorSeq)
    }

    private static func repaired(_ entry: Entry) -> Entry? {
        guard let clean = withoutDuplicateUserProjections(
            items: entry.items, hasMore: entry.hasMore, history: entry.history,
            covered: entry.covered, clearFloorSeq: entry.clearFloorSeq
        ) else { return nil }
        return Entry(items: clean.items, hasMore: clean.hasMore, history: clean.history,
                     covered: clean.covered, clearFloorSeq: clean.clearFloorSeq)
    }

    private struct PendingWrite: Sendable {
        let id: UUID
        let entry: Entry
        let committedToSeq: Int?

        var snapshot: Entry {
            ChatCache.windowEntry(ChatCache.committedEntry(entry, committedToSeq: committedToSeq))
        }
    }

    private struct Removal: Sendable {
        let root: URL?
        let group: String
        let key: SessionKey?

        func matches(_ location: CacheLocation) -> Bool {
            root == location.root && group == location.key.group && (key == nil || key == location.key)
        }
    }

    private struct Pending: Sendable {
        var writes: [CacheLocation: PendingWrite] = [:]
        var removals: [UUID: Removal] = [:]
    }
    private static let pending = OSAllocatedUnfairLock(initialState: Pending())

    /// Keep the latest submitted value for a chat that reopens before its write reaches disk. Queued work carries
    /// only the location and id, so superseded snapshots do not pile up behind a slow write.
    @MainActor
    static func queueSave(_ key: SessionKey, items: [Item], hasMore: Bool, history: String?, covered: Int?,
                          committedToSeq: Int? = nil, clearFloorSeq: Int? = nil, in root: URL?) {
        ChatPrewarmCache.shared.invalidate(key, in: root)
        let location = CacheLocation(key: key, root: root)
        let id = UUID()
        let entry = Entry(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        pending.withLock { $0.writes[location] = PendingWrite(id: id, entry: entry, committedToSeq: committedToSeq) }
        CacheWrites.enqueue {
            guard let write = pending.withLock({ $0.writes[location] }), write.id == id else { return }
            let entry = write.snapshot
            if entry.items.isEmpty && entry.clearFloorSeq == nil {
                remove(key, in: root)
            } else {
                save(key, items: entry.items, hasMore: entry.hasMore, history: entry.history, covered: entry.covered,
                     clearFloorSeq: entry.clearFloorSeq, in: root)
            }
            pending.withLock {
                if $0.writes[location]?.id == id { $0.writes[location] = nil }
            }
        }
    }

    /// Order deletions after submitted writes and hide the old file from a chat opened while deletion is queued.
    @MainActor
    static func queueRemoval(group: String, key: SessionKey? = nil, in root: URL?) {
        if let key {
            ChatPrewarmCache.shared.invalidate(key, in: root)
        } else {
            ChatPrewarmCache.shared.invalidateGroup(group, in: root)
        }
        let id = UUID()
        let removal = Removal(root: root, group: group, key: key)
        pending.withLock {
            $0.removals[id] = removal
            $0.writes = $0.writes.filter { !removal.matches($0.key) }
        }
        CacheWrites.enqueue {
            if let key { remove(key, in: root) } else { removeGroup(group, in: root) }
            _ = pending.withLock { $0.removals.removeValue(forKey: id) }
        }
    }

    /// Maximum items kept in a session's continuous tail window (Web parity: 2,000).
    static let maxWindowItems = 2000

    /// One session's bounded contiguous tail window: trims only from the oldest end, keeping whole transcript lines,
    /// and reports whether anything was dropped so `hasMore` stays true.
    static func continuousWindow(_ items: [Item], limit: Int = maxWindowItems) -> (items: [Item], trimmed: Bool) {
        guard items.count > limit, limit > 0 else { return (items, false) }
        var start = items.count - limit
        while start < items.count && start > 0 && items[start].seq == items[start - 1].seq { start += 1 }
        guard start > 0 && start < items.count else { return (items, false) }
        return (Array(items[start...]), true)
    }

    private static func windowEntry(_ entry: Entry) -> Entry {
        let current = entry.clearFloorSeq.map { floor in entry.items.filter { $0.seq > floor } } ?? entry.items
        let (items, trimmed) = continuousWindow(current)
        return Entry(items: items, hasMore: entry.hasMore || trimmed,
                     history: entry.history, covered: entry.covered, clearFloorSeq: entry.clearFloorSeq)
    }

    /// Result of checking the in-memory write/removal queue without touching the filesystem.
    enum QueuedResult: Sendable {
        case hit(items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)
        case removed
        case miss
    }

    /// O(1) in-memory lookup of any pending write or removal for `key` without performing disk I/O.
    /// Used by `ChatStore.init` so recently evicted chats restore synchronously from RAM while cold
    /// disk caches warm asynchronously off `@MainActor`.
    static func loadQueued(_ key: SessionKey, in root: URL? = nil) -> QueuedResult {
        let location = CacheLocation(key: key, root: root)
        let (queued, removing) = pending.withLock {
            ($0.writes[location], $0.removals.values.contains { $0.matches(location) })
        }
        if let queued {
            guard let clean = repaired(queued.snapshot) else { return .miss }
            if clean.items.isEmpty, clean.clearFloorSeq == nil { return .removed }
            return .hit(items: clean.items, hasMore: clean.hasMore, history: clean.history,
                        covered: clean.covered, clearFloorSeq: clean.clearFloorSeq)
        }
        return removing ? .removed : .miss
    }

    /// Reads the compact `.tail.json` slice for a large chat when no fresher in-memory write is queued.
    static func loadTail(_ key: SessionKey, in root: URL? = nil) -> (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)? {
        let location = CacheLocation(key: key, root: root)
        let (hasWrite, removing) = pending.withLock {
            ($0.writes[location] != nil, $0.removals.values.contains { $0.matches(location) })
        }
        guard !hasWrite, !removing, let url = tailURL(key, in: root), let data = try? Data(contentsOf: url),
              let entry = try? JSON.decoder.decode(Entry.self, from: data),
              let clean = repaired(entry) else { return nil }
        if clean.items.isEmpty, clean.clearFloorSeq == nil { return nil }
        return (clean.items, clean.hasMore, clean.history, clean.covered, clean.clearFloorSeq)
    }

    /// Whether a cache file (or queued write not yet removed) exists on disk for `key`, even when `load` returns `nil`
    /// after repairing a legacy corrupt file.
    static func hasCacheFile(_ key: SessionKey, in root: URL? = nil) -> Bool {
        let location = CacheLocation(key: key, root: root)
        let (hasWrite, removing) = pending.withLock {
            ($0.writes[location] != nil, $0.removals.values.contains { $0.matches(location) })
        }
        if hasWrite { return true }
        guard !removing, let url = url(key, in: root) else { return false }
        return FileManager.default.fileExists(atPath: url.path)
    }

    /// Optional slow-load telemetry callback (`source`, `start`, `end`, `bytes`, `itemCount`).
    /// Stored inside a struct (never a bare closure in `OSAllocatedUnfairLock`, #36196).
    nonisolated private struct SlowLoadObserver: Sendable {
        var record: (@Sendable (String, Date, Date, Int, Int) -> Void)?
    }

    private static let slowLoadObserver = OSAllocatedUnfairLock(initialState: SlowLoadObserver())
    static let slowLoadFloorMS: Double = 16

    static var onSlowLoad: (@Sendable (String, Date, Date, Int, Int) -> Void)? {
        get { slowLoadObserver.withLock { $0.record } }
        set { slowLoadObserver.withLock { $0.record = newValue } }
    }

    static func load(_ key: SessionKey, in root: URL? = nil) -> (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)? {
        let observer = slowLoadObserver.withLock { $0.record }
        let startedAt = observer != nil ? Date() : nil
        let location = CacheLocation(key: key, root: root)
        let (queued, removing) = pending.withLock {
            ($0.writes[location], $0.removals.values.contains { $0.matches(location) })
        }
        if let queued {
            let entry = queued.snapshot
            guard let clean = repaired(entry) else { return nil }
            if clean.items.isEmpty, clean.clearFloorSeq == nil { return nil }
            if let observer, let startedAt {
                let endedAt = Date()
                if endedAt.timeIntervalSince(startedAt) * 1000 >= slowLoadFloorMS {
                    observer("pending", startedAt, endedAt, 0, clean.items.count)
                }
            }
            return (clean.items, clean.hasMore, clean.history, clean.covered, clean.clearFloorSeq)
        }
        guard !removing, let url = url(key, in: root), let data = try? Data(contentsOf: url),
              let entry = try? JSON.decoder.decode(Entry.self, from: data),
              let clean = repaired(entry) else { return nil }
        if clean.items.isEmpty, clean.clearFloorSeq == nil { return nil }
        if let observer, let startedAt {
            let endedAt = Date()
            if endedAt.timeIntervalSince(startedAt) * 1000 >= slowLoadFloorMS {
                observer("disk", startedAt, endedAt, data.count, clean.items.count)
            }
        }
        return (clean.items, clean.hasMore, clean.history, clean.covered, clean.clearFloorSeq)
    }

    static func removeAll() {
        _ = dropOlder
        ChatPrewarmCache.shared.clear()
        guard let base = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return }
        try? FileManager.default.removeItem(at: base.appending(path: folder))
    }

    static func remove(_ key: SessionKey, in root: URL? = nil) {
        ChatPrewarmCache.shared.invalidate(key, in: root)
        if let url = url(key, in: root) { try? FileManager.default.removeItem(at: url) }
        if let tail = tailURL(key, in: root) { try? FileManager.default.removeItem(at: tail) }
    }

    static func save(_ key: SessionKey, items: [Item], hasMore: Bool, history: String? = nil, covered: Int? = nil,
                     committedToSeq: Int? = nil, clearFloorSeq: Int? = nil, in root: URL? = nil) {
        ChatPrewarmCache.shared.invalidate(key, in: root)
        let committed = committedSnapshot(
            items: items, hasMore: hasMore, history: history, covered: covered,
            committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq
        )
        guard let url = url(key, in: root) else { return }
        guard !committed.items.isEmpty || committed.clearFloorSeq != nil else {
            if committedToSeq != nil { remove(key, in: root) }
            return
        }
        let safe = committed.items.map { item in
            var copy = item
            if item.role == "assistant", let text = item.text { copy.text = AssistantCardText.forPersistentCache(text) }
            if let views = item.toolViews { copy.toolViews = views.filter(\.allowsPersistentCache) }
            if let views = item.fold?.toolViews { copy.fold?.toolViews = views.filter { $0.view.allowsPersistentCache } }
            return copy
        }
        var entry = Entry(items: safe, hasMore: committed.hasMore, history: committed.history,
                          covered: committed.covered, clearFloorSeq: committed.clearFloorSeq)
        guard var data = try? CacheWrites.encoder.encode(entry) else { return }
        if data.count > maxBytes { // screenshots make turns huge: keep the words, drop the pictures
            entry.items = safe.filter { $0.kind != .image }
            guard let slim = try? CacheWrites.encoder.encode(entry) else { return }
            data = slim
        }
        if data.count > maxBytes, !entry.items.isEmpty {
            // Still over budget: trim only from the oldest end, keeping whole lines, and keep paging available.
            let items = entry.items
            func alignedStart(_ raw: Int) -> Int {
                var start = max(0, min(raw, items.count))
                while start < items.count && start > 0 && items[start].seq == items[start - 1].seq { start += 1 }
                return start
            }
            var low = 1, high = items.count, best: (items: [Item], data: Data)?
            while low <= high {
                let mid = (low + high) / 2
                let start = alignedStart(mid)
                guard start < items.count else { high = mid - 1; continue }
                var probe = entry
                probe.items = Array(items[start...])
                if let encoded = try? CacheWrites.encoder.encode(probe), encoded.count <= maxBytes {
                    best = (probe.items, encoded)
                    high = mid - 1
                } else {
                    low = mid + 1
                }
            }
            if let best {
                entry.items = best.items
                entry.hasMore = entry.hasMore || best.items.count < items.count
                data = best.data
            }
        }
        CacheWrites.writeIfChanged(data, to: url)
        if let tailPath = tailURL(key, in: root) {
            let tailItems = tailSlice(entry.items, limit: tailItemLimit)
            if data.count > tailThresholdBytes, tailItems.count < entry.items.count {
                let tailEntry = Entry(items: tailItems, hasMore: true, history: entry.history,
                                      covered: entry.covered, clearFloorSeq: entry.clearFloorSeq)
                if let tailData = try? CacheWrites.encoder.encode(tailEntry) {
                    CacheWrites.writeIfChanged(tailData, to: tailPath)
                }
            } else {
                try? FileManager.default.removeItem(at: tailPath)
            }
        }
    }

    /// Items from the `turns`-th last user question on; automatic prompts do not consume the budget (never half a transcript line: what a page before
    /// its first seq would bring back leaves out the rest of that line).
    static func tail(_ items: [Item], turns: Int) -> [Item] {
        var seen = 0
        var start = 0
        for i in items.indices.reversed() where items[i].role == "user" && items[i].kind == .text
            && items[i].queued != true && items[i].wake != true && Injected.of(items[i]) == nil {
            seen += 1
            if seen == turns { start = i; break }
        }
        guard start > 0 else { return items }
        var launches: [String: Int] = [:]
        var question = 0
        for i in items.indices {
            let item = items[i]
            if item.isUserInput, item.queued != true, Injected.of(item) == nil { question = i }
            if item.kind == .toolUse, item.toolName == "Agent" || item.toolName == "Task", let id = item.toolUseID {
                launches[id] = question
            }
        }
        var i = items.count - 1
        while i >= start {
            let item = items[i]
            if item.task?.kind == "agent", let call = item.toolUseID ?? item.task?.toolUseID, let launch = launches[call] {
                start = min(start, launch)
            }
            i -= 1
        }
        while start > 0 && items[start - 1].seq == items[start].seq { start -= 1 }
        return Array(items[start...])
    }
}

/// Bounded LRU cache of pre-decoded & pre-built chat payloads warmed off `@MainActor` so opening a recent
/// conversation paints its first frame without synchronous disk I/O or row/block/task construction.
nonisolated final class ChatPrewarmCache: Sendable {
    static let shared = ChatPrewarmCache()

    struct Prewarmed: Sendable {
        let items: [Item]
        let hasMore: Bool
        let history: String?
        let covered: Int
        let clearFloorSeq: Int?
        let rows: [ChatRow]
        let blocks: [ChatBlock]
        let tasks: TaskIndex
        let derived: ChatStoreDerived

        init(
            items: [Item],
            hasMore: Bool,
            history: String?,
            covered: Int,
            clearFloorSeq: Int?,
            rows: [ChatRow],
            blocks: [ChatBlock],
            tasks: TaskIndex,
            derived: ChatStoreDerived = .empty
        ) {
            self.items = items
            self.hasMore = hasMore
            self.history = history
            self.covered = covered
            self.clearFloorSeq = clearFloorSeq
            self.rows = rows
            self.blocks = blocks
            self.tasks = tasks
            self.derived = derived
        }
    }

    private struct CacheKey: Hashable, Sendable {
        let key: SessionKey
        let root: URL?
    }

    private struct GroupScope: Hashable, Sendable {
        let group: String
        let root: URL?
    }

    private struct State: Sendable {
        var entries: [CacheKey: Prewarmed] = [:]
        var order: [CacheKey] = []
        var totalItems = 0
        var generation: UInt64 = 0
        var lastClearGeneration: UInt64 = 0
        var invalidatedAt: [CacheKey: UInt64] = [:]
        var groupInvalidatedAt: [GroupScope: UInt64] = [:]
    }

    let maxEntries: Int
    let maxTotalItems: Int
    private let state = OSAllocatedUnfairLock(initialState: State())

    init(maxEntries: Int = 16, maxTotalItems: Int = 12_000) {
        self.maxEntries = max(1, maxEntries)
        self.maxTotalItems = max(1, maxTotalItems)
    }

    /// Removes and returns a prewarmed entry if present.
    func take(_ key: SessionKey, in root: URL? = nil) -> Prewarmed? {
        let cacheKey = CacheKey(key: key, root: root)
        return state.withLock { s in
            guard let entry = s.entries.removeValue(forKey: cacheKey) else { return nil }
            s.order.removeAll { $0 == cacheKey }
            s.totalItems = max(0, s.totalItems - entry.items.count)
            return entry
        }
    }

    func contains(_ key: SessionKey, in root: URL? = nil) -> Bool {
        let cacheKey = CacheKey(key: key, root: root)
        return state.withLock { $0.entries[cacheKey] != nil }
    }

    var count: Int {
        state.withLock { $0.entries.count }
    }

    var totalItemCount: Int {
        state.withLock { $0.totalItems }
    }

    var currentGeneration: UInt64 {
        state.withLock { $0.generation }
    }

    func store(_ entry: Prewarmed, for key: SessionKey, in root: URL? = nil, expectedGeneration: UInt64? = nil) {
        guard entry.items.count <= maxTotalItems else { return }
        let cacheKey = CacheKey(key: key, root: root)
        let groupScope = GroupScope(group: key.group, root: root)
        state.withLock { s in
            if let expectedGeneration {
                if expectedGeneration < s.lastClearGeneration { return }
                if let groupInv = s.groupInvalidatedAt[groupScope], expectedGeneration < groupInv { return }
                if let keyInv = s.invalidatedAt[cacheKey], expectedGeneration < keyInv { return }
            }
            if let existing = s.entries.removeValue(forKey: cacheKey) {
                s.totalItems = max(0, s.totalItems - existing.items.count)
                s.order.removeAll { $0 == cacheKey }
            }
            s.entries[cacheKey] = entry
            s.order.append(cacheKey)
            s.totalItems += entry.items.count
            while s.order.count > maxEntries || s.totalItems > maxTotalItems {
                let oldest = s.order.removeFirst()
                if let removed = s.entries.removeValue(forKey: oldest) {
                    s.totalItems = max(0, s.totalItems - removed.items.count)
                }
            }
        }
    }

    /// Decodes and prebuilds `keys` off the main actor on a `.utility` detached task.
    func prewarm(_ keys: [SessionKey], in root: URL? = nil) {
        guard !keys.isEmpty else { return }
        var seen = Set<SessionKey>()
        let unique = keys.filter { seen.insert($0).inserted }.prefix(maxEntries)
        let startGen = state.withLock { $0.generation }
        let keysToWarm = Array(unique)
        Task.detached(priority: .utility) { [self] in
            for key in keysToWarm {
                guard !Task.isCancelled else { return }
                if self.contains(key, in: root) { continue }
                guard let loaded = ChatCache.load(key, in: root) else { continue }
                let items = ChatStore.withImageRefs(loaded.items, key)
                let rows = ChatStore.buildRows(items)
                let blocks = ChatBlock.build(rows)
                let tasks = TaskIndex.build(items)
                let derived = ChatStoreDerived.build(items)
                let prewarmed = Prewarmed(
                    items: items,
                    hasMore: loaded.hasMore,
                    history: loaded.history,
                    covered: loaded.covered ?? (items.last?.seq ?? 0),
                    clearFloorSeq: loaded.clearFloorSeq,
                    rows: rows,
                    blocks: blocks,
                    tasks: tasks,
                    derived: derived
                )
                self.store(prewarmed, for: key, in: root, expectedGeneration: startGen)
            }
        }
    }

    func invalidate(_ key: SessionKey, in root: URL? = nil) {
        let cacheKey = CacheKey(key: key, root: root)
        state.withLock { s in
            s.generation &+= 1
            s.invalidatedAt[cacheKey] = s.generation
            if let removed = s.entries.removeValue(forKey: cacheKey) {
                s.totalItems = max(0, s.totalItems - removed.items.count)
                s.order.removeAll { $0 == cacheKey }
            }
            let limit = maxEntries * 4
            if s.invalidatedAt.count > limit {
                // Prune oldest half while advancing `lastClearGeneration` so no older in-flight prewarm can ever slip past.
                let sorted = s.invalidatedAt.sorted { $0.value < $1.value }
                let dropCount = s.invalidatedAt.count - limit / 2
                var prunedMax: UInt64 = 0
                for (oldKey, gen) in sorted.prefix(dropCount) {
                    s.invalidatedAt.removeValue(forKey: oldKey)
                    prunedMax = max(prunedMax, gen)
                }
                s.lastClearGeneration = max(s.lastClearGeneration, prunedMax)
            }
        }
    }

    func invalidateGroup(_ group: String, in root: URL? = nil) {
        let scope = GroupScope(group: group, root: root)
        state.withLock { s in
            s.generation &+= 1
            s.groupInvalidatedAt[scope] = s.generation
            let matching = s.order.filter { $0.key.group == group && $0.root == root }
            for cacheKey in matching {
                s.invalidatedAt[cacheKey] = s.generation
                if let removed = s.entries.removeValue(forKey: cacheKey) {
                    s.totalItems = max(0, s.totalItems - removed.items.count)
                }
            }
            s.order.removeAll { $0.key.group == group && $0.root == root }
            let limit = maxEntries * 4
            if s.groupInvalidatedAt.count > limit {
                let sorted = s.groupInvalidatedAt.sorted { $0.value < $1.value }
                let dropCount = s.groupInvalidatedAt.count - limit / 2
                var prunedMax: UInt64 = 0
                for (oldScope, gen) in sorted.prefix(dropCount) {
                    s.groupInvalidatedAt.removeValue(forKey: oldScope)
                    prunedMax = max(prunedMax, gen)
                }
                s.lastClearGeneration = max(s.lastClearGeneration, prunedMax)
            }
        }
    }

    func clear() {
        state.withLock { s in
            s.generation &+= 1
            s.lastClearGeneration = s.generation
            s.entries.removeAll()
            s.order.removeAll()
            s.totalItems = 0
            s.invalidatedAt.removeAll()
            s.groupInvalidatedAt.removeAll()
        }
    }
}
