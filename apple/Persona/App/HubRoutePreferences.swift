import Foundation

extension HubRoute {
    enum Transport: Hashable, Sendable {
        case wifi, cellular, wired, other
    }

    /// Verified RTT hints belong to one hub link. They are bounded and never persisted.
    struct Preferences {
        private struct Sample {
            var rtt: Duration
            var measured: ContinuousClock.Instant
            var deferredUntil: ContinuousClock.Instant?
        }

        private struct History {
            var samples: [String: Sample] = [:]
            var preferred: String?
        }

        private enum Reason: Equatable { case faster, activeFailed }

        private struct Challenge: Equatable {
            var active: Candidate
            var alternative: Candidate
            var transport: Transport
            var reason: Reason
        }

        private var histories: [Transport: History] = [:]
        private var previous: Challenge?

        func order(_ candidates: [Candidate], on transport: Transport) -> [Candidate] {
            guard candidates.count > 1, !HubRoute.usesManualOrder(candidates), let history = histories[transport] else {
                return candidates
            }
            let now = ContinuousClock.now
            return candidates.sorted { a, b in
                let first = HubRoute.key(a.url), second = HubRoute.key(b.url)
                let aRTT = history.samples[first].flatMap { now - $0.measured < .seconds(1800) ? $0.rtt : nil }
                let bRTT = history.samples[second].flatMap { now - $0.measured < .seconds(1800) ? $0.rtt : nil }
                if first == history.preferred, aRTT != nil { return second != first }
                if second == history.preferred, bRTT != nil { return false }
                guard let aRTT else { return false }
                return bRTT.map { aRTT < $0 } ?? true
            }
        }

        func isDeferred(_ candidate: Candidate, on transport: Transport) -> Bool {
            guard let until = histories[transport]?.samples[HubRoute.key(candidate.url)]?.deferredUntil else { return false }
            return ContinuousClock.now < until
        }

        mutating func socketResult(_ candidate: Candidate, outcome: HubOutcome, on transport: Transport) {
            let key = HubRoute.key(candidate.url)
            guard histories[transport]?.samples[key] != nil, outcome != .unknown else { return }
            if outcome == .answers {
                histories[transport]?.samples[key]?.deferredUntil = nil
                histories[transport]?.preferred = key
            } else {
                histories[transport]?.samples[key]?.deferredUntil = ContinuousClock.now.advanced(by: .seconds(900))
                if histories[transport]?.preferred == key { histories[transport]?.preferred = nil }
            }
        }

        mutating func record(_ tried: [Tried], winner: Candidate?, on transport: Transport) {
            let now = ContinuousClock.now
            var history = histories[transport] ?? History()
            history.samples = history.samples.filter { now - $0.value.measured < .seconds(1800) }
            for attempt in tried where attempt.outcome == .answers {
                guard let rtt = attempt.rtt else { continue }
                let key = HubRoute.key(attempt.candidate.url)
                let old = history.samples[key]
                let average = old.map { ($0.rtt + rtt) / 2 } ?? rtt
                history.samples[key] = Sample(rtt: average, measured: now, deferredUntil: old?.deferredUntil)
            }
            if let winner, tried.contains(where: { $0.candidate == winner && $0.outcome == .answers && $0.rtt != nil }) {
                history.preferred = HubRoute.key(winner.url)
            }
            let overflow = history.samples.count - 32
            if overflow > 0 {
                for (key, _) in history.samples.sorted(by: { $0.value.measured < $1.value.measured }).prefix(overflow) {
                    history.samples[key] = nil
                }
            }
            histories[transport] = history
        }

        mutating func resetRecheck() { previous = nil }

        mutating func challenger(_ tried: [Tried], active: Candidate, on transport: Transport) -> Candidate? {
            record(tried, winner: nil, on: transport)
            let last = previous
            previous = nil
            guard let current = tried.first(where: { $0.candidate == active }), current.outcome != .unknown,
                  let history = histories[transport] else { return nil }
            let reason: Reason = current.outcome == .answers ? .faster : .activeFailed
            let activeAverage = history.samples[HubRoute.key(active.url)]?.rtt
            var best: (candidate: Candidate, average: Duration)?
            for sample in tried where sample.candidate != active && sample.outcome == .answers {
                guard !isDeferred(sample.candidate, on: transport), let rtt = sample.rtt,
                      let average = history.samples[HubRoute.key(sample.candidate.url)]?.rtt else { continue }
                if reason == .faster {
                    guard let currentRTT = current.rtt, let activeAverage,
                          Self.faster(rtt, than: currentRTT), Self.faster(average, than: activeAverage) else { continue }
                }
                if best.map({ average < $0.average }) ?? true { best = (sample.candidate, average) }
            }
            guard let best else { return nil }
            let next = Challenge(active: active, alternative: best.candidate, transport: transport, reason: reason)
            previous = next
            return next == last ? best.candidate : nil
        }

        private static func faster(_ alternative: Duration, than active: Duration) -> Bool {
            let gain = active - alternative
            return gain >= .milliseconds(50) && gain >= active / 4
        }
    }
}
