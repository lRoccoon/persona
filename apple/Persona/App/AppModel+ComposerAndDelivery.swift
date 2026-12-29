import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit

extension AppModel {
    /// Loads persisted drafts, contexts, and comments once off the main thread on production boot, merging into any
    /// early edits/clears/group removals made before disk I/O finishes without overwriting untouched disk entries.
    func loadComposerDraftsAsync() {
        guard !bootDraftsLoaded else { return }
        let folder = stateFolder
        #if DEBUG
        let onDiskRead = onBootDraftsDiskReadForTests
        #endif
        CacheWrites.enqueue { [weak self] in
            #if DEBUG
            onDiskRead?(Thread.isMainThread)
            #endif
            let drafts = AppModel.savedDrafts(in: folder)
            let contexts = AppModel.savedContexts(in: folder)
            let comments = AppModel.savedComments(in: folder)
            Task { @MainActor [weak self] in
                self?.applyLoadedComposerDrafts(drafts: drafts, contexts: contexts, comments: comments)
            }
        }
    }

    /// Snapshots early in-memory composer edits/tombstones on `@MainActor` and performs the disk read, merge,
    /// and atomic write in-place on the serial `CacheWrites` queue (zero `@MainActor` disk I/O, FIFO-ordered with
    /// both `loadComposerDraftsAsync()` and subsequent debounced saves).
    func enqueueEarlyBootComposerFlush() {
        guard !bootDraftsLoaded, !bootResetAllDrafts else { return }
        let folder = stateFolder
        let needDrafts = pendingBootDraftsSave
        let needContexts = pendingBootContextsSave
        let needComments = pendingBootCommentsSave
        guard needDrafts || needContexts || needComments else { return }
        let earlyDrafts = draftStorage
        let earlyContexts = composerContexts
        let earlyComments = composerComments
        let touchedDrafts = bootDraftsTouched
        let touchedContexts = bootContextsTouched
        let touchedComments = bootCommentsTouched
        let clearedGroups = bootClearedGroups
        #if DEBUG
        let onDiskRead = onBootDraftsDiskReadForTests
        #endif
        CacheWrites.enqueue { [weak self] in
            #if DEBUG
            onDiskRead?(Thread.isMainThread)
            #endif
            let diskDrafts = AppModel.savedDrafts(in: folder)
            let diskContexts = AppModel.savedContexts(in: folder)
            let diskComments = AppModel.savedComments(in: folder)

            if needDrafts {
                var merged = earlyDrafts
                for (key, text) in diskDrafts
                where !clearedGroups.contains(key.group) && !touchedDrafts.contains(key) && merged[key] == nil && !text.isEmpty {
                    merged[key] = text
                }
                AppModel.saveDraftsNow(merged, in: folder)
            }
            if needContexts {
                var merged = earlyContexts
                for (key, refs) in diskContexts
                where !clearedGroups.contains(key.group) && !touchedContexts.contains(key) && merged[key] == nil && !refs.isEmpty {
                    merged[key] = refs
                }
                AppModel.saveContextsNow(merged, in: folder)
            }
            if needComments {
                var merged = earlyComments
                for (key, list) in diskComments
                where !clearedGroups.contains(key.group) && !touchedComments.contains(key) && merged[key] == nil && !list.isEmpty {
                    merged[key] = list
                }
                AppModel.saveCommentsNow(merged, in: folder)
            }

            Task { @MainActor [weak self] in
                self?.applyLoadedComposerDrafts(drafts: diskDrafts, contexts: diskContexts, comments: diskComments)
            }
        }
        CacheWrites.hurry()
    }

    func applyLoadedComposerDrafts(
        drafts: [SessionKey: String],
        contexts: [SessionKey: [ContextRef]],
        comments: [SessionKey: [MessageComment]]
    ) {
        guard !bootDraftsLoaded, !bootResetAllDrafts else { return }
        let touchedDrafts = bootDraftsTouched
        let touchedContexts = bootContextsTouched
        let touchedComments = bootCommentsTouched
        let clearedGroups = bootClearedGroups
        let needDraftSave = pendingBootDraftsSave
        let needContextSave = pendingBootContextsSave
        let needCommentSave = pendingBootCommentsSave

        bootDraftsTouched.removeAll()
        bootContextsTouched.removeAll()
        bootCommentsTouched.removeAll()
        bootClearedGroups.removeAll()
        pendingBootDraftsSave = false
        pendingBootContextsSave = false
        pendingBootCommentsSave = false

        mergingBootDrafts = true
        var changed = false
        for (key, text) in drafts
        where !clearedGroups.contains(key.group) && !touchedDrafts.contains(key) && draftStorage[key] == nil && !text.isEmpty {
            draftStorage[key] = text
            draftCells[key]?.sync(text)
            changed = true
        }
        for (key, refs) in contexts
        where !clearedGroups.contains(key.group) && !touchedContexts.contains(key) && composerContexts[key] == nil && !refs.isEmpty {
            composerContexts[key] = refs
            changed = true
        }
        for (key, list) in comments
        where !clearedGroups.contains(key.group) && !touchedComments.contains(key) && composerComments[key] == nil && !list.isEmpty {
            composerComments[key] = list
            changed = true
        }
        mergingBootDrafts = false
        bootDraftsLoaded = true
        if changed { markDrafts() }

        if needDraftSave {
            saveDrafts()
            draftWriter.flush()
        }
        if needContextSave {
            saveContexts()
            contextWriter.flush()
        }
        if needCommentSave {
            saveComments()
            commentWriter.flush()
        }
    }



