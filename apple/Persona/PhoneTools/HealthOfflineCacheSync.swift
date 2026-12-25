#if os(iOS)
import CryptoKit
import Foundation
import Observation
import os
import PersonaWire
import UIKit

/// Per-hub persisted state for the iPhone-only offline daily health summary cache uploader.
/// Scoped by `HealthHubScope(group, hubID)` so switching or pairing a new hub never inherits
/// an earlier hub's opt-in state.
nonisolated struct HealthOfflineCacheScopeState: Codable, Equatable, Sendable {
    var group: String
    var hubID: String
    var enabled: Bool = false
    var revision: Int64 = 0
    var lastUploadedAsOf: Date? = nil
    var lastUploadedSHA256: String? = nil
    var pendingUpload: Bool = false
    var nextRetryAt: Date? = nil
    var consecutiveFailures: Int = 0

    var scope: HealthHubScope {
        HealthHubScope(group: group, hubID: hubID)
    }
}

/// On-disk state for `HealthOfflineCacheSync`.
nonisolated struct HealthOfflineCacheSyncState: Codable, Equatable, Sendable {
    var scopes: [HealthOfflineCacheScopeState] = []

    func entry(for scope: HealthHubScope) -> HealthOfflineCacheScopeState? {
        scopes.first { $0.scope == scope }
    }

    mutating func upsert(_ entry: HealthOfflineCacheScopeState) {
        if let idx = scopes.firstIndex(where: { $0.scope == entry.scope }) {
            scopes[idx] = entry
        } else {
            scopes.append(entry)
        }
    }

    mutating func remove(groups: Set<String>, hubID: String? = nil) {
        scopes.removeAll { entry in
            guard groups.contains(entry.group) else { return false }
            if let hubID, !hubID.isEmpty {
                return entry.hubID == hubID
            }
            return true
        }
    }
}

