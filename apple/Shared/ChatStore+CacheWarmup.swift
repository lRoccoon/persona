import Foundation
import PersonaWire

extension ChatStore {
    /// Pre-decoded and pre-built cache slice prepared off `@MainActor` so publishing cached history on the main
    /// actor performs only O(1) property assignment (P1 / P10).
    nonisolated struct PreparedCachePayload: Sendable {
        let items: [Item]
        let hasMore: Bool
        let history: String?
        let covered: Int
        let clearFloorSeq: Int?
        let rows: [ChatRow]
        let blocks: [ChatBlock]
        let tasks: TaskIndex
        let derived: ChatStoreDerived

        static func build(
            from loaded: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?),
            key: SessionKey
        ) -> Self {
            let items = ChatStore.withImageRefs(loaded.items, key)
            let rows = ChatStore.buildRows(items)
            let blocks = ChatBlock.build(rows)
            let tasks = TaskIndex.build(items)
            let derived = ChatStoreDerived.build(items)
            return Self(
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
        }
    }

    nonisolated private enum AsyncWarmupStage1: Sendable {
        case tail(PreparedCachePayload)
        case full(PreparedCachePayload)
        case empty
    }

    func applyPrewarmed(_ prewarmed: ChatPrewarmCache.Prewarmed) {
        clearFloorSeq = prewarmed.clearFloorSeq
        items = prewarmed.items
        reindexItems()
        branchGroupsByItemID = [:]
        for it in items {
            if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
        }
        hasMore = prewarmed.hasMore
        history = prewarmed.history
        covered = prewarmed.covered
        rows = prewarmed.rows
        blocks = prewarmed.blocks
        blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
        tasks = prewarmed.tasks
        applyDerived(prewarmed.derived)
        syncPromptMarkers()
        version += 1
    }

    func applyPreparedCachePayload(_ prepared: PreparedCachePayload) {
        clearFloorSeq = prepared.clearFloorSeq
        opened = [:]
        backgroundFoldStates = [:]
        droppedDuringCachedLoad.removeAll()
        invalidateSettled()
        items = prepared.items
        if !pending.isEmpty {
            pending.removeAll { msg in items.contains { PendingMessage.tied($0, to: msg.id) == true } }
        }
        reindexItems()
        branchGroupsByItemID = [:]
        for it in items {
            if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
        }
        hasMore = prepared.hasMore
        history = prepared.history
        covered = prepared.covered
        rows = prepared.rows
        blocks = prepared.blocks
        blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
        tasks = prepared.tasks
        applyDerived(prepared.derived)
        syncPromptMarkers()
        version += 1
    }

