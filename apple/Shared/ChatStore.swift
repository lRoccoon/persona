import Foundation
import Observation
import os
import PersonaWire


@Observable
final class ChatStore {
    let key: SessionKey
    @ObservationIgnored let cacheFolder: URL?
    #if DEBUG
    @ObservationIgnored var initialContinuitySnapshot: NativeContinuitySnapshot?
    @ObservationIgnored var continuityShadowEnabled = true
    #endif
    var items: [Item] = []
    var rows: [ChatRow] = []
    var blocks: [ChatBlock] = []
    /// Every image in the conversation (the viewer pages through them), rebuilt with `blocks`: a view that derived it
    /// from `items` in its body redrew on every item.
    var images: [ImagePayload] = []
    /// Background tasks and their calls (`TaskIndex`), rebuilt with `blocks`.
    var tasks = TaskIndex()
    /// Latest computer tool call in the trailing window, derived in `blocks` pipeline so `ChatView.body` never scans `items`.
    var latestComputerCall: ChatComputerCall?
    /// Fold items and present tool-use IDs, derived incrementally in `blocks` pipeline for workflow-call unfolding.
    var workflowFoldIndex = WorkflowFoldIndex.empty
    /// Newest plan source, derived incrementally in `blocks` pipeline so `ChatView.latestPlan` never scans `items` or mutates scratch.
    var latestPlanSource: ChatPlan.Latest = .transcript(nil)
    /// Resolved newest plan (`latestPlanSource` combined with synced `sessionChecklist`), derived once per change
    /// so `ChatView.body` never re-maps checklist items during streaming or scroll-driven redraws (#48751).
    var latestPlan: ChatPlan?
    @ObservationIgnored var sessionChecklist: SessionChecklist?
    /// Bumped when the items start over (another history, or the latest page replacing what was here): a frozen view
    /// of the old items (`ChatView.Frozen`) means nothing any more.
    var resets = 0
    /// The latest user text prompt's id, updated when `items` changes so view bodies never scan `items` (P4).
    var lastPromptID: String?
    /// The latest indexed user input's entry id (matching `EdgeScrubState.marks`), updated when `items` changes.
    var latestIndexedInputID: String?
    /// True while a history-switch reload is in flight and the previous visible items remain on screen.
    var isReloadingHistory = false
    /// Bumped whenever `blocks` is rebuilt: views key derived data (the chat's lines) on it instead of diffing blocks.
    @ObservationIgnored var version = 0
    @ObservationIgnored lazy var directionClear = DirectionClearAction()
    var clearFloorSeq: Int?
    var clearGeneration = 0
    @ObservationIgnored var retiredClearHistory: String?
    @ObservationIgnored var acceptedClearEpoch: Int?
    var showingEarlierHistory = false
    var earlierBefore: Int?
    var hasMore = false
    var loadedOnce = false
    /// `blocks` (so the chat's lines) are built from items that include the first backlog. `loadedOnce` turns true as
    /// the backlog merges, before its lines are built (`scheduleRebuild` builds off the main actor): what is looked up
    /// in the lines on screen waits for this one. A cold start with the chat cached gave up on the saved reading place
    /// while the lines were still the cache's last two turns (#597).
    var backlogBuilt = false
    var screen: String = ""
    /// Text of the assistant message being generated (headless sessions stream it token by token), or what of an
    /// agent's live message its newest items do not hold yet (`agentStreamed`). Set through `showLive`, which a clear's
    /// fallback watches.
    var liveText: String = ""
    /// Quiet reply indicators observe the start and end of a stream without observing each delta.
    var hasLiveText = false
    /// The stream of `liveText` is over (a clear came) and it only waits for its transcript line: drawn whole at once,
    /// no longer revealed a few characters a frame (`StreamReveal`, #6651).
    var liveDone = false
    /// A clear's fallback is tied to this revision. A new delta invalidates it even if the displayed words stay the same.
    @ObservationIgnored var liveStamp = 0
    /// The newest line when the live text began: its copy is written after it, so lines up to this one are not.
    @ObservationIgnored var liveSince = 0
    /// The live text is an agent's (its last delta came through `agentStreamed`): a chat of it draws it under the
    /// newest items, as the main chat draws the assistant's, matched against the transcript (`LiveText`).
    var liveIsAgents = false
    /// An agent's live message as its last delta brought it (docs/integrations/claude-integration.md "Live replies
    /// (MessageDisplay)"), "" for none: never drawn as it is, only what of it the newest items lack (`liveText`).
    @ObservationIgnored var agentLive = ""
    /// What an agent's live text should be changed while a rebuild was on its way: worked out again when the rebuild
    /// publishes the rows, so words leave the live copy in the same pass their row comes (no gap, no double).
    @ObservationIgnored var agentLiveDue = false
    /// Where the latest page from the end begins (line, block): what is before it came with older pages, which an
    /// agent's live text is never checked against. Nil: all of it (a cached chat, an older hub's batches).
    @ObservationIgnored var newestFrom: (Int, Int)?
    /// The accepted transcript item whose row will replace the live copy when the rebuild publishes it.
    @ObservationIgnored var liveEnds: String?
    var screenStatus: SessionStatus = .unknown
    var screenUpdatedAt: Date?
    var error: String? {
        didSet { if oldValue != error { historyNotFound = false } }
    }
    /// The latest history read answered 404/not_found: its error replaces the first-page loading placeholder.
    var historyNotFound = false
    /// Window metadata published atomically alongside `blocks`, so `ChatView` evaluates feed gating and cutoffs
    /// against the exact transcript generation currently rendered rather than live `items` / `hasMore` mutated ahead
    /// of an asynchronous rebuild.
    nonisolated struct BlocksWindowSnapshot: Equatable, Sendable {
        var history: String?
        var firstSequence: Int?
        var hasItems: Bool = false
        var earliestTimestamp: Date? = nil
        var hasMore: Bool = false
        var loadedOnce: Bool = false
        var anchored: Bool = false
        var partial: Bool = false
    }

    /// True only after an authoritative non-fallback newest tail page or backlog has committed.
    /// Never set by disk cache, degraded fallback snapshots, or single incremental WebSocket pushes.
    var anchored = false
    /// Session-memory expansion of server background folds keyed by `fold.id` (never written to the chat cache).
    var backgroundFoldStates: [String: BackgroundFoldLoadState] = [:]
    /// Session-memory authoritative timeline display metadata keyed by `TimelineEntryMeta.id` (never cached on disk).
    var timelineEntries: [TimelineEntryMeta] = []
    var timelineEntriesVersion = 0
    /// Snapshot of transcript window flags matching the currently published `blocks`.
    var blocksWindow = BlocksWindowSnapshot()
    /// True when the latest committed page was a degraded fallback snapshot (`fallback == true`).
    var partial = false
    /// Optional detail line for the pinned `/items` error banner when distinct from the classified headline.
    var pageError: String?
    /// Classified `/items` load failure shown in the pinned banner while empty or unanchored.
    var pageErrorKind: ItemsLoadErrorKind?
    /// True while an explicit user-triggered `/items` retry is in flight.
    var retryingItems = false
    /// True while a bounded automatic `/items` retry timer is pending.
    var autoRetryPending = false

    /// Whether the pinned `/items` error banner should stay visible above the chat transcript.
    var shouldShowItemsLoadError: Bool {
        pageErrorKind != nil && !historyNotFound && (items.isEmpty || !anchored)
    }

    /// True when an unanchored initial read has settled into an offline/failure or degraded-fallback state with no
    /// automatic retry pending, so available feed cards can render against the fallback or cached window instead of
    /// staying hidden indefinitely.
    var unanchoredFeedSettled: Bool {
        guard !blocksWindow.anchored, !autoRetryPending else { return false }
        return pageErrorKind != nil || historyNotFound || blocksWindow.partial
    }

    func makeBlocksWindow(
        items: [Item],
        hasMore: Bool,
        loadedOnce: Bool,
        anchored: Bool,
        partial: Bool
    ) -> BlocksWindowSnapshot {
        BlocksWindowSnapshot(
            history: history, firstSequence: items.first?.seq,
            hasItems: !items.isEmpty,
            earliestTimestamp: items.lazy.compactMap(\.ts).first(where: \.isMeaningful),
            hasMore: hasMore,
            loadedOnce: loadedOnce,
            anchored: anchored,
            partial: partial
        )
    }

    func recordItemsLoadError(_ failure: ItemsLoadFailure, historyNotFound: Bool = false) {
        error = failure.summary
        self.historyNotFound = historyNotFound
        retryingItems = false
        if historyNotFound {
            pageError = nil
            pageErrorKind = nil
            autoRetryPending = false
        } else {
            pageError = failure.detail
            pageErrorKind = failure.kind
        }
    }

    func clearItemsLoadError() {
        pageError = nil
        pageErrorKind = nil
        error = nil
        historyNotFound = false
        retryingItems = false
        autoRetryPending = false
    }

    func setRetryingItems(_ retrying: Bool) {
        if retryingItems != retrying { retryingItems = retrying }
    }

    func setAutoRetryPending(_ pending: Bool) {
        if autoRetryPending != pending { autoRetryPending = pending }
    }
    var isLoadingOlder = false
    /// True while a large chat opened from its `.tail.json` slice is loading its older cached items off the main actor.
    var loadingCachedHistory = false
    var warmingCachedTail = false
    @ObservationIgnored var tailWarmupTask: Task<PreparedCachePayload?, Never>?
    @ObservationIgnored var fullHistoryLoadTask: Task<Void, Never>?
    /// This client's latest send survives replacement of its pending bubble by transcript echo.
    var sendFeedback: ChatSendFeedback?
    /// Messages sent from this phone that the transcript has not shown yet: drawn at the end right away, and a failed one
    /// before the first message written after it (`ChatLines.placeFailed`).
    var pending: [PendingMessage] = [] {
        didSet {
            rebuildQueuePhotoMarks()
            restoreSendFeedbackIfNeeded()
        }
    }
    /// The Persona queue's own messages, kept to derive their photo marks again when the outbox changes.
    @ObservationIgnored var ownQueue: [String] = []
    /// Local photo counts for the own queue rows, derived once per queue/outbox change rather than in a view body (P4).
    var queuePhotoMarks: [Int] = []

    func updateQueuePhotoMarks(queued: [String]?, own: Int) {
        ownQueue = Array((queued ?? []).prefix(max(0, own)))
        rebuildQueuePhotoMarks()
    }

    func rebuildQueuePhotoMarks() {
        let marks = ownQueue.map { raw in
            pending.first { PendingMessage.same($0.text, raw) }?.images.count ?? 0
        }
        if marks != queuePhotoMarks { queuePhotoMarks = marks }
    }
    /// When this phone wrote the messages it sent whose copies have arrived, by their id (`Item.clientMsgID`, upper
    /// case): a failed message goes by the phone's own times, not by when the computer wrote a copy (a queued message
    /// is written when the agent takes it in, minutes later; its clock may differ) (#6023). This run's only.
    @ObservationIgnored var writtenAt: [String: Date] = [:]
    func forgetWritten(_ id: UUID) { writtenAt[id.uuidString] = nil }
    /// Whether the chat's hub can say what became of a message (`client_ops`), or has not said yet; set by the app.
    @ObservationIgnored var hubKeepsReceipts: (() -> Bool)?