    var drafts: [SessionKey: String] {
        get { draftStorage }
        set {
            if !bootDraftsLoaded { bootDraftsTouched.formUnion(newValue.keys); bootDraftsTouched.formUnion(draftStorage.keys) }
            draftStorage = newValue
            for (key, cell) in draftCells {
                cell.sync(newValue[key] ?? "")
            }
            saveDrafts()
            markDrafts()
        }
    }

    /// Per-conversation observable draft state; read by `Composer` boundary flags and editor leaves.
    func draftState(_ key: SessionKey) -> ComposerDraftState {
        if let cell = draftCells[key] { return cell }
        let cell = ComposerDraftState(draftStorage[key] ?? "")
        draftCells[key] = cell
        return cell
    }

    #if os(iOS)
    /// Only on replacement of the account in a still-named group. The ordinary editing path stays per key.
    func takePhoneInputs(in group: String) -> PhoneChatResume.SavedInputs {
        if !bootDraftsLoaded {
            bootClearedGroups.insert(group)
            pendingBootDraftsSave = true
            pendingBootContextsSave = true
            pendingBootCommentsSave = true
        }
        let leaving = PhoneChatResume.SavedInputs(drafts: drafts.filter { $0.key.group == group },
                                                   contexts: composerContexts.filter { $0.key.group == group },
                                                   comments: composerComments.filter { $0.key.group == group })
        draftCells = draftCells.filter { $0.key.group != group }
        heldAttachments = heldAttachments.filter { $0.key.group != group }
        composerInbox = composerInbox.filter { $0.key.group != group }
        if !leaving.drafts.isEmpty { drafts = drafts.filter { $0.key.group != group } }
        if !leaving.contexts.isEmpty { composerContexts = composerContexts.filter { $0.key.group != group } }
        if !leaving.comments.isEmpty { composerComments = composerComments.filter { $0.key.group != group } }
        flushDraftCaches()
        return leaving
    }

    func restorePhoneInputs(_ saved: PhoneChatResume.SavedInputs, group: String, excluding edited: Set<SessionKey>) {
        func eligible(_ key: SessionKey) -> Bool {
            key.group == group && !edited.contains(key) && !isDeletedConversation(key) && !draftMarks.contains(key)
        }
        let text = saved.drafts.filter { eligible($0.key) }
        let refs = saved.contexts.filter { eligible($0.key) }
        let notes = saved.comments.filter { eligible($0.key) }
        if !text.isEmpty { drafts.merge(text) { current, _ in current } }
        if !refs.isEmpty { composerContexts.merge(refs) { current, _ in current } }
        if !notes.isEmpty { composerComments.merge(notes) { current, _ in current } }
    }
    #endif

    /// Hot-path single-key draft mutation: syncs only `key`'s cell, updates `draftMarks` in O(1),
    /// and coalesces disk persistence without scanning all drafts (#32101).
    func setDraft(_ text: String, for key: SessionKey) {
        if !bootDraftsLoaded {
            bootDraftsTouched.insert(key)
            pendingBootDraftsSave = true
        }
        #if os(iOS)
        phoneChats.noteTyping(in: key)
        #endif
        let existing = draftStorage[key]
        if text.isEmpty {
            guard existing != nil else { return }
            draftStorage.removeValue(forKey: key)
        } else {
            guard existing != text else { return }
            draftStorage[key] = text
        }
        draftCells[key]?.sync(text)
        updateDraftMark(for: key)
        saveDrafts()
    }

    /// Updates composer contexts while recording explicit clears even before async boot draft load completes.
    func setComposerContexts(_ refs: [ContextRef], for key: SessionKey) {
        if !bootDraftsLoaded {
            bootContextsTouched.insert(key)
            pendingBootContextsSave = true
        }
        composerContexts[key] = refs.isEmpty ? nil : refs
    }

    /// Updates composer comments while recording explicit clears even before async boot draft load completes.
    func setComposerComments(_ comments: [MessageComment], for key: SessionKey) {
        if !bootDraftsLoaded {
            bootCommentsTouched.insert(key)
            pendingBootCommentsSave = true
        }
        composerComments[key] = comments.isEmpty ? nil : comments
    }

    /// Clears all persisted composer state immediately (e.g. `-openDraftsFresh`), superseding any pending async boot load.
    func clearAllComposerDrafts() {
        bootResetAllDrafts = true
        bootDraftsLoaded = true
        bootDraftsTouched.removeAll()
        bootContextsTouched.removeAll()
        bootCommentsTouched.removeAll()
        bootClearedGroups.removeAll()
        pendingBootDraftsSave = false
        pendingBootContextsSave = false
        pendingBootCommentsSave = false
        drafts = [:]
        composerContexts = [:]
        composerComments = [:]
    }

    /// A child's unsent text belongs to the parent page. A parent that already has a draft keeps it.
    func moveDraft(from: SessionKey, to: SessionKey) {
        let text = draftStorage[from] ?? ""
        guard !text.isEmpty, (draftStorage[to] ?? "").isEmpty else { return }
        setDraft(text, for: to)
        setDraft("", for: from)
    }

    /// The chat's composer's photos, videos and file uploads, made the first time it asks.
    func composerAttachments(_ key: SessionKey) -> ComposerAttachments {
        if let held = heldAttachments[key] { return held }
        let held = ComposerAttachments()
        heldAttachments[key] = held
        return held
    }


    func starterDraft(_ page: String) -> StarterDraft {
        #if os(iOS)
        if usesPhoneChats, let scope = phoneChats.scope, page.isEmpty {
            return phoneChats.starter(in: scope, folder: stateFolder)
        }
        #endif
        let scope = page.isEmpty ? assistantManagerID.map { "assistant:" + $0 } ?? page : page
        let key = hubGroup + "/" + scope
        if let draft = starterDrafts[key] { return draft }
        let draft = StarterDraft()
        starterDrafts[key] = draft
        return draft
    }


