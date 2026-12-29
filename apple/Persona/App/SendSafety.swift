import PersonaKit
import PersonaWire
import SwiftUI

// Sending into a terminal safely (docs/protocol/protocol.md「Sending messages」): the node refuses a message — nothing typed — when the
// computer's Claude input box holds a draft or a dialog has the keyboard. Each pending message carries its id as
// client_msg_id, so a retry after a lost response is not typed twice. A refused one goes again under a new id: the
// hub answers an id it refused with that refusal, without asking the computer again (#6425).

/// A send refused because the computer's input box holds a draft: the app shows it and may clear it and send.
struct SendRefusal: Identifiable {
    let key: SessionKey
    let messageID: UUID
    /// The input box as shown on the computer.
    let draft: String
    /// The draft the node can clear (one row of typed text); nil: only the user at the computer can.
    let clearable: String?
    var id: UUID { messageID }
}

/// The same operation can have a check-only Retry first and a send-anyway Retry later.
nonisolated struct HeldActionTarget: Hashable, Codable, Sendable {
    let session: SessionKey
    let id: String
    let manager: String?
    let pairing: String
    let credential: String
}

nonisolated struct HeldRetryOffer: Hashable, Codable, Sendable {
    let target: HeldActionTarget
    let instruction: String

    init?(_ target: HeldActionTarget?, _ message: UndeliveredMessage) {
        guard let target, message.heldForComputer, message.canRetry else { return nil }
        self.target = target
        // The wire supplies the manager's delivery instruction in error. The receipt needs no message or status text.
        self.instruction = DeviceCredentialTrade.fingerprint(message.error ?? "")
    }

    static let name = "held-retry-receipts"

    static func read(in folder: URL?, defaults: UserDefaults = .standard) -> Set<Self> {
        StateCacheMigration.loadOrMigrate(
            cacheName: name,
            as: Set<Self>.self,
            legacyKeys: folder == nil ? [name] : [],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        ) ?? []
    }

    static func save(_ receipts: Set<Self>, in folder: URL?, defaults: UserDefaults = .standard) {
        let legacy = folder == nil ? [name] : []
        if receipts.isEmpty {
            StateCacheMigration.remove(cacheName: name, legacyKeys: legacy, defaults: defaults, folder: folder, synchronous: folder != nil)
        } else {
            StateCacheMigration.save(receipts, cacheName: name, legacyKeys: legacy, defaults: defaults, folder: folder, synchronous: folder != nil)
        }
    }
}

/// The one startup read, plus the receipt changes and session rows that arrive before it finishes.
/// Everything but the detached file read stays on AppModel's main actor.
final class HeldRetryRestoration {
    let read: Task<Set<HeldRetryOffer>, Never>
    var done: Task<Void, Never>?
    var changes: [(Set<HeldRetryOffer>) -> Set<HeldRetryOffer>] = []
    var reconciliations: [[MachineRef: [Session]]] = []
    var recordsChanges = true

    init(in folder: URL?) {
        read = Task.detached(priority: .utility) { HeldRetryOffer.read(in: folder) }
    }
}

extension AppModel {
    func startHeldRetryRestoration() {
        let restoration = HeldRetryRestoration(in: stateFolder)
        heldRetryRestoration = restoration
        restoration.done = Task { [weak self] in
            let stored = await restoration.read.value
            self?.finishHeldRetryRestoration(stored)
        }
    }

    private func waitForHeldRetryRestoration() async {
        if let done = heldRetryRestoration?.done { await done.value }
    }

    private func finishHeldRetryRestoration(_ stored: Set<HeldRetryOffer>) {
        guard let restoration = heldRetryRestoration else { return }
        var restored = stored
        for change in restoration.changes { restored = change(restored) }
        let reconciliations = restoration.reconciliations
        // Publish without rewriting an unchanged file or recording the restoration as another change.
        restoration.recordsChanges = false
        heldRetryReceipts = restored
        heldRetryRestoration = nil
        if restored != stored { HeldRetryOffer.save(restored, in: stateFolder) }
        for rows in reconciliations { reconcileHeldRetries(rows) }
    }

