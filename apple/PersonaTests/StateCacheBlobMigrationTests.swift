import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Backward-compatible one-time migration and idempotency tests for standalone JSON blobs moved from `UserDefaults`
/// to `StateCache` (#48987).
@MainActor
struct StateCacheBlobMigrationTests {
    private func makeSuite(_ prefix: String) -> (UserDefaults, String) {
        let name = "\(prefix).\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    private func makeTempFolder(_ prefix: String) throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "\(prefix)-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - PinsStore

    @Test func pinsStoreMigratesLegacyUserDefaultsOnceAndCleansUpKeys() async throws {
        let (defaults, suite) = makeSuite("PinsMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var legacyPins = Pins()
        legacyPins.spaces = ["m/app"]
        legacyPins.sessions = ["m/s1"]
        var legacyMutes = Pins()
        legacyMutes.spaces = ["m/quiet"]
        legacyMutes.sessions = ["m/s2"]
        defaults.set(try JSON.encoder.encode(legacyPins), forKey: "dev.pins.work")
        defaults.set(try JSON.encoder.encode(legacyMutes), forKey: "dev.mutes.work")

        // First load migrates both blobs to StateCache and removes the legacy UserDefaults keys
        let first = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(first.pins == legacyPins)
        #expect(first.mutes == legacyMutes)
        #expect(defaults.object(forKey: "dev.pins.work") == nil)
        #expect(defaults.object(forKey: "dev.mutes.work") == nil)

        // Second load reads idempotently from StateCache
        let second = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(second.pins == legacyPins)
        #expect(second.mutes == legacyMutes)

        // Forget clears StateCache and any residual legacy keys
        PinsStore.forget(suffix: "work", defaults: defaults)
        await CacheWrites.drain()
        let afterForget = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(afterForget.pins == Pins())
        #expect(afterForget.mutes == Pins())
    }

    // MARK: - InboxHandOffMemory

    @Test func inboxHandOffMemoryMigratesLegacyEntriesAndPreservesCorruptError() throws {
        let (defaults, suite) = makeSuite("HandOffMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PinsStore.name(InboxHandOffMemory.base, "work")
        let legacyEntries = [
            InboxHandOffMemory.Entry(source: "github|repo:example/app", target: "main"),
            InboxHandOffMemory.Entry(source: "mail|sender:alice@example.com", target: "new"),
        ]
        defaults.set(try JSON.encoder.encode(legacyEntries), forKey: key)

        let memory = InboxHandOffMemory(group: "work", defaults: defaults)
        #expect(try memory.readEntries() == legacyEntries)
        #expect(defaults.object(forKey: key) == nil, "legacy UserDefaults blob removed after migration")
        #expect(memory.recall("github|repo:example/app") == "main")

        // Corrupt legacy UserDefaults entry still fails closed in readEntries()
        let (corruptDefaults, corruptSuite) = makeSuite("HandOffCorrupt")
        defer { corruptDefaults.removePersistentDomain(forName: corruptSuite) }
        corruptDefaults.set(Data("{broken".utf8), forKey: InboxHandOffMemory.base)
        let corruptMemory = InboxHandOffMemory(group: "", defaults: corruptDefaults)
        #expect(throws: Error.self) {
            _ = try corruptMemory.readEntries()
        }
        #expect(corruptDefaults.data(forKey: InboxHandOffMemory.base) != nil)
    }

    // MARK: - PersonalAgentPrefsStore

    @Test func personalAgentPrefsStoreMigratesLocalAndLegacyMigrationBlobs() throws {
        let (defaults, suite) = makeSuite("PersonalAgentPrefsMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var cached = PersonalAgentPrefs()
        cached.pins = ["pin-a"]
        var legacyMig = PersonalAgentPrefs()
        legacyMig.pins = ["pin-legacy"]
        var localOnly = PersonalAgentPrefs()
        localOnly.pins = ["pin-local"]

        defaults.set(try JSON.plainEncoder.encode(cached), forKey: NativeStateMigration.prefsKey)
        defaults.set("https://hub.example.invalid\n", forKey: "persona.personalAgentPrefs.owner")
        defaults.set(try JSON.plainEncoder.encode(legacyMig), forKey: "persona.personalAgentPrefs.legacyMigration")
        defaults.set(
            try JSON.plainEncoder.encode(["https://old.example.invalid\n": localOnly]),
            forKey: "persona.personalAgentPrefs.localByOwner"
        )

        let store1 = PersonalAgentPrefsStore(defaults: defaults)
        #expect(store1.prefs.pins == ["pin-a"])
        // Main rolling-upgrade bridge key stays untouched for NativeStateMigration compatibility
        #expect(defaults.object(forKey: NativeStateMigration.prefsKey) != nil)
        // Secondary JSON blobs migrated to StateCache and cleaned up from UserDefaults
        #expect(defaults.object(forKey: "persona.personalAgentPrefs.legacyMigration") == nil)
        #expect(defaults.object(forKey: "persona.personalAgentPrefs.localByOwner") == nil)
        // Scalar owner key stays in UserDefaults
        #expect(defaults.string(forKey: "persona.personalAgentPrefs.owner") == "https://hub.example.invalid\n")

        // Second init reads idempotently from StateCache
        let store2 = PersonalAgentPrefsStore(defaults: defaults)
        #expect(store2.prefs.pins == ["pin-a"])
    }

    // MARK: - SendSafety / HeldRetryOffer

    @Test func heldRetryOfferMigratesLegacyUserDefaultsBlobAndCleansUp() async throws {
        let (defaults, suite) = makeSuite("HeldRetryMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let target = HeldActionTarget(
            session: SessionKey(machineID: "mac", sessionID: "s1"),
            id: "u1",
            manager: nil,
            pairing: "pair-1",
            credential: "cred-1"
        )
        let msg = UndeliveredMessage(
            id: "u1",
            text: "hi",
            at: Date(timeIntervalSince1970: 1_700_000_000),
            state: "failed",
            error: "clear draft",
            computer: "mac"
        )
        let offer = try #require(HeldRetryOffer(target, msg))
        let legacyData = try JSONEncoder().encode(Set<HeldRetryOffer>([offer]))
        defaults.set(legacyData, forKey: HeldRetryOffer.name)

        // First read migrates from legacy UserDefaults into StateCache and removes the legacy key
        let first = HeldRetryOffer.read(in: nil, defaults: defaults)
        #expect(first == [offer])
        #expect(defaults.object(forKey: HeldRetryOffer.name) == nil)

        // Second read is idempotent from StateCache
        #expect(HeldRetryOffer.read(in: nil, defaults: defaults) == [offer])

        // Saving empty clears StateCache cleanly
        HeldRetryOffer.save([], in: nil, defaults: defaults)
        await CacheWrites.drain()
        #expect(HeldRetryOffer.read(in: nil, defaults: defaults).isEmpty)
    }

    // MARK: - ManagerRosterStore

    @Test func managerRosterStoreMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("ManagerRosterMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let manager = HubManager(id: "assistant", name: "Persona", online: true, isDefault: true, builtin: true)
        let expected: [String: ManagerRosterStore.Record] = [
            "": .init(managers: [manager], defaultID: "assistant"),
        ]
        defaults.set(try CacheWrites.encoder.encode(expected), forKey: ManagerRosterStore.legacyKey)

        let loaded = ManagerRosterStore.load(folder: nil, defaults: defaults)
        #expect(loaded == expected)
        #expect(defaults.object(forKey: ManagerRosterStore.legacyKey) == nil)

        // Second read is idempotent
        #expect(ManagerRosterStore.load(folder: nil, defaults: defaults) == expected)

        // removeAll clears the cache cleanly
        ManagerRosterStore.removeAll(folder: nil, defaults: defaults)
        await CacheWrites.drain()
        #expect(ManagerRosterStore.load(folder: nil, defaults: defaults).isEmpty)
    }

    // MARK: - LiveActivityController IslandPrefs

    #if os(iOS)
    @Test func liveActivityIslandPrefsMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("LiveActivityIslandMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var expected = IslandPrefs()
        expected.preset = .custom
        expected.left = .assistant
        expected.right = .load
        defaults.set(try JSONEncoder().encode(expected), forKey: LiveActivityController.islandKey)

        let first = LiveActivityController.loadIsland(from: defaults)
        #expect(first == expected)
        #expect(defaults.object(forKey: LiveActivityController.islandKey) == nil)
        #expect(LiveActivityController.loadIsland(from: defaults) == expected)

        var updated = expected
        updated.preset = .b
        LiveActivityController.saveIsland(updated, defaults: defaults)
        await CacheWrites.drain()
        #expect(LiveActivityController.loadIsland(from: defaults) == updated)
        #expect(defaults.object(forKey: LiveActivityController.islandKey) == nil)
    }

    // MARK: - ChatExport ExportPreferences

    @Test func exportPreferencesMigratesLegacyUserDefaultsBlobAndResets() async throws {
        let (defaults, suite) = makeSuite("ChatExportMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var expected = ExportPreferences.default
        expected.mode = .solidMask
        expected.watermark = true
        _ = expected.addCustomTerms("AcmeCorp")
        defaults.set(try JSONEncoder().encode(expected), forKey: ExportPreferences.storageKey)

        let first = ExportPreferences.load(from: defaults)
        #expect(first == expected)
        #expect(defaults.object(forKey: ExportPreferences.storageKey) == nil)
        #expect(ExportPreferences.load(from: defaults) == expected)

        ExportPreferences.reset(in: defaults)
        await CacheWrites.drain()
        #expect(ExportPreferences.load(from: defaults) == .default)
    }
    #endif

    // MARK: - ShortcutsTool.Allowlist

    @Test func shortcutsAllowlistMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("ShortcutsMigration")
        let folder = try makeTempFolder("ShortcutsMigration")
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let expected = [ShortcutsTool.Allowed(name: "Morning Brief", purpose: "Daily summary")]
        defaults.set(try JSONEncoder().encode(expected), forKey: ShortcutsTool.Allowlist.key)

        let first = ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder)
        #expect(first == expected)
        #expect(defaults.object(forKey: ShortcutsTool.Allowlist.key) == nil)
        #expect(ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder) == expected)

        let next = expected + [ShortcutsTool.Allowed(name: "Log Water", purpose: nil)]
        ShortcutsTool.Allowlist.save(next, defaults: defaults, folder: folder)
        await CacheWrites.drain()
        #expect(ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder) == next)
        #expect(defaults.object(forKey: ShortcutsTool.Allowlist.key) == nil)
    }
}
