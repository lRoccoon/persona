import Foundation
import Observation
import PersonaWire

// Opt-in background audio upload for all-day recordings: decodes local `seg-NNN.m4a` chunks sequentially off the main
// actor into 16 kHz mono PCM16LE, maps slices authoritatively to each part's `hubID` using `chunk.positions`, uploads
// over `PUT /api/v1/recordings/{part.hubID}/audio?from_sample=N` (Wi-Fi-first by default), reconciles progress from
// server `held` spans, and seals finished parts via `POST /api/v1/recordings/{part.hubID}/audio/complete`.

// MARK: - Settings defaults

nonisolated enum RecordingDayAudioDefaults {
    /// Opt-in switch mirroring hub setting `assistant.recording_day_audio_upload`. Off by default.
    static let uploadEnabledKey = PrefKey.recordingDayAudioUpload.name
    /// Local device network preference: upload all-day audio on Wi-Fi only. On by default.
    static let wifiOnlyKey = PrefKey.recordingDayAudioWiFiOnly.name
    /// Cached hub capability advertised via `GET /api/v1/recordings` (`day_audio_staging`).
    static let stagingSupportedKey = PrefKey.recordingDayAudioStagingSupported.name

    static func uploadEnabled(_ defaults: UserDefaults = .standard) -> Bool {
        defaults.pref(.recordingDayAudioUpload)
    }

    static func setUploadEnabled(_ on: Bool, _ defaults: UserDefaults = .standard) {
        defaults.setPref(on, for: .recordingDayAudioUpload)
    }

    static func wifiOnly(_ defaults: UserDefaults = .standard) -> Bool {
        defaults.pref(.recordingDayAudioWiFiOnly)
    }

    static func setWiFiOnly(_ on: Bool, _ defaults: UserDefaults = .standard) {
        defaults.setPref(on, for: .recordingDayAudioWiFiOnly)
    }

    static func stagingSupported(_ defaults: UserDefaults = .standard) -> Bool {
        defaults.pref(.recordingDayAudioStagingSupported)
    }

    static func setStagingSupported(_ on: Bool, _ defaults: UserDefaults = .standard) {
        defaults.setPref(on, for: .recordingDayAudioStagingSupported)
    }
}

// MARK: - Pure planning rules

