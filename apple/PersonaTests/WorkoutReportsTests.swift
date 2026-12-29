import Foundation
import Testing
@testable import Persona

/// Records which reports reached the fake hub, in order.
private actor Uploads {
    private(set) var ids: [String] = []
    func add(_ id: String) { ids.append(id) }
}

@MainActor
struct WorkoutReportsTests {
    private static func report(_ id: String = UUID().uuidString) -> WorkoutReports.Report {
        let start = Date(timeIntervalSince1970: 1_700_000_000)
        return WorkoutReports.Report(id: id, title: "Workout report", activity: "Running", source: "Test", start: start,
            end: start.addingTimeInterval(600), enabled_at: start, duration: 600, distance: nil, energy: nil, heart_rate: [])
    }

    private static let testScope = WorkoutReports.HubScope(group: "test-hub", hubID: "hub-test")

    /// The on-disk shape of one server entry, used to assert the archive format without depending on
    /// the app's current model (the rejection field is the feature under test).
    private struct RejectedDisk: Decodable, Equatable {
        let id: String
        let statusCode: Int
        let report: WorkoutReports.Report
    }

    private struct ServerDisk: Decodable {
        let group: String
        let hubID: String
        let pending: [WorkoutReports.Report]
        let rejected: [RejectedDisk]?

        var scope: WorkoutReports.HubScope {
            WorkoutReports.HubScope(group: group, hubID: hubID)
        }
    }

    private struct StateDisk: Decodable {
        let servers: [ServerDisk]
    }

    private static func diskState(in folder: URL) throws -> StateDisk {
        try JSON.decoder.decode(StateDisk.self, from: Data(contentsOf: folder.appending(path: "state.json")))
    }

    private static func serverDisk(in folder: URL, scope: WorkoutReports.HubScope = testScope) throws -> ServerDisk {
        let state = try diskState(in: folder)
        return try #require(state.servers.first { $0.group == scope.group && $0.hubID == scope.hubID })
    }

