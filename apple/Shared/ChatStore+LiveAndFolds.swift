import Foundation
import PersonaWire

extension ChatStore {
    // MARK: An agent's live reply

    /// A delta as the pacer lets it through (`AppModel`'s `.delta`): an agent's (`agents`) goes through
    /// `agentStreamed`; the headless assistant's is its whole reply so far, "" when it ends (`newest`: a newer text the
    /// pacer kept back).
    func streamed(_ text: String, agents: Bool, newest: String? = nil) {
        if agents {
            agentStreamed(text, newest: newest)
        } else if text.isEmpty {
            clearLive(newest: newest)
        } else if liveText.isEmpty, Self.holdsLive(items, text) {
            // Its line is in already: the text sent again after a backlog (its line came with it), or a last delta
            // after its copy landed. Drawn, it was taken for a new message and its line never ended it (#1966).
            return
        } else {
            showLive(text)
        }
    }

    /// An agent's delta as the pacer lets it through (docs/integrations/claude-integration.md "Live replies
    /// (MessageDisplay)"): its message as Claude shows it, less what the node's transcript had. A clear may arrive
    /// before the answer item, so finish revealing and keep the unlanded text until the corresponding rows publish.
    func agentStreamed(_ text: String, newest: String?) {
        if !liveIsAgents { liveIsAgents = true }
        if text.isEmpty {
            if let newest, !newest.isEmpty { agentLive = newest }
            if !agentLive.isEmpty { showAgentLive(ending: true) }
            return
        }
        if liveDone {
            liveDone = false
            liveStamp += 1
        }
        agentLive = text
        showAgentLive()
    }

    /// The newest items changed (a push, the latest page, a pull: `apply`, `replace`): an agent's live text is checked
    /// against them again. An older page or an opened fold (`prepend`, `unfold`) never is the reply being written, and
    /// leaves it as it is.
    func newestArrived() {
        guard liveIsAgents, !agentLive.isEmpty || !liveText.isEmpty else { return }
        showAgentLive()
    }

    /// The live text drops at once: the socket started over, or (an agent's) the chat's subscription ended or started
    /// again (`AppModel.forgetAgentLive`); the hub sends the current one again after its catch-up.
    func dropLive() {
        showLive("")
        agentLive = ""
        agentLiveDue = false
        liveEnds = nil
    }

    func showAgentLive(ending: Bool = false) {
        if rebuildScheduled {
            // Match the delta against the items only once their rows can take over.
            if ending { holdLiveUntilItem() }
            agentLiveDue = true
        } else {
            publishAgentLive(ending: ending)
        }
    }

    func publishAgentLive(ending: Bool = false) {
        let want = agentLive.isEmpty ? "" : LiveText.unlandedLive(agentLive, liveTail())
        if ending || liveDone {
            if want.isEmpty { dropLive() }
            else {
                setLiveText(want)
                holdLiveUntilItem()
            }
        } else if want != liveText {
            showLive(want)
        }
    }

    /// The items an agent's live text is checked against: the newest ones, from the latest exchange's opening on (the
    /// check never looks further back) and never before the latest page from the end (older pages are not the reply
    /// being written), with the work of folds opened here folded again, as the page brought it, so that opening a
    /// fold never changes what the live text is.
    func liveTail() -> [Item] {
        let floor = newestFrom.flatMap { f in items.firstIndex { ($0.seq, $0.part) >= f } } ?? items.startIndex
        let start = max(floor, items.lastIndex { LiveText.opens($0) } ?? floor)
        guard !opened.isEmpty else { return Array(items[start...]) }
        let folds = opened.values.filter { $0.fold != nil }
        var out: [Item] = []
        for it in items[start...] {
            if let f = folds.first(where: { $0.folds(it) }) {
                if out.last?.id != f.id { out.append(f) }
            } else {
                out.append(it)
            }
        }
        return out
    }