    func applyCachedPayload(_ cached: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)) {
        applyPreparedCachePayload(PreparedCachePayload.build(from: cached, key: key))
    }

    /// Awaits completion of Stage 1 (fast `.tail.json` slice or single-file `.json` read) without waiting for
    /// Stage 2 full history hydration on large chats.
    func waitForTailWarmup() async {
        _ = await tailWarmupTask?.value
    }

    /// Awaits completion of the entire asynchronous disk cache warm-up pipeline (tail + full history reconciliation).
    func waitForCachedHistoryLoad() async {
        await fullHistoryLoadTask?.value
    }

    /// Starts safe two-stage off-main-actor disk cache warm-up so `ChatStore.init` never performs synchronous
    /// disk I/O on `@MainActor`:
    /// 1. Stage 1 reads `.tail.json` (large chats) or `.json` (small/legacy chats) and prebuilds rows/blocks off
    ///    the main actor, painting the tail as soon as it lands.
    /// 2. When `.tail.json` existed, Stage 2 loads full `.json` off the main actor and reconciles seamlessly via
    ///    `mergeCachedFullHistory` without clobbering live server state, folds, or drops.
    func startAsyncDiskWarmup() {
        let key = self.key
        let cacheFolder = self.cacheFolder
        let expectedResets = self.resets
        loadingCachedHistory = true
        warmingCachedTail = true

        let tailTask = Task<PreparedCachePayload?, Never> { [weak self] in
            let stage1: AsyncWarmupStage1 = await Task.detached(priority: .userInitiated) {
                guard !Task.isCancelled else { return .empty }
                if let tail = ChatCache.loadTail(key, in: cacheFolder) {
                    return .tail(PreparedCachePayload.build(from: tail, key: key))
                }
                if let full = ChatCache.load(key, in: cacheFolder) {
                    return .full(PreparedCachePayload.build(from: full, key: key))
                }
                return .empty
            }.value
            guard !Task.isCancelled, let self else { return nil }
            switch stage1 {
            case .empty:
                self.finishAsyncCacheWarmupEmpty(expectedResets: expectedResets)
                return nil
            case .full(let prepared):
                self.applyAsyncFullCacheWarmup(prepared, expectedResets: expectedResets)
                return nil
            case .tail(let tailPrepared):
                let shouldLoadFull = self.applyAsyncTailWarmup(tailPrepared, expectedResets: expectedResets)
                return shouldLoadFull ? tailPrepared : nil
            }
        }
        tailWarmupTask = tailTask

        fullHistoryLoadTask = Task { [weak self] in
            guard let tailPrepared = await tailTask.value else { return }
            guard !Task.isCancelled else { return }
            let full = await Task.detached(priority: .userInitiated) {
                guard !Task.isCancelled else {
                    return Optional<(items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)>.none
                }
                return ChatCache.load(key, in: cacheFolder).map { loaded in
                    (
                        items: ChatStore.withImageRefs(loaded.items, key),
                        hasMore: loaded.hasMore,
                        history: loaded.history,
                        covered: loaded.covered,
                        clearFloorSeq: loaded.clearFloorSeq
                    )
                }
            }.value
            guard !Task.isCancelled else { return }
            self?.mergeCachedFullHistory(
                full,
                expectedHistory: tailPrepared.history,
                expectedClearFloor: tailPrepared.clearFloorSeq,
                expectedCovered: tailPrepared.covered,
                expectedLastSeq: tailPrepared.items.last?.seq,
                expectedResets: expectedResets
            )
        }
    }

    private func applyAsyncTailWarmup(_ tail: PreparedCachePayload, expectedResets: Int) -> Bool {
        guard !Task.isCancelled, resets == expectedResets else { return false }
        warmingCachedTail = false
        if arrivedAt == nil, !loadedOnce, items.isEmpty, history == nil {
            applyPreparedCachePayload(tail)
        }
        return true
    }

    private func applyAsyncFullCacheWarmup(_ prepared: PreparedCachePayload, expectedResets: Int) {
        guard !Task.isCancelled, resets == expectedResets else { return }
        warmingCachedTail = false
        if arrivedAt == nil, !loadedOnce, items.isEmpty, history == nil {
            loadingCachedHistory = false
            tailWarmupTask = nil
            fullHistoryLoadTask = nil
            droppedDuringCachedLoad.removeAll()
            let shouldSave = pendingSaveAfterFullHistory
            let shouldFlush = pendingFlushAfterFullHistory
            pendingSaveAfterFullHistory = false
            pendingFlushAfterFullHistory = false
            applyPreparedCachePayload(prepared)
            if shouldSave {
                scheduleSave()
                if shouldFlush { cacheSaver.flush() }
            }
            return
        }
        mergeCachedFullHistory(
            (
                items: prepared.items,
                hasMore: prepared.hasMore,
                history: prepared.history,
                covered: prepared.covered,
                clearFloorSeq: prepared.clearFloorSeq
            ),
            expectedHistory: history,
            expectedClearFloor: clearFloorSeq,
            expectedCovered: covered,
            expectedLastSeq: items.last?.seq,
            expectedResets: expectedResets
        )
    }

    private func finishAsyncCacheWarmupEmpty(expectedResets: Int) {
        guard !Task.isCancelled, resets == expectedResets else { return }
        warmingCachedTail = false
        loadingCachedHistory = false
        tailWarmupTask = nil
        fullHistoryLoadTask = nil
        droppedDuringCachedLoad.removeAll()
        let shouldSave = pendingSaveAfterFullHistory
        let shouldFlush = pendingFlushAfterFullHistory
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        if shouldSave {
            scheduleSave()
            if shouldFlush { cacheSaver.flush() }
        }
    }

    func cancelCachedFullHistoryLoad() {
        tailWarmupTask?.cancel()
        tailWarmupTask = nil
        fullHistoryLoadTask?.cancel()
        fullHistoryLoadTask = nil
        warmingCachedTail = false
        loadingCachedHistory = false
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        droppedDuringCachedLoad.removeAll()
    }

    func mergeCachedFullHistory(
        _ full: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)?,
        expectedHistory: String?,
        expectedClearFloor: Int?,
        expectedCovered: Int,
        expectedLastSeq: Int?,
        expectedResets: Int
    ) {
        guard !Task.isCancelled, resets == expectedResets else { return }
        loadingCachedHistory = false
        fullHistoryLoadTask = nil
        let droppedIDs = droppedDuringCachedLoad
        droppedDuringCachedLoad.removeAll()
        var shouldSave = pendingSaveAfterFullHistory
        let shouldFlush = pendingFlushAfterFullHistory
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        defer {
            if shouldSave {
                scheduleSave()
                if shouldFlush { cacheSaver.flush() }
            }
        }
        guard let full else { return }
        let fullCovered = full.covered ?? (full.items.last?.seq ?? 0)
        let tailWasStale = full.history != expectedHistory
            || full.clearFloorSeq != expectedClearFloor
            || fullCovered > expectedCovered
            || (full.items.last?.seq ?? 0) > (expectedLastSeq ?? 0)

        // Full `.json` is always written before `.tail.json`. If no live server state arrived yet and `.tail.json`
        // lagged behind `.json`, reconcile directly from `full` and schedule a background `.tail.json` refresh:
        // - A history change supersedes any local fold state opened on the obsolete tail generation.
        // - Same-history stale replacement only runs when no local folds/drops happened; otherwise fall through to merge.
        if arrivedAt == nil, !loadedOnce, history == expectedHistory, clearFloorSeq == expectedClearFloor {
            if full.history != expectedHistory || (tailWasStale && opened.isEmpty && droppedIDs.isEmpty) {
                applyCachedPayload(full)
                shouldSave = true
                return
            }
        }

        // If live server data already established a different history, do not overwrite it with a mismatched cache.
        guard full.history == history else { return }

        let currentFloor = clearFloorSeq ?? -1
        let fullFloor = full.clearFloorSeq ?? -1
        var clearReconciled = false
        if fullFloor > currentFloor {
            clearFloorSeq = full.clearFloorSeq
            let beforeCount = items.count
            items.removeAll { $0.seq <= fullFloor }
            if items.count != beforeCount {
                reindexItems()
                invalidateSettled()
            }
            clearReconciled = true
        }

        let effectiveFloor = clearFloorSeq ?? 0
        // Keep live folds and opened folds authoritative: never reintroduce cached work or overlapping earlier folds
        // covered by a live fold, never resurrect IDs dropped during live reconciliation, and never reintroduce a
        // cached fold over live unfolded work.
        let existingSeqs = Set(items.map(\.seq))
        let liveFolds = items.filter { $0.kind == .fold && $0.fold?.isBackground != true }
        let liveBackgroundFolds = items.filter { $0.kind == .fold && $0.fold?.isBackground == true }
        let liveWork = items.filter { $0.isWork && $0.kind != .fold }
        let missing = full.items.filter { item in
            guard item.seq > effectiveFloor else { return false }
            guard itemRevisions[item.id] == nil, !existingSeqs.contains(item.seq) else { return false }
            guard !droppedIDs.contains(item.id) else { return false }
            guard !stillOpen(item) else { return false }
            if item.isWork, liveFolds.contains(where: { $0.folds(item) }) { return false }
            if item.kind != .fold, liveBackgroundFolds.contains(where: { $0.folds(item) }) { return false }
            if item.kind == .fold, item.fold?.isBackground != true {
                if liveFolds.contains(where: { $0.id == item.id || $0.folds(item) || Self.earlierFold(item, overlaps: $0) }) {
                    return false
                }
                if liveWork.contains(where: { item.folds($0) }) { return false }
            }
            if item.kind == .fold, item.fold?.isBackground == true {
                if liveBackgroundFolds.contains(where: { $0.id == item.id || $0.folds(item) }) { return false }
            }
            return true
        }
        let nextCovered = max(covered, fullCovered)
        let nextHasMore = hasAuthoritativeStart ? hasMore : full.hasMore
        if tailWasStale { shouldSave = true }
        guard clearReconciled || !missing.isEmpty || nextCovered != covered || nextHasMore != hasMore else { return }

        if !missing.isEmpty {
            var merged: [Item] = []
            merged.reserveCapacity(items.count + missing.count)
            var i = 0, j = 0
            while i < missing.count && j < items.count {
                if (missing[i].seq, missing[i].part) < (items[j].seq, items[j].part) {
                    merged.append(missing[i])
                    i += 1
                } else {
                    merged.append(items[j])
                    j += 1
                }
            }
            if i < missing.count { merged.append(contentsOf: missing[i...]) }
            if j < items.count { merged.append(contentsOf: items[j...]) }
            items = merged
            reindexItems()
            invalidateSettled()
            for it in missing {
                if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
            }
        }
        covered = nextCovered
        hasMore = nextHasMore
        rows = ChatStore.buildRows(items)
        blocks = ChatBlock.build(rows)
        blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
        tasks = TaskIndex.build(items)
        applyDerived(ChatStoreDerived.build(items))
        syncPromptMarkers()
        version += 1
    }


    func flushCache() {
        if loadingCachedHistory {
            if pendingSaveAfterFullHistory { pendingFlushAfterFullHistory = true }
            return
        }
        cacheSaver.flush()
    }

    func stopCaching() {
        keepsCache = false
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        cacheSaver.cancel()
    }

    func scheduleSave() {
        guard keepsCache, !awaitsCacheBaseline, !partial, !hasFallbackItems else { return }
        if loadingCachedHistory {
            pendingSaveAfterFullHistory = true
            return
        }
        cacheSaver.run { [weak self] in
            guard let self, self.keepsCache, !self.awaitsCacheBaseline, !self.partial, !self.hasFallbackItems,
                  !self.loadingCachedHistory else { return }
            ChatCache.queueSave(key, items: items, hasMore: hasMore, history: history, covered: covered,
                                committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq, in: cacheFolder)
        }
    }
}