    /// Apply a change now and replay it over the older disk snapshot if the startup read is still pending.
    /// Unlike a property observer, this also records a clear or removal which is a no-op on the initially empty set.
    func updateHeldRetryReceipts(_ change: @escaping (Set<HeldRetryOffer>) -> Set<HeldRetryOffer>) {
        guard let restoration = heldRetryRestoration else {
            heldRetryReceipts = change(heldRetryReceipts)
            return
        }
        restoration.changes.append(change)
        restoration.recordsChanges = false
        heldRetryReceipts = change(heldRetryReceipts)
        restoration.recordsChanges = true
    }

    /// Managing a held copy belongs to this device's own credential at the hub that advertised it.
    func canManageHeld(_ group: String) -> Bool {
        heldPairing(group) != nil
    }

    private func heldPairing(_ group: String) -> PairedHub? {
        guard let link = link(group), link.features.contains(UndeliveredMessage.agentHoldFeature),
              link.surfaceCapabilitiesConfig == link.config else { return nil }
        return registry.hubs.first { $0.group == group && $0.config.token == link.config.token && $0.deviceID?.isEmpty == false }
    }

    func heldTarget(_ key: SessionKey, _ id: String, row: Session?) -> HeldActionTarget? {
        guard let row, let pairing = heldPairing(key.group) else { return nil }
        let owner = machine(key.machineRef)?.manager ?? row.manager
        return HeldActionTarget(session: key, id: id, manager: owner?.isEmpty == false ? owner : nil,
                                pairing: pairing.id, credential: DeviceCredentialTrade.fingerprint(pairing.config.token))
    }

    func heldRetryDisabled(_ offer: HeldRetryOffer?) -> Bool {
        guard let offer else { return false }
        return heldActionRequests.contains(offer.target) || heldRetryReceipts.contains(offer)
    }

    /// Reconcile only the receipt's own operation, on its paired manager. A paged/filtered list can omit a whole chat.
    func reconcileHeldRetries(_ rows: [MachineRef: [Session]]) {
        if let restoration = heldRetryRestoration {
            restoration.reconciliations.append(rows)
            return
        }
        guard !heldRetryReceipts.isEmpty else { return }
        let remaining = heldRetryReceipts.filter { offer in
            let target = offer.target, key = target.session
            guard let row = rows[key.machineRef]?.first(where: { $0.sessionID == key.sessionID }),
                  heldTarget(key, target.id, row: row) == target else { return true }
            return row.undelivered?.first { $0.id == target.id }.flatMap { HeldRetryOffer(target, $0) } == offer
        }
        if remaining != heldRetryReceipts { updateHeldRetryReceipts { _ in remaining } }
    }

    /// Only the computer being away is recoverable by holding a message. Its manager must still be reachable.
    func offlineAgent(_ session: Session) -> (line: String, canHold: Bool)? {
        #if os(iOS)
        guard !session.assistant, session.canSend, !session.isStopped, let computer = machine(session.machineRef), !computer.online else { return nil }
        let canHold = !session.isTerminalOnly && session.starting != true && offlineManager(of: session) == nil
            && offlineManager(of: computer, group: session.group) == nil && canManageHeld(session.group)
        let line = canHold ? String(localized: "\(computer.name) is offline. Sends when it's back.")
                           : String(localized: "\(computer.name) is offline. Messages can be sent once it's back.")
        return (line, canHold)
        #else
        return nil
        #endif
    }

    /// A card can arrive while offline. Check it once, then persist the exact decision before the hub can claim the ID, and
    /// that the message is about to leave (`PendingMessage.dispatched`): an app killed while the request is out must not take
    /// it for one that never went.
    private func pendingDelivery(_ key: SessionKey, _ msg: PendingMessage) async -> FollowUpDelivery {
        let store = chat(key)
        let index = store.pending.firstIndex { $0.id == msg.id }
        if let index, let saved = store.pending[index].delivery { return saved }
        let delivery = FollowUpDelivery(steer: msg.steer.flatMap { followUpSteer(key, text: msg.text, choice: $0) },
                                        launcher: assistantLaunchers[key], model: assistantModels[key])
        if let index {
            let news = msg.steer != nil || store.pending[index].dispatched != true
            if msg.steer != nil { store.pending[index].delivery = delivery }
            store.pending[index].dispatched = true
            if news {
                writeOutbox()
                CacheWrites.hurry() // the request waits for it
                await CacheWrites.drain()
            }
        }
        return delivery
    }

