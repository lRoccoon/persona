import Foundation
import Synchronization
import Testing
@testable import Persona

@Suite(.timeLimit(.minutes(1)))
struct HubSmartRouteTests {
    private let primary = route("primary", center: true)
    private let alternate = route("alternate", address: 1)
    private let third = route("third", address: 2)

    @Test func overlappingProbeWinsByElapsedTimeAfterAnEarlierAnswer() async throws {
        let clock = RouteTestClock()
        let probes = RouteTestProbes([primary, alternate, third], clock: clock)
        var starts = probes.starts.makeAsyncIterator()
        let race = startRace([primary, alternate, third], clock: clock, probes: probes)
        defer { race.cancel() }

        let first = try #require(await starts.next())
        #expect(first.candidate == primary)
        #expect(first.at == .zero)
        clock.advance(by: .milliseconds(200))
        let second = try #require(await starts.next())
        #expect(second.candidate == alternate)
        #expect(second.at == .milliseconds(200))

        clock.advance(by: .milliseconds(50))
        await probes.finish(primary, with: .answers)
        try await expectComparisonDeadline(.milliseconds(450), on: clock)
        clock.advance(by: .milliseconds(10))
        await probes.finish(alternate, with: .answers)

        let result = await race.value
        #expect(result.winner == alternate)
        #expect(result.tried.map(\.rtt) == [.milliseconds(250), .milliseconds(60), nil])
        #expect(result.tried.map(\.outcome) == [.answers, .answers, .unknown])
        #expect(await probes.asked == [primary, alternate])
    }

    @Test func firstAnswerStopsNewProbesAndBoundsTheComparison() async throws {
        let clock = RouteTestClock()
        let probes = RouteTestProbes([primary, alternate, third], clock: clock)
        var starts = probes.starts.makeAsyncIterator()
        let race = startRace([primary, alternate, third], clock: clock, probes: probes)
        defer { race.cancel() }

        _ = try #require(await starts.next())
        clock.advance(by: .milliseconds(200))
        _ = try #require(await starts.next())
        clock.advance(by: .milliseconds(50))
        await probes.finish(primary, with: .answers)
        try await expectComparisonDeadline(.milliseconds(450), on: clock)

        // The third probe would normally start at 400 ms. The second is still in flight at 450 ms.
        clock.advance(by: .milliseconds(150))
        clock.advance(by: .milliseconds(50))
        let result = await race.value
        #expect(result.winner == primary)
        #expect(result.tried.map(\.outcome) == [.answers, .unknown, .unknown])
        #expect(await probes.asked == [primary, alternate])
    }

    @Test func failedVerificationStartsTheNextProbeWithoutTheStagger() async throws {
        let clock = RouteTestClock()
        let probes = RouteTestProbes([primary, alternate, third], clock: clock)
        var starts = probes.starts.makeAsyncIterator()
        let race = startRace([primary, alternate, third], clock: clock, probes: probes)
        defer { race.cancel() }

        _ = try #require(await starts.next())
        clock.advance(by: .milliseconds(10))
        await probes.finish(primary, with: .notYourHub)
        let second = try #require(await starts.next())
        #expect(second.candidate == alternate)
        #expect(second.at == .milliseconds(10))
        clock.advance(by: .milliseconds(15))
        await probes.finish(alternate, with: .untrusted)
        let last = try #require(await starts.next())
        #expect(last.candidate == third)
        #expect(last.at == .milliseconds(25))
        clock.advance(by: .milliseconds(40))
        await probes.finish(third, with: .answers)

        let result = await race.value
        #expect(result.winner == third)
        #expect(result.tried.map(\.outcome) == [.notYourHub, .untrusted, .answers])
        #expect(result.tried.map(\.rtt) == [nil, nil, .milliseconds(40)])
    }

    @Test func aSingleEndpointDialsWithoutAHealthProbe() async {
        let (picked, tried) = await HubRoute.pickTried([primary]) { _ in
            Issue.record("The only endpoint should be dialed directly.")
            return .unreachable
        }
        #expect(picked == primary)
        #expect(tried.isEmpty)
    }