    /// The hub has it: the line with its words was its copy (`PendingMessage.wordsSeen`).
    @discardableResult func settleSeen(_ id: UUID) -> PendingMessage? {
        guard let i = pending.firstIndex(where: { $0.id == id }) else { return nil }
        let p = pending.remove(at: i)
        if let at = p.createdAt { writtenAt[id.uuidString] = at }
        onArrived?()
        onArrivedMessages?([p])
        return p
    }
    /// A line with its words and no `client_msg_id` came in. It took the bubble of a message whose request was still out: how the
    /// send ends says whether that was its copy (`AppModel.echoed`). A failed one keeps its bubble (`AppModel.askAboutFailed`).
    @ObservationIgnored var onEchoed: ((PendingMessage) -> Void)?
    /// A pending message's real copy arrived and its bubble went (the app saves its outbox).
    @ObservationIgnored var onArrived: (() -> Void)?
    /// Pending messages removed because their transcript copy arrived (for outbox receipt reconciliation, and the app's
    /// record of its own sends, which a withdrawn message is put back from: `AppModel.ownSends`).
    @ObservationIgnored var onArrivedMessages: (([PendingMessage]) -> Void)?
    /// Client message IDs observed on newly added transcript items (even on a successor session after engine switch).
    @ObservationIgnored var onEchoClientMsgIDs: (([String]) -> Void)?
    /// Client message IDs of messages Claude Code took back unanswered (`Item.withdrawn`, #24231), from items that came
    /// in withdrawn or turned withdrawn in this batch. A page read again brings them again: the receiver keeps what it
    /// already handled.
    @ObservationIgnored var onWithdrawn: (([String]) -> Void)?
    /// A queued message taken back out of the agent (Take Back to Edit, Delete) never reaches the transcript. Its sent bubble, hidden
    /// while the queue strip showed it, came back at the end of the chat as if it had gone out again, and stayed while
    /// the agent worked. Drops that bubble: the oldest sent one with those words. Returns whether one went.
    @discardableResult func pulledBack(_ text: String) -> Bool {
        guard let i = pending.firstIndex(where: { $0.state == .sent && PendingMessage.same(text, $0.text) }) else { return false }
        pending.remove(at: i)
        return true
    }
    /// Sent messages whose transcript copy has arrived (gone from `pending`) while the rows with that copy are still
    /// being built: still drawn as they were until those rows are in, the same pass. Dropped at once, the message was
    /// off the screen for a pass, the first one of a new conversation with it (#1911).
    var arriving: [PendingMessage] = []

    /// Membership and the rebuild that first sees each new or replaced item. A warm pass can
    /// skip unchanged rows using just their IDs, without reading or hashing message bodies.
    @ObservationIgnored var itemRevisions: [String: Int] = [:]

    func reindexItems() {
        var next: [String: Int] = [:]
        for item in items { next[item.id] = itemRevisions[item.id] ?? rebuildRevision }
        itemRevisions = next
    }

    func itemsToPrewarm(after revision: Int) -> [Item] {
        items.filter { !$0.isWithdrawn && itemRevisions[$0.id, default: 0] > revision }
    }

    /// The version of the transcript the items come from (`ItemSpan.history`). Another one means the file was replaced
    /// and its seqs started over: everything here is stale.
    @ObservationIgnored var history: String?
    /// Target history token while a non-destructive history-switch reload (`GET /items`) is in flight.
    @ObservationIgnored var reloadingHistory: String?
    /// Next expected `from_seq` of a multi-frame `from_seq == 0` replay observed while `reloadingHistory` is in flight.
    @ObservationIgnored var reloadingPrefixNextFrom: Int?
    /// Active multi-frame `from_seq == 0` replay cursor (`through`: already covered seq, `nextFrom`: expected next chunk).
    @ObservationIgnored var prefixReplay: (through: Int, nextFrom: Int)?
    /// Everything from the first item through this seq is here, without holes (lines without items count). Catch-ups
    /// ask for what comes after it; 0 = no baseline yet (nothing loaded from the end of the transcript).
    @ObservationIgnored var covered = 0
    /// Stable persisted watermark when a live synthetic projection inflated `covered` (`to_seq`) past durable history.
    /// Always strictly less than `covered` when present; nil means `covered` itself is committed.
    @ObservationIgnored var committedToSeq: Int?
    /// End of the last capped page of an incremental re-read that started at or below `committedToSeq`: the next
    /// page continuing from it still re-reads the uncommitted tail.
    @ObservationIgnored var rereadThrough: Int?
    /// True while `items` contains rows from a degraded `fallback` response that the next authoritative latest page
    /// must replace whole rather than merging by id.
    @ObservationIgnored var hasFallbackItems = false
    /// Cursor safe for incremental catch-up (`after_seq`) and reconnect (`since_seq`): anchored at `committedToSeq`
    /// while a live synthetic projection exceeds durable history.
    var stableCovered: Int { committedToSeq.map { min($0, covered) } ?? covered }
    /// When the last batch of items came (a push, a page, a pull), empty ones included, or streamed words
    /// (`heardStream`): a subscription that stays quiet while its session moves on has stopped
    /// (`AgentSyncPacing.catchUpAt`). Nil before any.
    @ObservationIgnored var arrivedAt: Date?
    /// Folds opened here (`unfold`), as far as each reached. A page with one of them again (the latest page can come
    /// twice as a chat opens) leaves its work open: folded again, its row had already fetched it and stayed on
    /// "Loading N steps…" (#6038). Starting over forgets them. By the fold's id, the fold as the page brought it.
    @ObservationIgnored var opened: [String: Item] = [:]
    /// Detached historical branches returned by `GET /items` (`tail_branches`, #18238) after pure rewinds.
    var tailBranches: [BranchSummary] = []
    /// Known `branch_group` metadata by item ID (#18238). Kept beside `items` so live WebSocket item pushes that
    /// bypass the assistant branch overlay never wipe `‹ 2/2 ›` pills while `items` stays identical to `PersonaCore`.
    var branchGroupsByItemID: [String: BranchGroup] = [:]
    /// Incremented whenever authoritative branch overlay metadata updates (`branchGroupsByItemID` / `tailBranches`).
    var branchOverlayVersion: Int = 0

    /// Transcript items with any preserved `branch_group` overlay re-attached for rendering and branch projection.
    var itemsWithBranchGroups: [Item] {
        guard !branchGroupsByItemID.isEmpty else { return items }
        return items.map { item in
            guard item.branchGroup == nil, let preserved = branchGroupsByItemID[item.id] else { return item }
            var copy = item
            copy.branchGroup = preserved
            return copy
        }
    }

    /// Applies authoritative branch overlay metadata from a full `GET /items` page without resetting the list.
    func applyBranchOverlay(items pageItems: [Item], tailBranches: [BranchSummary]?) {
        var changed = false
        for item in pageItems {
            if let group = item.branchGroup {
                if branchGroupsByItemID[item.id] != group {
                    branchGroupsByItemID[item.id] = group
                    changed = true
                }
            } else if branchGroupsByItemID[item.id] != nil {
                branchGroupsByItemID.removeValue(forKey: item.id)
                changed = true
            }
        }
        let nextTail = tailBranches ?? []
        if self.tailBranches != nextTail {
            self.tailBranches = nextTail
            changed = true
        }
        if changed { branchOverlayVersion &+= 1 }
    }

    /// Updates `tailBranches` from an incremental `/items` or WebSocket batch.
    func applyTailBranches(_ branches: [BranchSummary]?, authoritative: Bool) {
        guard let branches else {
            if authoritative && !tailBranches.isEmpty {
                tailBranches = []
                branchOverlayVersion &+= 1
            }
            return
        }
        if tailBranches != branches {
            tailBranches = branches
            branchOverlayVersion &+= 1
        }
    }


    init(key: SessionKey, cacheFolder: URL? = nil) {
        self.key = key
        self.cacheFolder = cacheFolder
        // Paint immediately from O(1) in-memory caches (prewarm LRU or pending write queue) with zero main-actor
        // filesystem I/O (docs/apple/performance.md P1 / P10). Cold disk caches warm asynchronously off `@MainActor`
        // (fast `.tail.json` slice first, then full `.json` reconciliation).
        if let prewarmed = ChatPrewarmCache.shared.take(key, in: cacheFolder) {
            applyPrewarmed(prewarmed)
        } else {
            switch ChatCache.loadQueued(key, in: cacheFolder) {
            case .hit(let items, let hasMore, let history, let covered, let clearFloorSeq):
                applyCachedPayload((items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq))
            case .removed:
                break
            case .miss:
                startAsyncDiskWarmup()
            }
        }
    }

    var lastSeq: Int { items.last?.seq ?? 0 }

    /// Streamed words came for the chat: its subscription is alive while a long reply is written, though no batch
    /// comes until it ends.
    func heardStream() { arrivedAt = .now }
    /// The time of the newest line that has one (nil: none has); a folded run counts as its last step.
    var newestLineAt: Date? { items.last(where: { $0.ts != nil }).flatMap { $0.fold?.until ?? $0.ts } }

    /// What a batch left to do: nothing, fetch what comes after `covered` (a hole, or a catch-up the hub capped), or
    /// start over from the latest page (the transcript was replaced under a continuing batch).
    enum Gap: Equatable { case none, fill, reload }

    /// Takes a batch of items with its place in the transcript. Batches that continue from a seq must start inside
    /// what is here (`span.from <= covered`) — one that does not reveals a hole, which `fill` fetches; its items are
    /// kept meanwhile. A page counted back from the end that does not reach what is here replaces it (an old disk
    /// cache, several exchanges behind). Without a span (an older hub) batches are trusted, as before.
    @discardableResult
    func apply(_ new: [Item], span: ItemSpan, backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
               fallback: Bool = false, authoritativeTail: Bool? = nil, batchMore: Bool = false) -> Gap {
        let kind: NativeContinuityInput.Kind = (authoritativeTail ?? (backlog && span.from == nil)) ? .latest : .pushed
        return apply(.batch(kind, items: new, span: span,
                            backlog: backlog, hasMore: hasMore, moreAfter: moreAfter,
                            fallback: fallback, batchMore: batchMore)) ?? .none
    }

    /// Clears an in-flight history-switch reload marker when the replacement HTTP read could not complete.
    func clearPendingReload() {
        reloadingHistory = nil
        reloadingPrefixNextFrom = nil
        if isReloadingHistory { isReloadingHistory = false }
    }

