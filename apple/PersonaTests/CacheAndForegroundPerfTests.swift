import Foundation
import os
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct CacheAndForegroundPerfTests {
    private func makeItem(_ seq: Int, text: String, role: String = "assistant") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    @Test func chatTraceThrottlesWritesSkipsUnchangedAndFlushesOnDemand() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-trace-throttle-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        var now = Date(timeIntervalSince1970: 1_000)
        let trace = ChatTrace(load: false, folder: dir, saveGap: .seconds(30), observeLifecycle: false) { now }
        let key = SessionKey(machineID: "m1", sessionID: "s1")
        let fileURL = dir.appending(path: "chat-trace.json")

        // First note triggers throttled leading write; flush drains it to disk.
        trace.note(key, "open")
        trace.flush()
        await CacheWrites.drain()
        #expect(FileManager.default.fileExists(atPath: fileURL.path))
        let attrs1 = try FileManager.default.attributesOfItem(atPath: fileURL.path)
        let mod1 = attrs1[.modificationDate] as? Date

        // Sleep briefly so a rewrite would change mtime, then flush with no changes: saveIfChanged skips disk I/O.
        try await Task.sleep(for: .milliseconds(50))
        trace.flush()
        await CacheWrites.drain()
        let attrs2 = try FileManager.default.attributesOfItem(atPath: fileURL.path)
        #expect((attrs2[.modificationDate] as? Date) == mod1)

        // Subsequent note within 30s throttle gap must NOT write immediately before flush.
        now += 1
        trace.note(key, "step 2")
        try await Task.sleep(for: .milliseconds(60))
        await CacheWrites.drain()
        let beforeFlushData = try Data(contentsOf: fileURL)
        #expect(!String(decoding: beforeFlushData, as: UTF8.self).contains("step 2"))

        // Explicit flush (background/resignActive/terminate) persists immediately.
        trace.flush()
        await CacheWrites.drain()
        let afterFlushData = try Data(contentsOf: fileURL)
        #expect(String(decoding: afterFlushData, as: UTF8.self).contains("step 2"))
    }

    @Test func devSnapshotSkipsHeartbeatOnlyAndUnchangedWrites() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("dev-snapshot-skip-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        model.linkHooksForTests = (transport: { _ in Data("{}".utf8) }, socket: { SyncSocket() })
        model.connectOnly(.demo)

        let m1 = try JSON.decoder.decode(Machine.self, from: Data(
            #"{"id":"m1","name":"Mac","kind":"darwin","online":true,"last_seen":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        model.replaceMachines("", [m1])
        model.flushSnapshot()
        await CacheWrites.drain()

        let snapURL = dir.appending(path: "dev.json")
        #expect(FileManager.default.fileExists(atPath: snapURL.path))
        let attrs1 = try FileManager.default.attributesOfItem(atPath: snapURL.path)
        let mod1 = attrs1[.modificationDate] as? Date

        // Heartbeat-only update (only lastSeen changed) must not rewrite dev.json.
        try await Task.sleep(for: .milliseconds(50))
        let m2 = try JSON.decoder.decode(Machine.self, from: Data(
            #"{"id":"m1","name":"Mac","kind":"darwin","online":true,"last_seen":"2027-01-15T08:05:00Z"}"#.utf8
        ))
        model.replaceMachines("", [m2])
        model.flushSnapshot()
        await CacheWrites.drain()
        let attrs2 = try FileManager.default.attributesOfItem(atPath: snapURL.path)
        #expect((attrs2[.modificationDate] as? Date) == mod1)
    }

    @Test func foregroundRefreshGateDefersColdLaunchAndSkipsQuickSwitch() {
        var gate = ForegroundRefreshGate(
            initialDelay: .milliseconds(800),
            tier2Cooldown: .seconds(45),
            shortBackgroundThreshold: .seconds(20)
        )
        let t0 = ContinuousClock.Instant.now

        // Initial cold launch defers Tier 2 (does NOT stamp `lastTier2RunAt` until it actually runs).
        #expect(gate.becameActive(isInitial: true, at: t0) == .deferBy(.milliseconds(800)))
        #expect(gate.lastTier2RunAt == nil)
        gate.markTier2Ran(at: t0 + .milliseconds(800))

        // Background for 5s and return within 45s cooldown -> skip Tier 2.
        gate.enteredBackground(at: t0 + .seconds(10))
        #expect(gate.becameActive(isInitial: false, at: t0 + .seconds(15)) == .skip)

        // Background for 25s (>= 20s threshold) -> run Tier 2 immediately.
        gate.enteredBackground(at: t0 + .seconds(16))
        #expect(gate.becameActive(isInitial: false, at: t0 + .seconds(41)) == .runNow)
        gate.markTier2Ran(at: t0 + .seconds(41))

        // Background for 5s, but cooldown (45s since t0+41) has expired -> run Tier 2 immediately.
        gate.enteredBackground(at: t0 + .seconds(90))
        #expect(gate.becameActive(isInitial: false, at: t0 + .seconds(95)) == .runNow)
    }

    @Test func foregroundRefreshGateRunsTier2IfInitialDeferredRunWasCancelled() {
        var gate = ForegroundRefreshGate(
            initialDelay: .milliseconds(800),
            tier2Cooldown: .seconds(45),
            shortBackgroundThreshold: .seconds(20)
        )
        let t0 = ContinuousClock.Instant.now

        // Launch defers Tier 2 by 800ms; user backgrounds at +300ms before Tier 2 ran (cancelling the task).
        #expect(gate.becameActive(isInitial: true, at: t0) == .deferBy(.milliseconds(800)))
        gate.enteredBackground(at: t0 + .milliseconds(300))

        // Returning 5s later must run Tier 2 immediately because Tier 2 never actually executed!
        #expect(gate.becameActive(isInitial: false, at: t0 + .seconds(5)) == .runNow)
    }

    @Test func chatStoreTailSliceRendersImmediatelyAndMergesFullHistory() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-slice-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "big-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        // Build > 256 KB chat (> 30 items) so ChatCache.save creates both .json and .tail.json.
        let body = String(repeating: "abcdefghij", count: 400) // ~4 KB each
        let items = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 80, in: dir)

        let tailPath = try #require(ChatCache.tailURL(key, in: dir))
        #expect(FileManager.default.fileExists(atPath: tailPath.path))

        // Small chat removes .tail.json.
        let smallKey = SessionKey(machineID: "m1", sessionID: "small-chat")
        ChatCache.save(smallKey, items: Array(items.prefix(5)), hasMore: false, history: "h2", covered: 5, in: dir)
        let smallTailPath = try #require(ChatCache.tailURL(smallKey, in: dir))
        #expect(!FileManager.default.fileExists(atPath: smallTailPath.path))

        // Whole-seq alignment: a seq with multiple parts is never split in half.
        var multiPart: [Item] = []
        for seq in 1...40 {
            multiPart.append(Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .text, text: "a",
                                  toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil))
            multiPart.append(Item(id: "\(seq)#1", seq: seq, ts: nil, role: "assistant", kind: .text, text: "b",
                                  toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil))
        }
        let sliced = ChatCache.tailSlice(multiPart, limit: 30)
        #expect(sliced.first?.id.hasSuffix("#0") == true)

        // Opening ChatStore on the large chat warms the 30-item tail asynchronously off @MainActor first.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.count >= ChatCache.tailItemLimit)
        #expect(store.items.last?.seq == 80)

        // Wait for async full-history merge to complete seamlessly without losing tail items.
        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(!store.loadingCachedHistory)
        #expect(store.items.count == 80)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 80)
        #expect(!store.hasMore)
    }

    @Test func chatPrewarmCacheEnforcesLRUBoundsAndInvalidation() {
        let cache = ChatPrewarmCache(maxEntries: 2, maxTotalItems: 10)
        let k1 = SessionKey(machineID: "m", sessionID: "1")
        let k2 = SessionKey(machineID: "m", sessionID: "2")
        let k3 = SessionKey(machineID: "m", sessionID: "3")

        func entry(_ count: Int) -> ChatPrewarmCache.Prewarmed {
            let items = (1...count).map { makeItem($0, text: "x\($0)") }
            let rows = ChatStore.buildRows(items)
            return ChatPrewarmCache.Prewarmed(
                items: items, hasMore: false, history: nil, covered: count, clearFloorSeq: nil,
                rows: rows, blocks: ChatBlock.build(rows), tasks: TaskIndex.build(items)
            )
        }

        cache.store(entry(4), for: k1)
        cache.store(entry(4), for: k2)
        #expect(cache.count == 2)
        #expect(cache.totalItemCount == 8)

        // Adding k3 evicts oldest (k1) by both maxEntries and maxTotalItems.
        cache.store(entry(4), for: k3)
        #expect(!cache.contains(k1))
        #expect(cache.contains(k2))
        #expect(cache.contains(k3))
        #expect(cache.count == 2)

        // Invalidate removes k2; take removes and returns k3.
        cache.invalidate(k2)
        #expect(!cache.contains(k2))
        let taken = cache.take(k3)
        #expect(taken?.items.count == 4)
        #expect(cache.count == 0)
        #expect(cache.totalItemCount == 0)
    }

    @Test func chatPrewarmCacheRejectsStaleInFlightStoresAcrossInvalidations() {
        let cache = ChatPrewarmCache(maxEntries: 4, maxTotalItems: 40)
        let groupAKey = SessionKey(group: "gA", machineID: "m", sessionID: "s1")
        let groupBKey = SessionKey(group: "gB", machineID: "m", sessionID: "s1")

        func entry(_ count: Int) -> ChatPrewarmCache.Prewarmed {
            let items = (1...count).map { makeItem($0, text: "x\($0)") }
            let rows = ChatStore.buildRows(items)
            return ChatPrewarmCache.Prewarmed(
                items: items, hasMore: false, history: nil, covered: count, clearFloorSeq: nil,
                rows: rows, blocks: ChatBlock.build(rows), tasks: TaskIndex.build(items)
            )
        }

        // 1) In-flight prewarm racing with `invalidateGroup` on a key not yet in `entries` must be rejected.
        let genBeforeGroupInv = cache.currentGeneration
        cache.invalidateGroup("gA")
        cache.store(entry(2), for: groupAKey, expectedGeneration: genBeforeGroupInv)
        #expect(!cache.contains(groupAKey))
        // Unrelated group B at the older generation is still allowed.
        cache.store(entry(2), for: groupBKey, expectedGeneration: genBeforeGroupInv)
        #expect(cache.contains(groupBKey))

        // 2) In-flight prewarm racing with `clear()` even after another entry is stored must be rejected.
        let genBeforeClear = cache.currentGeneration
        cache.clear()
        let genAfterClear = cache.currentGeneration
        cache.store(entry(2), for: groupBKey, expectedGeneration: genAfterClear)
        #expect(cache.contains(groupBKey))
        cache.store(entry(2), for: groupAKey, expectedGeneration: genBeforeClear)
        #expect(!cache.contains(groupAKey))

        // 3) In-flight prewarm racing with > 64 unrelated invalidations (triggering pruning) must still be rejected.
        let target = SessionKey(group: "gC", machineID: "m", sessionID: "target")
        let genBeforeTargetInv = cache.currentGeneration
        cache.invalidate(target)
        for i in 0..<80 {
            cache.invalidate(SessionKey(group: "gOther", machineID: "m", sessionID: "other-\(i)"))
        }
        cache.store(entry(2), for: target, expectedGeneration: genBeforeTargetInv)
        #expect(!cache.contains(target))
        // Fresh generation after all invalidations succeeds.
        cache.store(entry(2), for: target, expectedGeneration: cache.currentGeneration)
        #expect(cache.contains(target))
    }

    @Test func asyncBootDraftLoadEarlyTypingPreservesUntouchedDiskDrafts() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("boot-draft-preserve-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let keyA = SessionKey(group: "g1", machineID: "m1", sessionID: "a")
        let keyB = SessionKey(group: "g1", machineID: "m1", sessionID: "b")
        let keyC = SessionKey(group: "g1", machineID: "m1", sessionID: "c")

        // Seed disk with drafts A and B from a previous session.
        let seeder = AppModel(stateFolder: dir)
        seeder.setDraft("saved-a", for: keyA)
        seeder.setDraft("saved-b", for: keyB)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        // Boot with deferred async draft load (simulating production launch before CacheWrites finishes reading).
        let model = AppModel(stateFolder: dir, deferBootDraftsLoad: true)
        #expect(!model.bootDraftsLoaded)

        // User types in chat C and app backgrounds before boot load finishes.
        model.setDraft("early-c", for: keyC)
        model.flushDraftCaches()
        await CacheWrites.drain()

        // Untouched drafts A and B MUST remain intact on disk (never overwritten by partial in-memory dict).
        let diskBeforeMerge = AppModel.savedDrafts(in: dir)
        #expect(diskBeforeMerge[keyA] == "saved-a")
        #expect(diskBeforeMerge[keyB] == "saved-b")

        // Now async boot load completes: merged state holds A, B, and C in memory AND flushes all 3 to disk.
        model.loadComposerDraftsAsync()
        for _ in 0..<100 where !model.bootDraftsLoaded {
            try await Task.sleep(for: .milliseconds(10))
        }
        await CacheWrites.drain()

        #expect(model.drafts[keyA] == "saved-a")
        #expect(model.drafts[keyB] == "saved-b")
        #expect(model.drafts[keyC] == "early-c")
        let diskAfterMerge = AppModel.savedDrafts(in: dir)
        #expect(diskAfterMerge[keyA] == "saved-a")
        #expect(diskAfterMerge[keyB] == "saved-b")
        #expect(diskAfterMerge[keyC] == "early-c")
    }

    @Test func asyncBootDraftLoadRespectsEarlyClearsAndGroupRemovals() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("boot-draft-clears-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let keyA = SessionKey(group: "gA", machineID: "m1", sessionID: "a")
        let keyB = SessionKey(group: "gB", machineID: "m1", sessionID: "b")
        let keyKeep = SessionKey(group: "gKeep", machineID: "m1", sessionID: "k")
        let sampleContext = ContextRef(kind: "context", title: "Doc", url: "https://example.com", text: "snippet")
        let sampleComment = MessageComment(quoted: "line", note: "note")

        // Seed disk with drafts, contexts, and comments across gA, gB, and gKeep.
        let seeder = AppModel(stateFolder: dir)
        seeder.setDraft("draft-a", for: keyA)
        seeder.composerContexts[keyA] = [sampleContext]
        seeder.composerComments[keyA] = [sampleComment]
        seeder.setDraft("draft-b", for: keyB)
        seeder.composerContexts[keyB] = [sampleContext]
        seeder.composerComments[keyB] = [sampleComment]
        seeder.setDraft("draft-keep", for: keyKeep)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        // Boot with deferred async draft load.
        let model = AppModel(stateFolder: dir, deferBootDraftsLoad: true)
        #expect(!model.bootDraftsLoaded)

        // Before boot load finishes: explicitly clear keyA's draft/context/comment and remove group gB.
        model.setDraft("", for: keyA)
        model.setComposerContexts([], for: keyA)
        model.setComposerComments([], for: keyA)
        _ = model.takePhoneInputs(in: "gB")

        // Complete async boot load.
        model.loadComposerDraftsAsync()
        for _ in 0..<100 where !model.bootDraftsLoaded {
            try await Task.sleep(for: .milliseconds(10))
        }
        await CacheWrites.drain()

        // Cleared keyA and removed group gB must NOT resurrect; untouched gKeep MUST load.
        #expect(model.drafts[keyA] == nil)
        #expect(model.composerContexts[keyA] == nil)
        #expect(model.composerComments[keyA] == nil)
        #expect(model.drafts[keyB] == nil)
        #expect(model.composerContexts[keyB] == nil)
        #expect(model.composerComments[keyB] == nil)
        #expect(model.drafts[keyKeep] == "draft-keep")

        let persistedDrafts = AppModel.savedDrafts(in: dir)
        let persistedContexts = AppModel.savedContexts(in: dir)
        let persistedComments = AppModel.savedComments(in: dir)
        #expect(persistedDrafts[keyA] == nil)
        #expect(persistedDrafts[keyB] == nil)
        #expect(persistedDrafts[keyKeep] == "draft-keep")
        #expect(persistedContexts[keyA] == nil)
        #expect(persistedContexts[keyB] == nil)
        #expect(persistedComments[keyA] == nil)
        #expect(persistedComments[keyB] == nil)
    }

    @Test func tailSliceHydrationDefersSavesAndConvergesHasMoreAfterIncrementalCatchUp() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-race-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "large-chat-race")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        let items = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 80, in: dir)

        // Open ChatStore: asynchronously warms tail items first while async full load runs.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.count >= ChatCache.tailItemLimit)

        // While `loadingCachedHistory` is true, deliver an incremental `since` catch-up (sets `loadedOnce = true`,
        // `hasMore: false`, seq 81) and call `flushCache()`.
        let liveItem = makeItem(81, text: "live-81")
        store.merge([liveItem], backlog: true, hasMore: false)
        store.flushCache()

        // Wait for async full history hydration + deferred flush to finish.
        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        store.flushCache()
        await CacheWrites.drain()

        // 1) In-memory state has ALL 81 items and `hasMore` converged to `false` (not stuck `true`!).
        #expect(store.items.count == 81)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 81)
        #expect(!store.hasMore)

        // 2) Full disk `.json` was NOT truncated to 31 items — all 81 items are persisted!
        let persisted = try #require(ChatCache.load(key, in: dir))
        #expect(persisted.items.count == 81)
        #expect(persisted.items.first?.seq == 1)
        #expect(persisted.items.last?.seq == 81)
        #expect(!persisted.hasMore)
    }

    @Test func tailSliceHydrationCancelledByReplaceNativeNeverStitchesSeqGap() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-replace-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "large-chat-replace")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        let cachedItems = (1...120).map { makeItem($0, text: "cached-\($0) \(body)") }
        ChatCache.save(key, items: cachedItems, hasMore: false, history: "h1", covered: 120, in: dir)

        // Open ChatStore: asynchronously warms tail 91...120 while full-history load (`1...120`) runs asynchronously.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.last?.seq == 120)

        // Authoritative replacement page (`151...200`, same `history: "h1"`) arrives while full load is in flight.
        let newerPage = (151...200).map { makeItem($0, text: "live-\($0)") }
        store.replaceNative(with: newerPage, hasMore: true, span: ItemSpan(history: "h1", from: 151, to: 200))
        #expect(!store.loadingCachedHistory)

        // Let any background task settle; stale cached items `1...120` MUST NOT be stitched below `151`!
        try await Task.sleep(for: .milliseconds(150))
        #expect(store.items.count == 50)
        #expect(store.items.first?.seq == 151)
        #expect(store.items.last?.seq == 200)
        #expect(store.hasMore)
    }

    @Test func tailSliceHydrationCancelledByHistoryResetDoesNotResurrectOldItems() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-reset-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "large-chat-reset")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        let cachedItems = (1...80).map { makeItem($0, text: "cached-\($0) \(body)") }
        ChatCache.save(key, items: cachedItems, hasMore: false, history: "h1", covered: 80, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.count >= ChatCache.tailItemLimit)

        // A new history generation (`h2`, `from > 0`) triggers `reset()` while full load is in flight.
        let freshItems = [makeItem(1, text: "fresh-1"), makeItem(2, text: "fresh-2")]
        _ = store.apply(.batch(.pushed, items: freshItems, span: ItemSpan(history: "h2", from: 1, to: 2), hasMore: false))
        #expect(!store.loadingCachedHistory)
        #expect(store.items.isEmpty)

        // Wait past background full-history decode: old `h1` items must NEVER be resurrected.
        try await Task.sleep(for: .milliseconds(150))
        #expect(store.history == "h2")
        #expect(store.items.isEmpty)
        #expect(!store.hasMore)

        // Subsequent reload for `h2` populates only the new history cleanly.
        store.replaceNative(with: freshItems, hasMore: false, span: ItemSpan(history: "h2", from: 0, to: 2))
        #expect(store.items.map(\.text) == ["fresh-1", "fresh-2"])
        #expect(!store.hasMore)
    }

    @Test func staleTailSliceRecoversNewerItemsAndCoveredFromFullCache() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-stale-tail-newer-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "stale-tail-newer")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        // 1) Write initial 1...80 cache and capture the older `.tail.json` (51...80, covered: 80).
        let olderItems = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: olderItems, hasMore: false, history: "h1", covered: 80, in: dir)
        let tailURL = try #require(ChatCache.tailURL(key, in: dir))
        let staleTailBytes = try Data(contentsOf: tailURL)

        // 2) Write newer 1...95 full cache, then restore the stale `.tail.json` (simulating crash between writes).
        let newerItems = (1...95).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: newerItems, hasMore: false, history: "h1", covered: 95, in: dir)
        try staleTailBytes.write(to: tailURL, options: .atomic)
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        // 3) Offline open: starts on stale tail 51...80, then reconciles to full 1...95 and repairs `.tail.json`.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.last?.seq == 80 || store.items.last?.seq == 95)

        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        store.flushCache()
        await CacheWrites.drain()

        #expect(store.items.count == 95)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 95)
        #expect(store.covered == 95)
        #expect(!store.hasMore)

        let repairedTail = try #require(ChatCache.loadTail(key, in: dir))
        #expect(repairedTail.items.last?.seq == 95)
        #expect(repairedTail.covered == 95)
    }

    @Test func staleTailSliceReconcilesClearFloorAndHistoryChangeFromFullCache() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-stale-tail-clear-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let body = String(repeating: "abcdefghij", count: 400)

        // Part A: stale `.tail.json` has pre-clear items 51...80 while `.json` has `clearFloorSeq: 80` and `[81]`.
        let keyClear = SessionKey(machineID: "m1", sessionID: "stale-tail-clear")
        ChatPrewarmCache.shared.invalidate(keyClear, in: dir)
        let preClear = (1...80).map { makeItem($0, text: "pre-\($0) \(body)") }
        ChatCache.save(keyClear, items: preClear, hasMore: false, history: "h1", covered: 80, in: dir)
        let clearTailURL = try #require(ChatCache.tailURL(keyClear, in: dir))
        let staleClearTail = try Data(contentsOf: clearTailURL)

        ChatCache.save(keyClear, items: [makeItem(81, text: "post-clear")], hasMore: false, history: "h1", covered: 81, clearFloorSeq: 80, in: dir)
        try staleClearTail.write(to: clearTailURL, options: .atomic)
        ChatPrewarmCache.shared.invalidate(keyClear, in: dir)

        let clearStore = ChatStore(key: keyClear, cacheFolder: dir)
        #expect(clearStore.loadingCachedHistory)
        for _ in 0..<100 where clearStore.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        clearStore.flushCache()
        await CacheWrites.drain()

        #expect(clearStore.clearFloorSeq == 80)
        #expect(clearStore.items.map(\.seq) == [81])
        #expect(clearStore.covered == 81)
        #expect(!clearStore.hasMore)
        #expect(!FileManager.default.fileExists(atPath: clearTailURL.path))

        // Part B: stale `.tail.json` has `history: "h1"` while `.json` has `history: "h2"` (`1...5`).
        let keyHist = SessionKey(machineID: "m1", sessionID: "stale-tail-history")
        ChatPrewarmCache.shared.invalidate(keyHist, in: dir)
        ChatCache.save(keyHist, items: preClear, hasMore: false, history: "h1", covered: 80, in: dir)
        let histTailURL = try #require(ChatCache.tailURL(keyHist, in: dir))
        let staleHistTail = try Data(contentsOf: histTailURL)

        let freshHistoryItems = (1...5).map { makeItem($0, text: "h2-\($0)") }
        ChatCache.save(keyHist, items: freshHistoryItems, hasMore: false, history: "h2", covered: 5, in: dir)
        try staleHistTail.write(to: histTailURL, options: .atomic)
        ChatPrewarmCache.shared.invalidate(keyHist, in: dir)

        let histStore = ChatStore(key: keyHist, cacheFolder: dir)
        #expect(histStore.loadingCachedHistory)
        for _ in 0..<100 where histStore.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        histStore.flushCache()
        await CacheWrites.drain()

        #expect(histStore.history == "h2")
        #expect(histStore.items.map(\.seq) == [1, 2, 3, 4, 5])
        #expect(histStore.covered == 5)
        #expect(!histStore.hasMore)
    }

    @Test func earlyComposerEditFlushBeforeBootLoadCompletesPreservesDiskAndPersistsEdit() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("boot-draft-durable-flush-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let keyA = SessionKey(group: "g1", machineID: "m1", sessionID: "a")
        let keyB = SessionKey(group: "g1", machineID: "m1", sessionID: "b")
        let keyC = SessionKey(group: "g1", machineID: "m1", sessionID: "c")
        let ctxA = ContextRef(kind: "context", title: "DocA", url: "https://example.com/a", text: "a")
        let ctxC = ContextRef(kind: "context", title: "DocC", url: "https://example.com/c", text: "c")
        let cmtB = MessageComment(quoted: "qb", note: "nb")
        let cmtC = MessageComment(quoted: "qc", note: "nc")

        let seeder = AppModel(stateFolder: dir)
        seeder.setDraft("saved-a", for: keyA)
        seeder.setDraft("saved-b", for: keyB)
        seeder.setComposerContexts([ctxA], for: keyA)
        seeder.setComposerComments([cmtB], for: keyB)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        let model = AppModel(stateFolder: dir, deferBootDraftsLoad: true)
        #expect(!model.bootDraftsLoaded)

        // Flushing with NO early edits stays async (no unnecessary sync disk read).
        model.flushDraftCaches()
        #expect(!model.bootDraftsLoaded)

        // Track every disk read triggered by `flushDraftCaches()` to prove zero synchronous MainActor disk I/O.
        let diskReadThreads = OSAllocatedUnfairLock(initialState: [Bool]())
        model.onBootDraftsDiskReadForTests = { isMain in
            diskReadThreads.withLock { $0.append(isMain) }
        }

        // Early edit followed by `flushDraftCaches()` before async boot load completes MUST NOT read disk on MainActor,
        // and MUST persist merged `{A, B, C}` on the serial `CacheWrites` queue once drained.
        model.setDraft("early-c", for: keyC)
        model.setComposerContexts([ctxC], for: keyC)
        model.setComposerComments([cmtC], for: keyC)
        model.flushDraftCaches()
        // Synchronously on MainActor right after `flushDraftCaches()`, boot drafts have NOT been read inline.
        #expect(!model.bootDraftsLoaded)

        await CacheWrites.drain()
        let recorded = diskReadThreads.withLock { $0 }
        #expect(recorded.count == 1)
        #expect(recorded == [false])

        // Disk is already durable right after `CacheWrites.drain()` (even before MainActor hydration runs).
        let savedDrafts = AppModel.savedDrafts(in: dir)
        #expect(savedDrafts[keyA] == "saved-a")
        #expect(savedDrafts[keyB] == "saved-b")
        #expect(savedDrafts[keyC] == "early-c")
        let savedContexts = AppModel.savedContexts(in: dir)
        #expect(savedContexts[keyA] == [ctxA])
        #expect(savedContexts[keyC] == [ctxC])
        let savedComments = AppModel.savedComments(in: dir)
        #expect(savedComments[keyB] == [cmtB])
        #expect(savedComments[keyC] == [cmtC])

        // Wait for the trailing MainActor hydration and verify late stale callbacks are harmless no-ops.
        for _ in 0..<100 where !model.bootDraftsLoaded {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(model.bootDraftsLoaded)
        #expect(model.drafts[keyA] == "saved-a")
        #expect(model.drafts[keyB] == "saved-b")
        #expect(model.drafts[keyC] == "early-c")
        model.applyLoadedComposerDrafts(
            drafts: [keyA: "stale-a", keyC: "stale-c"],
            contexts: [:],
            comments: [:]
        )
        #expect(model.drafts[keyC] == "early-c")
    }

    @Test func earlyComposerFlushOrderingWithConcurrentBootLoadAndLaterEditIsDeterministic() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("boot-draft-order-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let keyA = SessionKey(group: "g1", machineID: "m1", sessionID: "a")
        let keyC = SessionKey(group: "g1", machineID: "m1", sessionID: "c")

        let seeder = AppModel(stateFolder: dir)
        seeder.setDraft("saved-a", for: keyA)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        // Hold `CacheWrites` closed so boot load, early flush v1, and later edit v2 race deterministically.
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 5) }
        defer { gate.signal() }

        let model = AppModel(stateFolder: dir, deferBootDraftsLoad: true)
        model.loadComposerDraftsAsync()
        model.setDraft("v1", for: keyC)
        model.flushDraftCaches()
        // A newer edit arrives on MainActor before the queued early flush executes on `CacheWrites`.
        model.setDraft("v2", for: keyC)
        gate.signal()

        await CacheWrites.drain()
        for _ in 0..<100 where !model.bootDraftsLoaded {
            try await Task.sleep(for: .milliseconds(10))
        }
        model.flushDraftCaches()
        await CacheWrites.drain()

        // Newer edit `v2` MUST win in memory and on disk, while untouched `saved-a` is preserved.
        #expect(model.drafts[keyA] == "saved-a")
        #expect(model.drafts[keyC] == "v2")
        let persisted = AppModel.savedDrafts(in: dir)
        #expect(persisted[keyA] == "saved-a")
        #expect(persisted[keyC] == "v2")
    }

    @Test func tailSliceHydrationKeepsLiveFoldAuthoritativeWithoutReintroducingFoldedWork() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-live-fold-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "large-chat-live-fold")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        // Build an 80-item cache where `70...78` are assistant work steps inside the tail slice (`51...80`).
        let cachedItems: [Item] = (1...80).map { seq in
            if (70...78).contains(seq) {
                return Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .thinking,
                            text: "work-\(seq) \(body)", toolUseID: nil, toolName: nil,
                            toolInput: nil, isError: nil, image: nil)
            }
            return makeItem(seq, text: "msg-\(seq) \(body)", role: seq % 2 == 0 ? "assistant" : "user")
        }
        ChatCache.save(key, items: cachedItems, hasMore: false, history: "h1", covered: 80, in: dir)
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        // Open ChatStore: asynchronously warms tail `51...80` while full `1...80` decode runs asynchronously.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.contains(where: { $0.seq == 72 && $0.kind == .thinking }))

        // While full-history decode is in flight, a live fold arrives replacing `70...78`: `dropFolded` removes
        // `70...78` from `items` and `itemRevisions`, leaving their seqs absent from `existingSeqs`.
        var liveFold = Item(id: "70#0", seq: 70, ts: nil, role: "assistant", kind: .fold, text: nil,
                            toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        liveFold.fold = Fold(items: 9, tools: 0, thoughts: 9, until: nil, throughSeq: 78, throughID: "78#0")
        let liveReply = makeItem(81, text: "final-answer")
        _ = store.apply([liveFold, liveReply], span: ItemSpan(history: "h1", from: 80, to: 81))
        #expect(store.items.contains(where: { $0.kind == .fold && $0.seq == 70 }))
        #expect(!store.items.contains(where: { (70...78).contains($0.seq) && $0.kind != .fold }))

        // Wait for background full-history decode to complete and flush the deferred save to disk.
        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        store.flushCache()
        await CacheWrites.drain()

        // 1) In memory: pre-tail items `1...50` are restored, live fold `70..78` stays authoritative, and ZERO
        //    folded-out cached work items (`70...78` non-fold) are reintroduced.
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 81)
        #expect(store.items.filter { $0.kind == .fold && $0.seq == 70 }.count == 1)
        let leakedInMemory = store.items.filter { (70...78).contains($0.seq) && $0.kind != .fold }
        #expect(leakedInMemory.isEmpty)
        #expect(!store.hasMore)

        // 2) On disk: the persisted snapshot does NOT contain duplicate folded-out work either.
        let persisted = try #require(ChatCache.load(key, in: dir))
        #expect(persisted.items.filter { $0.kind == .fold && $0.seq == 70 }.count == 1)
        let leakedOnDisk = persisted.items.filter { (70...78).contains($0.seq) && $0.kind != .fold }
        #expect(leakedOnDisk.isEmpty)
    }

    @Test func staleTailHistoryChangeReconcilesEvenAfterOpeningCachedFold() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-stale-tail-opened-fold-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "stale-tail-opened-fold")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "abcdefghij", count: 400)
        // 1) Seed an 80-item `h1` cache with a fold at `60#0` inside the tail slice (`51...80`) and capture `.tail.json`.
        var foldInOldTail = Item(id: "60#0", seq: 60, ts: nil, role: "assistant", kind: .fold, text: nil,
                                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        foldInOldTail.fold = Fold(items: 3, tools: 0, thoughts: 3, until: nil, throughSeq: 62, throughID: "62#0")
        let oldHistoryItems: [Item] = (1...80).compactMap { seq in
            if seq == 60 { return foldInOldTail }
            if seq == 61 || seq == 62 { return nil }
            return makeItem(seq, text: "h1-\(seq) \(body)")
        }
        ChatCache.save(key, items: oldHistoryItems, hasMore: false, history: "h1", covered: 80, in: dir)
        let tailURL = try #require(ChatCache.tailURL(key, in: dir))
        let staleTailBytes = try Data(contentsOf: tailURL)

        // 2) Full `.json` advances to a new history `h2` (`1...5`), then restore stale `h1` `.tail.json`.
        let newHistoryItems = (1...5).map { makeItem($0, text: "h2-\($0)") }
        ChatCache.save(key, items: newHistoryItems, hasMore: false, history: "h2", covered: 5, in: dir)
        try staleTailBytes.write(to: tailURL, options: .atomic)
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        // 3) Open ChatStore on stale `h1` tail and open the cached fold BEFORE full-history decode completes.
        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        let unfoldedWork = (60...62).map { seq in
            Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .thinking,
                 text: "old-step-\(seq)", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        store.unfold(foldInOldTail, into: unfoldedWork)

        // 4) Full decode completes: must still replace with `h2`, clear stale opened-fold state, and repair `.tail.json`.
        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        store.flushCache()
        await CacheWrites.drain()

        #expect(store.history == "h2")
        #expect(store.items.map(\.seq) == [1, 2, 3, 4, 5])
        #expect(store.items.map(\.text) == ["h2-1", "h2-2", "h2-3", "h2-4", "h2-5"])
        #expect(store.covered == 5)
        #expect(!store.hasMore)
        #expect(!FileManager.default.fileExists(atPath: tailURL.path))

        // Confirm stale `opened["60#0"]` from `h1` was cleared so a fold at `60#0` in `h2` is not suppressed.
        var freshFold = Item(id: "60#0", seq: 60, ts: nil, role: "assistant", kind: .fold, text: nil,
                             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        freshFold.fold = Fold(items: 2, tools: 0, thoughts: 2, until: nil, throughSeq: 61, throughID: "61#0")
        _ = store.apply([freshFold], span: ItemSpan(history: "h2", from: 5, to: 61))
        #expect(store.items.contains(where: { $0.id == "60#0" && $0.kind == .fold }))
    }
}