    @Test func aManuallyOrderedEndpointKeepsItsPriority() async throws {
        let clock = RouteTestClock()
        let pinned = Self.route("pinned", manual: true)
        let probes = RouteTestProbes([pinned, alternate], clock: clock)
        var starts = probes.starts.makeAsyncIterator()
        let race = startRace([pinned, alternate], clock: clock, probes: probes)
        defer { race.cancel() }

        _ = try #require(await starts.next())
        _ = try #require(await starts.next())
        await probes.finish(alternate, with: .answers)
        try await expectComparisonDeadline(HubRoute.priorityGrace, on: clock)
        clock.advance(by: .milliseconds(70))
        await probes.finish(pinned, with: .answers)
        #expect(await race.value.winner == pinned)
    }

    @MainActor @Test func provenPreferencesAreScopedToTransportAndAvailableCandidates() {
        let candidates = [primary, alternate, third]
        var preferences = HubRoute.Preferences()
        preferences.record([sample(primary, 120), sample(alternate, 100)], winner: alternate, on: .wifi)
        preferences.record([sample(primary, 20)], winner: nil, on: .wifi)
        preferences.record([sample(primary, 300), sample(third, 70)], winner: third, on: .cellular)

        #expect(preferences.order(candidates, on: .wifi).first == alternate)
        #expect(preferences.order(candidates, on: .cellular).first == third)
        #expect(preferences.order(candidates, on: .wired) == candidates)
        #expect(preferences.order(candidates, on: .other) == candidates)
        #expect(preferences.order([primary, third], on: .wifi) == [primary, third])

        let manual = Self.route("manual", manual: true)
        #expect(preferences.order([manual, alternate], on: .wifi) == [manual, alternate])
    }

    @Test func onlyKnownPairingAddressesUseAutomaticOrderingAfterReload() throws {
        let hub = PairedHub(config: primary.config, hubID: "primary")
        var legacy = hub
        legacy.addresses = [HubAddress(url: alternate.url)]
        var automatic = hub
        automatic.mergePairingAddresses([primary.config, alternate.config])

        func reloaded(_ hub: PairedHub) throws -> [HubRoute.Candidate] {
            let encoded = try JSONEncoder().encode(HubRegistry(hubs: [hub]))
            let registry = try JSONDecoder().decode(HubRegistry.self, from: encoded)
            return HubRoute.candidates(registry, group: "")
        }

        #expect(try reloaded(legacy).map(\.manualOrder) == [true, true])
        #expect(try reloaded(automatic).map(\.manualOrder) == [false, false])
        let automaticBackup = try #require(try reloaded(automatic).last)
        #expect(automaticBackup.hubID == "primary")
    }

    @MainActor @Test func offlineMeshEndpointDoesNotReturnThroughThePreferenceCache() {
        let mesh = MeshHub(hubID: "peer", online: true, endpoints: [alternate.url.absoluteString])
        var hub = PairedHub(config: primary.config, hubID: "primary", mesh: [mesh])
        let candidates = HubRoute.candidates(HubRegistry(hubs: [hub]), group: "")
        var preferences = HubRoute.Preferences()
        guard let peer = candidates.first(where: { $0.url == alternate.url }) else {
            Issue.record("The online peer is missing.")
            return
        }
        preferences.record([sample(peer, 70)], winner: peer, on: .wifi)
        #expect(preferences.order(candidates, on: .wifi).first == peer)

        hub.mesh?[0].online = false
        let online = HubRoute.candidates(HubRegistry(hubs: [hub]), group: "")
        #expect(preferences.order(online, on: .wifi).map(\.url) == [primary.url])
    }

