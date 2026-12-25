import Foundation

/// A verified hub identity within a hub group (`group` + `hubID`), matching `WorkoutReports.HubScope`.
nonisolated struct HealthHubScope: Hashable, Codable, Sendable {
    let group: String
    let hubID: String
}

/// Persisted Health module eligibility for one verified hub scope.
nonisolated struct HealthBackgroundEligibilityEntry: Codable, Equatable, Sendable {
    var group: String
    var hubID: String
    var healthModuleEnabled: Bool
    var updatedAt: Date

    var scope: HealthHubScope {
        HealthHubScope(group: group, hubID: hubID)
    }
}

/// On-disk state for `HealthBackgroundEligibility`.
nonisolated struct HealthBackgroundEligibilityState: Codable, Equatable, Sendable {
    var activeGroup: String = ""
    var activeHubID: String? = nil
    var entries: [HealthBackgroundEligibilityEntry] = []

    func entry(for scope: HealthHubScope) -> HealthBackgroundEligibilityEntry? {
        entries.first { $0.scope == scope }
    }
}

/// Actor-isolated disk store for `Application Support/health-snapshot/eligibility.json`.
/// Uses `completeUntilFirstUserAuthentication` and excludes the file from backups so background
/// HealthKit wakes can verify eligibility before the UI or WebSocket reconnects.
actor HealthBackgroundEligibilityStore {
    static let shared = HealthBackgroundEligibilityStore()

    let directory: URL
    private let fileURL: URL
    private let files = FileManager.default

    init(directory: URL = URL.applicationSupportDirectory.appending(path: "health-snapshot", directoryHint: .isDirectory)) {
        self.directory = directory
        self.fileURL = directory.appending(path: "eligibility.json")
    }

    func load() -> HealthBackgroundEligibilityState? {
        guard let data = files.contents(atPath: fileURL.path) else { return nil }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try? decoder.decode(HealthBackgroundEligibilityState.self, from: data)
    }

    @discardableResult
    func save(_ state: HealthBackgroundEligibilityState) -> Bool {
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

/// Decouples durable background Health observation eligibility from the transient foreground WebSocket
/// handshake (`AppModel.loadsHealth` / `HubLink.currentFeatures`).
///
/// - Enabled only when a verified `hello` for `(group, hubID)` includes `modules` and `module.health`.
/// - Revoked only on:
///   1. an explicit verified `hello` for the same scope that does not grant Health,
///   2. unpairing / removing the hub or group, or
///   3. disabling the local `PhoneDataSource.health.isEnabled` toggle.
/// - Never revoked when sockets suspend on background transitions (`suspendLinks`), during transient
///   disconnects, or on cold background launches before `hello` arrives.
@MainActor
final class HealthBackgroundEligibility {
    static let shared = HealthBackgroundEligibility()

    private static let defaultsMirrorKey = "health.backgroundEligibility.v1"

    private let store: HealthBackgroundEligibilityStore
    private let defaults: UserDefaults
    private let mirrorKey: String
    private let isLocalHealthEnabled: () -> Bool
    private var state: HealthBackgroundEligibilityState
    private var persistTask: Task<Void, Never>?
    private var revision: UInt64 = 0

    init(
        store: HealthBackgroundEligibilityStore = .shared,
        defaults: UserDefaults = .standard,
        mirrorKey: String = HealthBackgroundEligibility.defaultsMirrorKey,
        isLocalHealthEnabled: @escaping () -> Bool = { PhoneDataSource.health.isEnabled }
    ) {
        self.store = store
        self.defaults = defaults
        self.mirrorKey = mirrorKey
        self.isLocalHealthEnabled = isLocalHealthEnabled
        self.state = Self.decodeMirror(from: defaults, key: mirrorKey) ?? HealthBackgroundEligibilityState()
    }

    convenience init(
        directory: URL,
        defaults: UserDefaults = .standard,
        mirrorKey: String = HealthBackgroundEligibility.defaultsMirrorKey,
        isLocalHealthEnabled: @escaping () -> Bool = { PhoneDataSource.health.isEnabled }
    ) {
        self.init(
            store: HealthBackgroundEligibilityStore(directory: directory),
            defaults: defaults,
            mirrorKey: mirrorKey,
            isLocalHealthEnabled: isLocalHealthEnabled
        )
    }

    /// Loads the authoritative on-disk eligibility file (`eligibility.json`) when no newer in-memory
    /// mutation has occurred, keeping cold launches consistent even if `UserDefaults` was cleared.
    func loadFromDisk() async {
        let startRevision = revision
        guard let loaded = await store.load(), revision == startRevision else { return }
        state = loaded
        writeMirror(loaded)
    }

    /// Awaits any in-flight asynchronous write to `eligibility.json` (used by tests).
    func flushPersistence() async {
        await persistTask?.value
    }

    func snapshot() -> HealthBackgroundEligibilityState {
        state
    }

    /// The currently active verified scope if it is durably eligible for background Health observation
    /// and the local Apple Health data source switch is enabled.
    var activeEligibleScope: HealthHubScope? {
        guard isLocalHealthEnabled(), let scope = resolvedActiveScope() else { return nil }
        return isScopeGranted(scope) ? scope : nil
    }

    /// Whether background Health observers and local snapshot refreshes are allowed for the active hub.
    var isEligibleForActiveScope: Bool {
        activeEligibleScope != nil
    }

    /// Whether a specific `(group, hubID)` scope is durably eligible and the local Health switch is on.
    func isEligible(scope: HealthHubScope) -> Bool {
        guard isLocalHealthEnabled() else { return false }
        return isScopeGranted(scope)
    }

    /// Records the module grants from a verified, authenticated `hello`.
    /// Transient socket disconnects never call this method, so background eligibility survives `suspendLinks()`.
    func recordHello(
        group: String,
        hubID: String?,
        features: Set<String>,
        isActiveHub: Bool,
        isDemo: Bool = false,
        now: Date = Date()
    ) {
        if isDemo {
            if isActiveHub {
                state.activeGroup = group
                state.activeHubID = nil
                persist()
            }
            return
        }
        guard let trimmed = hubID?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            if isActiveHub {
                state.activeGroup = group
                state.activeHubID = nil
                persist()
            }
            return
        }
        let scope = HealthHubScope(group: group, hubID: trimmed)
        let enabled = features.loadsHealth
        if enabled {
            upsert(HealthBackgroundEligibilityEntry(group: group, hubID: trimmed, healthModuleEnabled: true, updatedAt: now))
        } else if features.contains("modules") || state.entry(for: scope) != nil {
            upsert(HealthBackgroundEligibilityEntry(group: group, hubID: trimmed, healthModuleEnabled: false, updatedAt: now))
        }
        if isActiveHub {
            state.activeGroup = group
            state.activeHubID = trimmed
        }
        persist()
    }

    /// Updates which hub scope is active when switching hub groups.
    /// Does not grant eligibility to an unverified or previously disabled hub.
    func selectActiveHub(group: String, hubID: String?, isDemo: Bool = false) {
        state.activeGroup = group
        if isDemo {
            state.activeHubID = nil
        } else if let trimmed = hubID?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
            state.activeHubID = trimmed
        } else {
            let groupEntries = state.entries.filter { $0.group == group }
            state.activeHubID = groupEntries.count == 1 ? groupEntries[0].hubID : nil
        }
        persist()
    }

    /// Revokes persisted eligibility when a hub or group is disconnected/removed.
    func forgetGroups(_ groups: Set<String>, removingHubID: String? = nil) {
        guard !groups.isEmpty else { return }
        let trimmedRemoving = removingHubID?.trimmingCharacters(in: .whitespacesAndNewlines)
        state.entries.removeAll { entry in
            guard groups.contains(entry.group) else { return false }
            if let trimmedRemoving, !trimmedRemoving.isEmpty {
                return entry.hubID == trimmedRemoving
            }
            return true
        }
        if groups.contains(state.activeGroup) {
            if let trimmedRemoving, !trimmedRemoving.isEmpty {
                if state.activeHubID == trimmedRemoving {
                    state.activeHubID = nil
                }
            } else {
                state.activeHubID = nil
            }
        }
        persist()
    }

    /// Clears all persisted eligibility when the user unpairs / signs out.
    func forgetAll() {
        revision &+= 1
        state = HealthBackgroundEligibilityState()
        defaults.removeObject(forKey: mirrorKey)
        let previous = persistTask
        let store = self.store
        persistTask = Task {
            await previous?.value
            await store.remove()
        }
    }

    /// Explicitly revokes eligibility for the active scope when the local Health data source toggle is turned off.
    func revokeActiveScope(now: Date = Date()) {
        guard let scope = resolvedActiveScope() else { return }
        upsert(HealthBackgroundEligibilityEntry(group: scope.group, hubID: scope.hubID, healthModuleEnabled: false, updatedAt: now))
        persist()
    }

    private func resolvedActiveScope() -> HealthHubScope? {
        guard let activeHubID = state.activeHubID?.trimmingCharacters(in: .whitespacesAndNewlines),
              !activeHubID.isEmpty else { return nil }
        return HealthHubScope(group: state.activeGroup, hubID: activeHubID)
    }

    private func isScopeGranted(_ scope: HealthHubScope) -> Bool {
        state.entry(for: scope)?.healthModuleEnabled == true
    }

    private func upsert(_ entry: HealthBackgroundEligibilityEntry) {
        if let index = state.entries.firstIndex(where: { $0.scope == entry.scope }) {
            state.entries[index] = entry
        } else {
            state.entries.append(entry)
        }
    }

    private func persist() {
        revision &+= 1
        let snapshot = state
        writeMirror(snapshot)
        let previous = persistTask
        let store = self.store
        persistTask = Task {
            await previous?.value
            await store.save(snapshot)
        }
    }

    private func writeMirror(_ snapshot: HealthBackgroundEligibilityState) {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        if let data = try? encoder.encode(snapshot) {
            defaults.set(data, forKey: mirrorKey)
        }
    }

    private static func decodeMirror(from defaults: UserDefaults, key: String) -> HealthBackgroundEligibilityState? {
        guard let data = defaults.data(forKey: key) else { return nil }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try? decoder.decode(HealthBackgroundEligibilityState.self, from: data)
    }
}