nonisolated enum RecordingDayAudioPlan {
    /// One chunk (or boundary sub-range of a chunk) assigned to a specific hub part.
    nonisolated struct ChunkSlice: Equatable, Sendable {
        var seq: Int
        var part: Int
        var hubID: UUID
        var partStartedAt: Date
        var chunkStartedAt: Date
        var duration: Double
        /// Optional chunk-relative start/end trim in seconds for chunks spanning a part boundary.
        var trimStartSeconds: Double? = nil
        var trimEndSeconds: Double? = nil

        /// Converts optional second bounds into sample bounds `[trimStart, trimEnd)` for `totalSamples`.
        func sampleTrim(totalSamples: Int) -> (start: Int, end: Int) {
            let rate = Double(RecordingDayAudioDecoder.sampleRate)
            let start = trimStartSeconds.map { max(0, min(totalSamples, Int(($0 * rate).rounded()))) } ?? 0
            let end = trimEndSeconds.map { max(start, min(totalSamples, Int(($0 * rate).rounded()))) } ?? totalSamples
            return (start, end)
        }

        /// Expected aligned range using `chunk.duration` before decoding (used for `held` reconciliation and bounds checks).
        var expectedRange: RecordingDayAudioDecoder.AlignedRange? {
            guard duration.isFinite, duration > 0 else { return nil }
            let total = Int((duration * Double(RecordingDayAudioDecoder.sampleRate)).rounded())
            guard total > 0 else { return nil }
            let trim = sampleTrim(totalSamples: total)
            return RecordingDayAudioDecoder.alignedRange(
                chunkStartedAt: chunkStartedAt,
                partStartedAt: partStartedAt,
                totalSamples: total,
                trimStart: trim.start,
                trimEnd: trim.end
            )
        }
    }

    /// Actionable audio upload plan for one part of a day recording.
    nonisolated struct PartPlan: Equatable, Sendable {
        var part: RecordingDayPart
        var pendingSlices: [ChunkSlice]
        var shouldSeal: Bool
    }

    /// Whether a chunk holds audio eligible for staging upload. Erased, lost, silent (`.skipped`), and pending
    /// transcription (`.waiting`) chunks are never uploaded; failed transcription chunks are uploaded unless silent.
    static func isEligible(_ chunk: RecordingDayChunk) -> Bool {
        guard !chunk.isErasedOrLost, chunk.hasAudio else { return false }
        switch chunk.state {
        case .transcribed:
            return true
        case .skipped, .waiting:
            return false
        case .failed:
            if let level = chunk.level, level.isFinite, level < RecordingDayContract.silenceDBFS {
                return false
            }
            return true
        }
    }

    /// Whether a part is ready to receive audio uploads: already created on the hub, active, error-free, not awaiting
    /// a text `PUT`/repair, and neither sealed nor closed.
    static func isReadyPart(_ part: RecordingDayPart) -> Bool {
        part.created
            && !part.expired
            && !part.deleted
            && part.problem == nil
            && !part.needsRepair
            && part.pendingPut == nil
            && !part.audioSealed
            && !part.audioClosed
    }

    /// Whether a day recording has any active, unfinished audio staging work (used by `RecordingDayKeeper` for the
    /// bounded `recapFinalAt + 3d` soft grace, which never exceeds hard retention limits).
    static func hasUnfinishedAudio(_ record: RecordingDayRecord) -> Bool {
        let activeParts = record.parts.filter { !$0.expired && !$0.deleted && $0.problem == nil && !$0.audioSealed && !$0.audioClosed }
        guard !activeParts.isEmpty else { return false }
        let plans = partPlans(for: record)
        if plans.contains(where: { !$0.pendingSlices.isEmpty || $0.shouldSeal }) {
            return true
        }
        // Chunks still waiting to be transcribed or parts not yet created on the hub still have audio to send.
        if record.chunks.values.contains(where: { !$0.isErasedOrLost && $0.hasAudio && $0.state == .waiting }) {
            return true
        }
        let uncreated = activeParts.contains { !$0.created || $0.needsRepair || $0.pendingPut != nil }
        if uncreated, record.chunks.values.contains(where: { isEligible($0) }) {
            return true
        }
        return false
    }

    /// Computes ordered upload and seal plans for all ready parts of `record`, routing every chunk authoritatively by
    /// `chunk.positions` (splitting boundary chunks at the first sentence placed into the next part).
    static func partPlans(for record: RecordingDayRecord) -> [PartPlan] {
        // The stable sort keeps equal part numbers in stored order, so the first live copy wins.
        var seen = Set<Int>()
        let liveParts = record.parts
            .filter { !$0.expired && !$0.deleted }
            .sorted { $0.part < $1.part }
            .filter { seen.insert($0.part).inserted }
        guard !liveParts.isEmpty else { return [] }
        let partByNumber = Dictionary(liveParts.map { ($0.part, $0) }, uniquingKeysWith: { first, _ in first })
        let maxLivePartNumber = liveParts.last?.part ?? 1

        var pendingByPart: [Int: [ChunkSlice]] = [:]
        var minPlacedSeqByPart: [Int: Int] = [:]
        var maxPlacedSeqByPart: [Int: Int] = [:]
        var waitingSeqsByPart: [Int: [Int]] = [:]
        var lastPlacedPart: Int?

        let sortedChunks = record.chunks.values.sorted { $0.seq < $1.seq }
        for chunk in sortedChunks {
            let runs = partRuns(for: chunk, validParts: partByNumber)
            let assignedRuns: [(part: Int, trimStart: Double?, trimEnd: Double?)]
            if !runs.isEmpty {
                assignedRuns = runs
                for run in runs {
                    minPlacedSeqByPart[run.part] = min(minPlacedSeqByPart[run.part] ?? chunk.seq, chunk.seq)
                    maxPlacedSeqByPart[run.part] = max(maxPlacedSeqByPart[run.part] ?? chunk.seq, chunk.seq)
                }
                lastPlacedPart = runs.last?.part
            } else {
                let fallbackPart = lastPlacedPart ?? liveParts[0].part
                assignedRuns = [(fallbackPart, nil, nil)]
            }

            if chunk.needsTranscription {
                for run in assignedRuns {
                    waitingSeqsByPart[run.part, default: []].append(chunk.seq)
                }
                continue
            }

            guard isEligible(chunk) else { continue }
            let uploaded = Set(chunk.audioUploadedParts ?? [])
            for run in assignedRuns {
                guard !uploaded.contains(run.part), let part = partByNumber[run.part] else { continue }
                pendingByPart[run.part, default: []].append(ChunkSlice(
                    seq: chunk.seq,
                    part: part.part,
                    hubID: part.hubID,
                    partStartedAt: part.startedAt,
                    chunkStartedAt: chunk.startedAt,
                    duration: chunk.duration,
                    trimStartSeconds: run.trimStart,
                    trimEndSeconds: run.trimEnd
                ))
            }
        }

        let missingSeqs = record.missingSeqs
        let anyWaiting = record.chunks.values.contains(where: \.needsTranscription)

        var plans: [PartPlan] = []
        for part in liveParts where isReadyPart(part) {
            let pending = pendingByPart[part.part] ?? []
            let isNonFinalPart = part.endedAt != nil && part.part < maxLivePartNumber
            let shouldSeal: Bool
            if !pending.isEmpty || part.audioStartedAt == nil {
                shouldSeal = false
            } else if isNonFinalPart {
                let hasWaitingForPart = !(waitingSeqsByPart[part.part] ?? []).isEmpty
                // Wait if any missing seq precedes the next part's first known seq (or this part's last known seq).
                let nextPartMinSeq = liveParts
                    .filter { $0.part > part.part }
                    .compactMap { minPlacedSeqByPart[$0.part] }
                    .min()
                let boundarySeq = nextPartMinSeq ?? maxPlacedSeqByPart[part.part].map { $0 + 1 }
                let hasMissingBeforeNext = boundarySeq.map { bound in missingSeqs.contains { $0 < bound } } ?? !missingSeqs.isEmpty
                shouldSeal = !hasWaitingForPart && !hasMissingBeforeNext
            } else {
                // Final (or only) part: require closed day, complete seq coverage, all transcriptions settled, and at
                // least one uploaded byte on this part.
                shouldSeal = record.closedAt != nil
                    && record.seqCount != nil
                    && missingSeqs.isEmpty
                    && !anyWaiting
            }
            plans.append(PartPlan(part: part, pendingSlices: pending, shouldSeal: shouldSeal))
        }

        // Prioritize parts closest to their 36-hour staging deadline, then parts already opened on the hub, then part order.
        plans.sort { a, b in
            switch (a.part.audioUntil, b.part.audioUntil) {
            case let (lhs?, rhs?) where lhs != rhs:
                return lhs < rhs
            case (_?, nil):
                return true
            case (nil, _?):
                return false
            default:
                let aStarted = a.part.audioStartedAt != nil
                let bStarted = b.part.audioStartedAt != nil
                if aStarted != bStarted { return aStarted }
                return a.part.part < b.part.part
            }
        }
        return plans
    }

    /// Splits a chunk into contiguous part runs from `chunk.positions` paired with `chunk.sentences`.
    /// When a chunk crosses from part `k` to part `k+1`, the split point is the `start` time of the first sentence placed
    /// in part `k+1`.
    private static func partRuns(
        for chunk: RecordingDayChunk,
        validParts: [Int: RecordingDayPart]
    ) -> [(part: Int, trimStart: Double?, trimEnd: Double?)] {
        guard let positions = chunk.positions, let sentences = chunk.sentences else { return [] }
        let pairedCount = min(positions.count, sentences.count)
        guard pairedCount > 0 else { return [] }

        var transitions: [(part: Int, firstSentenceIndex: Int)] = []
        for idx in 0..<pairedCount {
            let p = positions[idx].part
            guard validParts[p] != nil else { continue }
            if transitions.last?.part != p {
                transitions.append((part: p, firstSentenceIndex: idx))
            }
        }
        guard !transitions.isEmpty else { return [] }
        if transitions.count == 1 {
            return [(transitions[0].part, nil, nil)]
        }

        let maxDur = chunk.duration.isFinite ? max(0, chunk.duration) : 0
        func splitSeconds(_ sentenceIndex: Int) -> Double {
            let raw = sentences[sentenceIndex].start
            guard raw.isFinite else { return 0 }
            return max(0, min(maxDur, raw))
        }

        var result: [(part: Int, trimStart: Double?, trimEnd: Double?)] = []
        for i in transitions.indices {
            let startSec: Double? = i == 0 ? nil : splitSeconds(transitions[i].firstSentenceIndex)
            let endSec: Double? = (i + 1 < transitions.count) ? splitSeconds(transitions[i + 1].firstSentenceIndex) : nil
            result.append((transitions[i].part, startSec, endSec))
        }
        return result
    }
}