    /// Sends a pending message, telling apart why it failed: a draft on the computer (an alert offers to clear it), an
    /// open dialog, a failure after typing began (it may have arrived; a retry with the same id cannot double it), or
    /// no answer at all (no network, the hub out of reach, a timeout): then it waits and goes again by itself, which
    /// the same id makes safe too.
    func sendPending(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil) async -> SendOutcome {
        noteFailure(key, msg.id, nil)
        // Restored outbox entries wait for metadata; opaque IDs do not identify a writable source.
        guard let session = latest(key), !session.unlisted else { return .waiting }
        if let effort = effortRequests[key] ?? session.pendingEffort {
            holdForEffort(key, msg.id, effort: effort)
            return .effortWaiting
        }
        if let effort = msg.requiredEffort, session.effort != effort {
            noteFailure(key, msg.id, String(localized: "Thinking effort could not be confirmed. Choose it again before resending."))
            return .failed
        }
        guard session.canSend else {
            noteFailure(key, msg.id, session.sourceSubtitle ?? String(localized: "This session is view-only"))
            return .failed
        }
        guard msg.mayHaveArrived != true else {
            noteFailure(key, msg.id, String(localized: "It may have reached the computer already. Check the chat before sending it again."))
            return .failed
        }
        if let away = offlineAgent(session), !away.canHold {
            noteFailure(key, msg.id, away.line)
            return .failed
        }
        #if canImport(PersonaAgentSwitch)
        if let intent = AgentSwitchAdapter.decodeIntent(msg.switchIntent) {
            return await sendSwitchHandoff(key, msg, intent: intent, clearDraft: clearDraft)
        }
        #endif
        guard let api = api(key.group) else {
            noteFailure(key, msg.id, String(localized: "Can't reach the hub"))
            return .failed
        }
        let socket = socket(key.group)
        let receiptKey = SendReceipt.Key(group: key.group, kind: .message, id: msg.id.uuidString)
        sendReceipts.expect(receiptKey, target: .session(machineID: key.machineID, sessionID: key.sessionID))
        defer { sendReceipts.forget(receiptKey) }
        var tries = msg.dispatched == false ? 0 : 1
        do {
            // The message's id is its op id too (docs/protocol/protocol.md「Operation receipts」): however often it arrives, the hub
            // types it once. Through a short drop (a hub restart) it keeps trying with that id instead of going to
            // the outbox's clock; once the drop's grace is over the outbox takes it (flushOutbox).
            let delivery = await pendingDelivery(key, msg)
            #if os(iOS)
            let holds = !session.assistant && msg.requiredEffort == nil && canManageHeld(key.group)
            #else
            let holds = false
            #endif
            let effectiveClearDraft = clearDraft ?? msg.editClearDraft
            let reply = try await OpRetry.untilDelivered(keepTrying: { socket?.takesWrites == true }) {
                tries += 1
                return try await api.sendReply(key, text: msg.text, images: msg.images, launcher: delivery.launcher, model: delivery.model,
                                        clientMsgID: msg.id.uuidString, clearDraft: effectiveClearDraft, via: msg.via, opID: msg.id,
                                        holdsAgentMessages: holds, waitForEffort: session.agent == "claude", steer: delivery.steer,
                                        editGroupID: msg.editGroupID, reuseImagesFromItemID: msg.reuseImagesFromItemID)
            }
            if reply.kept {
                // The manager kept it. Its row now carries its status to every device.
                keptUndelivered(key, msg.id, reply.undelivered)
                return .kept
            }
            let waits = reply.waitsOnComputer == true
            if waits, visibleSession == key {
                // Sent, but the Agent reads it only after the question on the computer is answered (#5890). Only on
                // that chat's screen: the toast does not name the chat, and an outbox flush can run from anywhere.
                toast = Toast(String(localized: "Sent. The Agent will read it after the question on the computer is answered."))
            }
            return .sent
        } catch let e as APIError where e.code == "effort_change_pending" {
            // The node refused before typing. The operation receipt keeps the refusal under this ID.
            markRefused(key, msg.id, code: e.code)
            guard let effort = e.fields["effort"] else {
                noteFailure(key, msg.id, e.shown ?? e.localizedDescription)
                return .failed
            }
            holdForEffort(key, msg.id, effort: effort)
            return .effortWaiting
        } catch let e as APIError where e.code == "input_draft" {
            Haptics.attention()
            markRefused(key, msg.id, code: e.code)
            noteFailure(key, msg.id, e.shown ?? e.localizedDescription)
            sendRefusal = SendRefusal(key: key, messageID: msg.id, draft: e.fields["draft"] ?? "", clearable: e.fields["clearable"])
            return .failed
        } catch let e as APIError where e.fields["delivered"] == "unknown" || e.code == OpReceipt.unknownCode || e.code == "op_id_reused" {
            // op_id_reused: this id went once with other words (Clear and Send's clear_draft, then a resend of the
            // waiting message without it); what became of that try is the op's to say, as for an unknown outcome.
            let reason = String(localized: "It may have reached the computer already. Check the chat before sending it again.")
            noteFailure(key, msg.id, reason)
            toast = Toast(reason, style: .error)
            changeSending(key, msg.id) { $0.mayHaveArrived = true }
            return .failed
        } catch where error.isOffline || error.isTimeout || error.isGap {
            return .waiting
        } catch let e as APIError where e.code == "dialog_open" {
            // A dialog holds the computer's terminal (#3752): nothing was typed. Say which one, and open the terminal
            // from here: answering at the computer is no way out for someone away from it.
            Haptics.attention()
            markRefused(key, msg.id, code: e.code)
            let head = e.fields["dialog"]?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let reason = head.isEmpty ? (e.shown ?? e.localizedDescription) : String(localized: "The terminal is waiting on “\(head)”.")
            noteFailure(key, msg.id, reason)
            toast = Toast(reason, style: .error, action: Toast.Action(title: String(localized: "Open terminal")) { [weak self] in
                self?.terminalAsk = key
            })
            return .failed
        } catch {
            // A dialog open, say. Without a word of delivery only on the first try: an earlier one without an answer may have gone.
            let refused = (error as? APIError)?.fields["delivered"] == "none"
            if refused || tries == 1 && error.typedNothing { markRefused(key, msg.id, code: (error as? APIError)?.code) }
            let mayHaveGone = InboxHandOffModel.mayHaveGone(error) || tries > 1 && !refused
            noteFailure(key, msg.id, mayHaveGone ? Self.mayHaveArrived : error.shown ?? error.localizedDescription)
            show(error)
            return .failed
        }
    }

