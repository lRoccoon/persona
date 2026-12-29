import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AppModelAppearanceSnapshotTests {
    private func decodeSession(
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        updatedAt: String = "2027-01-15T08:00:00Z",
        archived: Bool = false,
        deleted: Bool = false
    ) throws -> Session {
        var json: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": "Session \(sessionID)",
            "cwd": "/tmp",
            "status": "idle",
            "state": "idle",
            "updated_at": updatedAt
        ]
        if archived { json["archived"] = true }
        if deleted { json["deleted"] = true }
        var session = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json))
        session.group = group
        return session
    }

    private func decodeMachine(group: String = "", id: String = "mac") throws -> Machine {
        let json: [String: Any] = [
            "id": id,
            "name": "Mac \(id)",
            "online": true,
            "kind": "local"
        ]
        var machine = try JSON.decoder.decode(Machine.self, from: JSONSerialization.data(withJSONObject: json))
        machine.group = group
        return machine
    }

    private func decodeInteraction(id: String, group: String = "", sessionID: String) throws -> Interaction {
        let json: [String: Any] = [
            "id": id,
            "machine_id": "mac",
            "session_id": sessionID,
            "kind": "permission",
            "tool_name": "Bash",
            "created_at": "2027-01-15T08:00:05Z"
        ]
        var ix = try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
        ix.group = group
        return ix
    }

    @Test func appearanceStorePersistsChangesAndIsolatesObservation() throws {
        let suite = "com.persona.tests.appearance-store.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        var syncedStyles: [AppStyle] = []
        var syncedColors: [ThemeColor] = []
        var appliedSchemes: [ColorSchemeChoice] = []
        var schemeDidChangeCount = 0

        let store = AppearanceStore(
            style: .glass,
            themeColor: .style,
            textSize: .standard,
            colorScheme: .system,
            appIcon: AppIconModel(system: nil),
            defaults: defaults,
            onStyleChange: { syncedStyles.append($0) },
            onThemeColorChange: { syncedColors.append($0) },
            onColorSchemeApply: { appliedSchemes.append($0) },
            onPersonaPaletteApply: { _ in }
        )
        store.onColorSchemeDidChange = { schemeDidChangeCount += 1 }

        // Observing `textSize` must NOT invalidate when `themeColor` or `colorScheme` changes.
        var textSizeInvalidations = 0
        withObservationTracking {
            _ = store.textSize
        } onChange: {
            MainActor.assumeIsolated { textSizeInvalidations += 1 }
        }

        store.themeColor = .persona
        #expect(textSizeInvalidations == 0)
        #expect(syncedColors == [.persona])
        #expect(defaults.string(forKey: AppearanceChoice.colorKey) == ThemeColor.persona.rawValue)

        store.colorScheme = .dark
        #expect(textSizeInvalidations == 0)
        #expect(appliedSchemes == [.dark])
        #expect(schemeDidChangeCount == 1)
        #expect(defaults.string(forKey: ColorSchemeChoice.key) == ColorSchemeChoice.dark.rawValue)

        // Mutating `textSize` invalidates its observer and persists.
        store.textSize = .large
        #expect(textSizeInvalidations == 1)
        #expect(defaults.string(forKey: AppearanceStore.textSizeKey) == TextSize.large.rawValue)

        // Style changes sync through the injected hook and update Look.
        let otherStyle = AppStyle.allCases.first(where: { $0 != .glass }) ?? .glass
        store.style = otherStyle
        #expect(syncedStyles == [otherStyle])
        #expect(defaults.string(forKey: AppearanceChoice.styleKey) == otherStyle.rawValue)
        let look = store.look(persona: .builtin, extensionPalette: nil)
        #expect(look.style == otherStyle)
        #expect(look.color == .persona)
    }

    @Test func appModelForwardsAppearanceToAppearanceStore() {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("appmodel-appearance-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        let prevTextSize = model.textSize
        let prevScheme = model.colorScheme
        defer {
            model.textSize = prevTextSize
            model.colorScheme = prevScheme
        }

        var schemeInvalidations = 0
        withObservationTracking {
            _ = model.colorScheme
        } onChange: {
            MainActor.assumeIsolated { schemeInvalidations += 1 }
        }

        let targetScheme: ColorSchemeChoice = prevScheme == .dark ? .light : .dark
        model.colorScheme = targetScheme
        #expect(model.appearance.colorScheme == targetScheme)
        #expect(model.colorScheme == targetScheme)
        #expect(schemeInvalidations == 1)

        let targetSize: TextSize = prevTextSize == .large ? .small : .large
        model.textSize = targetSize
        #expect(model.appearance.textSize == targetSize)
        #expect(model.textSize == targetSize)
    }

    @Test func snapshotStoreRoundTripAndRestoringGuard() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("snapshot-store-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = SnapshotStore(writeGap: .seconds(60))
        #expect(SnapshotStore.snapshotName("") == "dev")
        #expect(SnapshotStore.snapshotName("work") == "dev.work")
        #expect(AppModel.snapshotName("work") == "dev.work")

        let m0 = try decodeMachine(group: "", id: "m0")
        let s0 = try decodeSession(group: "", machineID: "m0", sessionID: "s0")
        let ix0 = try decodeInteraction(id: "ix0", group: "", sessionID: "s0")
        let m1 = try decodeMachine(group: "work", id: "m1")
        let s1 = try decodeSession(group: "work", machineID: "m1", sessionID: "s1")

        // Scheduling a save during restoration must be ignored.
        var buildCalls = 0
        store.withRestoring {
            #expect(store.isRestoring)
            store.scheduleSave(
                folder: dir,
                canSave: { true },
                groups: { ["", "work"] },
                build: { _ in
                    buildCalls += 1
                    return SnapshotStore.DevSnapshot(machines: [], sessions: [], interactions: [])
                }
            )
        }
        #expect(!store.isRestoring)
        store.flush()
        #expect(buildCalls == 0)

        // Persist snapshots for default and secondary group, flush, and drain async disk writes.
        store.scheduleSave(
            folder: dir,
            canSave: { true },
            groups: { ["", "work"] },
            build: { group in
                if group.isEmpty {
                    return SnapshotStore.DevSnapshot(machines: [m0], sessions: [s0], interactions: [ix0])
                }
                return SnapshotStore.DevSnapshot(machines: [m1], sessions: [s1], interactions: [])
            }
        )
        store.flush()
        await CacheWrites.drain()

        // Restore and verify group stamping across all groups.
        let restored = store.load(
            groups: ["", "work"],
            existingRosters: [:],
            folder: dir,
            managerKey: { g, m in "\(g)|\(m)" }
        )
        #expect(restored.restoredAny)
        #expect(restored.machines.map { "\($0.group):\($0.id)" } == [":m0", "work:m1"])
        #expect(restored.sessions.map { "\($0.group):\($0.sessionID)" } == [":s0", "work:s1"])
        #expect(restored.interactions.map { "\($0.group):\($0.id)" } == [":ix0"])

        // Removing a group deletes only that group's snapshot file.
        store.remove(groups: ["work"], folder: dir)
        await CacheWrites.drain()
        let afterRemove = store.load(
            groups: ["", "work"],
            existingRosters: [:],
            folder: dir,
            managerKey: { g, m in "\(g)|\(m)" }
        )
        #expect(afterRemove.machines.map(\.id) == ["m0"])
        #expect(afterRemove.sessions.map(\.sessionID) == ["s0"])
    }

    @Test func snapshotStorePrewarmKeysPrioritizesAndDeduplicates() throws {
        let open = SessionKey(group: "", machineID: "mac", sessionID: "open")
        let assistant = SessionKey(group: "", machineID: "mac", sessionID: "main")
        let retained = SessionKey(group: "", machineID: "mac", sessionID: "already-in-memory")

        let sessions = [
            try decodeSession(sessionID: "older", updatedAt: "2027-01-15T07:00:00Z"),
            try decodeSession(sessionID: "newest", updatedAt: "2027-01-15T09:00:00Z"),
            try decodeSession(sessionID: "archived", updatedAt: "2027-01-15T10:00:00Z", archived: true),
            try decodeSession(sessionID: "deleted", updatedAt: "2027-01-15T11:00:00Z", deleted: true),
            try decodeSession(sessionID: "already-in-memory", updatedAt: "2027-01-15T12:00:00Z"),
            try decodeSession(sessionID: "open", updatedAt: "2027-01-15T08:00:00Z")
        ]

        let keys = SnapshotStore.prewarmKeys(
            openChat: open,
            assistantCurrent: assistant,
            retainedChats: [retained],
            sessions: sessions,
            limit: 4
        )
        #expect(keys.map(\.sessionID) == ["open", "main", "newest", "older"])
    }
}