// MARK: - Wire answers & reaction

private nonisolated struct RecordingDayAudioPutAnswer: Decodable, Sendable {
    var held: [[Double]]?
    /// The part's staging deadline (RFC 3339, nanoseconds on newer hubs); absent on older hubs, and a value of another
    /// shape reads as absent, so `held` still counts.
    var audioUntil: String?

    private nonisolated enum CodingKeys: String, CodingKey {
        case held
        case audioUntil = "audio_until"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        held = try? c.decodeIfPresent([[Double]].self, forKey: .held)
        audioUntil = try? c.decodeIfPresent(String.self, forKey: .audioUntil)
    }
}

/// The hub's `audio_until`: RFC 3339 with any number of fractional digits (Go's `RFC3339Nano` writes up to nine and
/// drops trailing zeros), read to the millisecond. Nil for anything else.
nonisolated enum RecordingDayAudioDeadline {
    static func parse(_ text: String) -> Date? {
        if let date = RecordingDayWire.date(text) { return date }
        // Cut the fraction to milliseconds and read it again; a text with no fraction was already read above.
        guard let dot = text.firstIndex(of: "."),
              let end = text[text.index(after: dot)...].firstIndex(where: { !$0.isNumber }) else { return nil }
        let digits = text[text.index(after: dot)..<end]
        guard !digits.isEmpty, digits.allSatisfy(\.isASCII) else { return nil }
        let millis = String(digits.prefix(3)).padding(toLength: 3, withPad: "0", startingAt: 0)
        return RecordingDayWire.date(String(text[..<dot]) + "." + millis + String(text[end...]))
    }
}

private nonisolated struct RecordingDayAudioCompleteAnswer: Decodable, Sendable {
    var held: [[Double]]?
    var audioUploadComplete: Bool?
    var audioSealedAt: String?
    var audioUntil: String?

    private nonisolated enum CodingKeys: String, CodingKey {
        case held
        case audioUploadComplete = "audio_upload_complete"
        case audioSealedAt = "audio_sealed_at"
        case audioUntil = "audio_until"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        held = try? c.decodeIfPresent([[Double]].self, forKey: .held)
        audioUploadComplete = try? c.decodeIfPresent(Bool.self, forKey: .audioUploadComplete)
        audioSealedAt = try? c.decodeIfPresent(String.self, forKey: .audioSealedAt)
        audioUntil = try? c.decodeIfPresent(String.self, forKey: .audioUntil)
    }
}

private nonisolated struct RecordingDayAudioUploadToggleBody: Encodable, Sendable {
    var enabled: Bool
}

private nonisolated struct RecordingDayAudioUploadToggleAnswer: Decodable, Sendable {
    var dayAudioUpload: Bool?

    private nonisolated enum CodingKeys: String, CodingKey {
        case dayAudioUpload = "day_audio_upload"
    }
}

nonisolated enum RecordingDayAudioReaction: Equatable, Sendable {
    case notHub
    case closed
    case forbidden
    case notFound
    case noDayAudio
    case unsupported
    case audioFull
    case badAudio
    case cancelled
    case retry

    init(_ error: Error) {
        if error.isCancellation {
            self = .cancelled
            return
        }
        guard let api = error as? APIError else {
            self = .retry
            return
        }
        let code = api.code ?? api.fields["code"] ?? ""
        switch (api.status, code) {
        case (409, "not_hub"):
            self = .notHub
        case (409, "transcription_final"), (409, "transcript_expired"):
            self = .closed
        case (403, _):
            self = .forbidden
        case (404, "recording_not_found"), (410, _):
            self = .notFound
        case (404, "no_day_audio"):
            self = .noDayAudio
        case (404, _):
            self = .unsupported
        case (413, "audio_full"):
            self = .audioFull
        case (400, _):
            self = .badAudio
        default:
            self = .retry
        }
    }
}

// MARK: - Uploader lane

@MainActor @Observable
final class RecordingDayAudioSync {
    /// Uploads what the phone already holds with the live grant, or before this launch's hello with the one this hub
    /// last gave (`RecordingBacklog`; the hub's HTTP answer decides from there). Turning the upload on or off is a
    /// change, so it keeps the live grant (`RecordingAllowance`).
    static let shared = RecordingDayAudioSync(allowsRecording: { RecordingModule.backlog.offersCatchUp },
                                              allowsChanges: { RecordingModule.allowance.offersWrites })
    @ObservationIgnored private let allowsRecording: () -> Bool
    @ObservationIgnored private let allowsChanges: () -> Bool

    nonisolated enum Outcome: Equatable, Sendable {
        case done
        case waitingForWiFi
        case blocked
        case failed
        case cancelled
    }

    /// Whether the connected hub advertises `day_audio_staging: true`.
    private(set) var stagingSupported: Bool
    /// Whether opt-in all-day audio upload is enabled (mirrors hub `assistant.recording_day_audio_upload`).
    private(set) var uploadEnabled: Bool
    /// Whether uploads are restricted to unmetered Wi-Fi connections (local device setting, default `true`).
    private(set) var wifiOnly: Bool
    /// True while persisting a toggle change to the hub.
    private(set) var savingUploadSetting = false
    /// Last user-visible error when toggling the hub upload setting.
    private(set) var settingFailure: String?
    /// Day currently transferring audio, if any.
    private(set) var uploading: UUID?
    /// Days actively reading/uploading audio right now; `RecordingDayKeeper` defers deleting their audio files.
    private(set) var inFlightDayIDs: Set<UUID> = []

    /// Whether opt-in audio staging is active for retention soft-grace calculations.
    var isActiveForRetention: Bool { stagingSupported && uploadEnabled }

    /// Paused after `409 not_hub` until the next `hello` or `reconcile` advertises staging again.
    private(set) var notHubPaused = false
    /// Paused after `403` until foreground or `hello`.
    private(set) var forbiddenPaused = false

