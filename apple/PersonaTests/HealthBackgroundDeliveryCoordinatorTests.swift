#if os(iOS)
import Foundation
import HealthKit
import Testing
@testable import Persona

/// Verifies `HealthBackgroundDeliveryCoordinator` reference counting and highest-frequency
/// precedence (`.immediate` > `.hourly` > `.daily` > `.weekly`) across overlapping observers.
struct HealthBackgroundDeliveryCoordinatorTests {
    private enum Call: Equatable, Sendable {
        case enable(identifier: String, frequency: Int)
        case disable(identifier: String)
    }

    private actor FakeBackend: HealthBackgroundDeliveryCoordinator.Backend {
        private(set) var calls: [Call] = []
        var refuseTypes: Set<String> = []

        func setRefused(_ types: Set<String>) {
            refuseTypes = types
        }

        func enableBackgroundDelivery(for type: HKObjectType, frequency: HKUpdateFrequency) async -> (Bool, Error?) {
            calls.append(.enable(identifier: type.identifier, frequency: frequency.rawValue))
            if refuseTypes.contains(type.identifier) {
                return (false, NSError(domain: "HealthTest", code: 1))
            }
            return (true, nil)
        }

        func disableBackgroundDelivery(for type: HKObjectType) async -> (Bool, Error?) {
            calls.append(.disable(identifier: type.identifier))
            return (true, nil)
        }
    }