    /// A kept send leaves the outbox for the row at once; the hub supplies its later status.
    func keptUndelivered(_ key: SessionKey, _ id: UUID, _ kept: UndeliveredMessage?) {
        chat(key).settleSendFeedback(id, state: SendOutcome.kept.state) // no Processing left hanging (`settleSend` finds no bubble)
        chat(key).pending.removeAll { $0.id == id }
        forgetEchoed(key, id)
        keptSends.insert(id)
        saveOutbox()
        guard let kept else { return }
        patchListedSession(key) { row in
            var list = row.undelivered ?? []
            if !list.contains(where: { $0.id == kept.id }) { list.append(kept) }
            row.undelivered = list
        }
    }

    func retryUndelivered(_ key: SessionKey, _ id: String, shown: HeldRetryOffer? = nil) async {
        await changeUndelivered(key, id, retry: true, target: shown?.target, offer: shown)
    }

    func deleteUndelivered(_ key: SessionKey, _ id: String, target: HeldActionTarget? = nil) async {
        await changeUndelivered(key, id, retry: false, target: target, offer: nil)
    }

    func isStoppingBackgroundUndelivered(_ key: SessionKey) -> Bool {
        stoppingBackgroundUndelivered.contains(key)
    }

    func stopBackgroundUndeliveredError(_ key: SessionKey) -> String? {
        stopBackgroundUndeliveredErrors[key]
    }

