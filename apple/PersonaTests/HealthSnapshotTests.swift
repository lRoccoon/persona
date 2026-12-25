import Foundation
import HealthKit
import os
import Testing
@testable import Persona
import PersonaWire

/// The locked-phone health snapshot: what gets written while the device is
/// unlocked, and what `phone_health_summary` answers while it is locked.
@MainActor
struct HealthSnapshotTests {
    /// In-memory store so the locked paths need neither HealthKit nor the real
    /// Application Support directory.
    actor FakeHealthSnapshotStore: HealthSnapshotStoring {
        var snapshot: HealthSnapshot?
        var fresh: HealthSnapshot?
        private(set) var saved: [HealthSnapshot] = []

        func load() -> HealthSnapshot? { snapshot }
        @discardableResult
        func save(_ snapshot: HealthSnapshot) -> Bool {
            saved.append(snapshot)
            self.snapshot = snapshot
            return true
        }
        func cachedIfFresh(now: Date) -> HealthSnapshot? { fresh }
        func markRefreshed(at date: Date) {}
    }

    private let healthAskedKey = "phoneAuth.health.asked"

    private func grantHealthInSettings() {
        // HealthAccess.requireAccess only reads this cached flag, so it is safe to flip in a unit test.
        UserDefaults.standard.set(true, forKey: healthAskedKey)
    }

    /// Runs `body` while holding the shared `HealthAccessTestLock` so async tests in `HealthSnapshotTests` and
    /// `HealthAccessTests` never race on `phoneAuth.health.asked`.
    private func withGrantedHealthInSettings<T>(_ body: () async throws -> T) async rethrows -> T {
        try await HealthAccessTestLock.withLock {
            let previousFlag = UserDefaults.standard.object(forKey: healthAskedKey)
            grantHealthInSettings()
            defer {
                if let previousFlag {
                    UserDefaults.standard.set(previousFlag, forKey: healthAskedKey)
                } else {
                    UserDefaults.standard.removeObject(forKey: healthAskedKey)
                }
            }
            return try await body()
        }
    }

    private func decode(_ content: [ToolContent]) -> JSONValue? {
        guard let text = content.first?.text, let data = text.data(using: .utf8) else { return nil }
        return try? JSONDecoder().decode(JSONValue.self, from: data)
    }

    private func makeSnapshot(asOf: Date, calendar: Calendar = .current) -> HealthSnapshot {
        let zone = calendar.timeZone
        let today = ToolDate.day(asOf, timeZone: zone)
        let yesterday = ToolDate.day(calendar.date(byAdding: .day, value: -1, to: asOf) ?? asOf, timeZone: zone)
        let old = ToolDate.day(calendar.date(byAdding: .day, value: -30, to: asOf) ?? asOf, timeZone: zone)
        return HealthSnapshot(
            asOf: asOf,
            windowDays: 90,
            metrics: ["steps", "sleep", "heart_rate"],
            rows: [
                today: [
                    "steps": .number(1200),
                    "heart_rate": .object([
                        "average": .number(72),
                        "min": .number(58),
                        "max": .number(110),
                    ]),
                ],
                yesterday: ["steps": .number(3400), "sleep": .number(7.5)],
                old: ["steps": .number(9000)],
            ],
            timeZone: zone.identifier
        )
    }

    // MARK: - Snapshot response shaping