    @Test func aRetainedRelayWithAnUnknownMemberIDMustVerifyThePairedCenter() throws {
        let mesh = HubRoute.meshWithMember(nil, centerID: "primary", centerName: nil,
                                          memberID: nil, memberName: nil, memberURL: alternate.url)
        let hub = PairedHub(config: primary.config, hubID: "primary", mesh: mesh)
        let candidates = HubRoute.candidates(HubRegistry(hubs: [hub]), group: "")
        let relay = try #require(candidates.first(where: { $0.url == alternate.url }))
        #expect(relay.hubID == "primary")
        #expect(relay.allowCenter)

        func outcome(center: String) -> HubOutcome {
            let data = Data(#"{"ok":true,"hub_id":"member","center":{"hub_id":"\#(center)"}}"#.utf8)
            return HubRoute.healthOutcome(status: 200, data: data, expectedHubID: relay.hubID, allowCenter: relay.allowCenter).outcome
        }
        #expect(outcome(center: "primary") == .answers)
        #expect(outcome(center: "unrelated") == .notYourHub)
    }

    @MainActor @Test(arguments: [
        (active: 200, alternative: 150, promotes: true),
        (active: 240, alternative: 185, promotes: false),
        (active: 100, alternative: 60, promotes: false)
    ])
    func switchingRequiresBothMinimumGainsOnTwoChecks(active: Int, alternative: Int, promotes: Bool) {
        var preferences = HubRoute.Preferences()
        let round = [sample(primary, active), sample(alternate, alternative)]
        #expect(preferences.challenger(round, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(round, active: primary, on: .wifi) == (promotes ? alternate : nil))
    }

    @MainActor @Test func bothInstantAndSmoothedMeasurementsMustQualify() {
        var preferences = HubRoute.Preferences()
        preferences.record([sample(primary, 200), sample(alternate, 300)], winner: primary, on: .wifi)
        let improved = [sample(primary, 200), sample(alternate, 100)]

        #expect(preferences.challenger(improved, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(improved, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(improved, active: primary, on: .wifi) == alternate)

        preferences.resetRecheck()
        let smallInstantGain = [sample(primary, 200), sample(alternate, 152)]
        #expect(preferences.challenger(smallInstantGain, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(smallInstantGain, active: primary, on: .wifi) == nil)
    }

    @MainActor @Test func aHealthyRoundAndAHealthFailureCannotConfirmEachOther() {
        var preferences = HubRoute.Preferences()
        let faster = [sample(primary, 200), sample(alternate, 100)]
        let failed = [failure(primary, .unreachable), sample(alternate, 100)]
        #expect(preferences.challenger(faster, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(failed, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(failed, active: primary, on: .wifi) == alternate)
    }

    @MainActor @Test func aChangeOfChallengerTransportOrHealthContinuityRestartsTheStreak() {
        var preferences = HubRoute.Preferences()
        let viaAlternate = [failure(primary, .unreachable), sample(alternate, 100)]
        let viaThird = [failure(primary, .unreachable), sample(third, 100)]
        #expect(preferences.challenger(viaAlternate, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(viaThird, active: primary, on: .wifi) == nil)
        #expect(preferences.challenger(viaThird, active: primary, on: .cellular) == nil)
        #expect(preferences.challenger([failure(primary, .unknown), sample(third, 100)], active: primary, on: .cellular) == nil)
        #expect(preferences.challenger(viaThird, active: primary, on: .cellular) == nil)
        #expect(preferences.challenger(viaThird, active: primary, on: .cellular) == third)
    }

    private static func route(_ host: String, center: Bool = false, address: Int = 0, manual: Bool = false) -> HubRoute.Candidate {
        HubRoute.Candidate(config: ServerConfig(url: URL(string: "https://\(host).invalid")!, token: "test"),
                           center: center, address: address, manualOrder: manual)
    }

    private func sample(_ candidate: HubRoute.Candidate, _ milliseconds: Int) -> HubRoute.Tried {
        .init(candidate: candidate, outcome: .answers, at: .distantPast, rtt: .milliseconds(milliseconds))
    }

    private func failure(_ candidate: HubRoute.Candidate, _ outcome: HubOutcome) -> HubRoute.Tried {
        .init(candidate: candidate, outcome: outcome, at: .distantPast)
    }

    private func startRace(_ candidates: [HubRoute.Candidate], clock: RouteTestClock, probes: RouteTestProbes)
        -> Task<(winner: HubRoute.Candidate?, tried: [HubRoute.Tried]), Never> {
        Task {
            defer {
                clock.finish()
                probes.finishStarts()
            }
            return await HubRoute.answeringTried(candidates, clock: clock, check: probes.check)
        }
    }

    private func expectComparisonDeadline(_ expected: Duration, on clock: RouteTestClock) async throws {
        var timers = clock.timers.makeAsyncIterator()
        var deadline = await timers.next()
        while let next = deadline, next < expected { deadline = await timers.next() }
        try #require(deadline == expected)
    }
}

/// Clock for controlling exactly when each race deadline and probe completes.
private final class RouteTestClock: Clock {
    struct Instant: InstantProtocol {
        var offset: Duration
        func advanced(by duration: Duration) -> Instant { Instant(offset: offset + duration) }
        func duration(to other: Instant) -> Duration { other.offset - offset }
        static func < (lhs: Instant, rhs: Instant) -> Bool { lhs.offset < rhs.offset }
    }

