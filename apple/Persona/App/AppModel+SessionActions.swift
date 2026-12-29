import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit

extension AppModel {
    func interrupt(_ key: SessionKey) async {
        guard session(key)?.canInterrupt == true else { return }
        do { try await api(key.group)?.interrupt(key); Haptics.tap() } catch { show(error) }
    }

    func attach(_ key: SessionKey) async {
        guard session(key)?.canAttach == true, let api = api(key.group) else { return }
        do {
            try await api.attach(key)
            await refresh()
            toast = Toast(String(localized: "Now live"), style: .success)
        } catch { show(error) }
    }


    /// Gates `POST …/modes`: live/assistant sessions use `allowSend`; stopped Claude Code terminal sessions must be
    /// resumable on an online trusted computer with a terminal engine and honor per-field capability flags (#28681).
    func allowModesEdit(_ key: SessionKey, permissionMode: String?, effort: String?, model claudeModel: String?) -> Bool {
        guard let s = latest(key) else { return false }
        if s.canSend { return allowSend(key) }
        if resumingStoppedAgents.contains(key) { return false }
        let wantsModes = permissionMode != nil || effort != nil
        let wantsModel = claudeModel != nil
        let fieldAllowed = (!wantsModes || s.canEditStoppedClaudeModes) && (!wantsModel || s.canEditStoppedClaudeModel)
        if fieldAllowed && canEditStoppedClaudeModes(s) { return true }
        if s.stoppedClaudeModes && fieldAllowed {
            toast = Toast(stoppedAutoResumeRefusalReason(for: s), style: .error)
        } else {
            toast = Toast(s.sourceSubtitle ?? String(localized: "This session is view-only"), style: .error)
        }
        return false
    }

    /// Changes a session's permission mode, effort or model (nil leaves it). Returns whether the node took it.
    @discardableResult
    func setModes(_ key: SessionKey, permissionMode: String? = nil, effort: String? = nil, model claudeModel: String? = nil) async -> Bool {
        guard allowModesEdit(key, permissionMode: permissionMode, effort: effort, model: claudeModel),
              let api = api(key.group) else { return false }
        let isStoppedClaude = latest(key)?.stoppedClaudeModes == true
        if let effort {
            guard effortRequests[key] == nil else { return false }
            effortRequests[key] = effort
        }
        defer {
            if effort != nil {
                effortRequests[key] = nil
                flushOutbox()
            }
        }
        do {
            let answer = try await api.setModes(
                key,
                permissionMode: permissionMode,
                effort: effort,
                model: claudeModel,
                queueEffort: effort != nil && !isStoppedClaude
            )
            landPendingSessions()
            if answer.applied == "resume" {
                patchSession(key) { row in
                    SessionModes.reconcileResume(&row, permissionMode: permissionMode, effort: effort, model: claudeModel)
                }
                toast = Toast(String(localized: "Saved. Takes effect on next start."))
            } else {
                let pending = answer.pendingEffort
                patchSession(key) { row in
                    if let permissionMode { SessionModes.applyOptimistic(&row, permissionMode: permissionMode) }
                    if let claudeModel {
                        row.model = claudeModel // the node lists the pick until the transcript moves on
                        if row.requestedModel != nil { row.requestedModel = claudeModel } // and names it as the one asked for
                    }
                    if let effort {
                        if let pending {
                            if row.pendingEffort != pending, row.pendingEffort != nil || row.effort != pending {
                                row.pendingEffort = pending
                                row.effortChangeFailed = nil
                            }
                        } else {
                            row.effort = effort
                            row.pendingEffort = nil
                            row.effortChangeFailed = nil
                        }
                    }
                }
                if let effort { updateOutboxEffort(key, to: effort, includeFailed: true) }
                if pending != nil, latest(key)?.effortChangeFailed != true {
                    toast = Toast(String(localized: "Thinking effort will change after this turn."))
                }
            }
            Haptics.success()
            return true
        } catch {
            if let api = error as? APIError, api.userMessage != nil, error.isTimeout {
                toast = Toast(api.localizedDescription, style: .error)
            } else {
                show(error)
            }
            Haptics.error()
            return false
        }
    }


    /// Codex speed is different from an optimistic mode edit: only the hub's acknowledged session value moves the
    /// selection. A refusal or an unconfirmed request keeps that value and is always said, including a timeout.
    @discardableResult
    func setServiceTier(_ key: SessionKey, tier: String) async -> Bool {
        guard !serviceTierChanges.contains(key), allowSend(key), let api = api(key.group) else { return false }
        serviceTierChanges.insert(key)
        defer { serviceTierChanges.remove(key) }
        do {
            try await api.setServiceTier(key, tier: tier)
            Haptics.success()
            return true
        } catch {
            if !error.isCancellation {
                let reason = if let api = error as? APIError, api.userMessage != nil {
                    api.localizedDescription
                } else if error.isTimeout {
                    String(localized: "The hub didn't respond. Try again later.")
                } else {
                    error.localizedDescription
                }
                toast = Toast(String(localized: "Couldn't change Speed: \(reason)"), style: .error)
                Haptics.error()
            }
            return false
        }
    }

    // MARK: Claude Code's ultracode switch (#1307, docs/apple/ios.md "Claude Code ultracode")

    #if DEBUG
    func setUltracodeAskForTests(_ ask: Ultracode.Ask?, for key: SessionKey) {
        ultracodeAsks[key] = ask
    }
    #endif

    /// The ask still in force for the session as its page draws it (`session(_:)`); nil once it moved past it.
    func ultracodeAsk(_ key: SessionKey) -> Ultracode.Ask? {
        guard let ask = ultracodeAsks[key], let s = session(key), !Ultracode.askSpent(s, ask: ask) else { return nil }
        return ask
    }

    /// Forgets an ask once its session moved past it, or is gone, at each update of the lists (as the web's
    /// `useUltracodeAsk`). `askSpent` does not stay true: a change queued later, from another device, would make an
    /// answered ask look like this device's again, and the switch would say "Applies next turn" for what it once asked.
    func dropSpentUltracodeAsks() {
        for (key, ask) in ultracodeAsks where !ask.sending {
            if let s = session(key), !Ultracode.askSpent(s, ask: ask) { continue }
            ultracodeAsks[key] = nil
        }
    }