    @ObservationIgnored private let store: RecordingDayStore
    @ObservationIgnored private let library: RecordingLibrary
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let api: () -> APIClient?
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let audioDays: () -> Int
    @ObservationIgnored private let appState: RecordingDayAppState
    @ObservationIgnored private let network: () -> MeetingNetworkKind
    @ObservationIgnored private let constrained: () -> Bool
    @ObservationIgnored private let tunnel: () -> Date?
    @ObservationIgnored private let meteredUntil: () -> Date?
    @ObservationIgnored private let decode: @Sendable (URL, Double?) async -> [Int16]?
    @ObservationIgnored private let onDayFinished: (UUID) -> Void
    @ObservationIgnored private let debounce: Duration

    @ObservationIgnored private var started = false
    @ObservationIgnored private var listening: Task<Void, Never>?
    @ObservationIgnored private var worker: Task<Void, Never>?
    @ObservationIgnored private var cancelActiveTransfer: (() -> Void)?
    @ObservationIgnored private var timer: Task<Void, Never>?
    @ObservationIgnored private var dirty: Set<UUID> = []
    @ObservationIgnored private var retry: [UUID: Backoff] = [:]
    @ObservationIgnored private var unrecoverableSeqs: [UUID: Set<Int>] = [:]
    @ObservationIgnored private var grant: RecordingDayGrant?
    @ObservationIgnored private var draining = false

    private nonisolated struct Backoff: Sendable {
        var failures: Int
        var at: Date
    }

    init(
        store: RecordingDayStore = .shared,
        library: RecordingLibrary = .shared,
        defaults: UserDefaults = .standard,
        allowsRecording: @escaping () -> Bool = { true },
        allowsChanges: @escaping () -> Bool = { true },
        api: @escaping () -> APIClient? = { AppModel.shared.api },
        now: @escaping () -> Date = { .now },
        audioDays: @escaping () -> Int = { RecordingSync.shared.audioRetentionDays },
        appState: RecordingDayAppState = RecordingDaySystemState.shared,
        network: @escaping () -> MeetingNetworkKind = {
            #if os(iOS)
            _ = MeetingNetwork.shared.kind
            return MeetingNetwork.shared.latest.kind
            #else
            return .unmetered
            #endif
        },
        constrained: @escaping () -> Bool = {
            #if os(iOS)
            _ = MeetingNetwork.shared.isConstrained
            return MeetingNetwork.shared.latest.isConstrained
            #else
            return false
            #endif
        },
        tunnel: @escaping () -> Date? = { AppModel.shared.api.flatMap { HubTransport.since($0.config.url) } },
        meteredUntil: @escaping () -> Date? = {
            #if os(iOS)
            return MeetingNetwork.shared.latest.meteredUntil
            #else
            return nil
            #endif
        },
        decode: @escaping @Sendable (URL, Double?) async -> [Int16]? = { url, duration in
            await Task.detached(priority: .utility) {
                RecordingDayAudioDecoder.decodeSamples(url: url, expectedDuration: duration)
            }.value
        },
        onDayFinished: @escaping (UUID) -> Void = { _ in RecordingDayKeeper.shared.schedule() },
        debounce: Duration = .seconds(1)
    ) {
        self.store = store
        self.library = library
        self.defaults = defaults
        self.allowsRecording = allowsRecording
        self.allowsChanges = allowsChanges
        self.api = api
        self.now = now
        self.audioDays = audioDays
        self.appState = appState
        self.network = network
        self.constrained = constrained
        self.tunnel = tunnel
        self.meteredUntil = meteredUntil
        self.decode = decode
        self.onDayFinished = onDayFinished
        self.debounce = debounce
        self.stagingSupported = RecordingDayAudioDefaults.stagingSupported(defaults)
        self.uploadEnabled = RecordingDayAudioDefaults.uploadEnabled(defaults)
        self.wifiOnly = RecordingDayAudioDefaults.wifiOnly(defaults)
    }

    // MARK: Lifecycle & Triggers

    func start() {
        guard !started else { return }
        started = true
        let changes = store.changes
        listening = Task { [weak self] in
            for await id in changes {
                self?.changed(id)
            }
        }
        #if os(iOS)
        MeetingNetwork.shared.start()
        observeNetwork()
        #endif
    }

    #if os(iOS)
    private func observeNetwork() {
        let (kind, isConstrained) = withObservationTracking {
            (MeetingNetwork.shared.kind, MeetingNetwork.shared.isConstrained)
        } onChange: { [weak self] in
            Task { @MainActor in
                self?.observeNetwork()
            }
        }
        networkChanged(kind, constrained: isConstrained)
    }
    #endif

    /// Called when the network path changes: cancels in-flight uploads if Wi-Fi is lost (or enters Low Data Mode) under
    /// `wifiOnly`, or resumes pending days when unconstrained unmetered Wi-Fi returns.
    func networkChanged(_ kind: MeetingNetworkKind, constrained: Bool? = nil) {
        if !mayUpload(networkOverride: kind, constrainedOverride: constrained) {
            cancelInFlightTransfer()
            return
        }
        guard stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else { return }
        enqueueRecentDays()
        kick()
    }

    /// Called by `RecordingSync.reconcile` after parsing `GET /api/v1/recordings`.
    func stagingChanged(enabled: Bool, remoteUploadEnabled: Bool? = nil) {
        if stagingSupported != enabled {
            stagingSupported = enabled
            RecordingDayAudioDefaults.setStagingSupported(enabled, defaults)
        }
        if enabled, let remoteUploadEnabled, uploadEnabled != remoteUploadEnabled {
            uploadEnabled = remoteUploadEnabled
            RecordingDayAudioDefaults.setUploadEnabled(remoteUploadEnabled, defaults)
        }
        if enabled {
            notHubPaused = false
            if uploadEnabled {
                enqueueRecentDays()
                kick()
            } else {
                cancelInFlightTransfer()
            }
        } else {
            cancelInFlightTransfer()
        }
    }