    func healthReportUploads() -> FileUploads {
        if let held = healthReports[hubGroup] { return held }
        let held = FileUploads()
        healthReports[hubGroup] = held
        return held
    }

    /// Snapshot fields required by the runtime's queue edit guard: Codex always binds `expected_queue`, and any session
    /// with `queued_unconfirmed` entries binds both `expected_queue` and `expected_unconfirmed` (#31848, #32222).
    nonisolated static func queueEditGuard(for session: Session, ownQueue: [String]) -> (expectedQueue: [String]?, expectedUnconfirmed: [Int]?) {
        let unconfirmed = session.unconfirmedQueuedIndexes
        let expectedUnconfirmed = unconfirmed.isEmpty ? nil : unconfirmed
        let expectedQueue = (session.isCodex || expectedUnconfirmed != nil) ? ownQueue : nil
        return (expectedQueue, expectedUnconfirmed)
    }

    /// Edit or delete one queued message: everything is pulled back out of claude and the others re-queued. One taken
    /// back to edit goes into the composer as it was written (#3022), not as the text Claude's queue keeps of it.
    func editQueued(_ key: SessionKey, index: Int, delete: Bool) async {
        guard allowSend(key), let api = api(key.group), let session = session(key), let queue = session.queued,
              queue.indices.contains(index), index < session.ownQueuedCount else { return }
        let ownQueue = Array(queue.prefix(session.ownQueuedCount))
        let guardSnapshot = Self.queueEditGuard(for: session, ownQueue: ownQueue)
        do {
            let response = try await api.editQueue(
                key,
                keep: queue.indices.filter { $0 < session.ownQueuedCount && $0 != index },
                expectedQueue: guardSnapshot.expectedQueue,
                expectedUnconfirmed: guardSnapshot.expectedUnconfirmed
            )
            let pulled = response.queue
            let taken = pulled.indices.contains(index) ? pulled[index] : nil
            // A Persona hub returns its photos with the queue. An Agent queue has only text, so use this phone's outbox.
            let local = taken.flatMap { t in chat(key).pending.first { $0.state == .sent && PendingMessage.same(t, $0.text) } }?.images ?? []
            let sent = response.images.flatMap { images in images.indices.contains(index) ? images[index] : nil } ?? local
            // The one taken out will not reach the transcript: its sent bubble goes now, not when the turn ends.
            if let taken, chat(key).pulledBack(taken) { saveOutbox() }
            var outcome = (left: 0, unpreviewable: 0)
            if !delete, let taken {
                outcome = await restoreQueued(key, QueuedDraft(taken, photoCount: sent.count), sent: sent,
                                              preservePayloads: response.images != nil)
            }
            Haptics.success()
            if outcome.unpreviewable > 0 {
                toast = Toast(String(localized: "Moved back to the input box. \(outcome.unpreviewable) photos could not be previewed; their original data is kept."), style: .info)
            } else {
                toast = outcome.left > 0
                    ? Toast(String(localized: "Moved back to the input box. \(outcome.left) attachments couldn't be put back and stay in the message as text."), style: .info)
                    : Toast(delete ? String(localized: "Removed from the queue") : String(localized: "Moved back to the input box. Edit it and send again."), style: .success)
            }
        } catch {
            show(error)
        }
    }

    /// A queued message taken back to edit (#3022): its words under what the box holds, its photos (the ones this phone
    /// sent, else read from the conversation's machine by their paths), videos and quotes back in their bars. A pathful
    /// photo that can't be had, or doesn't fit beside the ones already in the box, leaves its path in the words (a video
    /// its tag). A pathless Persona photo stays in the composer even past the picker's cap, and an unreadable preview
    /// keeps its original payload: nothing is silently lost. Returns the text fallbacks and unreadable preview counts.
    func restoreQueued(_ key: SessionKey, _ draft: QueuedDraft, sent: [ImagePayload],
                       preservePayloads: Bool) async -> (left: Int, unpreviewable: Int) {
        let held = composerAttachments(key)
        // Each photo with its path on the machine (the outbox's in the order they went, as the paths are).
        var photos: [(path: String?, photo: (UIImage, ImagePayload))] = []
        var left: [String] = []
        var copies: [(UIImage, ImagePayload)] = []
        var unpreviewable = 0
        for payload in sent {
            if let photo = await Self.composerPhoto(payload) {
                copies.append(photo)
            } else if preservePayloads {
                copies.append((UIImage(), payload))
                unpreviewable += 1
            }
        }
        if copies.count >= draft.imagePaths.count {
            photos = copies.enumerated().map { (draft.imagePaths.indices.contains($0.offset) ? draft.imagePaths[$0.offset] : nil, $0.element) }
        } else { // sent from elsewhere, or its copy here is gone
            for path in draft.imagePaths {
                if let photo = await machinePhoto(key, path) { photos.append((path, photo)) } else { left.append(path) }
            }
        }
        let room = imageLimits(key).roomLeft(holding: held.images.count)
        let overflow = photos.dropFirst(room)
        left += overflow.compactMap(\.path)
        held.images += photos.prefix(room).map(\.photo)
        // A hub photo has no machine path to leave as text. Keep it visible; `sendNow` still holds the hub's count.
        held.images += overflow.filter { $0.path == nil }.map(\.photo)
        left += held.videos.restore(draft.files.filter(\.playable)).map(\.xml)
        left += held.files.restore(draft.files.filter { !$0.playable }).map(\.xml)
        if !draft.contexts.isEmpty { composerContexts[key] = (composerContexts[key] ?? []) + draft.contexts }
        let words = ([draft.text] + left).filter { !$0.isEmpty }.joined(separator: "\n")
        if !words.isEmpty {
            let current = drafts[key] ?? ""
            drafts[key] = current.isEmpty ? words : current + "\n" + words
        }
        return (left.count, unpreviewable)
    }

