#if os(iOS)
import Foundation
import HealthKit
import os

/// Lightweight background observer that keeps the locked-phone health summary snapshot warm
/// independently of `phone_health_watch` (`HealthSampleWatcher.watched`).
///
/// Registers only three high-signal representative HealthKit sample types (`stepCount`,
/// `sleepAnalysis`, `activeEnergyBurned`) at `.hourly` frequency through
/// `HealthBackgroundDeliveryCoordinator`, avoiding a 12-observer wake storm while ensuring
/// snapshots refresh in the background after activity or sleep.
@MainActor
final class HealthSummaryObserver {
    static let shared = HealthSummaryObserver()

    nonisolated static let subscriberID = "health-summary-observer"
    private nonisolated static let log = Logger(subsystem: "persona", category: "health-summary-observer")

    /// The three representative types monitored to trigger throttled summary refreshes.
    nonisolated static var observedTypes: [HKSampleType] {
        var types: [HKSampleType] = []
        if let steps = HKQuantityType.quantityType(forIdentifier: .stepCount) { types.append(steps) }
        if let sleep = HKCategoryType.categoryType(forIdentifier: .sleepAnalysis) { types.append(sleep) }
        if let energy = HKQuantityType.quantityType(forIdentifier: .activeEnergyBurned) { types.append(energy) }
        return types
    }

    private let health = HKHealthStore()
    private let deliveryCoordinator: HealthBackgroundDeliveryCoordinator
    private let pendingStore: HealthPendingRefreshStore
    private let isEligible: () -> Bool
    private let isHealthDataAvailable: () -> Bool
    private let healthAccessStatus: () -> PhoneAuthStatus
    private let deliversInBackground: () -> Bool
    private let isDataAvailable: @Sendable () -> Bool
    private let refreshSummary: @MainActor () async -> Bool
    private let syncOfflineCache: @MainActor () async -> Void
    private let drainPending: @MainActor () async -> Void
    private let scheduleBackgroundRefresh: @Sendable () -> Void
    private let registersObservers: Bool

    private var observers: [String: (type: HKSampleType, query: HKObserverQuery)] = [:]
    private(set) var activeTypeIdentifiers: Set<String> = []
    private(set) var backgroundRefused = false
    private var observationGeneration = 0
    private var deliveryTask: Task<Void, Never>?

    var isObserving: Bool { !activeTypeIdentifiers.isEmpty }

    /// Awaits any in-flight serialized subscription mutations sent to `HealthBackgroundDeliveryCoordinator`.
    func flushDeliveryChanges() async {
        await deliveryTask?.value
    }

    init(
        deliveryCoordinator: HealthBackgroundDeliveryCoordinator = .shared,
        pendingStore: HealthPendingRefreshStore = .shared,
        isEligible: @escaping () -> Bool = { HealthBackgroundEligibility.shared.isEligibleForActiveScope },
        isHealthDataAvailable: @escaping () -> Bool = { HKHealthStore.isHealthDataAvailable() },
        healthAccessStatus: @escaping () -> PhoneAuthStatus = { HealthAccess.cachedStatus() },
        deliversInBackground: @escaping () -> Bool = { WorkoutReports.deliversInBackground },
        isDataAvailable: @escaping @Sendable () -> Bool = HealthDataLock.isProtectedDataAvailable,
        refreshSummary: @escaping @MainActor () async -> Bool = {
            await HealthTool.refreshSnapshot(allowPrompt: false) != nil
        },
        syncOfflineCache: @escaping @MainActor () async -> Void = {
            await HealthOfflineCacheSync.syncCurrentSnapshot()
        },
        drainPending: @escaping @MainActor () async -> Void = {
            _ = await HealthBackgroundRefreshTask.drainPendingIfUnlocked()
        },
        scheduleBackgroundRefresh: @escaping @Sendable () -> Void = {
            HealthBackgroundRefreshTask.schedule()
        },
        registersObservers: Bool = true
    ) {
        self.deliveryCoordinator = deliveryCoordinator
        self.pendingStore = pendingStore
        self.isEligible = isEligible
        self.isHealthDataAvailable = isHealthDataAvailable
        self.healthAccessStatus = healthAccessStatus
        self.deliversInBackground = deliversInBackground
        self.isDataAvailable = isDataAvailable
        self.refreshSummary = refreshSummary
        self.syncOfflineCache = syncOfflineCache
        self.drainPending = drainPending
        self.scheduleBackgroundRefresh = scheduleBackgroundRefresh
        self.registersObservers = registersObservers
    }