    /// Toggles opt-in all-day audio upload and persists it to the hub (`PUT /api/v1/recordings/day-audio-upload`).
    /// Falls back cleanly when the hub supports staging without the remote toggle route (`404`).
    @discardableResult
    func setUploadEnabled(_ enabled: Bool) async -> Bool {
        guard allowsChanges(), !savingUploadSetting else { return false }
        let previous = uploadEnabled
        settingFailure = nil
        uploadEnabled = enabled
        RecordingDayAudioDefaults.setUploadEnabled(enabled, defaults)

        guard let client = api(), !client.config.isDemo else {
            if enabled {
                enqueueRecentDays()
                kick()
            } else {
                cancelInFlightTransfer()
            }
            return true
        }

        savingUploadSetting = true
        defer { savingUploadSetting = false }
        do {
            let data = try await client.request(
                "PUT",
                "/api/v1/recordings/day-audio-upload",
                body: RecordingDayAudioUploadToggleBody(enabled: enabled),
                timeout: 30
            )
            if let answer = try? JSONDecoder().decode(RecordingDayAudioUploadToggleAnswer.self, from: data),
               let persisted = answer.dayAudioUpload {
                uploadEnabled = persisted
                RecordingDayAudioDefaults.setUploadEnabled(persisted, defaults)
            }
            if uploadEnabled {
                notHubPaused = false
                forbiddenPaused = false
                enqueueRecentDays()
                kick()
            } else {
                cancelInFlightTransfer()
            }
            return true
        } catch let error as APIError where error.status == 404 {
            // Older hub with staging enabled before the remote toggle route: keep the local opt-in value.
            if enabled {
                enqueueRecentDays()
                kick()
            } else {
                cancelInFlightTransfer()
            }
            return true
        } catch {
            uploadEnabled = previous
            RecordingDayAudioDefaults.setUploadEnabled(previous, defaults)
            settingFailure = (error as? APIError)?.localizedDescription ?? error.localizedDescription
            return false
        }
    }

    /// Updates this device's Wi-Fi-only preference (`recording.day.audioWiFiOnly`).
    func setWiFiOnly(_ on: Bool) {
        guard wifiOnly != on else { return }
        wifiOnly = on
        RecordingDayAudioDefaults.setWiFiOnly(on, defaults)
        if !mayUpload() {
            cancelInFlightTransfer()
        } else if stagingSupported, uploadEnabled {
            enqueueRecentDays()
            kick()
        }
    }

    func changed(_ id: UUID) {
        guard stagingSupported, uploadEnabled else { return }
        dirty.insert(id)
        kick()
    }

    func foreground() {
        forbiddenPaused = false
        releaseBackoff()
        guard stagingSupported, uploadEnabled, !notHubPaused else { return }
        enqueueRecentDays()
        kick()
    }

    func background() {
        guard let worker, !draining else { return }
        guard ensureGrant() else {
            worker.cancel()
            cancelActiveTransfer?()
            return
        }
    }

    func helloReceived() {
        notHubPaused = false
        forbiddenPaused = false
        releaseBackoff()
        guard stagingSupported, uploadEnabled else { return }
        enqueueRecentDays()
        kick()
    }

    /// Cancels any active audio upload for `id` immediately (user erased or deleted the day).
    func cancel(_ id: UUID) {
        dirty.remove(id)
        retry[id] = nil
        unrecoverableSeqs[id] = nil
        if uploading == id || inFlightDayIDs.contains(id) {
            cancelActiveTransfer?()
        }
    }

    func isInFlight(_ id: UUID) -> Bool {
        inFlightDayIDs.contains(id)
    }

    func kick(immediately: Bool = false) {
        guard worker == nil, !draining else { return }
        guard stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else { return }
        guard mayUpload() else { return }
        guard !dueDays().isEmpty else { return }
        guard appState.inForeground || ensureGrant() else { return }
        startWorker(immediately: immediately)
    }

    /// Visits one day synchronously in tests without debounce or backoff timers.
    @discardableResult
    func syncNow(_ id: UUID) async -> Outcome {
        while let worker { await worker.value }
        let outcome = await visit(id)
        note(outcome, for: id)
        return outcome
    }

    func whenIdle() async {
        while let worker { await worker.value }
    }

    /// Background catch-up entry point (`RecordingDayCatchUp`): drains all eligible days and returns true when audio
    /// work remains for a later run.
    func drain() async -> Bool {
        guard allowsRecording(), stagingSupported, uploadEnabled else { return false }
        guard !notHubPaused, !forbiddenPaused else { return false }
        let ids = await store.ids()
        guard !ids.isEmpty else { return false }
        guard mayUpload() else {
            return await hasAnyPendingWork(in: ids)
        }

        draining = true
        defer { draining = false }
        dirty.formUnion(ids)
        releaseBackoff()

        while !Task.isCancelled {
            if worker == nil {
                guard !dueDays().isEmpty, mayUpload(), !notHubPaused, !forbiddenPaused else { break }
                startWorker(immediately: true)
            }
            guard let pass = worker else { break }
            await withTaskCancellationHandler {
                await pass.value
            } onCancel: {
                pass.cancel()
            }
        }
        if !retry.isEmpty || !dirty.isEmpty { return true }
        return await hasAnyPendingWork(in: ids)
    }

    // MARK: Network guard

    func mayUpload(
        networkOverride: MeetingNetworkKind? = nil,
        constrainedOverride: Bool? = nil
    ) -> Bool {
        guard allowsRecording() else { return false }
        if wifiOnly, (constrainedOverride ?? constrained()) {
            return false
        }
        return MeetingTranscriptionRule.mayStream(
            wifiOnly: wifiOnly,
            network: networkOverride ?? network(),
            tunnel: tunnel(),
            meteredUntil: meteredUntil()
        )
    }

    func suspendUploads() {
        cancelInFlightTransfer()
    }

    private func cancelInFlightTransfer() {
        cancelActiveTransfer?()
        if !draining {
            worker?.cancel()
        }
    }

    // MARK: Worker passes

    @discardableResult
    private func startWorker(immediately: Bool) -> Task<Void, Never> {
        let wait = immediately ? nil : debounce
        let task = Task<Void, Never> { [weak self] in
            await self?.runPasses(debounce: wait)
        }
        worker = task
        return task
    }

    private func ensureGrant() -> Bool {
        if grant == nil {
            grant = appState.beginGrant(named: "recording-day-audio-sync") { [weak self] in
                self?.grantExpired()
            }
        }
        return grant != nil
    }

    private var mayWork: Bool { draining || appState.inForeground || grant != nil }

    private func grantExpired() {
        grant = nil
        cancelActiveTransfer?()
        worker?.cancel()
    }