    /// POST …/modes {"ultracode": on}, on its own (never with the model or effort). The switch stands where it was put
    /// until the node's push answers; a failure, a refusal too, puts it back and says why once. Returns whether the hub
    /// took it (maybe queued for the turn: `ultracodePending`).
    @discardableResult
    func setUltracode(_ key: SessionKey, on: Bool) async -> Bool {
        guard ultracodeAsks[key]?.sending != true, allowSend(key), let api = api(key.group) else { return false }
        ultracodeAsks[key] = Ultracode.Ask(on: on, sending: true)
        do {
            try await api.setUltracode(key, on: on)
            // A push that came while the request was out (the node's "queued", often) lands first: `answered` is the
            // session as the page draws it now, or the ask would look spent and the queue read as another device's.
            landPendingSessions()
            ultracodeAsks[key] = Ultracode.Ask(on: on, sending: false, answered: session(key))
            Haptics.success()
            return true
        } catch {
            ultracodeAsks[key] = nil
            if !error.isCancellation {
                toast = Toast(String(localized: "Couldn't switch ultracode: \(Ultracode.errorText(error))"), style: .error)
                Haptics.error()
            }
            return false
        }
    }

    /// Takes the resume notice away (POST …/modes {"ultracode_dismiss_lost": true}): gone at once, back if the hub says no.
    func dismissUltracodeLost(_ key: SessionKey) async {
        guard latest(key)?.unlisted != true else { return }
        guard let api = api(key.group), let before = latest(key)?.ultracodeLostAt else { return }
        patchSession(key) { $0.ultracodeLostAt = nil }
        do {
            try await api.dismissUltracodeLost(key)
        } catch {
            if latest(key)?.ultracodeLostAt == nil { patchSession(key) { $0.ultracodeLostAt = before } }
            guard !error.isCancellation else { return }
            toast = Toast(String(localized: "Couldn't dismiss the notice: \(Ultracode.errorText(error))"), style: .error)
            Haptics.error()
        }
    }

    /// Changes one listed session in place, until the hub's next list says otherwise.
    func patchSession(_ key: SessionKey, _ change: (inout Session) -> Void) {
        guard var list = sessionsByMachine[key.machineRef], let i = list.firstIndex(where: { $0.sessionID == key.sessionID }) else { return }
        change(&list[i])
        sessionsByMachine[key.machineRef] = list
    }

    /// `patchSession` for the send path's files (SendSafety.swift).
    func patchListedSession(_ key: SessionKey, _ change: (inout Session) -> Void) { patchSession(key, change) }

    func keys(_ key: SessionKey, _ keys: [String], text: String = "") async {
        guard session(key)?.canTerminal == true else { return }
        do { try await api(key.group)?.keys(key, keys: keys, text: text) } catch { show(error) }
    }

    /// Branch to New Chat (#2137): the node copies the conversation up to the end of item's turn into a new session, which
    /// opens where the original lives (the assistant's page for a conversation of Persona's, else the Agents chat).
    /// Returns the new session's key; an Agents chat switches to it itself (it changes agents in place, the path does not).
    @discardableResult
    func fork(_ key: SessionKey, at itemID: String) async -> SessionKey? {
        guard latest(key)?.unlisted != true else { return nil }
        guard let api = api(key.group), forking.insert(key).inserted else { return nil } // one at a time per session
        defer { forking.remove(key) }
        do {
            let id = try await api.fork(key, at: itemID)
            let new = SessionKey(group: key.group, machineID: key.machineID, sessionID: id)
            if var copy = latest(key) { // listed at once with its name, until the hub's next list has it
                copy.sessionID = id
                // The hub names the copy with its own (Chinese) prefix; either one means it is already there
                let prefix = String(localized: "Branch · ", comment: "Prefix of a forked session's title")
                copy.title = copy.title.hasPrefix(prefix) || copy.title.hasPrefix("分支 · ") ? copy.title : prefix + copy.title // i18n-ignore
                copy.status = .offline
                copy.state = .offline
                copy.view = nil // a copy is not the original's view: the fallback reads it as not running
                copy.paneID = nil // offline, in no tab: the header shows its own name, not the original's place
                copy.tabID = nil
                copy.workspaceID = nil
                copy.spaceKind = nil
                copy.spaceID = nil
                copy.spaceName = nil
                copy.spaceIndex = nil
                copy.slotID = nil
                copy.slotName = nil
                copy.slotIndex = nil
                copy.paneIndex = nil
                copy.queued = nil
                copy.pendingInteractions = 0
                adopt(copy)
            }
            if session(key)?.assistant == true { openAssistantConversation(new) }
            toast = Toast(String(localized: "Branched into a new chat"), style: .success)
            Haptics.success()
            return new
        } catch {
            show(error)
            return nil
        }
    }

    /// Continue in a New Chat (#18249, the web's `useContinueInNewChat`): a fresh Agent on the same computer, folder and
    /// launcher that carries this one's latest compact summary or recent messages, listed at once. The previous Agent stays
    /// as it is. Returns the new session's key; the Agents chat switches to it itself.
    @discardableResult
    func continueInNewChat(_ key: SessionKey) async -> SessionKey? {
        guard latest(key)?.unlisted != true else { return nil }
        guard let api = api(key.group), forking.insert(key).inserted else { return nil } // one at a time per session
        defer { forking.remove(key) }
        let opID = continuing[key] ?? UUID()
        continuing[key] = opID
        do {
            let next = try await api.continueInNewChat(key, opID: opID)
            continuing[key] = nil
            adopt(next)
            toast = Toast(String(localized: "The new chat is ready. You can archive the previous one."), style: .success)
            Haptics.success()
            return next.key
        } catch {
            // A refusal (4xx) is final: the next tap starts afresh. A lost or still-running answer (202, 5xx, no answer)
            // keeps the op id.
            if let e = error as? APIError, (400..<500).contains(e.status) { continuing[key] = nil }
            show(error)
            return nil
        }
    }

