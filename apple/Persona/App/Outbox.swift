import Foundation
import PersonaWire

// Messages written while the hub is out of reach (docs/apple/ios.md「Connection status」): they stay in their chat as pending bubbles
// with a clock (Sends when connected) and go out by themselves once the app is connected and caught up, in the order they
// were written. Kept on disk too, so quitting the app (or iOS ending it in the background) does not lose them.
// Sent bubbles live here too: they stay until the transcript's copy arrives (`settleSend`, `showSent`), on disk as well.

nonisolated enum SendOutcome: Equatable, Sendable {
    /// kept: it did not go in, and the assistant keeps it to send by itself (#10194): the bubble left the outbox for the
    /// row's `undelivered`, and the chat's Processing ends as for a failure (nothing runs for it now).
    case sent, failed, waiting, kept, effortWaiting

    var state: PendingMessage.State {
        switch self {
        case .sent: .sent
        case .failed, .kept: .failed
        case .waiting, .effortWaiting: .waiting
        }
    }
}

extension AppModel {
    /// Messages still going out (written offline, or being sent).
    var outboxCount: Int {
        chats.values.reduce(0) { n, s in n + s.pending.count { $0.state == .waiting || $0.state == .sending } }
    }

    /// A message the hub already has, on screen as sent until its transcript copy arrives: a new Persona conversation's
    /// first one went with the start request, and the node shows no transcript until claude has written it (#511).
    /// `id`: the message id the hub sent it under (an inbox hand-off's client id), which its transcript copy carries; no
    /// bubble when that copy is in already (a retried hand-off the hub answered from its receipt).
    func showSent(_ key: SessionKey, text: String, images: [ImagePayload], id: UUID = UUID()) {
        guard !chat(key).items.contains(where: { PendingMessage.tied($0, to: id) == true }) else { return }
        let msg = PendingMessage(id: id, text: text, images: images)
        chat(key).pending.append(msg)
        chat(key).beginSendFeedback(msg)
        settleSend(key, msg.id, .sent)
    }

    /// Records how a send went and returns what it recorded (nil: the message is no longer in its chat). A sent bubble
    /// stays until its transcript copy arrives (a minute at most); one that keeps coming back waiting on a link that is
    /// up fails after `OutboxWait.connectedLimit`.
    @discardableResult
    func settleSend(_ key: SessionKey, _ id: UUID, _ outcome: SendOutcome) -> SendOutcome? {
        guard !isDeletedConversation(key) else { return nil }
        let store = chat(key)
        // Echo can remove the pending bubble before the HTTP response. Its acknowledgement must not disappear.
        store.settleSendFeedback(id, state: outcome.state)
        guard let i = store.pending.firstIndex(where: { $0.id == id }) else { return settleEchoed(key, id, outcome) }
        let linkUp = outboxLinkUp(key.group)
        let wait = OutboxWait.next(outcome, since: store.pending[i].stalledSince, now: .now, linkUp: linkUp)
        store.pending[i].state = wait.outcome.state
        store.pending[i].stalledSince = wait.since
        if wait.gaveUp, session(key) == nil {
            // No row for its chat after a minute on a link that is up (deleted, or its computer removed, on another
            // device): the chat's other waiting messages have nowhere to go either, and fail with it under one notice.
            let reason = String(localized: "Waiting messages weren't sent: their chat wasn't found on the hub.")
            store.pending[i].failure = reason
            for j in store.pending.indices where store.pending[j].state == .waiting {
                store.pending[j].state = .failed
                store.pending[j].failure = reason
                store.pending[j].stalledSince = nil
            }
            toast = Toast(reason, style: .error)
        } else if wait.gaveUp, store.pending[i].dispatched == true, store.pending[i].failure == nil {
            store.pending[i].failure = Self.mayHaveArrived // for the hand-off sheet, where sending again is a new message
        }
        if wait.outcome == .sent { _ = completeInboxHandOff(key, store.pending[i]) }
        // Come to wait before any request wrote it (no connection, an effort change under way): it is on disk now.
        if wait.outcome.state == .waiting, store.pending[i].dispatched == false { saveSent() } else { saveOutbox() }
        if wait.outcome == .sent, store.pending[i].wordsSeen == true { store.settleSeen(id) } // its copy is in the chat
        switch wait.outcome {
        case .sent:
            Task {
                // Normally the transcript shows it within a second or two. Behind a long turn it may only be written
                // when that turn ends (Codex keeps its queue to itself): stay while the agent works, then go.
                try? await clock.sleep(for: .seconds(60))
                for _ in 0..<90 where store.pending.contains(where: { $0.id == id }) && session(key)?.status.isActive == true {
                    try? await clock.sleep(for: .seconds(10))
                }
                store.pending.removeAll { $0.id == id }
            }
        case .waiting where linkUp, .effortWaiting where linkUp:
            // Retry transient failures or a refusal that beat the session update. Known effort changes wait for
            // the session update instead of spending the retry budget.
            retryOutboxSoon(key.group)
        default: break
        }
        return wait.outcome
    }