    func syncPromptMarkers() {
        // A withdrawn message is not drawn (`buildRows`): neither marker stands on it.
        let promptID = items.last { $0.role == "user" && $0.kind == .text && !$0.isWithdrawn }?.id
        if lastPromptID != promptID { lastPromptID = promptID }
        let indexedID = items.last { item in
            item.isUserInput &&
            !item.isWithdrawn &&
            Injected.of(item) == nil &&
            item.from == nil &&
            MessageSource.of(item) == nil &&
            !(item.text ?? "").hasPrefix("/loop")
        }?.entry
        if latestIndexedInputID != indexedID { latestIndexedInputID = indexedID }
    }

    /// True when a history-change `from_seq == 0` push looks like a partial or multi-frame replay of a long
    /// transcript rather than a tiny self-contained rewrite (e.g. `new_history_from_zero_is_self_contained`).
    func shouldReloadHistoryFromZero(new: [Item], backlog: Bool, hasMore: Bool?, moreAfter: Bool) -> Bool {
        guard !items.isEmpty else { return false }
        if backlog || hasMore == true || moreAfter { return true }
        if self.hasMore, (items.first?.seq ?? 0) > 1 { return true }
        return !self.hasMore && (items.count > 20 || new.count > 20)
    }

    /// True when a history-change `from_seq > 0` push is a lightweight tip-reset (`items: []`, as emitted by
    /// `#18351`, `#20864`, and `logicalRebind`) rather than a destructive continuation carrying new-history items.
    func isLightweightTipReset(new: [Item], span: ItemSpan) -> Bool {
        new.isEmpty && (span.from ?? 0) > 0
    }

    func acceptsClearReceipt(epoch: Int) -> Bool {
        guard epoch > (acceptedClearEpoch ?? 0) else { return false }
        acceptedClearEpoch = epoch
        return true
    }

    nonisolated static func restoreReadingLine(history: String?, savedHistory: String?, line: String?) -> String? {
        guard let history, history == savedHistory else { return nil }
        return line
    }

    /// Drop responses from the previous generation even if their async read began before the clear committed.
    func acceptsClearBoundary(_ span: ItemSpan) -> Bool {
        guard let clearFloorSeq else { return true }
        guard let floor = span.clearFloorSeq, let incoming = span.history else { return false }
        return floor >= clearFloorSeq && incoming != retiredClearHistory
    }

    func adoptableClearChange(_ span: ItemSpan) -> Bool {
        guard let floor = span.clearFloorSeq, floor >= 0, let incoming = span.history, !incoming.isEmpty else { return false }
        return acceptsClearBoundary(span) && (clearFloorSeq != floor || history != incoming)
    }

    @discardableResult
    func adoptClearBoundary(_ span: ItemSpan) -> Bool {
        guard adoptableClearChange(span), let floor = span.clearFloorSeq, let incoming = span.history else { return false }
        if history != incoming { retiredClearHistory = history }
        reset()
        clearFloorSeq = floor
        history = incoming
        covered = floor
        clearGeneration += 1
        awaitsCacheBaseline = false
        showingEarlierHistory = false
        earlierBefore = nil
        // Old rows and streaming text must leave in this pass, ahead of the asynchronous rebuild.
        rows = []
        blocks = []
        blocksWindow = BlocksWindowSnapshot()
        images = []
        tasks = TaskIndex()
        applyDerived(.empty)
        dropLive()
        sendFeedback = nil
        cacheSaver.cancel()
        if keepsCache {
            ChatCache.queueSave(key, items: [], hasMore: false, history: incoming, covered: floor,
                                clearFloorSeq: floor, in: cacheFolder)
        }
        return true
    }

    /// A direction can have earlier cards even when there are no earlier transcript lines.
    func revealEarlierHistoryWithoutItems() {
        showingEarlierHistory = true
    }

    /// Older pages have a separate cursor. Neither the subscription nor the default cache resumes from this window.
    func appendEarlierHistory(_ page: APIClient.ItemsResponse, requestedBefore: Int) {
        guard let floor = clearFloorSeq, page.clearFloorSeq == floor, page.history == history else { return }
        showingEarlierHistory = true
        let next = page.fromSeq.map { $0 + 1 } ?? page.items.first?.seq
        earlierBefore = page.hasMore ? next.flatMap { $0 < requestedBefore ? $0 : nil } : nil
        mergeNative(page.items.filter { $0.seq <= floor })
    }

    func hideEarlierHistory() {
        guard showingEarlierHistory, let floor = clearFloorSeq else { return }
        showingEarlierHistory = false
        earlierBefore = nil
        let removed = Set(items.lazy.filter { $0.seq <= floor }.map(\.id))
        items.removeAll { $0.seq <= floor }
        for id in removed {
            itemRevisions[id] = nil
            branchGroupsByItemID[id] = nil
        }
        opened = opened.filter { $0.value.seq > floor }
        invalidateSettled()
        syncPromptMarkers()
        scheduleRebuild()
    }

    func updateCommitted(_ committed: Int?, authoritativeTail: Bool, replacedThrough: Int? = nil) {
        if let committed {
            let effective: Int
            if authoritativeTail {
                effective = committed
            } else if let existing = committedToSeq {
                // While an uncommitted tail is active, non-authoritative batches cannot advance the local watermark
                // past what this batch actually re-read and replaced, or unreplaced projections would be persisted
                // and skipped by later catch-up requests.
                effective = min(committed, max(existing, replacedThrough ?? existing))
            } else {
                effective = committed
            }
            committedToSeq = (effective >= 0 && effective < covered) ? effective : nil
        } else if authoritativeTail {
            committedToSeq = nil
        } else if let existing = committedToSeq, existing >= covered {
            committedToSeq = nil
        }
        if committedToSeq == nil { rereadThrough = nil }
    }

    nonisolated struct PriorUserSlot: Hashable, Sendable {
        let seq: Int
        let part: Int
    }

    static func matchesPriorUserText(_ priorText: String, _ item: Item) -> Bool {
        if item.fullSize != nil {
            let start = PendingMessage.normalize(item.cutText)
            let prior = PendingMessage.normalize(priorText)
            if start.count >= 8 && prior.hasPrefix(start) { return true }
        }
        return PendingMessage.same(priorText, item.text ?? "")
    }

    /// The visible folds crossing the committed watermark that a read of `(from, to]` cannot cover, when every one of
    /// them can stay: a background placeholder whose rounds the read only brings again in raw form (pushes send them
    /// raw, a `fold_background=1` page compresses them). Nil when one cannot, and the page is needed again. Reading it
    /// again for a placeholder that still stood brought it back for the next push to cross, replacing the whole chat
    /// each time (#38608).
    func standingFolds(from: Int, to: Int, committedFloor: Int, incoming: [Item]) -> [Item]? {
        let crossing = items.filter { item in
            guard item.fold != nil else { return false }
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            return itemStart <= from && itemEnd > committedFloor
        }
        let stand = crossing.allSatisfy { fold in
            guard let range = fold.fold, range.isBackground, range.supervisionUser != true,
                  fold.supervisionUser != true else { return false }
            let inside = incoming.filter { fold.folds($0) }
            // Nothing of a range the read went through: what the placeholder stood for is gone.
            if inside.isEmpty { return from >= min(range.throughSeq, to) }
            return inside.count <= range.items && !inside.contains {
                $0.kind == .fold || $0.supervisionUser == true || ($0.isUserInput && !ChatBlock.isAutomatedInput($0))
            }
        }
        return stand ? crossing : nil
    }

    struct DroppedUncommitted {
        var itemsByID: [String: Item] = [:]
        var openedFolds: [Item] = []
    }

    @discardableResult
    func dropUncommittedTail(above committedFloor: Int, through upperInclusive: Int?,
                                     keeping: [Item] = []) -> DroppedUncommitted {
        var removed: [String: Item] = [:]
        for item in items where !keeping.contains(where: { $0.id == item.id }) {
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            if itemEnd > committedFloor && (upperInclusive.map { itemStart <= $0 } ?? true) {
                removed[item.id] = item
            }
        }
        var removedOpened: [Item] = []
        opened = opened.filter { _, fold in
            let foldStart = min(fold.seq, fold.foldStartSeq)
            let foldEnd = max(fold.seq, fold.fold?.throughSeq ?? fold.seq)
            let remove = foldEnd > committedFloor && (upperInclusive.map { foldStart <= $0 } ?? true)
            if remove { removedOpened.append(fold) }
            return !remove
        }
        guard !removed.isEmpty else { return DroppedUncommitted(itemsByID: [:], openedFolds: removedOpened) }
        if loadingCachedHistory { droppedDuringCachedLoad.formUnion(removed.keys) }
        items.removeAll { removed[$0.id] != nil }
        for id in removed.keys {
            itemRevisions[id] = nil
            branchGroupsByItemID[id] = nil
            backgroundFoldStates[id] = nil
        }
        invalidateSettled()
        return DroppedUncommitted(itemsByID: removed, openedFolds: removedOpened)
    }

