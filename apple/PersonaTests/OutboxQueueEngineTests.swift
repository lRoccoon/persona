import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Unit tests for the shared `OutboxQueueEngine` primitives: crash-restart recovery,
/// non-reentrant flush locks, coalesced retries with exponential backoff, serialized
/// debounced persistence, wake timers, bounded FIFO queues, and receipt deadlines.
@MainActor
struct OutboxQueueEngineTests {
    private let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    // MARK: - Crash-restart recovery

    @Test func crashRecoveryMapsSendingToWaitingOrUnconfirmedByPolicy() {
        #expect(OutboxQueueEngine.recoverSending(attempted: false, policy: .retryWaiting) == .waiting)
        #expect(OutboxQueueEngine.recoverSending(attempted: true, policy: .retryWaiting) == .waiting)
        #expect(OutboxQueueEngine.recoverSending(attempted: false, policy: .unconfirmedIfAttempted) == .waiting)
        #expect(OutboxQueueEngine.recoverSending(attempted: true, policy: .unconfirmedIfAttempted) == .unconfirmed)
    }

    // MARK: - Failure backoff tracker

    @Test func backoffTrackerDoublesUpToCapAndResetsCleanly() {
        var tracker = OutboxQueueEngine.BackoffTracker<String>(base: 2, cap: 10, factor: 2, jitter: 0)
        #expect(tracker.isDue("a", at: t0))
        #expect(tracker.failures(for: "a") == 0)

        let first = tracker.recordFailure(for: "a", at: t0)
        #expect(first.failures == 1 && first.retryAt == t0.addingTimeInterval(2))
        #expect(!tracker.isDue("a", at: t0.addingTimeInterval(1.9)))
        #expect(tracker.isDue("a", at: t0.addingTimeInterval(2)))

        let second = tracker.recordFailure(for: "a", at: t0.addingTimeInterval(2))
        #expect(second.failures == 2 && second.retryAt == t0.addingTimeInterval(6))

        let third = tracker.recordFailure(for: "a", at: t0.addingTimeInterval(6))
        #expect(third.failures == 3 && third.retryAt == t0.addingTimeInterval(14))

        let fourth = tracker.recordFailure(for: "a", at: t0.addingTimeInterval(14))
        #expect(fourth.failures == 4 && fourth.retryAt == t0.addingTimeInterval(24), "capped at 10s")

        #expect(tracker.nextRetry(after: t0.addingTimeInterval(14)) == t0.addingTimeInterval(24))
        tracker.clearRetry(for: "a")
        #expect(tracker.retryAt(for: "a") == nil && tracker.failures(for: "a") == 4, "clearRetry preserves failure count")

        tracker.recordFailure(for: "b", at: t0)
        tracker.prune(keeping: ["b"])
        #expect(tracker.failures(for: "a") == 0 && tracker.failures(for: "b") == 1)

        tracker.resetAll()
        #expect(tracker.trackedKeys.isEmpty)
    }

    // MARK: - Wait window

