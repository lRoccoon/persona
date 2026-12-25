#if os(iOS)
import Foundation
import HealthKit
import PersonaWire
import Testing
@testable import Persona

/// Verifies that durable background Health eligibility survives background socket suspension
/// and cold launches while keeping `AppModel.loadsHealth` / `HubLink.currentFeatures` strict
/// (`SettingsRegistryTests.aDisconnectedHubCannotReuseItsLastGrant`).
@MainActor
struct HealthBackgroundEligibilityTests {
    private actor NoopDeliveryBackend: HealthBackgroundDeliveryCoordinator.Backend {
        func enableBackgroundDelivery(for type: HKObjectType, frequency: HKUpdateFrequency) async -> (Bool, Error?) {
            (true, nil)
        }
        func disableBackgroundDelivery(for type: HKObjectType) async -> (Bool, Error?) {
            (true, nil)
        }
    }

    private nonisolated struct FakeSampleStore: HealthSampleStoring {
        func load(_ name: String) async -> HealthSampleSnapshot? { nil }
        @discardableResult func save(_ snapshot: HealthSampleSnapshot) async -> Bool { true }
        func remove(_ name: String) async {}
    }

    @MainActor private final class MockWorkoutPlatform {
        var startCount = 0
        var stopCount = 0

        func hooks() -> WorkoutReports.PlatformHooks {
            WorkoutReports.PlatformHooks(
                isHealthDataAvailable: { true },
                requestAuthorization: {},
                askForNewTypes: {},
                readWorkouts: { _, _ in ([], nil) },
                startObserver: { _ in
                    self.startCount += 1
                    return true
                },
                stopObserver: {
                    self.stopCount += 1
                }
            )
        }
    }

    private func makeTempDir(_ prefix: String) -> URL {
        FileManager.default.temporaryDirectory
            .appending(path: "\(prefix)-\(UUID().uuidString)", directoryHint: .isDirectory)
    }

    private func makeDefaults() -> (UserDefaults, String) {
        let suite = "HealthBackgroundEligibilityTests.\(UUID().uuidString)"
        return (UserDefaults(suiteName: suite)!, suite)
    }

