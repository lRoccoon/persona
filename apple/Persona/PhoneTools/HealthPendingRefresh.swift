#if os(iOS)
import BackgroundTasks
import Foundation
import os

/// Persisted marker recording HealthKit wakes that arrived while the iPhone was locked
/// (`isProtectedDataAvailable == false`). Survives process suspension and termination so a
/// subsequent `BGAppRefreshTask`, unlock notification, unlocked observer wake, or foreground
/// return can complete the deferred refresh.
nonisolated struct HealthPendingRefreshState: Codable, Equatable, Sendable {
    var pendingSummaryRefresh: Bool = false
    var pendingSampleTypes: Set<String> = []
    var markedAt: Date? = nil

    var hasPendingWork: Bool {
        pendingSummaryRefresh || !pendingSampleTypes.isEmpty
    }
}

/// Actor-isolated persistence for `Application Support/health-snapshot/pending-refresh.json`.
actor HealthPendingRefreshStore {
    static let shared = HealthPendingRefreshStore()

    let directory: URL
    private let fileURL: URL
    private let files = FileManager.default
    private var cached: HealthPendingRefreshState?

    init(directory: URL = URL.applicationSupportDirectory.appending(path: "health-snapshot", directoryHint: .isDirectory)) {
        self.directory = directory
        self.fileURL = directory.appending(path: "pending-refresh.json")
    }

    func load() -> HealthPendingRefreshState {
        if let cached { return cached }
        guard let data = files.contents(atPath: fileURL.path) else {
            return HealthPendingRefreshState()
        }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let decoded = (try? decoder.decode(HealthPendingRefreshState.self, from: data)) ?? HealthPendingRefreshState()
        cached = decoded
        return decoded
    }

    @discardableResult
    func markPending(
        summary: Bool = false,
        sampleTypes: [String] = [],
        now: Date = Date()
    ) -> HealthPendingRefreshState {
        var state = load()
        if summary { state.pendingSummaryRefresh = true }
        for name in sampleTypes where !name.isEmpty {
            state.pendingSampleTypes.insert(name)
        }
        if state.hasPendingWork && state.markedAt == nil {
            state.markedAt = now
        }
        write(state)
        return state
    }

    @discardableResult
    func clear(summary: Bool = false, sampleTypes: [String] = []) -> HealthPendingRefreshState {
        var state = load()
        if summary { state.pendingSummaryRefresh = false }
        for name in sampleTypes {
            state.pendingSampleTypes.remove(name)
        }
        if !state.hasPendingWork {
            state.markedAt = nil
        }
        write(state)
        return state
    }

    func clearAll() {
        cached = HealthPendingRefreshState()
        try? files.removeItem(at: fileURL)
    }

    @discardableResult
    private func write(_ state: HealthPendingRefreshState) -> Bool {
        if !state.hasPendingWork {
            cached = state
            try? files.removeItem(at: fileURL)
            return true
        }
        do {
            if !files.fileExists(atPath: directory.path) {
                try files.createDirectory(at: directory, withIntermediateDirectories: true)
                try files.setAttributes([.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                                        ofItemAtPath: directory.path)
            }
            try excludeFromBackup(at: directory)
            let encoder = JSONEncoder()
            encoder.dateEncodingStrategy = .iso8601
            let data = try encoder.encode(state)
            try data.write(to: fileURL, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            cached = state
            try excludeFromBackup(at: fileURL)
            return true
        } catch {
            cached = state
            return false
        }
    }

    private func excludeFromBackup(at url: URL) throws {
        var url = url
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try url.setResourceValues(values)
    }
}

/// Manages `BGAppRefreshTask` registration, scheduling, and unlocked compensation for deferred
/// HealthKit snapshot refreshes (`com.nwverse.persona.health-snapshot-refresh`).
enum HealthBackgroundRefreshTask {
    /// Declared in `BGTaskSchedulerPermittedIdentifiers` only for `health_background_delivery: true` builds.
    nonisolated static let identifier = "com.nwverse.persona.health-snapshot-refresh"
    /// Earliest delay before iOS schedules the deferred refresh task.
    nonisolated static let delay: TimeInterval = 15 * 60

    private nonisolated static let log = Logger(subsystem: "persona", category: "health-bg-refresh")
    private static var registered = false

    /// Registers the `BGAppRefreshTask` handler once during `application(_:didFinishLaunchingWithOptions:)`.
    /// Only invoked in builds with `PersonaHealthBackgroundDelivery == YES` so default builds never register
    /// an undeclared task identifier.
    static func register() {
        guard WorkoutReports.deliversInBackground, !registered else { return }
        registered = true
        _ = BGTaskScheduler.shared.register(forTaskWithIdentifier: identifier, using: .main) { @Sendable task in
            nonisolated(unsafe) let task = task
            MainActor.assumeIsolated { run(task) }
        }
    }

    /// Submits (or replaces) a `BGAppRefreshTaskRequest` for `identifier`.
    /// Fails quietly where background tasks are unavailable (for example, in the simulator).
    nonisolated static func schedule(
        now: Date = Date(),
        deliversInBackground: () -> Bool = { WorkoutReports.deliversInBackground },
        submitter: (BGAppRefreshTaskRequest) throws -> Void = { try BGTaskScheduler.shared.submit($0) }
    ) {
        guard deliversInBackground() else { return }
        let request = BGAppRefreshTaskRequest(identifier: identifier)
        request.earliestBeginDate = now.addingTimeInterval(delay)
        do {
            try submitter(request)
        } catch {
            log.debug("health refresh BGAppRefreshTask submit skipped: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Persists a locked-screen HealthKit wake and schedules `BGAppRefreshTask` compensation.
    @discardableResult
    static func markLockedWake(
        summary: Bool = false,
        sampleTypes: [String] = [],
        store: HealthPendingRefreshStore = .shared,
        now: Date = Date(),
        deliversInBackground: () -> Bool = { WorkoutReports.deliversInBackground },
        submitter: (BGAppRefreshTaskRequest) throws -> Void = { try BGTaskScheduler.shared.submit($0) }
    ) async -> HealthPendingRefreshState {
        let updated = await store.markPending(summary: summary, sampleTypes: sampleTypes, now: now)
        if updated.hasPendingWork {
            schedule(now: now, deliversInBackground: deliversInBackground, submitter: submitter)
        }
        return updated
    }

    /// Completes any persisted pending HealthKit refreshes once protected data is available.
    /// Returns `true` when no pending work remains.
    @discardableResult
    static func drainPendingIfUnlocked(
        store: HealthPendingRefreshStore = .shared,
        isDataAvailable: @escaping @Sendable () -> Bool = HealthDataLock.isProtectedDataAvailable,
        isEligible: @MainActor () -> Bool = { HealthBackgroundEligibility.shared.isEligibleForActiveScope },
        ensureEligibilityLoaded: @MainActor () async -> Void = {
            await HealthBackgroundEligibility.shared.loadFromDisk()
        },
        refreshSummary: @MainActor () async -> Bool = {
            await HealthTool.refreshSnapshot(allowPrompt: false) != nil
        },
        syncOfflineCache: @MainActor () async -> Void = {
            await HealthOfflineCacheSync.syncCurrentSnapshot()
        },
        catchUpSample: @MainActor (String) async -> Bool = { name in
            await HealthSampleWatcher.shared.catchUp(name)
        },
        now: Date = Date(),
        deliversInBackground: () -> Bool = { WorkoutReports.deliversInBackground },
        submitter: (BGAppRefreshTaskRequest) throws -> Void = { try BGTaskScheduler.shared.submit($0) }
    ) async -> Bool {
        let pending = await store.load()
        guard pending.hasPendingWork else { return true }
        if !isEligible() {
            await ensureEligibilityLoaded()
        }
        guard isEligible() else {
            await store.clearAll()
            return true
        }
        guard isDataAvailable() else {
            schedule(now: now, deliversInBackground: deliversInBackground, submitter: submitter)
            return false
        }

        if pending.pendingSummaryRefresh {
            guard !Task.isCancelled else {
                schedule(now: now, deliversInBackground: deliversInBackground, submitter: submitter)
                return false
            }
            if await refreshSummary() {
                await store.clear(summary: true)
                await syncOfflineCache()
            }
        }

        if !pending.pendingSampleTypes.isEmpty {
            var completed: [String] = []
            for name in pending.pendingSampleTypes.sorted() {
                guard !Task.isCancelled, isDataAvailable() else { break }
                if await catchUpSample(name) {
                    completed.append(name)
                }
            }
            if !completed.isEmpty {
                await store.clear(sampleTypes: completed)
            }
        }

        let remaining = await store.load()
        if remaining.hasPendingWork {
            schedule(now: now, deliversInBackground: deliversInBackground, submitter: submitter)
            return false
        }
        return true
    }

    private static func run(_ task: BGTask) {
        let work = Task {
            await HealthBackgroundEligibility.shared.loadFromDisk()
            return await drainPendingIfUnlocked()
        }
        let completion = Completion(task)
        task.expirationHandler = { @Sendable in
            work.cancel()
            schedule()
            completion.complete(success: false)
        }
        Task {
            let drained = await work.value
            let finished = !work.isCancelled && drained
            if !finished { schedule() }
            completion.complete(success: finished)
        }
    }

    /// Completes a background task once, whether from work completion or the expiration handler.
    private nonisolated final class Completion: Sendable {
        nonisolated(unsafe) private let task: BGTask
        private let done = OSAllocatedUnfairLock(initialState: false)

        init(_ task: BGTask) { self.task = task }

        func complete(success: Bool) {
            let first = done.withLock { (done: inout Bool) -> Bool in
                defer { done = true }
                return !done
            }
            guard first else { return }
            task.setTaskCompleted(success: success)
        }
    }
}
#endif
