#if os(iOS)
import Foundation
import os
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct HealthOfflineCacheSyncTests {
    private actor FakeSnapshotStore: HealthSnapshotStoring {
        var snapshot: HealthSnapshot?

        init(_ snapshot: HealthSnapshot? = nil) {
            self.snapshot = snapshot
        }

        func load() -> HealthSnapshot? { snapshot }
        @discardableResult
        func save(_ snapshot: HealthSnapshot) -> Bool {
            self.snapshot = snapshot
            return true
        }
        func cachedIfFresh(now: Date) -> HealthSnapshot? { snapshot }
        func markRefreshed(at date: Date) {}
    }

    private final class UploadSpy: @unchecked Sendable {
        private let lock = OSAllocatedUnfairLock(initialState: State())

        struct State {
            var uploads: [HealthOfflineCache.SummaryUploadRequest] = []
            var deletes: [String?] = []
            var nextError: Error?
            var fetchSettingsError: Error?
            var delayNanoseconds: UInt64 = 0
            var settingsEnabled = true
            var settingsRevision: Int64 = 1
            var devices: [HealthOfflineCache.DeviceMeta] = []
        }

        var uploads: [HealthOfflineCache.SummaryUploadRequest] {
            lock.withLock { $0.uploads }
        }

        var deletes: [String?] {
            lock.withLock { $0.deletes }
        }

        func setNextError(_ error: Error?) {
            lock.withLock { $0.nextError = error }
        }

        func setFetchSettingsError(_ error: Error?) {
            lock.withLock { $0.fetchSettingsError = error }
        }

        func setDevices(_ devices: [HealthOfflineCache.DeviceMeta]) {
            lock.withLock { $0.devices = devices }
        }

        func setDelayNanoseconds(_ ns: UInt64) {
            lock.withLock { $0.delayNanoseconds = ns }
        }

        func makeTransport() -> HealthOfflineCacheSync.Transport {
            HealthOfflineCacheSync.Transport(
                fetchSettings: { [self] in
                    let (enabled, rev, devices, err) = lock.withLock {
                        ($0.settingsEnabled, $0.settingsRevision, $0.devices, $0.fetchSettingsError)
                    }
                    if let err { throw err }
                    return HealthOfflineCache.SettingsResponse(enabled: enabled, revision: rev, ttlHours: 48, devices: devices)
                },
                updateSettings: { [self] enabled, revision in
                    lock.withLock { state in
                        state.settingsEnabled = enabled
                        state.settingsRevision = revision + 1
                    }
                    let rev = lock.withLock { $0.settingsRevision }
                    return HealthOfflineCache.SettingsUpdateResponse(enabled: enabled, revision: rev, ttlHours: 48, purged: enabled ? 0 : 1)
                },
                uploadSummary: { [self] payload in
                    let delay = lock.withLock { $0.delayNanoseconds }
                    if delay > 0 {
                        try? await Task.sleep(nanoseconds: delay)
                    }
                    let err: Error? = lock.withLock { state in
                        let e = state.nextError
                        state.nextError = nil
                        return e
                    }
                    if let err { throw err }
                    lock.withLock { $0.uploads.append(payload) }
                    return HealthOfflineCache.SummaryUploadResponse(
                        unchanged: false,
                        asOf: payload.asOf,
                        expiresAt: payload.asOf,
                        metricsCount: payload.metrics.count,
                        payloadBytes: 128
                    )
                },
                deleteCache: { [self] cred in
                    lock.withLock { $0.deletes.append(cred) }
                    return HealthOfflineCache.DeleteResponse(deleted: 1)
                }
            )
        }
    }

    private func tempDir(_ name: String) -> URL {
        FileManager.default.temporaryDirectory
            .appending(path: "persona-offline-cache-tests-\(name)-\(UUID().uuidString)", directoryHint: .isDirectory)
    }

    private func makeSnapshot(asOf: Date, steps: Double = 4200, timeZone: String = "UTC") -> HealthSnapshot {
        HealthSnapshot(
            asOf: asOf,
            windowDays: 90,
            metrics: ["steps", "sleep"],
            rows: [
                "2026-12-24": [
                    "steps": .number(steps),
                    "sleep": .number(7.5),
                ],
            ],
            timeZone: timeZone
        )
    }

    @Test func iPadNeverUploadsAndSettingsStayHidden() async {
        #expect(HealthOfflineCacheSync.isVisible(isPhone: false, isDemo: false, loadsHealth: true) == false)
        #expect(HealthOfflineCacheSync.isVisible(isPhone: true, isDemo: true, loadsHealth: true) == false)
        #expect(HealthOfflineCacheSync.isVisible(isPhone: true, isDemo: false, loadsHealth: false) == false)
        #expect(HealthOfflineCacheSync.isVisible(isPhone: true, isDemo: false, loadsHealth: true) == true)

        let dir = tempDir("ipad")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = HealthHubScope(group: "g1", hubID: "hub-1")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scope.group, hubID: scope.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let spy = UploadSpy()
        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(makeSnapshot(asOf: Date())),
            isPhone: { false },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy.makeTransport() }
        )
        let uploaded = await sync.syncIfNeeded(makeSnapshot(asOf: Date()), scope: scope)
        #expect(uploaded == false)
        #expect(spy.uploads.isEmpty)
    }

    @Test func hubScopesStayIsolatedAndSHA256Deduplicates() async {
        let dir = tempDir("scopes-dedupe")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scopeA = HealthHubScope(group: "group-a", hubID: "hub-a")
        let scopeB = HealthHubScope(group: "group-b", hubID: "hub-b")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scopeA.group, hubID: scopeA.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let now = Date(timeIntervalSince1970: 1_798_100_000)
        let snap1 = makeSnapshot(asOf: now, steps: 5000)
        let snapSame = makeSnapshot(asOf: now.addingTimeInterval(1800), steps: 5000)
        let snapChanged = makeSnapshot(asOf: now.addingTimeInterval(1800), steps: 6100)

        let spy = UploadSpy()
        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap1),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scopeA },
            resolveTransport: { _ in spy.makeTransport() },
            nowProvider: { now }
        )

        // Hub B is not opted in and must never inherit Hub A's enabled state.
        #expect(await sync.syncIfNeeded(snap1, scope: scopeB) == false)
        #expect(spy.uploads.isEmpty)

        // Hub A uploads once, skips identical SHA-256 within refresh interval, then uploads changed data.
        #expect(await sync.syncIfNeeded(snap1, scope: scopeA) == true)
        #expect(spy.uploads.count == 1)

        #expect(await sync.syncIfNeeded(snapSame, scope: scopeA) == false)
        #expect(spy.uploads.count == 1)

        #expect(await sync.syncIfNeeded(snapChanged, scope: scopeA) == true)
        #expect(spy.uploads.count == 2)
    }

    @Test func backgroundObserverAwaitsOfflineSyncBeforeCompleting() async {
        let dir = tempDir("bg-order")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = HealthHubScope(group: "g1", hubID: "hub-1")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scope.group, hubID: scope.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let now = Date(timeIntervalSince1970: 1_798_100_000)
        let snap = makeSnapshot(asOf: now, steps: 7777)
        let spy = UploadSpy()
        spy.setDelayNanoseconds(40_000_000) // 40ms simulated network latency

        var leaseBegun = false
        var leaseEnded = false
        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in
                leaseBegun = true
                return { leaseEnded = true }
            },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy.makeTransport() },
            nowProvider: { now }
        )

        var events: [String] = []
        let observer = HealthSummaryObserver(
            deliveryCoordinator: HealthBackgroundDeliveryCoordinator(),
            pendingStore: HealthPendingRefreshStore(directory: dir),
            isEligible: { true },
            isHealthDataAvailable: { true },
            healthAccessStatus: { .granted },
            deliversInBackground: { true },
            isDataAvailable: { true },
            refreshSummary: {
                events.append("refresh")
                return true
            },
            syncOfflineCache: {
                let ok = await sync.syncIfNeeded(snap, scope: scope)
                if ok { events.append("sync") }
            },
            drainPending: {
                events.append("drain")
            },
            scheduleBackgroundRefresh: {},
            registersObservers: false
        )

        await observer.handleObserverWake(typeIdentifier: "HKQuantityTypeIdentifierStepCount", now: now)
        events.append("done")

        #expect(leaseBegun == true)
        #expect(leaseEnded == true)
        #expect(spy.uploads.count == 1)
        #expect(events == ["refresh", "sync", "drain", "done"])
    }

    @Test func offlineFailureMarksPendingAndRetriesOnReconnect() async {
        let dir = tempDir("retry")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = HealthHubScope(group: "g1", hubID: "hub-1")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scope.group, hubID: scope.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let now = Date(timeIntervalSince1970: 1_798_100_000)
        let snap = makeSnapshot(asOf: now, steps: 3333)
        let spy = UploadSpy()
        spy.setNextError(URLError(.notConnectedToInternet))

        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy.makeTransport() },
            nowProvider: { now }
        )

        // First attempt fails while offline -> persists pendingUpload + backoff.
        #expect(await sync.syncIfNeeded(snap, scope: scope) == false)
        #expect(sync.state.entry(for: scope)?.pendingUpload == true)
        #expect(spy.uploads.isEmpty)

        // Backoff blocks ordinary background retry before nextRetryAt.
        #expect(await sync.syncIfNeeded(snap, scope: scope) == false)

        // Reconnect retry (ignoreBackoff: true) succeeds immediately and clears pendingUpload.
        #expect(await sync.syncIfNeeded(snap, scope: scope, ignoreBackoff: true) == true)
        #expect(sync.state.entry(for: scope)?.pendingUpload == false)
        #expect(spy.uploads.count == 1)
    }

    @Test func disabled409TurnsLocalToggleOffAndHealthOffSendsDeleteSelf() async {
        let dir = tempDir("409-and-delete")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = HealthHubScope(group: "g1", hubID: "hub-1")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scope.group, hubID: scope.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let now = Date(timeIntervalSince1970: 1_798_100_000)
        let snap = makeSnapshot(asOf: now, steps: 2222)
        let spy = UploadSpy()
        spy.setNextError(APIError(status: 409, message: "disabled", fields: ["code": "offline_cache_disabled"]))

        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy.makeTransport() },
            nowProvider: { now }
        )

        #expect(await sync.syncIfNeeded(snap, scope: scope) == false)
        #expect(sync.isEnabled(for: scope) == false)
        #expect(sync.state.entry(for: scope)?.pendingUpload == false)

        // Disabling PhoneDataSource.health sends DELETE ?credential_id=self.
        await sync.handleHealthSourceDisabled(model: AppModel.shared)
        #expect(spy.deletes == ["self"])
    }

    @Test func forgetGroupsBeforeLoadPreservesOtherHubsOnDisk() async {
        let dir = tempDir("forget-before-load")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scopeA = HealthHubScope(group: "group-a", hubID: "hub-a")
        let scopeB = HealthHubScope(group: "group-b", hubID: "hub-b")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scopeA.group, hubID: scopeA.hubID, enabled: true, revision: 1))
        initial.upsert(HealthOfflineCacheScopeState(group: scopeB.group, hubID: scopeB.hubID, enabled: true, revision: 2))
        _ = await store.save(initial)

        let sync = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(nil),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scopeB },
            resolveTransport: { _ in nil }
        )

        // Call forgetGroups BEFORE load() has ever run; group-b must survive on disk.
        sync.forgetGroups([scopeA.group], removingHubID: scopeA.hubID)
        await sync.flushPersistence()

        let persisted = await store.load()
        #expect(persisted.entry(for: scopeA) == nil)
        #expect(persisted.entry(for: scopeB)?.enabled == true)
        #expect(persisted.entry(for: scopeB)?.revision == 2)
    }

    private func makeModel(hubs: [PairedHub]) -> (model: AppModel, cleanup: () -> Void) {
        let stateFolder = tempDir("model")
        let suite = "HealthOfflineCacheSyncTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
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
        for hub in hubs {
            model.link(hub.group)?.received(HubHello(features: ["modules", "module.health"], hubID: hub.hubID))
        }
        return (model, {
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suite)
        })
    }

    private func makeDeviceMeta(credentialID: String, deviceName: String) -> HealthOfflineCache.DeviceMeta {
        HealthOfflineCache.DeviceMeta(
            credentialID: credentialID,
            deviceName: deviceName,
            asOf: "2026-12-24T12:00:00Z",
            expiresAt: "2026-12-26T12:00:00Z",
            metricsCount: 2,
            payloadBytes: 256
        )
    }

    @Test func devicesAreScopedPerHubAcrossSwitchesAndFailedRefresh() async {
        let dir = tempDir("multihub-devices")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scopeA = HealthHubScope(group: "group-a", hubID: "hub-a")
        let scopeB = HealthHubScope(group: "group-b", hubID: "hub-b")
        let hubA = PairedHub(
            id: "pair-a",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "token-a"),
            group: scopeA.group,
            hubID: scopeA.hubID
        )
        let hubB = PairedHub(
            id: "pair-b",
            config: ServerConfig(url: URL(string: "https://hub-b.invalid")!, token: "token-b"),
            group: scopeB.group,
            hubID: scopeB.hubID
        )
        let (model, cleanup) = makeModel(hubs: [hubA, hubB])
        defer { cleanup() }

        let spyA = UploadSpy()
        spyA.setDevices([makeDeviceMeta(credentialID: "cred-a", deviceName: "iPhone A")])
        let spyB = UploadSpy()
        spyB.setFetchSettingsError(URLError(.notConnectedToInternet))

        let sync = HealthOfflineCacheSync(
            store: HealthOfflineCacheSyncStore(directory: dir),
            snapshotStore: FakeSnapshotStore(nil),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveTransport: { scope in
                switch scope {
                case scopeA: spyA.makeTransport()
                case scopeB: spyB.makeTransport()
                default: nil
                }
            }
        )

        // Hub A fetches its cached device list.
        await sync.refreshSettings(model: model)
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-a"])
        #expect(sync.error(model: model) == nil)

        // Switching to Hub B immediately hides Hub A's cached devices before refresh returns.
        model.hubGroup = scopeB.group
        #expect(sync.devices(model: model).isEmpty)

        // Even when Hub B is offline and refreshSettings fails, Hub A's devices never leak to Hub B.
        await sync.refreshSettings(model: model)
        #expect(sync.devices(model: model).isEmpty)
        #expect(sync.error(model: model) != nil)

        // Switching back to Hub A still sees Hub A's devices without leaking Hub B's error.
        model.hubGroup = scopeA.group
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-a"])
        #expect(sync.error(model: model) == nil)

        // Once Hub B comes back online, Hub B shows only Hub B's devices and clears its error.
        model.hubGroup = scopeB.group
        spyB.setFetchSettingsError(nil)
        spyB.setDevices([makeDeviceMeta(credentialID: "cred-b", deviceName: "iPhone B")])
        await sync.refreshSettings(model: model)
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-b"])
        #expect(sync.error(model: model) == nil)
    }

    @Test func forgetGroupsClearsMatchingHubDevicesAndErrorWithoutAffectingOtherHub() async {
        let dir = tempDir("forget-devices-scope")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scopeA = HealthHubScope(group: "group-a", hubID: "hub-a")
        let scopeB = HealthHubScope(group: "group-b", hubID: "hub-b")
        let hubA = PairedHub(
            id: "pair-a",
            config: ServerConfig(url: URL(string: "https://hub-a.invalid")!, token: "token-a"),
            group: scopeA.group,
            hubID: scopeA.hubID
        )
        let hubB = PairedHub(
            id: "pair-b",
            config: ServerConfig(url: URL(string: "https://hub-b.invalid")!, token: "token-b"),
            group: scopeB.group,
            hubID: scopeB.hubID
        )
        let (model, cleanup) = makeModel(hubs: [hubA, hubB])
        defer { cleanup() }

        let spyA = UploadSpy()
        spyA.setDevices([makeDeviceMeta(credentialID: "cred-a", deviceName: "iPhone A")])
        let spyB = UploadSpy()
        spyB.setFetchSettingsError(URLError(.cannotConnectToHost))

        let sync = HealthOfflineCacheSync(
            store: HealthOfflineCacheSyncStore(directory: dir),
            snapshotStore: FakeSnapshotStore(nil),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveTransport: { scope in
                switch scope {
                case scopeA: spyA.makeTransport()
                case scopeB: spyB.makeTransport()
                default: nil
                }
            }
        )

        await sync.refreshSettings(model: model)
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-a"])

        // Forgetting an unrelated group or hubID keeps Hub A's cached devices intact.
        sync.forgetGroups([scopeB.group], removingHubID: scopeB.hubID)
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-a"])
        sync.forgetGroups([scopeA.group], removingHubID: "hub-other")
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-a"])

        // Forgetting the matching Hub A immediately clears Hub A's devices.
        sync.forgetGroups([scopeA.group], removingHubID: scopeA.hubID)
        await sync.flushPersistence()
        #expect(sync.devices(model: model).isEmpty)

        // Matching forgetGroups also clears scoped errors, and forgetAll clears both.
        model.hubGroup = scopeB.group
        await sync.refreshSettings(model: model)
        #expect(sync.error(model: model) != nil)
        sync.forgetGroups([scopeB.group])
        await sync.flushPersistence()
        #expect(sync.error(model: model) == nil)

        spyB.setFetchSettingsError(nil)
        spyB.setDevices([makeDeviceMeta(credentialID: "cred-b", deviceName: "iPhone B")])
        await sync.refreshSettings(model: model)
        #expect(sync.devices(model: model).map(\.credentialID) == ["cred-b"])
        sync.forgetAll()
        await sync.flushPersistence()
        #expect(sync.devices(model: model).isEmpty)
        #expect(sync.error(model: model) == nil)
    }

    @Test func inFlightUploadDoesNotResurrectForgottenScopeOrHealthOff() async {
        let dir = tempDir("inflight-races")
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = HealthHubScope(group: "g1", hubID: "hub-1")
        let store = HealthOfflineCacheSyncStore(directory: dir)
        var initial = HealthOfflineCacheSyncState()
        initial.upsert(HealthOfflineCacheScopeState(group: scope.group, hubID: scope.hubID, enabled: true, revision: 1))
        _ = await store.save(initial)

        let now = Date(timeIntervalSince1970: 1_798_100_000)
        let snap = makeSnapshot(asOf: now, steps: 8888)

        // 1. forgetGroups while upload is suspended must not resurrect the forgotten scope.
        let spy1 = UploadSpy()
        spy1.setDelayNanoseconds(80_000_000)
        let sync1 = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap),
            isPhone: { true },
            isHealthSourceEnabled: { true },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy1.makeTransport() },
            nowProvider: { now }
        )
        let uploadTask1 = Task { await sync1.syncIfNeeded(snap, scope: scope) }
        try? await Task.sleep(nanoseconds: 20_000_000)
        sync1.forgetGroups([scope.group])
        let ok1 = await uploadTask1.value
        await sync1.flushPersistence()
        #expect(ok1 == false)
        #expect(sync1.state.entry(for: scope) == nil)
        let diskAfterForget = await store.load()
        #expect(diskAfterForget.entry(for: scope) == nil)

        // 2. Disabling Apple Health while upload is in flight must not record upload metadata
        //    and must send a follow-up DELETE ?credential_id=self after the upload finishes.
        _ = await store.save(initial)
        let spy2 = UploadSpy()
        spy2.setDelayNanoseconds(80_000_000)
        var healthEnabled = true
        let sync2 = HealthOfflineCacheSync(
            store: store,
            snapshotStore: FakeSnapshotStore(snap),
            isPhone: { true },
            isHealthSourceEnabled: { healthEnabled },
            beginBackgroundLease: { _ in {} },
            resolveActiveScope: { scope },
            resolveTransport: { _ in spy2.makeTransport() },
            nowProvider: { now }
        )
        let uploadTask2 = Task { await sync2.syncIfNeeded(snap, scope: scope) }
        try? await Task.sleep(nanoseconds: 20_000_000)
        healthEnabled = false
        await sync2.handleHealthSourceDisabled(model: AppModel.shared)
        let ok2 = await uploadTask2.value
        await sync2.flushPersistence()
        #expect(ok2 == false)
        #expect(sync2.state.entry(for: scope)?.lastUploadedAsOf == nil)
        #expect(spy2.deletes.count >= 2)
        #expect(spy2.deletes.allSatisfy { $0 == "self" })
    }
}
#endif