    private static func makeAPI(_ uploads: Uploads, failing: String, status: Int) -> APIClient {
        APIClient(config: ServerConfig(url: URL(string: "https://hub.invalid")!, token: "token-test"), transport: { request in
            let reportID = try JSON.decoder.decode(WorkoutReports.Report.self, from: request.body ?? Data()).id
            await uploads.add(reportID)
            if reportID == failing { throw APIError(status: status, message: "invalid workout") }
            return Data(#"{"accepted":true}"#.utf8)
        })
    }

    private static func writeState(_ entries: [WorkoutReports.ServerState]) throws -> URL {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try JSON.encoder.encode(WorkoutReports.State(servers: entries)).write(to: folder.appending(path: "state.json"))
        return folder
    }

    private static func outbox(_ pending: [WorkoutReports.Report], failing: String, status: Int)
        throws -> (WorkoutReports, APIClient, Uploads, URL) {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let entry = WorkoutReports.ServerState(
            enabledAt: pending[0].start,
            group: testScope.group,
            hubID: testScope.hubID,
            pending: pending
        )
        let state = WorkoutReports.State(servers: [entry])
        try JSON.encoder.encode(state).write(to: folder.appending(path: "state.json"))
        let uploads = Uploads()
        let api = Self.makeAPI(uploads, failing: failing, status: status)
        return (WorkoutReports(folder: folder), api, uploads, folder)
    }

    private static func pending(in folder: URL, scope: WorkoutReports.HubScope = testScope) throws -> [String] {
        let decoded = try JSON.decoder.decode(WorkoutReports.State.self, from: Data(contentsOf: folder.appending(path: "state.json")))
        return decoded.servers.first { entry in entry.scope == scope }?.pending.map(\.id) ?? []
    }

    @Test(arguments: [400, 413, 422])
    func rejectedReportDoesNotBlockLaterOnes(status: Int) async throws {
        let bad = Self.report(), good = Self.report()
        let (reports, api, uploads, folder) = try Self.outbox([bad, good], failing: bad.id, status: status)
        defer { try? FileManager.default.removeItem(at: folder) }
        #expect(try await reports.upload(for: Self.testScope, api: api, isAuthorized: { true }) == 1)
        #expect(await uploads.ids == [bad.id, good.id])
        #expect(try Self.pending(in: folder).isEmpty)
    }

    @Test(arguments: [400, 413, 422])
    func rejectedReportIsKeptInSameSourceAfterRestartAndNotSentAgain(status: Int) async throws {
        let bad = Self.report()
        let good = Self.report()
        let (reports, api, uploads, folder) = try Self.outbox([bad, good], failing: bad.id, status: status)
        defer { try? FileManager.default.removeItem(at: folder) }

        #expect(try await reports.upload(for: Self.testScope, api: api, isAuthorized: { true }) == 1)
        #expect(await uploads.ids == [bad.id, good.id])

        let saved = try Self.serverDisk(in: folder)
        #expect(saved.pending.map(\.id) == [])
        let rejected = try #require(saved.rejected)
        #expect(rejected.count == 1)
        let item = try #require(rejected.first)
        #expect(item.id == bad.id)
        #expect(item.report == bad)
        #expect(item.statusCode == status)
        // The rejection record stores the report and status, never the server's response body.
        let raw = try String(data: Data(contentsOf: folder.appending(path: "state.json")), encoding: .utf8) ?? ""
        #expect(!raw.contains("invalid workout"))

        // Reconnect (a fresh instance and client) keeps the item and does not upload it twice.
        let reopened = WorkoutReports(folder: folder)
        let secondAPI = Self.makeAPI(uploads, failing: "", status: 400)
        #expect(try await reopened.upload(for: Self.testScope, api: secondAPI, isAuthorized: { true }) == 0)
        #expect(await uploads.ids == [bad.id, good.id])
        let reopenedSaved = try Self.serverDisk(in: folder)
        #expect(reopenedSaved.pending.isEmpty)
        #expect(reopenedSaved.rejected?.count == 1)
        #expect(reopenedSaved.rejected?.first?.id == bad.id)
    }

    @Test func rejectedReportsStayWithTheirHubAndAreNeverSentAcrossSources() async throws {
        let scopeA = WorkoutReports.HubScope(group: "", hubID: "hub-a")
        let scopeB = WorkoutReports.HubScope(group: "g1", hubID: "hub-b")
        let reportA = Self.report("rejected-from-a")
        let reportB = Self.report("accepted-from-b")
        let folder = try Self.writeState([
            WorkoutReports.ServerState(enabledAt: reportA.start, group: scopeA.group, hubID: scopeA.hubID, pending: [reportA]),
            WorkoutReports.ServerState(enabledAt: reportB.start, group: scopeB.group, hubID: scopeB.hubID, pending: [reportB])
        ])
        defer { try? FileManager.default.removeItem(at: folder) }
        let uploads = Uploads()
        let reports = WorkoutReports(folder: folder)

        #expect(try await reports.upload(for: scopeA, api: Self.makeAPI(uploads, failing: reportA.id, status: 422),
                                        isAuthorized: { true }) == 1)
        #expect(try await reports.upload(for: scopeB, api: Self.makeAPI(uploads, failing: "", status: 400),
                                        isAuthorized: { true }) == 0)
        #expect(await uploads.ids == [reportA.id, reportB.id])

        let disk = try Self.diskState(in: folder)
        let entryA = try #require(disk.servers.first { $0.scope == scopeA })
        let entryB = try #require(disk.servers.first { $0.scope == scopeB })
        #expect(entryA.pending.isEmpty)
        #expect(entryA.rejected?.map(\.id) == [reportA.id])
        #expect(entryA.rejected?.first?.statusCode == 422)
        #expect(entryB.pending.isEmpty)
        #expect(entryB.rejected == nil)

        // Reconnecting to A must not resend or duplicate A's rejection, and B is untouched.
        let reopened = WorkoutReports(folder: folder)
        #expect(try await reopened.upload(for: scopeA, api: Self.makeAPI(uploads, failing: "", status: 400),
                                         isAuthorized: { true }) == 0)
        #expect(await uploads.ids == [reportA.id, reportB.id])
        let reopenedDisk = try Self.diskState(in: folder)
        #expect(reopenedDisk.servers.first { $0.scope == scopeA }?.rejected?.count == 1)
        #expect(reopenedDisk.servers.first { $0.scope == scopeB }?.rejected == nil)
    }

    @Test func archiveWrittenBeforeRejectionStorageDecodesDirectly() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let oldJSON = #"{"servers":[{"enabledAt":"2026-11-01T07:00:00Z","group":"test-hub","hubID":"hub-test","anchor":"AQID","pending":[{"id":"old-queued-report","title":"Workout report","activity":"Running","source":"Watch","start":"2026-11-01T08:00:00Z","end":"2026-11-01T08:40:00Z","enabled_at":"2026-11-01T07:00:00Z","duration":2400,"distance":6000,"energy":400,"heart_rate":[]}]}]}"#
        try Data(oldJSON.utf8).write(to: folder.appending(path: "state.json"))

        let reports = WorkoutReports(folder: folder)
        let entry = try #require(reports.snapshot().servers.first { $0.scope == Self.testScope })
        #expect(entry.pending.map(\.id) == ["old-queued-report"])
        #expect(try Self.serverDisk(in: folder).rejected == nil)

        let uploads = Uploads()
        #expect(try await reports.upload(for: Self.testScope, api: Self.makeAPI(uploads, failing: "", status: 400),
                                        isAuthorized: { true }) == 0)
        #expect(await uploads.ids == ["old-queued-report"])
        let saved = try Self.serverDisk(in: folder)
        #expect(saved.pending.isEmpty)
        #expect(saved.rejected == nil)
    }

    @Test func networkFailureKeepsReportPendingAndRecordsNoRejection() async throws {
        let first = Self.report("offline-first"), second = Self.report("offline-second")
        let folder = try Self.writeState([
            WorkoutReports.ServerState(enabledAt: first.start, group: Self.testScope.group,
                                       hubID: Self.testScope.hubID, pending: [first, second])
        ])
        defer { try? FileManager.default.removeItem(at: folder) }
        let api = APIClient(config: ServerConfig(url: URL(string: "https://hub.invalid")!, token: "token-test"), transport: { _ in
            throw URLError(.notConnectedToInternet)
        })
        let reports = WorkoutReports(folder: folder)
        do {
            _ = try await reports.upload(for: Self.testScope, api: api, isAuthorized: { true })
            Issue.record("offline request was accepted")
        } catch let error as URLError {
            #expect(error.code == .notConnectedToInternet)
        }
        #expect(try Self.pending(in: folder) == [first.id, second.id])
        #expect(try Self.serverDisk(in: folder).rejected == nil)
    }

    @Test func authorizationRevokedStopsFurtherUploadsAndDoesNotAdvanceState() async throws {
        let first = Self.report("auth-first"), second = Self.report("auth-second")
        let folder = try Self.writeState([
            WorkoutReports.ServerState(enabledAt: first.start, group: Self.testScope.group,
                                       hubID: Self.testScope.hubID, pending: [first, second])
        ])
        defer { try? FileManager.default.removeItem(at: folder) }
        let uploads = Uploads()
        let reports = WorkoutReports(folder: folder)
        var checks = 0
        let result = try await reports.upload(
            for: Self.testScope,
            api: Self.makeAPI(uploads, failing: first.id, status: 400),
            isAuthorized: {
                checks += 1
                return checks == 1
            }
        )
        // The refusal arrived, but the stale-write guard stops before persisting the removal when scope authority is gone.
        #expect(result == 1)
        #expect(await uploads.ids == [first.id])
        #expect(try Self.pending(in: folder) == [first.id, second.id])
        #expect(try Self.serverDisk(in: folder).rejected == nil)

        // With authority already gone, nothing is sent at all.
        let silentFolder = try Self.writeState([
            WorkoutReports.ServerState(enabledAt: first.start, group: Self.testScope.group,
                                       hubID: Self.testScope.hubID, pending: [first])
        ])
        defer { try? FileManager.default.removeItem(at: silentFolder) }
        let silentUploads = Uploads()
        let silent = WorkoutReports(folder: silentFolder)
        #expect(try await silent.upload(for: Self.testScope,
                                       api: Self.makeAPI(silentUploads, failing: "", status: 400),
                                       isAuthorized: { false }) == 0)
        #expect(await silentUploads.ids.isEmpty)
        #expect(try Self.pending(in: silentFolder) == [first.id])
    }

    @Test func failedStateWriteDoesNotMoveTheReportIntoRejected() async throws {
        let bad = Self.report()
        let (reports, api, _, folder) = try Self.outbox([bad], failing: bad.id, status: 400)
        defer {
            try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: folder.path)
            try? FileManager.default.removeItem(at: folder)
        }
        try FileManager.default.setAttributes([.posixPermissions: 0o555], ofItemAtPath: folder.path)
        do {
            _ = try await reports.upload(for: Self.testScope, api: api, isAuthorized: { true })
            Issue.record("unwritable state directory did not fail the save")
        } catch {
            // The atomic write fails before any in-memory state advances.
        }
        #expect(try Self.pending(in: folder) == [bad.id])
        #expect(try Self.serverDisk(in: folder).rejected == nil)
        let inMemory = reports.snapshot().servers.first { $0.scope == Self.testScope }
        #expect(inMemory?.pending.map(\.id) == [bad.id])
    }

    @Test(arguments: [401, 403, 404, 429, 500, 503])
    func otherFailuresKeepTheOutbox(status: Int) async throws {
        let first = Self.report(), second = Self.report()
        let (reports, api, uploads, folder) = try Self.outbox([first, second], failing: first.id, status: status)
        defer { try? FileManager.default.removeItem(at: folder) }
        do {
            _ = try await reports.upload(for: Self.testScope, api: api, isAuthorized: { true })
            Issue.record("HTTP \(status) emptied the outbox")
        } catch let error as APIError {
            #expect(error.status == status)
        }
        #expect(await uploads.ids == [first.id])
        #expect(try Self.pending(in: folder) == [first.id, second.id])
    }

    @Test func newInstallDoesNotOptIn() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let model = Self.makeModel(hubs: [serverA], recorder: recorder)
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        let reports = WorkoutReports(folder: folder)
        #expect(!reports.isEnabled(for: model))
        #expect(reports.error(for: model) == nil)
    }

    @Test func unreadableConsentFailsClosed() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try Data("broken state".utf8).write(to: folder.appending(path: "state.json"))
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let model = Self.makeModel(hubs: [serverA], recorder: recorder)
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        let reports = WorkoutReports(folder: folder)
        #expect(!reports.isEnabled(for: model))
        #expect(reports.error(for: model) != nil)
    }

    @Test func restartPreservesConsentAndPendingMeasurements() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let start = Date(timeIntervalSince1970: 1_700_000_000)
        let report = WorkoutReports.Report(id: UUID().uuidString, title: "Workout report", activity: "Running",
            source: "Test", start: start, end: start.addingTimeInterval(600), enabled_at: start,
            duration: 600, distance: nil, energy: nil, heart_rate: [])
        let entry = WorkoutReports.ServerState(
            enabledAt: start,
            group: Self.testScope.group,
            hubID: Self.testScope.hubID,
            anchor: Data([1, 2]),
            pending: [report]
        )
        let state = WorkoutReports.State(servers: [entry])
        let file = folder.appending(path: "state.json")
        try JSON.encoder.encode(state).write(to: file)
        let recorder = RecordedRequests()
        let server = Self.makeHub(identifier: "server-test", group: Self.testScope.group, host: "server-test.invalid", hubID: Self.testScope.hubID)
        let model = Self.makeModel(hubs: [server], recorder: recorder)
        model.link(Self.testScope.group)?.received(HubHello(features: ["modules", "module.health"], hubID: Self.testScope.hubID))
        let reports = WorkoutReports(folder: folder)
        #expect(reports.isEnabled(for: model))
        let link = try #require(model.link(Self.testScope.group))
        for flags in [[], ["module.health"], ["modules", "module.recording"]] {
            link.received(HubHello(features: flags, hubID: Self.testScope.hubID))
            #expect(!reports.isEnabled(for: model))
            #expect(reports.verifiedScope(for: model) == nil)
        }
        link.received(HubHello(features: ["modules", "module.health"], hubID: Self.testScope.hubID))
        #expect(reports.isEnabled(for: model))
        let restored = try JSON.decoder.decode(WorkoutReports.State.self, from: Data(contentsOf: file))
        let restoredEntry = try #require(restored.servers.first { item in item.scope == Self.testScope })
        #expect(restoredEntry.enabledAt == start)
        #expect(restoredEntry.pending.first?.id == report.id)
        #expect(restoredEntry.pending.first?.distance == nil)
        #expect(restoredEntry.anchor == Data([1, 2]))
    }

    @Test func aReportQueuedBeforeSplitsStillGoesOut() throws {
        let old = #"{"id":"12345678-1234-1234-1234-123456789abc","title":"Workout report","activity":"Running","source":"Watch","start":"2026-11-01T08:00:00Z","end":"2026-11-01T08:40:00Z","enabled_at":"2026-11-01T07:00:00Z","duration":2400,"distance":6000,"energy":400,"heart_rate":[]}"#
        let report = try JSON.decoder.decode(WorkoutReports.Report.self, from: Data(old.utf8))
        #expect(report.splits == nil && report.elevation_gain == nil && report.heart_rate_max == nil)
        let sent = try #require(String(data: JSON.encoder.encode(report), encoding: .utf8))
        #expect(!sent.contains("splits") && !sent.contains("elevation_gain"))
    }

    private actor RecordedRequests {
        private(set) var entries: [(host: String, reportID: String)] = []
        private var pausedHost: String?
        private var pausedID: String?
        private var arrivedContinuation: CheckedContinuation<Void, Never>?
        private var releaseContinuation: CheckedContinuation<Void, Never>?
        private var arrived = false

        func pause(host: String, reportID: String) {
            pausedHost = host
            pausedID = reportID
            arrived = false
        }

        func waitUntilPaused() async {
            if arrived { return }
            await withCheckedContinuation { continuation in
                arrivedContinuation = continuation
            }
        }

        func resumePaused() {
            releaseContinuation?.resume()
            releaseContinuation = nil
        }

        func append(host: String, reportID: String) async {
            entries.append((host: host, reportID: reportID))
            if host == pausedHost && reportID == pausedID {
                pausedHost = nil
                pausedID = nil
                arrived = true
                arrivedContinuation?.resume()
                arrivedContinuation = nil
                await withCheckedContinuation { continuation in
                    releaseContinuation = continuation
                }
            }
        }

        func reportIDs(for host: String) -> [String] {
            entries.filter { item in item.host == host }.map(\.reportID)
        }
    }

    @MainActor private final class MockPlatform {
        var readCallCount = 0
        var observerStartCount = 0
        var observerStopCount = 0
        var nextReadResult: (reports: [WorkoutReports.Report], nextAnchor: Data?) = ([], nil)
        var wakeCallback: (@MainActor () async -> Void)?

        func hooks() -> WorkoutReports.PlatformHooks {
            WorkoutReports.PlatformHooks(
                isHealthDataAvailable: { true },
                requestAuthorization: {},
                askForNewTypes: {},
                readWorkouts: { _, _ in
                    self.readCallCount += 1
                    return self.nextReadResult
                },
                startObserver: { callback in
                    self.observerStartCount += 1
                    self.wakeCallback = callback
                    return true
                },
                stopObserver: {
                    self.observerStopCount += 1
                    self.wakeCallback = nil
                }
            )
        }
    }

    private static func makeHub(identifier: String, group: String, host: String, hubID: String?) -> PairedHub {
        PairedHub(
            id: identifier,
            config: ServerConfig(url: URL(string: "https://\(host)")!, token: "token-\(identifier)"),
            group: group,
            hubID: hubID
        )
    }

    private static func makeModel(hubs: [PairedHub], recorder: RecordedRequests) -> AppModel {
        let stateFolder = FileManager.default.temporaryDirectory.appending(path: "workout-model-" + UUID().uuidString)
        let defaults = UserDefaults(suiteName: "WorkoutReportsTests." + UUID().uuidString)!
        let model = AppModel(stateFolder: stateFolder, readHubRegistry: { .registry(HubRegistry()) },
                             hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in throw URLError(.badURL) }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: hubs)
        model.hubGroup = hubs.first?.group ?? ""
        model.buildLinks()
        installTransports(model, recorder: recorder)
        return model
    }

    private static func installTransports(_ model: AppModel, recorder: RecordedRequests) {
        for link in model.links {
            let host = link.config.url.host ?? ""
            link.transportForTests = { request in
                if request.path == "/api/v1/assistant/health/workouts", let body = request.body {
                    let report = try JSON.decoder.decode(WorkoutReports.Report.self, from: body)
                    await recorder.append(host: host, reportID: report.id)
                }
                return Data(#"{"accepted":true}"#.utf8)
            }
        }
    }

    @Test func switchToUnauthorizedServerHidesEnabledAndErrorThenReturningResumes() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let queuedA = Self.report("server-a-pending")
        let entryA = WorkoutReports.ServerState(
            enabledAt: queuedA.start,
            group: "",
            hubID: "hub-a",
            anchor: Data([10]),
            pending: [queuedA],
            lastError: "server a error"
        )
        try JSON.encoder.encode(WorkoutReports.State(servers: [entryA])).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        platform.nextReadResult = (reports: [], nextAnchor: Data([11]))
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let serverB = Self.makeHub(identifier: "server-b", group: "g1", host: "server-b.invalid", hubID: "hub-b")
        let model = Self.makeModel(hubs: [serverA, serverB], recorder: recorder)
        model.workoutReports = reports
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        model.link("g1")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))
        reports.syncObservation(for: model)
        #expect(reports.isEnabled(for: model))
        #expect(reports.error(for: model) == "server a error")
        #expect(reports.observerActive)

        let staleWake = platform.wakeCallback
        model.hubGroup = "g1"
        reports.handleHubChanged(model: model)
        await staleWake?()
        #expect(!reports.isEnabled(for: model))
        #expect(reports.error(for: model) == nil)
        #expect(!reports.observerActive)
        await reports.refresh(model: model)
        #expect(await recorder.reportIDs(for: "server-b.invalid").isEmpty)
        #expect(platform.readCallCount == 0)

        model.hubGroup = ""
        reports.handleHubChanged(model: model)
        #expect(reports.isEnabled(for: model))
        #expect(reports.observerActive)
        await reports.scheduledRefresh?.value
        #expect(await recorder.reportIDs(for: "server-a.invalid") == ["server-a-pending"])
        #expect(await recorder.reportIDs(for: "server-b.invalid").isEmpty)
        let savedA = try #require(reports.snapshot().servers.first { item in item.hubID == "hub-a" })
        #expect(savedA.anchor == Data([11]))
        #expect(savedA.pending.isEmpty)
    }

    @Test func twoServersEnableIndependentlyWithoutOverwritingEachOther() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let serverB = Self.makeHub(identifier: "server-b", group: "g1", host: "server-b.invalid", hubID: "hub-b")
        let model = Self.makeModel(hubs: [serverA, serverB], recorder: recorder)
        model.workoutReports = reports
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        model.link("g1")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))

        await reports.setEnabled(true, model: model)
        platform.nextReadResult = (reports: [Self.report("report-a")], nextAnchor: Data([1]))
        await reports.refresh(model: model)

        model.hubGroup = "g1"
        reports.handleHubChanged(model: model)
        #expect(!reports.isEnabled(for: model))
        await reports.setEnabled(true, model: model)
        platform.nextReadResult = (reports: [Self.report("report-b")], nextAnchor: Data([2]))
        await reports.refresh(model: model)

        #expect(await recorder.reportIDs(for: "server-a.invalid") == ["report-a"])
        #expect(await recorder.reportIDs(for: "server-b.invalid") == ["report-b"])
        let stateA = try #require(reports.snapshot().servers.first { item in item.hubID == "hub-a" })
        let stateB = try #require(reports.snapshot().servers.first { item in item.hubID == "hub-b" })
        #expect(stateA.anchor == Data([1]))
        #expect(stateB.anchor == Data([2]))

        await reports.setEnabled(false, model: model)
        #expect(!reports.isEnabled(for: model))
        model.hubGroup = ""
        reports.handleHubChanged(model: model)
        #expect(reports.isEnabled(for: model))
        let preservedA = try #require(reports.snapshot().servers.first { item in item.hubID == "hub-a" })
        #expect(preservedA.anchor == Data([1]))
    }

    @Test func unpairAndPairDifferentServerReusingDefaultGroupDoesNotSendPreviousPendingReports() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let queuedReport = Self.report("queued-from-server-a")
        let entryA = WorkoutReports.ServerState(
            enabledAt: queuedReport.start,
            group: "",
            hubID: "hub-a",
            anchor: Data([7]),
            pending: [queuedReport]
        )
        try JSON.encoder.encode(WorkoutReports.State(servers: [entryA])).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let model = Self.makeModel(hubs: [serverA], recorder: recorder)
        model.workoutReports = reports
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        reports.syncObservation(for: model)
        #expect(reports.observerActive)

        reports.forgetAll()
        #expect(!reports.observerActive)
        #expect(reports.snapshot().servers.isEmpty)

        let serverB = Self.makeHub(identifier: "server-b", group: "", host: "server-b.invalid", hubID: "hub-b")
        let replacement = Self.makeModel(hubs: [serverB], recorder: recorder)
        replacement.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))
        #expect(!reports.isEnabled(for: replacement))
        #expect(WorkoutReports(folder: folder).snapshot().servers.isEmpty)
        await reports.refresh(model: replacement)
        #expect(await recorder.reportIDs(for: "server-b.invalid").isEmpty)
        #expect(platform.readCallCount == 0)
    }

    @Test func legacyStateWithoutVerifiedHubIdentityDoesNotSendReports() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let legacyJSON = #"{"enabledAt":"2026-11-01T07:00:00Z","group":"","anchor":"AQID","pending":[{"id":"legacy-queued-report","title":"Workout report","activity":"Running","source":"Watch","start":"2026-11-01T08:00:00Z","end":"2026-11-01T08:40:00Z","enabled_at":"2026-11-01T07:00:00Z","duration":2400,"distance":6000,"energy":400,"heart_rate":[]}]}"#
        try Data(legacyJSON.utf8).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverB = Self.makeHub(identifier: "server-b", group: "", host: "server-b.invalid", hubID: "hub-b")
        let model = Self.makeModel(hubs: [serverB], recorder: recorder)
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))
        #expect(reports.snapshot().servers.isEmpty)
        #expect(!reports.isEnabled(for: model))
        #expect(reports.snapshot().legacy?.pending.map(\.id) == ["legacy-queued-report"])
        await reports.refresh(model: model)
        #expect(await recorder.reportIDs(for: "server-b.invalid").isEmpty)
        #expect(platform.readCallCount == 0)
    }

    @Test func switchingHubMidUploadStopsFurtherUploadsAndPreventsStaleWrite() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let firstReport = Self.report("mid-flight-1")
        let secondReport = Self.report("mid-flight-2")
        let entryA = WorkoutReports.ServerState(
            enabledAt: firstReport.start,
            group: "",
            hubID: "hub-a",
            anchor: Data([4]),
            pending: [firstReport, secondReport]
        )
        try JSON.encoder.encode(WorkoutReports.State(servers: [entryA])).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        await recorder.pause(host: "server-a.invalid", reportID: "mid-flight-1")
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let serverB = Self.makeHub(identifier: "server-b", group: "g1", host: "server-b.invalid", hubID: "hub-b")
        let model = Self.makeModel(hubs: [serverA, serverB], recorder: recorder)
        model.workoutReports = reports
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        model.link("g1")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))

        let refreshTask = Task { await reports.refresh(model: model) }
        await recorder.waitUntilPaused()
        model.hubGroup = "g1"
        reports.handleHubChanged(model: model)
        await recorder.resumePaused()
        await refreshTask.value

        #expect(await recorder.reportIDs(for: "server-a.invalid") == ["mid-flight-1"])
        #expect(await recorder.reportIDs(for: "server-b.invalid").isEmpty)
        #expect(reports.error(for: model) == nil)
        #expect(try Self.pending(in: folder, scope: WorkoutReports.HubScope(group: "", hubID: "hub-a")) == ["mid-flight-1", "mid-flight-2"])
    }

    @Test func backgroundWakeOnUnverifiedOrUnauthorizedServerSendsNothing() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let queuedA = Self.report("wake-queued-a")
        let entryA = WorkoutReports.ServerState(
            enabledAt: queuedA.start,
            group: "",
            hubID: "hub-a",
            anchor: Data([9]),
            pending: [queuedA]
        )
        try JSON.encoder.encode(WorkoutReports.State(servers: [entryA])).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let unverifiedServer = Self.makeHub(identifier: "server-unverified", group: "", host: "server-unverified.invalid", hubID: nil)
        let model = Self.makeModel(hubs: [unverifiedServer], recorder: recorder)
        reports.syncObservation(for: model)
        #expect(!reports.observerActive)
        #expect(!reports.canToggle(for: model))
        #expect(!reports.isEnabled(for: model))
        await reports.refresh(model: model)
        #expect(await recorder.reportIDs(for: "server-unverified.invalid").isEmpty)
        #expect(platform.readCallCount == 0)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["PERSONA_DISPOSABLE_WORKOUT_TESTS"] == "1"))
    func failedRevocationCannotRestoreConsentAfterRestart() throws {
        let (reports, _, _, folder) = try Self.outbox([Self.report("queued")], failing: "", status: 400)
        let saved = folder.appendingPathExtension("saved")
        defer {
            try? FileManager.default.removeItem(at: folder)
            try? FileManager.default.removeItem(at: saved)
        }
        try FileManager.default.moveItem(at: folder, to: saved)
        try Data().write(to: folder)
        reports.forgetAll()
        #expect(reports.snapshot().servers.isEmpty)
        #expect(reports.loadError != nil)
        try FileManager.default.removeItem(at: folder)
        try FileManager.default.moveItem(at: saved, to: folder)
        let reopened = WorkoutReports(folder: folder)
        #expect(reopened.snapshot().servers.isEmpty)
        #expect(reopened.loadError != nil)
        reopened.forgetAll()
    }

    @Test func changedRouteCannotReceiveAnUnverifiedReport() async throws {
        let (reports, original, uploads, folder) = try Self.outbox([Self.report("queued")], failing: "", status: 400)
        defer { try? FileManager.default.removeItem(at: folder) }
        var routed = original
        routed.requestRoute = { ServerConfig(url: URL(string: "https://other.invalid")!, token: "other") }
        _ = try await reports.upload(for: Self.testScope, api: routed, isAuthorized: { true })
        #expect(await uploads.ids.isEmpty)
        #expect(try Self.pending(in: folder) == ["queued"])
    }

    @Test func memberChangeRequiresFreshHelloAndKeepsTheVerifiedPrimary() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let primary = Self.makeHub(identifier: "first", group: "", host: "first.invalid", hubID: "hub-a")
        let member = Self.makeHub(identifier: "second", group: "", host: "second.invalid", hubID: "hub-b")
        let recorder = RecordedRequests()
        let model = Self.makeModel(hubs: [primary, member], recorder: recorder)
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        model.workoutReports = reports
        let link = try #require(model.link(""))
        link.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        await reports.setEnabled(true, model: model)
        link.fallback = member.config
        Self.installTransports(model, recorder: recorder)
        #expect(!reports.canToggle(for: model))
        await reports.refresh(model: model)
        #expect(platform.readCallCount == 0)
        link.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        platform.nextReadResult = ([Self.report("forwarded")], Data([5]))
        await reports.refresh(model: model)
        #expect(await recorder.reportIDs(for: "second.invalid") == ["forwarded"])
        link.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))
        reports.handleHello(model: model)
        #expect(!reports.isEnabled(for: model))
        #expect(!reports.observerActive)
        await reports.setEnabled(true, model: model)
        reports.forgetGroups([primary.group], model: model, removing: primary)
        #expect(reports.snapshot().servers.map(\.hubID) == ["hub-b"])
        #expect(WorkoutReports(folder: folder).snapshot().servers.map(\.hubID) == ["hub-b"])
    }

    @Test func rejectedReportsAreScopedToTheVerifiedHub() async throws {
        let scopeA = WorkoutReports.HubScope(group: "", hubID: "hub-a")
        let scopeB = WorkoutReports.HubScope(group: "g1", hubID: "hub-b")
        let reportA = Self.report("scope-a")
        let reportB1 = Self.report("scope-b-1")
        let reportB2 = Self.report("scope-b-2")
        let folder = try Self.writeState([
            WorkoutReports.ServerState(enabledAt: reportA.start, group: scopeA.group, hubID: scopeA.hubID,
                                       rejected: [WorkoutReports.RejectedReport(id: reportA.id, report: reportA, statusCode: 400)]),
            WorkoutReports.ServerState(enabledAt: reportB1.start, group: scopeB.group, hubID: scopeB.hubID,
                                       rejected: [
                                        WorkoutReports.RejectedReport(id: reportB1.id, report: reportB1, statusCode: 413),
                                        WorkoutReports.RejectedReport(id: reportB2.id, report: reportB2, statusCode: 422)
                                       ])
        ])
        defer { try? FileManager.default.removeItem(at: folder) }
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverA = Self.makeHub(identifier: "server-a", group: "", host: "server-a.invalid", hubID: "hub-a")
        let serverB = Self.makeHub(identifier: "server-b", group: "g1", host: "server-b.invalid", hubID: "hub-b")
        let serverC = Self.makeHub(identifier: "server-c", group: "g2", host: "server-c.invalid", hubID: "hub-c")
        let model = Self.makeModel(hubs: [serverA, serverB, serverC], recorder: recorder)
        model.workoutReports = reports
        model.link("")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-a"))
        model.link("g1")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))

        #expect(reports.rejectedReports(for: model).map(\.id) == ["scope-a"])
        model.hubGroup = "g1"
        reports.handleHubChanged(model: model)
        await reports.scheduledRefresh?.value
        #expect(reports.rejectedReports(for: model).map(\.id) == ["scope-b-1", "scope-b-2"])

        // A paired hub that has not completed a verified hello exposes nothing.
        model.hubGroup = "g2"
        reports.handleHubChanged(model: model)
        await reports.scheduledRefresh?.value
        #expect(reports.rejectedReports(for: model).isEmpty)
    }

    @Test func forgetGroupRemovesOnlyForgottenServerAndKeepsOtherServerQueue() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let reportA = Self.report("keep-check-a")
        let reportB = Self.report("keep-check-b")
        let rejectedA = WorkoutReports.RejectedReport(id: "rejected-a", report: reportA, statusCode: 400)
        let rejectedB = WorkoutReports.RejectedReport(id: "rejected-b", report: reportB, statusCode: 422)
        let entryA = WorkoutReports.ServerState(enabledAt: reportA.start, group: "", hubID: "hub-a", anchor: Data([1]),
                                                pending: [reportA], rejected: [rejectedA])
        let entryB = WorkoutReports.ServerState(enabledAt: reportB.start, group: "g1", hubID: "hub-b", anchor: Data([2]),
                                                pending: [reportB], rejected: [rejectedB])
        try JSON.encoder.encode(WorkoutReports.State(servers: [entryA, entryB])).write(to: folder.appending(path: "state.json"))
        let platform = MockPlatform()
        let reports = WorkoutReports(folder: folder, deliversInBackground: true, hooks: platform.hooks())
        let recorder = RecordedRequests()
        let serverB = Self.makeHub(identifier: "server-b", group: "g1", host: "server-b.invalid", hubID: "hub-b")
        let model = Self.makeModel(hubs: [serverB], recorder: recorder)
        model.link("g1")?.received(HubHello(features: ["modules", "module.health"], hubID: "hub-b"))
        reports.forgetGroups([""], model: model)
        #expect(reports.snapshot().servers.map(\.hubID) == ["hub-b"])
        #expect(try Self.pending(in: folder, scope: WorkoutReports.HubScope(group: "g1", hubID: "hub-b")) == ["keep-check-b"])
        let disk = try JSON.decoder.decode(WorkoutReports.State.self,
                                          from: Data(contentsOf: folder.appending(path: "state.json")))
        let keptB = try #require(disk.servers.first { $0.hubID == "hub-b" })
        #expect(keptB.rejected?.map(\.id) == ["rejected-b"])
        #expect(reports.isEnabled(for: model))
        #expect(reports.observerActive)
    }
}