    /// Reconciles active observers with durable Health background eligibility, HealthKit
    /// availability, cached authorization, and the build's background-delivery flag.
    func sync() {
        let shouldObserve = isEligible()
            && isHealthDataAvailable()
            && healthAccessStatus() == .granted
            && deliversInBackground()
        guard shouldObserve else {
            stop()
            return
        }
        start()
    }

    func start() {
        var typesToSubscribe: [HKSampleType] = []
        for type in Self.observedTypes {
            let key = type.identifier
            guard !activeTypeIdentifiers.contains(key) else { continue }
            activeTypeIdentifiers.insert(key)
            typesToSubscribe.append(type)
            if registersObservers {
                let query = HKObserverQuery(sampleType: type, predicate: nil) { @Sendable [weak self] _, completion, failure in
                    let done = HealthSummaryWakeDone(completion)
                    if let failure {
                        Self.log.error("health summary observer failed for \(key, privacy: .public): \(failure.localizedDescription, privacy: .public)")
                    }
                    Task { @MainActor in
                        defer { done.call() }
                        await self?.handleObserverWake(typeIdentifier: key)
                    }
                }
                observers[key] = (type: type, query: query)
                health.execute(query)
            }
        }
        guard !typesToSubscribe.isEmpty else { return }
        let generation = observationGeneration
        let coordinator = deliveryCoordinator
        let previous = deliveryTask
        deliveryTask = Task { [weak self] in
            await previous?.value
            var refused = false
            for type in typesToSubscribe {
                let ok = await coordinator.subscribe(subscriberID: Self.subscriberID, type: type, frequency: .hourly)
                if !ok { refused = true }
            }
            guard let self, self.observationGeneration == generation, self.isObserving else { return }
            if refused { self.backgroundRefused = true }
        }
    }

    func stop() {
        guard !activeTypeIdentifiers.isEmpty || !observers.isEmpty else { return }
        observationGeneration &+= 1
        let stopped = observers
        observers.removeAll()
        activeTypeIdentifiers.removeAll()
        backgroundRefused = false
        for (_, entry) in stopped {
            health.stop(entry.query)
        }
        let coordinator = deliveryCoordinator
        let previous = deliveryTask
        deliveryTask = Task {
            await previous?.value
            await coordinator.unsubscribeAll(subscriberID: Self.subscriberID)
        }
    }

    /// Handles one HealthKit wake. When the device is locked (or locks mid-refresh), persists
    /// the pending summary marker and schedules `BGAppRefreshTask` compensation before returning
    /// so HealthKit's completion handler runs promptly.
    func handleObserverWake(typeIdentifier: String, now: Date = Date()) async {
        guard isEligible() else { return }
        guard isDataAvailable() else {
            await pendingStore.markPending(summary: true, now: now)
            scheduleBackgroundRefresh()
            return
        }
        let refreshed = await refreshSummary()
        if refreshed {
            await pendingStore.clear(summary: true)
            await syncOfflineCache()
        } else if !isDataAvailable() {
            await pendingStore.markPending(summary: true, now: now)
            scheduleBackgroundRefresh()
            return
        }
        await drainPending()
    }
}

private nonisolated final class HealthSummaryWakeDone: @unchecked Sendable {
    private let completion: () -> Void
    init(_ completion: @escaping () -> Void) { self.completion = completion }
    func call() { completion() }
}
#endif
