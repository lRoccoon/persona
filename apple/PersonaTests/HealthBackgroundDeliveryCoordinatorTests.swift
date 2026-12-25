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
        private var pauseNextEnable = false
        private var enableStartedWaiters: [CheckedContinuation<Void, Never>] = []
        private var enableReleaseWaiters: [CheckedContinuation<Void, Never>] = []
        private var pausedEnable = false

        func setRefused(_ types: Set<String>) {
            refuseTypes = types
        }

        func armPauseNextEnable() {
            pauseNextEnable = true
            pausedEnable = false
        }

        func waitUntilEnablePaused() async {
            if pausedEnable { return }
            await withCheckedContinuation { enableStartedWaiters.append($0) }
        }

        func releasePausedEnable() {
            pauseNextEnable = false
            pausedEnable = false
            for waiter in enableReleaseWaiters { waiter.resume() }
            enableReleaseWaiters.removeAll()
        }

        func enableBackgroundDelivery(for type: HKObjectType, frequency: HKUpdateFrequency) async -> (Bool, Error?) {
            calls.append(.enable(identifier: type.identifier, frequency: frequency.rawValue))
            if pauseNextEnable {
                pauseNextEnable = false
                pausedEnable = true
                for waiter in enableStartedWaiters { waiter.resume() }
                enableStartedWaiters.removeAll()
                await withCheckedContinuation { enableReleaseWaiters.append($0) }
            }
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

    @Test @MainActor func summaryObserverSerializesRapidStartStopAndStopStartTransitions() async throws {
        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })
        let observer = HealthSummaryObserver(
            deliveryCoordinator: coordinator,
            isEligible: { true },
            isHealthDataAvailable: { true },
            healthAccessStatus: { .granted },
            deliversInBackground: { true },
            registersObservers: false
        )

        // Start while backend pauses & refuses the first enable, then immediately stop:
        // stale refusal must not stick and refcounts must converge to zero.
        let stepType = try #require(HKQuantityType.quantityType(forIdentifier: .stepCount))
        await backend.setRefused([stepType.identifier])
        await backend.armPauseNextEnable()

        observer.start()
        await backend.waitUntilEnablePaused()
        observer.stop()
        await backend.releasePausedEnable()
        await observer.flushDeliveryChanges()

        #expect(!observer.isObserving)
        #expect(!observer.backgroundRefused)
        for type in HealthSummaryObserver.observedTypes {
            #expect(await coordinator.subscriberCount(for: type) == 0)
            #expect(await coordinator.effectiveFrequency(for: type) == nil)
        }

        // Back-to-back start -> stop -> start must converge to active .hourly delivery without dropping registration.
        await backend.setRefused([])
        observer.start()
        observer.stop()
        observer.start()
        await observer.flushDeliveryChanges()

        #expect(observer.isObserving)
        for type in HealthSummaryObserver.observedTypes {
            #expect(await coordinator.subscriberCount(for: type) == 1)
            #expect(await coordinator.effectiveFrequency(for: type) == .hourly)
        }
    }

    @Test @MainActor func sampleWatcherSerializesRapidStartStopAndStopStartTransitions() async throws {
        nonisolated struct EmptySampleStore: HealthSampleStoring {
            func load(_ name: String) async -> HealthSampleSnapshot? { nil }
            @discardableResult func save(_ snapshot: HealthSampleSnapshot) async -> Bool { true }
            func remove(_ name: String) async {}
        }

        let suite = "HealthSampleWatcherOrderTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(["heart_rate"], forKey: "health.watchedTypes")

        let heartRate = try #require(HKQuantityType.quantityType(forIdentifier: .heartRate))
        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })
        var loaded = true
        let watcher = HealthSampleWatcher(
            store: EmptySampleStore(),
            defaults: defaults,
            registersObservers: false,
            isLoaded: { loaded },
            isHealthDataAvailable: { true },
            deliveryCoordinator: coordinator
        )

        // Rapid start -> stop while enable is paused and refused: must converge to 0 with no stale refusal.
        await backend.setRefused([heartRate.identifier])
        await backend.armPauseNextEnable()

        watcher.start()
        await backend.waitUntilEnablePaused()
        loaded = false
        watcher.start()
        await backend.releasePausedEnable()
        await watcher.flushDeliveryChanges()

        #expect(!watcher.isObserving)
        #expect(!watcher.backgroundRefused)
        #expect(await coordinator.subscriberCount(for: heartRate) == 0)

        // Rapid start -> stop -> start in one tick must leave the subscriber registered at .immediate.
        await backend.setRefused([])
        loaded = true
        watcher.start()
        loaded = false
        watcher.start()
        loaded = true
        watcher.start()
        await watcher.flushDeliveryChanges()

        #expect(watcher.isObserving)
        #expect(await coordinator.subscriberCount(for: heartRate) == 1)
        #expect(await coordinator.effectiveFrequency(for: heartRate) == .immediate)
    }

    @Test @MainActor func workoutReportsSerializesHubSwitchStopThenSubscribeInSingleTick() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "workout-order-\(UUID().uuidString)", directoryHint: .isDirectory)
        let modelDir = FileManager.default.temporaryDirectory
            .appending(path: "workout-order-model-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suite = "WorkoutOrderTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer {
            try? FileManager.default.removeItem(at: dir)
            try? FileManager.default.removeItem(at: modelDir)
            defaults.removePersistentDomain(forName: suite)
        }

        let hubA = PairedHub(
            id: "hub-a-id",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "tok-a"),
            group: "",
            hubID: "hub-a"
        )
        let hubB = PairedHub(
            id: "hub-b-id",
            config: ServerConfig(url: URL(string: "https://hub-b.invalid")!, token: "tok-b"),
            group: "g2",
            hubID: "hub-b"
        )
        let model = AppModel(
            stateFolder: modelDir,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [hubA, hubB])
        model.hubGroup = ""
        model.buildLinks()
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        model.link("g2")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))

        let backend = FakeBackend()
        let coordinator = HealthBackgroundDeliveryCoordinator(backend: backend, deliversInBackground: { true })
        let hooks = WorkoutReports.PlatformHooks(
            isHealthDataAvailable: { true },
            requestAuthorization: {},
            askForNewTypes: {},
            readWorkouts: { _, _ in ([], nil) },
            startObserver: { _ in true },
            stopObserver: {}
        )
        let reports = WorkoutReports(
            folder: dir,
            deliversInBackground: true,
            hooks: hooks,
            deliveryCoordinator: coordinator
        )

        await reports.setEnabled(true, model: model)
        model.hubGroup = "g2"
        await reports.setEnabled(true, model: model)
        await reports.flushDeliveryChanges()

        // Switch back to Hub A in one synchronous tick: syncObservation stops Hub B then starts Hub A.
        // Serialized deliveryTask ensures unsubscribe(Hub B) finishes before subscribe(Hub A).
        model.hubGroup = ""
        reports.syncObservation(for: model)
        await reports.flushDeliveryChanges()

        let workout = HKObjectType.workoutType()
        #expect(reports.observerActive)
        #expect(await coordinator.subscriberCount(for: workout) == 1)
        #expect(await coordinator.effectiveFrequency(for: workout) == .immediate)

        // Rapid stop while a refused subscribe is in flight must leave count 0 and backgroundRefused false.
        await backend.setRefused([workout.identifier])
        await backend.armPauseNextEnable()
        model.hubGroup = "g2"
        reports.syncObservation(for: model)
        await backend.waitUntilEnablePaused()
        reports.forgetAll()
        await backend.releasePausedEnable()
        await reports.flushDeliveryChanges()

        #expect(!reports.observerActive)
        #expect(!reports.backgroundRefused)
        #expect(await coordinator.subscriberCount(for: workout) == 0)
    }
}
#endif