    /// Changes a message on its way, also one whose bubble went meanwhile: why its send failed is still said.
    func changeSending(_ key: SessionKey, _ id: UUID, _ edit: (inout PendingMessage) -> Void) {
        let store = chat(key)
        if let i = store.pending.firstIndex(where: { $0.id == id }) {
            edit(&store.pending[i])
        } else if let i = echoed[key]?.firstIndex(where: { $0.id == id }) {
            edit(&echoed[key]![i])
        }
    }

    @discardableResult func forgetEchoed(_ key: SessionKey, _ id: UUID) -> PendingMessage? {
        guard let i = echoed[key]?.firstIndex(where: { $0.id == id }) else { return nil }
        let message = echoed[key]!.remove(at: i)
        if echoed[key]!.isEmpty { echoed[key] = nil }
        return message
    }

    /// Their own copies came after all.
    func forgetEchoed(_ key: SessionKey, copies ids: [String]) {
        guard let messages = echoed[key] else { return }
        for message in messages where ids.contains(where: { $0.caseInsensitiveCompare(message.id.uuidString) == .orderedSame }) { forgetEchoed(key, message.id) }
    }

    /// Before what was written after it, or in the same second: what waits behind a message was written later.
    private static func place(of message: PendingMessage, in list: [PendingMessage]) -> Int {
        message.createdAt.flatMap { written in list.firstIndex { $0.createdAt.map { $0 >= written } == true } } ?? list.endIndex
    }

    /// What the outbox keeps of a chat, in the order it was written. Killed before the send of an echoed one ends, the next
    /// launch finds a waiting message that the hub is asked about first.
    private func outboxMessages(_ key: SessionKey) -> [PendingMessage] {
        (echoed[key] ?? []).reduce(into: chats[key]?.pending ?? []) { list, message in
            var message = message
            message.wordsSeen = true
            list.insert(message, at: Self.place(of: message, in: list))
        }
    }

    static var mayHaveArrived: String { String(localized: "It may have reached the computer already. Check the chat before sending it again.") }

    /// Whether the group's hub is known to keep no operation receipts. Not before its first hello of this run: asked then.
    func hubKeepsNoReceipts(_ group: String) -> Bool {
        let offers = features(group)
        return !offers.isEmpty && !offers.contains("client_ops")
    }