    /// A photo as the composer holds it, from the bytes a message carried: decoded off the main actor and no larger than
    /// a picked one (`MessagePhotos.maxSide`), as `LarkMedia` decodes (docs/apple/performance.md, P8).
    static func composerPhoto(_ payload: ImagePayload) async -> (UIImage, ImagePayload)? {
        let side = MessagePhotos.maxSide
        let image = await Task.detached(priority: .userInitiated) {
            Data(base64Encoded: payload.data).flatMap { LarkMedia.decode($0, maxPixel: side) }
        }.value
        return image.map { ($0, payload) }
    }

    /// A photo a message carried, read back from the conversation's machine.
    func machinePhoto(_ key: SessionKey, _ path: String) async -> (UIImage, ImagePayload)? {
        guard let api = api(key.group), let file = try? await api.file(machine: key.machineID, path: path, cwd: nil) else { return nil }
        let mime = file.mime ?? "image/jpeg"
        if let data = file.data, let photo = await Self.composerPhoto(ImagePayload(mime: mime, data: data)) { return photo }
        // A big one comes described, its bytes from the download.
        guard let bytes = try? await api.fileBytes(machine: key.machineID, path: path, cwd: nil) else { return nil }
        return await Self.composerPhoto(ImagePayload(mime: mime, data: bytes.base64EncodedString()))
    }

    /// Moves a queued message one place up or down (#6088): the queue is pulled back and re-queued in the new order.
    func moveQueued(_ key: SessionKey, index: Int, by step: Int) async {
        guard allowSend(key), let api = api(key.group), let session = session(key), let queue = session.queued,
              let keep = QueueOrder.moved(count: session.ownQueuedCount, index: index, by: step) else { return }
        let ownQueue = Array(queue.prefix(session.ownQueuedCount))
        let guardSnapshot = Self.queueEditGuard(for: session, ownQueue: ownQueue)
        do {
            _ = try await api.editQueue(
                key,
                keep: keep,
                expectedQueue: guardSnapshot.expectedQueue,
                expectedUnconfirmed: guardSnapshot.expectedUnconfirmed
            )
            Haptics.tap()
        } catch {
            show(error)
        }
    }


    /// Whether the owner can promote kept quiet or deferred relays in `key` to delivery right now.
    /// Matches Web (`QueuePanel.tsx`) and HarmonyOS (`RelayDelivery.ets`): assistant conversation,
    /// owner-editable, online, not compacting, not demo, and at least one quiet or deferred relay waiting.
    func canDeliverQueuedRelays(_ key: SessionKey) -> Bool {
        guard !isDemo, isLive(key.group), let session = session(key) else { return false }
        return Self.canDeliverQueuedRelays(session: session, compactionInFlight: compactionRequests[key] != nil)
    }

    nonisolated static func canDeliverQueuedRelays(session: Session, compactionInFlight: Bool = false) -> Bool {
        guard session.assistant,
              session.canSend,
              session.archived != true,
              session.deleted != true,
              session.guest != true,
              session.origin != "aside",
              session.compaction?.state != .running,
              !compactionInFlight,
              let queued = session.queued,
              session.ownQueuedCount < queued.count else { return false }
        return queued.dropFirst(session.ownQueuedCount).contains { QueuedRelay($0)?.noWake == true }
    }

    /// Promotes kept quiet or deferred relays in an assistant conversation to delivery without manufacturing an owner
    /// message (`POST /api/v1/assistant/conversations/{id}/relays/deliver`). Guarded per conversation against double
    /// submission, leaves queued rows untouched until the hub projects the update, and suppresses late feedback after a
    /// conversation switch.
    func deliverQueuedRelays(_ key: SessionKey) async {
        guard !deliveringRelays.contains(key), canDeliverQueuedRelays(key), let api = api(key.group) else { return }
        let startedGeneration = visibleSessionGeneration
        let startedVisible = visibleSession
        deliveringRelays.insert(key)
        defer { deliveringRelays.remove(key) }
        let isSameConversation = { [weak self] () -> Bool in
            guard let self else { return false }
            return self.visibleSession == key
                && self.visibleSessionGeneration == startedGeneration
                && startedVisible == key
        }
        do {
            let reply = try await api.deliverQueuedRelays(key.sessionID)
            guard isSameConversation() else { return }
            if reply.queuedCount > 0 {
                Haptics.success()
                toast = Toast(String(localized: "Queued \(reply.queuedCount) messages for delivery. [Queue Strip]"), style: .success)
            } else {
                toast = Toast(String(localized: "No messages were waiting for delivery. [Queue Strip]"), style: .info)
            }
        } catch {
            guard isSameConversation() else { return }
            if (error as? APIError)?.code == DemoText.code {
                toast = Toast(DemoText.notSent)
                return
            }
            Haptics.error()
            toast = Toast(String(localized: "Couldn't queue messages for delivery. Try again. [Queue Strip]"), style: .error)
        }
    }