    /// Stops running background tasks/monitors for an assistant conversation on explicit owner action and delivers the
    /// queued message (#25101). Single-flight per conversation so repeated taps from bubble or banner never double-submit.
    func stopBackgroundTasksAndSend(_ key: SessionKey, _ id: String) async {
        guard let row = latest(key),
              let message = row.undelivered?.first(where: { $0.id == id }),
              message.isBackgroundBlocked,
              let client = api(key.group) else { return }
        guard !stoppingBackgroundUndelivered.contains(key),
              undeliveredActions[key, default: []].insert(id).inserted else { return }
        stoppingBackgroundUndelivered.insert(key)
        stopBackgroundUndeliveredErrors.removeValue(forKey: key)
        defer {
            stoppingBackgroundUndelivered.remove(key)
            undeliveredActions[key]?.remove(id)
            if undeliveredActions[key]?.isEmpty == true { undeliveredActions.removeValue(forKey: key) }
        }
        do {
            try await client.stopBackgroundTasksAndSend(key, message)
            patchListedSession(key) { row in
                guard var list = row.undelivered else { return }
                for i in list.indices where list[i].id == id || list[i].isBackgroundBlocked {
                    list[i].state = "waiting"
                    list[i].blocker = nil
                    list[i].backgroundTasks = nil
                    list[i].backgroundTasksCount = nil
                    list[i].error = nil
                }
                row.undelivered = list
            }
        } catch {
            if error.isCancellation { return }
            if error.isOffline { notDone(); return }
            if (error as? APIError)?.code == DemoText.code { toast = Toast(DemoText.notSent); return }
            let hasPendingQuestion = !interactions(for: key).isEmpty || latest(key)?.state == .needsYou
            let text = UndeliveredMessage.stopBackgroundTasksRefusalMessage(for: error, hasPendingQuestion: hasPendingQuestion)
            stopBackgroundUndeliveredErrors[key] = text
            toast = Toast(text, style: .error)
            Haptics.error()
        }
    }

    private func changeUndelivered(_ key: SessionKey, _ id: String, retry: Bool, target: HeldActionTarget?, offer: HeldRetryOffer?) async {
        // The existing guards below must see the restored receipt before another Retry or Delete can run.
        await waitForHeldRetryRestoration()
        guard let row = latest(key), let message = row.undelivered?.first(where: { $0.id == id }),
              !retry || message.canRetry, let client = api(key.group) else { return }
        if message.heldForComputer {
            guard let current = heldTarget(key, id, row: row), target == nil || target == current else { return }
            let currentOffer = HeldRetryOffer(current, message)
            guard !retry || (offer == nil || offer == currentOffer) && !heldRetryDisabled(currentOffer) else { return }
            await changeHeld(current, message, retry: retry, api: client.manager(current.manager))
            return
        }
        guard target == nil, undeliveredActions[key, default: []].insert(id).inserted else { return }
        defer {
            undeliveredActions[key]?.remove(id)
            if undeliveredActions[key]?.isEmpty == true { undeliveredActions.removeValue(forKey: key) }
        }
        do {
            if retry {
                try await client.retryUndelivered(key, message)
                patchListedSession(key) { row in
                    guard let i = row.undelivered?.firstIndex(of: message) else { return }
                    row.undelivered?[i].state = "waiting"
                    row.undelivered?[i].error = nil
                }
            } else {
                try await client.deleteUndelivered(key, message)
                patchListedSession(key) { $0.undelivered?.removeAll { $0.id == id } }
                if latest(key)?.undelivered?.contains(where: \.isBackgroundBlocked) != true {
                    stopBackgroundUndeliveredErrors.removeValue(forKey: key)
                }
            }
        } catch { show(error) }
    }