    /// The words of a waiting message came into the chat, and nobody knows whether they are its own
    /// (`PendingMessage.wordsSeen`): the hub's receipt says (`GET /api/v1/ops/{id}`). It has it: the bubble goes. It never saw
    /// it: it goes as any other, under the same id, unless the hub had said that it may have been typed. It failed there, or its
    /// end is not known: the bubble says so, and sending it again is the user's call (`retry`). No answer, or still running: it
    /// waits, neither gone nor sent, and is asked about again, for a minute on a link that is up (`OutboxWait`): the messages
    /// after it wait too. Returns whether the outbox can go on.
    private func askAboutSeen(_ key: SessionKey, _ id: UUID) async -> Bool {
        let store = chat(key)
        guard features(key.group).contains("client_ops") else { // it keeps no receipts: its words settle it
            store.settleSeen(id)
            return true
        }
        let state: String?
        do { state = try await api(key.group)?.opRecord(id) } catch { state = nil }
        // Its own copy came meanwhile, or the user sent or deleted it.
        guard let i = store.pending.firstIndex(where: { $0.id == id }), store.pending[i].state == .waiting else { return true }
        if state == nil || state == "pending" {
            guard settleSend(key, id, .waiting) == .failed else { return false }
        } else if state == "done" {
            store.settleSeen(id)
            return true
        } else if state == "none", store.pending[i].mayHaveArrived != true {
            store.pending[i].wordsSeen = nil
            saveOutbox()
            return true
        }
        changeSending(key, id) {
            $0.state = .failed
            if state == "failed" {
                $0.wordsSeen = nil
                $0.refused = true // the hub answers this id with that failure from now on
                $0.mayHaveArrived = nil
            } else {
                $0.mayHaveArrived = true
                $0.failure = Self.mayHaveArrived
            }
        }
        // The bubble only has a mark: said as after a send whose end is not known (`sendPending`), since Resend is then a new message.
        if state == "failed" { agentSwitch.clearUncertainSending(key, id: id) } else { toast = Toast(Self.mayHaveArrived, style: .error) }
        saveOutbox()
        return true
    }

    /// The words of a failed message came into the chat. The hub has it: they were its copy, and the bubble goes. Anything else:
    /// the bubble stays as it is, and sending it again is the user's call (`retry`, which asks first). Asked when the words come,
    /// and after each catch-up: the hub could not be asked, or was still at it.
    func askAboutFailed() {
        for (key, store) in chats where isLive(key.group) {
            for message in store.pending where message.state == .failed && message.wordsSeen == true { Task { await askAboutFailed(key, message.id) } }
        }
    }

    func askAboutFailed(_ key: SessionKey, _ id: UUID) async {
        guard features(key.group).contains("client_ops"), let state = try? await api(key.group)?.opRecord(id), state == "done",
              let store = existingChat(key), store.pending.contains(where: { $0.id == id && $0.state == .failed }) else { return }
        store.settleSeen(id)
    }

    /// How the send of a message ended whose bubble a line with its words had taken while its request was out
    /// (`echoed`). It went: that line, or its copy when it comes, is the message. It was refused: the bubble is back, with the
    /// reason and its Retry. Nobody knows: the bubble is back too, waiting, and the hub is asked before anything goes. A hub that
    /// keeps no receipts cannot say: the words settle it there. Any other error (a proxy's, say) proves neither: the bubble is
    /// back as failed, and goes if the hub has the message.
    private func settleEchoed(_ key: SessionKey, _ id: UUID, _ outcome: SendOutcome) -> SendOutcome? {
        let store = chat(key)
        guard let message = echoed[key]?.first(where: { $0.id == id }) else { return nil }
        defer { saveOutbox() }
        let unknown = outcome == .waiting || outcome == .failed && message.mayHaveArrived == true
        if outcome == .sent || outcome == .kept || unknown && hubKeepsNoReceipts(key.group) {
            forgetEchoed(key, id)
            return nil
        }
        var back = forgetEchoed(key, id) ?? message
        back.state = unknown ? .waiting : outcome.state
        back.stalledSince = nil
        if unknown {
            back.wordsSeen = true
            back.failure = nil
        }
        store.forgetWritten(id)
        store.pending.insert(back, at: Self.place(of: back, in: store.pending))
        if unknown {
            flushOutbox() // asks at once when it can; a pass already running takes it, or tries again shortly
            return nil
        }
        if outcome == .effortWaiting, outboxLinkUp(key.group) { retryOutboxSoon(key.group) }
        if outcome == .failed, back.refused != true, !hubKeepsNoReceipts(key.group) {
            changeSending(key, id) { $0.wordsSeen = true }
            Task { await askAboutFailed(key, id) }
        }
        return outcome
    }