/// Per-kilometre splits from a workout's distance samples (#2526).
struct WorkoutSplitsTests {
    private let start = Date(timeIntervalSince1970: 1_700_000_000)

    /// Samples of `meters` every `seconds` from the start.
    private func steady(_ count: Int, meters: Double, seconds: Double) -> [WorkoutSplits.Sample] {
        (0..<count).map { i in
            WorkoutSplits.Sample(start: start.addingTimeInterval(Double(i) * seconds),
                                 end: start.addingTimeInterval(Double(i + 1) * seconds), meters: meters)
        }
    }

    @Test func anEvenRunGivesEvenKilometresAndDropsThePartOne() {
        // 2.5 km at 5 min/km, a sample every 30 s.
        let samples = steady(25, meters: 100, seconds: 30)
        let splits = WorkoutSplits.of(samples, start: start, end: start.addingTimeInterval(750), paused: [])
        #expect(splits == [WorkoutSplit(km: 1, seconds: 300), WorkoutSplit(km: 2, seconds: 300)])
    }

    @Test func aPauseIsLeftOut() {
        // 1 km at 5 min/km, then a 2-minute pause, then another km.
        let first = steady(10, meters: 100, seconds: 30)
        let second = steady(10, meters: 100, seconds: 30).map {
            WorkoutSplits.Sample(start: $0.start.addingTimeInterval(420), end: $0.end.addingTimeInterval(420), meters: $0.meters)
        }
        let pause = DateInterval(start: start.addingTimeInterval(300), duration: 120)
        let splits = WorkoutSplits.of(first + second, start: start, end: start.addingTimeInterval(720), paused: [pause])
        #expect(splits.map(\.seconds) == [300, 300])
    }