    /// Gives the agent its queued messages now instead of at its next tool boundary (#6088).
    /// Skips dispatching when every own queued entry is delivery-unconfirmed (#32222) so Send Now never triggers
    /// `"Result unconfirmed"`; mixed queues dispatch to the runtime which skips unconfirmed entries.
    func sendQueuedNow(_ key: SessionKey, stopBackground: Bool = false) async {
        guard allowSend(key), let api = api(key.group), session(key)?.hasSendableQueued == true else { return }
        do {
            try await api.sendQueuedNow(key, stopBackground: stopBackground)
            if pendingBackgroundSendNow == key { pendingBackgroundSendNow = nil }
            Haptics.success()
            toast = Toast(String(localized: "Sent to the agent now [Queue Strip]"), style: .success)
        } catch let err as APIError where err.status == 409 {
            let reason = err.fields["reason"] ?? err.fields["code"] ?? ""
            if reason == "background_tasks", !stopBackground {
                pendingBackgroundSendNow = key
                return
            }
            if reason == "nothing_queued" {
                await refresh()
                return
            }
            show(err)
        } catch {
            show(error)
        }
    }


    /// An older hub omits this setting. Never borrow a different hub's or manager's preference.
    func followUpPreference(for row: Session) -> Bool? {
        let settings = row.group == (hub?.group ?? "") ? assistantConfig : heldAssistant(row.group)
        guard !row.assistant || row.manager == nil || row.manager == settings?.manager else { return nil }
        return settings?.interjectBackground
    }

    /// Check live guards before the first dispatch. The hub binds even an omitted steer to the operation ID.
    func followUpSteer(_ key: SessionKey, text: String, choice: Bool? = nil) -> Bool? {
        guard let row = latest(key), row.canSend, text != "/clear", text != "/compact",
              let preference = followUpPreference(for: row) else { return nil }
        if row.state == .needsYou || row.status == .blocked || row.pendingInteractions > 0 ||
            row.pendingSwitch != nil || row.switching == true || row.bypassPending ||
            row.compaction?.state == .running || compactionRequests[key] != nil || sessionRegistry.hasLiveCompaction(key) ||
            row.undelivered?.contains(where: \.isBackgroundBlocked) == true ||
            !(interactionStore.interactionsBySession[key]?.isEmpty ?? true) {
            return false
        }
        guard row.state == .working, !row.backgroundWaiting, !row.backgroundWorking, row.ownQueuedCount == 0 else { return nil }
        if row.assistant {
            if row.guest == true || row.origin == "inbox" { return nil }
            if let launcher = assistantLaunchers[key], launcher != row.launcher { return nil }
            if let model = assistantModels[key], model != row.model && model != row.requestedModel { return nil }
        }
        return choice ?? preference
    }

    /// Check at dispatch time too: capabilities can change while a menu or outbox bubble is on screen.
    func allowSend(_ key: SessionKey, forMessage: Bool = false) -> Bool {
        guard let s = session(key) else { return false }
        guard s.canSend, !s.isHealth || link(key.group)?.loadsHealth == true else {
            toast = Toast(s.sourceSubtitle ?? String(localized: "This session is view-only"), style: .error)
            return false
        }
        if forMessage, let away = offlineAgent(s), !away.canHold {
            toast = Toast(away.line, style: .error)
            return false
        }
        return true
    }

    /// Puts the message on screen immediately and sends it in the background; a failure marks it for retry. Returns whether
    /// the send was accepted, so a composer clears only then (a refusal must leave everything typed or restored in place).
    @discardableResult
    /// via: how the app wrote it when the user did not type it (`APIClient.MessageVia`).
    func sendNow(_ key: SessionKey, text: String, images: [ImagePayload] = [], via: APIClient.MessageVia? = nil,
                 isOwnerComposer: Bool = false) -> Bool {
        guard allowSend(key, forMessage: true) else { return false }
        // Take-back can retain pathless hub photos past the picker's cap; the person removes some before sending.
        let limits = imageLimits(key)
        guard images.count <= limits.perMessage else {
            toast = Toast(String(localized: "Up to \(limits.perMessage) at a time"), style: .error)
            return false
        }
        var msg = PendingMessage(text: text, images: images)
        msg.dispatched = false
        msg.via = via
        if via == nil { msg.steer = followUpSteer(key, text: text) }
        // A steer stays in the transcript. Preserve the old queue prediction when the hub omits the setting.
        if msg.steer == false || (msg.steer == nil && session(key)?.status.isActive == true) { msg.queuedMode = true }
        let store = chat(key)
        msg.requiredEffort = effortRequests[key] ?? latest(key)?.pendingEffort
            ?? store.pending.first(where: {
                $0.requiredEffort != nil && ($0.state == .waiting || $0.state == .sending)
            })?.requiredEffort
        if msg.requiredEffort != nil { msg.state = .waiting }
        #if canImport(PersonaAgentSwitch)
        _ = applySwitchPlan(to: &msg, key: key, isOwnerComposer: isOwnerComposer)
        #endif
        store.pending.append(msg)
        // On its way to the disk before this turn of the main thread ends. A request, if one goes now, starts in a later one,
        // after the screen was drawn anew, and writes the message once more as dispatched (`pendingDelivery`).
        saveSent()
        Haptics.tap()
        if msg.state == .waiting { flushOutbox() } else { deliver(key, msg) }
        return true
    }

    /// Sends /clear to a herdr pane's claude and waits for the pane to show up under its new session id (Claude Code
    /// starts a new transcript; the node follows the pane, sessions.go). Returns the new session, nil if it did not
    /// appear within 20 seconds.
    func clearContext(_ key: SessionKey) async -> SessionKey? {
        guard let pane = session(key)?.paneID, await send(key, text: "/clear") else { return nil }
        for _ in 0..<40 {
            try? await Task.sleep(for: .milliseconds(500))
            if let s = sessionsByMachine[key.machineRef]?.first(where: { $0.paneID == pane && $0.sessionID != key.sessionID && $0.state.isLive }) {
                return s.key
            }
        }
        toast = Toast(String(localized: "Sent /clear. Open the new session from the list once it appears."), style: .info)
        return nil
    }