    /// Files a delivered Agent hand-off once, including one restored from disk. `filed` means the Done write was
    /// initiated; InboxStore still rolls it back if that write fails. Returns whether this message carried a filing intent.
    func completeInboxHandOff(_ key: SessionKey, _ msg: PendingMessage) -> Bool {
        guard var handOff = msg.inboxHandOff else { return false }
        // A delivery callback can run while another hub is on screen, or after the app restarts.
        guard let group = handOff.filingGroup(in: registry, destination: key.group), let client = api(group) else { return true }
        if let i = chat(key).pending.firstIndex(where: { $0.id == msg.id }) {
            if chat(key).pending[i].inboxHandOff?.filed == true { return true }
            handOff.filed = true
            chat(key).pending[i].inboxHandOff = handOff
        }
        #if DEBUG
        if let done = inboxHandOffDoneForTests {
            done(handOff)
            return true
        }
        #endif
        if group == hub?.group {
            InboxStore.shared.setDone(id: handOff.itemID, manager: handOff.manager, done: true, api: client.manager(handOff.manager))
        } else {
            let owner = client.manager(handOff.manager)
            let id = handOff.itemID
            Task {
                do { try await owner.setInboxDone(id, true) }
                catch { if hub?.group == group { show(error) } }
            }
        }
        return true
    }

    /// The group's socket is connected and answering: a send that comes back waiting then is not an outage.
    private func outboxLinkUp(_ group: String) -> Bool {
        #if DEBUG
        if let linksUpForTests { return linksUpForTests }
        #endif
        return socket(group).map { $0.state == .connected && !$0.stalled } == true
    }

    /// The group's waiting messages go again in 10 seconds: one retry per group, however many came back waiting.
    func retryOutboxSoon(_ group: String) {
        outboxFlushGate.scheduleRetry(for: group, delay: .seconds(10)) { [weak self] in
            self?.flushOutbox()
        }
    }

    /// A new socket for the group: its waiting messages' runs of waits start again (`OutboxWait`).
    func restartOutboxWaits(_ group: String) {
        for (key, store) in chats where key.group == group {
            for i in store.pending.indices where store.pending[i].stalledSince != nil { store.pending[i].stalledSince = nil }
        }
    }

    /// Sends what waited for the network, group by group (docs/protocol/multi-hub.md): each group whose link is up sends its own,
    /// chat by chat and in order, while the others wait for theirs. A group out of reach neither keeps the others'
    /// messages back nor is asked (#4704: only the hub-level group's link was looked at, so another group's messages
    /// stayed put while that one was down, and one group's dead requests held up the rest). A chat that is not open
    /// first fetches its latest messages: one that did arrive before the link broke is in the transcript and drops
    /// out (ChatStore.apply). One that never went out stays and goes, whatever the chat says (`PendingMessage.dispatched`).
    func flushOutbox() {
        let waiting = chats.compactMap { key, store in
            outboxCanFlush(key, store) ? key : nil
        }
        let batches = OutboxFlush.batches(waiting, ready: { self.isLive($0) }, busy: flushingOutbox)
        for (group, keys) in batches {
            outboxFlushGate.runExclusive(group) { [weak self] in
                guard let self else { return }
                for key in keys {
                    let store = self.chat(key)
                    guard self.outboxCanFlush(key, store) else { continue }
                    // A paged session list holds only the pages loaded: ask for this chat's row (no-op otherwise).
                    if self.session(key) == nil { await self.refreshSessionDetail(key) }
                    if !self.isSubscribed(key) {
                        if store.loadedOnce { await self.fill(key) } else { await self.loadInitial(key) }
                    }
                    while self.isLive(group), self.outboxCanFlush(key, store),
                          let i = self.nextWaiting(key, store) {
                        #if canImport(PersonaAgentSwitch)
                        if store.pending[i].waitsForSwitch == true {
                            guard await self.prepareWaitingSwitchMessage(key, at: i) else { break }
                            continue
                        }
                        #endif
                        if store.pending[i].refused == true, let effort = store.pending[i].requiredEffort {
                            if self.latest(key)?.effort != effort {
                                // The refusal may have arrived before the node's session update. Keep that receipt
                                // until an exact read or a later push confirms the effort.
                                let id = store.pending[i].id
                                await self.refreshSessionDetail(key, force: true)
                                guard self.outboxCanFlush(key, store) else { break }
                                if let message = store.pending.first(where: { $0.id == id && $0.state == .waiting }),
                                   let required = message.requiredEffort, self.latest(key)?.effort != required {
                                    self.noteFailure(key, id, String(localized: "Thinking effort could not be confirmed. Choose it again before resending."))
                                    self.settleSend(key, id, .waiting)
                                    break
                                }
                                continue
                            }
                            store.pending[i].renewAfterRefusal()
                            #if canImport(PersonaAgentSwitch)
                            self.rebindSwitchIntentForRotatedID(&store.pending[i])
                            #endif
                            self.saveOutbox()
                        }
                        if store.pending[i].wordsSeen == true {
                            guard await self.askAboutSeen(key, store.pending[i].id) else { break }
                            continue
                        }
                        store.pending[i].state = .sending
                        let msg = store.pending[i]
                        store.beginSendFeedback(msg)
                        let settled = self.settleSend(key, msg.id, await self.sendPending(key, msg))
                        if settled == .waiting || settled == .effortWaiting { break }
                    }
                }
                // A retry that came due during this pass found the group busy: what still waits goes again shortly.
                if self.outboxLinkUp(group), self.chats.contains(where: { $0.key.group == group && self.outboxCanFlush($0.key, $0.value) }) {
                    self.retryOutboxSoon(group)
                }
            }
        }
    }