    private struct Sleeper {
        let deadline: Instant
        let continuation: CheckedContinuation<Void, Error>
    }

    private struct State {
        var now = Instant(offset: .zero)
        var sleepers: [UUID: Sleeper] = [:]
    }

    private let state = Mutex(State())
    private let deadlines = AsyncStream<Duration>.makeStream()

    var timers: AsyncStream<Duration> { deadlines.stream }
    var now: Instant { state.withLock { $0.now } }
    var minimumResolution: Duration { .zero }

    func finish() { deadlines.continuation.finish() }

    func sleep(until deadline: Instant, tolerance: Duration?) async throws {
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                state.withLock { state in
                    if Task.isCancelled {
                        continuation.resume(throwing: CancellationError())
                    } else if deadline <= state.now {
                        continuation.resume()
                    } else {
                        state.sleepers[id] = Sleeper(deadline: deadline, continuation: continuation)
                    }
                    deadlines.continuation.yield(deadline.offset)
                }
            }
        } onCancel: {
            let sleeper = state.withLock { $0.sleepers.removeValue(forKey: id) }
            sleeper?.continuation.resume(throwing: CancellationError())
        }
    }

    func advance(by duration: Duration) {
        let ready = state.withLock { state in
            state.now = state.now.advanced(by: duration)
            let due = state.sleepers.filter { $0.value.deadline <= state.now }
            for id in due.keys { state.sleepers[id] = nil }
            return due.values.sorted { $0.deadline < $1.deadline }
        }
        for sleeper in ready { sleeper.continuation.resume() }
    }
}

private actor RouteTestProbes {
    struct Start: Sendable {
        let candidate: HubRoute.Candidate
        let at: Duration
    }

    private let clock: RouteTestClock
    private let events = AsyncStream<Start>.makeStream()
    private let outcomes: [HubRoute.Candidate: (stream: AsyncStream<HubOutcome>, continuation: AsyncStream<HubOutcome>.Continuation)]
    private(set) var asked: [HubRoute.Candidate] = []

    nonisolated var starts: AsyncStream<Start> { events.stream }

    nonisolated func finishStarts() { events.continuation.finish() }

    init(_ candidates: [HubRoute.Candidate], clock: RouteTestClock) {
        self.clock = clock
        self.outcomes = Dictionary(uniqueKeysWithValues: candidates.map { ($0, AsyncStream<HubOutcome>.makeStream()) })
    }

    func check(_ candidate: HubRoute.Candidate) async -> HubOutcome {
        asked.append(candidate)
        events.continuation.yield(Start(candidate: candidate, at: clock.now.offset))
        guard let stream = outcomes[candidate]?.stream else { return .unknown }
        var iterator = stream.makeAsyncIterator()
        return await iterator.next() ?? .unknown
    }

    func finish(_ candidate: HubRoute.Candidate, with outcome: HubOutcome) {
        outcomes[candidate]?.continuation.yield(outcome)
        outcomes[candidate]?.continuation.finish()
    }
}