    /// Rewind to Here (#2915, #18238): rewinds an Agent session or assistant conversation back to before `itemID`.
    /// `text` (the bubble's words) goes back into the composer when Claude's terminal box was emptied. One at a time per
    /// session; triggers a silent branch overlay refresh so `tail_branches` appear live without waiting for manual reload.
    @discardableResult
    func rewind(_ key: SessionKey, items: [Item], at itemID: String, text: String, restore: Rewind.Restore) async -> Bool {
        guard latest(key)?.unlisted != true else { return false }
        guard let api = api(key.group), rewinding.insert(key).inserted else { return false }
        defer { rewinding.remove(key) }
        toast = Toast(String(localized: "Rewinding…"))
        // A session whose node declares rewind (#6294) or an assistant conversation (#18238): its own lines, and no Claude input box.
        let currentSession = session(key)
        let offer = Rewind.offer(currentSession)
        let effectiveRestore: Rewind.Restore = offer.assistant ? .conversation : restore
        let store = chat(key)
        do {
            var full: String?
            if let cut = Rewind.cutItem(items, id: itemID, anyLine: offer.declared) { full = try await api.fullItem(key, id: cut).text }
            guard let target = Rewind.target(items, id: itemID, full: full, anyLine: offer.declared, allowImageOnly: offer.editInPlace) else {
                toast = Toast(String(localized: "This message has no text, so you can't rewind to it"), style: .error)
                return false
            }
            let data = try await api.rewind(
                key,
                prompt: target.prompt,
                occurrence: target.occurrence,
                promptsAfter: target.promptsAfter,
                restore: effectiveRestore.rawValue,
                targetItemID: itemID,
                expectedHistory: store.history,
                reason: "rewind"
            )
            let result = (try? JSON.decoder.decode(Rewind.Result.self, from: data)) ?? Rewind.Result()
            if result.inputCleared == true {
                drafts[key] = text
                toast = Toast(Rewind.done(result, asked: effectiveRestore), style: .success)
            } else if offer.declared || offer.assistant {
                toast = Toast(Rewind.done(result, asked: effectiveRestore), style: .success)
            } else {
                let done = Rewind.done(result, asked: effectiveRestore)
                toast = Toast(String(localized: "\(done)。\(Rewind.inputKept)"), style: .info)
            }
            Haptics.success()
            await applyU7BranchRewind(key, items: items, cutAt: itemID)
            if result.branchID != nil || result.branchGroupID != nil || result.history != nil {
                Task { await refreshBranchOverlay(key) }
            }
            return true
        } catch {
            if error.isOffline { notDone(); return false }
            toast = Toast(Rewind.failure(error), style: .error)
            Haptics.error()
            return false
        }
    }

    /// Rewinds to any point (`RewindPointSheet`): what the confirmation showed, so what goes is what it said. The answer's
    /// `prompt` is there only when the message was the owner's own. Throws the hub's refusal; nothing changed then.
    func rewind(_ key: SessionKey, to point: APIClient.RewindPointBody) async throws -> Rewind.Result {
        guard latest(key)?.unlisted != true else {
            throw APIError(status: 403, message: String(localized: "This session is view-only"))
        }
        guard let api = api(key.group) else {
            throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
        }
        guard rewinding.insert(key).inserted else {
            throw APIError(status: 409, message: String(localized: "Rewinding…"))
        }
        defer { rewinding.remove(key) }
        let data = try await api.rewind(key, to: point)
        let result = (try? JSON.decoder.decode(Rewind.Result.self, from: data)) ?? Rewind.Result()
        toast = Toast(String(localized: "Chat rewound"), style: .success)
        Haptics.success()
        await applyU7BranchRewind(key, items: chat(key).items, cutAt: point.targetItemID)
        Task { await refreshBranchOverlay(key) }
        return result
    }