    private func makeModel(hubs: [PairedHub]) -> AppModel {
        let stateFolder = makeTempDir("eligibility-model")
        let (defaults, _) = makeDefaults()
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: hubs)
        model.hubGroup = hubs.first?.group ?? ""
        model.buildLinks()
        return model
    }

    @Test func backgroundSuspendClearsLoadsHealthButPreservesEligibilityAndObservers() async throws {
        let dir = makeTempDir("eligibility-suspend")
        let workoutDir = makeTempDir("eligibility-workouts")
        let (defaults, suite) = makeDefaults()
        let (watcherDefaults, watcherSuite) = makeDefaults()
        defer {
            try? FileManager.default.removeItem(at: dir)
            try? FileManager.default.removeItem(at: workoutDir)
            defaults.removePersistentDomain(forName: suite)
            watcherDefaults.removePersistentDomain(forName: watcherSuite)
        }

        let hubA = PairedHub(
            id: "hub-a-pairing",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "token-a"),
            group: "",
            hubID: "hub-a"
        )
        let model = makeModel(hubs: [hubA])
        let link = try #require(model.hub)

        var localHealthEnabled = true
        let eligibility = HealthBackgroundEligibility(
            directory: dir,
            defaults: defaults,
            isLocalHealthEnabled: { localHealthEnabled }
        )
        let coordinator = HealthBackgroundDeliveryCoordinator(
            backend: NoopDeliveryBackend(),
            deliversInBackground: { true }
        )
        let summaryObserver = HealthSummaryObserver(
            deliveryCoordinator: coordinator,
            isEligible: { eligibility.isEligibleForActiveScope },
            isHealthDataAvailable: { true },
            healthAccessStatus: { .granted },
            deliversInBackground: { true },
            registersObservers: false
        )
        watcherDefaults.set(["heart_rate"], forKey: "health.watchedTypes")
        let sampleWatcher = HealthSampleWatcher(
            store: FakeSampleStore(),
            defaults: watcherDefaults,
            registersObservers: false,
            isLoaded: { eligibility.isEligibleForActiveScope },
            isHealthDataAvailable: { true },
            deliveryCoordinator: coordinator
        )
        let workoutPlatform = MockWorkoutPlatform()
        let workoutReports = WorkoutReports(
            folder: workoutDir,
            deliversInBackground: true,
            hooks: workoutPlatform.hooks(),
            eligibility: eligibility,
            deliveryCoordinator: coordinator
        )

        // 1. Authenticated hello with module.health enables live loadsHealth and durable eligibility.
        let healthHello = HubHello(features: ["modules", "module.health", "file_upload"], hubID: "hub-a")
        link.received(healthHello)
        eligibility.recordHello(
            group: link.group,
            hubID: healthHello.hubID,
            features: Set(healthHello.features),
            isActiveHub: true,
            isDemo: link.isDemo
        )
        await workoutReports.setEnabled(true, model: model)
        summaryObserver.sync()
        sampleWatcher.start()
        workoutReports.syncObservation(for: model)
        await summaryObserver.flushDeliveryChanges()
        await sampleWatcher.flushDeliveryChanges()
        await workoutReports.flushDeliveryChanges()

        #expect(model.loadsHealth)
        #expect(eligibility.isEligibleForActiveScope)
        #expect(summaryObserver.isObserving)
        #expect(summaryObserver.activeTypeIdentifiers.count == HealthSummaryObserver.observedTypes.count)
        #expect(sampleWatcher.isObserving)
        #expect(sampleWatcher.activeTypes == ["heart_rate"])
        #expect(workoutReports.observerActive)
        #expect(workoutPlatform.stopCount == 0)

        // 2. Background transition suspends links: loadsHealth drops to false, but durable eligibility
        //    and all background HealthKit observers stay active.
        model.suspendLinks()
        #expect(!model.loadsHealth)
        #expect(link.currentFeatures.isEmpty)
        #expect(eligibility.isEligibleForActiveScope)
        summaryObserver.sync()
        sampleWatcher.start()
        workoutReports.syncObservation(for: model)
        await summaryObserver.flushDeliveryChanges()
        await sampleWatcher.flushDeliveryChanges()
        await workoutReports.flushDeliveryChanges()
        #expect(summaryObserver.isObserving)
        #expect(sampleWatcher.isObserving)
        #expect(sampleWatcher.activeTypes == ["heart_rate"])
        #expect(workoutReports.observerActive)
        #expect(workoutPlatform.stopCount == 0)

        // 3. Explicit hello without module.health immediately revokes durable eligibility and stops observers.
        let noHealthHello = HubHello(features: ["modules", "module.recording"], hubID: "hub-a")
        link.received(noHealthHello)
        eligibility.recordHello(
            group: link.group,
            hubID: noHealthHello.hubID,
            features: Set(noHealthHello.features),
            isActiveHub: true,
            isDemo: link.isDemo
        )
        summaryObserver.sync()
        sampleWatcher.start()
        workoutReports.handleHello(model: model)
        await summaryObserver.flushDeliveryChanges()
        await sampleWatcher.flushDeliveryChanges()
        await workoutReports.flushDeliveryChanges()

        #expect(!model.loadsHealth)
        #expect(!eligibility.isEligibleForActiveScope)
        #expect(!summaryObserver.isObserving)
        #expect(!sampleWatcher.isObserving)
        #expect(sampleWatcher.activeTypes.isEmpty)
        #expect(sampleWatcher.watched == ["heart_rate"])
        #expect(!workoutReports.observerActive)
        #expect(workoutPlatform.stopCount == 1)

        // Silence unused-mutation warning while verifying local toggle gating separately below.
        localHealthEnabled = false
        #expect(!eligibility.isEligibleForActiveScope)
    }

    @Test func coldLaunchRestoresPersistedEligibilityFromDiskWithoutHello() async throws {
        let dir = makeTempDir("eligibility-cold")
        let workoutDir = makeTempDir("eligibility-cold-workouts")
        let (defaultsA, suiteA) = makeDefaults()
        let (defaultsB, suiteB) = makeDefaults()
        defer {
            try? FileManager.default.removeItem(at: dir)
            try? FileManager.default.removeItem(at: workoutDir)
            defaultsA.removePersistentDomain(forName: suiteA)
            defaultsB.removePersistentDomain(forName: suiteB)
        }

        let first = HealthBackgroundEligibility(directory: dir, defaults: defaultsA, isLocalHealthEnabled: { true })
        first.recordHello(
            group: "",
            hubID: "hub-cold",
            features: ["modules", "module.health"],
            isActiveHub: true
        )
        await first.flushPersistence()

        // Verify eligibility.json and its directory are excluded from backups.
        let fileURL = dir.appending(path: "eligibility.json")
        #expect(FileManager.default.fileExists(atPath: fileURL.path))
        #expect(try dir.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)
        #expect(try fileURL.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)

        // Simulate a cold launch with fresh defaults (no mirror yet) and no WebSocket hello.
        let restarted = HealthBackgroundEligibility(directory: dir, defaults: defaultsB, isLocalHealthEnabled: { true })
        #expect(!restarted.isEligibleForActiveScope)
        await restarted.loadFromDisk()
        #expect(restarted.isEligibleForActiveScope)
        #expect(restarted.activeEligibleScope == HealthHubScope(group: "", hubID: "hub-cold"))

        // WorkoutReports with persisted state registers its observer before hello arrives.
        let entry = WorkoutReports.ServerState(enabledAt: Date(), group: "", hubID: "hub-cold")
        try FileManager.default.createDirectory(at: workoutDir, withIntermediateDirectories: true)
        try JSON.encoder.encode(WorkoutReports.State(servers: [entry])).write(to: workoutDir.appending(path: "state.json"))
        let hubCold = PairedHub(
            id: "hub-cold-pairing",
            config: ServerConfig(url: URL(string: "https://hub-cold.invalid")!, token: "token-cold"),
            group: "",
            hubID: "hub-cold"
        )
        let model = makeModel(hubs: [hubCold])
        #expect(!model.loadsHealth)
        let platform = MockWorkoutPlatform()
        let reports = WorkoutReports(
            folder: workoutDir,
            deliversInBackground: true,
            hooks: platform.hooks(),
            eligibility: restarted
        )
        reports.syncObservation(for: model)
        #expect(reports.observerActive)
        #expect(platform.startCount == 1)
    }

    @Test func unpairForgetGroupLocalToggleAndDemoModeRevokeOrDenyEligibility() async {
        let dir = makeTempDir("eligibility-revoke")
        let (defaults, suite) = makeDefaults()
        defer {
            try? FileManager.default.removeItem(at: dir)
            defaults.removePersistentDomain(forName: suite)
        }

        var localEnabled = true
        let eligibility = HealthBackgroundEligibility(
            directory: dir,
            defaults: defaults,
            isLocalHealthEnabled: { localEnabled }
        )

        // Demo hub and empty hubID never grant eligibility.
        eligibility.recordHello(group: "", hubID: "demo-hub", features: ["modules", "module.health"], isActiveHub: true, isDemo: true)
        #expect(!eligibility.isEligibleForActiveScope)
        eligibility.recordHello(group: "", hubID: "   ", features: ["modules", "module.health"], isActiveHub: true)
        #expect(!eligibility.isEligibleForActiveScope)

        // Hub A granted; switching to unverified Hub B hides eligibility; returning to Hub A restores it.
        eligibility.recordHello(group: "", hubID: "hub-a", features: ["modules", "module.health"], isActiveHub: true)
        #expect(eligibility.isEligibleForActiveScope)
        eligibility.selectActiveHub(group: "g2", hubID: "hub-b")
        #expect(!eligibility.isEligibleForActiveScope)
        eligibility.selectActiveHub(group: "", hubID: "hub-a")
        #expect(eligibility.isEligibleForActiveScope)

        // Disabling local PhoneDataSource.health immediately blocks eligibility.
        localEnabled = false
        #expect(!eligibility.isEligibleForActiveScope)
        localEnabled = true
        #expect(eligibility.isEligibleForActiveScope)

        // Forgetting only another group keeps Hub A; forgetting Hub A's hubID revokes it.
        eligibility.recordHello(group: "g2", hubID: "hub-b", features: ["modules", "module.health"], isActiveHub: false)
        eligibility.forgetGroups(["g2"])
        #expect(eligibility.isEligibleForActiveScope)
        #expect(!eligibility.isEligible(scope: HealthHubScope(group: "g2", hubID: "hub-b")))

        eligibility.forgetGroups([""], removingHubID: "hub-a")
        #expect(!eligibility.isEligibleForActiveScope)

        // Re-grant and verify forgetAll clears disk and memory.
        eligibility.recordHello(group: "", hubID: "hub-a", features: ["modules", "module.health"], isActiveHub: true)
        await eligibility.flushPersistence()
        eligibility.forgetAll()
        await eligibility.flushPersistence()
        #expect(!eligibility.isEligibleForActiveScope)
        #expect(!FileManager.default.fileExists(atPath: dir.appending(path: "eligibility.json").path))
    }

    @Test func workoutBackgroundWakeSkipsHealthKitWhenLockedAndPrioritizesWorkoutWhenUnlocked() async throws {
        let dir = makeTempDir("eligibility-workout-wake")
        let pendingDir = makeTempDir("eligibility-workout-pending")
        let workoutDir = makeTempDir("eligibility-workout-reports")
        let (defaults, suite) = makeDefaults()
        defer {
            try? FileManager.default.removeItem(at: dir)
            try? FileManager.default.removeItem(at: pendingDir)
            try? FileManager.default.removeItem(at: workoutDir)
            defaults.removePersistentDomain(forName: suite)
        }

        let hubA = PairedHub(
            id: "hub-a-pairing",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "token-a"),
            group: "",
            hubID: "hub-a"
        )
        let model = makeModel(hubs: [hubA])
        let link = try #require(model.hub)
        let eligibility = HealthBackgroundEligibility(directory: dir, defaults: defaults, isLocalHealthEnabled: { true })
        let pendingStore = HealthPendingRefreshStore(directory: pendingDir)

        var events: [String] = []
        let hooks = WorkoutReports.PlatformHooks(
            isHealthDataAvailable: { true },
            requestAuthorization: {},
            askForNewTypes: {},
            readWorkouts: { _, _ in
                events.append("workout_read")
                return ([], nil)
            },
            startObserver: { _ in true },
            stopObserver: {}
        )
        let reports = WorkoutReports(
            folder: workoutDir,
            deliversInBackground: true,
            hooks: hooks,
            eligibility: eligibility
        )

        let healthHello = HubHello(features: ["modules", "module.health"], hubID: "hub-a")
        link.received(healthHello)
        eligibility.recordHello(group: "", hubID: "hub-a", features: Set(healthHello.features), isActiveHub: true)
        await reports.setEnabled(true, model: model)
        let scope = WorkoutReports.HubScope(group: "", hubID: "hub-a")

        // 1. Locked wake: must record pending marker and return early without waking WS or reading HealthKit.
        model.suspendLinks()
        #expect(link.live.suspended)
        await reports.handleBackgroundWake(
            model: model,
            scope: scope,
            isDataAvailable: { false },
            pendingStore: pendingStore,
            markLockedWake: { store in
                _ = await store.markPending(summary: true)
            },
            refreshSummarySnapshot: {
                events.append("summary_refresh")
                return true
            },
            drainPending: {
                events.append("drain_pending")
            },
            wakeTimeout: .milliseconds(50),
            isBackground: { true }
        )
        #expect(events.isEmpty)
        #expect(link.live.suspended, "locked wake must not wake suspended WebSocket links")
        #expect(await pendingStore.load().pendingSummaryRefresh)

        // 2. Unlocked wake: workout read/upload runs before summary refresh and pending draining.
        link.received(healthHello)
        await reports.handleBackgroundWake(
            model: model,
            scope: scope,
            isDataAvailable: { true },
            pendingStore: pendingStore,
            refreshSummarySnapshot: {
                events.append("summary_refresh")
                return true
            },
            drainPending: {
                events.append("drain_pending")
            },
            wakeTimeout: .milliseconds(50),
            isBackground: { true }
        )
        #expect(events == ["workout_read", "summary_refresh", "drain_pending"])
        #expect(!(await pendingStore.load().pendingSummaryRefresh))
    }

    @Test func backgroundWakeLeasesKeepConnectionAliveUntilLastLeaseEnds() throws {
        let hubA = PairedHub(
            id: "hub-a-pairing",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "token-a"),
            group: "",
            hubID: "hub-a"
        )
        let model = makeModel(hubs: [hubA])
        let link = try #require(model.hub)

        model.suspendLinks()
        #expect(link.live.suspended)

        let silentPushLease = model.beginBackgroundWake(group: "")
        #expect(!link.live.suspended)

        let workoutLease = model.beginBackgroundWake(group: "")
        #expect(!link.live.suspended)

        // Releasing the workout wake while silent push is still active must NOT suspend links.
        model.endBackgroundWake(workoutLease, isBackground: { true })
        #expect(!link.live.suspended)

        // Releasing the final lease while still in the background suspends links cleanly.
        model.endBackgroundWake(silentPushLease, isBackground: { true })
        #expect(link.live.suspended)

        // Returning to foreground clears stale background leases so an old timer cannot suspend later.
        let staleLease = model.beginBackgroundWake(group: "")
        model.resumeLinks()
        model.endBackgroundWake(staleLease, isBackground: { true })
        #expect(!link.live.suspended)
    }
}
#endif
