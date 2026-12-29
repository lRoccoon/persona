import Foundation
import os
import PersonaWire

/// A strongly typed `UserDefaults` preference key holding its storage key name, default value, and typed codec.
///
/// Centralizing keys as `PrefKey<Value>` definitions eliminates repeated string literals, silent typo risk, and
/// divergent default values across views and services. Use `UserDefaults.pref(_:)`, `UserDefaults.setPref(_:for:)`,
/// `UserDefaults.removePref(_:)`, or `@StoredValue(.someKey)` in SwiftUI views.
nonisolated struct PrefKey<Value: Equatable & Sendable>: Sendable {
    let name: String
    let defaultValue: Value
    let readRaw: @Sendable (UserDefaults) -> Value
    let writeRaw: @Sendable (UserDefaults, Value) -> Void

    init(
        _ name: String,
        default defaultValue: Value,
        read: @escaping @Sendable (UserDefaults) -> Value,
        write: @escaping @Sendable (UserDefaults, Value) -> Void
    ) {
        self.name = name
        self.defaultValue = defaultValue
        self.readRaw = read
        self.writeRaw = write
    }
}

// Booleans and numbers use `bool(forKey:)`, `integer(forKey:)`, and `double(forKey:)` when the key exists, matching
// `@StoredValue`: launch arguments live as strings in `UserDefaults.argumentDomain` ("-flag YES"),
// which `as? Bool` would silently turn into the default (#2147).
nonisolated extension PrefKey where Value == Bool {
    init(_ name: String, default defaultValue: Bool = false) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.bool(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Int {
    init(_ name: String, default defaultValue: Int = 0) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.integer(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Double {
    init(_ name: String, default defaultValue: Double = 0) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.double(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == String {
    init(_ name: String, default defaultValue: String = "") {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == [String] {
    init(_ name: String, default defaultValue: [String] = []) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.stringArray(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Data {
    init(_ name: String, default defaultValue: Data = Data()) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.data(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Bool? {
    init(_ name: String, default defaultValue: Bool? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.bool(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Int? {
    init(_ name: String, default defaultValue: Int? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.integer(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Double? {
    init(_ name: String, default defaultValue: Double? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.double(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == String? {
    init(_ name: String, default defaultValue: String? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == [String]? {
    init(_ name: String, default defaultValue: [String]? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.stringArray(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Data? {
    init(_ name: String, default defaultValue: Data? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.data(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value: RawRepresentable, Value.RawValue == String {
    init(_ name: String, default defaultValue: Value) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name).flatMap(Value.init(rawValue:)) ?? defaultValue },
            write: { $0.set($1.rawValue, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value: RawRepresentable, Value.RawValue == Int {
    init(_ name: String, default defaultValue: Value) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : Value(rawValue: $0.integer(forKey: name)) ?? defaultValue },
            write: { $0.set($1.rawValue, forKey: name) }
        )
    }
}

nonisolated extension PrefKey {
    static func optionalRaw<Raw: RawRepresentable & Equatable & Sendable>(
        _ name: String,
        default defaultValue: Raw? = nil
    ) -> PrefKey<Raw?> where Value == Raw?, Raw.RawValue == String {
        PrefKey<Raw?>(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name).flatMap(Raw.init(rawValue:)) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value.rawValue, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }

    static func optionalRaw<Raw: RawRepresentable & Equatable & Sendable>(
        _ name: String,
        default defaultValue: Raw? = nil
    ) -> PrefKey<Raw?> where Value == Raw?, Raw.RawValue == Int {
        PrefKey<Raw?>(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : Raw(rawValue: $0.integer(forKey: name)) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value.rawValue, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

// MARK: - Typed, change-guarded UserDefaults access

nonisolated extension UserDefaults {
    /// Reads the typed preference value or its declared default when unset.
    func pref<Value>(_ key: PrefKey<Value>) -> Value {
        key.readRaw(self)
    }

    /// Returns whether any value is currently stored or overridden for `key`.
    func hasPref<Value>(_ key: PrefKey<Value>) -> Bool {
        object(forKey: key.name) != nil
    }

    /// Writes `value` only when it differs from the current value (or when `UserDefaults.argumentDomain` overrides
    /// `key`, matching `StoredValueBox.set` so UI-test launch arguments do not leave stale persisted values behind,
    /// #4206). Avoiding redundant writes prevents unnecessary `UserDefaults.didChangeNotification` broadcasts and
    /// preferences-daemon IPC (docs/apple/performance.md, P2).
    ///
    /// - Returns: `true` when a write occurred; `false` when the value was already unchanged.
    @discardableResult
    func setPref<Value>(_ value: Value, for key: PrefKey<Value>) -> Bool {
        let overridden = volatileDomain(forName: UserDefaults.argumentDomain)[key.name] != nil
        guard overridden || key.readRaw(self) != value else { return false }
        key.writeRaw(self, value)
        return true
    }

    /// Removes `key` only when it is currently present.
    ///
    /// - Returns: `true` when a removal occurred; `false` when the key was already absent.
    @discardableResult
    func removePref<Value>(_ key: PrefKey<Value>) -> Bool {
        guard object(forKey: key.name) != nil else { return false }
        removeObject(forKey: key.name)
        return true
    }
}

// MARK: - Smooth JSON-blob migration from UserDefaults to StateCache

nonisolated enum StateCacheMigrationError: Error, Equatable, Sendable {
    case corruptData
}

/// Bridges legacy `UserDefaults` JSON blobs into `StateCache` files with one-time, crash-safe migration, legacy key
/// cleanup, change-guarded writes, and an in-flight write-through buffer so immediate synchronous reads observe
/// queued off-main `CacheWrites` without blocking the main actor (docs/apple/performance.md, P1 & P2).
nonisolated enum StateCacheMigration {
    private static let suiteFolderMarkerKey = "_persona.stateCacheSuiteFolder"

    private enum PendingEntry: Sendable {
        case data(Data, generation: UInt64)
        case removed(generation: UInt64)

        var generation: UInt64 {
            switch self {
            case .data(_, let generation), .removed(let generation): generation
            }
        }
    }

    private struct BufferState: Sendable {
        var nextGeneration: UInt64 = 1
        var pending: [String: PendingEntry] = [:]
        var lastSavedBytes: [String: Data] = [:]
    }

    private static let buffer = OSAllocatedUnfairLock(initialState: BufferState())

    /// Resolves the `StateCache` directory:
    /// - Explicit `folder` wins (e.g. `AppModel.stateFolder` in tests).
    /// - `UserDefaults.standard` maps to `nil` (the default `Caches/state/` directory).
    /// - An isolated `UserDefaults(suiteName:)` gets a dedicated per-suite temporary folder so parallel unit tests
    ///   using separate suites never collide or pollute the default cache directory.
    static func resolvedFolder(for defaults: UserDefaults, explicit: URL? = nil) -> URL? {
        if let explicit { return explicit }
        if defaults === UserDefaults.standard { return nil }
        let suiteID: String
        if let existing = defaults.string(forKey: suiteFolderMarkerKey), !existing.isEmpty {
            suiteID = existing
        } else {
            let fresh = UUID().uuidString
            defaults.set(fresh, forKey: suiteFolderMarkerKey)
            suiteID = fresh
        }
        return FileManager.default.temporaryDirectory
            .appending(path: "persona-state-cache-suites", directoryHint: .isDirectory)
            .appending(path: suiteID, directoryHint: .isDirectory)
    }

    private static func fileURL(_ cacheName: String, in folder: URL?) -> URL? {
        guard let dir = folder ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first?.appending(path: "state")
        else { return nil }
        let safe = String(cacheName.map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" })
        return dir.appending(path: safe + ".json")
    }

    private static func bufferKey(_ cacheName: String, in folder: URL?) -> String {
        "\(folder?.path ?? "<default>")|\(cacheName)"
    }

    private static func removeLegacyKeys(_ legacyKeys: [String], from defaults: UserDefaults) {
        for key in legacyKeys where defaults.object(forKey: key) != nil {
            defaults.removeObject(forKey: key)
        }
    }

    /// Loads `cacheName` from `StateCache`, migrating once from the first readable legacy `UserDefaults` key when
    /// `StateCache` does not yet have a value. Returns `nil` when neither store holds a valid value.
    static func loadOrMigrate<T: Codable & Sendable>(
        cacheName: String,
        as type: T.Type = T.self,
        legacyKeys: [String],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let key = bufferKey(cacheName, in: targetFolder)

        if let pending = buffer.withLock({ $0.pending[key] }) {
            switch pending {
            case .removed:
                return nil
            case .data(let data, _):
                return try? JSON.decoder.decode(T.self, from: data)
            }
        }

        if let cached = StateCache.load(cacheName, as: T.self, in: targetFolder) {
            removeLegacyKeys(legacyKeys, from: defaults)
            return cached
        }

        for legacyKey in legacyKeys {
            guard let data = defaults.data(forKey: legacyKey),
                  let decoded = try? legacyDecoder.decode(T.self, from: data) else { continue }
            persistMigrated(decoded, cacheName: cacheName, legacyKeys: legacyKeys, defaults: defaults, folder: targetFolder, key: key)
            return decoded
        }
        return nil
    }

    /// Throwing variant of `loadOrMigrate` for callers where unreadable/corrupt stored data must surface an error
    /// rather than silently falling back to an empty default (for example `InboxHandOffMemory.readEntries()`).
    static func loadOrMigrateThrowing<T: Codable & Sendable>(
        cacheName: String,
        as type: T.Type = T.self,
        legacyKeys: [String],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) throws -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let key = bufferKey(cacheName, in: targetFolder)

        if let pending = buffer.withLock({ $0.pending[key] }) {
            switch pending {
            case .removed:
                return nil
            case .data(let data, _):
                return try JSON.decoder.decode(T.self, from: data)
            }
        }

        if let cached = StateCache.load(cacheName, as: T.self, in: targetFolder) {
            removeLegacyKeys(legacyKeys, from: defaults)
            return cached
        }

        if let url = fileURL(cacheName, in: targetFolder), FileManager.default.fileExists(atPath: url.path) {
            throw StateCacheMigrationError.corruptData
        }

        for legacyKey in legacyKeys where defaults.object(forKey: legacyKey) != nil {
            guard let data = defaults.data(forKey: legacyKey) else {
                throw StateCacheMigrationError.corruptData
            }
            let decoded: T
            do {
                decoded = try legacyDecoder.decode(T.self, from: data)
            } catch {
                throw StateCacheMigrationError.corruptData
            }
            persistMigrated(decoded, cacheName: cacheName, legacyKeys: legacyKeys, defaults: defaults, folder: targetFolder, key: key)
            return decoded
        }
        return nil
    }

    /// Persists the migrated payload to `StateCache` synchronously once and removes legacy `UserDefaults` keys only
    /// after confirming the written cache file decodes back cleanly.
    private static func persistMigrated<T: Codable & Sendable>(
        _ value: T,
        cacheName: String,
        legacyKeys: [String],
        defaults: UserDefaults,
        folder: URL?,
        key: String
    ) {
        StateCache.saveNow(cacheName, value, in: folder)
        guard StateCache.load(cacheName, as: T.self, in: folder) != nil else { return }
        if let encoded = try? CacheWrites.encoder.encode(value) {
            buffer.withLock { $0.lastSavedBytes[key] = encoded }
        }
        removeLegacyKeys(legacyKeys, from: defaults)
    }

    /// Saves `value` to `StateCache`, skipping identical JSON payloads and removing any remaining legacy `UserDefaults`
    /// keys. Writes run asynchronously on `CacheWrites` by default while remaining immediately visible to subsequent
    /// `loadOrMigrate` calls through the in-flight write-through buffer.
    ///
    /// - Returns: `true` when a new payload was written/queued; `false` when the encoded payload was unchanged.
    @discardableResult
    static func save<T: Encodable & Sendable>(
        _ value: T,
        cacheName: String,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        synchronous: Bool = false
    ) -> Bool {
        guard let encoded = try? CacheWrites.encoder.encode(value) else { return false }
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let key = bufferKey(cacheName, in: targetFolder)
        removeLegacyKeys(legacyKeys, from: defaults)

        let writeToken: UInt64? = buffer.withLock { state in
            if state.lastSavedBytes[key] == encoded {
                if case .removed = state.pending[key] {
                    // A remove was queued since the last identical save; must re-save.
                } else if let url = fileURL(cacheName, in: targetFolder),
                          state.pending[key] != nil || FileManager.default.fileExists(atPath: url.path) {
                    return nil
                }
            }
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.lastSavedBytes[key] = encoded
            if !synchronous {
                state.pending[key] = .data(encoded, generation: gen)
            } else {
                state.pending.removeValue(forKey: key)
            }
            return gen
        }

        guard let generation = writeToken else { return false }

        if synchronous {
            StateCache.saveNow(cacheName, value, in: targetFolder)
        } else {
            StateCache.saveIfChanged(cacheName, value, in: targetFolder)
            CacheWrites.enqueue {
                buffer.withLock { state in
                    if state.pending[key]?.generation == generation {
                        state.pending.removeValue(forKey: key)
                    }
                }
            }
        }
        return true
    }

    /// Removes `cacheName` from `StateCache` and deletes any legacy `UserDefaults` keys.
    static func remove(
        cacheName: String,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        synchronous: Bool = false
    ) {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let key = bufferKey(cacheName, in: targetFolder)
        removeLegacyKeys(legacyKeys, from: defaults)

        let generation: UInt64 = buffer.withLock { state in
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.lastSavedBytes.removeValue(forKey: key)
            if synchronous {
                state.pending.removeValue(forKey: key)
            } else {
                state.pending[key] = .removed(generation: gen)
            }
            return gen
        }

        if synchronous {
            if let url = fileURL(cacheName, in: targetFolder) {
                try? FileManager.default.removeItem(at: url)
            }
        } else {
            StateCache.removeInWriteOrder(cacheName, in: targetFolder)
            CacheWrites.enqueue {
                buffer.withLock { state in
                    if state.pending[key]?.generation == generation {
                        state.pending.removeValue(forKey: key)
                    }
                }
            }
        }
    }
}