    private func runPasses(debounce: Duration?) async {
        var interrupted = false
        defer { finish() }
        if let debounce { try? await Task.sleep(for: debounce) }
        while !interrupted {
            let ids = dueDays()
            guard !ids.isEmpty else { return }
            dirty.subtract(ids)
            for (i, id) in ids.enumerated() {
                guard !Task.isCancelled, mayWork, stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else {
                    dirty.formUnion(ids[i...])
                    interrupted = true
                    break
                }
                guard mayUpload() else {
                    dirty.formUnion(ids[i...])
                    interrupted = true
                    break
                }
                let outcome = await visit(id)
                note(outcome, for: id)
                if outcome == .waitingForWiFi || outcome == .cancelled {
                    if outcome == .waitingForWiFi { dirty.formUnion(ids[i...]) }
                    interrupted = true
                    break
                }
            }
        }
    }

    private func finish() {
        worker = nil
        grant?.end()
        grant = nil
        scheduleWake()
    }

    private func note(_ outcome: Outcome, for id: UUID) {
        switch outcome {
        case .done, .blocked, .waitingForWiFi:
            retry[id] = nil
        case .failed:
            let failures = (retry[id]?.failures ?? 0) + 1
            retry[id] = Backoff(failures: failures, at: now().addingTimeInterval(RecordingDaySync.backoff(after: failures)))
        case .cancelled:
            if Task.isCancelled || !mayWork || !mayUpload() {
                dirty.insert(id)
            } else {
                let failures = (retry[id]?.failures ?? 0) + 1
                retry[id] = Backoff(failures: failures, at: now().addingTimeInterval(RecordingDaySync.backoff(after: failures)))
            }
        }
    }

    private func releaseBackoff() {
        let at = now()
        for id in Array(retry.keys) { retry[id]?.at = at }
        dirty.formUnion(retry.keys)
    }

    private func dueDays() -> [UUID] {
        let at = now()
        return dirty
            .filter { retry[$0].map { $0.at <= at } ?? true }
            .sorted { $0.uuidString < $1.uuidString }
    }

    private func enqueueRecentDays() {
        let cutoff = now().addingTimeInterval(-(RecordingDayContract.audioMaxDays + 1) * RecordingDayRecord.secondsPerDay)
        for entry in library.entries where entry.isDay && entry.createdAt >= cutoff {
            dirty.insert(entry.id)
        }
    }