    @Test func overlappingSubscribersKeepHighestFrequencyAndDisableOnlyAtZero() async throws {
        let stepCount = try #require(HKQuantityType.quantityType(forIdentifier: .stepCount))
        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })

        // Summary observer subscribes at .hourly.
        let summaryOK = await coordinator.subscribe(
            subscriberID: HealthSummaryObserver.subscriberID,
            type: stepCount,
            frequency: .hourly
        )
        #expect(summaryOK)
        #expect(await coordinator.effectiveFrequency(for: stepCount) == .hourly)
        #expect(await coordinator.subscriberCount(for: stepCount) == 1)

        // Sample watcher subscribes to the same type at .immediate: upgrades frequency.
        let watcherOK = await coordinator.subscribe(
            subscriberID: HealthSampleWatcher.subscriberID(for: "step_count"),
            type: stepCount,
            frequency: .immediate
        )
        #expect(watcherOK)
        #expect(await coordinator.effectiveFrequency(for: stepCount) == .immediate)
        #expect(await coordinator.subscriberCount(for: stepCount) == 2)

        // Stopping sample watcher lowers back to .hourly and MUST NOT call disableBackgroundDelivery.
        await coordinator.unsubscribe(
            subscriberID: HealthSampleWatcher.subscriberID(for: "step_count"),
            type: stepCount
        )
        #expect(await coordinator.effectiveFrequency(for: stepCount) == .hourly)
        #expect(await coordinator.subscriberCount(for: stepCount) == 1)
        let callsBeforeLastUnsubscribe = await backend.calls
        #expect(!callsBeforeLastUnsubscribe.contains(.disable(identifier: stepCount.identifier)))

        // Stopping the final subscriber drops refcount to zero and disables background delivery.
        await coordinator.unsubscribe(
            subscriberID: HealthSummaryObserver.subscriberID,
            type: stepCount
        )
        #expect(await coordinator.effectiveFrequency(for: stepCount) == nil)
        #expect(await coordinator.subscriberCount(for: stepCount) == 0)
        #expect(await backend.calls == [
            .enable(identifier: stepCount.identifier, frequency: HKUpdateFrequency.hourly.rawValue),
            .enable(identifier: stepCount.identifier, frequency: HKUpdateFrequency.immediate.rawValue),
            .enable(identifier: stepCount.identifier, frequency: HKUpdateFrequency.hourly.rawValue),
            .disable(identifier: stepCount.identifier),
        ])
    }

    @Test func lowerFrequencySubscriberDoesNotDowngradeOrReEnable() async throws {
        let stepCount = try #require(HKQuantityType.quantityType(forIdentifier: .stepCount))
        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })

        await coordinator.subscribe(subscriberID: "watcher", type: stepCount, frequency: .immediate)
        await coordinator.subscribe(subscriberID: "summary", type: stepCount, frequency: .hourly)
        await coordinator.subscribe(subscriberID: "daily", type: stepCount, frequency: .daily)
        await coordinator.subscribe(subscriberID: "weekly", type: stepCount, frequency: .weekly)

        #expect(await coordinator.effectiveFrequency(for: stepCount) == .immediate)
        #expect(await coordinator.subscriberCount(for: stepCount) == 4)
        #expect(await backend.calls == [
            .enable(identifier: stepCount.identifier, frequency: HKUpdateFrequency.immediate.rawValue),
        ])

        // Unsubscribing lower-frequency subscribers changes nothing at the HealthKit layer.
        await coordinator.unsubscribe(subscriberID: "weekly", type: stepCount)
        await coordinator.unsubscribe(subscriberID: "daily", type: stepCount)
        #expect(await backend.calls.count == 1)
    }

    @Test func independentTypesAndUnsubscribeAllAreIsolated() async throws {
        let stepCount = try #require(HKQuantityType.quantityType(forIdentifier: .stepCount))
        let sleep = try #require(HKCategoryType.categoryType(forIdentifier: .sleepAnalysis))
        let workout = HKObjectType.workoutType()
        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })

        await coordinator.subscribe(subscriberID: "summary", type: stepCount, frequency: .hourly)
        await coordinator.subscribe(subscriberID: "summary", type: sleep, frequency: .hourly)
        await coordinator.subscribe(subscriberID: "workout", type: workout, frequency: .immediate)

        await coordinator.unsubscribeAll(subscriberID: "summary")
        #expect(await coordinator.subscriberCount(for: stepCount) == 0)
        #expect(await coordinator.subscriberCount(for: sleep) == 0)
        #expect(await coordinator.subscriberCount(for: workout) == 1)
        #expect(await coordinator.effectiveFrequency(for: workout) == .immediate)
        let calls = await backend.calls
        #expect(calls.contains(.disable(identifier: stepCount.identifier)))
        #expect(calls.contains(.disable(identifier: sleep.identifier)))
        #expect(!calls.contains(.disable(identifier: workout.identifier)))
    }

    @Test func disabledBuildFlagNeverCallsBackendAndRefusalIsTracked() async throws {
        let energy = try #require(HKQuantityType.quantityType(forIdentifier: .activeEnergyBurned))
        let quietBackend = FakeBackend()
        let disabledCoordinator = HealthBackgroundDeliveryCoordinator(backend: quietBackend, deliversInBackground: { false })

        let ok = await disabledCoordinator.subscribe(subscriberID: "summary", type: energy, frequency: .hourly)
        #expect(ok)
        #expect(await quietBackend.calls.isEmpty)
        await disabledCoordinator.unsubscribe(subscriberID: "summary", type: energy)
        #expect(await quietBackend.calls.isEmpty)

        let refusingBackend = FakeBackend()
        await refusingBackend.setRefused([energy.identifier])
        let refusingCoordinator = HealthBackgroundDeliveryCoordinator(backend: refusingBackend, deliversInBackground: { true })
        let refused = await refusingCoordinator.subscribe(subscriberID: "summary", type: energy, frequency: .hourly)
        #expect(!refused)
        #expect(await refusingCoordinator.isRefused(for: energy))

        // Recovery succeeds once HealthKit stops refusing.
        await refusingBackend.setRefused([])
        let recovered = await refusingCoordinator.subscribe(subscriberID: "summary", type: energy, frequency: .hourly)
        #expect(recovered)
        #expect(!(await refusingCoordinator.isRefused(for: energy)))
    }
}
#endif