    func canKeepOutboxEffort(_ key: SessionKey, effort: String) -> Bool {
        existingChat(key)?.pending.contains { message in
            guard message.onlyHere, message.mayHaveArrived != true, let required = message.requiredEffort else { return false }
            return message.state == .failed || required != effort
        } == true
    }

    /// Cancel an active change on the node. If the change was lost, the user's choice can instead update the outbox.
    func keepCurrentEffort(_ key: SessionKey, effort: String) async {
        guard effortRequests[key] == nil, let row = latest(key), row.effort == effort else { return }
        if row.pendingEffort != nil {
            await setModes(key, effort: effort)
        } else if canKeepOutboxEffort(key, effort: effort), allowSend(key) {
            updateOutboxEffort(key, to: effort, includeFailed: true)
            flushOutbox()
        }
    }

    /// A later choice also applies to the messages still waiting behind the earlier one.
    func updateOutboxEffort(_ key: SessionKey, to effort: String, includeFailed: Bool = false) {
        guard let store = existingChat(key) else { return }
        var changed = false
        for i in store.pending.indices {
            let message = store.pending[i]
            guard message.mayHaveArrived != true else { continue }
            if includeFailed && message.state == .failed && message.requiredEffort != nil {
                store.pending[i].state = .waiting
                store.pending[i].failure = nil
                store.pending[i].stalledSince = nil
            } else {
                guard message.state == .waiting, message.requiredEffort != effort else { continue }
            }
            store.pending[i].requiredEffort = effort
            changed = true
        }
        if changed { saveOutbox() }
    }

    /// The waiting message that goes next: the oldest, or the one whose Agent switch has not ended, which the others wait for.
    private func nextWaiting(_ key: SessionKey, _ store: ChatStore) -> Int? {
        store.pending.firstIndex { $0.state == .waiting && !agentSwitch.blocksOutboxFlush(for: key, firstWaitingID: $0.id) }
    }

    private func outboxCanFlush(_ key: SessionKey, _ store: ChatStore) -> Bool {
        guard latest(key)?.unlisted != true, nextWaiting(key, store) != nil,
              effortRequests[key] == nil, latest(key)?.pendingEffort == nil else { return false }
        return !store.pending.contains { $0.state == .sending && $0.requiredEffort != nil }
    }

    private static let outboxName = "outbox"

    /// The longest a sent message waits for its transcript copy (`settleSend`): a minute, then ten seconds at a time
    /// while the agent works, 90 times.
    static let sentWait: TimeInterval = 60 + 90 * 10

    func saveOutbox() {
        outboxWriter.schedule { [weak self] in self?.writeOutbox() }
    }

    /// For a message just sent, one that waits, or one that came back: written at once, not with the burst's one save 0.3 s later
    /// (`outboxWriter`). The app killed in between came back without it, gone from the chat with nothing to send again. The
    /// main actor only lists what waits; the encoding and the file are the cache queue's (`CacheWrites`).
    func saveSent() {
        saveOutbox()
        outboxWriter.flushNow(hurry: true)
    }