    private func changeHeld(_ target: HeldActionTarget, _ message: UndeliveredMessage, retry: Bool, api: APIClient) async {
        let key = target.session
        guard heldActionRequests.insert(target).inserted else { return }
        do {
            do {
                defer { heldActionRequests.remove(target) }
                if retry { try await api.retryUndelivered(key, message) }
                else { try await api.deleteUndelivered(key, message) }
            } catch let error as URLError where retry && (error.isTimeout || error.code == .networkConnectionLost) {
                // The manager may already have checked the chat. Reconcile its instruction before allowing another Retry.
            }
            let row = latest(key)
            let stillHere = heldTarget(key, target.id, row: row) == target
            if !retry {
                if stillHere { patchListedSession(key) { $0.undelivered?.removeAll { $0.id == target.id } } }
                updateHeldRetryReceipts { receipts in receipts.filter { $0.target != target } }
                return
            }
            guard let offer = HeldRetryOffer(target, message),
                  registry.hubs.contains(where: { $0.id == target.pairing && DeviceCredentialTrade.fingerprint($0.config.token) == target.credential })
            else { return }
            // The POST belongs to this pairing even if its chat is no longer showing. A push on this same
            // target may already have replaced or removed its instruction while the request was in flight.
            if stillHere, row?.undelivered?.first(where: { $0.id == target.id }).flatMap({ HeldRetryOffer(target, $0) }) != offer { return }
            updateHeldRetryReceipts { $0.union([offer]) }
            guard stillHere, let row else { return }
            // The lookup may lag a push about another device's actions. Update only the operation we asked about
            // and keep a change to that operation which landed during the read. A missing session can be temporary.
            let previous = row.undelivered?.first { $0.id == target.id }
            guard let fresh = try await api.sessionListDetail(key, title: row.title),
                  heldTarget(key, target.id, row: latest(key)) == target, heldRetryReceipts.contains(offer),
                  latest(key)?.undelivered?.first(where: { $0.id == target.id }) == previous else { return }
            let next = fresh.undelivered?.first { $0.id == target.id }
            guard next.flatMap({ HeldRetryOffer(target, $0) }) != offer else { return }
            patchListedSession(key) { row in
                guard let index = row.undelivered?.firstIndex(where: { $0.id == target.id }) else { return }
                if let next { row.undelivered?[index] = next }
                else { row.undelivered?.remove(at: index) }
            }
            updateHeldRetryReceipts { $0.subtracting([offer]) }
        } catch {
            if heldTarget(key, target.id, row: latest(key)) == target { show(error) }
        }
    }

    private func holdForEffort(_ key: SessionKey, _ id: UUID, effort: String) {
        changeSending(key, id) { $0.requiredEffort = effort }
    }

    func noteFailure(_ key: SessionKey, _ id: UUID, _ reason: String?) {
        changeSending(key, id) {
            $0.failure = reason
            if reason == nil { $0.failureCode = nil }
        }
    }

    /// The hub answered this message's id with a refusal it keeps: the next try goes with a new id (`retry`).
    private func markRefused(_ key: SessionKey, _ id: UUID, code: String? = nil) {
        changeSending(key, id) {
            $0.refused = true
            $0.failureCode = code
        }
    }

    /// The user chose Clear and Send: the node clears that draft (only if the box still shows it) and sends.
    func clearDraftAndSend(_ r: SendRefusal) {
        guard let msg = chat(r.key).pending.first(where: { $0.id == r.messageID }) else { return }
        retry(r.key, msg, clearDraft: r.clearable)
    }

    nonisolated private static let draftsName = "drafts"

    nonisolated static func savedDrafts(in folder: URL? = nil) -> [SessionKey: String] {
        let list = StateCache.load(draftsName, as: [SavedDraft].self, in: folder) ?? []
        return Dictionary(list.map { ($0.key, $0.text) }, uniquingKeysWith: { a, _ in a })
    }

    /// Writes drafts synchronously on the caller's background queue (`CacheWrites` only; never call on `@MainActor`).
    nonisolated static func saveDraftsNow(_ drafts: [SessionKey: String], in folder: URL? = nil) {
        let list = drafts.filter { !$0.value.isEmpty }.map { SavedDraft(key: $0.key, text: $0.value) }
        StateCache.saveNow(draftsName, list, in: folder)
    }

    func saveDrafts() {
        if !bootDraftsLoaded {
            pendingBootDraftsSave = true
            return
        }
        draftWriter.run { [weak self] in
            guard let self else { return }
            let name = Self.draftsName
            let list = self.drafts.filter { !$0.value.isEmpty }.map { SavedDraft(key: $0.key, text: $0.value) }
            let folder = self.stateFolder
            StateCache.saveIfChanged(name, list, in: folder)
        }
    }
}

/// Per-conversation observable draft state (#32101).
/// Keeps live draft text isolated to the editor leaf and active menus while exposing quantized boundary
/// flags (`isEmpty`, `hasText`, `hasSlashPrefix`, `hasMentionTrigger`, `isLoopDraft`, `isMainClearDraft`)
/// so outer composer chrome recomputes only when those boundaries transition, not on every keystroke.
@MainActor @Observable final class ComposerDraftState {
    private(set) var text: String
    private(set) var isEmpty: Bool
    private(set) var hasText: Bool
    private(set) var hasSlashPrefix: Bool
    private(set) var hasMentionTrigger: Bool
    private(set) var isLoopDraft: Bool
    private(set) var isMainClearDraft: Bool
    @ObservationIgnored private(set) var editGeneration: UInt64 = 0