    @Test func aKilometreInsideOneSampleIsSharedOut() {
        // One sample of 2 km over 10 minutes: each km took 5 minutes.
        let sample = WorkoutSplits.Sample(start: start, end: start.addingTimeInterval(600), meters: 2000)
        #expect(WorkoutSplits.of([sample], start: start, end: start.addingTimeInterval(600), paused: []).map(\.seconds) == [300, 300])
    }

    @Test func samplesThatCannotGiveASensibleSplitGiveNone() {
        let end = start.addingTimeInterval(600)
        let instant = WorkoutSplits.Sample(start: start, end: start, meters: 1500)
        #expect(WorkoutSplits.of([instant], start: start, end: end, paused: []).isEmpty, "a kilometre in no time")
        let before = WorkoutSplits.Sample(start: start.addingTimeInterval(-60), end: start.addingTimeInterval(300), meters: 1200)
        #expect(WorkoutSplits.of([before], start: start, end: end, paused: []).isEmpty, "a sample from before the workout")
        #expect(WorkoutSplits.of([], start: start, end: end, paused: []).isEmpty)
    }

    @Test func pausesComeFromTheWorkoutsEvents() {
        let at = { (s: Double) in self.start.addingTimeInterval(s) }
        let paused = WorkoutSplits.pauses([(.pause, at(100)), (.resume, at(160)), (.motionPaused, at(300)),
                                           (.motionResumed, at(330)), (.lap, at(400)), (.pause, at(500))], end: at(600))
        #expect(paused == [DateInterval(start: at(100), end: at(160)), DateInterval(start: at(300), end: at(330)),
                           DateInterval(start: at(500), end: at(600))])
        #expect(WorkoutSplits.active(from: at(0), to: at(600), paused: paused) == 600 - 60 - 30 - 100)
    }
}
import PersonaWire