/// Actor-isolated disk store for `Application Support/health-snapshot/offline-cache-sync.json`.
/// Uses `completeUntilFirstUserAuthentication` and excludes the file from backups so background
/// HealthKit observer wakes can inspect and persist upload state reliably.
actor HealthOfflineCacheSyncStore {
    static let shared = HealthOfflineCacheSyncStore()

    let directory: URL
    private let fileURL: URL
    private let files = FileManager.default

    init(directory: URL = URL.applicationSupportDirectory.appending(path: "health-snapshot", directoryHint: .isDirectory)) {
        self.directory = directory
        self.fileURL = directory.appending(path: "offline-cache-sync.json")
    }

    func load() -> HealthOfflineCacheSyncState {
        guard let data = files.contents(atPath: fileURL.path) else {
            return HealthOfflineCacheSyncState()
        }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return (try? decoder.decode(HealthOfflineCacheSyncState.self, from: data)) ?? HealthOfflineCacheSyncState()
    }

    @discardableResult
    func save(_ state: HealthOfflineCacheSyncState) -> Bool {
        do {
            if !files.fileExists(atPath: directory.path) {
                try files.createDirectory(at: directory, withIntermediateDirectories: true)
                try files.setAttributes(
                    [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                    ofItemAtPath: directory.path
                )
            }
            try excludeFromBackup(at: directory)
            let encoder = JSONEncoder()
            encoder.dateEncodingStrategy = .iso8601
            let data = try encoder.encode(state)
            try data.write(to: fileURL, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            try excludeFromBackup(at: fileURL)
            return true
        } catch {
            return false
        }
    }

    func remove() {
        try? files.removeItem(at: fileURL)
    }

    private func excludeFromBackup(at url: URL) throws {
        var url = url
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try url.setResourceValues(values)
    }
}

/// Coordinates iPhone-only opt-in upload of the 90-day daily health summary snapshot to the
/// Manager's transient 48-hour offline cache.
@Observable
@MainActor
final class HealthOfflineCacheSync {
    static let shared = HealthOfflineCacheSync()

    nonisolated static let defaultBackgroundTimeout: TimeInterval = 8
    /// Re-upload unchanged content after 12 hours so the 48-hour TTL stays warm when values are steady.
    nonisolated static let unchangedRefreshInterval: TimeInterval = 12 * 3600
    private nonisolated static let log = Logger(subsystem: "persona", category: "health-offline-cache")

    nonisolated struct Transport: Sendable {
        var fetchSettings: @Sendable () async throws -> HealthOfflineCache.SettingsResponse
        var updateSettings: @Sendable (_ enabled: Bool, _ revision: Int64) async throws -> HealthOfflineCache.SettingsUpdateResponse
        var uploadSummary: @Sendable (_ payload: HealthOfflineCache.SummaryUploadRequest) async throws -> HealthOfflineCache.SummaryUploadResponse
        var deleteCache: @Sendable (_ credentialID: String?) async throws -> HealthOfflineCache.DeleteResponse

        static func live(api: APIClient) -> Transport {
            Transport(
                fetchSettings: { try await api.healthOfflineCacheSettings() },
                updateSettings: { try await api.setHealthOfflineCacheSettings(enabled: $0, revision: $1) },
                uploadSummary: { try await api.uploadHealthOfflineCacheSummary($0) },
                deleteCache: { try await api.deleteHealthOfflineCache(credentialID: $0) }
            )
        }
    }

    private let store: HealthOfflineCacheSyncStore
    private let snapshotStore: any HealthSnapshotStoring
    private let isPhone: () -> Bool
    private let isHealthSourceEnabled: () -> Bool
    private let beginBackgroundLease: (_ name: String) -> (() -> Void)
    private let resolveActiveScope: () -> HealthHubScope?
    private let resolveTransport: (_ scope: HealthHubScope) -> Transport?
    private let nowProvider: () -> Date

    private(set) var state = HealthOfflineCacheSyncState()
    private var loaded = false
    private var persistTask: Task<Void, Never>?
    private var forgetAllEpoch: UInt64 = 0
    private var healthDisabledEpoch: UInt64 = 0
    private var pendingForgotten: [(groups: Set<String>, hubID: String?)] = []
    private var cachedDevices: [HealthOfflineCache.DeviceMeta] = []
    private var devicesScope: HealthHubScope?
    private(set) var changing = false
    private(set) var clearing = false
    private(set) var lastError: String?
    private var errorScope: HealthHubScope?
    private var inFlightUploadScope: HealthHubScope?

    init(
        store: HealthOfflineCacheSyncStore = .shared,
        snapshotStore: any HealthSnapshotStoring = HealthSnapshotStore.shared,
        isPhone: @escaping () -> Bool = { UIDevice.current.userInterfaceIdiom == .phone },
        isHealthSourceEnabled: @escaping () -> Bool = { PhoneDataSource.health.isEnabled },
        beginBackgroundLease: @escaping (_ name: String) -> (() -> Void) = { name in
            let lease = BackgroundTaskLease.begin(named: name)
            return { lease.end() }
        },
        resolveActiveScope: (() -> HealthHubScope?)? = nil,
        resolveTransport: ((_ scope: HealthHubScope) -> Transport?)? = nil,
        nowProvider: @escaping () -> Date = Date.init
    ) {
        self.store = store
        self.snapshotStore = snapshotStore
        self.isPhone = isPhone
        self.isHealthSourceEnabled = isHealthSourceEnabled
        self.beginBackgroundLease = beginBackgroundLease
        self.resolveActiveScope = resolveActiveScope ?? {
            Self.activeScopeFromAppModel(AppModel.shared)
        }
        self.resolveTransport = resolveTransport ?? { scope in
            Self.transportFromAppModel(AppModel.shared, scope: scope)
        }
        self.nowProvider = nowProvider
    }

    private static func activeScopeFromAppModel(_ model: AppModel) -> HealthHubScope? {
        if let hub = model.hub, !hub.isDemo,
           let hubID = hub.hello.hubID?.trimmingCharacters(in: .whitespacesAndNewlines), !hubID.isEmpty {
            return HealthHubScope(group: hub.group, hubID: hubID)
        }
        if let eligible = HealthBackgroundEligibility.shared.activeEligibleScope {
            return eligible
        }
        let eligibilityState = HealthBackgroundEligibility.shared.snapshot()
        let group = model.hub?.group ?? eligibilityState.activeGroup
        guard !group.isEmpty else { return nil }
        if let hubID = eligibilityState.activeHubID, !hubID.isEmpty {
            return HealthHubScope(group: group, hubID: hubID)
        }
        let members = model.registry.members(group)
        if members.count == 1, let hubID = members.first?.hubID, !hubID.isEmpty {
            return HealthHubScope(group: group, hubID: hubID)
        }
        return nil
    }

    private static func transportFromAppModel(_ model: AppModel, scope: HealthHubScope) -> Transport? {
        if let hub = model.hub, !hub.isDemo, hub.group == scope.group {
            if let currentHubID = hub.hello.hubID, !currentHubID.isEmpty, currentHubID != scope.hubID {
                return nil
            }
            return .live(api: hub.api)
        }
        if let link = model.link(scope.group), !link.isDemo {
            if let currentHubID = link.hello.hubID, !currentHubID.isEmpty, currentHubID != scope.hubID {
                return nil
            }
            return .live(api: link.api)
        }
        return nil
    }

    nonisolated static func isVisible(isPhone: Bool, isDemo: Bool, loadsHealth: Bool) -> Bool {
        isPhone && !isDemo && loadsHealth
    }

    func visible(model: AppModel) -> Bool {
        Self.isVisible(
            isPhone: isPhone(),
            isDemo: model.isDemo || model.hub?.isDemo == true,
            loadsHealth: model.loadsHealth
        )
    }

    func scope(for model: AppModel) -> HealthHubScope? {
        guard let hub = model.hub, !hub.isDemo,
              let hubID = hub.hello.hubID?.trimmingCharacters(in: .whitespacesAndNewlines), !hubID.isEmpty else {
            return nil
        }
        return HealthHubScope(group: hub.group, hubID: hubID)
    }

    func isEnabled(for scope: HealthHubScope) -> Bool {
        state.entry(for: scope)?.enabled == true
    }

    func isEnabled(model: AppModel) -> Bool {
        guard let scope = scope(for: model) else { return false }
        return isEnabled(for: scope)
    }

    func lastUploadedAt(model: AppModel) -> Date? {
        guard let scope = scope(for: model) else { return nil }
        return state.entry(for: scope)?.lastUploadedAsOf
    }

    func devices(model: AppModel) -> [HealthOfflineCache.DeviceMeta] {
        guard let scope = scope(for: model), devicesScope == scope else { return [] }
        return cachedDevices
    }

    func error(model: AppModel) -> String? {
        guard let scope = scope(for: model), errorScope == scope else { return nil }
        return lastError
    }

    func load() async {
        await persistTask?.value
        guard !loaded else { return }
        let startForgetAll = forgetAllEpoch
        var disk = await store.load()
        guard !loaded, forgetAllEpoch == startForgetAll else { return }
        if !pendingForgotten.isEmpty {
            for item in pendingForgotten {
                disk.remove(groups: item.groups, hubID: item.hubID)
            }
            pendingForgotten.removeAll()
            state = disk
            loaded = true
            enqueueSave()
            await flushPersistence()
            return
        }
        state = disk
        loaded = true
    }

    /// Awaits any in-flight serialized disk persistence operation (used by `load()`, uploads, and tests).
    func flushPersistence() async {
        await persistTask?.value
    }

    private func enqueueSave() {
        let snapshot = state
        let previous = persistTask
        let store = self.store
        persistTask = Task {
            await previous?.value
            _ = await store.save(snapshot)
        }
    }

    /// Computes a deterministic canonical SHA-256 hex digest of the snapshot's content
    /// (excluding `asOf`, matching the Manager's deduplication digest).
    nonisolated static func contentSHA256(for snapshot: HealthSnapshot) -> String {
        let payload = DigestPayload(
            timeZone: snapshot.timeZone ?? "",
            windowDays: snapshot.windowDays,
            metrics: snapshot.metrics.sorted(),
            rows: snapshot.rows
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let data = (try? encoder.encode(payload)) ?? Data()
        let digest = SHA256.hash(data: data)
        return digest.map { String(format: "%02x", $0) }.joined()
    }

    private nonisolated struct DigestPayload: Encodable {
        var timeZone: String
        var windowDays: Int
        var metrics: [String]
        var rows: [String: [String: JSONValue]]

        private nonisolated enum CodingKeys: String, CodingKey {
            case metrics, rows
            case timeZone = "time_zone"
            case windowDays = "window_days"
        }
    }

    /// Builds the wire upload payload for one local snapshot.
    nonisolated static func uploadRequest(for snapshot: HealthSnapshot) -> HealthOfflineCache.SummaryUploadRequest {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return HealthOfflineCache.SummaryUploadRequest(
            asOf: formatter.string(from: snapshot.asOf),
            timeZone: snapshot.timeZone ?? TimeZone.current.identifier,
            windowDays: snapshot.windowDays,
            metrics: snapshot.metrics,
            rows: snapshot.rows
        )
    }

    /// Fetches the authoritative settings from the hub for the active scope and reconciles local state.
    func refreshSettings(model: AppModel) async {
        await load()
        guard visible(model: model), let targetScope = scope(for: model),
              let transport = resolveTransport(targetScope) else { return }
        let startForgetAll = forgetAllEpoch
        do {
            let response = try await transport.fetchSettings()
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            var entry = state.entry(for: targetScope) ?? HealthOfflineCacheScopeState(group: targetScope.group, hubID: targetScope.hubID)
            entry.enabled = response.enabled
            entry.revision = response.revision
            if !response.enabled {
                entry.pendingUpload = false
                entry.lastUploadedSHA256 = nil
                entry.lastUploadedAsOf = nil
                entry.nextRetryAt = nil
                entry.consecutiveFailures = 0
            }
            state.upsert(entry)
            enqueueSave()
            await flushPersistence()
            devicesScope = targetScope
            cachedDevices = response.devices
            if errorScope == targetScope {
                lastError = nil
                errorScope = nil
            }
        } catch {
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            errorScope = targetScope
            lastError = error.localizedDescription
        }
    }

    /// Toggles the opt-in offline cache setting on the hub (with revision conflict retry once) and triggers
    /// an immediate upload when enabled.
    func setEnabled(_ enabled: Bool, model: AppModel) async {
        await load()
        guard !changing, visible(model: model), let targetScope = scope(for: model),
              let transport = resolveTransport(targetScope) else { return }
        changing = true
        errorScope = targetScope
        lastError = nil
        let startForgetAll = forgetAllEpoch
        defer { changing = false }

        do {
            let initialRevision = state.entry(for: targetScope)?.revision ?? 0
            let updated: HealthOfflineCache.SettingsUpdateResponse
            do {
                updated = try await transport.updateSettings(enabled, initialRevision)
            } catch let apiErr as APIError where apiErr.status == 409 && apiErr.fields["code"] == "revision_conflict" {
                let latest = try await transport.fetchSettings()
                guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
                updated = try await transport.updateSettings(enabled, latest.revision)
            }
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            var entry = state.entry(for: targetScope) ?? HealthOfflineCacheScopeState(group: targetScope.group, hubID: targetScope.hubID)
            entry.enabled = updated.enabled
            entry.revision = updated.revision
            if !updated.enabled {
                entry.pendingUpload = false
                entry.lastUploadedSHA256 = nil
                entry.lastUploadedAsOf = nil
                entry.nextRetryAt = nil
                entry.consecutiveFailures = 0
                devicesScope = targetScope
                cachedDevices = []
            } else {
                entry.pendingUpload = true
                entry.nextRetryAt = nil
            }
            state.upsert(entry)
            enqueueSave()
            await flushPersistence()
            if updated.enabled, isHealthSourceEnabled(), let snapshot = await snapshotStore.load() {
                _ = await syncIfNeeded(snapshot, scope: targetScope, ignoreBackoff: true)
            }
            await refreshSettings(model: model)
        } catch {
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            errorScope = targetScope
            lastError = error.localizedDescription
        }
    }

    /// Clears cached snapshots on the hub and refreshes displayed metadata.
    func clearCache(model: AppModel) async {
        await load()
        guard !clearing, visible(model: model), let targetScope = scope(for: model),
              let transport = resolveTransport(targetScope) else { return }
        clearing = true
        errorScope = targetScope
        lastError = nil
        let startForgetAll = forgetAllEpoch
        defer { clearing = false }
        do {
            _ = try await transport.deleteCache(nil)
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            if var entry = state.entry(for: targetScope) {
                entry.lastUploadedSHA256 = nil
                entry.lastUploadedAsOf = nil
                entry.pendingUpload = false
                state.upsert(entry)
                enqueueSave()
                await flushPersistence()
            }
            devicesScope = targetScope
            cachedDevices = []
            await refreshSettings(model: model)
        } catch {
            guard forgetAllEpoch == startForgetAll, scope(for: model) == targetScope else { return }
            errorScope = targetScope
            lastError = error.localizedDescription
        }
    }

    /// Uploads `snapshot` to the Manager if this device is an iPhone, Apple Health source is enabled,
    /// the target `HubScope` has offline caching opted in, and the content digest changed (or needs refresh).
    ///
    /// Wraps the upload in a `BackgroundTaskLease` and a bounded timeout (default 8s) so HealthKit
    /// background observer callbacks can `await` completion before calling `done.call()`.
    @discardableResult
    func syncIfNeeded(
        _ snapshot: HealthSnapshot,
        scope explicitScope: HealthHubScope? = nil,
        timeout: TimeInterval = defaultBackgroundTimeout,
        ignoreBackoff: Bool = false
    ) async -> Bool {
        await load()
        guard isPhone(), isHealthSourceEnabled() else { return false }
        guard let targetScope = explicitScope ?? resolveActiveScope() else { return false }
        guard let initialEntry = state.entry(for: targetScope), initialEntry.enabled else { return false }
        guard inFlightUploadScope != targetScope else { return false }

        let now = nowProvider()
        if !ignoreBackoff, let nextRetry = initialEntry.nextRetryAt, now < nextRetry {
            return false
        }

        let digest = Self.contentSHA256(for: snapshot)
        if !initialEntry.pendingUpload,
           initialEntry.lastUploadedSHA256 == digest,
           let lastAsOf = initialEntry.lastUploadedAsOf,
           snapshot.asOf.timeIntervalSince(lastAsOf) < Self.unchangedRefreshInterval {
            return false
        }

        guard let transport = resolveTransport(targetScope) else {
            if var latest = state.entry(for: targetScope), latest.enabled, isHealthSourceEnabled() {
                latest.pendingUpload = true
                state.upsert(latest)
                enqueueSave()
                await flushPersistence()
            }
            return false
        }

        inFlightUploadScope = targetScope
        let startForgetAll = forgetAllEpoch
        let startHealthDisabled = healthDisabledEpoch
        let endLease = beginBackgroundLease("health-offline-cache-sync")
        defer {
            inFlightUploadScope = nil
            endLease()
        }

        let payload = Self.uploadRequest(for: snapshot)
        let outcome = await Self.runWithTimeout(seconds: max(timeout, 0.1)) {
            try await transport.uploadSummary(payload)
        }

        // Re-fetch live state after awaiting network I/O so concurrent disable, forget, or
        // Health-off transitions are never overwritten by a stale pre-await copy.
        let healthDisabledDuringUpload = !isHealthSourceEnabled() || healthDisabledEpoch != startHealthDisabled
        if healthDisabledDuringUpload {
            if case .success = outcome {
                _ = try? await transport.deleteCache("self")
            }
            return false
        }
        guard forgetAllEpoch == startForgetAll,
              var latest = state.entry(for: targetScope),
              latest.enabled else {
            return false
        }

        switch outcome {
        case .success(let resp):
            latest.lastUploadedAsOf = snapshot.asOf
            latest.lastUploadedSHA256 = digest
            latest.pendingUpload = false
            latest.nextRetryAt = nil
            latest.consecutiveFailures = 0
            state.upsert(latest)
            enqueueSave()
            await flushPersistence()
            Self.log.info("health offline cache synced (metrics=\(resp.metricsCount, privacy: .public) bytes=\(resp.payloadBytes, privacy: .public) unchanged=\(resp.unchanged, privacy: .public))")
            return true

        case .failure(let error):
            if let apiErr = error as? APIError,
               apiErr.status == 409,
               apiErr.fields["code"] == "offline_cache_disabled" {
                latest.enabled = false
                latest.pendingUpload = false
                latest.lastUploadedSHA256 = nil
                latest.lastUploadedAsOf = nil
                latest.nextRetryAt = nil
                latest.consecutiveFailures = 0
                state.upsert(latest)
                enqueueSave()
                await flushPersistence()
                Self.log.info("health offline cache disabled on server; synced local toggle off")
                return false
            }
            latest.pendingUpload = true
            latest.consecutiveFailures += 1
            let backoffSeconds = min(pow(2.0, Double(min(latest.consecutiveFailures, 6))) * 15.0, 15 * 60.0)
            latest.nextRetryAt = now.addingTimeInterval(backoffSeconds)
            state.upsert(latest)
            enqueueSave()
            await flushPersistence()
            Self.log.error("health offline cache upload deferred: \(error.localizedDescription, privacy: .public)")
            return false
        }
    }

    /// Loads the latest on-disk summary snapshot and uploads it if eligible and changed.
    static func syncCurrentSnapshot() async {
        if let snapshot = await HealthSnapshotStore.shared.load() {
            _ = await shared.syncIfNeeded(snapshot)
        }
    }

    /// Independent foreground / reconnect retry entry point mounted on `.active` and `AppModel.didConnect`.
    /// Retries pending uploads without waiting for the next HealthKit observer wake.
    @discardableResult
    func retryPending(model: AppModel) async -> Bool {
        await load()
        guard isPhone(), isHealthSourceEnabled(), visible(model: model),
              let targetScope = scope(for: model),
              let entry = state.entry(for: targetScope), entry.enabled else {
            return false
        }
        guard let snapshot = await snapshotStore.load() else { return false }
        return await syncIfNeeded(snapshot, scope: targetScope, ignoreBackoff: true)
    }

    /// Called when the user turns off `PhoneDataSource.health.isEnabled` on this iPhone:
    /// immediately asks the hub to delete this device's cached snapshot (`?credential_id=self`).
    func handleHealthSourceDisabled(model: AppModel) async {
        healthDisabledEpoch &+= 1
        await load()
        guard isPhone() else { return }
        guard let targetScope = scope(for: model) ?? resolveActiveScope() else { return }
        if var entry = state.entry(for: targetScope) {
            entry.pendingUpload = false
            entry.lastUploadedSHA256 = nil
            entry.lastUploadedAsOf = nil
            entry.nextRetryAt = nil
            state.upsert(entry)
            enqueueSave()
            await flushPersistence()
        }
        guard let transport = resolveTransport(targetScope) else { return }
        _ = try? await transport.deleteCache("self")
    }

    private static func scopeMatches(_ scope: HealthHubScope?, groups: Set<String>, hubID: String?) -> Bool {
        guard let scope, groups.contains(scope.group) else { return false }
        if let hubID, !hubID.isEmpty {
            return scope.hubID == hubID
        }
        return true
    }

    func forgetGroups(_ groups: Set<String>, removingHubID: String? = nil) {
        guard !groups.isEmpty else { return }
        if Self.scopeMatches(devicesScope, groups: groups, hubID: removingHubID) {
            cachedDevices = []
            devicesScope = nil
        }
        if Self.scopeMatches(errorScope, groups: groups, hubID: removingHubID) {
            lastError = nil
            errorScope = nil
        }
        if loaded {
            state.remove(groups: groups, hubID: removingHubID)
            enqueueSave()
            return
        }
        pendingForgotten.append((groups: groups, hubID: removingHubID))
        let startForgetAll = forgetAllEpoch
        let previous = persistTask
        let store = self.store
        persistTask = Task { @MainActor [weak self] in
            await previous?.value
            guard let self, self.forgetAllEpoch == startForgetAll else { return }
            if !self.loaded {
                var disk = await store.load()
                guard self.forgetAllEpoch == startForgetAll else { return }
                if !self.loaded {
                    for item in self.pendingForgotten {
                        disk.remove(groups: item.groups, hubID: item.hubID)
                    }
                    self.pendingForgotten.removeAll()
                    self.state = disk
                    self.loaded = true
                }
            }
            guard self.forgetAllEpoch == startForgetAll else { return }
            self.state.remove(groups: groups, hubID: removingHubID)
            let snapshot = self.state
            _ = await store.save(snapshot)
        }
    }

    func forgetAll() {
        forgetAllEpoch &+= 1
        pendingForgotten.removeAll()
        loaded = true
        state = HealthOfflineCacheSyncState()
        cachedDevices = []
        devicesScope = nil
        lastError = nil
        errorScope = nil
        let previous = persistTask
        let store = self.store
        persistTask = Task {
            await previous?.value
            await store.remove()
        }
    }

    private nonisolated enum TimedOutcome<T: Sendable>: Sendable {
        case success(T)
        case failure(Error)
    }

    private nonisolated struct TimeoutError: LocalizedError {
        var errorDescription: String? { "Health offline cache upload timed out." }
    }

    private nonisolated static func runWithTimeout<T: Sendable>(
        seconds: TimeInterval,
        operation: @escaping @Sendable () async throws -> T
    ) async -> TimedOutcome<T> {
        await withTaskGroup(of: TimedOutcome<T>.self) { group in
            group.addTask {
                do {
                    return .success(try await operation())
                } catch {
                    return .failure(error)
                }
            }
            group.addTask {
                try? await Task.sleep(nanoseconds: UInt64(max(seconds, 0.05) * 1_000_000_000))
                return .failure(TimeoutError())
            }
            let first = await group.next() ?? .failure(TimeoutError())
            group.cancelAll()
            return first
        }
    }
}
#endif
