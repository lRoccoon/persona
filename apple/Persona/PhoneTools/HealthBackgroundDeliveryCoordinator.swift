#if os(iOS)
import Foundation
import HealthKit
import os

/// Coordinates HealthKit `enableBackgroundDelivery` / `disableBackgroundDelivery` calls across
/// `HealthSummaryObserver`, `HealthSampleWatcher`, and `WorkoutReports`.
///
/// HealthKit stores background delivery configuration globally per `HKObjectType`. This actor
/// maintains per-type subscriber reference counts and always applies the highest requested
/// `HKUpdateFrequency` (`.immediate` > `.hourly` > `.daily` > `.weekly`), only calling
/// `disableBackgroundDelivery` when the last subscriber for a type unsubscribes.
actor HealthBackgroundDeliveryCoordinator {
    static let shared = HealthBackgroundDeliveryCoordinator()

    private nonisolated static let log = Logger(subsystem: "persona", category: "health-bg-delivery")

    /// Testable bridge around `HKHealthStore` background delivery APIs.
    nonisolated protocol Backend: Sendable {
        func enableBackgroundDelivery(for type: HKObjectType, frequency: HKUpdateFrequency) async -> (Bool, Error?)
        func disableBackgroundDelivery(for type: HKObjectType) async -> (Bool, Error?)
    }

    private final class HealthKitBackend: Backend, @unchecked Sendable {
        private let store = HKHealthStore()

        func enableBackgroundDelivery(for type: HKObjectType, frequency: HKUpdateFrequency) async -> (Bool, Error?) {
            await withCheckedContinuation { continuation in
                store.enableBackgroundDelivery(for: type, frequency: frequency) { ok, error in
                    continuation.resume(returning: (ok, error))
                }
            }
        }

        func disableBackgroundDelivery(for type: HKObjectType) async -> (Bool, Error?) {
            await withCheckedContinuation { continuation in
                store.disableBackgroundDelivery(for: type) { ok, error in
                    continuation.resume(returning: (ok, error))
                }
            }
        }
    }

    private struct TypeEntry {
        let type: HKObjectType
        var subscribers: [String: HKUpdateFrequency] = [:]
    }

    private let backend: any Backend
    private let deliversInBackground: @Sendable () -> Bool
    private var entries: [String: TypeEntry] = [:]
    private var appliedFrequency: [String: HKUpdateFrequency] = [:]
    private var refusedTypes: Set<String> = []
    private var reconciling: Set<String> = []
    private var reconciliationWaiters: [String: [CheckedContinuation<Bool, Never>]] = [:]

    init(
        backend: any Backend = HealthKitBackend(),
        deliversInBackground: @escaping @Sendable () -> Bool = { WorkoutReports.deliversInBackground }
    ) {
        self.backend = backend
        self.deliversInBackground = deliversInBackground
    }

    /// Frequency precedence: `.immediate` > `.hourly` > `.daily` > `.weekly`.
    nonisolated static func rank(of frequency: HKUpdateFrequency) -> Int {
        switch frequency {
        case .immediate: 4
        case .hourly: 3
        case .daily: 2
        case .weekly: 1
        @unknown default: 0
        }
    }

    nonisolated static func highestFrequency<C: Collection>(in frequencies: C) -> HKUpdateFrequency?
        where C.Element == HKUpdateFrequency {
        frequencies.max { rank(of: $0) < rank(of: $1) }
    }

    /// Adds or updates a subscriber for `type` at `frequency`.
    /// Calls `enableBackgroundDelivery` only when the effective highest frequency changes.
    /// Returns `false` only when HealthKit explicitly refused background delivery for `type`.
    @discardableResult
    func subscribe(subscriberID: String, type: HKObjectType, frequency: HKUpdateFrequency) async -> Bool {
        let key = type.identifier
        var entry = entries[key] ?? TypeEntry(type: type)
        entry.subscribers[subscriberID] = frequency
        entries[key] = entry
        return await reconcile(key: key, fallbackType: type)
    }

    /// Removes `subscriberID` from `type`.
    /// Lowers the frequency if another subscriber remains, or calls `disableBackgroundDelivery`
    /// only when the reference count for `type` reaches zero.
    func unsubscribe(subscriberID: String, type: HKObjectType) async {
        let key = type.identifier
        guard var entry = entries[key] else { return }
        entry.subscribers.removeValue(forKey: subscriberID)
        if entry.subscribers.isEmpty {
            entries.removeValue(forKey: key)
        } else {
            entries[key] = entry
        }
        _ = await reconcile(key: key, fallbackType: type)
    }

    /// Removes every subscription owned by `subscriberID`.
    func unsubscribeAll(subscriberID: String) async {
        let matchingTypes = entries.values
            .filter { $0.subscribers[subscriberID] != nil }
            .map(\.type)
        for type in matchingTypes {
            await unsubscribe(subscriberID: subscriberID, type: type)
        }
    }

    func effectiveFrequency(for type: HKObjectType) -> HKUpdateFrequency? {
        guard let entry = entries[type.identifier] else { return nil }
        return Self.highestFrequency(in: entry.subscribers.values)
    }

    func subscriberCount(for type: HKObjectType) -> Int {
        entries[type.identifier]?.subscribers.count ?? 0
    }

    func isRefused(for type: HKObjectType) -> Bool {
        refusedTypes.contains(type.identifier)
    }

    /// Serializes backend calls per `HKObjectType` identifier so concurrent actor re-entrancy
    /// always converges to the latest subscriber map.
    private func reconcile(key: String, fallbackType: HKObjectType) async -> Bool {
        if reconciling.contains(key) {
            return await withCheckedContinuation { continuation in
                reconciliationWaiters[key, default: []].append(continuation)
            }
        }
        reconciling.insert(key)
        var lastResult = true
        while true {
            let desired = entries[key].flatMap { Self.highestFrequency(in: $0.subscribers.values) }
            let targetType = entries[key]?.type ?? fallbackType
            let current = appliedFrequency[key]

            if let desired {
                guard deliversInBackground() else {
                    lastResult = true
                    break
                }
                if current == desired && !refusedTypes.contains(key) {
                    lastResult = true
                    break
                }
                let (ok, error) = await backend.enableBackgroundDelivery(for: targetType, frequency: desired)
                if ok {
                    appliedFrequency[key] = desired
                    refusedTypes.remove(key)
                    lastResult = true
                } else {
                    Self.log.error("health background delivery refused for \(key, privacy: .public): \(error?.localizedDescription ?? "no reason", privacy: .public)")
                    refusedTypes.insert(key)
                    lastResult = false
                }
                // If subscribers changed while awaiting HealthKit, loop once more to converge.
                let updatedDesired = entries[key].flatMap { Self.highestFrequency(in: $0.subscribers.values) }
                if updatedDesired == desired {
                    break
                }
            } else {
                refusedTypes.remove(key)
                guard current != nil else {
                    lastResult = true
                    break
                }
                let (ok, error) = await backend.disableBackgroundDelivery(for: targetType)
                appliedFrequency.removeValue(forKey: key)
                if !ok, let error {
                    Self.log.error("health disableBackgroundDelivery failed for \(key, privacy: .public): \(error.localizedDescription, privacy: .public)")
                }
                lastResult = true
                if entries[key] == nil {
                    break
                }
            }
        }
        reconciling.remove(key)
        let waiters = reconciliationWaiters.removeValue(forKey: key) ?? []
        for waiter in waiters {
            waiter.resume(returning: lastResult)
        }
        return lastResult
    }
}
#endif