    func retry(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil) {
        guard allowSend(key, forMessage: true) else { return }
        let store = chat(key)
        guard let i = store.pending.firstIndex(where: { $0.id == msg.id }) else { return }
        // The hub is asked first, now. One whose bubble says that it may have gone is asked about below: this tap is the answer.
        if store.pending[i].wordsSeen == true, store.pending[i].state == .waiting || store.pending[i].mayHaveArrived != true {
            store.pending[i].state = .waiting
            store.pending[i].stalledSince = nil
            flushOutbox()
            return
        }
        guard store.pending[i].mayHaveArrived == true else {
            let retryingEffort = store.pending[i].state == .failed && store.pending[i].requiredEffort != nil
            if retryingEffort {
                // An explicit resend follows the current effort. sendPending still waits if a new change is pending.
                store.pending[i].requiredEffort = nil
                store.pending[i].failure = nil
                store.pending[i].stalledSince = nil
            }
            store.pending[i].state = .sending
            let refused = store.pending[i].refused == true
            if refused {
                // Refused with nothing typed: under its old id the hub would answer that refusal again without asking
                // the computer, and Clear and Send's clear_draft would be another op on a used id (op_id_reused).
                // Saved before it goes: an app killed meanwhile sends it again under the id it went with.
                store.pending[i].renewAfterRefusal()
                #if canImport(PersonaAgentSwitch)
                rebindSwitchIntentForRotatedID(&store.pending[i])
                #endif
            }
            let retryingSwitch = !refused && store.pending[i].switchDispatched != true && (store.pending[i].switchIntent != nil || store.pending[i].waitsForSwitch == true)
            if retryingSwitch {
                store.pending[i].switchIntent = nil
                store.pending[i].waitsForSwitch = nil
                store.pending[i].failure = nil
                store.pending[i].stalledSince = nil
                #if canImport(PersonaAgentSwitch)
                _ = applySwitchPlan(to: &store.pending[i], key: key, isOwnerComposer: store.pending[i].via == nil)
                #endif
            }
            if refused || retryingEffort || retryingSwitch { saveOutbox() }
            if store.pending[i].state == .waiting { flushOutbox() } else { deliver(key, store.pending[i], clearDraft: clearDraft) }
            return
        }
        chat(key).pending[i].state = .sending
        chat(key).beginSendFeedback(chat(key).pending[i])
        Task {
            // First ask the hub what became of the old id (`GET /api/v1/ops/{id}`): done means it went, and a resend
            // would type it twice; pending means the first try is still running: the same id again waits for its
            // answer. Anything else (failed, still unknown, no receipt) is the user's call, which they made: as a new
            // message (the old id would be answered from its first try). No answer is none of these: it stays failed under
            // its old id. It went under a new one, and both arrived.
            let answer: String?
            do { answer = try await api(key.group)?.opRecord(msg.id) } catch {
                answer = nil
                show(error)
            }
            guard let j = chat(key).pending.firstIndex(where: { $0.id == msg.id }) else {
                settleSend(key, msg.id, .waiting) // its words came into the chat meanwhile: checked as any other (`settleEchoed`)
                return
            }
            guard let state = answer else {
                settleSend(key, msg.id, .failed)
                return
            }
            if state == "done" {
                chat(key).pending[j].mayHaveArrived = nil
                agentSwitch.noteSendEchoed(key, id: msg.id)
                settleSend(key, msg.id, .sent)
                return
            }
            if state == "pending" {
                chat(key).pending[j].mayHaveArrived = nil
                deliver(key, chat(key).pending[j], clearDraft: clearDraft)
                return
            }
            agentSwitch.clearUncertainSending(key, id: msg.id)
            chat(key).pending[j].id = UUID()
            chat(key).pending[j].mayHaveArrived = nil
            chat(key).pending[j].wordsSeen = nil
            #if canImport(PersonaAgentSwitch)
            rebindSwitchIntentForRotatedID(&chat(key).pending[j])
            #endif
            saveOutbox()
            deliver(key, chat(key).pending[j], clearDraft: clearDraft)
        }
    }

    /// Deletes a message only on this phone (`PendingMessage.onlyHere`: failed, or waiting for the network), from its
    /// mark's menu or its long press: the bubble and its outbox entry go and nothing is sent. Undo in the toast puts it
    /// back where it was (#4626).
    func discard(_ key: SessionKey, _ msg: PendingMessage) {
        let store = chat(key)
        guard let i = store.pending.firstIndex(where: { $0.id == msg.id }) else { return }
        // As it is now, not as the menu saw it: one the outbox started sending since may be arriving, and stays
        // (#8171: it went out with its bubble gone, and Undo put it back sending, which nothing settled).
        guard store.pending[i].onlyHere else {
            toast = Toast(String(localized: "It's already being sent, so it can't be stopped."))
            return
        }
        let gone = store.pending.remove(at: i)
        agentSwitch.clearUncertainSending(key, id: gone.id) // one that went with an Agent switch held up those after it
        saveOutbox()
        toast = .messageDeleted { [weak self] in self?.undoDiscard(key, gone, at: i) }
    }

    /// `discard`'s Undo: the message comes back as it was, where it was; a waiting one goes out once the app is
    /// connected. Not when its transcript copy came in meanwhile (one that may have arrived after all).
    func undoDiscard(_ key: SessionKey, _ msg: PendingMessage, at i: Int) {
        let store = chat(key)
        guard !store.pending.contains(where: { $0.id == msg.id }),
              !store.items.contains(where: { PendingMessage.tied($0, to: msg.id) == true }) else { return }
        store.pending.insert(msg, at: min(i, store.pending.count))
        saveSent()
        if msg.state == .waiting { flushOutbox() }
    }