    private func scheduleWake() {
        timer?.cancel()
        timer = nil
        guard stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else { return }
        guard let at = retry.values.map(\.at).min() else { return }
        let delay = max(0, at.timeIntervalSince(now()))
        timer = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delay))
            guard !Task.isCancelled else { return }
            self?.wake()
        }
    }

    private func wake() {
        timer = nil
        let at = now()
        for (id, backoff) in retry where backoff.at <= at {
            dirty.insert(id)
        }
        if dueDays().isEmpty {
            scheduleWake()
        } else {
            kick(immediately: true)
        }
    }

    private func hasAnyPendingWork(in ids: [UUID]) async -> Bool {
        for id in ids {
            guard let record = await store.record(id) else { continue }
            let plans = RecordingDayAudioPlan.partPlans(for: record)
            if plans.contains(where: { !$0.pendingSlices.isEmpty || $0.shouldSeal }) {
                return true
            }
        }
        return false
    }

    // MARK: One day

    private func visit(_ id: UUID) async -> Outcome {
        guard stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else { return .blocked }
        guard mayUpload() else { return .waitingForWiFi }
        guard let client = api(), !client.config.isDemo else { return .blocked }
        guard let initial = await store.record(id) else { return .done }
        let days = audioDays()
        if days > 0, initial.startedAt < now().addingTimeInterval(-Double(days) * RecordingDayRecord.secondsPerDay) {
            return .done
        }

        inFlightDayIDs.insert(id)
        uploading = id
        defer {
            inFlightDayIDs.remove(id)
            if uploading == id { uploading = nil }
            onDayFinished(id)
        }

        // Loop until all ready parts have uploaded all ready slices and sealed if eligible.
        while true {
            guard !Task.isCancelled, mayWork else { return .cancelled }
            guard stagingSupported, uploadEnabled, !notHubPaused, !forbiddenPaused else { return .blocked }
            guard mayUpload() else { return .waitingForWiFi }
            guard let record = await store.record(id) else { return .done }
            let skippedBad = unrecoverableSeqs[id] ?? []
            let plans = RecordingDayAudioPlan.partPlans(for: record)

            var didWork = false
            for plan in plans {
                let slices = plan.pendingSlices.filter { !skippedBad.contains($0.seq) }
                if !slices.isEmpty {
                    let stepOutcome = await uploadPartSlices(id: id, part: plan.part, slices: slices, api: client)
                    switch stepOutcome {
                    case .progressed:
                        didWork = true
                    case .stop(let outcome):
                        return outcome
                    }
                    // Re-read the latest record so sealing sees fresh audioUploadedParts & audioStartedAt.
                    break
                }
                if plan.shouldSeal {
                    let sealOutcome = await sealPart(id: id, part: plan.part, api: client)
                    switch sealOutcome {
                    case .progressed:
                        didWork = true
                    case .stop(let outcome):
                        return outcome
                    }
                    break
                }
            }
            if !didWork {
                return .done
            }
        }
    }

    private nonisolated enum StepResult: Sendable {
        case progressed
        case stop(Outcome)
    }

    /// Decodes a bounded run of slices for `part`, coalesces contiguous runs up to 60s (breaking at any gap),
    /// re-verifies no concurrent erasure occurred, uploads via `PUT .../audio?from_sample=N`, and reconciles `held`.
    private func uploadPartSlices(
        id: UUID,
        part: RecordingDayPart,
        slices: [RecordingDayAudioPlan.ChunkSlice],
        api: APIClient
    ) async -> StepResult {
        let targetSamples = RecordingDayAudioDecoder.targetBatchBytes / 2
        var pieces: [RecordingDayAudioDecoder.DecodedPiece] = []
        var pieceSpansBySeq: [Int: RecordingDayAudioDecoder.SampleSpan] = [:]
        var outOfBoundsSeqs: [Int] = []
        var bufferedSamples = 0
        var lastEndSample: Int64?

        for slice in slices {
            guard !Task.isCancelled, mayWork else { return .stop(.cancelled) }
            guard mayUpload() else { return .stop(.waitingForWiFi) }

            // Break before decoding the next chunk if we already have buffered samples and a gap or target size is reached.
            if let expected = slice.expectedRange, let prevEnd = lastEndSample {
                let gap = expected.fromSample - prevEnd
                if gap > 0 || gap < -1 || bufferedSamples >= targetSamples {
                    break
                }
            } else if bufferedSamples >= targetSamples {
                break
            }

            let url = store.audioURL(id, seq: slice.seq)
            guard let samples = await decode(url, slice.duration) else {
                // Unreadable or non-16kHz-mono file: skip without spinning forever.
                unrecoverableSeqs[id, default: []].insert(slice.seq)
                if !pieces.isEmpty { break }
                continue
            }

            let trim = slice.sampleTrim(totalSamples: samples.count)
            guard let aligned = RecordingDayAudioDecoder.alignedRange(
                chunkStartedAt: slice.chunkStartedAt,
                partStartedAt: part.startedAt,
                totalSamples: samples.count,
                trimStart: trim.start,
                trimEnd: trim.end
            ) else {
                // Entire slice sits outside [0, 24h) or has 0 samples after boundary split: mark handled.
                outOfBoundsSeqs.append(slice.seq)
                continue
            }

            // If actual decoded alignment creates a gap with previously buffered pieces, stop gathering and send them first.
            if let prevEnd = lastEndSample {
                let gap = aligned.fromSample - prevEnd
                if gap > 0 || gap < -1 {
                    break
                }
            }

            let trimmedSamples = Array(samples[aligned.trimStart..<aligned.trimEnd])
            pieces.append(RecordingDayAudioDecoder.DecodedPiece(
                seq: slice.seq,
                part: part.part,
                fromSample: aligned.fromSample,
                samples: trimmedSamples
            ))
            pieceSpansBySeq[slice.seq] = RecordingDayAudioDecoder.SampleSpan(
                start: aligned.fromSample,
                end: aligned.endSample
            )
            bufferedSamples += trimmedSamples.count
            lastEndSample = aligned.endSample
            if bufferedSamples >= targetSamples {
                break
            }
        }

        if !outOfBoundsSeqs.isEmpty {
            await markUploaded(id: id, partNumber: part.part, hubID: part.hubID, seqs: outOfBoundsSeqs, startedAt: nil)
        }

        guard !pieces.isEmpty else {
            return outOfBoundsSeqs.isEmpty ? .stop(.done) : .progressed
        }

        let capturedPieces = pieces
        let batches = await Task.detached(priority: .utility) {
            RecordingDayAudioDecoder.packBatches(capturedPieces)
        }.value
        guard !batches.isEmpty else { return .progressed }

        let uploadPath = Self.audioPath(part.hubID)
        var latestHeldSpans: [RecordingDayAudioDecoder.SampleSpan]?
        var sentWithoutHeldSeqs: Set<Int> = []
        // The part's staging deadline from the latest answer that carried one (newer hubs), kept with the confirmed
        // chunks so the parts closest to it go first (`RecordingDayAudioPlan.partPlans`).
        var latestUntil: Date?

        for batch in batches {
            guard !Task.isCancelled, mayWork else { return .stop(.cancelled) }
            guard mayUpload() else { return .stop(.waitingForWiFi) }

            // Secondary erasure and part-stability verification right before sending bytes over the wire.
            guard let fresh = await store.record(id),
                  let freshPart = fresh.parts.first(where: { $0.part == part.part && $0.hubID == part.hubID }),
                  RecordingDayAudioPlan.isReadyPart(freshPart),
                  freshPart.startedAt == part.startedAt else {
                return .progressed
            }
            let allIntact = batch.seqs.allSatisfy { seq in
                guard let c = fresh.chunks[seq] else { return false }
                return !c.isErasedOrLost && c.hasAudio
            }
            guard allIntact else {
                // Concurrent erasure happened during decoding: discard buffer without sending and re-plan.
                return .progressed
            }

            let wifi = wifiOnly
            let data: Data
            do {
                data = try await runTransfer {
                    try await api.putBytes(
                        uploadPath,
                        query: ["from_sample": "\(batch.fromSample)"],
                        data: batch.data,
                        timeout: 120,
                        wifiOnly: wifi,
                        allowConstrained: !wifi
                    )
                }
            } catch {
                return await handleUploadError(error, id: id, partNumber: part.part, hubID: part.hubID, seqs: batch.seqs)
            }

            let answer = try? JSONDecoder().decode(RecordingDayAudioPutAnswer.self, from: data)
            if let until = answer?.audioUntil.flatMap({ RecordingDayAudioDeadline.parse($0) }) {
                latestUntil = until
                await persistPartDeadline(id: id, partNumber: part.part, hubID: part.hubID, until: until)
            }
            if let held = answer?.held {
                latestHeldSpans = RecordingDayAudioDecoder.sampleSpans(fromHeldSeconds: held)
            } else {
                sentWithoutHeldSeqs.formUnion(batch.seqs)
            }
        }

        // Reconcile confirmed chunks against server `held` spans (covering both current pieces and any earlier pending
        // slices already held by the hub after a lost response or restart).
        var confirmedSeqs: Set<Int> = []
        if let heldSpans = latestHeldSpans {
            for (seq, span) in pieceSpansBySeq {
                if RecordingDayAudioDecoder.isCovered(fromSample: span.start, sampleCount: Int(span.count), by: heldSpans) {
                    confirmedSeqs.insert(seq)
                }
            }
            for slice in slices where !confirmedSeqs.contains(slice.seq) {
                if let expected = slice.expectedRange,
                   RecordingDayAudioDecoder.isCovered(fromSample: expected.fromSample, sampleCount: expected.sampleCount, by: heldSpans) {
                    confirmedSeqs.insert(slice.seq)
                }
            }
        } else {
            confirmedSeqs = sentWithoutHeldSeqs
        }

        let uploadedAt = now()
        await markUploaded(id: id, partNumber: part.part, hubID: part.hubID, seqs: Array(confirmedSeqs), startedAt: uploadedAt,
                           until: latestUntil)
        return .progressed
    }

    private func sealPart(id: UUID, part: RecordingDayPart, api: APIClient) async -> StepResult {
        guard !Task.isCancelled, mayWork else { return .stop(.cancelled) }
        guard mayUpload() else { return .stop(.waitingForWiFi) }
        let completePath = Self.audioPath(part.hubID) + "/complete"
        do {
            let data = try await runTransfer {
                try await api.post(completePath, timeout: 60)
            }
            let answer = try? JSONDecoder().decode(RecordingDayAudioCompleteAnswer.self, from: data)
            let until = answer?.audioUntil.flatMap { RecordingDayAudioDeadline.parse($0) }
            await store.update(id) { record in
                guard let i = record.parts.firstIndex(where: { $0.part == part.part && $0.hubID == part.hubID }) else { return }
                record.parts[i].audioSealed = true
                if let until { record.parts[i].audioUntil = until }
            }
            _ = await store.flushSyncState(id)
            return .progressed
        } catch {
            let reaction = RecordingDayAudioReaction(error)
            switch reaction {
            case .unsupported:
                // Older hub without `/audio/complete`: audio is already staged, avoid endless 404 retries.
                await store.update(id) { record in
                    guard let i = record.parts.firstIndex(where: { $0.part == part.part && $0.hubID == part.hubID }) else { return }
                    record.parts[i].audioSealed = true
                }
                _ = await store.flushSyncState(id)
                return .progressed
            case .noDayAudio:
                // Hub recognizes `/audio/complete` but has no staged audio for this part (e.g. lost or pruned): never
                // mark sealed; reset local part audio progress so remaining local files can re-stage on backoff retry.
                await store.update(id) { record in
                    guard let i = record.parts.firstIndex(where: { $0.part == part.part && $0.hubID == part.hubID }) else { return }
                    record.parts[i].audioStartedAt = nil
                    for seq in Array(record.chunks.keys) {
                        guard var uploaded = record.chunks[seq]?.audioUploadedParts else { continue }
                        uploaded.removeAll { $0 == part.part }
                        record.chunks[seq]?.audioUploadedParts = uploaded.isEmpty ? nil : uploaded
                    }
                }
                _ = await store.flushSyncState(id)
                return .stop(.failed)
            case .closed:
                await markPartClosed(id: id, partNumber: part.part, hubID: part.hubID)
                return .progressed
            case .notHub:
                notHubPaused = true
                return .stop(.blocked)
            case .forbidden:
                forbiddenPaused = true
                return .stop(.blocked)
            case .notFound:
                return .stop(.done)
            case .cancelled:
                return .stop(.cancelled)
            case .audioFull, .badAudio, .retry:
                return .stop(.failed)
            }
        }
    }

    private func handleUploadError(
        _ error: Error,
        id: UUID,
        partNumber: Int,
        hubID: UUID,
        seqs: [Int]
    ) async -> StepResult {
        let reaction = RecordingDayAudioReaction(error)
        switch reaction {
        case .notHub:
            notHubPaused = true
            return .stop(.blocked)
        case .closed:
            await markPartClosed(id: id, partNumber: partNumber, hubID: hubID)
            return .progressed
        case .forbidden:
            forbiddenPaused = true
            return .stop(.blocked)
        case .notFound, .noDayAudio, .unsupported:
            return .stop(.done)
        case .audioFull:
            await markUploaded(id: id, partNumber: partNumber, hubID: hubID, seqs: seqs, startedAt: nil)
            return .progressed
        case .cancelled:
            return .stop(.cancelled)
        case .badAudio, .retry:
            return .stop(.failed)
        }
    }

    /// Persists a hub-supplied staging deadline as soon as its `PUT` succeeds so cancellation, failure, or background
    /// time expiry on a later batch never loses the part's priority on the next pass.
    private func persistPartDeadline(id: UUID, partNumber: Int, hubID: UUID, until: Date) async {
        let current = await store.record(id)?.parts
            .first(where: { $0.part == partNumber && $0.hubID == hubID })?.audioUntil
        guard current != until else { return }
        await store.update(id) { record in
            guard let i = record.parts.firstIndex(where: { $0.part == partNumber && $0.hubID == hubID }) else { return }
            record.parts[i].audioUntil = until
        }
        _ = await store.flushSyncState(id)
    }

    private func markUploaded(id: UUID, partNumber: Int, hubID: UUID, seqs: [Int], startedAt: Date?,
                              until: Date? = nil) async {
        guard !seqs.isEmpty || startedAt != nil || until != nil else { return }
        await store.update(id) { record in
            for seq in seqs {
                guard var chunk = record.chunks[seq] else { continue }
                var parts = chunk.audioUploadedParts ?? []
                if !parts.contains(partNumber) {
                    parts.append(partNumber)
                    parts.sort()
                    chunk.audioUploadedParts = parts
                    record.chunks[seq] = chunk
                }
            }
            if let startedAt, let i = record.parts.firstIndex(where: { $0.part == partNumber && $0.hubID == hubID }) {
                if record.parts[i].audioStartedAt == nil {
                    record.parts[i].audioStartedAt = startedAt
                }
            }
            if let until, let i = record.parts.firstIndex(where: { $0.part == partNumber && $0.hubID == hubID }) {
                record.parts[i].audioUntil = until
            }
        }
    }

    private func markPartClosed(id: UUID, partNumber: Int, hubID: UUID) async {
        await store.update(id) { record in
            guard let i = record.parts.firstIndex(where: { $0.part == partNumber && $0.hubID == hubID }) else { return }
            record.parts[i].audioClosed = true
        }
        _ = await store.flushSyncState(id)
    }

    /// Runs one network request inside a cancellable detached task tracked by `cancelActiveTransfer`, so network
    /// transitions, erasures, or background grant expiry interrupt the in-flight transfer immediately.
    private func runTransfer<T: Sendable>(_ work: @escaping @Sendable () async throws -> T) async throws -> T {
        let task = Task.detached(priority: .utility) {
            try await work()
        }
        let token = UUID()
        let prevCancel = cancelActiveTransfer
        cancelActiveTransfer = { task.cancel() }
        defer {
            _ = token
            cancelActiveTransfer = prevCancel
        }
        return try await withTaskCancellationHandler {
            try await task.value
        } onCancel: {
            task.cancel()
        }
    }

    private nonisolated static func audioPath(_ hubID: UUID) -> String {
        "/api/v1/recordings/\(hubID.uuidString.lowercased())/audio"
    }
}