    /// Coalesces events into one background worker; only a current snapshot is published on the main actor.
    func scheduleRebuild() {
        rebuildRevision += 1
        guard !rebuildScheduled else { return }
        rebuildScheduled = true
        Task { [weak self] in
            guard let self else { return }
            while true {
                let revision = self.rebuildRevision
                let items = self.items, settled = self.settled
                let (built, images, tasks) = await Task.detached(priority: .userInitiated) {
                    // The viewer pages through the pictures drawn: not those of a withdrawn message (#24231).
                    (ChatStore.rebuildWithDerived(items, settled: settled), items.compactMap { $0.isWithdrawn ? nil : $0.image }, TaskIndex.build(items))
                }.value
                guard revision == self.rebuildRevision else { continue }
                self.rows = built.rows
                self.blocks = built.blocks
                // The sent messages' rows are in: their local copies go in the same pass.
                if !self.arriving.isEmpty { self.arriving = [] }
                // The streamed message's row is in: its live copy goes in the same pass (a newer one that started
                // meanwhile stays).
                if let ended = self.liveEnds {
                    self.liveEnds = nil
                    if let item = items.last(where: { $0.id == ended }), Self.isLiveCopy(item, of: self.liveText, after: self.liveSince) {
                        self.showLive("")
                    }
                }
                // An agent's live text that waited for these rows (`showAgentLive`): in the same pass.
                if self.agentLiveDue {
                    self.agentLiveDue = false
                    self.publishAgentLive()
                }
                // No item changed since the snapshot (same revision): these blocks hold everything loaded so far.
                if self.backlogBuilt != self.loadedOnce { self.backlogBuilt = self.loadedOnce }
                self.blocksWindow = self.makeBlocksWindow(items: items, hasMore: self.hasMore, loadedOnce: self.loadedOnce, anchored: self.anchored, partial: self.partial)
                self.settled = built.settled
                if images.map(\.identity) != self.images.map(\.identity) { self.images = images }
                if tasks != self.tasks { self.tasks = tasks }
                self.applyDerived(built.derived)
                self.version += 1
                self.rebuildScheduled = false
                return
            }
        }
    }

    // MARK: Server background fold expansion (session memory)

    func recordTimelineEntries(_ entries: [TimelineEntryMeta]?, replace: Bool = false) {
        if replace {
            let next = entries ?? []
            guard next != timelineEntries else { return }
            timelineEntries = next
            timelineEntriesVersion &+= 1
            return
        }
        guard let entries, !entries.isEmpty else { return }
        var byID = Dictionary(uniqueKeysWithValues: timelineEntries.map { ($0.id, $0) })
        var order = timelineEntries.map(\.id)
        var changed = false
        for entry in entries {
            if let existing = byID[entry.id] {
                if existing != entry {
                    byID[entry.id] = entry
                    changed = true
                }
            } else {
                byID[entry.id] = entry
                order.append(entry.id)
                changed = true
            }
        }
        guard changed else { return }
        timelineEntries = order.compactMap { byID[$0] }
        timelineEntriesVersion &+= 1
    }

    func setBackgroundFoldLoading(_ id: String) {
        if backgroundFoldStates[id] != .loading { backgroundFoldStates[id] = .loading }
    }

    func setBackgroundFoldFailed(_ id: String, message: String) {
        let stem = message.isEmpty ? String(localized: "Failed to load background details [Background Fold]") : message
        backgroundFoldStates[id] = .failed(stem)
    }

    /// Applies one lazily fetched page of a server background fold; successive pages append into the same session cache.
    func applyBackgroundFoldPage(_ id: String, page: ExpandedBackgroundFold, continuation: Bool) {
        let existing = continuation ? loadedBackgroundFold(id)?.items ?? [] : []
        let items = Self.mergedBackgroundFoldItems(existing, normalizedBackgroundFoldItems(page.items))
        backgroundFoldStates[id] = .loaded(ExpandedBackgroundFold(items: items, more: page.more, nextFrom: page.nextFrom))
    }

    func loadedBackgroundFold(_ id: String) -> ExpandedBackgroundFold? {
        if case .loaded(let loaded) = backgroundFoldStates[id] { return loaded }
        return nil
    }

    /// Replaces an inner work fold inside an expanded server background fold with its fetched work, staying in session memory.
    @discardableResult
    func expandBackgroundFoldInner(_ parentID: String, fold: Item, items: [Item]) -> Bool {
        guard let current = loadedBackgroundFold(parentID) else { return false }
        let work = normalizedBackgroundFoldItems(items.filter { fold.folds($0) && $0.kind != .fold })
        guard !work.isEmpty else { return false }
        let kept = current.items.filter { item in
            item.id != fold.id && !(item.isWork && fold.folds(item))
        }
        let merged = Self.mergedBackgroundFoldItems(kept, work)
        backgroundFoldStates[parentID] = .loaded(ExpandedBackgroundFold(items: merged, more: current.more, nextFrom: current.nextFrom))
        return true
    }

    /// Every normal transcript path keeps items in this normalized form: public refusal words (#4489), no
    /// `<persona-view-errors>` feedback from older hubs (#4315), and lazy image refs for the chat's hub group (#1555).
    /// Background fold details live in session memory instead of `items`, so they pass through the same normalization.
    func normalizedBackgroundFoldItems(_ items: [Item]) -> [Item] {
        Self.withImageRefs(items.publicRefusals(), key)
    }

    static func mergedBackgroundFoldItems(_ existing: [Item], _ batch: [Item]) -> [Item] {
        guard !batch.isEmpty else { return existing }
        var byID: [String: Item] = [:]
        for item in existing { byID[item.id] = item }
        for item in batch { byID[item.id] = item }
        return ordered(Array(byID.values))
    }

    /// Live preview: the lines Claude is currently printing, cut above the input box.
    var livePreview: [String] { ScreenParser.activity(screen) }
    var spinnerLine: String? { ScreenParser.spinner(screen) }

}