    @Test func responseUsesSnapshotTimeAndMarksOnlyItsDayPartial() throws {
        let asOf = Date(timeIntervalSince1970: 1_760_000_000)
        let now = asOf.addingTimeInterval(6 * 60 * 60)
        let calendar = Calendar.current
        let answer = try #require(makeSnapshot(asOf: asOf, calendar: calendar).response(
            metrics: ["steps"], days: 7, now: now, calendar: calendar
        ))
        guard case .object(let object) = answer else { Issue.record("answer is not an object"); return }
        #expect(object["source"] == .string("snapshot"))
        #expect(object["as_of"] == .string(ToolDate.string(asOf)))
        #expect(object["end"] == .string(ToolDate.string(asOf)))
        let expectedStart = calendar.date(byAdding: .day, value: -6, to: asOf) ?? asOf
        #expect(object["start"] == .string(ToolDate.string(calendar.startOfDay(for: expectedStart))))
        #expect(object["days"] == .number(7))
        #expect(object["metrics"] == .array([.string("steps")]))
        guard case .array(let data) = object["data"] else { Issue.record("no data rows"); return }
        #expect(data.count == 2) // snapshot day and yesterday are inside the 7-day window; the 30-day-old row is not
        var snapshotDayRows = 0
        for case .object(let row) in data {
            #expect(row["steps"] != nil, "only the requested metric is carried into a row")
            #expect(row["sleep"] == nil && row["heart_rate"] == nil)
            if row["date"] == .string(ToolDate.day(asOf)) {
                snapshotDayRows += 1
                #expect(row["partial"] == .bool(true))
            } else {
                #expect(row["partial"] == nil)
            }
        }
        #expect(snapshotDayRows == 1)
    }

    @Test func responsePassesHeartRateObjectsThrough() throws {
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let answer = try #require(makeSnapshot(asOf: now).response(metrics: ["heart_rate"], days: 7, now: now))
        guard case .object(let object) = answer, case .array(let data) = object["data"],
              case .object(let row)? = data.first, case .object(let heartRate)? = row["heart_rate"] else {
            Issue.record("heart_rate row missing")
            return
        }
        #expect(heartRate["average"] == .number(72))
        #expect(heartRate["min"] == .number(58))
        #expect(heartRate["max"] == .number(110))
    }

    @Test func responseIsNilWhenNothingCoversTheWindow() {
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let calendar = Calendar(identifier: .gregorian)
        let snapshot = HealthSnapshot(asOf: now, windowDays: 90, metrics: ["steps"], rows: [
            ToolDate.day(calendar.date(byAdding: .day, value: -30, to: now) ?? now): ["steps": .number(10)],
        ])
        #expect(snapshot.response(metrics: ["steps"], days: 7, now: now, calendar: calendar) == nil)
    }

    @Test func responseRejectsSnapshotsOlderThanFortyEightHours() {
        let asOf = Date(timeIntervalSince1970: 1_760_000_000)
        let snapshot = makeSnapshot(asOf: asOf)
        #expect(snapshot.response(
            metrics: ["steps"], days: 7, now: asOf.addingTimeInterval(HealthSnapshot.maximumAge)
        ) != nil)
        #expect(snapshot.response(
            metrics: ["steps"], days: 7, now: asOf.addingTimeInterval(HealthSnapshot.maximumAge + 1)
        ) == nil)
    }

    @Test func responseKeepsSnapshotDayAndPartialAcrossTimeZones() throws {
        var savingCalendar = Calendar(identifier: .gregorian)
        let savingZone = try #require(TimeZone(secondsFromGMT: 14 * 60 * 60))
        savingCalendar.timeZone = savingZone
        let asOf = try #require(savingCalendar.date(from: DateComponents(
            year: 2026, month: 11, day: 14, hour: 0, minute: 30
        )))
        let snapshot = makeSnapshot(asOf: asOf, calendar: savingCalendar)
        var readingCalendar = Calendar(identifier: .gregorian)
        readingCalendar.timeZone = try #require(TimeZone(secondsFromGMT: -10 * 60 * 60))

        let answer = try #require(snapshot.response(
            metrics: ["steps"], days: 7, now: asOf.addingTimeInterval(6 * 60 * 60), calendar: readingCalendar
        ))
        guard case .object(let object) = answer, case .array(let data) = object["data"] else {
            Issue.record("snapshot rows missing")
            return
        }
        #expect(object["end"] == .string(ToolDate.string(asOf, timeZone: savingZone)))
        #expect(data.count == 2)
        var snapshotDayRows = 0
        for case .object(let row) in data {
            if row["date"] == .string(ToolDate.day(asOf, timeZone: savingZone)) {
                snapshotDayRows += 1
                #expect(row["partial"] == .bool(true))
            } else {
                #expect(row["partial"] == nil)
            }
        }
        #expect(snapshotDayRows == 1)
    }

    // MARK: - Locked phone paths

    @Test func lockedPhoneServesTheSnapshotWithoutTouchingHealthKit() async throws {
        try await withGrantedHealthInSettings {
            let now = Date()
            let store = FakeHealthSnapshotStore()
            await store.set(snapshot: makeSnapshot(asOf: now))

            let content = try await HealthTool.summary(
                .object(["metrics": .array([.string("steps")]), "days": .number(7)]),
                snapshotStore: store,
                isDataAvailable: { false }
            )
            let answer = try #require(decode(content))
            guard case .object(let object) = answer else { Issue.record("answer is not an object"); return }
            #expect(object["source"] == .string("snapshot"))
            #expect(object["as_of"] == .string(ToolDate.string(now)))
        }
    }

    @Test func lockedPhoneWithoutSnapshotSaysDeviceLocked() async {
        await withGrantedHealthInSettings {
            await #expect(throws: ToolFailure.self) {
                _ = try await HealthTool.summary(
                    .object(["days": .number(7)]),
                    snapshotStore: FakeHealthSnapshotStore(),
                    isDataAvailable: { false }
                )
            }
            do {
                _ = try await HealthTool.summary(
                    .object(["days": .number(7)]),
                    snapshotStore: FakeHealthSnapshotStore(),
                    isDataAvailable: { false }
                )
            } catch {
                let text = ToolErrors.describe(error)
                #expect(text.contains("device_locked"))
                #expect(!text.contains("Protected health data is inaccessible"), "the raw English HKError must not reach the fields")
            }
        }
    }

    @Test func lockedPhoneWithExpiredSnapshotSaysDeviceLocked() async {
        await withGrantedHealthInSettings {
            let store = FakeHealthSnapshotStore()
            let asOf = Date().addingTimeInterval(-HealthSnapshot.maximumAge - 60)
            await store.set(snapshot: makeSnapshot(asOf: asOf))
            do {
                _ = try await HealthTool.summary(
                    .object(["days": .number(7)]),
                    snapshotStore: store,
                    isDataAvailable: { false }
                )
                Issue.record("an expired snapshot must not produce a snapshot answer")
            } catch {
                #expect(ToolErrors.describe(error).contains("device_locked"))
            }
        }
    }

    @Test func databaseInaccessibleIsRecognized() {
        #expect(HealthTool.isDatabaseInaccessible(HKError(.errorDatabaseInaccessible)))
        #expect(!HealthTool.isDatabaseInaccessible(HKError(.errorInvalidArgument)))
        #expect(!HealthTool.isDatabaseInaccessible(ToolFailure(.unavailable, "other")))
    }

    // MARK: - On-disk store

    @Test func storeRoundTripsWithALockSafeProtectionLevel() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = HealthSnapshotStore(directory: directory)
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let snapshot = makeSnapshot(asOf: now)

        await store.save(snapshot)
        let loaded = try #require(await store.load())
        #expect(loaded.asOf == snapshot.asOf)
        #expect(loaded.rows == snapshot.rows)
        #expect(loaded.timeZone == snapshot.timeZone)

        // The simulator does not implement data protection: attributesOfItem never reports
        // .protectionKey there, so the level can only be verified on a physical device. The
        // round-trip above still proves the file is written and read back on every platform.
        #if !targetEnvironment(simulator)
        let files = FileManager.default
        let file = directory.appending(path: "summary.json")
        let fileProtection = try files.attributesOfItem(atPath: file.path)[.protectionKey] as? FileProtectionType
        let dirProtection = try files.attributesOfItem(atPath: directory.path)[.protectionKey] as? FileProtectionType
        #expect(fileProtection == .completeUntilFirstUserAuthentication)
        #expect(dirProtection == .completeUntilFirstUserAuthentication)
        #endif
    }

    @Test func storeExcludesDirectoryAndFileFromBackupOnEverySave() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appending(path: "summary.json")
        let store = HealthSnapshotStore(directory: directory)
        let snapshot = makeSnapshot(asOf: Date(timeIntervalSince1970: 1_760_000_000))
        await store.save(snapshot)

        // Simulate files left by a build that did not exclude either location.
        var values = URLResourceValues()
        values.isExcludedFromBackup = false
        var writableDirectory = directory
        try writableDirectory.setResourceValues(values)
        var writableFile = file
        try writableFile.setResourceValues(values)

        await store.save(snapshot)
        #expect(try directory.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)
        #expect(try file.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)
    }

    @Test func storeReturnsFalseWhenSnapshotCannotBeWritten() async throws {
        let blocker = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-blocker-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: blocker) }
        try Data().write(to: blocker)
        let store = HealthSnapshotStore(directory: blocker.appending(path: "health-snapshot", directoryHint: .isDirectory))

        let saved = await store.save(makeSnapshot(asOf: Date(timeIntervalSince1970: 1_760_000_000)))
        #expect(!saved)
        #expect(await store.load() == nil)
    }

    @Test func freshSnapshotSkipsARefreshAndAgedOneDoesNot() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = HealthSnapshotStore(directory: directory)
        let now = Date()
        let snapshot = makeSnapshot(asOf: now)
        await store.save(snapshot)

        await store.markRefreshed(at: now.addingTimeInterval(-60))
        #expect(await store.cachedIfFresh(now: now)?.asOf == snapshot.asOf)

        await store.markRefreshed(at: now.addingTimeInterval(-HealthSnapshotStore.refreshInterval - 60))
        #expect(await store.cachedIfFresh(now: now) == nil)
    }

    @Test func restoredStoreUsesTheSnapshotDateForFreshness() async throws {
        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let cases: [(offset: TimeInterval, fresh: Bool)] = [
            (-5 * 60, true),
            (-20 * 60, false),
            (5 * 60, false),
            (-HealthSnapshotStore.refreshInterval, false),
        ]
        for testCase in cases {
            let directory = FileManager.default.temporaryDirectory
                .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
            defer { try? FileManager.default.removeItem(at: directory) }
            let refreshedAt = now.addingTimeInterval(testCase.offset)
            let original = HealthSnapshotStore(directory: directory)
            await original.save(makeSnapshot(asOf: refreshedAt))
            await original.markRefreshed(at: refreshedAt)

            let restored = HealthSnapshotStore(directory: directory)
            let cached = await restored.cachedIfFresh(now: now)
            if testCase.fresh {
                // This non-nil answer makes HealthTool.refreshSnapshot return before its HealthKit queries.
                #expect(cached?.asOf == refreshedAt)
            } else {
                #expect(cached == nil, "refresh offset: \(testCase.offset)")
            }
        }
    }

    @Test func restoredStoreRejectsAnOldFormatSnapshotWithoutADate() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        let legacy = Data(#"{"windowDays":90,"metrics":["steps"],"rows":{}}"#.utf8)
        try legacy.write(to: directory.appending(path: "summary.json"))

        let restored = HealthSnapshotStore(directory: directory)
        #expect(await restored.cachedIfFresh(now: Date(timeIntervalSince1970: 1_760_000_000)) == nil)
    }

    @Test func restoredStoreRejectsAMissingSnapshot() async {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-snapshot-\(UUID().uuidString)", directoryHint: .isDirectory)
        let restored = HealthSnapshotStore(directory: directory)

        #expect(await restored.cachedIfFresh(now: Date(timeIntervalSince1970: 1_760_000_000)) == nil)
    }

    // MARK: - Refresh prompt guard & single-flight coalescing

    @Test func backgroundRefreshNeverPromptsAndForegroundRefreshMayPrompt() async {
        let store = FakeHealthSnapshotStore()
        let coordinator = HealthSnapshotRefreshCoordinator()
        var promptCalls = 0
        let now = Date(timeIntervalSince1970: 1_760_000_000)

        let bgResult = await HealthTool.refreshSnapshot(
            allowPrompt: false,
            snapshotStore: store,
            coordinator: coordinator,
            isDataAvailable: { true },
            isEligible: { true },
            isHealthAvailable: { true },
            accessStatus: { .granted },
            requestAccess: { _ in promptCalls += 1 },
            readMetric: { metric, _, end, _ in
                metric == "steps" ? [ToolDate.day(end): .number(4200)] : [:]
            },
            now: now
        )
        #expect(bgResult != nil)
        #expect(promptCalls == 0, "allowPrompt: false must never trigger HealthKit authorization prompts")

        let fgStore = FakeHealthSnapshotStore()
        let fgResult = await HealthTool.refreshSnapshot(
            allowPrompt: true,
            snapshotStore: fgStore,
            coordinator: HealthSnapshotRefreshCoordinator(),
            isDataAvailable: { true },
            isEligible: { true },
            isHealthAvailable: { true },
            accessStatus: { .granted },
            requestAccess: { _ in promptCalls += 1 },
            readMetric: { metric, _, end, _ in
                metric == "steps" ? [ToolDate.day(end): .number(5100)] : [:]
            },
            now: now
        )
        #expect(fgResult != nil)
        #expect(promptCalls == 1)
    }

    @Test func concurrentRefreshesCoalesceIntoOneTwelveMetricPass() async {
        actor MetricCounter {
            private(set) var calls = 0
            private var started = false
            private var startWaiters: [CheckedContinuation<Void, Never>] = []
            private var releaseWaiters: [CheckedContinuation<Void, Never>] = []
            private var released = false

            func recordAndWaitFirst() async {
                calls += 1
                if calls == 1 {
                    started = true
                    for w in startWaiters { w.resume() }
                    startWaiters.removeAll()
                    if !released {
                        await withCheckedContinuation { releaseWaiters.append($0) }
                    }
                }
            }

            func waitUntilFirstMetricStarted() async {
                if started { return }
                await withCheckedContinuation { startWaiters.append($0) }
            }

            func release() {
                released = true
                for w in releaseWaiters { w.resume() }
                releaseWaiters.removeAll()
            }
        }

        let store = FakeHealthSnapshotStore()
        let coordinator = HealthSnapshotRefreshCoordinator()
        let counter = MetricCounter()
        let now = Date(timeIntervalSince1970: 1_760_000_000)

        let runOne: @MainActor () async -> HealthSnapshot? = {
            await HealthTool.refreshSnapshot(
                allowPrompt: false,
                snapshotStore: store,
                coordinator: coordinator,
                isDataAvailable: { true },
                isEligible: { true },
                isHealthAvailable: { true },
                accessStatus: { .granted },
                requestAccess: { _ in Issue.record("must not prompt") },
                readMetric: { metric, _, end, _ in
                    await counter.recordAndWaitFirst()
                    return [ToolDate.day(end): .number(metric == "steps" ? 1000 : 1)]
                },
                now: now
            )
        }

        let first = Task { await runOne() }
        await counter.waitUntilFirstMetricStarted()
        let second = Task { await runOne() }
        let third = Task { await runOne() }
        await Task.yield()
        await counter.release()

        let results = [await first.value, await second.value, await third.value]
        #expect(results.allSatisfy { $0?.asOf == now })
        #expect(await counter.calls == 12, "3 concurrent callers must share a single 12-metric HealthKit pass")
        #expect(await store.saved.count == 1)
    }

    @Test func foregroundAllowPromptIsNotSwallowedByInFlightBackgroundRefresh() async {
        actor Gate {
            private var started = false
            private var released = false
            private var startWaiters: [CheckedContinuation<Void, Never>] = []
            private var releaseWaiters: [CheckedContinuation<Void, Never>] = []

            func enterFirstPass() async {
                if !started {
                    started = true
                    for w in startWaiters { w.resume() }
                    startWaiters.removeAll()
                }
                if !released {
                    await withCheckedContinuation { releaseWaiters.append($0) }
                }
            }

            func waitStarted() async {
                if started { return }
                await withCheckedContinuation { startWaiters.append($0) }
            }

            func release() {
                released = true
                for w in releaseWaiters { w.resume() }
                releaseWaiters.removeAll()
            }
        }

        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-fg-prompt-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }
        // Use the real HealthSnapshotStore so background completion activates the 15-minute throttle
        // via markRefreshed(at:), proving foreground allowPrompt: true still runs with bypassThrottle.
        let store = HealthSnapshotStore(directory: directory)
        let coordinator = HealthSnapshotRefreshCoordinator()
        let gate = Gate()
        let promptGranted = OSAllocatedUnfairLock(initialState: false)
        let promptCalls = OSAllocatedUnfairLock(initialState: 0)
        let readPasses = OSAllocatedUnfairLock(initialState: 0)
        let now = Date(timeIntervalSince1970: 1_760_000_000)

        let bgTask = Task {
            await HealthTool.refreshSnapshot(
                allowPrompt: false,
                snapshotStore: store,
                coordinator: coordinator,
                isDataAvailable: { true },
                isEligible: { true },
                isHealthAvailable: { true },
                accessStatus: { .granted },
                requestAccess: { _ in Issue.record("background refresh must not prompt") },
                readMetric: { metric, _, end, _ in
                    if metric == "steps" {
                        readPasses.withLock { $0 += 1 }
                        await gate.enterFirstPass()
                        return [ToolDate.day(end): .number(3000)]
                    }
                    return [:]
                },
                now: now
            )
        }

        await gate.waitStarted()

        // Two foreground callers arrive while the background pass is in flight.
        let runForeground: @Sendable () async -> HealthSnapshot? = {
            await HealthTool.refreshSnapshot(
                allowPrompt: true,
                snapshotStore: store,
                coordinator: coordinator,
                isDataAvailable: { true },
                isEligible: { true },
                isHealthAvailable: { true },
                accessStatus: { .granted },
                requestAccess: { _ in
                    promptCalls.withLock { $0 += 1 }
                    promptGranted.withLock { $0 = true }
                },
                readMetric: { metric, _, end, _ in
                    if metric == "steps" {
                        readPasses.withLock { $0 += 1 }
                        return [ToolDate.day(end): .number(3000)]
                    }
                    if metric == "weight", promptGranted.withLock({ $0 }) {
                        return [ToolDate.day(end): .number(68.5)]
                    }
                    return [:]
                },
                now: now
            )
        }

        let fg1 = Task { await runForeground() }
        let fg2 = Task { await runForeground() }
        await Task.yield()
        await gate.release()

        let bgResult = await bgTask.value
        let fg1Result = await fg1.value
        let fg2Result = await fg2.value

        #expect(bgResult != nil)
        #expect(promptCalls.withLock { $0 } == 1, "concurrent foreground callers must trigger the prompt once without being swallowed")
        #expect(readPasses.withLock { $0 } == 2, "background pass and coalesced foreground pass must each scan once despite 15-minute throttle")
        let day = ToolDate.day(now)
        #expect(fg1Result?.rows[day]?["weight"] == .number(68.5))
        #expect(fg2Result?.rows[day]?["weight"] == .number(68.5))
        let persisted = await HealthSnapshotStore(directory: directory).load()
        #expect(persisted?.rows[day]?["weight"] == .number(68.5))
    }

    @Test func refreshCoordinatorClearsInFlightBeforeReturningToWaiters() async {
        let coordinator = HealthSnapshotRefreshCoordinator()
        let attempts = OSAllocatedUnfairLock(initialState: 0)
        let now = Date(timeIntervalSince1970: 1_760_000_000)

        let first = await coordinator.run(allowPrompt: false) { _ in
            attempts.withLock { $0 += 1 }
            return nil
        }
        #expect(first == nil)

        let second = await coordinator.run(allowPrompt: false) { _ in
            attempts.withLock { $0 += 1 }
            return HealthSnapshot(asOf: now, windowDays: 90, metrics: ["steps"], rows: [:])
        }
        #expect(second?.asOf == now)
        #expect(attempts.withLock { $0 } == 2)
    }

    #if os(iOS)
    // MARK: - Locked wake persistence & BGAppRefreshTask compensation

    @Test func lockedWakePersistsPendingMarkerSurvivesRestartAndDrainsOnUnlock() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-pending-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }

        let now = Date(timeIntervalSince1970: 1_760_000_000)
        let firstProcessStore = HealthPendingRefreshStore(directory: directory)
        var submittedIdentifiers: [String] = []
        var submittedDelays: [TimeInterval] = []

        let lockedState = await HealthBackgroundRefreshTask.markLockedWake(
            summary: true,
            sampleTypes: ["heart_rate"],
            store: firstProcessStore,
            now: now,
            deliversInBackground: { true },
            submitter: { request in
                submittedIdentifiers.append(request.identifier)
                if let earliest = request.earliestBeginDate {
                    submittedDelays.append(earliest.timeIntervalSince(now))
                }
            }
        )
        #expect(lockedState.pendingSummaryRefresh)
        #expect(lockedState.pendingSampleTypes == ["heart_rate"])
        #expect(submittedIdentifiers == [HealthBackgroundRefreshTask.identifier])
        #expect(submittedDelays == [HealthBackgroundRefreshTask.delay])

        let pendingFile = directory.appending(path: "pending-refresh.json")
        #expect(FileManager.default.fileExists(atPath: pendingFile.path))
        #expect(try directory.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)
        #expect(try pendingFile.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)

        // Simulate process termination and relaunch by creating a brand-new store at the same directory.
        let relaunchedStore = HealthPendingRefreshStore(directory: directory)
        let loaded = await relaunchedStore.load()
        #expect(loaded.pendingSummaryRefresh)
        #expect(loaded.pendingSampleTypes == ["heart_rate"])

        // While still locked, draining keeps the marker and reschedules BGAppRefreshTask.
        var summaryRuns = 0
        var sampleRuns: [String] = []
        let drainedLocked = await HealthBackgroundRefreshTask.drainPendingIfUnlocked(
            store: relaunchedStore,
            isDataAvailable: { false },
            isEligible: { true },
            refreshSummary: {
                summaryRuns += 1
                return true
            },
            catchUpSample: { name in
                sampleRuns.append(name)
                return true
            },
            now: now,
            deliversInBackground: { true },
            submitter: { submittedIdentifiers.append($0.identifier) }
        )
        #expect(!drainedLocked)
        #expect(summaryRuns == 0 && sampleRuns.isEmpty)
        #expect(submittedIdentifiers.count == 2)
        let stillPending = await relaunchedStore.load().hasPendingWork
        #expect(stillPending)

        // Once unlocked (BGAppRefreshTask / unlock notification / next wake), drains and clears marker.
        let drainedUnlocked = await HealthBackgroundRefreshTask.drainPendingIfUnlocked(
            store: relaunchedStore,
            isDataAvailable: { true },
            isEligible: { true },
            refreshSummary: {
                summaryRuns += 1
                return true
            },
            catchUpSample: { name in
                sampleRuns.append(name)
                return true
            },
            now: now,
            deliversInBackground: { true },
            submitter: { submittedIdentifiers.append($0.identifier) }
        )
        #expect(drainedUnlocked)
        #expect(summaryRuns == 1)
        #expect(sampleRuns == ["heart_rate"])
        let remainingPending = await relaunchedStore.load().hasPendingWork
        #expect(!remainingPending)
        #expect(!FileManager.default.fileExists(atPath: pendingFile.path))
    }

    @Test func summaryObserverLockedWakeRecordsPendingAndSchedulesRefresh() async {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-observer-pending-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }

        let pendingStore = HealthPendingRefreshStore(directory: directory)
        let scheduledCount = OSAllocatedUnfairLock(initialState: 0)
        var refreshedCount = 0
        let observer = HealthSummaryObserver(
            pendingStore: pendingStore,
            isEligible: { true },
            isHealthDataAvailable: { true },
            healthAccessStatus: { .granted },
            deliversInBackground: { true },
            isDataAvailable: { false },
            refreshSummary: {
                refreshedCount += 1
                return true
            },
            drainPending: {},
            scheduleBackgroundRefresh: {
                scheduledCount.withLock { $0 += 1 }
            },
            registersObservers: false
        )

        await observer.handleObserverWake(typeIdentifier: HKQuantityTypeIdentifier.stepCount.rawValue)
        #expect(refreshedCount == 0)
        #expect(scheduledCount.withLock { $0 } == 1)
        let persisted = await HealthPendingRefreshStore(directory: directory).load()
        #expect(persisted.pendingSummaryRefresh)
    }

    @Test func summaryObserverMidRefreshLockMarksPendingAndSchedulesRefresh() async {
        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-observer-midlock-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: directory) }

        let pendingStore = HealthPendingRefreshStore(directory: directory)
        let unlocked = OSAllocatedUnfairLock(initialState: true)
        let scheduledCount = OSAllocatedUnfairLock(initialState: 0)
        var drainedCount = 0
        let observer = HealthSummaryObserver(
            pendingStore: pendingStore,
            isEligible: { true },
            isHealthDataAvailable: { true },
            healthAccessStatus: { .granted },
            deliversInBackground: { true },
            isDataAvailable: { unlocked.withLock { $0 } },
            refreshSummary: {
                // Device locks midway through HealthKit queries, causing refreshSummary to fail.
                unlocked.withLock { $0 = false }
                return false
            },
            drainPending: {
                drainedCount += 1
            },
            scheduleBackgroundRefresh: {
                scheduledCount.withLock { $0 += 1 }
            },
            registersObservers: false
        )

        await observer.handleObserverWake(typeIdentifier: HKQuantityTypeIdentifier.stepCount.rawValue)
        #expect(drainedCount == 0)
        #expect(scheduledCount.withLock { $0 } == 1)
        let persisted = await HealthPendingRefreshStore(directory: directory).load()
        #expect(persisted.pendingSummaryRefresh)
    }

    @Test func sampleWatcherMidRefreshLockMarksPending() async {
        nonisolated struct EmptySampleStore: HealthSampleStoring {
            func load(_ name: String) async -> HealthSampleSnapshot? { nil }
            @discardableResult func save(_ snapshot: HealthSampleSnapshot) async -> Bool { true }
            func remove(_ name: String) async {}
        }

        let directory = FileManager.default.temporaryDirectory
            .appending(path: "health-sample-midlock-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suite = "SampleWatcherMidLockTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer {
            try? FileManager.default.removeItem(at: directory)
            defaults.removePersistentDomain(forName: suite)
        }

        let pendingStore = HealthPendingRefreshStore(directory: directory)
        let watcher = HealthSampleWatcher(
            store: EmptySampleStore(),
            defaults: defaults,
            registersObservers: false,
            isLoaded: { true },
            isHealthDataAvailable: { true },
            pendingStore: pendingStore
        )

        // 1. Device locks mid-catchUp: marks both summary and sample type pending and skips summary refresh.
        let unlocked1 = OSAllocatedUnfairLock(initialState: true)
        var summaryCalls1 = 0
        var lockedCalls1: [(Bool, [String])] = []
        await watcher.handleObserverWake(
            name: "heart_rate",
            isDataAvailable: { unlocked1.withLock { $0 } },
            catchUpOverride: { _ in
                unlocked1.withLock { $0 = false }
                return false
            },
            refreshSummary: {
                summaryCalls1 += 1
                return true
            },
            markLockedWake: { summary, types in
                lockedCalls1.append((summary, types))
                _ = await pendingStore.markPending(summary: summary, sampleTypes: types)
            }
        )
        #expect(summaryCalls1 == 0)
        #expect(lockedCalls1.count == 1)
        #expect(lockedCalls1[0].0 == true)
        #expect(lockedCalls1[0].1 == ["heart_rate"])
        let state1 = await HealthPendingRefreshStore(directory: directory).load()
        #expect(state1.pendingSummaryRefresh)
        #expect(state1.pendingSampleTypes == ["heart_rate"])

        // 2. catchUp succeeds (clears sample type), then device locks mid-summary refresh: marks only summary pending.
        let unlocked2 = OSAllocatedUnfairLock(initialState: true)
        var lockedCalls2: [(Bool, [String])] = []
        await watcher.handleObserverWake(
            name: "heart_rate",
            isDataAvailable: { unlocked2.withLock { $0 } },
            catchUpOverride: { _ in true },
            refreshSummary: {
                unlocked2.withLock { $0 = false }
                return false
            },
            markLockedWake: { summary, types in
                lockedCalls2.append((summary, types))
                _ = await pendingStore.markPending(summary: summary, sampleTypes: types)
            }
        )
        #expect(lockedCalls2.count == 1)
        #expect(lockedCalls2[0].0 == true)
        #expect(lockedCalls2[0].1.isEmpty)
        let state2 = await HealthPendingRefreshStore(directory: directory).load()
        #expect(state2.pendingSummaryRefresh)
        #expect(state2.pendingSampleTypes.isEmpty)
    }

    @Test func drainPendingLoadsDiskEligibilityBeforeClearingMarker() async {
        let eligibilityDir = FileManager.default.temporaryDirectory
            .appending(path: "health-elig-drain-\(UUID().uuidString)", directoryHint: .isDirectory)
        let pendingDir = FileManager.default.temporaryDirectory
            .appending(path: "health-pending-drain-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteA = "DrainEligibilityA.\(UUID().uuidString)"
        let suiteB = "DrainEligibilityB.\(UUID().uuidString)"
        let defaultsA = UserDefaults(suiteName: suiteA)!
        let defaultsB = UserDefaults(suiteName: suiteB)!
        defer {
            try? FileManager.default.removeItem(at: eligibilityDir)
            try? FileManager.default.removeItem(at: pendingDir)
            defaultsA.removePersistentDomain(forName: suiteA)
            defaultsB.removePersistentDomain(forName: suiteB)
        }

        // Persist authoritative eligibility.json in a prior session.
        let previous = HealthBackgroundEligibility(directory: eligibilityDir, defaults: defaultsA, isLocalHealthEnabled: { true })
        previous.recordHello(group: "", hubID: "hub-cold", features: ["modules", "module.health"], isActiveHub: true)
        await previous.flushPersistence()

        // Cold process with empty UserDefaults mirror has not yet called loadFromDisk().
        let cold = HealthBackgroundEligibility(directory: eligibilityDir, defaults: defaultsB, isLocalHealthEnabled: { true })
        #expect(!cold.isEligibleForActiveScope)

        let pendingStore = HealthPendingRefreshStore(directory: pendingDir)
        _ = await pendingStore.markPending(summary: true)

        var refreshedCount = 0
        let drained = await HealthBackgroundRefreshTask.drainPendingIfUnlocked(
            store: pendingStore,
            isDataAvailable: { true },
            isEligible: { cold.isEligibleForActiveScope },
            ensureEligibilityLoaded: { await cold.loadFromDisk() },
            refreshSummary: {
                refreshedCount += 1
                return true
            },
            catchUpSample: { _ in true },
            deliversInBackground: { true },
            submitter: { _ in }
        )
        #expect(drained)
        #expect(cold.isEligibleForActiveScope)
        #expect(refreshedCount == 1, "drainPendingIfUnlocked must load disk eligibility instead of deleting pending-refresh.json")
        #expect(!(await pendingStore.load().hasPendingWork))
    }
    #endif
}

private extension HealthSnapshotTests.FakeHealthSnapshotStore {
    func set(snapshot: HealthSnapshot) { self.snapshot = snapshot }
}