    /// The first dispatch and debounced saves must reach disk in order, even for a large outbox.
    func writeOutbox() {
        let list = Set(chats.keys).union(echoed.keys).flatMap { key in outboxMessages(key).map { OutboxEntry(key: key, message: $0) } }
        StateCache.saveIfChanged(Self.outboxName, list, in: stateFolder)
    }

    /// At launch: what was still going out comes back as waiting (a resend carries the same id, so one that did
    /// arrive is not typed twice). A sent one comes back as sent, waiting for its transcript copy again: it was left
    /// out, and a message the hub had taken was gone from its chat until the copy came, behind a long turn for minutes
    /// (#1455). One whose copy is already in the chat's cache does not come back: copies are looked for only among
    /// the items that arrive from now on, and it showed twice until its wait ran out.
    func restoreOutbox() {
        for e in StateCache.load(Self.outboxName, as: [OutboxEntry].self, in: stateFolder) ?? [] {
            guard !isDeletedConversation(e.key) else { continue }
            var msg = e.message
            switch msg.state {
            case .failed: // a failed one stays failed, the user decides
                break
            case .sent:
                if let at = msg.createdAt, at < Date().addingTimeInterval(-Self.sentWait) { continue }
            case .sending:
                if OutboxQueueEngine.recoverSending(attempted: true, policy: .retryWaiting) == .waiting {
                    msg.state = .waiting
                }
            case .waiting:
                msg.state = .waiting
            }
            let store = chat(e.key)
            guard !store.pending.contains(where: { $0.id == msg.id }),
                  !store.items.contains(where: { PendingMessage.tied($0, to: msg.id) == true }) else { continue }
            store.pending.append(msg)
            if msg.state == .sent { settleSend(e.key, msg.id, .sent) } // its wait for the copy starts again
        }
    }
}

private nonisolated struct OutboxEntry: Codable, Sendable {
    var key: SessionKey
    var message: PendingMessage
}

/// Which chats' waiting messages go out now (pure, for the tests).
nonisolated enum OutboxFlush {
    /// `keys` (chats with waiting messages) by group: only groups whose link is `ready` and that are not `busy` sending
    /// already. Within a group the chats keep a stable order.
    static func batches(_ keys: [SessionKey], ready: (String) -> Bool, busy: Set<String>) -> [String: [SessionKey]] {
        OutboxQueueEngine.FlushGate<String>.batches(
            keys,
            group: \.group,
            ready: ready,
            busy: busy,
            sort: { ($0.machineID, $0.sessionID) < ($1.machineID, $1.sessionID) }
        )
    }
}

/// How long a message may keep coming back waiting while its group's link is up (pure, for the tests). Waiting on a
/// link that is up means a request with no answer (a weak network) or a chat missing from the session list (deleted,
/// or its computer removed, on another device); past the limit the message fails and the user decides. Waiting while
/// the link is down has no limit: that is what the outbox is for.
nonisolated enum OutboxWait {
    /// How long sends may keep coming back waiting on a link that is up: about six tries, 10 seconds apart.
    static let connectedLimit: TimeInterval = 60

    struct Next: Equatable {
        /// The outcome to record.
        var outcome: SendOutcome
        /// When the run of waits on a link that is up began; nil once the message no longer waits on one.
        var since: Date?
        /// It failed because the run reached the limit.
        var gaveUp = false
    }

    static func next(_ outcome: SendOutcome, since: Date?, now: Date, linkUp: Bool) -> Next {
        let result = OutboxQueueEngine.WaitWindow(connectedLimit: connectedLimit)
            .evaluate(waiting: outcome == .waiting, since: since, now: now, linkUp: linkUp)
        return Next(outcome: result.gaveUp ? .failed : outcome, since: result.since, gaveUp: result.gaveUp)
    }
}

extension PendingMessage.InboxHandOff {
    func filingGroup(in registry: HubRegistry, destination: String) -> String? {
        if let sourcePairing { return registry.hubs.first { $0.id == sourcePairing }?.group }
        if let sourceGroup { return sourceGroup }
        // Receipts from before the source was stored can identify it only in a single-hub installation.
        return registry.groups == [destination] ? destination : nil
    }
}