    /// Puts a message back into `key`'s composer in place of its draft. One that led with comments puts them back over the
    /// box as cards, the words in it (iOS; the web does the same).
    func putIntoComposer(_ key: SessionKey, _ text: String) {
        if let split = MessageComments.inBubble(text) {
            composerComments[key] = split.comments
            drafts[key] = [split.quote.map { $0.components(separatedBy: "\n").map { "> " + $0 }.joined(separator: "\n") }, split.rest]
                .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: "\n\n")
        } else {
            drafts[key] = text
        }
    }

    /// Outcome of Phase 1 of an in-place message edit (`POST /rewind` with `reason: "edit"`, #18238).
    struct InPlaceEditRewindOutcome: Sendable {
        var editGroupID: String?
        var clearDraft: String?
        var result: Rewind.Result
    }

    /// Phase 1 of in-place edit (#18238): rewinds conversation-only to before `itemID` and waits for terminal draft
    /// settle on Claude terminal sessions (never on Assistant / Codex / Antigravity / runtime sessions).
    func rewindForInPlaceEdit(_ key: SessionKey, items: [Item], at itemID: String) async throws -> InPlaceEditRewindOutcome {
        guard latest(key)?.unlisted != true else {
            throw APIError(status: 403, message: String(localized: "This session is view-only"))
        }
        guard let api = api(key.group) else {
            throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
        }
        guard rewinding.insert(key).inserted else {
            throw APIError(status: 409, message: String(localized: "Rewinding…"))
        }
        defer { rewinding.remove(key) }
        let currentSession = session(key)
        let offer = Rewind.offer(currentSession)
        let store = chat(key)
        var full: String?
        if let cut = Rewind.cutItem(items, id: itemID, anyLine: offer.declared) {
            full = try await api.fullItem(key, id: cut).text
        }
        guard let target = Rewind.target(items, id: itemID, full: full, anyLine: offer.declared, allowImageOnly: offer.editInPlace) else {
            throw APIError(status: 400, message: String(localized: "This message has no text, so you can't rewind to it"))
        }
        let data = try await api.rewind(
            key,
            prompt: target.prompt,
            occurrence: target.occurrence,
            promptsAfter: target.promptsAfter,
            restore: Rewind.Restore.conversation.rawValue,
            targetItemID: itemID,
            expectedHistory: store.history,
            reason: "edit"
        )
        let result = (try? JSON.decoder.decode(Rewind.Result.self, from: data)) ?? Rewind.Result()
        var clearDraft: String? = nil
        if RewindEditEligibility.needsTerminalDraftSettle(currentSession) {
            try? await clock.sleep(for: .milliseconds(1500))
            clearDraft = result.prompt ?? target.prompt
        }
        await applyU7BranchRewind(key, items: items, cutAt: itemID)
        return InPlaceEditRewindOutcome(editGroupID: result.branchGroupID, clearDraft: clearDraft, result: result)
    }

    /// Phase 2 of in-place edit (#18238): sends the replacement message carrying `edit_group_id` and optional
    /// `reuse_images_from_item_id`. If sending fails, the message remains in `store.pending` as `.failed` so
    /// Retry send re-attempts ONLY `/messages` without ever repeating `/rewind`.
    @discardableResult
    func sendInPlaceEditReplacement(_ key: SessionKey, text: String, editGroupID: String?,
                                    reuseImagesFromItemID: String?, clearDraft: String?) async -> (messageID: UUID, outcome: SendOutcome) {
        var msg = PendingMessage(text: text, images: [])
        msg.dispatched = false
        msg.editGroupID = editGroupID
        msg.reuseImagesFromItemID = reuseImagesFromItemID
        msg.editClearDraft = clearDraft
        let store = chat(key)
        store.pending.append(msg)
        store.beginSendFeedback(msg)
        saveOutbox()
        let outcome = await sendPending(key, msg, clearDraft: clearDraft)
        let settled = settleSend(key, msg.id, outcome) ?? outcome
        if settled == .sent {
            Haptics.success()
            Task { await refreshBranchOverlay(key) }
        } else {
            Haptics.error()
        }
        return (msg.id, settled)
    }

    /// Fetches a read-only historical branch payload for `key` (#18238), forwarding the session's manager header when set.
    func conversationBranch(_ key: SessionKey, branchID: String) async throws -> ConversationBranch {
        guard let api = api(key.group) else {
            throw APIError(status: 503, message: String(localized: "Can't reach the hub"))
        }
        let routed = api.manager(session(key)?.manager)
        return try await routed.conversationBranch(key, branchID: branchID)
    }

    /// A Stop and Close the computer refused because the stopped Agent's terminal holds something else now (#22965): the
    /// hub's words for what it holds, and the token that closes exactly that once the user confirms (the close sheet's
    /// Close This Terminal Anyway). Cleared by the next close of that Agent, and when its sheet goes.
    struct TerminalCloseOffer: Equatable {
        let message: String
        let token: String
        /// What the terminal holds, as the computer says it (`agent`, `command`, `shell`), and the program it runs.
        let occupant: String
        let program: String

        /// What Close This Terminal Anyway ends, and whether that conversation's history stays.
        var consequence: String {
            switch occupant {
            case "agent":
                String(localized: "Closing it anyway quits that conversation and closes its terminal. Its chat history stays on the computer.")
            case "command" where !program.isEmpty:
                String(localized: "Closing it anyway stops \(program) and closes its terminal. Anything it hasn't saved is lost.")
            case "shell":
                String(localized: "Closing it anyway closes that idle command line. Nothing runs in it.")
            default:
                String(localized: "Closing it anyway ends what runs in that terminal now.")
            }
        }
    }

    func dropTerminalCloseOffer(_ key: SessionKey) {
        if terminalCloseOffers[key] != nil { terminalCloseOffers[key] = nil }
    }

    @discardableResult
    func close(_ key: SessionKey, terminalToken: String? = nil) async -> Bool {
        dropTerminalCloseOffer(key)
        guard let session = latest(key), session.canClose else {
            toast = Toast(String(localized: "This agent can't be stopped and closed from the phone"), style: .error)
            return false
        }
        guard let api = api(key.group) else {
            toast = Toast(String(localized: "Not connected to this agent's hub. The tab was kept."), style: .error)
            return false
        }
        do {
            try await api.close(key, terminalToken: terminalToken)
            updateLiveStatus(key, nil, working: false, subscribed: isSubscribed(key))
            func ended(_ list: [Session]) -> [Session] {
                list.map { item in
                    guard item.key == key || (session.paneID != nil && item.paneID == session.paneID) else { return item }
                    var item = item
                    item.status = .offline
                    item.state = .offline
                    item.view = nil // closed: the hub's view of it is gone; the fallback reads it as not running
                    return item
                }
            }
            if let list = sessionsByMachine[key.machineRef] { sessionsByMachine[key.machineRef] = ended(list) }
            if let list = pendingSessions[key.machineRef] { pendingSessions[key.machineRef] = ended(list) }
            // A session without a terminal (a runtime's, #6294): whether its history stays is its runtime's, so not promised.
            toast = Toast(session.canTerminal ? String(localized: "Agent stopped and closed. The chat history was kept.")
                                              : String(localized: "Agent stopped and closed"), style: .success)
            Haptics.success()
            return true
        } catch {
            if let refusal = error as? APIError, refusal.code == "agent_busy",
               let token = refusal.fields["close_token"], !token.isEmpty {
                terminalCloseOffers[key] = TerminalCloseOffer(message: error.localizedDescription, token: token,
                                                              occupant: refusal.fields["occupant"] ?? "",
                                                              program: refusal.fields["program"] ?? "")
            }
            toast = Toast(error.isCancellation
                ? String(localized: "Couldn't confirm the agent stopped. The tab was kept; check and try again.")
                : String(localized: "Couldn't stop and close: \(error.localizedDescription)"), style: .error)
            Haptics.error()
            return false
        }
    }


    @discardableResult
    func deleteSession(_ key: SessionKey) async -> Bool {
        guard latest(key)?.unlisted != true else { return false }
        guard let api = api(key.group) else {
            toast = Toast(String(localized: "Not connected to this chat's hub. Nothing was deleted."), style: .error)
            return false
        }
        do {
            try await api.deleteSession(key)
            if let list = sessionsByMachine[key.machineRef] { sessionsByMachine[key.machineRef] = list.filter { $0.key != key } }
            if let list = pendingSessions[key.machineRef] { pendingSessions[key.machineRef] = list.filter { $0.key != key } }
            deletedSession = key
            toast = Toast(String(localized: "Chat deleted"), style: .success)
            Haptics.success()
            return true
        } catch {
            if error.isOffline { show(error) } else {
                toast = Toast(String(localized: "Couldn't delete: \(error.localizedDescription) [App Model ba9817]"), style: .error)
                Haptics.error()
            }
            return false
        }
    }


    /// After a change in Settings › Model: the pickers read the machines' lists again, and the list of launchers reloads.
    func launchersChanged() {
        launcherDefaultsChanged()
    }

    /// After Model Settings changed what runs by default: the pickers read the machines' lists (and their Default) again; the
    /// list of launchers itself did not change.
    func launcherDefaultsChanged() {
        launcherCache = [:]
        launcherDefaults = [:]
        launcherUnavailable = [:]
        launcherTiers = [:]
        launcherTierProfile = [:]
        assistantLauncherCache = [:]
        assistantStarterCache.clear()
        // Model Settings changes are launcher changes too: wake the open main-chat composer to re-read the default.
        launchersRevision += 1
        assistantLauncherRevision += 1
        assistantLauncherRequestRevision += 1
    }

    /// The list a start picks from (New Agent, Run Agent Here): always read again, and the cache with it. Each launcher's
    /// health on the computer (#1643) changes behind the cache: a start that fails can block one, one that works clears it.
    func launchersForStart(_ machine: MachineRef) async throws -> [Launcher] {
        try await launchers(machine, refresh: true)
    }

    func launchers(_ machine: MachineRef, refresh: Bool = false) async throws -> [Launcher] {
        if !refresh, let cached = launcherCache[machine] { return cached }
        guard let api = api(machine.group) else { return [] }
        let r = try await api.launcherList(machine: machine.id)
        launcherCache[machine] = r.launchers
        launcherDefaults[machine] = r.default
        launcherUnavailable[machine] = r.unavailable ?? []
        launcherTiers[machine] = r.tiers ?? []
        launcherTierProfile[machine] = r.tiersProfile
        return r.launchers
    }

    /// The main chat's picker data (`GET …/launchers?purpose=assistant`, #5033): the launchers that can run the
    /// assistant on this machine, the effective Main chat default (`default`, what the next message runs with no pick),
    /// and the ones that can't with why. Cached until Model Settings change or a `refresh`. With `maxAge`, an answer older
    /// than that is read again, and the aged answer stays when that read fails.
    func assistantLaunchers(_ machine: MachineRef, refresh: Bool = false, using catalogAPI: APIClient? = nil, main: Bool = false,
                            purpose: String = "assistant", maxAge: TimeInterval? = nil) async throws -> APIClient.LaunchersResponse {
        guard let client = (catalogAPI ?? api(machine.group))?.currentAssistantSettings() else {
            return APIClient.LaunchersResponse(launchers: [], default: nil, unavailable: nil)
        }
        let scope = AssistantLauncherScope(machine: machine, manager: client.managerID, main: main, purpose: purpose)
        let cached = assistantLauncherCache[scope]
        if !refresh, let cached {
            guard let maxAge else { return cached }
            if let at = assistantLauncherCachedAt[scope], assistantLauncherClock().timeIntervalSince(at) < maxAge { return cached }
        }
        let revision = assistantLauncherRequestRevision
        assistantLauncherReadID += 1
        let read = assistantLauncherReadID
        if assistantLauncherReads[scope] == nil && assistantLauncherReads.count >= 64 { assistantLauncherReads.removeAll() }
        assistantLauncherReads[scope] = read
        var r: APIClient.LaunchersResponse
        do {
            r = try await client.launcherList(machine: machine.id, purpose: purpose)
            if main {
                do {
                    let own = try await client.mainAssistantLaunchers(machine: machine.id)
                    r = AssistantModelChoice.mainCatalog(shared: r, own: own)
                } catch let error as APIError where error.status == 404 {
                    // Older hubs have only the shared default; other failures keep the last good main binding.
                }
            }
        } catch {
            // An aged answer from the same settings still beats none while the hub cannot answer either read.
            if !refresh, let cached, revision == assistantLauncherRequestRevision { return cached }
            throw error
        }
        guard revision == assistantLauncherRequestRevision, assistantLauncherReads[scope] == read else { return r }
        if assistantLauncherCache[scope] == nil && assistantLauncherCache.count >= 64 { assistantLauncherCache.removeAll() }
        assistantLauncherCache[scope] = r
        assistantLauncherCachedAt[scope] = assistantLauncherClock()
        assistantLauncherRevision += 1
        return r
    }

    /// Keeps a launcher / model / effort pick for the assistant conversation `key` (#5033, PUT
    /// …/assistant/conversations/{id}/model): drawn at once, put back with the hub's words if it says no. The pick
    /// holds from the next message, on every device. A pinned pick stays pinned when another model is picked.
    /// When the conversation `canSwitch` and the hub asks for an explicit connection switch instead
    /// (`explicit_switch_required`, delivered `none`), the pick is put back without an error and the answer is
    /// `.handoffRequired`, so the caller confirms that switch.
    @discardableResult
    func keepConversationModel(_ key: SessionKey, pick: ModelPick, canSwitch: Bool = false) async -> ConversationModelKeep {
        guard latest(key)?.unlisted != true else { return .failed }
        guard let api = api(key.group) else { return .failed }
        let before = session(key)?.modelPick
        var next = pick
        if before?.isPinned == true { next.pinned = true }
        patchSession(key) { $0.modelPick = next }
        do {
            try await api.putConversationModel(machine: key.machineID, conversation: key.sessionID,
                                                body: APIClient.ConversationModelBody(launcher: pick.launcher, model: pick.model,
                                                                                      effort: pick.effort, machineID: key.machineID,
                                                                                      runtime: pick.runtime, channel: pick.channel))
            Haptics.success()
            return .saved
        } catch {
            patchSession(key) { $0.modelPick = before }
            let outcome = ConversationModelKeep.refused(error, canSwitch: canSwitch)
            if outcome == .failed {
                show(error)
                Haptics.error()
            }
            return outcome
        }
    }

    /// Pins or unpins a conversation's own model pick (`assistant_model_pick_pin`), sending `{"pinned"}` without
    /// re-sending the model. Drawn optimistically and reverted if the hub refuses.
    @discardableResult
    func keepConversationModelPin(_ key: SessionKey, pinned: Bool) async -> Bool {
        guard latest(key)?.unlisted != true else { return false }
        guard let api = api(key.group), let before = session(key)?.modelPick else { return false }
        var next = before
        next.pinned = pinned ? true : nil
        patchSession(key) { $0.modelPick = next }
        do {
            try await api.putConversationModelPin(machine: key.machineID, conversation: key.sessionID, pinned: pinned)
            Haptics.success()
            return true
        } catch {
            patchSession(key) { $0.modelPick = before }
            show(error)
            Haptics.error()
            return false
        }
    }

    /// The conversation follows Model configuration › Main chat again (DELETE …/conversations/{id}/model, #5033).
    @discardableResult
    func dropConversationModel(_ key: SessionKey) async -> Bool {
        guard latest(key)?.unlisted != true else { return false }
        guard let api = api(key.group) else { return false }
        let before = session(key)?.modelPick
        patchSession(key) { $0.modelPick = nil }
        do {
            try await api.deleteConversationModel(machine: key.machineID, conversation: key.sessionID)
            Haptics.success()
            return true
        } catch {
            patchSession(key) { $0.modelPick = before }
            show(error)
            Haptics.error()
            return false
        }
    }

    /// Whether the connected hub keeps a conversation's own model pick (`assistant_model_pick`, #5033); an older hub
    /// keeps nothing and the app leaves the model row read-only.
    func keepsConversationModelPick(_ group: String) -> Bool {
        features(group).contains("assistant_model_pick")
    }

    /// Whether the connected hub lets a conversation's own model pick be pinned (`assistant_model_pick_pin`, #31884).
    func pinsConversationModelPick(_ group: String) -> Bool {
        features(group).contains("assistant_model_pick_pin")
    }

    /// Whether this hub remembers typed model IDs (`typed_models`), independently of conversation picks.
    func offersTypedModels(_ group: String) -> Bool {
        features(group).contains(ModelID.feature)
    }

    /// The main chat picker data already read for `machine` (nil: nothing cached yet; `assistantLaunchers(_:)` reads it).
    /// The composer title reads this so it shows the effective Main chat model, not only the running process's last one.
    func cachedAssistantLaunchers(_ machine: MachineRef, main: Bool = false,
                                  purpose: String = "assistant") -> APIClient.LaunchersResponse? {
        let manager = api(machine.group)?.currentAssistantSettings().managerID
        return assistantLauncherCache[AssistantLauncherScope(machine: machine, manager: manager, main: main, purpose: purpose)]
    }



    // MARK: Quiet tasks

    /// An agent of a task the main conversation started with "notify main-chat tasks only in the main chat" on (#1731): the main
    /// conversation tells the user about it, so the island, notifications, the Agents badge, the watch and the Mac's
    /// Dock and menu bar leave it out. The hub's own word on the session first, then the current hub's todo list.
    func isQuiet(_ s: Session) -> Bool {
        if s.quiet { return true }
        return s.group == (hub?.group ?? "") && TodoStore.shared.quiet.covers(s)
    }

    func isQuiet(_ k: SessionKey) -> Bool {
        if let s = sessionIndex[k] { return isQuiet(s) }
        return k.group == (hub?.group ?? "") && TodoStore.shared.quiet.covers(machine: k.machineID, session: k.sessionID)
    }

    // MARK: Pins and mutes

    /// Pinned / muted spaces and agents: each group's hub keeps its own (`PinsStore`, one per group); the views ask
    /// through the methods below. Keys are the hub's ("machine/space name", "machine/session id"), without the group.
    func pinsStore(_ group: String) -> PinsStore? { link(group)?.pins }

    static func pinKey(space g: SpaceGroup) -> String { "\(g.machineID)/\(g.name)" }
    nonisolated static func pinKey(session k: SessionKey) -> String { "\(k.machineID)/\(k.sessionID)" }

    func isPinned(_ g: SpaceGroup) -> Bool { pinsStore(g.group)?.isPinned(space: Self.pinKey(space: g)) == true }
    func isPinned(_ k: SessionKey) -> Bool { pinsStore(k.group)?.isPinned(session: Self.pinKey(session: k)) == true }
    func togglePin(_ g: SpaceGroup) {
        pinsStore(g.group)?.togglePin(space: Self.pinKey(space: g))
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }
    func togglePin(_ k: SessionKey) {
        guard latest(k)?.unlisted != true else { return }
        pinsStore(k.group)?.togglePin(session: Self.pinKey(session: k))
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }
    /// Reorders a pinned Agent from a `List.onMove` gesture over `shown`, updating its hub group's `PinsStore` (#26887).
    func movePinnedAgent(in shown: [SessionKey], from offsets: IndexSet, to destination: Int) {
        guard offsets.count == 1, let source = offsets.first, shown.indices.contains(source) else { return }
        let landing = destination > source ? destination - 1 : destination
        guard landing != source, shown.indices.contains(landing) else { return }
        let movedKey = shown[source]
        let targetKey: SessionKey
        if shown[landing].group == movedKey.group {
            targetKey = shown[landing]
        } else if landing > source {
            guard let fallback = shown[...landing].last(where: { $0.group == movedKey.group && $0 != movedKey }) else { return }
            targetKey = fallback
        } else {
            guard let fallback = shown[landing...].first(where: { $0.group == movedKey.group && $0 != movedKey }) else { return }
            targetKey = fallback
        }
        guard pinsStore(movedKey.group)?.movePin(session: Self.pinKey(session: movedKey),
                                                 to: Self.pinKey(session: targetKey)) == true else { return }
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }
    /// Moves a pinned Agent up (`by` -1) or down (`by` 1) within its hub group's visible pinned rows (#26887).
    func stepPinnedAgent(_ key: SessionKey, by step: Int, in shown: [SessionKey]) {
        let sameGroup = shown.filter { $0.group == key.group }.map(Self.pinKey(session:))
        guard pinsStore(key.group)?.stepPin(session: Self.pinKey(session: key), by: step, in: sameGroup) == true else { return }
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }
    func loadPins() async {
        // Every group at once: one hub out of reach held the later ones' pins back by its requests' timeouts (#4705).
        await withTaskGroup(of: Void.self) { tasks in
            for link in links { tasks.addTask { await link.pins.load() } }
        }
    }

    /// Recomputes per-hub display preference sets from all links' acknowledged values.
    func syncHerdrTabNameGroups() {
        let nextTab = Set(links.lazy.filter { !$0.isDemo && $0.agentsDisplay.useHerdrTabName == true }.map(\.group))
        if nextTab != herdrTabNameGroups {
            herdrTabNameGroups = nextTab
        }
        let nextHide = Set(links.lazy.filter { !$0.isDemo && $0.agentsDisplay.hideAgentIntroducedUnread == true }.map(\.group))
        if nextHide != hideAgentIntroducedUnreadGroups {
            hideAgentIntroducedUnreadGroups = nextHide
        }
    }

    /// Whether `group`'s hub has "Quiet Agent-introduced sessions" turned on.
    func hidesAgentIntroducedUnread(for group: String) -> Bool {
        hideAgentIntroducedUnreadGroups.contains(group)
    }

    /// Whether `session` should be hidden from Unread by default under its hub's display setting.
    func hidesAgentIntroducedUnread(for session: Session) -> Bool {
        !session.assistant && hideAgentIntroducedUnreadGroups.contains(session.group)
    }

    /// Whether `group`'s hub has "Use the herdr tab name as the session name" turned on (#13899).
    func prefersHerdrTabName(for group: String) -> Bool {
        herdrTabNameGroups.contains(group)
    }

    /// Whether `session` should promote its herdr tab name to its main title (#13899).
    func prefersHerdrTabName(for session: Session) -> Bool {
        !session.assistant && herdrTabNameGroups.contains(session.group)
    }

    /// Refreshes per-hub Agents display settings (`GET /api/v1/agents/display-settings`) across all paired hubs.
    func loadAgentsDisplay() async {
        await withTaskGroup(of: Void.self) { tasks in
            for link in links where !link.isDemo {
                tasks.addTask { await link.agentsDisplay.refresh() }
            }
        }
    }

    func isMuted(_ g: SpaceGroup) -> Bool { pinsStore(g.group)?.isMuted(space: Self.pinKey(space: g)) == true }
    /// Muted: the agent itself, or its space unless the agent was turned back on there (same rule as the hub).
    func isMuted(_ k: SessionKey) -> Bool {
        pinsStore(k.group)?.isMuted(session: Self.pinKey(session: k), space: spaceKey(k)) == true
    }
    func isMuted(_ s: Session) -> Bool {
        pinsStore(s.group)?.isMuted(session: Self.pinKey(session: s.key), space: s.spaceName.map { "\(s.machineID)/\($0)" }) == true
    }
    func spaceKey(_ k: SessionKey) -> String? { session(k)?.spaceName.map { "\(k.machineID)/\($0)" } }
    func toggleMute(_ g: SpaceGroup) {
        pinsStore(g.group)?.toggleMute(space: Self.pinKey(space: g))
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }
    func toggleMute(_ k: SessionKey) {
        guard latest(k)?.unlisted != true else { return }
        pinsStore(k.group)?.toggleMute(session: Self.pinKey(session: k), space: spaceKey(k))
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
    }



    // MARK: Renames

    /// Renames a space (herdr workspace) on its machine; shown at once, the hub keeps pins / mutes with it.
    func renameSpace(_ g: SpaceGroup, to name: String) async {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let api = api(g.group), !name.isEmpty, name != g.name else { return }
        let oldKey = Self.pinKey(space: g), newKey = "\(g.machineID)/\(name)"
        edit(machine: g.machineRef) { s in if s.spaceID == g.spaceID { s.spaceName = name } }
        pinsStore(g.group)?.renameSpace(oldKey, to: newKey)
        do { try await api.renameSpace(machine: g.machineID, workspaceID: g.spaceID, name: name) } catch { show(error) }
        await refresh()
    }

    /// The hub renames computers (feature `machine_rename`): machine details offer it.
    func canRenameMachine(_ group: String) -> Bool { features(group).contains("machine_rename") }


    func canRemoveMachine(_ ref: MachineRef) -> Bool {
        guard let machine = machine(ref), !removingMachines.contains(ref), !linkSwitches.isStarting(machine),
              !MachineLinkSwitchStore.running(linkSwitches.shown(machine)) else { return false }
        return RemovalRules.machine(machine, features: features(ref.group))
    }

    func removeMachine(_ ref: MachineRef) async throws -> MachineRemoveResult {
        guard let link = link(ref.group), canRemoveMachine(ref) else { throw RemovalError.machineUnavailable }
        removingMachines.insert(ref)
        defer { removingMachines.remove(ref) }
        let result = try await link.api.removeMachine(ref.id)
        guard self.link(ref.group) === link else { return result }

        // A snapshot requested before the deletion can still be waiting on its sessions and interactions.
        machineRemovalRevision[ref.group, default: 0] += 1
        if !result.restartRequired {
            machines = machines.filter { $0.ref != ref }
        }
        @StoredValue("dev.machineFilter", store: hubSelectionDefaults) var machineFilter = ""
        if machineFilter == ref.path { machineFilter = "" }
        if openChat?.machineRef == ref { openChat = nil }
        if Self.rememberedChat.flatMap(SessionKey.init(path:))?.machineRef == ref { Self.rememberChat(nil) }
        if pairingEngineMachine == ref { pairingEngineMachine = nil }

        // A config-backed computer can still be listed until the hub restarts.
        let revision = machineRemovalRevision[ref.group]
        if let list = try? await link.api.machines(), self.link(ref.group) === link,
           revision == machineRemovalRevision[ref.group] {
            replaceMachines(ref.group, list)
        }
        return result
    }

    /// Renames a computer on its hub ("" is its id again); the hub's `machines` push brings the new name everywhere.
    func renameMachine(_ ref: MachineRef, to name: String) async {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let api = api(ref.group), name != machine(ref)?.name else { return }
        do {
            let shown = try await api.renameMachine(ref.id, to: name)
            toast = Toast(String(localized: "Renamed to \(shown)"), style: .success)
        } catch { show(error) }
        await refresh()
    }


    // Each row observes only its own pending request, including before its first rename.
    subscript(naming key: SessionKey) -> Bool {
        get {
            access(keyPath: \.[naming: key])
            return namingAgents.contains(key)
        }
        set {
            withMutation(keyPath: \.[naming: key]) {
                if newValue { namingAgents.insert(key) } else { namingAgents.remove(key) }
            }
        }
    }

    func pendingAgentTitle(_ key: SessionKey) -> String? {
        self[naming: key] ? String(localized: "Renaming…") : nil
    }

    @discardableResult
    func autoRenameAgent(_ session: Session, fromWorktreeSubmenu: Bool = false) -> Task<Void, Never>? {
        let key = session.key
        guard !session.assistant, !session.unlisted, latest(key)?.unlisted != true,
              features(key.group).contains(APIClient.agentAutonameFeature),
              let api = api(key.group), !self[naming: key] else { return nil }
        self[naming: key] = true
        if fromWorktreeSubmenu {
            // The selected Agent’s row can be hidden inside a collapsed worktree.
            let progress = String(localized: "Renaming…")
            toast = Toast(String(localized: "\(progress) · \(session.displayTitle)"))
        }
        return Task {
            defer { self[naming: key] = false }
            do {
                try await api.autoRenameSession(key)
                if fromWorktreeSubmenu { toast = Toast(String(localized: "Renamed"), style: .success) }
            } catch {
                // This action was requested explicitly, so even a timeout needs an explanation.
                let reason = (error as? APIError).map { $0.userMessage != nil ? $0.localizedDescription : $0.message } ?? error.localizedDescription
                toast = Toast(String(localized: "\(reason) · \(session.displayTitle)"), style: .error)
            }
        }
    }

    /// Renames an agent's herdr tab and / or its Claude session name (nil leaves that one alone); a session without a
    /// terminal, its name where its runtime keeps it (`Session.canRename`, #6294).
    func renameSession(_ k: SessionKey, tab: String?, title: String?) async {
        guard session(k)?.canRename == true, let api = api(k.group) else { return }
        let tab = tab?.trimmingCharacters(in: .whitespacesAndNewlines), title = title?.trimmingCharacters(in: .whitespacesAndNewlines)
        do {
            try await api.renameSession(k, tabName: tab?.isEmpty == false ? tab : nil, title: title?.isEmpty == false ? title : nil)
            edit(machine: k.machineRef) { s in
                guard s.sessionID == k.sessionID else { return }
                if let tab, !tab.isEmpty { s.slotName = tab }
                if let title, !title.isEmpty { s.title = title }
            }
            toast = Toast(String(localized: "Renamed"), style: .success)
        } catch { show(error) }
        await refresh()
    }

    /// Archives an assistant conversation or brings it back: shown at once, the hub's push confirms it.
    func archiveConversation(_ k: SessionKey, _ archived: Bool) async {
        guard latest(k)?.unlisted != true else { return }
        guard session(k)?.isHealth != true || link(k.group)?.loadsHealth == true else { return }
        guard !isDeletedConversation(k), !deletingConversations.contains(k), let api = api(k.group) else { return }
        guard !archived || k != assistantMain else { return } // the hub refuses the main one too
        edit(machine: k.machineRef) { s in if s.sessionID == k.sessionID { s.archived = archived } }
        Haptics.tap()
        do {
            try await api.archiveConversation(k.sessionID, archived: archived)
            guard !isDeletedConversation(k) else { return }
            if archived {
                conversationPinsPending.clearAll(id: k.sessionID)
                conversationGroupsPending.clearAll(id: k.sessionID)
                func withoutPin(_ state: APIClient.AssistantState?) -> APIClient.AssistantState? {
                    guard var state else { return nil }
                    state.pinnedConversations.removeAll { $0.conversationId == k.sessionID }
                    return state
                }
                assistantByGroup[k.group] = withoutPin(assistantByGroup[k.group])
                for manager in assistantByManager.keys where manager.hasPrefix(Self.managerKey(k.group, "")) {
                    assistantByManager[manager] = withoutPin(assistantByManager[manager])
                }
                if k.group == hub?.group, let updated = withoutPin(assistantConfig), updated != assistantConfig {
                    assistantRoleSnapshotSequence &+= 1
                    assistantConfig = updated
                }
            }
            toast = archived
                ? Toast(String(localized: "Archived"), style: .success,
                        action: Toast.Action(title: String(localized: "Undo")) { [weak self] in
                            Task { await self?.archiveConversation(k, false) }
                        })
                : Toast(String(localized: "Unarchived"), style: .success)
        } catch {
            guard !isDeletedConversation(k) else { return }
            if (error as? APIError)?.sessionFailure(for: k) == .deleted {
                landDeletedConversation(k)
                return
            }
            edit(machine: k.machineRef) { s in if s.sessionID == k.sessionID { s.archived = !archived } }
            show(error)
        }
    }


    /// Resolves owner-scoped assistant identity (`mainID`, `backgroundSupervisor`, and active space-supervisor status)
    /// for a conversation row so cross-manager / cross-hub views never evaluate eligibility against the wrong assistant's
    /// main or background supervisor (`ConversationNotesProjectSection`).
    func conversationNotesOwnerContext(for row: Session) -> (mainID: String?, backgroundSupervisor: String?, isSpaceSupervisor: Bool) {
        let key = row.key
        let defaultState = assistantByGroup[key.group]
        let owner = row.manager ?? assistantItemManagers[key]
        let ownedState = owner.flatMap { assistantByManager[Self.managerKey(key.group, $0)] }
        let isShownScope = key.group == (hub?.group ?? "") && (owner == nil || assistantShows(owner))
        let settings = ownedState ?? (isShownScope ? assistantConfig : nil) ?? heldAssistant(key.group) ?? defaultState
        let mainID = settings?.main ?? defaultState?.main
        let backgroundID = settings?.backgroundSupervisor ?? defaultState?.backgroundSupervisor
        let isDefaultManager = owner == nil || sameManager(owner, nil)
        let isSpaceSup = key.group == (hub?.group ?? "") && isDefaultManager &&
            (directionTree?.isSpaceSupervisor(key.sessionID, space: row.assistantSpace) ?? false)
        return (mainID, backgroundID, isSpaceSup)
    }

    func canDeleteAssistantConversation(_ row: Session) -> Bool {
        let key = row.key
        guard !row.isHealth || link(key.group)?.loadsHealth == true else { return false }
        guard !deletingConversations.contains(key), !isDeletedConversation(key) else { return false }
        let defaultState = assistantByGroup[key.group]
        let owner = row.manager ?? assistantItemManagers[key]
        let ownedState = owner.flatMap { assistantByManager[Self.managerKey(key.group, $0)] }
        let settings = ownedState ?? heldAssistant(key.group) ?? defaultState
        // A conversation may have moved computers since the assistant settings were read.
        guard key.sessionID != defaultState?.main, key.sessionID != defaultState?.backgroundSupervisor else { return false }
        let isShownScope = key.group == (hub?.group ?? "") && (owner == nil || owner == assistantManagerID)
        var leaderIDs = Set((settings?.leaders ?? []).filter { !$0.isEmpty })
        if isShownScope {
            leaderIDs = Set(assistantLeaders)
        } else if let defaultLeaders = defaultState?.leaders {
            leaderIDs.formUnion(defaultLeaders.filter { !$0.isEmpty })
        }
        var pinnedIDs: Set<String>
        if isShownScope {
            pinnedIDs = Set(pinnedConversationIDs)
        } else {
            pinnedIDs = Set((settings?.pinnedConversations ?? []).map(\.conversationId).filter { !$0.isEmpty })
            if let defaultPins = defaultState?.pinnedConversations {
                pinnedIDs.formUnion(defaultPins.map(\.conversationId).filter { !$0.isEmpty })
            }
        }
        let groups: [ConversationGroup]
        if isShownScope {
            groups = sidebarConversationGroups
        } else {
            groups = settings?.sidebarGroups ?? defaultState?.sidebarGroups ?? []
        }
        let effectiveTags = isShownScope
            ? conversationGroupsPending.effectiveTags(row.tags, for: key.sessionID, in: conversationOrderScope)
            : row.tags
        var groupedIDs = Set<String>()
        if row.archived != true, row.deleted != true, ConversationGroups.groupOf(effectiveTags, in: groups) != nil {
            groupedIDs.insert(key.sessionID)
        }
        return RemovalRules.conversation(row, features: features(key.group), mainID: settings?.main,
                                         backgroundSupervisor: settings?.backgroundSupervisor,
                                         pinnedIDs: pinnedIDs, leaderIDs: leaderIDs, groupedIDs: groupedIDs)
    }

    func deleteAssistantConversation(_ row: Session) async throws {
        let key = row.key
        if isDeletedConversation(key) { return }
        guard !row.unlisted, let link = link(key.group), canDeleteAssistantConversation(latest(key) ?? row) else {
            throw RemovalError.conversationUnavailable
        }
        deletingConversations.insert(key)
        defer { deletingConversations.remove(key) }
        try await link.api.deleteAssistantConversation(key)
        if self.link(key.group) === link { landDeletedConversation(key) }
    }

    func edit(machine: MachineRef, _ change: (inout Session) -> Void) {
        guard var list = sessionsByMachine[machine] else { return }
        for i in list.indices { change(&list[i]) }
        sessionsByMachine[machine] = list
    }

}
