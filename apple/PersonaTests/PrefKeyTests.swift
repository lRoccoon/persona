import Foundation
import os
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct PrefKeyTests {
    private enum SampleMode: String, Equatable, Sendable {
        case auto
        case compact
        case full
    }

    private enum SampleLevel: Int, Equatable, Sendable {
        case low = 1
        case high = 2
    }

    private struct SampleBlob: Codable, Equatable, Sendable {
        var id: String
        var count: Int
        var updatedAt: Date
    }

    private func makeSuite() -> (UserDefaults, String) {
        let name = "PrefKeyTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    private func makeTempFolder() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "PrefKeyTests-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - PrefKey typed defaults & round-trips

    @Test func typedDefaultsAndRoundTripsWorkForAllSupportedValueTypes() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let boolKey = PrefKey<Bool>("test.bool", default: true)
        let intKey = PrefKey<Int>("test.int", default: 7)
        let doubleKey = PrefKey<Double>("test.double", default: 2.5)
        let stringKey = PrefKey<String>("test.string", default: "fallback")
        let arrayKey = PrefKey<[String]>("test.array", default: ["a"])
        let dataKey = PrefKey<Data>("test.data", default: Data([1, 2]))
        let modeKey = PrefKey<SampleMode>("test.mode", default: .auto)
        let levelKey = PrefKey<SampleLevel>("test.level", default: .low)
        let optStringKey = PrefKey<String?>("test.optString")
        let optIntKey = PrefKey<Int?>("test.optInt")
        let optDoubleKey = PrefKey<Double?>("test.optDouble")
        let optBoolKey = PrefKey<Bool?>("test.optBool")
        let optModeKey = PrefKey<SampleMode?>.optionalRaw("test.optMode")
        let optLevelKey = PrefKey<SampleLevel?>.optionalRaw("test.optLevel")

        // Defaults when absent
        #expect(defaults.pref(boolKey) == true)
        #expect(defaults.pref(intKey) == 7)
        #expect(defaults.pref(doubleKey) == 2.5)
        #expect(defaults.pref(stringKey) == "fallback")
        #expect(defaults.pref(arrayKey) == ["a"])
        #expect(defaults.pref(dataKey) == Data([1, 2]))
        #expect(defaults.pref(modeKey) == .auto)
        #expect(defaults.pref(levelKey) == .low)
        #expect(defaults.pref(optStringKey) == nil)
        #expect(defaults.pref(optIntKey) == nil)
        #expect(defaults.pref(optDoubleKey) == nil)
        #expect(defaults.pref(optBoolKey) == nil)
        #expect(defaults.pref(optModeKey) == nil)
        #expect(defaults.pref(optLevelKey) == nil)
        #expect(!defaults.hasPref(boolKey))

        // Writes and reads
        #expect(defaults.setPref(false, for: boolKey))
        #expect(defaults.setPref(42, for: intKey))
        #expect(defaults.setPref(9.25, for: doubleKey))
        #expect(defaults.setPref("custom", for: stringKey))
        #expect(defaults.setPref(["x", "y"], for: arrayKey))
        #expect(defaults.setPref(Data([9, 8, 7]), for: dataKey))
        #expect(defaults.setPref(.full, for: modeKey))
        #expect(defaults.setPref(.high, for: levelKey))
        #expect(defaults.setPref("note", for: optStringKey))
        #expect(defaults.setPref(0, for: optIntKey))
        #expect(defaults.setPref(0.0, for: optDoubleKey))
        #expect(defaults.setPref(false, for: optBoolKey))
        #expect(defaults.setPref(.compact, for: optModeKey))
        #expect(defaults.setPref(.high, for: optLevelKey))

        #expect(defaults.hasPref(boolKey))
        #expect(defaults.pref(boolKey) == false)
        #expect(defaults.pref(intKey) == 42)
        #expect(defaults.pref(doubleKey) == 9.25)
        #expect(defaults.pref(stringKey) == "custom")
        #expect(defaults.pref(arrayKey) == ["x", "y"])
        #expect(defaults.pref(dataKey) == Data([9, 8, 7]))
        #expect(defaults.pref(modeKey) == .full)
        #expect(defaults.pref(levelKey) == .high)
        #expect(defaults.pref(optStringKey) == "note")
        #expect(defaults.pref(optIntKey) == 0)
        #expect(defaults.pref(optDoubleKey) == 0.0)
        #expect(defaults.pref(optBoolKey) == false)
        #expect(defaults.pref(optModeKey) == .compact)
        #expect(defaults.pref(optLevelKey) == .high)

        // Setting optional to nil removes the key cleanly
        #expect(defaults.setPref(nil, for: optStringKey))
        #expect(!defaults.hasPref(optStringKey))
        #expect(defaults.pref(optStringKey) == nil)
        // Redundant nil write is suppressed
        #expect(!defaults.setPref(nil, for: optStringKey))

        // Invalid raw values fall back to default
        defaults.set("unknown", forKey: modeKey.name)
        defaults.set(999, forKey: levelKey.name)
        #expect(defaults.pref(modeKey) == .auto)
        #expect(defaults.pref(levelKey) == .low)
    }

    @Test func changeGuardSuppressesRedundantWritesAndNotifications() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PrefKey<String>("test.guarded", default: "initial")
        let notifications = OSAllocatedUnfairLock(initialState: 0)
        let token = NotificationCenter.default.addObserver(
            forName: UserDefaults.didChangeNotification,
            object: defaults,
            queue: nil
        ) { _ in
            notifications.withLock { $0 += 1 }
        }
        defer { NotificationCenter.default.removeObserver(token) }

        // Writing the default value when absent is suppressed
        #expect(!defaults.setPref("initial", for: key))
        #expect(notifications.withLock { $0 } == 0)

        // Writing a changed value writes once
        #expect(defaults.setPref("updated", for: key))
        let countAfterFirstWrite = notifications.withLock { $0 }
        #expect(countAfterFirstWrite >= 1)

        // Writing the identical value again is suppressed
        #expect(!defaults.setPref("updated", for: key))
        #expect(notifications.withLock { $0 } == countAfterFirstWrite)

        // Removing a present key succeeds once; second removal is suppressed
        #expect(defaults.removePref(key))
        let countAfterRemove = notifications.withLock { $0 }
        #expect(countAfterRemove > countAfterFirstWrite)
        #expect(!defaults.removePref(key))
        #expect(notifications.withLock { $0 } == countAfterRemove)
    }

    @Test func launchArgumentStringValuesCoerceAndStillPersistOnSetPref() {
        let (defaults, suite) = makeSuite()
        defer {
            defaults.removeVolatileDomain(forName: UserDefaults.argumentDomain)
            defaults.removePersistentDomain(forName: suite)
        }

        let flagKey = PrefKey<Bool>("test.arg.flag", default: false)
        let countKey = PrefKey<Int?>("test.arg.count")
        let waitKey = PrefKey<Double?>("test.arg.wait")

        defaults.setVolatileDomain(
            [flagKey.name: "YES", countKey.name: "5", waitKey.name: "1.5"],
            forName: UserDefaults.argumentDomain
        )

        #expect(defaults.pref(flagKey) == true)
        #expect(defaults.pref(countKey) == 5)
        #expect(defaults.pref(waitKey) == 1.5)

        // Even though reading returns true from argumentDomain, setPref persists because argumentDomain overrides it.
        #expect(defaults.setPref(true, for: flagKey))
        defaults.removeVolatileDomain(forName: UserDefaults.argumentDomain)
        #expect(defaults.pref(flagKey) == true)
    }

    // MARK: - @StoredValue(PrefKey) integration

    @Test func storedValueWithPrefKeySharesBoxAndSyncsWithDefaults() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PrefKey<String>("test.stored.shared", default: "default-val")
        let typed = StoredValue(key, store: defaults)
        let raw = StoredValue(wrappedValue: "default-val", key.name, store: defaults)

        #expect(typed.wrappedValue == "default-val")
        #expect(raw.wrappedValue == "default-val")

        typed.wrappedValue = "from-typed"
        #expect(raw.wrappedValue == "from-typed")
        #expect(defaults.pref(key) == "from-typed")

        // Binding write updates both wrappers and backing defaults
        typed.projectedValue.wrappedValue = "from-binding"
        #expect(raw.wrappedValue == "from-binding")
        #expect(defaults.pref(key) == "from-binding")
    }

    // MARK: - StateCacheMigration

    @Test func stateCacheMigrationMovesLegacyJSONBlobOnceAndIsIdempotent() async throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let legacyKey = "legacy.sample.blob"
        let cacheName = "sample-blob"
        let expected = SampleBlob(id: "alpha", count: 3, updatedAt: Date(timeIntervalSince1970: 1_700_000_000))

        // Seed legacy blob encoded with plain JSONEncoder (e.g. deferredToDate)
        let legacyData = try JSONEncoder().encode(expected)
        defaults.set(legacyData, forKey: legacyKey)

        // First load migrates to StateCache and removes the legacy UserDefaults key
        let first = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(first == expected)
        #expect(defaults.object(forKey: legacyKey) == nil, "legacy key must be cleaned up after confirmed StateCache write")
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == expected)

        // Second load reads directly from StateCache (idempotent)
        let second = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(second == expected)

        // Even if a stale value reappears in UserDefaults, StateCache wins and sweeps the stale legacy key
        let stale = SampleBlob(id: "stale", count: 0, updatedAt: Date(timeIntervalSince1970: 1_600_000_000))
        defaults.set(try JSONEncoder().encode(stale), forKey: legacyKey)
        let third = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(third == expected)
        #expect(defaults.object(forKey: legacyKey) == nil)
    }

    @Test func stateCacheMigrationSaveReadAfterWriteRemoveAndChangeGuard() async throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let cacheName = "save-cycle"
        let legacyKey = "legacy.save.cycle"
        let v1 = SampleBlob(id: "one", count: 1, updatedAt: Date(timeIntervalSince1970: 1_700_000_100))
        let v2 = SampleBlob(id: "two", count: 2, updatedAt: Date(timeIntervalSince1970: 1_700_000_200))

        // Async save is immediately readable through the in-flight write-through buffer
        #expect(StateCacheMigration.save(v1, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == v1)

        // Identical payload is skipped by change guard
        #expect(!StateCacheMigration.save(v1, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))

        // Updated payload queues a new write and is immediately readable
        #expect(StateCacheMigration.save(v2, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == v2)

        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == v2)

        // Remove immediately hides value and deletes file after drain
        StateCacheMigration.remove(cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == nil)
        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == nil)

        // Saving v2 again after removal succeeds (not suppressed by pre-removal bytes)
        #expect(StateCacheMigration.save(v2, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == v2)
    }

    @Test func stateCacheMigrationThrowingSurfacesCorruptLegacyAndCorruptDiskData() throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let cacheName = "corrupt-check"
        let legacyKey = "legacy.corrupt"

        // Empty store returns nil cleanly
        let empty = try StateCacheMigration.loadOrMigrateThrowing(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder
        )
        #expect(empty == nil)

        // Corrupt legacy UserDefaults data throws and preserves the key untouched
        defaults.set(Data("{not-json".utf8), forKey: legacyKey)
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }
        #expect(defaults.data(forKey: legacyKey) != nil)

        // Wrong legacy type (non-Data) also throws
        defaults.set("wrong-type", forKey: legacyKey)
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }

        // Corrupt disk file in StateCache throws
        defaults.removeObject(forKey: legacyKey)
        try Data("bad-json".utf8).write(to: folder.appending(path: "\(cacheName).json"))
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }
    }

    @Test func stateCacheMigrationIsolatesSeparateUserDefaultsSuites() async {
        let (suiteA, nameA) = makeSuite()
        let (suiteB, nameB) = makeSuite()
        defer {
            suiteA.removePersistentDomain(forName: nameA)
            suiteB.removePersistentDomain(forName: nameB)
        }

        let a = SampleBlob(id: "A", count: 1, updatedAt: Date(timeIntervalSince1970: 1_700_000_000))
        let b = SampleBlob(id: "B", count: 2, updatedAt: Date(timeIntervalSince1970: 1_700_000_001))

        StateCacheMigration.save(a, cacheName: "shared-name", defaults: suiteA)
        StateCacheMigration.save(b, cacheName: "shared-name", defaults: suiteB)

        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteA) == a)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteB) == b)

        await CacheWrites.drain()
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteA) == a)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteB) == b)
    }
}