    /// The native implementation behind the shared adapter. Its result is the only production result.
    func applyNative(_ new: [Item], span: ItemSpan, backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
                     fallback: Bool = false, authoritativeTail: Bool = false, batchMore: Bool = false) -> Gap {
        guard acceptsClearBoundary(span) else { return .none }
        if warmingCachedTail, items.isEmpty, (span.from == 0 || span.from == nil) { cancelCachedFullHistoryLoad() }
        adoptClearBoundary(span)
        let new = new.publicRefusals()
        if let floor = span.clearFloorSeq, let to = span.to, to == floor,
           covered > to, new.isEmpty { return .none }
        arrivedAt = .now
        if fallback { cacheSaver.cancel() }
        let before = (history, covered, committedToSeq, self.hasMore, awaitsCacheBaseline)
        defer {
            if !fallback, before != (history, covered, committedToSeq, self.hasMore, awaitsCacheBaseline) { scheduleSave() }
            newestArrived()
        }
        if let pending = reloadingHistory {
            if let h = span.history, h != pending {
                // Another history change arrived before the reload finished; re-target below.
                clearPendingReload()
            } else if span.history == pending, span.from == nil, !moreAfter, hasMore != nil || backlog {
                let nextFrom = reloadingPrefixNextFrom
                clearPendingReload()
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
                if backlog && !fallback { loadedOnce = true }
                let replayThrough = stableCovered
                if self.hasMore, let nextFrom, nextFrom < replayThrough {
                    prefixReplay = (through: replayThrough, nextFrom: nextFrom)
                }
                return .none
            } else {
                // Keep the previous visible page intact while GET /items is in flight, track contiguous
                // prefix replay progress, and ignore early or untagged replay chunks.
                if span.history == pending, let from = span.from, let to = span.to, to > from {
                    if from == 0 || from == reloadingPrefixNextFrom {
                        reloadingPrefixNextFrom = to
                    }
                }
                return .none
            }
        }
        if let h = span.history, let mine = history, h != mine {
            let reloadFromZero = span.from == 0 && shouldReloadHistoryFromZero(new: new, backlog: backlog, hasMore: hasMore, moreAfter: moreAfter || batchMore)
            if reloadFromZero || isLightweightTipReset(new: new, span: span) {
                flushCache()
                awaitsCacheBaseline = true
                cacheSaver.cancel()
                reloadingHistory = h
                reloadingPrefixNextFrom = reloadFromZero ? span.to : nil
                if !isReloadingHistory { isReloadingHistory = true }
                return .reload
            }
            let needsReload = (span.from ?? 0) > 0
            if needsReload { flushCache() } // submit any valid old snapshot before clearing the store
            reset()
            history = h
            awaitsCacheBaseline = needsReload || fallback
            if awaitsCacheBaseline { cacheSaver.cancel() }
            if needsReload { return .reload }
        }
        if let floor = span.clearFloorSeq, !loadedOnce, !backlog,
           span.from == floor, span.to == floor, new.isEmpty {
            if !fallback {
                anchored = true
                partial = false
                clearItemsLoadError()
                loadedOnce = true
            }
            scheduleRebuild()
        }
        if !fallback, span.from == 0 || (span.from == nil && (backlog || span.to != nil)) { awaitsCacheBaseline = false }
        if let h = span.history { history = h }
        let endOfStream = !moreAfter && !batchMore
        guard let to = span.to else {
            if span.from == nil, authoritativeTail, !fallback, endOfStream, hasFallbackItems || (partial && !anchored) {
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: false)
                if backlog { loadedOnce = true }
                return .none
            }
            mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: backlog)
            // Never jump covered from 0 on an unanchored incremental push or degraded fallback page.
            if !fallback && (anchored || backlog || covered > 0) {
                covered = max(covered, lastSeq)
            }
            if !fallback {
                updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail)
            }
            return moreAfter ? .reload : .none
        }
        if let from = span.from, !(backlog && hasMore != nil && span.clearFloorSeq != nil) {
            func shouldReloadShrunkReplay(fromActivePrefixReplay: Bool) -> Bool {
                guard !fallback, endOfStream, let prevCommitted = committedToSeq, to < covered else { return false }
                return from <= prevCommitted || rereadThrough == from || fromActivePrefixReplay
            }
            var incoming = new
            var trimmedPrefixReplay = false
            var effectiveFrom = from
            if let firstSeq = items.first?.seq {
                let rawMin = new.map(\.seq).min()
                let rawMax = new.map(\.seq).max()
                let throughBase = stableCovered
                if !backlog, from == 0 {
                    if let rawMin, rawMin < firstSeq, throughBase > 0 {
                        prefixReplay = (through: throughBase, nextFrom: 0)
                    } else {
                        prefixReplay = nil
                    }
                }
                if let active = prefixReplay, from == active.nextFrom {
                    let cutoff = min(active.through, stableCovered)
                    let tail = new.filter { $0.seq > cutoff }
                    if to > from, to < cutoff {
                        prefixReplay = (through: cutoff, nextFrom: to)
                    } else {
                        prefixReplay = nil
                    }
                    if tail.isEmpty, to <= cutoff {
                        if shouldReloadShrunkReplay(fromActivePrefixReplay: true) { return .reload }
                        return moreAfter && to >= stableCovered ? .fill : .none
                    }
                    incoming = tail
                    trimmedPrefixReplay = true
                    effectiveFrom = max(from, cutoff)
                } else if self.hasMore {
                    let frameEnd = rawMax ?? to
                    // While older history is unloaded (hasMore == true), ignore gapped early replay chunks
                    // that end strictly before the loaded window so they cannot create holes or drag timestamps back.
                    if frameEnd < firstSeq {
                        if shouldReloadShrunkReplay(fromActivePrefixReplay: false) { return .reload }
                        if throughBase > 0, to < throughBase {
                            prefixReplay = (through: throughBase, nextFrom: to)
                        }
                        return .none
                    }
                    if let rawMin, rawMin < firstSeq {
                        let cutoff = from < firstSeq && throughBase > 0 ? throughBase : (firstSeq - 1)
                        let tail = new.filter { $0.seq > cutoff }
                        if throughBase > 0, to < throughBase {
                            prefixReplay = (through: throughBase, nextFrom: to)
                        }
                        if tail.isEmpty, to <= cutoff {
                            if shouldReloadShrunkReplay(fromActivePrefixReplay: false) { return .reload }
                            return moreAfter && to >= stableCovered ? .fill : .none
                        }
                        incoming = tail
                        trimmedPrefixReplay = true
                        effectiveFrom = max(from, cutoff)
                    }
                }
            }
            // An incremental read anchored at or before an uncommitted synthetic watermark (or continuing such a
            // capped or multi-frame re-read page by page) whose complete answer ends below the inflated `covered`
            // means the live tail shrank on persistence: reload cleanly to drop obsolete synthetic steps and refresh
            // `committedToSeq`.
            if !fallback, let prevCommitted = committedToSeq,
               (from <= prevCommitted || rereadThrough == from),
               endOfStream, to < covered {
                return .reload
            }
            // A read that starts at or below the uncommitted watermark (or continues such a read page by page) is the
            // complete answer for `(from, to]`. Synthetic items in that range that it no longer carries were replaced
            // on persistence, often by the same line under a new id: drop them before merging by id, or the old
            // projection stays beside the persisted copy.
            let inRereadWindow = !fallback && committedToSeq.map { from <= $0 || rereadThrough == from } == true
            let reread: Int? = (inRereadWindow && (!incoming.isEmpty || (trimmedPrefixReplay && !new.isEmpty)))
                ? committedToSeq
                : nil
            var standing: [Item] = []
            if let prevCommitted = reread {
                guard let folds = standingFolds(from: effectiveFrom, to: to, committedFloor: prevCommitted,
                                                incoming: incoming) else { return .reload }
                standing = folds
                incoming.removeAll { item in standing.contains { $0.folds(item) } }
            }
            let dropped = reread.map { dropUncommittedTail(above: max($0, from), through: to, keeping: standing) }
                ?? DroppedUncommitted()
            // A continuation from line 0 with endOfStream covers the entire transcript; any mid-stream push (`from > 0`)
            // while unanchored is strictly incremental and must neither clear `pageError` nor jump `covered`.
            let authoritativeSpan = !fallback && (
                trimmedPrefixReplay
                    ? (backlog && endOfStream)
                    : ((backlog && endOfStream && (from == 0 || covered > 0)) || (from == 0 && endOfStream && covered == 0))
            )
            mergeNative(incoming, backlog: backlog, hasMore: hasMore, fallback: fallback,
                        authoritative: authoritativeSpan, replacedByID: dropped.itemsByID,
                        replacedOpenedFolds: dropped.openedFolds)
            // No baseline yet: the backlog from the end sets one. A batch from line 0 (a new session watched from its
            // first line) is its own baseline: without it, holes after it went unnoticed. If the backlog already came
            // and set none (the transcript did not exist yet) and the first lines' push was lost, only the latest
            // page tells where we are.
            if covered == 0 && from > 0 { return loadedOnce ? .reload : .none }
            guard from <= covered else { return .fill }
            if !fallback {
                covered = max(covered, to)
                if reread != nil || inRereadWindow {
                    rereadThrough = (moreAfter || batchMore) ? to : nil
                }
                // A complete re-read reaching the tip settles the watermark: what it says about `committed_to_seq`
                // (including saying nothing, which means the tail is persisted) replaces the old one. Intermediate
                // `batch_more` frames may split multi-block lines across adjacent frames, so never advance the safe
                // watermark past the pre-batch frontier until `!batchMore` arrives.
                let settles = reread != nil && endOfStream && to >= covered
                updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail || settles,
                                replacedThrough: (reread != nil && !batchMore) ? to : nil)
            }
            return moreAfter ? .fill : .none
        }
        // A page from the end.
        if let first = new.first { newestFrom = (first.seq, first.part) }
        if (covered > 0 && new.first.map({ $0.seq > covered + 1 }) == true)
            || (authoritativeTail && !fallback && (hasFallbackItems || (partial && !anchored))) {
            replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
            if backlog && !fallback { loadedOnce = true }
            return .none
        }
        // If an authoritative latest page arrives after an uncommitted synthetic projection, drop the obsolete
        // synthetic tail above the prior committed watermark before merging (or replace when the page no longer
        // overlaps the committed prefix or cannot cover an existing cross-watermark visible fold).
        if authoritativeTail, !fallback, let prevCommitted = committedToSeq {
            let standing = new.first.map {
                standingFolds(from: $0.seq - 1, to: to, committedFloor: prevCommitted, incoming: new)
            } ?? []
            let disjoint = to < prevCommitted
                || (new.first.map { $0.seq > prevCommitted + 1 } ?? false)
                || standing == nil
            if disjoint {
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
                if backlog && !fallback { loadedOnce = true }
                return .none
            }
            let shrank = to < covered
            let dropped = (!new.isEmpty || to <= prevCommitted)
                ? dropUncommittedTail(above: prevCommitted, through: shrank ? nil : to, keeping: standing ?? [])
                : DroppedUncommitted()
            let unfolded = new.filter { item in !(standing ?? []).contains { $0.folds(item) } }
            mergeNative(unfolded, backlog: backlog, hasMore: hasMore, fallback: fallback,
                        authoritative: true, replacedByID: dropped.itemsByID,
                        replacedOpenedFolds: dropped.openedFolds)
            covered = shrank ? to : max(covered, to)
            updateCommitted(span.committedToSeq, authoritativeTail: true)
            return .none
        }
        mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: true)
        if !fallback {
            covered = max(covered, to)
            updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail)
        }
        return .none
    }

    func reset() {
        cancelCachedFullHistoryLoad()
        hasAuthoritativeStart = false
        clearPendingReload()
        prefixReplay = nil
        resets += 1
        invalidateSettled()
        items = []
        itemRevisions = [:]
        opened = [:]
        branchGroupsByItemID = [:]
        tailBranches = []
        newestFrom = nil
        liveSince = 0 // the new file's seqs started over
        covered = 0
        committedToSeq = nil
        rereadThrough = nil
        hasFallbackItems = false
        hasMore = false
        loadedOnce = false
        backlogBuilt = false
        anchored = false
        blocksWindow = BlocksWindowSnapshot()
        partial = false
        historyNotFound = false
        backgroundFoldStates = [:]
        if !timelineEntries.isEmpty {
            timelineEntries = []
            timelineEntriesVersion &+= 1
        }
        syncPromptMarkers()
        scheduleRebuild()
    }

    func merge(_ new: [Item], backlog: Bool = false, hasMore: Bool? = nil, fallback: Bool = false, authoritative: Bool? = nil) {
        // Legacy merges keep the native reducer and the shadow's previous snapshot in lockstep. Production adapter
        // inputs arrive through applyNative; this path only prevents direct native callers from creating a stale base.
        #if DEBUG
        updateContinuitySnapshotForNativeMutation()
        #endif
        mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: authoritative)
        #if DEBUG
        updateContinuitySnapshotForNativeMutation()
        #endif
    }

    func mergeNative(_ new: [Item], backlog: Bool = false, hasMore: Bool? = nil, fallback: Bool = false,
                             authoritative: Bool? = nil, publishUnchangedWindow: Bool = true,
                             replacedByID: [String: Item] = [:], replacedOpenedFolds: [Item] = []) {
        let new = new.publicRefusals()
        let commitsAuthoritative = !fallback && (authoritative ?? backlog)
        if commitsAuthoritative {
            anchored = true
            partial = false
            clearItemsLoadError()
        } else if fallback {
            partial = true
            if !new.isEmpty { hasFallbackItems = true }
            cacheSaver.cancel()
        } else if anchored, !new.isEmpty {
            // An incremental push on an already-anchored session clears any transient inline error; while unanchored,
            // a single incremental push must never clear `pageError` or mark the session anchored.
            error = nil
            historyNotFound = false
        }
        // A replayed disk cache can hold an id twice. Keep the newest copy before indexing, but only after collecting
        // promotion evidence; the index has unique keys, so a count mismatch finds this without scanning every ordinary merge.
        func newestCopies(_ list: [Item]) -> [Item] {
            guard list.count > 1 else { return list }
            var seen = Set<String>()
            return Array(list.reversed().filter { seen.insert($0.id).inserted }.reversed())
        }
        let deduplicated = items.count != itemRevisions.count
        // Promotion is monotone, including when deduplication or overlapping real work takes a promoted fold's place.
        // Retain it on the replacement items before either kind of overlap removes evidence. Opened folds count too: a repeated
        // folded page can bring authoritative promotion while the UI keeps that work expanded.
        let evidence = (items + Array(opened.values) + Array(replacedByID.values) + replacedOpenedFolds + new)
            .filter { $0.supervisionUser == true || $0.fold?.supervisionUser == true }
        let promotedIDs = Set(evidence.filter { $0.supervisionUser == true }.map(\.id))
        let promotedFolds = evidence.filter { $0.fold != nil }
        let promotedWork = evidence.filter(\.isWork)
        func retainingPromotion(_ list: [Item]) -> [Item] {
            guard !evidence.isEmpty else { return list }
            return list.map { it in
                guard promotedIDs.contains(it.id) ||
                    (it.isWork && promotedFolds.contains { $0.folds(it) }) ||
                    (it.fold != nil && promotedWork.contains { it.folds($0) }) else { return it }
                var it = it
                it.supervisionUser = true
                if it.fold != nil { it.fold?.supervisionUser = true }
                return it
            }
        }
        if deduplicated {
            items = newestCopies(items)
            reindexItems()
        }
        let retained = retainingPromotion(items)
        var changed = !replacedByID.isEmpty || deduplicated || retained != items
        if changed { items = retained; invalidateSettled() }
        var promoted = newestCopies(retainingPromotion(new))
        let incomingFolds = promoted.filter { $0.fold != nil && $0.fold?.isBackground != true }
        if !incomingFolds.isEmpty {
            let folds = items.filter { $0.fold != nil && $0.fold?.isBackground != true } + incomingFolds
            let plans = folds.filter { $0.fold?.planSnapshot != nil }
            if !plans.isEmpty {
                func merged(_ item: Item) -> Item? {
                    guard let fold = item.fold else { return item }
                    if plans.contains(where: { Self.earlierFold(item, overlaps: $0) }) { return nil }
                    let matching = plans.filter { $0.fold?.throughID == fold.throughID }
                        .min { $0.foldStartSeq < $1.foldStartSeq }
                    guard let snapshot = fold.planSnapshot ?? matching?.fold?.planSnapshot else { return item }
                    var retained = fold
                    retained.planSnapshot = snapshot
                    let starts = folds.lazy.filter { Self.earlierFold($0, overlaps: item) }.map(\.foldStartSeq)
                    let first = min(starts.min() ?? item.foldStartSeq, matching?.foldStartSeq ?? item.foldStartSeq, item.foldStartSeq)
                    retained.retainedFromSeq = first < item.seq ? first : nil
                    var merged = item
                    merged.fold = retained
                    return merged
                }
                let existing = items.compactMap(merged)
                if existing != items {
                    items = existing
                    reindexItems()
                    invalidateSettled()
                    changed = true
                }
                promoted = promoted.compactMap(merged)
            }
        }
        let batchWork = promoted.filter { $0.isWork && $0.kind != .fold }
        // A partial overlap cannot replace the last plan in a fold. Keep the fold (and its open action) until its
        // complete work arrives. A complete range fetched by unfoldNative removes the fold before merging it.
        let retainedPlanFolds = partialPlanFolds(in: items, incoming: promoted, overlappedBy: batchWork)
        let fresh = promoted.filter { it in
            guard !stillOpen(it) else { return false }
            if it.kind == .fold {
                if it.fold?.isBackground == true { return true }
                return retainedPlanFolds.contains(where: { $0.id == it.id }) || !batchWork.contains { it.folds($0) }
            }
            return !it.isWork || !retainedPlanFolds.contains { $0.folds(it) }
        }
        if dropFolded(by: fresh) { changed = true }
        if dropOverlappingFolds(by: fresh) { changed = true }
        // Pages can repeat an id with new metadata or a completed receipt. The new copy wins, but never erases the
        // evidence above. Append-only pushes keep the fast path without building an index.
        let indices = fresh.contains { itemRevisions[$0.id] != nil } ? Dictionary(uniqueKeysWithValues: items.enumerated().map { ($0.element.id, $0.offset) }) : [:]
        var inOrder = !deduplicated // Keeping the last cached copies can move an older line behind a newer one.
        var added: [Item] = []
        var withdrawn: [String] = [] // client ids of messages withdrawn in this batch (#24231)
        for it in Self.withImageRefs(fresh, key) {
            if let group = it.branchGroup, branchGroupsByItemID[it.id] != group {
                branchGroupsByItemID[it.id] = group
                branchOverlayVersion &+= 1
            }
            if let i = indices[it.id] {
                if items[i] != it {
                    if (items[i].seq, items[i].part) != (it.seq, it.part) { inOrder = false }
                    if it.isWithdrawn, !items[i].isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
                    items[i] = it
                    itemRevisions[it.id] = rebuildRevision + 1
                    invalidateSettled()
                    changed = true
                }
                continue
            }
            guard itemRevisions[it.id] == nil else { continue }
            if let last = items.last, (it.seq, it.part) < (last.seq, last.part) { inOrder = false }
            itemRevisions[it.id] = rebuildRevision + 1
            items.append(it)
            if let previous = replacedByID[it.id] {
                // Re-read retained or updated an item already shown under the same id: treat it as an in-place
                // replacement rather than a newly arrived line so pending-message text fallback cannot consume a
                // newer message with matching text.
                if it.isWithdrawn, !previous.isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
            } else {
                added.append(it)
                if it.isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
            }
            changed = true
        }
        // One message's words and pictures carry the same id: once each.
        if withdrawn.count > 1 {
            var seen = Set<String>()
            withdrawn = withdrawn.filter { seen.insert($0.uppercased()).inserted }
        }
        // "Nothing older" only counts from a page that reaches our oldest item: a catch-up batch (newer items only)
        // saying so had the list stop at its oldest loaded message with no way further up.
        let reachesStart = new.map(\.seq).min().map { $0 <= (items.first?.seq ?? .max) } ?? false
        if let hasMore, backlog, !loadedOnce || items.count <= new.count, hasMore || reachesStart {
            if fallback {
                // Never lock upward paging on a degraded fallback snapshot.
                self.hasMore = self.hasMore || hasMore
            } else {
                self.hasMore = hasMore
                if !hasMore && reachesStart && !loadingCachedHistory {
                    hasAuthoritativeStart = true
                }
            }
        }
        if backlog && !fallback { loadedOnce = true }
        guard changed else {
            if backlog, !fallback, !rebuildScheduled, !backlogBuilt { backlogBuilt = true } // nothing new: the built lines have it all
            if publishUnchangedWindow, !rebuildScheduled {
                blocksWindow = makeBlocksWindow(
                    items: self.items,
                    hasMore: self.hasMore,
                    loadedOnce: self.loadedOnce,
                    anchored: self.anchored,
                    partial: self.partial
                )
            }
            return
        }
        if !pending.isEmpty { // the real message arrived: drop the local copy, one per message
            let before = pending.count
            var arrived: [PendingMessage] = [], saysSeen = false
            let priorUserTextsBySlot: [PriorUserSlot: [String]] = replacedByID.isEmpty ? [:] :
                Dictionary(grouping: replacedByID.values.filter {
                    $0.role == "user" && $0.kind == .text && Injected.of($0) == nil && MessageSource.of($0) == nil
                }) { PriorUserSlot(seq: $0.seq, part: $0.part) }
                    .mapValues { $0.compactMap(\.text) }
            for it in added {
                // If an already-shown user message without `client_msg_id` was replaced under a new id at the same
                // `(seq, part)` (live-to-disk switch or same-generation page replace), do not let text fallback
                // consume a newer pending bubble carrying the same words.
                if it.clientMsgID == nil,
                   it.role == "user", it.kind == .text,
                   Injected.of(it) == nil, MessageSource.of(it) == nil,
                   let priorTexts = priorUserTextsBySlot[PriorUserSlot(seq: it.seq, part: it.part)],
                   priorTexts.contains(where: { Self.matchesPriorUserText($0, it) }) {
                    continue
                }
                // One whose words were seen already takes no second line, but its own.
                if let i = pending.firstIndex(where: {
                    ($0.wordsSeen != true || PendingMessage.tied(it, to: $0.id) == true) && PendingMessage.arrived($0, as: it)
                }) {
                    if it.clientMsgID == nil, pending[i].onlyHere, pending[i].dispatched == true, hubKeepsReceipts?() == true {
                        pending[i].wordsSeen = true
                        saysSeen = true
                        if pending[i].state == .failed { onEchoed?(pending[i]) }
                        continue
                    }
                    let p = pending.remove(at: i)
                    arrived.append(p)
                    if p.state == .sending, it.clientMsgID == nil { onEchoed?(p) }
                    if sendFeedback?.id == p.id { sendFeedback?.echo(sequence: it.seq) }
                    if let at = p.createdAt {
                        if writtenAt.count >= 500 { writtenAt = writtenAt.filter { $0.value > at.addingTimeInterval(-86400) } }
                        writtenAt[p.id.uuidString] = at
                    }
                    // A copy that came in withdrawn never gets a row: drawn while the rows are built, it flashed.
                    if !it.isWithdrawn { arriving.append(p) }
                }
            }
            // A withdrawn message is settled too, whichever way its copy came (#24231): never left Sending or turned
            // into a failed bubble.
            if !withdrawn.isEmpty {
                for p in pending where withdrawn.contains(where: { $0.caseInsensitiveCompare(p.id.uuidString) == .orderedSame }) {
                    arrived.append(p)
                }
                pending.removeAll { p in arrived.contains { $0.id == p.id } }
            }
            if pending.count != before || saysSeen { onArrived?() }
            if pending.count != before { onArrivedMessages?(arrived) }
        }
        let echoedClientIDs = added.compactMap(\.clientMsgID)
        if !echoedClientIDs.isEmpty { onEchoClientMsgIDs?(echoedClientIDs) }
        if var feedback = sendFeedback, feedback.phase != .finished {
            for item in added {
                feedback.echo(item)
                if feedback.answered(by: item) { feedback.finish(feedback.id) }
            }
            // Claude took this send back before answering it: nothing is processing it any more.
            if withdrawn.contains(where: { $0.caseInsensitiveCompare(feedback.id.uuidString) == .orderedSame }) {
                feedback.finish(feedback.id)
            }
            if feedback != sendFeedback { sendFeedback = feedback }
        }
        if !withdrawn.isEmpty { onWithdrawn?(withdrawn) }
        // Streamed items arrive in order: only older pages / reconnect backlogs need the sort.
        if !inOrder { items = Self.ordered(items); invalidateSettled() }
        syncPromptMarkers()
        scheduleRebuild()
        if !fallback { scheduleSave() }
    }

    /// An overlap can carry an older end of a known plan-bearing fold and a start that was previously unloaded.
    static func earlierFold(_ older: Item, overlaps newer: Item) -> Bool {
        guard let olderEnd = older.fold?.endPosition, let newerEnd = newer.fold?.endPosition else { return false }
        guard (newer.foldStartSeq, newer.part) <= olderEnd, (older.foldStartSeq, older.part) <= newerEnd else { return false }
        return olderEnd < newerEnd || (olderEnd == newerEnd && (newer.seq, newer.part) < (older.seq, older.part))
    }

    func partialPlanFolds(in items: [Item], incoming: [Item], overlappedBy work: [Item]) -> [Item] {
        guard !work.isEmpty else { return [] }
        let candidates = (items + incoming).filter { $0.fold?.planSnapshot != nil && $0.fold?.isBackground != true }
        guard !candidates.isEmpty else { return [] }
        let positions = work.lazy.map { ($0.seq, $0.part) }
        guard let start = positions.min(by: { $0 < $1 }), let end = positions.max(by: { $0 < $1 }) else { return [] }
        return candidates.filter { item in
            guard let fold = item.fold else { return false }
            let first = (item.foldStartSeq, item.part)
            let last = fold.endPosition
            guard start <= last, first <= end else { return false }
            let overlapping = work.count(where: item.folds)
            return overlapping > 0 && (first < start || end < last || overlapping < fold.items)
        }
    }

    /// A fold stands for the work in its range: what is here of that work (steps, or the same fold over a shorter
    /// range from an older page) gives way to it.
    func dropFolded(by new: [Item]) -> Bool {
        let folds = new.filter { f in f.kind == .fold && f.fold?.isBackground != true && !items.contains { $0.id == f.id && $0.fold == f.fold } }
        guard !folds.isEmpty else { return false }
        let before = items.count
        items.removeAll { it in
            let dropped = it.isWork && folds.contains { $0.folds(it) }
            if dropped, loadingCachedHistory { droppedDuringCachedLoad.insert(it.id) }
            return dropped
        }
        guard items.count != before else { return false }
        reindexItems()
        invalidateSettled()
        return true
    }

    /// Real work from an overlapping page replaces the old fold, even when only part of its range has arrived.
    /// `merge` has already transferred any authoritative promotion to that work.
    func dropOverlappingFolds(by new: [Item]) -> Bool {
        let work = new.filter { $0.isWork && $0.kind != .fold }
        guard !work.isEmpty, items.contains(where: { $0.kind == .fold && $0.fold?.isBackground != true }) else { return false }
        let before = items.count
        items.removeAll { it in
            let dropped = it.kind == .fold && it.fold?.isBackground != true && work.contains { it.folds($0) }
            if dropped, loadingCachedHistory { droppedDuringCachedLoad.insert(it.id) }
            return dropped
        }
        guard items.count != before else { return false }
        reindexItems()
        invalidateSettled()
        return true
    }

    /// A fold over work opened here that reaches no further than what was opened (`opened`).
    func stillOpen(_ f: Item) -> Bool {
        guard f.kind == .fold, let was = opened[f.id]?.fold, let now = f.fold else { return false }
        return (now.throughSeq, Item.part(of: now.throughID)) <= (was.throughSeq, Item.part(of: was.throughID))
    }

    /// The work a fold stood for, fetched (`AppModel.unfold`): it takes the fold's place.
    func unfold(_ fold: Item, into work: [Item]) {
        apply(.range(work, fold: fold, more: false))
    }

    func unfoldNative(_ fold: Item, into work: [Item]) {
        guard let i = items.firstIndex(where: { $0.id == fold.id }) else { return }
        let current = items[i]
        if let request = fold.fold, let latest = current.fold, latest.planSnapshot != nil,
           request.endPosition < latest.endPosition || current.foldStartSeq < fold.foldStartSeq {
            return // The work row now requests the longer fold.
        }
        let retained = items.remove(at: i)
        itemRevisions[fold.id] = nil
        opened[fold.id] = retained // the caller may hold an older copy without the latest promotion
        invalidateSettled()
        mergeNative(work.filter { $0.kind != .fold })
        scheduleRebuild()
    }

    @ObservationIgnored var rebuildScheduled = false
    /// A rebuild is on its way: `blocks` do not hold every item yet (not observed: asked, not watched).
    var isRebuilding: Bool { rebuildScheduled }
    @ObservationIgnored var rebuildRevision = 0
    /// Appending after a frozen cut leaves its projection reusable. Editing the prefix does not.
    @ObservationIgnored var prefixRevision = 0

    func invalidateSettled() {
        settled = nil
        prefixRevision = rebuildRevision + 1
    }

    @ObservationIgnored var settled: SettledRows?

    /// The rows, blocks, and incremental derivations of everything before the last exchange, reused while items only
    /// grow at the end (a live session): rebuilding all of them on every event took 30 ms at 1000 exchanges.
    nonisolated struct SettledRows: Sendable {
        var count: Int
        var firstID: String
        var lastID: String
        var rows: [ChatRow]
        var blocks: [ChatBlock]
        var folds: [Item] = []
        var toolUseIDs: Set<String> = []
        var planSource: ChatPlan.Latest = .transcript(nil)
    }

    nonisolated struct RebuildOutput: Sendable {
        var rows: [ChatRow]
        var blocks: [ChatBlock]
        var settled: SettledRows?
        var derived: ChatStoreDerived
    }

    /// `buildRows` + `ChatBlock.build`, redoing only what comes after `settled` when that still holds. An exchange
    /// starts at a prompt and nothing before it changes when items are appended — unless a tool result (or a tool's
    /// image) arrives for a call before it; then everything is built again.
    nonisolated static func rebuild(_ items: [Item], settled: SettledRows?) -> (rows: [ChatRow], blocks: [ChatBlock], settled: SettledRows?) {
        let out = rebuildWithDerived(items, settled: settled)
        return (out.rows, out.blocks, out.settled)
    }

    /// Rebuilds rows, blocks, and derived transcript metadata (`latestComputerCall`, `workflowFoldIndex`,
    /// `latestPlanSource`) incrementally from `settled` whenever items only grow at the end.
    nonisolated static func rebuildWithDerived(_ items: [Item], settled: SettledRows?) -> RebuildOutput {
        // Before the cut at the last message: a picture sent with it comes first in its line, and went to the rows
        // before it, already built (`picturesAfterTheirText`). `buildRows` orders each part again, which changes nothing.
        let ordered = picturesAfterTheirText(items)
        let latestComputerCall = ChatComputerCall.latest(in: items)
        func full() -> RebuildOutput {
            let rows = buildRows(ordered)
            let derived = ChatStoreDerived(
                latestComputerCall: latestComputerCall,
                workflowFoldIndex: WorkflowFoldIndex.build(items),
                latestPlanSource: ChatPlan.newest(in: items)
            )
            return RebuildOutput(rows: rows, blocks: ChatBlock.build(rows, ended: ChatBlock.inputsAfterTurnEnd(ordered)), settled: nil, derived: derived)
        }
        // Only the owner's own prompt surely opens a block: an automated input may continue the turn before it (#38608).
        guard var cut = ordered.lastIndex(where: {
            $0.role == "user" && $0.kind == .text && $0.queued != true && !ChatBlock.isAutomatedInput($0)
        }) else { return full() }
        // Several text blocks and images from one input must stay on the same side of the incremental cut.
        while cut > 0, ordered[cut - 1].isUserInput, ordered[cut - 1].entry == ordered[cut].entry { cut -= 1 }
        guard cut > 0, standsAlone(ordered[cut...]) else { return full() }
        var base = settled
        // Still the same items up to it: an older page or a sorted-in item moves them.
        if let b = base, !(b.count <= cut && ordered.first?.id == b.firstID && ordered[b.count - 1].id == b.lastID && standsAlone(ordered[b.count...])) {
            base = nil
        }
        var rows = base?.rows ?? []
        var blocks = base?.blocks ?? []
        var settledFolds = base?.folds ?? []
        var settledToolUseIDs = base?.toolUseIDs ?? []
        var settledPlanSource = base?.planSource ?? .transcript(nil)
        let start = base?.count ?? 0
        if start < cut {
            let slice = ordered[start..<cut]
            let more = buildRows(Array(slice))
            rows += more
            blocks += ChatBlock.build(more, ended: ChatBlock.inputsAfterTurnEnd(Array(slice)))
            for it in slice {
                if it.kind == .fold, it.fold != nil { settledFolds.append(it) }
                else if it.kind == .toolUse, let id = it.toolUseID { settledToolUseIDs.insert(id) }
            }
            if let slicePlan = ChatPlan.newestIfPresent(in: slice) {
                settledPlanSource = slicePlan
            }
        }
        let next = SettledRows(
            count: cut,
            firstID: ordered[0].id,
            lastID: ordered[cut - 1].id,
            rows: rows,
            blocks: blocks,
            folds: settledFolds,
            toolUseIDs: settledToolUseIDs,
            planSource: settledPlanSource
        )
        let tailSlice = ordered[cut...]
        let tailArray = Array(tailSlice)
        let tail = buildRows(tailArray)
        var allFolds = settledFolds
        var allToolUseIDs = settledToolUseIDs
        for it in tailSlice {
            if it.kind == .fold, it.fold != nil { allFolds.append(it) }
            else if it.kind == .toolUse, let id = it.toolUseID { allToolUseIDs.insert(id) }
        }
        let latestPlanSource = ChatPlan.newestIfPresent(in: tailSlice) ?? settledPlanSource
        let derived = ChatStoreDerived(
            latestComputerCall: latestComputerCall,
            workflowFoldIndex: WorkflowFoldIndex.make(folds: allFolds, presentToolUseIDs: allToolUseIDs),
            latestPlanSource: latestPlanSource
        )
        return RebuildOutput(
            rows: rows + tail,
            blocks: blocks + ChatBlock.build(tail, ended: ChatBlock.inputsAfterTurnEnd(tailArray)),
            settled: next,
            derived: derived
        )
    }

    /// Syncs the session's checklist for older-node `.session` plan sources so `latestPlan` is resolved once per
    /// checklist change rather than on every `ChatView.body` redraw (#48751).
    func syncSessionChecklist(_ checklist: SessionChecklist?) {
        guard sessionChecklist != checklist else { return }
        sessionChecklist = checklist
        if case .session = latestPlanSource {
            updateLatestPlan()
        }
    }

    func updateLatestPlan() {
        let resolved = latestPlanSource.resolve(sessionChecklist)
        if resolved != latestPlan { latestPlan = resolved }
    }

    func applyDerived(_ derived: ChatStoreDerived) {
        if derived.latestComputerCall != latestComputerCall { latestComputerCall = derived.latestComputerCall }
        if derived.workflowFoldIndex != workflowFoldIndex { workflowFoldIndex = derived.workflowFoldIndex }
        if derived.latestPlanSource != latestPlanSource {
            latestPlanSource = derived.latestPlanSource
            updateLatestPlan()
        }
    }

    /// Every tool result and tool image in the slice belongs to a call in it.
    nonisolated static func standsAlone(_ items: ArraySlice<Item>) -> Bool {
        var calls = Set<String>()
        for it in items {
            guard let tid = it.toolUseID else { continue }
            if it.kind == .toolUse { calls.insert(tid) } else if !calls.contains(tid) { return false }
        }
        return true
    }

    /// Once the accepted item is ready to draw, its row takes over from the live copy in the same publication.
    func endLive(_ item: Item) {
        guard hasLiveText else { return }
        if rebuildScheduled { liveEnds = item.id }
        else if Self.isLiveCopy(item, of: liveText, after: liveSince) { showLive("") }
    }

    /// The streamed text as a delta gave it ("": cleared).
    func showLive(_ text: String) {
        setLiveText(text)
        if liveDone { liveDone = false }
        liveStamp += 1
    }

    /// Reconciliation can change the unlanded suffix of a cleared Agent reply without restarting its stream.
    func setLiveText(_ text: String) {
        let hasText = !text.isEmpty
        if !hasLiveText, hasText { liveSince = items.last?.seq ?? 0 }
        if liveText != text { liveText = text }
        if hasLiveText != hasText { hasLiveText = hasText }
    }

    /// A batch was taken in (`apply`): if it holds the streamed message (`pending`: a newer text kept back to draw), its
    /// live copy goes once its row comes (`endLive`). True when it did: what was kept back is stale now.
    func landed(_ new: [Item], pending: String?) -> Bool {
        let live = pending ?? liveText
        guard let candidate = new.last(where: { itemRevisions[$0.id] != nil && Self.isLiveCopy($0, of: live, after: liveSince) }),
              let accepted = items.last(where: { $0.id == candidate.id }),
              Self.isLiveCopy(accepted, of: live, after: liveSince) else { return false }
        endLive(accepted)
        return true
    }

    /// `item` is the transcript line of the streamed `live` text: the reply (a text item), or the words written before a
    /// tool call, which Claude Code streams as text and records as a thinking block (#1966: their live copy never landed,
    /// and stayed at the end of the chat with its cursor). Written after line `since` (the newest when the text began):
    /// an earlier line that starts the same way (the same first word) is not it.
    nonisolated static func isLiveCopy(_ item: Item, of live: String, after since: Int = 0) -> Bool {
        !live.isEmpty && item.seq > since && item.role == "assistant" && (item.kind == .text || item.kind == .thinking)
            && (item.text ?? "").hasPrefix(live)
    }

    /// The streamed `live` text's line is among `items`, looked for back to the line it began after (`since`), the start of
    /// the turn (the user's message that began it) and at most `window` items: a turn of fifteen tool calls puts the
    /// words before them thirty lines back.
    nonisolated static func holdsLive(_ items: [Item], _ live: String, after since: Int = 0, window: Int = 400) -> Bool {
        liveCopy(in: items, of: live, after: since, window: window) != nil
    }

    nonisolated static func liveCopy(in items: [Item], of live: String, after since: Int, window: Int = 400) -> Item? {
        for item in items.reversed().prefix(window) {
            if item.seq <= since { break }
            if isLiveCopy(item, of: live, after: since) { return item }
            if item.role == "user", item.kind == .text, item.queued != true { break }
        }
        return nil
    }

    /// A subscription's backlog is in (a new subscription, one made again after the page was hidden, a reconnect that
    /// resumed): a clear that came while this chat was not listening is not sent again (deltas are not replayed), and the
    /// hub sends the live text right after the backlog only while a message is being generated. So what is drawn goes as
    /// a clear makes it go (`clearLive`); a delta that follows takes its place (#1966). An agent's is matched against the
    /// transcript instead (`agentStreamed`).
    func backlogArrived() {
        guard !liveIsAgents, !liveText.isEmpty else { return }
        clearLive(newest: nil)
    }

    /// The stream was cleared (`text`: the newest text streamed). The hub clears it when the turn ends or the next
    /// request starts, and the message's transcript line can come after that: cleared then, the reply was gone until it
    /// did, the chat ending at the message before it. The live copy stays until the item comes (`endLive`), 5 s at most
    /// (a turn cut off before its message was written).
    func clearLive(newest text: String?) {
        if let text, !text.isEmpty, text.hasPrefix(liveText) { setLiveText(text) }
        guard hasLiveText else { return }
        holdLiveUntilItem()
        if let copy = Self.liveCopy(in: items, of: liveText, after: liveSince) { endLive(copy) }
    }

    func holdLiveUntilItem() {
        guard !liveDone else { return }
        liveDone = true
        let stamp = liveStamp
        Task { @MainActor [weak self] in
            try? await Task.sleep(for: .seconds(5))
            guard let self, self.liveStamp == stamp else { return }
            self.dropLive()
        }
    }

    /// Match the app snapshot cadence. Tail selection, encoding and comparison all happen on the disk queue.
    @ObservationIgnored let cacheSaver = Throttle(gap: .seconds(60))
    @ObservationIgnored var keepsCache = true
    /// A continuation from a different history cannot replace the cached tail until a baseline arrives.
    @ObservationIgnored var awaitsCacheBaseline = false
    @ObservationIgnored var pendingSaveAfterFullHistory = false
    @ObservationIgnored var pendingFlushAfterFullHistory = false
    @ObservationIgnored var hasAuthoritativeStart = false
    /// IDs removed by live folds/uncommitted drops while `fullHistoryLoadTask` is in flight, so stale cached
    /// items from `.json` can never reintroduce work that live reconciliation already dropped.
    @ObservationIgnored var droppedDuringCachedLoad: Set<String> = []



    /// Lazy images learn where to fetch their bytes from, and so do those a fold says its work looked at and the HTML pages
    /// a reply shows. Every way items come in (a page, a push, the disk cache, the background sync) passes here, so the
    /// view feedback goes too.
    nonisolated static func withImageRefs(_ items: [Item], _ key: SessionKey) -> [Item] {
        let items = withoutViewFeedback(items)
        guard items.contains(where: { $0.image?.lazy == true || $0.visualization != nil || $0.fold?.images?.isEmpty == false }) else { return items }
        return items.map { it in
            var it = it
            if it.image?.lazy == true { it.image?.ref = ImageRef.make(key, item: it.id) }
            it.visualization?.ref = ImageRef.make(key, item: it.id)
            if let images = it.fold?.images {
                it.fold?.images = images.map { im in
                    var im = im
                    if let id = im.itemID { im.ref = ImageRef.make(key, item: id) }
                    return im
                }
            }
            return it
        }
    }

    /// Starts over from the latest page: what came in between was too much to fetch, and a hole would never fill.
    func replace(with latest: [Item], hasMore: Bool, span: ItemSpan = ItemSpan(), fallback: Bool = false) {
        apply(.batch(.reloaded, items: latest, span: span, hasMore: hasMore, fallback: fallback))
    }

    func replaceNative(with latest: [Item], hasMore: Bool, span: ItemSpan = ItemSpan(), fallback: Bool = false) {
        guard acceptsClearBoundary(span) else { return }
        adoptClearBoundary(span)
        let latest = latest.publicRefusals()
        arrivedAt = .now
        defer { newestArrived() }
        let pendingHistory = reloadingHistory
        let pendingReplayNext = reloadingPrefixNextFrom
        let previousHasMore = self.hasMore
        clearPendingReload()
        prefixReplay = nil
        if !fallback {
            awaitsCacheBaseline = false
            rereadThrough = nil
        }
        // Pushes that came in while the page was on its way, past what it holds, stay (the next push finds the hole
        // between, if any). Not after another history (those seqs belong to the old file), and not when an
        // uncommitted synthetic projection shrank on persistence (those higher seqs are obsolete projections).
        let sameHistory = span.history == nil || span.history == history
        let hadFallbackItems = hasFallbackItems
        let priorItemsByID = sameHistory
            ? Dictionary(items.map { ($0.id, $0) }, uniquingKeysWith: { _, latest in latest })
            : [:]
        let priorOpenedFolds = sameHistory ? Array(opened.values) : []
        let syntheticShrank = !fallback && committedToSeq != nil && span.to.map { $0 < covered } == true
        let keep = sameHistory ? items.filter {
            if showingEarlierHistory && $0.seq <= (clearFloorSeq ?? 0) { return true }
            guard !syntheticShrank, !hadFallbackItems else { return false }
            let through = $0.fold?.planSnapshot != nil ? $0.fold?.throughSeq ?? $0.seq : $0.seq
            return through > (span.to ?? .max)
        } : []
        cancelCachedFullHistoryLoad()
        resets += 1
        invalidateSettled()
        items = []
        itemRevisions = [:]
        opened = [:]
        branchGroupsByItemID = [:]
        backgroundFoldStates = [:]
        if !timelineEntries.isEmpty {
            timelineEntries = []
            timelineEntriesVersion &+= 1
        }
        newestFrom = latest.first.map { ($0.seq, $0.part) }
        if fallback {
            // Degraded fallback pages never claim authoritative anchor, clear page errors, or lock upward paging.
            partial = true
            hasFallbackItems = true
            cacheSaver.cancel()
            self.hasMore = previousHasMore || hasMore
            if !sameHistory {
                // Switching generations on a degraded fallback must drop old-generation cursors and watermarks so
                // the next authoritative page cannot evaluate overlap or shrink against the previous history.
                liveSince = 0
                covered = 0
                committedToSeq = nil
                rereadThrough = nil
                loadedOnce = false
                anchored = false
                awaitsCacheBaseline = true
            }
        } else {
            partial = false
            hasFallbackItems = false
            anchored = true
            self.hasMore = hasMore
            hasAuthoritativeStart = true
            clearItemsLoadError()
        }
        if let h = span.history { history = h }
        mergeNative(latest, backlog: !fallback && span.clearFloorSeq != nil, fallback: fallback,
                    authoritative: !fallback, publishUnchangedWindow: false, replacedByID: priorItemsByID,
                    replacedOpenedFolds: priorOpenedFolds)
        if !keep.isEmpty {
            mergeNative(keep, fallback: fallback, authoritative: false, publishUnchangedWindow: false,
                        replacedByID: priorItemsByID, replacedOpenedFolds: priorOpenedFolds)
        }
        if !fallback {
            covered = span.to ?? lastSeq
            updateCommitted(span.committedToSeq, authoritativeTail: true)
        }
        let replayThrough = stableCovered
        if self.hasMore, let nextFrom = pendingReplayNext,
           pendingHistory == nil || span.history == nil || pendingHistory == span.history,
           nextFrom < replayThrough {
            prefixReplay = (through: replayThrough, nextFrom: nextFrom)
        }
        syncPromptMarkers()
        if !fallback { scheduleSave() } // also when a replacement page is empty
        scheduleRebuild()
    }

    /// The node's `<persona-view-errors>` feedback after the assistant's snapshot (its last rich views failed their
    /// check) is for the model, not the user's words: an older hub (#4315) gave it as a user item of its own, the line's
    /// block before the message, or at the start of the message, and the bubble showed its raw tags. Taken out of user
    /// text; an item left with nothing goes.
    nonisolated static func withoutViewFeedback(_ items: [Item]) -> [Item] {
        guard items.contains(where: { $0.role == "user" && $0.kind == .text && ($0.text ?? "").contains("<persona-view-errors") }) else { return items }
        return items.compactMap { it in
            guard it.role == "user", it.kind == .text, let text = it.text, text.contains("<persona-view-errors") else { return it }
            let left = text.replacingOccurrences(of: #"<persona-view-errors\b[^>]*>[\s\S]*?</persona-view-errors>\s*"#,
                                                 with: "", options: .regularExpression)
            guard !left.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
            var it = it
            it.text = left
            return it
        }
    }

    /// Items in transcript order: by line, then by block within the line (ids end in "#<block>"; "#10" after "#2").
    nonisolated static func ordered(_ items: [Item]) -> [Item] {
        items.sorted { ($0.seq, $0.part) < ($1.seq, $1.part) }
    }

    func prepend(_ older: [Item], hasMore: Bool) {
        _ = apply(.batch(.older, items: older, span: ItemSpan(), hasMore: hasMore))
    }

    func prependNative(_ older: [Item], hasMore: Bool) {
        let changed = self.hasMore != hasMore
        self.hasMore = hasMore
        hasAuthoritativeStart = true
        if older.isEmpty {
            if changed { scheduleSave() }
            return
        }
        mergeNative(older)
    }


    /// Pictures the user sent come after the text of their message. claude -p writes a message sent to Persona with its
    /// pictures first (image blocks, then the text), where a picture pasted in an Agents chat comes after the text:
    /// first, a picture went to the exchange before its own message (into its work, out of sight) and the chat no
    /// longer showed what was sent once the transcript's copy replaced the one being sent.
    /// A picture after a text of its line is in place and stays there, so a second pass changes nothing: `rebuild` orders
    /// the items and `buildRows` orders them again, and a picture before two text blocks went on behind the second (#8706).
    nonisolated static func picturesAfterTheirText(_ items: [Item]) -> [Item] {
        func isPhoto(_ it: Item) -> Bool { it.kind == .image && it.role == "user" && it.toolUseID == nil }
        guard items.contains(where: isPhoto) else { return items }
        var out: [Item] = []
        out.reserveCapacity(items.count)
        var held: [Item] = [] // the pictures of one line, waiting for its text
        var texted: Int? // the line of the last text: a picture of that line after it is in place
        for it in items {
            if isPhoto(it) {
                if let first = held.first, first.seq != it.seq { out += held; held.removeAll() }
                if it.seq == texted { out.append(it) } else { held.append(it) }
                continue
            }
            let isText = it.kind == .text && it.role == "user"
            if isText { texted = it.seq }
            if let first = held.first {
                if isText, it.seq == first.seq {
                    out.append(it) // the message, then its pictures
                    out += held
                    held.removeAll()
                    continue
                }
                out += held
                held.removeAll()
            }
            out.append(it)
        }
        return out + held
    }

    /// A compaction is one divider: Claude Code writes the boundary (the hub's 「上下文已压缩」, Codex's too), then the summary
    /// it carries on with (「已从压缩的上下文继续」), and after an idle one a note about it ("Compacted while idle…").
    /// The boundary keeps the others as its notes; they are no rows of their own. A summary whose boundary is on an
    /// older page stands in for it.
    nonisolated static let compactedText = "上下文已压缩" // i18n-ignore: matches the hub's notice
    nonisolated static let continuedText = "已从压缩的上下文继续" // i18n-ignore: matches the hub's notice
    nonisolated static func compactions(_ items: [Item]) -> [Item] {
        func isNotice(_ it: Item, _ text: String) -> Bool { it.kind == .notice && it.task == nil && it.wake != true && it.text == text }
        func isIdleNote(_ it: Item) -> Bool { it.kind == .notice && (it.text ?? "").hasPrefix("Compacted while idle") }
        guard items.contains(where: { $0.compact != nil || isNotice($0, compactedText) || isNotice($0, continuedText) }) else { return items }
        var out: [Item] = []
        out.reserveCapacity(items.count)
        var open: Int? // the boundary in `out` that the notes after it still join
        for it in items {
            if it.compact != nil || isNotice(it, compactedText) {
                var b = it
                var c = it.compact ?? Compaction()
                c.notes = (c.notes ?? []) + [it.text ?? compactedText]
                b.compact = c
                out.append(b)
                open = out.count - 1
                continue
            }
            if isNotice(it, continuedText) || isIdleNote(it) {
                if let i = open {
                    out[i].compact?.notes?.append(it.text ?? "")
                    if isIdleNote(it) { out[i].compact?.trigger = "idle" }
                    continue
                }
                if isNotice(it, continuedText) { // its boundary is not here
                    var b = it
                    b.compact = Compaction(notes: [it.text ?? continuedText])
                    out.append(b)
                    open = out.count - 1
                    continue
                }
            }
            open = nil // anything else ends it
            out.append(it)
        }
        return out
    }

    nonisolated static func buildRows(_ items: [Item]) -> [ChatRow] {
        // A message Claude Code took back unanswered (#24231) stays in `items` for history and search, but is no row:
        // not a sent bubble, and so never the start of a turn (`ChatBlock.build`), its work line, or a reply awaited
        // (`ChatAwaitingTurn`, which reads the newest block). Every row and block of a chat is built here.
        let items = compactions(picturesAfterTheirText(items.contains(where: \.isWithdrawn) ? items.filter { !$0.isWithdrawn } : items))
        var results: [String: [Item]] = [:]
        var images: [String: [ImagePayload]] = [:]
        var unpairedPlans: Set<String> = []
        var uses = Set<String>()
        var ambiguous = Set<String>()
        var open = Set<String>()
        var opening: String?
        var incomplete = Set<String>()
        for it in items {
            if it.isUserInput || it.kind == .fold {
                open.removeAll(keepingCapacity: true)
                opening = it.isUserInput ? it.id : nil
            }
            // Ordinary orphan results do not render a row. Preserve the missing pair on
            // the opening input so projecting a truncated page cannot hide an escalation.
            if it.kind == .toolResult, let opening, it.toolUseID.map(open.contains) != true {
                incomplete.insert(opening)
            }
            guard let tid = it.toolUseID else { continue }
            if it.kind == .toolUse {
                if !uses.insert(tid).inserted { ambiguous.insert(tid) }
                open.insert(tid)
            }
            if it.kind == .toolResult {
                if open.remove(tid) == nil { ambiguous.insert(tid) }
                results[tid, default: []].append(it)
                if it.planSnapshot != nil { unpairedPlans.insert(tid) }
            }
            if it.kind == .image, let img = it.image { images[tid, default: []].append(img) }
        }
        if !unpairedPlans.isEmpty {
            unpairedPlans.subtract(items.lazy.filter { $0.kind == .toolUse }.compactMap(\.toolUseID))
        }
        var rows: [ChatRow] = []
        var run: [ToolStep] = []
        var pendingThoughts: [Item] = []

        func flushThoughts(asRows: Bool) {
            if asRows { rows.append(contentsOf: pendingThoughts.map { .thinking($0) }) }
            else { run.append(contentsOf: pendingThoughts.map { .thought($0) }) }
            pendingThoughts.removeAll()
        }
        func flushRun() {
            if !run.isEmpty { rows.append(.tools(run)); run.removeAll() }
        }

        for it in items {
            switch it.kind {
            case .toolUse:
                flushThoughts(asRows: run.isEmpty)
                let deliveries = it.toolUseID.flatMap { results[$0] } ?? []
                let agent = it.toolName == "Agent" || it.toolName == "Task"
                var call = ToolCall(use: it, result: deliveries.last, results: agent ? deliveries : [],
                                    agentStatus: deliveries.last(where: { $0.task?.kind == "agent" }).map { $0.task?.status ?? "" })
                if let id = it.toolUseID, ambiguous.contains(id) { call.use.ambiguousReactionPair = true }
                call.images = it.toolUseID.flatMap { images[$0] } ?? []
                call.toolViews = deliveries.flatMap { $0.toolViews ?? [] }
                run.append(.call(call))
            case .thinking:
                pendingThoughts.append(it)
            case .fold:
                flushThoughts(asRows: run.isEmpty)
                if it.fold?.isBackground == true {
                    flushRun()
                    rows.append(.backgroundFold(it))
                } else {
                    run.append(.folded(it))
                }
            case .toolResult:
                if it.planSnapshot != nil, (it.toolUseID.map(unpairedPlans.contains) ?? true) {
                    run.append(.planResult(it))
                }
                if it.task?.kind == "agent", it.wake == true {
                    flushThoughts(asRows: run.isEmpty)
                    flushRun()
                    rows.append(.notice(it))
                }
                continue
            case .image where it.toolUseID != nil:
                continue
            default:
                if run.isEmpty { flushThoughts(asRows: true) } else { flushThoughts(asRows: false); flushRun() }
                switch it.kind {
                case .text:
                    var item = it
                    if incomplete.contains(item.id) { item.ambiguousReactionPair = true }
                    rows.append(item.role == "user" ? .user(item) : .assistant(item))
                case .notice: rows.append(.notice(it))
                case .recap: rows.append(.recap(it))
                case .image: rows.append(.image(it))
                case .visualization: rows.append(.page(it))
                default: break
                }
            }
        }
        if !run.isEmpty {
            flushThoughts(asRows: false)
            flushRun()
        } else {
            flushThoughts(asRows: true)
        }
        return rows
    }
}
