import Foundation

/// Live Apple chat timeline state built on the deterministic `U7.State` convergence model: per-conversation clear
/// floor, transcript snapshot reconciliation, bounded branch-rewind context with a deferred buffer, persisted settled
/// fallback state, anchor resolution and one causal ordering key for the rendered chat lines and feed cards.
public nonisolated extension U7 {
    struct LiveProjectInput: Sendable {
        /// Rendered chat lines mapped to their effective causal sequence and covered transcript item ids.
        public var entries: [ProjectedEntry]
        /// Every feed card of the conversation (causal and legacy).
        public var cards: [FeedCard]
        /// The oldest loaded item while earlier pages can still load. A card from before it waits for its page.
        public var earliest: Timestamp?
        /// When each exchange began, by the entry that opens it: a card from before it stays above. An exchange opens
        /// with a message, a wake, or work no message opened. nil: the user entries.
        public var inputTimes: [String: Timestamp]? = nil
        public var processEnds: [String: Timestamp] = [:]
        public var processRecords: Set<String> = []
        public var transcriptItems: [Item]
        public var settled: Bool
        public var error: Bool
        public var hasMore: Bool
        /// Inclusive transcript-space effective causal sequence clear floor (wire clear_floor_seq + 1).
        public var clearFloorOverride: Int64?
        public var beforeClear: Bool
        public var earlierHistoryPending: Bool?
        /// False while a frozen or leading-slice-only rendering shows less than the authoritative live transcript.
        public var transcriptAuthoritative: Bool
        /// Causal cards first observed through a live WebSocket push; a full-list projection keeps their live-only
        /// provenance so a rebuilt timeline does not mistake them for loaded pre-clear rows.
        public var liveCardIDs: Set<String>
        /// Complete cached feed state cards (including cards hidden from the drawn feed, such as receipts or
        /// silent-round activity). When present, the causal sync state is rebuilt from these cards while the
        /// projection output still renders only `cards`; nil falls back to `cards`.
        public var stateCards: [FeedCard]?

        public init(
            entries: [ProjectedEntry] = [], cards: [FeedCard] = [], transcriptItems: [Item] = [],
            settled: Bool = false, error: Bool = false,
            hasMore: Bool = false, clearFloorOverride: Int64? = nil, beforeClear: Bool = false,
            earlierHistoryPending: Bool? = nil, transcriptAuthoritative: Bool = true,
            liveCardIDs: Set<String> = [], stateCards: [FeedCard]? = nil
        ) {
            self.entries = entries
            self.cards = cards
            self.transcriptItems = transcriptItems
            self.settled = settled
            self.error = error
            self.hasMore = hasMore
            self.clearFloorOverride = clearFloorOverride
            self.beforeClear = beforeClear
            self.earlierHistoryPending = earlierHistoryPending
            self.transcriptAuthoritative = transcriptAuthoritative
            self.liveCardIDs = liveCardIDs
            self.stateCards = stateCards
        }
    }

    struct LiveProjection: Sendable {
        public var causalActive: Bool
        public var order: [String]
        /// Explicit anchors awaiting resolution, including those deferred by a rewind.
        public var held: [String]
        public var deferred: [String]
        public var resolved: Set<String>
        public var settled: Set<String>
        public var clipped: [String]
        public var effectiveCausalSeq: [String: Int64]
    }

    final class LiveTimeline {
        public let conversation: String
        public let anchorLimit: Int
        private var state: U7.State
        private(set) public var settledFallbackIDs: Set<String> = []
        private(set) public var wireClearFloorSeq: Int64?
        private var observedCausalEpoch: Int64 = 0
        private(set) public var version: Int = 0
        private var explicitCausalHint: Bool?
        private var lastProjectionSignature: (resolved: Set<String>, settled: Set<String>, held: [String])?
        /// Local mirror of the persisted feed clear fence (`clear_epoch` / `clear_before_seq`).
        private(set) public var feedClearFence: U7.FeedClearFence?
        private var clearFenceProvisional = false
        public var hasConfirmedFeedClearFence: Bool { feedClearFence != nil && !clearFenceProvisional }
        private var causalGeneration: Int64 = 1
        private var causalHighWaterEpoch: Int64 = 0
        private var causalHighWaterSeq: Int64 = 0
        private var causalEpochMaxSeq: [Int64: Int64] = [:]
        /// Highest causal epoch observed from a loaded or projected snapshot. Loaded rows report the hub's causal
        /// epoch before an arriving clear (including rewinds the client had not observed), while live WebSocket
        /// arrivals ahead of the local generation may be out-of-order post-clear cards of the boundary itself.
        private var causalLoadedEpoch: Int64 = 0
        /// Causal card ids first observed through a live WebSocket push; re-projecting those cards keeps their provenance.
        private var liveObservedCardIDs: Set<String> = []
        private var lastClearFloorAtNs: Int64?
        private var lastClearWireSeq: Int64?
        private enum ClearBoundaryPending: Equatable {
            case none
            case seq(pendingAtNs: Int64?)
            case at(pendingSeq: Int64)
        }
        private var pendingClearBoundary: ClearBoundaryPending = .none
        /// Called when an authoritative transcript snapshot change detected a remote tail rewrite.
        public var onRemoteRewind: (@Sendable (U7.RewindContext) -> Void)?

        public init(
            conversation: String, anchorLimit: Int = U7.defaultAnchorWindowLimit, causalFieldsHint: Bool? = nil
        ) {
            self.conversation = conversation
            self.anchorLimit = anchorLimit > 0 ? anchorLimit : U7.defaultAnchorWindowLimit
            self.explicitCausalHint = causalFieldsHint
            self.state = U7.State(
                hub: U7.HubInfo(causalFields: causalFieldsHint ?? false), anchorWindowLimit: anchorLimit
            )
            self.state.feedSequenceUsesTranscriptFloor = false
        }

        public var hubCausal: Bool { state.hubCausal }
        public var inclusiveClearFloor: Int64 { state.clearFloor }
        public var rewindContext: U7.RewindContext? { state.rewind }
        public var deferredCardIDs: [String] { state.deferredIDs() }
        public var retiredCardIDs: Set<String> { state.rewind?.retiredCardIDs ?? [] }
        /// Causal card ids first observed through a live WebSocket push and not yet confirmed by an authoritative load.
        public var liveOnlyCardIDs: Set<String> { liveObservedCardIDs }
        public var transcriptItems: [Item] { state.transcript.values }

        private func bumpVersion() {
            version &+= 1
        }

        // MARK: Clear floor

        private func syncClearFloorInclusive(_ inclusive: Int64) {
            guard inclusive > state.clearFloor else { return }
            state.advanceClearFloor(inclusive)
            if !settledFallbackIDs.isEmpty { settledFallbackIDs.removeAll() }
            bumpVersion()
        }

        private func applyWireClearFloorSeq(_ wireSeq: Int64) {
            guard wireSeq >= 0 else { return }
            if let current = wireClearFloorSeq, wireSeq <= current { return }
            wireClearFloorSeq = wireSeq
            syncClearFloorInclusive(U7.clearFloorInclusive(wireSeq))
        }

        /// Record the wire exclusive `clear_floor_seq` (nil: no active clear floor). Advancing clears the superseded
        /// rewind context, deferred buffer and settled fallback state, mirroring the contract's clear_floor event.
        public func recordClearFloorSeq(_ wireSeq: Int64?) {
            guard let wireSeq, wireSeq >= 0 else { return }
            recordClearBoundary(clearFloorSeq: wireSeq, clearFloorAtNs: nil)
        }

        /// Apply one clear boundary from the wire signals. A paired `clear_floor_at` / `clear_floor_seq` pair for the
        /// same clear applies once in either order; advancing also advances the local feed clear fence generation.
        public func recordClearBoundary(clearFloorSeq: Int64?, clearFloorAtNs: Int64?) {
            let nextSeq = clearFloorSeq.flatMap { $0 >= 0 ? $0 : nil }
            let nextAt = clearFloorAtNs.flatMap { $0 > 0 ? $0 : nil }
            guard nextSeq != nil || nextAt != nil else { return }
            let previousAt = lastClearFloorAtNs
            let previousSeq = lastClearWireSeq
            let atProvided = nextAt != nil
            let seqProvided = nextSeq != nil
            let atAdvance = atProvided && (previousAt == nil || nextAt! > previousAt!)
            let seqAdvance = seqProvided && (previousSeq == nil || nextSeq! > previousSeq!)
            let staleAt = atProvided && previousAt != nil && nextAt! < previousAt!
            let staleSeq = seqProvided && previousSeq != nil && nextSeq! < previousSeq!
            var beforePendingAt = atProvided && staleAt
            var beforePendingSeq = seqProvided && staleSeq
            if case .seq(let pendingAt) = pendingClearBoundary, let pendingAt, atProvided, nextAt! < pendingAt {
                beforePendingAt = true
            }
            if case .at(let pendingSeq) = pendingClearBoundary, seqProvided, nextSeq! < pendingSeq {
                beforePendingSeq = true
            }
            if beforePendingAt || beforePendingSeq { return }
            if !atAdvance && !seqAdvance {
                if case .seq = pendingClearBoundary, seqProvided, !atAdvance {
                    pendingClearBoundary = .none
                }
                return
            }
            if case .seq = pendingClearBoundary, seqProvided, !atAdvance {
                pendingClearBoundary = .none
                if seqAdvance, let nextSeq {
                    lastClearWireSeq = nextSeq
                    applyWireClearFloorSeq(nextSeq)
                }
                bumpVersion()
                return
            }
            if case .at = pendingClearBoundary, atAdvance, !seqAdvance {
                pendingClearBoundary = .none
                if seqProvided, let nextSeq {
                    lastClearWireSeq = max(previousSeq ?? 0, nextSeq)
                    if let wire = lastClearWireSeq { applyWireClearFloorSeq(wire) }
                }
                applyClearFloorAtSnapshot(nextAt!)
                return
            }
            var atChanged = false
            if atAdvance, let nextAt {
                lastClearFloorAtNs = nextAt
                atChanged = true
            }
            if seqAdvance, let nextSeq {
                lastClearWireSeq = nextSeq
                applyWireClearFloorSeq(nextSeq)
            }
            advanceFeedClearFence()
            clearFeedGenerationState()
            if atChanged && !seqProvided, let nextAt {
                pendingClearBoundary = .seq(pendingAtNs: nextAt)
            } else if seqAdvance && !atProvided, let nextSeq {
                pendingClearBoundary = .at(pendingSeq: nextSeq)
            } else {
                pendingClearBoundary = .none
            }
            bumpVersion()
        }

        private func applyClearFloorAtSnapshot(_ atNs: Int64) {
            lastClearFloorAtNs = atNs
            clearFeedGenerationState()
            bumpVersion()
        }

        /// Apply an inclusive clear floor override from the projection inputs (wire exclusive seq + 1).
        private func applyClearFloorOverride(_ inclusive: Int64?) {
            guard let inclusive, inclusive > 0 else { return }
            let wire = inclusive == Int64.max ? Int64.max : inclusive - 1
            recordClearBoundary(clearFloorSeq: wire, clearFloorAtNs: nil)
            if inclusive > state.clearFloor { syncClearFloorInclusive(inclusive) }
        }

        // MARK: Feed clear fence

        /// Stamped cards use the feed fence. Only cards without a feed clock use the clear time.
        public func cardSurvivesFeedClearFence(_ card: U7.FeedCard) -> Bool {
            if U7.positive(card.causalEpoch) == nil, U7.positive(card.causalSeq) == nil, let lastClearFloorAtNs {
                return card.timestamp.key.valueNs > Int128(lastClearFloorAtNs)
            }
            return U7.cardSurvivesClearFence(card, feedClearFence)
        }

        /// Whether one card is retired by the active branch-rewind context.
        public func cardIsRetiredByActiveRewind(_ card: U7.FeedCard) -> Bool {
            guard let rewind = state.rewind else { return false }
            return U7.rewindVerdict(card, rewind: rewind, limit: anchorLimit) == .retire
        }

        private func recordFeedCausalHighWater(_ card: U7.FeedCard) {
            let epoch = U7.positive(card.causalEpoch) ?? 0
            let seq = U7.positive(card.causalSeq) ?? 0
            if epoch <= 0 && seq <= 0 { return }
            if epoch > causalHighWaterEpoch { causalHighWaterEpoch = epoch }
            if seq > causalHighWaterSeq { causalHighWaterSeq = seq }
            if epoch > 0 { causalEpochMaxSeq[epoch] = max(causalEpochMaxSeq[epoch] ?? 0, seq) }
        }

        private func pruneFencedCards() {
            guard let fence = feedClearFence, fence.clearEpoch > 0 else { return }
            var dropped = Set<String>()
            for (id, card) in state.received.entries where !U7.cardSurvivesClearFence(card, fence) {
                dropped.insert(id)
            }
            for id in dropped {
                state.received[id] = nil
                settledFallbackIDs.remove(id)
            }
            for (id, card) in state.hubLog.entries where !U7.cardSurvivesClearFence(card, fence) {
                state.hubLog[id] = nil
            }
            for (id, card) in state.deferred.entries where !U7.cardSurvivesClearFence(card, fence) {
                state.deferred[id] = nil
                settledFallbackIDs.remove(id)
                dropped.insert(id)
            }
            liveObservedCardIDs.subtract(dropped)
        }

        private func advanceFeedClearFence() {
            let observedEpoch = causalHighWaterEpoch
            let generation = causalGeneration
            // The hub advances causal_epoch by one on every committed clear. Loaded snapshot rows report the
            // pre-clear epoch (including any rewind the client had not observed), so the new clear generation must
            // move past them; a live arrival ahead of a synced generation is instead the out-of-order post-clear card
            // of this boundary and keeps its epoch. `observedBefore` covers every epoch below the new clear epoch.
            let preClearEpoch = max(generation, causalLoadedEpoch)
            let clearEpoch = max(2, preClearEpoch + 1)
            var observedBefore: Int64 = 0
            if causalHighWaterEpoch > 0 || causalHighWaterSeq > 0 {
                if clearEpoch > observedEpoch {
                    observedBefore = causalHighWaterSeq
                } else {
                    for (epoch, seq) in causalEpochMaxSeq where epoch < clearEpoch {
                        observedBefore = max(observedBefore, seq)
                    }
                }
            }
            let previous = feedClearFence
            feedClearFence = U7.FeedClearFence(
                clearEpoch: clearEpoch,
                clearBeforeSeq: max(previous?.clearBeforeSeq ?? 0, observedBefore)
            )
            clearFenceProvisional = !(causalHighWaterEpoch > 0 || causalHighWaterSeq > 0)
            causalGeneration = clearEpoch
            pruneFencedCards()
        }

        private func finalizeProvisionalFeedClearFence(_ cards: [U7.FeedCard], liveCardIDs: Set<String>) {
            guard clearFenceProvisional, let fence = feedClearFence, fence.clearEpoch > 0 else { return }
            var minEpoch: Int64?
            var maxEpoch: Int64?
            for card in cards where U7.cardSurvivesClearFence(card, fence) {
                guard !liveCardIDs.contains(card.id), !liveObservedCardIDs.contains(card.id) else { continue }
                let epoch = U7.positive(card.causalEpoch) ?? 0
                if epoch < fence.clearEpoch { continue }
                if let current = minEpoch {
                    if epoch < current { minEpoch = epoch }
                } else {
                    minEpoch = epoch
                }
                maxEpoch = max(maxEpoch ?? epoch, epoch)
            }
            guard let minEpoch else { return }
            if minEpoch > fence.clearEpoch {
                feedClearFence = U7.FeedClearFence(clearEpoch: minEpoch, clearBeforeSeq: fence.clearBeforeSeq)
                pruneFencedCards()
            }
            // A higher epoch in the first post-clear batch (for example a post-rewind replacement row) means the
            // hub causal epoch already advanced beyond the inferred clear generation; align it for the next clear.
            causalGeneration = max(causalGeneration, maxEpoch ?? minEpoch)
            clearFenceProvisional = false
        }

        private func clearFeedGenerationState() {
            state.rewind = nil
            state.deferred.removeAll()
            settledFallbackIDs.removeAll()
            pruneFencedCards()
        }

        /// Drop the cleared generation's transcript and feed window while keeping the clear fence, high water and
        /// generation counters so later stale replays stay behind the fence.
        public func resetForClearBoundary() {
            state.received.removeAll()
            state.hubLog.removeAll()
            state.deferred.removeAll()
            state.transcript.removeAll()
            state.nodeLog.removeAll()
            state.optimistic.removeAll()
            state.accepted.removeAll()
            state.rewind = nil
            state.beforeClear = false
            state.hubCausal = explicitCausalHint ?? false
            settledFallbackIDs.removeAll()
            liveObservedCardIDs.removeAll()
            lastProjectionSignature = nil
            bumpVersion()
        }

        // MARK: Feed synchronization

        private func noteObservedEpoch(_ card: FeedCard) {
            if let epoch = U7.positive(card.causalEpoch), epoch > observedCausalEpoch {
                observedCausalEpoch = epoch
            }
        }

        /// Sync the conversation's current feed cards (full list). Returns whether causal ordering is active.
        /// `liveCardIDs` marks the individual cards that arrived through a live WebSocket push instead of a loaded
        /// or projected snapshot; `confirmedLoadedIDs` names cards an authoritative HTTP feed load returned, which
        /// promotes a previously live-only card so it no longer masks its loaded causal epoch.
        @discardableResult
        public func syncFeed(
            _ cards: [FeedCard], liveCardIDs: Set<String> = [], confirmedLoadedIDs: Set<String> = []
        ) -> Bool {
            let causalCards = cards.filter(\.hasCausalFields)
            removeUnanchoredFallbacks(cards)
            if !confirmedLoadedIDs.isEmpty {
                liveObservedCardIDs.subtract(confirmedLoadedIDs)
            }
            finalizeProvisionalFeedClearFence(causalCards, liveCardIDs: liveCardIDs)
            let survivingCards = causalCards.filter { U7.cardSurvivesClearFence($0, feedClearFence) }
            for card in survivingCards {
                noteObservedEpoch(card)
                recordFeedCausalHighWater(card)
                if liveCardIDs.contains(card.id) {
                    liveObservedCardIDs.insert(card.id)
                } else if !liveObservedCardIDs.contains(card.id), let epoch = U7.positive(card.causalEpoch),
                          epoch > causalLoadedEpoch {
                    causalLoadedEpoch = epoch
                }
            }
            let causalActive = explicitCausalHint ?? (!causalCards.isEmpty || state.rewind != nil)
            state.hubCausal = causalActive
            guard causalActive else { return false }
            let inputIDs = Set(survivingCards.map(\.id))
            let before = state.received.keys.count + state.deferred.keys.count + state.hubLog.keys.count
            state.received.keep { id, _ in inputIDs.contains(id) }
            state.deferred.keep { id, _ in inputIDs.contains(id) }
            state.hubLog.keep { id, _ in inputIDs.contains(id) }
            state.resolved.formIntersection(inputIDs)
            state.settled.formIntersection(inputIDs)
            if state.received.keys.count + state.deferred.keys.count + state.hubLog.keys.count != before {
                bumpVersion()
            }
            for card in survivingCards {
                if let existing = state.received[card.id] {
                    if existing != card {
                        state.received[card.id] = card
                        state.hubLog[card.id] = card
                        bumpVersion()
                    }
                    continue
                }
                if let existing = state.deferred[card.id], existing == card {
                    continue
                }
                let hadDeferred = state.deferred.contains(card.id)
                state.deliverFeedCard(card)
                if state.received.contains(card.id) || state.deferred.contains(card.id) {
                    state.hubLog[card.id] = card
                } else {
                    state.hubLog[card.id] = nil
                }
                if state.deferred.contains(card.id) {
                    state.deferred[card.id] = card
                }
                if !hadDeferred || state.deferred[card.id] != card {
                    bumpVersion()
                }
            }
            return true
        }

        /// Convenience sync where every card in the list shares one provenance.
        @discardableResult
        public func syncFeed(_ cards: [FeedCard], live: Bool) -> Bool {
            syncFeed(cards, liveCardIDs: live ? Set(cards.map(\.id)) : [])
        }

        // MARK: Transcript synchronization and branch rewind

        /// Sync the currently loaded transcript snapshot. While a rewind context is active and before-clear is false
        /// this extends the bounded anchor window and reconciles deferred cards against the snapshot. An authoritative
        /// tail rewrite applies the same keep/defer/retire reconciliation as an explicit local rewind and returns true.
        @discardableResult
        public func syncTranscript(
            _ items: [Item], beforeClear: Bool = false, earlierHistoryPending: Bool? = nil,
            allowsRemoteRewind: Bool = true
        ) -> Bool {
            let filtered = items.filter { U7.itemCausalSeq($0) >= state.clearFloor }
            let current = Dictionary(state.transcript.values.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
            let incoming = Dictionary(filtered.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
            let changed = current != incoming
            let pendingChanged = state.rewind != nil && earlierHistoryPending != nil
                && earlierHistoryPending != state.rewind?.earlierHistoryPending
            if changed, allowsRemoteRewind, !beforeClear, !state.beforeClear, !state.transcript.isEmpty,
               let evidence = U7.remoteRewindEvidence(previous: state.transcript.values, current: filtered) {
                let pending = earlierHistoryPending ?? state.rewind?.earlierHistoryPending ?? false
                _ = applyRewind(
                    toTurn: evidence.toTurn, replacement: U7.Replacement(),
                    earlierHistoryPending: pending, rewriteEpoch: nil, evidence: evidence
                )
                state.scopeSwitch(
                    reason: "remount", items: items, beforeClear: false,
                    earlierHistoryPending: pending
                )
                if let context = state.rewind { onRemoteRewind?(context) }
                bumpVersion()
                return true
            }
            if changed || state.beforeClear != beforeClear || pendingChanged {
                state.scopeSwitch(
                    reason: "remount", items: items, beforeClear: beforeClear,
                    earlierHistoryPending: earlierHistoryPending
                )
                bumpVersion()
            }
            return false
        }

        private func applyRewind(
            toTurn: Int64, replacement: U7.Replacement, earlierHistoryPending: Bool?,
            rewriteEpoch: Int64?, evidence: U7.RewindEvidence?
        ) -> U7.RewindContext? {
            state.hubCausal = true
            var nodeLog = U7.OrderedMap<String, Item>()
            for item in state.transcript.values { nodeLog[item.id] = item }
            state.nodeLog = nodeLog
            let previousGeneration = causalGeneration
            let computedEpoch: Int64 = observedCausalEpoch > 0
                ? observedCausalEpoch : (state.rewind?.rewriteEpoch ?? previousGeneration)
            let epoch = rewriteEpoch ?? computedEpoch
            state.applyBranchRewind(
                toTurn: toTurn,
                replacement: replacement,
                earlierHistoryPending: earlierHistoryPending,
                rewriteEpoch: epoch,
                evidence: evidence
            )
            for card in replacement.cards { noteObservedEpoch(card) }
            let replacementIDs = Set(replacement.cards.map(\.id))
            let liveIDs = Set(state.received.keys).union(state.deferred.keys)
            if let rewind = state.rewind {
                settledFallbackIDs.subtract(replacementIDs)
                settledFallbackIDs.subtract(rewind.retiredCardIDs)
                settledFallbackIDs.formIntersection(liveIDs)
            }
            // Retired cards leave the surviving live window, so their live-only provenance must not linger.
            liveObservedCardIDs.formIntersection(liveIDs)
            causalGeneration = max(previousGeneration + 1, causalHighWaterEpoch, observedCausalEpoch)
            if feedClearFence != nil { clearFenceProvisional = false }
            for card in replacement.cards { recordFeedCausalHighWater(card) }
            for card in state.received.values { recordFeedCausalHighWater(card) }
            bumpVersion()
            return state.rewind
        }

        /// Apply an authoritative branch rewind to the current loaded transcript and feed. Classifies every known card
        /// with the three-state keep/defer/retire verdict without cross-coordinate comparison.
        @discardableResult
        public func applyBranchRewind(
            toTurn: Int64, replacementItems: [Item] = [], replacementCards: [FeedCard] = [],
            earlierHistoryPending: Bool = false, evidence: U7.RewindEvidence? = nil
        ) -> U7.RewindContext? {
            applyRewind(
                toTurn: evidence?.toTurn ?? toTurn,
                replacement: U7.Replacement(items: replacementItems, cards: replacementCards),
                earlierHistoryPending: earlierHistoryPending,
                rewriteEpoch: nil,
                evidence: evidence
            )
        }

        // MARK: Projection

        private func removeUnanchoredFallbacks(_ cards: [FeedCard]) {
            guard !settledFallbackIDs.isEmpty else { return }
            let previousCount = settledFallbackIDs.count
            for card in cards where U7.nonEmpty(card.afterItemID) == nil {
                settledFallbackIDs.remove(card.id)
            }
            if previousCount != settledFallbackIDs.count { bumpVersion() }
        }

        private func chronologicalCardIsVisible(_ card: FeedCard, beforeClear: Bool, cutoff: Int128) -> Bool {
            guard card.timestamp.key.valueNs >= cutoff else { return false }
            if beforeClear { return true }
            guard cardSurvivesFeedClearFence(card), !cardIsRetiredByActiveRewind(card) else { return false }
            return !card.hasCausalFields || state.received.contains(card.id)
        }

        private func weave(_ order: [String], input: LiveProjectInput, anchors: [FeedCard]) -> [String] {
            let cutoff = input.earliest?.key.valueNs ?? 0
            var byID: [String: FeedCard] = [:]
            for card in input.cards where U7.nonEmpty(card.afterItemID) == nil {
                guard chronologicalCardIsVisible(card, beforeClear: input.beforeClear, cutoff: cutoff) else { continue }
                byID[card.id] = card
            }
            guard !byID.isEmpty else { return order }
            let cards = byID.values.sorted { U7.compareTime(idA: $0.id, $0.timestamp, idB: $1.id, $1.timestamp) < 0 }
            var inputs = input.inputTimes ?? [:]
            if input.inputTimes == nil {
                for entry in input.entries where entry.role == .user { inputs[entry.id] = entry.timestamp }
            }
            var anchored: [String: Timestamp] = [:]
            for card in anchors { anchored[card.id] = card.timestamp }
            var bounds: [String: Int128] = [:]
            var upcoming: Int128?
            for id in order.reversed() {
                if let stamp = inputs[id], stamp.key.bucket == 0 { upcoming = stamp.key.valueNs }
                if anchored[id] != nil { bounds[id] = upcoming }
            }
            var result: [String] = []
            result.reserveCapacity(order.count + cards.count)
            var next = 0
            var processCursor = 0
            for id in order {
                if let stamp = anchored[id] {
                    while next < cards.count {
                        let card = cards[next]
                        guard card.timestamp.key.bucket == 0, card.timestamp.key.valueNs < (bounds[id] ?? .max),
                              U7.compareTime(idA: card.id, card.timestamp, idB: id, stamp) < 0 else { break }
                        result.append(card.id)
                        next += 1
                    }
                } else if let stamp = inputs[id] {
                    while next < cards.count, cards[next].timestamp.key.bucket == 0,
                          cards[next].timestamp.key.valueNs < stamp.key.valueNs {
                        result.append(cards[next].id)
                        next += 1
                    }
                }
                // A reply with no message above it both opens its exchange and ends its process.
                if let end = input.processEnds[id] {
                    processCursor = max(processCursor, next)
                    while processCursor < cards.count, cards[processCursor].timestamp.key.bucket == 0,
                          cards[processCursor].timestamp.key.valueNs < end.key.valueNs {
                        if input.processRecords.contains(cards[processCursor].id) {
                            while next <= processCursor {
                                result.append(cards[next].id)
                                next += 1
                            }
                        }
                        processCursor += 1
                    }
                }
                result.append(id)
            }
            result.append(contentsOf: cards[next...].map(\.id))
            return result
        }

        private struct ResolutionResult {
            var activeCards: [FeedCard]
            var resolved: Set<String>
            var settled: Set<String>
        }

        private func resolveCards(
            allCausalCards: [FeedCard], entries: [ProjectedEntry], clearFloor: Int64,
            priorSettled: Set<String>, replacementIDs: Set<String>, input: LiveProjectInput
        ) -> ResolutionResult {
            let visibleEntries = entries.filter { $0.effectiveCausalSeq >= clearFloor }
            let allAnchorIndex = U7.buildAnchorIndex(entries)
            let anchorIndex = U7.buildAnchorIndex(visibleEntries)
            let activeCards = allCausalCards.filter { card in
                guard let anchorID = U7.nonEmpty(card.afterItemID), let target = allAnchorIndex[anchorID] else {
                    return true
                }
                return clearFloor <= 0 || target.causalSeq >= clearFloor
            }
            let settleMissingAnchor = input.error || (input.settled && !input.hasMore)
            var resolved = Set<String>()
            var settled = Set<String>()
            for card in activeCards {
                guard let anchorID = U7.nonEmpty(card.afterItemID) else { continue }
                let persisted = priorSettled.contains(card.id) && !replacementIDs.contains(card.id)
                if anchorIndex[anchorID] != nil {
                    resolved.insert(card.id)
                } else if input.hasMore, let earliest = input.earliest, card.timestamp.key.bucket == 0,
                          card.timestamp.key.valueNs < earliest.key.valueNs {
                    // The page with its anchor can still load. A failed turn at the end is no reason to draw it there.
                    continue
                } else if persisted || (allAnchorIndex[anchorID] == nil && settleMissingAnchor) {
                    settled.insert(card.id)
                }
            }
            return ResolutionResult(activeCards: activeCards, resolved: resolved, settled: settled)
        }

        private func persistSettledFallback(
            allCausalCards: [FeedCard], activeCardIDs: Set<String>, resolved: Set<String>,
            settled: Set<String>, replacementIDs: Set<String>, retiredIDs: Set<String>, rewindActive: Bool
        ) {
            let presentCards = Set(allCausalCards.map(\.id))
            var nextSettled = rewindActive ? settledFallbackIDs.filter { presentCards.contains($0) } : settledFallbackIDs
            nextSettled.subtract(replacementIDs)
            nextSettled.subtract(retiredIDs)
            for card in allCausalCards where !activeCardIDs.contains(card.id) || resolved.contains(card.id) {
                nextSettled.remove(card.id)
            }
            nextSettled.formUnion(settled)
            if nextSettled != settledFallbackIDs {
                settledFallbackIDs = nextSettled
                bumpVersion()
            }
        }

        private func recordProjection(resolved: Set<String>, settled: Set<String>, held: [String]) {
            if let last = lastProjectionSignature, last.resolved == resolved, last.settled == settled,
               last.held == held {
                return
            }
            lastProjectionSignature = (resolved, settled, held)
            bumpVersion()
        }

        /// Resolve explicit anchors first, then weave chronological cards without changing transcript order.
        public func project(_ input: LiveProjectInput) -> U7.LiveProjection {
            if !input.beforeClear {
                applyClearFloorOverride(input.clearFloorOverride)
            }
            syncTranscript(
                input.transcriptItems, beforeClear: input.beforeClear,
                earlierHistoryPending: input.earlierHistoryPending ?? input.hasMore,
                allowsRemoteRewind: input.transcriptAuthoritative
            )
            let anchoredCards = input.cards.filter { U7.nonEmpty($0.afterItemID) != nil }
            let causalActive: Bool
            if input.beforeClear {
                removeUnanchoredFallbacks(input.cards)
                causalActive = explicitCausalHint ?? (state.hubCausal || input.cards.contains(where: \.hasCausalFields) || state.rewind != nil)
            } else {
                causalActive = syncFeed(
                    input.stateCards ?? input.cards, liveCardIDs: input.liveCardIDs
                )
            }
            if !causalActive {
                let cutoff = input.earliest?.key.valueNs ?? 0
                let visibleCards = input.cards.filter {
                    $0.timestamp.key.valueNs >= cutoff && (input.beforeClear || cardSurvivesFeedClearFence($0))
                }
                let projection = U7.projectEntries(U7.ProjectInput(
                    hubCausal: false, transcript: input.entries, cards: visibleCards,
                    clearFloor: input.clearFloorOverride ?? 0
                ))
                return U7.LiveProjection(
                    causalActive: false, order: projection.order, held: [], deferred: [],
                    resolved: [], settled: [], clipped: projection.clipped,
                    effectiveCausalSeq: projection.effectiveCausalSeq
                )
            }
            if input.beforeClear {
                // Pre-clear history view: project its items and anchored cards without clipping against the active
                // default clear floor or branch rewind, and without mutating the active transcript/resolution state.
                let resolvedResult = resolveCards(
                    allCausalCards: anchoredCards, entries: input.entries, clearFloor: 0,
                    priorSettled: settledFallbackIDs, replacementIDs: [], input: input
                )
                let activeIDs = Set(resolvedResult.activeCards.map(\.id))
                persistSettledFallback(
                    allCausalCards: anchoredCards, activeCardIDs: activeIDs,
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                    replacementIDs: [], retiredIDs: [], rewindActive: false
                )
                let projection = U7.projectEntries(U7.ProjectInput(
                    hubCausal: true, transcript: input.entries, cards: resolvedResult.activeCards,
                    clearFloor: 0,
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled
                ))
                recordProjection(
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled, held: projection.held
                )
                return U7.LiveProjection(
                    causalActive: true, order: weave(projection.order, input: input, anchors: resolvedResult.activeCards),
                    held: projection.held, deferred: [],
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                    clipped: projection.clipped, effectiveCausalSeq: projection.effectiveCausalSeq
                )
            }
            let floor = state.clearFloor
            let deferredIDs = Set(state.deferred.keys)
            let activeCausalCards = anchoredCards.filter {
                state.received.contains($0.id) && !deferredIDs.contains($0.id)
                    && cardSurvivesFeedClearFence($0)
            }
            let replacementIDs = Set(state.rewind?.replacementCards.map(\.id) ?? [])
            let resolvedResult = resolveCards(
                allCausalCards: activeCausalCards, entries: input.entries, clearFloor: floor,
                priorSettled: settledFallbackIDs, replacementIDs: replacementIDs, input: input
            )
            let activeIDs = Set(resolvedResult.activeCards.map(\.id))
            persistSettledFallback(
                allCausalCards: anchoredCards, activeCardIDs: activeIDs,
                resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                replacementIDs: replacementIDs, retiredIDs: state.rewind?.retiredCardIDs ?? [],
                rewindActive: state.rewind != nil
            )
            state.resolved = resolvedResult.resolved
            state.settled = resolvedResult.settled
            let projection = U7.projectEntries(U7.ProjectInput(
                hubCausal: true, transcript: input.entries, cards: resolvedResult.activeCards,
                clearFloor: floor,
                resolved: resolvedResult.resolved, settled: resolvedResult.settled
            ))
            var held = Set(projection.held)
            let drawnCardIDs = Set(input.cards.map(\.id))
            held.formUnion(anchoredCards.map(\.id).filter { deferredIDs.contains($0) })
            let heldSorted = held.sorted()
            recordProjection(resolved: resolvedResult.resolved, settled: resolvedResult.settled, held: heldSorted)
            return U7.LiveProjection(
                causalActive: true, order: weave(projection.order, input: input, anchors: resolvedResult.activeCards),
                held: heldSorted, deferred: deferredIDs.filter(drawnCardIDs.contains).sorted(),
                resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                clipped: projection.clipped, effectiveCausalSeq: projection.effectiveCausalSeq
            )
        }
    }
}