    @Test func waitWindowGivesUpOnlyOnConnectedLinkAtLimit() {
        let window = OutboxQueueEngine.WaitWindow(connectedLimit: 60)
        let started = window.evaluate(waiting: true, since: nil, now: t0, linkUp: true)
        #expect(started == .init(gaveUp: false, since: t0))
        #expect(window.evaluate(waiting: true, since: t0, now: t0.addingTimeInterval(59), linkUp: true)
                == .init(gaveUp: false, since: t0))
        #expect(window.evaluate(waiting: true, since: t0, now: t0.addingTimeInterval(60), linkUp: true)
                == .init(gaveUp: true, since: nil))
        #expect(window.evaluate(waiting: true, since: t0, now: t0.addingTimeInterval(3600), linkUp: false)
                == .init(gaveUp: false, since: nil))
        #expect(window.evaluate(waiting: false, since: t0, now: t0.addingTimeInterval(10), linkUp: true)
                == .init(gaveUp: false, since: nil))
    }

    // MARK: - Non-reentrant flush lock & coalesced retry

    @Test func flushGateBlocksReentryPerKeyAndDrainsIdleWaiters() async {
        let gate = OutboxQueueEngine.FlushGate<String>()
        var started = 0
        var idleCalled = 0
        var releaseFirst: CheckedContinuation<Void, Never>?

        let first = gate.runExclusive("g1") {
            started += 1
            await withCheckedContinuation { releaseFirst = $0 }
        }
        #expect(first != nil && gate.isBusy("g1") && !gate.isIdle)

        // Same key re-entry is rejected while active.
        let duplicate = gate.runExclusive("g1") { started += 10 }
        #expect(duplicate == nil)

        // Different key proceeds independently.
        var otherRan = false
        let second = gate.runExclusive("g2") { otherRan = true }
        await second?.value
        #expect(otherRan)

        gate.whenIdle { idleCalled += 1 }
        #expect(idleCalled == 0, "g1 is still active")

        while releaseFirst == nil { await Task.yield() }
        releaseFirst?.resume()
        await first?.value
        #expect(started == 1 && gate.isIdle && idleCalled == 1)

        // When already idle, whenIdle fires immediately.
        gate.whenIdle { idleCalled += 1 }
        #expect(idleCalled == 2)

        // Leaving with an afterRemoval callback that enters a follow-up key defers whenIdle until the follow-up leaves.
        #expect(gate.tryEnter("a"))
        var followUpIdle = 0
        gate.whenIdle { followUpIdle += 1 }
        gate.leave("a") {
            #expect(!gate.isBusy("a"))
            #expect(gate.tryEnter("b"))
        }
        #expect(followUpIdle == 0 && gate.isBusy("b"))
        gate.leave("b")
        #expect(followUpIdle == 1 && gate.isIdle)
    }

    @Test func flushGateCoalescesRetriesAndAppliesBackoff() async throws {
        let gate = OutboxQueueEngine.FlushGate<String>(backoffBase: 0.03, backoffCap: 0.12, backoffFactor: 2)
        var fires = 0
        gate.scheduleRetry(for: "g1", delay: .milliseconds(30)) { fires += 1 }
        gate.scheduleRetry(for: "g1", delay: .milliseconds(30)) { fires += 10 }
        #expect(gate.retryTasks.count == 1)
        for _ in 0..<80 where fires == 0 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(fires == 1 && gate.retryTasks.isEmpty)

        // Backoff progression and reset.
        var backoffFires = 0
        let d1 = gate.scheduleBackoffRetry(for: "g2", at: t0) { backoffFires += 1 }
        #expect(d1 == 0.03 && gate.failureCount(for: "g2") == 1)
        for _ in 0..<80 where backoffFires == 0 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(backoffFires == 1)
        let d2 = gate.scheduleBackoffRetry(for: "g2", at: t0) { backoffFires += 1 }
        #expect(d2 == 0.06 && gate.failureCount(for: "g2") == 2)
        gate.cancelAllRetries()
        gate.resetBackoff(for: "g2")
        #expect(gate.failureCount(for: "g2") == 0 && gate.retryTasks.isEmpty)
    }

    @Test func flushGateBatchesFilterReadyAndBusyGroupsStably() {
        let items = [("g2", 2), ("g1", 3), ("g1", 1), ("g3", 0)]
        let result = OutboxQueueEngine.FlushGate<String>.batches(
            items,
            group: \.0,
            ready: { $0 != "g3" },
            busy: ["g2"],
            sort: { $0.1 < $1.1 }
        )
        #expect(Array(result.keys) == ["g1"])
        #expect(result["g1"]?.map(\.1) == [1, 3])
    }

    // MARK: - Serial async runner

    @Test func serialRunnerPreservesFIFOOrderAndIsolatesErrors() async throws {
        struct Boom: Error {}
        let runner = OutboxQueueEngine.SerialRunner()
        var order: [String] = []
        var releaseFirst: CheckedContinuation<Void, Never>?

        let first = Task {
            try await runner.enqueue {
                order.append("first-start")
                await withCheckedContinuation { releaseFirst = $0 }
                order.append("first-end")
            }
        }
        let failing = Task {
            do {
                try await runner.enqueue {
                    order.append("fail")
                    throw Boom()
                }
            } catch is Boom {
                order.append("caught")
            }
        }
        let third = Task {
            try await runner.enqueue {
                order.append("third")
            }
        }

        while releaseFirst == nil { await Task.yield() }
        #expect(order == ["first-start"])
        releaseFirst?.resume()

        try await first.value
        try await failing.value
        try await third.value
        #expect(order == ["first-start", "first-end", "fail", "caught", "third"])
    }

    // MARK: - Debounced & revisioned persistence

    @Test func debouncedWriterCoalescesAndFlushesUrgently() async throws {
        let writer = OutboxQueueEngine.DebouncedWriter(delay: .milliseconds(40))
        var writes: [Int] = []
        writer.schedule { writes.append(1) }
        writer.schedule { writes.append(2) }
        writer.schedule { writes.append(3) }
        #expect(writes.isEmpty)
        for _ in 0..<40 where writes.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        #expect(writes == [3])

        writer.schedule { writes.append(4) }
        writer.flushNow(hurry: true)
        #expect(writes == [3, 4])
    }

    @Test func asyncDebouncerCoalescesAndRespectsCancellation() async throws {
        let debouncer = OutboxQueueEngine.AsyncDebouncer(delay: .milliseconds(40))
        var runs: [Int] = []
        debouncer.schedule { runs.append(1) }
        debouncer.schedule { runs.append(2) }
        let rev = debouncer.revision
        #expect(rev == 2)
        for _ in 0..<40 where runs.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        #expect(runs == [2])

        debouncer.schedule { runs.append(3) }
        debouncer.cancel()
        #expect(debouncer.revision == 4)
        try await Task.sleep(for: .milliseconds(70))
        #expect(runs == [2])

        debouncer.schedule(immediately: true) { runs.append(4) }
        for _ in 0..<40 where runs.count < 2 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(runs == [2, 4])
    }

    @Test func revisionFileIgnoresStaleRevisionsAndRevisionSaverGatesOnLoad() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "outbox-engine-rev-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = OutboxQueueEngine.RevisionFile<[String]>(stateName: "engine-test", folder: folder)
        #expect(await file.load(default: []) == [])

        await file.save(["newer"], revision: 2)
        await file.save(["stale"], revision: 1)
        #expect(await file.load(default: []) == ["newer"])

        let saver = OutboxQueueEngine.RevisionSaver()
        #expect(saver.save { rev in Task { await file.save(["ignored-\(rev)"], revision: rev) } } == nil)
        saver.markLoaded()
        let task = saver.save { rev in Task { await file.save(["saved-\(rev)"], revision: rev + 2) } }
        await task?.value
        #expect(saver.revision == 1)
        #expect(await file.load(default: []) == ["saved-1"])
    }

    // MARK: - Wake timer

    @Test func wakeTimerFiresOnceAndSkipsDuplicateTarget() async throws {
        let timer = OutboxQueueEngine.WakeTimer()
        var fires = 0
        let now = Date()
        let due = now.addingTimeInterval(0.03)
        timer.arm(until: due, now: now) { fires += 1 }
        timer.arm(until: due, now: now) { fires += 10 } // same due date: keeps existing timer
        #expect(timer.scheduledFor == due)
        for _ in 0..<40 where fires == 0 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(fires == 1 && timer.scheduledFor == nil)

        let later = Date().addingTimeInterval(0.05)
        timer.arm(until: later, now: Date()) { fires += 100 }
        timer.cancel()
        #expect(timer.scheduledFor == nil)
        try await Task.sleep(for: .milliseconds(80))
        #expect(fires == 1)
    }

    // MARK: - Bounded per-group queue

    @Test func boundedQueueDeduplicatesEvictsOldestAndDropsExpiredOnDrain() {
        var queue = OutboxQueueEngine.BoundedQueue<String, String, Int>(limitPerGroup: 3, ttl: 60)
        queue.enqueue(1, id: "a", group: "g1", at: t0)
        queue.enqueue(2, id: "b", group: "g1", at: t0.addingTimeInterval(10))
        queue.enqueue(3, id: "c", group: "g1", at: t0.addingTimeInterval(20))
        queue.enqueue(4, id: "d", group: "g1", at: t0.addingTimeInterval(30)) // evicts "a"
        queue.enqueue(20, id: "b", group: "g1", at: t0.addingTimeInterval(40)) // deduplicates "b" to tail
        queue.enqueue(99, id: "x", group: "g2", at: t0)

        #expect(queue.count(group: "g1") == 3 && queue.count(group: "g2") == 1)
        // At t0 + 85: "c" (age 65) expired, "d" (age 55) and "b" (age 45) remain in FIFO order.
        #expect(queue.drain(group: "g1", at: t0.addingTimeInterval(85)) == [4, 20])
        #expect(queue.count(group: "g1") == 0)

        queue.forget(groups: ["g2"])
        #expect(queue.count(group: "g2") == 0)
    }

    // MARK: - Receipt policy & token counter

    @Test func receiptPolicyEvaluatesConfirmationSettlingAndExpiryWindows() {
        let policy = OutboxQueueEngine.ReceiptPolicy(confirmWithin: 5, keepFor: 600, settleFor: 15)
        var tokens = OutboxQueueEngine.TokenCounter()
        #expect(tokens.next() == 1 && tokens.next() == 2)

        #expect(!policy.isDue(route: "socket", retryRoute: "socket", sentAt: t0, answered: false, recordedAt: nil, createdAt: t0, at: t0.addingTimeInterval(4)))
        #expect(policy.isDue(route: "socket", retryRoute: "socket", sentAt: t0, answered: false, recordedAt: nil, createdAt: t0, at: t0.addingTimeInterval(5)))
        #expect(!policy.isDue(route: "http", retryRoute: "socket", sentAt: t0, answered: false, recordedAt: nil, createdAt: t0, at: t0.addingTimeInterval(10)))
        #expect(policy.nextDueDate(route: "socket", retryRoute: "socket", sentAt: t0, answered: false, recordedAt: nil, createdAt: t0, at: t0) == t0.addingTimeInterval(5))
        #expect(policy.isUnanswered(answered: false, recordedAt: nil, createdAt: t0, at: t0.addingTimeInterval(10)))
        #expect(!policy.isUnanswered(answered: true, recordedAt: nil, createdAt: t0, at: t0.addingTimeInterval(10)))
        #expect(!policy.isExpired(createdAt: t0, recordedAt: t0.addingTimeInterval(1), at: t0.addingTimeInterval(15.9)))
        #expect(policy.isExpired(createdAt: t0, recordedAt: t0.addingTimeInterval(1), at: t0.addingTimeInterval(16.1)))
        #expect(policy.isExpired(createdAt: t0, recordedAt: nil, at: t0.addingTimeInterval(601)))
    }

    // MARK: - Migration regressions

    @Test func larkOutboxStoreUsesUnifiedCrashRecoveryForAttemptedAndUnattemptedRows() async throws {
        let root = URL.temporaryDirectory.appending(path: "lark-engine-recovery-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: LarkOutboxIdentity(group: "g", account: "acct"), feed: "f1", base: root)
        let unattempted = LarkOutgoing(text: "queued locally", state: .sending, attempted: false)
        let attempted = LarkOutgoing(text: "in flight", state: .sending, attempted: true)
        _ = try await store.save(LarkOutboxSnapshot(items: [unattempted, attempted]))

        let restored = try #require(try await store.load())
        #expect(restored.items.count == 2)
        if case .failed = restored.items[0].state {
            #expect(restored.items[0].canRetry)
        } else {
            Issue.record("Expected unattempted row to recover as retryable failure, got \(restored.items[0].state)")
        }
        #expect(restored.items[1].state == .unconfirmed)
    }

    @Test func larkChatOutboxSerializesDeliveriesAndKeepsDraftFlushIsolatedOnError() async throws {
        let root = URL.temporaryDirectory.appending(path: "lark-engine-serial-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let store = LarkOutboxStore(identity: LarkOutboxIdentity(group: "g", account: "acct"), feed: "f1", base: root)
        let outbox = LarkChatOutbox(store: store)
        try await outbox.prepare()

        let first = LarkOutgoing(text: "first")
        let second = LarkOutgoing(text: "second")
        try await outbox.enqueue([first, second])

        let hub = FakeHub()
        hub.on("GET", "/api/v1/lark/raw/accounts", json: #"{"activeId":"1","accounts":[{"id":"1","userId":"acct","signedIn":true}]}"#)
        var deliveredTexts: [String] = []
        hub.on("POST", "/api/v1/lark/conversations/f1/messages") { req in
            let body = try JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any]
            let text = body?["text"] as? String ?? ""
            deliveredTexts.append(text)
            if text == "first" {
                throw APIError(status: 400, message: "rejected", fields: [:])
            }
            return Data(#"{"message_id":"m2"}"#.utf8)
        }

        outbox.deliver(first.id, using: hub.client, feed: "f1") {}
        outbox.deliver(second.id, using: hub.client, feed: "f1") {}
        for _ in 0..<200 where outbox.items.contains(where: { $0.state == .sending }) {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(deliveredTexts == ["first", "second"])
        #expect(outbox.items[0].state == .failed("rejected"))
        #expect(outbox.items[1].state == .sent && outbox.items[1].messageID == "m2")
    }

    @Test func toolResultOutboxAndSeenOutboxPreserveEngineQueueAndReceiptContracts() throws {
        @MainActor final class FakeLink: ToolResultLink {
            var canSend = false
            var sentIDs: [String] = []
            func send(_ object: [String: Any]) {
                if let id = object["call_id"] as? String { sentIDs.append(id) }
            }
        }
        let toolOutbox = ToolResultOutbox()
        let link = FakeLink()
        toolOutbox.send(["call_id": "expired"], callID: "expired", group: "g1", on: link, now: t0)
        toolOutbox.send(["call_id": "dup"], callID: "dup", group: "g1", on: link, now: t0.addingTimeInterval(ToolResultOutbox.hubWait - 30))
        toolOutbox.send(["call_id": "dup"], callID: "dup", group: "g1", on: link, now: t0.addingTimeInterval(ToolResultOutbox.hubWait - 10))
        #expect(toolOutbox.count("g1") == 2)
        link.canSend = true
        toolOutbox.flush(group: "g1", on: link, now: t0.addingTimeInterval(ToolResultOutbox.hubWait + 1))
        #expect(link.sentIDs == ["dup"] && toolOutbox.count("g1") == 0)

        var seen = SeenOutbox()
        let key = SessionKey(machineID: "m", sessionID: "s1")
        let session = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"m","session_id":"s1","status":"done","state":"unread","seen_at":"1970-01-01T00:00:00Z","updated_at":"1970-01-01T00:01:40Z"}"#.utf8)
        )
        seen.mark(key, session, at: t0)
        let firstSent = seen.sent(key, .socket, at: t0)
        let firstToken = try #require(firstSent)
        seen.forget()
        seen.mark(key, session, at: t0)
        let secondSent = seen.sent(key, .socket, at: t0)
        let secondToken = try #require(secondSent)
        #expect(secondToken > firstToken)
        seen.answered(key, markID: firstToken)
        #expect(seen.due(at: t0.addingTimeInterval(SeenOutbox.confirmWithin)) == [key])
        seen.answered(key, markID: secondToken)
        #expect(seen.due(at: t0.addingTimeInterval(SeenOutbox.confirmWithin)).isEmpty)
    }
}