    init(_ initial: String = "") {
        self.text = initial
        self.isEmpty = initial.isEmpty
        self.hasText = Self.hasSendableText(initial)
        let slash = initial.first == "/"
        self.hasSlashPrefix = slash
        self.hasMentionTrigger = initial.utf8.contains(UInt8(ascii: "@"))
        self.isLoopDraft = slash && LoopCommand.isDraft(initial)
        self.isMainClearDraft = Self.isMainClear(initial)
    }

    func sync(_ updated: String) {
        guard updated != text else { return }
        text = updated
        editGeneration &+= 1
        let nextEmpty = updated.isEmpty
        if isEmpty != nextEmpty { isEmpty = nextEmpty }
        let nextHasText = Self.hasSendableText(updated)
        if hasText != nextHasText { hasText = nextHasText }
        let nextSlash = updated.first == "/"
        if hasSlashPrefix != nextSlash { hasSlashPrefix = nextSlash }
        let nextMention = updated.utf8.contains(UInt8(ascii: "@"))
        if hasMentionTrigger != nextMention { hasMentionTrigger = nextMention }
        let nextLoop = nextSlash && LoopCommand.isDraft(updated)
        if isLoopDraft != nextLoop { isLoopDraft = nextLoop }
        let nextClear = Self.isMainClear(updated)
        if isMainClearDraft != nextClear { isMainClearDraft = nextClear }
    }

    nonisolated static func hasSendableText(_ text: String) -> Bool {
        guard let first = text.first else { return false }
        if !first.isWhitespace && !first.isNewline { return true }
        return !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    nonisolated private static func isMainClear(_ text: String) -> Bool {
        guard text.utf8.contains(UInt8(ascii: "/")) else { return false }
        return MainClearCommand.isCommand(text, attachments: 0)
    }
}

extension AppModel {
    nonisolated private static let contextsName = "composer-contexts"

    nonisolated static func savedContexts(in folder: URL? = nil) -> [SessionKey: [ContextRef]] {
        let list = StateCache.load(contextsName, as: [SavedContexts].self, in: folder) ?? []
        return Dictionary(list.map { ($0.key, $0.refs) }, uniquingKeysWith: { a, _ in a })
    }

    /// Writes contexts synchronously on the caller's background queue (`CacheWrites` only; never call on `@MainActor`).
    nonisolated static func saveContextsNow(_ contexts: [SessionKey: [ContextRef]], in folder: URL? = nil) {
        let list = contexts.filter { !$0.value.isEmpty }.map { SavedContexts(key: $0.key, refs: $0.value) }
        StateCache.saveNow(contextsName, list, in: folder)
    }

    func saveContexts() {
        if !bootDraftsLoaded {
            pendingBootContextsSave = true
            return
        }
        contextWriter.run { [weak self] in
            guard let self else { return }
            let name = Self.contextsName
            let list = self.composerContexts.filter { !$0.value.isEmpty }.map { SavedContexts(key: $0.key, refs: $0.value) }
            let folder = self.stateFolder
            StateCache.saveIfChanged(name, list, in: folder)
        }
    }

    nonisolated private static let commentsName = "composer-comments"

    nonisolated static func savedComments(in folder: URL? = nil) -> [SessionKey: [MessageComment]] {
        let list = StateCache.load(commentsName, as: [SavedComments].self, in: folder) ?? []
        return Dictionary(list.map { ($0.key, $0.comments) }, uniquingKeysWith: { a, _ in a })
    }

    /// Writes comments synchronously on the caller's background queue (`CacheWrites` only; never call on `@MainActor`).
    nonisolated static func saveCommentsNow(_ comments: [SessionKey: [MessageComment]], in folder: URL? = nil) {
        let list = comments.filter { !$0.value.isEmpty }.map { SavedComments(key: $0.key, comments: $0.value) }
        StateCache.saveNow(commentsName, list, in: folder)
    }

    func saveComments() {
        if !bootDraftsLoaded {
            pendingBootCommentsSave = true
            return
        }
        commentWriter.run { [weak self] in
            guard let self else { return }
            let name = Self.commentsName
            let list = self.composerComments.filter { !$0.value.isEmpty }.map { SavedComments(key: $0.key, comments: $0.value) }
            let folder = self.stateFolder
            StateCache.saveIfChanged(name, list, in: folder)
        }
    }