    func deliver(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil) {
        chat(key).beginSendFeedback(msg)
        Task {
            // The hub is out of reach: the message waits (clock, Sends when connected) instead of failing after a timeout.
            let socket = socket(key.group)
            // A socket that dropped a moment ago (a hub restart) is coming back: send, it keeps trying through the gap.
            // An in-place edit Phase-2 retry (`editGroupID != nil`) also attempts HTTP delivery directly so it never
            // requires a socket handshake to retry an already-rewound message.
            let outcome: SendOutcome = (socket?.takesWrites == true || msg.editGroupID != nil)
                ? await sendPending(key, msg, clearDraft: clearDraft) : .waiting
            settleSend(key, msg.id, outcome)
            if outcome == .sent, msg.editGroupID != nil {
                Task { await refreshBranchOverlay(key) }
            }
        }
    }
    enum DirectSendRetryKey: Hashable {
        case message(SessionKey, String, [String])
        case explicit(UUID)
    }

    struct DirectSend {
        let id: UUID
        let delivery: FollowUpDelivery
    }


    func sendDirect(_ api: APIClient, _ key: SessionKey, text: String, images: [ImagePayload] = [],
                            launcher: String? = nil, model: String? = nil, clientMsgID: UUID? = nil) async throws {
        let retryKey = clientMsgID.map(DirectSendRetryKey.explicit) ?? .message(key, text, images.map {
            DeviceCredentialTrade.fingerprint($0.mime + ":" + $0.data)
        })
        let op = directSendRetries[retryKey] ?? DirectSend(
            id: clientMsgID ?? UUID(),
            delivery: FollowUpDelivery(steer: followUpSteer(key, text: text), launcher: launcher, model: model)
        )
        directSendRetries[retryKey] = op
        let socket = socket(key.group)
        do {
            try await OpRetry.untilDelivered(keepTrying: { socket?.takesWrites == true }) {
                try await api.send(key, text: text, images: images, launcher: op.delivery.launcher, model: op.delivery.model,
                                   clientMsgID: op.id.uuidString, opID: op.id, steer: op.delivery.steer)
            }
        } catch {
            if Self.directSendDidNotDeliver(error) { directSendRetries[retryKey] = nil }
            throw error
        }
        directSendRetries[retryKey] = nil
    }

    nonisolated static func directSendDidNotDeliver(_ error: Error) -> Bool {
        guard let api = error as? APIError else { return false }
        if api.fields["delivered"] == "none" { return true }
        if (400..<500).contains(api.status), api.status != 408, api.status != 429,
           api.fields["delivered"] != "unknown", api.fields["delivered"] != "yes" {
            return true
        }
        return false
    }

    func send(_ key: SessionKey, text: String, images: [ImagePayload] = [], haptic: Bool = true, clientMsgID: UUID? = nil) async -> Bool {
        guard allowSend(key), let api = api(key.group) else { return false }
        readiness.failure = nil // the refusal card goes with the next try
        do {
            try await sendDirect(api, key, text: text, images: images, launcher: assistantLaunchers[key],
                                 model: assistantModels[key], clientMsgID: clientMsgID)
            if haptic { Haptics.tap() }
            return true
        } catch {
            show(error)
            return false
        }
    }


    func seenMark(_ key: SessionKey) -> SeenOutbox.Mark? { seenOutbox.marks[key] }

    /// The user's Mark as read (swipe, menus, the chat's button): finished work stops being "unread"
    /// (docs/protocol/agent-states.md), whether Manual mark as read is on or not, and the hub hears it was the user's.
    func markSeen(_ key: SessionKey) { seen(key, manual: true) }

    /// The user looked at this session (its chat appeared, or a turn ended while it was shown): seen, unless Manual mark
    /// as read is on for the session's hub (#7356), when only `markSeen` clears Unread.
    func sawChat(_ key: SessionKey) {
        guard !manualRead(in: key.group) else { return }
        seen(key, manual: false)
    }

    func seen(_ key: SessionKey, manual: Bool) {
        guard latest(key)?.unlisted != true else { return }
        sendSeen(key, manual: manual)
        // The rows keep the state the hub gave them until its next list says they are seen: an optimistic update never
        // invents a state (docs/plans/plan-typed-core.md 2.4). Only the place a row was shown in is held here.
        if let list = sessionsByMachine[key.machineRef], let i = list.firstIndex(where: { $0.sessionID == key.sessionID }),
           list[i].needsSeen() {
            let unseen = list[i].agentView.isUnseen
            if unseen || list[i].showsJustFinished(muted: isMuted(list[i])) {
                let place: AgentListOrder.Held = unseen ? .unread : .justFinished
                if key == visibleSession {
                    heldInList = key
                    heldJustFinished = place == .justFinished
                }
                // Opened after the list showed it unseen, or marked from its menu: it stays where it was until the list is
                // refreshed (#12514). A chat that finished while it was open was never in that place: it is held only
                // while open, as before.
                if seenRows == .stay, key != visibleSession || shownThisVisit[key] != nil || seenThisVisit[key] != nil {
                    shownThisVisit[key] = nil
                    if seenThisVisit[key] != place { seenThisVisit[key] = place }
                }
            }
            seenRevision &+= 1
        }
    }

    /// The Agents list shows these rows as Unread or Just finished (`AgentListProjection.needsSeen`): with
    /// `SeenRows.stay` each keeps that place once it is seen, here or elsewhere (#12514). Noted where the list does not
    /// watch (`shownThisVisit`), so a row that finishes derives the list once, not again for being noted.
    func noteShownUnseen(_ rows: [SessionKey: AgentListOrder.Held]) {
        guard seenRows == .stay, !rows.isEmpty else { return }
        shownThisVisit.merge(rows.lazy.filter { !self.batchSeenPending.contains($0.key) }) { _, shown in shown }
        // Seen in the meantime (the list was derived before a push said so), or a held row shown in another section again.
        holdNotedSeen(rows.keys)
    }

