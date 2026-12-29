import Foundation
import PersonaWire

/// Shared queue engine primitives used across iOS and watchOS outbox implementations:
/// crash-restart recovery (`sending` -> `waiting` / `unconfirmed`), non-reentrant flush locking,
/// serialized debounced persistence, failure exponential backoff, earliest-deadline timers,
/// bounded per-group queues, and confirmation receipt tracking.
nonisolated enum OutboxQueueEngine {

    // MARK: - Crash-restart recovery

    /// How an item that was `.sending` when the process ended is restored on the next launch.
    nonisolated enum RecoveryPolicy: Equatable, Sendable {
        /// Idempotent writes (for example, requests carrying a stable client op ID) return to `.waiting`
        /// so the queue can resend them safely once connectivity returns.
        case retryWaiting
        /// Non-idempotent or ambiguous writes: if the network attempt never began (`attempted == false`),
        /// the item stays retryable (`.waiting`); once an attempt began (`attempted == true`), it restores
        /// as `.unconfirmed` so the user or a server read settles it without blind duplicate delivery.
        case unconfirmedIfAttempted
    }

    /// The restored state for an item that was in flight across an app crash or termination.
    nonisolated enum RecoveredState: Equatable, Sendable {
        case waiting
        case unconfirmed
    }

    /// Maps an interrupted `.sending` item to its restored state under `policy`.
    nonisolated static func recoverSending(attempted: Bool, policy: RecoveryPolicy) -> RecoveredState {
        switch policy {
        case .retryWaiting:
            return .waiting
        case .unconfirmedIfAttempted:
            return attempted ? .unconfirmed : .waiting
        }
    }

    // MARK: - Exponential backoff tracker

    /// Per-key failure counter and retry-deadline tracker backed by `PersonaWire.ExponentialBackoff`.
    nonisolated struct BackoffTracker<Key: Hashable & Sendable>: Equatable, Sendable {
        let backoff: ExponentialBackoff
        private var failuresByKey: [Key: Int] = [:]
        private var retryAtByKey: [Key: Date] = [:]

        init(base: TimeInterval, cap: TimeInterval, factor: Double = 2, jitter: Double = 0) {
            backoff = ExponentialBackoff(base: base, cap: cap, factor: factor, jitter: jitter)
        }

        /// Delay for the 1-based `failureCount` (`1` -> `base`, `2` -> `base * factor`, ... capped at `cap`).
        func delay(forFailureCount failureCount: Int, randomUnit: Double? = nil) -> TimeInterval {
            backoff.delay(forAttempt: max(failureCount - 1, 0), randomUnit: randomUnit)
        }

        /// Records a failure for `key` at `now` and schedules its next retry deadline.
        @discardableResult
        mutating func recordFailure(for key: Key, at now: Date, randomUnit: Double? = nil) -> (failures: Int, delay: TimeInterval, retryAt: Date) {
            let count = (failuresByKey[key] ?? 0) + 1
            failuresByKey[key] = count
            let wait = delay(forFailureCount: count, randomUnit: randomUnit)
            let next = now.addingTimeInterval(wait)
            retryAtByKey[key] = next
            return (count, wait, next)
        }

        func failures(for key: Key) -> Int { failuresByKey[key] ?? 0 }
        func hasFailed(_ key: Key) -> Bool { failures(for: key) > 0 }
        func retryAt(for key: Key) -> Date? { retryAtByKey[key] }
        func isDue(_ key: Key, at now: Date) -> Bool { (retryAtByKey[key] ?? .distantPast) <= now }

        /// Earliest scheduled retry strictly after `now`, or `nil` when none is pending in the future.
        func nextRetry(after now: Date) -> Date? {
            retryAtByKey.values.filter { $0 > now }.min()
        }

        var retryDates: Dictionary<Key, Date>.Values { retryAtByKey.values }
        var trackedKeys: Set<Key> { Set(failuresByKey.keys).union(retryAtByKey.keys) }

        /// Clears the scheduled retry time while preserving the failure count (for example, once a retry starts).
        mutating func clearRetry(for key: Key) {
            retryAtByKey[key] = nil
        }

        /// Clears both failure count and scheduled retry deadline for `key`.
        mutating func forget(_ key: Key) {
            failuresByKey[key] = nil
            retryAtByKey[key] = nil
        }

        /// Drops all tracked failure counts and retry deadlines (for example, on reconnect).
        mutating func resetAll() {
            failuresByKey.removeAll()
            retryAtByKey.removeAll()
        }

        /// Removes entries whose keys are no longer in `validKeys`.
        mutating func prune(keeping validKeys: Set<Key>) {
            for key in trackedKeys where !validKeys.contains(key) {
                forget(key)
            }
        }
    }

    // MARK: - Connected wait-window stall evaluator

    /// Tracks how long an item may keep returning `.waiting` while its link is connected before giving up.
    /// Waiting while disconnected never exhausts the window.
    nonisolated struct WaitWindow: Equatable, Sendable {
        let connectedLimit: TimeInterval

        nonisolated struct Evaluation: Equatable, Sendable {
            var gaveUp: Bool
            var since: Date?
        }

        init(connectedLimit: TimeInterval) {
            self.connectedLimit = max(0, connectedLimit)
        }

        func evaluate(waiting: Bool, since: Date?, now: Date, linkUp: Bool) -> Evaluation {
            guard waiting, linkUp else { return Evaluation(gaveUp: false, since: nil) }
            let start = since ?? now
            if now.timeIntervalSince(start) >= connectedLimit {
                return Evaluation(gaveUp: true, since: nil)
            }
            return Evaluation(gaveUp: false, since: start)
        }
    }

    // MARK: - Non-reentrant flush lock & coalesced retry coordinator

    /// Prevents concurrent flushes per key (group or item), drains idle waiters when all in-flight
    /// sends complete, and coalesces scheduled retry tasks per key with optional exponential backoff.
    @MainActor
    final class FlushGate<Key: Hashable & Sendable> {
        private(set) var active: Set<Key> = []
        private(set) var retryTasks: [Key: Task<Void, Never>] = [:]
        private var idleWaiters: [@MainActor () -> Void] = []
        private var backoff: BackoffTracker<Key>

        init(backoffBase: TimeInterval = 10, backoffCap: TimeInterval = 60, backoffFactor: Double = 2, backoffJitter: Double = 0) {
            backoff = BackoffTracker(base: backoffBase, cap: backoffCap, factor: backoffFactor, jitter: backoffJitter)
        }

        var isIdle: Bool { active.isEmpty }
        func isBusy(_ key: Key) -> Bool { active.contains(key) }

        /// Enters the non-reentrant lock for `key`. Returns `false` if `key` is already active.
        @discardableResult
        func tryEnter(_ key: Key) -> Bool {
            active.insert(key).inserted
        }

        /// Releases the lock for `key`, runs optional `afterRemoval` before checking idleness,
        /// and drains queued `whenIdle` callbacks once no keys remain active.
        func leave(_ key: Key, afterRemoval: (() -> Void)? = nil) {
            active.remove(key)
            afterRemoval?()
            guard active.isEmpty, !idleWaiters.isEmpty else { return }
            let waiters = idleWaiters
            idleWaiters = []
            for run in waiters { run() }
        }

        /// Runs `work` exclusively for `key`. Returns `nil` without starting a task if `key` is already busy.
        @discardableResult
        func runExclusive(_ key: Key, _ work: @escaping @MainActor () async -> Void) -> Task<Void, Never>? {
            guard tryEnter(key) else { return nil }
            return Task { [weak self] in
                defer { self?.leave(key) }
                await work()
            }
        }

        /// Executes `action` immediately if nothing is active, or once the last active key leaves.
        func whenIdle(_ action: @escaping @MainActor () -> Void) {
            if active.isEmpty {
                action()
            } else {
                idleWaiters.append(action)
            }
        }

        /// Schedules at most one pending retry for `key` after `delay`. Subsequent calls while one is armed are coalesced.
        func scheduleRetry(for key: Key, delay: Duration, action: @escaping @MainActor () -> Void) {
            guard retryTasks[key] == nil else { return }
            retryTasks[key] = Task { [weak self] in
                try? await Task.sleep(for: delay)
                guard let self else { return }
                self.retryTasks[key] = nil
                if !Task.isCancelled { action() }
            }
        }

        /// Records a failure for `key`, computes its exponential backoff delay, and schedules a coalesced retry.
        @discardableResult
        func scheduleBackoffRetry(for key: Key, at now: Date = .now, randomUnit: Double? = nil,
                                  action: @escaping @MainActor () -> Void) -> TimeInterval {
            let result = backoff.recordFailure(for: key, at: now, randomUnit: randomUnit)
            scheduleRetry(for: key, delay: .seconds(result.delay), action: action)
            return result.delay
        }

        func failureCount(for key: Key) -> Int { backoff.failures(for: key) }

        func resetBackoff(for key: Key) {
            backoff.forget(key)
        }

        func cancelRetry(for key: Key) {
            retryTasks.removeValue(forKey: key)?.cancel()
        }

        func cancelAllRetries() {
            let tasks = retryTasks.values
            retryTasks.removeAll()
            for task in tasks { task.cancel() }
        }

        /// Groups waiting `items` by `group`, keeping only groups that are `ready` and not `busy`, with each batch stably sorted.
        nonisolated static func batches<Item, Group: Hashable>(
            _ items: [Item],
            group: (Item) -> Group,
            ready: (Group) -> Bool,
            busy: Set<Group>,
            sort: (Item, Item) -> Bool
        ) -> [Group: [Item]] {
            var out: [Group: [Item]] = [:]
            for item in items {
                let g = group(item)
                guard !busy.contains(g), ready(g) else { continue }
                out[g, default: []].append(item)
            }
            return out.mapValues { $0.sorted(by: sort) }
        }
    }

    // MARK: - Serial async task runner

    /// Executes asynchronous MainActor work strictly in FIFO submission order.
    /// A throwing operation reports its error to its caller without poisoning later operations in the chain.
    @MainActor
    final class SerialRunner {
        private var tail: Task<Void, Never>?

        /// Chains subsequent operations after an external task (for example, a pending directory cleanup).
        func seed(after predecessor: Task<Void, Never>?) {
            tail = predecessor
        }

        /// Runs `operation` after all previously queued operations finish and returns its result.
        func enqueue<T: Sendable>(_ operation: @escaping @MainActor () async throws -> T) async throws -> T {
            let previous = tail
            let next = Task<T, Error> {
                await previous?.value
                return try await operation()
            }
            tail = Task { _ = try? await next.value }
            return try await next.value
        }

        /// Queues a fire-and-forget async operation after all previously queued operations finish.
        @discardableResult
        func enqueue(_ operation: @escaping @MainActor () async -> Void) -> Task<Void, Never> {
            let previous = tail
            let next = Task {
                await previous?.value
                guard !Task.isCancelled else { return }
                await operation()
            }
            tail = next
            return next
        }

        /// Cancels the latest queued task in the chain.
        func cancel() {
            tail?.cancel()
            tail = nil
        }
    }

    // MARK: - Serialized debounced persistence

    /// Debounces bursts of synchronous state-cache writes and supports immediate urgent flushes (`CacheWrites.hurry()`).
    @MainActor
    final class DebouncedWriter {
        private let debouncer: Debouncer

        init(delay: Duration = .milliseconds(300)) {
            debouncer = Debouncer(delay)
        }

        func schedule(_ work: @escaping @MainActor () -> Void) {
            debouncer.run(work)
        }

        func flush() {
            flushNow(hurry: false)
        }

        func flushNow(hurry: Bool = false) {
            debouncer.flush()
            if hurry { CacheWrites.hurry() }
        }

        func cancel() {
            debouncer.cancel()
        }
    }

    /// Coalesces bursts of async persistence (such as composer drafts) with monotonic revision tracking.
    @MainActor
    final class AsyncDebouncer {
        private let delay: Duration
        private(set) var revision = 0
        private var timer: Task<Void, Never>?

        init(delay: Duration = .seconds(1)) {
            self.delay = delay
        }

        /// Bumps `revision` and schedules `work` after `delay` (or immediately when `immediately` is true).
        func schedule(immediately: Bool = false, _ work: @escaping @MainActor () async -> Void) {
            revision += 1
            timer?.cancel()
            let delay = self.delay
            timer = Task { [weak self] in
                if !immediately {
                    do { try await Task.sleep(for: delay) } catch { return }
                }
                guard !Task.isCancelled, self != nil else { return }
                await work()
            }
        }

        /// Cancels any pending timer, optionally bumping `revision` to invalidate in-flight rollback comparisons.
        func cancel(bumpRevision: Bool = true) {
            if bumpRevision { revision += 1 }
            timer?.cancel()
            timer = nil
        }
    }

    /// Off-main actor that loads and saves a `StateCache` snapshot with monotonic revision protection,
    /// guaranteeing an older encode never overwrites a newer snapshot on disk.
    actor RevisionFile<Value: Codable & Sendable> {
        private let stateName: String
        private let folder: URL?
        private var written = 0

        init(stateName: String, folder: URL? = nil) {
            self.stateName = stateName
            self.folder = folder
        }

        func load(default fallback: Value) -> Value {
            StateCache.load(stateName, as: Value.self, in: folder) ?? fallback
        }

        /// Writes `value` only if `revision` is strictly greater than the last written revision.
        func save(_ value: Value, revision: Int) {
            guard revision > written else { return }
            written = revision
            StateCache.saveNow(stateName, value, in: folder)
        }
    }

    /// Gates numbered saves until initial disk restoration finishes so startup mutations cannot clobber persisted rows.
    @MainActor
    final class RevisionSaver {
        private(set) var loaded = false
        private(set) var revision = 0
        private(set) var lastSave: Task<Void, Never>?

        func markLoaded() {
            loaded = true
        }

        @discardableResult
        func save(_ write: (_ revision: Int) -> Task<Void, Never>) -> Task<Void, Never>? {
            guard loaded else { return nil }
            revision += 1
            let task = write(revision)
            lastSave = task
            return task
        }
    }

    // MARK: - Earliest-deadline wake timer

    /// Single-task wake timer that fires at the earliest upcoming `Date` and avoids churn when the target date is unchanged.
    @MainActor
    final class WakeTimer {
        private var task: Task<Void, Never>?
        private(set) var scheduledFor: Date?

        func arm(until due: Date?, now: Date, action: @escaping @MainActor () -> Void) {
            guard due != scheduledFor else { return }
            task?.cancel()
            scheduledFor = due
            guard let due else {
                task = nil
                return
            }
            let wait = max(0, due.timeIntervalSince(now))
            task = Task { [weak self] in
                try? await Task.sleep(for: .seconds(wait))
                guard !Task.isCancelled, let self else { return }
                self.scheduledFor = nil
                self.task = nil
                action()
            }
        }

        func cancel() {
            task?.cancel()
            task = nil
            scheduledFor = nil
        }
    }

    // MARK: - Bounded per-group FIFO queue

    /// Per-group FIFO buffer with ID deduplication, optional per-group capacity bound, and optional TTL expiry on drain.
    nonisolated struct BoundedQueue<Group: Hashable & Sendable, ID: Hashable & Sendable, Payload> {
        private struct Entry {
            var id: ID
            var payload: Payload
            var enqueuedAt: Date
        }

        let limitPerGroup: Int?
        let ttl: TimeInterval?
        private var buckets: [Group: [Entry]] = [:]

        init(limitPerGroup: Int? = nil, ttl: TimeInterval? = nil) {
            self.limitPerGroup = limitPerGroup
            self.ttl = ttl
        }

        /// Enqueues `payload` at the tail of `group`, replacing any older entry with the same `id`
        /// and evicting the oldest entries if `limitPerGroup` is exceeded.
        mutating func enqueue(_ payload: Payload, id: ID, group: Group, at now: Date) {
            var list = buckets[group, default: []].filter { $0.id != id }
            list.append(Entry(id: id, payload: payload, enqueuedAt: now))
            if let limit = limitPerGroup, list.count > limit {
                list.removeFirst(list.count - limit)
            }
            buckets[group] = list
        }

        /// Removes and returns `group`'s entries in FIFO order, dropping entries that have reached `ttl`.
        mutating func drain(group: Group, at now: Date) -> [Payload] {
            guard let list = buckets.removeValue(forKey: group) else { return [] }
            guard let ttl else { return list.map(\.payload) }
            return list.compactMap { now.timeIntervalSince($0.enqueuedAt) < ttl ? $0.payload : nil }
        }

        /// Removes queued entries for `groups`, or all groups when `groups` is `nil`.
        mutating func forget(groups: Set<Group>?) {
            guard let groups else {
                buckets.removeAll()
                return
            }
            for group in groups { buckets[group] = nil }
        }

        func count(group: Group) -> Int {
            buckets[group]?.count ?? 0
        }
    }

    // MARK: - Two-phase confirmation receipt tracker

    /// Shared lifecycle and deadline policy for two-phase confirmation receipts:
    /// monotonic send tokens (preventing stale answers from matching newer sends),
    /// unconfirmed retry window (`confirmWithin`), maximum retention (`keepFor`),
    /// and post-confirmation settling window (`settleFor`).
    nonisolated struct ReceiptPolicy: Equatable, Sendable {
        let confirmWithin: TimeInterval
        let keepFor: TimeInterval
        let settleFor: TimeInterval

        func isExpired(createdAt: Date, recordedAt: Date?, at now: Date) -> Bool {
            if let recordedAt { return now.timeIntervalSince(recordedAt) > settleFor }
            return now.timeIntervalSince(createdAt) > keepFor
        }

        func isDue<Route: Equatable>(
            route: Route,
            retryRoute: Route,
            sentAt: Date,
            answered: Bool,
            recordedAt: Date?,
            createdAt: Date,
            at now: Date
        ) -> Bool {
            recordedAt == nil && route == retryRoute && !answered
                && now.timeIntervalSince(sentAt) >= confirmWithin
                && !isExpired(createdAt: createdAt, recordedAt: nil, at: now)
        }

        func nextDueDate<Route: Equatable>(
            route: Route,
            retryRoute: Route,
            sentAt: Date,
            answered: Bool,
            recordedAt: Date?,
            createdAt: Date,
            at now: Date
        ) -> Date? {
            guard recordedAt == nil, route == retryRoute, !answered,
                  !isExpired(createdAt: createdAt, recordedAt: nil, at: now) else { return nil }
            return sentAt.addingTimeInterval(confirmWithin)
        }

        func isUnanswered(answered: Bool, recordedAt: Date?, createdAt: Date, at now: Date) -> Bool {
            recordedAt == nil && !answered && !isExpired(createdAt: createdAt, recordedAt: nil, at: now)
        }
    }

    /// Monotonic token generator for send receipts so late replies from an earlier pairing or retry
    /// can never settle a newer entry under the same key.
    nonisolated struct TokenCounter: Equatable, Sendable {
        private var current: UInt64 = 0

        mutating func next() -> UInt64 {
            current &+= 1
            return current
        }
    }
}