    /// Flushes any coalesced draft, quote, or comment persistence before leaving the foreground or terminating.
    /// If early edits/clears occurred before async boot draft load completed, snapshots the dirty state and dispatches
    /// the disk read, merge, and atomic write onto the serial `CacheWrites` queue (zero `@MainActor` disk I/O).
    func flushDraftCaches() {
        #if os(iOS)
        phoneChats.starterWriter.flush()
        #endif
        if !bootDraftsLoaded {
            guard pendingBootDraftsSave || pendingBootContextsSave || pendingBootCommentsSave else { return }
            enqueueEarlyBootComposerFlush()
            return
        }
        draftWriter.flush()
        contextWriter.flush()
        commentWriter.flush()
    }

    nonisolated static func marks(_ drafts: [SessionKey: String], _ contexts: [SessionKey: [ContextRef]],
                                  _ comments: [SessionKey: [MessageComment]] = [:]) -> Set<SessionKey> {
        Set(drafts.filter { ComposerDraftState.hasSendableText($0.value) }.keys)
            .union(contexts.filter { !$0.value.isEmpty }.keys)
            .union(comments.filter { !$0.value.isEmpty }.keys)
    }

    /// `draftMarks` from the drafts, quotes and comments, set only when it differs.
    func markDrafts() {
        #if DEBUG
        fullDraftMarkScans += 1
        #endif
        let now = Self.marks(drafts, composerContexts, composerComments)
        if now != draftMarks { draftMarks = now }
    }

    /// O(1) single-key `draftMarks` update for typing, avoiding full-dictionary scans on every keystroke.
    func updateDraftMark(for key: SessionKey) {
        let has = ComposerDraftState.hasSendableText(drafts[key] ?? "")
            || !(composerContexts[key] ?? []).isEmpty
            || !(composerComments[key] ?? []).isEmpty
        if has {
            if !draftMarks.contains(key) { draftMarks.insert(key) }
        } else {
            if draftMarks.contains(key) { draftMarks.remove(key) }
        }
    }
}

private nonisolated struct SavedComments: Codable, Sendable {
    var key: SessionKey
    var comments: [MessageComment]
}

private nonisolated struct SavedContexts: Codable, Sendable {
    var key: SessionKey
    var refs: [ContextRef]
}

private nonisolated struct SavedDraft: Codable, Sendable {
    var key: SessionKey
    var text: String
}

extension View {
    /// The alert for a send the computer refused because of a draft in its input box.
    func sendRefusalAlert(_ model: AppModel) -> some View {
        alert(String(localized: "There's Text in the Computer's Input Box"), isPresented: Binding(
            get: { model.sendRefusal != nil },
            set: { if !$0 { model.sendRefusal = nil } }
        ), presenting: model.sendRefusal) { r in
            if r.clearable != nil {
                Button("Clear and Send") { model.clearDraftAndSend(r); model.sendRefusal = nil }
            }
            Button("Not Now", role: .cancel) { model.sendRefusal = nil }
        } message: { r in
            let shown = r.draft.count > 200 ? String(r.draft.prefix(200)) + "…" : r.draft
            Text(r.clearable != nil
                 ? String(localized: "“\(shown)”\\nYour message wasn’t sent so it wouldn’t merge with this text. Clear it on the computer and send?")
                 : String(localized: "“\(shown)”\\nYour message wasn’t sent so it wouldn’t merge with this text. Deal with it on the computer, then tap the exclamation mark next to your message to resend."))
        }
    }
}

private extension Error {
    /// A send that ended so typed nothing, though it says nothing of delivery: a 4xx, by the hub's own rule (`ConvergeSendResult`;
    /// 408 is no answer), or a certificate this phone did not take, when nothing left it.
    var typedNothing: Bool {
        if let api = self as? APIError {
            return api.fields["delivered"] == nil && (400..<500).contains(api.status) && api.status != 408
        }
        let error = self as NSError
        return error.domain == NSURLErrorDomain
            && [NSURLErrorServerCertificateUntrusted, NSURLErrorServerCertificateHasBadDate, NSURLErrorServerCertificateHasUnknownRoot,
                NSURLErrorServerCertificateNotYetValid].contains(error.code)
    }
}