    /// The noted rows that are seen now, here or elsewhere, keep the place they were shown in (#12514); a held row the list
    /// shows unseen again in another section is held there once seen. Called for every change of the lists
    /// (`sessionsChanged`): the one place a row seen on another device, herdr or the Codex app lands.
    func holdNotedSeen(_ keys: some Sequence<SessionKey>) {
        var held = seenThisVisit, changed = false
        for key in keys {
            guard let place = shownThisVisit[key] else { continue }
            if let s = sessionIndex[key], s.isQuiet, !s.needsSeen() {
                shownThisVisit[key] = nil
            } else if held[key] == nil {
                continue
            }
            if held[key] != place {
                held[key] = place
                changed = true
            }
        }
        if changed { seenThisVisit = held }
    }

    /// Lets these rows go from the places they were held in (a section's Clear Seen, Mark All as Seen).
    func releaseSeen(_ keys: some Sequence<SessionKey>) {
        var rest = seenThisVisit
        for key in keys {
            rest[key] = nil
            shownThisVisit[key] = nil
        }
        if rest.count != seenThisVisit.count { seenThisVisit = rest }
    }

    /// The list is refreshed (pull to refresh, a quick filter chosen, another computer, hub or assistant, the setting
    /// changed): every row seen during the visit goes where its state puts it. `shown`: the rows the list shows as unseen
    /// now (`AgentListProjection.needsSeen`), which start the next visit.
    func releaseAllSeen(keeping shown: [SessionKey: AgentListOrder.Held] = [:]) {
        batchSeenPending.removeAll()
        shownThisVisit = seenRows == .stay ? shown : [:]
        if !seenThisVisit.isEmpty { seenThisVisit = [:] }
    }

    /// Retire marks and their held row when their pairing is forgotten. Reconnecting keeps both.
    func forgetSeen(in groups: Set<String>? = nil) {
        seenOutbox.forget(groups: groups)
        for group in groups ?? Set(readSwitch.values.keys) { readSwitch.forget(group) }
        batchSeenPending = batchSeenPending.filter { !(groups?.contains($0.group) ?? true) }
        seenRevision &+= 1
        if let heldInList, groups?.contains(heldInList.group) ?? true {
            self.heldInList = nil
            heldJustFinished = false
        }
        releaseSeen((Array(seenThisVisit.keys) + shownThisVisit.keys).filter { groups?.contains($0.group) ?? true })
    }

    func sendSeen(_ key: SessionKey, manual: Bool) {
        if let s = sessionIndex[key] { seenOutbox.mark(key, s, at: Date(), manual: manual) }
        deliverSeen(key, manual: manual)
    }

    /// Over the socket while it answers its pings, else over HTTP. Nothing says whether the socket's went through: an
    /// unread one not taken within `SeenOutbox.confirmWithin` goes again over HTTP (#1588).
    /// `manual`: the user's Mark as read; a resend reads it from the outbox's mark.
    func deliverSeen(_ key: SessionKey, overHTTP: Bool = false, manual: Bool? = nil) {
        guard latest(key)?.unlisted != true else { return }
        let manual = manual ?? seenOutbox.isManual(key)
        // A recorded mark is settling for other lists, not waiting to be sent again (#12770). With no mark, an
        // already-seen chat keeps the existing direct send on return.
        guard seenOutbox.marks[key]?.recordedAt == nil else { return }
        if !overHTTP, let socket = socket(key.group), socket.state == .connected, !socket.stalled {
            seenOutbox.sent(key, .socket, at: Date())
            var msg: [String: Any] = ["type": "seen", "machine_id": key.machineID, "session_id": key.sessionID]
            if manual { msg["manual"] = true }
            socket.send(msg)
            scheduleSeenCheck()
        } else if let api = api(key.group) {
            let owner = link(key.group)
            let markID = seenOutbox.sent(key, .http, at: Date())
            Task {
                guard link(key.group) === owner else { return }
                // A failed one waits for the socket to come back (`hello`).
                let body: [String: Bool] = manual ? ["manual": true] : [:]
                if (try? await api.post("/api/v1/sessions/\(key.machineID)/\(key.sessionID)/seen", body: body)) != nil {
                    seenOutbox.answered(key, markID: markID)
                }
            }
        }
    }

    func scheduleSeenCheck() {
        guard !seenCheckScheduled, let at = seenOutbox.nextDue(at: Date()) else { return }
        seenCheckScheduled = true
        DispatchQueue.main.asyncAfter(deadline: .now() + max(at.timeIntervalSinceNow, 0.1)) { [weak self] in
            guard let self else { return }
            seenCheckScheduled = false
            for key in seenOutbox.due(at: Date()) { deliverSeen(key, overHTTP: true) }
            scheduleSeenCheck()
        }
    }

    /// Mark All as Read: every finished-unread one of these, in one update of the list. They leave their sections at once,
    /// with the ones already seen there (#12514): a batch says the user is done with them.
    func markSeen(_ keys: [SessionKey]) {
        releaseSeen(keys)
        let unread = keys.filter { key in sessionIndex[key].map { !$0.unlisted && $0.needsSeen(muted: isMuted($0)) } == true }
        guard !unread.isEmpty else { return }
        batchSeenPending.formUnion(unread)
        for key in unread { sendSeen(key, manual: true) }
        seenRevision &+= 1
        Haptics.success()
    }

}
